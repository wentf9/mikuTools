//go:build unix

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"go.uber.org/goleak"

	"github.com/wentf9/xops-cli/core/conc"
	"github.com/wentf9/xops-cli/core/ports"
	"github.com/wentf9/xops-cli/internal/entry/cli"
	"github.com/wentf9/xops-cli/internal/entry/execrepl"
	"github.com/wentf9/xops-cli/internal/host/sys"
)

type unixPTYTermiosSnap struct {
	iflag    uint64
	oflag    uint64
	lflag    uint64
	pendin   uint64
	hasOPOST bool
	rawInput bool
}

// sameRestoredUnixPTYTermios compares termios before/after raw mode restoration
// while masking the kernel-managed transient PENDIN bit: Apple XNU (bsd/kern/tty.c)
// unconditionally asserts PENDIN (0x20000000) in c_lflag whenever TIOCSETA/TIOCSETAW
// transitions !ICANON -> ICANON until the next tty read clears it.
func sameRestoredUnixPTYTermios(before, after unixPTYTermiosSnap) bool {
	pendinMask := before.pendin | after.pendin
	return after.iflag == before.iflag &&
		after.oflag == before.oflag &&
		(after.lflag&^pendinMask) == (before.lflag&^pendinMask)
}

func TestSameRestoredUnixPTYTermios_IgnoresKernelPendinOnly(t *testing.T) {
	const darwinPendin = uint64(0x20000000)
	before := unixPTYTermiosSnap{
		iflag:    11010,
		oflag:    3,
		lflag:    0x5cb,
		pendin:   darwinPendin,
		hasOPOST: true,
	}
	afterWithPendin := before
	afterWithPendin.lflag |= darwinPendin
	if !sameRestoredUnixPTYTermios(before, afterWithPendin) {
		t.Fatalf("expected PENDIN-only delta to be accepted: before=%+v after=%+v", before, afterWithPendin)
	}
	afterOtherLflag := afterWithPendin
	afterOtherLflag.lflag &^= 0x100 // ICANON cleared
	if sameRestoredUnixPTYTermios(before, afterOtherLflag) {
		t.Fatalf("expected non-PENDIN lflag mutation to fail: before=%+v after=%+v", before, afterOtherLflag)
	}
	afterOtherIflag := afterWithPendin
	afterOtherIflag.iflag ^= 1
	if sameRestoredUnixPTYTermios(before, afterOtherIflag) {
		t.Fatalf("expected iflag mutation to fail: before=%+v after=%+v", before, afterOtherIflag)
	}
	afterOtherOflag := afterWithPendin
	afterOtherOflag.oflag ^= 1
	if sameRestoredUnixPTYTermios(before, afterOtherOflag) {
		t.Fatalf("expected oflag mutation to fail: before=%+v after=%+v", before, afterOtherOflag)
	}
}

func TestBuildExecModeTerminal_UnixPTYInputOnlyAndWrapped(t *testing.T) {
	defer goleak.VerifyNone(t)
	master, slave := openRealUnixPTYPair(t, 104, 32)
	_, outSlave := openRealUnixPTYPair(t, 104, 32)
	pipeR, pipeW, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	t.Cleanup(func() {
		_ = pipeR.Close()
		_ = pipeW.Close()
	})

	origTermios := ensureUnixPTYOPOST(t, slave)

	inputOnlyCases := []struct {
		name string
		out  io.Writer
	}{
		{name: "Discard", out: io.Discard},
		{name: "RedirectedPipeFile", out: pipeW},
		{name: "WrappedRedirectedPipeFile", out: &execModeWrappedWriter{w: pipeW}},
		{name: "NonFileBuffer", out: &bytes.Buffer{}},
		{name: "NilOut", out: nil},
	}

	for _, tc := range inputOnlyCases {
		t.Run(tc.name, func(t *testing.T) {
			term, bErr := buildExecModeTerminal(slave, tc.out)
			if bErr != nil {
				t.Fatalf("buildExecModeTerminal(%s): %v", tc.name, bErr)
			}
			verifyUnixInputOnlyExecTerminal(t, term, master, slave, origTermios)
		})
	}

	t.Run("WrappedTTYOutIsInteractive", func(t *testing.T) {
		wrappedOut := &execModeWrappedWriter{w: outSlave}
		term, bErr := buildExecModeTerminal(slave, wrappedOut)
		if bErr != nil {
			t.Fatalf("buildExecModeTerminal(wrapped TTY): %v", bErr)
		}
		if !term.IsInteractive() || !isInputTTYPort(term) {
			t.Fatalf("wrapped TTY out expected interactive=true inputTTY=true, got interactive=%v inputTTY=%v", term.IsInteractive(), isInputTTYPort(term))
		}
	})
}

func verifyUnixInputOnlyExecTerminal(
	t *testing.T,
	term ports.TerminalPort,
	master, slave *os.File,
	origTermios unixPTYTermiosSnap,
) {
	t.Helper()
	if term.IsInteractive() {
		t.Fatal("input-only terminal must report IsInteractive() == false")
	}
	if !isInputTTYPort(term) {
		t.Fatal("TTY stdin must report IsInputTTY() == true")
	}
	inRaw, ok := term.(inputRawTerminal)
	if !ok {
		t.Fatalf("terminal %T does not implement inputRawTerminal", term)
	}
	if err := inRaw.WithInputRawTerminal(context.Background(), func(h ports.TerminalHandle) error {
		cur := probeUnixPTYTermios(t, slave)
		if !cur.rawInput {
			t.Fatalf("input-only raw mode did not clear ICANON|ECHO|ISIG: lflag=%#x", cur.lflag)
		}
		if cur.oflag != origTermios.oflag || !cur.hasOPOST {
			t.Fatalf("input-only raw mode must preserve Oflag/OPOST: orig=%#x got=%#x", origTermios.oflag, cur.oflag)
		}
		if _, wErr := h.Write([]byte("must-reject")); !errors.Is(wErr, ports.ErrUnsupported) {
			t.Fatalf("input-only handle.Write = %v, want ErrUnsupported", wErr)
		}
		if _, wErr := master.Write([]byte{'k'}); wErr != nil {
			return wErr
		}
		var b [1]byte
		if _, rErr := io.ReadFull(h, b[:]); rErr != nil {
			return rErr
		}
		if b[0] != 'k' {
			t.Fatalf("raw read got %q, want 'k'", b[0])
		}
		return nil
	}); err != nil {
		t.Fatalf("WithInputRawTerminal failed: %v", err)
	}
	after := probeUnixPTYTermios(t, slave)
	if !sameRestoredUnixPTYTermios(origTermios, after) {
		t.Fatalf("termios not restored: before=%+v after=%+v", origTermios, after)
	}
	assertUnixPTYMasterIdle(t, master)
}

func TestReadExecPromptHook_UnixPTYInputOnlyWrappedAndInterruptCh(t *testing.T) {
	defer goleak.VerifyNone(t)
	t.Run("RedirectedNonFilePromptOut", testReadExecPromptUnixPTYRedirected)
	t.Run("WrappedTTYPromptOut", testReadExecPromptUnixPTYWrappedTTY)
	t.Run("OSSigIntCancelsPrompt", testReadExecPromptUnixPTYOSSigInt)
}

func testReadExecPromptUnixPTYRedirected(t *testing.T) {
	defer goleak.VerifyNone(t)
	master, slave := openRealUnixPTYPair(t, 80, 24)
	_ = ensureUnixPTYOPOST(t, slave)

	var promptBuf bytes.Buffer
	var (
		gotScript   string
		gotCanceled bool
		gotErr      error
	)
	doneCh := make(chan struct{})

	testCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if nErr := conc.RunScoped(testCtx, func(scopeCtx context.Context, n *conc.Nursery) error {
		if gErr := n.Go(func(wCtx context.Context) error {
			if wErr := waitUnixPTYRawMode(wCtx, slave, doneCh, 3*time.Second); wErr != nil {
				return wErr
			}
			_, wErr := io.WriteString(master, "echo pty-prompt\r\x04")
			return wErr
		}); gErr != nil {
			return gErr
		}
		defer close(doneCh)
		gotScript, gotCanceled, gotErr = readExecPromptHook(scopeCtx, nil, cli.ExecPromptRequest{
			Banner:     "should-be-suppressed",
			LinePrompt: "> ",
			MaxBytes:   4096,
			Stdin:      slave,
			PromptOut:  &promptBuf,
		})
		return nil
	}); nErr != nil {
		t.Fatalf("conc.RunScoped: %v", nErr)
	}
	if gotErr != nil || gotCanceled || gotScript != "echo pty-prompt" {
		t.Fatalf("readExecPromptHook redirected = (%q, %v, %v), want (%q, false, nil)", gotScript, gotCanceled, gotErr, "echo pty-prompt")
	}
	if promptBuf.Len() != 0 {
		t.Fatalf("non-TTY PromptOut must suppress prompt output, got %q", promptBuf.String())
	}
	assertUnixPTYMasterIdle(t, master)
}

func testReadExecPromptUnixPTYWrappedTTY(t *testing.T) {
	defer goleak.VerifyNone(t)
	inMaster, inSlave := openRealUnixPTYPair(t, 80, 24)
	outMaster, outSlave := openRealUnixPTYPair(t, 80, 24)
	outCol := newPipeCollector()
	wrappedOut := &execModeWrappedWriter{w: outSlave}

	var (
		gotScript   string
		gotCanceled bool
		gotErr      error
	)
	testCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if nErr := conc.RunScoped(testCtx, func(scopeCtx context.Context, n *conc.Nursery) error {
		if gErr := n.Go(func(context.Context) error { outCol.drain(outMaster); return nil }); gErr != nil {
			return gErr
		}
		if gErr := n.Go(func(wCtx context.Context) error {
			if wErr := outCol.waitPromptRoundErr(wCtx, "> ", 1, 3*time.Second); wErr != nil {
				return wErr
			}
			_, wErr := io.WriteString(inMaster, "echo wrapped-prompt\r\x04")
			return wErr
		}); gErr != nil {
			return gErr
		}
		defer func() { _ = outSlave.Close() }()
		gotScript, gotCanceled, gotErr = readExecPromptHook(scopeCtx, nil, cli.ExecPromptRequest{
			Banner:     "wrapped-banner",
			LinePrompt: "> ",
			MaxBytes:   4096,
			Stdin:      inSlave,
			PromptOut:  wrappedOut,
		})
		return nil
	}); nErr != nil {
		t.Fatalf("conc.RunScoped: %v", nErr)
	}
	if gotErr != nil || gotCanceled || gotScript != "echo wrapped-prompt" {
		t.Fatalf("readExecPromptHook wrapped TTY = (%q, %v, %v), want (%q, false, nil)", gotScript, gotCanceled, gotErr, "echo wrapped-prompt")
	}
	if !strings.Contains(outCol.String(), "wrapped-banner") {
		t.Fatalf("wrapped TTY PromptOut missing banner, got %q", outCol.String())
	}
}

func testReadExecPromptUnixPTYOSSigInt(t *testing.T) {
	defer goleak.VerifyNone(t)
	_, inSlave := openRealUnixPTYPair(t, 80, 24)
	outMaster, outSlave := openRealUnixPTYPair(t, 80, 24)
	outCol := newPipeCollector()
	intSigCh := make(chan os.Signal, 4)

	code := runWithInterruptChannel(context.Background(), intSigCh, func(rootCtx context.Context, router *sigIntRouter) int {
		var (
			gotCanceled bool
			gotErr      error
		)
		runCtx, cancelRun := context.WithTimeout(rootCtx, 10*time.Second)
		defer cancelRun()
		if nErr := conc.RunScoped(runCtx, func(scopeCtx context.Context, n *conc.Nursery) error {
			if gErr := n.Go(func(context.Context) error { outCol.drain(outMaster); return nil }); gErr != nil {
				return gErr
			}
			if gErr := n.Go(func(wCtx context.Context) error {
				if wErr := outCol.waitPromptRoundErr(wCtx, "> ", 1, 3*time.Second); wErr != nil {
					return wErr
				}
				intSigCh <- os.Interrupt
				return nil
			}); gErr != nil {
				return gErr
			}
			defer func() { _ = outSlave.Close() }()
			_, gotCanceled, gotErr = readExecPromptHook(scopeCtx, router, cli.ExecPromptRequest{
				Banner:     "press ctrl-c",
				LinePrompt: "> ",
				MaxBytes:   4096,
				Stdin:      inSlave,
				PromptOut:  outSlave,
			})
			return nil
		}); nErr != nil {
			t.Errorf("conc.RunScoped: %v", nErr)
			return 1
		}
		if gotErr != nil || !gotCanceled || rootCtx.Err() != nil {
			t.Errorf("OS SIGINT prompt expected canceled=true err=nil rootCtx=nil, got canceled=%v err=%v rootCtx=%v", gotCanceled, gotErr, rootCtx.Err())
			return 1
		}
		intSigCh <- os.Interrupt
		if wErr := waitSignalWithTimeout(rootCtx.Done(), 2*time.Second); wErr != nil {
			t.Errorf("releasing prompt lease did not restore default rootCtx cancel: %v", wErr)
			return 1
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("OS SIGINT prompt PTY test failed: exit=%d", code)
	}
}

func TestRunExecREPLHook_UnixPTYRedirectedAndOSSigInt(t *testing.T) {
	defer goleak.VerifyNone(t)
	t.Run("RedirectedStdoutStderrInputOnly", testRunExecREPLUnixPTYRedirected)
	t.Run("OSSigIntIdleMultilineAndScript", testRunExecREPLUnixPTYOSSigInt)
}

func testRunExecREPLUnixPTYRedirected(t *testing.T) {
	defer goleak.VerifyNone(t)
	master, slave := openRealUnixPTYPair(t, 80, 24)
	_ = ensureUnixPTYOPOST(t, slave)
	pipeR, pipeW, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	t.Cleanup(func() {
		_ = pipeR.Close()
		_ = pipeW.Close()
	})

	var errBuf bytes.Buffer
	executedCh := make(chan string, 4)
	doneCh := make(chan struct{})
	var runErr error

	testCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if nErr := conc.RunScoped(testCtx, func(scopeCtx context.Context, n *conc.Nursery) error {
		if gErr := n.Go(func(wCtx context.Context) error {
			if wErr := waitUnixPTYRawMode(wCtx, slave, doneCh, 3*time.Second); wErr != nil {
				return wErr
			}
			if _, wErr := io.WriteString(master, "echo pty-repl\r"); wErr != nil {
				return wErr
			}
			select {
			case <-executedCh:
			case <-doneCh:
				return nil
			case <-wCtx.Done():
				return wCtx.Err()
			case <-time.After(3 * time.Second):
				return errors.New("timed out waiting for redirected PTY REPL execute")
			}
			if wErr := waitUnixPTYRawMode(wCtx, slave, doneCh, 3*time.Second); wErr != nil {
				return wErr
			}
			_, wErr := io.WriteString(master, ":quit\r")
			return wErr
		}); gErr != nil {
			return gErr
		}
		defer close(doneCh)
		runErr = runExecREPLHook(scopeCtx, nil, sys.NewHomeAwareEnv(sys.NewSystemEnv()), cli.ExecREPLRequest{
			TargetLabel: "node-a",
			NoHistory:   true,
			MaxBytes:    4096,
			Execute: func(_ context.Context, sub execrepl.Submission) error {
				executedCh <- sub.Text
				return nil
			},
			Stdin:  slave,
			Stdout: pipeW,
			Stderr: &errBuf,
		})
		return nil
	}); nErr != nil {
		t.Fatalf("conc.RunScoped: %v", nErr)
	}
	if runErr != nil {
		t.Fatalf("runExecREPLHook redirected failed: %v stderr=%q", runErr, errBuf.String())
	}
	assertUnixPTYMasterIdle(t, master)
}

func testRunExecREPLUnixPTYOSSigInt(t *testing.T) {
	defer goleak.VerifyNone(t)
	inMaster, inSlave := openRealUnixPTYPair(t, 100, 30)
	outMaster, outSlave := openRealUnixPTYPair(t, 100, 30)
	outCol := newPipeCollector()
	intSigCh := make(chan os.Signal, 8)
	var executed []string

	code := runWithInterruptChannel(context.Background(), intSigCh, func(rootCtx context.Context, router *sigIntRouter) int {
		var runErr error
		runCtx, cancelRun := context.WithTimeout(rootCtx, 10*time.Second)
		defer cancelRun()
		if nErr := conc.RunScoped(runCtx, func(scopeCtx context.Context, n *conc.Nursery) error {
			if gErr := n.Go(func(context.Context) error { outCol.drain(outMaster); return nil }); gErr != nil {
				return gErr
			}
			if gErr := n.Go(func(wCtx context.Context) error {
				return driveExecREPLPTYInterruptFlow(wCtx, outCol, inMaster, intSigCh)
			}); gErr != nil {
				return gErr
			}
			defer func() { _ = outSlave.Close() }()
			runErr = runExecREPLHook(scopeCtx, router, sys.NewHomeAwareEnv(sys.NewSystemEnv()), cli.ExecREPLRequest{
				TargetLabel: "node-a",
				NoHistory:   true,
				MaxBytes:    4096,
				Execute: func(_ context.Context, sub execrepl.Submission) error {
					executed = append(executed, sub.Text)
					return nil
				},
				Stdin:  inSlave,
				Stdout: outSlave,
				Stderr: outSlave,
			})
			return nil
		}); nErr != nil {
			t.Errorf("conc.RunScoped: %v", nErr)
			return 1
		}
		if runErr != nil || rootCtx.Err() != nil {
			t.Errorf("REPL must survive OS SIGINT in prompt/multiline/:script: runErr=%v rootCtx=%v out=%q", runErr, rootCtx.Err(), outCol.String())
			return 1
		}
		if !slices.Equal(executed, []string{"echo survived"}) {
			t.Errorf("executed = %#v, want [echo survived]", executed)
			return 1
		}
		outStr := outCol.String()
		if !strings.Contains(outStr, "input canceled") || !strings.Contains(outStr, "script input canceled") {
			t.Errorf("missing expected cancel notices in PTY output: %q", outStr)
			return 1
		}
		intSigCh <- os.Interrupt
		if wErr := waitSignalWithTimeout(rootCtx.Done(), 2*time.Second); wErr != nil {
			t.Errorf("releasing REPL lease did not restore default rootCtx cancel: %v", wErr)
			return 1
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("OS SIGINT REPL PTY test failed: exit=%d", code)
	}
}

func driveExecREPLPTYInterruptFlow(
	ctx context.Context,
	outCol *pipeCollector,
	inMaster *os.File,
	intSigCh chan<- os.Signal,
) error {
	const primaryPrompt = "xops(node-a)> "

	// Round 1: idle at primary prompt -> OS SIGINT interrupts cleanly.
	if err := outCol.waitPromptRoundErr(ctx, primaryPrompt, 1, 3*time.Second); err != nil {
		return err
	}
	intSigCh <- os.Interrupt

	// Round 2: enter heredoc multiline continuation -> OS SIGINT cancels buffer.
	if err := outCol.waitPromptRoundErr(ctx, primaryPrompt, 2, 3*time.Second); err != nil {
		return err
	}
	if _, err := io.WriteString(inMaster, "cat <<EOF\r"); err != nil {
		return err
	}
	if err := outCol.waitPromptRoundErr(ctx, "heredoc(EOF)> ", 3, 3*time.Second); err != nil {
		return err
	}
	intSigCh <- os.Interrupt

	// Round 4: enter :script -> type one line -> OS SIGINT cancels :script.
	if err := outCol.waitPromptRoundErr(ctx, primaryPrompt, 4, 3*time.Second); err != nil {
		return err
	}
	if _, err := io.WriteString(inMaster, ":script\r"); err != nil {
		return err
	}
	if err := outCol.waitPromptRoundErr(ctx, "> ", 5, 3*time.Second); err != nil {
		return err
	}
	if _, err := io.WriteString(inMaster, "echo canceled-script\r"); err != nil {
		return err
	}
	if err := outCol.waitPromptRoundErr(ctx, "> ", 6, 3*time.Second); err != nil {
		return err
	}
	intSigCh <- os.Interrupt

	// Round 7: execute a normal command to prove REPL is healthy, then quit.
	if err := outCol.waitPromptRoundErr(ctx, primaryPrompt, 7, 3*time.Second); err != nil {
		return err
	}
	if _, err := io.WriteString(inMaster, "echo survived\r"); err != nil {
		return err
	}
	if err := outCol.waitPromptRoundErr(ctx, primaryPrompt, 8, 3*time.Second); err != nil {
		return err
	}
	_, err := io.WriteString(inMaster, ":quit\r")
	return err
}

func probeUnixPTYTermios(t *testing.T, slave *os.File) unixPTYTermiosSnap {
	t.Helper()
	pyBin, err := exec.LookPath("python3")
	if err != nil {
		t.Skipf("python3 not found: %v", err)
	}
	const script = `import sys, termios
a = termios.tcgetattr(3)
pendin = getattr(termios, "PENDIN", 0x20000000 if sys.platform == "darwin" else 0)
has_opost = 1 if (a[1] & termios.OPOST) else 0
raw_in = 1 if (a[3] & (termios.ICANON | termios.ECHO | termios.ISIG)) == 0 else 0
print(f"{a[0]} {a[1]} {a[3]} {pendin} {has_opost} {raw_in}")
`
	cmd := exec.Command(pyBin, "-c", script)
	cmd.ExtraFiles = []*os.File{slave}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("probeUnixPTYTermios failed: %v (%s)", err, string(out))
	}
	var snap unixPTYTermiosSnap
	var hasOPOST, rawInput int
	if _, sErr := fmt.Sscanf(strings.TrimSpace(string(out)), "%d %d %d %d %d %d", &snap.iflag, &snap.oflag, &snap.lflag, &snap.pendin, &hasOPOST, &rawInput); sErr != nil {
		t.Fatalf("parse termios output %q: %v", string(out), sErr)
	}
	snap.hasOPOST = hasOPOST == 1
	snap.rawInput = rawInput == 1
	return snap
}

func ensureUnixPTYOPOST(t *testing.T, slave *os.File) unixPTYTermiosSnap {
	t.Helper()
	pyBin, err := exec.LookPath("python3")
	if err != nil {
		t.Skipf("python3 not found: %v", err)
	}
	const script = `import termios
a = termios.tcgetattr(3)
a[1] |= termios.OPOST
termios.tcsetattr(3, termios.TCSANOW, a)
`
	cmd := exec.Command(pyBin, "-c", script)
	cmd.ExtraFiles = []*os.File{slave}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ensureUnixPTYOPOST failed: %v (%s)", err, string(out))
	}
	return probeUnixPTYTermios(t, slave)
}

func waitUnixPTYRawMode(ctx context.Context, slave *os.File, doneCh <-chan struct{}, timeout time.Duration) error {
	pyBin, err := exec.LookPath("python3")
	if err != nil {
		return err
	}
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return conc.RunScoped(waitCtx, func(_ context.Context, n *conc.Nursery) error {
		stopWatch := make(chan struct{})
		defer close(stopWatch)
		if gErr := n.Go(func(wCtx context.Context) error {
			select {
			case <-doneCh:
				cancel()
			case <-stopWatch:
			case <-wCtx.Done():
			}
			return nil
		}); gErr != nil {
			return gErr
		}
		const script = `import sys, termios, time
while True:
    a = termios.tcgetattr(3)
    if (a[3] & (termios.ICANON | termios.ECHO)) == 0:
        sys.exit(0)
    time.sleep(0.005)
`
		cmd := exec.CommandContext(waitCtx, pyBin, "-c", script)
		cmd.ExtraFiles = []*os.File{slave}
		out, rErr := cmd.CombinedOutput()
		if rErr != nil {
			select {
			case <-doneCh:
				return nil
			default:
				return fmt.Errorf("waitUnixPTYRawMode failed: %w (%s)", rErr, string(out))
			}
		}
		return nil
	})
}

func assertUnixPTYMasterIdle(t *testing.T, master *os.File) {
	t.Helper()
	fd := int(master.Fd())
	if err := syscall.SetNonblock(fd, true); err != nil {
		t.Fatalf("syscall.SetNonblock(master, true): %v", err)
	}
	defer func() { _ = syscall.SetNonblock(fd, false) }()

	deadline := time.Now().Add(100 * time.Millisecond)
	var leaked [64]byte
	for {
		n, err := syscall.Read(fd, leaked[:])
		if n > 0 {
			t.Fatalf("input-only terminal must not write any bytes (e.g. show-cursor) to stdin PTY: got=%q", string(leaked[:n]))
		}
		if err != nil && !errors.Is(err, syscall.EAGAIN) && !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			t.Fatalf("syscall.Read(master): %v", err)
		}
		if time.Now().After(deadline) {
			return
		}
		timer := time.NewTimer(10 * time.Millisecond)
		<-timer.C
	}
}
