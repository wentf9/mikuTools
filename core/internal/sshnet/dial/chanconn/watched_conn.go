package chanconn

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/wentf9/xops-cli/core/conc"
	"github.com/wentf9/xops-cli/core/ports"
)

const (
	watchedSmallBufCap = 4 * 1024
	watchedIOChunkCap  = 256 * 1024
)

type watchedIOReq struct {
	buf []byte
}

type watchedIOWorker struct {
	mu        sync.Mutex
	started   bool
	abandoned bool
	reqCh     chan watchedIOReq
	resCh     chan channelIOResult
	done      chan struct{}
}

type watchedIOBufPool struct {
	small  sync.Pool
	medium sync.Pool
	large  sync.Pool
}

func (p *watchedIOBufPool) tier(need int) (*sync.Pool, int) {
	switch {
	case need <= watchedSmallBufCap:
		return &p.small, watchedSmallBufCap
	case need <= MaxCopyChunk:
		return &p.medium, MaxCopyChunk
	default:
		return &p.large, watchedIOChunkCap
	}
}

func (p *watchedIOBufPool) get(need int) *[]byte {
	if need > watchedIOChunkCap {
		buf := make([]byte, need)
		return &buf
	}
	pool, tierCap := p.tier(need)
	if raw := pool.Get(); raw != nil {
		if bp, ok := raw.(*[]byte); ok && bp != nil && cap(*bp) >= need {
			*bp = (*bp)[:need]
			return bp
		}
	}
	buf := make([]byte, need, tierCap)
	return &buf
}

func (p *watchedIOBufPool) put(bp *[]byte) {
	if bp == nil {
		return
	}
	c := cap(*bp)
	*bp = (*bp)[:c]
	switch c {
	case watchedSmallBufCap:
		p.small.Put(bp)
	case MaxCopyChunk:
		p.medium.Put(bp)
	case watchedIOChunkCap:
		p.large.Put(bp)
	}
}

// WatchedConn 为不支持 SetDeadline 的 ssh.Channel 提供 O(1) 截止看门狗与半开黑洞解阻：仅在活跃 I/O 到期时中止通道，脱离读写使用独立缓冲保 -race 安全。
//
//xops:opaque
//xops:failclosed
type WatchedConn struct {
	lifeNursery *conc.Nursery
	ch          ssh.Channel
	localAddr   net.Addr
	remoteAddr  net.Addr
	clock       ports.Clock

	abortCh      chan struct{}
	abortOnce    sync.Once
	wakeCh       chan struct{}
	drainersDone chan struct{}
	watcherDone  chan struct{}

	ioBufPool   watchedIOBufPool
	readWorker  watchedIOWorker
	writeWorker watchedIOWorker

	mu            sync.Mutex
	readDeadline  time.Time
	writeDeadline time.Time
	activeReads   int
	activeWrites  int
	onClose       func()
	deadlineHit   atomic.Bool
	closed        atomic.Bool
	closeOnce     sync.Once
	closeErr      error
	valid         bool
}

func WrapChannel(
	lifeNursery *conc.Nursery,
	ch ssh.Channel,
	reqs <-chan *ssh.Request,
	localAddr, remoteAddr net.Addr,
	clk ports.Clock,
) (*WatchedConn, error) {
	if lifeNursery == nil || ch == nil {
		if ch != nil {
			_ = ch.Close()
		}
		return nil, ports.ErrClosed
	}
	wc := &WatchedConn{
		lifeNursery:  lifeNursery,
		ch:           ch,
		localAddr:    localAddr,
		remoteAddr:   remoteAddr,
		clock:        clk,
		abortCh:      make(chan struct{}),
		wakeCh:       make(chan struct{}, 1),
		drainersDone: make(chan struct{}),
		watcherDone:  make(chan struct{}),
		valid:        true,
	}
	if err := wc.startBackgroundWorkers(reqs); err != nil {
		wc.signalAbort(false)
		_ = ch.Close()
		return nil, err
	}
	return wc, nil
}

func (c *WatchedConn) startBackgroundWorkers(reqs <-chan *ssh.Request) error {
	if err := c.lifeNursery.Go(func(nCtx context.Context) error {
		defer close(c.watcherDone)
		return c.runDeadlineWatcher(nCtx)
	}); err != nil {
		close(c.watcherDone)
		close(c.drainersDone)
		return ports.ErrClosed
	}
	var rem atomic.Int32
	rem.Store(1)
	if reqs != nil {
		rem.Store(2)
	}
	doneOne := func() {
		if rem.Add(-1) == 0 {
			close(c.drainersDone)
		}
	}
	if reqs != nil {
		if err := c.lifeNursery.Go(func(context.Context) error {
			defer doneOne()
			ssh.DiscardRequests(reqs)
			return nil
		}); err != nil {
			doneOne()
			doneOne()
			return ports.ErrClosed
		}
	}
	if err := c.lifeNursery.Go(func(context.Context) error {
		defer doneOne()
		if stderr := c.ch.Stderr(); stderr != nil {
			_, _ = io.Copy(io.Discard, stderr)
		}
		return nil
	}); err != nil {
		doneOne()
		return ports.ErrClosed
	}
	return nil
}

func (c *WatchedConn) now() time.Time {
	if c.clock != nil {
		return c.clock.Now()
	}
	return time.Now()
}

func (c *WatchedConn) signalAbort(dueToDeadline bool) {
	if dueToDeadline {
		c.deadlineHit.Store(true)
	}
	c.abortOnce.Do(func() { close(c.abortCh) })
}

func (c *WatchedConn) abortForDeadline() {
	c.signalAbort(true)
	_ = c.lifeNursery.Go(func(context.Context) error {
		_ = c.ch.Close()
		return nil
	})
}

func (c *WatchedConn) notifyDeadlineWatcher() {
	select {
	case c.wakeCh <- struct{}{}:
	default:
	}
}

func (c *WatchedConn) runDeadlineWatcher(nurseryCtx context.Context) error {
	for {
		waitDur, expired := c.nextActiveDeadlineWait()
		if expired {
			c.abortForDeadline()
			return nil
		}
		if waitDur < 0 {
			select {
			case <-c.abortCh:
				return nil
			case <-nurseryCtx.Done():
				return nil
			case <-c.wakeCh:
				continue
			}
		}
		if c.waitDeadlineOrWake(nurseryCtx, waitDur) {
			return nil
		}
	}
}

func (c *WatchedConn) nextActiveDeadlineWait() (time.Duration, bool) {
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	var earliest time.Time
	if c.activeReads > 0 && !c.readDeadline.IsZero() {
		if !now.Before(c.readDeadline) {
			return 0, true
		}
		earliest = c.readDeadline
	}
	if c.activeWrites > 0 && !c.writeDeadline.IsZero() {
		if !now.Before(c.writeDeadline) {
			return 0, true
		}
		if earliest.IsZero() || c.writeDeadline.Before(earliest) {
			earliest = c.writeDeadline
		}
	}
	if earliest.IsZero() {
		return -1, false
	}
	return earliest.Sub(now), false
}

func (c *WatchedConn) waitDeadlineOrWake(nurseryCtx context.Context, d time.Duration) bool {
	if c.clock != nil {
		tm := c.clock.NewTimer(d)
		defer tm.Stop()
		select {
		case <-c.abortCh:
			return true
		case <-nurseryCtx.Done():
			return true
		case <-c.wakeCh:
			return false
		case <-tm.C():
			return false
		}
	}
	tm := time.NewTimer(d)
	defer tm.Stop()
	select {
	case <-c.abortCh:
		return true
	case <-nurseryCtx.Done():
		return true
	case <-c.wakeCh:
		return false
	case <-tm.C:
		return false
	}
}

type channelIOResult struct {
	n   int
	err error
}

func (c *WatchedConn) Read(p []byte) (int, error) {
	if err := c.checkReadyForIO(true); err != nil {
		return 0, err
	}
	if len(p) == 0 {
		return 0, nil
	}
	c.enterIO(true)
	defer c.leaveIO(true)
	return c.runDetachedRead(p)
}

func (c *WatchedConn) Write(p []byte) (int, error) {
	if err := c.checkReadyForIO(false); err != nil {
		return 0, err
	}
	if len(p) == 0 {
		return 0, nil
	}
	c.enterIO(false)
	defer c.leaveIO(false)
	return c.runDetachedWrite(p)
}

func (c *WatchedConn) checkReadyForIO(isRead bool) error {
	if c == nil || !c.valid {
		return ports.ErrClosed
	}
	if c.closed.Load() {
		return net.ErrClosed
	}
	if c.deadlineHit.Load() {
		return os.ErrDeadlineExceeded
	}
	c.mu.Lock()
	dl := c.writeDeadline
	if isRead {
		dl = c.readDeadline
	}
	c.mu.Unlock()
	if !dl.IsZero() && !c.now().Before(dl) {
		return os.ErrDeadlineExceeded
	}
	return nil
}

func (c *WatchedConn) enterIO(isRead bool) {
	c.mu.Lock()
	var notify bool
	if isRead {
		c.activeReads++
		notify = !c.readDeadline.IsZero()
	} else {
		c.activeWrites++
		notify = !c.writeDeadline.IsZero()
	}
	c.mu.Unlock()
	if notify {
		c.notifyDeadlineWatcher()
	}
}

func (c *WatchedConn) leaveIO(isRead bool) {
	c.mu.Lock()
	var notify bool
	if isRead {
		c.activeReads--
		notify = !c.readDeadline.IsZero()
	} else {
		c.activeWrites--
		notify = !c.writeDeadline.IsZero()
	}
	c.mu.Unlock()
	if notify {
		c.notifyDeadlineWatcher()
	}
}

func (c *WatchedConn) getIOBuf(need int) *[]byte {
	return c.ioBufPool.get(need)
}

func (c *WatchedConn) putIOBuf(bp *[]byte) {
	c.ioBufPool.put(bp)
}

func (c *WatchedConn) ensureIOWorkerLocked(w *watchedIOWorker, isRead bool) error {
	if w.abandoned {
		return c.abortedErr()
	}
	if w.started {
		return nil
	}
	c.mu.Lock()
	if c.closed.Load() || c.deadlineHit.Load() || c.lifeNursery.Context().Err() != nil {
		c.mu.Unlock()
		w.abandoned = true
		return c.abortedErr()
	}
	ioFn := c.ch.Write
	if isRead {
		ioFn = c.ch.Read
	}
	reqCh := make(chan watchedIOReq)
	resCh := make(chan channelIOResult, 1)
	done := make(chan struct{})
	if err := c.lifeNursery.Go(func(nCtx context.Context) error {
		defer close(done)
		c.runIOWorker(nCtx, reqCh, resCh, ioFn)
		return nil
	}); err != nil {
		c.mu.Unlock()
		w.abandoned = true
		return c.abortedErr()
	}
	w.reqCh = reqCh
	w.resCh = resCh
	w.done = done
	w.started = true
	c.mu.Unlock()
	return nil
}

func (c *WatchedConn) runIOWorker(
	nCtx context.Context,
	reqCh <-chan watchedIOReq,
	resCh chan<- channelIOResult,
	ioFn func([]byte) (int, error),
) {
	for {
		var req watchedIOReq
		select {
		case <-c.abortCh:
			return
		case <-nCtx.Done():
			return
		case req = <-reqCh:
		}
		select {
		case <-c.abortCh:
			return
		case <-nCtx.Done():
			return
		default:
		}
		n, err := ioFn(req.buf)
		select {
		case <-c.abortCh:
			return
		default:
		}
		resCh <- channelIOResult{n: n, err: err}
	}
}

func (c *WatchedConn) dispatchIOLocked(w *watchedIOWorker, buf []byte) (res channelIOResult, completed bool, err error) {
	if w.abandoned {
		return channelIOResult{}, false, c.abortedErr()
	}
	select {
	case <-c.abortCh:
		w.abandoned = true
		return channelIOResult{}, false, c.abortedErr()
	default:
	}
	select {
	case w.reqCh <- watchedIOReq{buf: buf}:
	case <-c.abortCh:
		w.abandoned = true
		return channelIOResult{}, false, c.abortedErr()
	case <-w.done:
		w.abandoned = true
		return channelIOResult{}, false, c.abortedErr()
	}
	select {
	case res = <-w.resCh:
		return res, true, nil
	case <-c.abortCh:
		w.abandoned = true
		return channelIOResult{}, false, c.abortedErr()
	case <-w.done:
		select {
		case res = <-w.resCh:
			return res, true, nil
		default:
			w.abandoned = true
			return channelIOResult{}, false, c.abortedErr()
		}
	}
}

func (c *WatchedConn) runDetachedRead(p []byte) (int, error) {
	c.readWorker.mu.Lock()
	defer c.readWorker.mu.Unlock()
	if err := c.ensureIOWorkerLocked(&c.readWorker, true); err != nil {
		return 0, err
	}
	want := min(len(p), watchedIOChunkCap)
	bp := c.getIOBuf(want)
	buf := (*bp)[:want]
	res, completed, err := c.dispatchIOLocked(&c.readWorker, buf)
	if !completed {
		return 0, err
	}
	n := min(max(res.n, 0), len(buf))
	if n > 0 {
		copy(p, buf[:n])
	}
	c.putIOBuf(bp)
	return n, c.mapIOErr(res.err)
}

func (c *WatchedConn) runDetachedWrite(p []byte) (int, error) {
	c.writeWorker.mu.Lock()
	defer c.writeWorker.mu.Unlock()
	if err := c.ensureIOWorkerLocked(&c.writeWorker, false); err != nil {
		return 0, err
	}
	bp := c.getIOBuf(min(len(p), watchedIOChunkCap))
	total := 0
	for total < len(p) {
		end := min(total+watchedIOChunkCap, len(p))
		chunk := p[total:end]
		buf := (*bp)[:len(chunk)]
		copy(buf, chunk)
		res, completed, err := c.dispatchIOLocked(&c.writeWorker, buf)
		if !completed {
			return total, err
		}
		n := min(max(res.n, 0), len(chunk))
		total += n
		if res.err != nil {
			c.putIOBuf(bp)
			return total, c.mapIOErr(res.err)
		}
		if n == 0 {
			c.putIOBuf(bp)
			return total, io.ErrShortWrite
		}
	}
	c.putIOBuf(bp)
	return total, nil
}

func (c *WatchedConn) abortedErr() error {
	if c.deadlineHit.Load() {
		return os.ErrDeadlineExceeded
	}
	return net.ErrClosed
}

func (c *WatchedConn) mapIOErr(ioErr error) error {
	if ioErr == nil {
		return nil
	}
	if c.deadlineHit.Load() {
		return os.ErrDeadlineExceeded
	}
	return ioErr
}

func (c *WatchedConn) SetOnClose(fn func()) {
	if c == nil || !c.valid || fn == nil {
		return
	}
	c.mu.Lock()
	alreadyClosed := c.closed.Load()
	if !alreadyClosed {
		c.onClose = fn
	}
	c.mu.Unlock()
	if alreadyClosed {
		fn()
	}
}

func (c *WatchedConn) Close() error {
	if c == nil || !c.valid {
		return nil
	}
	c.closeOnce.Do(func() {
		c.mu.Lock()
		c.closed.Store(true)
		cb := c.onClose
		c.onClose = nil
		readDone := c.readWorker.done
		writeDone := c.writeWorker.done
		c.mu.Unlock()
		c.signalAbort(false)
		chErr := c.ch.Close()
		if IsBenignCloseErr(chErr) {
			chErr = nil
		}
		<-c.watcherDone
		waitBoundedAll(CloseGraceTimeout, c.drainersDone, readDone, writeDone)
		if cb != nil {
			cb()
		}
		c.closeErr = chErr
	})
	return c.closeErr
}

func waitBoundedAll(grace time.Duration, chans ...<-chan struct{}) {
	needWait := false
	for _, ch := range chans {
		if ch == nil {
			continue
		}
		select {
		case <-ch:
		default:
			needWait = true
		}
	}
	if !needWait {
		return
	}
	tm := time.NewTimer(grace)
	defer tm.Stop()
	for _, ch := range chans {
		if ch == nil {
			continue
		}
		select {
		case <-ch:
		case <-tm.C:
			return
		}
	}
}

func (c *WatchedConn) CloseWrite() error {
	if c == nil || !c.valid || c.closed.Load() {
		return net.ErrClosed
	}
	return c.ch.CloseWrite()
}

func (c *WatchedConn) LocalAddr() net.Addr { return c.localAddr }

func (c *WatchedConn) RemoteAddr() net.Addr { return c.remoteAddr }

func (c *WatchedConn) SetDeadline(t time.Time) error {
	if c == nil || !c.valid || c.closed.Load() {
		return errors.Join(net.ErrClosed, ports.ErrClosed)
	}
	c.mu.Lock()
	c.readDeadline = t
	c.writeDeadline = t
	c.mu.Unlock()
	c.notifyDeadlineWatcher()
	return nil
}

func (c *WatchedConn) SetReadDeadline(t time.Time) error {
	if c == nil || !c.valid || c.closed.Load() {
		return errors.Join(net.ErrClosed, ports.ErrClosed)
	}
	c.mu.Lock()
	c.readDeadline = t
	c.mu.Unlock()
	c.notifyDeadlineWatcher()
	return nil
}

func (c *WatchedConn) SetWriteDeadline(t time.Time) error {
	if c == nil || !c.valid || c.closed.Load() {
		return errors.Join(net.ErrClosed, ports.ErrClosed)
	}
	c.mu.Lock()
	c.writeDeadline = t
	c.mu.Unlock()
	c.notifyDeadlineWatcher()
	return nil
}
