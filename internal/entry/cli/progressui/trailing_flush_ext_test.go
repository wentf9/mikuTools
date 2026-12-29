package progressui_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"go.uber.org/goleak"

	"github.com/wentf9/xops-cli/core/conc"
	"github.com/wentf9/xops-cli/core/domain/security"
	"github.com/wentf9/xops-cli/core/events"
	"github.com/wentf9/xops-cli/internal/entry/cli/progressui"
)

type syncBytesWriter struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (w *syncBytesWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

func (w *syncBytesWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

func (w *syncBytesWriter) Len() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Len()
}

func (w *syncBytesWriter) Reset() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf.Reset()
}

func newTestOperationStream(t *testing.T, opHex string) *events.OperationStream {
	t.Helper()
	tr, err := security.ParseTraceID("0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatalf("ParseTraceID: %v", err)
	}
	op, err := security.ParseOperationID(opHex)
	if err != nil {
		t.Fatalf("ParseOperationID: %v", err)
	}
	stream, err := events.NewOperationStream(events.OperationStreamConfig{
		TraceID:         tr,
		OperationID:     op,
		OperationBuffer: 32,
	})
	if err != nil {
		t.Fatalf("NewOperationStream: %v", err)
	}
	return stream
}

func mustEmitProgress(t *testing.T, ctx context.Context, stream *events.OperationStream, opHex string, done, total uint64) {
	t.Helper()
	if err := stream.Emit(ctx, mustProgressEvent(t, opHex, done, total, 500, "transfer")); err != nil {
		t.Fatalf("stream.Emit(%d/%d): %v", done, total, err)
	}
}

func TestRenderer_TickFlushDirectSemantics(t *testing.T) {
	defer goleak.VerifyNone(t)

	var nilR *progressui.Renderer
	nilR.TickFlush()

	var inactiveBuf bytes.Buffer
	inactive := progressui.New(progressui.Config{Out: &inactiveBuf, IsTTY: false, Enabled: true})
	inactive.TickFlush()
	if inactiveBuf.Len() != 0 {
		t.Fatalf("inactive renderer wrote on TickFlush: %q", inactiveBuf.String())
	}

	// Active renderer created without Close() must never start background goroutines (checked by goleak).
	var stderr bytes.Buffer
	now := time.Unix(1700000000, 0)
	r := progressui.New(progressui.Config{
		Out:     &stderr,
		IsTTY:   true,
		Enabled: true,
		Clock:   func() time.Time { return now },
	})

	assertTickFlushThrottleAndCleanState(t, r, &stderr, &now)
	assertTickFlushClockJumpPauseAndShutdown(t, r, &stderr, &now)
}

func assertTickFlushThrottleAndCleanState(t *testing.T, r *progressui.Renderer, stderr *bytes.Buffer, now *time.Time) {
	t.Helper()

	r.TickFlush()
	if stderr.Len() != 0 {
		t.Fatalf("empty renderer wrote on TickFlush: %q", stderr.String())
	}

	r.HandleProgress(mustProgressEvent(t, "1111111111111111", 100, 1000, 100, "transfer"))
	if !strings.Contains(stderr.String(), " 10%") {
		t.Fatalf("first frame missing 10%%: %q", stderr.String())
	}
	stderr.Reset()

	*now = now.Add(200 * time.Millisecond)
	r.TickFlush()
	if stderr.Len() != 0 {
		t.Fatalf("clean renderer re-rendered on TickFlush: %q", stderr.String())
	}

	r.HandleProgress(mustProgressEvent(t, "1111111111111111", 200, 1000, 100, "transfer"))
	stderr.Reset()
	*now = now.Add(10 * time.Millisecond)
	r.HandleProgress(mustProgressEvent(t, "1111111111111111", 400, 1000, 100, "transfer"))
	if stderr.Len() != 0 {
		t.Fatalf("10ms event should be throttled: %q", stderr.String())
	}

	*now = now.Add(69 * time.Millisecond)
	r.TickFlush()
	if stderr.Len() != 0 {
		t.Fatalf("79ms TickFlush should still be throttled: %q", stderr.String())
	}

	*now = now.Add(time.Millisecond)
	r.TickFlush()
	if !strings.Contains(stderr.String(), " 40%") {
		t.Fatalf("80ms TickFlush should flush 40%%: %q", stderr.String())
	}
	stderr.Reset()

	*now = now.Add(200 * time.Millisecond)
	r.TickFlush()
	if stderr.Len() != 0 {
		t.Fatalf("post-flush TickFlush should not re-render: %q", stderr.String())
	}
}

func assertTickFlushClockJumpPauseAndShutdown(t *testing.T, r *progressui.Renderer, stderr *bytes.Buffer, now *time.Time) {
	t.Helper()

	*now = now.Add(5 * time.Millisecond)
	r.HandleProgress(mustProgressEvent(t, "1111111111111111", 500, 1000, 100, "transfer"))
	stderr.Reset()
	*now = now.Add(10 * time.Millisecond)
	r.HandleProgress(mustProgressEvent(t, "1111111111111111", 600, 1000, 100, "transfer"))
	if stderr.Len() != 0 {
		t.Fatalf("60%% update should be throttled: %q", stderr.String())
	}
	savedNow := *now
	*now = savedNow.Add(-50 * time.Millisecond)
	r.TickFlush()
	if stderr.Len() != 0 {
		t.Fatalf("backward clock TickFlush must not render: %q", stderr.String())
	}
	*now = savedNow.Add(70 * time.Millisecond)
	r.TickFlush()
	if !strings.Contains(stderr.String(), " 60%") {
		t.Fatalf("TickFlush after clock recovery should flush 60%%: %q", stderr.String())
	}
	stderr.Reset()

	*now = now.Add(10 * time.Millisecond)
	r.HandleProgress(mustProgressEvent(t, "1111111111111111", 700, 1000, 100, "transfer"))
	r.Pause()
	stderr.Reset()
	*now = now.Add(200 * time.Millisecond)
	r.TickFlush()
	if stderr.Len() != 0 {
		t.Fatalf("paused renderer must suppress TickFlush: %q", stderr.String())
	}
	r.Resume()
	if !strings.Contains(stderr.String(), " 70%") {
		t.Fatalf("Resume should flush 70%%: %q", stderr.String())
	}
	stderr.Reset()

	*now = now.Add(10 * time.Millisecond)
	r.HandleProgress(mustProgressEvent(t, "1111111111111111", 800, 1000, 100, "transfer"))
	r.Clear()
	stderr.Reset()
	r.TickFlush()
	if !strings.Contains(stderr.String(), " 80%") {
		t.Fatalf("TickFlush with !hasRendered and dirty should render 80%%: %q", stderr.String())
	}

	r.Finish()
	stderr.Reset()
	*now = now.Add(200 * time.Millisecond)
	r.TickFlush()
	if stderr.Len() != 0 {
		t.Fatalf("TickFlush after Finish must not write: %q", stderr.String())
	}

	r.HandleProgress(mustProgressEvent(t, "1111111111111111", 100, 1000, 100, "transfer"))
	*now = now.Add(10 * time.Millisecond)
	r.HandleProgress(mustProgressEvent(t, "1111111111111111", 200, 1000, 100, "transfer"))
	r.Close()
	stderr.Reset()
	*now = now.Add(200 * time.Millisecond)
	r.TickFlush()
	if stderr.Len() != 0 {
		t.Fatalf("TickFlush after Close must not write: %q", stderr.String())
	}
}

func TestRenderer_RunWithStreamTrailingFlushWithin80msPhaseIndependent(t *testing.T) {
	defer goleak.VerifyNone(t)

	// Verify phase offsets including 1ms and 79ms where a fixed 80ms ticker would stall ~159ms.
	for _, offset := range []time.Duration{0, time.Millisecond, 17 * time.Millisecond, 79 * time.Millisecond} {
		t.Run("phase_"+offset.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				runPhaseIndependentTrailingFlushCase(t, offset)
			})
		})
	}
}

func runPhaseIndependentTrailingFlushCase(t *testing.T, offset time.Duration) {
	t.Helper()
	out := &syncBytesWriter{}
	r := progressui.New(progressui.Config{Out: out, IsTTY: true, Enabled: true})
	stream := newTestOperationStream(t, "aaaaaaaaaaaaaaaa")

	err := r.RunWithStream(context.Background(), stream, func(ctx context.Context) error {
		assertPhaseTrailingFlushStep(t, ctx, stream, out, offset)
		assertBurstCoalescedTrailingFlushStep(t, ctx, stream, out)
		return nil
	})
	if err != nil {
		t.Fatalf("RunWithStream failed: %v", err)
	}
}

func assertPhaseTrailingFlushStep(
	t *testing.T,
	ctx context.Context,
	stream *events.OperationStream,
	out *syncBytesWriter,
	offset time.Duration,
) {
	t.Helper()
	if offset > 0 {
		time.Sleep(offset)
	}
	mustEmitProgress(t, ctx, stream, "aaaaaaaaaaaaaaaa", 100, 1000)
	synctest.Wait()
	if !strings.Contains(out.String(), " 10%") {
		t.Fatalf("first event not rendered immediately: %q", out.String())
	}
	out.Reset()

	// Emit throttled update 1ms later (worst phase for a fixed-period 80ms ticker).
	time.Sleep(time.Millisecond)
	mustEmitProgress(t, ctx, stream, "aaaaaaaaaaaaaaaa", 450, 1000)
	synctest.Wait()
	if out.Len() != 0 {
		t.Fatalf("1ms update should be throttled: %q", out.String())
	}

	// At 79ms since first render: must still be throttled.
	time.Sleep(78 * time.Millisecond)
	synctest.Wait()
	if out.Len() != 0 {
		t.Fatalf("79ms elapsed should not flush early: %q", out.String())
	}

	// At exact 80ms since first render (79ms since throttled update): must flush now.
	time.Sleep(time.Millisecond)
	synctest.Wait()
	if !strings.Contains(out.String(), " 45%") {
		t.Fatalf("throttled 45%% update did not flush within <=80ms (offset=%v): %q", offset, out.String())
	}
	out.Reset()

	// Idle period after flush must emit zero spurious writes.
	time.Sleep(200 * time.Millisecond)
	synctest.Wait()
	if out.Len() != 0 {
		t.Fatalf("idle trailing timer emitted spurious bytes: %q", out.String())
	}
}

func assertBurstCoalescedTrailingFlushStep(
	t *testing.T,
	ctx context.Context,
	stream *events.OperationStream,
	out *syncBytesWriter,
) {
	t.Helper()
	mustEmitProgress(t, ctx, stream, "aaaaaaaaaaaaaaaa", 500, 1000)
	synctest.Wait()
	out.Reset()
	for _, done := range []uint64{600, 700, 800} {
		time.Sleep(10 * time.Millisecond)
		mustEmitProgress(t, ctx, stream, "aaaaaaaaaaaaaaaa", done, 1000)
	}
	synctest.Wait()
	if out.Len() != 0 {
		t.Fatalf("30ms burst should still be throttled: %q", out.String())
	}
	time.Sleep(50 * time.Millisecond)
	synctest.Wait()
	if !strings.Contains(out.String(), " 80%") {
		t.Fatalf("coalesced burst 80%% did not flush at 80ms: %q", out.String())
	}
}

func TestRenderer_RunWithNamedStreamsTrailingFlush(t *testing.T) {
	defer goleak.VerifyNone(t)
	synctest.Test(t, runNamedStreamsTrailingFlushCase)
}

func runNamedStreamsTrailingFlushCase(t *testing.T) {
	out := &syncBytesWriter{}
	r := progressui.New(progressui.Config{
		Out:     out,
		IsTTY:   true,
		Enabled: true,
		Label:   "pkg.tar",
		Width:   100,
	})
	streamA := newTestOperationStream(t, "1111111111111111")
	streamB := newTestOperationStream(t, "2222222222222222")
	named := []progressui.NamedStream{
		{Label: "alpha", Stream: streamA},
		{Label: "beta", Stream: streamB},
	}

	err := r.RunWithNamedStreams(context.Background(), named, func(ctx context.Context) error {
		time.Sleep(5 * time.Millisecond)
		mustEmitProgress(t, ctx, streamA, "1111111111111111", 250, 1000)
		synctest.Wait()
		if !strings.Contains(out.String(), "[alpha]") {
			t.Fatalf("initial alpha frame missing: %q", out.String())
		}
		out.Reset()

		time.Sleep(10 * time.Millisecond)
		mustEmitProgress(t, ctx, streamB, "2222222222222222", 750, 1000)
		synctest.Wait()
		if out.Len() != 0 {
			t.Fatalf("10ms beta event should be throttled: %q", out.String())
		}

		time.Sleep(69 * time.Millisecond)
		synctest.Wait()
		if out.Len() != 0 {
			t.Fatalf("79ms elapsed should not flush beta early: %q", out.String())
		}

		time.Sleep(time.Millisecond)
		synctest.Wait()
		got := out.String()
		if !strings.Contains(got, "[beta]") || !strings.Contains(got, " 50%") {
			t.Fatalf("RunWithNamedStreams trailing flush missing [beta] / 50%% at 80ms: %q", got)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("RunWithNamedStreams failed: %v", err)
	}
}

func TestRenderer_TrailingFlushStrictlySuppressedDuringPause(t *testing.T) {
	defer goleak.VerifyNone(t)

	t.Run("deterministic_armed_timer_pause_suppression", func(t *testing.T) {
		synctest.Test(t, runDeterministicPauseSuppressionCase)
	})
	t.Run("concurrent_stream_trailing_flush_and_pause_race", func(t *testing.T) {
		synctest.Test(t, runConcurrentStreamPauseRaceCase)
	})
}

func runDeterministicPauseSuppressionCase(t *testing.T) {
	w := &pauseGuardedWriter{}
	r := progressui.New(progressui.Config{Out: w, IsTTY: true, Enabled: true})
	stream := newTestOperationStream(t, "3333333333333333")

	err := r.RunWithStream(context.Background(), stream, func(ctx context.Context) error {
		time.Sleep(time.Millisecond)
		mustEmitProgress(t, ctx, stream, "3333333333333333", 100, 1000)
		synctest.Wait()

		// Throttle an update so trailing timer is armed for +80ms.
		time.Sleep(10 * time.Millisecond)
		mustEmitProgress(t, ctx, stream, "3333333333333333", 500, 1000)
		synctest.Wait()

		// Pause BEFORE the armed timer fires and sleep well past 80ms.
		time.Sleep(10 * time.Millisecond)
		r.Pause()
		w.setPaused(true)
		time.Sleep(250 * time.Millisecond)
		mustEmitProgress(t, ctx, stream, "3333333333333333", 700, 1000)
		time.Sleep(200 * time.Millisecond)
		synctest.Wait()

		if got := w.illegal.Load(); got != 0 {
			t.Fatalf("trailing flush wrote %d times during Pause()", got)
		}

		// Resume must immediately render 70% and keep trailing flush working afterwards.
		w.setPaused(false)
		r.Resume()
		if resumed := drainGuardedWriter(w); !strings.Contains(resumed, " 70%") {
			t.Fatalf("Resume did not render latest 70%% frame: %q", resumed)
		}

		time.Sleep(10 * time.Millisecond)
		mustEmitProgress(t, ctx, stream, "3333333333333333", 850, 1000)
		time.Sleep(70 * time.Millisecond)
		synctest.Wait()
		if afterResume := drainGuardedWriter(w); !strings.Contains(afterResume, " 85%") {
			t.Fatalf("post-Resume trailing flush did not render 85%% within 80ms: %q", afterResume)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("RunWithStream failed: %v", err)
	}
	if got := w.illegal.Load(); got != 0 {
		t.Fatalf("detected %d illegal writes while paused", got)
	}
}

func drainGuardedWriter(w *pauseGuardedWriter) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	s := w.buf.String()
	w.buf.Reset()
	return s
}

func runConcurrentStreamPauseRaceCase(t *testing.T) {
	w := &pauseGuardedWriter{}
	r := progressui.New(progressui.Config{
		Out:         w,
		IsTTY:       true,
		Enabled:     true,
		MinInterval: 5 * time.Millisecond,
	})
	stream := newTestOperationStream(t, "4444444444444444")

	err := r.RunWithStream(context.Background(), stream, func(ctx context.Context) error {
		return conc.RunWait(ctx, func(_ context.Context, n *conc.Nursery) error {
			if gErr := n.Go(func(c context.Context) error {
				for i := uint64(1); i <= 80; i++ {
					_ = stream.Emit(c, mustProgressEvent(t, "4444444444444444", i*10, 1000, 500, "transfer"))
					time.Sleep(time.Millisecond)
				}
				return nil
			}); gErr != nil {
				return gErr
			}
			return n.Go(func(context.Context) error {
				for range 15 {
					r.Pause()
					w.setPaused(true)
					time.Sleep(6 * time.Millisecond)
					w.setPaused(false)
					r.Resume()
					time.Sleep(3 * time.Millisecond)
				}
				return nil
			})
		})
	})
	if err != nil {
		t.Fatalf("concurrent RunWithStream/Pause failed: %v", err)
	}
	if got := w.illegal.Load(); got != 0 {
		t.Fatalf("concurrent trailing flush wrote %d times during Pause()", got)
	}
}

func TestRenderer_RunWithStreamExitPathsZeroLeakAndEdgeCases(t *testing.T) {
	defer goleak.VerifyNone(t)

	t.Run("normal_exit_with_armed_timer", func(t *testing.T) {
		synctest.Test(t, runNormalExitArmedTimerCase)
	})
	t.Run("error_exit_with_armed_timer", func(t *testing.T) {
		synctest.Test(t, runErrorExitArmedTimerCase)
	})
	t.Run("cancel_exit_with_armed_timer", func(t *testing.T) {
		synctest.Test(t, runCancelExitArmedTimerCase)
	})
	t.Run("inactive_renderer_skips_timer_and_drainer", runInactiveRendererExitCase)
	t.Run("frozen_custom_clock_backs_off_without_spinning", func(t *testing.T) {
		synctest.Test(t, runFrozenCustomClockBackoffCase)
	})
}

func runNormalExitArmedTimerCase(t *testing.T) {
	out := &syncBytesWriter{}
	r := progressui.New(progressui.Config{Out: out, IsTTY: true, Enabled: true})
	stream := newTestOperationStream(t, "5555555555555555")
	err := r.RunWithStream(context.Background(), stream, func(ctx context.Context) error {
		mustEmitProgress(t, ctx, stream, "5555555555555555", 100, 1000)
		synctest.Wait()
		time.Sleep(10 * time.Millisecond)
		mustEmitProgress(t, ctx, stream, "5555555555555555", 400, 1000)
		synctest.Wait()
		return nil
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	got := out.String()
	if !strings.Contains(got, " 40%") || !strings.HasSuffix(got, ansiClearLine) {
		t.Fatalf("Finish on normal exit should flush 40%% and clear line: %q", got)
	}
}

func runErrorExitArmedTimerCase(t *testing.T) {
	out := &syncBytesWriter{}
	r := progressui.New(progressui.Config{Out: out, IsTTY: true, Enabled: true})
	stream := newTestOperationStream(t, "6666666666666666")
	boom := errors.New("transfer failed")
	err := r.RunWithStream(context.Background(), stream, func(ctx context.Context) error {
		mustEmitProgress(t, ctx, stream, "6666666666666666", 100, 1000)
		synctest.Wait()
		time.Sleep(10 * time.Millisecond)
		mustEmitProgress(t, ctx, stream, "6666666666666666", 300, 1000)
		synctest.Wait()
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("expected boom error, got: %v", err)
	}
	if !strings.HasSuffix(out.String(), ansiClearLine) {
		t.Fatalf("error exit must clear rendered line: %q", out.String())
	}
}

func runCancelExitArmedTimerCase(t *testing.T) {
	out := &syncBytesWriter{}
	r := progressui.New(progressui.Config{Out: out, IsTTY: true, Enabled: true})
	stream := newTestOperationStream(t, "7777777777777777")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	err := r.RunWithStream(ctx, stream, func(runCtx context.Context) error {
		mustEmitProgress(t, runCtx, stream, "7777777777777777", 100, 1000)
		synctest.Wait()
		time.Sleep(10 * time.Millisecond)
		mustEmitProgress(t, runCtx, stream, "7777777777777777", 350, 1000)
		synctest.Wait()
		cancel()
		return runCtx.Err()
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got: %v", err)
	}
	if !strings.HasSuffix(out.String(), ansiClearLine) {
		t.Fatalf("cancel exit must clear rendered line: %q", out.String())
	}
}

func runInactiveRendererExitCase(t *testing.T) {
	out := &syncBytesWriter{}
	r := progressui.New(progressui.Config{Out: out, IsTTY: false, Enabled: true})
	stream := newTestOperationStream(t, "8888888888888888")
	defer stream.Close()

	sentinel := errors.New("inactive fn error")
	err := r.RunWithStream(context.Background(), stream, func(ctx context.Context) error {
		mustEmitProgress(t, ctx, stream, "8888888888888888", 500, 1000)
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("expected sentinel error from inactive RunWithStream, got: %v", err)
	}
	if out.Len() != 0 {
		t.Fatalf("inactive renderer must not write bytes: %q", out.String())
	}
}

func runFrozenCustomClockBackoffCase(t *testing.T) {
	out := &syncBytesWriter{}
	base := time.Unix(1700000000, 0)
	var fakeNano atomic.Int64
	fakeNano.Store(base.UnixNano())
	r := progressui.New(progressui.Config{
		Out:         out,
		IsTTY:       true,
		Enabled:     true,
		MinInterval: 80 * time.Millisecond,
		Clock:       func() time.Time { return time.Unix(0, fakeNano.Load()) },
	})
	stream := newTestOperationStream(t, "9999999999999999")

	err := r.RunWithStream(context.Background(), stream, func(ctx context.Context) error {
		mustEmitProgress(t, ctx, stream, "9999999999999999", 100, 1000)
		synctest.Wait()
		out.Reset()

		// Freeze clock 1ns shy of minInterval so initial wait=1ns, then leave clock frozen.
		fakeNano.Store(base.Add(80*time.Millisecond - time.Nanosecond).UnixNano())
		mustEmitProgress(t, ctx, stream, "9999999999999999", 550, 1000)
		synctest.Wait()

		// Sleep 200ms with frozen clock: must not spin or flush early.
		time.Sleep(200 * time.Millisecond)
		synctest.Wait()
		if out.Len() != 0 {
			t.Fatalf("frozen clock below minInterval must not flush: %q", out.String())
		}

		// Advance clock past minInterval and wait one backoff interval -> flushes cleanly.
		fakeNano.Store(base.Add(80 * time.Millisecond).UnixNano())
		time.Sleep(80 * time.Millisecond)
		synctest.Wait()
		if !strings.Contains(out.String(), " 55%") {
			t.Fatalf("expected 55%% flush after advancing custom clock: %q", out.String())
		}
		return nil
	})
	if err != nil {
		t.Fatalf("RunWithStream with frozen custom clock failed: %v", err)
	}
}

func TestRenderer_DrainStreamAndAttachStreamTrailingFlush(t *testing.T) {
	defer goleak.VerifyNone(t)

	t.Run("attach_stream_trailing_flush_within_80ms", func(t *testing.T) {
		synctest.Test(t, runAttachStreamTrailingFlushCase)
	})
	t.Run("drain_stream_cancel_nil_and_inactive", func(t *testing.T) {
		synctest.Test(t, runDrainStreamCancelAndEdgeCase)
	})
}

func runAttachStreamTrailingFlushCase(t *testing.T) {
	out := &syncBytesWriter{}
	r := progressui.New(progressui.Config{Out: out, IsTTY: true, Enabled: true})
	stream := newTestOperationStream(t, "aaaaaaaaaaaaaaaa")

	err := conc.RunWait(context.Background(), func(ctx context.Context, n *conc.Nursery) error {
		if gErr := n.Go(func(c context.Context) error {
			return r.AttachStream(c, stream)
		}); gErr != nil {
			return gErr
		}
		time.Sleep(5 * time.Millisecond)
		mustEmitProgress(t, ctx, stream, "aaaaaaaaaaaaaaaa", 100, 1000)
		synctest.Wait()
		if !strings.Contains(out.String(), " 10%") {
			t.Fatalf("AttachStream missing initial 10%%: %q", out.String())
		}
		out.Reset()

		time.Sleep(5 * time.Millisecond)
		mustEmitProgress(t, ctx, stream, "aaaaaaaaaaaaaaaa", 650, 1000)
		synctest.Wait()
		if out.Len() != 0 {
			t.Fatalf("5ms update should be throttled: %q", out.String())
		}

		time.Sleep(74 * time.Millisecond)
		synctest.Wait()
		if out.Len() != 0 {
			t.Fatalf("79ms elapsed should not flush early: %q", out.String())
		}

		time.Sleep(time.Millisecond)
		synctest.Wait()
		if !strings.Contains(out.String(), " 65%") {
			t.Fatalf("AttachStream trailing flush missing 65%% at 80ms: %q", out.String())
		}
		stream.Close()
		return nil
	})
	if err != nil {
		t.Fatalf("AttachStream failed: %v", err)
	}
	if !strings.HasSuffix(out.String(), ansiClearLine) {
		t.Fatalf("AttachStream Finish must clear line: %q", out.String())
	}
}

func runDrainStreamCancelAndEdgeCase(t *testing.T) {
	out := &syncBytesWriter{}
	r := progressui.New(progressui.Config{Out: out, IsTTY: true, Enabled: true})

	if err := r.DrainStream(context.Background(), nil); err != nil {
		t.Fatalf("DrainStream(nil stream) = %v, want nil", err)
	}

	stream := newTestOperationStream(t, "bbbbbbbbbbbbbbbb")
	defer stream.Close()
	var nilCtx context.Context
	if err := r.DrainStream(nilCtx, stream); !errors.Is(err, events.ErrNilContext) {
		t.Fatalf("DrainStream(nil ctx) = %v, want ErrNilContext", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	var drainErr error
	err := conc.RunWait(context.Background(), func(_ context.Context, n *conc.Nursery) error {
		if gErr := n.Go(func(context.Context) error {
			drainErr = r.DrainStream(ctx, stream)
			return nil
		}); gErr != nil {
			return gErr
		}
		time.Sleep(time.Millisecond)
		mustEmitProgress(t, context.Background(), stream, "bbbbbbbbbbbbbbbb", 100, 1000)
		synctest.Wait()
		time.Sleep(5 * time.Millisecond)
		mustEmitProgress(t, context.Background(), stream, "bbbbbbbbbbbbbbbb", 300, 1000)
		synctest.Wait()
		cancel()
		return nil
	})
	if err != nil {
		t.Fatalf("conc.RunWait failed: %v", err)
	}
	if !errors.Is(drainErr, context.Canceled) {
		t.Fatalf("DrainStream on cancel = %v, want context.Canceled", drainErr)
	}

	inactive := progressui.New(progressui.Config{Out: &bytes.Buffer{}, IsTTY: false, Enabled: true})
	s2 := newTestOperationStream(t, "cccccccccccccccc")
	s2.Close()
	if err := inactive.DrainStream(context.Background(), s2); err != nil {
		t.Fatalf("inactive DrainStream failed: %v", err)
	}
}
