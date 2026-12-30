package sshlaunch_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/domain/execution"
	"github.com/wentf9/xops-cli/core/domain/option"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	domzmodem "github.com/wentf9/xops-cli/core/domain/zmodem"
	"github.com/wentf9/xops-cli/core/engine"
	"github.com/wentf9/xops-cli/internal/entry/internal/sshlaunch"
)

type stubRunSSHOnly struct {
	lastRunSSH    engine.RunSSHRequest
	lastSubsystem engine.SubsystemRequest
}

func (s *stubRunSSHOnly) RunSSH(_ context.Context, req engine.RunSSHRequest) (execution.ExecutionOutcome, error) {
	s.lastRunSSH = req
	return execution.NewOutcomeCompleted(execution.NewExitCode(0), false)
}

func (s *stubRunSSHOnly) RunSubsystem(_ context.Context, req engine.SubsystemRequest) (execution.ExecutionOutcome, error) {
	s.lastSubsystem = req
	return execution.NewOutcomeCompleted(execution.NewExitCode(0), false)
}

type stubExplicitAndInteractive struct {
	lastExplicit    engine.ExplicitSSHSessionRequest
	lastInteractive engine.InteractiveSSHRequest
}

func (s *stubExplicitAndInteractive) RunExplicitSSHSession(_ context.Context, req engine.ExplicitSSHSessionRequest) (execution.ExecutionOutcome, error) {
	s.lastExplicit = req
	return execution.NewOutcomeCompleted(execution.NewExitCode(0), false)
}

func (s *stubExplicitAndInteractive) InteractiveSSH(_ context.Context, req engine.InteractiveSSHRequest) (execution.ExecutionOutcome, error) {
	s.lastInteractive = req
	return execution.NewOutcomeCompleted(execution.NewExitCode(0), false)
}

func TestFilterForwardsByClearAll_PreservesOnlyTUN(t *testing.T) {
	localSpec, err := engine.NewForwardSpec(engine.ForwardLocal, "127.0.0.1:8080", "10.0.0.1:80")
	if err != nil {
		t.Fatalf("NewForwardSpec(local): %v", err)
	}
	remoteSpec, err := engine.NewForwardSpec(engine.ForwardRemote, "127.0.0.1:9090", "10.0.0.1:90")
	if err != nil {
		t.Fatalf("NewForwardSpec(remote): %v", err)
	}
	dynSpec, err := engine.NewForwardSpec(engine.ForwardDynamic, "127.0.0.1:1080", "")
	if err != nil {
		t.Fatalf("NewForwardSpec(dynamic): %v", err)
	}
	tun, err := engine.NewTUNSpec(engine.TUNModePointToPoint, 0, 1)
	if err != nil {
		t.Fatalf("NewTUNSpec: %v", err)
	}
	tunSpec, err := engine.NewForwardTUNSpec(tun)
	if err != nil {
		t.Fatalf("NewForwardTUNSpec: %v", err)
	}

	kept := sshlaunch.FilterForwardsByClearAll([]engine.ForwardSpec{localSpec, remoteSpec, dynSpec, tunSpec}, true)
	if len(kept) != 1 || kept[0].Direction() != engine.ForwardTUN {
		t.Fatalf("ClearAllForwardings=true 应仅保留 TUN，实际=%+v", kept)
	}
	all := sshlaunch.FilterForwardsByClearAll([]engine.ForwardSpec{localSpec, tunSpec}, false)
	if len(all) != 2 {
		t.Fatalf("ClearAllForwardings=false 应全量保留，实际=%d", len(all))
	}
}

func TestRunExplicitSession_PreservesUnsetEscapeChar(t *testing.T) {
	stub := &stubRunSSHOnly{}
	rc := engine.RemoteCall{
		TargetInput: engine.TargetInput{
			TargetSpec: "web",
			CLIOptions: option.UnsetOptionLayer(),
		},
	}
	if _, err := sshlaunch.RunExplicitSession(context.Background(), stub, sshlaunch.ExplicitSessionInput{
		RemoteCall: rc,
	}); err != nil {
		t.Fatalf("RunExplicitSession(RunSSH): %v", err)
	}
	if stub.lastRunSSH.EscapeChar.IsSome() {
		t.Fatalf("未传 CLI EscapeChar 时不得覆盖为 DefaultEscapeCharSpec，实际=%v", stub.lastRunSSH.EscapeChar)
	}

	if _, err := sshlaunch.RunExplicitSession(context.Background(), stub, sshlaunch.ExplicitSessionInput{
		RemoteCall: rc,
		Subsystem:  "sftp",
	}); err != nil {
		t.Fatalf("RunExplicitSession(RunSubsystem): %v", err)
	}
	if stub.lastSubsystem.EscapeChar.IsSome() {
		t.Fatalf("子系统路径未传 CLI EscapeChar 时不得覆盖为 DefaultEscapeCharSpec，实际=%v", stub.lastSubsystem.EscapeChar)
	}
}

func TestRunExplicitSession_PrefersExplicitSessionClientAndTakeoverPreservesPolicyEscapeChar(t *testing.T) {
	stub := &stubExplicitAndInteractive{}
	ctrlA, err := option.ParseEscapeChar("^a")
	if err != nil {
		t.Fatalf("ParseEscapeChar: %v", err)
	}
	rc := engine.RemoteCall{
		TargetInput: engine.TargetInput{
			TargetSpec: "web",
			CLIOptions: option.UnsetOptionLayer().WithEscapeChar(ctrlA),
		},
	}
	if _, err := sshlaunch.RunExplicitSession(context.Background(), stub, sshlaunch.ExplicitSessionInput{
		RemoteCall:  rc,
		CommandArgs: []string{"id"},
	}); err != nil {
		t.Fatalf("RunExplicitSession(ExplicitSessionClient): %v", err)
	}
	if !stub.lastExplicit.ExplicitCLI || !strings.Contains(stub.lastExplicit.EscapeHelpText, "^A.") {
		t.Fatalf("ExplicitSSHSessionRequest 失配: explicit=%v help=%q", stub.lastExplicit.ExplicitCLI, stub.lastExplicit.EscapeHelpText)
	}

	if _, err := sshlaunch.RunInteractiveTakeover(context.Background(), stub, sshlaunch.InteractiveTakeoverInput{
		NodeID: "tui-box",
	}); err != nil {
		t.Fatalf("RunInteractiveTakeover: %v", err)
	}
	if stub.lastInteractive.TargetSpec != "tui-box" || stub.lastInteractive.EscapeChar.IsSome() {
		t.Fatalf("RunInteractiveTakeover 必须保留策略 EscapeChar 继承: target=%q esc=%v", stub.lastInteractive.TargetSpec, stub.lastInteractive.EscapeChar)
	}

	if _, err := sshlaunch.RunInteractiveTakeover(context.Background(), nil, sshlaunch.InteractiveTakeoverInput{}); !errors.Is(err, engine.ErrUnsupported) {
		t.Fatalf("nil client 应返回 ErrUnsupported，实际=%v", err)
	}
}

func TestBuildCLIForwardBindOptions_NoneWhenUnset(t *testing.T) {
	opt, err := sshlaunch.BuildCLIForwardBindOptions(option.UnsetOptionLayer())
	if err != nil || opt.IsSome() {
		t.Fatalf("空 OptionLayer 应返回 None: opt=%v err=%v", opt, err)
	}
	layer := option.UnsetOptionLayer().WithGatewayPorts(option.GatewayPortsYes)
	opt2, err := sshlaunch.BuildCLIForwardBindOptions(layer)
	if err != nil || opt2.IsNone() {
		t.Fatalf("显式 GatewayPorts 应构造 ForwardBindOptions: opt=%v err=%v", opt2, err)
	}
	bo, _ := opt2.Get()
	if bo.GatewayPorts() != option.GatewayPortsYes {
		t.Fatalf("GatewayPorts 失配: %v", bo.GatewayPorts())
	}
	_ = algebraic.None[option.EffectivePolicy]()
}

func TestRunExplicitSession_ThreadsExplicitForwardX11(t *testing.T) {
	rc := engine.RemoteCall{
		TargetInput: engine.TargetInput{
			TargetSpec: "web",
			CLIOptions: option.UnsetOptionLayer().WithForwardX11(true).WithForwardX11Trusted(true),
		},
	}

	explicitStub := &stubExplicitAndInteractive{}
	if _, err := sshlaunch.RunExplicitSession(context.Background(), explicitStub, sshlaunch.ExplicitSessionInput{
		RemoteCall:         rc,
		ExplicitForwardX11: true,
	}); err != nil {
		t.Fatalf("RunExplicitSession(ExplicitSessionClient): %v", err)
	}
	if !explicitStub.lastExplicit.ExplicitForwardX11 || !explicitStub.lastExplicit.CLIOptions.ForwardX11().OrElse(false) || !explicitStub.lastExplicit.CLIOptions.ForwardX11Trusted().OrElse(false) {
		t.Fatalf("ExplicitSSHSessionRequest 未透传 ExplicitForwardX11/CLIOptions: %+v", explicitStub.lastExplicit)
	}

	runSSHStub := &stubRunSSHOnly{}
	if _, err := sshlaunch.RunExplicitSession(context.Background(), runSSHStub, sshlaunch.ExplicitSessionInput{
		RemoteCall:         rc,
		ExplicitForwardX11: true,
	}); err != nil {
		t.Fatalf("RunExplicitSession(RunSSHClient): %v", err)
	}
	if !runSSHStub.lastRunSSH.ExplicitForwardX11 || !runSSHStub.lastRunSSH.CLIOptions.ForwardX11().OrElse(false) {
		t.Fatalf("RunSSHRequest 未透传 ExplicitForwardX11/CLIOptions: %+v", runSSHStub.lastRunSSH)
	}
}

type stubInteractiveOnly struct {
	lastInteractive engine.InteractiveSSHRequest
}

func (s *stubInteractiveOnly) InteractiveSSH(_ context.Context, req engine.InteractiveSSHRequest) (execution.ExecutionOutcome, error) {
	s.lastInteractive = req
	return execution.NewOutcomeCompleted(execution.NewExitCode(0), false)
}

func TestRunExplicitSessionAndTakeover_ThreadsZModemOverride(t *testing.T) {
	dlDir, err := pathalg.ParseLocalDir("/tmp/zmodem-dl")
	if err != nil {
		t.Fatalf("ParseLocalDir: %v", err)
	}
	ov, err := domzmodem.NewSessionOverride(domzmodem.SessionOverrideSpec{
		Enabled:         algebraic.Some(true),
		DownloadDir:     algebraic.Some(dlDir),
		ConfirmDownload: algebraic.Some(false),
		Overwrite:       algebraic.Some(domzmodem.OverwriteRename),
		FilePicker:      algebraic.Some(domzmodem.FilePickerTUI),
	})
	if err != nil {
		t.Fatalf("NewSessionOverride: %v", err)
	}
	rc := engine.RemoteCall{
		TargetInput: engine.TargetInput{
			TargetSpec: "web",
			CLIOptions: option.UnsetOptionLayer(),
		},
	}

	// 1. ExplicitSessionClient receives ZModemOverride directly.
	explicitStub := &stubExplicitAndInteractive{}
	if _, err := sshlaunch.RunExplicitSession(context.Background(), explicitStub, sshlaunch.ExplicitSessionInput{
		RemoteCall:     rc,
		ZModemOverride: algebraic.Some(ov),
	}); err != nil {
		t.Fatalf("RunExplicitSession(ExplicitSessionClient): %v", err)
	}
	gotExpOv, ok := explicitStub.lastExplicit.ZModemOverride.Get()
	if !ok || !gotExpOv.Equal(ov) {
		t.Fatalf("ExplicitSSHSessionRequest.ZModemOverride mismatch: ok=%v got=%+v want=%+v", ok, gotExpOv, ov)
	}

	// 2. InteractiveSessionClient fallback preserves ZModemOverride when no remote command is set.
	interStub := &stubInteractiveOnly{}
	if _, err := sshlaunch.RunExplicitSession(context.Background(), interStub, sshlaunch.ExplicitSessionInput{
		RemoteCall:     rc,
		ZModemOverride: algebraic.Some(ov),
	}); err != nil {
		t.Fatalf("RunExplicitSession(InteractiveSessionClient fallback): %v", err)
	}
	gotInterOv, ok := interStub.lastInteractive.ZModemOverride.Get()
	if !ok || !gotInterOv.Equal(ov) {
		t.Fatalf("Interactive fallback ZModemOverride mismatch: ok=%v got=%+v", ok, gotInterOv)
	}

	// 3. RunSSH-only fallback must fail closed when ZModemOverride is Some (never silently drop).
	runSSHStub := &stubRunSSHOnly{}
	if _, err := sshlaunch.RunExplicitSession(context.Background(), runSSHStub, sshlaunch.ExplicitSessionInput{
		RemoteCall:     rc,
		ZModemOverride: algebraic.Some(ov),
	}); !errors.Is(err, engine.ErrUnsupported) {
		t.Fatalf("RunSSH-only fallback with ZModemOverride expected ErrUnsupported, got %v", err)
	}

	// 4. Interactive fallback with CommandArgs without ExplicitSessionClient also fails closed.
	if _, err := sshlaunch.RunExplicitSession(context.Background(), interStub, sshlaunch.ExplicitSessionInput{
		RemoteCall:     rc,
		CommandArgs:    []string{"id"},
		ZModemOverride: algebraic.Some(ov),
	}); !errors.Is(err, engine.ErrUnsupported) {
		t.Fatalf("Interactive-only fallback with CommandArgs + ZModemOverride expected ErrUnsupported, got %v", err)
	}

	// 5. RunInteractiveTakeover forwards both None and Some(ov).
	takeoverStub := &stubExplicitAndInteractive{}
	if _, err := sshlaunch.RunInteractiveTakeover(context.Background(), takeoverStub, sshlaunch.InteractiveTakeoverInput{
		NodeID: "tui-default",
	}); err != nil {
		t.Fatalf("RunInteractiveTakeover(default): %v", err)
	}
	if takeoverStub.lastInteractive.ZModemOverride.IsSome() {
		t.Fatalf("RunInteractiveTakeover without override must pass None, got %v", takeoverStub.lastInteractive.ZModemOverride)
	}
	if _, err := sshlaunch.RunInteractiveTakeover(context.Background(), takeoverStub, sshlaunch.InteractiveTakeoverInput{
		NodeID:         "tui-override",
		ZModemOverride: algebraic.Some(ov),
	}); err != nil {
		t.Fatalf("RunInteractiveTakeover(override): %v", err)
	}
	gotTkOv, ok := takeoverStub.lastInteractive.ZModemOverride.Get()
	if !ok || !gotTkOv.Equal(ov) {
		t.Fatalf("RunInteractiveTakeover ZModemOverride mismatch: ok=%v got=%+v", ok, gotTkOv)
	}

	// 6. Invalid zero SessionOverride fails closed on both RunExplicitSession and RunInteractiveTakeover.
	badOv := algebraic.Some(algebraic.Zero[domzmodem.SessionOverride]())
	if _, err := sshlaunch.RunExplicitSession(context.Background(), explicitStub, sshlaunch.ExplicitSessionInput{
		RemoteCall:     rc,
		ZModemOverride: badOv,
	}); !errors.Is(err, domzmodem.ErrInvalidConfig) {
		t.Fatalf("RunExplicitSession with invalid ZModemOverride expected ErrInvalidConfig, got %v", err)
	}
	if _, err := sshlaunch.RunInteractiveTakeover(context.Background(), takeoverStub, sshlaunch.InteractiveTakeoverInput{
		NodeID:         "tui-bad",
		ZModemOverride: badOv,
	}); !errors.Is(err, domzmodem.ErrInvalidConfig) {
		t.Fatalf("RunInteractiveTakeover with invalid ZModemOverride expected ErrInvalidConfig, got %v", err)
	}
}

func TestRunExplicitSession_ThreadsUnboundedOutputAndExecutionOverrideFailClosed(t *testing.T) {
	rawProfile, err := execution.NewLaunchProfile(execution.LaunchProfileSpec{
		Dialect:     algebraic.Some(execution.DialectRaw),
		Interpreter: execution.InterpreterServer,
		Login:       execution.LoginModeInherit,
	})
	if err != nil {
		t.Fatalf("NewLaunchProfile(raw): %v", err)
	}
	rc := engine.RemoteCall{
		TargetInput: engine.TargetInput{
			TargetSpec: "prod",
			CLIOptions: option.UnsetOptionLayer(),
		},
	}

	// 1. ExplicitSessionClient receives UnboundedOutput and ExecutionOverride verbatim.
	explicitStub := &stubExplicitAndInteractive{}
	if _, err := sshlaunch.RunExplicitSession(context.Background(), explicitStub, sshlaunch.ExplicitSessionInput{
		RemoteCall:        rc,
		CommandArgs:       []string{"rsync --server . /tmp/dst"},
		RequestTTY:        engine.RequestTTYNo,
		UnboundedOutput:   true,
		ExecutionOverride: algebraic.Some(rawProfile),
	}); err != nil {
		t.Fatalf("RunExplicitSession(ExplicitSessionClient): %v", err)
	}
	if !explicitStub.lastExplicit.UnboundedOutput {
		t.Fatal("ExplicitSSHSessionRequest.UnboundedOutput expected true")
	}
	gotProf, ok := explicitStub.lastExplicit.ExecutionOverride.Get()
	if !ok || !gotProf.Equal(rawProfile) {
		t.Fatalf("ExplicitSSHSessionRequest.ExecutionOverride mismatch: ok=%v got=%+v want=%+v", ok, gotProf, rawProfile)
	}

	// 1b. Invalid zero ExecutionOverride fails closed immediately.
	if _, err := sshlaunch.RunExplicitSession(context.Background(), explicitStub, sshlaunch.ExplicitSessionInput{
		RemoteCall:        rc,
		CommandArgs:       []string{"id"},
		ExecutionOverride: algebraic.Some(algebraic.Zero[execution.LaunchProfile]()),
	}); !errors.Is(err, execution.ErrInvalidLaunchProfile) {
		t.Fatalf("invalid zero ExecutionOverride expected ErrInvalidLaunchProfile, got %v", err)
	}

	// 2. Non-ExplicitSessionClient runners must fail closed with ErrUnsupported (never silently fall back).
	failCases := []struct {
		name string
		in   sshlaunch.ExplicitSessionInput
	}{
		{
			name: "unbounded_exec",
			in: sshlaunch.ExplicitSessionInput{
				RemoteCall:      rc,
				CommandArgs:     []string{"id"},
				UnboundedOutput: true,
			},
		},
		{
			name: "unbounded_subsystem",
			in: sshlaunch.ExplicitSessionInput{
				RemoteCall:      rc,
				Subsystem:       "sftp",
				UnboundedOutput: true,
			},
		},
		{
			name: "exec_override_exec",
			in: sshlaunch.ExplicitSessionInput{
				RemoteCall:        rc,
				CommandArgs:       []string{"id"},
				ExecutionOverride: algebraic.Some(rawProfile),
			},
		},
		{
			name: "exec_override_subsystem",
			in: sshlaunch.ExplicitSessionInput{
				RemoteCall:        rc,
				Subsystem:         "sftp",
				ExecutionOverride: algebraic.Some(rawProfile),
			},
		},
		{
			name: "both_unbounded_and_override",
			in: sshlaunch.ExplicitSessionInput{
				RemoteCall:        rc,
				CommandArgs:       []string{"git-upload-pack '/repo.git'"},
				UnboundedOutput:   true,
				ExecutionOverride: algebraic.Some(rawProfile),
			},
		},
	}
	for _, tc := range failCases {
		t.Run(tc.name, func(t *testing.T) {
			runSSHStub := &stubRunSSHOnly{}
			if _, err := sshlaunch.RunExplicitSession(context.Background(), runSSHStub, tc.in); !errors.Is(err, engine.ErrUnsupported) {
				t.Fatalf("stubRunSSHOnly expected ErrUnsupported, got %v", err)
			}
			if runSSHStub.lastRunSSH.TargetSpec != "" || runSSHStub.lastSubsystem.Subsystem != "" {
				t.Fatalf("fallback runner must not be invoked: ssh=%+v sub=%+v", runSSHStub.lastRunSSH, runSSHStub.lastSubsystem)
			}

			interStub := &stubInteractiveOnly{}
			if _, err := sshlaunch.RunExplicitSession(context.Background(), interStub, tc.in); !errors.Is(err, engine.ErrUnsupported) {
				t.Fatalf("stubInteractiveOnly expected ErrUnsupported, got %v", err)
			}
			if interStub.lastInteractive.TargetSpec != "" {
				t.Fatalf("interactive fallback must not be invoked: %+v", interStub.lastInteractive)
			}
		})
	}
}
