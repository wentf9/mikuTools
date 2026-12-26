package zproto

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"math"
	"time"

	"github.com/wentf9/xops-cli/core/ports"
)

// SendSource provides metadata and random-access reads for a single file to send.
// Using ReadAt supports ZCRC prefix verification and ZRPOS retransmission without
// reopening the file.
type SendSource interface {
	Meta() FileMeta
	ReadAt(p []byte, off int64) (int, error)
}

// BytesSource wraps an in-memory byte slice as a SendSource.
type BytesSource struct {
	meta FileMeta
	r    *bytes.Reader
}

// NewBytesSource constructs an in-memory SendSource with accurate size metadata.
func NewBytesSource(meta FileMeta, data []byte) *BytesSource {
	meta.Size = int64(len(data))
	meta.HasSize = true
	return &BytesSource{
		meta: meta,
		r:    bytes.NewReader(data),
	}
}

// Meta returns the file's ZFILE metadata.
func (s *BytesSource) Meta() FileMeta { return s.meta }

// ReadAt reads len(p) bytes starting at byte offset off.
func (s *BytesSource) ReadAt(p []byte, off int64) (int, error) {
	return s.r.ReadAt(p, off)
}

// ProgressEvent reports incremental transfer progress for a single file.
type ProgressEvent struct {
	FileIndex   int
	FileName    string
	Bytes       int64 // Final byte offset reached so far (including resumed prefix)
	TotalBytes  int64 // Declared total file size, or -1 if unknown
	ResumedFrom int64 // Byte offset where transfer started
}

// FileResult summarizes the final state of a single transmitted or received file.
type FileResult struct {
	Meta        FileMeta
	Bytes       int64 // Bytes transferred over the wire (TotalOffset - ResumedFrom)
	TotalOffset int64 // Final file byte offset reached
	ResumedFrom int64 // Starting offset requested by receiver via ZRPOS
	Skipped     bool  // True if receiver skipped the file with ZSKIP
}

// SenderOptions configures a ZMODEM Sender session.
type SenderOptions struct {
	Clock            ports.Clock
	EscapeCtrlChars  bool          // Request/force ESCCTL escaping even if peer omits ESCCTL
	WindowSize       uint32        // 0 = streaming unless peer advertises bufsize > 0; > 0 caps unacked window
	BlockSize        uint16        // 0 = adaptive (1024..8192); otherwise fixed in [64, 8192]
	HandshakeTimeout time.Duration // Default 30s
	RetryInterval    time.Duration // Active ZRQINIT retry interval; default 3s
	IdleTimeout      time.Duration // Default 60s
	MaxRetries       int           // Max error/NAK/ZRPOS recovery attempts per phase; default 10
	PassiveZRInit    *Header       // If non-nil (e.g. from Detector), skip ZRQINIT and use this ZRINIT
	SendRZPrefix     bool          // Emit "rz\r" before initial ZRQINIT in active mode (standard lsz)
	OnProgress       func(ProgressEvent)
	OnUnconsumed     func([]byte) // Optional callback invoked on return with unread buffered bytes
}

// Sender implements the ZMODEM file-sending protocol state machine.
type Sender struct {
	opts SenderOptions
}

// NewSender constructs a Sender with normalized defaults.
func NewSender(opts SenderOptions) *Sender {
	if opts.HandshakeTimeout <= 0 {
		opts.HandshakeTimeout = DefaultHandshakeTimeout
	}
	if opts.RetryInterval <= 0 {
		opts.RetryInterval = DefaultRetryInterval
	}
	if opts.IdleTimeout <= 0 {
		opts.IdleTimeout = DefaultIdleTimeout
	}
	if opts.MaxRetries <= 0 {
		opts.MaxRetries = DefaultMaxRetries
	}
	return &Sender{opts: opts}
}

type peerCaps struct {
	useCRC32 bool
	escCtrl  bool
	canFDX   bool
	canOVIO  bool
	bufSize  uint16
}

func parsePeerCaps(hdr Header) peerCaps {
	zf0 := hdr.ZF0()
	return peerCaps{
		useCRC32: zf0&CANFC32 != 0,
		escCtrl:  zf0&ESCCTL != 0,
		canFDX:   zf0&CANFDX != 0,
		canOVIO:  zf0&CANOVIO != 0,
		bufSize:  hdr.BufSize(),
	}
}

// Send transmits files over the bidirectional stream (r, w) and finishes with ZFIN + "OO".
func (s *Sender) Send(ctx context.Context, r io.Reader, w io.Writer, files []SendSource) ([]FileResult, error) {
	if err := validateSendArgs(ctx, r, w, files); err != nil {
		return nil, err
	}

	clk := resolveClock(s.opts.Clock)
	stream := newWireStream(r, w, clk, s.opts.EscapeCtrlChars)
	defer func() {
		if s.opts.OnUnconsumed != nil {
			if rem := stream.takeUnconsumed(); len(rem) > 0 {
				s.opts.OnUnconsumed(rem)
			}
		}
	}()

	caps, err := s.handshake(ctx, stream, clk)
	if err != nil {
		sendCancelOnCtxErr(ctx, w, err)
		return nil, err
	}
	stream.escapeCtrl = s.opts.EscapeCtrlChars || caps.escCtrl

	if s.opts.EscapeCtrlChars && !caps.escCtrl {
		if err := s.sendZSInit(ctx, stream, caps); err != nil {
			sendCancelOnCtxErr(ctx, w, err)
			return nil, err
		}
	}

	results := make([]FileResult, 0, len(files))
	for i, src := range files {
		if err := ctx.Err(); err != nil {
			_ = SendCancel(w)
			return results, err
		}
		res, nextCaps, err := s.sendOneFile(ctx, stream, w, i, files, src, caps)
		if err != nil {
			sendCancelOnCtxErr(ctx, w, err)
			return results, err
		}
		results = append(results, res)
		if nextCaps != nil {
			caps = *nextCaps
			stream.escapeCtrl = s.opts.EscapeCtrlChars || caps.escCtrl
		}
	}

	if err := s.finishSession(ctx, stream); err != nil {
		sendCancelOnCtxErr(ctx, w, err)
		return results, err
	}
	return results, nil
}

func sendCancelOnCtxErr(ctx context.Context, w io.Writer, err error) {
	if ctx.Err() != nil && !errors.Is(err, ErrAborted) {
		_ = SendCancel(w)
	}
}

func validateSendArgs(ctx context.Context, r io.Reader, w io.Writer, files []SendSource) error {
	if ctx == nil || r == nil || w == nil {
		return ErrInvalidConfig
	}
	for i, src := range files {
		if src == nil || src.Meta().Name == "" {
			return fmt.Errorf("%w: invalid source at index %d", ErrInvalidConfig, i)
		}
	}
	return nil
}

func (s *Sender) handshake(ctx context.Context, stream *wireStream, clk ports.Clock) (peerCaps, error) {
	if s.opts.PassiveZRInit != nil {
		if s.opts.PassiveZRInit.Type != ZRINIT {
			return peerCaps{}, fmt.Errorf("%w: passive handshake header is %s, want ZRINIT", ErrInvalidConfig, s.opts.PassiveZRInit.Type)
		}
		return parsePeerCaps(*s.opts.PassiveZRInit), nil
	}
	if s.opts.SendRZPrefix {
		if err := stream.writeAll(ctx, []byte("rz\r")); err != nil {
			return peerCaps{}, err
		}
	}

	start := clk.Now()
	zrqinit := PositionHeader(ZHEX, ZRQINIT, 0)
	for attempts := 0; attempts <= s.opts.MaxRetries; attempts++ {
		if err := ctx.Err(); err != nil {
			return peerCaps{}, err
		}
		rem := s.opts.HandshakeTimeout - clk.Since(start)
		if rem <= 0 {
			return peerCaps{}, ErrTimeout
		}
		if err := stream.writeHeader(ctx, zrqinit); err != nil {
			return peerCaps{}, err
		}
		caps, got, err := s.waitZRInitAttempt(ctx, stream, clk, start)
		if err != nil || got {
			return caps, err
		}
	}
	return peerCaps{}, ErrTimeout
}

func (s *Sender) waitZRInitAttempt(ctx context.Context, stream *wireStream, clk ports.Clock, start time.Time) (peerCaps, bool, error) {
	for range s.opts.MaxRetries + 4 {
		rem := s.opts.HandshakeTimeout - clk.Since(start)
		if rem <= 0 {
			return peerCaps{}, false, ErrTimeout
		}
		hdr, err := stream.readHeader(ctx, min(s.opts.RetryInterval, rem))
		if err != nil {
			if errors.Is(err, ErrTimeout) || errors.Is(err, ErrChecksum) {
				return peerCaps{}, false, nil // trigger ZRQINIT retry
			}
			return peerCaps{}, false, err
		}
		switch hdr.Type {
		case ZRINIT:
			return parsePeerCaps(hdr), true, nil
		case ZCHALLENGE:
			if wErr := stream.writeHeader(ctx, PositionHeader(ZHEX, ZACK, hdr.Position())); wErr != nil {
				return peerCaps{}, false, wErr
			}
		case ZABORT, ZCAN:
			return peerCaps{}, false, ErrAborted
		case ZNAK:
			return peerCaps{}, false, nil
		}
	}
	return peerCaps{}, false, nil
}

func (s *Sender) sendZSInit(ctx context.Context, stream *wireStream, caps peerCaps) error {
	enc := binEncoding(caps.useCRC32)
	hdr := FlagHeader(enc, ZSINIT, TESCCTL, 0, 0, 0)
	for range s.opts.MaxRetries + 1 {
		if err := stream.writeHeader(ctx, hdr); err != nil {
			return err
		}
		if err := stream.writeSubpacket(ctx, []byte{0}, ZCRCW, caps.useCRC32); err != nil {
			return err
		}
		reply, err := stream.readHeader(ctx, s.opts.IdleTimeout)
		if err != nil {
			if errors.Is(err, ErrChecksum) {
				continue
			}
			return err
		}
		switch reply.Type {
		case ZACK:
			return nil
		case ZNAK:
			continue
		case ZABORT, ZCAN:
			return ErrAborted
		}
	}
	return fmt.Errorf("%w: ZSINIT not acknowledged", ErrProtocol)
}

func (s *Sender) sendOneFile(
	ctx context.Context,
	stream *wireStream,
	w io.Writer,
	idx int,
	allFiles []SendSource,
	src SendSource,
	caps peerCaps,
) (FileResult, *peerCaps, error) {
	meta := src.Meta()
	meta.FilesRemaining = uint32(len(allFiles) - idx)
	meta.BytesRemaining = sumRemainingBytes(allFiles[idx:])

	payload, err := EncodeZFilePayload(meta)
	if err != nil {
		return FileResult{}, nil, err
	}
	offset, skipped, err := s.negotiateZFile(ctx, stream, src, meta, payload, caps, idx == 0)
	if err != nil || skipped {
		return FileResult{Meta: meta, Skipped: skipped}, nil, err
	}

	st := &fileSendState{
		idx:         idx,
		src:         src,
		meta:        meta,
		caps:        caps,
		offset:      offset,
		resumedFrom: offset,
		window:      s.effectiveWindow(caps),
		blockSize:   s.initialBlockSize(),
		adaptive:    s.opts.BlockSize == 0,
		buf:         make([]byte, MaxBlockSize),
	}
	return s.transferFileLoop(ctx, stream, w, st)
}

type fileSendState struct {
	idx         int
	src         SendSource
	meta        FileMeta
	caps        peerCaps
	offset      int64
	resumedFrom int64
	window      uint32
	blockSize   int
	adaptive    bool
	buf         []byte
}

func (s *Sender) transferFileLoop(
	ctx context.Context,
	stream *wireStream,
	w io.Writer,
	st *fileSendState,
) (FileResult, *peerCaps, error) {
	retries := 0
	for {
		if err := ctx.Err(); err != nil {
			return FileResult{}, nil, err
		}
		rewind, err := s.streamFromOffset(ctx, stream, w, st)
		if err != nil {
			return FileResult{}, nil, err
		}
		if rewind {
			if err := s.recordSendRetry(w, st, &retries, "retransmission"); err != nil {
				return FileResult{}, nil, err
			}
			continue
		}
		done, retryOff, eofCaps, err := s.sendZEOF(ctx, stream, w, st.meta, st.offset, st.caps)
		if err != nil {
			return FileResult{}, nil, err
		}
		if done {
			return FileResult{
				Meta:        st.meta,
				Bytes:       st.offset - st.resumedFrom,
				TotalOffset: st.offset,
				ResumedFrom: st.resumedFrom,
			}, eofCaps, nil
		}
		if err := s.recordSendRetry(w, st, &retries, "ZEOF recovery"); err != nil {
			return FileResult{}, nil, err
		}
		st.offset = retryOff
	}
}

func (s *Sender) recordSendRetry(w io.Writer, st *fileSendState, retries *int, phase string) error {
	*retries++
	if *retries > s.opts.MaxRetries {
		_ = SendCancel(w)
		return fmt.Errorf("%w: exceeded max %s retries (%d)", ErrChecksum, phase, s.opts.MaxRetries)
	}
	if st.adaptive {
		st.blockSize = max(st.blockSize/2, MinAdaptiveBlockSize)
	}
	return nil
}

func (s *Sender) negotiateZFile(
	ctx context.Context,
	stream *wireStream,
	src SendSource,
	meta FileMeta,
	payload []byte,
	caps peerCaps,
	allowDupZRInit bool,
) (int64, bool, error) {
	enc := binEncoding(caps.useCRC32)
	zfileHdr := FlagHeader(enc, ZFILE, ZCBIN, 0, 0, 0)
	sendZFile := func() error {
		if err := stream.writeHeader(ctx, zfileHdr); err != nil {
			return err
		}
		return stream.writeSubpacket(ctx, payload, ZCRCW, caps.useCRC32)
	}
	if err := sendZFile(); err != nil {
		return 0, false, err
	}

	retries := 0
	ignoredDupZRInit := !allowDupZRInit
	for unexpected := 0; unexpected <= s.opts.MaxRetries*2; {
		hdr, err := stream.readHeader(ctx, s.opts.IdleTimeout)
		if err != nil {
			if errors.Is(err, ErrChecksum) && retries < s.opts.MaxRetries {
				retries++
				if wErr := sendZFile(); wErr != nil {
					return 0, false, wErr
				}
				continue
			}
			return 0, false, err
		}
		pos, decided, skipped, resend, err := s.handleZFileReply(ctx, stream, src, meta, enc, hdr, &ignoredDupZRInit)
		if err != nil || decided {
			return pos, skipped, err
		}
		if resend {
			retries++
			if retries > s.opts.MaxRetries {
				return 0, false, fmt.Errorf("%w: ZFILE rejected after %d retries", ErrProtocol, s.opts.MaxRetries)
			}
			if wErr := sendZFile(); wErr != nil {
				return 0, false, wErr
			}
			continue
		}
		unexpected++
	}
	return 0, false, fmt.Errorf("%w: too many unexpected frames after ZFILE", ErrProtocol)
}

func (s *Sender) handleZFileReply(
	ctx context.Context,
	stream *wireStream,
	src SendSource,
	meta FileMeta,
	enc byte,
	hdr Header,
	ignoredDupZRInit *bool,
) (pos int64, decided, skipped, resend bool, err error) {
	switch hdr.Type {
	case ZRPOS:
		p := int64(hdr.Position())
		if meta.HasSize && p > meta.Size {
			return 0, false, false, false, fmt.Errorf("%w: ZRPOS %d exceeds file size %d", ErrProtocol, p, meta.Size)
		}
		return p, true, false, false, nil
	case ZCRC:
		sum, cErr := computeSourcePrefixCRC32(ctx, src, meta, hdr.Position())
		if cErr != nil {
			return 0, false, false, false, cErr
		}
		return 0, false, false, false, stream.writeHeader(ctx, PositionHeader(enc, ZCRC, sum))
	case ZSKIP:
		return 0, true, true, false, nil
	case ZRINIT:
		// Ignore the first duplicate ZRINIT echoed by receiver in response to our
		// initial ZRQINIT during simultaneous startup; resend ZFILE only on further ZRINITs.
		if !*ignoredDupZRInit {
			*ignoredDupZRInit = true
			return 0, false, false, false, nil
		}
		return 0, false, false, true, nil
	case ZNAK:
		return 0, false, false, true, nil
	case ZABORT, ZCAN, ZFERR:
		return 0, false, false, false, ErrAborted
	default:
		return 0, false, false, false, nil
	}
}

func (s *Sender) streamFromOffset(
	ctx context.Context,
	stream *wireStream,
	w io.Writer,
	st *fileSendState,
) (bool, error) {
	if st.meta.HasSize && st.offset >= st.meta.Size {
		return false, nil
	}

	enc := binEncoding(st.caps.useCRC32)
	needZDataHdr := true
	var unacked uint32
	cleanChunks := 0

	for {
		n, isLast, eofDone, err := s.readNextChunk(ctx, w, st)
		if err != nil || eofDone {
			return false, err
		}
		if needZDataHdr {
			if err := writeZDataHeaderChecked(ctx, stream, w, enc, st.offset); err != nil {
				return false, err
			}
			needZDataHdr = false
		}

		unacked += uint32(n)
		frameEnd, waitAck, nextNeedsHdr := chooseSubpacketEnd(isLast, st.window, unacked, st.caps)
		if nextNeedsHdr {
			needZDataHdr = true
		}

		if err := stream.writeSubpacket(ctx, st.buf[:n], frameEnd, st.caps.useCRC32); err != nil {
			return false, err
		}
		st.offset += int64(n)
		s.emitProgress(st.idx, st.meta, st.offset, st.resumedFrom)

		if waitAck {
			newOff, rewind, err := s.waitWindowAck(ctx, stream, st.meta, st.offset)
			if err != nil {
				return false, err
			}
			if rewind {
				st.offset = newOff
				return true, nil
			}
			unacked = 0
		}

		cleanChunks = maybeGrowBlockSize(st, cleanChunks+1)
		if isLast {
			return false, nil
		}
	}
}

func (s *Sender) readNextChunk(ctx context.Context, w io.Writer, st *fileSendState) (int, bool, bool, error) {
	if err := ctx.Err(); err != nil {
		return 0, false, false, err
	}
	readLen := st.blockSize
	if st.meta.HasSize {
		rem := st.meta.Size - st.offset
		if rem <= 0 {
			return 0, false, true, nil
		}
		if int64(readLen) > rem {
			readLen = int(rem)
		}
	}
	n, rErr := st.src.ReadAt(st.buf[:readLen], st.offset)
	if n == 0 && errors.Is(rErr, io.EOF) {
		return 0, false, true, nil
	}
	if rErr != nil && !errors.Is(rErr, io.EOF) {
		_ = SendCancel(w)
		return 0, false, false, rErr
	}
	if n == 0 {
		return 0, false, false, io.ErrNoProgress
	}
	isLast := errors.Is(rErr, io.EOF) || (st.meta.HasSize && st.offset+int64(n) >= st.meta.Size)
	return n, isLast, false, nil
}

func writeZDataHeaderChecked(ctx context.Context, stream *wireStream, w io.Writer, enc byte, offset int64) error {
	pos32, err := ValidateOffset32(offset)
	if err != nil {
		_ = SendCancel(w)
		return err
	}
	return stream.writeHeader(ctx, PositionHeader(enc, ZDATA, pos32))
}

func chooseSubpacketEnd(isLast bool, window, unacked uint32, caps peerCaps) (frameEnd byte, waitAck, needNewHdr bool) {
	if isLast {
		if window > 0 && unacked >= window {
			return ZCRCW, true, false
		}
		return ZCRCE, false, false
	}
	if window == 0 || unacked < window {
		return ZCRCG, false, false
	}
	if caps.canFDX && caps.canOVIO {
		return ZCRCQ, true, false
	}
	return ZCRCW, true, true
}

func maybeGrowBlockSize(st *fileSendState, cleanChunks int) int {
	if st.adaptive && cleanChunks >= 4 && st.blockSize < MaxBlockSize {
		st.blockSize = min(st.blockSize*2, MaxBlockSize)
		return 0
	}
	return cleanChunks
}

func (s *Sender) waitWindowAck(ctx context.Context, stream *wireStream, meta FileMeta, expectedOffset int64) (int64, bool, error) {
	for range s.opts.MaxRetries + 8 {
		hdr, err := stream.readHeader(ctx, s.opts.IdleTimeout)
		if err != nil {
			return expectedOffset, false, err
		}
		switch hdr.Type {
		case ZACK:
			if hdr.Position() == uint32(expectedOffset) {
				return expectedOffset, false, nil
			}
		case ZRPOS:
			if expectedOffset > math.MaxUint32 {
				return expectedOffset, false, fmt.Errorf("%w: cannot rewind via 32-bit ZRPOS beyond 4 GiB", ErrResumeOffsetOverflow)
			}
			pos := int64(hdr.Position())
			if meta.HasSize && pos > meta.Size {
				return expectedOffset, false, fmt.Errorf("%w: ZRPOS %d exceeds file size %d", ErrProtocol, pos, meta.Size)
			}
			return pos, true, nil
		case ZABORT, ZCAN, ZFERR:
			return expectedOffset, false, ErrAborted
		}
	}
	return expectedOffset, false, fmt.Errorf("%w: window ZACK not received", ErrProtocol)
}

func (s *Sender) sendZEOF(
	ctx context.Context,
	stream *wireStream,
	w io.Writer,
	meta FileMeta,
	offset int64,
	caps peerCaps,
) (bool, int64, *peerCaps, error) {
	if offset > math.MaxUint32 && (!meta.HasSize || offset != meta.Size) {
		_ = SendCancel(w)
		return false, 0, nil, fmt.Errorf("%w: cannot emit >4GiB ZEOF without matching ZFILE size", ErrResumeOffsetOverflow)
	}
	zeofHdr := PositionHeader(binEncoding(caps.useCRC32), ZEOF, uint32(offset))
	if err := stream.writeHeader(ctx, zeofHdr); err != nil {
		return false, 0, nil, err
	}

	retries := 0
	for unexpected := 0; unexpected <= s.opts.MaxRetries*2; {
		hdr, err := stream.readHeader(ctx, s.opts.IdleTimeout)
		if err != nil {
			if !errors.Is(err, ErrChecksum) {
				return false, 0, nil, err
			}
			if wErr := s.resendZEOF(ctx, stream, zeofHdr, &retries, err); wErr != nil {
				return false, 0, nil, wErr
			}
			continue
		}
		done, retryOff, resend, nextCaps, err := classifyZEOFReply(w, meta, offset, hdr)
		if err != nil || done || retryOff >= 0 {
			return done, retryOff, nextCaps, err
		}
		if resend {
			cause := fmt.Errorf("%w: ZEOF NAK retries exceeded", ErrProtocol)
			if wErr := s.resendZEOF(ctx, stream, zeofHdr, &retries, cause); wErr != nil {
				return false, 0, nil, wErr
			}
			continue
		}
		unexpected++
	}
	return false, 0, nil, fmt.Errorf("%w: too many unexpected frames after ZEOF", ErrProtocol)
}

func (s *Sender) resendZEOF(ctx context.Context, stream *wireStream, zeofHdr Header, retries *int, cause error) error {
	*retries++
	if *retries > s.opts.MaxRetries {
		return cause
	}
	return stream.writeHeader(ctx, zeofHdr)
}

func classifyZEOFReply(w io.Writer, meta FileMeta, offset int64, hdr Header) (done bool, retryOff int64, resend bool, nextCaps *peerCaps, err error) {
	switch hdr.Type {
	case ZRINIT:
		next := parsePeerCaps(hdr)
		return true, offset, false, &next, nil
	case ZRPOS:
		if offset > math.MaxUint32 {
			_ = SendCancel(w)
			return false, -1, false, nil, fmt.Errorf("%w: cannot retransmit via 32-bit ZRPOS past 4 GiB", ErrResumeOffsetOverflow)
		}
		pos := int64(hdr.Position())
		if meta.HasSize && pos > meta.Size {
			return false, -1, false, nil, fmt.Errorf("%w: ZRPOS %d exceeds file size %d", ErrProtocol, pos, meta.Size)
		}
		return false, pos, false, nil, nil
	case ZNAK:
		return false, -1, true, nil, nil
	case ZSKIP:
		return true, offset, false, nil, nil
	case ZABORT, ZCAN, ZFERR:
		return false, -1, false, nil, ErrAborted
	default:
		return false, -1, false, nil, nil
	}
}

func (s *Sender) finishSession(ctx context.Context, stream *wireStream) error {
	zfin := PositionHeader(ZHEX, ZFIN, 0)
	for range s.opts.MaxRetries + 1 {
		if err := stream.writeHeader(ctx, zfin); err != nil {
			return err
		}
		hdr, err := stream.readHeader(ctx, s.opts.IdleTimeout)
		if err != nil {
			if errors.Is(err, ErrChecksum) {
				continue
			}
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		switch hdr.Type {
		case ZFIN:
			return stream.writeAll(ctx, []byte("OO"))
		case ZABORT, ZCAN:
			return ErrAborted
		case ZNAK, ZRINIT, ZACK:
			continue
		}
	}
	return fmt.Errorf("%w: ZFIN not acknowledged", ErrProtocol)
}

func (s *Sender) effectiveWindow(caps peerCaps) uint32 {
	peerWin := uint32(caps.bufSize)
	switch {
	case peerWin > 0 && s.opts.WindowSize > 0:
		return min(peerWin, s.opts.WindowSize)
	case peerWin > 0:
		return peerWin
	case s.opts.WindowSize > 0:
		return s.opts.WindowSize
	default:
		// Bound in-flight streaming bytes with periodic ZCRCQ checkpoints so
		// Receiver bit-flip ZRPOS recovery and mid-file 5xCAN aborts succeed
		// cleanly on arbitrarily large files without background reader goroutines.
		return DefaultStreamCheckpointWindow
	}
}

func (s *Sender) initialBlockSize() int {
	if s.opts.BlockSize == 0 {
		return InitialBlockSize
	}
	return clampInt(int(s.opts.BlockSize), MinBlockSize, MaxBlockSize)
}

func (s *Sender) emitProgress(idx int, meta FileMeta, offset, resumedFrom int64) {
	if s.opts.OnProgress == nil {
		return
	}
	total := int64(-1)
	if meta.HasSize {
		total = meta.Size
	}
	s.opts.OnProgress(ProgressEvent{
		FileIndex:   idx,
		FileName:    meta.Name,
		Bytes:       offset,
		TotalBytes:  total,
		ResumedFrom: resumedFrom,
	})
}

func computeSourcePrefixCRC32(ctx context.Context, src SendSource, meta FileMeta, reqLen uint32) (uint32, error) {
	h := crc32.NewIEEE()
	buf := make([]byte, 32*1024)
	var offset int64
	unlimited := reqLen == 0
	limit := int64(reqLen)
	if unlimited && meta.HasSize {
		limit = meta.Size
		unlimited = false
	}
	for {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		toRead := len(buf)
		if !unlimited {
			rem := limit - offset
			if rem <= 0 {
				break
			}
			if int64(toRead) > rem {
				toRead = int(rem)
			}
		}
		n, err := src.ReadAt(buf[:toRead], offset)
		if n > 0 {
			_, _ = h.Write(buf[:n])
			offset += int64(n)
		}
		if errors.Is(err, io.EOF) || n == 0 {
			break
		}
		if err != nil {
			return 0, err
		}
	}
	return h.Sum32(), nil
}

func sumRemainingBytes(files []SendSource) uint64 {
	var total uint64
	for _, f := range files {
		m := f.Meta()
		if !m.HasSize || m.Size < 0 {
			return 0
		}
		add := uint64(m.Size)
		if total > math.MaxUint64-add {
			return math.MaxUint64
		}
		total += add
	}
	return total
}

func binEncoding(useCRC32 bool) byte {
	if useCRC32 {
		return ZBIN32
	}
	return ZBIN
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
