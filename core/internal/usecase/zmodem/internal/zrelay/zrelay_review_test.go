package zrelay

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"go.uber.org/goleak"

	"github.com/wentf9/xops-cli/core/conc"
	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	domzmodem "github.com/wentf9/xops-cli/core/domain/zmodem"
	"github.com/wentf9/xops-cli/core/internal/gate"
	"github.com/wentf9/xops-cli/core/internal/usecase/zmodem/internal/zproto"
	"github.com/wentf9/xops-cli/core/ports"
)

func TestZRelay_StderrForwardedToTerminalWhenStderrDstNil(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	c2rR, c2rW := newTestBufferedPipe()
	r2cR, r2cW := newTestBufferedPipe()
	errR, errW := newTestBufferedPipe()
	defer func() {
		_ = c2rR.Close()
		_ = c2rW.Close()
		_ = r2cR.Close()
		_ = r2cW.Close()
		_ = errR.Close()
		_ = errW.Close()
	}()

	termPort := newFakeTermPort(nil)
	cfgSpec := domzmodem.DefaultConfigSpec()
	cfgSpec.ConfirmDownload = false
	cfgSpec.Overwrite = domzmodem.OverwriteForce
	cfg, err := domzmodem.NewConfig(cfgSpec)
	if err != nil {
		t.Fatalf("NewConfig: %v", err)
	}
	ctrl, err := NewController(ControllerConfig{
		Config:  cfg,
		Backend: newMemBackend(false, domzmodem.OverwriteForce),
	})
	if err != nil {
		t.Fatalf("NewController: %v", err)
	}

	var emittedStderr bytes.Buffer
	var emitMu sync.Mutex
	err = conc.RunWait(ctx, func(wCtx context.Context, n *conc.Nursery) error {
		if gErr := n.Go(func(rCtx context.Context) error {
			_, _ = io.WriteString(r2cW, "stdout-before\r\n")
			_, _ = io.WriteString(errW, "stderr-live-line\r\n")
			s := zproto.NewSender(zproto.SenderOptions{})
			src := zproto.NewBytesSource(zproto.FileMeta{Name: "s.txt", Size: 4, HasSize: true}, []byte("data"))
			if _, sErr := s.Send(rCtx, c2rR, r2cW, []zproto.SendSource{src}); sErr != nil {
				return sErr
			}
			_, _ = io.WriteString(errW, "stderr-trailing-after-zmodem\r\n")
			_ = r2cW.Close()
			_, _ = io.WriteString(errW, "stderr-after-stdout-eof\r\n")
			_ = errW.Close()
			return nil
		}); gErr != nil {
			return gErr
		}
		return ctrl.Run(wCtx, Transport{
			TermPort: termPort,
			Abort:    func() { _ = c2rW.Close(); _ = r2cR.Close(); _ = errR.Close() },
			StartSession: func(context.Context, ports.TerminalHandle) (io.WriteCloser, io.Reader, io.Reader, error) {
				return c2rW, r2cR, errR, nil
			},
			RelayNormal: newDefaultRelayNormal(nil),
			EmitStderr: func(_ context.Context, p []byte) {
				emitMu.Lock()
				_, _ = emittedStderr.Write(p)
				emitMu.Unlock()
			},
		})
	})
	if err != nil {
		t.Fatalf("Controller.Run: %v", err)
	}
	out := termPort.Output()
	for _, want := range []string{"stdout-before", "stderr-live-line", "stderr-trailing-after-zmodem", "stderr-after-stdout-eof"} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected %q in terminal output, got %q", want, out)
		}
	}
	emitMu.Lock()
	emitted := emittedStderr.String()
	emitMu.Unlock()
	if !strings.Contains(emitted, "stderr-after-stdout-eof") {
		t.Fatalf("expected EmitStderr to observe all stderr chunks, got %q", emitted)
	}
}

func TestZRelay_PreTriggerPassthroughNeverDroppedOnHandover(t *testing.T) {
	defer goleak.VerifyNone(t)
	zrq, err := zproto.EncodeHeader(zproto.PositionHeader(zproto.ZHEX, zproto.ZRQINIT, 0), false)
	if err != nil {
		t.Fatalf("EncodeHeader: %v", err)
	}
	for i := range 5 {
		runPreTriggerBurstCase(t, i, zrq)
	}
}

func runPreTriggerBurstCase(t *testing.T, iter int, zrq []byte) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	c2rR, c2rW := newTestBufferedPipe()
	r2cR, r2cW := newTestBufferedPipe()
	defer func() { _ = c2rR.Close(); _ = c2rW.Close(); _ = r2cR.Close(); _ = r2cW.Close() }()

	termPort := newFakeTermPort(nil)
	cfgSpec := domzmodem.DefaultConfigSpec()
	cfgSpec.ConfirmDownload = false
	cfgSpec.Overwrite = domzmodem.OverwriteForce
	cfg, err := domzmodem.NewConfig(cfgSpec)
	if err != nil {
		t.Fatalf("NewConfig: %v", err)
	}
	ctrl, err := NewController(ControllerConfig{
		Config:  cfg,
		Backend: newMemBackend(false, domzmodem.OverwriteForce),
	})
	if err != nil {
		t.Fatalf("NewController: %v", err)
	}

	const preBanner = "PRE-TRIGGER-BANNER-LINE\r\n"
	err = conc.RunWait(ctx, func(wCtx context.Context, n *conc.Nursery) error {
		if gErr := n.Go(func(rCtx context.Context) error {
			defer func() { _ = r2cW.Close() }()
			// Emit pre-trigger text and ZRQINIT in the exact same write burst.
			burst := append([]byte(preBanner), zrq...)
			_, _ = r2cW.Write(burst)
			s := zproto.NewSender(zproto.SenderOptions{})
			src := zproto.NewBytesSource(zproto.FileMeta{Name: "p.txt", Size: 2, HasSize: true}, []byte("ok"))
			_, _ = s.Send(rCtx, c2rR, r2cW, []zproto.SendSource{src})
			_, _ = io.WriteString(r2cW, "\r\nafter-zmodem$ ")
			return nil
		}); gErr != nil {
			return gErr
		}
		return ctrl.Run(wCtx, Transport{
			TermPort: termPort,
			Abort:    func() { _ = c2rW.Close(); _ = r2cR.Close() },
			StartSession: func(context.Context, ports.TerminalHandle) (io.WriteCloser, io.Reader, io.Reader, error) {
				return c2rW, r2cR, nil, nil
			},
			RelayNormal: newDefaultRelayNormal(nil),
		})
	})
	if err != nil {
		t.Fatalf("iter %d Controller.Run: %v", iter, err)
	}
	out := termPort.Output()
	if !strings.Contains(out, "PRE-TRIGGER-BANNER-LINE") {
		t.Fatalf("iter %d pre-trigger passthrough dropped on handover: %q", iter, out)
	}
	if !strings.Contains(out, "after-zmodem$ ") {
		t.Fatalf("iter %d post-transfer shell prompt lost: %q", iter, out)
	}
}

func runDownloadConfirmAbortCase(
	t *testing.T,
	promptFn func(promptCtx context.Context, promptEntered chan struct{}) (string, error),
	remoteAfterOffer func(rCtx context.Context, promptEntered <-chan struct{}, fs *zproto.FrameStream, c2rR io.Reader, r2cW io.WriteCloser),
) string {
	t.Helper()
	defer goleak.VerifyNone(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	c2rR, c2rW := newTestBufferedPipe()
	r2cR, r2cW := newTestBufferedPipe()
	defer func() { _ = c2rR.Close(); _ = c2rW.Close(); _ = r2cR.Close(); _ = r2cW.Close() }()

	termPort := newFakeTermPort(nil)
	promptEntered := make(chan struct{})
	inter := &fakeInteraction{
		fn: func(pCtx context.Context, _ ports.TextPromptRequest) (string, error) {
			return promptFn(pCtx, promptEntered)
		},
	}
	ctrl, err := NewController(ControllerConfig{
		Config:      domzmodem.DefaultConfig(),
		Interaction: inter,
		Backend:     newMemBackend(true, domzmodem.OverwriteAsk),
	})
	if err != nil {
		t.Fatalf("NewController: %v", err)
	}

	err = conc.RunWait(ctx, func(wCtx context.Context, n *conc.Nursery) error {
		if gErr := n.Go(func(rCtx context.Context) error {
			defer func() { _ = r2cW.Close() }()
			zrq, _ := zproto.EncodeHeader(zproto.PositionHeader(zproto.ZHEX, zproto.ZRQINIT, 0), false)
			_, _ = r2cW.Write(zrq)
			fs := zproto.NewFrameStream(c2rR, r2cW, nil, false)
			hdr, hErr := fs.ReadHeader(rCtx, 2*time.Second)
			if hErr != nil || hdr.Type != zproto.ZRINIT {
				return hErr
			}
			payload, _ := zproto.EncodeZFilePayload(zproto.FileMeta{Name: "doc.txt", Size: 12, HasSize: true})
			_ = fs.WriteHeader(rCtx, zproto.FlagHeader(zproto.ZBIN32, zproto.ZFILE, zproto.ZCBIN, 0, 0, 0))
			_ = fs.WriteSubpacket(rCtx, payload, zproto.ZCRCW, true)
			remoteAfterOffer(rCtx, promptEntered, fs, c2rR, r2cW)
			return nil
		}); gErr != nil {
			return gErr
		}
		return ctrl.Run(wCtx, Transport{
			TermPort: termPort,
			Abort:    func() { _ = c2rW.Close(); _ = r2cR.Close() },
			StartSession: func(context.Context, ports.TerminalHandle) (io.WriteCloser, io.Reader, io.Reader, error) {
				return c2rW, r2cR, nil, nil
			},
			RelayNormal: newDefaultRelayNormal(nil),
		})
	})
	if err != nil {
		t.Fatalf("Controller.Run: %v", err)
	}
	return termPort.Output()
}

func TestZRelay_DownloadConfirmRemoteAbortZeroInjectVsLocalCancel(t *testing.T) {
	t.Run("remote_5xCAN_unblocks_prompt_with_zero_remoteIn_inject", func(t *testing.T) {
		var promptUnblocked atomic.Bool
		var c2rPipe *testBufferedPipe

		out := runDownloadConfirmAbortCase(t,
			func(pCtx context.Context, entered chan struct{}) (string, error) {
				close(entered)
				<-pCtx.Done()
				promptUnblocked.Store(true)
				return "", pCtx.Err()
			},
			func(rCtx context.Context, entered <-chan struct{}, _ *zproto.FrameStream, c2rR io.Reader, r2cW io.WriteCloser) {
				c2rPipe, _ = c2rR.(*testBufferedPipe)
				select {
				case <-entered:
				case <-rCtx.Done():
					return
				}
				_, _ = r2cW.Write(zproto.CancelSequence())
				_, _ = io.WriteString(r2cW, "shell-clean-after-remote-sz-abort$ ")
			},
		)
		if !promptUnblocked.Load() {
			t.Fatal("expected remote 5xCAN to unblock download confirm prompt")
		}
		if !strings.Contains(out, "shell-clean-after-remote-sz-abort$ ") {
			t.Fatalf("expected clean shell prompt after remote sz abort, got %q", out)
		}
		if c2rPipe != nil {
			c2rPipe.mu.Lock()
			gotInjected := bytes.Clone(c2rPipe.buf.Bytes())
			c2rPipe.mu.Unlock()
			if bytes.ContainsAny(gotInjected, string([]byte{zproto.CAN, zproto.BS})) {
				t.Fatalf("remote abort must NOT inject CAN/BS bytes into remote shell, got %x", gotInjected)
			}
		}
	})

	t.Run("local_cancel_sends_8xCAN_to_remote", func(t *testing.T) {
		var sawCancel atomic.Bool
		out := runDownloadConfirmAbortCase(t,
			func(_ context.Context, entered chan struct{}) (string, error) {
				close(entered)
				return "c", nil
			},
			func(rCtx context.Context, entered <-chan struct{}, fs *zproto.FrameStream, _ io.Reader, r2cW io.WriteCloser) {
				select {
				case <-entered:
				case <-rCtx.Done():
					return
				}
				if _, err := fs.ReadHeader(rCtx, 2*time.Second); errors.Is(err, zproto.ErrAborted) {
					sawCancel.Store(true)
				}
				_, _ = io.WriteString(r2cW, "shell-after-local-cancel$ ")
			},
		)
		if !sawCancel.Load() {
			t.Fatal("expected local 'c' cancel at download confirm to send 8xCAN to remote")
		}
		if !strings.Contains(out, "shell-after-local-cancel$ ") {
			t.Fatalf("expected shell prompt after local cancel, got %q", out)
		}
	})
}

func runUploadRestoreErrCase(t *testing.T, haltGate bool) (int, error) {
	t.Helper()
	defer goleak.VerifyNone(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	c2rR, c2rW := newTestBufferedPipe()
	r2cR, r2cW := newTestBufferedPipe()
	defer func() { _ = c2rR.Close(); _ = c2rW.Close(); _ = r2cR.Close(); _ = r2cW.Close() }()

	g, auditClust, baseline := buildTestGateAndBaseline(t, gate.PolicyProfileDirectOperator)
	if haltGate {
		g.Halt("audit_fault", errors.New("audit fault"))
	}

	restoreErr := errors.New("simulated terminal restore failure")
	termPort := newFakeTermPort(nil)
	termPort.onAfterRawFn = func(entry int32) error {
		if entry == 2 {
			return restoreErr
		}
		return nil
	}

	backend := newMemBackend(true, domzmodem.OverwriteAsk)
	srcPath := mustSourcePath(t, "/local/audit_upload.bin")
	backend.uploadFiles[srcPath.String()] = []byte("upload-audit-payload")

	picker := &fakePicker{
		fn: func(context.Context, ports.FilePickerRequest) (ports.FilePickerResult, error) {
			return ports.NewFilePickerResult(ports.FilePickerResultSpec{
				Backend: ports.FilePickerBackendPrompt,
				Paths:   []pathalg.LocalSourcePath{srcPath},
			})
		},
	}

	ctrl, err := NewController(ControllerConfig{
		Config:     domzmodem.DefaultConfig(),
		FilePicker: picker,
		Gate:       g,
		Baseline:   baseline,
		Backend:    backend,
	})
	if err != nil {
		t.Fatalf("NewController: %v", err)
	}

	var runErr error
	_ = conc.RunWait(ctx, func(wCtx context.Context, n *conc.Nursery) error {
		_ = n.Go(func(rCtx context.Context) error {
			defer func() { _ = r2cW.Close() }()
			zrinit, _ := zproto.EncodeHeader(zproto.ZRInitHeader(0, zproto.CANFDX|zproto.CANFC32, 0), false)
			_, _ = r2cW.Write(zrinit)
			sink := &memSink{}
			rx := zproto.NewReceiver(zproto.ReceiverOptions{
				OnFileOffer: func(context.Context, zproto.FileMeta) (zproto.FileDecision, error) {
					return zproto.FileDecision{Action: zproto.DecisionAccept, Sink: sink}, nil
				},
			})
			_, _ = rx.Receive(rCtx, c2rR, r2cW)
			return nil
		})
		runErr = ctrl.Run(wCtx, Transport{
			TermPort: termPort,
			Abort:    func() { _ = c2rW.Close(); _ = r2cR.Close() },
			StartSession: func(context.Context, ports.TerminalHandle) (io.WriteCloser, io.Reader, io.Reader, error) {
				return c2rW, r2cR, nil, nil
			},
			RelayNormal: newDefaultRelayNormal(nil),
		})
		return nil
	})

	uploadAudits := 0
	for _, ent := range auditClust.Entries() {
		if ent.Binding().Action() == "zmodem_inline_upload" && ent.Phase() == ports.AuditPhaseFinalized {
			uploadAudits++
		}
	}
	return uploadAudits, runErr
}

func TestZRelay_UploadSubAuditRecordedOnRawTerminalRestoreError(t *testing.T) {
	t.Run("records_sub_audit_and_returns_restore_err", func(t *testing.T) {
		audits, runErr := runUploadRestoreErrCase(t, false)
		if runErr == nil || !strings.Contains(runErr.Error(), "simulated terminal restore failure") {
			t.Fatalf("expected terminal restore error propagated, got %v", runErr)
		}
		if audits != 1 {
			t.Fatalf("expected 1 finalized zmodem_inline_upload sub-audit despite restore error, got %d", audits)
		}
	})

	t.Run("critical_gate_halt_takes_precedence_over_restore_err", func(t *testing.T) {
		_, runErr := runUploadRestoreErrCase(t, true)
		if !errors.Is(runErr, gate.ErrGateHalted) {
			t.Fatalf("expected critical gate.ErrGateHalted to take precedence over restore error, got %v", runErr)
		}
	})
}

func TestZRelay_PendingStderrFlushedOnMidPickRemoteEOF(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	c2rR, c2rW := newTestBufferedPipe()
	r2cR, r2cW := newTestBufferedPipe()
	errR, errW := newTestBufferedPipe()
	defer func() {
		_ = c2rR.Close()
		_ = c2rW.Close()
		_ = r2cR.Close()
		_ = r2cW.Close()
		_ = errR.Close()
		_ = errW.Close()
	}()

	tracker := &strictStdinTracker{}
	termPort := newFakeTermPort(tracker)
	pickerEntered := make(chan struct{})
	var pickerUnblocked atomic.Bool
	picker := &fakePicker{
		tracker: tracker,
		fn: func(pCtx context.Context, _ ports.FilePickerRequest) (ports.FilePickerResult, error) {
			close(pickerEntered)
			<-pCtx.Done()
			pickerUnblocked.Store(true)
			return algebraic.Zero[ports.FilePickerResult](), pCtx.Err()
		},
	}

	ctrl, err := NewController(ControllerConfig{
		Config:     domzmodem.DefaultConfig(),
		FilePicker: picker,
		Backend:    newMemBackend(false, domzmodem.OverwriteForce),
	})
	if err != nil {
		t.Fatalf("NewController: %v", err)
	}

	err = conc.RunWait(ctx, func(wCtx context.Context, n *conc.Nursery) error {
		if gErr := n.Go(func(rCtx context.Context) error {
			defer func() {
				_ = r2cW.Close()
				_ = errW.Close()
			}()
			zrinit, _ := zproto.EncodeHeader(zproto.ZRInitHeader(0, zproto.CANFDX|zproto.CANFC32, 0), false)
			_, _ = r2cW.Write(zrinit)
			select {
			case <-pickerEntered:
			case <-rCtx.Done():
				return nil
			}
			// Write stderr while stderrRouter is unbound during cooked PickOrConfirm,
			// then close remoteOut + remoteErr (EOF mid-pick).
			_, _ = io.WriteString(errW, "stderr-buffered-during-pick\r\n")
			return nil
		}); gErr != nil {
			return gErr
		}
		return ctrl.Run(wCtx, Transport{
			TermPort: termPort,
			Abort:    func() { _ = c2rW.Close(); _ = r2cR.Close(); _ = errR.Close() },
			StartSession: func(context.Context, ports.TerminalHandle) (io.WriteCloser, io.Reader, io.Reader, error) {
				return c2rW, r2cR, errR, nil
			},
			RelayNormal: newDefaultRelayNormal(nil),
		})
	})
	if err != nil {
		t.Fatalf("Controller.Run: %v", err)
	}
	if !pickerUnblocked.Load() {
		t.Fatal("expected remote EOF to unblock FilePicker")
	}
	if tracker.inRawMode.Load() {
		t.Fatal("terminal must return to cooked mode after mid-pick EOF stderr flush")
	}
	if tracker.maxConcurrent.Load() > 1 {
		t.Fatalf("stdin concurrency violation: max=%d", tracker.maxConcurrent.Load())
	}
	if !strings.Contains(termPort.Output(), "stderr-buffered-during-pick") {
		t.Fatalf("buffered stderr lost on mid-pick remote EOF: %q", termPort.Output())
	}
}

func TestStderrRouter_InFlightWriteDuringRebindNotStranded(t *testing.T) {
	defer goleak.VerifyNone(t)
	t.Run("ReboundBeforeClosedPushReturns", testStderrRouterReboundBeforeClosedPush)
	t.Run("ChainedRebindDeliversToLatestStream", testStderrRouterChainedRebind)
	t.Run("UnboundDuringHandoverBuffersUntilNextBind", testStderrRouterUnboundMidHandover)
	t.Run("ClosedWithoutUnbindDoesNotSpin", testStderrRouterClosedWithoutUnbind)
	t.Run("CanceledContextExitsPromptly", testStderrRouterCanceledContext)
}

func mustFillChunkStream(t *testing.T, s *chunkStream, fill byte) {
	t.Helper()
	if err := s.Push(context.Background(), bytes.Repeat([]byte{fill}, chunkStreamMaxBytes)); err != nil {
		t.Fatalf("fill chunkStream: %v", err)
	}
}

func testStderrRouterReboundBeforeClosedPush(t *testing.T) {
	synctest.Test(t, func(st *testing.T) {
		var r stderrRouter
		s1 := newChunkStream()
		s2 := newChunkStream()
		// Fill s1 to capacity so the next Push blocks inside s1.Push after
		// stderrRouter.Write releases r.mu.
		mustFillChunkStream(st, s1, 'x')
		r.Bind(s1)

		if err := conc.RunWait(context.Background(), func(_ context.Context, n *conc.Nursery) error {
			if gErr := n.Go(func(wCtx context.Context) error {
				r.Write(wCtx, []byte("STDERR-IN-FLIGHT\r\n"))
				return nil
			}); gErr != nil {
				return gErr
			}
			synctest.Wait()

			// Simulate fast handover + next NormalRelay Bind(s2) completing
			// before the in-flight Push on s1 observes s1 closure.
			r.Unbind(s1)
			if leaked := r.Bind(s2); len(leaked) != 0 {
				st.Fatalf("unexpected pre-bind pending bytes: %q", leaked)
			}
			s1.Close()
			return nil
		}); err != nil {
			st.Fatalf("conc.RunWait: %v", err)
		}

		// Subsequent stderr chunk writes directly to s2; both must appear on s2 in order.
		r.Write(context.Background(), []byte("STDERR-AFTER\r\n"))
		got := string(s2.DrainRemaining())
		if got != "STDERR-IN-FLIGHT\r\nSTDERR-AFTER\r\n" {
			st.Fatalf("s2 got %q, want %q (stranded pending=%q)", got, "STDERR-IN-FLIGHT\r\nSTDERR-AFTER\r\n", r.DrainPending())
		}
		if rem := r.DrainPending(); len(rem) != 0 {
			st.Fatalf("stderrRouter.pending must be empty while bound, got %q", rem)
		}
	})
}

func testStderrRouterChainedRebind(t *testing.T) {
	synctest.Test(t, func(st *testing.T) {
		var r stderrRouter
		s1 := newChunkStream()
		s2 := newChunkStream()
		s3 := newChunkStream()
		mustFillChunkStream(st, s1, 'x')
		mustFillChunkStream(st, s2, 'y')
		r.Bind(s1)

		if err := conc.RunWait(context.Background(), func(_ context.Context, n *conc.Nursery) error {
			if gErr := n.Go(func(wCtx context.Context) error {
				r.Write(wCtx, []byte("STDERR-CHAINED\r\n"))
				return nil
			}); gErr != nil {
				return gErr
			}
			synctest.Wait()

			// First rebind: s1 -> s2 (also full, so retry blocks inside s2.Push).
			r.Unbind(s1)
			r.Bind(s2)
			s1.Close()
			synctest.Wait()

			// Second rebind: s2 -> s3.
			r.Unbind(s2)
			r.Bind(s3)
			s2.Close()
			return nil
		}); err != nil {
			st.Fatalf("conc.RunWait: %v", err)
		}

		if got := string(s3.DrainRemaining()); got != "STDERR-CHAINED\r\n" {
			st.Fatalf("s3 got %q, want %q", got, "STDERR-CHAINED\r\n")
		}
		if rem := r.DrainPending(); len(rem) != 0 {
			st.Fatalf("stderrRouter.pending must be empty, got %q", rem)
		}
	})
}

func testStderrRouterUnboundMidHandover(t *testing.T) {
	synctest.Test(t, func(st *testing.T) {
		var r stderrRouter
		s1 := newChunkStream()
		s2 := newChunkStream()
		mustFillChunkStream(st, s1, 'x')
		r.Bind(s1)

		if err := conc.RunWait(context.Background(), func(_ context.Context, n *conc.Nursery) error {
			if gErr := n.Go(func(wCtx context.Context) error {
				r.Write(wCtx, []byte("STDERR-MID-HANDOVER\r\n"))
				return nil
			}); gErr != nil {
				return gErr
			}
			synctest.Wait()

			r.Unbind(s1)
			s1.Close()
			return nil
		}); err != nil {
			st.Fatalf("conc.RunWait: %v", err)
		}

		if got := string(r.Bind(s2)); got != "STDERR-MID-HANDOVER\r\n" {
			st.Fatalf("Bind(s2) got %q, want %q", got, "STDERR-MID-HANDOVER\r\n")
		}
	})
}

func testStderrRouterClosedWithoutUnbind(t *testing.T) {
	synctest.Test(t, func(*testing.T) {
		var r stderrRouter
		s1 := newChunkStream()
		r.Bind(s1)
		s1.Close()
		r.Write(context.Background(), []byte("ignored"))
	})
}

func testStderrRouterCanceledContext(t *testing.T) {
	synctest.Test(t, func(st *testing.T) {
		var r stderrRouter
		s1 := newChunkStream()
		mustFillChunkStream(st, s1, 'x')
		r.Bind(s1)

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		if err := conc.RunWait(context.Background(), func(_ context.Context, n *conc.Nursery) error {
			if gErr := n.Go(func(context.Context) error {
				r.Write(ctx, []byte("canceled"))
				return nil
			}); gErr != nil {
				return gErr
			}
			synctest.Wait()
			cancel()
			return nil
		}); err != nil {
			st.Fatalf("conc.RunWait: %v", err)
		}
	})
}
