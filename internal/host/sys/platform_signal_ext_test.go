package sys_test

import (
	"os"
	"runtime"
	"slices"
	"testing"

	"go.uber.org/goleak"

	"github.com/wentf9/xops-cli/internal/host/sys"
)

func TestPlatformHangupAndTerminationSignals(t *testing.T) {
	defer goleak.VerifyNone(t)

	termSigs := sys.TerminationSignals()
	shutSigs := sys.ShutdownSignals()
	hupSig, hasHup := sys.HangupSignal()

	if !slices.Contains(shutSigs, os.Interrupt) {
		t.Fatalf("ShutdownSignals must contain os.Interrupt, got %v", shutSigs)
	}

	if runtime.GOOS == "windows" {
		if hasHup || hupSig != nil {
			t.Fatalf("Windows HangupSignal() = (%v, %v), want (nil, false)", hupSig, hasHup)
		}
		if len(termSigs) != 0 {
			t.Fatalf("Windows TerminationSignals() = %v, want empty", termSigs)
		}
		return
	}

	if !hasHup || hupSig == nil {
		t.Fatalf("Unix HangupSignal() = (%v, %v), want (SIGHUP, true)", hupSig, hasHup)
	}
	if hupSig == os.Interrupt {
		t.Fatalf("Unix HangupSignal() must not equal os.Interrupt")
	}
	if len(termSigs) != 1 || termSigs[0] == os.Interrupt || termSigs[0] == hupSig {
		t.Fatalf("Unix TerminationSignals() = %v, want [SIGTERM] distinct from SIGINT and SIGHUP", termSigs)
	}
	if !slices.Contains(shutSigs, termSigs[0]) {
		t.Fatalf("Unix ShutdownSignals() = %v, want to include %v", shutSigs, termSigs[0])
	}
}
