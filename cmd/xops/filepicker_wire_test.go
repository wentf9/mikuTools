package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.uber.org/goleak"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	"github.com/wentf9/xops-cli/core/domain/secret"
	"github.com/wentf9/xops-cli/core/domain/security"
	"github.com/wentf9/xops-cli/core/domain/zmodem"
	"github.com/wentf9/xops-cli/core/osfs"
	"github.com/wentf9/xops-cli/core/ports"
	tuifilepicker "github.com/wentf9/xops-cli/internal/entry/tui/filepicker"
	"github.com/wentf9/xops-cli/internal/host/store"
	"github.com/wentf9/xops-cli/internal/host/sys"
	sysfilepicker "github.com/wentf9/xops-cli/internal/host/sys/filepicker"
)

type pickerStubEnv struct {
	vars    map[string]string
	homeDir string
	idErr   error
}

func (e pickerStubEnv) LookupEnv(key string) (string, bool) {
	v, ok := e.vars[key]
	return v, ok
}

func (e pickerStubEnv) Environ() map[string]string {
	out := make(map[string]string, len(e.vars))
	for k, v := range e.vars {
		out[k] = v
	}
	return out
}

func (e pickerStubEnv) LookupLocalIdentity() (ports.LocalIdentityInfo, error) {
	if e.idErr != nil {
		return algebraic.Zero[ports.LocalIdentityInfo](), e.idErr
	}
	return ports.NewLocalIdentityInfo(ports.LocalIdentityInfoSpec{
		LocalHost: "test-host",
		LocalUser: "tester",
		HomeDir:   e.homeDir,
	})
}

type pickerStubNative struct {
	hasDesktop bool
	calls      int
	res        sysfilepicker.PickResult
	err        error
}

func (n *pickerStubNative) HasLocalDesktop() bool { return n.hasDesktop }
func (n *pickerStubNative) PickFiles(context.Context, sysfilepicker.PickOptions) (sysfilepicker.PickResult, error) {
	n.calls++
	return n.res, n.err
}

type pickerStubInteraction struct {
	canInteract bool
	calls       int
	answer      string
	err         error
}

func (i *pickerStubInteraction) CanInteract() bool { return i.canInteract }
func (i *pickerStubInteraction) Confirm(context.Context, ports.ConfirmRequest) (security.Verdict, error) {
	return security.VerdictDeny, ports.ErrUnsupported
}
func (i *pickerStubInteraction) PromptText(context.Context, ports.TextPromptRequest) (string, error) {
	i.calls++
	return i.answer, i.err
}
func (i *pickerStubInteraction) PromptSecret(context.Context, ports.SecretPromptRequest, func(*secret.SecretBox) error) error {
	return ports.ErrUnsupported
}

func newTestInteractiveTerm(t *testing.T, interactive bool) ports.TerminalPort {
	t.Helper()
	spec := sys.StreamTerminalSpec{
		In:          strings.NewReader(""),
		Out:         &bytes.Buffer{},
		Interactive: interactive,
	}
	if interactive {
		spec.SizeFn = func() (ports.TerminalSize, error) {
			return ports.NewTerminalSize(100, 30)
		}
	}
	term, err := sys.NewStreamTerminal(spec)
	if err != nil {
		t.Fatalf("NewStreamTerminal: %v", err)
	}
	return term
}

func mustMakeTempRegularFile(t *testing.T, dir, name string) (string, pathalg.LocalSourcePath) {
	t.Helper()
	full := filepath.Join(dir, name)
	if err := os.WriteFile(full, []byte("payload"), 0o600); err != nil {
		t.Fatalf("WriteFile(%s): %v", full, err)
	}
	flavor := ports.LocalPathFlavorOf(osfs.NewScopedRootFS())
	src, err := pathalg.ParseLocalSourcePathFor(full, flavor)
	if err != nil {
		t.Fatalf("ParseLocalSourcePathFor(%s): %v", full, err)
	}
	return full, src
}

func mustLocalDirForTest(t *testing.T, raw string) pathalg.LocalDir {
	t.Helper()
	flavor := ports.LocalPathFlavorOf(osfs.NewScopedRootFS())
	d, err := pathalg.ParseLocalDirFor(raw, flavor)
	if err != nil {
		t.Fatalf("ParseLocalDirFor(%s): %v", raw, err)
	}
	return d
}

func TestCompositeFilePicker_AutoNativeAndCancel(t *testing.T) {
	defer goleak.VerifyNone(t)
	tmp := t.TempDir()
	rawA, srcA := mustMakeTempRegularFile(t, tmp, "a.txt")
	scopedFS := osfs.NewScopedRootFS()

	t.Run("tier1_native_selected_in_auto", func(t *testing.T) {
		native := &pickerStubNative{
			hasDesktop: true,
			res:        sysfilepicker.PickResult{Paths: []string{rawA}},
		}
		tuiCalled := false
		picker := newCompositeFilePicker(compositeFilePickerSpec{
			Env:         pickerStubEnv{homeDir: tmp},
			ScopedFS:    scopedFS,
			Terminal:    newTestInteractiveTerm(t, true),
			Interaction: &pickerStubInteraction{canInteract: true},
			Native:      native,
			RunTUI: func(context.Context, tuifilepicker.Config) (tuifilepicker.Result, error) {
				tuiCalled = true
				return tuifilepicker.Result{}, nil
			},
			DefaultDir: algebraic.Some(mustLocalDirForTest(t, tmp)),
		})
		caps := picker.Capabilities()
		if !caps.NativeDesktop || !caps.TUI || !caps.Prompt {
			t.Fatalf("expected all 3 tiers available, got %+v", caps)
		}
		req, _ := ports.NewFilePickerRequest(ports.FilePickerRequestSpec{
			PreferredMode: zmodem.FilePickerAuto,
			MultiSelect:   true,
		})
		res, err := picker.PickFiles(context.Background(), req)
		if err != nil || res.Backend() != ports.FilePickerBackendNative || len(res.Paths()) != 1 || !res.Paths()[0].Equal(srcA) {
			t.Fatalf("tier1 pick mismatch: (%+v, %v)", res, err)
		}
		if tuiCalled {
			t.Fatal("tier2 TUI must not run when tier1 succeeds")
		}
	})

	t.Run("tier1_cancel_does_not_fallback_to_tier2", func(t *testing.T) {
		native := &pickerStubNative{
			hasDesktop: true,
			res:        sysfilepicker.PickResult{Canceled: true},
		}
		tuiCalled := false
		picker := newCompositeFilePicker(compositeFilePickerSpec{
			Env:         pickerStubEnv{homeDir: tmp},
			ScopedFS:    scopedFS,
			Terminal:    newTestInteractiveTerm(t, true),
			Interaction: &pickerStubInteraction{canInteract: true},
			Native:      native,
			RunTUI: func(context.Context, tuifilepicker.Config) (tuifilepicker.Result, error) {
				tuiCalled = true
				return tuifilepicker.Result{}, nil
			},
			DefaultDir: algebraic.Some(mustLocalDirForTest(t, tmp)),
		})
		req, _ := ports.NewFilePickerRequest(ports.FilePickerRequestSpec{PreferredMode: zmodem.FilePickerAuto})
		if _, err := picker.PickFiles(context.Background(), req); !errors.Is(err, ports.ErrInteractionCanceled) {
			t.Fatalf("native cancel expected ErrInteractionCanceled, got %v", err)
		}
		if tuiCalled {
			t.Fatal("user cancel in tier1 must not fall back to tier2")
		}
	})
}

func TestCompositeFilePicker_AutoFallbacksTUIAndPrompt(t *testing.T) {
	defer goleak.VerifyNone(t)
	tmp := t.TempDir()
	_, srcA := mustMakeTempRegularFile(t, tmp, "a.txt")
	_, srcB := mustMakeTempRegularFile(t, tmp, "b space.txt")
	scopedFS := osfs.NewScopedRootFS()

	t.Run("tier1_unsupported_falls_back_to_tier2_tui", func(t *testing.T) {
		native := &pickerStubNative{
			hasDesktop: true,
			err:        ports.ErrUnsupported,
		}
		picker := newCompositeFilePicker(compositeFilePickerSpec{
			Env:         pickerStubEnv{homeDir: tmp},
			ScopedFS:    scopedFS,
			Terminal:    newTestInteractiveTerm(t, true),
			Interaction: &pickerStubInteraction{canInteract: true},
			Native:      native,
			RunTUI: func(_ context.Context, cfg tuifilepicker.Config) (tuifilepicker.Result, error) {
				entries, bErr := cfg.Browser.BrowseDir(context.Background(), cfg.InitialDir)
				if bErr != nil || len(entries) < 2 {
					t.Fatalf("tui browser failed to read temp dir: (%+v, %v)", entries, bErr)
				}
				return tuifilepicker.Result{Paths: []pathalg.LocalSourcePath{srcA, srcB}}, nil
			},
			DefaultDir: algebraic.Some(mustLocalDirForTest(t, tmp)),
		})
		req, _ := ports.NewFilePickerRequest(ports.FilePickerRequestSpec{
			PreferredMode: zmodem.FilePickerAuto,
			MultiSelect:   true,
		})
		res, err := picker.PickFiles(context.Background(), req)
		if err != nil || res.Backend() != ports.FilePickerBackendTUI || len(res.Paths()) != 2 {
			t.Fatalf("tier2 fallback mismatch: (%+v, %v)", res, err)
		}
	})

	t.Run("term_dumb_skips_tui_and_uses_tier3_prompt", func(t *testing.T) {
		ui := &pickerStubInteraction{
			canInteract: true,
			answer:      `~/a.txt "` + srcB.String() + `"`,
		}
		tuiCalled := false
		picker := newCompositeFilePicker(compositeFilePickerSpec{
			Env:         pickerStubEnv{vars: map[string]string{"TERM": "dumb"}, homeDir: tmp},
			ScopedFS:    scopedFS,
			Terminal:    newTestInteractiveTerm(t, true),
			Interaction: ui,
			Native:      &pickerStubNative{hasDesktop: false},
			RunTUI: func(context.Context, tuifilepicker.Config) (tuifilepicker.Result, error) {
				tuiCalled = true
				return tuifilepicker.Result{}, nil
			},
			DefaultDir: algebraic.Some(mustLocalDirForTest(t, tmp)),
		})
		if picker.Capabilities().TUI {
			t.Fatal("TERM=dumb must disable TUI capability")
		}
		req, _ := ports.NewFilePickerRequest(ports.FilePickerRequestSpec{
			PreferredMode: zmodem.FilePickerAuto,
			MultiSelect:   true,
		})
		res, err := picker.PickFiles(context.Background(), req)
		if err != nil || res.Backend() != ports.FilePickerBackendPrompt || len(res.Paths()) != 2 ||
			!res.Paths()[0].Equal(srcA) || !res.Paths()[1].Equal(srcB) {
			t.Fatalf("tier3 prompt pick mismatch: (%+v, %v)", res, err)
		}
		if tuiCalled {
			t.Fatal("TERM=dumb must not invoke TUI")
		}
	})
}

func makePromptTestPicker(t *testing.T, tmp, answer string, uiErr error) *compositeFilePicker {
	t.Helper()
	return newCompositeFilePicker(compositeFilePickerSpec{
		Env:         pickerStubEnv{homeDir: tmp},
		ScopedFS:    osfs.NewScopedRootFS(),
		Terminal:    newTestInteractiveTerm(t, false),
		Interaction: &pickerStubInteraction{canInteract: true, answer: answer, err: uiErr},
		Native:      &pickerStubNative{hasDesktop: false},
		DefaultDir:  algebraic.Some(mustLocalDirForTest(t, tmp)),
	})
}

func TestCompositeFilePicker_Tier3PromptEdgeCasesAndValidation(t *testing.T) {
	defer goleak.VerifyNone(t)
	tmp := t.TempDir()
	_, srcA := mustMakeTempRegularFile(t, tmp, "a.txt")
	_, _ = mustMakeTempRegularFile(t, tmp, "second.txt")
	subDir := filepath.Join(tmp, "subdir")
	if err := os.Mkdir(subDir, 0o755); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}

	reqMulti, _ := ports.NewFilePickerRequest(ports.FilePickerRequestSpec{
		PreferredMode: zmodem.FilePickerPrompt,
		MultiSelect:   true,
		MaxFiles:      2,
	})
	reqSingle, _ := ports.NewFilePickerRequest(ports.FilePickerRequestSpec{
		PreferredMode: zmodem.FilePickerPrompt,
		MultiSelect:   false,
	})

	errCases := []struct {
		name    string
		req     ports.FilePickerRequest
		answer  string
		uiErr   error
		wantErr error
	}{
		{"empty_line", reqMulti, "   ", nil, zmodem.ErrNoFilesSelected},
		{"canceled", reqMulti, "", ports.ErrInteractionCanceled, ports.ErrInteractionCanceled},
		{"unclosed_quote", reqMulti, `"a.txt`, nil, ports.ErrInvalidArgument},
		{"directory_rejected", reqMulti, subDir, nil, ports.ErrNotRegularFile},
		{"missing_file_rejected", reqMulti, filepath.Join(tmp, "does-not-exist.txt"), nil, ports.ErrNotRegularFile},
		{"single_select_multi_rejected", reqSingle, "a.txt second.txt", nil, ports.ErrLimitExceeded},
	}
	for _, tc := range errCases {
		t.Run(tc.name, func(t *testing.T) {
			p := makePromptTestPicker(t, tmp, tc.answer, tc.uiErr)
			if _, err := p.PickFiles(context.Background(), tc.req); !errors.Is(err, tc.wantErr) {
				t.Fatalf("PickFiles(%s) expected %v, got %v", tc.name, tc.wantErr, err)
			}
		})
	}

	t.Run("relative_path_resolved_against_initial_dir", func(t *testing.T) {
		p := makePromptTestPicker(t, tmp, "a.txt", nil)
		res, err := p.PickFiles(context.Background(), reqMulti)
		if err != nil || len(res.Paths()) != 1 || !res.Paths()[0].Equal(srcA) {
			t.Fatalf("relative path resolution mismatch: (%+v, %v)", res, err)
		}
	})

	t.Run("symlink_rejected", func(t *testing.T) {
		linkPath := filepath.Join(tmp, "link.txt")
		if err := os.Symlink(filepath.Join(tmp, "a.txt"), linkPath); err != nil {
			t.Skipf("os.Symlink unavailable: %v", err)
		}
		p := makePromptTestPicker(t, tmp, linkPath, nil)
		if _, err := p.PickFiles(context.Background(), reqMulti); !errors.Is(err, ports.ErrSymlinkRejected) {
			t.Fatalf("symlink path expected ErrSymlinkRejected, got %v", err)
		}
	})
}

func TestCompositeFilePicker_ExplicitModesAndFailClosedGuards(t *testing.T) {
	defer goleak.VerifyNone(t)
	tmp := t.TempDir()
	_, _ = mustMakeTempRegularFile(t, tmp, "a.txt")
	scopedFS := osfs.NewScopedRootFS()

	var zero compositeFilePicker
	if zero.Capabilities().Any() {
		t.Fatal("zero compositeFilePicker must advertise no capabilities")
	}
	reqAuto, _ := ports.NewFilePickerRequest(ports.FilePickerRequestSpec{PreferredMode: zmodem.FilePickerAuto})
	if _, err := zero.PickFiles(context.Background(), reqAuto); !errors.Is(err, ports.ErrInvalidArgument) {
		t.Fatalf("zero picker expected ErrInvalidArgument, got %v", err)
	}

	// Explicit TUI unavailable when non-interactive -> ErrUnsupported (does not fall back to prompt).
	pPromptOnly := makePromptTestPicker(t, tmp, "a.txt", nil)
	reqTUI, _ := ports.NewFilePickerRequest(ports.FilePickerRequestSpec{PreferredMode: zmodem.FilePickerTUI})
	if _, err := pPromptOnly.PickFiles(context.Background(), reqTUI); !errors.Is(err, ports.ErrUnsupported) {
		t.Fatalf("explicit TUI on non-interactive term expected ErrUnsupported, got %v", err)
	}

	// Explicit Native mode invokes native even when HasLocalDesktop is false.
	native := &pickerStubNative{hasDesktop: false, err: ports.ErrUnsupported}
	pNative := newCompositeFilePicker(compositeFilePickerSpec{
		Env:         pickerStubEnv{homeDir: tmp},
		ScopedFS:    scopedFS,
		Terminal:    newTestInteractiveTerm(t, true),
		Interaction: &pickerStubInteraction{canInteract: true, answer: "a.txt"},
		Native:      native,
		DefaultDir:  algebraic.Some(mustLocalDirForTest(t, tmp)),
	})
	reqNative, _ := ports.NewFilePickerRequest(ports.FilePickerRequestSpec{PreferredMode: zmodem.FilePickerNative})
	if _, err := pNative.PickFiles(context.Background(), reqNative); !errors.Is(err, ports.ErrUnsupported) || native.calls != 1 {
		t.Fatalf("explicit native mode expected ErrUnsupported with 1 call, got err=%v calls=%d", err, native.calls)
	}

	var nilCtx context.Context
	if _, err := pNative.PickFiles(nilCtx, reqAuto); !errors.Is(err, ports.ErrNilContext) {
		t.Fatalf("nil ctx expected ErrNilContext, got %v", err)
	}
	if _, err := pNative.PickFiles(context.Background(), algebraic.Zero[ports.FilePickerRequest]()); !errors.Is(err, ports.ErrInvalidArgument) {
		t.Fatalf("invalid req expected ErrInvalidArgument, got %v", err)
	}
}

func TestCompositeFilePicker_TUIPostValidationRejectsSymlinksAndNonRegular(t *testing.T) {
	defer goleak.VerifyNone(t)
	tmp := t.TempDir()
	_, srcA := mustMakeTempRegularFile(t, tmp, "a.txt")
	subDir := filepath.Join(tmp, "subdir")
	if err := os.Mkdir(subDir, 0o755); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	scopedFS := osfs.NewScopedRootFS()
	flavor := ports.LocalPathFlavorOf(scopedFS)

	makeTUIPicker := func(paths []pathalg.LocalSourcePath) *compositeFilePicker {
		return newCompositeFilePicker(compositeFilePickerSpec{
			Env:      pickerStubEnv{homeDir: tmp},
			ScopedFS: scopedFS,
			Terminal: newTestInteractiveTerm(t, true),
			Native:   &pickerStubNative{hasDesktop: false},
			RunTUI: func(context.Context, tuifilepicker.Config) (tuifilepicker.Result, error) {
				return tuifilepicker.Result{Paths: paths}, nil
			},
			DefaultDir: algebraic.Some(mustLocalDirForTest(t, tmp)),
		})
	}
	reqTUI, _ := ports.NewFilePickerRequest(ports.FilePickerRequestSpec{
		PreferredMode: zmodem.FilePickerTUI,
		MultiSelect:   true,
		MaxFiles:      2,
	})

	t.Run("dedup_valid_paths", func(t *testing.T) {
		p := makeTUIPicker([]pathalg.LocalSourcePath{srcA, srcA})
		res, err := p.PickFiles(context.Background(), reqTUI)
		if err != nil || res.Backend() != ports.FilePickerBackendTUI || len(res.Paths()) != 1 || !res.Paths()[0].Equal(srcA) {
			t.Fatalf("dedup TUI paths mismatch: (%+v, %v)", res, err)
		}
	})

	t.Run("missing_file_rejected", func(t *testing.T) {
		missingSrc, err := pathalg.ParseLocalSourcePathFor(filepath.Join(tmp, "deleted.txt"), flavor)
		if err != nil {
			t.Fatalf("ParseLocalSourcePathFor: %v", err)
		}
		p := makeTUIPicker([]pathalg.LocalSourcePath{missingSrc})
		if _, err := p.PickFiles(context.Background(), reqTUI); !errors.Is(err, ports.ErrNotRegularFile) {
			t.Fatalf("missing TUI file expected ErrNotRegularFile, got %v", err)
		}
	})

	t.Run("directory_rejected", func(t *testing.T) {
		dirSrc, err := pathalg.ParseLocalSourcePathFor(subDir, flavor)
		if err != nil {
			t.Fatalf("ParseLocalSourcePathFor: %v", err)
		}
		p := makeTUIPicker([]pathalg.LocalSourcePath{dirSrc})
		if _, err := p.PickFiles(context.Background(), reqTUI); !errors.Is(err, ports.ErrNotRegularFile) {
			t.Fatalf("directory TUI path expected ErrNotRegularFile, got %v", err)
		}
	})

	t.Run("symlink_rejected", func(t *testing.T) {
		linkPath := filepath.Join(tmp, "tui-link.txt")
		if err := os.Symlink(filepath.Join(tmp, "a.txt"), linkPath); err != nil {
			t.Skipf("os.Symlink unavailable: %v", err)
		}
		linkSrc, err := pathalg.ParseLocalSourcePathFor(linkPath, flavor)
		if err != nil {
			t.Fatalf("ParseLocalSourcePathFor: %v", err)
		}
		p := makeTUIPicker([]pathalg.LocalSourcePath{linkSrc})
		if _, err := p.PickFiles(context.Background(), reqTUI); !errors.Is(err, ports.ErrSymlinkRejected) {
			t.Fatalf("symlink TUI path expected ErrSymlinkRejected, got %v", err)
		}
	})
}

func TestSplitPromptFilePaths(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		want    []string
		wantErr bool
	}{
		{name: "simple", raw: "/tmp/a.txt /tmp/b.txt", want: []string{"/tmp/a.txt", "/tmp/b.txt"}},
		{name: "double_and_single_quotes", raw: `"/tmp/my file.txt" '/tmp/second file.log'`, want: []string{"/tmp/my file.txt", "/tmp/second file.log"}},
		{name: "escaped_space", raw: `/tmp/my\ file.txt /tmp/plain.txt`, want: []string{"/tmp/my file.txt", "/tmp/plain.txt"}},
		{name: "windows_paths_preserved", raw: `C:\Users\Alice\a.txt "C:\Users\Alice\my doc.pdf"`, want: []string{`C:\Users\Alice\a.txt`, `C:\Users\Alice\my doc.pdf`}},
		{name: "unclosed_double", raw: `"/tmp/a.txt`, wantErr: true},
		{name: "unclosed_single", raw: `'/tmp/a.txt`, wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := splitPromptFilePaths(tc.raw)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error for %q, got %v", tc.raw, got)
				}
				return
			}
			if err != nil || !slices.Equal(got, tc.want) {
				t.Fatalf("splitPromptFilePaths(%q) = (%v, %v), want %v", tc.raw, got, err, tc.want)
			}
		})
	}
}

func TestDecodeZModemConfig_InvalidHomeDirGuard(t *testing.T) {
	defer goleak.VerifyNone(t)
	var invalidHome pathalg.LocalDir
	dto := &store.ZModemConfigDTO{DownloadDir: "~/Downloads"}
	if _, err := decodeZModemConfig(dto, runtimeModeCLI, invalidHome); err == nil {
		t.Fatal("decodeZModemConfig with ~/ download_dir and invalid homeDir must fail closed")
	}
	// Non-tilde absolute download_dir should still succeed regardless of homeDir.
	absDir := mustLocalDirForTest(t, t.TempDir())
	dtoAbs := &store.ZModemConfigDTO{DownloadDir: absDir.String()}
	got, err := decodeZModemConfig(dtoAbs, runtimeModeCLI, invalidHome)
	if err != nil || !got.IsValid() {
		t.Fatalf("absolute download_dir should succeed with invalid homeDir: (%+v, %v)", got, err)
	}
}
