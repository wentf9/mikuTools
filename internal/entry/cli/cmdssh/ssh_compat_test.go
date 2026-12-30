package cmdssh_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.uber.org/goleak"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/domain/execution"
	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/domain/inventory"
	"github.com/wentf9/xops-cli/core/domain/option"
	"github.com/wentf9/xops-cli/core/domain/plan"
	"github.com/wentf9/xops-cli/core/engine"
	"github.com/wentf9/xops-cli/internal/entry/cli/clikit"
	"github.com/wentf9/xops-cli/internal/entry/cli/cmdssh"
	"github.com/wentf9/xops-cli/internal/i18n"
)

type compatSessionStub struct {
	mu sync.Mutex

	explicitCalls   int
	lastExplicitReq engine.ExplicitSSHSessionRequest
	explicitOut     execution.ExecutionOutcome
	explicitErr     error

	resolveCalls   int
	lastResolveReq engine.ResolveTargetRequest
	resolveRes     engine.ResolvedTarget
	resolveErr     error

	runSSHCalls      int
	subsystemCalls   int
	masterCalls      int
	forwardCalls     int
	activateFwdCalls int
	lastInitOpts     clikit.EngineInitOptions
	factoryCalls     int
	factoryErr       error
	closeErr         error
	legacyHintPath   string
}

func (s *compatSessionStub) RunExplicitSSHSession(_ context.Context, req engine.ExplicitSSHSessionRequest) (execution.ExecutionOutcome, error) {
	s.mu.Lock()
	s.explicitCalls++
	s.lastExplicitReq = req
	out := s.explicitOut
	err := s.explicitErr
	s.mu.Unlock()
	if out != nil || err != nil {
		return out, err
	}
	return execution.NewOutcomeCompleted(execution.NewExitCode(0), false)
}

func (s *compatSessionStub) ResolveTarget(_ context.Context, req engine.ResolveTargetRequest) (engine.ResolvedTarget, error) {
	s.mu.Lock()
	s.resolveCalls++
	s.lastResolveReq = req
	res := s.resolveRes
	err := s.resolveErr
	s.mu.Unlock()
	return res, err
}

func (s *compatSessionStub) RunSSH(_ context.Context, _ engine.RunSSHRequest) (execution.ExecutionOutcome, error) {
	s.mu.Lock()
	s.runSSHCalls++
	s.mu.Unlock()
	return execution.NewOutcomeCompleted(execution.NewExitCode(0), false)
}

func (s *compatSessionStub) RunSubsystem(_ context.Context, _ engine.SubsystemRequest) (execution.ExecutionOutcome, error) {
	s.mu.Lock()
	s.subsystemCalls++
	s.mu.Unlock()
	return execution.NewOutcomeCompleted(execution.NewExitCode(0), false)
}

func (s *compatSessionStub) StartControlMaster(_ context.Context, _ engine.ControlMasterRequest) (info engine.ControlMasterInfo, err error) {
	s.mu.Lock()
	s.masterCalls++
	s.mu.Unlock()
	return info, nil
}

func (s *compatSessionStub) StartForward(_ context.Context, _ engine.StartForwardRequest) (info engine.ForwardInfo, err error) {
	s.mu.Lock()
	s.forwardCalls++
	s.mu.Unlock()
	return info, nil
}

func (s *compatSessionStub) ActivateSSHPolicyForwards(_ context.Context, _ engine.ActivateSSHForwardsRequest) (res engine.SSHForwardsActivationResult, err error) {
	s.mu.Lock()
	s.activateFwdCalls++
	s.mu.Unlock()
	return res, nil
}

func (s *compatSessionStub) StopForward(_ context.Context, _ plan.ManagedHandle[plan.KindTunnel]) error {
	return nil
}

func (s *compatSessionStub) StopControlMaster(_ context.Context, _ plan.ManagedHandle[plan.KindMux]) error {
	return nil
}

type legacyOnlyCompatStub struct {
	runSSHCalls    int
	subsystemCalls int
}

func (s *legacyOnlyCompatStub) RunSSH(_ context.Context, _ engine.RunSSHRequest) (execution.ExecutionOutcome, error) {
	s.runSSHCalls++
	return execution.NewOutcomeCompleted(execution.NewExitCode(0), false)
}

func (s *legacyOnlyCompatStub) RunSubsystem(_ context.Context, _ engine.SubsystemRequest) (execution.ExecutionOutcome, error) {
	s.subsystemCalls++
	return execution.NewOutcomeCompleted(execution.NewExitCode(0), false)
}

func newCompatRuntime(t *testing.T, stub *compatSessionStub, cat *i18n.Catalog) (*clikit.Runtime, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	rt := &clikit.Runtime{
		Stdin:           strings.NewReader("payload-stdin"),
		Stdout:          &stdout,
		Stderr:          &stderr,
		Catalog:         cat,
		Localizer:       cat.For(domi18n.LocaleEn),
		ShutdownTimeout: time.Second,
		EngineFactory: func(_ context.Context, opts clikit.EngineInitOptions) (clikit.EngineHandle, error) {
			stub.mu.Lock()
			stub.factoryCalls++
			stub.lastInitOpts = opts
			fErr := stub.factoryErr
			cErr := stub.closeErr
			hint := stub.legacyHintPath
			stub.mu.Unlock()
			if fErr != nil {
				return clikit.EngineHandle{}, fErr
			}
			var h clikit.EngineHandle
			clikit.BindAll(&h, stub)
			h.LegacyConfigHintPath = hint
			if cErr != nil {
				h.Close = func(context.Context) error { return cErr }
			}
			return h, nil
		},
	}
	return rt, &stdout, &stderr
}

func mustRawLaunchProfile(t *testing.T) execution.LaunchProfile {
	t.Helper()
	p, err := execution.NewLaunchProfile(execution.LaunchProfileSpec{
		Dialect:     algebraic.Some(execution.DialectRaw),
		Interpreter: execution.InterpreterServer,
		Login:       execution.LoginModeInherit,
	})
	if err != nil {
		t.Fatalf("NewLaunchProfile(raw): %v", err)
	}
	return p
}

func TestRunSSHCompat_HelpAndJSONFailClosed(t *testing.T) {
	defer goleak.VerifyNone(t)
	cat, err := i18n.LoadCatalog()
	if err != nil {
		t.Fatalf("LoadCatalog: %v", err)
	}

	assertSSHCompatHelpCases(t, cat)
	assertSSHCompatSubcommandRejectCases(t, cat)
	assertSSHCompatGlobalJSONRejectCases(t, cat)
}

func assertSSHCompatHelpCases(t *testing.T, cat *i18n.Catalog) {
	t.Helper()
	for _, tc := range []struct {
		name    string
		args    []string
		wantSub string
	}{
		{"en_help", []string{"--help"}, "xops ssh-compat"},
		{"zh_help", []string{"--help", "--lang", "zh"}, "xops ssh-compat"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub := &compatSessionStub{}
			rt, stdout, stderr := newCompatRuntime(t, stub, cat)
			code := cmdssh.RunSSHCompat(context.Background(), rt, tc.args)
			if code != clikit.ExitOK || stub.factoryCalls != 0 || stderr.Len() != 0 || !strings.Contains(stdout.String(), tc.wantSub) {
				t.Fatalf("help mismatch: code=%d calls=%d out=%q err=%q", code, stub.factoryCalls, stdout.String(), stderr.String())
			}
		})
	}
}

func assertSSHCompatSubcommandRejectCases(t *testing.T, cat *i18n.Catalog) {
	t.Helper()
	for _, args := range [][]string{
		{"-h"},
		{"--json", "prod", "id"},
		{"--json=false", "prod", "id"},
		{"--json", "--help"},
		{"-A", "prod", "id"},
		{"-X", "prod", "id"},
		{"-Y", "prod", "id"},
		{"-t", "prod", "id"},
		{"-L", "8080:127.0.0.1:80", "prod", "id"},
		{"-F", "/etc/ssh/ssh_config", "prod", "id"},
		{"prod"},
		{},
	} {
		stub := &compatSessionStub{}
		rt, stdout, stderr := newCompatRuntime(t, stub, cat)
		code := cmdssh.RunSSHCompat(context.Background(), rt, args)
		if code != clikit.ExitSSHError || stub.factoryCalls != 0 || stdout.Len() != 0 || stderr.Len() == 0 {
			t.Fatalf("args=%v expected exit 255, 0 calls, stderr-only: code=%d calls=%d out=%q err=%q",
				args, code, stub.factoryCalls, stdout.String(), stderr.String())
		}
	}
}

func assertSSHCompatGlobalJSONRejectCases(t *testing.T, cat *i18n.Catalog) {
	t.Helper()
	for _, tc := range []struct {
		name string
		prep func(*clikit.Runtime)
		args []string
	}{
		{"global_json_exec", func(rt *clikit.Runtime) { rt.Global.JSON = true }, []string{"prod", "id"}},
		{"prescanned_json_exec", func(rt *clikit.Runtime) { rt.PreScannedJSON = algebraic.Some(true) }, []string{"prod", "id"}},
		{"prescanned_json_dump_config", func(rt *clikit.Runtime) { rt.PreScannedJSON = algebraic.Some(true) }, []string{"-G", "prod"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub := &compatSessionStub{}
			rt, stdout, stderr := newCompatRuntime(t, stub, cat)
			tc.prep(rt)
			code := cmdssh.RunSSHCompat(context.Background(), rt, tc.args)
			if code != clikit.ExitSSHError || stub.factoryCalls != 0 || stdout.Len() != 0 || stderr.Len() == 0 {
				t.Fatalf("expected exit 255 stderr-only: code=%d calls=%d out=%q err=%q",
					code, stub.factoryCalls, stdout.String(), stderr.String())
			}
		})
	}
}

func TestRunSSHCompat_ExecSubsystemStdinNullBatchModeAndNoSideEffects(t *testing.T) {
	defer goleak.VerifyNone(t)
	cat, err := i18n.LoadCatalog()
	if err != nil {
		t.Fatalf("LoadCatalog: %v", err)
	}
	rawProfile := mustRawLaunchProfile(t)

	t.Run("rsync_exec_raw_unbounded_remember_never", func(t *testing.T) {
		assertSSHCompatRsyncExec(t, cat, rawProfile)
	})
	t.Run("git_single_token_command_preserved_verbatim", func(t *testing.T) {
		assertSSHCompatGitVerbatim(t, cat)
	})
	t.Run("subsystem_sftp_with_batchmode_and_stdin_null", func(t *testing.T) {
		assertSSHCompatSubsystemBatchStdinNull(t, cat, rawProfile)
	})
	t.Run("diagnostics_verbose_and_quiet", func(t *testing.T) {
		assertSSHCompatDiagnostics(t, cat)
	})
}

func assertSSHCompatRsyncExec(t *testing.T, cat *i18n.Catalog, rawProfile execution.LaunchProfile) {
	t.Helper()
	stub := &compatSessionStub{legacyHintPath: "/legacy/xops.yaml"}
	rt, stdout, stderr := newCompatRuntime(t, stub, cat)
	args := []string{"-l", "alice", "prod", "rsync", "--server", "-vlogDtprze.iLsfxCIvu", ".", "/tmp/dst"}
	if code := cmdssh.RunSSHCompat(context.Background(), rt, args); code != clikit.ExitOK || stdout.Len() != 0 || stderr.Len() != 0 {
		t.Fatalf("rsync exec failed: code=%d out=%q err=%q", code, stdout.String(), stderr.String())
	}
	if rt.SuppressLegacyHint {
		t.Fatal("RunSSHCompat must not mutate caller Runtime.SuppressLegacyHint")
	}
	assertNoSideEffectCalls(t, stub)
	if !stub.lastInitOpts.DisableAutoRemember || stub.lastInitOpts.ForceTTYBlocked || stub.lastInitOpts.JSONOut {
		t.Fatalf("initOpts mismatch: %+v", stub.lastInitOpts)
	}
	req := stub.lastExplicitReq
	if !req.ExplicitCLI || !req.UnboundedOutput || req.TargetSpec != "prod" || req.Subsystem != "" ||
		!slices.Equal(req.CommandArgs, []string{"rsync --server -vlogDtprze.iLsfxCIvu . /tmp/dst"}) ||
		req.RequestTTY != engine.RequestTTYNo || req.Stdin == nil {
		t.Fatalf("ExplicitSSHSessionRequest mismatch: %+v", req)
	}
	assertRawAndRememberNever(t, req, rawProfile)
}

func assertNoSideEffectCalls(t *testing.T, stub *compatSessionStub) {
	t.Helper()
	if stub.explicitCalls != 1 || stub.runSSHCalls != 0 || stub.subsystemCalls != 0 ||
		stub.masterCalls != 0 || stub.forwardCalls != 0 || stub.activateFwdCalls != 0 {
		t.Fatalf("unexpected side effects: explicit=%d ssh=%d sub=%d master=%d fwd=%d act=%d",
			stub.explicitCalls, stub.runSSHCalls, stub.subsystemCalls, stub.masterCalls, stub.forwardCalls, stub.activateFwdCalls)
	}
}

func assertRawAndRememberNever(t *testing.T, req engine.ExplicitSSHSessionRequest, rawProfile execution.LaunchProfile) {
	t.Helper()
	if gotProf, ok := req.ExecutionOverride.Get(); !ok || !gotProf.Equal(rawProfile) {
		t.Fatalf("ExecutionOverride mismatch: ok=%v prof=%+v", ok, gotProf)
	}
	if gotRem, ok := req.RememberMode.Get(); !ok || gotRem != inventory.RememberNever {
		t.Fatalf("RememberMode mismatch: ok=%v mode=%v", ok, gotRem)
	}
}

func assertSSHCompatGitVerbatim(t *testing.T, cat *i18n.Catalog) {
	t.Helper()
	stub := &compatSessionStub{}
	rt, _, stderr := newCompatRuntime(t, stub, cat)
	args := []string{"-o", "SendEnv=GIT_PROTOCOL", "-p", "2222", "alice@prod", "git-upload-pack '/org/repo.git'"}
	if code := cmdssh.RunSSHCompat(context.Background(), rt, args); code != clikit.ExitOK || stderr.Len() != 0 {
		t.Fatalf("git exec failed: code=%d stderr=%q", code, stderr.String())
	}
	if !slices.Equal(stub.lastExplicitReq.CommandArgs, []string{"git-upload-pack '/org/repo.git'"}) {
		t.Fatalf("single-token git command altered: %v", stub.lastExplicitReq.CommandArgs)
	}
}

func assertSSHCompatSubsystemBatchStdinNull(t *testing.T, cat *i18n.Catalog, rawProfile execution.LaunchProfile) {
	t.Helper()
	stub := &compatSessionStub{}
	rt, _, stderr := newCompatRuntime(t, stub, cat)
	args := []string{"-n", "-obatchmode yes", "-s", "--", "prod", "sftp"}
	if code := cmdssh.RunSSHCompat(context.Background(), rt, args); code != clikit.ExitOK || stderr.Len() != 0 {
		t.Fatalf("subsystem failed: code=%d stderr=%q", code, stderr.String())
	}
	if !stub.lastInitOpts.DisableAutoRemember || !stub.lastInitOpts.ForceTTYBlocked {
		t.Fatalf("BatchMode=yes must set ForceTTYBlocked=true and DisableAutoRemember=true: %+v", stub.lastInitOpts)
	}
	req := stub.lastExplicitReq
	if req.Subsystem != "sftp" || len(req.CommandArgs) != 0 || req.Stdin != nil ||
		!req.UnboundedOutput || req.RequestTTY != engine.RequestTTYNo {
		t.Fatalf("subsystem request mismatch: %+v", req)
	}
	assertRawAndRememberNever(t, req, rawProfile)
}

func assertSSHCompatDiagnostics(t *testing.T, cat *i18n.Catalog) {
	t.Helper()
	stubV := &compatSessionStub{}
	rtV, _, _ := newCompatRuntime(t, stubV, cat)
	if code := cmdssh.RunSSHCompat(context.Background(), rtV, []string{"-vv", "prod", "id"}); code != clikit.ExitOK {
		t.Fatalf("-vv failed: code=%d", code)
	}
	if stubV.lastInitOpts.DiagnosticSink == nil || stubV.lastInitOpts.Quiet {
		t.Fatalf("-vv expected non-nil DiagnosticSink and Quiet=false: %+v", stubV.lastInitOpts)
	}

	stubQ := &compatSessionStub{}
	rtQ, _, _ := newCompatRuntime(t, stubQ, cat)
	if code := cmdssh.RunSSHCompat(context.Background(), rtQ, []string{"-q", "prod", "id"}); code != clikit.ExitOK {
		t.Fatalf("-q failed: code=%d", code)
	}
	if stubQ.lastInitOpts.DiagnosticSink != nil || !stubQ.lastInitOpts.Quiet {
		t.Fatalf("-q expected nil DiagnosticSink and Quiet=true: %+v", stubQ.lastInitOpts)
	}
}

func TestRunSSHCompat_DumpConfigOptionsAndErrorPaths(t *testing.T) {
	defer goleak.VerifyNone(t)
	cat, err := i18n.LoadCatalog()
	if err != nil {
		t.Fatalf("LoadCatalog: %v", err)
	}

	t.Run("dump_config_disables_dns_and_blocks_tty", func(t *testing.T) {
		stub := &compatSessionStub{resolveErr: engine.ErrNotFound}
		rt, stdout, stderr := newCompatRuntime(t, stub, cat)
		code := cmdssh.RunSSHCompat(context.Background(), rt, []string{"-G", "-o", "SendEnv=GIT_PROTOCOL", "-p", "2222", "alice@prod"})
		if code != clikit.ExitSSHError || stdout.Len() != 0 || stderr.Len() == 0 {
			t.Fatalf("dump config error expected 255 stderr-only: code=%d out=%q err=%q", code, stdout.String(), stderr.String())
		}
		if !stub.lastInitOpts.DisableAutoRemember || !stub.lastInitOpts.ForceTTYBlocked {
			t.Fatalf("-G must set DisableAutoRemember=true and ForceTTYBlocked=true: %+v", stub.lastInitOpts)
		}
		if stub.resolveCalls != 1 || stub.lastResolveReq.AllowDNSResolve || !stub.lastResolveReq.AllowAdHocRules ||
			stub.lastResolveReq.Target != "alice@prod" ||
			stub.lastResolveReq.CLIOptions.RequestTTY().OrElse(option.RequestTTYUnset) != option.RequestTTYNo {
			t.Fatalf("ResolveTarget request mismatch: calls=%d req=%+v", stub.resolveCalls, stub.lastResolveReq)
		}
	})

	t.Run("dump_config_invalid_zero_resolved_target_fails_255", func(t *testing.T) {
		stub := &compatSessionStub{}
		rt, stdout, stderr := newCompatRuntime(t, stub, cat)
		code := cmdssh.RunSSHCompat(context.Background(), rt, []string{"-G", "prod"})
		if code != clikit.ExitSSHError || stdout.Len() != 0 || stderr.Len() == 0 {
			t.Fatalf("invalid ResolvedTarget expected exit 255 stderr-only: code=%d out=%q err=%q", code, stdout.String(), stderr.String())
		}
	})

	t.Run("dump_config_missing_resolver_capability_fails_255", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		rt := &clikit.Runtime{
			Stdin:           strings.NewReader(""),
			Stdout:          &stdout,
			Stderr:          &stderr,
			Catalog:         cat,
			Localizer:       cat.For(domi18n.LocaleEn),
			ShutdownTimeout: time.Second,
			EngineFactory: func(context.Context, clikit.EngineInitOptions) (clikit.EngineHandle, error) {
				return clikit.EngineHandle{Session: &legacyOnlyCompatStub{}}, nil
			},
		}
		code := cmdssh.RunSSHCompat(context.Background(), rt, []string{"-G", "prod"})
		if code != clikit.ExitSSHError || stdout.Len() != 0 || stderr.Len() == 0 {
			t.Fatalf("missing resolver capability expected 255 stderr-only: code=%d out=%q err=%q", code, stdout.String(), stderr.String())
		}
	})
}

func TestRunSSHCompat_ExitCodesAndFailClosedBoundaries(t *testing.T) {
	defer goleak.VerifyNone(t)
	cat, err := i18n.LoadCatalog()
	if err != nil {
		t.Fatalf("LoadCatalog: %v", err)
	}

	t.Run("missing_config_and_close_error_exit_255", func(t *testing.T) {
		assertSSHCompatMissingConfigAndCloseErr(t, cat)
	})
	t.Run("non_explicit_runner_fails_closed_255", func(t *testing.T) {
		assertSSHCompatNonExplicitFailClosed(t, cat)
	})
	t.Run("remote_exit_codes_signals_and_transport_errors", func(t *testing.T) {
		assertSSHCompatRemoteExitCodeMatrix(t, cat)
	})
}

func assertSSHCompatMissingConfigAndCloseErr(t *testing.T, cat *i18n.Catalog) {
	t.Helper()
	stubNotCfg := &compatSessionStub{factoryErr: clikit.ErrNotConfigured}
	rtNotCfg, outNotCfg, errNotCfg := newCompatRuntime(t, stubNotCfg, cat)
	if code := cmdssh.RunSSHCompat(context.Background(), rtNotCfg, []string{"prod", "id"}); code != clikit.ExitSSHError || outNotCfg.Len() != 0 || errNotCfg.Len() == 0 {
		t.Fatalf("ErrNotConfigured must exit 255 stderr-only: code=%d out=%q err=%q", code, outNotCfg.String(), errNotCfg.String())
	}

	stubClose := &compatSessionStub{closeErr: errors.New("shutdown failed")}
	rtClose, outClose, errClose := newCompatRuntime(t, stubClose, cat)
	if code := cmdssh.RunSSHCompat(context.Background(), rtClose, []string{"prod", "id"}); code != clikit.ExitSSHError || outClose.Len() != 0 || errClose.Len() == 0 {
		t.Fatalf("Engine.Close error must exit 255 stderr-only: code=%d out=%q err=%q", code, outClose.String(), errClose.String())
	}
}

func assertSSHCompatNonExplicitFailClosed(t *testing.T, cat *i18n.Catalog) {
	t.Helper()
	legacy := &legacyOnlyCompatStub{}
	var stdout, stderr bytes.Buffer
	rt := &clikit.Runtime{
		Stdin:           strings.NewReader(""),
		Stdout:          &stdout,
		Stderr:          &stderr,
		Catalog:         cat,
		Localizer:       cat.For(domi18n.LocaleEn),
		ShutdownTimeout: time.Second,
		EngineFactory: func(context.Context, clikit.EngineInitOptions) (clikit.EngineHandle, error) {
			return clikit.EngineHandle{Session: legacy}, nil
		},
	}
	code := cmdssh.RunSSHCompat(context.Background(), rt, []string{"prod", "id"})
	if code != clikit.ExitSSHError || legacy.runSSHCalls != 0 || legacy.subsystemCalls != 0 || stdout.Len() != 0 || stderr.Len() == 0 {
		t.Fatalf("non-ExplicitSessionClient expected exit 255 without fallback: code=%d ssh=%d sub=%d out=%q err=%q",
			code, legacy.runSSHCalls, legacy.subsystemCalls, stdout.String(), stderr.String())
	}
}

func mustExitCodeOutcome(t *testing.T, c int32) execution.ExecutionOutcome {
	t.Helper()
	o, err := execution.NewOutcomeCompleted(execution.NewExitCode(c), false)
	if err != nil {
		t.Fatalf("NewOutcomeCompleted(%d): %v", c, err)
	}
	return o
}

func mustExitSignalOutcome(t *testing.T, sig string) execution.ExecutionOutcome {
	t.Helper()
	s, err := execution.NewExitSignal(sig, false, "")
	if err != nil {
		t.Fatalf("NewExitSignal(%s): %v", sig, err)
	}
	o, err := execution.NewOutcomeCompleted(s, false)
	if err != nil {
		t.Fatalf("NewOutcomeCompleted(%s): %v", sig, err)
	}
	return o
}

func assertSSHCompatRemoteExitCodeMatrix(t *testing.T, cat *i18n.Catalog) {
	t.Helper()
	outNotStarted, nsErr := execution.NewOutcomeNotStarted(execution.StartPhaseDial, "dial_failed", "connection refused")
	if nsErr != nil {
		t.Fatalf("NewOutcomeNotStarted: %v", nsErr)
	}
	outUnknown, unkErr := execution.NewOutcomeUnknown(execution.ExecPhaseRunning, "eof", "connection dropped")
	if unkErr != nil {
		t.Fatalf("NewOutcomeUnknown: %v", unkErr)
	}

	cases := []struct {
		name       string
		out        execution.ExecutionOutcome
		runErr     error
		wantCode   int
		wantStderr bool
	}{
		{"exit_0", mustExitCodeOutcome(t, 0), nil, 0, false},
		{"exit_1", mustExitCodeOutcome(t, 1), nil, 1, false},
		{"exit_42", mustExitCodeOutcome(t, 42), nil, 42, false},
		{"exit_254", mustExitCodeOutcome(t, 254), nil, 254, false},
		{"exit_255", mustExitCodeOutcome(t, 255), nil, 255, false},
		{"signal_TERM", mustExitSignalOutcome(t, "TERM"), nil, 143, true},
		{"signal_KILL", mustExitSignalOutcome(t, "KILL"), nil, 137, true},
		{"not_started_dial_error", outNotStarted, engine.ErrDialFailed, 255, true},
		{"unknown_transport_drop", outUnknown, io.ErrUnexpectedEOF, 255, true},
		{"nil_outcome_auth_error", nil, engine.ErrAuthFailed, 255, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stub := &compatSessionStub{explicitOut: tc.out, explicitErr: tc.runErr}
			rt, stdout, stderr := newCompatRuntime(t, stub, cat)
			code := cmdssh.RunSSHCompat(context.Background(), rt, []string{"prod", "id"})
			if code != tc.wantCode {
				t.Fatalf("exit code = %d, want %d (stderr=%q)", code, tc.wantCode, stderr.String())
			}
			if stdout.Len() != 0 {
				t.Fatalf("stdout must be empty, got %q", stdout.String())
			}
			if tc.wantStderr != (stderr.Len() > 0) {
				t.Fatalf("stderr presence mismatch (want=%v): %q", tc.wantStderr, stderr.String())
			}
		})
	}
}
