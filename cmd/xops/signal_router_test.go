package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"slices"
	"testing"
	"time"

	"go.uber.org/goleak"

	"github.com/wentf9/xops-cli/internal/host/sys"
)

const hangupHelperModeEnv = "XOPS_TEST_HANGUP_HELPER_MODE"

func TestSigIntRouter_DefaultCancelTakeoverRestoreAndTermPenetration(t *testing.T) {
	defer goleak.VerifyNone(t)

	t.Run("DefaultInterruptCancelsRootCtx", testSigIntRouterDefaultCancel)
	t.Run("DefaultInterruptNonZeroMapsTo130", testSigIntRouterNonZeroExitMapsTo130)
	t.Run("TakeoverIsolatesAndReleaseRestores", testSigIntRouterTakeoverAndRestore)
	t.Run("StaleReleaseCannotClearNewLease", testSigIntRouterStaleReleaseSafety)
	t.Run("NestedAcquireReleaseAndOutOfOrder", testSigIntRouterNestedAndOutOfOrder)
	t.Run("ReleaseDrainsQueuedSignalsWithoutExternalFence", testSigIntRouterReleaseDrainsWithoutFence)
	t.Run("PauseStandaloneAndInsideActiveLease", testSigIntRouterPauseStandaloneAndNested)
	t.Run("TermSignalPenetratesActiveLease", testSigIntRouterTermPenetration)
	t.Run("NilRouterFailSafe", testSigIntRouterNilSafe)
	t.Run("PlatformTerminationSignalsAndRealOSSignals", testSigIntRouterPlatformAndRealOS)
}

func testSigIntRouterDefaultCancel(t *testing.T) {
	defer goleak.VerifyNone(t)
	intCh := make(chan os.Signal, 2)
	code := runWithInterruptChannel(context.Background(), intCh, func(ctx context.Context, _ *sigIntRouter) int {
		intCh <- os.Interrupt
		if err := waitSignalWithTimeout(ctx.Done(), 2*time.Second); err != nil {
			t.Errorf("默认态收到 os.Interrupt 未取消 rootCtx: %v", err)
			return 1
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("默认态退出码 = %d, 期望 0", code)
	}
}

func testSigIntRouterNonZeroExitMapsTo130(t *testing.T) {
	defer goleak.VerifyNone(t)
	intCh := make(chan os.Signal, 2)
	code := runWithInterruptChannel(context.Background(), intCh, func(ctx context.Context, router *sigIntRouter) int {
		intCh <- os.Interrupt
		if err := waitSignalWithTimeout(ctx.Done(), 2*time.Second); err != nil {
			t.Errorf("默认态收到 os.Interrupt 未取消 rootCtx: %v", err)
			return 1
		}
		if !router.WasInterrupted() {
			t.Errorf("触发默认取消后 WasInterrupted() 必须为 true")
		}
		return 255
	})
	if code != exitCodeSIGINT {
		t.Fatalf("被 SIGINT 中断且返回非零时退出码 = %d, 期望 %d", code, exitCodeSIGINT)
	}
}

func testSigIntRouterTakeoverAndRestore(t *testing.T) {
	defer goleak.VerifyNone(t)
	intCh := make(chan os.Signal, 4)
	code := runWithInterruptChannel(context.Background(), intCh, func(ctx context.Context, router *sigIntRouter) int {
		return verifyTakeoverAndRestoreFlow(t, ctx, router, intCh)
	})
	if code != 0 {
		t.Fatalf("接管/释放验证退出码 = %d, 期望 0", code)
	}
}

func verifyTakeoverAndRestoreFlow(t *testing.T, ctx context.Context, router *sigIntRouter, intCh chan<- os.Signal) int {
	t.Helper()
	ch, release := router.AcquireInterruptChannel()
	if err := verifyActiveLeaseIsolation(ctx, router, intCh, ch); err != nil {
		t.Error(err)
		release()
		return 1
	}
	release()
	release()
	if ctx.Err() != nil {
		t.Errorf("释放租约本身不得取消 rootCtx: %v", ctx.Err())
		return 1
	}
	intCh <- os.Interrupt
	if err := waitSignalWithTimeout(ctx.Done(), 2*time.Second); err != nil {
		t.Errorf("释放租约后 os.Interrupt 未恢复取消 rootCtx: %v", err)
		return 1
	}
	return 0
}

func verifyActiveLeaseIsolation(ctx context.Context, router *sigIntRouter, intCh chan<- os.Signal, ch <-chan struct{}) error {
	intCh <- os.Interrupt
	if err := waitSignalWithTimeout(ch, 2*time.Second); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	router.dispatchInterrupt()
	router.dispatchInterrupt()
	if err := waitSignalWithTimeout(ch, 2*time.Second); err != nil {
		return err
	}
	select {
	case <-ch:
		return errors.New("容量 1 通道合并后不应残留第二条重复事件")
	default:
	}
	return ctx.Err()
}

func testSigIntRouterStaleReleaseSafety(t *testing.T) {
	defer goleak.VerifyNone(t)
	intCh := make(chan os.Signal, 2)
	code := runWithInterruptChannel(context.Background(), intCh, func(ctx context.Context, router *sigIntRouter) int {
		_, releaseOld := router.AcquireInterruptChannel()
		chNew, releaseNew := router.AcquireInterruptChannel()
		releaseOld()
		intCh <- os.Interrupt
		if err := waitSignalWithTimeout(chNew, 2*time.Second); err != nil {
			t.Errorf("陈旧 release 误清了新租约: %v", err)
			releaseNew()
			return 1
		}
		if ctx.Err() != nil {
			t.Errorf("新租约有效期间 rootCtx 不得被取消: %v", ctx.Err())
			releaseNew()
			return 1
		}
		releaseNew()
		return 0
	})
	if code != 0 {
		t.Fatalf("陈旧租约安全验证退出码 = %d, 期望 0", code)
	}
}

func testSigIntRouterTermPenetration(t *testing.T) {
	defer goleak.VerifyNone(t)
	termCtx, triggerTerm := context.WithCancel(context.Background())
	defer triggerTerm()
	intCh := make(chan os.Signal, 2)

	code := runWithInterruptChannel(termCtx, intCh, func(ctx context.Context, router *sigIntRouter) int {
		ch, release := router.AcquireInterruptChannel()
		defer release()
		intCh <- os.Interrupt
		if err := waitSignalWithTimeout(ch, 2*time.Second); err != nil {
			t.Errorf("接管态未收到中断事件: %v", err)
			return 1
		}
		if ctx.Err() != nil {
			t.Errorf("接管态中断后 rootCtx 应保持存活: %v", ctx.Err())
			return 1
		}
		triggerTerm()
		if err := waitSignalWithTimeout(ctx.Done(), 2*time.Second); err != nil {
			t.Errorf("外层终止信号未能穿透接管态取消 rootCtx: %v", err)
			return 1
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("SIGTERM 穿透验证退出码 = %d, 期望 0", code)
	}
}

func testSigIntRouterNilSafe(t *testing.T) {
	var nilRouter *sigIntRouter
	ch, release := nilRouter.AcquireInterruptChannel()
	if ch != nil || release == nil {
		t.Fatalf("nil sigIntRouter.AcquireInterruptChannel = (ch=%v, releaseNil=%v), 期望 (nil, false)", ch, release == nil)
	}
	release()
	resume := nilRouter.PauseInterrupts()
	if resume == nil {
		t.Fatal("nil sigIntRouter.PauseInterrupts must return non-nil resume")
	}
	resume()
}

func testSigIntRouterNestedAndOutOfOrder(t *testing.T) {
	defer goleak.VerifyNone(t)
	intCh := make(chan os.Signal, 4)
	code := runWithInterruptChannel(context.Background(), intCh, func(ctx context.Context, router *sigIntRouter) int {
		chOuter, relOuter := router.AcquireInterruptChannel()
		chMid, relMid := router.AcquireInterruptChannel()
		chInner, relInner := router.AcquireInterruptChannel()

		// Interrupt routes only to top (chInner).
		intCh <- os.Interrupt
		if err := waitSignalWithTimeout(chInner, 2*time.Second); err != nil {
			t.Errorf("嵌套最内层租约未收到 SIGINT: %v", err)
			return 1
		}
		select {
		case <-chMid:
			t.Error("中层租约不应在最内层活跃时收到 SIGINT")
			return 1
		case <-chOuter:
			t.Error("外层租约不应在最内层活跃时收到 SIGINT")
			return 1
		default:
		}

		// Out-of-order release of middle lease keeps inner active; releasing inner restores outer.
		relMid()
		relMid()
		intCh <- os.Interrupt
		if err := waitSignalWithTimeout(chInner, 2*time.Second); err != nil {
			t.Errorf("乱序释放中层后最内层租约失效: %v", err)
			return 1
		}
		relInner()
		relInner()
		intCh <- os.Interrupt
		if err := waitSignalWithTimeout(chOuter, 2*time.Second); err != nil {
			t.Errorf("释放内层租约后外层租约被误清: %v", err)
			return 1
		}
		if ctx.Err() != nil || router.WasInterrupted() {
			t.Errorf("外层租约活跃期不应取消 rootCtx: err=%v interrupted=%v", ctx.Err(), router.WasInterrupted())
			return 1
		}

		// Releasing final outer lease restores default rootCtx cancellation.
		relOuter()
		intCh <- os.Interrupt
		if err := waitSignalWithTimeout(ctx.Done(), 2*time.Second); err != nil {
			t.Errorf("释放全部嵌套租约后未恢复默认取消: %v", err)
			return 1
		}
		if !router.WasInterrupted() {
			t.Error("恢复默认取消后 WasInterrupted() 须为 true")
			return 1
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("嵌套与乱序租约验证退出码 = %d, 期望 0", code)
	}
}

func testSigIntRouterPauseStandaloneAndNested(t *testing.T) {
	defer goleak.VerifyNone(t)
	t.Run("StandalonePauseAndTermPenetration", testSigIntRouterStandalonePause)
	t.Run("PauseInsideActiveLeasePreservesOuter", testSigIntRouterPauseInsideLease)
	t.Run("OutOfOrderAndNestedPauses", testSigIntRouterOutOfOrderAndNestedPauses)
	t.Run("ResumeDrainsQueuedSignalsWithoutExternalFence", testSigIntRouterResumeDrainsWithoutFence)
}

func testSigIntRouterResumeDrainsWithoutFence(t *testing.T) {
	defer goleak.VerifyNone(t)

	// Standalone router without a running watcher must never block on resume.
	standaloneCtx, cancelStandalone := context.WithCancel(context.Background())
	defer cancelStandalone()
	noWatch := newSigIntRouter(cancelStandalone)
	noWatchResume := noWatch.PauseInterrupts()
	noWatchResume()
	if standaloneCtx.Err() != nil {
		t.Fatalf("standalone router PauseInterrupts/resume canceled ctx: %v", standaloneCtx.Err())
	}

	// Standalone pause: queued signals right before resume() must be drained under shield.
	intCh := make(chan os.Signal, 4)
	code := runWithInterruptChannel(context.Background(), intCh, func(ctx context.Context, router *sigIntRouter) int {
		for range 20 {
			resume := router.PauseInterrupts()
			intCh <- os.Interrupt
			intCh <- os.Interrupt
			resume()
			if ctx.Err() != nil || router.WasInterrupted() {
				t.Errorf("queued SIGINT leaked across PauseInterrupts resume: err=%v interrupted=%v", ctx.Err(), router.WasInterrupted())
				return 1
			}
		}
		intCh <- os.Interrupt
		if err := waitSignalWithTimeout(ctx.Done(), 2*time.Second); err != nil {
			t.Errorf("post-resume SIGINT did not cancel rootCtx: %v", err)
			return 1
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("standalone drain-barrier test exit = %d, want 0", code)
	}

	// Nested pause inside an active REPL lease: queued signals must not leak into outer lease.
	intChNested := make(chan os.Signal, 4)
	codeNested := runWithInterruptChannel(context.Background(), intChNested, func(ctx context.Context, router *sigIntRouter) int {
		replCh, relREPL := router.AcquireInterruptChannel()
		defer relREPL()

		for range 20 {
			resume := router.PauseInterrupts()
			intChNested <- os.Interrupt
			intChNested <- os.Interrupt
			resume()
			select {
			case <-replCh:
				t.Error("queued SIGINT leaked across PauseInterrupts resume into outer REPL lease")
				return 1
			default:
			}
			if ctx.Err() != nil || router.WasInterrupted() {
				t.Errorf("nested pause leaked rootCtx cancel: err=%v interrupted=%v", ctx.Err(), router.WasInterrupted())
				return 1
			}
		}
		intChNested <- os.Interrupt
		if err := waitSignalWithTimeout(replCh, 2*time.Second); err != nil {
			t.Errorf("outer REPL lease not restored after drain-barrier resume: %v", err)
			return 1
		}
		return 0
	})
	if codeNested != 0 {
		t.Fatalf("nested drain-barrier test exit = %d, want 0", codeNested)
	}
}

func testSigIntRouterReleaseDrainsWithoutFence(t *testing.T) {
	defer goleak.VerifyNone(t)

	// Standalone router without a running watcher must never block on release.
	standaloneCtx, cancelStandalone := context.WithCancel(context.Background())
	defer cancelStandalone()
	noWatch := newSigIntRouter(cancelStandalone)
	_, noWatchRelease := noWatch.AcquireInterruptChannel()
	noWatchRelease()
	if standaloneCtx.Err() != nil {
		t.Fatalf("standalone router AcquireInterruptChannel/release canceled ctx: %v", standaloneCtx.Err())
	}

	// Single lease: queued signals right before release() must be drained before restoring default cancel.
	intCh := make(chan os.Signal, 4)
	code := runWithInterruptChannel(context.Background(), intCh, func(ctx context.Context, router *sigIntRouter) int {
		for range 20 {
			_, release := router.AcquireInterruptChannel()
			intCh <- os.Interrupt
			intCh <- os.Interrupt
			release()
			if ctx.Err() != nil || router.WasInterrupted() {
				t.Errorf("queued SIGINT leaked across AcquireInterruptChannel release: err=%v interrupted=%v", ctx.Err(), router.WasInterrupted())
				return 1
			}
		}
		intCh <- os.Interrupt
		if err := waitSignalWithTimeout(ctx.Done(), 2*time.Second); err != nil {
			t.Errorf("post-release SIGINT did not cancel rootCtx: %v", err)
			return 1
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("single-lease release drain-barrier test exit = %d, want 0", code)
	}

	// Nested lease inside outer lease: queued signals must not leak into outer lease on inner release.
	intChNested := make(chan os.Signal, 4)
	codeNested := runWithInterruptChannel(context.Background(), intChNested, func(ctx context.Context, router *sigIntRouter) int {
		outerCh, relOuter := router.AcquireInterruptChannel()
		defer relOuter()

		for range 20 {
			_, relInner := router.AcquireInterruptChannel()
			intChNested <- os.Interrupt
			intChNested <- os.Interrupt
			relInner()
			select {
			case <-outerCh:
				t.Error("queued SIGINT leaked across inner release into outer lease")
				return 1
			default:
			}
			if ctx.Err() != nil || router.WasInterrupted() {
				t.Errorf("nested release leaked rootCtx cancel: err=%v interrupted=%v", ctx.Err(), router.WasInterrupted())
				return 1
			}
		}
		intChNested <- os.Interrupt
		if err := waitSignalWithTimeout(outerCh, 2*time.Second); err != nil {
			t.Errorf("outer lease not restored after inner drain-barrier release: %v", err)
			return 1
		}
		return 0
	})
	if codeNested != 0 {
		t.Fatalf("nested-lease release drain-barrier test exit = %d, want 0", codeNested)
	}
}

func testSigIntRouterStandalonePause(t *testing.T) {
	defer goleak.VerifyNone(t)
	termCtx, triggerTerm := context.WithCancel(context.Background())
	defer triggerTerm()
	intCh := make(chan os.Signal, 4)

	code := runWithInterruptChannel(termCtx, intCh, func(ctx context.Context, router *sigIntRouter) int {
		resume := router.PauseInterrupts()
		// Direct dispatch + channel delivery must be swallowed without canceling rootCtx.
		router.dispatchInterrupt()
		intCh <- os.Interrupt
		// Synchronize via a nested acquire/release fence so watchInterrupts drains intCh.
		fenceCh, relFence := router.AcquireInterruptChannel()
		intCh <- os.Interrupt
		if err := waitSignalWithTimeout(fenceCh, 2*time.Second); err != nil {
			t.Errorf("fence 同步失败: %v", err)
			relFence()
			resume()
			return 1
		}
		relFence()
		router.dispatchInterrupt()
		if ctx.Err() != nil || router.WasInterrupted() {
			t.Errorf("PauseInterrupts 期间 SIGINT 不得取消 rootCtx: err=%v interrupted=%v", ctx.Err(), router.WasInterrupted())
			resume()
			return 1
		}
		resume()
		resume()
		if ctx.Err() != nil {
			t.Errorf("resume 本身不得取消 rootCtx: %v", ctx.Err())
			return 1
		}
		intCh <- os.Interrupt
		if err := waitSignalWithTimeout(ctx.Done(), 2*time.Second); err != nil {
			t.Errorf("resume 后 SIGINT 未恢复取消 rootCtx: %v", err)
			return 1
		}
		if !router.WasInterrupted() {
			t.Error("resume 后触发默认取消 WasInterrupted() 须为 true")
			return 1
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("独立 PauseInterrupts 验证退出码 = %d, 期望 0", code)
	}

	// Verify SIGTERM still penetrates PauseInterrupts.
	termCtx2, triggerTerm2 := context.WithCancel(context.Background())
	defer triggerTerm2()
	intCh2 := make(chan os.Signal, 2)
	code2 := runWithInterruptChannel(termCtx2, intCh2, func(ctx context.Context, router *sigIntRouter) int {
		resume := router.PauseInterrupts()
		defer resume()
		router.dispatchInterrupt()
		if ctx.Err() != nil {
			t.Errorf("PauseInterrupts 期间 SIGINT 不得取消 rootCtx: %v", ctx.Err())
			return 1
		}
		triggerTerm2()
		if err := waitSignalWithTimeout(ctx.Done(), 2*time.Second); err != nil {
			t.Errorf("SIGTERM 未穿透 PauseInterrupts: %v", err)
			return 1
		}
		return 0
	})
	if code2 != 0 {
		t.Fatalf("PauseInterrupts SIGTERM 穿透验证退出码 = %d, 期望 0", code2)
	}
}

func testSigIntRouterPauseInsideLease(t *testing.T) {
	defer goleak.VerifyNone(t)
	intCh := make(chan os.Signal, 4)
	code := runWithInterruptChannel(context.Background(), intCh, func(ctx context.Context, router *sigIntRouter) int {
		chREPL, relREPL := router.AcquireInterruptChannel()
		defer relREPL()

		resume := router.PauseInterrupts()
		router.dispatchInterrupt()
		router.dispatchInterrupt()
		select {
		case <-chREPL:
			t.Error("PauseInterrupts 期间不得向被屏蔽的外层 REPL 租约投递 SIGINT")
			resume()
			return 1
		default:
		}
		if ctx.Err() != nil || router.WasInterrupted() {
			t.Errorf("嵌套 PauseInterrupts 期间不得取消 rootCtx: err=%v interrupted=%v", ctx.Err(), router.WasInterrupted())
			resume()
			return 1
		}

		// Resuming editor pause must restore REPL's outer lease intact.
		resume()
		resume()
		intCh <- os.Interrupt
		if err := waitSignalWithTimeout(chREPL, 2*time.Second); err != nil {
			t.Errorf("resume 后外层 REPL 租约未恢复接收 SIGINT: %v", err)
			return 1
		}
		if ctx.Err() != nil || router.WasInterrupted() {
			t.Errorf("外层 REPL 租约恢复后 SIGINT 不得取消 rootCtx: err=%v interrupted=%v", ctx.Err(), router.WasInterrupted())
			return 1
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("租约内嵌套 PauseInterrupts 验证退出码 = %d, 期望 0", code)
	}
}

func testSigIntRouterOutOfOrderAndNestedPauses(t *testing.T) {
	defer goleak.VerifyNone(t)
	intCh := make(chan os.Signal, 4)
	code := runWithInterruptChannel(context.Background(), intCh, func(ctx context.Context, router *sigIntRouter) int {
		_, relOuter := router.AcquireInterruptChannel()
		resPause1 := router.PauseInterrupts()
		resPause2 := router.PauseInterrupts()

		// Release outer lease while pauses remain active.
		relOuter()
		router.dispatchInterrupt()
		if ctx.Err() != nil {
			t.Errorf("外层租约乱序释放后活跃 Pause 不得失效: %v", ctx.Err())
			return 1
		}

		// Release inner pause; outer pause must remain active.
		resPause2()
		router.dispatchInterrupt()
		if ctx.Err() != nil {
			t.Errorf("释放内层 Pause 后外层 Pause 不得失效: %v", ctx.Err())
			return 1
		}

		// Release final pause -> default rootCtx cancel restored.
		resPause1()
		intCh <- os.Interrupt
		if err := waitSignalWithTimeout(ctx.Done(), 2*time.Second); err != nil {
			t.Errorf("全部 Pause 释放后未恢复默认取消: %v", err)
			return 1
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("乱序与多层 Pause 验证退出码 = %d, 期望 0", code)
	}
}

func testSigIntRouterPlatformAndRealOS(t *testing.T) {
	defer goleak.VerifyNone(t)
	termSigs := sys.TerminationSignals()
	if runtime.GOOS == "windows" {
		if len(termSigs) != 0 {
			t.Fatalf("Windows terminationSignals 须为 nil/空, 实际=%v", termSigs)
		}
		code := runWithProcessSignals(context.Background(), true, func(ctx context.Context, router *sigIntRouter) int {
			ch, release := router.AcquireInterruptChannel()
			defer release()
			if ch == nil || ctx.Err() != nil {
				return 1
			}
			return 0
		})
		if code != 0 {
			t.Fatalf("Windows runWithProcessSignals 退出码 = %d, 期望 0", code)
		}
		return
	}

	if len(termSigs) != 1 || termSigs[0] == os.Interrupt {
		t.Fatalf("Unix terminationSignals 须仅含 SIGTERM（不含 os.Interrupt）, 实际=%v", termSigs)
	}
	proc, err := os.FindProcess(os.Getpid())
	if err != nil {
		t.Fatalf("os.FindProcess(self): %v", err)
	}
	code := runWithProcessSignals(context.Background(), false, func(ctx context.Context, router *sigIntRouter) int {
		return verifyUnixRealOSSignals(t, ctx, router, proc, termSigs[0])
	})
	if code != 0 {
		t.Fatalf("Unix 真实 OS 信号路由验证退出码 = %d, 期望 0", code)
	}
}

func TestHangupSignal_PolicyAndRealDelivery(t *testing.T) {
	defer goleak.VerifyNone(t)
	hupSig, hasHup := sys.HangupSignal()
	if runtime.GOOS == "windows" {
		verifyWindowsHangupPolicy(t, hupSig, hasHup)
		return
	}
	if !hasHup || hupSig == nil {
		t.Fatalf("Unix HangupSignal = (%v, %v), 期望 (SIGHUP, true)", hupSig, hasHup)
	}

	t.Run("DaemonSubEntryExcludesHangup", func(t *testing.T) {
		verifyDaemonSubEntryExcludesHangup(t, hupSig)
	})
	t.Run("IgnoredHangupPolicyExcludesHangup", func(t *testing.T) {
		verifyIgnoredHangupPolicyExcludesHangup(t, hupSig)
	})
	t.Run("ForegroundNonIgnoredPolicyIncludesHangup", func(t *testing.T) {
		verifyForegroundPolicyIncludesHangup(t, hupSig)
	})
	t.Run("RealOS_IgnoredHangupPreservedForNohup", func(t *testing.T) {
		runHangupHelperSubprocess(t, hupSig, "nohup_ignored")
	})
	t.Run("RealOS_ForegroundHangupCancelsRootCtxWithoutSIGINTExitRemap", func(t *testing.T) {
		runHangupHelperSubprocess(t, hupSig, "foreground_catch")
	})
}

func TestHangupSignal_HelperSubprocess(t *testing.T) {
	mode := os.Getenv(hangupHelperModeEnv)
	if mode == "" || runtime.GOOS == "windows" {
		return
	}
	hupSig, hasHup := sys.HangupSignal()
	if !hasHup || hupSig == nil {
		t.Fatalf("Unix HangupSignal = (%v, %v), 期望 (SIGHUP, true)", hupSig, hasHup)
	}
	proc, err := os.FindProcess(os.Getpid())
	if err != nil {
		t.Fatalf("os.FindProcess(self): %v", err)
	}
	switch mode {
	case "nohup_ignored":
		verifyIgnoredHangupPreservedForNohup(t, proc, hupSig)
	case "foreground_catch":
		verifyForegroundHangupCancelsWithoutSIGINTExitRemap(t, proc, hupSig)
	default:
		t.Fatalf("unknown helper mode: %q", mode)
	}
}

func runHangupHelperSubprocess(t *testing.T, hupSig os.Signal, mode string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	restoreSig := prepareParentHangupDispositionForExec(hupSig, mode)
	defer restoreSig()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestHangupSignal_HelperSubprocess$", "-test.count=1")
	cmd.Env = append(slices.Clone(os.Environ()), hangupHelperModeEnv+"="+mode)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("hangup helper (%s) failed: err=%v output=%s", mode, err, string(out))
	}
}

func prepareParentHangupDispositionForExec(hupSig os.Signal, mode string) func() {
	if mode == "foreground_catch" {
		// 安装 Go 信号处理器后，POSIX execve 会将捕获中的 SIGHUP 重置为 SIG_DFL，即使当前测试父进程继承了 SIG_IGN。
		ch := make(chan os.Signal, 1)
		signal.Notify(ch, hupSig)
		return func() { signal.Stop(ch) }
	}
	if signal.Ignored(hupSig) {
		return func() {}
	}
	signal.Ignore(hupSig)
	return func() { signal.Reset(hupSig) }
}

func verifyWindowsHangupPolicy(t *testing.T, hupSig os.Signal, hasHup bool) {
	t.Helper()
	if hasHup || hupSig != nil {
		t.Fatalf("Windows HangupSignal = (%v, %v), 期望 (nil, false)", hupSig, hasHup)
	}
	if sigs := effectiveTerminationSignals(true); len(sigs) != 0 {
		t.Fatalf("Windows effectiveTerminationSignals(true) = %v, 期望为空", sigs)
	}
	if sigs := effectiveTerminationSignals(false); len(sigs) != 0 {
		t.Fatalf("Windows effectiveTerminationSignals(false) = %v, 期望为空", sigs)
	}
}

func verifyDaemonSubEntryExcludesHangup(t *testing.T, hupSig os.Signal) {
	t.Helper()
	sigs := effectiveTerminationSignalsWith(false, func(os.Signal) bool { return false })
	if slices.Contains(sigs, hupSig) || len(sigs) != 1 {
		t.Fatalf("catchHangup=false 期望仅包含 SIGTERM 且不含 SIGHUP: got=%v", sigs)
	}
}

func verifyIgnoredHangupPolicyExcludesHangup(t *testing.T, hupSig os.Signal) {
	t.Helper()
	sigs := effectiveTerminationSignalsWith(true, func(sig os.Signal) bool { return sig == hupSig })
	if slices.Contains(sigs, hupSig) || len(sigs) != 1 {
		t.Fatalf("isIgnored(SIGHUP)=true 期望仅包含 SIGTERM 且不含 SIGHUP: got=%v", sigs)
	}
}

func verifyForegroundPolicyIncludesHangup(t *testing.T, hupSig os.Signal) {
	t.Helper()
	sigs := effectiveTerminationSignalsWith(true, func(os.Signal) bool { return false })
	if !slices.Contains(sigs, hupSig) || len(sigs) != 2 {
		t.Fatalf("前台非忽略态期望 [SIGTERM SIGHUP]: got=%v", sigs)
	}
}

func verifyIgnoredHangupPreservedForNohup(t *testing.T, proc *os.Process, hupSig os.Signal) {
	t.Helper()
	if !signal.Ignored(hupSig) {
		t.Fatal("nohup 子进程继承 SIG_IGN 后 signal.Ignored 必须返回 true")
	}
	if sigs := effectiveTerminationSignals(true); slices.Contains(sigs, hupSig) {
		t.Fatalf("nohup 忽略 SIGHUP 时 effectiveTerminationSignals(true) 不得订阅 SIGHUP: got=%v", sigs)
	}
	code := runWithProcessSignals(context.Background(), true, func(ctx context.Context, router *sigIntRouter) int {
		ch, release := router.AcquireInterruptChannel()
		defer release()
		if sErr := proc.Signal(hupSig); sErr != nil {
			t.Errorf("发送被忽略的 SIGHUP 失败: %v", sErr)
			return 1
		}
		// 用真实 SIGINT 作为进程信号投递围栏，避免不可靠 sleep。
		if sErr := proc.Signal(os.Interrupt); sErr != nil {
			t.Errorf("发送 SIGINT 围栏失败: %v", sErr)
			return 1
		}
		if wErr := waitSignalWithTimeout(ch, 2*time.Second); wErr != nil {
			t.Errorf("SIGINT 围栏超时: %v", wErr)
			return 1
		}
		if ctx.Err() != nil {
			t.Errorf("被忽略的 SIGHUP 不得取消 rootCtx: %v", ctx.Err())
			return 1
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("nohup SIGHUP 保护验证退出码 = %d, 期望 0", code)
	}
}

func verifyForegroundHangupCancelsWithoutSIGINTExitRemap(t *testing.T, proc *os.Process, hupSig os.Signal) {
	t.Helper()
	if signal.Ignored(hupSig) {
		t.Fatal("SIG_DFL 子进程下 signal.Ignored(SIGHUP) 必须返回 false")
	}
	sigs := effectiveTerminationSignals(true)
	if !slices.Contains(sigs, hupSig) || len(sigs) != 2 {
		t.Fatalf("前台非忽略态 effectiveTerminationSignals(true) = %v, 期望 [SIGTERM SIGHUP]", sigs)
	}
	const wantSSHExit = 255
	code := runWithProcessSignals(context.Background(), true, func(ctx context.Context, router *sigIntRouter) int {
		// 活跃 SIGINT 租约期间，SIGHUP 仍须像 SIGTERM 一样穿透并优雅取消 rootCtx。
		_, release := router.AcquireInterruptChannel()
		defer release()
		if sErr := proc.Signal(hupSig); sErr != nil {
			t.Errorf("发送真实 SIGHUP 失败: %v", sErr)
			return 1
		}
		if wErr := waitSignalWithTimeout(ctx.Done(), 2*time.Second); wErr != nil {
			t.Errorf("真实 SIGHUP 未取消 rootCtx: %v", wErr)
			return 1
		}
		if router.WasInterrupted() {
			t.Errorf("SIGHUP 取消不得置位 WasInterrupted()")
			return 1
		}
		return wantSSHExit
	})
	if code != wantSSHExit {
		t.Fatalf("SIGHUP 取消退出码 = %d, 期望保留 %d（不得重映射为 130）", code, wantSSHExit)
	}
}

func TestHangup_IsDaemonOrHelperSubEntry(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want bool
	}{
		{name: "kdf_helper", args: []string{"--kdf-helper"}, want: true},
		{name: "kdf_helper_extra_arg", args: []string{"--kdf-helper", "extra"}, want: false},
		{name: "vault_agent_split", args: []string{"--vault-agent-handshake", "/tmp/va.sock"}, want: true},
		{name: "vault_agent_eq", args: []string{"--vault-agent-handshake=/tmp/va.sock"}, want: true},
		{name: "vault_agent_blank", args: []string{"--vault-agent-handshake", "   "}, want: false},
		{name: "detached_handshake_split", args: []string{"--detached-handshake", "/tmp/dh.sock"}, want: true},
		{name: "detached_handshake_eq", args: []string{"--detached-handshake=/tmp/dh.sock"}, want: true},
		{name: "detached_handshake_blank", args: []string{"--detached-handshake="}, want: false},
		{name: "mux_daemon_detached_split", args: []string{"mux", "daemon", "--detached-handshake", "/tmp/m.sock"}, want: true},
		{name: "mux_daemon_detached_eq", args: []string{"mux", "daemon", "--detached-handshake=/tmp/m.sock"}, want: true},
		{name: "mux_daemon_detached_with_target", args: []string{"mux", "daemon", "--detached-handshake", "/tmp/m.sock", "prod"}, want: true},
		{name: "mux_daemon_detached_with_short_cluster_and_attached_val", args: []string{"mux", "daemon", "-vv", "-p2222", "--detached-handshake", "/tmp/m.sock"}, want: true},
		{name: "mux_daemon_detached_with_global_lang", args: []string{"--lang", "zh", "mux", "daemon", "--detached-handshake", "/tmp/m.sock"}, want: true},
		{name: "mux_daemon_detached_with_sub_prefix", args: []string{"mux", "--lang", "en", "daemon", "--detached-handshake=/tmp/m.sock"}, want: true},
		{name: "mux_daemon_detached_after_root_dash", args: []string{"--", "mux", "daemon", "--detached-handshake", "/tmp/m.sock"}, want: true},
		{name: "mux_daemon_detached_blank", args: []string{"mux", "daemon", "--detached-handshake", "  "}, want: false},
		{name: "mux_daemon_detached_valid_then_blank", args: []string{"mux", "daemon", "--detached-handshake=/tmp/m.sock", "--detached-handshake", ""}, want: false},
		{name: "mux_daemon_detached_help", args: []string{"mux", "daemon", "--help", "--detached-handshake", "/tmp/m.sock"}, want: false},
		{name: "mux_daemon_detached_short_help_cluster", args: []string{"mux", "daemon", "-vh", "--detached-handshake", "/tmp/m.sock"}, want: false},
		{name: "mux_daemon_root_help", args: []string{"--help", "mux", "daemon", "--detached-handshake", "/tmp/m.sock"}, want: false},
		{name: "mux_prefix_help", args: []string{"mux", "--help", "daemon", "--detached-handshake", "/tmp/m.sock"}, want: false},
		{name: "mux_daemon_after_dash", args: []string{"mux", "daemon", "--", "--detached-handshake", "/tmp/m.sock"}, want: false},
		{name: "mux_daemon_option_value_not_flag", args: []string{"mux", "daemon", "-o", "ControlPath=--detached-handshake", "prod"}, want: false},
		{name: "mux_daemon_short_opt_consumes_flag_token", args: []string{"mux", "daemon", "-o", "--detached-handshake", "/tmp/m.sock"}, want: false},
		{name: "mux_daemon_foreground_catches_sighup", args: []string{"mux", "daemon", "prod"}, want: false},
		{name: "mux_daemon_too_many_positionals", args: []string{"mux", "daemon", "--detached-handshake", "/tmp/m.sock", "a", "b"}, want: false},
		{name: "mux_start_not_daemon", args: []string{"mux", "start", "--detached-handshake", "/tmp/m.sock", "prod"}, want: false},
		{name: "ssh_remote_cmd_not_daemon", args: []string{"ssh", "prod", "mux", "daemon", "--detached-handshake", "/tmp/m.sock"}, want: false},
		{name: "ssh_compat_remote_cmd_not_daemon", args: []string{"ssh-compat", "prod", "rsync", "--server", "--detached-handshake", "/tmp/m.sock"}, want: false},
		{name: "ssh_normal", args: []string{"ssh", "prod", "uname"}, want: false},
		{name: "mcp_stdio", args: []string{"mcp", "--transport", "stdio"}, want: false},
		{name: "empty_args", args: nil, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isDaemonOrHelperSubEntry(tc.args); got != tc.want {
				t.Fatalf("isDaemonOrHelperSubEntry(%v) = %v, want %v", tc.args, got, tc.want)
			}
		})
	}
}

func verifyUnixRealOSSignals(t *testing.T, ctx context.Context, router *sigIntRouter, proc *os.Process, termSig os.Signal) int {
	t.Helper()
	ch, release := router.AcquireInterruptChannel()
	defer release()
	if sErr := proc.Signal(os.Interrupt); sErr != nil {
		t.Errorf("发送真实 SIGINT 失败: %v", sErr)
		return 1
	}
	if wErr := waitSignalWithTimeout(ch, 2*time.Second); wErr != nil {
		t.Errorf("真实 SIGINT 未投递至 interruptCh: %v", wErr)
		return 1
	}
	if ctx.Err() != nil {
		t.Errorf("真实 SIGINT 在接管态下不得取消 rootCtx: %v", ctx.Err())
		return 1
	}
	if sErr := proc.Signal(termSig); sErr != nil {
		t.Errorf("发送真实 SIGTERM 失败: %v", sErr)
		return 1
	}
	if wErr := waitSignalWithTimeout(ctx.Done(), 2*time.Second); wErr != nil {
		t.Errorf("真实 SIGTERM 未穿透接管态取消 rootCtx: %v", wErr)
		return 1
	}
	return 0
}
