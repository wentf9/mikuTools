package zrelay

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wentf9/xops-cli/core/conc"
	"github.com/wentf9/xops-cli/core/ports"
)

const (
	remoteReadBufBytes = 8192
	remoteChunkCap     = 16
)

var _ ports.ContextReader = (*BufferedContextReader)(nil)

type remoteChunk struct {
	data []byte
	err  error
}

// BufferedContextReader wraps an SSH session's remoteOut stream as a
// persistent, single-owner ports.ContextReader with zero-loss Unread pushback
// across NormalRelay, PickOrConfirm, and ActiveTransfer phase transitions.
//
// When src does not natively implement ports.ContextReader, a single scoped
// pump goroutine reads src into a bounded channel for the lifetime of the SSH
// session so phase handovers never spawn competing readers on remoteOut.
type BufferedContextReader struct {
	src     io.Reader
	direct  ports.ContextReader
	chunks  chan remoteChunk
	stopCh  chan struct{}
	stopOne sync.Once

	mu      sync.Mutex
	unread  []byte
	rem     []byte
	termErr error

	activeReaders atomic.Int32
	maxConcurrent atomic.Int32
}

// NewBufferedContextReader constructs a persistent buffered reader over src.
func NewBufferedContextReader(src io.Reader) *BufferedContextReader {
	r := &BufferedContextReader{
		src:    src,
		stopCh: make(chan struct{}),
	}
	if cr, ok := src.(ports.ContextReader); ok {
		r.direct = cr
	} else {
		r.chunks = make(chan remoteChunk, remoteChunkCap)
	}
	return r
}

// StartPump launches the single session-lifetime reader pump in n when src
// does not already implement ports.ContextReader.
func (r *BufferedContextReader) StartPump(n *conc.Nursery) error {
	if r == nil || r.direct != nil || r.src == nil {
		return nil
	}
	return n.Go(func(context.Context) error {
		r.pump()
		return nil
	})
}

// Stop signals the internal reader pump to exit without touching src.
func (r *BufferedContextReader) Stop() {
	if r == nil {
		return
	}
	r.stopOne.Do(func() { close(r.stopCh) })
}

// Unread prepends data to the front of the unread buffer so the next consumer
// observes those exact bytes before any newly read data from remoteOut.
func (r *BufferedContextReader) Unread(data []byte) {
	if r == nil || len(data) == 0 {
		return
	}
	cp := bytes.Clone(data)
	r.mu.Lock()
	if len(r.unread) == 0 {
		r.unread = cp
	} else {
		merged := make([]byte, len(cp)+len(r.unread))
		copy(merged, cp)
		copy(merged[len(cp):], r.unread)
		r.unread = merged
	}
	r.mu.Unlock()
}

// ActiveReaders returns the instantaneous number of goroutines inside ReadContext.
func (r *BufferedContextReader) ActiveReaders() int32 {
	if r == nil {
		return 0
	}
	return r.activeReaders.Load()
}

// MaxConcurrentReaders returns the high-water mark of concurrent ReadContext
// callers observed over the reader's lifetime (always <= 1 under single ownership).
func (r *BufferedContextReader) MaxConcurrentReaders() int32 {
	if r == nil {
		return 0
	}
	return r.maxConcurrent.Load()
}

func (r *BufferedContextReader) trackReaderEnter() {
	cur := r.activeReaders.Add(1)
	for {
		prev := r.maxConcurrent.Load()
		if cur <= prev {
			return
		}
		if r.maxConcurrent.CompareAndSwap(prev, cur) {
			return
		}
	}
}

func (r *BufferedContextReader) trackReaderLeave() {
	r.activeReaders.Add(-1)
}

func (r *BufferedContextReader) pump() {
	defer close(r.chunks)
	var buf [remoteReadBufBytes]byte
	for {
		n, err := r.src.Read(buf[:])
		if n > 0 {
			cp := make([]byte, n)
			copy(cp, buf[:n])
			select {
			case r.chunks <- remoteChunk{data: cp}:
			case <-r.stopCh:
				return
			}
		}
		if err != nil {
			select {
			case r.chunks <- remoteChunk{err: err}:
			case <-r.stopCh:
			}
			return
		}
	}
}

// Read delegates to ReadContext with context.Background().
func (r *BufferedContextReader) Read(p []byte) (int, error) {
	return r.ReadContext(context.Background(), p)
}

// ReadContext reads the next available bytes from unread pushback, buffered
// remainder, or the underlying remote stream, unblocking promptly on ctx.Done().
func (r *BufferedContextReader) ReadContext(ctx context.Context, p []byte) (int, error) {
	if ctx == nil {
		return 0, ports.ErrNilContext
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if len(p) == 0 {
		return 0, nil
	}
	r.trackReaderEnter()
	defer r.trackReaderLeave()

	if n, err, done := r.popBuffered(p); done {
		return n, err
	}
	if r.direct != nil {
		return r.direct.ReadContext(ctx, p)
	}
	if r.chunks == nil {
		return 0, io.EOF
	}
	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	case ch, ok := <-r.chunks:
		if !ok {
			r.setTermErr(io.EOF)
			return 0, io.EOF
		}
		return r.consumeChunk(p, ch)
	}
}

func (r *BufferedContextReader) popBuffered(p []byte) (int, error, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.unread) > 0 {
		n := copy(p, r.unread)
		r.unread = r.unread[n:]
		return n, nil, true
	}
	if len(r.rem) > 0 {
		n := copy(p, r.rem)
		r.rem = r.rem[n:]
		return n, nil, true
	}
	if r.termErr != nil {
		return 0, r.termErr, true
	}
	return 0, nil, false
}

func (r *BufferedContextReader) setTermErr(err error) {
	r.mu.Lock()
	if r.termErr == nil {
		r.termErr = err
	}
	r.mu.Unlock()
}

func (r *BufferedContextReader) consumeChunk(p []byte, ch remoteChunk) (int, error) {
	if len(ch.data) > 0 {
		n := copy(p, ch.data)
		r.mu.Lock()
		if n < len(ch.data) {
			r.rem = ch.data[n:]
		}
		if ch.err != nil && r.termErr == nil {
			r.termErr = ch.err
		}
		r.mu.Unlock()
		return n, nil
	}
	err := cmp.Or(ch.err, io.EOF)
	r.setTermErr(err)
	return 0, err
}

var errReadTimedOut = errors.New("zrelay: read timed out")

// ReadContextTimeout performs a single bounded ReadContext using clk.NewTimer.
// When the timer fires while ctx is still live, it returns (0, true, nil).
func (r *BufferedContextReader) ReadContextTimeout(
	ctx context.Context,
	clk ports.Clock,
	timeout time.Duration,
	p []byte,
) (int, bool, error) {
	if timeout <= 0 || clk == nil {
		n, err := r.ReadContext(ctx, p)
		return n, false, err
	}
	readCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	var (
		n   int
		err error
	)
	scopeErr := conc.RunScoped(ctx, func(_ context.Context, nursery *conc.Nursery) error {
		timer := clk.NewTimer(timeout)
		if gErr := nursery.Go(func(tCtx context.Context) error {
			defer timer.Stop()
			select {
			case <-timer.C():
				cancel(errReadTimedOut)
			case <-tCtx.Done():
			}
			return nil
		}); gErr != nil {
			timer.Stop()
			return gErr
		}
		n, err = r.ReadContext(readCtx, p)
		return nil
	})
	if n == 0 && errors.Is(context.Cause(readCtx), errReadTimedOut) && ctx.Err() == nil {
		return 0, true, nil
	}
	if n == 0 && err == nil && scopeErr != nil {
		return 0, false, scopeErr
	}
	return n, false, err
}
