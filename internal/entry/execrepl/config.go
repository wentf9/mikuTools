package execrepl

import (
	"context"
	"errors"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/internal/entry/internal/history"
	"github.com/wentf9/xops-cli/internal/entry/internal/lineedit"
	"github.com/wentf9/xops-cli/internal/entry/internal/termkit"
	"github.com/wentf9/xops-cli/internal/i18n"
	"github.com/wentf9/xops-cli/internal/termstyle"
)

const (
	DefaultMaxHistoryEntryBytes = 16 << 10

	defaultMaxLineBytes        = 1 << 20
	historyLoadTimeout         = 5 * time.Second
	historySaveTimeout         = 5 * time.Second
	clearScreenAndHome         = "\x1b[2J\x1b[H"
	defaultPromptPrivTag       = "priv"
	maxPrimaryPromptTargetCols = 40
)

var (
	ErrNilContext    = domi18n.Sentinel(domi18n.KeyCommonNilContext)
	ErrInvalidConfig = domi18n.Sentinel(domi18n.KeyCommonInvalidArgument)
	ErrSyntax        = i18n.Sentinel(i18n.KeySFTPSyntax)
	ErrDisconnected  = i18n.Sentinel(i18n.KeySFTPSessionDisconnected)

	_ lineedit.TermHandle = (RawTermHandle)(nil)
)

type reportedError struct {
	err error
}

func (e reportedError) Error() string {
	return e.err.Error()
}

func (e reportedError) Unwrap() error {
	return e.err
}

func (e reportedError) LocalizableView() domi18n.ErrorNode {
	return domi18n.ErrorNode{Cause: e.err}
}

func markReported(err error) error {
	if err == nil || IsReportedError(err) {
		return err
	}
	return reportedError{err: err}
}

// IsReportedError reports whether err was already rendered to the REPL's stderr
// stream by Run before being returned to the caller.
func IsReportedError(err error) bool {
	_, ok := errors.AsType[reportedError](err)
	return ok
}

// RawTermHandle matches lineedit.TermHandle for raw TTY I/O.
type RawTermHandle interface {
	ReadContext(ctx context.Context, p []byte) (int, error)
	io.Writer
	Size() (cols, rows int, ok bool)
	ResizeEvents() <-chan struct{}
}

// RawTerminal abstracts TTY probing, sizing, and scoped raw terminal mode.
type RawTerminal interface {
	IsTTY() bool
	Size() (cols, rows int, ok bool)
	//xops:syncclosure
	//xops:borrowed
	WithRaw(ctx context.Context, fn func(term RawTermHandle) error) error
}

// HistoryStore loads and atomically merges persisted single-line REPL history.
type HistoryStore interface {
	Load(ctx context.Context) ([]string, error)
	AppendAndMerge(ctx context.Context, pending []string) ([]string, error)
}

// EditFunc opens an external editor pre-filled with initialDraft and returns the
// extracted script text and whether the user confirmed execution (ok == false on cancel).
type EditFunc func(ctx context.Context, initialDraft string) (script string, ok bool, err error)

// ExecuteFunc runs a single REPL submission against the configured target(s).
type ExecuteFunc func(ctx context.Context, sub Submission) error

// SubmissionKind classifies how a REPL submission should be executed.
type SubmissionKind uint8

const (
	SubmitAuto SubmissionKind = iota
	SubmitCommand
	SubmitScript
	SubmitArgv
)

// String returns the canonical name of the submission kind.
func (k SubmissionKind) String() string {
	switch k {
	case SubmitAuto:
		return "auto"
	case SubmitCommand:
		return "command"
	case SubmitScript:
		return "script"
	case SubmitArgv:
		return "argv"
	default:
		return "unknown"
	}
}

// Submission carries a command, multiline script, or argv payload to ExecuteFunc.
type Submission struct {
	Kind           SubmissionKind
	Text           string
	Argv           []string
	StreamOverride algebraic.Option[bool]
}

// Messages allows callers to inject localized user-facing REPL text while keeping
// sensible English defaults when individual fields are omitted.
type Messages struct {
	Welcome             string
	Bye                 string
	Help                string
	ScriptBanner        string
	ScriptCanceled      string
	ScriptEmpty         string
	BufferCanceled      string
	IncompleteEOF       string
	EditUnavailable     string
	EditCanceled        string
	StreamBatchOnly     string
	PromptPrivTag       string
	PromptContinue      string
	UsageArgv           string
	UsageEdit           string
	UsageScript         string
	UsageMode           string
	UsageStream         string
	UsageExec           string
	FormatMode          func(mode string) string
	FormatModeSet       func(mode string) string
	FormatInvalidMode   func(value string) string
	FormatStream        func(enabled bool) string
	FormatStreamSet     func(enabled bool) string
	FormatInvalidStream func(value string) string
	FormatPromptHeredoc func(delim string) string
	FormatUnknownMeta   func(cmd string) string
	FormatInvalidArgv   func(errText string) string
	FormatHistoryLoad   func(errText string) string
	FormatHistorySave   func(errText string) string
	FormatLineTooLong   func(maxBytes int) string
	FormatScriptLimit   func(maxBytes int) string
}

// Config configures the interactive Exec REPL.
type Config struct {
	TargetLabel    string
	TargetsSummary string
	Privileged     bool
	IsBatch        bool
	InitialStream  bool
	InitialMode    SubmissionKind

	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer

	RawTerminal        RawTerminal
	StdoutIsTTY        bool
	StderrIsTTY        bool
	StdoutStyle        termstyle.Styler
	StderrStyle        termstyle.Styler
	SuppressEditOutput bool

	HistoryStore   HistoryStore
	NoHistory      bool
	MaxLineBytes   int
	MaxScriptBytes int

	EditScript EditFunc
	Execute    ExecuteFunc

	BatchStopOnError bool
	InterruptCh      <-chan struct{}
	DisconnectCh     <-chan struct{}
	Localizer        *i18n.Localizer
	Text             Messages
}

// MergeHistoryLines merges persisted disk history with newly queued session entries.
func MergeHistoryLines(diskLines, pending []string, maxLines int) []string {
	return history.MergeLines(diskLines, pending, maxLines)
}

// FormatPrompt builds the sanitized primary prompt for the given target label and privilege state.
func FormatPrompt(targetLabel string, privileged bool) string {
	return formatPromptWithPrivTag(targetLabel, privileged, defaultPromptPrivTag)
}

func formatPromptWithPrivTag(targetLabel string, privileged bool, privTag string) string {
	clean := truncatePromptSegment(termkit.SanitizeTrimmed(targetLabel), maxPrimaryPromptTargetCols)
	cleanPriv := truncatePromptSegment(termkit.SanitizeTrimmed(privTag), maxPrimaryPromptTargetCols)
	if cleanPriv == "" {
		cleanPriv = defaultPromptPrivTag
	}
	if clean == "" {
		if privileged {
			return "xops(" + cleanPriv + ")> "
		}
		return "xops> "
	}
	if privileged {
		return "xops(" + clean + ":" + cleanPriv + ")> "
	}
	return "xops(" + clean + ")> "
}

func validateConfig(cfg Config) error {
	if cfg.Stdout == nil {
		return domi18n.EF(ErrInvalidConfig, domi18n.KeyCommonFieldNil, domi18n.Str("field", "Stdout"))
	}
	if cfg.Stderr == nil {
		return domi18n.EF(ErrInvalidConfig, domi18n.KeyCommonFieldNil, domi18n.Str("field", "Stderr"))
	}
	if cfg.Execute == nil {
		return domi18n.EF(ErrInvalidConfig, domi18n.KeyCommonFieldNil, domi18n.Str("field", "Execute"))
	}
	switch cfg.InitialMode {
	case SubmitAuto, SubmitCommand, SubmitScript:
		return nil
	default:
		return domi18n.EF(ErrInvalidConfig, domi18n.KeyCommonFieldInvalid,
			domi18n.Str("field", "InitialMode"),
			domi18n.Str("value", cfg.InitialMode.String()),
		)
	}
}

func resolveMessages(in Messages) Messages {
	out := in
	resolveStaticMessages(&out)
	resolveFormatMessages(in, &out)
	return out
}

func resolveStaticMessages(out *Messages) {
	if out.Help == "" {
		out.Help = defaultHelpText()
	}
	if out.ScriptBanner == "" {
		out.ScriptBanner = "Enter script lines; press Ctrl-D on an empty line to run, Ctrl-C to cancel."
	}
	if out.ScriptCanceled == "" {
		out.ScriptCanceled = "script input canceled"
	}
	if out.ScriptEmpty == "" {
		out.ScriptEmpty = "script is empty; nothing executed"
	}
	if out.BufferCanceled == "" {
		out.BufferCanceled = "input canceled"
	}
	if out.IncompleteEOF == "" {
		out.IncompleteEOF = "unexpected EOF with incomplete multiline input; buffer discarded"
	}
	if out.EditUnavailable == "" {
		out.EditUnavailable = "external editor is not configured"
	}
	if out.EditCanceled == "" {
		out.EditCanceled = "edit canceled; nothing executed"
	}
	if out.StreamBatchOnly == "" {
		out.StreamBatchOnly = ":stream is only available in batch mode"
	}
	if out.PromptPrivTag == "" {
		out.PromptPrivTag = defaultPromptPrivTag
	}
	if out.PromptContinue == "" {
		out.PromptContinue = lineContinuationPrompt
	}
	if out.UsageArgv == "" {
		out.UsageArgv = "usage: :argv <cmd> [args...]"
	}
	if out.UsageEdit == "" {
		out.UsageEdit = "usage: :edit [-- <args...>]"
	}
	if out.UsageScript == "" {
		out.UsageScript = "usage: :script [-- <args...>]"
	}
	if out.UsageMode == "" {
		out.UsageMode = "usage: :mode [auto|command|script]"
	}
	if out.UsageStream == "" {
		out.UsageStream = "usage: :stream [on|off]"
	}
	if out.UsageExec == "" {
		out.UsageExec = "usage: :exec <raw command>"
	}
}

func resolveFormatMessages(in Messages, out *Messages) {
	if out.FormatMode == nil {
		out.FormatMode = func(mode string) string {
			return "mode: " + mode
		}
	}
	if out.FormatModeSet == nil {
		out.FormatModeSet = out.FormatMode
	}
	if out.FormatInvalidMode == nil {
		if in.UsageMode != "" {
			usage := out.UsageMode
			out.FormatInvalidMode = func(string) string { return usage }
		} else {
			out.FormatInvalidMode = func(value string) string {
				return "invalid mode " + lineedit.SanitizeDisplay(value) + " (expected: auto|command|script)"
			}
		}
	}
	if out.FormatStream == nil {
		out.FormatStream = func(enabled bool) string {
			if enabled {
				return "stream: on"
			}
			return "stream: off"
		}
	}
	if out.FormatStreamSet == nil {
		out.FormatStreamSet = out.FormatStream
	}
	if out.FormatInvalidStream == nil {
		if in.UsageStream != "" {
			usage := out.UsageStream
			out.FormatInvalidStream = func(string) string { return usage }
		} else {
			out.FormatInvalidStream = func(value string) string {
				return "invalid :stream value " + lineedit.SanitizeDisplay(value) + " (expected: on|off)"
			}
		}
	}
	if out.FormatPromptHeredoc == nil {
		out.FormatPromptHeredoc = defaultFormatPromptHeredoc
	}
	if out.FormatUnknownMeta == nil {
		out.FormatUnknownMeta = func(cmd string) string {
			return "unknown meta-command " + lineedit.SanitizeDisplay(cmd) + " (type :help for available commands, or :exec <raw> to run verbatim)"
		}
	}
	if out.FormatInvalidArgv == nil {
		out.FormatInvalidArgv = func(errText string) string {
			return "invalid :argv syntax: " + errText
		}
	}
	if out.FormatHistoryLoad == nil {
		out.FormatHistoryLoad = func(errText string) string {
			return "exec repl: failed to load history: " + errText
		}
	}
	if out.FormatHistorySave == nil {
		out.FormatHistorySave = func(errText string) string {
			return "exec repl: failed to save history: " + errText
		}
	}
	if out.FormatLineTooLong == nil {
		out.FormatLineTooLong = func(maxBytes int) string {
			return "input line exceeds maximum length of " + strconv.Itoa(maxBytes) + " bytes"
		}
	}
	if out.FormatScriptLimit == nil {
		out.FormatScriptLimit = func(maxBytes int) string {
			return "script exceeds maximum length of " + strconv.Itoa(maxBytes) + " bytes"
		}
	}
}

func defaultHelpText() string {
	return strings.Join([]string{
		"Exec REPL meta-commands:",
		"  :help, :?                  Show this help message",
		"  :edit [-- <args...>]       Edit a script in $EDITOR and execute it",
		"  :script [-- <args...>]     Read a multiline script until Ctrl-D on an empty line and execute it",
		"  :argv <cmd> [args...]      Execute a command with literal argv quoting",
		"  :mode [auto|command|script] Show or switch submission mode",
		"  :targets                   Show active execution targets",
		"  :stream [on|off]           Show or toggle live batch output streaming",
		"  :exec <raw>                Execute raw text verbatim (bypass meta-commands)",
		"  :clear                     Clear the terminal screen",
		"  :quit, :exit, :q           Exit the REPL (Ctrl-D also exits)",
	}, "\n")
}
