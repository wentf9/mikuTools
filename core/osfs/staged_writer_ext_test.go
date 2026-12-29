package osfs_test

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/wentf9/xops-cli/core/domain/pathalg"
	"github.com/wentf9/xops-cli/core/osfs"
	"github.com/wentf9/xops-cli/core/ports"
)

func TestWithStagedFileWriter_StreamingLargePayloadAndInlineHash(t *testing.T) {
	fsPort := osfs.NewScopedRootFS()
	rootDir := mustLocalDir(t, t.TempDir())
	stageDest := mustLocalDest(t, "stage/stream.part")

	// Multi-chunk streaming payload exceeding 256 KiB bufio buffer (> 2 full flushes + trailing partial).
	const totalBytes = 600 * 1024
	payload := make([]byte, totalBytes)
	for i := range payload {
		payload[i] = byte((i*31 + 17) & 0xff)
	}
	wantHash := sha256.Sum256(payload)

	err := fsPort.WithRoot(rootDir, func(root ports.RootHandle) error {
		if err := root.MkdirAll(mustLocalDest(t, "stage"), 0o700); err != nil {
			return err
		}
		sw, ok := root.(ports.StreamingStagedWriter)
		if !ok {
			t.Fatal("osfs RootHandle 必须实现 ports.StreamingStagedWriter")
		}
		inlineHash := sha256.New()
		if err := sw.WithStagedFileWriter(stageDest, 0, 0o600, func(w io.Writer) error {
			// Exercise the exact Component 5 inline-hash MultiWriter pattern under xopsvet/linearlease.
			dst := io.MultiWriter(w, inlineHash)
			const step = 32 * 1024
			for off := 0; off < len(payload); off += step {
				if _, wErr := dst.Write(payload[off:min(off+step, len(payload))]); wErr != nil {
					return wErr
				}
			}
			return nil
		}); err != nil {
			return err
		}
		if !bytes.Equal(inlineHash.Sum(nil), wantHash[:]) {
			t.Fatalf("inline sha256 mismatch")
		}
		verifyStagedRegularContent(t, root, stageDest, totalBytes, wantHash)
		return nil
	})
	if err != nil {
		t.Fatalf("WithStagedFileWriter streaming failed: %v", err)
	}
}

func verifyStagedRegularContent(t *testing.T, root ports.RootHandle, dest pathalg.LocalRootedDest, wantSize int64, wantHash [32]byte) {
	t.Helper()
	info, sErr := root.Stat(dest)
	if sErr != nil {
		t.Fatalf("Stat(%s): %v", dest, sErr)
	}
	if !info.IsRegular() || info.Size() != wantSize {
		t.Fatalf("staged file info = (%+v), want regular size=%d", info, wantSize)
	}
	if runtime.GOOS != "windows" && info.Perm() != 0o600 {
		t.Fatalf("staged file perm = %04o, want 0600", info.Perm())
	}
	lim, lErr := ports.NewReadLimits(wantSize + 1024)
	if lErr != nil {
		t.Fatal(lErr)
	}
	got, rErr := root.ReadAllBounded(dest, lim)
	if rErr != nil {
		t.Fatalf("ReadAllBounded(%s): %v", dest, rErr)
	}
	if gotHash := sha256.Sum256(got); gotHash != wantHash {
		t.Fatalf("streamed sha256 mismatch: got=%x want=%x", gotHash, wantHash)
	}
}

func TestWithStagedFileWriter_OffsetResumeAndZeroByte(t *testing.T) {
	fsPort := osfs.NewScopedRootFS()
	rootDir := mustLocalDir(t, t.TempDir())
	lim, err := ports.NewReadLimits(4096)
	if err != nil {
		t.Fatal(err)
	}

	err = fsPort.WithRoot(rootDir, func(root ports.RootHandle) error {
		if err := root.MkdirAll(mustLocalDest(t, "stage"), 0o700); err != nil {
			return err
		}
		sw, ok := root.(ports.StreamingStagedWriter)
		if !ok {
			t.Fatal("osfs RootHandle 必须实现 ports.StreamingStagedWriter")
		}
		resumeDest := mustLocalDest(t, "stage/resume.part")
		for _, step := range []struct {
			off  int64
			data string
		}{
			{0, "HELLO_OLD_TAIL"},
			{6, "NEW"},
			{14, "_APPENDED"},
			{0, ""},
		} {
			if wErr := sw.WithStagedFileWriter(resumeDest, step.off, 0o600, func(w io.Writer) error {
				if step.data == "" {
					return nil
				}
				_, err := w.Write([]byte(step.data))
				return err
			}); wErr != nil {
				return wErr
			}
		}
		gotResume, rErr := root.ReadAllBounded(resumeDest, lim)
		if rErr != nil || string(gotResume) != "HELLO_NEW_TAIL_APPENDED" {
			t.Fatalf("offset resume content = (%q, %v), want HELLO_NEW_TAIL_APPENDED", string(gotResume), rErr)
		}

		emptyDest := mustLocalDest(t, "stage/empty.part")
		if wErr := sw.WithStagedFileWriter(emptyDest, 0, 0o600, func(io.Writer) error { return nil }); wErr != nil {
			return wErr
		}
		emptyInfo, eErr := root.Stat(emptyDest)
		if eErr != nil || !emptyInfo.IsRegular() || emptyInfo.Size() != 0 {
			t.Fatalf("empty staged file = (%+v, %v), want regular size 0", emptyInfo, eErr)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("WithStagedFileWriter offset resume failed: %v", err)
	}
}

func TestWithStagedFileWriter_SymlinkAndNonRegularRejection(t *testing.T) {
	fsPort := osfs.NewScopedRootFS()
	rootDir := mustLocalDir(t, t.TempDir())
	lim, err := ports.NewReadLimits(1024)
	if err != nil {
		t.Fatal(err)
	}

	err = fsPort.WithRoot(rootDir, func(root ports.RootHandle) error {
		sw, ok := root.(ports.StreamingStagedWriter)
		if !ok {
			t.Fatal("osfs RootHandle 必须实现 ports.StreamingStagedWriter")
		}
		dirDest := mustLocalDest(t, "subdir")
		if err := root.MkdirAll(dirDest, 0o700); err != nil {
			return err
		}
		assertStagedWriterRejected(t, sw, dirDest, ports.ErrNotRegularFile)

		if probeSymlinkErr(t) != nil {
			return nil
		}
		victimDest := mustLocalDest(t, "victim.txt")
		if err := root.CreateExclusive(victimDest, 0o600, func(w io.Writer) error {
			_, wErr := w.Write([]byte("untouched"))
			return wErr
		}); err != nil {
			return err
		}
		leafLink := mustLocalDest(t, "leaf.link")
		dirLink := mustLocalDest(t, "dir.link")
		if err := errors.Join(root.CreateSymlink(leafLink, "victim.txt"), root.CreateSymlink(dirLink, "subdir")); err != nil {
			return err
		}
		assertStagedWriterRejected(t, sw, leafLink, ports.ErrSymlinkRejected)
		assertStagedWriterRejected(t, sw, mustLocalDest(t, "dir.link/child.part"), ports.ErrSymlinkRejected)

		got, rErr := root.ReadAllBounded(victimDest, lim)
		if rErr != nil || string(got) != "untouched" {
			t.Fatalf("victim content = (%q, %v), want untouched", string(got), rErr)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("symlink/non-regular rejection failed: %v", err)
	}
}

func assertStagedWriterRejected(t *testing.T, sw ports.StreamingStagedWriter, dest pathalg.LocalRootedDest, wantErr error) {
	t.Helper()
	called := false
	err := sw.WithStagedFileWriter(dest, 0, 0o600, func(w io.Writer) error {
		called = true
		_, _ = w.Write([]byte("pwned"))
		return nil
	})
	if !errors.Is(err, wantErr) || called {
		t.Fatalf("WithStagedFileWriter(%s) = (%v, called=%v), want (%v, false)", dest, err, called, wantErr)
	}
}

func assertExactUnmodifiedErr(t *testing.T, label string, got, want error) {
	t.Helper()
	if !errors.Is(got, want) || errors.Unwrap(got) != nil || got.Error() != want.Error() {
		t.Fatalf("%s error modified: got=%v (%T) want exact %v", label, got, got, want)
	}
}

func TestWithStagedFileWriter_DomainErrorFlushesAndPreservesExactError(t *testing.T) {
	fsPort := osfs.NewScopedRootFS()
	rootDir := mustLocalDir(t, t.TempDir())
	lim, err := ports.NewReadLimits(4096)
	if err != nil {
		t.Fatal(err)
	}

	errDest := mustLocalDest(t, "partial-err.part")
	domainErr := errors.New("simulated remote stream failure")
	if err := fsPort.WithRoot(rootDir, func(root ports.RootHandle) error {
		sw, ok := root.(ports.StreamingStagedWriter)
		if !ok {
			t.Fatal("osfs RootHandle 必须实现 ports.StreamingStagedWriter")
		}
		gotErr := sw.WithStagedFileWriter(errDest, 0, 0o600, func(w io.Writer) error {
			// Write < 256 KiB so bytes stay in bufio.Writer until Flush on error exit.
			if _, wErr := w.Write([]byte("persisted-prefix-before-err")); wErr != nil {
				return wErr
			}
			return domainErr
		})
		assertExactUnmodifiedErr(t, "domain", gotErr, domainErr)

		// Also verify raw fs.ErrPermission returned by fn is NOT wrapped into ports.ErrPermissionDenied.
		rawErr := sw.WithStagedFileWriter(errDest, 27, 0o600, func(w io.Writer) error {
			if _, wErr := w.Write([]byte("-tail")); wErr != nil {
				return wErr
			}
			return fs.ErrPermission
		})
		assertExactUnmodifiedErr(t, "raw fs.ErrPermission", rawErr, fs.ErrPermission)
		if errors.Is(rawErr, ports.ErrPermissionDenied) {
			t.Fatalf("raw fn error must NOT be wrapped into ErrPermissionDenied: %v", rawErr)
		}

		got, rErr := root.ReadAllBounded(errDest, lim)
		if rErr != nil || string(got) != "persisted-prefix-before-err-tail" {
			t.Fatalf("flushed prefix after fn error = (%q, %v)", string(got), rErr)
		}
		return nil
	}); err != nil {
		t.Fatalf("domain error test failed: %v", err)
	}
}

func TestWithStagedFileWriter_PanicFlushesClosesAndPropagates(t *testing.T) {
	fsPort := osfs.NewScopedRootFS()
	dir := t.TempDir()
	rootDir := mustLocalDir(t, dir)
	lim, err := ports.NewReadLimits(4096)
	if err != nil {
		t.Fatal(err)
	}

	panicDest := mustLocalDest(t, "panic.part")
	finalDest := mustLocalDest(t, "panic-final.part")
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		_ = fsPort.WithRoot(rootDir, func(root ports.RootHandle) error {
			sw, ok := root.(ports.StreamingStagedWriter)
			if !ok {
				t.Fatal("osfs RootHandle 必须实现 ports.StreamingStagedWriter")
			}
			return sw.WithStagedFileWriter(panicDest, 0, 0o600, func(w io.Writer) error {
				_, _ = w.Write([]byte("persisted-before-panic"))
				panic("simulated callback panic")
			})
		})
	}()
	if recovered != "simulated callback panic" {
		t.Fatalf("panic value = %v, want simulated callback panic", recovered)
	}
	if err := fsPort.WithRoot(rootDir, func(root ports.RootHandle) error {
		if rErr := root.Rename(panicDest, finalDest); rErr != nil {
			return rErr
		}
		got, rErr := root.ReadAllBounded(finalDest, lim)
		if rErr != nil || string(got) != "persisted-before-panic" {
			t.Fatalf("post-panic flushed data = (%q, %v), want persisted-before-panic", string(got), rErr)
		}
		return nil
	}); err != nil {
		t.Fatalf("post-panic handle cleanup/persistence verification failed: %v", err)
	}

	rawDisk, err := os.ReadFile(filepath.Join(dir, "panic-final.part"))
	if err != nil || !bytes.Equal(rawDisk, []byte("persisted-before-panic")) {
		t.Fatalf("disk content = (%q, %v)", string(rawDisk), err)
	}
}

func TestWithStagedFileWriter_Validation(t *testing.T) {
	fsPort := osfs.NewScopedRootFS()
	rootDir := mustLocalDir(t, t.TempDir())
	validDest := mustLocalDest(t, "valid.part")
	var zeroDest pathalg.LocalRootedDest

	if err := fsPort.WithRoot(rootDir, func(root ports.RootHandle) error {
		sw, ok := root.(ports.StreamingStagedWriter)
		if !ok {
			t.Fatal("osfs RootHandle 必须实现 ports.StreamingStagedWriter")
		}
		if err := sw.WithStagedFileWriter(validDest, 0, 0o600, nil); !errors.Is(err, ports.ErrNilCallback) {
			t.Fatalf("nil fn = %v, want ErrNilCallback", err)
		}
		if err := sw.WithStagedFileWriter(zeroDest, 0, 0o600, func(io.Writer) error { return nil }); !errors.Is(err, ports.ErrInvalidArgument) {
			t.Fatalf("zero dest = %v, want ErrInvalidArgument", err)
		}
		if err := sw.WithStagedFileWriter(validDest, -1, 0o600, func(io.Writer) error { return nil }); !errors.Is(err, ports.ErrInvalidArgument) {
			t.Fatalf("negative offset = %v, want ErrInvalidArgument", err)
		}
		for _, badPerm := range []fs.FileMode{0, fs.ModeSetuid | 0o600, fs.ModeSetgid | 0o600, fs.ModeSticky | 0o600, fs.ModeDir | 0o700} {
			if err := sw.WithStagedFileWriter(validDest, 0, badPerm, func(io.Writer) error { return nil }); !errors.Is(err, ports.ErrInvalidArgument) {
				t.Fatalf("bad perm %#o = %v, want ErrInvalidArgument", badPerm, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("validation test failed: %v", err)
	}
}
