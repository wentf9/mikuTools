package chanconn

import (
	"context"
	"errors"
	"io"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"weak"

	"go.uber.org/goleak"
	"golang.org/x/crypto/ssh"

	"github.com/wentf9/xops-cli/core/conc"
)

type fastMemChannel struct {
	stderrClosed atomic.Bool
	stderrDone   chan struct{}
}

func newFastMemChannel() *fastMemChannel {
	return &fastMemChannel{stderrDone: make(chan struct{})}
}

func (*fastMemChannel) Read(b []byte) (int, error)                     { return len(b), nil }
func (*fastMemChannel) Write(b []byte) (int, error)                    { return len(b), nil }
func (*fastMemChannel) CloseWrite() error                              { return nil }
func (*fastMemChannel) Close() error                                   { return nil }
func (*fastMemChannel) SendRequest(string, bool, []byte) (bool, error) { return true, nil }
func (c *fastMemChannel) Stderr() io.ReadWriter {
	if c.stderrDone != nil && c.stderrClosed.CompareAndSwap(false, true) {
		close(c.stderrDone)
	}
	return nil
}

type switchableBlackholeChannel struct {
	blackhole    atomic.Bool
	readEntered  chan struct{}
	writeEntered chan struct{}
	releaseCh    chan struct{}
	readOnce     sync.Once
	writeOnce    sync.Once
	releaseOnce  sync.Once
	readTouched  atomic.Bool
	writeTouched atomic.Bool
	writeSum     atomic.Uint64
}

func newSwitchableBlackholeChannel() *switchableBlackholeChannel {
	return &switchableBlackholeChannel{
		readEntered:  make(chan struct{}),
		writeEntered: make(chan struct{}),
		releaseCh:    make(chan struct{}),
	}
}

func (c *switchableBlackholeChannel) release() {
	c.releaseOnce.Do(func() { close(c.releaseCh) })
}

func (c *switchableBlackholeChannel) Read(p []byte) (int, error) {
	if !c.blackhole.Load() {
		return len(p), nil
	}
	c.readOnce.Do(func() { close(c.readEntered) })
	<-c.releaseCh
	for i := range p {
		p[i] = 0xAA
	}
	c.readTouched.Store(true)
	return len(p), nil
}

func (c *switchableBlackholeChannel) Write(p []byte) (int, error) {
	if !c.blackhole.Load() {
		return len(p), nil
	}
	c.writeOnce.Do(func() { close(c.writeEntered) })
	<-c.releaseCh
	var sum uint64
	for _, b := range p {
		sum += uint64(b)
	}
	c.writeSum.Store(sum)
	c.writeTouched.Store(true)
	return len(p), nil
}

func (*switchableBlackholeChannel) CloseWrite() error                              { return nil }
func (*switchableBlackholeChannel) Close() error                                   { return nil }
func (*switchableBlackholeChannel) SendRequest(string, bool, []byte) (bool, error) { return true, nil }
func (*switchableBlackholeChannel) Stderr() io.ReadWriter                          { return nil }

func workerBufSnapshot(w *watchedIOWorker) (base *byte, capacity int, abandoned bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	abandoned = w.abandoned
	if w.reuseBuf == nil || cap(*w.reuseBuf) == 0 {
		return nil, 0, abandoned
	}
	full := (*w.reuseBuf)[:cap(*w.reuseBuf)]
	return &full[0], cap(full), abandoned
}

func snapshotWorkerBufWeak(w *watchedIOWorker) (weak.Pointer[byte], int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.reuseBuf == nil || cap(*w.reuseBuf) == 0 {
		return weak.Pointer[byte]{}, 0
	}
	full := (*w.reuseBuf)[:cap(*w.reuseBuf)]
	return weak.Make(&full[0]), cap(full)
}

func mustWrapTestWatchedConn(t *testing.T, n *conc.Nursery, ch ssh.Channel) (*WatchedConn, func()) {
	t.Helper()
	reqs := make(chan *ssh.Request)
	var closeReqsOnce sync.Once
	closeReqs := func() { closeReqsOnce.Do(func() { close(reqs) }) }
	wc, err := WrapChannel(n, ch, reqs, NewAddr("tcp", "l"), NewAddr("tcp", "r"), nil)
	if err != nil {
		closeReqs()
		t.Fatalf("WrapChannel: %v", err)
	}
	if fmc, ok := ch.(*fastMemChannel); ok && fmc.stderrDone != nil {
		<-fmc.stderrDone
	}
	return wc, closeReqs
}

func mustReadWriteFull(t *testing.T, label string, wc *WatchedConn, buf []byte) {
	t.Helper()
	if nr, rErr := wc.Read(buf); rErr != nil || nr != min(len(buf), watchedIOChunkCap) {
		t.Fatalf("%s Read: n=%d err=%v", label, nr, rErr)
	}
	if nw, wErr := wc.Write(buf); wErr != nil || nw != len(buf) {
		t.Fatalf("%s Write: n=%d err=%v", label, nw, wErr)
	}
}

// primePerPRuntimeCaches primes P0's per-P sudogcache and timer heap (both
// preserved across runtime.GC while GOMAXPROCS stays 1) and lets startup
// background goroutines settle before testing.AllocsPerRun(1, ...). Without
// this, WatchedConn's 3-way selects or runtime.bgscavenge resetting its sleep
// timer after runtime.GC() can trigger a one-off runtime allocation (new(sudog)
// or timers.heap append) during the single measured AllocsPerRun iteration.
func primePerPRuntimeCaches(t *testing.T, sudogCount int) {
	t.Helper()
	timers := make([]*time.Timer, 8)
	for i := range timers {
		timers[i] = time.AfterFunc(time.Hour, func() {})
	}
	for _, tm := range timers {
		tm.Stop()
	}

	release := make(chan struct{})
	ready := make(chan struct{}, sudogCount)
	err := conc.RunWait(context.Background(), func(_ context.Context, g *conc.Nursery) error {
		for range sudogCount {
			if gErr := g.Go(func(context.Context) error {
				ready <- struct{}{}
				<-release
				return nil
			}); gErr != nil {
				return gErr
			}
		}
		for range sudogCount {
			<-ready
		}
		runtime.Gosched()
		close(release)
		return nil
	})
	if err != nil {
		t.Fatalf("primePerPRuntimeCaches: %v", err)
	}
}

func assertWorkerDroppedAndAbandoned(t *testing.T, label string, w *watchedIOWorker) {
	t.Helper()
	if base, _, ab := workerBufSnapshot(w); base != nil || !ab {
		t.Fatalf("%s: base=%p abandoned=%v, want (nil, true)", label, base, ab)
	}
}

func assertWorkerRetainsSameBuf(t *testing.T, label string, w *watchedIOWorker, wantBase *byte, wantCap int) {
	t.Helper()
	gotBase, gotCap, _ := workerBufSnapshot(w)
	if gotBase != wantBase || gotCap != wantCap {
		t.Fatalf("%s buffer changed: got (%p, %d), want (%p, %d)", label, gotBase, gotCap, wantBase, wantCap)
	}
}

func TestWatchedConn_WorkerBufSurvivesGCAndZeroExtraAllocs(t *testing.T) {
	defer goleak.VerifyNone(t)
	// Keep GOMAXPROCS pinned to 1 across GC + AllocsPerRun so AllocsPerRun does
	// not shrink GOMAXPROCS via p.destroy() and wipe per-P sudogcache between rounds.
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))

	n, err := conc.NewNursery(context.Background())
	if err != nil {
		t.Fatalf("NewNursery: %v", err)
	}
	defer func() { _ = n.Close() }()

	wc, closeReqs := mustWrapTestWatchedConn(t, n, newFastMemChannel())
	defer func() {
		closeReqs()
		_ = wc.Close()
	}()
	primePerPRuntimeCaches(t, 16)

	buf := make([]byte, watchedIOChunkCap)
	mustReadWriteFull(t, "warmup", wc, buf)

	origReadBase, origReadCap, _ := workerBufSnapshot(&wc.readWorker)
	origWriteBase, origWriteCap, _ := workerBufSnapshot(&wc.writeWorker)
	if origReadBase == nil || origReadCap != watchedIOChunkCap {
		t.Fatalf("readWorker reuseBuf after warmup: base=%p cap=%d, want non-nil cap=%d", origReadBase, origReadCap, watchedIOChunkCap)
	}
	if origWriteBase == nil || origWriteCap != watchedIOChunkCap {
		t.Fatalf("writeWorker reuseBuf after warmup: base=%p cap=%d, want non-nil cap=%d", origWriteBase, origWriteCap, watchedIOChunkCap)
	}

	for round := range 5 {
		runtime.GC()
		runtime.GC()
		allocs := testing.AllocsPerRun(1, func() {
			mustReadWriteFull(t, "post-GC", wc, buf)
		})
		if allocs != 0 {
			t.Fatalf("round %d after runtime.GC(): got %.1f allocs/run, want 0", round, allocs)
		}
		assertWorkerRetainsSameBuf(t, "readWorker", &wc.readWorker, origReadBase, watchedIOChunkCap)
		assertWorkerRetainsSameBuf(t, "writeWorker", &wc.writeWorker, origWriteBase, watchedIOChunkCap)
	}

	steadyAllocs := testing.AllocsPerRun(50, func() {
		mustReadWriteFull(t, "steady", wc, buf)
	})
	if steadyAllocs != 0 {
		t.Fatalf("steady 50-run Read+Write: got %.2f allocs/run, want 0", steadyAllocs)
	}
}

func TestWatchedConn_WorkerBufTieredSizingAndReuse(t *testing.T) {
	defer goleak.VerifyNone(t)
	// Keep GOMAXPROCS pinned to 1 across GC + AllocsPerRun so AllocsPerRun does
	// not shrink GOMAXPROCS via p.destroy() and wipe per-P sudogcache between steps.
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))

	n, err := conc.NewNursery(context.Background())
	if err != nil {
		t.Fatalf("NewNursery: %v", err)
	}
	defer func() { _ = n.Close() }()

	wc, closeReqs := mustWrapTestWatchedConn(t, n, newFastMemChannel())
	defer func() {
		closeReqs()
		_ = wc.Close()
	}()
	primePerPRuntimeCaches(t, 16)

	steps := []struct {
		name    string
		size    int
		wantCap int
	}{
		{name: "small_100B", size: 100, wantCap: watchedSmallBufCap},
		{name: "small_4KiB", size: watchedSmallBufCap, wantCap: watchedSmallBufCap},
		{name: "medium_8KiB", size: 8 * 1024, wantCap: MaxCopyChunk},
		{name: "medium_32KiB", size: MaxCopyChunk, wantCap: MaxCopyChunk},
		{name: "large_64KiB", size: 64 * 1024, wantCap: watchedIOChunkCap},
		{name: "large_256KiB", size: watchedIOChunkCap, wantCap: watchedIOChunkCap},
		{name: "downsize_16B_keeps_large", size: 16, wantCap: watchedIOChunkCap},
		{name: "multi_chunk_600KiB_keeps_large", size: 600 * 1024, wantCap: watchedIOChunkCap},
	}

	var prevReadBase, prevWriteBase *byte
	var prevCap int
	for _, tc := range steps {
		p := make([]byte, tc.size)
		mustReadWriteFull(t, tc.name, wc, p)
		rBase, rCap, _ := workerBufSnapshot(&wc.readWorker)
		wBase, wCap, _ := workerBufSnapshot(&wc.writeWorker)
		if rCap != tc.wantCap || wCap != tc.wantCap {
			t.Fatalf("%s caps = (read=%d, write=%d), want %d", tc.name, rCap, wCap, tc.wantCap)
		}
		if prevCap == tc.wantCap && (rBase != prevReadBase || wBase != prevWriteBase) {
			t.Fatalf("%s unexpectedly reallocated same-tier buffer", tc.name)
		}
		prevReadBase, prevWriteBase, prevCap = rBase, wBase, tc.wantCap

		runtime.GC()
		postGCLabel := tc.name + " post-GC"
		allocs := testing.AllocsPerRun(1, func() {
			mustReadWriteFull(t, postGCLabel, wc, p)
		})
		if allocs != 0 {
			t.Fatalf("%s post-GC allocs = %.1f, want 0", tc.name, allocs)
		}
	}
}

func runBlackholeDeadlineTimeout(t *testing.T, wc *WatchedConn, bh *switchableBlackholeChannel) {
	t.Helper()
	readErrCh := make(chan error, 1)
	writeErrCh := make(chan error, 1)

	scopeErr := conc.RunWait(context.Background(), func(_ context.Context, g *conc.Nursery) error {
		if e := g.Go(func(context.Context) error {
			_, rErr := wc.Read(make([]byte, 64*1024))
			readErrCh <- rErr
			return nil
		}); e != nil {
			return e
		}
		if e := g.Go(func(context.Context) error {
			_, wErr := wc.Write(make([]byte, 64*1024))
			writeErrCh <- wErr
			return nil
		}); e != nil {
			return e
		}
		<-bh.readEntered
		<-bh.writeEntered
		if dErr := wc.SetDeadline(time.Now().Add(15 * time.Millisecond)); dErr != nil {
			t.Errorf("SetDeadline: %v", dErr)
		}
		if rErr := <-readErrCh; !errors.Is(rErr, os.ErrDeadlineExceeded) {
			t.Errorf("timed-out Read err = %v, want os.ErrDeadlineExceeded", rErr)
		}
		if wErr := <-writeErrCh; !errors.Is(wErr, os.ErrDeadlineExceeded) {
			t.Errorf("timed-out Write err = %v, want os.ErrDeadlineExceeded", wErr)
		}
		return nil
	})
	if scopeErr != nil {
		t.Fatalf("scopeErr: %v", scopeErr)
	}
}

func TestWatchedConn_AbandonedBufNotReusedAfterTimeoutRace(t *testing.T) {
	defer goleak.VerifyNone(t)

	n, err := conc.NewNursery(context.Background())
	if err != nil {
		t.Fatalf("NewNursery: %v", err)
	}
	defer func() { _ = n.Close() }()

	bh := newSwitchableBlackholeChannel()
	wc, closeReqs := mustWrapTestWatchedConn(t, n, bh)
	defer func() {
		closeReqs()
		_ = wc.Close()
		bh.release()
	}()

	// Populate both workers' reuseBuf before switching to blackhole mode.
	mustReadWriteFull(t, "warmup", wc, make([]byte, 64*1024))
	if rBase, rCap, _ := workerBufSnapshot(&wc.readWorker); rBase == nil || rCap != watchedIOChunkCap {
		t.Fatalf("expected populated readWorker reuseBuf, got (%p, %d)", rBase, rCap)
	}
	if wBase, wCap, _ := workerBufSnapshot(&wc.writeWorker); wBase == nil || wCap != watchedIOChunkCap {
		t.Fatalf("expected populated writeWorker reuseBuf, got (%p, %d)", wBase, wCap)
	}

	bh.blackhole.Store(true)
	runBlackholeDeadlineTimeout(t, wc, bh)

	// Verify both workers immediately dropped reuseBuf and marked abandoned while
	// the blackhole still holds the abandoned buffers.
	assertWorkerDroppedAndAbandoned(t, "readWorker after timeout", &wc.readWorker)
	assertWorkerDroppedAndAbandoned(t, "writeWorker after timeout", &wc.writeWorker)

	if _, rErr := wc.Read(make([]byte, 32)); !errors.Is(rErr, os.ErrDeadlineExceeded) {
		t.Fatalf("post-timeout Read err = %v, want os.ErrDeadlineExceeded", rErr)
	}
	if _, wErr := wc.Write([]byte("after")); !errors.Is(wErr, os.ErrDeadlineExceeded) {
		t.Fatalf("post-timeout Write err = %v, want os.ErrDeadlineExceeded", wErr)
	}

	closeReqs()
	if cErr := wc.Close(); cErr != nil {
		t.Fatalf("Close while blackhole active: %v", cErr)
	}
	assertWorkerDroppedAndAbandoned(t, "readWorker after Close", &wc.readWorker)
	assertWorkerDroppedAndAbandoned(t, "writeWorker after Close", &wc.writeWorker)

	// Let the abandoned worker goroutines touch their old slices; -race ensures zero reuse.
	bh.release()
	if err := n.Close(); err != nil {
		t.Fatalf("n.Close: %v", err)
	}
	if !bh.readTouched.Load() || !bh.writeTouched.Load() {
		t.Fatalf("expected blackhole read/write to finish on abandoned buffers (read=%v write=%v)",
			bh.readTouched.Load(), bh.writeTouched.Load())
	}
}

func waitWeakBufsCollected(wc *WatchedConn, rWeak, wWeak weak.Pointer[byte]) bool {
	collected := false
	for range 20 {
		runtime.GC()
		runtime.Gosched()
		if rWeak.Value() == nil && wWeak.Value() == nil {
			collected = true
			break
		}
	}
	runtime.KeepAlive(wc)
	return collected
}

func TestWatchedConn_CloseReleasesWorkerBuffersForGC(t *testing.T) {
	defer goleak.VerifyNone(t)

	n, err := conc.NewNursery(context.Background())
	if err != nil {
		t.Fatalf("NewNursery: %v", err)
	}
	defer func() { _ = n.Close() }()

	wc, closeReqs := mustWrapTestWatchedConn(t, n, &fastMemChannel{})
	mustReadWriteFull(t, "populate", wc, make([]byte, watchedIOChunkCap))

	readWeak, readCap := snapshotWorkerBufWeak(&wc.readWorker)
	writeWeak, writeCap := snapshotWorkerBufWeak(&wc.writeWorker)
	if readCap != watchedIOChunkCap || writeCap != watchedIOChunkCap {
		t.Fatalf("unexpected caps before Close: read=%d write=%d", readCap, writeCap)
	}

	// Confirm buffers stay alive across GC while conn is still open.
	runtime.GC()
	runtime.GC()
	if readWeak.Value() == nil || writeWeak.Value() == nil {
		t.Fatalf("buffers unexpectedly collected before Close (readAlive=%v writeAlive=%v)",
			readWeak.Value() != nil, writeWeak.Value() != nil)
	}

	closeReqs()
	if cErr := wc.Close(); cErr != nil {
		t.Fatalf("Close: %v", cErr)
	}
	assertWorkerDroppedAndAbandoned(t, "readWorker after Close", &wc.readWorker)
	assertWorkerDroppedAndAbandoned(t, "writeWorker after Close", &wc.writeWorker)

	// While wc itself stays strongly referenced, both 256 KiB buffers must be collectable.
	if !waitWeakBufsCollected(wc, readWeak, writeWeak) {
		t.Fatalf("worker buffers were not released for GC after Close (readAlive=%v writeAlive=%v)",
			readWeak.Value() != nil, writeWeak.Value() != nil)
	}

	// Idle WatchedConn (no Read/Write ever invoked) also closes cleanly with 0 retained buffers.
	idleWC, closeIdleReqs := mustWrapTestWatchedConn(t, n, &fastMemChannel{})
	closeIdleReqs()
	if cErr := idleWC.Close(); cErr != nil {
		t.Fatalf("idle Close: %v", cErr)
	}
	assertWorkerDroppedAndAbandoned(t, "idle readWorker after Close", &idleWC.readWorker)
	assertWorkerDroppedAndAbandoned(t, "idle writeWorker after Close", &idleWC.writeWorker)
}

func runOneConcurrentIOCloseRound(t *testing.T) {
	t.Helper()
	n, err := conc.NewNursery(context.Background())
	if err != nil {
		t.Fatalf("NewNursery: %v", err)
	}
	wc, closeReqs := mustWrapTestWatchedConn(t, n, &fastMemChannel{})
	mustReadWriteFull(t, "seed", wc, make([]byte, watchedIOChunkCap))

	scopeErr := conc.RunWait(context.Background(), func(_ context.Context, g *conc.Nursery) error {
		if e := g.Go(func(context.Context) error {
			b := make([]byte, 64*1024)
			for range 64 {
				if _, rErr := wc.Read(b); rErr != nil {
					return nil
				}
			}
			return nil
		}); e != nil {
			return e
		}
		if e := g.Go(func(context.Context) error {
			b := make([]byte, 64*1024)
			for range 64 {
				if _, wErr := wc.Write(b); wErr != nil {
					return nil
				}
			}
			return nil
		}); e != nil {
			return e
		}
		return g.Go(func(context.Context) error {
			runtime.Gosched()
			closeReqs()
			return wc.Close()
		})
	})
	if scopeErr != nil {
		t.Fatalf("concurrent active IO vs Close: %v", scopeErr)
	}
	assertWorkerDroppedAndAbandoned(t, "readWorker after concurrent Close", &wc.readWorker)
	assertWorkerDroppedAndAbandoned(t, "writeWorker after concurrent Close", &wc.writeWorker)
	if err := n.Close(); err != nil {
		t.Fatalf("n.Close: %v", err)
	}
}

func TestWatchedConn_ConcurrentActiveIOAndCloseDropsBuffersRace(t *testing.T) {
	defer goleak.VerifyNone(t)
	for range 20 {
		runOneConcurrentIOCloseRound(t)
	}
}
