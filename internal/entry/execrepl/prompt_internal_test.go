package execrepl

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"

	"go.uber.org/goleak"

	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/engine"
)

func TestRunWithInterrupt_PrecedenceAndErrorPropagation(t *testing.T) {
	defer goleak.VerifyNone(t)

	// 1. Canceled ctx takes precedence over a buffered InterruptCh pulse.
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	ch := make(chan struct{}, 1)
	ch <- struct{}{}
	interrupted, err := runWithInterrupt(cctx, ch, func(context.Context) error {
		t.Fatal("fn must not run when ctx is already canceled")
		return nil
	})
	if interrupted || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled ctx got (interrupted=%v, err=%v), want (false, context.Canceled)", interrupted, err)
	}

	// 2. Non-cancel fnErr is preserved even when InterruptCh fires and cancels runCtx first.
	wantErr := errors.New("boom")
	raceCh := make(chan struct{}, 1)
	interrupted, err = runWithInterrupt(context.Background(), raceCh, func(runCtx context.Context) error {
		raceCh <- struct{}{}
		<-runCtx.Done()
		return wantErr
	})
	if interrupted || !errors.Is(err, wantErr) {
		t.Fatalf("non-cancel fnErr + interrupt got (interrupted=%v, err=%v), want (false, %v)", interrupted, err, wantErr)
	}

	// 3. Pure context.Canceled caused by InterruptCh returns (true, nil).
	intCh := make(chan struct{}, 1)
	interrupted, err = runWithInterrupt(context.Background(), intCh, func(runCtx context.Context) error {
		intCh <- struct{}{}
		<-runCtx.Done()
		return runCtx.Err()
	})
	if !interrupted || err != nil {
		t.Fatalf("interrupt cancel got (interrupted=%v, err=%v), want (true, nil)", interrupted, err)
	}

	// 4. Joined context.Canceled + non-cancel error (e.g. terminal restore EIO) must NOT be swallowed.
	restoreErr := errors.New("termios restore eio")
	for _, joined := range []error{
		errors.Join(context.Canceled, restoreErr),
		errors.Join(restoreErr, context.Canceled),
		domi18n.WrapSentinel(ErrDisconnected, context.Canceled),
	} {
		joinCh := make(chan struct{}, 1)
		interrupted, err = runWithInterrupt(context.Background(), joinCh, func(runCtx context.Context) error {
			joinCh <- struct{}{}
			<-runCtx.Done()
			return joined
		})
		if interrupted || !errors.Is(err, joined) {
			t.Fatalf("joined non-cancel + interrupt got (interrupted=%v, err=%v), want (false, %v)", interrupted, err, joined)
		}
	}

	// 5. Pure wrapped or multi-joined context.Canceled still reports clean interrupt.
	for _, pureCancel := range []error{
		fmt.Errorf("read aborted: %w", context.Canceled),
		errors.Join(context.Canceled, fmt.Errorf("inner: %w", context.Canceled)),
	} {
		wrapCh := make(chan struct{}, 1)
		interrupted, err = runWithInterrupt(context.Background(), wrapCh, func(runCtx context.Context) error {
			wrapCh <- struct{}{}
			<-runCtx.Done()
			return pureCancel
		})
		if !interrupted || err != nil {
			t.Fatalf("pure wrapped cancel got (interrupted=%v, err=%v), want (true, nil)", interrupted, err)
		}
	}

	if firstNonCancelError(context.Canceled) != nil {
		t.Fatal("pure context.Canceled must yield nil non-cancel error")
	}
	if !errors.Is(firstNonCancelError(restoreErr), restoreErr) {
		t.Fatal("non-cancel error must be preserved")
	}
	if !errors.Is(firstNonCancelError(errors.Join(context.Canceled, restoreErr)), restoreErr) {
		t.Fatal("joined restoreErr must be extracted")
	}
}

func TestSatAddAndOverflowSafeLimits(t *testing.T) {
	if got := satAddInt(math.MaxInt, 1); got != math.MaxInt {
		t.Fatalf("satAddInt(MaxInt, 1) = %d, want MaxInt", got)
	}
	if got := satAddInt(math.MaxInt-1, 2); got != math.MaxInt {
		t.Fatalf("satAddInt(MaxInt-1, 2) = %d, want MaxInt", got)
	}
	if got := satAddInt(math.MinInt, -1); got != math.MinInt {
		t.Fatalf("satAddInt(MinInt, -1) = %d, want MinInt", got)
	}
	if got := satAddInt(10, 5); got != 15 {
		t.Fatalf("satAddInt(10, 5) = %d, want 15", got)
	}

	// checkScriptAppendSize must not overflow when totalBytes or maxBytes is near math.MaxInt.
	if next, err := checkScriptAppendSize(math.MaxInt-5, 1, 4, math.MaxInt); err != nil || next != math.MaxInt {
		t.Fatalf("exact MaxInt append got (%d, %v), want (MaxInt, nil)", next, err)
	}
	if _, err := checkScriptAppendSize(math.MaxInt, 1, 0, math.MaxInt); !errors.Is(err, engine.ErrLimitExceeded) {
		t.Fatalf("sep over MaxInt got err=%v, want ErrLimitExceeded", err)
	}
	if _, err := checkScriptAppendSize(10, 1, math.MaxInt, 100); !errors.Is(err, engine.ErrLimitExceeded) {
		t.Fatalf("huge lineLen over small max got err=%v, want ErrLimitExceeded", err)
	}

	// readBoundedLine with math.MaxInt / math.MaxInt-1 must not overflow rawCap.
	for _, limit := range []int{math.MaxInt, math.MaxInt - 1} {
		line, eof, tooLong, err := readBoundedLine(bufio.NewReader(strings.NewReader("echo ok\r\n")), limit)
		if err != nil || tooLong || eof || line != "echo ok" {
			t.Fatalf("readBoundedLine(limit=%d) = (%q, eof=%v, tooLong=%v, err=%v)", limit, line, eof, tooLong, err)
		}
	}
}
