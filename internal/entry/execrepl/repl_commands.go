package execrepl

import (
	"context"
	"errors"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/engine"
	"github.com/wentf9/xops-cli/internal/entry/internal/complete"
	"github.com/wentf9/xops-cli/internal/i18n"
)

func allMetaCommands(isBatch, canEdit bool) []string {
	cmds := []string{
		":argv",
		":clear",
	}
	if canEdit {
		cmds = append(cmds, ":edit")
	}
	cmds = append(cmds,
		":exec",
		":exit",
		":help",
		":mode",
		":quit",
		":script",
	)
	if isBatch {
		cmds = append(cmds, ":stream")
	}
	return append(cmds, ":targets")
}

func (r *replState) handleMetaCommand(ctx context.Context, rawLine, trimmed string) (quit bool, fatalErr error) {
	cmd, rest := splitMetaCommand(trimmed)
	lower := strings.ToLower(cmd)
	switch lower {
	case ":help", ":?":
		if rejected, err := r.rejectExtraMetaArgs(lower, rest); rejected {
			return false, err
		}
		r.writeInfoLine(r.text.Help)
		return false, nil
	case ":quit", ":exit", ":q":
		if rejected, err := r.rejectExtraMetaArgs(lower, rest); rejected {
			return false, err
		}
		return true, nil
	case ":clear":
		if rejected, err := r.rejectExtraMetaArgs(lower, rest); rejected {
			return false, err
		}
		r.clearScreen()
		return false, nil
	case ":targets":
		if rejected, err := r.rejectExtraMetaArgs(lower, rest); rejected {
			return false, err
		}
		r.printTargets()
		return false, nil
	case ":mode":
		return false, r.handleModeMeta(ctx, rawLine, rest)
	case ":stream":
		return false, r.handleStreamMeta(ctx, rawLine, rest)
	case ":argv":
		return false, r.handleArgvMeta(ctx, rawLine, rest)
	case ":edit":
		return false, r.handleEditMeta(ctx, rawLine, rest)
	case ":script":
		return r.handleScriptMeta(ctx, rawLine, rest)
	case ":exec":
		return r.handleExecMeta(ctx, rawLine, rest)
	default:
		r.writeErrorText(r.text.FormatUnknownMeta(cmd))
		return false, r.metaErrorResult(i18n.EF(ErrSyntax, i18n.KeyCLIExecREPLUnknownMeta, i18n.BoundStr("cmd", cmd)))
	}
}

func (r *replState) rejectExtraMetaArgs(cmd, rest string) (bool, error) {
	if strings.TrimSpace(rest) == "" {
		return false, nil
	}
	err := i18n.EF(ErrSyntax, i18n.KeySFTPUsage, i18n.Str("usage", cmd))
	r.writeErrorText(r.renderErr(err))
	return true, r.metaErrorResult(err)
}

func (r *replState) metaErrorResult(err error) error {
	if r.cfg.BatchStopOnError {
		return markReported(err)
	}
	return nil
}

func splitMetaCommand(trimmed string) (cmd, rest string) {
	idx := strings.IndexFunc(trimmed, unicode.IsSpace)
	if idx < 0 {
		return trimmed, ""
	}
	return trimmed[:idx], strings.TrimLeftFunc(trimmed[idx:], unicode.IsSpace)
}

func (r *replState) clearScreen() {
	if !r.isInteractiveTTY() || r.cfg.SuppressEditOutput {
		return
	}
	out := r.stdout
	if !r.cfg.StdoutIsTTY && r.cfg.StderrIsTTY {
		out = r.stderr
	}
	_, _ = io.WriteString(out, clearScreenAndHome)
}

func (r *replState) printTargets() {
	summary := strings.TrimSpace(sanitizeTerminalMultiline(r.cfg.TargetsSummary))
	if summary == "" {
		summary = strings.TrimSpace(sanitizeTerminalMultiline(r.cfg.TargetLabel))
	}
	r.writeInfoLine(summary)
}

func (r *replState) handleModeMeta(ctx context.Context, rawLine, rest string) error {
	arg := strings.TrimSpace(rest)
	if arg == "" {
		r.writeInfoLine(r.text.FormatMode(r.mode.String()))
		return nil
	}
	switch strings.ToLower(arg) {
	case "auto":
		r.mode = SubmitAuto
	case "command":
		r.mode = SubmitCommand
	case "script":
		r.mode = SubmitScript
	default:
		r.writeErrorText(r.text.FormatInvalidMode(arg))
		return r.metaErrorResult(i18n.EF(ErrSyntax, i18n.KeyCLIExecREPLModeInvalid, i18n.BoundStr("value", arg)))
	}
	r.recordHistoryLine(ctx, rawLine)
	r.writeInfoLine(r.text.FormatModeSet(r.mode.String()))
	return nil
}

func (r *replState) handleStreamMeta(ctx context.Context, rawLine, rest string) error {
	if !r.cfg.IsBatch {
		r.writeErrorText(r.text.StreamBatchOnly)
		return r.metaErrorResult(i18n.EF(ErrSyntax, i18n.KeyCLIExecREPLStreamBatchOnly))
	}
	arg := strings.TrimSpace(rest)
	if arg == "" {
		r.writeInfoLine(r.text.FormatStream(r.streamOverride.OrElse(r.cfg.InitialStream)))
		return nil
	}
	switch strings.ToLower(arg) {
	case "on":
		r.streamOverride = algebraic.Some(true)
	case "off":
		r.streamOverride = algebraic.Some(false)
	default:
		r.writeErrorText(r.text.FormatInvalidStream(arg))
		return r.metaErrorResult(i18n.EF(ErrSyntax, i18n.KeyCLIExecREPLStreamInvalid, i18n.BoundStr("value", arg)))
	}
	r.recordHistoryLine(ctx, rawLine)
	r.writeInfoLine(r.text.FormatStreamSet(r.streamOverride.OrElse(r.cfg.InitialStream)))
	return nil
}

func (r *replState) handleArgvMeta(ctx context.Context, rawLine, rest string) error {
	if strings.TrimSpace(rest) == "" {
		r.writeErrorText(r.text.UsageArgv)
		return r.metaErrorResult(i18n.EF(ErrSyntax, i18n.KeyCLIExecREPLArgvEmpty))
	}
	argv, err := ParseArgvLine(rest)
	if err != nil {
		r.writeErrorText(r.text.FormatInvalidArgv(r.renderErr(err)))
		return r.metaErrorResult(err)
	}
	if len(argv) == 0 {
		r.writeErrorText(r.text.UsageArgv)
		return r.metaErrorResult(i18n.EF(ErrSyntax, i18n.KeyCLIExecREPLArgvEmpty))
	}
	r.recordHistoryLine(ctx, rawLine)
	return r.executeSubmission(ctx, Submission{
		Kind:           SubmitArgv,
		Argv:           argv,
		StreamOverride: r.streamOverride,
	})
}

func (r *replState) handleEditMeta(ctx context.Context, rawLine, rest string) error {
	if r.cfg.EditScript == nil {
		r.writeErrorText(r.text.EditUnavailable)
		return r.metaErrorResult(i18n.EF(ErrSyntax, i18n.KeyCLIExecREPLEditUnavailable))
	}
	scriptArgs, okArgs, err := parseOptionalDashArgs(rest)
	if err != nil {
		r.writeErrorText(r.text.FormatInvalidArgv(r.renderErr(err)))
		return r.metaErrorResult(err)
	}
	if !okArgs {
		r.writeErrorText(r.text.UsageEdit)
		return r.metaErrorResult(i18n.EF(ErrSyntax, i18n.KeyCLIExecREPLScriptArgsDash, i18n.Str("cmd", ":edit")))
	}
	r.recordHistoryLine(ctx, rawLine)
	script, ok, err := r.cfg.EditScript(ctx, r.lastScript)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if isFatalREPLExecError(err) {
			return err
		}
		if errors.Is(err, engine.ErrInteractionCanceled) {
			r.writeNoticeText(r.text.EditCanceled)
			return nil
		}
		r.writeErrorText(r.renderErr(err))
		return r.metaErrorResult(err)
	}
	if r.isDisconnected() {
		return ErrDisconnected
	}
	if !ok || strings.TrimSpace(script) == "" {
		r.writeNoticeText(r.text.EditCanceled)
		return nil
	}
	if len(script) > r.maxScriptBytes {
		r.writeErrorText(r.text.FormatScriptLimit(r.maxScriptBytes))
		return r.metaErrorResult(scriptLimitExceededErr(len(script), r.maxScriptBytes))
	}
	r.lastScript = script
	return r.executeSubmission(ctx, Submission{
		Kind:           SubmitScript,
		Text:           script,
		Argv:           scriptArgs,
		StreamOverride: r.streamOverride,
	})
}

func (r *replState) handleScriptMeta(ctx context.Context, rawLine, rest string) (quit bool, err error) {
	scriptArgs, okArgs, pErr := parseOptionalDashArgs(rest)
	if pErr != nil {
		r.writeErrorText(r.text.FormatInvalidArgv(r.renderErr(pErr)))
		return false, r.metaErrorResult(pErr)
	}
	if !okArgs {
		r.writeErrorText(r.text.UsageScript)
		return false, r.metaErrorResult(i18n.EF(ErrSyntax, i18n.KeyCLIExecREPLScriptArgsDash, i18n.Str("cmd", ":script")))
	}
	r.recordHistoryLine(ctx, rawLine)
	stdin := r.stdin
	if r.batchReader != nil {
		stdin = r.batchReader
	}
	interactive := r.isInteractiveTTY()
	banner := ""
	if interactive {
		banner = r.text.ScriptBanner
	}
	script, canceled, rErr := ReadPromptScript(ctx, PromptConfig{
		Stdin:          stdin,
		PromptOut:      r.stderr,
		RawTerminal:    r.cfg.RawTerminal,
		Session:        r.session,
		Style:          r.editStyle(),
		BannerStyle:    algebraic.Some(r.stderrStyle),
		Localizer:      r.cfg.Localizer,
		Banner:         banner,
		LinePrompt:     defaultPromptLine,
		MaxBytes:       r.maxScriptBytes,
		SuppressOutput: r.cfg.SuppressEditOutput,
		InterruptCh:    r.cfg.InterruptCh,
		DisconnectCh:   r.cfg.DisconnectCh,
	})
	if rErr != nil {
		if ctx.Err() != nil {
			return true, ctx.Err()
		}
		if errors.Is(rErr, ErrDisconnected) {
			return true, rErr
		}
		if !errors.Is(rErr, engine.ErrLimitExceeded) && !errors.Is(rErr, ErrSyntax) {
			return true, rErr
		}
		if errors.Is(rErr, engine.ErrLimitExceeded) {
			r.writeErrorText(r.text.FormatScriptLimit(r.maxScriptBytes))
		} else {
			r.writeErrorText(r.renderErr(rErr))
		}
		if r.cfg.BatchStopOnError {
			return true, markReported(rErr)
		}
		// In non-TTY batch mode, :script owns stdin through EOF; fail closed so
		// unread lines of the aborted script are never parsed as top-level commands.
		return !interactive, nil
	}
	if canceled {
		r.writeNoticeText(r.text.ScriptCanceled)
		return !interactive, nil
	}
	if strings.TrimSpace(script) == "" {
		r.writeNoticeText(r.text.ScriptEmpty)
		return !interactive, nil
	}
	r.lastScript = script
	execErr := r.executeSubmission(ctx, Submission{
		Kind:           SubmitScript,
		Text:           script,
		Argv:           scriptArgs,
		StreamOverride: r.streamOverride,
	})
	return !interactive, execErr
}

func (r *replState) handleExecMeta(ctx context.Context, rawLine, rest string) (bool, error) {
	if strings.TrimSpace(rest) == "" {
		r.writeErrorText(r.text.UsageExec)
		return false, r.metaErrorResult(i18n.EF(ErrSyntax, i18n.KeyCLIExecREPLExecEmpty))
	}
	return r.feedAndMaybeExecute(ctx, rest, false, rawLine)
}

func parseOptionalDashArgs(rest string) (args []string, ok bool, err error) {
	left := strings.TrimLeftFunc(rest, unicode.IsSpace)
	if left == "" {
		return nil, true, nil
	}
	if !strings.HasPrefix(left, "--") {
		return nil, false, nil
	}
	after := left[2:]
	if after == "" {
		return nil, true, nil
	}
	firstRune, _ := utf8.DecodeRuneInString(after)
	if !unicode.IsSpace(firstRune) {
		return nil, false, nil
	}
	if strings.TrimSpace(after) == "" {
		return nil, true, nil
	}
	parsed, pErr := ParseArgvLine(after)
	if pErr != nil {
		return nil, false, pErr
	}
	return parsed, true, nil
}

func (r *replState) completeMeta(_ context.Context, runes []rune, cursor int) complete.Result {
	if cursor < 0 {
		cursor = 0
	}
	if cursor > len(runes) {
		cursor = len(runes)
	}
	start := 0
	for start < cursor && unicode.IsSpace(runes[start]) {
		start++
	}
	if start >= cursor || runes[start] != ':' {
		return complete.Result{ReplaceStart: cursor, ReplaceEnd: cursor}
	}
	before := runes[start:cursor]
	spaceIdx := -1
	for i, rn := range before {
		if unicode.IsSpace(rn) {
			spaceIdx = i
			break
		}
	}
	if spaceIdx < 0 {
		prefix := strings.ToLower(string(before))
		return buildCompletionResult(start, cursor, prefix, allMetaCommands(r.cfg.IsBatch, r.cfg.EditScript != nil))
	}
	cmd := strings.ToLower(string(before[:spaceIdx]))
	argStart := start + spaceIdx
	for argStart < cursor && unicode.IsSpace(runes[argStart]) {
		argStart++
	}
	argRunes := runes[argStart:cursor]
	for _, rn := range argRunes {
		if unicode.IsSpace(rn) {
			return complete.Result{ReplaceStart: cursor, ReplaceEnd: cursor}
		}
	}
	argPrefix := strings.ToLower(string(argRunes))
	switch cmd {
	case ":mode":
		return buildCompletionResult(argStart, cursor, argPrefix, []string{"auto", "command", "script"})
	case ":stream":
		if !r.cfg.IsBatch {
			return complete.Result{ReplaceStart: cursor, ReplaceEnd: cursor}
		}
		return buildCompletionResult(argStart, cursor, argPrefix, []string{"off", "on"})
	default:
		return complete.Result{ReplaceStart: cursor, ReplaceEnd: cursor}
	}
}

func buildCompletionResult(replaceStart, replaceEnd int, prefix string, pool []string) complete.Result {
	var matches []string
	for _, cand := range pool {
		if strings.HasPrefix(cand, prefix) {
			matches = append(matches, cand)
		}
	}
	if len(matches) == 0 {
		return complete.Result{ReplaceStart: replaceStart, ReplaceEnd: replaceEnd}
	}
	items := make([]complete.Candidate, len(matches))
	for i, m := range matches {
		items[i] = complete.Candidate{
			Display:     m,
			Replacement: m,
		}
	}
	common := longestCommonPrefix(matches)
	single := len(matches) == 1
	return complete.Result{
		ReplaceStart: replaceStart,
		ReplaceEnd:   replaceEnd,
		Candidates:   matches,
		Items:        items,
		Replacement:  common,
		SingleExact:  single,
		AppendSpace:  single,
	}
}

func longestCommonPrefix(items []string) string {
	if len(items) == 0 {
		return ""
	}
	prefix := []rune(items[0])
	for _, s := range items[1:] {
		rs := []rune(s)
		n := min(len(prefix), len(rs))
		i := 0
		for i < n && prefix[i] == rs[i] {
			i++
		}
		prefix = prefix[:i]
		if len(prefix) == 0 {
			return ""
		}
	}
	return string(prefix)
}
