package chanconn_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"go.uber.org/goleak"
	"golang.org/x/crypto/ssh"

	"github.com/wentf9/xops-cli/core/conc"
	"github.com/wentf9/xops-cli/core/internal/sshnet/dial/chanconn"
	"github.com/wentf9/xops-cli/core/ports"
)

func TestRunWithAbortWatchdog_BackgroundAndNilAbortNoDeadlock(t *testing.T) {
	defer goleak.VerifyNone(t)

	var nilCtx context.Context
	if err := chanconn.RunWithAbortWatchdog(nilCtx, nil, func() error { return nil }); !errors.Is(err, ports.ErrNilContext) {
		t.Fatalf("nil ctx = %v, want ErrNilContext", err)
	}
	if err := chanconn.RunWithAbortWatchdog(context.Background(), nil, nil); !errors.Is(err, ports.ErrNilCallback) {
		t.Fatalf("nil op = %v, want ErrNilCallback", err)
	}

	preCanceled, cancelPre := context.WithCancel(context.Background())
	cancelPre()
	var preAborted, preOpRan atomic.Bool
	if err := chanconn.RunWithAbortWatchdog(preCanceled, func() { preAborted.Store(true) }, func() error {
		preOpRan.Store(true)
		return nil
	}); !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-canceled ctx = %v, want context.Canceled", err)
	}
	if preAborted.Load() || preOpRan.Load() {
		t.Fatalf("pre-canceled ctx must not run op or onAbort (aborted=%v op=%v)", preAborted.Load(), preOpRan.Load())
	}

	parent, cancelParent := context.WithCancel(context.Background())
	cancelParent()
	nonCancelable := []struct {
		name string
		ctx  context.Context
	}{
		{name: "Background", ctx: context.Background()},
		{name: "TODO", ctx: context.TODO()},
		{name: "WithoutCancel", ctx: context.WithoutCancel(parent)},
	}
	errOp := errors.New("op sentinel")
	for _, tc := range nonCancelable {
		var aborted atomic.Bool
		if err := chanconn.RunWithAbortWatchdog(tc.ctx, func() { aborted.Store(true) }, func() error { return nil }); err != nil {
			t.Fatalf("%s ok path err = %v", tc.name, err)
		}
		if err := chanconn.RunWithAbortWatchdog(tc.ctx, func() { aborted.Store(true) }, func() error { return errOp }); !errors.Is(err, errOp) {
			t.Fatalf("%s err path = %v, want %v", tc.name, err, errOp)
		}
		if aborted.Load() {
			t.Fatalf("%s must not invoke onAbort", tc.name)
		}
	}

	cancelCtx, cancel := context.WithCancel(context.Background())
	if err := chanconn.RunWithAbortWatchdog(cancelCtx, nil, func() error {
		cancel()
		return nil
	}); err != nil {
		t.Fatalf("nil onAbort err = %v, want nil", err)
	}
}

func TestRunWithAbortWatchdog_CancelOnAbortSyncAndGoleak(t *testing.T) {
	defer goleak.VerifyNone(t)

	ctx, cancel := context.WithCancel(context.Background())
	opRelease := make(chan struct{})
	abortContinue := make(chan struct{})
	var abortFinished atomic.Bool

	err := conc.RunWait(context.Background(), func(_ context.Context, n *conc.Nursery) error {
		if gErr := n.Go(func(context.Context) error {
			<-opRelease
			runtime.Gosched()
			close(abortContinue)
			return nil
		}); gErr != nil {
			return gErr
		}
		wErr := chanconn.RunWithAbortWatchdog(ctx, func() {
			close(opRelease)
			<-abortContinue
			abortFinished.Store(true)
		}, func() error {
			cancel()
			<-opRelease
			return context.Canceled
		})
		if !errors.Is(wErr, context.Canceled) {
			t.Errorf("RunWithAbortWatchdog = %v, want context.Canceled", wErr)
		}
		if !abortFinished.Load() {
			t.Error("RunWithAbortWatchdog returned before onAbort finished")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("RunWait: %v", err)
	}
}

func TestRunWithAbortWatchdog_PanicSafetyNoDeadlockOrLeak(t *testing.T) {
	defer goleak.VerifyNone(t)

	t.Run("UncanceledStopsAfterFunc", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		var aborted atomic.Bool
		var recovered any
		func() {
			defer func() { recovered = recover() }()
			_ = chanconn.RunWithAbortWatchdog(ctx, func() {
				aborted.Store(true)
			}, func() error {
				panic("op-boom-uncanceled")
			})
		}()
		if recovered != "op-boom-uncanceled" {
			t.Fatalf("recovered = %v, want op-boom-uncanceled", recovered)
		}
		cancel()
		runtime.Gosched()
		if aborted.Load() {
			t.Fatal("onAbort must not run after panicking op deregistered AfterFunc")
		}
	})

	t.Run("CanceledWaitsForAbortBeforeUnwinding", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		opRelease := make(chan struct{})
		abortContinue := make(chan struct{})
		var abortFinished atomic.Bool

		err := conc.RunWait(context.Background(), func(_ context.Context, n *conc.Nursery) error {
			if gErr := n.Go(func(context.Context) error {
				<-opRelease
				runtime.Gosched()
				close(abortContinue)
				return nil
			}); gErr != nil {
				return gErr
			}
			var recovered any
			func() {
				defer func() { recovered = recover() }()
				_ = chanconn.RunWithAbortWatchdog(ctx, func() {
					close(opRelease)
					<-abortContinue
					abortFinished.Store(true)
				}, func() error {
					cancel()
					<-opRelease
					panic("op-boom-canceled")
				})
			}()
			if recovered != "op-boom-canceled" {
				t.Errorf("recovered = %v, want op-boom-canceled", recovered)
			}
			if !abortFinished.Load() {
				t.Error("panic unwound before in-flight onAbort finished")
			}
			return nil
		})
		if err != nil {
			t.Fatalf("RunWait: %v", err)
		}
	})
}

func runWatchdogSynctestRound(st *testing.T, round int) {
	st.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var abortCalls atomic.Int32
	var abortActive atomic.Bool
	var opRan atomic.Bool

	err := conc.RunWait(context.Background(), func(_ context.Context, n *conc.Nursery) error {
		if gErr := n.Go(func(context.Context) error {
			if round%3 == 0 {
				time.Sleep(time.Millisecond)
			}
			cancel()
			return nil
		}); gErr != nil {
			return gErr
		}
		wErr := chanconn.RunWithAbortWatchdog(ctx, func() {
			abortActive.Store(true)
			abortCalls.Add(1)
			time.Sleep(time.Millisecond)
			abortActive.Store(false)
		}, func() error {
			opRan.Store(true)
			if round%2 == 0 {
				time.Sleep(time.Millisecond)
			}
			return nil
		})
		if abortActive.Load() {
			st.Errorf("round %d returned while onAbort still active", round)
		}
		if errors.Is(wErr, context.Canceled) {
			if opRan.Load() || abortCalls.Load() != 0 {
				st.Errorf("round %d pre-canceled ctx ran op=%v aborts=%d", round, opRan.Load(), abortCalls.Load())
			}
			return nil
		}
		if wErr != nil {
			st.Errorf("round %d unexpected err: %v", round, wErr)
		}
		if !opRan.Load() {
			st.Errorf("round %d returned nil without running op", round)
		}
		if got := abortCalls.Load(); got > 1 {
			st.Errorf("round %d onAbort called %d times, want <= 1", round, got)
		}
		return nil
	})
	if err != nil {
		st.Fatalf("round %d RunWait: %v", round, err)
	}
}

func TestRunWithAbortWatchdog_SynctestRaceStress(t *testing.T) {
	synctest.Test(t, func(st *testing.T) {
		for i := range 200 {
			runWatchdogSynctestRound(st, i)
		}
		synctest.Wait()
	})
}

type chunkTrackingChannel struct {
	mu            sync.Mutex
	maxReadLen    int
	maxWriteLen   int
	writeCalls    int
	readBuf       bytes.Buffer
	written       bytes.Buffer
	shortWriteCap int
	zeroWriteOnce bool
	closed        atomic.Bool
}

func (c *chunkTrackingChannel) Read(b []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(b) > c.maxReadLen {
		c.maxReadLen = len(b)
	}
	if c.readBuf.Len() == 0 {
		return 0, io.EOF
	}
	return c.readBuf.Read(b)
}

func (c *chunkTrackingChannel) Write(b []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.writeCalls++
	if len(b) > c.maxWriteLen {
		c.maxWriteLen = len(b)
	}
	if c.zeroWriteOnce {
		c.zeroWriteOnce = false
		return 0, nil
	}
	toWrite := b
	if c.shortWriteCap > 0 && len(toWrite) > c.shortWriteCap {
		toWrite = toWrite[:c.shortWriteCap]
	}
	return c.written.Write(toWrite)
}

func (c *chunkTrackingChannel) CloseWrite() error { return nil }
func (c *chunkTrackingChannel) Close() error {
	c.closed.Store(true)
	return nil
}
func (*chunkTrackingChannel) SendRequest(string, bool, []byte) (bool, error) { return true, nil }
func (*chunkTrackingChannel) Stderr() io.ReadWriter                          { return bytes.NewBuffer(nil) }

func makePatternBytes(size int, seed byte) []byte {
	out := make([]byte, size)
	for i := range out {
		out[i] = byte(i*31+int(seed)) ^ byte(i>>8)
	}
	return out
}

func TestWatchedConn_Large256KiBReadWriteAndShortWrites(t *testing.T) {
	defer goleak.VerifyNone(t)

	if chanconn.MaxCopyChunk != 32*1024 {
		t.Fatalf("MaxCopyChunk = %d, want %d (must stay unchanged)", chanconn.MaxCopyChunk, 32*1024)
	}

	n, err := conc.NewNursery(context.Background())
	if err != nil {
		t.Fatalf("NewNursery: %v", err)
	}
	defer func() { _ = n.Close() }()

	const size256K = 256 * 1024
	const size600K = 600 * 1024
	readPayload := makePatternBytes(size256K, 0x11)
	write256K := makePatternBytes(size256K, 0x22)
	write600K := makePatternBytes(size600K, 0x33)

	ch := &chunkTrackingChannel{}
	ch.readBuf.Write(readPayload)
	reqs := make(chan *ssh.Request)
	wc, err := chanconn.WrapChannel(n, ch, reqs, chanconn.NewAddr("tcp", "l"), chanconn.NewAddr("tcp", "r"), nil)
	if err != nil {
		t.Fatalf("WrapChannel: %v", err)
	}

	got := make([]byte, size256K)
	nr, rErr := wc.Read(got)
	if rErr != nil || nr != size256K || !bytes.Equal(got, readPayload) {
		t.Fatalf("256KiB Read: n=%d err=%v equal=%v", nr, rErr, bytes.Equal(got, readPayload))
	}
	ch.mu.Lock()
	maxR := ch.maxReadLen
	ch.mu.Unlock()
	if maxR != size256K {
		t.Fatalf("underlying ch.Read max slice len = %d, want %d", maxR, size256K)
	}

	nw, wErr := wc.Write(write256K)
	if wErr != nil || nw != size256K {
		t.Fatalf("256KiB Write: n=%d err=%v", nw, wErr)
	}
	ch.mu.Lock()
	maxW := ch.maxWriteLen
	callsAfter256 := ch.writeCalls
	ch.mu.Unlock()
	if maxW != size256K || callsAfter256 != 1 {
		t.Fatalf("256KiB Write expected single 256KiB call, got maxW=%d calls=%d", maxW, callsAfter256)
	}

	nw2, wErr2 := wc.Write(write600K)
	if wErr2 != nil || nw2 != size600K {
		t.Fatalf("600KiB Write: n=%d err=%v", nw2, wErr2)
	}
	wantAll := append(bytes.Clone(write256K), write600K...)
	ch.mu.Lock()
	gotAll := bytes.Clone(ch.written.Bytes())
	ch.mu.Unlock()
	if !bytes.Equal(gotAll, wantAll) {
		t.Fatalf("written payload mismatch: got %d bytes, want %d bytes", len(gotAll), len(wantAll))
	}

	shortPayload := makePatternBytes(70*1024, 0x44)
	ch.mu.Lock()
	ch.written.Reset()
	ch.shortWriteCap = 17 * 1024
	ch.mu.Unlock()
	if nShort, sErr := wc.Write(shortPayload); sErr != nil || nShort != len(shortPayload) {
		t.Fatalf("short-write loop: n=%d err=%v", nShort, sErr)
	}
	ch.mu.Lock()
	gotShort := bytes.Clone(ch.written.Bytes())
	ch.shortWriteCap = 0
	ch.zeroWriteOnce = true
	ch.mu.Unlock()
	if !bytes.Equal(gotShort, shortPayload) {
		t.Fatal("short-write payload corrupted")
	}

	if nZero, zErr := wc.Write([]byte("abc")); nZero != 0 || !errors.Is(zErr, io.ErrShortWrite) {
		t.Fatalf("zero-write = (%d, %v), want (0, io.ErrShortWrite)", nZero, zErr)
	}

	close(reqs)
	if err := wc.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

// blackholeChannel simulates a half-open SSH channel whose Read/Write ignore Close()
// and continue mutating/reading the provided slice until releaseCh is closed.
// Any improper pool reuse of abandoned buffers triggers Go's -race detector.
type blackholeChannel struct {
	readStarted   chan struct{}
	writeStarted  chan struct{}
	releaseCh     chan struct{}
	readOnce      sync.Once
	writeOnce     sync.Once
	releaseOnce   sync.Once
	readTouched   atomic.Bool
	writeChecksum atomic.Uint64
}

func newBlackholeChannel() *blackholeChannel {
	return &blackholeChannel{
		readStarted:  make(chan struct{}),
		writeStarted: make(chan struct{}),
		releaseCh:    make(chan struct{}),
	}
}

func (b *blackholeChannel) release() {
	b.releaseOnce.Do(func() { close(b.releaseCh) })
}

func (b *blackholeChannel) Read(p []byte) (int, error) {
	b.readOnce.Do(func() { close(b.readStarted) })
	<-b.releaseCh
	for i := range p {
		p[i] = 0xAA
	}
	b.readTouched.Store(true)
	return len(p), nil
}

func (b *blackholeChannel) Write(p []byte) (int, error) {
	b.writeOnce.Do(func() { close(b.writeStarted) })
	<-b.releaseCh
	var sum uint64
	for _, v := range p {
		sum += uint64(v)
	}
	b.writeChecksum.Store(sum)
	return len(p), nil
}

func (*blackholeChannel) CloseWrite() error                              { return nil }
func (*blackholeChannel) Close() error                                   { return nil }
func (*blackholeChannel) SendRequest(string, bool, []byte) (bool, error) { return true, nil }
func (*blackholeChannel) Stderr() io.ReadWriter                          { return bytes.NewBuffer(nil) }

func spawnBlackholeReadersAndWriters(ioN *conc.Nursery, wc *chanconn.WatchedConn, count int, readErrs, writeErrs chan<- error) error {
	for i := range count {
		if gErr := ioN.Go(func(context.Context) error {
			buf := make([]byte, 64*1024)
			_, rErr := wc.Read(buf)
			for j := range buf {
				buf[j] = byte(i + 1)
			}
			readErrs <- rErr
			return nil
		}); gErr != nil {
			return gErr
		}
		if gErr := ioN.Go(func(context.Context) error {
			buf := makePatternBytes(64*1024, byte(i+1))
			_, wErr := wc.Write(buf)
			for j := range buf {
				buf[j] ^= 0xFF
			}
			writeErrs <- wErr
			return nil
		}); gErr != nil {
			return gErr
		}
	}
	return nil
}

func assertAllDeadlineExceeded(t *testing.T, label string, ch <-chan error, count int) {
	t.Helper()
	for range count {
		if err := <-ch; !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Errorf("%s err = %v, want os.ErrDeadlineExceeded", label, err)
		}
	}
}

func TestWatchedConn_ConcurrentReadWriteDeadlineEvacuationRace(t *testing.T) {
	defer goleak.VerifyNone(t)

	n, err := conc.NewNursery(context.Background())
	if err != nil {
		t.Fatalf("NewNursery: %v", err)
	}
	defer func() { _ = n.Close() }()

	bh := newBlackholeChannel()
	reqs := make(chan *ssh.Request)
	var closeReqsOnce sync.Once
	closeReqs := func() { closeReqsOnce.Do(func() { close(reqs) }) }
	wc, err := chanconn.WrapChannel(n, bh, reqs, chanconn.NewAddr("tcp", "l"), chanconn.NewAddr("tcp", "r"), nil)
	if err != nil {
		closeReqs()
		t.Fatalf("WrapChannel: %v", err)
	}
	defer func() {
		closeReqs()
		_ = wc.Close()
		bh.release()
	}()

	const workersPerDir = 3
	readErrs := make(chan error, workersPerDir)
	writeErrs := make(chan error, workersPerDir)

	ioScopeErr := conc.RunWait(context.Background(), func(_ context.Context, ioN *conc.Nursery) error {
		if err := spawnBlackholeReadersAndWriters(ioN, wc, workersPerDir, readErrs, writeErrs); err != nil {
			return err
		}
		<-bh.readStarted
		<-bh.writeStarted
		if dErr := wc.SetDeadline(time.Now().Add(15 * time.Millisecond)); dErr != nil {
			t.Errorf("SetDeadline: %v", dErr)
		}
		assertAllDeadlineExceeded(t, "reader", readErrs, workersPerDir)
		assertAllDeadlineExceeded(t, "writer", writeErrs, workersPerDir)
		return nil
	})
	if ioScopeErr != nil {
		t.Fatalf("ioScopeErr: %v", ioScopeErr)
	}

	closeReqs()
	if cErr := wc.Close(); cErr != nil {
		t.Fatalf("Close on blackhole: %v", cErr)
	}
	bh.release()
	if err := n.Close(); err != nil {
		t.Fatalf("n.Close: %v", err)
	}
	if !bh.readTouched.Load() {
		t.Fatal("expected blackhole read to complete on abandoned buffer without racing")
	}
}

type blockingCloseChannel struct {
	closedCh chan struct{}
	once     sync.Once
}

func newBlockingCloseChannel() *blockingCloseChannel {
	return &blockingCloseChannel{closedCh: make(chan struct{})}
}

func (c *blockingCloseChannel) Read([]byte) (int, error) {
	<-c.closedCh
	return 0, io.EOF
}

func (c *blockingCloseChannel) Write([]byte) (int, error) {
	<-c.closedCh
	return 0, io.ErrClosedPipe
}

func (*blockingCloseChannel) CloseWrite() error { return nil }
func (c *blockingCloseChannel) Close() error {
	c.once.Do(func() { close(c.closedCh) })
	return nil
}
func (*blockingCloseChannel) SendRequest(string, bool, []byte) (bool, error) { return true, nil }
func (*blockingCloseChannel) Stderr() io.ReadWriter                          { return bytes.NewBuffer(nil) }

func assertDeadlineWakeupCase(st *testing.T, name string, isRead, setBeforeIO bool) {
	st.Helper()
	n, err := conc.NewNursery(context.Background())
	if err != nil {
		st.Fatalf("%s NewNursery: %v", name, err)
	}
	defer func() { _ = n.Close() }()

	ch := newBlockingCloseChannel()
	reqs := make(chan *ssh.Request)
	wc, err := chanconn.WrapChannel(n, ch, reqs, chanconn.NewAddr("tcp", "l"), chanconn.NewAddr("tcp", "r"), nil)
	if err != nil {
		close(reqs)
		st.Fatalf("%s WrapChannel: %v", name, err)
	}

	setDL := func(dl time.Time) {
		var dErr error
		if isRead {
			dErr = wc.SetReadDeadline(dl)
		} else {
			dErr = wc.SetWriteDeadline(dl)
		}
		if dErr != nil {
			st.Fatalf("%s SetDeadline: %v", name, dErr)
		}
	}

	if setBeforeIO {
		setDL(time.Now().Add(25 * time.Millisecond))
		synctest.Wait()
	}

	resCh := make(chan error, 1)
	if gErr := n.Go(func(context.Context) error {
		buf := make([]byte, 32)
		var ioErr error
		if isRead {
			_, ioErr = wc.Read(buf)
		} else {
			_, ioErr = wc.Write(buf)
		}
		resCh <- ioErr
		return nil
	}); gErr != nil {
		close(reqs)
		_ = wc.Close()
		st.Fatalf("%s n.Go: %v", name, gErr)
	}

	synctest.Wait()
	if !setBeforeIO {
		setDL(time.Now().Add(25 * time.Millisecond))
	}

	time.Sleep(25 * time.Millisecond)
	synctest.Wait()

	select {
	case ioErr := <-resCh:
		if !errors.Is(ioErr, os.ErrDeadlineExceeded) {
			st.Fatalf("%s ioErr = %v, want os.ErrDeadlineExceeded", name, ioErr)
		}
	default:
		st.Fatalf("%s missed deadline wakeup", name)
	}

	close(reqs)
	if cErr := wc.Close(); cErr != nil {
		st.Fatalf("%s Close: %v", name, cErr)
	}
}

func assertLeaveIODisarmsDeadlineWatcher(st *testing.T) {
	st.Helper()
	n, err := conc.NewNursery(context.Background())
	if err != nil {
		st.Fatalf("disarm NewNursery: %v", err)
	}
	defer func() { _ = n.Close() }()

	ch := &chunkTrackingChannel{}
	ch.readBuf.WriteString("ok1ok2")
	reqs := make(chan *ssh.Request)
	wc, err := chanconn.WrapChannel(n, ch, reqs, chanconn.NewAddr("tcp", "l"), chanconn.NewAddr("tcp", "r"), nil)
	if err != nil {
		close(reqs)
		st.Fatalf("disarm WrapChannel: %v", err)
	}
	if err := wc.SetReadDeadline(time.Now().Add(20 * time.Millisecond)); err != nil {
		st.Fatalf("disarm SetReadDeadline: %v", err)
	}
	buf := make([]byte, 3)
	if nr, rErr := wc.Read(buf); rErr != nil || nr != 3 || string(buf) != "ok1" {
		st.Fatalf("disarm Read 1: n=%d buf=%q err=%v", nr, buf, rErr)
	}
	time.Sleep(50 * time.Millisecond)
	synctest.Wait()
	if _, rErr := wc.Read(buf); !errors.Is(rErr, os.ErrDeadlineExceeded) {
		st.Fatalf("expired idle deadline Read = %v, want os.ErrDeadlineExceeded", rErr)
	}
	if _, wErr := wc.Write([]byte("still-alive")); wErr != nil {
		st.Fatalf("Write after idle read deadline passed = %v, want nil", wErr)
	}
	if err := wc.SetReadDeadline(time.Time{}); err != nil {
		st.Fatalf("clear SetReadDeadline: %v", err)
	}
	if nr, rErr := wc.Read(buf); rErr != nil || nr != 3 || string(buf) != "ok2" {
		st.Fatalf("Read after clearing idle deadline: n=%d buf=%q err=%v", nr, buf, rErr)
	}
	close(reqs)
	if cErr := wc.Close(); cErr != nil {
		st.Fatalf("disarm Close: %v", cErr)
	}
}

func TestWatchedConn_DeadlineWatcherNoMissedWakeupSynctest(t *testing.T) {
	synctest.Test(t, func(st *testing.T) {
		assertDeadlineWakeupCase(st, "Read_SetAfterEnterIO", true, false)
		assertDeadlineWakeupCase(st, "Read_SetBeforeEnterIO", true, true)
		assertDeadlineWakeupCase(st, "Write_SetAfterEnterIO", false, false)
		assertDeadlineWakeupCase(st, "Write_SetBeforeEnterIO", false, true)
		assertLeaveIODisarmsDeadlineWatcher(st)
	})
}

func TestWatchedConn_ConcurrentCloseVsLazyWorkerStartRace(t *testing.T) {
	defer goleak.VerifyNone(t)

	for range 40 {
		n, err := conc.NewNursery(context.Background())
		if err != nil {
			t.Fatalf("NewNursery: %v", err)
		}
		ch := newBlockingCloseChannel()
		reqs := make(chan *ssh.Request)
		wc, err := chanconn.WrapChannel(n, ch, reqs, chanconn.NewAddr("tcp", "l"), chanconn.NewAddr("tcp", "r"), nil)
		if err != nil {
			t.Fatalf("WrapChannel: %v", err)
		}
		start := make(chan struct{})
		scopeErr := conc.RunWait(context.Background(), func(_ context.Context, g *conc.Nursery) error {
			for range 2 {
				if e := g.Go(func(context.Context) error {
					<-start
					_, _ = wc.Read(make([]byte, 16))
					return nil
				}); e != nil {
					return e
				}
				if e := g.Go(func(context.Context) error {
					<-start
					_, _ = wc.Write([]byte("hello"))
					return nil
				}); e != nil {
					return e
				}
			}
			if e := g.Go(func(context.Context) error {
				<-start
				close(reqs)
				return wc.Close()
			}); e != nil {
				return e
			}
			close(start)
			return nil
		})
		if scopeErr != nil {
			t.Fatalf("concurrent close race err: %v", scopeErr)
		}
		if err := n.Close(); err != nil {
			t.Fatalf("n.Close: %v", err)
		}
	}
}

func runSingleWatchedConnEchoCycle(t *testing.T, n *conc.Nursery) {
	t.Helper()
	ch := newFakeSSHChannel()
	reqs := make(chan *ssh.Request)
	wc, wErr := chanconn.WrapChannel(n, ch, reqs, chanconn.NewAddr("tcp", "l"), chanconn.NewAddr("tcp", "r"), nil)
	if wErr != nil {
		close(reqs)
		t.Fatalf("WrapChannel: %v", wErr)
	}
	errEcho := conc.RunWait(context.Background(), func(_ context.Context, g *conc.Nursery) error {
		if e := g.Go(func(context.Context) error {
			buf := make([]byte, 4)
			if _, rErr := io.ReadFull(ch.peerR, buf); rErr != nil {
				return rErr
			}
			_, w2Err := ch.peerW.Write(buf)
			return w2Err
		}); e != nil {
			return e
		}
		if _, w2Err := wc.Write([]byte("abcd")); w2Err != nil {
			return w2Err
		}
		got := make([]byte, 4)
		_, rErr := io.ReadFull(wc, got)
		return rErr
	})
	if errEcho != nil {
		t.Fatalf("echo: %v", errEcho)
	}
	close(reqs)
	if cErr := wc.Close(); cErr != nil {
		t.Fatalf("wc.Close: %v", cErr)
	}
}

func assertNurseryCloseDoesNotDeadlockIO(t *testing.T) {
	t.Helper()
	n2, err := conc.NewNursery(context.Background())
	if err != nil {
		t.Fatalf("NewNursery 2: %v", err)
	}
	ch2 := &chunkTrackingChannel{}
	ch2.readBuf.WriteString("seed")
	reqs2 := make(chan *ssh.Request)
	wc2, err := chanconn.WrapChannel(n2, ch2, reqs2, chanconn.NewAddr("tcp", "l"), chanconn.NewAddr("tcp", "r"), nil)
	if err != nil {
		close(reqs2)
		t.Fatalf("WrapChannel 2: %v", err)
	}
	if _, err := wc2.Read(make([]byte, 4)); err != nil {
		t.Fatalf("seed Read: %v", err)
	}
	if _, err := wc2.Write([]byte("seed")); err != nil {
		t.Fatalf("seed Write: %v", err)
	}
	close(reqs2)
	if err := n2.Close(); err != nil {
		t.Fatalf("n2.Close: %v", err)
	}
	if _, rErr := wc2.Read(make([]byte, 4)); !errors.Is(rErr, net.ErrClosed) {
		t.Fatalf("Read after nursery close = %v, want net.ErrClosed", rErr)
	}
	if _, wErr := wc2.Write([]byte("x")); !errors.Is(wErr, net.ErrClosed) {
		t.Fatalf("Write after nursery close = %v, want net.ErrClosed", wErr)
	}
	if err := wc2.Close(); err != nil {
		t.Fatalf("wc2.Close: %v", err)
	}
}

func TestWatchedConn_CloseZeroLeakWhileNurseryOpenAndNurseryCancel(t *testing.T) {
	defer goleak.VerifyNone(t)

	n, err := conc.NewNursery(context.Background())
	if err != nil {
		t.Fatalf("NewNursery: %v", err)
	}
	defer func() { _ = n.Close() }()

	baseG := runtime.NumGoroutine()
	for range 12 {
		runSingleWatchedConnEchoCycle(t, n)
	}
	if delta := runtime.NumGoroutine() - baseG; delta > 8 {
		t.Fatalf("goroutine count grew by %d after closing 12 WatchedConns (base=%d now=%d)", delta, baseG, runtime.NumGoroutine())
	}

	assertNurseryCloseDoesNotDeadlockIO(t)
}

type loopbackFastChannel struct{}

func (*loopbackFastChannel) Read(b []byte) (int, error)                     { return len(b), nil }
func (*loopbackFastChannel) Write(b []byte) (int, error)                    { return len(b), nil }
func (*loopbackFastChannel) CloseWrite() error                              { return nil }
func (*loopbackFastChannel) Close() error                                   { return nil }
func (*loopbackFastChannel) SendRequest(string, bool, []byte) (bool, error) { return true, nil }
func (*loopbackFastChannel) Stderr() io.ReadWriter                          { return bytes.NewBuffer(nil) }

func BenchmarkWatchedConn_ReadWrite256KiB(b *testing.B) {
	n, err := conc.NewNursery(context.Background())
	if err != nil {
		b.Fatalf("NewNursery: %v", err)
	}
	defer func() { _ = n.Close() }()

	reqs := make(chan *ssh.Request)
	wc, err := chanconn.WrapChannel(n, &loopbackFastChannel{}, reqs, chanconn.NewAddr("tcp", "l"), chanconn.NewAddr("tcp", "r"), nil)
	if err != nil {
		b.Fatalf("WrapChannel: %v", err)
	}
	defer func() {
		close(reqs)
		_ = wc.Close()
	}()

	buf := make([]byte, 256*1024)
	if _, err := wc.Write(buf); err != nil {
		b.Fatalf("warmup Write: %v", err)
	}
	if _, err := wc.Read(buf); err != nil {
		b.Fatalf("warmup Read: %v", err)
	}

	b.ReportAllocs()
	b.SetBytes(int64(len(buf) * 2))
	b.ResetTimer()
	for b.Loop() {
		if _, err := wc.Write(buf); err != nil {
			b.Fatalf("Write: %v", err)
		}
		if _, err := wc.Read(buf); err != nil {
			b.Fatalf("Read: %v", err)
		}
	}
}

func BenchmarkRunWithAbortWatchdog_Background(b *testing.B) {
	ctx := context.Background()
	noopAbort := func() {}
	noopOp := func() error { return nil }
	b.ReportAllocs()
	for b.Loop() {
		if err := chanconn.RunWithAbortWatchdog(ctx, noopAbort, noopOp); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkRunWithAbortWatchdog_CancelableHotPath(b *testing.B) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	noopAbort := func() {}
	noopOp := func() error { return nil }
	b.ReportAllocs()
	for b.Loop() {
		if err := chanconn.RunWithAbortWatchdog(ctx, noopAbort, noopOp); err != nil {
			b.Fatal(err)
		}
	}
}
