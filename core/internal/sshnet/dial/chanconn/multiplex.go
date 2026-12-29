package chanconn

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wentf9/xops-cli/core/conc"
	"github.com/wentf9/xops-cli/core/ports"
)

//xops:syncclosure
func RunWithAbortWatchdog(ctx context.Context, onAbort func(), op func() error) error {
	if ctx == nil {
		return ports.ErrNilContext
	}
	if op == nil {
		return ports.ErrNilCallback
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if ctx.Done() == nil || onAbort == nil {
		return op()
	}
	var completed atomic.Bool
	abortDone := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(abortDone)
		if !completed.Load() {
			onAbort()
		}
	})
	defer func() {
		completed.Store(true)
		if !stop() {
			<-abortDone
		}
	}()
	return op()
}

func RunMultiplexedOp[T any](
	ctx context.Context,
	lifeNursery *conc.Nursery,
	op func() (T, error),
	cleanup func(T),
) (T, error) {
	var zero T
	if ctx == nil {
		return zero, ports.ErrNilContext
	}
	if op == nil {
		return zero, ports.ErrNilCallback
	}
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	if lifeNursery == nil {
		return zero, ports.ErrClosed
	}
	type result struct {
		val T
		err error
	}
	var mu sync.Mutex
	abandoned := false
	resCh := make(chan result, 1)
	if err := lifeNursery.Go(func(context.Context) error {
		v, err := op()
		mu.Lock()
		if abandoned {
			mu.Unlock()
			runCleanupIfOK(err, v, cleanup)
			return nil
		}
		resCh <- result{val: v, err: err}
		mu.Unlock()
		return nil
	}); err != nil {
		return zero, ports.ErrClosed
	}
	select {
	case res := <-resCh:
		if ctxErr := ctx.Err(); ctxErr != nil {
			runCleanupIfOK(res.err, res.val, cleanup)
			return zero, ctxErr
		}
		return res.val, res.err
	case <-ctx.Done():
		mu.Lock()
		abandoned = true
		var late *result
		select {
		case r := <-resCh:
			late = &r
		default:
		}
		mu.Unlock()
		if late != nil {
			runCleanupIfOK(late.err, late.val, cleanup)
		}
		return zero, ctx.Err()
	}
}

func runCleanupIfOK[T any](err error, val T, cleanup func(T)) {
	if err == nil && cleanup != nil {
		cleanup(val)
	}
}

func WaitBounded(done <-chan struct{}, grace time.Duration) {
	select {
	case <-done:
		return
	default:
	}
	tm := time.NewTimer(grace)
	defer tm.Stop()
	select {
	case <-done:
	case <-tm.C:
	}
}
