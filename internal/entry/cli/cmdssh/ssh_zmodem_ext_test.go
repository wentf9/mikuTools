package cmdssh_test

import (
	"bytes"
	"context"
	jsonv2 "encoding/json/v2"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"go.uber.org/goleak"

	"github.com/wentf9/xops-cli/core/domain/execution"
	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	domzmodem "github.com/wentf9/xops-cli/core/domain/zmodem"
	"github.com/wentf9/xops-cli/core/engine"
	"github.com/wentf9/xops-cli/internal/entry/cli/clikit"
	"github.com/wentf9/xops-cli/internal/entry/cli/cmdssh"
	"github.com/wentf9/xops-cli/internal/i18n"
)

type explicitZModemSSHStub struct {
	mu              sync.Mutex
	calls           int
	lastExplicitReq engine.ExplicitSSHSessionRequest
	runErr          error
}

func (s *explicitZModemSSHStub) RunExplicitSSHSession(_ context.Context, req engine.ExplicitSSHSessionRequest) (execution.ExecutionOutcome, error) {
	s.mu.Lock()
	s.calls++
	s.lastExplicitReq = req
	err := s.runErr
	s.mu.Unlock()
	if err != nil {
		out, _ := execution.NewOutcomeNotStarted(execution.StartPhaseDial, "unsupported_direct_tty", err.Error())
		return out, err
	}
	out, _ := execution.NewOutcomeCompleted(execution.NewExitCode(0), false)
	return out, nil
}

func newExplicitZModemRuntime(
	t *testing.T,
	stub *explicitZModemSSHStub,
	cat *i18n.Catalog,
	locale domi18n.Locale,
	withHome bool,
) (*clikit.Runtime, *bytes.Buffer, *bytes.Buffer, *int) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	factoryCalls := 0
	workDir, err := pathalg.ParseLocalDir("/work/proj")
	if err != nil {
		t.Fatalf("ParseLocalDir(work): %v", err)
	}
	homeDir, err := pathalg.ParseLocalDir("/home/ops")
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
		EngineFactory: func(context.Context, clikit.EngineInitOptions) (clikit.EngineHandle, error) {
			factoryCalls++
			return sshHandle(stub), nil
		},
	}
	return rt, &stdout, &stderr, &factoryCalls
}

func TestRunSSH_ZModemOverrideForwardingAndPathAnchoring(t *testing.T) {
	defer goleak.VerifyNone(t)

	cat, err := i18n.LoadCatalog()
	if err != nil {
		t.Fatalf("LoadCatalog: %v", err)
	}

	assertSSHZModemDefaultAndExplicit(t, cat)
	assertSSHZModemDirAndOptionsWithoutExplicitEnable(t, cat)
	assertSSHZModemFailClosedAndDirectTTYHint(t, cat)
}

func assertSSHZModemDefaultAndExplicit(t *testing.T, cat *i18n.Catalog) {
	t.Helper()
	// Default: no --zmodem* flags -> ZModemOverride is None.
	stubDef := &explicitZModemSSHStub{}
	rtDef, _, errDef, _ := newExplicitZModemRuntime(t, stubDef, cat, domi18n.LocaleEn, true)
	if code := cmdssh.RunSSH(context.Background(), rtDef, []string{"web"}); code != clikit.ExitOK {
		t.Fatalf("ssh web failed: code=%d stderr=%q", code, errDef.String())
	}
	if stubDef.calls != 1 || stubDef.lastExplicitReq.ZModemOverride.IsSome() {
		t.Fatalf("default ssh must forward None ZModemOverride: calls=%d ov=%v", stubDef.calls, stubDef.lastExplicitReq.ZModemOverride)
	}

	// Explicit --zmodem with ~/ download dir and no-clobber.
	stubEn := &explicitZModemSSHStub{}
	rtEn, _, errEn, _ := newExplicitZModemRuntime(t, stubEn, cat, domi18n.LocaleEn, true)
	args := []string{
		"--zmodem",
		"--zmodem-dir", "~/Downloads",
		"--zmodem-picker", "native",
		"--zmodem-overwrite", "no-clobber",
		"--zmodem-no-confirm",
		"web",
	}
	if code := cmdssh.RunSSH(context.Background(), rtEn, args); code != clikit.ExitOK {
		t.Fatalf("ssh --zmodem failed: code=%d stderr=%q", code, errEn.String())
	}
	ov, ok := stubEn.lastExplicitReq.ZModemOverride.Get()
	if !ok || !ov.ExplicitEnabled() {
		t.Fatalf("--zmodem must forward ExplicitEnabled=true: ok=%v ov=%+v", ok, ov)
	}
	wantHomeDL, _ := pathalg.ParseLocalDir("/home/ops/Downloads")
	if dl, hasDL := ov.DownloadDir().Get(); !hasDL || !dl.Equal(wantHomeDL) {
		t.Fatalf("~/Downloads expansion mismatch: got=(%v,%v) want=%v", dl, hasDL, wantHomeDL)
	}
	if fp, _ := ov.FilePicker().Get(); fp != domzmodem.FilePickerNative {
		t.Fatalf("FilePicker mismatch: got=%v want=native", fp)
	}
	if om, _ := ov.Overwrite().Get(); om != domzmodem.OverwriteNoClobber {
		t.Fatalf("Overwrite mismatch: got=%v want=no_clobber", om)
	}
	if conf, hasConf := ov.ConfirmDownload().Get(); !hasConf || conf {
		t.Fatalf("ConfirmDownload mismatch: got=(%v,%v) want=(false,true)", conf, hasConf)
	}

	// Explicit --no-zmodem.
	stubDis := &explicitZModemSSHStub{}
	rtDis, _, errDis, _ := newExplicitZModemRuntime(t, stubDis, cat, domi18n.LocaleEn, true)
	if code := cmdssh.RunSSH(context.Background(), rtDis, []string{"web", "--no-zmodem"}); code != clikit.ExitOK {
		t.Fatalf("ssh web --no-zmodem failed: code=%d stderr=%q", code, errDis.String())
	}
	ovDis, ok := stubDis.lastExplicitReq.ZModemOverride.Get()
	if !ok || !ovDis.ExplicitDisabled() {
		t.Fatalf("--no-zmodem must forward ExplicitDisabled=true: ok=%v ov=%+v", ok, ovDis)
	}
}

func assertSSHZModemDirAndOptionsWithoutExplicitEnable(t *testing.T, cat *i18n.Catalog) {
	t.Helper()
	// Passing --zmodem-dir / --zmodem-overwrite without --zmodem must keep Enabled=None
	// so native OpenSSH ControlMaster silently skips instead of failing closed.
	stub := &explicitZModemSSHStub{}
	rt, _, errBuf, _ := newExplicitZModemRuntime(t, stub, cat, domi18n.LocaleEn, true)
	args := []string{
		"web",
		"--zmodem-dir", "./dl",
		"--zmodem-picker", "tui",
		"--zmodem-overwrite", "overwrite",
	}
	if code := cmdssh.RunSSH(context.Background(), rt, args); code != clikit.ExitOK {
		t.Fatalf("ssh with --zmodem-dir failed: code=%d stderr=%q", code, errBuf.String())
	}
	ov, ok := stub.lastExplicitReq.ZModemOverride.Get()
	if !ok {
		t.Fatal("expected Some ZModemOverride")
	}
	if ov.Enabled().IsSome() || ov.ExplicitEnabled() {
		t.Fatalf("Enabled must remain None without --zmodem/--no-zmodem, got=%v", ov.Enabled())
	}
	wantRel, _ := pathalg.ParseLocalDir("/work/proj/dl")
	if dl, hasDL := ov.DownloadDir().Get(); !hasDL || !dl.Equal(wantRel) {
		t.Fatalf("relative DownloadDir mismatch: got=(%v,%v) want=%v", dl, hasDL, wantRel)
	}
	if fp, _ := ov.FilePicker().Get(); fp != domzmodem.FilePickerTUI {
		t.Fatalf("FilePicker mismatch: got=%v want=tui", fp)
	}
	if om, _ := ov.Overwrite().Get(); om != domzmodem.OverwriteForce {
		t.Fatalf("Overwrite mismatch: got=%v want=force", om)
	}
	if ov.ConfirmDownload().IsSome() {
		t.Fatalf("ConfirmDownload must remain None without --zmodem-no-confirm, got=%v", ov.ConfirmDownload())
	}
}

func assertSSHZModemFailClosedAndDirectTTYHint(t *testing.T, cat *i18n.Catalog) {
	t.Helper()
	// Missing ResolveHomeDir for ~/ must fail closed before engine init.
	stubNoHome := &explicitZModemSSHStub{}
	rtNoHome, _, errNoHome, callsNoHome := newExplicitZModemRuntime(t, stubNoHome, cat, domi18n.LocaleEn, false)
	if code := cmdssh.RunSSH(context.Background(), rtNoHome, []string{"--zmodem-dir", "~/Downloads", "web"}); code != clikit.ExitGeneral || *callsNoHome != 0 {
		t.Fatalf("missing ResolveHomeDir expected ExitGeneral and 0 engine calls: code=%d calls=%d stderr=%q", code, *callsNoHome, errNoHome.String())
	}

	// Mutual exclusion fails closed with ExitUsage and 0 engine calls (plus clean JSON).
	rtMut, outMut, _, callsMut := newExplicitZModemRuntime(t, &explicitZModemSSHStub{}, cat, domi18n.LocaleEn, true)
	if code := cmdssh.RunSSH(context.Background(), rtMut, []string{"--zmodem", "--no-zmodem", "--json", "web"}); code != clikit.ExitUsage || *callsMut != 0 {
		t.Fatalf("mutual exclusion expected ExitUsage and 0 engine calls: code=%d calls=%d", code, *callsMut)
	}
	var env clikit.ErrorEnvelope
	if err := jsonv2.Unmarshal(outMut.Bytes(), &env); err != nil || env.OK || env.ErrorCode != "usage_error" {
		t.Fatalf("mutual exclusion JSON envelope mismatch: err=%v raw=%q", err, outMut.String())
	}

	// ErrUnsupportedDirectTTY emits localized actionable hint in EN and ZH.
	for _, loc := range []domi18n.Locale{domi18n.LocaleEn, domi18n.LocaleZh} {
		stub := &explicitZModemSSHStub{runErr: errors.Join(engine.ErrUnsupported, domzmodem.ErrUnsupportedDirectTTY)}
		rt, out, errBuf, _ := newExplicitZModemRuntime(t, stub, cat, loc, true)
		if code := cmdssh.RunSSH(context.Background(), rt, []string{"--zmodem", "web"}); code != clikit.ExitSSHError {
			t.Fatalf("ErrUnsupportedDirectTTY(%s) expected ExitSSHError, got=%d", loc, code)
		}
		wantHint := cat.For(loc).T(i18n.KeyCLIHintZModemDirectTTY)
		if out.Len() != 0 || !strings.Contains(errBuf.String(), wantHint) {
			t.Fatalf("ErrUnsupportedDirectTTY(%s) missing hint: stdout=%q stderr=%q wantHint=%q", loc, out.String(), errBuf.String(), wantHint)
		}
	}
}
