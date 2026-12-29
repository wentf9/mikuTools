package osfsutil

import (
	"bytes"
	"errors"
	"io"
	"sync/atomic"
	"testing"

	"github.com/wentf9/xops-cli/core/ports"
)

type guardObserveStagedFile struct {
	data           bytes.Buffer
	active         *atomic.Bool
	writeSawActive bool
	syncSawActive  bool
	closeSawActive bool
	writeCalls     int
	syncCalls      int
	closeCalls     int
}

func (f *guardObserveStagedFile) Seek(offset int64, whence int) (int64, error) {
	if whence != io.SeekStart {
		return 0, errors.New("unexpected whence")
	}
	return offset, nil
}

func (f *guardObserveStagedFile) Write(p []byte) (int, error) {
	f.writeCalls++
	if f.active.Load() {
		f.writeSawActive = true
	}
	return f.data.Write(p)
}

func (f *guardObserveStagedFile) Sync() error {
	f.syncCalls++
	if f.active.Load() {
		f.syncSawActive = true
	}
	return nil
}

func (f *guardObserveStagedFile) Close() error {
	f.closeCalls++
	if f.active.Load() {
		f.closeSawActive = true
	}
	return nil
}

type guardExitCase struct {
	name      string
	mode      string
	wantPanic bool
	wantErr   error
}

func runGuardExitCase(t *testing.T, tc guardExitCase) {
	t.Helper()
	var active atomic.Bool
	f := &guardObserveStagedFile{active: &active}
	var recovered any
	var gotErr error
	func() {
		defer func() { recovered = recover() }()
		gotErr = withStagedWriterSyncCloseGuard(f, 0, &active, func(w io.Writer) error {
			bw, ok := w.(*BorrowedWriter)
			if !ok || bw.active != &active || !active.Load() {
				t.Fatalf("callback writer must be active *BorrowedWriter bound to guard")
			}
			if _, wErr := w.Write([]byte("buffered-payload")); wErr != nil {
				return wErr
			}
			switch tc.mode {
			case "err":
				return tc.wantErr
			case "panic":
				panic("guard-panic")
			default:
				return nil
			}
		})
	}()

	assertGuardExitOutcome(t, tc, gotErr, recovered)
	assertGuardDisabledAndCleaned(t, &active, f)
}

func assertGuardExitOutcome(t *testing.T, tc guardExitCase, gotErr error, recovered any) {
	t.Helper()
	if tc.wantPanic {
		if recovered != "guard-panic" {
			t.Fatalf("recovered = %v, want guard-panic", recovered)
		}
		return
	}
	if tc.wantErr == nil {
		if gotErr != nil {
			t.Fatalf("gotErr = %v, want nil", gotErr)
		}
		return
	}
	if !errors.Is(gotErr, tc.wantErr) || errors.Unwrap(gotErr) != nil || gotErr.Error() != tc.wantErr.Error() {
		t.Fatalf("gotErr = %v, want exact %v", gotErr, tc.wantErr)
	}
}

func assertGuardDisabledAndCleaned(t *testing.T, active *atomic.Bool, f *guardObserveStagedFile) {
	t.Helper()
	if active.Load() {
		t.Fatal("borrow guard must be false after exit")
	}
	if f.writeSawActive || f.syncSawActive || f.closeSawActive {
		t.Fatalf("guard must be disabled BEFORE flush/sync/close: write=%v sync=%v close=%v",
			f.writeSawActive, f.syncSawActive, f.closeSawActive)
	}
	if f.writeCalls != 1 || f.syncCalls != 1 || f.closeCalls != 1 || f.data.String() != "buffered-payload" {
		t.Fatalf("cleanup mismatch: writes=%d syncs=%d closes=%d data=%q",
			f.writeCalls, f.syncCalls, f.closeCalls, f.data.String())
	}

	// Verify a BorrowedWriter bound to the same expired guard fails closed with ErrHandleExpired.
	late := NewBorrowedWriter(&f.data, active)
	if n, err := late.Write([]byte("late")); !errors.Is(err, ports.ErrHandleExpired) || n != 0 {
		t.Fatalf("late Write = (%d, %v), want (0, ErrHandleExpired)", n, err)
	}
	if n, err := late.Write(nil); !errors.Is(err, ports.ErrHandleExpired) || n != 0 {
		t.Fatalf("late empty Write = (%d, %v), want (0, ErrHandleExpired)", n, err)
	}
	if f.data.String() != "buffered-payload" {
		t.Fatalf("expired writer mutated underlying buffer: %q", f.data.String())
	}
}

func TestWithStagedWriterSyncCloseGuard_DisablesBorrowBeforeFlushSyncClose(t *testing.T) {
	cases := []guardExitCase{
		{name: "normal_exit", mode: "ok"},
		{name: "error_exit", mode: "err", wantErr: errors.New("stream abort")},
		{name: "panic_exit", mode: "panic", wantPanic: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) { runGuardExitCase(t, tc) })
	}
}
