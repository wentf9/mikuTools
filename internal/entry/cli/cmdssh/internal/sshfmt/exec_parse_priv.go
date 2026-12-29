package sshfmt

import (
	"strings"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/domain/execution"
	"github.com/wentf9/xops-cli/core/domain/inventory"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	"github.com/wentf9/xops-cli/internal/cliflag"
	"github.com/wentf9/xops-cli/internal/entry/cli/clikit"
	"github.com/wentf9/xops-cli/internal/i18n"
)

func applyExecPlanOccurrence(occ cliflag.Occurrence, st *execParseState) (bool, error) {
	switch occ.ID {
	case "symlink-policy":
		p, err := parseExecSymlinkPolicy(occ.Value)
		if err != nil {
			return true, err
		}
		st.out.SymlinkPolicy = p
		st.out.HasSymlinkPolicy = true
		return true, nil
	case "dialect", "interpreter", "login", "workdir", "env":
		return true, applyExecPlanFlagValue(occ.ID, occ.Value, &st.out)
	default:
		return false, nil
	}
}

func parseExecSymlinkPolicy(raw string) (pathalg.SymlinkPolicy, error) {
	p, err := pathalg.ParseSymlinkPolicy(raw)
	if err != nil {
		return pathalg.SymlinkReject, i18n.WrapS(
			clikit.ErrUsage,
			err,
			i18n.KeyCLIInvalidFlagValueEnum,
			i18n.Str("flag", "--symlink-policy"),
			i18n.Str("allowed", "reject|follow_operator_source"),
			i18n.BoundStr("value", raw),
		)
	}
	if p != pathalg.SymlinkReject && p != pathalg.SymlinkFollowOperatorSource {
		return pathalg.SymlinkReject, i18n.EF(
			clikit.ErrUsage,
			i18n.KeyCLIInvalidFlagValueEnum,
			i18n.Str("flag", "--symlink-policy"),
			i18n.Str("allowed", "reject|follow_operator_source"),
			i18n.BoundStr("value", raw),
		)
	}
	return p, nil
}

func applyExecPlanFlagValue(id, raw string, out *ExecArgs) error {
	switch id {
	case "dialect":
		return applyExecDialect(raw, out)
	case "interpreter":
		return applyExecInterpreter(raw, out)
	case "login":
		return applyExecLoginMode(raw, out)
	case "workdir":
		return applyExecWorkDir(raw, out)
	case "env":
		k, v, err := clikit.ParseKeyValue("--env", raw)
		if err != nil {
			return err
		}
		out.EnvVars[k] = v
		return nil
	default:
		return nil
	}
}

func applyExecDialect(raw string, out *ExecArgs) error {
	d, err := execution.ParseLaunchDialect(raw)
	if err != nil {
		return i18n.WrapS(clikit.ErrUsage, err, i18n.KeyCLIInvalidFlagValue, i18n.Str("flag", "--dialect"), i18n.BoundStr("value", raw))
	}
	out.Dialect = algebraic.Some(d)
	return nil
}

func applyExecInterpreter(raw string, out *ExecArgs) error {
	interp, err := execution.ParseInterpreter(raw)
	if err != nil {
		return i18n.WrapS(clikit.ErrUsage, err, i18n.KeyCLIInvalidFlagValue, i18n.Str("flag", "--interpreter"), i18n.BoundStr("value", raw))
	}
	out.Interpreter = interp
	return nil
}

func applyExecLoginMode(raw string, out *ExecArgs) error {
	lm, err := execution.ParseLoginMode(raw)
	if err != nil {
		return i18n.WrapS(clikit.ErrUsage, err, i18n.KeyCLIInvalidFlagValue, i18n.Str("flag", "--login"), i18n.BoundStr("value", raw))
	}
	out.LoginMode = lm
	return nil
}

func applyExecWorkDir(raw string, out *ExecArgs) error {
	rp, err := pathalg.ParseRemotePath(raw)
	if err != nil {
		return i18n.WrapS(clikit.ErrUsage, err, i18n.KeyCLIInvalidFlagValue, i18n.Str("flag", "--workdir"), i18n.BoundStr("value", raw))
	}
	out.WorkDir = algebraic.Some(rp)
	return nil
}

func finalizeExecArgs(st execParseState) (ExecArgs, error) {
	if err := validateExecInputModes(st.out); err != nil {
		return ExecArgs{}, err
	}
	commandArgs, err := resolveExecTargets(&st)
	if err != nil {
		return ExecArgs{}, err
	}
	if err := finalizeExecShellOrCommand(&st, commandArgs); err != nil {
		return ExecArgs{}, err
	}
	if st.out.Common.JSON && IsRequestTTYEnabled(st.out.RequestTTY) {
		return ExecArgs{}, i18n.EF(clikit.ErrUsage, i18n.KeyCLIInteractiveNoJSON, i18n.Str("mode", "exec"))
	}
	priv, err := clikit.FinalizePrivilegeFlags(st.rawPriv)
	if err != nil {
		return ExecArgs{}, err
	}
	if st.out.IsBatch() && priv.Timeout.IsSome() {
		return ExecArgs{}, i18n.EF(clikit.ErrUsage, i18n.KeyCLIExecBatchPrivTimeoutUnsupported)
	}
	st.out.Privilege = priv
	if err := validateExecCommandLimits(st.out); err != nil {
		return ExecArgs{}, err
	}
	rem, err := clikit.FinalizeRememberFlags(st.out.Remember)
	if err != nil {
		return ExecArgs{}, err
	}
	if rem.Enabled && (st.out.IsBatch() || len(st.explicitTargets) > 0) {
		return ExecArgs{}, i18n.EF(clikit.ErrUsage, i18n.KeyCLIRememberConflictFlag, i18n.Str("flag", "--all/--nodes/--tags/--target"))
	}
	st.out.Remember = rem
	if err := st.out.CLIOpts.Validate(); err != nil {
		return ExecArgs{}, i18n.WrapS(clikit.ErrUsage, err, i18n.KeyCLIInvalidOptionLayer)
	}
	return st.out, nil
}

func validateExecCommandLimits(out ExecArgs) error {
	if len(out.EnvVars) == 0 && out.MaxOutputBytes.IsNone() && len(out.ScriptArgs) == 0 {
		return nil
	}
	kind := execution.PlanKindCommand
	var argv []string
	if len(out.ScriptArgs) > 0 {
		kind = execution.PlanKindScript
		argv = out.ScriptArgs
	}
	if _, err := execution.NewCommandIntent(execution.CommandIntentSpec{
		Kind:           kind,
		Command:        ":",
		Argv:           argv,
		Env:            out.EnvVars,
		MaxOutputBytes: out.MaxOutputBytes,
	}); err != nil {
		return i18n.WrapS(clikit.ErrUsage, err, i18n.KeyCLIExecPlanFailed)
	}
	return nil
}

func validateExecInputModes(out ExecArgs) error {
	var active []string
	if out.HasShell {
		active = append(active, "--shell")
	}
	if out.EditMode {
		active = append(active, "--edit")
	}
	if out.PromptMode {
		active = append(active, "--prompt")
	}
	if out.REPLMode {
		active = append(active, "--repl")
	}
	if out.ArgvMode {
		active = append(active, "--argv")
	}
	if len(active) > 1 {
		return i18n.EF(clikit.ErrUsage, i18n.KeyCLIExecModesConflict, i18n.Str("first", active[0]), i18n.Str("second", active[1]))
	}
	if out.NoHistory && !out.REPLMode {
		return i18n.EF(clikit.ErrUsage, i18n.KeyCLIExecNoHistoryRequiresREPL)
	}
	if out.BroadcastStdin {
		if flag := stdinConflictModeFlag(out); flag != "" {
			return i18n.EF(clikit.ErrUsage, i18n.KeyCLIExecStdinConflict, i18n.Str("flag", flag))
		}
	}
	return nil
}

func stdinConflictModeFlag(out ExecArgs) string {
	switch {
	case out.HasShell:
		return "--shell"
	case out.EditMode:
		return "--edit"
	case out.PromptMode:
		return "--prompt"
	case out.REPLMode:
		return "--repl"
	default:
		return ""
	}
}

func resolveExecTargets(st *execParseState) ([]string, error) {
	hasFinalInc := st.out.AllNodes || len(st.out.Nodes) > 0 || len(st.out.Tags) > 0 || len(st.explicitTargets) > 0
	if st.hasPosTarget && hasFinalInc {
		return nil, i18n.EF(clikit.ErrUsage, i18n.KeyCLIExecPosTargetConflictSelector)
	}
	if st.hasPosTarget {
		if st.posTarget == "" {
			return nil, i18n.EF(clikit.ErrUsage, i18n.KeyCLIExecMissingTarget)
		}
		if strings.Contains(st.posTarget, ",") {
			return nil, i18n.EF(clikit.ErrUsage, i18n.KeyCLIExecCommaPosTarget, i18n.BoundStr("targets", st.posTarget))
		}
		st.out.Targets = []string{st.posTarget}
		return st.passThrough, nil
	}
	hasExclude := len(st.out.ExcludeNodes) > 0 || len(st.out.ExcludeTags) > 0
	if !st.out.HasShell && !st.out.EditMode && !st.out.PromptMode && !st.out.REPLMode && st.out.HasDash && !hasFinalInc && !hasExclude {
		return promoteExecDashTarget(st)
	}
	if !hasFinalInc {
		return nil, i18n.EF(clikit.ErrUsage, i18n.KeyCLIExecMissingTarget)
	}
	st.out.Targets = st.explicitTargets
	return st.passThrough, nil
}

func promoteExecDashTarget(st *execParseState) ([]string, error) {
	if len(st.afterDash) == 0 {
		return nil, i18n.EF(clikit.ErrUsage, i18n.KeyCLIExecMissingTarget)
	}
	trimmed := strings.TrimSpace(st.afterDash[0])
	if trimmed == "" {
		return nil, i18n.EF(clikit.ErrUsage, i18n.KeyCLIExecMissingTarget)
	}
	st.out.Targets = []string{trimmed}
	return st.afterDash[1:], nil
}

func finalizeExecShellOrCommand(st *execParseState, commandArgs []string) error {
	switch {
	case st.out.HasShell:
		return finalizeExecScriptMode(st)
	case st.out.EditMode, st.out.PromptMode:
		return finalizeExecInteractiveScriptMode(st)
	case st.out.REPLMode:
		return finalizeExecREPLMode(st, commandArgs)
	case st.out.ArgvMode:
		return finalizeExecArgvMode(st, commandArgs)
	default:
		return finalizeExecDefaultCommandMode(st, commandArgs)
	}
}

func finalizeExecScriptMode(st *execParseState) error {
	trimmedShell := strings.TrimSpace(st.out.ShellPath)
	if trimmedShell == "" {
		return i18n.EF(clikit.ErrUsage, i18n.KeyCLIInvalidFlagValue, i18n.Str("flag", "--shell"), i18n.BoundStr("value", st.out.ShellPath))
	}
	if IsRequestTTYEnabled(st.out.RequestTTY) {
		return i18n.EF(clikit.ErrUsage, i18n.KeyCLIExecScriptNoPTY)
	}
	if st.out.HasSymlinkPolicy && trimmedShell == "-" {
		return i18n.EF(clikit.ErrUsage, i18n.KeyCLIExecSymlinkPolicyRequiresFile)
	}
	if st.out.HasDash {
		st.out.ScriptArgs = st.afterDash
		return nil
	}
	if len(st.passThrough) > 0 {
		return i18n.EF(clikit.ErrUsage, i18n.KeyCLIExecScriptArgsRequireDash)
	}
	return nil
}

func finalizeExecInteractiveScriptMode(st *execParseState) error {
	if IsRequestTTYEnabled(st.out.RequestTTY) {
		return i18n.EF(clikit.ErrUsage, i18n.KeyCLIExecScriptNoPTY)
	}
	if st.out.HasSymlinkPolicy {
		return i18n.EF(clikit.ErrUsage, i18n.KeyCLIExecSymlinkPolicyRequiresFile)
	}
	if st.out.HasDash {
		st.out.ScriptArgs = st.afterDash
		return nil
	}
	if len(st.passThrough) > 0 {
		return i18n.EF(clikit.ErrUsage, i18n.KeyCLIExecScriptArgsRequireDash)
	}
	return nil
}

func finalizeExecREPLMode(st *execParseState, commandArgs []string) error {
	if IsRequestTTYEnabled(st.out.RequestTTY) {
		return i18n.EF(clikit.ErrUsage, i18n.KeyCLIExecREPLNoPTY)
	}
	if st.out.Common.JSON {
		return i18n.EF(clikit.ErrUsage, i18n.KeyCLIExecREPLNoJSON)
	}
	if st.out.OutputDir.IsSome() {
		return i18n.EF(clikit.ErrUsage, i18n.KeyCLIExecREPLNoOutDir)
	}
	if st.out.HasSymlinkPolicy {
		return i18n.EF(clikit.ErrUsage, i18n.KeyCLIExecSymlinkPolicyRequiresFile)
	}
	if st.out.HasDash || len(commandArgs) > 0 || len(st.passThrough) > 0 {
		return i18n.EF(clikit.ErrUsage, i18n.KeyCLIExecREPLNoCommand)
	}
	return nil
}

func finalizeExecArgvMode(st *execParseState, commandArgs []string) error {
	if st.out.HasSymlinkPolicy {
		return i18n.EF(clikit.ErrUsage, i18n.KeyCLIExecSymlinkPolicyRequiresFile)
	}
	st.out.CommandArgs = commandArgs
	if len(st.out.CommandArgs) == 0 {
		return i18n.EF(clikit.ErrUsage, i18n.KeyCLIExecArgvMissingCommand)
	}
	if st.out.BroadcastStdin && IsRequestTTYEnabled(st.out.RequestTTY) {
		return i18n.EF(clikit.ErrUsage, i18n.KeyCLIExecStdinNoPTY)
	}
	return nil
}

func finalizeExecDefaultCommandMode(st *execParseState, commandArgs []string) error {
	if st.out.HasSymlinkPolicy {
		return i18n.EF(clikit.ErrUsage, i18n.KeyCLIExecSymlinkPolicyRequiresFile)
	}
	st.out.CommandArgs = commandArgs
	if st.out.BroadcastStdin {
		if len(st.out.CommandArgs) == 0 {
			return i18n.EF(clikit.ErrUsage, i18n.KeyCLIExecStdinMissingCommand)
		}
		if IsRequestTTYEnabled(st.out.RequestTTY) {
			return i18n.EF(clikit.ErrUsage, i18n.KeyCLIExecStdinNoPTY)
		}
	}
	if st.out.HasDash && len(st.out.CommandArgs) == 0 {
		return i18n.EF(clikit.ErrUsage, i18n.KeyCLIExecMissingCommand)
	}
	return nil
}

func appendParsedTargetExprs(flagLabel, raw string, dst *[]string) error {
	items, err := clikit.ParseNonEmptyCSV(flagLabel, raw)
	if err != nil {
		return err
	}
	*dst = append(*dst, items...)
	return nil
}

func appendParsedTags(flagLabel, raw string, dst *[]inventory.Tag) error {
	items, err := clikit.ParseNonEmptyCSV(flagLabel, raw)
	if err != nil {
		return err
	}
	for _, item := range items {
		tag, err := inventory.ParseTag(item)
		if err != nil {
			return i18n.WrapS(clikit.ErrUsage, err, i18n.KeyCLIInvalidFlagValue, i18n.BoundStr("flag", flagLabel), i18n.BoundStr("value", item))
		}
		*dst = append(*dst, tag)
	}
	return nil
}
