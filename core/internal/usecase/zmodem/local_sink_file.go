package zmodem

import (
	"bytes"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	"github.com/wentf9/xops-cli/core/domain/security"
	domzmodem "github.com/wentf9/xops-cli/core/domain/zmodem"
	"github.com/wentf9/xops-cli/core/internal/usecase/zmodem/internal/zproto"
	"github.com/wentf9/xops-cli/core/ports"
)

type localFileSink struct {
	scopedFS         ports.ScopedRootFS
	downloadDir      pathalg.LocalDir
	finalDest        pathalg.LocalRootedDest
	stageDest        pathalg.LocalRootedDest
	inPlaceResume    bool
	reservedFinal    bool
	noClobberCommit  bool
	committed        bool
	perm             fs.FileMode
	maxFileSize      uint64
	meta             domzmodem.FileMeta
	rawMeta          zproto.FileMeta
	hasher           hash.Hash
	nextOffset       int64
	bufStart         int64
	buf              []byte
	modTimePreserved bool
	startedAt        time.Time
}

func (s *localFileSink) WriteAt(p []byte, off int64) (int, error) {
	if off < 0 || off != s.nextOffset {
		return 0, domi18n.EF(
			domzmodem.ErrProtocol,
			domi18n.KeyCommonMismatch,
			domi18n.Str("field", "write_offset"),
			domi18n.Int64("expected", s.nextOffset),
			domi18n.Int64("actual", off),
		)
	}
	if len(p) == 0 {
		return 0, nil
	}
	if int64(len(p)) > math.MaxInt64-s.nextOffset {
		return 0, domzmodem.ErrLimitExceeded
	}
	endOff := s.nextOffset + int64(len(p))
	if uint64(endOff) > s.maxFileSize {
		return 0, domi18n.EF(
			domzmodem.ErrLimitExceeded,
			domi18n.KeyCommonSizeLimit,
			domi18n.Str("kind", "zmodem_file"),
			domi18n.Int64("size", endOff),
			domi18n.Uint64("limit", s.maxFileSize),
		)
	}
	if s.rawMeta.HasSize && endOff > s.rawMeta.Size {
		return 0, domi18n.EF(
			domzmodem.ErrProtocol,
			domi18n.KeyCommonSizeLimit,
			domi18n.Str("kind", "zmodem_file"),
			domi18n.Int64("size", endOff),
			domi18n.Int64("limit", s.rawMeta.Size),
		)
	}
	_, _ = s.hasher.Write(p)
	s.buf = append(s.buf, p...)
	s.nextOffset = endOff
	if len(s.buf) >= sinkFlushThresholdBytes {
		if err := s.flush(); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

func (s *localFileSink) targetWriteDest() pathalg.LocalRootedDest {
	if s.inPlaceResume {
		return s.finalDest
	}
	return s.stageDest
}

func (s *localFileSink) flush() error {
	if len(s.buf) == 0 {
		return nil
	}
	dest := s.targetWriteDest()
	chunk := s.buf
	offset := s.bufStart
	err := s.scopedFS.WithRoot(s.downloadDir, func(root ports.RootHandle) error {
		n, wErr := root.WriteChunk(dest, offset, bytes.NewReader(chunk), int64(len(chunk)), s.perm)
		if wErr != nil {
			return wErr
		}
		if n != int64(len(chunk)) {
			return io.ErrShortWrite
		}
		return nil
	})
	if err != nil {
		return err
	}
	s.bufStart += int64(len(chunk))
	s.buf = s.buf[:0]
	return nil
}

func (s *localFileSink) commit(res zproto.FileResult) error {
	if err := s.flush(); err != nil {
		return err
	}
	if s.nextOffset != res.TotalOffset {
		return domi18n.EF(
			domzmodem.ErrProtocol,
			domi18n.KeyCommonMismatch,
			domi18n.Str("field", "received_bytes"),
			domi18n.Int64("expected", res.TotalOffset),
			domi18n.Int64("actual", s.nextOffset),
		)
	}
	if s.rawMeta.HasSize && s.nextOffset != s.rawMeta.Size {
		return domi18n.EF(
			domzmodem.ErrProtocol,
			domi18n.KeyCommonMismatch,
			domi18n.Str("field", "declared_size"),
			domi18n.Int64("expected", s.rawMeta.Size),
			domi18n.Int64("actual", s.nextOffset),
		)
	}
	err := s.scopedFS.WithRoot(s.downloadDir, func(root ports.RootHandle) error {
		if !s.inPlaceResume {
			if s.noClobberCommit {
				if _, lErr := root.Lstat(s.finalDest); lErr == nil {
					return domi18n.EF(
						ports.ErrAlreadyExists,
						domi18n.KeyCommonPathForbidden,
						domi18n.BoundStr("path", s.finalDest.String()),
						domi18n.Msg("reason", domi18n.NewMessage(domi18n.KeyUCTransferReasonAlreadyExist)),
					)
				} else if !errors.Is(lErr, ports.ErrNotFound) {
					return lErr
				}
			}
			if rErr := root.Rename(s.stageDest, s.finalDest); rErr != nil {
				return rErr
			}
		}
		if mt, ok := s.meta.ModTime().Get(); ok && security.IsValidRFC3339Time(mt) {
			if cErr := root.Chtimes(s.finalDest, mt, mt); cErr == nil {
				s.modTimePreserved = true
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	s.committed = true
	return nil
}

func formatRenameCandidate(baseName string, idx int) string {
	suffix := fmt.Sprintf(" (%d)", idx)
	stem, ext := splitStemExt(baseName)
	maxStemBytes := maxFilenameBytes - len(suffix) - len(ext)
	if maxStemBytes < 1 {
		stem = "file"
		ext = ""
		maxStemBytes = maxFilenameBytes - len(suffix)
	}
	if len(stem) > maxStemBytes {
		stem = truncateUTF8Bytes(stem, maxStemBytes)
	}
	return stem + suffix + ext
}

func splitStemExt(name string) (stem, ext string) {
	dot := strings.LastIndexByte(name, '.')
	if dot <= 0 {
		return name, ""
	}
	return name[:dot], name[dot:]
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	n := maxBytes
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	if n == 0 {
		return "f"
	}
	return s[:n]
}

func sanitizeReceivePerm(rawMode uint32) fs.FileMode {
	if rawMode == 0 {
		return defaultReceivePerm
	}
	return (fs.FileMode(rawMode) & fallbackSafePermMask) | ownerReadWritePermMask
}

func canResumeExisting(existingSize int64, raw zproto.FileMeta) bool {
	if existingSize <= 0 || !raw.HasSize || existingSize > raw.Size {
		return false
	}
	return uint64(existingSize) <= domzmodem.MaxResumeOffset
}

func buildDomainFileMeta(dest pathalg.LocalRootedDest, raw zproto.FileMeta) (domzmodem.FileMeta, error) {
	spec := domzmodem.FileMetaSpec{
		Name:    dest,
		RawName: raw.Name,
	}
	if raw.HasSize && raw.Size >= 0 {
		spec.Size = algebraic.Some(uint64(raw.Size))
	}
	if raw.ModTime > 0 {
		mt := time.Unix(raw.ModTime, 0).UTC().Round(0)
		if security.IsValidRFC3339Time(mt) {
			spec.ModTime = algebraic.Some(mt)
		}
	}
	if raw.Mode != 0 {
		spec.Mode = algebraic.Some(raw.Mode)
	}
	if raw.FilesRemaining > 0 {
		spec.RemainingFiles = algebraic.Some(raw.FilesRemaining)
	}
	if raw.BytesRemaining > 0 {
		spec.RemainingBytes = algebraic.Some(raw.BytesRemaining)
	}
	return domzmodem.NewFileMeta(spec)
}

func joinLocalDisplayPath(dir pathalg.LocalDir, dest pathalg.LocalRootedDest) string {
	if joined, err := dir.JoinDest(dest); err == nil && joined.IsValid() {
		return joined.String()
	}
	return dest.String()
}

func abortDecision() zproto.FileDecision {
	return zproto.FileDecision{Action: zproto.DecisionAbort}
}

func buildTransferSummary(dir domzmodem.Direction, files []FileTransferResult, dur time.Duration, stderr string) TransferSummary {
	sum := TransferSummary{
		Direction:    dir,
		Files:        files,
		Duration:     algebraic.FromStdDuration(max(dur, 0)),
		RemoteStderr: stderr,
	}
	for _, f := range files {
		sum.BytesTransferred += f.BytesTransferred
		switch f.Status {
		case FileStatusCompleted, FileStatusResumed:
			sum.FilesSucceeded++
		case FileStatusSkipped:
			sum.FilesSkipped++
		case FileStatusAborted, FileStatusFailed, FileStatusInvalid:
			sum.FilesFailed++
		}
	}
	return sum
}
