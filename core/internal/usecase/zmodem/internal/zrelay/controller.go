package zrelay

import (
	"cmp"
	"context"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wentf9/xops-cli/core/conc"
	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	domzmodem "github.com/wentf9/xops-cli/core/domain/zmodem"
	"github.com/wentf9/xops-cli/core/internal/usecase/zmodem/internal/zproto"
	"github.com/wentf9/xops-cli/core/ports"
)

const (
	defaultPostCancelDrainTimeout = 50 * time.Millisecond
	normalStreamChCap             = 8
	maxPostCancelNoiseBytes       = 4096
	ctrlCByte                     = 0x03
	ctrlXByte                     = 0x18
)

// Controller orchestrates the three-stage single-ownership inline interactive
// SSH ZMODEM relay loop (NormalRelay <-> PickOrConfirm <-> ActiveTransfer).
type Controller struct {
	cfg ControllerConfig
}

// NewController validates cfg and returns a session-scoped inline ZMODEM Controller.
func NewController(cfg ControllerConfig) (*Controller, error) {
	if !cfg.Config.IsValid() {
		return nil, domzmodem.ErrInvalidConfig
	}
	if cfg.Backend == nil {
		return nil, domi18n.EF(domzmodem.ErrInvalidConfig, domi18n.KeyCommonMissingDep, domi18n.Str("component", "zrelay.Backend"))
	}
	if cfg.Clock == nil {
		cfg.Clock = stdClock{}
	}
	if cfg.SniffTimeout <= 0 {
		cfg.SniffTimeout = zproto.DefaultSniffTimeout
	}
	if cfg.ProgressInterval <= 0 {
		cfg.ProgressInterval = defaultProgressInterval
	}
	if cfg.PostCancelDrainTimeout <= 0 {
		cfg.PostCancelDrainTimeout = defaultPostCancelDrainTimeout
	}
	return &Controller{cfg: cfg}, nil
}

type sessionState struct {
	ctrl           *Controller
	tr             Transport
	sessCtx        context.Context
	sessNursery    *conc.Nursery
	auditCtx       context.Context
	started        bool
	remoteIn       io.WriteCloser
	remoteReader   *BufferedContextReader
	detector       *zproto.Detector
	stderrRouter   stderrRouter
	stderrDone     chan struct{}
	pendingNotice  string
	abortOnce      sync.Once
	sessionAborted atomic.Bool
}

func (st *sessionState) abortSession() {
	st.abortOnce.Do(func() {
		st.sessionAborted.Store(true)
		if st.remoteReader != nil {
			st.remoteReader.Stop()
		}
		if st.tr.Abort != nil {
			st.tr.Abort()
		}
	})
}

func (st *sessionState) notifyPhase(phase string) {
	if st.ctrl.cfg.Hooks != nil && st.ctrl.cfg.Hooks.OnPhaseEnter != nil {
		st.ctrl.cfg.Hooks.OnPhaseEnter(phase)
	}
}

// Run executes the interactive SSH session with transparent inline ZMODEM
// detection and three-stage phase handover. When no ZMODEM trigger is observed,
// TermPort.WithRawTerminal is entered exactly once.
func (c *Controller) Run(ctx context.Context, tr Transport) error {
	if ctx == nil {
		return ports.ErrNilContext
	}
	if tr.TermPort == nil || tr.StartSession == nil || tr.RelayNormal == nil {
		return domi18n.EF(domzmodem.ErrInvalidConfig, domi18n.KeyCommonMissingDep, domi18n.Str("component", "zrelay.Transport"))
	}
	auditCtx := c.cfg.AuditBaseCtx
	if auditCtx == nil {
		auditCtx = ctx
	}
	var loopErr error
	scopeErr := conc.RunScoped(ctx, func(sessCtx context.Context, n *conc.Nursery) error {
		st := &sessionState{
			ctrl:        c,
			tr:          tr,
			sessCtx:     sessCtx,
			sessNursery: n,
			auditCtx:    auditCtx,
			detector: zproto.NewDetector(zproto.DetectorOptions{
				Clock:        c.cfg.Clock,
				SniffTimeout: c.cfg.SniffTimeout,
			}),
		}
		stopAbort := context.AfterFunc(sessCtx, st.abortSession)
		defer func() {
			stopAbort()
			if st.remoteReader != nil {
				st.remoteReader.Stop()
			}
		}()
		loopErr = st.runPhaseLoop()
		if loopErr != nil || ctx.Err() != nil {
			st.abortSession()
		}
		return nil
	})
	return cmp.Or(loopErr, scopeErr)
}

func (st *sessionState) runPhaseLoop() error {
	for {
		if err := st.sessCtx.Err(); err != nil {
			return err
		}
		det, eof, err := st.runNormalRelayPhase()
		if err != nil {
			return err
		}
		if eof || det.Trigger == zproto.TriggerNone {
			return nil
		}
		var phaseEOF bool
		switch det.Trigger {
		case zproto.TriggerUpload:
			phaseEOF, err = st.handleUploadTrigger(det.Header)
		case zproto.TriggerDownload:
			phaseEOF, err = st.handleDownloadTrigger()
		}
		if err != nil {
			return err
		}
		if phaseEOF {
			st.flushPendingStderrOnEOF()
			return nil
		}
	}
}

func (st *sessionState) runNormalRelayPhase() (det zproto.Detection, remoteEOF bool, retErr error) {
	st.notifyPhase("normal_raw")
	var (
		triggered   atomic.Bool
		capturedDet zproto.Detection
		pumpEOF     atomic.Bool
	)
	rawErr := st.tr.TermPort.WithRawTerminal(st.sessCtx, func(term ports.TerminalHandle) error {
		if !st.started {
			if err := st.startUnderlyingSession(term); err != nil {
				return err
			}
		}
		if st.pendingNotice != "" {
			_, _ = io.WriteString(term, st.pendingNotice)
			st.pendingNotice = ""
		}
		return st.runNormalRelayInsideRaw(term, &triggered, &capturedDet, &pumpEOF)
	})
	if triggered.Load() {
		st.notifyPhase("handover_exit_raw")
		return capturedDet, false, nil
	}
	return zproto.Detection{}, pumpEOF.Load(), rawErr
}

func (st *sessionState) startUnderlyingSession(term ports.TerminalHandle) error {
	remoteIn, remoteOut, remoteErr, err := st.tr.StartSession(st.sessCtx, term)
	if err != nil {
		return err
	}
	st.remoteIn = remoteIn
	st.remoteReader = NewBufferedContextReader(remoteOut)
	if st.ctrl.cfg.Hooks != nil && st.ctrl.cfg.Hooks.OnReaderCreated != nil {
		st.ctrl.cfg.Hooks.OnReaderCreated(st.remoteReader)
	}
	if err := st.remoteReader.StartPump(st.sessNursery); err != nil {
		st.abortSession()
		return err
	}
	if remoteErr != nil {
		if err := st.startStderrPump(remoteErr); err != nil {
			st.abortSession()
			return err
		}
	}
	st.started = true
	return nil
}

func (st *sessionState) startStderrPump(remoteErr io.Reader) error {
	done := make(chan struct{})
	st.stderrDone = done
	return st.sessNursery.Go(func(pCtx context.Context) error {
		defer close(done)
		buf := make([]byte, 4096)
		for {
			n, err := remoteErr.Read(buf)
			if n > 0 {
				chunk := buf[:n]
				if st.tr.EmitStderr != nil {
					st.tr.EmitStderr(pCtx, chunk)
				}
				if st.tr.StderrDst != nil {
					_, _ = st.tr.StderrDst.Write(chunk)
				} else {
					st.stderrRouter.Write(pCtx, chunk)
				}
			}
			if err != nil {
				return nil
			}
		}
	})
}

func (st *sessionState) waitStderrDone(ctx context.Context) {
	if st.stderrDone == nil {
		return
	}
	select {
	case <-st.stderrDone:
	case <-ctx.Done():
	}
}

func (st *sessionState) flushPendingStderrOnEOF() {
	if st.stderrDone != nil {
		st.waitStderrDone(st.sessCtx)
	}
	if st.tr.StderrDst != nil || st.sessCtx.Err() != nil {
		return
	}
	pending := st.stderrRouter.DrainPending()
	if len(pending) == 0 {
		return
	}
	_ = st.tr.TermPort.WithRawTerminal(st.sessCtx, func(term ports.TerminalHandle) error {
		_, _ = term.Write(pending)
		return nil
	})
}

func (st *sessionState) runNormalRelayInsideRaw(
	term ports.TerminalHandle,
	triggered *atomic.Bool,
	capturedDet *zproto.Detection,
	pumpEOF *atomic.Bool,
) error {
	phaseCtx, cancelPhase := context.WithCancel(st.sessCtx)
	defer cancelPhase()

	normalOut := newChunkStream()
	if pendingErr := st.stderrRouter.Bind(normalOut); len(pendingErr) > 0 {
		_, _ = term.Write(pendingErr)
	}
	defer st.stderrRouter.Unbind(normalOut)

	var pumpErr, relayErr error
	onAbort := func() {
		st.stderrRouter.Unbind(normalOut)
		normalOut.Abort()
		st.abortSession()
		cancelPhase()
	}

	runErr := conc.RunWait(phaseCtx, func(wCtx context.Context, n *conc.Nursery) error {
		if err := n.Go(func(pCtx context.Context) error {
			pumpErr = st.pumpDetectorToNormalOut(pCtx, normalOut, triggered, capturedDet, pumpEOF, cancelPhase)
			return pumpErr
		}); err != nil {
			onAbort()
			return err
		}
		relayErr = st.tr.RelayNormal(wCtx, term, st.remoteIn, normalOut, triggered.Load, onAbort)
		if !triggered.Load() && (relayErr != nil || st.sessCtx.Err() != nil) {
			onAbort()
		}
		return relayErr
	})

	if triggered.Load() {
		if rem := normalOut.DrainRemaining(); len(rem) > 0 {
			_, _ = term.Write(rem)
		}
		return nil
	}
	if pumpEOF.Load() && st.sessCtx.Err() == nil {
		if rem := st.stderrRouter.DrainPending(); len(rem) > 0 {
			_, _ = term.Write(rem)
		}
	}
	return cmp.Or(pumpErr, relayErr, runErr)
}

func (st *sessionState) pumpDetectorToNormalOut(
	ctx context.Context,
	normalOut *chunkStream,
	triggered *atomic.Bool,
	capturedDet *zproto.Detection,
	pumpEOF *atomic.Bool,
	cancelPhase context.CancelFunc,
) error {
	defer func() {
		st.stderrRouter.Unbind(normalOut)
		normalOut.Close()
	}()
	buf := make([]byte, 4096)
	for {
		if err := st.flushExpiredSniff(ctx, normalOut); err != nil {
			return err
		}
		n, timedOut, rErr := st.readForDetector(ctx, buf)
		if timedOut {
			continue
		}
		if n > 0 {
			det := st.detector.Feed(buf[:n])
			if err := st.emitPassthrough(ctx, normalOut, det.Passthrough); err != nil {
				return err
			}
			if det.Trigger != zproto.TriggerNone {
				if len(det.Remainder) > 0 {
					st.remoteReader.Unread(det.Remainder)
				}
				*capturedDet = det
				triggered.Store(true)
				st.stderrRouter.Unbind(normalOut)
				normalOut.Close()
				cancelPhase()
				return nil
			}
		}
		if rErr != nil {
			return st.handleDetectorReadEnd(ctx, normalOut, rErr, pumpEOF)
		}
	}
}

func (st *sessionState) flushExpiredSniff(ctx context.Context, normalOut *chunkStream) error {
	if flushed := st.detector.FlushExpired(); len(flushed) > 0 {
		return st.emitPassthrough(ctx, normalOut, flushed)
	}
	return nil
}

func (st *sessionState) readForDetector(ctx context.Context, buf []byte) (int, bool, error) {
	if deadline, sniffing := st.detector.SniffDeadline(); sniffing {
		wait := deadline.Sub(nowFromClock(st.ctrl.cfg.Clock))
		if wait <= 0 {
			return 0, true, nil
		}
		return st.remoteReader.ReadContextTimeout(ctx, st.ctrl.cfg.Clock, wait, buf)
	}
	n, err := st.remoteReader.ReadContext(ctx, buf)
	return n, false, err
}

func (st *sessionState) emitPassthrough(ctx context.Context, normalOut *chunkStream, data []byte) error {
	if len(data) == 0 {
		return nil
	}
	if st.tr.EmitStdout != nil {
		st.tr.EmitStdout(ctx, data)
	}
	return normalOut.Push(ctx, data)
}

func (st *sessionState) handleDetectorReadEnd(
	ctx context.Context,
	normalOut *chunkStream,
	rErr error,
	pumpEOF *atomic.Bool,
) error {
	if flushed := st.detector.Flush(); len(flushed) > 0 {
		_ = st.emitPassthrough(ctx, normalOut, flushed)
	}
	if ctx.Err() != nil {
		return nil
	}
	if isRemoteEOF(rErr) {
		pumpEOF.Store(true)
		st.waitStderrDone(ctx)
		return nil
	}
	return rErr
}

// runRawTransferPhase enters WithRawTerminal and executes term.Relay synchronously
// on the main goroutine (watching Ctrl+C/Ctrl+X and ResizeEvents while rendering
// progress chunks) while fn runs the ZMODEM data engine in a scoped child task.
//
//xops:syncclosure
func (st *sessionState) runRawTransferPhase(
	dir domzmodem.Direction,
	userCanceled *atomic.Bool,
	fn func(txCtx context.Context, prog *progressRenderer) (summary string, err error),
) error {
	return st.tr.TermPort.WithRawTerminal(st.sessCtx, func(term ports.TerminalHandle) error {
		txCtx, cancelTx := context.WithCancelCause(st.sessCtx)
		defer cancelTx(nil)

		watchCtx, cancelWatch := context.WithCancel(st.sessCtx)
		defer cancelWatch()

		termOut := newChunkStream()
		keySink := &cancelKeyWriter{
			onCancel: func() {
				userCanceled.Store(true)
				cancelTx(domzmodem.ErrAborted)
			},
		}
		prog := newProgressRenderer(termOut.TryPush, st.ctrl.cfg.Clock, dir, st.ctrl.cfg.ProgressInterval)

		var (
			fnErr   error
			summary string
		)
		waitErr := conc.RunWait(st.sessCtx, func(_ context.Context, n *conc.Nursery) error {
			if err := n.Go(func(context.Context) error {
				defer func() {
					termOut.Close()
					cancelWatch()
				}()
				summary, fnErr = fn(txCtx, prog)
				return nil
			}); err != nil {
				return err
			}
			_ = term.Relay(watchCtx, keySink, termOut, st.tr.OnResize)
			return nil
		})
		if rem := termOut.DrainRemaining(); len(rem) > 0 {
			_, _ = term.Write(rem)
		}
		if clearSeq := prog.ClearSeq(); clearSeq != "" {
			_, _ = io.WriteString(term, clearSeq)
		}
		if summary != "" {
			_, _ = io.WriteString(term, summary)
		}
		return cmp.Or(fnErr, waitErr)
	})
}

type cancelKeyWriter struct {
	onCancel func()
	once     sync.Once
}

func (w *cancelKeyWriter) Write(p []byte) (int, error) {
	for _, b := range p {
		if b == ctrlCByte || b == ctrlXByte {
			w.once.Do(w.onCancel)
			break
		}
	}
	return len(p), nil
}

type stdTimer struct{ t *time.Timer }

func (s *stdTimer) C() <-chan time.Time        { return s.t.C }
func (s *stdTimer) Stop() bool                 { return s.t.Stop() }
func (s *stdTimer) Reset(d time.Duration) bool { return s.t.Reset(d) }

type stdClock struct{}

func (stdClock) Now() time.Time                  { return time.Now() }
func (stdClock) Since(t time.Time) time.Duration { return time.Since(t) }
func (stdClock) NewTimer(d time.Duration) ports.Timer {
	return &stdTimer{t: time.NewTimer(d)}
}
func (stdClock) Sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
