package sessrt

import (
	"cmp"
	"context"
	"io"
	"sync"
	"sync/atomic"

	"github.com/wentf9/xops-cli/core/conc"
	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/domain/security"
	"github.com/wentf9/xops-cli/core/events"
	"github.com/wentf9/xops-cli/core/internal/usecase/session/internal/sessplan"
	"github.com/wentf9/xops-cli/core/ports"
)

func relayPipesThroughTerminal(
	ctx context.Context,
	channels ports.ActiveChannelSnapshotProvider,
	sess ports.RemoteSession,
	termPort ports.TerminalPort,
	term ports.TerminalHandle,
	remoteIn io.WriteCloser,
	remoteOut, remoteErr io.Reader,
	cfg RawSessionConfig,
	escapedDisconnect *atomic.Bool,
) error {
	outMux := newRelayOutputMux()
	var abortOnce sync.Once
	abort := func() {
		abortOnce.Do(func() {
			outMux.Abort()
			_ = sessplan.CloseClosers(sess)
		})
	}
	onResize := BuildResizeCallback(sess, cfg.WantPTY)
	var relayErr, pumpErr error
	runErr := conc.RunWait(ctx, func(wCtx context.Context, n *conc.Nursery) error {
		defer sessplan.RegisterSyncAbort(wCtx, abort)()
		if err := n.Go(func(pCtx context.Context) error {
			pumpErr = pumpRemotePipesToRelay(pCtx, outMux, remoteOut, remoteErr, cfg.StderrDst, cfg.Emitter, abort)
			return pumpErr
		}); err != nil {
			abort()
			return err
		}
		gracefulIn := NewGracefulStdinWriter(wCtx, remoteIn)
		relayErr = relayTerminalWithOptionalEscape(wCtx, channels, termPort, term, gracefulIn, outMux, onResize, cfg, escapedDisconnect, abort)
		if relayErr != nil || wCtx.Err() != nil {
			abort()
		}
		return relayErr
	})
	if rem := outMux.DrainNotices(); len(rem) > 0 {
		_, _ = term.Write(rem)
	}
	if ctx.Err() != nil && sessplan.IsRemotePipeClosedErr(relayErr) {
		relayErr = ctx.Err()
	}
	return cmp.Or(pumpErr, relayErr, runErr)
}

func relayTerminalWithOptionalEscape(
	wCtx context.Context,
	channels ports.ActiveChannelSnapshotProvider,
	termPort ports.TerminalPort,
	term ports.TerminalHandle,
	gracefulIn io.WriteCloser,
	outMux *relayOutputMux,
	onResize func(context.Context, ports.TerminalSize) error,
	cfg RawSessionConfig,
	escapedDisconnect *atomic.Bool,
	abort func(),
) error {
	if !cfg.WantPTY || !cfg.EscapeChar.IsEnabled() {
		return term.Relay(wCtx, gracefulIn, outMux, onResize)
	}
	escLabel := cfg.EscapeChar.String()
	return WithEscapeFilter(
		gracefulIn,
		outMux.EnqueueNotice,
		cfg.EscapeChar, cfg.HostLabel, cfg.EscapeHelpText,
		func() {
			escapedDisconnect.Store(true)
			abort()
		},
		func() error {
			return handleEscapeSuspend(wCtx, termPort, term, onResize, outMux.EnqueueNotice, escLabel)
		},
		func() string {
			if channels == nil {
				return FormatActiveChannelSnapshot(escLabel, algebraic.Zero[ports.ActiveChannelSnapshot](), ports.ErrUnsupported)
			}
			snap, cErr := channels.ActiveChannels(wCtx)
			return FormatActiveChannelSnapshot(escLabel, snap, cErr)
		},
		func(filtered io.WriteCloser) error {
			return term.Relay(wCtx, filtered, outMux, onResize)
		},
	)
}

func handleEscapeSuspend(
	ctx context.Context,
	termPort ports.TerminalPort,
	term ports.TerminalHandle,
	onResize func(context.Context, ports.TerminalSize) error,
	onNotice func(string),
	escLabel string,
) error {
	verdict, vErr := termPort.CanSuspendProcessGroup()
	if vErr != nil || verdict != security.VerdictAllow {
		if onNotice != nil {
			onNotice(FormatSuspendDeniedNotice(escLabel))
		}
		return nil
	}
	susp, ok := term.(ports.SuspendableTerminalHandle)
	if !ok {
		return ports.ErrUnsupported
	}
	if err := susp.Suspend(); err != nil {
		return err
	}
	if onResize != nil {
		if sz, sErr := term.Size(); sErr == nil && sz.IsValid() {
			_ = onResize(ctx, sz)
		}
	}
	return nil
}

func pumpRemotePipesToRelay(
	ctx context.Context,
	outMux *relayOutputMux,
	remoteOut, remoteErr io.Reader,
	stderrDst io.Writer,
	emitter *sessplan.OperationEmitter,
	abort func(),
) error {
	defer outMux.CloseRemote()
	remoteW := relayRemoteWriter{ctx: ctx, mux: outMux}
	outWriter := sessplan.WrapOutputWriter(ctx, remoteW, emitter, events.OutputStreamStdout)
	errDst := io.Writer(remoteW)
	if stderrDst != nil {
		errDst = stderrDst
	}
	errWriter := sessplan.WrapOutputWriter(ctx, errDst, emitter, events.OutputStreamStderr)
	copyAndAbort := func(dst io.Writer, src io.Reader) error {
		err := CopyPipeBestEffort(dst, src)
		if err != nil {
			abort()
		}
		return err
	}
	return conc.RunWait(ctx, func(_ context.Context, n *conc.Nursery) error {
		if err := n.Go(func(context.Context) error { return copyAndAbort(outWriter, remoteOut) }); err != nil {
			abort()
			return err
		}
		return copyAndAbort(errWriter, remoteErr)
	})
}

type handoverSafeStdinWriter struct {
	inner      *GracefulStdinWriter
	isHandover func() bool
}

func (w *handoverSafeStdinWriter) Write(p []byte) (int, error) {
	return w.inner.Write(p)
}

func (w *handoverSafeStdinWriter) Close() error {
	if w.isHandover != nil && w.isHandover() {
		return nil
	}
	return w.inner.Close()
}

type handoverRemoteWriter struct {
	ctx        context.Context
	mux        *relayOutputMux
	isHandover func() bool
	mu         sync.Mutex
	overflow   []byte
}

func (w *handoverRemoteWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	n, err := w.mux.WriteRemote(w.ctx, p)
	if err != nil && w.isHandover != nil && w.isHandover() {
		w.mu.Lock()
		w.overflow = append(w.overflow, p...)
		w.mu.Unlock()
		return len(p), nil
	}
	return n, err
}

func (w *handoverRemoteWriter) TakeOverflow() []byte {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := w.overflow
	w.overflow = nil
	return out
}

func relayNormalPhaseThroughTerminal(
	phaseCtx context.Context,
	channels ports.ActiveChannelSnapshotProvider,
	termPort ports.TerminalPort,
	//xops:borrowed
	term ports.TerminalHandle,
	rawRemoteIn io.WriteCloser,
	normalOut io.Reader,
	onResize func(context.Context, ports.TerminalSize) error,
	cfg RawSessionConfig,
	escapedDisconnect *atomic.Bool,
	isHandover func() bool,
	onAbort func(),
) error {
	outMux := newRelayOutputMux()
	var abortOnce sync.Once
	abort := func() {
		abortOnce.Do(func() {
			outMux.Abort()
			if onAbort != nil {
				onAbort()
			}
		})
	}
	remoteW := &handoverRemoteWriter{
		ctx:        phaseCtx,
		mux:        outMux,
		isHandover: isHandover,
	}
	var relayErr, pumpErr error
	runErr := conc.RunWait(phaseCtx, func(wCtx context.Context, n *conc.Nursery) error {
		if err := n.Go(func(context.Context) error {
			defer outMux.CloseRemote()
			pumpErr = CopyPipeBestEffort(remoteW, normalOut)
			if pumpErr != nil && (isHandover == nil || !isHandover()) {
				abort()
			}
			return pumpErr
		}); err != nil {
			abort()
			return err
		}
		safeIn := &handoverSafeStdinWriter{
			inner:      NewGracefulStdinWriter(wCtx, rawRemoteIn),
			isHandover: isHandover,
		}
		relayErr = relayTerminalWithOptionalEscape(wCtx, channels, termPort, term, safeIn, outMux, onResize, cfg, escapedDisconnect, abort)
		if (isHandover == nil || !isHandover()) && (relayErr != nil || wCtx.Err() != nil) {
			abort()
		}
		return relayErr
	})
	if isHandover != nil && isHandover() {
		if rem := outMux.DrainAll(); len(rem) > 0 {
			_, _ = term.Write(rem)
		}
		if ov := remoteW.TakeOverflow(); len(ov) > 0 {
			_, _ = term.Write(ov)
		}
		return nil
	}
	if rem := outMux.DrainNotices(); len(rem) > 0 {
		_, _ = term.Write(rem)
	}
	if phaseCtx.Err() != nil && sessplan.IsRemotePipeClosedErr(relayErr) {
		relayErr = phaseCtx.Err()
	}
	return cmp.Or(pumpErr, relayErr, runErr)
}
