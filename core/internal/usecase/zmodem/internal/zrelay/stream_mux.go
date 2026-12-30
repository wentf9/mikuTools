package zrelay

import (
	"bytes"
	"context"
	"io"
	"sync"
)

const (
	chunkStreamMaxBytes   = 64 * 1024
	maxPendingStderrBytes = 64 * 1024
)

// chunkStream is a mutex-guarded, multi-writer bounded io.Reader used for
// NormalRelay passthrough (stdout + stderr when StderrDst == nil) and
// ActiveTransfer progress rendering. Concurrent Push and Close calls never
// panic on a closed channel.
type chunkStream struct {
	mu          sync.Mutex
	queue       [][]byte
	queuedBytes int
	pending     []byte
	closed      bool
	aborted     bool

	dataCh    chan struct{}
	spaceCh   chan struct{}
	closeCh   chan struct{}
	abortCh   chan struct{}
	closeOnce sync.Once
	abortOnce sync.Once
}

func newChunkStream() *chunkStream {
	return &chunkStream{
		dataCh:  make(chan struct{}, 1),
		spaceCh: make(chan struct{}, 1),
		closeCh: make(chan struct{}),
		abortCh: make(chan struct{}),
	}
}

func signalNonBlocking(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (s *chunkStream) Push(ctx context.Context, p []byte) error {
	if len(p) == 0 {
		return nil
	}
	cp := bytes.Clone(p)
	for {
		s.mu.Lock()
		if s.closed || s.aborted {
			s.mu.Unlock()
			return io.ErrClosedPipe
		}
		if s.queuedBytes < chunkStreamMaxBytes || len(s.queue) == 0 {
			s.queue = append(s.queue, cp)
			s.queuedBytes += len(cp)
			signalNonBlocking(s.dataCh)
			s.mu.Unlock()
			return nil
		}
		s.mu.Unlock()

		select {
		case <-s.spaceCh:
		case <-s.closeCh:
			return io.ErrClosedPipe
		case <-s.abortCh:
			return io.ErrClosedPipe
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// TryPush enqueues transient progress bytes without blocking the transfer engine.
func (s *chunkStream) TryPush(p []byte) {
	if len(p) == 0 {
		return
	}
	cp := bytes.Clone(p)
	s.mu.Lock()
	if !s.closed && !s.aborted && len(s.queue) < normalStreamChCap {
		s.queue = append(s.queue, cp)
		s.queuedBytes += len(cp)
		signalNonBlocking(s.dataCh)
	}
	s.mu.Unlock()
}

func (s *chunkStream) Close() {
	s.closeOnce.Do(func() {
		s.mu.Lock()
		s.closed = true
		close(s.closeCh)
		signalNonBlocking(s.dataCh)
		s.mu.Unlock()
	})
}

func (s *chunkStream) Abort() {
	s.abortOnce.Do(func() {
		s.mu.Lock()
		s.aborted = true
		close(s.abortCh)
		signalNonBlocking(s.dataCh)
		s.mu.Unlock()
	})
}

func (s *chunkStream) Read(p []byte) (int, error) {
	for {
		s.mu.Lock()
		if len(s.pending) > 0 {
			n := copy(p, s.pending)
			s.pending = s.pending[n:]
			s.mu.Unlock()
			return n, nil
		}
		if s.aborted {
			s.mu.Unlock()
			return 0, io.EOF
		}
		if len(s.queue) > 0 {
			chunk := s.queue[0]
			s.queue[0] = nil
			s.queue = s.queue[1:]
			s.queuedBytes -= len(chunk)
			signalNonBlocking(s.spaceCh)
			n := copy(p, chunk)
			if n < len(chunk) {
				s.pending = chunk[n:]
			}
			s.mu.Unlock()
			return n, nil
		}
		if s.closed {
			s.mu.Unlock()
			return 0, io.EOF
		}
		s.mu.Unlock()

		select {
		case <-s.dataCh:
		case <-s.abortCh:
			return 0, io.EOF
		}
	}
}

func (s *chunkStream) DrainRemaining() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []byte
	if len(s.pending) > 0 {
		out = append(out, s.pending...)
		s.pending = nil
	}
	for i, chunk := range s.queue {
		out = append(out, chunk...)
		s.queue[i] = nil
	}
	s.queue = nil
	s.queuedBytes = 0
	signalNonBlocking(s.spaceCh)
	return out
}

// stderrRouter forwards remote stderr chunks to the active NormalRelay terminal
// stream when StderrDst == nil, bypassing zproto.Detector. Bytes arriving while
// cooked PickOrConfirm or raw ActiveTransfer is active are boundedly buffered
// and flushed when NormalRelay resumes so prompts and progress bars stay intact.
type stderrRouter struct {
	mu      sync.Mutex
	active  *chunkStream
	pending bytes.Buffer
}

func (r *stderrRouter) Bind(stream *chunkStream) []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.active = stream
	if r.pending.Len() == 0 {
		return nil
	}
	out := bytes.Clone(r.pending.Bytes())
	r.pending.Reset()
	return out
}

func (r *stderrRouter) Unbind(stream *chunkStream) {
	r.mu.Lock()
	if r.active == stream {
		r.active = nil
	}
	r.mu.Unlock()
}

func (r *stderrRouter) DrainPending() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.pending.Len() == 0 {
		return nil
	}
	out := bytes.Clone(r.pending.Bytes())
	r.pending.Reset()
	return out
}

func (r *stderrRouter) Write(ctx context.Context, chunk []byte) {
	if len(chunk) == 0 {
		return
	}
	// Preserve invariant: r.active != nil ==> r.pending.Len() == 0.
	// If handover closed active while Push was in flight and the next
	// NormalRelay already called Bind(nextStream), retry on nextStream
	// rather than stranding chunk in r.pending after Bind has returned.
	var failed *chunkStream
	for {
		r.mu.Lock()
		active := r.active
		if active == nil {
			r.appendPendingLocked(chunk)
			r.mu.Unlock()
			return
		}
		if active == failed {
			r.mu.Unlock()
			return
		}
		r.mu.Unlock()

		if err := active.Push(ctx, chunk); err == nil {
			return
		}
		if ctx.Err() != nil {
			return
		}
		failed = active
	}
}

func (r *stderrRouter) appendPendingLocked(chunk []byte) {
	rem := maxPendingStderrBytes - r.pending.Len()
	if rem <= 0 {
		return
	}
	if len(chunk) > rem {
		chunk = chunk[:rem]
	}
	_, _ = r.pending.Write(chunk)
}
