package xfrcore

import (
	"context"
	"math"
	"testing"
	"time"

	"go.uber.org/goleak"

	"github.com/wentf9/xops-cli/core/conc"
	"github.com/wentf9/xops-cli/core/domain/fsm"
	"github.com/wentf9/xops-cli/core/domain/security"
	"github.com/wentf9/xops-cli/core/events"
	"github.com/wentf9/xops-cli/core/internal/sim"
)

func TestRateTracker_ZeroElapsedAndNilSafety(t *testing.T) {
	defer goleak.VerifyNone(t)

	var nilTracker *RateTracker
	base := sim.DefaultBaseTime()
	nilTracker.Add(base, 1024)
	if got := nilTracker.Rate(base); got != 0 {
		t.Fatalf("nilTracker.Rate = %d, want 0", got)
	}
	if got := nilTracker.Record(base, 1024); got != 0 {
		t.Fatalf("nilTracker.Record = %d, want 0", got)
	}

	lazy := NewRateTracker(time.Time{})
	lazy.Add(time.Time{}, 512)
	if got := lazy.Rate(time.Time{}); got != 0 {
		t.Fatalf("lazy.Rate(zero) = %d, want 0", got)
	}

	rt := NewRateTracker(base)
	if got := rt.Record(base, 4096); got != 0 {
		t.Fatalf("Record(zero elapsed) = %d, want 0", got)
	}
	if got := rt.Record(base.Add(-50*time.Millisecond), 4096); got != 0 {
		t.Fatalf("Record(negative elapsed) = %d, want 0", got)
	}
	if got := rt.Rate(base.Add(200 * time.Millisecond)); got != 40960 {
		t.Fatalf("Rate(200ms) = %d, want 40960", got)
	}
}

func TestRateTracker_ColdStartCumulativeFallback(t *testing.T) {
	defer goleak.VerifyNone(t)

	t0 := sim.DefaultBaseTime()
	rt := NewRateTracker(t0)

	if got := rt.Record(t0.Add(100*time.Millisecond), 100_000); got != 1_000_000 {
		t.Fatalf("cold-start 100ms rate = %d, want 1000000", got)
	}
	if got := rt.Record(t0.Add(400*time.Millisecond), 300_000); got != 1_000_000 {
		t.Fatalf("cold-start 400ms rate = %d, want 1000000", got)
	}
	if got := rt.Record(t0.Add(500*time.Millisecond), 100_000); got != 1_000_000 {
		t.Fatalf("500ms transition rate = %d, want 1000000", got)
	}
}

func TestRateTracker_SlidingWindowConstantDropAndBurst(t *testing.T) {
	defer goleak.VerifyNone(t)
	t.Run("constant_rate_across_bucket_boundaries", testRateConstantAcrossBoundaries)
	t.Run("stall_decays_to_zero_after_2s", testRateStallDecay)
	t.Run("burst_and_drop_adapt_within_2s_window", testRateBurstAndDrop)
	t.Run("overflow_saturation", testRateOverflowSaturation)
}

func testRateConstantAcrossBoundaries(t *testing.T) {
	t0 := sim.DefaultBaseTime()
	rt := NewRateTracker(t0)
	for step := 1; step <= 24; step++ {
		now := t0.Add(time.Duration(step) * 125 * time.Millisecond)
		rt.Add(now.Add(-time.Millisecond), 125_000)
		if got := rt.Rate(now); got != 1_000_000 {
			t.Fatalf("step=%d (%v): rate = %d, want 1000000", step, now.Sub(t0), got)
		}
	}
	mid := t0.Add(24*125*time.Millisecond + 62500*time.Microsecond)
	rt.Add(mid, 62_500)
	if got := rt.Rate(mid); got != 1_000_000 {
		t.Fatalf("mid-bucket rate = %d, want 1000000", got)
	}
}

func testRateStallDecay(t *testing.T) {
	t0 := sim.DefaultBaseTime()
	rt := NewRateTracker(t0)
	for step := range 16 {
		rt.Add(t0.Add(time.Duration(step)*125*time.Millisecond), 125_000)
	}
	if got := rt.Rate(t0.Add(2 * time.Second)); got == 0 {
		t.Fatalf("expected non-zero rate right after active period")
	}
	midStall := rt.Rate(t0.Add(3 * time.Second))
	if midStall == 0 || midStall >= 900_000 {
		t.Fatalf("expected decayed non-zero rate at +1s stall, got %d", midStall)
	}
	if got := rt.Rate(t0.Add(4125 * time.Millisecond)); got != 0 {
		t.Fatalf("expected 0 rate after >2s stall, got %d", got)
	}
}

func testRateBurstAndDrop(t *testing.T) {
	t0 := sim.DefaultBaseTime()
	rt := NewRateTracker(t0)
	for step := range 24 {
		rt.Add(t0.Add(time.Duration(step)*125*time.Millisecond), 12_500)
	}
	for step := 24; step < 40; step++ {
		rt.Add(t0.Add(time.Duration(step)*125*time.Millisecond), 1_250_000)
	}
	if got := rt.Rate(t0.Add(5 * time.Second)); got != 10_000_000 {
		t.Fatalf("burst rate = %d, want 10000000", got)
	}
	for step := 40; step < 56; step++ {
		rt.Add(t0.Add(time.Duration(step)*125*time.Millisecond), 62_500)
	}
	if got := rt.Rate(t0.Add(7 * time.Second)); got != 500_000 {
		t.Fatalf("dropped rate = %d, want 500000", got)
	}
	rt.Add(t0.Add(2*time.Second), 99_999_999)
	if got := rt.Rate(t0.Add(7 * time.Second)); got != 500_000 {
		t.Fatalf("stale write corrupted rate: got %d, want 500000", got)
	}
}

func testRateOverflowSaturation(t *testing.T) {
	t0 := sim.DefaultBaseTime()
	rt := NewRateTracker(t0)
	rt.Add(t0.Add(time.Nanosecond), math.MaxUint64)
	if got := rt.Rate(t0.Add(time.Nanosecond)); got != math.MaxUint64 {
		t.Fatalf("overflow saturation rate = %d, want MaxUint64", got)
	}
}

func TestRateTracker_ConcurrentRace(t *testing.T) {
	defer goleak.VerifyNone(t)

	t0 := sim.DefaultBaseTime()
	rt := NewRateTracker(t0)
	if err := conc.RunWait(context.Background(), func(_ context.Context, n *conc.Nursery) error {
		for g := range 8 {
			worker := g
			if err := n.Go(func(context.Context) error {
				for i := range 200 {
					now := t0.Add(time.Duration(i*15+worker) * time.Millisecond)
					rt.Add(now, 4096)
					_ = rt.Rate(now)
					_ = rt.Record(now.Add(time.Millisecond), 1024)
				}
				return nil
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("conc.RunWait: %v", err)
	}
	if got := rt.Rate(t0.Add(3200 * time.Millisecond)); got == 0 {
		t.Fatalf("expected non-zero rate after concurrent additions")
	}
}

func mustTestEmitter(t *testing.T, clk *sim.SimClock) (*Emitter, *events.OperationStream, security.OperationID) {
	t.Helper()
	tid, err := security.ParseTraceID("trace-rate-test")
	if err != nil {
		t.Fatalf("ParseTraceID: %v", err)
	}
	opID, err := security.ParseOperationID("0123456789abcdef")
	if err != nil {
		t.Fatalf("ParseOperationID: %v", err)
	}
	stream, err := events.NewOperationStream(events.OperationStreamConfig{
		TraceID:         tid,
		OperationID:     opID,
		OperationBuffer: 256,
	})
	if err != nil {
		t.Fatalf("NewOperationStream: %v", err)
	}
	em := NewEmitter(stream, clk, tid, opID, security.CapabilityTransfer, "node-a")
	if em == nil {
		t.Fatalf("NewEmitter returned nil")
	}
	return em, stream, opID
}

func popAvailableProgress(t *testing.T, stream *events.OperationStream) []*events.TransferProgressEvent {
	t.Helper()
	var out []*events.TransferProgressEvent
	for {
		st := stream.Stats()
		if st.BufferedOperations == 0 && st.PendingCoalescedKeys == 0 {
			return out
		}
		ev, ok, err := stream.Next(context.Background())
		if err != nil {
			t.Fatalf("OperationStream.Next: %v", err)
		}
		if !ok {
			return out
		}
		if tp, isTP := ev.(*events.TransferProgressEvent); isTP {
			out = append(out, tp)
		}
	}
}

func drainProgressEvents(t *testing.T, stream *events.OperationStream) []*events.TransferProgressEvent {
	t.Helper()
	stream.Close()
	var out []*events.TransferProgressEvent
	for {
		ev, ok, err := stream.Next(context.Background())
		if err != nil {
			t.Fatalf("OperationStream.Next: %v", err)
		}
		if !ok {
			return out
		}
		if tp, isTP := ev.(*events.TransferProgressEvent); isTP {
			out = append(out, tp)
		}
	}
}

func TestEmitter_SlidingWindowRateIsolationAndResumeBaseline(t *testing.T) {
	defer goleak.VerifyNone(t)
	t.Run("dir_and_file_progress_isolated_on_same_emitter", testEmitterDirFileIsolation)
	t.Run("resume_initial_frame_does_not_spike_rate", testEmitterResumeInitialFrame)
	t.Run("mid_transfer_fresh_emitter_falls_back_to_cumulative", testEmitterMidTransferFallback)
	t.Run("concurrent_dir_progress_workers_race_free", testEmitterConcurrentDirProgress)
	t.Run("out_of_order_workers_and_sequential_multi_file_reuse", testEmitterOutOfOrderAndMultiFile)
}

func testEmitterDirFileIsolation(t *testing.T) {
	ctx := context.Background()
	t0 := sim.DefaultBaseTime()
	clk := sim.NewSimClock(t0)
	em, stream, opID := mustTestEmitter(t, clk)

	clk.Advance(100 * time.Millisecond)
	em.EmitProgress(ctx, opID, fsm.TransferDirectionUpload, 100_000, 1_000_000, 1, t0, "uploading")
	evs := popAvailableProgress(t, stream)
	em.EmitDirProgress(ctx, opID, fsm.TransferDirectionUpload, DirProgressSnapshot{
		BytesTransferred:     500_000,
		TotalBytes:           5_000_000,
		ChunksCompleted:      5,
		FilePath:             "a.bin",
		FileBytesTransferred: 100_000,
		FileTotalBytes:       1_000_000,
		FilesCompleted:       0,
		FilesTotal:           5,
	}, t0, "uploading")
	evs = append(evs, drainProgressEvents(t, stream)...)

	if len(evs) != 2 {
		t.Fatalf("got %d progress events, want 2", len(evs))
	}
	if evs[0].RateBytesPerSec() != 1_000_000 {
		t.Fatalf("single-file rate = %d, want 1000000", evs[0].RateBytesPerSec())
	}
	if evs[1].RateBytesPerSec() != 5_000_000 {
		t.Fatalf("dir-aggregate rate = %d, want 5000000", evs[1].RateBytesPerSec())
	}
}

func testEmitterResumeInitialFrame(t *testing.T) {
	ctx := context.Background()
	t0 := sim.DefaultBaseTime()
	clk := sim.NewSimClock(t0)
	em, stream, opID := mustTestEmitter(t, clk)

	const resumed = 80 << 20
	const total = 100 << 20
	clk.Advance(time.Millisecond)
	em.EmitProgressWithDelta(ctx, opID, fsm.TransferDirectionDownload, resumed, total, 0, 0, t0, "downloading")
	evs := popAvailableProgress(t, stream)
	clk.Advance(99 * time.Millisecond)
	em.EmitProgressWithDelta(ctx, opID, fsm.TransferDirectionDownload, resumed+(1<<20), total, 1, 1<<20, t0, "downloading")
	evs = append(evs, drainProgressEvents(t, stream)...)

	if len(evs) != 2 {
		t.Fatalf("got %d progress events, want 2", len(evs))
	}
	if evs[0].RateBytesPerSec() != 0 {
		t.Fatalf("initial resumed frame rate = %d, want 0", evs[0].RateBytesPerSec())
	}
	if wantRate := uint64(10 << 20); evs[1].RateBytesPerSec() != wantRate {
		t.Fatalf("post-resume wire rate = %d, want %d", evs[1].RateBytesPerSec(), wantRate)
	}
}

func testEmitterMidTransferFallback(t *testing.T) {
	ctx := context.Background()
	t0 := sim.DefaultBaseTime()
	clk := sim.NewSimClock(t0.Add(5 * time.Second))
	em, stream, opID := mustTestEmitter(t, clk)

	em.EmitProgress(ctx, opID, fsm.TransferDirectionUpload, 5_000_000, 10_000_000, 5, t0, "streaming")
	evs := drainProgressEvents(t, stream)
	if len(evs) != 1 || evs[0].RateBytesPerSec() != 1_000_000 {
		t.Fatalf("mid-transfer emitter events=%+v, want 1 event with rate 1000000", evs)
	}
}

func testEmitterConcurrentDirProgress(t *testing.T) {
	ctx := context.Background()
	t0 := sim.DefaultBaseTime()
	clk := sim.NewSimClock(t0)
	em, stream, opID := mustTestEmitter(t, clk)
	dp := NewDirProgress(4*100_000, 4)

	if err := conc.RunWait(ctx, func(_ context.Context, n *conc.Nursery) error {
		for range 4 {
			if err := n.Go(func(c context.Context) error {
				for step := 1; step <= 10; step++ {
					clk.Advance(10 * time.Millisecond)
					dp.AddBytes(c, em, opID, fsm.TransferDirectionUpload, "file.bin", 10_000, uint64(step*10_000), 100_000, 1, t0, "uploading")
				}
				dp.MarkFileCompleted(c, em, opID, fsm.TransferDirectionUpload, "file.bin", 100_000, t0, "uploading")
				return nil
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("conc.RunWait: %v", err)
	}
	evs := drainProgressEvents(t, stream)
	if len(evs) == 0 {
		t.Fatalf("expected progress events from concurrent DirProgress workers")
	}
	last := evs[len(evs)-1]
	if last.BytesTransferred() != 400_000 || last.FilesCompleted() != 4 {
		t.Fatalf("final dir progress = %d bytes / %d files, want 400000 / 4", last.BytesTransferred(), last.FilesCompleted())
	}
}

func testEmitterOutOfOrderAndMultiFile(t *testing.T) {
	ctx := context.Background()
	t0 := sim.DefaultBaseTime()
	clk := sim.NewSimClock(t0)
	em, stream, opID := mustTestEmitter(t, clk)

	clk.Advance(200 * time.Millisecond)
	em.EmitProgress(ctx, opID, fsm.TransferDirectionUpload, 400_000, 1_000_000, 2, t0, "uploading")
	evs := popAvailableProgress(t, stream)
	em.EmitProgress(ctx, opID, fsm.TransferDirectionUpload, 200_000, 1_000_000, 1, t0, "uploading")
	evs = append(evs, popAvailableProgress(t, stream)...)
	clk.Advance(200 * time.Millisecond)
	em.EmitProgress(ctx, opID, fsm.TransferDirectionUpload, 1_000_000, 1_000_000, 5, t0, "uploading")
	evs = append(evs, popAvailableProgress(t, stream)...)
	clk.Advance(200 * time.Millisecond)
	em.EmitProgress(ctx, opID, fsm.TransferDirectionUpload, 500_000, 2_000_000, 1, t0, "relay")
	evs = append(evs, drainProgressEvents(t, stream)...)

	if len(evs) != 4 {
		t.Fatalf("got %d events, want 4", len(evs))
	}
	if evs[0].RateBytesPerSec() != 2_000_000 || evs[1].RateBytesPerSec() != 2_000_000 {
		t.Fatalf("out-of-order rates = %d, %d; want 2000000, 2000000", evs[0].RateBytesPerSec(), evs[1].RateBytesPerSec())
	}
	if evs[3].RateBytesPerSec() != 2_500_000 {
		t.Fatalf("sequential file 2 rate = %d, want 2500000", evs[3].RateBytesPerSec())
	}
}
