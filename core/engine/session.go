package engine

import (
	"context"
	"io"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/domain/execution"
	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/domain/inventory"
	"github.com/wentf9/xops-cli/core/domain/option"
	"github.com/wentf9/xops-cli/core/domain/plan"
	"github.com/wentf9/xops-cli/core/domain/security"
	"github.com/wentf9/xops-cli/core/engine/internal/assembly"
	"github.com/wentf9/xops-cli/core/engine/internal/engineutil"
	ucsess "github.com/wentf9/xops-cli/core/internal/usecase/session"
	"github.com/wentf9/xops-cli/core/ports"
)

func (f *SessionFacade) CanSuspendProcessGroup() (security.Verdict, error) {
	e := f.engine()
	if e == nil || !e.initialized {
		return security.VerdictDeny, ErrEngineNotInitialized
	}
	if e.IsClosed() {
		return security.VerdictDeny, ErrEngineClosed
	}
	return mapRes(e.session.CanSuspendProcessGroup())
}

func (f *SessionFacade) ResolveExecutionProfile(spec ExecutionInheritanceSpec) (execution.LaunchProfile, error) {
	e := f.engine()
	if err := e.checkReadyForChild(); err != nil {
		return algebraic.Zero[execution.LaunchProfile](), err
	}
	return mapRes(e.session.ResolveExecutionProfile(spec))
}

func buildSessionPrivilegeExecRequest(resolved ResolvedTarget, ttyMode ucsess.RequestTTYMode, req PrivilegeExecRequest) ucsess.PrivilegeExecRequest {
	policy, nodeExec := req.Policy, req.NodeExecution
	if req.UseNodePrivilegeDefault {
		policy = inventory.ResolveNodeOrAutoPrivilegePolicy(policy, true, resolved.Privilege())
	} else if !req.Privilege.IsValid() && policy.IsNone() {
		policy = resolved.Privilege()
	}
	passRef := ports.ResolveEffectivePrivilegePasswordRef(req.PasswordRef, req.PromptMode, resolved.PrivilegePasswordRef())
	if nodeExec.IsNone() {
		nodeExec = resolved.NodeExecution()
	}
	escChar, escHelp := resolveSessionEscapeChar(resolved, req.EscapeChar, req.EscapeHelpText)
	return ucsess.PrivilegeExecRequest{
		Plan: resolved.Plan(), Privilege: req.Privilege, Policy: policy, Command: req.Command, CommandIntent: req.CommandIntent,
		WorkDir: req.WorkDir, TargetUser: req.TargetUser, Timeout: req.Timeout, NodeExecution: nodeExec, ExecutionOverride: req.ExecutionOverride,
		NodeID: resolved.NodeID(), Term: req.Term, PasswordRef: passRef, PromptMode: req.PromptMode,
		Paths: req.Paths, RecursivePaths: req.RecursivePaths, Stdin: req.Stdin, Stdout: req.Stdout, Stderr: req.Stderr,
		RequestTTY: ttyMode, EscapeChar: escChar, EscapeHelpText: escHelp,
		ZModemOverride: req.ZModemOverride,
		Risk:           req.Risk, Approver: req.Approver, OperationStream: req.OperationStream,
	}
}

// 与零隐式提权的 Exec 不同，ExecPrivileged 在未指定 Method 时回退节点提权策略，且 sudo/doas 无独立口令时回退登录密码引用。
func (f *SessionFacade) ExecPrivileged(ctx context.Context, req PrivilegeExecRequest) (execution.ExecutionOutcome, error) {
	e := f.engine()
	var out execution.ExecutionOutcome
	err := runOpStreamErr(e, ctx, req.OperationStream, func(c context.Context) (err error) {
		ttyMode, err := engineutil.RequestTTYToSession(req.RequestTTY)
		if err != nil {
			out = notStartedOutcome(execution.StartPhaseValidate, "invalid_request_tty", err)
			return err
		}
		resolved, err := e.resolveTargetInput(c, req.TargetInput)
		if err != nil {
			err = mapEngineError(err)
			out = notStartedOutcome(execution.StartPhaseValidate, "resolve_target_failed", err)
			return err
		}
		effPrivPassRef := engineutil.ResolvePrivilegeExecUnlockRef(resolved, req.Policy, req.UseNodePrivilegeDefault, req.Privilege, req.PasswordRef, req.PromptMode)
		if uErr := e.ensureTargetVaultsUnlockedInteractive(c, resolved, false, req.Approver, effPrivPassRef); uErr != nil {
			uErr = mapEngineError(uErr)
			out = notStartedOutcome(execution.StartPhaseValidate, "vault_unlock_failed", uErr)
			return uErr
		}
		remCtx, remFinish, remErr := e.remember.BeginOp(c, assembly.RememberOpSpec{
			Resolved: resolved, CLIOptions: req.CLIOptions, ModeOverride: req.RememberMode,
			AllowNonInteractive: req.RememberAllowNonInteractive,
			Alias:               req.RememberAlias, Approver: req.Approver, Stream: req.OperationStream,
		})
		if remErr != nil {
			out = notStartedOutcome(execution.StartPhaseValidate, "invalid_remember_options", remErr)
			return remErr
		}
		defer func() { remFinish(err == nil) }()
		out, err = e.session.ExecPrivileged(remCtx, buildSessionPrivilegeExecRequest(resolved, ttyMode, req))
		return err
	})
	return out, err
}

func (f *SessionFacade) ExecPrivilegedWithSpill(ctx context.Context, req PrivilegeExecRequest, spill RemoteSpillSpec) (ExecSpillResult, error) {
	e := f.engine()
	var out ExecSpillResult
	err := runOpStreamErr(e, ctx, req.OperationStream, func(c context.Context) (err error) {
		ttyMode, err := engineutil.RequestTTYToSession(req.RequestTTY)
		if err != nil {
			out = ExecSpillResult{Outcome: notStartedOutcome(execution.StartPhaseValidate, "invalid_request_tty", err)}
			return err
		}
		resolved, err := e.resolveTargetInput(c, req.TargetInput)
		if err != nil {
			err = mapEngineError(err)
			out = ExecSpillResult{Outcome: notStartedOutcome(execution.StartPhaseValidate, "resolve_target_failed", err)}
			return err
		}
		effPrivPassRef := engineutil.ResolvePrivilegeExecUnlockRef(resolved, req.Policy, req.UseNodePrivilegeDefault, req.Privilege, req.PasswordRef, req.PromptMode)
		if uErr := e.ensureTargetVaultsUnlockedInteractive(c, resolved, false, req.Approver, effPrivPassRef); uErr != nil {
			uErr = mapEngineError(uErr)
			out = ExecSpillResult{Outcome: notStartedOutcome(execution.StartPhaseValidate, "vault_unlock_failed", uErr)}
			return uErr
		}
		remCtx, remFinish, remErr := e.remember.BeginOp(c, assembly.RememberOpSpec{
			Resolved: resolved, CLIOptions: req.CLIOptions, ModeOverride: req.RememberMode,
			AllowNonInteractive: req.RememberAllowNonInteractive,
			Alias:               req.RememberAlias, Approver: req.Approver, Stream: req.OperationStream,
		})
		if remErr != nil {
			out = ExecSpillResult{Outcome: notStartedOutcome(execution.StartPhaseValidate, "invalid_remember_options", remErr)}
			return remErr
		}
		defer func() { remFinish(err == nil) }()
		out, err = e.session.ExecPrivilegedWithSpill(remCtx, buildSessionPrivilegeExecRequest(resolved, ttyMode, req), spill)
		return err
	})
	return out, err
}

func (f *SessionFacade) ProbePrivilegeMethod(ctx context.Context, req ProbeShellRequest) (PrivilegeMethod, error) {
	e := f.engine()
	var out PrivilegeMethod
	err := runTargetOpErr(e, ctx, req.RemoteCall, func(c context.Context, r ResolvedTarget) error {
		var rErr error
		out, rErr = e.session.ProbePrivilegeMethod(c, ucsess.ProbeShellRequest{
			Plan: r.Plan(), NodeID: r.NodeID(), Timeout: req.Timeout,
			Risk: req.Risk, Approver: req.Approver, OperationStream: req.OperationStream,
		})
		return rErr
	})
	return out, err
}

func (f *SessionFacade) ProbeShell(ctx context.Context, req ProbeShellRequest) (ShellProbeResult, error) {
	e := f.engine()
	var out ShellProbeResult
	err := runTargetOpErr(e, ctx, req.RemoteCall, func(c context.Context, r ResolvedTarget) error {
		var rErr error
		out, rErr = e.session.ProbeShell(c, ucsess.ProbeShellRequest{
			Plan:            r.Plan(),
			NodeID:          r.NodeID(),
			Timeout:         req.Timeout,
			Risk:            req.Risk,
			Approver:        req.Approver,
			OperationStream: req.OperationStream,
		})
		return rErr
	})
	return out, err
}

func (f *SessionFacade) OpenPTY(ctx context.Context, req OpenPTYRequest) (plan.ManagedHandle[plan.KindPTY], error) {
	e := f.engine()
	var out plan.ManagedHandle[plan.KindPTY]
	err := runTargetOpErr(e, ctx, req.RemoteCall, func(c context.Context, r ResolvedTarget) error {
		var rErr error
		out, rErr = e.session.OpenPTY(c, ucsess.OpenPTYRequest{
			Plan:            r.Plan(),
			NodeID:          r.NodeID(),
			Term:            req.Term,
			Size:            req.Size,
			MaxBufferBytes:  req.MaxBufferBytes,
			Risk:            req.Risk,
			Approver:        req.Approver,
			OperationStream: req.OperationStream,
		})
		return rErr
	})
	return out, err
}

func (f *SessionFacade) ReadPTY(ctx context.Context, req PTYReadRequest) (PTYReadResult, error) {
	e := f.engine()
	var out PTYReadResult
	err := runOpErr(e, ctx, func(c context.Context) error {
		var rErr error
		out, rErr = e.session.ReadPTY(c, req)
		return rErr
	})
	return out, err
}

func (f *SessionFacade) WritePTY(ctx context.Context, handle plan.ManagedHandle[plan.KindPTY], data []byte) (int, error) {
	e := f.engine()
	var out int
	err := runOpErr(e, ctx, func(c context.Context) error {
		var rErr error
		out, rErr = e.session.WritePTY(c, handle, data)
		return rErr
	})
	return out, err
}

func (f *SessionFacade) ResizePTY(ctx context.Context, handle plan.ManagedHandle[plan.KindPTY], size TerminalSize) error {
	e := f.engine()
	return runOpErr(e, ctx, func(c context.Context) error { return e.session.ResizePTY(c, handle, size) })
}

func (f *SessionFacade) SignalPTY(ctx context.Context, handle plan.ManagedHandle[plan.KindPTY], sig string) error {
	e := f.engine()
	return runOpErr(e, ctx, func(c context.Context) error { return e.session.SignalPTY(c, handle, sig) })
}

func (f *SessionFacade) InspectPTY(ctx context.Context, handle plan.ManagedHandle[plan.KindPTY]) (PTYStatus, error) {
	e := f.engine()
	var out PTYStatus
	err := runOpErr(e, ctx, func(c context.Context) error {
		var rErr error
		out, rErr = e.session.InspectPTY(c, handle)
		return rErr
	})
	return out, err
}

func (f *SessionFacade) ClosePTY(ctx context.Context, handle plan.ManagedHandle[plan.KindPTY]) error {
	e := f.engine()
	return runOpErr(e, ctx, func(c context.Context) error { return e.session.ClosePTY(c, handle) })
}

func (f *SessionFacade) StartForward(ctx context.Context, req StartForwardRequest) (ForwardInfo, error) {
	e := f.engine()
	var out ForwardInfo
	err := runTargetOpErr(e, ctx, req.RemoteCall, func(c context.Context, r ResolvedTarget) error {
		var rErr error
		out, rErr = e.session.StartForward(c, ucsess.StartForwardRequest{
			Plan: r.Plan(), Spec: req.Spec, BindOptions: req.BindOptions,
			NodeID: r.NodeID(), Risk: req.Risk, Approver: req.Approver, OperationStream: req.OperationStream,
		})
		return rErr
	})
	return out, err
}

// 须显式置 ExplicitCLI=true；硬错误或 ExitOnForwardFailure==true 时原子回滚，否则运行期绑定失败记录于 Failed()。
func (f *SessionFacade) ActivateSSHPolicyForwards(ctx context.Context, req ActivateSSHForwardsRequest) (SSHForwardsActivationResult, error) {
	e := f.engine()
	var out SSHForwardsActivationResult
	err := runOpStreamErr(e, ctx, req.OperationStream, func(c context.Context) (err error) {
		if !req.ExplicitCLI {
			return domi18n.EF(
				ErrInvalidRequest,
				domi18n.KeyCommonStateForbidden,
				domi18n.Str("action", "activate_policy_forwards"),
				domi18n.Str("state", "non_cli_path"),
			)
		}
		resolved, err := e.resolveTargetInput(c, req.TargetInput)
		if err != nil {
			return err
		}
		pol := req.Policy.OrElse(resolved.Policy())
		if !pol.BatchMode() {
			if uErr := e.ensureTargetVaultsUnlockedInteractive(c, resolved, false, req.Approver); uErr != nil {
				return uErr
			}
		}
		remCtx, remFinish, remErr := e.remember.BeginOp(c, assembly.RememberOpSpec{
			Resolved: resolved, CLIOptions: req.CLIOptions, ModeOverride: req.RememberMode,
			AllowNonInteractive: req.RememberAllowNonInteractive,
			Alias:               req.RememberAlias, Approver: req.Approver, Stream: req.OperationStream,
		})
		if remErr != nil {
			return remErr
		}
		defer func() { remFinish(err == nil) }()
		out, err = e.session.ActivateSSHPolicyForwards(remCtx, ucsess.ActivateSSHForwardsRequest{
			ExplicitCLI: req.ExplicitCLI, Plan: resolved.Plan(), Policy: pol,
			NodeID: resolved.NodeID(), Risk: req.Risk, Approver: req.Approver,
		})
		return err
	})
	return out, err
}

func (f *SessionFacade) InspectForward(ctx context.Context, handle plan.ManagedHandle[plan.KindTunnel]) (ForwardStatus, error) {
	e := f.engine()
	var out ForwardStatus
	err := runOpErr(e, ctx, func(c context.Context) error {
		var rErr error
		out, rErr = e.session.InspectForward(c, handle)
		return rErr
	})
	return out, err
}

func (f *SessionFacade) StopForward(ctx context.Context, handle plan.ManagedHandle[plan.KindTunnel]) error {
	e := f.engine()
	return runOpErr(e, ctx, func(c context.Context) error { return e.session.StopForward(c, handle) })
}

func (f *SessionFacade) StartControlMaster(ctx context.Context, req ControlMasterRequest) (ControlMasterInfo, error) {
	e := f.engine()
	rc := req.RemoteCall
	rc.CLIOptions = engineutil.MirrorForwardAgentIntoCLI(!rc.Target.IsZero(), rc.CLIOptions, req.ForwardAgent)
	rc.CLIOptions = engineutil.MirrorForwardX11IntoCLI(
		!rc.Target.IsZero(), rc.CLIOptions, req.ForwardX11, req.ForwardX11Trusted,
		algebraic.None[algebraic.Duration](), algebraic.None[option.XAuthLocationSpec](),
	)
	var out ControlMasterInfo
	err := runTargetOpErr(e, ctx, rc, func(c context.Context, r ResolvedTarget) error {
		polOpt := req.Policy
		if polOpt.IsNone() {
			polOpt = algebraic.Some(r.Policy())
		}
		info, rErr := e.session.StartControlMaster(c, ucsess.ControlMasterRequest{
			Plan: r.Plan(), NodeID: r.NodeID(), Policy: polOpt,
			ForwardAgent: req.ForwardAgent, IdentityAgent: req.IdentityAgent, ExplicitForwardAgent: req.ExplicitForwardAgent,
			ForwardX11: req.ForwardX11, ForwardX11Trusted: req.ForwardX11Trusted, ExplicitForwardX11: req.ExplicitForwardX11,
			ForwardBindOptions: req.ForwardBindOptions,
			Risk:               req.Risk, Approver: req.Approver, OperationStream: req.OperationStream,
		})
		if rErr == nil && !info.ReusedExisting() {
			if h, ok := info.Handle().Get(); ok && h.IsValid() {
				e.muxActivity.Register(info.SocketPath().String(), h, info.Done())
			}
		}
		out = info
		return rErr
	})
	return out, err
}

func (f *SessionFacade) InspectControlMaster(ctx context.Context, handle plan.ManagedHandle[plan.KindMux]) (ControlMasterStatus, error) {
	e := f.engine()
	var out ControlMasterStatus
	err := runOpErr(e, ctx, func(c context.Context) error {
		var rErr error
		out, rErr = e.session.InspectControlMaster(c, handle)
		return rErr
	})
	return out, err
}

func (f *SessionFacade) TouchControlMaster(ctx context.Context, handle plan.ManagedHandle[plan.KindMux]) error {
	e := f.engine()
	return runOpErr(e, ctx, func(c context.Context) error { return e.session.TouchControlMaster(c, handle) })
}

func (f *SessionFacade) StopControlMaster(ctx context.Context, handle plan.ManagedHandle[plan.KindMux]) error {
	e := f.engine()
	if e != nil && e.initialized && e.muxActivity != nil {
		e.muxActivity.UnregisterHandle(handle)
	}
	return runOpErr(e, ctx, func(c context.Context) error { return e.session.StopControlMaster(c, handle) })
}

func (f *SessionFacade) ProbeMux(ctx context.Context, req MuxControlRequest) (MuxControlResponse, error) {
	e := f.engine()
	var out MuxControlResponse
	err := runMuxTargetOpErr(e, ctx, req.RemoteCall, func(c context.Context, r ResolvedTarget) error {
		var rErr error
		out, rErr = e.session.ProbeMux(c, toMuxReq(r, req))
		return rErr
	})
	return out, err
}

func (f *SessionFacade) QueryMuxConnInfo(ctx context.Context, req MuxControlRequest) (MuxConnInfo, error) {
	e := f.engine()
	var out MuxConnInfo
	err := runMuxTargetOpErr(e, ctx, req.RemoteCall, func(c context.Context, r ResolvedTarget) error {
		var rErr error
		out, rErr = e.session.QueryMuxConnInfo(c, toMuxReq(r, req))
		return rErr
	})
	return out, err
}

func (f *SessionFacade) QueryMuxChannels(ctx context.Context, req MuxControlRequest) (ActiveChannelSnapshot, error) {
	e := f.engine()
	var out ActiveChannelSnapshot
	err := runMuxTargetOpErr(e, ctx, req.RemoteCall, func(c context.Context, r ResolvedTarget) error {
		var rErr error
		out, rErr = e.session.QueryMuxChannels(c, toMuxReq(r, req))
		return rErr
	})
	return out, err
}

func (f *SessionFacade) ControlMux(ctx context.Context, req MuxControlRequest) (MuxControlResponse, error) {
	e := f.engine()
	var out MuxControlResponse
	err := runMuxTargetOpErr(e, ctx, req.RemoteCall, func(c context.Context, r ResolvedTarget) error {
		var rErr error
		out, rErr = e.session.ControlMux(c, ucsess.MuxControlRequest{
			Target: toMuxReq(r, req), Action: req.Action, Forward: req.Forward,
			Forwards: req.Forwards, ExitOnForwardFailure: req.ExitOnForwardFailure,
		})
		return rErr
	})
	return out, err
}

func (f *SessionFacade) RunMuxProxy(ctx context.Context, req MuxControlRequest, stdin io.ReadCloser, stdout io.Writer) error {
	e := f.engine()
	return runMuxTargetOpErr(e, ctx, req.RemoteCall, func(c context.Context, r ResolvedTarget) error {
		return e.session.RunMuxProxy(c, toMuxReq(r, req), stdin, stdout)
	})
}

func toMuxReq(r ResolvedTarget, req MuxControlRequest) ucsess.MuxRequest {
	return ucsess.MuxRequest{Plan: r.Plan(), NodeID: r.NodeID(), SocketPath: req.SocketPath, Risk: req.Risk, Approver: req.Approver, OperationStream: req.OperationStream}
}
