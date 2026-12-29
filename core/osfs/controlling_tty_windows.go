//go:build windows

package osfs

import (
	"errors"
	"os"
	"sync"

	"github.com/wentf9/xops-cli/core/osfs/internal/osfsutil"
	"github.com/wentf9/xops-cli/core/ports"
	"golang.org/x/sys/windows"
)

// OpenControllingTTY opens the active Windows console input and output devices
// (CONIN$ and CONOUT$) non-inheritably, verifies both are real console character
// devices, and returns handles with an idempotent cleanup function.
func OpenControllingTTY() (*os.File, *os.File, func() error, error) {
	inH, err := openWindowsConsoleHandle("CONIN$", false)
	if err != nil {
		return nil, nil, nil, err
	}
	outH, err := openWindowsConsoleHandle("CONOUT$", true)
	if err != nil {
		_ = windows.CloseHandle(inH)
		return nil, nil, nil, err
	}
	inFile := os.NewFile(uintptr(inH), "CONIN$")
	if inFile == nil {
		_ = windows.CloseHandle(inH)
		_ = windows.CloseHandle(outH)
		return nil, nil, nil, osfsutil.ErrFieldNil(ports.ErrInteractionUnavailable, "os.NewFile")
	}
	outFile := os.NewFile(uintptr(outH), "CONOUT$")
	if outFile == nil {
		_ = inFile.Close()
		_ = windows.CloseHandle(outH)
		return nil, nil, nil, osfsutil.ErrFieldNil(ports.ErrInteractionUnavailable, "os.NewFile")
	}
	var once sync.Once
	var closeErr error
	cleanup := func() error {
		once.Do(func() {
			closeErr = errors.Join(inFile.Close(), outFile.Close())
		})
		return closeErr
	}
	return inFile, outFile, cleanup, nil
}

func openWindowsConsoleHandle(name string, verifyOutputBuffer bool) (windows.Handle, error) {
	pathPtr, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return windows.InvalidHandle, osfsutil.WrapS(ports.ErrInteractionUnavailable, err)
	}
	h, err := windows.CreateFile(
		pathPtr,
		windows.GENERIC_READ|windows.GENERIC_WRITE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE,
		nil,
		windows.OPEN_EXISTING,
		0,
		0,
	)
	if err != nil {
		return windows.InvalidHandle, osfsutil.WrapS(ports.ErrInteractionUnavailable, err)
	}
	if err := verifyWindowsConsoleHandle(h, verifyOutputBuffer); err != nil {
		_ = windows.CloseHandle(h)
		return windows.InvalidHandle, err
	}
	return h, nil
}

func verifyWindowsConsoleHandle(h windows.Handle, verifyOutputBuffer bool) error {
	ft, err := windows.GetFileType(h)
	if err != nil {
		return osfsutil.WrapS(ports.ErrInteractionUnavailable, err)
	}
	if ft != windows.FILE_TYPE_CHAR {
		return ports.ErrInteractionUnavailable
	}
	var mode uint32
	if err := windows.GetConsoleMode(h, &mode); err != nil {
		return osfsutil.WrapS(ports.ErrInteractionUnavailable, err)
	}
	if verifyOutputBuffer {
		var info windows.ConsoleScreenBufferInfo
		if err := windows.GetConsoleScreenBufferInfo(h, &info); err != nil {
			return osfsutil.WrapS(ports.ErrInteractionUnavailable, err)
		}
	}
	return nil
}
