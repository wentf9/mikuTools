//go:build linux

package sys

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"go.uber.org/goleak"
	"golang.org/x/sys/unix"

	"github.com/wentf9/xops-cli/core/conc"
	"github.com/wentf9/xops-cli/core/osfs"
	"github.com/wentf9/xops-cli/core/ports"
)

const editorControllingTTYHelperEnv = "XOPS_SYS_EDITOR_CTTY_HELPER"

func TestEditorControllingTTYLinuxHelperProcess(t *testing.T) {
	mode := os.Getenv(editorControllingTTYHelperEnv)
	switch mode {
	case "no-ctty":
		runEditorCTTYNoCTTYHelper()
	case "with-ctty":
		runEditorCTTYWithCTTYHelper()
	case "raw-hang":
		runEditorRawModeHelper(true)
	case "raw-crash":
		runEditorRawModeHelper(false)
	default:
		return
	}
}

func runEditorRawModeHelper(hang bool) {
	orig, err := unix.IoctlGetTermios(int(os.Stdin.Fd()), unix.TCGETS)
	if err != nil {
		os.Exit(41)
	}
	raw := buildRawUnixTermios(*orig)
	if err := unix.IoctlSetTermios(int(os.Stdin.Fd()), unix.TCSETS, &raw); err != nil {
		os.Exit(42)
	}
	_, _ = io.WriteString(os.Stdout, "\x1b[?25l")
	if !hang {
		os.Exit(9)
	}
	for {
		time.Sleep(time.Second)
	}
}

func runEditorCTTYNoCTTYHelper() {
	inFile, outFile, cleanup, err := osfs.OpenControllingTTY()
	if !errors.Is(err, ports.ErrInteractionUnavailable) || inFile != nil || outFile != nil || cleanup != nil {
		_, _ = fmt.Fprintf(os.Stderr, "no-ctty mismatch: in=%v out=%v cl=%v err=%v\n", inFile, outFile, cleanup != nil, err)
		os.Exit(21)
	}
	if _, _, edErr := openEditorControllingTTYOS(); !errors.Is(edErr, ports.ErrInteractionUnavailable) {
		_, _ = fmt.Fprintf(os.Stderr, "openEditorControllingTTYOS err=%v, want ErrInteractionUnavailable\n", edErr)
		os.Exit(22)
	}
	_, _ = fmt.Fprintln(os.Stdout, "OK:no-ctty")
	os.Exit(0)
}

func runEditorCTTYWithCTTYHelper() {
	ioCfg, cleanup, err := openEditorControllingTTYOS()
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "openEditorControllingTTYOS failed: %v\n", err)
		os.Exit(31)
	}
	if ioCfg.Stdin == nil || ioCfg.Stdout == nil || ioCfg.Stderr == nil || cleanup == nil {
		_, _ = fmt.Fprintf(os.Stderr, "nil IO or cleanup: %+v cleanup=%v\n", ioCfg, cleanup != nil)
		os.Exit(32)
	}
	if _, err := io.WriteString(ioCfg.Stdout, "CTTY-OUT-OK\n"); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "write controlling TTY failed: %v\n", err)
		_ = cleanup()
		os.Exit(33)
	}
	line, err := bufio.NewReader(ioCfg.Stdin).ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "CTTY-IN-OK" {
		_, _ = fmt.Fprintf(os.Stderr, "read controlling TTY = (%q, %v)\n", line, err)
		_ = cleanup()
		os.Exit(34)
	}
	if err := cleanup(); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "first cleanup failed: %v\n", err)
		os.Exit(35)
	}
	if err := cleanup(); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "second cleanup not idempotent: %v\n", err)
		os.Exit(36)
	}
	_, _ = fmt.Fprintln(os.Stdout, "OK:with-ctty")
	os.Exit(0)
}

func TestOpenEditorControllingTTY_LinuxSetsidAndRealControllingPTY(t *testing.T) {
	defer goleak.VerifyNone(t)
	t.Run("NoControllingTTYFailsClosed", testLinuxEditorCTTYNoCTTY)
	t.Run("RealControllingPTYSucceedsWithRedirectedStdio", testLinuxEditorCTTYRealPTY)
}

func testLinuxEditorCTTYNoCTTY(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestEditorControllingTTYLinuxHelperProcess$")
	cmd.Env = append(os.Environ(), editorControllingTTYHelperEnv+"=no-ctty")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("no-ctty helper failed: err=%v stdout=%q stderr=%q", err, stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), "OK:no-ctty") {
		t.Fatalf("unexpected helper stdout=%q stderr=%q", stdout.String(), stderr.String())
	}
}

func testLinuxEditorCTTYRealPTY(t *testing.T) {
	master, slave := openLinuxEditorPTYPair(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestEditorControllingTTYLinuxHelperProcess$")
	cmd.Env = append(os.Environ(), editorControllingTTYHelperEnv+"=with-ctty")
	cmd.ExtraFiles = []*os.File{slave}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 3}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start controlling-TTY helper failed: %v", err)
	}
	if err := exchangeControllingTTYSentinels(master); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatalf("controlling-TTY exchange failed: err=%v stdout=%q stderr=%q", err, stdout.String(), stderr.String())
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("with-ctty helper failed: err=%v stdout=%q stderr=%q", err, stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), "OK:with-ctty") {
		t.Fatalf("unexpected helper stdout=%q stderr=%q", stdout.String(), stderr.String())
	}
}

func openLinuxEditorPTYPair(t *testing.T) (master, slave *os.File) {
	t.Helper()
	ptmx, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		t.Skipf("cannot open /dev/ptmx, skipping real controlling-TTY test: %v", err)
	}
	if err := unix.IoctlSetPointerInt(int(ptmx.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		_ = ptmx.Close()
		t.Fatalf("TIOCSPTLCK: %v", err)
	}
	ptsNum, err := unix.IoctlGetInt(int(ptmx.Fd()), unix.TIOCGPTN)
	if err != nil {
		_ = ptmx.Close()
		t.Fatalf("TIOCGPTN: %v", err)
	}
	if err := unix.IoctlSetWinsize(int(ptmx.Fd()), unix.TIOCSWINSZ, &unix.Winsize{Col: 104, Row: 33}); err != nil {
		_ = ptmx.Close()
		t.Fatalf("TIOCSWINSZ: %v", err)
	}
	pts, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", ptsNum), os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		_ = ptmx.Close()
		t.Fatalf("open slave PTY: %v", err)
	}
	tios, err := unix.IoctlGetTermios(int(pts.Fd()), unix.TCGETS)
	if err != nil {
		_ = pts.Close()
		_ = ptmx.Close()
		t.Fatalf("TCGETS: %v", err)
	}
	noEcho := *tios
	noEcho.Lflag &^= unix.ECHO
	if err := unix.IoctlSetTermios(int(pts.Fd()), unix.TCSETS, &noEcho); err != nil {
		_ = pts.Close()
		_ = ptmx.Close()
		t.Fatalf("TCSETS: %v", err)
	}
	t.Cleanup(func() {
		_ = pts.Close()
		_ = ptmx.Close()
	})
	return ptmx, pts
}

func exchangeControllingTTYSentinels(master *os.File) error {
	pollFds := []unix.PollFd{{Fd: int32(master.Fd()), Events: unix.POLLIN}}
	for {
		ready, err := unix.Poll(pollFds, 5000)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return err
		}
		if ready == 0 || pollFds[0].Revents&unix.POLLIN == 0 {
			return errors.New("timed out waiting for controlling-TTY output")
		}
		break
	}
	gotLine, err := bufio.NewReader(master).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if strings.TrimSpace(gotLine) != "CTTY-OUT-OK" {
		return fmt.Errorf("unexpected PTY line %q", gotLine)
	}
	_, err = io.WriteString(master, "CTTY-IN-OK\n")
	return err
}

func TestRunEditorInteractive_LinuxPTYRestoresTermiosOnCancelAndCrash(t *testing.T) {
	defer goleak.VerifyNone(t)
	t.Run("CancelKillsRawEditor", func(t *testing.T) {
		testLinuxEditorPTYTermiosRestore(t, true)
	})
	t.Run("CrashExitsRawEditor", func(t *testing.T) {
		testLinuxEditorPTYTermiosRestore(t, false)
	})
}

func testLinuxEditorPTYTermiosRestore(t *testing.T, cancelInFlight bool) {
	t.Helper()
	master, slave := openLinuxEditorPTYPair(t)
	orig := prepareCookedLinuxEditorPTY(t, slave)

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	targetFile := filepath.Join(t.TempDir(), "edit.sh")
	if err := os.WriteFile(targetFile, []byte("# draft\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	mode := "raw-crash"
	if cancelInFlight {
		mode = "raw-hang"
	}
	t.Setenv(editorControllingTTYHelperEnv, mode)
	env := fakeEditorEnv{vars: map[string]string{
		"VISUAL": "'" + exe + "' -test.run=^TestEditorControllingTTYLinuxHelperProcess$ --",
	}}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	doneCh := make(chan error, 1)
	var runErr error
	if nErr := conc.RunScoped(context.Background(), func(_ context.Context, n *conc.Nursery) error {
		if gErr := n.Go(func(context.Context) error {
			doneCh <- RunEditorInteractive(ctx, NewSystemProcess(), env, slave, slave, slave, targetFile)
			return nil
		}); gErr != nil {
			return gErr
		}
		if cancelInFlight {
			waitLinuxPTYEntersRawMode(t, slave, doneCh)
			cancel()
		}
		runErr = <-doneCh
		return nil
	}); nErr != nil {
		t.Fatalf("conc.RunScoped: %v", nErr)
	}
	if cancelInFlight {
		if !errors.Is(runErr, context.Canceled) {
			t.Fatalf("canceled editor err = %v, want context.Canceled", runErr)
		}
	} else if !errors.Is(runErr, ports.ErrInteractionCanceled) {
		t.Fatalf("crashed editor err = %v, want ErrInteractionCanceled", runErr)
	}

	after, err := getUnixTermios(slave)
	if err != nil {
		t.Fatalf("getUnixTermios after restore: %v", err)
	}
	if *after != *orig {
		t.Fatalf("PTY termios not restored:\n orig=%+v\nafter=%+v", *orig, *after)
	}
	out := drainLinuxPTYMasterAvailable(t, master)
	if !strings.Contains(out, showCursorSeq) {
		t.Fatalf("expected showCursorSeq (%q) after editor restore, got %q", showCursorSeq, out)
	}
}

func prepareCookedLinuxEditorPTY(t *testing.T, slave *os.File) *unix.Termios {
	t.Helper()
	tios, err := getUnixTermios(slave)
	if err != nil {
		t.Fatalf("getUnixTermios: %v", err)
	}
	cooked := *tios
	cooked.Lflag |= unix.ICANON | unix.ECHO | unix.ISIG
	cooked.Oflag |= unix.OPOST
	if err := setUnixTermios(slave, &cooked); err != nil {
		t.Fatalf("setUnixTermios(cooked): %v", err)
	}
	snap, err := getUnixTermios(slave)
	if err != nil {
		t.Fatalf("getUnixTermios(snap): %v", err)
	}
	return snap
}

func waitLinuxPTYEntersRawMode(t *testing.T, slave *os.File, doneCh <-chan error) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-doneCh:
			t.Fatalf("raw-hang helper exited before entering raw mode: %v", err)
		default:
		}
		cur, err := getUnixTermios(slave)
		if err == nil && cur.Lflag&(unix.ICANON|unix.ECHO|unix.ISIG) == 0 && cur.Oflag&unix.OPOST == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out waiting for raw-hang helper to put PTY into raw mode")
}

func drainLinuxPTYMasterAvailable(t *testing.T, master *os.File) string {
	t.Helper()
	var buf bytes.Buffer
	pollFds := []unix.PollFd{{Fd: int32(master.Fd()), Events: unix.POLLIN}}
	var chunk [256]byte
	for {
		ready, err := unix.Poll(pollFds, 50)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil || ready <= 0 || pollFds[0].Revents&unix.POLLIN == 0 {
			break
		}
		n, rErr := unix.Read(int(master.Fd()), chunk[:])
		if n > 0 {
			buf.Write(chunk[:n])
		}
		if n <= 0 || rErr != nil {
			break
		}
	}
	return buf.String()
}
