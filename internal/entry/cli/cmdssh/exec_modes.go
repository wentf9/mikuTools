package cmdssh

import (
	"context"
	"errors"
	"io"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/wentf9/xops-cli/core/domain/execution"
	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/domain/inventory"
	"github.com/wentf9/xops-cli/core/engine"
	"github.com/wentf9/xops-cli/internal/entry/cli/clikit"
	"github.com/wentf9/xops-cli/internal/entry/cli/cmdssh/internal/sshfmt"
	"github.com/wentf9/xops-cli/internal/entry/execrepl"
	"github.com/wentf9/xops-cli/internal/i18n"
)

func buildExecEditPlan(
	ctx context.Context,
	rt *clikit.Runtime,
	parsed execArgs,
) (res builtExecCommand, failCode int, err error) {
	if preErr := validateScriptModePreLaunch(parsed); preErr != nil {
		return res, clikit.ExitUsage, preErr
	}
	if rt.Hooks.EditExecScript == nil {
		return res, clikit.ExitGeneral, i18n.EF(clikit.ErrNotConfigured, i18n.KeyCLIHookNotConfigured, i18n.Str("hook", "EditExecScript"))
	}
	targetsDesc := formatExecTargetsDesc(parsed)
	script, ok, editErr := invokeExecEditor(ctx, rt, targetsDesc, "")
	if editErr != nil {
		return res, classifyExecEditErrorCode(editErr), editErr
	}
	if !ok {
		return res, sshfmt.ExitInterrupted, i18n.EF(engine.ErrInteractionCanceled, i18n.KeyCLIExecEditCanceled)
	}
	cp, ov, code, sErr := buildExecScriptPlanFromText(parsed, script)
	return builtExecCommand{plan: cp, execOverride: ov, kind: cp.Kind()}, code, sErr
}

func invokeExecEditor(
	ctx context.Context,
	rt *clikit.Runtime,
	targetsDesc, initialDraft string,
) (script string, ok bool, err error) {
	hintText := rt.Loc().T(i18n.KeyCLIExecEditTemplateHint, i18n.BoundStr("targets", targetsDesc))
	tmpl := execrepl.BuildEditTemplate(initialDraft, strings.Split(hintText, "\n"))
	raw, editErr := rt.Hooks.EditExecScript(ctx, clikit.ExecEditRequest{
		Template: tmpl,
		MaxBytes: defaultMaxScriptBytes,
		Stdin:    rt.Stdin,
		Stdout:   rt.Stdout,
		Stderr:   rt.Stderr,
	})
	if editErr != nil {
		return "", false, mapExecEditError(ctx, editErr)
	}
	script, ok = execrepl.ExtractEditedScript(string(raw))
	if int64(len(script)) > defaultMaxScriptBytes {
		return "", false, i18n.EF(engine.ErrLimitExceeded, i18n.KeyCLIExecEditTooLarge, i18n.Int64("max", defaultMaxScriptBytes))
	}
	return script, ok, nil
}

func mapExecEditError(ctx context.Context, err error) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	if isLimitExceededErr(err) {
		return i18n.EF(engine.ErrLimitExceeded, i18n.KeyCLIExecEditTooLarge, i18n.Int64("max", defaultMaxScriptBytes))
	}
	if isInteractionUnavailableErr(err) {
		return i18n.EF(engine.ErrInteractionUnavailable, i18n.KeyCLIExecEditNonTTY)
	}
	if isInteractionCanceledErr(err) {
		return i18n.EF(engine.ErrInteractionCanceled, i18n.KeyCLIExecEditCanceled)
	}
	if isNotFoundErr(err) {
		return i18n.WrapS(clikit.ErrNotConfigured, err, i18n.KeyCLIExecEditNoEditor)
	}
	return i18n.Wrap(err, i18n.KeyCLIExecEditFailed)
}

func classifyExecEditErrorCode(err error) int {
	if isInteractionUnavailableErr(err) {
		return clikit.ExitUsage
	}
	if isInteractionCanceledErr(err) {
		return sshfmt.ExitInterrupted
	}
	return clikit.ExitGeneral
}

func buildExecPromptPlan(
	ctx context.Context,
	rt *clikit.Runtime,
	parsed execArgs,
	jsonOut bool,
) (res builtExecCommand, failCode int, err error) {
	if preErr := validateScriptModePreLaunch(parsed); preErr != nil {
		return res, clikit.ExitUsage, preErr
	}
	if !rt.IsStdinTTY() {
		return res, clikit.ExitUsage, i18n.EF(engine.ErrInteractionUnavailable, i18n.KeyCLIExecPromptNonTTY)
	}
	targetsDesc := formatExecTargetsDesc(parsed)
	req := clikit.ExecPromptRequest{
		Banner:     rt.Loc().T(i18n.KeyCLIExecPromptBanner, i18n.BoundStr("targets", targetsDesc)),
		LinePrompt: "> ",
		MaxBytes:   defaultMaxScriptBytes,
		Stdin:      rt.Stdin,
		PromptOut:  rt.Stderr,
		Style:      rt.StderrStyle(jsonOut),
		Localizer:  rt.Loc(),
	}
	script, canceled, readErr := readExecPromptInput(ctx, rt, req)
	if readErr != nil {
		return res, classifyExecPromptErrorCode(readErr), mapExecPromptError(readErr)
	}
	if canceled {
		return res, sshfmt.ExitInterrupted, i18n.EF(engine.ErrInteractionCanceled, i18n.KeyCLIExecPromptCanceled)
	}
	if strings.TrimSpace(script) == "" {
		return res, clikit.ExitUsage, i18n.EF(clikit.ErrUsage, i18n.KeyCLIExecPromptEmpty)
	}
	cp, ov, code, sErr := buildExecScriptPlanFromText(parsed, script)
	return builtExecCommand{plan: cp, execOverride: ov, kind: cp.Kind()}, code, sErr
}

func readExecPromptInput(
	ctx context.Context,
	rt *clikit.Runtime,
	req clikit.ExecPromptRequest,
) (script string, canceled bool, err error) {
	if rt.Hooks.ReadExecPrompt != nil {
		return rt.Hooks.ReadExecPrompt(ctx, req)
	}
	return execrepl.ReadPromptScript(ctx, execrepl.PromptConfig{
		Stdin:      req.Stdin,
		PromptOut:  req.PromptOut,
		Style:      req.Style,
		Localizer:  req.Localizer,
		Banner:     req.Banner,
		LinePrompt: req.LinePrompt,
		MaxBytes:   int(req.MaxBytes),
	})
}

func mapExecPromptError(err error) error {
	if isInteractionUnavailableErr(err) {
		return i18n.EF(engine.ErrInteractionUnavailable, i18n.KeyCLIExecPromptNonTTY)
	}
	if isInteractionCanceledErr(err) {
		return i18n.EF(engine.ErrInteractionCanceled, i18n.KeyCLIExecPromptCanceled)
	}
	if isLimitExceededErr(err) && !errors.Is(err, engine.ErrLimitExceeded) {
		return i18n.EF(engine.ErrLimitExceeded, i18n.KeyCLIInputTooLarge, i18n.Int64("max", defaultMaxScriptBytes))
	}
	return err
}

func classifyExecPromptErrorCode(err error) int {
	if isInteractionUnavailableErr(err) || errors.Is(err, clikit.ErrUsage) {
		return clikit.ExitUsage
	}
	if isInteractionCanceledErr(err) {
		return sshfmt.ExitInterrupted
	}
	return clikit.ExitGeneral
}

func runExecREPLMode(ctx context.Context, rt *clikit.Runtime, parsed execArgs) int {
	if err := validateREPLModePreLaunch(parsed); err != nil {
		return rt.Fail(clikit.ExitUsage, false, err)
	}
	if rt.Hooks.RunExecREPL == nil && rt.IsStdinTTY() {
		return rt.Fail(clikit.ExitGeneral, false, i18n.EF(clikit.ErrNotConfigured, i18n.KeyCLIHookNotConfigured, i18n.Str("hook", "RunExecREPL")))
	}
	initOpts := rt.EffectiveInitOptionsFromCommon(parsed.Common)
	return rt.WithEngineDiagnostic(ctx, initOpts, parsed.Diag, clikit.ExitSSHError, false, func(scopedRT *clikit.Runtime, clients clikit.EngineClients) int {
		return runExecREPLWithClients(ctx, scopedRT, clients, parsed)
	})
}

func validateREPLModePreLaunch(parsed execArgs) error {
	if _, err := clikit.BuildOptionalLaunchProfile(parsed.Dialect, parsed.Interpreter, parsed.LoginMode); err != nil {
		return err
	}
	if _, cmdErr := buildREPLCommandSubmission(parsed, ":"); cmdErr != nil {
		if scriptErr := validateScriptModePreLaunch(parsed); scriptErr != nil {
			return cmdErr
		}
	}
	return nil
}

func requireExecREPLClients(clients clikit.EngineClients, isBatch bool) (int, error) {
	if isBatch {
		if _, err := clikit.RequireCap[batchExecClient](clients.Automation, "AutomationClient"); err != nil {
			return clikit.ExitGeneral, err
		}
		return clikit.ExitOK, nil
	}
	if _, err := clikit.RequireCap[sshExecClient](clients.Session, "SSHExecClient"); err != nil {
		return clikit.ExitSSHError, err
	}
	return clikit.ExitOK, nil
}

func runExecREPLWithClients(
	ctx context.Context,
	scopedRT *clikit.Runtime,
	clients clikit.EngineClients,
	parsed execArgs,
) int {
	if failCode, err := requireExecREPLClients(clients, parsed.IsBatch()); err != nil {
		return scopedRT.Fail(failCode, false, err)
	}
	loc := scopedRT.Loc()
	targetsDesc := formatExecTargetsDesc(parsed)
	nonTTY := !scopedRT.IsStdinTTY()
	var nonTTYFailCode atomic.Int32
	var ctxErrReported atomic.Bool

	var editFn execrepl.EditFunc
	if !nonTTY && scopedRT.Hooks.EditExecScript != nil {
		editFn = func(editCtx context.Context, initialDraft string) (string, bool, error) {
			return invokeExecEditor(editCtx, scopedRT, targetsDesc, initialDraft)
		}
	}

	req := clikit.ExecREPLRequest{
		TargetLabel:      formatExecTargetLabel(loc, parsed),
		TargetsSummary:   loc.T(i18n.KeyCLIExecREPLTargets, i18n.BoundStr("targets", targetsDesc)),
		IsBatch:          parsed.IsBatch(),
		Privileged:       parsed.Privilege.IsActive(),
		StreamEnabled:    parsed.Stream,
		NoHistory:        parsed.NoHistory,
		BatchStopOnError: nonTTY,
		MaxBytes:         defaultMaxScriptBytes,
		Localizer:        loc,
		StdoutStyle:      scopedRT.StdoutStyle(false),
		StderrStyle:      scopedRT.StderrStyle(false),
		Messages:         buildExecREPLMessages(loc, targetsDesc),
		EditScript:       editFn,
		Execute:          newExecREPLExecuteFunc(scopedRT, clients, parsed, nonTTY, &nonTTYFailCode, &ctxErrReported),
		Stdin:            scopedRT.Stdin,
		Stdout:           scopedRT.Stdout,
		Stderr:           scopedRT.Stderr,
	}
	return finishExecREPLRun(ctx, scopedRT, invokeExecREPL(ctx, scopedRT, req), nonTTY, &nonTTYFailCode, &ctxErrReported)
}

func newExecREPLExecuteFunc(
	scopedRT *clikit.Runtime,
	clients clikit.EngineClients,
	parsed execArgs,
	nonTTY bool,
	nonTTYFailCode *atomic.Int32,
	ctxErrReported *atomic.Bool,
) execrepl.ExecuteFunc {
	return func(execCtx context.Context, sub execrepl.Submission) error {
		subArgs := parsed
		if streamVal, ok := sub.StreamOverride.Get(); ok {
			subArgs.Stream = streamVal
		}
		builtCmd, bErr := buildREPLSubmissionCommand(subArgs, sub)
		if bErr != nil {
			recordNonTTYREPLFailure(nonTTY, nonTTYFailCode, clikit.ExitUsage)
			return bErr
		}
		if subArgs.IsBatch() {
			code, runErr := runBatchExecWithStdin(execCtx, scopedRT, clients, subArgs, builtCmd, nil, false)
			scopedRT.FlushDiagnostics()
			recordNonTTYREPLFailure(nonTTY, nonTTYFailCode, code)
			return finalizeREPLExecErr(execCtx.Err(), runErr, ctxErrReported)
		}
		code, runErr := runSingleREPLExec(execCtx, scopedRT, clients, subArgs, builtCmd, ctxErrReported)
		recordNonTTYREPLFailure(nonTTY, nonTTYFailCode, code)
		return runErr
	}
}

func finalizeREPLExecErr(ctxErr, runErr error, ctxErrReported *atomic.Bool) error {
	if isFatalEngineErr(runErr) {
		return reportedFatalEngineError{err: runErr}
	}
	if ctxErr == nil {
		return nil
	}
	if !isInteractionCanceledErr(ctxErr) && runErr != nil {
		if ctxErrReported != nil {
			ctxErrReported.Store(true)
		}
		return reportedFatalEngineError{err: ctxErr}
	}
	return ctxErr
}

type reportedFatalEngineError struct {
	err error
}

func (e reportedFatalEngineError) Error() string { return e.err.Error() }

func (e reportedFatalEngineError) Unwrap() error { return e.err }

func (e reportedFatalEngineError) LocalizableView() domi18n.ErrorNode {
	return domi18n.ErrorNode{Cause: e.err}
}

func isAlreadyReportedREPLErr(err error) bool {
	if execrepl.IsReportedError(err) {
		return true
	}
	_, ok := errors.AsType[reportedFatalEngineError](err)
	return ok
}

func recordNonTTYREPLFailure(nonTTY bool, failCode *atomic.Int32, code int) {
	if nonTTY && code != clikit.ExitOK {
		failCode.Store(int32(code))
	}
}

func finishExecREPLRun(
	ctx context.Context,
	scopedRT *clikit.Runtime,
	replErr error,
	nonTTY bool,
	nonTTYFailCode *atomic.Int32,
	ctxErrReported *atomic.Bool,
) int {
	if replErr != nil {
		if isInteractionCanceledErr(replErr) {
			return sshfmt.ExitInterrupted
		}
		if isInteractionUnavailableErr(replErr) {
			return scopedRT.Fail(clikit.ExitUsage, false, i18n.EF(engine.ErrInteractionUnavailable, i18n.KeyCLIExecREPLNonTTY))
		}
		var ctxErr error
		if ctx != nil {
			ctxErr = ctx.Err()
		}
		if isAlreadyReportedREPLErr(replErr) || isReportedREPLCtxErr(ctxErr, replErr, ctxErrReported) {
			if errors.Is(replErr, execrepl.ErrSyntax) || errors.Is(replErr, clikit.ErrUsage) {
				return clikit.ExitUsage
			}
			return clikit.ExitGeneral
		}
		return scopedRT.Fail(clikit.ExitGeneral, false, replErr)
	}
	if nonTTY {
		if failCode := int(nonTTYFailCode.Load()); failCode != clikit.ExitOK {
			return failCode
		}
	}
	return clikit.ExitOK
}

func isReportedREPLCtxErr(ctxErr, replErr error, ctxErrReported *atomic.Bool) bool {
	return ctxErrReported != nil && ctxErrReported.Load() && ctxErr != nil && errors.Is(replErr, ctxErr)
}

func invokeExecREPL(ctx context.Context, rt *clikit.Runtime, req clikit.ExecREPLRequest) error {
	if rt.Hooks.RunExecREPL != nil {
		return rt.Hooks.RunExecREPL(ctx, req)
	}
	if rt.IsStdinTTY() {
		return i18n.EF(clikit.ErrNotConfigured, i18n.KeyCLIHookNotConfigured, i18n.Str("hook", "RunExecREPL"))
	}
	return execrepl.Run(ctx, execrepl.Config{
		TargetLabel:      req.TargetLabel,
		TargetsSummary:   req.TargetsSummary,
		Privileged:       req.Privileged,
		IsBatch:          req.IsBatch,
		InitialStream:    req.StreamEnabled,
		InitialMode:      execrepl.SubmitAuto,
		Stdin:            req.Stdin,
		Stdout:           req.Stdout,
		Stderr:           req.Stderr,
		StdoutIsTTY:      rt.IsStdoutTTY(),
		StderrIsTTY:      rt.IsStderrTTY(),
		StdoutStyle:      req.StdoutStyle,
		StderrStyle:      req.StderrStyle,
		NoHistory:        req.NoHistory,
		MaxLineBytes:     int(req.MaxBytes),
		MaxScriptBytes:   int(req.MaxBytes),
		EditScript:       req.EditScript,
		Execute:          req.Execute,
		BatchStopOnError: req.BatchStopOnError,
		Localizer:        req.Localizer,
		Text:             req.Messages,
	})
}

func buildREPLSubmissionCommand(subArgs execArgs, sub execrepl.Submission) (builtExecCommand, error) {
	switch sub.Kind {
	case execrepl.SubmitArgv:
		if len(sub.Argv) == 0 {
			return builtExecCommand{}, i18n.EF(clikit.ErrUsage, i18n.KeyCLIExecArgvMissingCommand)
		}
		subArgs.ArgvMode = true
		subArgs.CommandArgs = sub.Argv
		built, _, err := buildPositionalExecCommand(subArgs)
		return built, err
	case execrepl.SubmitScript:
		subArgs.ScriptArgs = sub.Argv
		cp, ov, _, err := buildExecScriptPlanFromText(subArgs, sub.Text)
		return builtExecCommand{plan: cp, execOverride: ov, kind: cp.Kind()}, err
	case execrepl.SubmitCommand:
		return buildREPLCommandSubmission(subArgs, sub.Text)
	case execrepl.SubmitAuto:
		if strings.ContainsRune(sub.Text, '\n') {
			subArgs.ScriptArgs = sub.Argv
			cp, ov, _, err := buildExecScriptPlanFromText(subArgs, sub.Text)
			return builtExecCommand{plan: cp, execOverride: ov, kind: cp.Kind()}, err
		}
		return buildREPLCommandSubmission(subArgs, sub.Text)
	default:
		return builtExecCommand{}, i18n.EF(clikit.ErrUsage, i18n.KeyCLIExecPlanFailed)
	}
}

func buildREPLCommandSubmission(subArgs execArgs, cmdText string) (builtExecCommand, error) {
	if strings.TrimSpace(cmdText) == "" {
		return builtExecCommand{}, i18n.EF(clikit.ErrUsage, i18n.KeyCLIExecMissingCommand)
	}
	subArgs.ArgvMode = false
	subArgs.CommandArgs = []string{cmdText}
	built, _, err := buildPositionalExecCommand(subArgs)
	return built, err
}

func buildExecREPLMessages(loc *i18n.Localizer, targetsDesc string) execrepl.Messages {
	streamState := func(enabled bool) string {
		if enabled {
			return loc.T(i18n.KeyCLIExecREPLStateOn)
		}
		return loc.T(i18n.KeyCLIExecREPLStateOff)
	}
	return execrepl.Messages{
		Welcome:         loc.T(i18n.KeyCLIExecREPLWelcome, i18n.BoundStr("targets", targetsDesc)),
		Bye:             loc.T(i18n.KeyCLIExecREPLBye),
		Help:            loc.T(i18n.KeyCLIExecREPLHelp),
		ScriptBanner:    loc.T(i18n.KeyCLIExecPromptBannerPlain),
		ScriptCanceled:  loc.T(i18n.KeyCLIExecPromptCanceled),
		ScriptEmpty:     loc.T(i18n.KeyCLIExecPromptEmpty),
		BufferCanceled:  loc.T(i18n.KeyCLIExecREPLBufferCanceled),
		IncompleteEOF:   loc.T(i18n.KeyCLIExecREPLIncompleteEOF),
		EditUnavailable: loc.T(i18n.KeyCLIExecREPLEditUnavailable),
		EditCanceled:    loc.T(i18n.KeyCLIExecEditCanceled),
		StreamBatchOnly: loc.T(i18n.KeyCLIExecREPLStreamBatchOnly),
		PromptPrivTag:   loc.T(i18n.KeyCLIExecREPLPromptPrivTag),
		PromptContinue:  loc.T(i18n.KeyCLIExecREPLPromptContinue),
		UsageArgv:       loc.T(i18n.KeyCLIExecREPLArgvEmpty),
		UsageEdit:       loc.T(i18n.KeyCLIExecREPLScriptArgsDash, i18n.Str("cmd", ":edit")),
		UsageScript:     loc.T(i18n.KeyCLIExecREPLScriptArgsDash, i18n.Str("cmd", ":script")),
		UsageMode:       loc.T(i18n.KeySFTPUsage, i18n.Str("usage", ":mode [auto|command|script]")),
		UsageStream:     loc.T(i18n.KeySFTPUsage, i18n.Str("usage", ":stream [on|off]")),
		UsageExec:       loc.T(i18n.KeyCLIExecREPLExecEmpty),
		FormatMode: func(mode string) string {
			return loc.T(i18n.KeyCLIExecREPLModeCurrent, i18n.Str("mode", mode))
		},
		FormatModeSet: func(mode string) string {
			return loc.T(i18n.KeyCLIExecREPLModeSet, i18n.Str("mode", mode))
		},
		FormatInvalidMode: func(value string) string {
			return loc.T(i18n.KeyCLIExecREPLModeInvalid, i18n.BoundStr("value", value))
		},
		FormatStream: func(enabled bool) string {
			return loc.T(i18n.KeyCLIExecREPLStreamCurrent, i18n.Str("state", streamState(enabled)))
		},
		FormatStreamSet: func(enabled bool) string {
			return loc.T(i18n.KeyCLIExecREPLStreamSet, i18n.Str("state", streamState(enabled)))
		},
		FormatInvalidStream: func(value string) string {
			return loc.T(i18n.KeyCLIExecREPLStreamInvalid, i18n.BoundStr("value", value))
		},
		FormatPromptHeredoc: func(delim string) string {
			return loc.T(i18n.KeyCLIExecREPLPromptHeredoc, i18n.BoundStr("delim", delim))
		},
		FormatUnknownMeta: func(cmd string) string {
			return loc.T(i18n.KeyCLIExecREPLUnknownMeta, i18n.BoundStr("cmd", cmd))
		},
		FormatInvalidArgv: func(errText string) string {
			return loc.T(i18n.KeyCLIExecREPLArgvSyntax, i18n.BoundStr("err", errText))
		},
		FormatHistoryLoad: func(errText string) string {
			return loc.T(i18n.KeyCLIExecREPLHistoryLoadWarn, i18n.BoundStr("err", errText))
		},
		FormatHistorySave: func(errText string) string {
			return loc.T(i18n.KeyCLIExecREPLHistorySaveWarn, i18n.BoundStr("err", errText))
		},
		FormatLineTooLong: func(maxBytes int) string {
			return loc.T(i18n.KeyCLIInputTooLarge, i18n.Int("max", maxBytes))
		},
		FormatScriptLimit: func(maxBytes int) string {
			return loc.T(i18n.KeyCLIInputTooLarge, i18n.Int("max", maxBytes))
		},
	}
}

func formatExecTargetLabel(loc *i18n.Localizer, parsed execArgs) string {
	if !parsed.IsBatch() && len(parsed.Targets) == 1 {
		return parsed.Targets[0]
	}
	if len(parsed.ExcludeNodes) > 0 || len(parsed.ExcludeTags) > 0 {
		return "batch"
	}
	onlyNodes := !parsed.AllNodes && len(parsed.Nodes) > 0 && len(parsed.Tags) == 0 && len(parsed.Targets) == 0
	onlyTags := !parsed.AllNodes && len(parsed.Tags) > 0 && len(parsed.Nodes) == 0 && len(parsed.Targets) == 0
	onlyTargets := !parsed.AllNodes && len(parsed.Targets) > 0 && len(parsed.Nodes) == 0 && len(parsed.Tags) == 0
	switch {
	case parsed.AllNodes && len(parsed.Nodes) == 0 && len(parsed.Tags) == 0 && len(parsed.Targets) == 0:
		return "all"
	case onlyNodes:
		if len(parsed.Nodes) <= 2 {
			return strings.Join(parsed.Nodes, ",")
		}
		return loc.T(i18n.KeyCLIExecREPLTargetsBatch, i18n.Int("count", len(parsed.Nodes)))
	case onlyTags:
		joined := "tags:" + joinInventoryTags(parsed.Tags)
		if len(joined) <= 24 {
			return joined
		}
		return "tags:" + strconv.Itoa(len(parsed.Tags))
	case onlyTargets:
		if len(parsed.Targets) <= 2 {
			return strings.Join(parsed.Targets, ",")
		}
		return loc.T(i18n.KeyCLIExecREPLTargetsBatch, i18n.Int("count", len(parsed.Targets)))
	default:
		return "batch"
	}
}

func formatExecTargetsDesc(parsed execArgs) string {
	if !parsed.IsBatch() && len(parsed.Targets) == 1 {
		return parsed.Targets[0]
	}
	var parts []string
	if parsed.AllNodes {
		parts = append(parts, "--all")
	}
	if len(parsed.Nodes) > 0 {
		parts = append(parts, "nodes="+strings.Join(parsed.Nodes, ","))
	}
	if len(parsed.Tags) > 0 {
		parts = append(parts, "tags="+joinInventoryTags(parsed.Tags))
	}
	if len(parsed.Targets) > 0 {
		parts = append(parts, "targets="+strings.Join(parsed.Targets, ","))
	}
	if len(parsed.ExcludeNodes) > 0 {
		parts = append(parts, "exclude-nodes="+strings.Join(parsed.ExcludeNodes, ","))
	}
	if len(parsed.ExcludeTags) > 0 {
		parts = append(parts, "exclude-tags="+joinInventoryTags(parsed.ExcludeTags))
	}
	if len(parts) == 0 {
		return "batch"
	}
	return strings.Join(parts, ", ")
}

func joinInventoryTags(tags []inventory.Tag) string {
	items := make([]string, len(tags))
	for i, t := range tags {
		items[i] = t.String()
	}
	return strings.Join(items, ",")
}

func isInteractionUnavailableErr(err error) bool {
	return err != nil && (errors.Is(err, engine.ErrInteractionUnavailable) ||
		domi18n.HasErrorID(err, domi18n.KeyPortsInteractionUnavail) ||
		domi18n.HasErrorID(err, domi18n.KeyEngineInteractUnav))
}

func isInteractionCanceledErr(err error) bool {
	return err != nil && (sshfmt.IsUserCanceledError(err) ||
		domi18n.HasErrorID(err, domi18n.KeyPortsInteractionCanceled) ||
		domi18n.HasErrorID(err, domi18n.KeyEngineInteractCancel))
}

func isNotFoundErr(err error) bool {
	return err != nil && (errors.Is(err, engine.ErrNotFound) ||
		domi18n.HasErrorID(err, domi18n.KeyPortsNotFound) ||
		domi18n.HasErrorID(err, domi18n.KeyCommonNotFound))
}

func isLimitExceededErr(err error) bool {
	return err != nil && (errors.Is(err, engine.ErrLimitExceeded) ||
		domi18n.HasErrorID(err, domi18n.KeyPortsLimitExceeded) ||
		domi18n.HasErrorID(err, domi18n.KeyEngineLimitExceeded))
}

func isFatalEngineErr(err error) bool {
	return err != nil && (errors.Is(err, engine.ErrEngineHalted) || errors.Is(err, engine.ErrEngineClosed))
}

type trailingNewlineTracker struct {
	mu     sync.Mutex
	w      io.Writer
	wrote  bool
	lastLF bool
}

func (t *trailingNewlineTracker) Write(p []byte) (int, error) {
	n, err := t.w.Write(p)
	if n > 0 {
		t.mu.Lock()
		t.wrote = true
		t.lastLF = p[n-1] == '\n'
		t.mu.Unlock()
	}
	return n, err
}

func (t *trailingNewlineTracker) flushNewline() {
	if t == nil {
		return
	}
	t.mu.Lock()
	needs := t.wrote && !t.lastLF
	if needs {
		t.lastLF = true
	}
	t.mu.Unlock()
	if needs {
		_, _ = io.WriteString(t.w, "\n")
	}
}

func runSingleREPLExec(
	ctx context.Context,
	scopedRT *clikit.Runtime,
	clients clikit.EngineClients,
	subArgs execArgs,
	builtCmd builtExecCommand,
	ctxErrReported *atomic.Bool,
) (int, error) {
	execRT := scopedRT
	var outTracker, errTracker *trailingNewlineTracker
	if scopedRT.IsStdoutTTY() || scopedRT.IsStderrTTY() {
		cp := *scopedRT
		if scopedRT.IsStdoutTTY() && scopedRT.Stdout != nil {
			outTracker = &trailingNewlineTracker{w: scopedRT.Stdout}
			cp.Stdout = outTracker
		}
		if scopedRT.IsStderrTTY() && scopedRT.Stderr != nil {
			errTracker = &trailingNewlineTracker{w: scopedRT.Stderr}
			cp.Stderr = errTracker
		}
		execRT = &cp
	}
	// Never hand REPL stdin to remote commands so they cannot steal REPL keystrokes.
	code, outcome, runErr := runSingleExecWithStdin(ctx, execRT, clients, subArgs, builtCmd, nil, false)
	outTracker.flushNewline()
	errTracker.flushNewline()
	scopedRT.FlushDiagnostics()
	if rawExitCode, silentFail := silentNonZeroExitCode(outcome, runErr, code); silentFail && scopedRT.Stderr != nil {
		statusText := scopedRT.Loc().T(i18n.KeyCLIExecStatusExitFail, i18n.Int("code", rawExitCode))
		_, _ = io.WriteString(scopedRT.Stderr, scopedRT.StderrStyle(false).Error(statusText)+"\n")
	}
	return code, finalizeREPLExecErr(ctx.Err(), runErr, ctxErrReported)
}

func silentNonZeroExitCode(outcome execution.ExecutionOutcome, runErr error, code int) (int, bool) {
	if runErr != nil || code == clikit.ExitOK {
		return 0, false
	}
	oc, ok := outcome.(*execution.OutcomeCompleted)
	if !ok || !oc.IsValid() {
		return 0, false
	}
	ec, ok := oc.Status().(*execution.ExitCode)
	if !ok || !ec.IsValid() {
		return 0, false
	}
	rawCode, hasCode := ec.Code()
	if !hasCode || rawCode == 0 {
		return 0, false
	}
	return int(rawCode), true
}

func isExecModeSpecificErr(err error) bool {
	if err == nil {
		return false
	}
	for _, id := range []domi18n.MessageID{
		i18n.KeyCLIExecEditNonTTY,
		i18n.KeyCLIExecEditCanceled,
		i18n.KeyCLIExecEditFailed,
		i18n.KeyCLIExecEditNoEditor,
		i18n.KeyCLIExecEditTooLarge,
		i18n.KeyCLIExecPromptNonTTY,
		i18n.KeyCLIExecPromptCanceled,
		i18n.KeyCLIExecPromptEmpty,
		i18n.KeyCLIExecREPLNonTTY,
	} {
		if domi18n.HasErrorID(err, id) {
			return true
		}
	}
	return false
}
