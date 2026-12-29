//go:build unix

package sys

import (
	"errors"
	"io"
	"os"
	"runtime"
	"slices"
	"sync"

	"github.com/wentf9/xops-cli/core/osfs"
	"github.com/wentf9/xops-cli/core/ports"
	"golang.org/x/sys/unix"
)

func editorPlatformDefaultsOS() (bool, []string) {
	return false, []string{"vi", "nano", "ed"}
}

func getUnixTermios(f *os.File) (*unix.Termios, error) {
	fd := int(f.Fd())
	for {
		t, err := unix.IoctlGetTermios(fd, TermiosReadIoctl)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		runtime.KeepAlive(f)
		return t, err
	}
}

func openEditorControllingTTYOS() (ports.InteractiveProcessIO, func() error, error) {
	inFile, outFile, cleanup, err := osfs.OpenControllingTTY()
	if err != nil {
		return ports.InteractiveProcessIO{}, nil, wrapInteractionUnavailable(err)
	}
	closeCleanup := func() {
		if cleanup != nil {
			_ = cleanup()
		}
	}
	if inFile == nil || outFile == nil {
		closeCleanup()
		return ports.InteractiveProcessIO{}, nil, ports.ErrInteractionUnavailable
	}
	if _, inErr := getUnixTermios(inFile); inErr != nil {
		closeCleanup()
		return ports.InteractiveProcessIO{}, nil, ports.ErrInteractionUnavailable
	}
	if outFile != inFile {
		if _, outErr := getUnixTermios(outFile); outErr != nil {
			closeCleanup()
			return ports.InteractiveProcessIO{}, nil, ports.ErrInteractionUnavailable
		}
	}
	return ports.InteractiveProcessIO{
		Stdin:  inFile,
		Stdout: outFile,
		Stderr: outFile,
	}, cleanup, nil
}

type savedUnixEditorTTY struct {
	file    *os.File
	termios unix.Termios
}

func saveEditorTerminalStateOS(ioCfg ports.InteractiveProcessIO) func() {
	var (
		seen      []*os.File
		saved     []savedUnixEditorTTY
		cursorOut *os.File
	)
	record := func(v any, isOutput bool) {
		f := unwrapStreamFile(v)
		if f == nil {
			return
		}
		if slices.Contains(seen, f) {
			if isOutput && cursorOut == nil && slices.ContainsFunc(saved, func(s savedUnixEditorTTY) bool { return s.file == f }) {
				cursorOut = f
			}
			return
		}
		seen = append(seen, f)
		orig, err := getUnixTermios(f)
		if err != nil || orig == nil {
			return
		}
		saved = append(saved, savedUnixEditorTTY{file: f, termios: *orig})
		if isOutput && cursorOut == nil {
			cursorOut = f
		}
	}
	record(ioCfg.Stdin, false)
	record(ioCfg.Stdout, true)
	record(ioCfg.Stderr, true)
	if len(saved) == 0 {
		return nil
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			for i := range saved {
				_ = setUnixTermios(saved[i].file, &saved[i].termios)
			}
			if cursorOut != nil {
				_, _ = io.WriteString(cursorOut, showCursorSeq)
			}
		})
	}
}
