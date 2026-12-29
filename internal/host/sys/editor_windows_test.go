//go:build windows

package sys

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/wentf9/xops-cli/core/ports"
)

func TestWindowsEditorConsoleRestore_VTFlagMatrix(t *testing.T) {
	errGetMode := errors.New("get-console-mode-failed")
	cases := []struct {
		name       string
		origMode   uint32
		curMode    uint32
		curErr     error
		isOut      bool
		emitCursor bool
		wantEvents []string
	}{
		{
			name:       "orig_full_vt_restores_then_shows_cursor",
			origMode:   windowsVTOutputFlags,
			curMode:    0,
			isOut:      true,
			emitCursor: true,
			wantEvents: []string{"setMode", "showCursor"},
		},
		{
			name:       "orig_no_vt_cur_full_vt_shows_cursor_before_restore",
			origMode:   0,
			curMode:    windowsVTOutputFlags,
			isOut:      true,
			emitCursor: true,
			wantEvents: []string{"showCursor", "setMode"},
		},
		{
			name:       "orig_vt_only_cur_full_vt_shows_cursor_before_restore",
			origMode:   windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING,
			curMode:    windowsVTOutputFlags,
			isOut:      true,
			emitCursor: true,
			wantEvents: []string{"showCursor", "setMode"},
		},
		{
			name:       "orig_processed_only_cur_full_vt_shows_cursor_before_restore",
			origMode:   windows.ENABLE_PROCESSED_OUTPUT,
			curMode:    windowsVTOutputFlags,
			isOut:      true,
			emitCursor: true,
			wantEvents: []string{"showCursor", "setMode"},
		},
		{
			name:       "orig_no_vt_cur_vt_only_skips_cursor",
			origMode:   0,
			curMode:    windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING,
			isOut:      true,
			emitCursor: true,
			wantEvents: []string{"setMode"},
		},
		{
			name:       "orig_no_vt_cur_processed_only_skips_cursor",
			origMode:   0,
			curMode:    windows.ENABLE_PROCESSED_OUTPUT,
			isOut:      true,
			emitCursor: true,
			wantEvents: []string{"setMode"},
		},
		{
			name:       "orig_no_vt_cur_error_skips_cursor",
			origMode:   0,
			curErr:     errGetMode,
			isOut:      true,
			emitCursor: true,
			wantEvents: []string{"setMode"},
		},
		{
			name:       "emit_cursor_false_skips_cursor",
			origMode:   windowsVTOutputFlags,
			curMode:    windowsVTOutputFlags,
			isOut:      true,
			emitCursor: false,
			wantEvents: []string{"setMode"},
		},
		{
			name:       "non_output_handle_skips_cursor_even_with_vt_bits",
			origMode:   windowsVTOutputFlags,
			curMode:    windowsVTOutputFlags,
			isOut:      false,
			emitCursor: true,
			wantEvents: []string{"setMode"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assertWindowsEditorRestoreOrder(t, tc.origMode, tc.curMode, tc.curErr, tc.isOut, tc.emitCursor, tc.wantEvents)
		})
	}
}

func assertWindowsEditorRestoreOrder(
	t *testing.T,
	origMode, curMode uint32,
	curErr error,
	isOut, emitCursor bool,
	wantEvents []string,
) {
	t.Helper()
	r, w := mustPipePair(t)
	defer func() {
		_ = r.Close()
		_ = w.Close()
	}()
	wantH := windows.Handle(w.Fd())
	var events []string
	ops := windowsEditorConsoleOps{
		getMode: func(h windows.Handle) (uint32, error) {
			if h != wantH {
				t.Errorf("unexpected handle in getMode: got %v want %v", h, wantH)
			}
			return curMode, curErr
		},
		setMode: func(h windows.Handle, mode uint32) error {
			if h != wantH || mode != origMode {
				t.Errorf("setMode(%v, %#x), want (%v, %#x)", h, mode, wantH, origMode)
			}
			events = append(events, "setMode")
			return nil
		},
		writeShow: func(out *os.File, seq string) {
			if out != w || seq != showCursorSeq {
				t.Errorf("writeShow(%p, %q), want (%p, %q)", out, seq, w, showCursorSeq)
			}
			events = append(events, "showCursor")
		},
	}
	restoreWindowsEditorConsole(&savedWindowsEditorConsole{
		file:  w,
		mode:  origMode,
		isOut: isOut,
	}, emitCursor, ops)
	if !slices.Equal(events, wantEvents) {
		t.Fatalf("restore events = %v, want %v", events, wantEvents)
	}
}

func TestSaveEditorTerminalStateWindows_DedupVerifyOutputAndIdempotent(t *testing.T) {
	inR, inW := mustPipePair(t)
	outR, outW := mustPipePair(t)
	errR, errW := mustPipePair(t)
	defer func() {
		_ = inR.Close()
		_ = inW.Close()
		_ = outR.Close()
		_ = outW.Close()
		_ = errR.Close()
		_ = errW.Close()
	}()

	// Real pipe handles must fail checkWindowsConsoleOutputHandle.
	if err := checkWindowsConsoleOutputHandle(outW); err == nil {
		t.Fatal("checkWindowsConsoleOutputHandle must reject non-console pipe handle")
	}

	inH := windows.Handle(inR.Fd())
	outH := windows.Handle(outW.Fd())
	errH := windows.Handle(errW.Fd())

	// Input handle carries 0x0004 (ENABLE_ECHO_INPUT == ENABLE_VIRTUAL_TERMINAL_PROCESSING);
	// verifyOutput rejects it so cursor sequence must only emit once on outW.
	modes := map[windows.Handle]uint32{
		inH:  windowsVTOutputFlags,
		outH: windowsVTOutputFlags,
		errH: windowsVTOutputFlags,
	}
	var setOrder []windows.Handle
	var cursorFiles []*os.File
	ops := windowsEditorConsoleOps{
		getMode: func(h windows.Handle) (uint32, error) {
			m, ok := modes[h]
			if !ok {
				return 0, errors.New("not-console")
			}
			return m, nil
		},
		setMode: func(h windows.Handle, mode uint32) error {
			if mode != modes[h] {
				t.Errorf("restored wrong mode %#x for handle %v", mode, h)
			}
			setOrder = append(setOrder, h)
			return nil
		},
		verifyOutput: func(f *os.File) error {
			if f == outW || f == errW {
				return nil
			}
			return errors.New("not-output-buffer")
		},
		writeShow: func(out *os.File, seq string) {
			if seq != showCursorSeq {
				t.Errorf("unexpected cursor seq %q", seq)
			}
			cursorFiles = append(cursorFiles, out)
		},
	}

	// Duplicate/wrapped outW in Stdout & Stderr must deduplicate cleanly.
	restoreDup := saveEditorTerminalStateWindows(ports.InteractiveProcessIO{
		Stdin:  inR,
		Stdout: &editorTestWrappedWriter{w: outW},
		Stderr: outW,
	}, ops)
	if restoreDup == nil {
		t.Fatal("expected non-nil restore callback")
	}
	restoreDup()
	restoreDup() // idempotent
	if !slices.Equal(setOrder, []windows.Handle{inH, outH}) {
		t.Fatalf("deduped setMode handles = %v, want [%v %v]", setOrder, inH, outH)
	}
	if !slices.Equal(cursorFiles, []*os.File{outW}) {
		t.Fatalf("cursorFiles = %v, want [%p]", cursorFiles, outW)
	}

	// Distinct Stdout and Stderr output buffers emit showCursorSeq only once on Stdout.
	setOrder = nil
	cursorFiles = nil
	restoreDistinct := saveEditorTerminalStateWindows(ports.InteractiveProcessIO{
		Stdin:  inR,
		Stdout: outW,
		Stderr: errW,
	}, ops)
	if restoreDistinct == nil {
		t.Fatal("expected non-nil restore callback for distinct handles")
	}
	restoreDistinct()
	if !slices.Equal(setOrder, []windows.Handle{inH, outH, errH}) {
		t.Fatalf("distinct setMode handles = %v, want [%v %v %v]", setOrder, inH, outH, errH)
	}
	if !slices.Equal(cursorFiles, []*os.File{outW}) {
		t.Fatalf("distinct cursorFiles = %v, want single emit on [%p]", cursorFiles, outW)
	}

	// When Stdout fails verifyOutput, cursor falls back to Stderr output buffer.
	setOrder = nil
	cursorFiles = nil
	opsErrOnly := ops
	opsErrOnly.verifyOutput = func(f *os.File) error {
		if f == errW {
			return nil
		}
		return errors.New("not-output-buffer")
	}
	restoreFallback := saveEditorTerminalStateWindows(ports.InteractiveProcessIO{
		Stdin:  inR,
		Stdout: outW,
		Stderr: errW,
	}, opsErrOnly)
	if restoreFallback == nil {
		t.Fatal("expected non-nil restore callback")
	}
	restoreFallback()
	if !slices.Equal(cursorFiles, []*os.File{errW}) {
		t.Fatalf("fallback cursorFiles = %v, want [%p]", cursorFiles, errW)
	}

	// No valid console handles -> returns nil.
	opsNone := ops
	opsNone.getMode = func(windows.Handle) (uint32, error) {
		return 0, context.Canceled
	}
	if got := saveEditorTerminalStateWindows(ports.InteractiveProcessIO{Stdin: inR, Stdout: outW, Stderr: errW}, opsNone); got != nil {
		t.Fatal("expected nil restore callback when no handle supports GetConsoleMode")
	}
}
