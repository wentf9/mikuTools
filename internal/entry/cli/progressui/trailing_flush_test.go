package progressui

import (
	"bytes"
	"context"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"go.uber.org/goleak"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/domain/fsm"
	"github.com/wentf9/xops-cli/core/domain/security"
	"github.com/wentf9/xops-cli/core/events"
)

type whiteboxSyncBuf struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *whiteboxSyncBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *whiteboxSyncBuf) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func mustWhiteboxStreamAndEvent(t *testing.T, opHex string, done, total uint64) (*events.OperationStream, *events.TransferProgressEvent) {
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
		OperationBuffer: 8,
	})
	if err != nil {
		t.Fatalf("NewOperationStream: %v", err)
	}
	meta, err := events.NewEventMeta(events.EventMetaSpec{
		TraceID: tr, OperationID: algebraic.Some(op), OccurredAt: time.Unix(1700000000, 0).UTC(), Seq: 1,
	})
	if err != nil {
		t.Fatalf("NewEventMeta: %v", err)
	}
	ev, err := events.NewTransferProgressEvent(events.TransferProgressSpec{
		Meta:             meta,
		TransferID:       op,
		Direction:        fsm.TransferDirectionUpload,
		BytesTransferred: done,
		TotalBytes:       total,
		RateBytesPerSec:  500,
		Elapsed:          algebraic.FromStdDuration(time.Second),
		Stage:            "transfer",
	})
	if err != nil {
		t.Fatalf("NewTransferProgressEvent: %v", err)
	}
	return stream, ev
}

func TestRenderer_NonPositiveMinIntervalAndPreexistingDirtyGuards(t *testing.T) {
	defer goleak.VerifyNone(t)

	for _, interval := range []time.Duration{0, -10 * time.Millisecond} {
		out := &whiteboxSyncBuf{}
		r := &Renderer{
			out:         out,
			active:      true,
			clock:       time.Now,
			width:       80,
			barWidth:    10,
			minInterval: interval,
			items:       make(map[string]transferEntry),
		}
		stream, ev := mustWhiteboxStreamAndEvent(t, "1111111111111111", 500, 1000)

		if err := r.RunWithStream(context.Background(), stream, func(ctx context.Context) error {
			return stream.Emit(ctx, ev)
		}); err != nil {
			t.Fatalf("RunWithStream(minInterval=%v) failed: %v", interval, err)
		}
		if !strings.Contains(out.String(), " 50%") {
			t.Fatalf("RunWithStream(minInterval=%v) missing 50%%: %q", interval, out.String())
		}

		// Direct TickFlush on minInterval <= 0 with dirty state must render cleanly and not return positive wait.
		r.HandleProgress(ev)
		r.mu.Lock()
		r.dirty = true
		r.mu.Unlock()
		wait, _, needWait := r.tickFlushOrDelay()
		if needWait || wait != 0 {
			t.Fatalf("minInterval=%v tickFlushOrDelay returned wait=%v needWait=%v, want 0/false", interval, wait, needWait)
		}
	}

	// Pre-existing dirty state with drained dirtyCh before RunWithStream starts must still flush within minInterval.
	synctest.Test(t, func(t *testing.T) {
		out := &whiteboxSyncBuf{}
		r := New(Config{
			Out:         out,
			IsTTY:       true,
			Enabled:     true,
			MinInterval: 80 * time.Millisecond,
		})
		stream, ev1 := mustWhiteboxStreamAndEvent(t, "2222222222222222", 100, 1000)
		_, ev2 := mustWhiteboxStreamAndEvent(t, "2222222222222222", 750, 1000)

		r.HandleProgress(ev1)
		time.Sleep(10 * time.Millisecond)
		r.HandleProgress(ev2) // throttled, dirty=true
		// Drain dirtyCh before RunWithStream to verify initial step(false) check handles pre-existing dirty.
		select {
		case <-r.dirtyCh:
		default:
		}
		out.mu.Lock()
		out.buf.Reset()
		out.mu.Unlock()

		if err := r.RunWithStream(context.Background(), stream, func(context.Context) error {
			time.Sleep(70 * time.Millisecond)
			synctest.Wait()
			if !strings.Contains(out.String(), " 75%") {
				t.Fatalf("pre-existing dirty 75%% did not flush at 80ms: %q", out.String())
			}
			return nil
		}); err != nil {
			t.Fatalf("RunWithStream failed: %v", err)
		}
	})
}
