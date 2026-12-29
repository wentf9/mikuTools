package progressui

import (
	"context"
	"time"

	"github.com/wentf9/xops-cli/core/conc"
	"github.com/wentf9/xops-cli/core/events"
)

type NamedStream struct {
	Label  string
	Stream *events.OperationStream
}

func (r *Renderer) DrainStream(ctx context.Context, stream *events.OperationStream) error {
	if stream == nil {
		return nil
	}
	if ctx == nil || !r.Active() || r.minInterval <= 0 {
		return r.drainStreamWithNode(ctx, stream, "")
	}
	var drainErr error
	drainCtx := context.WithoutCancel(ctx)
	waitErr := conc.RunWait(drainCtx, func(_ context.Context, n *conc.Nursery) error {
		stopTick := make(chan struct{})
		defer close(stopTick)
		if err := r.startTrailingFlush(n, stopTick); err != nil {
			return err
		}
		drainErr = r.drainStreamWithNode(ctx, stream, "")
		return nil
	})
	if drainErr != nil {
		return drainErr
	}
	return waitErr
}

func (r *Renderer) drainStreamWithNode(ctx context.Context, stream *events.OperationStream, nodeLabel string) error {
	if stream == nil {
		return nil
	}
	for {
		ev, ok, err := stream.Next(ctx)
		if err != nil {
			return err
		}
		if !ok {
			return nil
		}
		r.handleEventWithNode(ev, nodeLabel)
	}
}

func (r *Renderer) AttachStream(ctx context.Context, stream *events.OperationStream) error {
	defer r.Finish()
	return r.DrainStream(ctx, stream)
}

//xops:syncclosure
func (r *Renderer) RunWithStream(ctx context.Context, stream *events.OperationStream, fn func(context.Context) error) error {
	if stream == nil {
		return r.RunWithStreams(ctx, nil, fn)
	}
	return r.RunWithStreams(ctx, []*events.OperationStream{stream}, fn)
}

//xops:syncclosure
func (r *Renderer) RunWithStreams(ctx context.Context, streams []*events.OperationStream, fn func(context.Context) error) error {
	named := make([]NamedStream, 0, len(streams))
	for _, s := range streams {
		if s != nil {
			named = append(named, NamedStream{Stream: s})
		}
	}
	return r.RunWithNamedStreams(ctx, named, fn)
}

//xops:syncclosure
func (r *Renderer) RunWithNamedStreams(ctx context.Context, streams []NamedStream, fn func(context.Context) error) error {
	defer r.Finish()
	if !r.Active() || len(streams) == 0 {
		return fn(ctx)
	}
	rawStreams := make([]*events.OperationStream, 0, len(streams))
	for _, ns := range streams {
		if ns.Stream != nil {
			rawStreams = append(rawStreams, ns.Stream)
		}
	}
	if len(rawStreams) == 0 {
		return fn(ctx)
	}
	var fnErr error
	drainCtx := context.WithoutCancel(ctx)
	waitErr := conc.RunWait(drainCtx, func(_ context.Context, n *conc.Nursery) error {
		stopTick := make(chan struct{})
		defer close(stopTick)
		if err := r.startTrailingFlush(n, stopTick); err != nil {
			return err
		}
		for _, ns := range streams {
			if ns.Stream == nil {
				continue
			}
			st, lbl := ns.Stream, ns.Label
			if err := n.Go(func(c context.Context) error {
				_ = r.drainStreamWithNode(c, st, lbl)
				return nil
			}); err != nil {
				return err
			}
		}
		defer closeStreams(rawStreams)
		fnErr = fn(ctx)
		return nil
	})
	if fnErr != nil {
		return fnErr
	}
	return waitErr
}

func (r *Renderer) startTrailingFlush(n *conc.Nursery, stop <-chan struct{}) error {
	if !r.Active() || r.minInterval <= 0 {
		return nil
	}
	return n.Go(func(c context.Context) error {
		r.runTrailingFlushLoop(c, stop)
		return nil
	})
}

func (r *Renderer) runTrailingFlushLoop(ctx context.Context, stop <-chan struct{}) {
	var (
		timer   *time.Timer
		timerC  <-chan time.Time
		prevNow time.Time
		hasPrev bool
	)
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()

	step := func(fromTimer bool) {
		wait, now, needWait := r.tickFlushOrDelay()
		if !needWait {
			timerC = nil
			hasPrev = false
			return
		}
		if fromTimer && hasPrev && !now.After(prevNow) {
			wait = r.minInterval
		}
		prevNow = now
		hasPrev = true
		timer, timerC = armTrailingTimer(timer, wait, r.minInterval)
	}

	select {
	case <-stop:
		return
	case <-ctx.Done():
		return
	default:
	}
	step(false)

	for {
		var dirtyCh <-chan struct{}
		if timerC == nil {
			dirtyCh = r.dirtyCh
		}
		select {
		case <-stop:
			return
		case <-ctx.Done():
			return
		case <-dirtyCh:
			step(false)
		case <-timerC:
			timerC = nil
			step(true)
		}
	}
}

func armTrailingTimer(timer *time.Timer, wait, fallback time.Duration) (*time.Timer, <-chan time.Time) {
	if wait <= 0 {
		wait = fallback
	}
	if timer == nil {
		timer = time.NewTimer(wait)
	} else {
		timer.Reset(wait)
	}
	return timer, timer.C
}

func closeStreams(streams []*events.OperationStream) {
	for _, s := range streams {
		if s != nil {
			s.Close()
		}
	}
}
