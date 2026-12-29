//go:build linux

package osfs

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	"go.uber.org/goleak"
	"golang.org/x/sys/unix"

	"github.com/wentf9/xops-cli/core/ports"
)

func TestOpenControllingTTYPath_LinuxRealPTYSuccessSymlinkRejectAndIdempotentClose(t *testing.T) {
	defer goleak.VerifyNone(t)

	ptmx, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		t.Skipf("cannot open /dev/ptmx in this environment, skipping real PTY test: %v", err)
	}
	defer func() { _ = ptmx.Close() }()

	if err := unix.IoctlSetPointerInt(int(ptmx.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		t.Fatalf("TIOCSPTLCK: %v", err)
	}
	ptsNum, err := unix.IoctlGetInt(int(ptmx.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Fatalf("TIOCGPTN: %v", err)
	}
	if err := unix.IoctlSetWinsize(int(ptmx.Fd()), unix.TIOCSWINSZ, &unix.Winsize{Col: 100, Row: 30}); err != nil {
		t.Fatalf("TIOCSWINSZ: %v", err)
	}
	slavePath := fmt.Sprintf("/dev/pts/%d", ptsNum)

	// Symlink pointing to a real PTY must still fail closed via O_NOFOLLOW.
	linkPath := filepath.Join(t.TempDir(), "pty-link")
	if err := os.Symlink(slavePath, linkPath); err != nil {
		t.Fatalf("Symlink: %v", err)
	}
	if inF, outF, cl, sErr := openControllingTTYPath(linkPath); !errors.Is(sErr, ports.ErrInteractionUnavailable) || inF != nil || outF != nil || cl != nil {
		t.Fatalf("symlink to PTY = (%v, %v, %v, %v), want ErrInteractionUnavailable + nil", inF, outF, cl != nil, sErr)
	}

	// Opening the real PTY path directly must verify S_IFCHR + TIOCGWINSZ and close idempotently.
	inFile, outFile, cleanup, err := openControllingTTYPath(slavePath)
	if err != nil {
		t.Fatalf("openControllingTTYPath(%q) failed: %v", slavePath, err)
	}
	if inFile == nil || outFile == nil || cleanup == nil || inFile != outFile {
		t.Fatalf("unexpected handles: in=%v out=%v cleanup=%v", inFile, outFile, cleanup != nil)
	}
	ws, err := unix.IoctlGetWinsize(int(inFile.Fd()), unix.TIOCGWINSZ)
	if err != nil || ws.Col != 100 || ws.Row != 30 {
		_ = cleanup()
		t.Fatalf("TIOCGWINSZ = (%+v, %v), want 100x30", ws, err)
	}
	if err := cleanup(); err != nil {
		t.Fatalf("first cleanup failed: %v", err)
	}
	if err := cleanup(); err != nil {
		t.Fatalf("second cleanup must be idempotent: %v", err)
	}
	if _, wErr := io.WriteString(outFile, "closed"); wErr == nil {
		t.Fatal("write after cleanup succeeded unexpectedly")
	}
}
