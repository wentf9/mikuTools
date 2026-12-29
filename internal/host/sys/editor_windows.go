//go:build windows

package sys

import (
	"io"
	"os"
	"runtime"
	"slices"
	"sync"

	"github.com/wentf9/xops-cli/core/osfs"
	"github.com/wentf9/xops-cli/core/ports"
	"golang.org/x/sys/windows"
)

func editorPlatformDefaultsOS() (bool, []string) {
	return true, []string{"notepad.exe"}
}

func openEditorControllingTTYOS() (ports.InteractiveProcessIO, func() error, error) {
	inFile, outFile, cleanup, err := osfs.OpenControllingTTY()
	if err != nil {
		return ports.InteractiveProcessIO{}, nil, wrapInteractionUnavailable(err)
	}
	if inFile == nil || outFile == nil || !probeStreamFileTTYOS(inFile).isTTY || !probeStreamFileTTYOS(outFile).isTTY {
		if cleanup != nil {
			_ = cleanup()
		}
		return ports.InteractiveProcessIO{}, nil, ports.ErrInteractionUnavailable
	}
	return ports.InteractiveProcessIO{
		Stdin:  inFile,
		Stdout: outFile,
		Stderr: outFile,
	}, cleanup, nil
}

type savedWindowsEditorConsole struct {
	file  *os.File
	mode  uint32
	isOut bool
}

type windowsEditorConsoleOps struct {
	getMode      func(h windows.Handle) (uint32, error)
	setMode      func(h windows.Handle, mode uint32) error
	verifyOutput func(f *os.File) error
	writeShow    func(out *os.File, seq string)
}

func defaultWindowsEditorConsoleOps() windowsEditorConsoleOps {
	return windowsEditorConsoleOps{
		getMode: func(h windows.Handle) (uint32, error) {
			var mode uint32
			err := windows.GetConsoleMode(h, &mode)
			return mode, err
		},
		setMode:      windows.SetConsoleMode,
		verifyOutput: checkWindowsConsoleOutputHandle,
		writeShow: func(out *os.File, seq string) {
			_, _ = io.WriteString(out, seq)
		},
	}
}

func checkWindowsConsoleOutputHandle(f *os.File) error {
	var info windows.ConsoleScreenBufferInfo
	err := windows.GetConsoleScreenBufferInfo(windows.Handle(f.Fd()), &info)
	runtime.KeepAlive(f)
	return err
}

func saveEditorTerminalStateOS(ioCfg ports.InteractiveProcessIO) func() {
	return saveEditorTerminalStateWindows(ioCfg, defaultWindowsEditorConsoleOps())
}

func saveEditorTerminalStateWindows(ioCfg ports.InteractiveProcessIO, ops windowsEditorConsoleOps) func() {
	var (
		seen      []*os.File
		saved     []savedWindowsEditorConsole
		cursorOut *os.File
	)
	record := func(v any, wantOutput bool) {
		f := unwrapStreamFile(v)
		if f == nil || slices.Contains(seen, f) {
			return
		}
		seen = append(seen, f)
		mode, err := ops.getMode(windows.Handle(f.Fd()))
		runtime.KeepAlive(f)
		if err != nil {
			return
		}
		isOut := wantOutput && ops.verifyOutput(f) == nil
		saved = append(saved, savedWindowsEditorConsole{file: f, mode: mode, isOut: isOut})
		if isOut && cursorOut == nil {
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
				restoreWindowsEditorConsole(&saved[i], cursorOut != nil && saved[i].file == cursorOut, ops)
			}
		})
	}
}

func restoreWindowsEditorConsole(s *savedWindowsEditorConsole, emitCursor bool, ops windowsEditorConsoleOps) {
	h := windows.Handle(s.file.Fd())
	defer runtime.KeepAlive(s.file)
	if !emitCursor || !s.isOut {
		_ = ops.setMode(h, s.mode)
		return
	}
	if s.mode&windowsVTOutputFlags == windowsVTOutputFlags {
		_ = ops.setMode(h, s.mode)
		ops.writeShow(s.file, showCursorSeq)
		return
	}
	if curMode, err := ops.getMode(h); err == nil && curMode&windowsVTOutputFlags == windowsVTOutputFlags {
		ops.writeShow(s.file, showCursorSeq)
	}
	_ = ops.setMode(h, s.mode)
}
