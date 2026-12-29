package execrepl

import (
	"bufio"
	"context"
	"errors"
	"io"
	"math"
	"strings"
	"sync/atomic"

	"github.com/wentf9/xops-cli/core/conc"
	"github.com/wentf9/xops-cli/core/domain/algebraic"
	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/engine"
	"github.com/wentf9/xops-cli/internal/entry/internal/lineedit"
	"github.com/wentf9/xops-cli/internal/i18n"
	"github.com/wentf9/xops-cli/internal/termstyle"
)

const (
	DefaultMaxScriptBytes = 1 << 20
	defaultPromptLine     = "> "
)

// PromptConfig configures single-shot interactive multiline script reading.
type PromptConfig struct {
	Stdin          io.Reader
	PromptOut      io.Writer
	RawTerminal    RawTerminal
	Session        *lineedit.SessionState
	Style          termstyle.Styler
	BannerStyle    algebraic.Option[termstyle.Styler]
	Localizer      *i18n.Localizer
	Banner         string
	LinePrompt     string
	MaxBytes       int
	MaxPasteBytes  int
	SuppressOutput bool
	InterruptCh    <-chan struct{}
	DisconnectCh   <-chan struct{}
}

// ReadPromptScript reads a multiline script until EOF (Ctrl-D on an empty line, or
// stream EOF) and returns ("", true, nil) on Ctrl-C / InterruptCh cancellation. When the
// accumulated script exceeds MaxBytes (default 1 MiB), it fails closed with engine.ErrLimitExceeded.
func ReadPromptScript(ctx context.Context, cfg PromptConfig) (script string, canceled bool, err error) {
	if ctx == nil {
		return "", false, ErrNilContext
	}
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	if isChannelClosed(cfg.DisconnectCh) {
		return "", false, ErrDisconnected
	}
	if consumeInterruptPulse(cfg.InterruptCh) {
		if cfg.Session != nil {
			cfg.Session.ClearPasteQueue()
		}
		return "", true, nil
	}
	maxBytes := cfg.MaxBytes
	if maxBytes <= 0 {
		maxBytes = DefaultMaxScriptBytes
	}
	if !cfg.SuppressOutput && cfg.Banner != "" && cfg.PromptOut != nil {
		if clean := sanitizeTerminalMultiline(cfg.Banner); strings.TrimSpace(clean) != "" {
			bannerStyle := cfg.BannerStyle.OrElse(cfg.Style)
			_, _ = io.WriteString(cfg.PromptOut, bannerStyle.Hint(clean)+"\n")
		}
	}
	if cfg.RawTerminal != nil && cfg.RawTerminal.IsTTY() {
		return readPromptTTY(ctx, cfg, maxBytes)
	}
	return readPromptReader(ctx, cfg, maxBytes)
}

type promptAccum struct {
	lines      []string
	totalBytes int
	maxBytes   int
	canceled   bool
}

func (a *promptAccum) appendLine(line string) error {
	nextTotal, err := checkScriptAppendSize(a.totalBytes, len(a.lines), len(line), a.maxBytes)
	if err != nil {
		return err
	}
	a.totalBytes = nextTotal
	a.lines = append(a.lines, line)
	return nil
}

func (a *promptAccum) sepBytes() int {
	if len(a.lines) > 0 {
		return 1
	}
	return 0
}

func readPromptTTY(ctx context.Context, cfg PromptConfig, maxBytes int) (string, bool, error) {
	session := cfg.Session
	if session == nil {
		session = lineedit.NewSessionState()
	}
	leCfg := buildPromptLineEditConfig(cfg, session, maxBytes)
	pasteLimit := effectivePromptPasteLimit(cfg.MaxPasteBytes, maxBytes)
	acc := promptAccum{maxBytes: maxBytes}

	interrupted, err := runWithInterrupt(ctx, cfg.InterruptCh, func(runCtx context.Context) error {
		return cfg.RawTerminal.WithRaw(runCtx, func(term RawTermHandle) error {
			return runPromptTTYLoop(runCtx, leCfg, session, term, &acc, pasteLimit)
		})
	})
	if err != nil {
		session.ClearPasteQueue()
		return "", false, err
	}
	if isChannelClosed(cfg.DisconnectCh) {
		session.ClearPasteQueue()
		return "", false, ErrDisconnected
	}
	if interrupted || acc.canceled {
		session.ClearPasteQueue()
		return "", true, nil
	}
	return finalizePromptLines(acc.lines), false, nil
}

func buildPromptLineEditConfig(cfg PromptConfig, session *lineedit.SessionState, maxBytes int) lineedit.Config {
	prompt := cfg.LinePrompt
	if prompt == "" {
		prompt = defaultPromptLine
	}
	maxPaste := cfg.MaxPasteBytes
	if maxPaste <= 0 {
		maxPaste = satAddInt(maxBytes, 1)
	}
	return lineedit.Config{
		Prompt:                prompt,
		MaxLineBytes:          satAddInt(maxBytes, 1),
		MaxPasteBytes:         maxPaste,
		ErrSyntax:             ErrSyntax,
		Localizer:             cfg.Localizer,
		Session:               session,
		DisconnectCh:          cfg.DisconnectCh,
		Style:                 cfg.Style,
		SuppressOutput:        cfg.SuppressOutput,
		PreservePasteNewlines: true,
	}
}

func effectivePromptPasteLimit(maxPasteBytes, maxBytes int) int {
	if maxPasteBytes > 0 && maxPasteBytes < maxBytes {
		return maxPasteBytes
	}
	return maxBytes
}

func runPromptTTYLoop(
	ctx context.Context,
	leCfg lineedit.Config,
	session *lineedit.SessionState,
	//xops:borrowed
	term RawTermHandle,
	acc *promptAccum,
	pasteLimit int,
) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		res, err := lineedit.ReadLine(ctx, leCfg, term)
		if err != nil {
			return mapPromptReadErr(err, session, acc.maxBytes, pasteLimit)
		}
		done, err := applyPromptTTYResult(res, session, acc)
		if err != nil {
			return err
		}
		if done {
			return nil
		}
	}
}

func mapPromptReadErr(err error, session *lineedit.SessionState, maxBytes, pasteLimit int) error {
	if domi18n.HasErrorID(err, i18n.KeySFTPPasteTooLarge) {
		session.ClearPasteQueue()
		return scriptLimitExceededErr(satAddInt(pasteLimit, 1), pasteLimit)
	}
	if domi18n.HasErrorID(err, i18n.KeySFTPLineTooLong) {
		session.ClearPasteQueue()
		return scriptLimitExceededErr(satAddInt(maxBytes, 1), maxBytes)
	}
	return err
}

func applyPromptTTYResult(res lineedit.Result, session *lineedit.SessionState, acc *promptAccum) (done bool, err error) {
	if res.Disconnected {
		session.ClearPasteQueue()
		return true, ErrDisconnected
	}
	if res.Interrupted {
		session.ClearPasteQueue()
		acc.canceled = true
		return true, nil
	}
	if res.EOF {
		if len(res.Line) > 0 {
			if err := acc.appendLine(res.Line); err != nil {
				session.ClearPasteQueue()
				return true, err
			}
		}
		return true, nil
	}
	if err := acc.appendLine(res.Line); err != nil {
		session.ClearPasteQueue()
		return true, err
	}
	return false, nil
}

func readPromptReader(ctx context.Context, cfg PromptConfig, maxBytes int) (string, bool, error) {
	if cfg.Stdin == nil {
		return "", false, nil
	}
	br, ok := cfg.Stdin.(*bufio.Reader)
	if !ok {
		br = bufio.NewReaderSize(cfg.Stdin, 4096)
	}
	acc := promptAccum{maxBytes: maxBytes}
	interrupted, err := runWithInterrupt(ctx, cfg.InterruptCh, func(runCtx context.Context) error {
		for {
			if err := runCtx.Err(); err != nil {
				return err
			}
			if isChannelClosed(cfg.DisconnectCh) {
				return ErrDisconnected
			}
			done, err := stepPromptReaderLine(runCtx, br, &acc)
			if err != nil {
				return err
			}
			if done {
				return nil
			}
		}
	})
	if err != nil {
		return "", false, err
	}
	if isChannelClosed(cfg.DisconnectCh) {
		return "", false, ErrDisconnected
	}
	if interrupted {
		return "", true, nil
	}
	return finalizePromptLines(acc.lines), false, nil
}

func stepPromptReaderLine(ctx context.Context, br *bufio.Reader, acc *promptAccum) (done bool, err error) {
	sep := acc.sepBytes()
	remaining := acc.maxBytes - acc.totalBytes - sep
	if remaining < 0 {
		return checkReaderEOFAtLimit(ctx, br, satAddInt(acc.totalBytes, sep), acc.maxBytes)
	}
	line, eof, tooLong, rErr := readBoundedLine(br, remaining)
	if rErr != nil {
		if ctx.Err() != nil {
			return true, ctx.Err()
		}
		return true, rErr
	}
	if tooLong {
		return true, scriptLimitExceededErr(satAddInt(acc.maxBytes, 1), acc.maxBytes)
	}
	if eof && len(line) == 0 {
		return true, nil
	}
	if err := acc.appendLine(line); err != nil {
		return true, err
	}
	return eof, nil
}

func checkReaderEOFAtLimit(ctx context.Context, br *bufio.Reader, nextSize, maxBytes int) (done bool, err error) {
	_, peekErr := br.Peek(1)
	if errors.Is(peekErr, io.EOF) {
		return true, nil
	}
	if peekErr != nil {
		if ctx.Err() != nil {
			return true, ctx.Err()
		}
		return true, peekErr
	}
	return true, scriptLimitExceededErr(nextSize, maxBytes)
}

func readBoundedLine(r *bufio.Reader, maxBytes int) (line string, eof, tooLong bool, err error) {
	// Allow up to maxBytes+2 raw bytes before stripping trailing \r\n so an exact
	// maxBytes line terminated by CRLF is accepted without over-reading unbounded data.
	rawCap := satAddInt(maxBytes, 2)
	var b strings.Builder
	for {
		chunk, rErr := r.ReadSlice('\n')
		if len(chunk) > rawCap-b.Len() {
			b.Reset()
			if errors.Is(rErr, bufio.ErrBufferFull) {
				return "", false, true, nil
			}
			if rErr != nil && !errors.Is(rErr, io.EOF) {
				return "", false, false, rErr
			}
			return "", errors.Is(rErr, io.EOF), true, nil
		}
		b.Write(chunk)
		if errors.Is(rErr, bufio.ErrBufferFull) {
			continue
		}
		if rErr != nil && !errors.Is(rErr, io.EOF) {
			return "", false, false, rErr
		}
		isEOF := errors.Is(rErr, io.EOF)
		out := strings.TrimSuffix(b.String(), "\n")
		out = strings.TrimSuffix(out, "\r")
		if len(out) > maxBytes {
			return "", isEOF, true, nil
		}
		return out, isEOF, false, nil
	}
}

func checkScriptAppendSize(totalBytes, existingLines, lineLen, maxBytes int) (int, error) {
	sep := 0
	if existingLines > 0 {
		sep = 1
	}
	if lineLen > maxBytes-totalBytes-sep {
		return 0, scriptLimitExceededErr(satAddInt(satAddInt(totalBytes, sep), lineLen), maxBytes)
	}
	return totalBytes + sep + lineLen, nil
}

func satAddInt(a, b int) int {
	if b > 0 && a > math.MaxInt-b {
		return math.MaxInt
	}
	if b < 0 && a < math.MinInt-b {
		return math.MinInt
	}
	return a + b
}

func scriptLimitExceededErr(size, limit int) error {
	return domi18n.EF(
		engine.ErrLimitExceeded,
		domi18n.KeyCommonSizeLimit,
		domi18n.Str("kind", "script"),
		domi18n.Int("size", size),
		domi18n.Int("limit", limit),
	)
}

func finalizePromptLines(lines []string) string {
	if len(lines) == 0 {
		return ""
	}
	joined := strings.Join(lines, "\n")
	if strings.TrimSpace(joined) == "" {
		return ""
	}
	return joined
}

//xops:syncclosure
func runWithInterrupt(
	ctx context.Context,
	interruptCh <-chan struct{},
	fn func(runCtx context.Context) error,
) (interrupted bool, err error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if interruptCh == nil {
		return false, fn(ctx)
	}
	if consumeInterruptPulse(interruptCh) {
		return true, nil
	}
	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()

	var gotInterrupt atomic.Bool
	var fnErr error
	nErr := conc.RunScoped(ctx, func(_ context.Context, n *conc.Nursery) error {
		stopWatch := make(chan struct{})
		defer close(stopWatch)
		if wErr := n.Go(func(wCtx context.Context) error {
			select {
			case <-stopWatch:
			case <-wCtx.Done():
			case _, ok := <-interruptCh:
				if ok {
					gotInterrupt.Store(true)
					cancelRun()
				}
			}
			return nil
		}); wErr != nil {
			return wErr
		}
		fnErr = fn(runCtx)
		return nil
	})
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if nErr != nil {
		return false, nErr
	}
	if fnErr != nil && firstNonCancelError(fnErr) != nil {
		return false, fnErr
	}
	if gotInterrupt.Load() {
		return true, nil
	}
	if fnErr != nil {
		return false, fnErr
	}
	return false, nil
}

type multiUnwrapper interface {
	Unwrap() []error
}

func firstNonCancelError(err error) error {
	if err == nil {
		return nil
	}
	stack := []error{err}
	sawCancel := false
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if cur == nil {
			continue
		}
		if multi, ok := cur.(multiUnwrapper); ok {
			pushed := false
			for _, child := range multi.Unwrap() {
				if child != nil {
					stack = append(stack, child)
					pushed = true
				}
			}
			if pushed {
				continue
			}
		} else if inner := errors.Unwrap(cur); inner != nil {
			stack = append(stack, inner)
			continue
		}
		if !errors.Is(cur, context.Canceled) {
			return cur
		}
		sawCancel = true
	}
	if !sawCancel {
		return err
	}
	return nil
}

func consumeInterruptPulse(ch <-chan struct{}) bool {
	if ch == nil {
		return false
	}
	select {
	case _, ok := <-ch:
		return ok
	default:
		return false
	}
}

func drainInterrupts(ch <-chan struct{}) {
	if ch == nil {
		return
	}
	for {
		select {
		case _, ok := <-ch:
			if !ok {
				return
			}
		default:
			return
		}
	}
}

func isChannelClosed(ch <-chan struct{}) bool {
	if ch == nil {
		return false
	}
	select {
	case <-ch:
		return true
	default:
		return false
	}
}
