package osfsutil_test

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wentf9/xops-cli/core/domain/pathalg"
	"github.com/wentf9/xops-cli/core/osfs/internal/osfsutil"
	"github.com/wentf9/xops-cli/core/ports"
)

type stubFileInfo struct {
	name string
	size int64
	mode fs.FileMode
}

func (s stubFileInfo) Name() string       { return s.name }
func (s stubFileInfo) Size() int64        { return s.size }
func (s stubFileInfo) Mode() fs.FileMode  { return s.mode }
func (s stubFileInfo) ModTime() time.Time { return time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC) }
func (s stubFileInfo) IsDir() bool        { return s.mode.IsDir() }
func (s stubFileInfo) Sys() any           { return nil }

type stubDirEntry struct{ info stubFileInfo }

func (d stubDirEntry) Name() string               { return d.info.name }
func (d stubDirEntry) IsDir() bool                { return d.info.IsDir() }
func (d stubDirEntry) Type() fs.FileMode          { return d.info.mode.Type() }
func (d stubDirEntry) Info() (fs.FileInfo, error) { return d.info, nil }

type stubLockedFileBackend struct {
	buf  *bytes.Reader
	info stubFileInfo
}

func (b *stubLockedFileBackend) Read(p []byte) (int, error)           { return b.buf.Read(p) }
func (b *stubLockedFileBackend) Write(p []byte) (int, error)          { return len(p), nil }
func (b *stubLockedFileBackend) Seek(off int64, w int) (int64, error) { return b.buf.Seek(off, w) }
func (b *stubLockedFileBackend) Sync() error                          { return nil }
func (b *stubLockedFileBackend) Truncate(int64) error                 { return nil }
func (b *stubLockedFileBackend) Stat() (fs.FileInfo, error)           { return b.info, nil }

var _ io.ReadWriteSeeker = (*stubLockedFileBackend)(nil)

func TestCollectDirEntriesFor_InvalidFlavorFailClosed(t *testing.T) {
	raw := []fs.DirEntry{
		stubDirEntry{info: stubFileInfo{name: "alpha.txt", size: 5, mode: 0o600}},
	}
	var zeroFlavor pathalg.LocalPathFlavor
	entries, err := osfsutil.CollectDirEntriesFor(raw, zeroFlavor)
	if !errors.Is(err, ports.ErrInvalidArgument) || len(entries) != 0 {
		t.Fatalf("CollectDirEntriesFor(zeroFlavor) = (%v, %v), want ErrInvalidArgument", entries, err)
	}
}

func TestFlavorAwareSiblingSidecarAndLockedFileStat(t *testing.T) {
	colonDest, err := pathalg.ParseLocalRootedDestFor("sub/sddm-:0", pathalg.LocalPathFlavorPOSIX)
	if err != nil {
		t.Fatalf("ParseLocalRootedDestFor: %v", err)
	}
	if _, err := osfsutil.SidecarLockDest(colonDest); !errors.Is(err, pathalg.ErrInvalidLocalDest) {
		t.Fatalf("默认 Windows 规则 SidecarLockDest(colon) 期望拒绝，实际=%v", err)
	}
	lockPOSIX, err := osfsutil.SidecarLockDestFor(colonDest, pathalg.LocalPathFlavorPOSIX)
	if err != nil || lockPOSIX.String() != "sub/sddm-:0.lock" {
		t.Fatalf("SidecarLockDestFor(POSIX) = (%v, %v), want sub/sddm-:0.lock", lockPOSIX, err)
	}
	sibPOSIX, err := osfsutil.SiblingDestFor(colonDest, "peer:1", pathalg.LocalPathFlavorPOSIX)
	if err != nil || sibPOSIX.String() != "sub/peer:1" {
		t.Fatalf("SiblingDestFor(POSIX) = (%v, %v), want sub/peer:1", sibPOSIX, err)
	}

	var active atomic.Bool
	active.Store(true)
	backend := &stubLockedFileBackend{
		buf:  bytes.NewReader([]byte("ok")),
		info: stubFileInfo{name: "sddm-:0.lock", size: 2, mode: 0o600},
	}
	lfWin := osfsutil.NewLockedFile(backend, "sddm-:0.lock", &active)
	if _, err := lfWin.Stat(); !errors.Is(err, pathalg.ErrInvalidComponent) {
		t.Fatalf("默认 Windows LockedFile.Stat(colon) 期望 ErrInvalidComponent，实际=%v", err)
	}
	lfPOSIX := osfsutil.NewLockedFileFor(backend, "sddm-:0.lock", pathalg.LocalPathFlavorPOSIX, &active)
	info, err := lfPOSIX.Stat()
	if err != nil || info.Name() != "sddm-:0.lock" || info.Size() != 2 {
		t.Fatalf("POSIX LockedFile.Stat(colon) = (%+v, %v)", info, err)
	}
}

type fakeAppendFile struct {
	data         []byte
	statErr      error
	writePartial int
	writeErr     error
	syncErrs     []error
	syncCalls    int
	truncateErr  error
	truncateTo   []int64
	closed       bool
}

func (f *fakeAppendFile) Stat() (fs.FileInfo, error) {
	if f.statErr != nil {
		return nil, f.statErr
	}
	return stubFileInfo{name: "wal.log", size: int64(len(f.data)), mode: 0o600}, nil
}

func (f *fakeAppendFile) Write(p []byte) (int, error) {
	if f.writePartial > 0 {
		n := min(f.writePartial, len(p))
		f.data = append(f.data, p[:n]...)
		return n, f.writeErr
	}
	if f.writeErr != nil {
		return 0, f.writeErr
	}
	f.data = append(f.data, p...)
	return len(p), nil
}

func (f *fakeAppendFile) Sync() error {
	idx := f.syncCalls
	f.syncCalls++
	if idx < len(f.syncErrs) {
		return f.syncErrs[idx]
	}
	return nil
}

func (f *fakeAppendFile) Truncate(size int64) error {
	f.truncateTo = append(f.truncateTo, size)
	if f.truncateErr != nil {
		return f.truncateErr
	}
	if size >= 0 && int(size) <= len(f.data) {
		f.data = f.data[:size]
	}
	return nil
}

func (f *fakeAppendFile) Close() error {
	f.closed = true
	return nil
}

func TestWriteAndSyncClose_RollbackAndParentSync(t *testing.T) {
	t.Run("partial_write_error_truncates_and_syncs_rollback", func(t *testing.T) {
		f := &fakeAppendFile{data: []byte("line1\n"), writePartial: 4, writeErr: errors.New("enospc")}
		parentSynced := 0
		err := osfsutil.WriteAndSyncClose(f, []byte("line2-full\n"), func() error { parentSynced++; return nil })
		if err == nil || string(f.data) != "line1\n" || len(f.truncateTo) != 1 || f.truncateTo[0] != 6 || f.syncCalls != 1 || !f.closed || parentSynced != 0 {
			t.Fatalf("partial write rollback mismatch: err=%v data=%q trunc=%v syncs=%d closed=%v parentSynced=%d", err, f.data, f.truncateTo, f.syncCalls, f.closed, parentSynced)
		}
	})
	t.Run("short_write_without_err_rolls_back", func(t *testing.T) {
		f := &fakeAppendFile{data: []byte("ok\n"), writePartial: 2}
		err := osfsutil.WriteAndSyncClose(f, []byte("short\n"), nil)
		if !errors.Is(err, io.ErrShortWrite) || string(f.data) != "ok\n" || len(f.truncateTo) != 1 || f.truncateTo[0] != 3 || !f.closed {
			t.Fatalf("short write rollback mismatch: err=%v data=%q trunc=%v closed=%v", err, f.data, f.truncateTo, f.closed)
		}
	})
	t.Run("sync_failure_rolls_back_unsynced_full_line", func(t *testing.T) {
		f := &fakeAppendFile{data: []byte("prev\n"), syncErrs: []error{errors.New("eio"), nil}}
		parentSynced := 0
		err := osfsutil.WriteAndSyncClose(f, []byte("next-unsynced\n"), func() error { parentSynced++; return nil })
		if err == nil || string(f.data) != "prev\n" || len(f.truncateTo) != 1 || f.truncateTo[0] != 5 || f.syncCalls != 2 || !f.closed || parentSynced != 0 {
			t.Fatalf("sync failure rollback mismatch: err=%v data=%q trunc=%v syncs=%d closed=%v parentSynced=%d", err, f.data, f.truncateTo, f.syncCalls, f.closed, parentSynced)
		}
	})
	t.Run("stat_failure_closes_without_write", func(t *testing.T) {
		f := &fakeAppendFile{data: []byte("x\n"), statErr: errors.New("stat failed")}
		err := osfsutil.WriteAndSyncClose(f, []byte("y\n"), nil)
		if err == nil || string(f.data) != "x\n" || !f.closed {
			t.Fatalf("stat failure mismatch: err=%v data=%q closed=%v", err, f.data, f.closed)
		}
	})
	t.Run("new_empty_file_syncs_parent_dir_once", func(t *testing.T) {
		f := &fakeAppendFile{}
		parentSynced := 0
		err := osfsutil.WriteAndSyncClose(f, []byte("first\n"), func() error { parentSynced++; return nil })
		if err != nil || string(f.data) != "first\n" || parentSynced != 1 || !f.closed {
			t.Fatalf("new file sync mismatch: err=%v data=%q parentSynced=%d closed=%v", err, f.data, parentSynced, f.closed)
		}
	})
	t.Run("existing_nonempty_file_skips_parent_sync", func(t *testing.T) {
		f := &fakeAppendFile{data: []byte("first\n")}
		parentSynced := 0
		err := osfsutil.WriteAndSyncClose(f, []byte("second\n"), func() error { parentSynced++; return nil })
		if err != nil || string(f.data) != "first\nsecond\n" || parentSynced != 0 || !f.closed {
			t.Fatalf("existing file sync mismatch: err=%v data=%q parentSynced=%d closed=%v", err, f.data, parentSynced, f.closed)
		}
	})
	t.Run("truncate_error_invokes_fallback_rollback_after_close", func(t *testing.T) {
		f := &fakeAppendFile{data: []byte("prev\n"), syncErrs: []error{errors.New("eio")}, truncateErr: errors.New("access denied")}
		var fallbackSize int64 = -1
		var closedBeforeFallback bool
		err := osfsutil.WriteAndSyncCloseWithRollback(f, []byte("next\n"), nil, func(origSize int64) {
			closedBeforeFallback = f.closed
			fallbackSize = origSize
		})
		if err == nil || !closedBeforeFallback || fallbackSize != 5 {
			t.Fatalf("fallback rollback mismatch: err=%v closedBefore=%v size=%d", err, closedBeforeFallback, fallbackSize)
		}
	})
	t.Run("sync_parent_error_invokes_fallback_rollback_at_zero", func(t *testing.T) {
		f := &fakeAppendFile{}
		var fallbackSize int64 = -1
		err := osfsutil.WriteAndSyncCloseWithRollback(f, []byte("first\n"), func() error {
			return errors.New("parent sync eio")
		}, func(origSize int64) {
			fallbackSize = origSize
		})
		if err == nil || fallbackSize != 0 {
			t.Fatalf("syncParent rollback mismatch: err=%v fallbackSize=%d", err, fallbackSize)
		}
	})
}

type stubRootOps struct {
	lstatMap  map[string]fs.FileInfo
	renameErr error
	renamed   bool
}

func (r *stubRootOps) Lstat(name string) (fs.FileInfo, error) {
	if fi, ok := r.lstatMap[name]; ok {
		return fi, nil
	}
	return nil, fs.ErrNotExist
}
func (r *stubRootOps) Stat(name string) (fs.FileInfo, error) { return r.Lstat(name) }
func (r *stubRootOps) Rename(string, string) error {
	if r.renameErr != nil {
		return r.renameErr
	}
	r.renamed = true
	return nil
}
func (r *stubRootOps) Remove(string) error                        { return nil }
func (r *stubRootOps) Symlink(string, string) error               { return nil }
func (r *stubRootOps) Chtimes(string, time.Time, time.Time) error { return nil }

func TestPostRenameSyncErrorNeverMatchesNotAppliedSentinels(t *testing.T) {
	oldDest, err := pathalg.ParseLocalRootedDest("stage.part")
	if err != nil {
		t.Fatal(err)
	}
	newDest, err := pathalg.ParseLocalRootedDest("final.bin")
	if err != nil {
		t.Fatal(err)
	}
	for _, injected := range []error{
		ports.ErrPermissionDenied,
		ports.ErrNotFound,
		ports.ErrAlreadyExists,
		ports.ErrInvalidArgument,
		ports.ErrNotRegularFile,
		ports.ErrSymlinkRejected,
	} {
		root := &stubRootOps{
			lstatMap: map[string]fs.FileInfo{
				"stage.part": stubFileInfo{name: "stage.part", size: 8, mode: 0o600},
			},
		}
		rErr := osfsutil.RenameInRoot(root, nil, nil, oldDest, newDest, func(pathalg.LocalRootedDest) error {
			return injected
		})
		if !root.renamed || !errors.Is(rErr, osfsutil.ErrPostRenameSync) {
			t.Fatalf("RenameInRoot(%v) = %v (renamed=%v), want ErrPostRenameSync", injected, rErr, root.renamed)
		}
		if errors.Is(rErr, injected) {
			t.Fatalf("post-rename sync error must NOT unwrap %v: %v", injected, rErr)
		}

		f := &fakeAppendFile{}
		wErr := osfsutil.WriteScopedFile(root, f, oldDest, newDest, func(pathalg.LocalRootedDest) error {
			return injected
		}, func(w io.Writer) error {
			_, e := w.Write([]byte("ok"))
			return e
		})
		if !errors.Is(wErr, osfsutil.ErrPostRenameSync) || errors.Is(wErr, injected) {
			t.Fatalf("WriteScopedFile(%v) = %v, want opaque ErrPostRenameSync", injected, wErr)
		}
	}

	rootPreFail := &stubRootOps{
		lstatMap: map[string]fs.FileInfo{
			"stage.part": stubFileInfo{name: "stage.part", size: 8, mode: 0o600},
		},
		renameErr: fs.ErrPermission,
	}
	preErr := osfsutil.RenameInRoot(rootPreFail, nil, nil, oldDest, newDest, func(pathalg.LocalRootedDest) error { return nil })
	if !errors.Is(preErr, ports.ErrPermissionDenied) || errors.Is(preErr, osfsutil.ErrPostRenameSync) {
		t.Fatalf("pre-rename failure should still map to ErrPermissionDenied, got %v", preErr)
	}
}

type fakeStagedFile struct {
	data         []byte
	pos          int64
	seekCalls    int
	seekErr      error
	seekOverride *int64
	writeCalls   int
	writeErr     error
	syncCalls    int
	syncErr      error
	closeCalls   int
	closeErr     error
	ops          []string
}

func (f *fakeStagedFile) Seek(offset int64, whence int) (int64, error) {
	f.seekCalls++
	f.ops = append(f.ops, "seek")
	if f.seekErr != nil {
		return 0, f.seekErr
	}
	if whence != io.SeekStart {
		return 0, errors.New("unexpected whence")
	}
	if f.seekOverride != nil {
		f.pos = *f.seekOverride
		return f.pos, nil
	}
	f.pos = offset
	return f.pos, nil
}

func (f *fakeStagedFile) Write(p []byte) (int, error) {
	f.writeCalls++
	f.ops = append(f.ops, "write")
	if f.writeErr != nil {
		return 0, f.writeErr
	}
	end := int(f.pos) + len(p)
	if end > len(f.data) {
		grown := make([]byte, end)
		copy(grown, f.data)
		f.data = grown
	}
	copy(f.data[f.pos:end], p)
	f.pos = int64(end)
	return len(p), nil
}

func (f *fakeStagedFile) Sync() error {
	f.syncCalls++
	f.ops = append(f.ops, "sync")
	return f.syncErr
}

func (f *fakeStagedFile) Close() error {
	f.closeCalls++
	f.ops = append(f.ops, "close")
	return f.closeErr
}

func TestValidateStagedWriterArgs(t *testing.T) {
	if err := osfsutil.ValidateStagedWriterArgs(0, 0o600); err != nil {
		t.Fatalf("valid (0, 0600) failed: %v", err)
	}
	if err := osfsutil.ValidateStagedWriterArgs(4096, 0o644); err != nil {
		t.Fatalf("valid (4096, 0644) failed: %v", err)
	}
	for _, tc := range []struct {
		name   string
		offset int64
		perm   fs.FileMode
	}{
		{"negative_offset", -1, 0o600},
		{"zero_perm", 0, 0},
		{"setuid_perm", 0, fs.ModeSetuid | 0o600},
		{"setgid_perm", 0, fs.ModeSetgid | 0o600},
		{"sticky_perm", 0, fs.ModeSticky | 0o600},
		{"dir_perm", 0, fs.ModeDir | 0o700},
	} {
		if err := osfsutil.ValidateStagedWriterArgs(tc.offset, tc.perm); !errors.Is(err, ports.ErrInvalidArgument) {
			t.Fatalf("ValidateStagedWriterArgs(%s) = %v, want ErrInvalidArgument", tc.name, err)
		}
	}
}

func TestWithStagedWriterSyncClose_BufferingAndOrder(t *testing.T) {
	f := &fakeStagedFile{}
	err := osfsutil.WithStagedWriterSyncClose(f, 0, func(w io.Writer) error {
		for range 16 {
			if _, wErr := w.Write(bytes.Repeat([]byte("a"), 1024)); wErr != nil {
				return wErr
			}
		}
		// 16 KiB < 256 KiB buffer, so underlying f.Write must not have been called yet.
		if f.writeCalls != 0 {
			t.Fatalf("expected buffered writes before flush, got %d underlying writes", f.writeCalls)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("WithStagedWriterSyncClose failed: %v", err)
	}
	if f.seekCalls != 0 || f.writeCalls != 1 || f.syncCalls != 1 || f.closeCalls != 1 {
		t.Fatalf("call counts mismatch: seek=%d write=%d sync=%d close=%d", f.seekCalls, f.writeCalls, f.syncCalls, f.closeCalls)
	}
	if len(f.data) != 16*1024 || !bytes.Equal(f.data, bytes.Repeat([]byte("a"), 16*1024)) {
		t.Fatalf("flushed payload mismatch: len=%d", len(f.data))
	}
	wantOps := []string{"write", "sync", "close"}
	if len(f.ops) != len(wantOps) || f.ops[0] != wantOps[0] || f.ops[1] != wantOps[1] || f.ops[2] != wantOps[2] {
		t.Fatalf("op order = %v, want %v", f.ops, wantOps)
	}
}

func TestWithStagedWriterSyncClose_SeekAndErrors(t *testing.T) {
	f := &fakeStagedFile{data: []byte("0123456789")}
	err := osfsutil.WithStagedWriterSyncClose(f, 4, func(w io.Writer) error {
		_, wErr := w.Write([]byte("ABCD"))
		return wErr
	})
	if err != nil || string(f.data) != "0123ABCD89" || f.seekCalls != 1 || f.syncCalls != 1 || f.closeCalls != 1 {
		t.Fatalf("seek resume mismatch: err=%v data=%q seek=%d sync=%d close=%d", err, f.data, f.seekCalls, f.syncCalls, f.closeCalls)
	}

	fSeekErr := &fakeStagedFile{seekErr: fs.ErrPermission}
	called := false
	err = osfsutil.WithStagedWriterSyncClose(fSeekErr, 8, func(io.Writer) error { called = true; return nil })
	if !errors.Is(err, ports.ErrPermissionDenied) || called || fSeekErr.syncCalls != 0 || fSeekErr.closeCalls != 1 {
		t.Fatalf("seek error mismatch: err=%v called=%v sync=%d close=%d", err, called, fSeekErr.syncCalls, fSeekErr.closeCalls)
	}

	wrongPos := int64(3)
	fMismatch := &fakeStagedFile{seekOverride: &wrongPos}
	err = osfsutil.WithStagedWriterSyncClose(fMismatch, 8, func(io.Writer) error { called = true; return nil })
	if err == nil || called || fMismatch.syncCalls != 0 || fMismatch.closeCalls != 1 {
		t.Fatalf("seek mismatch handling failed: err=%v called=%v sync=%d close=%d", err, called, fMismatch.syncCalls, fMismatch.closeCalls)
	}
}

func TestWithStagedWriterSyncClose_FnErrorPreservedAndCleanupErrorsMapped(t *testing.T) {
	f := &fakeStagedFile{syncErr: errors.New("sync-err"), closeErr: errors.New("close-err")}
	// Use fs.ErrPermission deliberately to prove fnErr is NOT remapped through MapOSError.
	fnErr := fs.ErrPermission
	err := osfsutil.WithStagedWriterSyncClose(f, 0, func(w io.Writer) error {
		if _, wErr := w.Write([]byte("resumable-prefix")); wErr != nil {
			return wErr
		}
		return fnErr
	})
	if !errors.Is(err, fnErr) || errors.Unwrap(err) != nil || err.Error() != fnErr.Error() || errors.Is(err, ports.ErrPermissionDenied) {
		t.Fatalf("fn error was modified: got %v (%T), want exact %v", err, err, fnErr)
	}
	if string(f.data) != "resumable-prefix" || f.syncCalls != 1 || f.closeCalls != 1 {
		t.Fatalf("cleanup on fn error mismatch: data=%q sync=%d close=%d", f.data, f.syncCalls, f.closeCalls)
	}

	fFlush := &fakeStagedFile{writeErr: fs.ErrPermission}
	err = osfsutil.WithStagedWriterSyncClose(fFlush, 0, func(w io.Writer) error {
		_, wErr := w.Write([]byte("buffered"))
		return wErr
	})
	if !errors.Is(err, ports.ErrPermissionDenied) || fFlush.syncCalls != 1 || fFlush.closeCalls != 1 {
		t.Fatalf("flush error mapping mismatch: err=%v sync=%d close=%d", err, fFlush.syncCalls, fFlush.closeCalls)
	}

	fSyncClose := &fakeStagedFile{syncErr: errors.New("sync-eio"), closeErr: fs.ErrClosed}
	err = osfsutil.WithStagedWriterSyncClose(fSyncClose, 0, func(w io.Writer) error {
		_, wErr := w.Write([]byte("ok"))
		return wErr
	})
	if !errors.Is(err, fSyncClose.syncErr) || !errors.Is(err, ports.ErrClosed) {
		t.Fatalf("sync+close error mapping mismatch: err=%v", err)
	}
}

func TestWithStagedWriterSyncClose_PanicAndDefensiveGuards(t *testing.T) {
	f := &fakeStagedFile{}
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		_ = osfsutil.WithStagedWriterSyncClose(f, 0, func(w io.Writer) error {
			_, _ = w.Write([]byte("before-panic"))
			panic("staged-writer-boom")
		})
	}()
	if recovered != "staged-writer-boom" {
		t.Fatalf("recovered = %v, want staged-writer-boom", recovered)
	}
	if string(f.data) != "before-panic" || f.syncCalls != 1 || f.closeCalls != 1 {
		t.Fatalf("panic cleanup mismatch: data=%q sync=%d close=%d", f.data, f.syncCalls, f.closeCalls)
	}

	if err := osfsutil.WithStagedWriterSyncClose(nil, 0, func(io.Writer) error { return nil }); !errors.Is(err, ports.ErrInvalidArgument) {
		t.Fatalf("nil file = %v, want ErrInvalidArgument", err)
	}
	fNilCB := &fakeStagedFile{}
	if err := osfsutil.WithStagedWriterSyncClose(fNilCB, 0, nil); !errors.Is(err, ports.ErrNilCallback) || fNilCB.closeCalls != 1 {
		t.Fatalf("nil fn = (%v, close=%d), want (ErrNilCallback, 1)", err, fNilCB.closeCalls)
	}
	fNeg := &fakeStagedFile{}
	if err := osfsutil.WithStagedWriterSyncClose(fNeg, -5, func(io.Writer) error { return nil }); !errors.Is(err, ports.ErrInvalidArgument) || fNeg.closeCalls != 1 {
		t.Fatalf("negative offset = (%v, close=%d), want (ErrInvalidArgument, 1)", err, fNeg.closeCalls)
	}
}
