package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"go.uber.org/goleak"

	"github.com/wentf9/xops-cli/core/conc"
	"github.com/wentf9/xops-cli/core/domain/algebraic"
	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	"github.com/wentf9/xops-cli/core/engine"
	"github.com/wentf9/xops-cli/core/osfs"
	"github.com/wentf9/xops-cli/core/ports"
	"github.com/wentf9/xops-cli/internal/entry/cli"
	"github.com/wentf9/xops-cli/internal/entry/execrepl"
	"github.com/wentf9/xops-cli/internal/host/sys"
)

type failingTightenerScopedFS struct {
	ports.ScopedRootFS
	tightenErr error
}

func (f *failingTightenerScopedFS) TightenOwnerOnly(pathalg.LocalDir, algebraic.Option[pathalg.LocalRootedDest]) error {
	return f.tightenErr
}

var _ ports.PermissionTightener = (*failingTightenerScopedFS)(nil)

type execModeWrappedWriter struct {
	w io.Writer
}

func (w *execModeWrappedWriter) Write(p []byte) (int, error) {
	return w.w.Write(p)
}

func (w *execModeWrappedWriter) Unwrap() io.Writer {
	return w.w
}

func TestEditExecScript_TightenStageDirAndFailClosed(t *testing.T) {
	defer goleak.VerifyNone(t)
	_, xopsHome := setupIsolatedRootEnv(t)
	env := sys.NewHomeAwareEnv(sys.NewSystemEnv())

	stagePath := filepath.Join(filepath.FromSlash(xopsHome.String()), execEditStageDirName)
	if err := os.MkdirAll(stagePath, 0o755); err != nil {
		t.Fatalf("MkdirAll(%s): %v", stagePath, err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(stagePath, 0o755); err != nil {
			t.Fatalf("Chmod(%s, 0755): %v", stagePath, err)
		}
	}

	raw, err := editExecScriptWithRunner(
		context.Background(),
		nil,
		env,
		osfs.NewScopedRootFS(),
		sys.NewCryptoEntropy(),
		cli.ExecEditRequest{Template: "\n" + execrepl.ScissorsLine + "\n", MaxBytes: 1024},
		func(_ context.Context, _ *sys.SystemProcess, _ ports.EnvPort, _ io.Reader, _, _ io.Writer, filePath string) error {
			return os.WriteFile(filePath, []byte("echo tightened\n"+execrepl.ScissorsLine+"\n"), 0o600)
		},
	)
	if err != nil {
		t.Fatalf("editExecScriptWithRunner failed: %v", err)
	}
	if !strings.Contains(string(raw), "echo tightened") {
		t.Fatalf("unexpected edited payload: %q", string(raw))
	}
	assertEditStageDirEmpty(t, xopsHome)

	if runtime.GOOS != "windows" {
		info, sErr := os.Stat(stagePath)
		if sErr != nil {
			t.Fatalf("Stat(%s): %v", stagePath, sErr)
		}
		if gotPerm := info.Mode().Perm(); gotPerm != fs.FileMode(0o700) {
			t.Fatalf("edit-tmp perm = %o, want 0700", gotPerm)
		}
	}

	// Failing tightener must fail closed before invoking the editor.
	editorCalled := false
	failFS := &failingTightenerScopedFS{
		ScopedRootFS: osfs.NewScopedRootFS(),
		tightenErr:   ports.ErrPermissionDenied,
	}
	_, tErr := editExecScriptWithRunner(
		context.Background(),
		nil,
		env,
		failFS,
		sys.NewCryptoEntropy(),
		cli.ExecEditRequest{Template: "\n", MaxBytes: 1024},
		func(context.Context, *sys.SystemProcess, ports.EnvPort, io.Reader, io.Writer, io.Writer, string) error {
			editorCalled = true
			return nil
		},
	)
	if !errors.Is(tErr, ports.ErrPermissionDenied) {
		t.Fatalf("failing tightener expected ErrPermissionDenied, got %v", tErr)
	}
	if editorCalled {
		t.Fatal("editor must not be invoked when stageDir tightening fails")
	}
}

func TestEditExecScript_SigRouterPauseStandaloneAndNested(t *testing.T) {
	defer goleak.VerifyNone(t)
	t.Run("StandalonePauseAndRestore", testEditExecScriptStandaloneSigPause)
	t.Run("NestedInsideActiveREPLLease", testEditExecScriptNestedSigPause)
}

func testEditExecScriptStandaloneSigPause(t *testing.T) {
	defer goleak.VerifyNone(t)
	_, xopsHome := setupIsolatedRootEnv(t)
	env := sys.NewHomeAwareEnv(sys.NewSystemEnv())
	intSigCh := make(chan os.Signal, 4)

	code := runWithInterruptChannel(context.Background(), intSigCh, func(rootCtx context.Context, router *sigIntRouter) int {
		raw, err := editExecScriptWithRunner(
			rootCtx,
			router,
			env,
			osfs.NewScopedRootFS(),
			sys.NewCryptoEntropy(),
			cli.ExecEditRequest{Template: "\n" + execrepl.ScissorsLine + "\n", MaxBytes: 1024},
			func(callCtx context.Context, _ *sys.SystemProcess, _ ports.EnvPort, _ io.Reader, _, _ io.Writer, filePath string) error {
				router.dispatchInterrupt()
				if callCtx.Err() != nil {
					return callCtx.Err()
				}
				if router.WasInterrupted() {
					return errors.New("standalone editor SIGINT must not mark router interrupted")
				}
				return os.WriteFile(filePath, []byte("echo survived-sigint\n"+execrepl.ScissorsLine+"\n"), 0o600)
			},
		)
		if err != nil {
			t.Errorf("editExecScriptWithRunner failed: %v", err)
			return 1
		}
		if !strings.Contains(string(raw), "echo survived-sigint") {
			t.Errorf("unexpected edited content: %q", string(raw))
			return 1
		}
		if rootCtx.Err() != nil {
			t.Errorf("rootCtx must remain active after paused editor exits: %v", rootCtx.Err())
			return 1
		}
		intSigCh <- os.Interrupt
		if wErr := waitSignalWithTimeout(rootCtx.Done(), 2*time.Second); wErr != nil {
			t.Errorf("default rootCtx cancel not restored after editor exited: %v", wErr)
			return 1
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("standalone pause test failed: exit=%d", code)
	}
	assertEditStageDirEmpty(t, xopsHome)
}

func testEditExecScriptNestedSigPause(t *testing.T) {
	defer goleak.VerifyNone(t)
	_, xopsHome := setupIsolatedRootEnv(t)
	env := sys.NewHomeAwareEnv(sys.NewSystemEnv())
	intSigCh := make(chan os.Signal, 4)

	code := runWithInterruptChannel(context.Background(), intSigCh, func(rootCtx context.Context, router *sigIntRouter) int {
		replCh, release := router.AcquireInterruptChannel()
		defer release()

		_, err := editExecScriptWithRunner(
			rootCtx,
			router,
			env,
			osfs.NewScopedRootFS(),
			sys.NewCryptoEntropy(),
			cli.ExecEditRequest{Template: "\n" + execrepl.ScissorsLine + "\n", MaxBytes: 1024},
			func(callCtx context.Context, _ *sys.SystemProcess, _ ports.EnvPort, _ io.Reader, _, _ io.Writer, filePath string) error {
				router.dispatchInterrupt()
				select {
				case <-replCh:
					return errors.New("paused :edit must not deliver SIGINT to outer REPL lease")
				default:
				}
				if callCtx.Err() != nil {
					return callCtx.Err()
				}
				return os.WriteFile(filePath, []byte("echo nested-edit\n"), 0o600)
			},
		)
		if err != nil {
			t.Errorf("nested editExecScriptWithRunner failed: %v", err)
			return 1
		}
		select {
		case <-replCh:
			t.Error("stray interrupt leaked into REPL lease after :edit exited")
			return 1
		default:
		}
		router.dispatchInterrupt()
		if wErr := waitSignalWithTimeout(replCh, 2*time.Second); wErr != nil {
			t.Errorf("outer REPL lease was clobbered after :edit resumed: %v", wErr)
			return 1
		}
		if rootCtx.Err() != nil {
			t.Errorf("outer REPL lease should still prevent rootCtx cancel: %v", rootCtx.Err())
			return 1
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("nested pause test failed: exit=%d", code)
	}
	assertEditStageDirEmpty(t, xopsHome)
}

func TestEditExecScript_DeletedTempFileReturnsInteractionCanceled(t *testing.T) {
	defer goleak.VerifyNone(t)
	_, xopsHome := setupIsolatedRootEnv(t)
	env := sys.NewHomeAwareEnv(sys.NewSystemEnv())

	// Editor removes the temp file and exits 0 -> must map to ErrInteractionCanceled, NOT ErrNotFound.
	_, err := editExecScriptWithRunner(
		context.Background(),
		nil,
		env,
		osfs.NewScopedRootFS(),
		sys.NewCryptoEntropy(),
		cli.ExecEditRequest{Template: "\n" + execrepl.ScissorsLine + "\n", MaxBytes: 1024},
		func(_ context.Context, _ *sys.SystemProcess, _ ports.EnvPort, _ io.Reader, _, _ io.Writer, filePath string) error {
			return os.Remove(filePath)
		},
	)
	if !errors.Is(err, engine.ErrInteractionCanceled) {
		t.Fatalf("deleted temp file expected engine.ErrInteractionCanceled, got %v", err)
	}
	if errors.Is(err, engine.ErrNotFound) || errors.Is(err, ports.ErrNotFound) || domi18n.HasErrorID(err, domi18n.KeyPortsNotFound) {
		t.Fatalf("deleted temp file must NOT match ErrNotFound (would misreport no editor): %v", err)
	}
	assertEditStageDirEmpty(t, xopsHome)

	// Contrast: missing editor binary returned by runEditor must still map to engine.ErrNotFound.
	_, noEditorErr := editExecScriptWithRunner(
		context.Background(),
		nil,
		env,
		osfs.NewScopedRootFS(),
		sys.NewCryptoEntropy(),
		cli.ExecEditRequest{Template: "\n", MaxBytes: 1024},
		func(context.Context, *sys.SystemProcess, ports.EnvPort, io.Reader, io.Writer, io.Writer, string) error {
			return ports.ErrNotFound
		},
	)
	if !errors.Is(noEditorErr, engine.ErrNotFound) {
		t.Fatalf("missing editor expected engine.ErrNotFound, got %v", noEditorErr)
	}
	if errors.Is(noEditorErr, engine.ErrInteractionCanceled) {
		t.Fatalf("missing editor must not match ErrInteractionCanceled: %v", noEditorErr)
	}
	assertEditStageDirEmpty(t, xopsHome)
}

func TestEditExecScript_NearMaxBytesWithScissorsFooterHeadroom(t *testing.T) {
	defer goleak.VerifyNone(t)
	_, xopsHome := setupIsolatedRootEnv(t)
	env := sys.NewHomeAwareEnv(sys.NewSystemEnv())

	const scriptLimit int64 = 1024
	scriptBody := strings.Repeat("a", int(scriptLimit)-1) + "\n"
	footer := execrepl.ScissorsLine + "\n# Guidance comment appended below scissors line.\n"
	fullPayload := scriptBody + footer
	if int64(len(fullPayload)) <= scriptLimit {
		t.Fatalf("test setup bug: fullPayload len=%d must exceed scriptLimit=%d", len(fullPayload), scriptLimit)
	}

	raw, err := editExecScriptWithRunner(
		context.Background(),
		nil,
		env,
		osfs.NewScopedRootFS(),
		sys.NewCryptoEntropy(),
		cli.ExecEditRequest{Template: fullPayload, MaxBytes: scriptLimit},
		func(_ context.Context, _ *sys.SystemProcess, _ ports.EnvPort, _ io.Reader, _, _ io.Writer, filePath string) error {
			return os.WriteFile(filePath, []byte(fullPayload), 0o600)
		},
	)
	if err != nil {
		t.Fatalf("near-MaxBytes script + scissors footer should read back within headroom, got err=%v", err)
	}
	extracted, ok := execrepl.ExtractEditedScript(string(raw))
	if !ok || extracted != scriptBody {
		t.Fatalf("extracted script mismatch: ok=%v len=%d wantLen=%d", ok, len(extracted), len(scriptBody))
	}
	assertEditStageDirEmpty(t, xopsHome)

	// Exceeding MaxBytes + bounded CRLF/footer headroom must fail closed with engine.ErrLimitExceeded.
	oversize := bytes.Repeat([]byte("z"), int(execEditReadLimit(scriptLimit, "\n"))+1)
	_, overErr := editExecScriptWithRunner(
		context.Background(),
		nil,
		env,
		osfs.NewScopedRootFS(),
		sys.NewCryptoEntropy(),
		cli.ExecEditRequest{Template: "\n", MaxBytes: scriptLimit},
		func(_ context.Context, _ *sys.SystemProcess, _ ports.EnvPort, _ io.Reader, _, _ io.Writer, filePath string) error {
			return os.WriteFile(filePath, oversize, 0o600)
		},
	)
	if !errors.Is(overErr, engine.ErrLimitExceeded) {
		t.Fatalf("payload above headroom expected engine.ErrLimitExceeded, got %v", overErr)
	}
	assertEditStageDirEmpty(t, xopsHome)

	// Large multi-thousand-line CRLF script whose LF-normalized size <= MaxBytes
	// must read back within bounded CRLF body headroom (not fail with ErrLimitExceeded).
	const crlfScriptLimit int64 = 12 * 1024
	crlfLines := strings.Repeat("a\n", int(crlfScriptLimit/2)) // 6144 lines => 12288 LF bytes, 18432 CRLF bytes (+6144 > 4096)
	crlfPayload := strings.ReplaceAll(crlfLines+footer, "\n", "\r\n")
	rawCRLF, crlfErr := editExecScriptWithRunner(
		context.Background(),
		nil,
		env,
		osfs.NewScopedRootFS(),
		sys.NewCryptoEntropy(),
		cli.ExecEditRequest{Template: "\n" + footer, MaxBytes: crlfScriptLimit},
		func(_ context.Context, _ *sys.SystemProcess, _ ports.EnvPort, _ io.Reader, _, _ io.Writer, filePath string) error {
			return os.WriteFile(filePath, []byte(crlfPayload), 0o600)
		},
	)
	if crlfErr != nil {
		t.Fatalf("CRLF-expanded script within normalized MaxBytes should succeed, got err=%v", crlfErr)
	}
	extractedCRLF, okCRLF := execrepl.ExtractEditedScript(string(rawCRLF))
	if !okCRLF || extractedCRLF != crlfLines || int64(len(extractedCRLF)) != crlfScriptLimit {
		t.Fatalf("CRLF extracted script mismatch: ok=%v len=%d wantLen=%d", okCRLF, len(extractedCRLF), crlfScriptLimit)
	}
	assertEditStageDirEmpty(t, xopsHome)

	if got := execEditReadLimit(math.MaxInt64, ""); got != math.MaxInt64 {
		t.Fatalf("execEditReadLimit(MaxInt64) = %d, want MaxInt64", got)
	}

	// Large scissors footer (>4 KiB, e.g. long multi-node target list) must scale headroom
	// so a near-MaxBytes script still succeeds while post-strip limit stays authoritative.
	bigFooter := execrepl.ScissorsLine + "\n# " + strings.Repeat("node-long-fqdn,", 600) + "\n"
	bigPayload := scriptBody + bigFooter
	rawBig, bigErr := editExecScriptWithRunner(
		context.Background(),
		nil,
		env,
		osfs.NewScopedRootFS(),
		sys.NewCryptoEntropy(),
		cli.ExecEditRequest{Template: bigPayload, MaxBytes: scriptLimit},
		func(_ context.Context, _ *sys.SystemProcess, _ ports.EnvPort, _ io.Reader, _, _ io.Writer, filePath string) error {
			return os.WriteFile(filePath, []byte(bigPayload), 0o600)
		},
	)
	if bigErr != nil {
		t.Fatalf("large scissors footer within bounded headroom failed: %v", bigErr)
	}
	extractedBig, okBig := execrepl.ExtractEditedScript(string(rawBig))
	if !okBig || extractedBig != scriptBody {
		t.Fatalf("large footer extracted mismatch: ok=%v len=%d wantLen=%d", okBig, len(extractedBig), len(scriptBody))
	}
	assertEditStageDirEmpty(t, xopsHome)

	// Excessively huge footer (>64 KiB) remains capped at execEditMaxTemplateHeadroomBytes,
	// and body CRLF headroom remains capped at execEditMaxCRLFHeadroomBytes.
	hugeFooter := execrepl.ScissorsLine + "\n# " + strings.Repeat("x", int(execEditMaxTemplateHeadroomBytes)+1024) + "\n"
	if got, want := execEditReadLimit(1024, hugeFooter), int64(1024+1024)+execEditMaxTemplateHeadroomBytes; got != want {
		t.Fatalf("execEditReadLimit(1024, hugeFooter) = %d, want %d", got, want)
	}
	const largeMax int64 = 4 << 20
	if got, want := execEditReadLimit(largeMax, hugeFooter), largeMax+execEditMaxCRLFHeadroomBytes+execEditMaxTemplateHeadroomBytes; got != want {
		t.Fatalf("execEditReadLimit(largeMax, hugeFooter) = %d, want %d", got, want)
	}
}

func TestEditExecScript_ContextCanceledAfterEditorExitZeroFailsClosed(t *testing.T) {
	defer goleak.VerifyNone(t)
	_, xopsHome := setupIsolatedRootEnv(t)
	env := sys.NewHomeAwareEnv(sys.NewSystemEnv())

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, err := editExecScriptWithRunner(
		ctx,
		nil,
		env,
		osfs.NewScopedRootFS(),
		sys.NewCryptoEntropy(),
		cli.ExecEditRequest{Template: "\n" + execrepl.ScissorsLine + "\n", MaxBytes: 1024},
		func(_ context.Context, _ *sys.SystemProcess, _ ports.EnvPort, _ io.Reader, _, _ io.Writer, filePath string) error {
			if wErr := os.WriteFile(filePath, []byte("echo raced-cancel\n"+execrepl.ScissorsLine+"\n"), 0o600); wErr != nil {
				return wErr
			}
			cancel()
			return nil
		},
	)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled ctx after editor exit 0 expected context.Canceled, got %v", err)
	}
	assertEditStageDirEmpty(t, xopsHome)
}

func TestEditExecScript_SessionSubdirCleansBackupAndSwapFiles(t *testing.T) {
	defer goleak.VerifyNone(t)
	_, xopsHome := setupIsolatedRootEnv(t)
	env := sys.NewHomeAwareEnv(sys.NewSystemEnv())

	var seenSessionDir string
	raw, err := editExecScriptWithRunner(
		context.Background(),
		nil,
		env,
		osfs.NewScopedRootFS(),
		sys.NewCryptoEntropy(),
		cli.ExecEditRequest{Template: "\n" + execrepl.ScissorsLine + "\n", MaxBytes: 1024},
		func(_ context.Context, _ *sys.SystemProcess, _ ports.EnvPort, _ io.Reader, _, _ io.Writer, filePath string) error {
			sessionDir := filepath.Dir(filePath)
			seenSessionDir = sessionDir
			if filepath.Base(filePath) != execEditScriptFileName || !strings.HasPrefix(filepath.Base(sessionDir), "s-") {
				return errors.New("temp file must be staged inside edit-tmp/s-<hex>/script.sh")
			}
			if runtime.GOOS != "windows" {
				info, sErr := os.Stat(sessionDir)
				if sErr != nil {
					return sErr
				}
				if info.Mode().Perm() != fs.FileMode(0o700) {
					return errors.New("session subdir must have 0700 permissions")
				}
			}
			for _, artifact := range []string{"script.sh~", ".script.sh.swp", "#script.sh#"} {
				if wErr := os.WriteFile(filepath.Join(sessionDir, artifact), []byte("backup-secret\n"), 0o600); wErr != nil {
					return wErr
				}
			}
			// Emacs creates a dangling interlock symlink (e.g. .#script.sh -> user@host.pid:boot).
			if sErr := os.Symlink("user@host.12345:1700000000", filepath.Join(sessionDir, ".#script.sh")); sErr != nil && runtime.GOOS != "windows" {
				return sErr
			}
			return os.WriteFile(filePath, []byte("echo cleaned\n"+execrepl.ScissorsLine+"\n"), 0o600)
		},
	)
	if err != nil {
		t.Fatalf("editExecScriptWithRunner failed: %v", err)
	}
	if !strings.Contains(string(raw), "echo cleaned") {
		t.Fatalf("unexpected edited output: %q", string(raw))
	}
	if _, statErr := os.Stat(seenSessionDir); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("session subdir %q should be removed after edit, statErr=%v", seenSessionDir, statErr)
	}
	assertEditStageDirEmpty(t, xopsHome)
}

type stageErrScopedFS struct {
	ports.ScopedRootFS
	ensureErr   error
	tightenErr  error
	withRootErr error
	mkdirErr    error
	createErr   error
}

func (f *stageErrScopedFS) EnsureRoot(dir pathalg.LocalDir, perm fs.FileMode) error {
	if f.ensureErr != nil {
		return f.ensureErr
	}
	return f.ScopedRootFS.EnsureRoot(dir, perm)
}

func (f *stageErrScopedFS) TightenOwnerOnly(dir pathalg.LocalDir, dest algebraic.Option[pathalg.LocalRootedDest]) error {
	if f.tightenErr != nil {
		return f.tightenErr
	}
	if t, ok := f.ScopedRootFS.(ports.PermissionTightener); ok {
		return t.TightenOwnerOnly(dir, dest)
	}
	return nil
}

func (f *stageErrScopedFS) WithRoot(dir pathalg.LocalDir, fn func(root ports.RootHandle) error) error {
	if f.withRootErr != nil {
		return f.withRootErr
	}
	if f.mkdirErr != nil || f.createErr != nil {
		return fn(&stageErrRootHandle{
			mkdirErr:  f.mkdirErr,
			createErr: f.createErr,
		})
	}
	return f.ScopedRootFS.WithRoot(dir, func(root ports.RootHandle) error { return fn(root) })
}

var _ ports.PermissionTightener = (*stageErrScopedFS)(nil)

type stageErrRootHandle struct {
	ports.RootHandle
	mkdirErr  error
	createErr error
}

func (h *stageErrRootHandle) MkdirAll(pathalg.LocalRootedDest, fs.FileMode) error {
	return h.mkdirErr
}

func (h *stageErrRootHandle) CreateExclusive(pathalg.LocalRootedDest, fs.FileMode, func(w io.Writer) error) error {
	return h.createErr
}

func (*stageErrRootHandle) ReadDir(algebraic.Option[pathalg.LocalRootedDest]) ([]ports.LocalDirEntry, error) {
	return nil, nil
}

func (*stageErrRootHandle) Remove(pathalg.LocalRootedDest) error {
	return nil
}

func TestEditExecScript_NilEnvAndStageNotFoundNeverReportNoEditor(t *testing.T) {
	defer goleak.VerifyNone(t)
	_, xopsHome := setupIsolatedRootEnv(t)
	env := sys.NewHomeAwareEnv(sys.NewSystemEnv())

	noopRunner := func(context.Context, *sys.SystemProcess, ports.EnvPort, io.Reader, io.Writer, io.Writer, string) error {
		t.Fatal("editor must not be invoked on nil env or stage-dir setup failure")
		return nil
	}

	if _, err := editExecScriptWithRunner(
		context.Background(), nil, nil, osfs.NewScopedRootFS(), sys.NewCryptoEntropy(),
		cli.ExecEditRequest{Template: "\n", MaxBytes: 1024}, noopRunner,
	); !errors.Is(err, ports.ErrInvalidArgument) {
		t.Fatalf("nil env expected ports.ErrInvalidArgument, got %v", err)
	}

	cases := []struct {
		name string
		fs   *stageErrScopedFS
	}{
		{name: "EnsureRootNotFound", fs: &stageErrScopedFS{ScopedRootFS: osfs.NewScopedRootFS(), ensureErr: ports.ErrNotFound}},
		{name: "TightenNotFound", fs: &stageErrScopedFS{ScopedRootFS: osfs.NewScopedRootFS(), tightenErr: ports.ErrNotFound}},
		{name: "WithRootNotFound", fs: &stageErrScopedFS{ScopedRootFS: osfs.NewScopedRootFS(), withRootErr: ports.ErrNotFound}},
		{name: "MkdirAllNotFound", fs: &stageErrScopedFS{ScopedRootFS: osfs.NewScopedRootFS(), mkdirErr: ports.ErrNotFound}},
		{name: "CreateExclusiveNotFound", fs: &stageErrScopedFS{ScopedRootFS: osfs.NewScopedRootFS(), createErr: ports.ErrNotFound}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			defer goleak.VerifyNone(t)
			_, err := editExecScriptWithRunner(
				context.Background(), nil, env, tc.fs, sys.NewCryptoEntropy(),
				cli.ExecEditRequest{Template: "\n", MaxBytes: 1024}, noopRunner,
			)
			if err == nil {
				t.Fatalf("%s expected error, got nil", tc.name)
			}
			if errors.Is(err, engine.ErrNotFound) ||
				errors.Is(err, ports.ErrNotFound) ||
				domi18n.HasErrorID(err, domi18n.KeyPortsNotFound) ||
				domi18n.HasErrorID(err, domi18n.KeyCommonNotFound) {
				t.Fatalf("%s must NOT match ErrNotFound (would misreport no editor): %v", tc.name, err)
			}
		})
	}
	assertEditStageDirEmpty(t, xopsHome)
}

func TestRunExecREPLWithAdapters_InterruptMatrixAndDoubleCtrlC(t *testing.T) {
	defer goleak.VerifyNone(t)

	fatalCases := []struct {
		name    string
		retErr  error
		wantErr error
	}{
		{name: "EngineHalted", retErr: engine.ErrEngineHalted, wantErr: engine.ErrEngineHalted},
		{name: "EngineClosed", retErr: engine.ErrEngineClosed, wantErr: engine.ErrEngineClosed},
		{name: "Disconnected", retErr: execrepl.ErrDisconnected, wantErr: execrepl.ErrDisconnected},
		{name: "JoinedHaltedAndCanceled", retErr: errors.Join(engine.ErrEngineHalted, context.Canceled), wantErr: engine.ErrEngineHalted},
		{name: "NonCanceledRegularError", retErr: engine.ErrInvalidRequest, wantErr: engine.ErrInvalidRequest},
		{name: "JoinedNonCancelAndCanceled", retErr: errors.Join(engine.ErrInvalidRequest, context.Canceled), wantErr: engine.ErrInvalidRequest},
	}

	for _, tc := range fatalCases {
		t.Run(tc.name, func(t *testing.T) {
			defer goleak.VerifyNone(t)
			got := runREPLAdapterWithConcurrentInterrupt(t, context.Background(), true, tc.retErr)
			if !errors.Is(got, tc.wantErr) {
				t.Fatalf("runExecREPLWithAdapters returned %v, want %v (must not swallow)", got, tc.wantErr)
			}
		})
	}

	t.Run("CanceledWithLiveParentAndDoubleCtrlCStaysAlive", testREPLAdapterDoubleCtrlCStaysAlive)
	t.Run("ParentContextCanceledPropagates", testREPLAdapterParentCancelPropagates)
	t.Run("PanicAfterInterruptNotSwallowed", testREPLAdapterPanicAfterInterrupt)
}

func makeREPLTestRawAdapter(t *testing.T, in *bytes.Buffer, out *bytes.Buffer) execrepl.RawTerminal {
	t.Helper()
	term, err := sys.NewStreamTerminal(sys.StreamTerminalSpec{
		In:          in,
		Out:         out,
		Interactive: true,
		SizeFn:      func() (ports.TerminalSize, error) { return ports.NewTerminalSize(80, 24) },
	})
	if err != nil {
		t.Fatalf("NewStreamTerminal: %v", err)
	}
	return newExecREPLRawTerminalAdapter(term, in, out)
}

func runREPLAdapterWithConcurrentInterrupt(t *testing.T, parentCtx context.Context, stopOnErr bool, retErr error) error {
	t.Helper()
	env := sys.NewHomeAwareEnv(sys.NewSystemEnv())
	intSigCh := make(chan os.Signal, 4)
	started := make(chan struct{})
	var gotErr error

	_ = runWithInterruptChannel(parentCtx, intSigCh, func(rootCtx context.Context, router *sigIntRouter) int {
		inBuf := bytes.NewBufferString("cmd\r:quit\r")
		var outBuf, errBuf bytes.Buffer
		rawTerm := makeREPLTestRawAdapter(t, inBuf, &outBuf)
		if nErr := conc.RunScoped(context.Background(), func(_ context.Context, n *conc.Nursery) error {
			if gErr := n.Go(func(context.Context) error {
				<-started
				intSigCh <- os.Interrupt
				return nil
			}); gErr != nil {
				return gErr
			}
			gotErr = runExecREPLWithAdapters(rootCtx, router, osfs.NewScopedRootFS(), env, cli.ExecREPLRequest{
				TargetLabel:      "node-a",
				NoHistory:        true,
				BatchStopOnError: stopOnErr,
				MaxBytes:         4096,
				Execute: func(cmdCtx context.Context, _ execrepl.Submission) error {
					close(started)
					<-cmdCtx.Done()
					return retErr
				},
				Stdin:  inBuf,
				Stdout: &outBuf,
				Stderr: &errBuf,
			}, rawTerm, true, true, false)
			return nil
		}); nErr != nil {
			t.Errorf("conc.RunScoped: %v", nErr)
		}
		return 0
	})
	return gotErr
}

func testREPLAdapterDoubleCtrlCStaysAlive(t *testing.T) {
	defer goleak.VerifyNone(t)
	env := sys.NewHomeAwareEnv(sys.NewSystemEnv())
	intSigCh := make(chan os.Signal, 4)
	var ran []string
	var runErr error

	code := runWithInterruptChannel(context.Background(), intSigCh, func(rootCtx context.Context, router *sigIntRouter) int {
		inBuf := bytes.NewBufferString("sleep 30\recho after-double\r:quit\r")
		var outBuf, errBuf bytes.Buffer
		rawTerm := makeREPLTestRawAdapter(t, inBuf, &outBuf)
		runErr = runExecREPLWithAdapters(rootCtx, router, osfs.NewScopedRootFS(), env, cli.ExecREPLRequest{
			TargetLabel: "node-a",
			NoHistory:   true,
			MaxBytes:    4096,
			Execute: func(cmdCtx context.Context, sub execrepl.Submission) error {
				ran = append(ran, sub.Text)
				if sub.Text == "sleep 30" {
					intSigCh <- os.Interrupt
					<-cmdCtx.Done()
					// Second ^C during teardown must be drained and not drop the follow-up command.
					router.dispatchInterrupt()
					return cmdCtx.Err()
				}
				return nil
			},
			Stdin:  inBuf,
			Stdout: &outBuf,
			Stderr: &errBuf,
		}, rawTerm, true, true, false)
		return 0
	})
	if code != 0 || runErr != nil {
		t.Fatalf("expected clean REPL survival after double Ctrl-C, code=%d err=%v", code, runErr)
	}
	if len(ran) != 2 || ran[0] != "sleep 30" || ran[1] != "echo after-double" {
		t.Fatalf("ran = %#v, want [sleep 30, echo after-double]", ran)
	}
}

func testREPLAdapterParentCancelPropagates(t *testing.T) {
	defer goleak.VerifyNone(t)
	parentCtx, cancelParent := context.WithCancel(context.Background())
	defer cancelParent()
	env := sys.NewHomeAwareEnv(sys.NewSystemEnv())
	intSigCh := make(chan os.Signal, 2)
	started := make(chan struct{})
	var gotErr error

	_ = runWithInterruptChannel(parentCtx, intSigCh, func(rootCtx context.Context, router *sigIntRouter) int {
		inBuf := bytes.NewBufferString("sleep 1\r")
		var outBuf, errBuf bytes.Buffer
		rawTerm := makeREPLTestRawAdapter(t, inBuf, &outBuf)
		if nErr := conc.RunScoped(context.Background(), func(_ context.Context, n *conc.Nursery) error {
			if gErr := n.Go(func(context.Context) error {
				<-started
				cancelParent()
				return nil
			}); gErr != nil {
				return gErr
			}
			gotErr = runExecREPLWithAdapters(rootCtx, router, osfs.NewScopedRootFS(), env, cli.ExecREPLRequest{
				TargetLabel: "node-a",
				NoHistory:   true,
				MaxBytes:    4096,
				Execute: func(cmdCtx context.Context, _ execrepl.Submission) error {
					close(started)
					<-cmdCtx.Done()
					return cmdCtx.Err()
				},
				Stdin:  inBuf,
				Stdout: &outBuf,
				Stderr: &errBuf,
			}, rawTerm, true, true, false)
			return nil
		}); nErr != nil {
			t.Errorf("conc.RunScoped: %v", nErr)
		}
		return 0
	})
	if !errors.Is(gotErr, context.Canceled) {
		t.Fatalf("parent ctx cancel expected context.Canceled, got %v", gotErr)
	}
}

func testREPLAdapterPanicAfterInterrupt(t *testing.T) {
	defer goleak.VerifyNone(t)
	env := sys.NewHomeAwareEnv(sys.NewSystemEnv())
	intSigCh := make(chan os.Signal, 2)
	started := make(chan struct{})
	var gotErr error

	_ = runWithInterruptChannel(context.Background(), intSigCh, func(rootCtx context.Context, router *sigIntRouter) int {
		inBuf := bytes.NewBufferString("cmd\r")
		var outBuf, errBuf bytes.Buffer
		rawTerm := makeREPLTestRawAdapter(t, inBuf, &outBuf)
		if nErr := conc.RunScoped(context.Background(), func(_ context.Context, n *conc.Nursery) error {
			if gErr := n.Go(func(context.Context) error {
				<-started
				intSigCh <- os.Interrupt
				return nil
			}); gErr != nil {
				return gErr
			}
			gotErr = runExecREPLWithAdapters(rootCtx, router, osfs.NewScopedRootFS(), env, cli.ExecREPLRequest{
				TargetLabel: "node-a",
				NoHistory:   true,
				MaxBytes:    4096,
				Execute: func(cmdCtx context.Context, _ execrepl.Submission) error {
					close(started)
					<-cmdCtx.Done()
					panic("boom-on-cancel")
				},
				Stdin:  inBuf,
				Stdout: &outBuf,
				Stderr: &errBuf,
			}, rawTerm, true, true, false)
			return nil
		}); nErr != nil {
			t.Errorf("conc.RunScoped: %v", nErr)
		}
		return 0
	})
	if !errors.Is(gotErr, conc.ErrTaskPanicked) {
		t.Fatalf("panic during interrupted execute must propagate ErrTaskPanicked, got %v", gotErr)
	}
}

func TestBuildExecModeTerminal_NonTTYAndWrappedWriters(t *testing.T) {
	defer goleak.VerifyNone(t)

	pipeR, pipeW, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	t.Cleanup(func() {
		_ = pipeR.Close()
		_ = pipeW.Close()
	})

	cases := []struct {
		name string
		in   io.Reader
		out  io.Writer
	}{
		{name: "PipeToPipe", in: pipeR, out: pipeW},
		{name: "PipeToWrappedPipe", in: pipeR, out: &execModeWrappedWriter{w: pipeW}},
		{name: "PipeToBuffer", in: pipeR, out: &bytes.Buffer{}},
		{name: "PipeToDiscard", in: pipeR, out: io.Discard},
		{name: "PipeToNil", in: pipeR, out: nil},
		{name: "ReaderToNil", in: strings.NewReader("hi"), out: nil},
		{name: "ReaderToBuffer", in: strings.NewReader("hi"), out: &bytes.Buffer{}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			term, bErr := buildExecModeTerminal(tc.in, tc.out)
			if bErr != nil {
				t.Fatalf("buildExecModeTerminal(%s): %v", tc.name, bErr)
			}
			if term.IsInteractive() || isInputTTYPort(term) {
				t.Fatalf("non-TTY %s expected interactive=false inputTTY=false, got interactive=%v inputTTY=%v", tc.name, term.IsInteractive(), isInputTTYPort(term))
			}
		})
	}
}

func TestRunExecREPLWithAdapters_NonTTYForcesBatchStopOnError(t *testing.T) {
	defer goleak.VerifyNone(t)
	env := sys.NewHomeAwareEnv(sys.NewSystemEnv())
	var outBuf, errBuf bytes.Buffer
	executed := 0
	req := cli.ExecREPLRequest{
		TargetLabel:      "node-a",
		NoHistory:        true,
		BatchStopOnError: false,
		MaxBytes:         4096,
		Execute: func(context.Context, execrepl.Submission) error {
			executed++
			return nil
		},
		Stdin:  strings.NewReader(":bogus\necho should-not-run\n"),
		Stdout: &outBuf,
		Stderr: &errBuf,
	}
	err := runExecREPLWithAdapters(context.Background(), nil, osfs.NewScopedRootFS(), env, req, nil, false, false, false)
	if !errors.Is(err, execrepl.ErrSyntax) {
		t.Fatalf("non-TTY runExecREPLWithAdapters expected ErrSyntax (fail-closed), got %v", err)
	}
	if executed != 0 {
		t.Fatalf("subsequent line must not execute after fail-closed batch error, executed=%d", executed)
	}
}
