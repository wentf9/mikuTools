package main

import (
	"context"
	"os"
	"os/signal"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/wentf9/xops-cli/core/conc"
	"github.com/wentf9/xops-cli/internal/host/sys"
)

const (
	posixSignalExitBase = 128
	posixSIGINTNumber   = 2
	exitCodeSIGINT      = posixSignalExitBase + posixSIGINTNumber
)

type sigIntLease struct {
	id uint64
	ch chan struct{} // nil represents a pause/shield lease suppressing rootCtx cancel & outer lease delivery
}

//xops:opaque
type sigIntRouter struct {
	cancelRoot  context.CancelFunc
	interrupted atomic.Bool
	mu          sync.Mutex
	nextLeaseID uint64
	leases      []sigIntLease
	syncCh      chan chan struct{}
	watchDone   chan struct{}
}

func newSigIntRouter(cancelRoot context.CancelFunc) *sigIntRouter {
	return &sigIntRouter{cancelRoot: cancelRoot}
}

func (r *sigIntRouter) AcquireInterruptChannel() (ch <-chan struct{}, release func()) {
	if r == nil {
		return nil, func() {}
	}
	ownedCh := make(chan struct{}, 1)
	id := r.pushLease(ownedCh)
	var once sync.Once
	return ownedCh, func() {
		once.Do(func() {
			r.syncInterruptWatcher()
			r.releaseLease(id)
		})
	}
}

// PauseInterrupts pushes a shield lease that suppresses SIGINT root-context
// cancellation and outer-lease delivery while a foreground interactive child
// (such as $EDITOR, standalone or nested inside --repl :edit) owns the TTY.
// Calling the returned resume function is idempotent and restores the prior
// active lease (or default root cancellation when no outer lease remains).
func (r *sigIntRouter) PauseInterrupts() (resume func()) {
	if r == nil {
		return func() {}
	}
	id := r.pushLease(nil)
	var once sync.Once
	return func() {
		once.Do(func() {
			r.syncInterruptWatcher()
			r.releaseLease(id)
		})
	}
}

func (r *sigIntRouter) syncInterruptWatcher() {
	if r == nil || r.syncCh == nil || r.watchDone == nil {
		return
	}
	ack := make(chan struct{})
	select {
	case r.syncCh <- ack:
		select {
		case <-ack:
		case <-r.watchDone:
		}
	case <-r.watchDone:
	}
}

func (r *sigIntRouter) pushLease(ch chan struct{}) uint64 {
	r.mu.Lock()
	r.nextLeaseID++
	id := r.nextLeaseID
	r.leases = append(r.leases, sigIntLease{id: id, ch: ch})
	r.mu.Unlock()
	return id
}

func (r *sigIntRouter) releaseLease(id uint64) {
	r.mu.Lock()
	for i := range r.leases {
		if r.leases[i].id == id {
			r.leases = slices.Delete(r.leases, i, i+1)
			break
		}
	}
	r.mu.Unlock()
}

func (r *sigIntRouter) dispatchInterrupt() {
	if r == nil {
		return
	}
	r.mu.Lock()
	if n := len(r.leases); n > 0 {
		top := r.leases[n-1]
		if top.ch != nil {
			select {
			case top.ch <- struct{}{}:
			default:
			}
		}
		r.mu.Unlock()
		return
	}
	cancel := r.cancelRoot
	r.mu.Unlock()
	r.interrupted.Store(true)
	if cancel != nil {
		cancel()
	}
}

func (r *sigIntRouter) WasInterrupted() bool {
	return r != nil && r.interrupted.Load()
}

func (r *sigIntRouter) watchInterrupts(watchCtx, rootCtx context.Context, intCh <-chan os.Signal) {
	if r.watchDone != nil {
		defer close(r.watchDone)
	}
	for {
		select {
		case <-watchCtx.Done():
			return
		case <-rootCtx.Done():
			return
		case _, ok := <-intCh:
			if !ok {
				return
			}
			r.dispatchInterrupt()
		case ack := <-r.syncCh:
			alive := r.drainPendingInterrupts(watchCtx, rootCtx, intCh)
			close(ack)
			if !alive {
				return
			}
		}
	}
}

func (r *sigIntRouter) drainPendingInterrupts(watchCtx, rootCtx context.Context, intCh <-chan os.Signal) bool {
	maxDrain := max(cap(intCh), 1)
	for range maxDrain {
		select {
		case <-watchCtx.Done():
			return false
		case <-rootCtx.Done():
			return false
		default:
		}
		select {
		case _, ok := <-intCh:
			if !ok {
				return false
			}
			r.dispatchInterrupt()
		default:
			return true
		}
	}
	return true
}

func effectiveTerminationSignals(catchHangup bool) []os.Signal {
	return effectiveTerminationSignalsWith(catchHangup, signal.Ignored)
}

func effectiveTerminationSignalsWith(catchHangup bool, isIgnored func(os.Signal) bool) []os.Signal {
	termSigs := slices.Clone(sys.TerminationSignals())
	if catchHangup {
		hupSig, hasHup := sys.HangupSignal()
		ignored := isIgnored != nil && isIgnored(hupSig)
		if hasHup && hupSig != nil && !ignored && !slices.Contains(termSigs, hupSig) {
			termSigs = append(termSigs, hupSig)
		}
	}
	return termSigs
}

func runWithProcessSignals(parent context.Context, catchHangup bool, fn func(ctx context.Context, router *sigIntRouter) int) int {
	if parent == nil {
		parent = context.Background()
	}
	termCtx := parent
	// os/signal 在空信号列表下会订阅全部信号，因此必须仅在非空时注册 NotifyContext。
	if termSigs := effectiveTerminationSignals(catchHangup); len(termSigs) > 0 {
		var stopTerm context.CancelFunc
		termCtx, stopTerm = signal.NotifyContext(parent, termSigs...)
		defer stopTerm()
	}
	intCh := make(chan os.Signal, 2)
	signal.Notify(intCh, os.Interrupt)
	defer signal.Stop(intCh)
	return runWithInterruptChannel(termCtx, intCh, fn)
}

func runWithInterruptChannel(
	parent context.Context,
	intCh <-chan os.Signal,
	fn func(ctx context.Context, router *sigIntRouter) int,
) int {
	if parent == nil {
		parent = context.Background()
	}
	rootCtx, cancelRoot := context.WithCancel(parent)
	defer cancelRoot()

	router := newSigIntRouter(cancelRoot)
	router.syncCh = make(chan chan struct{})
	router.watchDone = make(chan struct{})
	exitCode := 1
	if err := conc.RunScoped(context.Background(), func(_ context.Context, n *conc.Nursery) error {
		if gErr := n.Go(func(watchCtx context.Context) error {
			router.watchInterrupts(watchCtx, rootCtx, intCh)
			return nil
		}); gErr != nil {
			close(router.watchDone)
			return gErr
		}
		exitCode = fn(rootCtx, router)
		return nil
	}); err != nil && exitCode == 0 {
		exitCode = 1
	}
	if exitCode != 0 && router.WasInterrupted() {
		return exitCodeSIGINT
	}
	return exitCode
}
