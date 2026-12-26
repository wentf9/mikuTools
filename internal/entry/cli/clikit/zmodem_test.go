package clikit_test

import (
	"errors"
	"testing"

	"go.uber.org/goleak"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	domzmodem "github.com/wentf9/xops-cli/core/domain/zmodem"
	"github.com/wentf9/xops-cli/core/engine"
	"github.com/wentf9/xops-cli/internal/cliflag"
	"github.com/wentf9/xops-cli/internal/entry/cli/clikit"
	"github.com/wentf9/xops-cli/internal/i18n"
)

func TestParseZModemEnumsAndAliases(t *testing.T) {
	defer goleak.VerifyNone(t)

	for _, tc := range []struct {
		raw  string
		want domzmodem.FilePickerMode
	}{
		{"auto", domzmodem.FilePickerAuto},
		{"NATIVE", domzmodem.FilePickerNative},
		{" tui ", domzmodem.FilePickerTUI},
		{"prompt", domzmodem.FilePickerPrompt},
	} {
		got, err := clikit.ParseZModemPickerFlag("--zmodem-picker", tc.raw)
		if err != nil || got != tc.want {
			t.Fatalf("ParseZModemPickerFlag(%q) = (%v, %v), want (%v, nil)", tc.raw, got, err, tc.want)
		}
	}
	for _, bad := range []string{"", "  ", "gui", "desktop"} {
		_, err := clikit.ParseZModemPickerFlag("--zmodem-picker", bad)
		if !errors.Is(err, clikit.ErrUsage) || !domi18n.HasErrorID(err, i18n.KeyCLIInvalidFlagValueEnum) {
			t.Fatalf("ParseZModemPickerFlag(%q) expected ErrUsage+KeyCLIInvalidFlagValueEnum, got %v", bad, err)
		}
	}

	for _, tc := range []struct {
		raw  string
		want domzmodem.OverwriteMode
	}{
		{"ask", domzmodem.OverwriteAsk},
		{"no-clobber", domzmodem.OverwriteNoClobber},
		{"no_clobber", domzmodem.OverwriteNoClobber},
		{" NO-CLOBBER ", domzmodem.OverwriteNoClobber},
		{"noclobber", domzmodem.OverwriteNoClobber},
		{"rename", domzmodem.OverwriteRename},
		{"force", domzmodem.OverwriteForce},
		{"overwrite", domzmodem.OverwriteForce},
		{"OVERWRITE", domzmodem.OverwriteForce},
		{"resume", domzmodem.OverwriteResume},
	} {
		got, err := clikit.ParseZModemOverwriteFlag("--zmodem-overwrite", tc.raw)
		if err != nil || got != tc.want {
			t.Fatalf("ParseZModemOverwriteFlag(%q) = (%v, %v), want (%v, nil)", tc.raw, got, err, tc.want)
		}
	}
	for _, bad := range []string{"", "  ", "bogus", "no--clobber", "yes"} {
		_, err := clikit.ParseZModemOverwriteFlag("--zmodem-overwrite", bad)
		if !errors.Is(err, clikit.ErrUsage) || !domi18n.HasErrorID(err, i18n.KeyCLIInvalidFlagValueEnum) {
			t.Fatalf("ParseZModemOverwriteFlag(%q) expected ErrUsage+KeyCLIInvalidFlagValueEnum, got %v", bad, err)
		}
	}
}

func TestResolveZModemSessionOverride_StatesAndMutualExclusion(t *testing.T) {
	defer goleak.VerifyNone(t)

	workDir, err := pathalg.ParseLocalDir("/work/sub")
	if err != nil {
		t.Fatalf("ParseLocalDir(work): %v", err)
	}
	homeDir, err := pathalg.ParseLocalDir("/home/ops")
	if err != nil {
		t.Fatalf("ParseLocalDir(home): %v", err)
	}
	rt := &clikit.Runtime{
		Hooks: clikit.SubEntryHooks{
			ResolveWorkDir: func() (pathalg.LocalDir, error) { return workDir, nil },
			ResolveHomeDir: func() (pathalg.LocalDir, error) { return homeDir, nil },
		},
	}
	assertZModemEnableDisableStates(t, rt)
	assertZModemDirAndOptionOverrides(t, rt)
}

func assertZModemEnableDisableStates(t *testing.T, rt *clikit.Runtime) {
	t.Helper()
	// Empty flags -> None.
	optNone, err := clikit.ResolveZModemSessionOverride(rt, clikit.ZModemFlags{})
	if err != nil || optNone.IsSome() {
		t.Fatalf("empty ZModemFlags must yield None: opt=%v err=%v", optNone, err)
	}

	// --no-zmodem=false alone -> None.
	optClear, err := clikit.ResolveZModemSessionOverride(rt, clikit.ZModemFlags{DisabledSet: true, Disabled: false})
	if err != nil || optClear.IsSome() {
		t.Fatalf("--no-zmodem=false alone must yield None: opt=%v err=%v", optClear, err)
	}

	// --zmodem + --no-zmodem -> ErrUsage + KeyCLIMutuallyExclusiveFlags.
	_, err = clikit.ResolveZModemSessionOverride(rt, clikit.ZModemFlags{
		EnabledSet: true, Enabled: true, DisabledSet: true, Disabled: true,
	})
	if !errors.Is(err, clikit.ErrUsage) || !domi18n.HasErrorID(err, i18n.KeyCLIMutuallyExclusiveFlags) {
		t.Fatalf("--zmodem + --no-zmodem expected ErrUsage+KeyCLIMutuallyExclusiveFlags, got %v", err)
	}

	// --zmodem only -> ExplicitEnabled() == true.
	optEn, err := clikit.ResolveZModemSessionOverride(rt, clikit.ZModemFlags{EnabledSet: true, Enabled: true})
	if err != nil || optEn.IsNone() {
		t.Fatalf("--zmodem failed: opt=%v err=%v", optEn, err)
	}
	if ovEn, _ := optEn.Get(); !ovEn.ExplicitEnabled() || ovEn.ExplicitDisabled() {
		t.Fatalf("--zmodem must set ExplicitEnabled=true: %+v", ovEn)
	}

	// --no-zmodem -> ExplicitDisabled() == true.
	optDis, err := clikit.ResolveZModemSessionOverride(rt, clikit.ZModemFlags{DisabledSet: true, Disabled: true})
	if err != nil || optDis.IsNone() {
		t.Fatalf("--no-zmodem failed: opt=%v err=%v", optDis, err)
	}
	if ovDis, _ := optDis.Get(); !ovDis.ExplicitDisabled() || ovDis.ExplicitEnabled() {
		t.Fatalf("--no-zmodem must set ExplicitDisabled=true: %+v", ovDis)
	}
}

func assertZModemDirAndOptionOverrides(t *testing.T, rt *clikit.Runtime) {
	t.Helper()
	// --zmodem-dir without --zmodem -> Enabled remains None (not ExplicitEnabled!).
	var flags clikit.ZModemFlags
	for _, occ := range []cliflag.Occurrence{
		{ID: "zmodem-dir", Value: "../downloads"},
		{ID: "zmodem-picker", Value: "tui"},
		{ID: "zmodem-overwrite", Value: "overwrite"},
		{ID: "zmodem-no-confirm", BoolVal: true},
	} {
		handled, aErr := clikit.ApplyZModemOccurrence(occ, &flags)
		if !handled || aErr != nil {
			t.Fatalf("ApplyZModemOccurrence(%+v) failed: handled=%v err=%v", occ, handled, aErr)
		}
	}
	optFull, err := clikit.ResolveZModemSessionOverride(rt, flags)
	if err != nil || optFull.IsNone() {
		t.Fatalf("ResolveZModemSessionOverride(dir+opts) failed: opt=%v err=%v", optFull, err)
	}
	ovFull, _ := optFull.Get()
	if ovFull.Enabled().IsSome() || ovFull.ExplicitEnabled() {
		t.Fatalf("Enabled must remain None when neither --zmodem nor --no-zmodem was passed: %v", ovFull.Enabled())
	}
	wantDir, _ := pathalg.ParseLocalDir("/work/downloads")
	if dl, ok := ovFull.DownloadDir().Get(); !ok || !dl.Equal(wantDir) {
		t.Fatalf("relative DownloadDir mismatch: got=(%v,%v) want=%v", dl, ok, wantDir)
	}
	if fp, ok := ovFull.FilePicker().Get(); !ok || fp != domzmodem.FilePickerTUI {
		t.Fatalf("FilePicker mismatch: got=(%v,%v)", fp, ok)
	}
	if ov, ok := ovFull.Overwrite().Get(); !ok || ov != domzmodem.OverwriteForce {
		t.Fatalf("Overwrite mismatch: got=(%v,%v)", ov, ok)
	}
	if conf, ok := ovFull.ConfirmDownload().Get(); !ok || conf {
		t.Fatalf("ConfirmDownload mismatch: got=(%v,%v) want=(false,true)", conf, ok)
	}

	// --zmodem-no-confirm=false re-enables confirmation explicitly.
	optReconfirm, err := clikit.ResolveZModemSessionOverride(rt, clikit.ZModemFlags{NoConfirmSet: true, NoConfirm: false})
	if err != nil || optReconfirm.IsNone() {
		t.Fatalf("--zmodem-no-confirm=false failed: opt=%v err=%v", optReconfirm, err)
	}
	if conf, ok := optReconfirm.OrElse(algebraic.Zero[domzmodem.SessionOverride]()).ConfirmDownload().Get(); !ok || !conf {
		t.Fatalf("--zmodem-no-confirm=false must set ConfirmDownload=Some(true), got=(%v,%v)", conf, ok)
	}
}

func TestResolveZModemDownloadDir_TildeAnchoringAndFailClosed(t *testing.T) {
	defer goleak.VerifyNone(t)

	workDir, _ := pathalg.ParseLocalDir("/work/proj")
	homeDir, _ := pathalg.ParseLocalDir("/home/alice")
	rt := &clikit.Runtime{
		Hooks: clikit.SubEntryHooks{
			ResolveWorkDir: func() (pathalg.LocalDir, error) { return workDir, nil },
			ResolveHomeDir: func() (pathalg.LocalDir, error) { return homeDir, nil },
		},
	}

	for _, tc := range []struct {
		raw  string
		want string
	}{
		{"~", "/home/alice"},
		{"~/", "/home/alice"},
		{"~/Downloads", "/home/alice/Downloads"},
		{"~/a/../b", "/home/alice/b"},
		{"./dl", "/work/proj/dl"},
		{"dl/sub", "/work/proj/dl/sub"},
		{"../out", "/work/out"},
		{"/tmp/zmodem", "/tmp/zmodem"},
	} {
		got, err := clikit.ResolveZModemDownloadDir(rt, tc.raw)
		if err != nil || got.String() != tc.want {
			t.Fatalf("ResolveZModemDownloadDir(%q) = (%q, %v), want %q", tc.raw, got.String(), err, tc.want)
		}
	}

	// Missing ResolveHomeDir must fail closed (never anchor ~/ under cwd!).
	rtNoHome := &clikit.Runtime{
		Hooks: clikit.SubEntryHooks{
			ResolveWorkDir: func() (pathalg.LocalDir, error) { return workDir, nil },
		},
	}
	if _, err := clikit.ResolveZModemDownloadDir(rtNoHome, "~/Downloads"); !errors.Is(err, clikit.ErrNotConfigured) {
		t.Fatalf("tilde without ResolveHomeDir expected ErrNotConfigured, got %v", err)
	}

	// ResolveHomeDir error or invalid LocalDir must fail closed.
	rtErrHome := &clikit.Runtime{
		Hooks: clikit.SubEntryHooks{
			ResolveHomeDir: func() (pathalg.LocalDir, error) {
				return algebraic.Zero[pathalg.LocalDir](), errors.New("home lookup failed")
			},
		},
	}
	if _, err := clikit.ResolveZModemDownloadDir(rtErrHome, "~/Downloads"); err == nil {
		t.Fatal("ResolveHomeDir error must fail closed")
	}

	// Disallowed / invalid local paths must fail closed with ErrUsage.
	for _, bad := range []string{
		"",
		"   ",
		`\\server\share`,
		"//unc/share",
		"/??/c:/evil",
		"C:relative",
		`/tmp\bad`,
		"/tmp/../etc",
		"~//etc",
		"~/C:/evil",
		"bad\x00dir",
	} {
		if _, err := clikit.ResolveZModemDownloadDir(rt, bad); !errors.Is(err, clikit.ErrUsage) {
			t.Fatalf("ResolveZModemDownloadDir(%q) expected ErrUsage, got %v", bad, err)
		}
	}

	// Relative escape without ResolveWorkDir (fallback '.') must fail closed.
	if _, err := clikit.ResolveZModemDownloadDir(&clikit.Runtime{}, "../escape"); !errors.Is(err, clikit.ErrUsage) {
		t.Fatalf("relative escape from '.' expected ErrUsage, got %v", err)
	}
}

func TestIsUnsupportedDirectTTYError(t *testing.T) {
	defer goleak.VerifyNone(t)

	if clikit.IsUnsupportedDirectTTYError(nil) || clikit.IsUnsupportedDirectTTYError(engine.ErrUnsupported) {
		t.Fatal("IsUnsupportedDirectTTYError must be false for nil or generic ErrUnsupported")
	}
	if !clikit.IsUnsupportedDirectTTYError(domzmodem.ErrUnsupportedDirectTTY) {
		t.Fatal("direct domzmodem.ErrUnsupportedDirectTTY must match")
	}
	wrapped := errors.Join(engine.ErrUnsupported, domzmodem.ErrUnsupportedDirectTTY)
	if !clikit.IsUnsupportedDirectTTYError(wrapped) {
		t.Fatal("joined domzmodem.ErrUnsupportedDirectTTY must match")
	}
}
