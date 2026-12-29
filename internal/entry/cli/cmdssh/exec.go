package cmdssh

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/domain/execution"
	"github.com/wentf9/xops-cli/core/domain/inventory"
	"github.com/wentf9/xops-cli/core/domain/option"
	"github.com/wentf9/xops-cli/core/engine"
	"github.com/wentf9/xops-cli/core/events"
	"github.com/wentf9/xops-cli/internal/entry/cli/clikit"
	"github.com/wentf9/xops-cli/internal/entry/cli/clispec"
	"github.com/wentf9/xops-cli/internal/entry/cli/cmdssh/internal/sshfmt"
	"github.com/wentf9/xops-cli/internal/i18n"
)

func RunExec(ctx context.Context, rt *clikit.Runtime, args []string) int {
	parsed, err := parseExecArgs(args)
	if err != nil {
		return rt.Fail(clikit.ExitUsage, rt.EffectiveJSONForSpec(clispec.Exec(), args), err)
	}
	rt = rt.WithCommon(parsed.Common)
	if parsed.Common.ShowHelp {
		_, _ = io.WriteString(rt.Stdout, ExecHelpText(rt.Loc()))
		return clikit.ExitOK
	}
	jsonOut := rt.EffectiveJSONFromCommon(parsed.Common)
	if jsonOut && parsed.REPLMode {
		return rt.Fail(clikit.ExitUsage, true, i18n.EF(clikit.ErrUsage, i18n.KeyCLIExecREPLNoJSON))
	}
	if jsonOut && sshfmt.IsRequestTTYEnabled(parsed.RequestTTY) {
		return rt.Fail(clikit.ExitUsage, true, i18n.EF(clikit.ErrUsage, i18n.KeyCLIInteractiveNoJSON, i18n.Str("mode", "exec")))
	}
	if parsed.REPLMode {
		return runExecREPLMode(ctx, rt, parsed)
	}
	builtCmd, failCode, err := buildExecCommandPlan(ctx, rt, parsed, jsonOut)
	if err != nil {
		if !jsonOut && !parsed.IsBatch() && len(parsed.Targets) == 1 && !isExecModeSpecificErr(err) {
			if hint, hCode, matched := sshfmt.FormatExecHumanHint(rt.Loc(), parsed.Targets[0], execScriptModeFlag(parsed), parsed.Privilege.NonInteractive, nil, err); matched {
				rt.WriteErr(hint)
				return hCode
			}
		}
		return rt.Fail(failCode, jsonOut, err)
	}
	batchStdinData, stdinCode, stdinErr := readBatchBroadcastStdin(ctx, rt, parsed)
	if stdinErr != nil {
		return rt.Fail(stdinCode, jsonOut, stdinErr)
	}
	initOpts := rt.EffectiveInitOptionsFromCommon(parsed.Common)
	return rt.WithEngineDiagnostic(ctx, initOpts, parsed.Diag, clikit.ExitSSHError, jsonOut, func(scopedRT *clikit.Runtime, clients clikit.EngineClients) int {
		if parsed.IsBatch() {
			code, _ := runBatchExecWithStdin(ctx, scopedRT, clients, parsed, builtCmd, batchStdinData, jsonOut)
			return code
		}
		return runSingleExec(ctx, scopedRT, clients, parsed, builtCmd, jsonOut)
	})
}

func readBatchBroadcastStdin(ctx context.Context, rt *clikit.Runtime, parsed execArgs) ([]byte, int, error) {
	if !parsed.IsBatch() || !parsed.BroadcastStdin {
		return nil, clikit.ExitOK, nil
	}
	if code, err := checkBatchStdinContext(ctx); err != nil {
		return nil, code, err
	}
	data, readErr := clikit.ReadBounded(rt.Stdin, defaultMaxScriptBytes)
	if readErr != nil {
		if sshfmt.IsUserCanceledError(readErr) {
			return nil, sshfmt.ExitInterrupted, readErr
		}
		if ctx != nil && sshfmt.IsUserCanceledError(ctx.Err()) {
			return nil, sshfmt.ExitInterrupted, ctx.Err()
		}
		if errors.Is(readErr, clikit.ErrUsage) {
			return nil, clikit.ExitUsage, readErr
		}
		return nil, clikit.ExitGeneral, readErr
	}
	if code, err := checkBatchStdinContext(ctx); err != nil {
		return nil, code, err
	}
	return data, clikit.ExitOK, nil
}

func checkBatchStdinContext(ctx context.Context) (int, error) {
	if ctx == nil {
		return clikit.ExitOK, nil
	}
	cErr := ctx.Err()
	if cErr == nil {
		return clikit.ExitOK, nil
	}
	if sshfmt.IsUserCanceledError(cErr) {
		return sshfmt.ExitInterrupted, cErr
	}
	return clikit.ExitGeneral, cErr
}

type sshExecClient interface {
	Exec(ctx context.Context, req engine.ExecRequest) (execution.ExecutionOutcome, error)
	ExecPrivileged(ctx context.Context, req engine.PrivilegeExecRequest) (execution.ExecutionOutcome, error)
}

var _ sshExecClient = (*engine.SessionFacade)(nil)

type singleExecContext struct {
	streams  clikit.OperationStreamClient
	parsed   execArgs
	builtCmd builtExecCommand
	stdin    io.Reader
	stdout   io.Writer
	stderr   io.Writer
	flushOut func() error
	flushErr func() error
	outBuf   *bytes.Buffer
	errBuf   *bytes.Buffer
	jsonOut  bool
}

func runSingleExec(
	ctx context.Context,
	rt *clikit.Runtime,
	clients clikit.EngineClients,
	parsed execArgs,
	builtCmd builtExecCommand,
	jsonOut bool,
) int {
	code, _, _ := runSingleExecWithStdin(ctx, rt, clients, parsed, builtCmd, rt.Stdin, jsonOut)
	return code
}

func runSingleExecWithStdin(
	ctx context.Context,
	rt *clikit.Runtime,
	clients clikit.EngineClients,
	parsed execArgs,
	builtCmd builtExecCommand,
	stdin io.Reader,
	jsonOut bool,
) (int, execution.ExecutionOutcome, error) {
	client, err := clikit.RequireCap[sshExecClient](clients.Session, "SSHExecClient")
	if err != nil {
		return rt.Fail(clikit.ExitSSHError, jsonOut, err), nil, err
	}
	var outBuf, errBuf bytes.Buffer
	stdout, stderr, flushOut, flushErr := prepareExecOutputWriters(rt, parsed, jsonOut, &outBuf, &errBuf)
	if builtCmd.kind == execution.PlanKindScript {
		stdin = nil
	}
	ec := singleExecContext{
		streams:  clients.Streams,
		parsed:   parsed,
		builtCmd: builtCmd,
		stdin:    stdin,
		stdout:   stdout,
		stderr:   stderr,
		flushOut: flushOut,
		flushErr: flushErr,
		outBuf:   &outBuf,
		errBuf:   &errBuf,
		jsonOut:  jsonOut,
	}
	if parsed.Privilege.IsActive() {
		return runPrivilegedExec(ctx, rt, client, ec)
	}
	return runPlainSingleExec(ctx, rt, client, ec)
}

func prepareExecOutputWriters(
	rt *clikit.Runtime,
	parsed execArgs,
	jsonOut bool,
	outBuf, errBuf *bytes.Buffer,
) (stdout, stderr io.Writer, flushOut, flushErr func() error) {
	noop := func() error { return nil }
	if jsonOut {
		return outBuf, errBuf, noop, noop
	}
	if sshfmt.IsRequestTTYEnabled(parsed.RequestTTY) {
		return rt.Stdout, rt.Stderr, noop, noop
	}
	stdout, flushOut = parsed.Encoding.WrapWriter(rt.Stdout)
	stderr, flushErr = parsed.Encoding.WrapWriter(rt.Stderr)
	return stdout, stderr, wrapWithNewlineFlush(rt.Stdout, flushOut), wrapWithNewlineFlush(rt.Stderr, flushErr)
}

type newlineFlusher interface {
	flushNewline()
}

func wrapWithNewlineFlush(dst io.Writer, flush func() error) func() error {
	nf, ok := dst.(newlineFlusher)
	if !ok {
		return flush
	}
	return func() error {
		err := flush()
		nf.flushNewline()
		return err
	}
}

func runPlainSingleExec(
	ctx context.Context,
	rt *clikit.Runtime,
	client sshExecClient,
	ec singleExecContext,
) (int, execution.ExecutionOutcome, error) {
	remCall := clikit.RememberCallOptionsForRuntime(rt, ec.parsed.Remember)
	execReq := engine.ExecRequest{
		TargetSpec:                  ec.parsed.Targets[0],
		CLIOptions:                  ec.parsed.CLIOpts,
		AllowDNSResolve:             true,
		AllowAdHocRules:             true,
		ExecutionOverride:           ec.builtCmd.execOverride,
		Stdin:                       ec.stdin,
		Stdout:                      ec.stdout,
		Stderr:                      ec.stderr,
		RequestTTY:                  ec.parsed.RequestTTY,
		ExplicitForwardX11:          ec.parsed.CLIOpts.ForwardX11().OrElse(false),
		RememberMode:                remCall.Mode,
		RememberAllowNonInteractive: remCall.AllowNonInteractive,
		RememberAlias:               remCall.Alias,
	}
	if ec.builtCmd.intent.IsSome() {
		execReq.CommandIntent = ec.builtCmd.intent
	} else {
		execReq.CommandPlan = algebraic.Some(ec.builtCmd.plan)
	}
	var outcome execution.ExecutionOutcome
	trace, runErr := clikit.RunWithOperationStream(ctx, ec.streams, ec.jsonOut, func(runCtx context.Context, stream *events.OperationStream) error {
		execReq.OperationStream = stream
		var eErr error
		outcome, eErr = client.Exec(runCtx, execReq)
		return eErr
	})
	_ = ec.flushOut()
	_ = ec.flushErr()
	outText, errText := decodeExecJSONOutputs(ec.parsed.Encoding, ec.outBuf.Bytes(), ec.errBuf.Bytes(), ec.jsonOut)
	code := sshfmt.FinishExecOutcomeWithHintsAndTrace(rt, outcome, runErr, outText, errText, ec.jsonOut, ec.parsed.Targets[0], execScriptModeFlag(ec.parsed), ec.parsed.Privilege.NonInteractive, trace)
	return code, outcome, runErr
}

func runPrivilegedExec(
	ctx context.Context,
	rt *clikit.Runtime,
	client sshExecClient,
	ec singleExecContext,
) (int, execution.ExecutionOutcome, error) {
	priv := clikit.ToSessionPrivilegeFields(ec.parsed.Privilege)
	timeoutOpt := priv.Timeout
	if timeoutOpt.IsNone() {
		timeoutOpt = ec.parsed.Timeout
	}
	remCall := clikit.RememberCallOptionsForRuntime(rt, ec.parsed.Remember)
	req := engine.PrivilegeExecRequest{
		RemoteCall: engine.RemoteCall{
			TargetInput: engine.TargetInput{
				TargetSpec:      ec.parsed.Targets[0],
				CLIOptions:      ec.parsed.CLIOpts,
				AllowDNSResolve: true,
				AllowAdHocRules: true,
			},
			CallOptions: remCall.CallOptions(),
		},
		ExecutionOverride:       ec.builtCmd.execOverride,
		UseNodePrivilegeDefault: priv.UseNodeDefault,
		PasswordRef:             priv.PasswordRef,
		PromptMode:              priv.PromptMode,
		Stdin:                   ec.stdin,
		Stdout:                  ec.stdout,
		Stderr:                  ec.stderr,
		RequestTTY:              ec.parsed.RequestTTY,
	}
	escSpec := ec.parsed.CLIOpts.EscapeChar().OrElse(option.DefaultEscapeCharSpec())
	if esc, ok := ec.parsed.CLIOpts.EscapeChar().Get(); ok {
		req.EscapeChar = algebraic.Some(esc)
	}
	req.EscapeHelpText = sshfmt.RenderEscapeHelp(rt.Loc(), escSpec)
	if err := attachPrivilegeExecCommand(&req, ec.parsed, priv, ec.builtCmd, timeoutOpt); err != nil {
		planErr := i18n.WrapS(clikit.ErrUsage, err, i18n.KeyCLIExecPlanFailed)
		return rt.Fail(clikit.ExitUsage, ec.jsonOut, planErr), nil, planErr
	}
	var outcome execution.ExecutionOutcome
	trace, runErr := clikit.RunWithOperationStream(ctx, ec.streams, ec.jsonOut, func(runCtx context.Context, stream *events.OperationStream) error {
		req.OperationStream = stream
		var eErr error
		outcome, eErr = client.ExecPrivileged(runCtx, req)
		return eErr
	})
	_ = ec.flushOut()
	_ = ec.flushErr()
	outText, errText := decodeExecJSONOutputs(ec.parsed.Encoding, ec.outBuf.Bytes(), ec.errBuf.Bytes(), ec.jsonOut)
	code := sshfmt.FinishExecOutcomeWithHintsAndTrace(rt, outcome, runErr, outText, errText, ec.jsonOut, ec.parsed.Targets[0], execScriptModeFlag(ec.parsed), ec.parsed.Privilege.NonInteractive, trace)
	return code, outcome, runErr
}

func execScriptModeFlag(parsed execArgs) string {
	switch {
	case parsed.EditMode:
		return "--edit"
	case parsed.PromptMode:
		return "--prompt"
	case parsed.REPLMode:
		return "--repl"
	case parsed.HasShell:
		sh := strings.TrimSpace(parsed.ShellPath)
		if sh == "" {
			sh = "-"
		}
		return "--shell " + sh
	default:
		return "--shell -"
	}
}

func decodeExecJSONOutputs(enc engine.OutputEncoding, outRaw, errRaw []byte, jsonOut bool) (string, string) {
	if !jsonOut {
		return "", ""
	}
	return string(enc.DecodeBytes(outRaw)), string(enc.DecodeBytes(errRaw))
}

func attachPrivilegeExecCommand(
	req *engine.PrivilegeExecRequest,
	parsed execArgs,
	priv clikit.SessionPrivilegeFields,
	builtCmd builtExecCommand,
	timeoutOpt algebraic.Option[algebraic.Duration],
) error {
	if builtCmd.intent.IsSome() {
		polOpt := priv.Policy
		if parsed.Privilege.IsPlainShortcut() {
			pol, err := shortcutPrivilegePolicy(parsed.Privilege.Shortcut)
			if err != nil {
				return err
			}
			polOpt = algebraic.Some(pol)
		}
		req.Policy, req.CommandIntent, req.TargetUser, req.Timeout = polOpt, builtCmd.intent, priv.TargetUser, timeoutOpt
		return nil
	}
	if parsed.Privilege.IsPlainShortcut() {
		privReq, err := engine.NewPrivilegeRequest(engine.PrivilegeRequestSpec{
			Method: parsed.Privilege.Shortcut, TargetUser: priv.TargetUser, Command: builtCmd.plan, Timeout: timeoutOpt,
		})
		if err != nil {
			return err
		}
		req.Privilege = privReq
		return nil
	}
	req.Policy, req.Command, req.TargetUser, req.Timeout = priv.Policy, algebraic.Some(builtCmd.plan), priv.TargetUser, timeoutOpt
	return nil
}

func shortcutPrivilegePolicy(m engine.PrivilegeMethod) (inventory.PrivilegePolicy, error) {
	var kind inventory.PrivilegePolicyKind
	switch m {
	case engine.PrivilegeMethodSudo:
		kind = inventory.PrivilegePolicySudo
	case engine.PrivilegeMethodSu:
		kind = inventory.PrivilegePolicySu
	case engine.PrivilegeMethodDoas:
		kind = inventory.PrivilegePolicyDoas
	default:
		kind = inventory.PrivilegePolicyInvalid
	}
	return inventory.NewPrivilegePolicy(inventory.PrivilegePolicySpec{Method: kind})
}
