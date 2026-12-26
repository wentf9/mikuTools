package zmodem

import (
	"context"
	"crypto/sha256"
	"errors"
	"hash"
	"io"
	"sync"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	"github.com/wentf9/xops-cli/core/domain/security"
	domzmodem "github.com/wentf9/xops-cli/core/domain/zmodem"
	"github.com/wentf9/xops-cli/core/internal/usecase/zmodem/internal/zproto"
	"github.com/wentf9/xops-cli/core/ports"
)

const (
	sendReadWindowBytes = 512 << 10
	defaultSendFileMode = 0o100644
)

var _ zproto.SendSource = (*localSendSource)(nil)

// localSendSource adapts a validated LocalSourcePath read strictly via
// ports.OperatorReadFS into a zproto.SendSource supporting ZCRC prefix checks,
// arbitrary ZRPOS seeks/retransmissions, and deterministic full-file SHA-256
// computation without holding borrowed BoundedReadHandle references across scopes.
type localSendSource struct {
	mu            sync.Mutex
	ctx           context.Context
	readFS        ports.OperatorReadFS
	path          pathalg.LocalSourcePath
	symlinkPolicy pathalg.SymlinkPolicy
	meta          zproto.FileMeta
	size          int64

	winStart     int64
	winData      []byte
	hasher       hash.Hash
	hashedOffset int64
	digestReady  bool
	digest       security.Digest
}

func prepareLocalSources(
	ctx context.Context,
	readFS ports.OperatorReadFS,
	paths []pathalg.LocalSourcePath,
	policy pathalg.SymlinkPolicy,
	maxFiles uint32,
	maxFileSize uint64,
) ([]*localSendSource, uint64, error) {
	if readFS == nil {
		return nil, 0, domi18n.EF(ports.ErrUnsupported, domi18n.KeyCommonMissingDep, domi18n.Str("component", "OperatorReadFS"))
	}
	if len(paths) == 0 {
		return nil, 0, domi18n.EF(ErrInvalidRequest, domi18n.KeyCommonFieldEmpty, domi18n.Str("field", "local_files"))
	}
	if uint32(len(paths)) > maxFiles {
		return nil, 0, domi18n.EF(
			domzmodem.ErrLimitExceeded,
			domi18n.KeyCommonCountLimit,
			domi18n.Str("kind", "zmodem_files"),
			domi18n.Int("count", len(paths)),
			domi18n.Int("limit", int(maxFiles)),
		)
	}
	if !policy.AllowsOperatorRead() {
		return nil, 0, domi18n.WrapSentinel(
			ports.ErrSymlinkRejected,
			domi18n.E(domi18n.KeyCommonFieldInvalid, domi18n.Str("field", "symlink_policy"), domi18n.Str("value", policy.String())),
		)
	}
	sources := make([]*localSendSource, 0, len(paths))
	var totalBytes uint64
	for i, p := range paths {
		if !p.IsValid() {
			return nil, 0, domi18n.EF(ErrInvalidRequest, domi18n.KeyCommonIndexInvalid, domi18n.Str("field", "local_files"), domi18n.Int("index", i))
		}
		src, err := openLocalSendSource(ctx, readFS, p, policy, maxFileSize)
		if err != nil {
			return nil, 0, err
		}
		sources = append(sources, src)
		totalBytes += uint64(src.size)
	}
	return sources, totalBytes, nil
}

func openLocalSendSource(
	ctx context.Context,
	readFS ports.OperatorReadFS,
	srcPath pathalg.LocalSourcePath,
	policy pathalg.SymlinkPolicy,
	maxFileSize uint64,
) (*localSendSource, error) {
	src := &localSendSource{
		ctx:           ctx,
		readFS:        readFS,
		path:          srcPath,
		symlinkPolicy: policy,
		hasher:        sha256.New(),
	}
	err := readFS.WithOperatorRead(ctx, srcPath, policy, func(r ports.BoundedReadHandle, size int64) error {
		if size < 0 {
			return domi18n.EF(ports.ErrCorruptData, domi18n.KeyCommonFieldNegative, domi18n.Str("field", "file_size"))
		}
		if uint64(size) > maxFileSize {
			return domi18n.EF(
				domzmodem.ErrLimitExceeded,
				domi18n.KeyCommonSizeLimit,
				domi18n.Str("kind", "local_file"),
				domi18n.Int64("size", size),
				domi18n.Uint64("limit", maxFileSize),
			)
		}
		src.size = size
		src.meta = zproto.FileMeta{
			Name:    srcPath.Base(),
			Size:    size,
			HasSize: true,
			Mode:    defaultSendFileMode,
		}
		if size == 0 {
			src.digest = security.DigestBytes(nil)
			src.digestReady = true
			return nil
		}
		if size <= sendReadWindowBytes {
			buf := make([]byte, size)
			if _, rErr := readExactAt(r, buf, 0); rErr != nil {
				return rErr
			}
			src.winStart = 0
			src.winData = buf
			src.digest = security.DigestBytes(buf)
			src.hashedOffset = size
			src.digestReady = true
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return src, nil
}

func (s *localSendSource) Meta() zproto.FileMeta {
	return s.meta
}

func (s *localSendSource) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, domi18n.EF(ErrInvalidRequest, domi18n.KeyCommonFieldNegative, domi18n.Str("field", "offset"))
	}
	if len(p) == 0 {
		return 0, nil
	}
	if err := s.ctx.Err(); err != nil {
		return 0, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if off >= s.size {
		return 0, io.EOF
	}
	total := 0
	curOff := off
	for total < len(p) && curOff < s.size {
		if !s.coversLocked(curOff) {
			if err := s.loadWindowLocked(curOff); err != nil {
				return total, err
			}
		}
		rel := curOff - s.winStart
		n := copy(p[total:], s.winData[rel:])
		total += n
		curOff += int64(n)
	}
	if total < len(p) || curOff >= s.size {
		return total, io.EOF
	}
	return total, nil
}

func (s *localSendSource) coversLocked(off int64) bool {
	return len(s.winData) > 0 && off >= s.winStart && off < s.winStart+int64(len(s.winData))
}

func (s *localSendSource) loadWindowLocked(off int64) error {
	want := min(int64(sendReadWindowBytes), s.size-off)
	buf := make([]byte, want)
	err := s.readFS.WithOperatorRead(s.ctx, s.path, s.symlinkPolicy, func(r ports.BoundedReadHandle, size int64) error {
		if size != s.size {
			return domi18n.EF(
				ports.ErrCorruptData,
				domi18n.KeyCommonMismatch,
				domi18n.Str("field", "local_source_size"),
				domi18n.Int64("expected", s.size),
				domi18n.Int64("actual", size),
			)
		}
		_, rErr := readExactAt(r, buf, off)
		return rErr
	})
	if err != nil {
		return err
	}
	s.winStart = off
	s.winData = buf
	s.advanceHashWatermarkLocked(off, buf)
	return nil
}

func (s *localSendSource) advanceHashWatermarkLocked(winStart int64, data []byte) {
	if s.digestReady || len(data) == 0 {
		return
	}
	winEnd := winStart + int64(len(data))
	if winStart <= s.hashedOffset && winEnd > s.hashedOffset {
		_, _ = s.hasher.Write(data[s.hashedOffset-winStart:])
		s.hashedOffset = winEnd
		if s.hashedOffset == s.size {
			s.digest = security.DigestFromSHA256([sha256.Size]byte(s.hasher.Sum(nil)))
			s.digestReady = true
		}
	}
}

// FinalizeDigest returns the full-file SHA-256 digest, reading any unhashed
// bytes sequentially (for example, when a peer resumed without issuing ZCRC).
func (s *localSendSource) FinalizeDigest(ctx context.Context) (algebraic.Option[security.Digest], error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.digestReady {
		return algebraic.Some(s.digest), nil
	}
	err := s.readFS.WithOperatorRead(ctx, s.path, s.symlinkPolicy, func(r ports.BoundedReadHandle, size int64) error {
		if size != s.size {
			return domi18n.EF(
				ports.ErrCorruptData,
				domi18n.KeyCommonMismatch,
				domi18n.Str("field", "local_source_size"),
				domi18n.Int64("expected", s.size),
				domi18n.Int64("actual", size),
			)
		}
		buf := make([]byte, 32<<10)
		for s.hashedOffset < s.size {
			if cErr := ctx.Err(); cErr != nil {
				return cErr
			}
			rem := s.size - s.hashedOffset
			chunkLen := min(int64(len(buf)), rem)
			if _, rErr := readExactAt(r, buf[:chunkLen], s.hashedOffset); rErr != nil {
				return rErr
			}
			_, _ = s.hasher.Write(buf[:chunkLen])
			s.hashedOffset += chunkLen
		}
		return nil
	})
	if err != nil {
		return algebraic.None[security.Digest](), err
	}
	s.digest = security.DigestFromSHA256([sha256.Size]byte(s.hasher.Sum(nil)))
	s.digestReady = true
	return algebraic.Some(s.digest), nil
}

func (s *localSendSource) Release() {
	s.mu.Lock()
	s.winData = nil
	s.mu.Unlock()
}

func asProtoSendSources(sources []*localSendSource) []zproto.SendSource {
	out := make([]zproto.SendSource, len(sources))
	for i, src := range sources {
		out[i] = src
	}
	return out
}

func readExactAt(
	//xops:borrowed
	r ports.BoundedReadHandle,
	buf []byte,
	off int64,
) (int, error) {
	total := 0
	for total < len(buf) {
		n, err := r.ReadAt(buf[total:], off+int64(total))
		total += n
		if err != nil {
			if errors.Is(err, io.EOF) && total == len(buf) {
				return total, nil
			}
			if errors.Is(err, io.EOF) {
				return total, io.ErrUnexpectedEOF
			}
			return total, err
		}
		if n == 0 {
			return total, io.ErrUnexpectedEOF
		}
	}
	return total, nil
}
