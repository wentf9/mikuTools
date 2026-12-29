package sys

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/wentf9/xops-cli/core/domain/execution"
	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	"github.com/wentf9/xops-cli/core/domain/security"
	"github.com/wentf9/xops-cli/core/ports"
	"github.com/wentf9/xops-cli/internal/i18n"
)

const (
	maxEditorCommandBytes = 4096
	windowsCmdMetaChars   = `&|<>^%!"()`
)

type executablePathResolver interface {
	LookPath(file string) (string, error)
}

type editorRuntimeOps struct {
	isWindows           bool
	fallbacks           []string
	isStreamTTY         func(any) bool
	allowControllingTTY func(stdin io.Reader, stdout, stderr io.Writer) bool
	openControllingTTY  func() (ports.InteractiveProcessIO, func() error, error)
	saveTerminalState   func(ports.InteractiveProcessIO) func()
	runInteractive      func(context.Context, ports.ProcessSpec, ports.InteractiveProcessIO) (execution.ExitStatus, error)
}

func defaultEditorRuntimeOps(proc *SystemProcess) editorRuntimeOps {
	isWindows, fallbacks := editorPlatformDefaultsOS()
	return editorRuntimeOps{
		isWindows:           isWindows,
		fallbacks:           fallbacks,
		isStreamTTY:         IsStreamTTY,
		allowControllingTTY: hasProcessStdioStream,
		openControllingTTY:  openEditorControllingTTYOS,
		saveTerminalState:   saveEditorTerminalStateOS,
		runInteractive:      proc.RunInteractive,
	}
}

type editorQuoteState uint8

const (
	editorQuoteNone editorQuoteState = iota
	editorQuoteSingle
	editorQuoteDouble
)

// ParseEditorCommand splits an editor command string into an executable and argument
// slice without invoking a shell. It supports single and double quotes, Unix backslash
// escaping, and Windows CommandLineToArgvW backslash-run handling before double quotes
// while preserving literal path backslashes, rejecting empty inputs, unclosed quotes,
// NUL bytes, CR/LF, and forbidden control characters.
func ParseEditorCommand(raw string, isWindows bool) (exe string, args []string, err error) {
	if raw == "" || len(raw) > maxEditorCommandBytes || hasForbiddenEditorRaw(raw) {
		return "", nil, invalidEditorFieldErr("editor")
	}
	tokens, err := splitEditorWords(raw, isWindows)
	if err != nil {
		return "", nil, err
	}
	if len(tokens) == 0 || tokens[0] == "" {
		return "", nil, invalidEditorFieldErr("editor")
	}
	if len(tokens) > 1 {
		args = tokens[1:]
	}
	return tokens[0], args, nil
}

func splitEditorWords(raw string, isWindows bool) ([]string, error) {
	var (
		tokens   []string
		buf      strings.Builder
		state    = editorQuoteNone
		hasToken bool
	)
	for i := 0; i < len(raw); {
		switch state {
		case editorQuoteNone:
			nextI, nextState, flush, err := stepEditorUnquoted(raw, i, isWindows, &buf, &hasToken)
			if err != nil {
				return nil, err
			}
			if flush {
				tokens = append(tokens, buf.String())
				buf.Reset()
				hasToken = false
			}
			i, state = nextI, nextState
		case editorQuoteSingle:
			nextI, nextState, err := stepEditorSingleQuoted(raw, i, &buf)
			if err != nil {
				return nil, err
			}
			i, state = nextI, nextState
		case editorQuoteDouble:
			nextI, nextState, err := stepEditorDoubleQuoted(raw, i, isWindows, &buf)
			if err != nil {
				return nil, err
			}
			i, state = nextI, nextState
		}
	}
	if state != editorQuoteNone {
		return nil, invalidEditorFieldErr("editor")
	}
	if hasToken {
		tokens = append(tokens, buf.String())
	}
	return tokens, nil
}

func stepEditorUnquoted(raw string, i int, isWindows bool, buf *strings.Builder, hasToken *bool) (int, editorQuoteState, bool, error) {
	switch raw[i] {
	case ' ', '\t':
		return i + 1, editorQuoteNone, *hasToken, nil
	case '\'':
		*hasToken = true
		return i + 1, editorQuoteSingle, false, nil
	case '"':
		*hasToken = true
		return i + 1, editorQuoteDouble, false, nil
	case '\\':
		*hasToken = true
		if isWindows {
			nextI, nextState := stepWindowsBackslashRun(raw, i, editorQuoteNone, buf)
			return nextI, nextState, false, nil
		}
		if i+1 >= len(raw) {
			return 0, editorQuoteNone, false, invalidEditorFieldErr("editor")
		}
		r, sz := utf8.DecodeRuneInString(raw[i+1:])
		if r == '\t' {
			return 0, editorQuoteNone, false, invalidEditorFieldErr("editor")
		}
		buf.WriteRune(r)
		return i + 1 + sz, editorQuoteNone, false, nil
	default:
		*hasToken = true
		r, sz := utf8.DecodeRuneInString(raw[i:])
		buf.WriteRune(r)
		return i + sz, editorQuoteNone, false, nil
	}
}

func stepEditorSingleQuoted(raw string, i int, buf *strings.Builder) (int, editorQuoteState, error) {
	if raw[i] == '\'' {
		return i + 1, editorQuoteNone, nil
	}
	r, sz := utf8.DecodeRuneInString(raw[i:])
	if r == '\t' {
		return 0, editorQuoteSingle, invalidEditorFieldErr("editor")
	}
	buf.WriteRune(r)
	return i + sz, editorQuoteSingle, nil
}

func stepEditorDoubleQuoted(raw string, i int, isWindows bool, buf *strings.Builder) (int, editorQuoteState, error) {
	switch raw[i] {
	case '"':
		return i + 1, editorQuoteNone, nil
	case '\\':
		if isWindows {
			nextI, nextState := stepWindowsBackslashRun(raw, i, editorQuoteDouble, buf)
			return nextI, nextState, nil
		}
		if i+1 < len(raw) {
			next := raw[i+1]
			if next == '"' || next == '\\' {
				buf.WriteByte(next)
				return i + 2, editorQuoteDouble, nil
			}
			buf.WriteByte('\\')
			return i + 1, editorQuoteDouble, nil
		}
		return 0, editorQuoteDouble, invalidEditorFieldErr("editor")
	default:
		r, sz := utf8.DecodeRuneInString(raw[i:])
		if r == '\t' {
			return 0, editorQuoteDouble, invalidEditorFieldErr("editor")
		}
		buf.WriteRune(r)
		return i + sz, editorQuoteDouble, nil
	}
}

func stepWindowsBackslashRun(raw string, i int, state editorQuoteState, buf *strings.Builder) (int, editorQuoteState) {
	j := i
	for j < len(raw) && raw[j] == '\\' {
		j++
	}
	k := j - i
	if j < len(raw) && raw[j] == '"' {
		buf.WriteString(raw[i : i+k/2])
		if k%2 == 1 {
			buf.WriteByte('"')
			return j + 1, state
		}
		if state == editorQuoteDouble {
			return j + 1, editorQuoteNone
		}
		return j + 1, editorQuoteDouble
	}
	buf.WriteString(raw[i:j])
	return j, state
}

func hasForbiddenEditorRaw(raw string) bool {
	if !utf8.ValidString(raw) {
		return true
	}
	for _, r := range raw {
		if r != '\t' && security.HasForbiddenStrictRune(r) {
			return true
		}
	}
	return false
}

// ResolveEditorCommand resolves the editor executable and arguments using
// $VISUAL -> $EDITOR -> platform fallbacks without invoking a shell.
// Bare executable names and fallback candidates are resolved through proc.LookPath,
// which consults the host process PATH (matching NewSystemEnv); callers pairing a
// custom EnvPort PATH with NewSystemProcess should pass an absolute executable path
// or inject a custom ProcessPort implementing LookPath.
func ResolveEditorCommand(env ports.EnvPort, proc ports.ProcessPort) (exe string, args []string, err error) {
	isWindows, fallbacks := editorPlatformDefaultsOS()
	return resolveEditorCommandForOS(env, proc, isWindows, fallbacks)
}

func resolveEditorCommandForOS(
	env ports.EnvPort,
	proc ports.ProcessPort,
	isWindows bool,
	fallbacks []string,
) (exe string, args []string, err error) {
	if err := checkProcessPortReady(proc); err != nil {
		return "", nil, err
	}
	raw, configured, err := lookupConfiguredEditor(env)
	if err != nil {
		return "", nil, err
	}
	if configured {
		rawExe, parsedArgs, err := ParseEditorCommand(raw, isWindows)
		if err != nil {
			return "", nil, err
		}
		resolvedExe, err := resolveEditorExecutable(rawExe, proc, isWindows)
		if err != nil {
			return "", nil, err
		}
		if isWindows {
			if err := validateWindowsBatchArgs(resolvedExe, parsedArgs, ""); err != nil {
				return "", nil, err
			}
		}
		return resolvedExe, parsedArgs, nil
	}
	return resolveFallbackEditor(proc, isWindows, fallbacks)
}

func isWindowsBatchExecutable(exe string) bool {
	lower := strings.ToLower(exe)
	return strings.HasSuffix(lower, ".cmd") || strings.HasSuffix(lower, ".bat")
}

func validateWindowsBatchArgs(exe string, args []string, targetPath string) error {
	if !isWindowsBatchExecutable(exe) {
		return nil
	}
	for _, arg := range args {
		if strings.ContainsAny(arg, windowsCmdMetaChars) {
			return invalidEditorFieldErr("editor")
		}
	}
	if targetPath != "" && strings.ContainsAny(targetPath, windowsCmdMetaChars) {
		return invalidEditorFieldErr("filePath")
	}
	return nil
}

func checkProcessPortReady(proc ports.ProcessPort) error {
	if proc == nil {
		return i18n.EF(ports.ErrInvalidArgument, i18n.KeyHostNilDependency, i18n.Str("field", "proc"))
	}
	if sp, ok := proc.(*SystemProcess); ok && (sp == nil || !sp.valid) {
		return i18n.EF(ports.ErrInvalidArgument, i18n.KeyHostNotInitialized, i18n.Str("component", "SystemProcess"))
	}
	return nil
}

func lookupConfiguredEditor(env ports.EnvPort) (raw string, found bool, err error) {
	if env == nil {
		return "", false, nil
	}
	for _, key := range []string{"VISUAL", "EDITOR"} {
		val, ok := env.LookupEnv(key)
		if !ok || val == "" {
			continue
		}
		if hasForbiddenEditorRaw(val) {
			return "", false, invalidEditorFieldErr(key)
		}
		if strings.Trim(val, " \t") == "" {
			continue
		}
		return val, true, nil
	}
	return "", false, nil
}

func resolveEditorExecutable(rawExe string, proc ports.ProcessPort, isWindows bool) (string, error) {
	if strings.ContainsAny(rawExe, `/\:`) || rawExe == "." || rawExe == ".." {
		return validateAbsoluteLocalPath(rawExe, "editor", isWindows)
	}
	if !isBareExecutableName(rawExe) {
		return "", invalidEditorFieldErr("editor")
	}
	lr, ok := proc.(executablePathResolver)
	if !ok {
		return "", domi18n.EF(ports.ErrUnsupported, domi18n.KeyCommonNotSupported, domi18n.Str("feature", "LookPath"))
	}
	resolved, err := lr.LookPath(rawExe)
	if err != nil {
		return "", err
	}
	return validateAbsoluteLocalPath(resolved, "editor", isWindows)
}

func resolveFallbackEditor(proc ports.ProcessPort, isWindows bool, fallbacks []string) (string, []string, error) {
	if len(fallbacks) == 0 {
		return "", nil, domi18n.EF(ports.ErrNotFound, domi18n.KeyCommonNotFound)
	}
	lr, ok := proc.(executablePathResolver)
	if !ok {
		return "", nil, domi18n.EF(ports.ErrUnsupported, domi18n.KeyCommonNotSupported, domi18n.Str("feature", "LookPath"))
	}
	for _, candidate := range fallbacks {
		resolved, err := lr.LookPath(candidate)
		if err == nil {
			canon, vErr := validateAbsoluteLocalPath(resolved, "editor", isWindows)
			if vErr != nil {
				return "", nil, vErr
			}
			return canon, nil, nil
		}
		if errors.Is(err, ports.ErrNotFound) || errors.Is(err, exec.ErrNotFound) || errors.Is(err, exec.ErrDot) {
			continue
		}
		return "", nil, err
	}
	return "", nil, domi18n.EF(ports.ErrNotFound, domi18n.KeyCommonNotFound)
}

func validateAbsoluteLocalPath(raw, field string, isWindows bool) (string, error) {
	lp, err := pathalg.ParseLocalSourcePath(raw)
	if err != nil {
		return "", domi18n.WrapSentinel(ports.ErrInvalidArgument, err)
	}
	if !lp.IsAbs() {
		return "", invalidEditorFieldErr(field)
	}
	if isWindows {
		if lp.Kind() != pathalg.LocalPathWindowsDrive {
			return "", invalidEditorFieldErr(field)
		}
		return strings.ReplaceAll(lp.String(), "/", `\`), nil
	}
	if lp.Kind() != pathalg.LocalPathPOSIXAbs {
		return "", invalidEditorFieldErr(field)
	}
	return lp.String(), nil
}

// RunEditorInteractive launches the resolved host editor attached to an interactive
// TTY without writing editor UI to redirected stdout. Non-zero exit codes or signals
// return an error matching ports.ErrInteractionCanceled.
func RunEditorInteractive(
	ctx context.Context,
	proc *SystemProcess,
	env ports.EnvPort,
	stdin io.Reader,
	stdout, stderr io.Writer,
	filePath string,
) error {
	if ctx == nil {
		return ports.ErrNilContext
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if proc == nil || !proc.valid {
		return i18n.EF(ports.ErrInvalidArgument, i18n.KeyHostNotInitialized, i18n.Str("component", "SystemProcess"))
	}
	return runEditorInteractiveWithOps(ctx, proc, env, stdin, stdout, stderr, filePath, defaultEditorRuntimeOps(proc))
}

func runEditorInteractiveWithOps(
	ctx context.Context,
	proc ports.ProcessPort,
	env ports.EnvPort,
	stdin io.Reader,
	stdout, stderr io.Writer,
	filePath string,
	ops editorRuntimeOps,
) error {
	if ctx == nil {
		return ports.ErrNilContext
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := checkProcessPortReady(proc); err != nil {
		return err
	}
	targetPath, err := validateAbsoluteLocalPath(filePath, "filePath", ops.isWindows)
	if err != nil {
		return err
	}
	ioCfg, cleanup, err := resolveEditorIO(stdin, stdout, stderr, ops)
	if err != nil {
		return err
	}
	defer func() { _ = cleanup() }()

	exe, editorArgs, err := resolveEditorCommandForOS(env, proc, ops.isWindows, ops.fallbacks)
	if err != nil {
		return err
	}
	if ops.isWindows {
		if err := validateWindowsBatchArgs(exe, editorArgs, targetPath); err != nil {
			return err
		}
	}
	args := append(slices.Clone(editorArgs), targetPath)
	spec, err := ports.NewProcessSpec(ports.ProcessSpecInput{
		Command: exe,
		Args:    args,
	})
	if err != nil {
		return err
	}
	if ops.saveTerminalState != nil {
		if restoreTTY := ops.saveTerminalState(ioCfg); restoreTTY != nil {
			defer restoreTTY()
		}
	}
	runFn := ops.runInteractive
	if runFn == nil {
		runFn = proc.RunInteractive
	}
	status, err := runFn(ctx, spec, ioCfg)
	if err != nil {
		return err
	}
	return checkEditorExitStatus(status)
}

func resolveEditorIO(
	stdin io.Reader,
	stdout, stderr io.Writer,
	ops editorRuntimeOps,
) (ports.InteractiveProcessIO, func() error, error) {
	isTTY := ops.isStreamTTY
	if isTTY == nil {
		isTTY = IsStreamTTY
	}
	noop := func() error { return nil }
	inTTY := isTTY(stdin)
	if inTTY && isTTY(stdout) {
		inStream := unwrapEditorReader(stdin)
		outStream := unwrapEditorWriter(stdout)
		errStream := outStream
		if isTTY(stderr) {
			errStream = unwrapEditorWriter(stderr)
		}
		return ports.InteractiveProcessIO{
			Stdin:  inStream,
			Stdout: outStream,
			Stderr: errStream,
		}, noop, nil
	}
	if inTTY && isTTY(stderr) {
		inStream := unwrapEditorReader(stdin)
		errStream := unwrapEditorWriter(stderr)
		return ports.InteractiveProcessIO{
			Stdin:  inStream,
			Stdout: errStream,
			Stderr: errStream,
		}, noop, nil
	}
	if ops.openControllingTTY == nil {
		return ports.InteractiveProcessIO{}, nil, ports.ErrInteractionUnavailable
	}
	if ops.allowControllingTTY != nil && !ops.allowControllingTTY(stdin, stdout, stderr) {
		return ports.InteractiveProcessIO{}, nil, ports.ErrInteractionUnavailable
	}
	ioCfg, cleanup, err := ops.openControllingTTY()
	if err != nil {
		return ports.InteractiveProcessIO{}, nil, wrapInteractionUnavailable(err)
	}
	if cleanup == nil {
		cleanup = noop
	}
	return ioCfg, cleanup, nil
}

func hasProcessStdioStream(stdin io.Reader, stdout, stderr io.Writer) bool {
	return isProcessStdioFile(stdin) || isProcessStdioFile(stdout) || isProcessStdioFile(stderr)
}

func isProcessStdioFile(v any) bool {
	f := unwrapStreamFile(v)
	return f != nil && (f == os.Stdin || f == os.Stdout || f == os.Stderr)
}

func unwrapEditorReader(r io.Reader) io.Reader {
	if f := unwrapStreamFile(r); f != nil {
		return f
	}
	return r
}

func unwrapEditorWriter(w io.Writer) io.Writer {
	if f := unwrapStreamFile(w); f != nil {
		return f
	}
	return w
}

func checkEditorExitStatus(status execution.ExitStatus) error {
	if status == nil || !status.IsValid() {
		return ports.ErrInteractionCanceled
	}
	if status.IsSuccess() {
		return nil
	}
	switch s := status.(type) {
	case *execution.ExitCode:
		code, _ := s.Code()
		return domi18n.WrapSentinel(
			ports.ErrInteractionCanceled,
			domi18n.E(
				domi18n.KeyCommonMismatch,
				domi18n.Str("field", "editor_exit_status"),
				domi18n.Str("expected", "0"),
				domi18n.Str("actual", strconv.Itoa(int(code))),
			),
		)
	case *execution.ExitSignal:
		return domi18n.WrapSentinel(
			ports.ErrInteractionCanceled,
			domi18n.E(
				domi18n.KeyCommonMismatch,
				domi18n.Str("field", "editor_exit_status"),
				domi18n.Str("expected", "0"),
				domi18n.Str("actual", "SIG"+s.Signal()),
			),
		)
	case *execution.ExitUnknown:
		return ports.ErrInteractionCanceled
	default:
		return ports.ErrInteractionCanceled
	}
}

func invalidEditorFieldErr(field string) error {
	return i18n.EF(ports.ErrInvalidArgument, i18n.KeyHostInvalidField, i18n.Str("field", field))
}

func wrapInteractionUnavailable(err error) error {
	if err == nil {
		return ports.ErrInteractionUnavailable
	}
	if errors.Is(err, ports.ErrInteractionUnavailable) {
		return err
	}
	return domi18n.WrapSentinel(ports.ErrInteractionUnavailable, err)
}
