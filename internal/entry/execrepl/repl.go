package execrepl

import (
	"bufio"
	"context"
	"errors"
	"io"
	"strings"
	"unicode"

	"github.com/wentf9/xops-cli/core/conc"
	"github.com/wentf9/xops-cli/core/domain/algebraic"
	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/domain/security"
	"github.com/wentf9/xops-cli/core/engine"
	"github.com/wentf9/xops-cli/internal/entry/internal/history"
	"github.com/wentf9/xops-cli/internal/entry/internal/lineedit"
	"github.com/wentf9/xops-cli/internal/i18n"
	"github.com/wentf9/xops-cli/internal/termstyle"
)

type replState struct {
	cfg            Config
	stdin          io.Reader
	batchReader    *bufio.Reader
	stdout         io.Writer
	stderr         io.Writer
	stdoutStyle    termstyle.Styler
	stderrStyle    termstyle.Styler
	maxLineBytes   int
	maxScriptBytes int
	text           Messages

	mode           SubmissionKind
	streamOverride algebraic.Option[bool]
	lastScript     string

	buf     MultilineBuffer
	hist    *history.Ring
	session *lineedit.SessionState
}

// Run starts the interactive (or non-TTY batch) Exec REPL loop until exit, EOF, or context cancellation.
func Run(ctx context.Context, cfg Config) error {
	if ctx == nil {
		return ErrNilContext
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validateConfig(cfg); err != nil {
		return err
	}
	r := newREPLState(cfg)
	if r.isInteractiveTTY() {
		if err := r.loadHistory(ctx); err != nil {
			return err
		}
		defer r.flushPendingHistoryOnExit(ctx)
		r.printWelcome()
		err := r.runInteractiveLoop(ctx)
		if err == nil {
			r.printBye()
		}
		return err
	}
	return r.runBatchLoop(ctx)
}

func newREPLState(cfg Config) *replState {
	stdin := cfg.Stdin
	if stdin == nil {
		stdin = strings.NewReader("")
	}
	maxLine := cfg.MaxLineBytes
	if maxLine <= 0 {
		maxLine = defaultMaxLineBytes
	}
	maxScript := cfg.MaxScriptBytes
	if maxScript <= 0 {
		maxScript = DefaultMaxScriptBytes
	}
	return &replState{
		cfg:            cfg,
		stdin:          stdin,
		stdout:         cfg.Stdout,
		stderr:         cfg.Stderr,
		stdoutStyle:    cfg.StdoutStyle,
		stderrStyle:    cfg.StderrStyle,
		maxLineBytes:   maxLine,
		maxScriptBytes: maxScript,
		text:           resolveMessages(cfg.Text),
		mode:           cfg.InitialMode,
		hist:           history.New(history.DefaultMaxLines, nil),
		session:        lineedit.NewSessionState(),
	}
}

func (r *replState) isInteractiveTTY() bool {
	return r.cfg.RawTerminal != nil && r.cfg.RawTerminal.IsTTY()
}

func (r *replState) editStyle() termstyle.Styler {
	if !r.cfg.StdoutIsTTY && r.cfg.StderrIsTTY {
		return r.stderrStyle
	}
	return r.stdoutStyle
}

func (r *replState) currentPrompt() string {
	if r.buf.Active() {
		return r.buf.FormatContinuationPrompt(r.text.PromptContinue, r.text.FormatPromptHeredoc)
	}
	return formatPromptWithPrivTag(r.cfg.TargetLabel, r.cfg.Privileged, r.text.PromptPrivTag)
}

func (r *replState) printWelcome() {
	if r.cfg.SuppressEditOutput || r.text.Welcome == "" {
		return
	}
	clean := sanitizeTerminalMultiline(r.text.Welcome)
	if strings.TrimSpace(clean) == "" {
		return
	}
	_, _ = io.WriteString(r.stderr, r.stderrStyle.Muted(clean)+"\n")
}

func (r *replState) printBye() {
	if !r.isInteractiveTTY() || r.cfg.SuppressEditOutput || r.text.Bye == "" {
		return
	}
	clean := sanitizeTerminalMultiline(r.text.Bye)
	if strings.TrimSpace(clean) == "" {
		return
	}
	_, _ = io.WriteString(r.stderr, r.stderrStyle.Muted(clean)+"\n")
}

func (r *replState) runInteractiveLoop(ctx context.Context) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if r.isDisconnected() {
			return ErrDisconnected
		}
		done, err := r.stepInteractiveLine(ctx)
		if err != nil {
			return err
		}
		if done {
			return nil
		}
	}
}

func (r *replState) stepInteractiveLine(ctx context.Context) (bool, error) {
	res, limitExceeded, err := r.readOneInteractiveLine(ctx)
	if err != nil {
		return r.handleInteractiveReadErr(ctx, err)
	}
	if res.Disconnected {
		r.buf.Reset()
		r.session.ClearPasteQueue()
		return true, ErrDisconnected
	}
	if res.Interrupted {
		r.handleInteractiveInterrupt()
		return false, nil
	}
	if limitExceeded {
		return r.handleScriptLimitExceeded()
	}
	if res.EOF && len(res.Line) == 0 {
		r.session.ClearPasteQueue()
		return true, r.finishActiveBufferAtEOF()
	}

	quit, fatalErr := r.processLine(ctx, res.Line, r.session.HasQueuedPaste())
	if fatalErr != nil {
		return true, fatalErr
	}
	if quit || res.EOF {
		if res.EOF && !quit {
			return true, r.finishActiveBufferAtEOF()
		}
		if r.buf.Active() {
			r.buf.Reset()
		}
		return true, nil
	}
	return false, nil
}

func (r *replState) handleInteractiveReadErr(ctx context.Context, err error) (bool, error) {
	if ctx.Err() != nil {
		return true, ctx.Err()
	}
	if errors.Is(err, ErrSyntax) {
		r.buf.Reset()
		r.session.ClearPasteQueue()
		r.writeInteractiveSyntaxError(err)
		if r.cfg.BatchStopOnError {
			return true, markReported(r.mapInteractiveSyntaxError(err))
		}
		return false, nil
	}
	return true, err
}

func (r *replState) handleInteractiveInterrupt() {
	hadBuffer := r.buf.Active() || r.session.HasQueuedPaste()
	r.buf.Reset()
	r.session.ClearPasteQueue()
	if hadBuffer && !r.cfg.SuppressEditOutput {
		if clean := sanitizeTerminalMultiline(r.text.BufferCanceled); strings.TrimSpace(clean) != "" {
			_, _ = io.WriteString(r.stderr, r.stderrStyle.Muted(clean)+"\n")
		}
	}
}

func (r *replState) writeInteractiveSyntaxError(err error) {
	switch {
	case domi18n.HasErrorID(err, i18n.KeySFTPPasteTooLarge):
		r.writeErrorText(r.text.FormatScriptLimit(r.maxScriptBytes))
	case domi18n.HasErrorID(err, i18n.KeySFTPLineTooLong):
		r.writeErrorText(r.text.FormatLineTooLong(r.maxLineBytes))
	default:
		r.writeErrorText(r.renderErr(err))
	}
}

func (r *replState) mapInteractiveSyntaxError(err error) error {
	switch {
	case domi18n.HasErrorID(err, i18n.KeySFTPPasteTooLarge):
		return scriptLimitExceededErr(satAddInt(r.maxScriptBytes, 1), r.maxScriptBytes)
	case domi18n.HasErrorID(err, i18n.KeySFTPLineTooLong):
		return scriptLimitExceededErr(satAddInt(r.maxLineBytes, 1), r.maxLineBytes)
	default:
		return err
	}
}

func (r *replState) buildInteractiveLineEditConfig() lineedit.Config {
	var compFn lineedit.CompleteFunc
	if !r.buf.Active() {
		compFn = r.completeMeta
	}
	return lineedit.Config{
		Prompt:                r.currentPrompt(),
		MaxLineBytes:          r.maxLineBytes,
		MaxPasteBytes:         satAddInt(r.maxScriptBytes, 1),
		History:               r.hist,
		Complete:              compFn,
		ErrSyntax:             ErrSyntax,
		Localizer:             r.cfg.Localizer,
		Session:               r.session,
		DisconnectCh:          r.cfg.DisconnectCh,
		Style:                 r.editStyle(),
		SuppressOutput:        r.cfg.SuppressEditOutput,
		PreservePasteNewlines: true,
	}
}

func (r *replState) readOneInteractiveLine(ctx context.Context) (lineedit.Result, bool, error) {
	var res lineedit.Result
	var limitExceeded bool
	interrupted, err := runWithInterrupt(ctx, r.cfg.InterruptCh, func(runCtx context.Context) error {
		return r.cfg.RawTerminal.WithRaw(runCtx, func(term RawTermHandle) error {
			return r.readInteractiveBatchInRaw(runCtx, term, &res, &limitExceeded)
		})
	})
	if err != nil {
		return lineedit.Result{}, false, err
	}
	if res.Disconnected || r.isDisconnected() {
		return lineedit.Result{Disconnected: true}, false, nil
	}
	if interrupted {
		return lineedit.Result{Interrupted: true}, false, nil
	}
	if limitExceeded {
		return lineedit.Result{}, true, nil
	}
	return res, false, nil
}

func (r *replState) readInteractiveBatchInRaw(
	runCtx context.Context,
	//xops:borrowed
	term RawTermHandle,
	outRes *lineedit.Result,
	limitExceeded *bool,
) error {
	for {
		res, rErr := lineedit.ReadLine(runCtx, r.buildInteractiveLineEditConfig(), term)
		if rErr != nil {
			return rErr
		}
		*outRes = res
		if res.Disconnected || res.Interrupted || res.EOF || !r.session.HasQueuedPaste() {
			return nil
		}
		if r.wouldExceedScriptLimit(res.Line) {
			*limitExceeded = true
			return nil
		}
		_, _ = r.buf.FeedPasteLine(res.Line, true)
	}
}

func (r *replState) runBatchLoop(ctx context.Context) error {
	r.batchReader = bufio.NewReaderSize(r.stdin, 4096)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if r.isDisconnected() {
			return ErrDisconnected
		}
		done, err := r.stepBatchLine(ctx)
		if err != nil {
			return err
		}
		if done {
			return nil
		}
	}
}

func (r *replState) stepBatchLine(ctx context.Context) (bool, error) {
	line, eof, tooLong, err := readBoundedLine(r.batchReader, r.maxLineBytes)
	if err != nil {
		if ctx.Err() != nil {
			return true, ctx.Err()
		}
		return true, err
	}
	if tooLong {
		r.buf.Reset()
		r.writeErrorText(r.text.FormatLineTooLong(r.maxLineBytes))
		if r.cfg.BatchStopOnError {
			return true, markReported(scriptLimitExceededErr(satAddInt(r.maxLineBytes, 1), r.maxLineBytes))
		}
		// Fail closed in non-TTY batch mode: a dropped line could have opened a
		// heredoc or line continuation, so subsequent lines cannot safely be parsed.
		return true, nil
	}
	if eof && len(line) == 0 {
		return true, r.finishActiveBufferAtEOF()
	}
	quit, fatalErr := r.processLine(ctx, line, false)
	if fatalErr != nil {
		return true, fatalErr
	}
	if quit || eof {
		if eof && !quit {
			return true, r.finishActiveBufferAtEOF()
		}
		r.buf.Reset()
		return true, nil
	}
	return false, nil
}

func (r *replState) finishActiveBufferAtEOF() error {
	if !r.buf.Active() {
		return nil
	}
	r.buf.Reset()
	r.writeWarnText(r.text.IncompleteEOF)
	if r.cfg.BatchStopOnError {
		return markReported(i18n.EF(ErrSyntax, i18n.KeyCLIExecREPLIncompleteEOF))
	}
	return nil
}

func (r *replState) processLine(ctx context.Context, line string, morePasteQueued bool) (quit bool, fatalErr error) {
	if !r.buf.Active() && !morePasteQueued {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			return false, nil
		}
		if trimmed == "exit" || trimmed == "quit" {
			return true, nil
		}
		if strings.HasPrefix(trimmed, ":") {
			leftTrimmed := strings.TrimLeftFunc(line, unicode.IsSpace)
			return r.handleMetaCommand(ctx, line, leftTrimmed)
		}
	}
	return r.feedAndMaybeExecute(ctx, line, morePasteQueued, "")
}

func (r *replState) handleScriptLimitExceeded() (bool, error) {
	r.buf.Reset()
	r.session.ClearPasteQueue()
	r.writeErrorText(r.text.FormatScriptLimit(r.maxScriptBytes))
	if r.cfg.BatchStopOnError {
		return true, markReported(scriptLimitExceededErr(satAddInt(r.maxScriptBytes, 1), r.maxScriptBytes))
	}
	if !r.isInteractiveTTY() {
		return true, nil
	}
	return false, nil
}

func (r *replState) feedAndMaybeExecute(ctx context.Context, line string, morePasteQueued bool, histOverride string) (bool, error) {
	if r.wouldExceedScriptLimit(line) {
		return r.handleScriptLimitExceeded()
	}
	var block string
	var complete bool
	if morePasteQueued {
		block, complete = r.buf.FeedPasteLine(line, true)
	} else {
		block, complete = r.buf.FeedLine(line)
	}
	if !complete {
		return false, nil
	}
	if strings.TrimSpace(block) == "" {
		return false, nil
	}

	isMultiline := strings.ContainsRune(block, '\n')
	if isMultiline {
		r.lastScript = block
	} else {
		histLine := block
		if histOverride != "" {
			histLine = histOverride
		}
		if len(histLine) > DefaultMaxHistoryEntryBytes {
			r.lastScript = block
		} else {
			r.recordHistoryLine(ctx, histLine)
		}
	}

	kind := r.resolveSubmissionKind(block)
	return false, r.executeSubmission(ctx, Submission{
		Kind:           kind,
		Text:           block,
		StreamOverride: r.streamOverride,
	})
}

func (r *replState) wouldExceedScriptLimit(line string) bool {
	sep := 0
	if r.buf.Active() {
		sep = 1
	}
	return len(line) > r.maxScriptBytes-r.buf.ByteLen()-sep
}

func (r *replState) resolveSubmissionKind(block string) SubmissionKind {
	switch r.mode {
	case SubmitCommand:
		return SubmitCommand
	case SubmitScript:
		return SubmitScript
	default:
		if strings.ContainsRune(block, '\n') {
			return SubmitScript
		}
		return SubmitCommand
	}
}

func (r *replState) executeSubmission(ctx context.Context, sub Submission) error {
	drainInterrupts(r.cfg.InterruptCh)
	defer drainInterrupts(r.cfg.InterruptCh)

	_, err := runWithInterrupt(ctx, r.cfg.InterruptCh, func(runCtx context.Context) error {
		return r.cfg.Execute(runCtx, sub)
	})
	if err == nil {
		if r.isDisconnected() {
			return ErrDisconnected
		}
		return nil
	}
	if isFatalREPLExecError(err) {
		return err
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	r.writeErrorText(r.renderErr(err))
	if r.cfg.BatchStopOnError {
		return markReported(err)
	}
	return nil
}

func isFatalREPLExecError(err error) bool {
	return errors.Is(err, engine.ErrEngineHalted) ||
		errors.Is(err, engine.ErrEngineClosed) ||
		errors.Is(err, ErrDisconnected) ||
		errors.Is(err, conc.ErrTaskPanicked)
}

func (r *replState) loadHistory(ctx context.Context) error {
	if r.cfg.NoHistory || r.cfg.HistoryStore == nil {
		return nil
	}
	var lines []string
	interrupted, err := runWithInterrupt(ctx, r.cfg.InterruptCh, func(runCtx context.Context) error {
		loadCtx, cancel := context.WithTimeout(runCtx, historyLoadTimeout)
		defer cancel()
		loaded, loadErr := r.cfg.HistoryStore.Load(loadCtx)
		if loadErr != nil {
			return loadErr
		}
		lines = loaded
		return nil
	})
	if ctx.Err() != nil {
		if errors.Is(err, context.Canceled) {
			return err
		}
		return ctx.Err()
	}
	if interrupted {
		return context.Canceled
	}
	if err != nil {
		r.writeWarnText(r.text.FormatHistoryLoad(r.renderErr(err)))
		return nil
	}
	r.hist = history.New(history.DefaultMaxLines, lines)
	return nil
}

func (r *replState) recordHistoryLine(ctx context.Context, raw string) {
	if !r.isInteractiveTTY() || r.hist == nil || len(raw) > DefaultMaxHistoryEntryBytes {
		return
	}
	if r.hist.QueuePending(raw) {
		r.flushPendingHistory(ctx)
	}
}

func (r *replState) flushPendingHistory(ctx context.Context) {
	if r.cfg.NoHistory || r.cfg.HistoryStore == nil || r.hist == nil {
		return
	}
	pending := r.hist.TakePending()
	if len(pending) == 0 {
		return
	}
	var merged []string
	interrupted, err := runWithInterrupt(ctx, r.cfg.InterruptCh, func(runCtx context.Context) error {
		saveCtx, cancel := context.WithTimeout(runCtx, historySaveTimeout)
		defer cancel()
		m, saveErr := r.cfg.HistoryStore.AppendAndMerge(saveCtx, pending)
		if saveErr != nil {
			return saveErr
		}
		merged = m
		return nil
	})
	if interrupted {
		r.hist.RequeuePending(pending)
		return
	}
	if err != nil {
		r.hist.RequeuePending(pending)
		if ctx.Err() == nil {
			r.writeWarnText(r.text.FormatHistorySave(r.renderErr(err)))
		}
		return
	}
	r.hist.SyncFromDisk(merged)
}

func (r *replState) flushPendingHistoryOnExit(ctx context.Context) {
	if r.cfg.NoHistory || r.cfg.HistoryStore == nil || r.hist == nil {
		return
	}
	pending := r.hist.TakePending()
	if len(pending) == 0 {
		return
	}
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), historySaveTimeout)
	defer cancel()
	merged, err := r.cfg.HistoryStore.AppendAndMerge(saveCtx, pending)
	if err != nil {
		r.hist.RequeuePending(pending)
		r.writeWarnText(r.text.FormatHistorySave(r.renderErr(err)))
		return
	}
	r.hist.SyncFromDisk(merged)
}

func (r *replState) isDisconnected() bool {
	return isChannelClosed(r.cfg.DisconnectCh)
}

func (r *replState) renderErr(err error) string {
	if err == nil {
		return ""
	}
	if r.cfg.Localizer != nil && r.cfg.Localizer.IsValid() {
		return r.cfg.Localizer.RenderError(err)
	}
	return err.Error()
}

func sanitizeTerminalMultiline(msg string) string {
	clean := security.StripTerminalEscapes(msg, security.TerminalStripOptions{PreserveNewlines: true})
	clean = strings.ReplaceAll(clean, "\r\n", "\n")
	return strings.ReplaceAll(clean, "\r", "")
}

func (r *replState) writeErrorText(msg string) {
	clean := sanitizeTerminalMultiline(msg)
	_, _ = io.WriteString(r.stderr, r.stderrStyle.Error(clean)+"\n")
}

func (r *replState) writeWarnText(msg string) {
	clean := sanitizeTerminalMultiline(msg)
	_, _ = io.WriteString(r.stderr, r.stderrStyle.Warn(clean)+"\n")
}

func (r *replState) writeNoticeText(msg string) {
	clean := sanitizeTerminalMultiline(msg)
	_, _ = io.WriteString(r.stderr, r.stderrStyle.Muted(clean)+"\n")
}

func (r *replState) writeInfoLine(msg string) {
	clean := sanitizeTerminalMultiline(msg)
	_, _ = io.WriteString(r.stdout, clean+"\n")
}
