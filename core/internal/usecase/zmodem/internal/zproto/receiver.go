package zproto

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"time"

	"github.com/wentf9/xops-cli/core/ports"
)

// DecisionAction encodes the receiver's fail-closed policy decision for a ZFILE offer.
type DecisionAction uint8

const (
	// DecisionInvalid is the zero value and always fails closed.
	DecisionInvalid DecisionAction = iota
	// DecisionAccept accepts the file from offset 0.
	DecisionAccept
	// DecisionResume resumes the file from FileDecision.ResumeOffset.
	DecisionResume
	// DecisionSkip skips the offered file by sending ZSKIP.
	DecisionSkip
	// DecisionAbort aborts the entire batch transfer cleanly via SendCancel.
	DecisionAbort
)

// ReceiveSink receives decoded file data at explicit byte offsets.
type ReceiveSink interface {
	WriteAt(p []byte, off int64) (int, error)
}

// FileDecision instructs Receiver how to handle an offered file before any
// file bytes are written.
type FileDecision struct {
	Action          DecisionAction
	Sink            ReceiveSink
	ResumeOffset    int64          // Starting byte offset for DecisionResume
	VerifyResumeCRC bool           // If true, send ZCRC(ResumeOffset) before ZRPOS
	LocalPrefixCRC  uint32         // Expected IEEE CRC-32 of local [0..ResumeOffset)
	OnCRCMismatch   DecisionAction // Action when ZCRC mismatches: DecisionAccept, DecisionSkip, or DecisionAbort (default)
	FallbackSink    ReceiveSink    // Optional sink for OnCRCMismatch == DecisionAccept (defaults to Sink)
}

// ReceiverOptions configures a ZMODEM Receiver session.
type ReceiverOptions struct {
	Clock            ports.Clock
	EscapeCtrlChars  bool          // Advertise ESCCTL in ZRINIT
	UseCRC16Only     bool          // Omit CANFC32 in ZRINIT (CRC-16 fallback)
	BufSize          uint16        // Advertised buffer size in ZRINIT ZP0..ZP1 (0 = full streaming)
	HandshakeTimeout time.Duration // Default 30s
	RetryInterval    time.Duration // ZRINIT resend interval; default 3s
	IdleTimeout      time.Duration // Default 60s
	OOAbsorbTimeout  time.Duration // Bounded wait for trailing "OO" after ZFIN; default 2s
	MaxRetries       int           // Max CRC/NAK/ZRPOS recovery retries per phase; default 10
	MaxFiles         uint32        // Max files accepted per session; default 1024
	MaxFileSize      uint64        // Optional hard cap per file (0 = unlimited at wire layer)
	MaxSubpacketSize int           // Cap per subpacket (default MaxSubpacketBytes = 65536)
	OnFileOffer      func(ctx context.Context, meta FileMeta) (FileDecision, error)
	OnFileComplete   func(ctx context.Context, res FileResult) error
	OnProgress       func(ProgressEvent)
	OnUnconsumed     func([]byte) // Optional callback invoked before OnFileOffer and on return with unread buffered bytes
	WrapFileTransfer func(ctx context.Context, meta FileMeta, fn func(context.Context) error) error
}

// Receiver implements the ZMODEM file-receiving protocol state machine.
type Receiver struct {
	opts ReceiverOptions
}

// NewReceiver constructs a Receiver with normalized defaults.
func NewReceiver(opts ReceiverOptions) *Receiver {
	if opts.HandshakeTimeout <= 0 {
		opts.HandshakeTimeout = DefaultHandshakeTimeout
	}
	if opts.RetryInterval <= 0 {
		opts.RetryInterval = DefaultRetryInterval
	}
	if opts.IdleTimeout <= 0 {
		opts.IdleTimeout = DefaultIdleTimeout
	}
	if opts.OOAbsorbTimeout <= 0 {
		opts.OOAbsorbTimeout = DefaultOOAbsorbTimeout
	}
	if opts.MaxRetries <= 0 {
		opts.MaxRetries = DefaultMaxRetries
	}
	if opts.MaxFiles == 0 {
		opts.MaxFiles = DefaultMaxFiles
	}
	if opts.MaxSubpacketSize <= 0 || opts.MaxSubpacketSize > MaxSubpacketBytes {
		opts.MaxSubpacketSize = MaxSubpacketBytes
	}
	return &Receiver{opts: opts}
}

func (rx *Receiver) buildZRInit() Header {
	zf0 := CANFDX | CANOVIO
	if !rx.opts.UseCRC16Only {
		zf0 |= CANFC32
	}
	if rx.opts.EscapeCtrlChars {
		zf0 |= ESCCTL
	}
	return ZRInitHeader(rx.opts.BufSize, zf0, 0)
}

type rxSession struct {
	stream         *wireStream
	w              io.Writer
	clk            ports.Clock
	zrinit         Header
	handshakeStart time.Time
	gotFirstFrame  bool
	cancelSent     bool
	filesCount     uint32
	retries        int
	ctrlFrames     int
	results        []FileResult
}

func (st *rxSession) sendCancelOnce() {
	if !st.cancelSent {
		st.cancelSent = true
		_ = SendCancel(st.w)
	}
}

func (st *rxSession) failCancel(err error) error {
	if !isRemoteStopErr(err) {
		st.sendCancelOnce()
	}
	return err
}

func isRemoteStopErr(err error) bool {
	return errors.Is(err, ErrAborted) ||
		errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrClosedPipe) ||
		errors.Is(err, io.ErrUnexpectedEOF)
}

// Receive runs a complete ZMODEM receive session on (r, w) until ZFIN + "OO".
func (rx *Receiver) Receive(ctx context.Context, r io.Reader, w io.Writer) ([]FileResult, error) {
	if ctx == nil || r == nil || w == nil || rx.opts.OnFileOffer == nil {
		return nil, ErrInvalidConfig
	}

	clk := resolveClock(rx.opts.Clock)
	st := &rxSession{
		stream:         newWireStream(r, w, clk, rx.opts.EscapeCtrlChars),
		w:              w,
		clk:            clk,
		zrinit:         rx.buildZRInit(),
		handshakeStart: clk.Now(),
	}
	defer func() {
		rx.flushUnconsumed(st.stream)
	}()
	if err := st.stream.writeHeader(ctx, st.zrinit); err != nil {
		return nil, err
	}

	for {
		if err := ctx.Err(); err != nil {
			st.sendCancelOnce()
			return st.results, err
		}
		hdr, ok, err := rx.readSessionHeader(ctx, st)
		if err != nil {
			return st.results, err
		}
		if !ok {
			continue
		}
		done, err := rx.dispatchSessionHeader(ctx, st, hdr)
		if err != nil || done {
			return st.results, err
		}
	}
}

func (rx *Receiver) readSessionHeader(ctx context.Context, st *rxSession) (Header, bool, error) {
	timeout := rx.opts.IdleTimeout
	if !st.gotFirstFrame {
		rem := rx.opts.HandshakeTimeout - st.clk.Since(st.handshakeStart)
		if rem <= 0 {
			st.sendCancelOnce()
			return Header{}, false, ErrTimeout
		}
		timeout = min(rx.opts.RetryInterval, rem)
	}
	hdr, err := st.stream.readHeader(ctx, timeout)
	if err == nil {
		st.gotFirstFrame = true
		return hdr, true, nil
	}
	if errors.Is(err, ErrTimeout) && !st.gotFirstFrame {
		if st.clk.Since(st.handshakeStart) >= rx.opts.HandshakeTimeout {
			st.sendCancelOnce()
			return Header{}, false, ErrTimeout
		}
		return Header{}, false, st.stream.writeHeader(ctx, st.zrinit)
	}
	if errors.Is(err, ErrChecksum) {
		st.retries++
		if st.retries > rx.opts.MaxRetries {
			st.sendCancelOnce()
			return Header{}, false, err
		}
		if st.gotFirstFrame {
			return Header{}, false, st.stream.writeHeader(ctx, PositionHeader(ZHEX, ZNAK, 0))
		}
		return Header{}, false, st.stream.writeHeader(ctx, st.zrinit)
	}
	if errors.Is(err, ErrTimeout) || (ctx.Err() != nil && !isRemoteStopErr(err)) {
		st.sendCancelOnce()
	}
	return Header{}, false, err
}

func (rx *Receiver) dispatchSessionHeader(ctx context.Context, st *rxSession, hdr Header) (bool, error) {
	switch hdr.Type {
	case ZRQINIT, ZEOF:
		if err := rx.recordCtrlFrame(st, hdr.Type); err != nil {
			return false, err
		}
		return false, st.stream.writeHeader(ctx, st.zrinit)
	case ZSINIT:
		if err := rx.recordCtrlFrame(st, hdr.Type); err != nil {
			return false, err
		}
		return false, rx.handleZSInit(ctx, st, hdr)
	case ZFREECNT:
		if err := rx.recordCtrlFrame(st, hdr.Type); err != nil {
			return false, err
		}
		return false, st.stream.writeHeader(ctx, PositionHeader(ZHEX, ZACK, 0))
	case ZFILE:
		return false, rx.processZFileFrame(ctx, st, hdr)
	case ZFIN:
		if err := st.stream.writeHeader(ctx, PositionHeader(ZHEX, ZFIN, 0)); err != nil {
			return false, err
		}
		rx.absorbTrailingOO(ctx, st.stream)
		return true, nil
	case ZABORT, ZCAN:
		return false, ErrAborted
	case ZNAK:
		return false, rx.retrySessionHeader(ctx, st, fmt.Errorf("%w: exceeded max ZNAK retries", ErrProtocol))
	default:
		st.retries++
		if st.retries > rx.opts.MaxRetries {
			st.sendCancelOnce()
			return false, fmt.Errorf("%w: unexpected frame %s", ErrProtocol, hdr.Type)
		}
		return false, nil
	}
}

func (rx *Receiver) recordCtrlFrame(st *rxSession, typ FrameType) error {
	st.ctrlFrames++
	if st.ctrlFrames > rx.opts.MaxRetries*2+4 {
		st.sendCancelOnce()
		return fmt.Errorf("%w: exceeded max control frames (%s)", ErrProtocol, typ)
	}
	return nil
}

func (rx *Receiver) retrySessionHeader(ctx context.Context, st *rxSession, cause error) error {
	st.retries++
	if st.retries > rx.opts.MaxRetries {
		st.sendCancelOnce()
		return cause
	}
	return st.stream.writeHeader(ctx, st.zrinit)
}

func (rx *Receiver) handleZSInit(ctx context.Context, st *rxSession, hdr Header) error {
	useCRC32 := hdr.Encoding == ZBIN32
	if _, _, err := st.stream.readSubpacket(ctx, useCRC32, MaxZSInitPayloadBytes, rx.opts.IdleTimeout); err != nil {
		if errors.Is(err, ErrChecksum) {
			st.retries++
			if st.retries > rx.opts.MaxRetries {
				st.sendCancelOnce()
				return err
			}
			return st.stream.writeHeader(ctx, PositionHeader(ZHEX, ZNAK, 0))
		}
		if !isRemoteStopErr(err) {
			st.sendCancelOnce()
		}
		return err
	}
	if hdr.ZF0()&TESCCTL != 0 {
		st.stream.escapeCtrl = true
	}
	return st.stream.writeHeader(ctx, PositionHeader(ZHEX, ZACK, 0))
}

func (rx *Receiver) processZFileFrame(ctx context.Context, st *rxSession, hdr Header) error {
	res, handled, err := rx.handleZFile(ctx, st, hdr, int(st.filesCount))
	if err != nil || !handled {
		return err
	}
	st.retries = 0
	st.ctrlFrames = 0
	st.results = append(st.results, res)
	if res.Skipped {
		// Per ZMODEM spec & GNU lrzsz 0.12.20, ZSKIP solicits the next ZFILE/ZFIN
		// directly and must not be followed by a spurious ZRINIT.
		return nil
	}
	return st.stream.writeHeader(ctx, st.zrinit)
}

func (rx *Receiver) flushUnconsumed(stream *wireStream) {
	if rx.opts.OnUnconsumed == nil || stream == nil {
		return
	}
	if rem := stream.takeUnconsumed(); len(rem) > 0 {
		rx.opts.OnUnconsumed(rem)
	}
}

func (rx *Receiver) handleZFile(
	ctx context.Context,
	st *rxSession,
	hdr Header,
	fileIdx int,
) (FileResult, bool, error) {
	meta, retryZFile, err := rx.readZFileMeta(ctx, st, hdr)
	if err != nil || retryZFile {
		return FileResult{}, false, err
	}

	rx.flushUnconsumed(st.stream)
	dec, err := rx.opts.OnFileOffer(ctx, meta)
	if err != nil {
		if !isRemoteStopErr(err) {
			st.sendCancelOnce()
		}
		return FileResult{}, false, err
	}

	if dec.Action != DecisionAccept && dec.Action != DecisionResume {
		_, _, skipped, rErr := rx.resolveFileDecision(ctx, st, dec)
		if rErr != nil {
			return FileResult{}, false, rErr
		}
		return FileResult{Meta: meta, Skipped: skipped}, true, nil
	}

	var res FileResult
	runTransfer := func(txCtx context.Context) error {
		var tErr error
		res, tErr = rx.executeZFileTransfer(txCtx, st, fileIdx, meta, dec)
		return tErr
	}
	if rx.opts.WrapFileTransfer != nil {
		if wErr := rx.opts.WrapFileTransfer(ctx, meta, runTransfer); wErr != nil {
			return FileResult{}, false, wErr
		}
		return res, true, nil
	}
	if tErr := runTransfer(ctx); tErr != nil {
		return FileResult{}, false, tErr
	}
	return res, true, nil
}

func (rx *Receiver) executeZFileTransfer(
	txCtx context.Context,
	st *rxSession,
	fileIdx int,
	meta FileMeta,
	dec FileDecision,
) (FileResult, error) {
	sink, startOffset, skipped, rErr := rx.resolveFileDecision(txCtx, st, dec)
	if rErr != nil {
		if txCtx.Err() != nil && !isRemoteStopErr(rErr) {
			st.sendCancelOnce()
		}
		return FileResult{}, rErr
	}
	if skipped {
		return FileResult{Meta: meta, Skipped: true}, nil
	}
	fRes, dErr := rx.receiveFileData(txCtx, st, fileIdx, meta, sink, startOffset)
	if dErr != nil {
		if txCtx.Err() != nil && !isRemoteStopErr(dErr) {
			st.sendCancelOnce()
		}
		return FileResult{}, dErr
	}
	if rx.opts.OnFileComplete != nil {
		if cErr := rx.opts.OnFileComplete(txCtx, fRes); cErr != nil {
			st.sendCancelOnce()
			return FileResult{}, cErr
		}
	}
	return fRes, nil
}

func (rx *Receiver) readZFileMeta(
	ctx context.Context,
	st *rxSession,
	hdr Header,
) (FileMeta, bool, error) {
	payload, _, err := st.stream.readSubpacket(ctx, hdr.Encoding == ZBIN32, MaxZFilePayloadBytes, rx.opts.IdleTimeout)
	if err != nil {
		if errors.Is(err, ErrChecksum) {
			st.retries++
			if st.retries > rx.opts.MaxRetries {
				st.sendCancelOnce()
				return FileMeta{}, false, err
			}
			return FileMeta{}, true, st.stream.writeHeader(ctx, PositionHeader(ZHEX, ZNAK, 0))
		}
		if !isRemoteStopErr(err) {
			st.sendCancelOnce()
		}
		return FileMeta{}, false, err
	}
	if st.filesCount >= rx.opts.MaxFiles {
		st.sendCancelOnce()
		return FileMeta{}, false, fmt.Errorf("%w: file count exceeds max %d", ErrLimitExceeded, rx.opts.MaxFiles)
	}
	st.filesCount++

	meta, err := ParseZFilePayload(payload)
	if err != nil {
		st.sendCancelOnce()
		return FileMeta{}, false, err
	}
	if rx.opts.MaxFileSize > 0 && meta.HasSize && uint64(meta.Size) > rx.opts.MaxFileSize {
		st.sendCancelOnce()
		return FileMeta{}, false, fmt.Errorf("%w: declared file size %d exceeds max %d", ErrLimitExceeded, meta.Size, rx.opts.MaxFileSize)
	}
	return meta, false, nil
}

func (rx *Receiver) resolveFileDecision(
	ctx context.Context,
	st *rxSession,
	dec FileDecision,
) (ReceiveSink, int64, bool, error) {
	switch dec.Action {
	case DecisionSkip:
		return nil, 0, true, st.stream.writeHeader(ctx, PositionHeader(ZHEX, ZSKIP, 0))
	case DecisionAbort:
		st.sendCancelOnce()
		return nil, 0, false, ErrAborted
	case DecisionAccept:
		if dec.Sink == nil {
			st.sendCancelOnce()
			return nil, 0, false, fmt.Errorf("%w: nil sink for DecisionAccept", ErrInvalidConfig)
		}
		return dec.Sink, 0, false, nil
	case DecisionResume:
		return rx.resolveResumeDecision(ctx, st, dec)
	default:
		st.sendCancelOnce()
		return nil, 0, false, fmt.Errorf("%w: invalid FileDecision action %d", ErrInvalidConfig, dec.Action)
	}
}

func (rx *Receiver) resolveResumeDecision(
	ctx context.Context,
	st *rxSession,
	dec FileDecision,
) (ReceiveSink, int64, bool, error) {
	if dec.Sink == nil {
		st.sendCancelOnce()
		return nil, 0, false, fmt.Errorf("%w: nil sink for DecisionResume", ErrInvalidConfig)
	}
	pos32, err := ValidateOffset32(dec.ResumeOffset)
	if err != nil {
		st.sendCancelOnce()
		return nil, 0, false, err
	}
	if pos32 == 0 || !dec.VerifyResumeCRC {
		return dec.Sink, dec.ResumeOffset, false, nil
	}
	matched, err := rx.verifyResumeCRC(ctx, st.stream, pos32, dec.LocalPrefixCRC)
	if err != nil {
		if !isRemoteStopErr(err) {
			st.sendCancelOnce()
		}
		return nil, 0, false, err
	}
	if matched {
		return dec.Sink, dec.ResumeOffset, false, nil
	}
	return rx.handleResumeCRCMismatch(ctx, st, dec)
}

func (rx *Receiver) handleResumeCRCMismatch(
	ctx context.Context,
	st *rxSession,
	dec FileDecision,
) (ReceiveSink, int64, bool, error) {
	switch dec.OnCRCMismatch {
	case DecisionAccept:
		sink := dec.Sink
		if dec.FallbackSink != nil {
			sink = dec.FallbackSink
		}
		return sink, 0, false, nil
	case DecisionSkip:
		return nil, 0, true, st.stream.writeHeader(ctx, PositionHeader(ZHEX, ZSKIP, 0))
	default:
		st.sendCancelOnce()
		return nil, 0, false, fmt.Errorf("%w: resume prefix CRC-32 mismatch", ErrChecksum)
	}
}

func (rx *Receiver) verifyResumeCRC(ctx context.Context, stream *wireStream, prefixLen, localCRC uint32) (bool, error) {
	req := PositionHeader(ZHEX, ZCRC, prefixLen)
	if err := stream.writeHeader(ctx, req); err != nil {
		return false, err
	}
	for range rx.opts.MaxRetries + 1 {
		hdr, err := stream.readHeader(ctx, rx.opts.IdleTimeout)
		if err != nil {
			if errors.Is(err, ErrChecksum) {
				if wErr := stream.writeHeader(ctx, req); wErr != nil {
					return false, wErr
				}
				continue
			}
			return false, err
		}
		switch hdr.Type {
		case ZCRC:
			return hdr.Position() == localCRC, nil
		case ZNAK:
			if wErr := stream.writeHeader(ctx, req); wErr != nil {
				return false, wErr
			}
		case ZABORT, ZCAN, ZFERR:
			return false, ErrAborted
		}
	}
	return false, fmt.Errorf("%w: ZCRC verification retries exceeded", ErrProtocol)
}

type rxFileState struct {
	fileIdx        int
	meta           FileMeta
	sink           ReceiveSink
	offset         int64
	resumedFrom    int64
	retries        int
	recovering     bool
	recoveryNoise  int
	lastProgressAt time.Time
}

func (rx *Receiver) fileReadTimeout(sess *rxSession, st *rxFileState) (time.Duration, bool) {
	remIdle := rx.opts.IdleTimeout - sess.clk.Since(st.lastProgressAt)
	if remIdle <= 0 {
		return 0, false
	}
	step := min(rx.opts.RetryInterval, remIdle)
	if half := rx.opts.IdleTimeout / 2; half > 0 && half < step {
		step = half
	}
	return step, true
}

func (rx *Receiver) receiveFileData(ctx context.Context, sess *rxSession, fileIdx int, meta FileMeta, sink ReceiveSink, startOffset int64) (FileResult, error) {
	st := &rxFileState{
		fileIdx: fileIdx, meta: meta, sink: sink,
		offset: startOffset, resumedFrom: startOffset, lastProgressAt: sess.clk.Now(),
	}
	if err := sendZRPosChecked(ctx, sess, st.offset); err != nil {
		return FileResult{}, err
	}

	for {
		if err := ctx.Err(); err != nil {
			return FileResult{}, sess.failCancel(err)
		}
		readTimeout, ok := rx.fileReadTimeout(sess, st)
		if !ok {
			return FileResult{}, sess.failCancel(ErrTimeout)
		}
		maxGarbage := MaxHeaderGarbageBytes
		if st.recovering {
			maxGarbage = MaxRecoveryHeaderGarbageBytes
		}
		hdr, err := sess.stream.readHeaderWithLimit(ctx, readTimeout, maxGarbage)
		if err != nil {
			if err := rx.handleFileHeaderReadErr(ctx, sess, st, err); err != nil {
				return FileResult{}, err
			}
			continue
		}
		res, done, err := rx.dispatchFileHeader(ctx, sess, st, hdr)
		if err != nil || done {
			return res, err
		}
	}
}

func sendZRPosChecked(ctx context.Context, sess *rxSession, offset int64) error {
	pos32, err := ValidateOffset32(offset)
	if err != nil {
		return sess.failCancel(err)
	}
	return sess.stream.writeHeader(ctx, PositionHeader(ZHEX, ZRPOS, pos32))
}

func (rx *Receiver) retryTimeoutOrFail(ctx context.Context, sess *rxSession, st *rxFileState, err error) error {
	if sess.clk.Since(st.lastProgressAt) >= rx.opts.IdleTimeout {
		return sess.failCancel(err)
	}
	return rx.retryZRPos(ctx, sess, st, err)
}

func (rx *Receiver) handleFileHeaderReadErr(ctx context.Context, sess *rxSession, st *rxFileState, err error) error {
	if ctx.Err() != nil {
		return sess.failCancel(err)
	}
	if errors.Is(err, ErrTimeout) {
		return rx.retryTimeoutOrFail(ctx, sess, st, err)
	}
	if errors.Is(err, ErrChecksum) {
		// During post-ZRPOS recovery, ESCCTL payload bytes (*\x01/*\x02/*\x03) match
		// ZPAD+ZDLE+ZBIN/ZHEX/ZBIN32 inside discarded in-flight subpackets. Absorb
		// bounded false-header CRC hits instead of amplifying a ZRPOS storm.
		if st.recovering && st.recoveryNoise < MaxRecoveryNoiseFrames {
			st.recoveryNoise++
			return nil
		}
		return rx.retryZRPos(ctx, sess, st, err)
	}
	return sess.failCancel(err)
}

func (rx *Receiver) retryZRPos(ctx context.Context, sess *rxSession, st *rxFileState, cause error) error {
	st.retries++
	st.recovering = true
	st.recoveryNoise = 0
	if st.retries > rx.opts.MaxRetries {
		sess.sendCancelOnce()
		return cause
	}
	return sendZRPosChecked(ctx, sess, st.offset)
}

func (rx *Receiver) dispatchFileHeader(
	ctx context.Context,
	sess *rxSession,
	st *rxFileState,
	hdr Header,
) (FileResult, bool, error) {
	switch hdr.Type {
	case ZDATA:
		return FileResult{}, false, rx.handleZDataHeader(ctx, sess, st, hdr)
	case ZEOF:
		return rx.handleZEOFHeader(ctx, sess, st, hdr)
	case ZFILE, ZNAK:
		cause := fmt.Errorf("%w: unexpected %s retries exceeded during data", ErrProtocol, hdr.Type)
		return FileResult{}, false, rx.retryZRPos(ctx, sess, st, cause)
	case ZABORT, ZCAN, ZFERR:
		return FileResult{}, false, ErrAborted
	default:
		st.retries++
		if st.retries > rx.opts.MaxRetries {
			sess.sendCancelOnce()
			return FileResult{}, false, fmt.Errorf("%w: unexpected frame %s during file transfer", ErrProtocol, hdr.Type)
		}
		return FileResult{}, false, nil
	}
}

func (rx *Receiver) handleZDataHeader(ctx context.Context, sess *rxSession, st *rxFileState, hdr Header) error {
	if st.offset > math.MaxUint32 || int64(hdr.Position()) != st.offset {
		if st.recovering && st.offset <= math.MaxUint32 && st.recoveryNoise < MaxRecoveryNoiseFrames {
			st.recoveryNoise++
			return nil
		}
		cause := fmt.Errorf("%w: ZDATA offset mismatch (got %d, want %d)", ErrProtocol, hdr.Position(), st.offset)
		return rx.retryZRPos(ctx, sess, st, cause)
	}
	prevOffset := st.offset
	repositionCause, err := rx.readZDataSubpackets(ctx, sess, st, hdr.Encoding == ZBIN32)
	if err != nil {
		return err
	}
	if st.offset > prevOffset {
		st.retries = 0
		st.recovering = false
		st.recoveryNoise = 0
		st.lastProgressAt = sess.clk.Now()
	}
	if repositionCause != nil {
		if errors.Is(repositionCause, ErrTimeout) {
			return rx.retryTimeoutOrFail(ctx, sess, st, repositionCause)
		}
		return rx.retryZRPos(ctx, sess, st, repositionCause)
	}
	return nil
}

func (rx *Receiver) handleZEOFHeader(
	ctx context.Context,
	sess *rxSession,
	st *rxFileState,
	hdr Header,
) (FileResult, bool, error) {
	eofErr := VerifyEOFOffset(st.offset, st.meta, hdr.Position())
	if eofErr == nil {
		return FileResult{
			Meta:        st.meta,
			Bytes:       st.offset - st.resumedFrom,
			TotalOffset: st.offset,
			ResumedFrom: st.resumedFrom,
		}, true, nil
	}
	if errors.Is(eofErr, ErrResumeOffsetOverflow) {
		sess.sendCancelOnce()
		return FileResult{}, false, eofErr
	}
	return FileResult{}, false, rx.retryZRPos(ctx, sess, st, eofErr)
}

func (rx *Receiver) readZDataSubpackets(ctx context.Context, sess *rxSession, st *rxFileState, useCRC32 bool) (repositionCause, fatalErr error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, sess.failCancel(err)
		}
		readTimeout, ok := rx.fileReadTimeout(sess, st)
		if !ok {
			return nil, sess.failCancel(ErrTimeout)
		}
		data, frameEnd, err := sess.stream.readSubpacket(ctx, useCRC32, rx.opts.MaxSubpacketSize, readTimeout)
		if err != nil {
			return handleSubpacketReadErr(ctx, sess, err)
		}
		if err := rx.writeSubpacketData(sess, st, data); err != nil {
			return nil, err
		}
		st.lastProgressAt = sess.clk.Now()
		cont, err := handleSubpacketFrameEnd(ctx, sess.stream, frameEnd, st.offset)
		if err != nil || !cont {
			return nil, err
		}
	}
}

func handleSubpacketReadErr(ctx context.Context, sess *rxSession, err error) (repositionCause, fatalErr error) {
	if errors.Is(err, ErrAborted) {
		return nil, ErrAborted
	}
	if ctx.Err() == nil && (errors.Is(err, ErrChecksum) || errors.Is(err, ErrProtocol) || errors.Is(err, ErrTimeout)) {
		return err, nil
	}
	return nil, sess.failCancel(err)
}

func (rx *Receiver) writeSubpacketData(sess *rxSession, st *rxFileState, data []byte) error {
	if len(data) == 0 {
		return nil
	}
	if int64(len(data)) > math.MaxInt64-st.offset {
		sess.sendCancelOnce()
		return fmt.Errorf("%w: file offset int64 overflow", ErrLimitExceeded)
	}
	nextOffset := st.offset + int64(len(data))
	if rx.opts.MaxFileSize > 0 && uint64(nextOffset) > rx.opts.MaxFileSize {
		sess.sendCancelOnce()
		return fmt.Errorf("%w: received bytes %d exceed max %d", ErrLimitExceeded, nextOffset, rx.opts.MaxFileSize)
	}
	n, wErr := st.sink.WriteAt(data, st.offset)
	if wErr != nil {
		sess.sendCancelOnce()
		return wErr
	}
	if n != len(data) {
		sess.sendCancelOnce()
		return io.ErrShortWrite
	}
	st.offset = nextOffset
	rx.emitProgress(st.fileIdx, st.meta, st.offset, st.resumedFrom)
	return nil
}

func handleSubpacketFrameEnd(ctx context.Context, stream *wireStream, frameEnd byte, offset int64) (bool, error) {
	switch frameEnd {
	case ZCRCG:
		return true, nil
	case ZCRCE:
		return false, nil
	case ZCRCQ:
		return true, stream.writeHeader(ctx, PositionHeader(ZHEX, ZACK, uint32(offset)))
	case ZCRCW:
		return false, stream.writeHeader(ctx, PositionHeader(ZHEX, ZACK, uint32(offset)))
	default:
		return false, fmt.Errorf("%w: unknown subpacket end 0x%02x", ErrProtocol, frameEnd)
	}
}

func (rx *Receiver) absorbTrailingOO(ctx context.Context, stream *wireStream) {
	deadline := stream.clk.Now().Add(rx.opts.OOAbsorbTimeout)
	for range 4 {
		b, err := stream.readByteDeadline(ctx, true, deadline)
		if err != nil {
			return
		}
		if b == CR || b == CR8 || b == LF || b == LF8 || b == XON {
			continue
		}
		stream.unreadByte(b)
		break
	}
	for range 2 {
		b, err := stream.readByteDeadline(ctx, true, deadline)
		if err != nil {
			return
		}
		if b != 'O' {
			stream.unreadByte(b)
			return
		}
	}
}

func (rx *Receiver) emitProgress(idx int, meta FileMeta, offset, resumedFrom int64) {
	if rx.opts.OnProgress == nil {
		return
	}
	total := int64(-1)
	if meta.HasSize {
		total = meta.Size
	}
	rx.opts.OnProgress(ProgressEvent{
		FileIndex:   idx,
		FileName:    meta.Name,
		Bytes:       offset,
		TotalBytes:  total,
		ResumedFrom: resumedFrom,
	})
}
