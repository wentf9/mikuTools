package cmdops_test

import (
	"bytes"
	"context"
	jsonv2 "encoding/json/v2"
	"errors"
	"strings"
	"testing"
	"time"

	"go.uber.org/goleak"

	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	domzmodem "github.com/wentf9/xops-cli/core/domain/zmodem"
	"github.com/wentf9/xops-cli/core/engine"
	"github.com/wentf9/xops-cli/internal/entry/cli/clikit"
	"github.com/wentf9/xops-cli/internal/entry/cli/cmdops"
	"github.com/wentf9/xops-cli/internal/i18n"
)

func newTUIZModemRuntime(
	t *testing.T,
	cat *i18n.Catalog,
	locale domi18n.Locale,
	withHome bool,
) (*clikit.Runtime, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	workDir, err := pathalg.ParseLocalDir("/work/tui")
	if err != nil {
		t.Fatalf("ParseLocalDir(work): %v", err)
	}
	homeDir, err := pathalg.ParseLocalDir("/home/tuiuser")
	if err != nil {
		t.Fatalf("ParseLocalDir(home): %v", err)
	}
	hooks := clikit.SubEntryHooks{
		ResolveWorkDir: func() (pathalg.LocalDir, error) { return workDir, nil },
	}
	if withHome {
		hooks.ResolveHomeDir = func() (pathalg.LocalDir, error) { return homeDir, nil }
	}
	rt := &clikit.Runtime{
		Stdin:           strings.NewReader(""),
		Stdout:          &stdout,
		Stderr:          &stderr,
		Catalog:         cat,
		Localizer:       cat.For(locale),
		ShutdownTimeout: time.Second,
		Hooks:           hooks,
	}
	return rt, &stdout, &stderr
}

func TestRunTUI_ZModemOverridesAndInheritance(t *testing.T) {
	defer goleak.VerifyNone(t)

	cat, err := i18n.LoadCatalog()
	if err != nil {
		t.Fatalf("LoadCatalog: %v", err)
	}

	assertTUIZModemDefaultAndOverrides(t, cat)
	assertTUIZModemFailClosedAndHelp(t, cat)
}

func assertTUIZModemDefaultAndOverrides(t *testing.T, cat *i18n.Catalog) {
	t.Helper()
	// 1. Default: no --zmodem* flags -> ZModemOverride is None (inherits config.yaml).
	var gotDef clikit.TUIStartRequest
	rtDef, _, errDef := newTUIZModemRuntime(t, cat, domi18n.LocaleEn, true)
	rtDef.Hooks.RunTUI = func(_ context.Context, req clikit.TUIStartRequest) error {
		gotDef = req
		return nil
	}
	if code := cmdops.RunTUI(context.Background(), rtDef, []string{"--node", "web-1"}); code != clikit.ExitOK {
		t.Fatalf("tui default failed: code=%d stderr=%q", code, errDef.String())
	}
	if gotDef.ZModemOverride.IsSome() {
		t.Fatalf("default tui must leave ZModemOverride as None, got=%v", gotDef.ZModemOverride)
	}

	// 2. Full overrides with ~/ download dir and --zmodem.
	var gotFull clikit.TUIStartRequest
	rtFull, _, errFull := newTUIZModemRuntime(t, cat, domi18n.LocaleEn, true)
	rtFull.Hooks.RunTUI = func(_ context.Context, req clikit.TUIStartRequest) error {
		gotFull = req
		return nil
	}
	args := []string{
		"--zmodem",
		"--zmodem-dir", "~/Downloads",
		"--zmodem-picker", "prompt",
		"--zmodem-overwrite", "no_clobber",
		"--zmodem-no-confirm",
	}
	if code := cmdops.RunTUI(context.Background(), rtFull, args); code != clikit.ExitOK {
		t.Fatalf("tui full zmodem flags failed: code=%d stderr=%q", code, errFull.String())
	}
	ov, ok := gotFull.ZModemOverride.Get()
	if !ok || !ov.ExplicitEnabled() {
		t.Fatalf("tui --zmodem must set ExplicitEnabled=true: ok=%v ov=%+v", ok, ov)
	}
	wantHomeDL, _ := pathalg.ParseLocalDir("/home/tuiuser/Downloads")
	if dl, hasDL := ov.DownloadDir().Get(); !hasDL || !dl.Equal(wantHomeDL) {
		t.Fatalf("tui ~/Downloads mismatch: got=(%v,%v) want=%v", dl, hasDL, wantHomeDL)
	}
	if fp, _ := ov.FilePicker().Get(); fp != domzmodem.FilePickerPrompt {
		t.Fatalf("tui FilePicker mismatch: got=%v want=prompt", fp)
	}
	if om, _ := ov.Overwrite().Get(); om != domzmodem.OverwriteNoClobber {
		t.Fatalf("tui Overwrite mismatch: got=%v want=no_clobber", om)
	}
	if conf, hasConf := ov.ConfirmDownload().Get(); !hasConf || conf {
		t.Fatalf("tui ConfirmDownload mismatch: got=(%v,%v) want=(false,true)", conf, hasConf)
	}

	// 3. Relative --zmodem-dir without --zmodem preserves Enabled=None.
	var gotRel clikit.TUIStartRequest
	rtRel, _, errRel := newTUIZModemRuntime(t, cat, domi18n.LocaleEn, true)
	rtRel.Hooks.RunTUI = func(_ context.Context, req clikit.TUIStartRequest) error {
		gotRel = req
		return nil
	}
	if code := cmdops.RunTUI(context.Background(), rtRel, []string{"--zmodem-dir", "./dl", "--zmodem-overwrite", "resume"}); code != clikit.ExitOK {
		t.Fatalf("tui relative --zmodem-dir failed: code=%d stderr=%q", code, errRel.String())
	}
	ovRel, ok := gotRel.ZModemOverride.Get()
	if !ok || ovRel.Enabled().IsSome() {
		t.Fatalf("tui relative dir without --zmodem must keep Enabled=None: ok=%v en=%v", ok, ovRel.Enabled())
	}
	wantRel, _ := pathalg.ParseLocalDir("/work/tui/dl")
	if dl, hasDL := ovRel.DownloadDir().Get(); !hasDL || !dl.Equal(wantRel) {
		t.Fatalf("tui relative DownloadDir mismatch: got=(%v,%v) want=%v", dl, hasDL, wantRel)
	}
	if om, _ := ovRel.Overwrite().Get(); om != domzmodem.OverwriteResume {
		t.Fatalf("tui Overwrite mismatch: got=%v want=resume", om)
	}

	// 4. --no-zmodem disables inline ZMODEM on takeover.
	var gotDis clikit.TUIStartRequest
	rtDis, _, errDis := newTUIZModemRuntime(t, cat, domi18n.LocaleEn, true)
	rtDis.Hooks.RunTUI = func(_ context.Context, req clikit.TUIStartRequest) error {
		gotDis = req
		return nil
	}
	if code := cmdops.RunTUI(context.Background(), rtDis, []string{"--no-zmodem"}); code != clikit.ExitOK {
		t.Fatalf("tui --no-zmodem failed: code=%d stderr=%q", code, errDis.String())
	}
	if ovDis, ok := gotDis.ZModemOverride.Get(); !ok || !ovDis.ExplicitDisabled() {
		t.Fatalf("tui --no-zmodem must set ExplicitDisabled=true: ok=%v ov=%+v", ok, ovDis)
	}
}

func assertTUIZModemFailClosedAndHelp(t *testing.T, cat *i18n.Catalog) {
	t.Helper()
	for _, bad := range [][]string{
		{"--zmodem", "--no-zmodem"},
		{"--zmodem-picker", "gui"},
		{"--zmodem-overwrite", "bogus"},
		{"--zmodem-dir", ""},
		{"--zmodem-dir", "//unc/share"},
		{"--zmodem-dir", "/tmp/../etc"},
	} {
		called := false
		rt, _, _ := newTUIZModemRuntime(t, cat, domi18n.LocaleEn, true)
		rt.Hooks.RunTUI = func(context.Context, clikit.TUIStartRequest) error { called = true; return nil }
		if code := cmdops.RunTUI(context.Background(), rt, bad); code != clikit.ExitUsage || called {
			t.Fatalf("tui(%v) expected ExitUsage and 0 RunTUI calls: code=%d called=%v", bad, code, called)
		}
	}

	// Mutual exclusion with --json emits JSON usage_error.
	rtJSON, outJSON, _ := newTUIZModemRuntime(t, cat, domi18n.LocaleEn, true)
	if code := cmdops.RunTUI(context.Background(), rtJSON, []string{"--zmodem", "--no-zmodem", "--json"}); code != clikit.ExitUsage {
		t.Fatalf("tui mutual exclusion --json expected ExitUsage, got=%d", code)
	}
	var env clikit.ErrorEnvelope
	if err := jsonv2.Unmarshal(outJSON.Bytes(), &env); err != nil || env.OK || env.ErrorCode != "usage_error" {
		t.Fatalf("tui mutual exclusion JSON mismatch: err=%v raw=%q", err, outJSON.String())
	}

	// Missing ResolveHomeDir for ~/ fails closed with ExitGeneral and 0 RunTUI calls.
	calledNoHome := false
	rtNoHome, _, _ := newTUIZModemRuntime(t, cat, domi18n.LocaleEn, false)
	rtNoHome.Hooks.RunTUI = func(context.Context, clikit.TUIStartRequest) error { calledNoHome = true; return nil }
	if code := cmdops.RunTUI(context.Background(), rtNoHome, []string{"--zmodem-dir", "~/Downloads"}); code != clikit.ExitGeneral || calledNoHome {
		t.Fatalf("tui ~/ without ResolveHomeDir expected ExitGeneral and 0 RunTUI calls: code=%d called=%v", code, calledNoHome)
	}

	// ErrUnsupportedDirectTTY returned from RunTUI emits direct-TTY hint.
	rtHint, _, errHint := newTUIZModemRuntime(t, cat, domi18n.LocaleEn, true)
	rtHint.Hooks.RunTUI = func(context.Context, clikit.TUIStartRequest) error {
		return errors.Join(engine.ErrUnsupported, domzmodem.ErrUnsupportedDirectTTY)
	}
	if code := cmdops.RunTUI(context.Background(), rtHint, []string{"--zmodem"}); code != clikit.ExitGeneral {
		t.Fatalf("tui RunTUI direct-TTY error expected ExitGeneral, got=%d", code)
	}
	wantHint := cat.For(domi18n.LocaleEn).T(i18n.KeyCLIHintZModemDirectTTY)
	if !strings.Contains(errHint.String(), wantHint) {
		t.Fatalf("tui RunTUI direct-TTY stderr missing hint: stderr=%q want=%q", errHint.String(), wantHint)
	}

	// Help output in EN and ZH includes all 6 ZMODEM flags.
	for _, lang := range []string{"en", "zh"} {
		rtH, outH, _ := newTUIZModemRuntime(t, cat, domi18n.LocaleEn, true)
		if code := cmdops.RunTUI(context.Background(), rtH, []string{"--lang", lang, "-h"}); code != clikit.ExitOK {
			t.Fatalf("tui --lang %s -h failed: code=%d", lang, code)
		}
		for _, flag := range []string{"--zmodem", "--no-zmodem", "--zmodem-dir", "--zmodem-picker", "--zmodem-overwrite", "--zmodem-no-confirm"} {
			if !strings.Contains(outH.String(), flag) {
				t.Fatalf("tui help (%s) missing %q: %q", lang, flag, outH.String())
			}
		}
	}
}
