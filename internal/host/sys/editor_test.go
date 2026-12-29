package sys

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"go.uber.org/goleak"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/domain/execution"
	"github.com/wentf9/xops-cli/core/ports"
)

const (
	editorHelperModeEnv  = "XOPS_EDITOR_TEST_HELPER_MODE"
	editorHelperWriteEnv = "XOPS_EDITOR_TEST_HELPER_WRITE"
)

func TestEditorHelperProcess(t *testing.T) {
	mode := os.Getenv(editorHelperModeEnv)
	if mode == "" {
		return
	}
	args := os.Args
	sep := slices.Index(args, "--")
	if sep < 0 || sep+1 >= len(args) {
		os.Exit(11)
	}
	editorArgs := args[sep+1:]
	targetFile := editorArgs[len(editorArgs)-1]
	switch mode {
	case "write-ok":
		payload := os.Getenv(editorHelperWriteEnv)
		if err := os.WriteFile(targetFile, []byte(payload+"\n"+strings.Join(editorArgs[:len(editorArgs)-1], "|")), 0o600); err != nil {
			os.Exit(12)
		}
		_, _ = io.WriteString(os.Stdout, "EDITOR-UI-OUTPUT")
		os.Exit(0)
	case "exit-nonzero":
		os.Exit(7)
	default:
		os.Exit(13)
	}
}

type fakeEditorEnv struct {
	vars map[string]string
}

func (e fakeEditorEnv) LookupEnv(key string) (string, bool) {
	v, ok := e.vars[key]
	return v, ok
}

func (e fakeEditorEnv) Environ() map[string]string {
	out := make(map[string]string, len(e.vars))
	for k, v := range e.vars {
		out[k] = v
	}
	return out
}

func (e fakeEditorEnv) LookupLocalIdentity() (ports.LocalIdentityInfo, error) {
	return algebraic.Zero[ports.LocalIdentityInfo](), ports.ErrUnsupported
}

type fakeEditorProcess struct {
	lookPathFn func(string) (string, error)
	lookCalls  []string
	runCalls   []ports.ProcessSpec
	runIOs     []ports.InteractiveProcessIO
	runStatus  execution.ExitStatus
	runErr     error
}

func (p *fakeEditorProcess) LookPath(file string) (string, error) {
	p.lookCalls = append(p.lookCalls, file)
	if p.lookPathFn != nil {
		return p.lookPathFn(file)
	}
	return "", ports.ErrNotFound
}

func (p *fakeEditorProcess) Run(context.Context, ports.ProcessSpec, io.Reader) (ports.ProcessResult, error) {
	return algebraic.Zero[ports.ProcessResult](), ports.ErrUnsupported
}

func (p *fakeEditorProcess) RunInteractive(_ context.Context, spec ports.ProcessSpec, ioCfg ports.InteractiveProcessIO) (execution.ExitStatus, error) {
	p.runCalls = append(p.runCalls, spec)
	p.runIOs = append(p.runIOs, ioCfg)
	return p.runStatus, p.runErr
}

func (p *fakeEditorProcess) DialStdio(context.Context, ports.ProcessSpec) (net.Conn, error) {
	return nil, ports.ErrUnsupported
}

type fakeProcessWithoutLookPath struct{}

func (fakeProcessWithoutLookPath) Run(context.Context, ports.ProcessSpec, io.Reader) (ports.ProcessResult, error) {
	return algebraic.Zero[ports.ProcessResult](), ports.ErrUnsupported
}

func (fakeProcessWithoutLookPath) RunInteractive(context.Context, ports.ProcessSpec, ports.InteractiveProcessIO) (execution.ExitStatus, error) {
	return execution.NewExitCode(0), nil
}

func (fakeProcessWithoutLookPath) DialStdio(context.Context, ports.ProcessSpec) (net.Conn, error) {
	return nil, ports.ErrUnsupported
}

func TestParseEditorCommand_UnixAndWindowsQuotesAndEscapes(t *testing.T) {
	defer goleak.VerifyNone(t)

	cases := []struct {
		name      string
		raw       string
		isWindows bool
		wantExe   string
		wantArgs  []string
	}{
		{
			name:      "unix_simple_with_flags",
			raw:       "code --wait",
			isWindows: false,
			wantExe:   "code",
			wantArgs:  []string{"--wait"},
		},
		{
			name:      "unix_vim_flags_and_tabs",
			raw:       "  vim\t-u   NONE  ",
			isWindows: false,
			wantExe:   "vim",
			wantArgs:  []string{"-u", "NONE"},
		},
		{
			name:      "unix_backslash_space_and_double_quote_escapes",
			raw:       `/usr/local/bin/my\ editor --title "a\"b\\c\d" 'keep\literal "quotes"'`,
			isWindows: false,
			wantExe:   "/usr/local/bin/my editor",
			wantArgs:  []string{"--title", `a"b\c\d`, `keep\literal "quotes"`},
		},
		{
			name:      "unix_adjacent_quoted_and_empty_arg",
			raw:       `vim --cmd="set nu" -u ""`,
			isWindows: false,
			wantExe:   "vim",
			wantArgs:  []string{"--cmd=set nu", "-u", ""},
		},
		{
			name:      "windows_quoted_path_preserves_backslashes",
			raw:       `"C:\Program Files\Notepad++\notepad++.exe" -multiInst -nosession`,
			isWindows: true,
			wantExe:   `C:\Program Files\Notepad++\notepad++.exe`,
			wantArgs:  []string{"-multiInst", "-nosession"},
		},
		{
			name:      "windows_unquoted_path_preserves_backslashes",
			raw:       `C:\Tools\vim.exe -u NONE`,
			isWindows: true,
			wantExe:   `C:\Tools\vim.exe`,
			wantArgs:  []string{"-u", "NONE"},
		},
		{
			name:      "windows_double_quote_only_escapes_quote",
			raw:       `code.cmd --wait --msg "hello \"world\" C:\a\b"`,
			isWindows: true,
			wantExe:   "code.cmd",
			wantArgs:  []string{"--wait", "--msg", `hello "world" C:\a\b`},
		},
		{
			name:      "windows_double_quoted_trailing_even_backslashes",
			raw:       `code --dir "C:\work\\"`,
			isWindows: true,
			wantExe:   "code",
			wantArgs:  []string{"--dir", `C:\work\`},
		},
		{
			name:      "windows_paired_trailing_backslash_args_not_merged",
			raw:       `code --a "C:\a\\" --b "C:\b\\"`,
			isWindows: true,
			wantExe:   "code",
			wantArgs:  []string{"--a", `C:\a\`, "--b", `C:\b\`},
		},
		{
			name:      "windows_odd_and_even_backslash_runs_before_quote",
			raw:       `code "a\"b" "a\\" "a\\\"b" "a\\\\" "a\\\\\"b" "\\server\share\a\\b"`,
			isWindows: true,
			wantExe:   "code",
			wantArgs:  []string{`a"b`, `a\`, `a\"b`, `a\\`, `a\\"b`, `\\server\share\a\\b`},
		},
		{
			name:      "windows_unquoted_backslash_runs_and_trailing_backslash",
			raw:       `code \"quoted\" foo\\"bar baz" C:\work\`,
			isWindows: true,
			wantExe:   "code",
			wantArgs:  []string{`"quoted"`, `foo\bar baz`, `C:\work\`},
		},
		{
			name:      "unix_parity_and_double_backslash_contrast",
			raw:       `code --a "C:\a\\" --b "C:\b\\" "a\\\"b" "a\\\\" "a\\b"`,
			isWindows: false,
			wantExe:   "code",
			wantArgs:  []string{"--a", `C:\a\`, "--b", `C:\b\`, `a\"b`, `a\\`, `a\b`},
		},
		{
			name:      "windows_single_quotes_preserved",
			raw:       `'C:\Program Files\Vim\vim.exe' --clean`,
			isWindows: true,
			wantExe:   `C:\Program Files\Vim\vim.exe`,
			wantArgs:  []string{"--clean"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			exe, args, err := ParseEditorCommand(tc.raw, tc.isWindows)
			if err != nil {
				t.Fatalf("ParseEditorCommand(%q, %v) failed: %v", tc.raw, tc.isWindows, err)
			}
			if exe != tc.wantExe {
				t.Fatalf("exe = %q, want %q", exe, tc.wantExe)
			}
			if !slices.Equal(args, tc.wantArgs) {
				t.Fatalf("args = %#v, want %#v", args, tc.wantArgs)
			}
		})
	}
}

func TestParseEditorCommand_RejectsInvalidInputs(t *testing.T) {
	defer goleak.VerifyNone(t)

	badCases := []struct {
		name      string
		raw       string
		isWindows bool
	}{
		{name: "empty", raw: "", isWindows: false},
		{name: "spaces_only", raw: "   \t  ", isWindows: false},
		{name: "empty_quoted_exe", raw: `"" --wait`, isWindows: false},
		{name: "empty_single_quoted_exe", raw: `''`, isWindows: false},
		{name: "unclosed_single_quote", raw: `vim 'unclosed`, isWindows: false},
		{name: "unclosed_double_quote_unix", raw: `vim "unclosed`, isWindows: false},
		{name: "unclosed_double_quote_windows", raw: `"C:\Program Files\ed.exe`, isWindows: true},
		{name: "windows_escaped_closing_quote_unclosed", raw: `notepad.exe "unclosed\"`, isWindows: true},
		{name: "windows_trailing_single_backslash_in_quotes_unclosed", raw: `code "C:\work\"`, isWindows: true},
		{name: "windows_trailing_triple_backslash_in_quotes_unclosed", raw: `code "C:\work\\\"`, isWindows: true},
		{name: "windows_dangling_backslash_in_double_quotes", raw: `code "C:\work\`, isWindows: true},
		{name: "unix_trailing_single_backslash_in_quotes_unclosed", raw: `code "C:\work\"`, isWindows: false},
		{name: "unix_dangling_backslash", raw: `vim \`, isWindows: false},
		{name: "unix_dangling_backslash_in_double_quotes", raw: `vim "abc\`, isWindows: false},
		{name: "nul_byte", raw: "vim\x00 -u NONE", isWindows: false},
		{name: "lf_newline", raw: "vim\n-u NONE", isWindows: false},
		{name: "cr_newline", raw: "vim\r-u NONE", isWindows: false},
		{name: "lf_inside_quotes", raw: "vim \"a\nb\"", isWindows: false},
		{name: "esc_control", raw: "vim \x1b[31m", isWindows: false},
		{name: "tab_inside_quotes", raw: "vim \"a\tb\"", isWindows: false},
		{name: "invalid_utf8", raw: "vim \xff", isWindows: false},
		{name: "oversized", raw: strings.Repeat("a", maxEditorCommandBytes+1), isWindows: false},
	}

	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			if exe, args, err := ParseEditorCommand(tc.raw, tc.isWindows); !errors.Is(err, ports.ErrInvalidArgument) {
				t.Fatalf("ParseEditorCommand(%q, %v) = (%q, %#v, %v), want ErrInvalidArgument", tc.raw, tc.isWindows, exe, args, err)
			}
		})
	}
}

func TestResolveEditorCommand_Precedence(t *testing.T) {
	defer goleak.VerifyNone(t)

	proc := &fakeEditorProcess{
		lookPathFn: func(name string) (string, error) {
			if name == "code" {
				return "/usr/local/bin/code", nil
			}
			return "", ports.ErrNotFound
		},
	}
	env := fakeEditorEnv{vars: map[string]string{
		"VISUAL": "code --wait",
		"EDITOR": "/usr/bin/nano",
	}}
	exe, args, err := resolveEditorCommandForOS(env, proc, false, []string{"vi", "nano", "ed"})
	if err != nil {
		t.Fatalf("resolve failed: %v", err)
	}
	if exe != "/usr/local/bin/code" || !slices.Equal(args, []string{"--wait"}) {
		t.Fatalf("got (%q, %#v), want (/usr/local/bin/code, [--wait])", exe, args)
	}

	procBlank := &fakeEditorProcess{}
	envBlank := fakeEditorEnv{vars: map[string]string{
		"VISUAL": "   \t ",
		"EDITOR": "/usr/bin/vim -u NONE",
	}}
	exe, args, err = resolveEditorCommandForOS(envBlank, procBlank, false, []string{"vi", "nano", "ed"})
	if err != nil {
		t.Fatalf("resolve failed: %v", err)
	}
	if exe != "/usr/bin/vim" || !slices.Equal(args, []string{"-u", "NONE"}) {
		t.Fatalf("got (%q, %#v), want (/usr/bin/vim, [-u NONE])", exe, args)
	}
	if len(procBlank.lookCalls) != 0 {
		t.Fatalf("absolute path must not call LookPath, got %v", procBlank.lookCalls)
	}
}

func TestResolveEditorCommand_InvalidVisualFailsClosed(t *testing.T) {
	defer goleak.VerifyNone(t)

	proc := &fakeEditorProcess{}
	for _, badVisual := range []string{`vim "unclosed`, "\n", "./relative/vim", "sub/vim"} {
		env := fakeEditorEnv{vars: map[string]string{
			"VISUAL": badVisual,
			"EDITOR": "/usr/bin/vim",
		}}
		if _, _, err := resolveEditorCommandForOS(env, proc, false, []string{"vi"}); !errors.Is(err, ports.ErrInvalidArgument) {
			t.Fatalf("VISUAL=%q got err=%v, want ErrInvalidArgument", badVisual, err)
		}
	}
}

func TestResolveEditorCommand_UnixAndWindowsFallbacks(t *testing.T) {
	defer goleak.VerifyNone(t)

	unixProc := &fakeEditorProcess{
		lookPathFn: func(name string) (string, error) {
			switch name {
			case "vi":
				return "", exec.ErrDot
			case "nano":
				return "", ports.ErrNotFound
			case "ed":
				return "/bin/ed", nil
			default:
				return "", ports.ErrNotFound
			}
		},
	}
	exe, args, err := resolveEditorCommandForOS(fakeEditorEnv{}, unixProc, false, []string{"vi", "nano", "ed"})
	if err != nil {
		t.Fatalf("fallback resolve failed: %v", err)
	}
	if exe != "/bin/ed" || len(args) != 0 {
		t.Fatalf("got (%q, %#v), want (/bin/ed, nil)", exe, args)
	}
	if !slices.Equal(unixProc.lookCalls, []string{"vi", "nano", "ed"}) {
		t.Fatalf("fallback probe order = %v, want [vi nano ed]", unixProc.lookCalls)
	}

	winProc := &fakeEditorProcess{
		lookPathFn: func(name string) (string, error) {
			if name == "notepad.exe" {
				return `C:\Windows\System32\notepad.exe`, nil
			}
			return "", ports.ErrNotFound
		},
	}
	envAbs := fakeEditorEnv{vars: map[string]string{
		"EDITOR": `"C:\Program Files\Notepad++\notepad++.exe" -multiInst`,
	}}
	exe, args, err = resolveEditorCommandForOS(envAbs, winProc, true, []string{"notepad.exe"})
	if err != nil {
		t.Fatalf("windows absolute resolve failed: %v", err)
	}
	if exe != `C:\Program Files\Notepad++\notepad++.exe` || !slices.Equal(args, []string{"-multiInst"}) {
		t.Fatalf("got (%q, %#v)", exe, args)
	}

	exeFB, argsFB, err := resolveEditorCommandForOS(nil, winProc, true, []string{"notepad.exe"})
	if err != nil {
		t.Fatalf("windows fallback failed: %v", err)
	}
	if exeFB != `C:\Windows\System32\notepad.exe` || len(argsFB) != 0 {
		t.Fatalf("windows fallback got (%q, %#v)", exeFB, argsFB)
	}
}

func TestResolveEditorCommand_RejectsInvalidPathsAndPorts(t *testing.T) {
	defer goleak.VerifyNone(t)

	proc := &fakeEditorProcess{}
	badPaths := []struct {
		raw       string
		isWindows bool
	}{
		{raw: "./vim", isWindows: false},
		{raw: "../bin/vim", isWindows: false},
		{raw: "/usr/bin/../bin/vim", isWindows: false},
		{raw: `C:\Windows\notepad.exe`, isWindows: false},
		{raw: `/usr/bin/vi`, isWindows: true},
		{raw: `\\server\share\vim.exe`, isWindows: true},
		{raw: `C:notepad.exe`, isWindows: true},
		{raw: `.\notepad.exe`, isWindows: true},
	}
	for _, tc := range badPaths {
		env := fakeEditorEnv{vars: map[string]string{"EDITOR": tc.raw}}
		if _, _, err := resolveEditorCommandForOS(env, proc, tc.isWindows, nil); !errors.Is(err, ports.ErrInvalidArgument) {
			t.Fatalf("EDITOR=%q (win=%v) err=%v, want ErrInvalidArgument", tc.raw, tc.isWindows, err)
		}
	}

	if _, _, err := resolveEditorCommandForOS(nil, proc, false, []string{"vi", "nano", "ed"}); !errors.Is(err, ports.ErrNotFound) {
		t.Fatalf("all fallbacks missing err=%v, want ErrNotFound", err)
	}
	if _, _, err := resolveEditorCommandForOS(nil, proc, false, nil); !errors.Is(err, ports.ErrNotFound) {
		t.Fatalf("no fallbacks err=%v, want ErrNotFound", err)
	}
	if _, _, err := ResolveEditorCommand(nil, nil); !errors.Is(err, ports.ErrInvalidArgument) {
		t.Fatalf("nil proc err=%v, want ErrInvalidArgument", err)
	}
	var zeroProc SystemProcess
	if _, _, err := ResolveEditorCommand(nil, &zeroProc); !errors.Is(err, ports.ErrInvalidArgument) {
		t.Fatalf("zero SystemProcess err=%v, want ErrInvalidArgument", err)
	}
	var typedNilProc *SystemProcess
	if _, _, err := ResolveEditorCommand(nil, typedNilProc); !errors.Is(err, ports.ErrInvalidArgument) {
		t.Fatalf("typed nil SystemProcess err=%v, want ErrInvalidArgument", err)
	}
	envBare := fakeEditorEnv{vars: map[string]string{"EDITOR": "vi"}}
	if _, _, err := ResolveEditorCommand(envBare, fakeProcessWithoutLookPath{}); !errors.Is(err, ports.ErrUnsupported) {
		t.Fatalf("proc without LookPath err=%v, want ErrUnsupported", err)
	}
}

func TestRunEditorInteractive_TTYSelection(t *testing.T) {
	defer goleak.VerifyNone(t)

	sampleTarget := "/tmp/xops-edit-script.sh"
	sampleEditor := "/usr/bin/vi"
	env := fakeEditorEnv{vars: map[string]string{"VISUAL": sampleEditor + " -u NONE"}}

	inBuf, outBuf, errBuf := &bytes.Buffer{}, &bytes.Buffer{}, &bytes.Buffer{}
	proc := &fakeEditorProcess{runStatus: execution.NewExitCode(0)}
	ops := editorRuntimeOps{
		isWindows:   false,
		fallbacks:   []string{"vi"},
		isStreamTTY: func(v any) bool { return v == inBuf || v == outBuf },
		openControllingTTY: func() (ports.InteractiveProcessIO, func() error, error) {
			t.Fatal("should not open controlling TTY when stdin and stdout are TTYs")
			return ports.InteractiveProcessIO{}, nil, ports.ErrInteractionUnavailable
		},
		runInteractive: proc.RunInteractive,
	}
	if err := runEditorInteractiveWithOps(context.Background(), proc, env, inBuf, outBuf, errBuf, sampleTarget, ops); err != nil {
		t.Fatalf("runEditorInteractiveWithOps failed: %v", err)
	}
	if len(proc.runCalls) != 1 || proc.runCalls[0].Command() != sampleEditor || !slices.Equal(proc.runCalls[0].Args(), []string{"-u", "NONE", sampleTarget}) {
		t.Fatalf("spec mismatch: calls=%d", len(proc.runCalls))
	}
	if ioCfg := proc.runIOs[0]; ioCfg.Stdin != inBuf || ioCfg.Stdout != outBuf || ioCfg.Stderr != outBuf {
		t.Fatalf("expected stderr fallback to stdout TTY, got %+v", ioCfg)
	}

	procRedir := &fakeEditorProcess{runStatus: execution.NewExitCode(0)}
	opsRedir := editorRuntimeOps{
		isWindows:   false,
		fallbacks:   []string{"vi"},
		isStreamTTY: func(v any) bool { return v == inBuf || v == errBuf },
		openControllingTTY: func() (ports.InteractiveProcessIO, func() error, error) {
			t.Fatal("should prefer stdin+stderr TTY before opening controlling TTY")
			return ports.InteractiveProcessIO{}, nil, ports.ErrInteractionUnavailable
		},
		runInteractive: procRedir.RunInteractive,
	}
	if err := runEditorInteractiveWithOps(context.Background(), procRedir, env, inBuf, outBuf, errBuf, sampleTarget, opsRedir); err != nil {
		t.Fatalf("redirected stdout run failed: %v", err)
	}
	if ioCfg := procRedir.runIOs[0]; ioCfg.Stdin != inBuf || ioCfg.Stdout != errBuf || ioCfg.Stderr != errBuf {
		t.Fatalf("redirected stdout must not be attached to editor, got %+v", ioCfg)
	}
}

func TestRunEditorInteractive_ControllingTTYFallbackAndFailClosed(t *testing.T) {
	defer goleak.VerifyNone(t)

	sampleTarget := "/tmp/xops-edit-script.sh"
	env := fakeEditorEnv{vars: map[string]string{"VISUAL": "/usr/bin/vi -u NONE"}}
	ttyIn, ttyOut := &bytes.Buffer{}, &bytes.Buffer{}
	cleaned := 0
	proc := &fakeEditorProcess{runStatus: execution.NewExitCode(0)}
	ops := editorRuntimeOps{
		isWindows:   false,
		fallbacks:   []string{"vi"},
		isStreamTTY: func(any) bool { return false },
		openControllingTTY: func() (ports.InteractiveProcessIO, func() error, error) {
			return ports.InteractiveProcessIO{Stdin: ttyIn, Stdout: ttyOut, Stderr: ttyOut}, func() error {
				cleaned++
				return nil
			}, nil
		},
		runInteractive: proc.RunInteractive,
	}
	if err := runEditorInteractiveWithOps(context.Background(), proc, env, &bytes.Buffer{}, &bytes.Buffer{}, &bytes.Buffer{}, sampleTarget, ops); err != nil {
		t.Fatalf("controlling TTY fallback failed: %v", err)
	}
	if cleaned != 1 {
		t.Fatalf("cleanup count = %d, want 1", cleaned)
	}
	if ioCfg := proc.runIOs[0]; ioCfg.Stdin != ttyIn || ioCfg.Stdout != ttyOut || ioCfg.Stderr != ttyOut {
		t.Fatalf("expected controlling TTY IO, got %+v", ioCfg)
	}

	badEnv := fakeEditorEnv{vars: map[string]string{"VISUAL": `vim "unclosed`}}
	if err := runEditorInteractiveWithOps(context.Background(), proc, badEnv, &bytes.Buffer{}, &bytes.Buffer{}, &bytes.Buffer{}, sampleTarget, ops); !errors.Is(err, ports.ErrInvalidArgument) {
		t.Fatalf("bad VISUAL err=%v, want ErrInvalidArgument", err)
	}
	if cleaned != 2 {
		t.Fatalf("cleanup must run on resolution error, count=%d want 2", cleaned)
	}

	procNoTTY := &fakeEditorProcess{runStatus: execution.NewExitCode(0)}
	opsNoTTY := editorRuntimeOps{
		isWindows:   false,
		fallbacks:   []string{"vi"},
		isStreamTTY: func(any) bool { return false },
		openControllingTTY: func() (ports.InteractiveProcessIO, func() error, error) {
			return ports.InteractiveProcessIO{}, nil, ports.ErrInteractionUnavailable
		},
		runInteractive: procNoTTY.RunInteractive,
	}
	errNoTTY := runEditorInteractiveWithOps(
		context.Background(), procNoTTY, env, &bytes.Buffer{}, &bytes.Buffer{}, &bytes.Buffer{}, sampleTarget, opsNoTTY,
	)
	if !errors.Is(errNoTTY, ports.ErrInteractionUnavailable) {
		t.Fatalf("non-TTY err=%v, want ErrInteractionUnavailable", errNoTTY)
	}
	if len(procNoTTY.runCalls) != 0 {
		t.Fatalf("must not invoke editor when TTY unavailable, calls=%d", len(procNoTTY.runCalls))
	}
}

func TestRunEditorInteractive_ExitStatusAndGuards(t *testing.T) {
	defer goleak.VerifyNone(t)

	sampleTarget := "/tmp/xops-edit-script.sh"
	env := fakeEditorEnv{vars: map[string]string{"VISUAL": "/usr/bin/vi"}}
	sigStatus, err := execution.NewExitSignal("TERM", false, "")
	if err != nil {
		t.Fatalf("NewExitSignal: %v", err)
	}
	for _, tc := range []struct {
		name   string
		status execution.ExitStatus
	}{
		{name: "exit_code_1", status: execution.NewExitCode(1)},
		{name: "signal_term", status: sigStatus},
		{name: "unknown", status: execution.NewExitUnknown("lost")},
		{name: "nil_status", status: nil},
	} {
		proc := &fakeEditorProcess{runStatus: tc.status}
		inBuf, outBuf := &bytes.Buffer{}, &bytes.Buffer{}
		ops := editorRuntimeOps{
			isWindows:      false,
			isStreamTTY:    func(v any) bool { return v == inBuf || v == outBuf },
			runInteractive: proc.RunInteractive,
		}
		if err := runEditorInteractiveWithOps(context.Background(), proc, env, inBuf, outBuf, outBuf, sampleTarget, ops); !errors.Is(err, ports.ErrInteractionCanceled) {
			t.Fatalf("%s: err=%v, want ErrInteractionCanceled", tc.name, err)
		}
	}

	proc := NewSystemProcess()
	var nilCtx context.Context
	if err := RunEditorInteractive(nilCtx, proc, env, nil, nil, nil, sampleTarget); !errors.Is(err, ports.ErrNilContext) {
		t.Fatalf("nil ctx err=%v, want ErrNilContext", err)
	}
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := RunEditorInteractive(canceledCtx, proc, env, nil, nil, nil, sampleTarget); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled ctx err=%v, want context.Canceled", err)
	}
	var zeroProc SystemProcess
	if err := RunEditorInteractive(context.Background(), &zeroProc, env, nil, nil, nil, sampleTarget); !errors.Is(err, ports.ErrInvalidArgument) {
		t.Fatalf("zero proc err=%v, want ErrInvalidArgument", err)
	}
	if err := RunEditorInteractive(context.Background(), proc, env, nil, nil, nil, "relative.sh"); !errors.Is(err, ports.ErrInvalidArgument) {
		t.Fatalf("relative filePath err=%v, want ErrInvalidArgument", err)
	}
}

func TestRunEditorInteractive_RealSubprocessExecution(t *testing.T) {
	defer goleak.VerifyNone(t)

	testExe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	isWindows := runtime.GOOS == "windows"
	targetFile := filepath.Join(t.TempDir(), "edit.sh")
	if err := os.WriteFile(targetFile, []byte("# initial\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	var quotedExe string
	if isWindows {
		quotedExe = `"` + testExe + `"`
	} else {
		quotedExe = `'` + testExe + `'`
	}
	editorCmd := quotedExe + " -test.run=^TestEditorHelperProcess$ -- --custom-flag"
	env := fakeEditorEnv{vars: map[string]string{"VISUAL": editorCmd}}
	proc := NewSystemProcess()

	t.Setenv(editorHelperModeEnv, "write-ok")
	t.Setenv(editorHelperWriteEnv, "echo updated")

	redirectedStdout := &bytes.Buffer{}
	ttyIn := &bytes.Buffer{}
	ttyOut := &bytes.Buffer{}
	ops := editorRuntimeOps{
		isWindows: isWindows,
		isStreamTTY: func(v any) bool {
			return v == ttyIn || v == ttyOut
		},
		runInteractive: proc.RunInteractive,
	}
	if err := runEditorInteractiveWithOps(context.Background(), proc, env, ttyIn, redirectedStdout, ttyOut, targetFile, ops); err != nil {
		t.Fatalf("real subprocess editor failed: %v", err)
	}
	if redirectedStdout.Len() != 0 {
		t.Fatalf("redirected stdout was corrupted: %q", redirectedStdout.String())
	}
	if ttyOut.String() != "EDITOR-UI-OUTPUT" {
		t.Fatalf("editor UI output = %q, want %q", ttyOut.String(), "EDITOR-UI-OUTPUT")
	}
	gotContent, err := os.ReadFile(targetFile)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(gotContent) != "echo updated\n--custom-flag" {
		t.Fatalf("edited file content = %q, want %q", string(gotContent), "echo updated\n--custom-flag")
	}

	// Non-zero exit from real subprocess must cancel with ErrInteractionCanceled.
	t.Setenv(editorHelperModeEnv, "exit-nonzero")
	if err := runEditorInteractiveWithOps(context.Background(), proc, env, ttyIn, redirectedStdout, ttyOut, targetFile, ops); !errors.Is(err, ports.ErrInteractionCanceled) {
		t.Fatalf("real subprocess non-zero exit err=%v, want ErrInteractionCanceled", err)
	}
}

type editorTestWrappedWriter struct {
	w io.Writer
}

func (w *editorTestWrappedWriter) Write(p []byte) (int, error) { return w.w.Write(p) }
func (w *editorTestWrappedWriter) Unwrap() io.Writer           { return w.w }

func TestRunEditorInteractive_SyntheticStreamsRejectControllingTTYAndSaveRestoreOrder(t *testing.T) {
	defer goleak.VerifyNone(t)

	sampleTarget := "/tmp/xops-edit-script.sh"
	if runtime.GOOS == "windows" {
		sampleTarget = `C:\Temp\xops-edit-script.sh`
	}
	env := fakeEditorEnv{vars: map[string]string{"VISUAL": "/usr/bin/vi"}}
	if runtime.GOOS == "windows" {
		env = fakeEditorEnv{vars: map[string]string{"VISUAL": `C:\Windows\System32\notepad.exe`}}
	}

	pipeR, pipeW, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	defer func() {
		_ = pipeR.Close()
		_ = pipeW.Close()
	}()

	// Real RunEditorInteractive with nil, buffers, or non-stdio pipes must fail closed
	// without ever touching the host controlling TTY.
	proc := NewSystemProcess()
	for _, tc := range []struct {
		name string
		in   io.Reader
		out  io.Writer
		errW io.Writer
	}{
		{name: "all_nil"},
		{name: "buffers", in: &bytes.Buffer{}, out: &bytes.Buffer{}, errW: &bytes.Buffer{}},
		{name: "non_stdio_pipes", in: pipeR, out: pipeW, errW: pipeW},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if rErr := RunEditorInteractive(context.Background(), proc, env, tc.in, tc.out, tc.errW, sampleTarget); !errors.Is(rErr, ports.ErrInteractionUnavailable) {
				t.Fatalf("RunEditorInteractive(%s) = %v, want ErrInteractionUnavailable", tc.name, rErr)
			}
		})
	}

	// Verify hasProcessStdioStream accepts direct/wrapped process stdio and rejects synthetic streams.
	if hasProcessStdioStream(nil, nil, nil) || hasProcessStdioStream(pipeR, pipeW, &bytes.Buffer{}) {
		t.Fatal("hasProcessStdioStream must reject nil, pipes, and buffers")
	}
	if !hasProcessStdioStream(os.Stdin, &bytes.Buffer{}, &bytes.Buffer{}) {
		t.Fatal("hasProcessStdioStream must allow os.Stdin")
	}
	if !hasProcessStdioStream(&bytes.Buffer{}, &editorTestWrappedWriter{w: os.Stdout}, &bytes.Buffer{}) {
		t.Fatal("hasProcessStdioStream must allow wrapped os.Stdout")
	}
	if !hasProcessStdioStream(&bytes.Buffer{}, &bytes.Buffer{}, &editorTestWrappedWriter{w: os.Stderr}) {
		t.Fatal("hasProcessStdioStream must allow wrapped os.Stderr")
	}

	// Verify saveTerminalState restore runs BEFORE controlling-TTY cleanup on error and panic.
	var events []string
	ttyIn, ttyOut := &bytes.Buffer{}, &bytes.Buffer{}
	fakeProc := &fakeEditorProcess{runStatus: execution.NewExitCode(1)}
	ops := editorRuntimeOps{
		isWindows:           false,
		isStreamTTY:         func(any) bool { return false },
		allowControllingTTY: func(io.Reader, io.Writer, io.Writer) bool { return true },
		openControllingTTY: func() (ports.InteractiveProcessIO, func() error, error) {
			return ports.InteractiveProcessIO{Stdin: ttyIn, Stdout: ttyOut, Stderr: ttyOut}, func() error {
				events = append(events, "cleanup")
				return nil
			}, nil
		},
		saveTerminalState: func(ports.InteractiveProcessIO) func() {
			events = append(events, "save")
			return func() { events = append(events, "restore") }
		},
		runInteractive: func(ctx context.Context, spec ports.ProcessSpec, ioCfg ports.InteractiveProcessIO) (execution.ExitStatus, error) {
			events = append(events, "run")
			return fakeProc.RunInteractive(ctx, spec, ioCfg)
		},
	}
	unixEnv := fakeEditorEnv{vars: map[string]string{"VISUAL": "/usr/bin/vi"}}
	if rErr := runEditorInteractiveWithOps(context.Background(), fakeProc, unixEnv, nil, nil, nil, "/tmp/edit.sh", ops); !errors.Is(rErr, ports.ErrInteractionCanceled) {
		t.Fatalf("expected ErrInteractionCanceled, got %v", rErr)
	}
	if !slices.Equal(events, []string{"save", "run", "restore", "cleanup"}) {
		t.Fatalf("lifecycle order = %v, want [save run restore cleanup]", events)
	}
}

func TestResolveAndRunEditor_WindowsBatchMetacharactersFailClosed(t *testing.T) {
	defer goleak.VerifyNone(t)

	const (
		winCodeCmd   = `C:\Program Files (x86)\Microsoft VS Code\bin\code.cmd`
		winEditorBat = `C:\Tools\MYEDIT.BAT`
		winCleanPath = `C:\Users\dev\.xops\edit-tmp\s-0123456789abcdef\script.sh`
	)

	winLookProc := &fakeEditorProcess{
		lookPathFn: func(name string) (string, error) {
			if name == "code" {
				return winCodeCmd, nil
			}
			return "", ports.ErrNotFound
		},
		runStatus: execution.NewExitCode(0),
	}
	inBuf, outBuf := &bytes.Buffer{}, &bytes.Buffer{}
	winOps := editorRuntimeOps{
		isWindows:      true,
		fallbacks:      []string{"notepad.exe"},
		isStreamTTY:    func(v any) bool { return v == inBuf || v == outBuf },
		runInteractive: winLookProc.RunInteractive,
	}
	for _, visual := range []string{"code --wait", `"` + winCodeCmd + `" --wait`, winEditorBat + " -w"} {
		env := fakeEditorEnv{vars: map[string]string{"VISUAL": visual}}
		if err := runEditorInteractiveWithOps(context.Background(), winLookProc, env, inBuf, outBuf, outBuf, winCleanPath, winOps); err != nil {
			t.Fatalf("clean Windows batch editor VISUAL=%q failed: %v", visual, err)
		}
	}

	assertWindowsBatchRejectsMetaArgs(t, winLookProc, winOps, inBuf, outBuf, winCleanPath, winEditorBat)
	assertWindowsBatchRejectsMetaTargetPaths(t, winLookProc, winOps, inBuf, outBuf, winEditorBat)
	assertNonBatchEditorsAllowCmdMeta(t, inBuf, outBuf)
}

func assertWindowsBatchRejectsMetaArgs(
	t *testing.T,
	proc *fakeEditorProcess,
	ops editorRuntimeOps,
	inBuf, outBuf *bytes.Buffer,
	cleanPath, winEditorBat string,
) {
	t.Helper()
	metaArgs := []string{
		`code --msg a&b`,
		`code --msg a|b`,
		`code --msg a<b`,
		`code --msg a>b`,
		`code --msg a^b`,
		`code --msg %COMSPEC%`,
		`code --msg !VAR!`,
		`code --msg "hello \"world\""`,
		`code --msg (x)`,
		winEditorBat + ` --flag a&calc`,
	}
	for _, raw := range metaArgs {
		env := fakeEditorEnv{vars: map[string]string{"VISUAL": raw}}
		if _, _, err := resolveEditorCommandForOS(env, proc, true, nil); !errors.Is(err, ports.ErrInvalidArgument) {
			t.Fatalf("resolveEditorCommandForOS(VISUAL=%q) = %v, want ErrInvalidArgument", raw, err)
		}
		callsBefore := len(proc.runCalls)
		if err := runEditorInteractiveWithOps(context.Background(), proc, env, inBuf, outBuf, outBuf, cleanPath, ops); !errors.Is(err, ports.ErrInvalidArgument) {
			t.Fatalf("runEditorInteractiveWithOps(VISUAL=%q) = %v, want ErrInvalidArgument", raw, err)
		}
		if len(proc.runCalls) != callsBefore {
			t.Fatalf("VISUAL=%q must not invoke RunInteractive", raw)
		}
	}
}

func assertWindowsBatchRejectsMetaTargetPaths(
	t *testing.T,
	proc *fakeEditorProcess,
	ops editorRuntimeOps,
	inBuf, outBuf *bytes.Buffer,
	winEditorBat string,
) {
	t.Helper()
	badPaths := []string{
		`C:\Users\R&D\.xops\edit-tmp\s-0123456789abcdef\script.sh`,
		`C:\Users\a|b\script.sh`,
		`C:\Users\a<b\script.sh`,
		`C:\Users\a>b\script.sh`,
		`C:\Users\a^b\script.sh`,
		`C:\Users\%TEMP%\script.sh`,
		`C:\Users\a!b\script.sh`,
		`C:\Users\a"b\script.sh`,
		`C:\Users\dev(1)\script.sh`,
	}
	for _, editorEnv := range []string{"code --wait", winEditorBat} {
		env := fakeEditorEnv{vars: map[string]string{"VISUAL": editorEnv}}
		for _, badPath := range badPaths {
			callsBefore := len(proc.runCalls)
			err := runEditorInteractiveWithOps(context.Background(), proc, env, inBuf, outBuf, outBuf, badPath, ops)
			if !errors.Is(err, ports.ErrInvalidArgument) {
				t.Fatalf("editor=%q targetPath=%q got %v, want ErrInvalidArgument", editorEnv, badPath, err)
			}
			if len(proc.runCalls) != callsBefore {
				t.Fatalf("editor=%q targetPath=%q must not invoke RunInteractive", editorEnv, badPath)
			}
		}
	}
}

func assertNonBatchEditorsAllowCmdMeta(t *testing.T, inBuf, outBuf *bytes.Buffer) {
	t.Helper()
	exeProc := &fakeEditorProcess{runStatus: execution.NewExitCode(0)}
	exeOps := editorRuntimeOps{
		isWindows:      true,
		isStreamTTY:    func(v any) bool { return v == inBuf || v == outBuf },
		runInteractive: exeProc.RunInteractive,
	}
	exeEnv := fakeEditorEnv{vars: map[string]string{"VISUAL": `C:\Windows\System32\notepad.exe --msg "a&b"`}}
	if err := runEditorInteractiveWithOps(context.Background(), exeProc, exeEnv, inBuf, outBuf, outBuf, `C:\Users\R&D\script.sh`, exeOps); err != nil {
		t.Fatalf("Windows .exe editor with & in path/args must succeed, got %v", err)
	}

	unixProc := &fakeEditorProcess{runStatus: execution.NewExitCode(0)}
	unixOps := editorRuntimeOps{
		isWindows:      false,
		isStreamTTY:    func(v any) bool { return v == inBuf || v == outBuf },
		runInteractive: unixProc.RunInteractive,
	}
	unixEnv := fakeEditorEnv{vars: map[string]string{"VISUAL": `/usr/local/bin/editor.cmd --msg "a&b"`}}
	if err := runEditorInteractiveWithOps(context.Background(), unixProc, unixEnv, inBuf, outBuf, outBuf, `/tmp/R&D/script.sh`, unixOps); err != nil {
		t.Fatalf("Unix .cmd editor must not apply Windows cmd.exe guard, got %v", err)
	}
}
