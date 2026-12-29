package execrepl_test

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"go.uber.org/goleak"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/engine"
	"github.com/wentf9/xops-cli/internal/entry/execrepl"
	"github.com/wentf9/xops-cli/internal/termstyle"
)

type memHistoryStore struct {
	mu          sync.Mutex
	disk        []string
	loadErr     error
	appendErr   error
	loadCalls   int
	appendCalls int
}

func (m *memHistoryStore) Load(_ context.Context) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.loadCalls++
	if m.loadErr != nil {
		return nil, m.loadErr
	}
	return slices.Clone(m.disk), nil
}

func (m *memHistoryStore) AppendAndMerge(_ context.Context, pending []string) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.appendCalls++
	if m.appendErr != nil {
		return nil, m.appendErr
	}
	m.disk = execrepl.MergeHistoryLines(m.disk, pending, 500)
	return slices.Clone(m.disk), nil
}

func (m *memHistoryStore) snapshot() (disk []string, loads, appends int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.disk), m.loadCalls, m.appendCalls
}

func TestFormatPrompt(t *testing.T) {
	cases := []struct {
		label string
		priv  bool
		want  string
	}{
		{"web-1", false, "xops(web-1)> "},
		{"web-1", true, "xops(web-1:priv)> "},
		{"", false, "xops> "},
		{"", true, "xops(priv)> "},
		{"\x1b[31mprod-1\x1b[0m", false, "xops(prod-1)> "},
		{"\x1b[31m   \x1b[0m", false, "xops> "},
		{"\x1b[31m   \x1b[0m", true, "xops(priv)> "},
		{"\x1b[31m prod-1 \x1b[0m", false, "xops(prod-1)> "},
		{strings.Repeat("a", 60), false, "xops(" + strings.Repeat("a", 37) + "...)" + "> "},
		{strings.Repeat("中", 30), false, "xops(" + strings.Repeat("中", 18) + "...)" + "> "},
	}
	for _, tc := range cases {
		if got := execrepl.FormatPrompt(tc.label, tc.priv); got != tc.want {
			t.Errorf("FormatPrompt(%q, %v) = %q, want %q", tc.label, tc.priv, got, tc.want)
		}
	}
}

func TestRun_ConfigValidation(t *testing.T) {
	defer goleak.VerifyNone(t)

	var out, errBuf bytes.Buffer
	noopExec := func(context.Context, execrepl.Submission) error { return nil }

	var nilCtx context.Context
	if err := execrepl.Run(nilCtx, execrepl.Config{}); !errors.Is(err, execrepl.ErrNilContext) {
		t.Fatalf("nil ctx = %v, want ErrNilContext", err)
	}
	if err := execrepl.Run(context.Background(), execrepl.Config{Stderr: &errBuf, Execute: noopExec}); !errors.Is(err, execrepl.ErrInvalidConfig) {
		t.Fatalf("nil Stdout = %v, want ErrInvalidConfig", err)
	}
	if err := execrepl.Run(context.Background(), execrepl.Config{Stdout: &out, Execute: noopExec}); !errors.Is(err, execrepl.ErrInvalidConfig) {
		t.Fatalf("nil Stderr = %v, want ErrInvalidConfig", err)
	}
	if err := execrepl.Run(context.Background(), execrepl.Config{Stdout: &out, Stderr: &errBuf}); !errors.Is(err, execrepl.ErrInvalidConfig) {
		t.Fatalf("nil Execute = %v, want ErrInvalidConfig", err)
	}
	if err := execrepl.Run(context.Background(), execrepl.Config{
		Stdout: &out, Stderr: &errBuf, Execute: noopExec, InitialMode: execrepl.SubmitArgv,
	}); !errors.Is(err, execrepl.ErrInvalidConfig) {
		t.Fatalf("invalid InitialMode = %v, want ErrInvalidConfig", err)
	}
}

func TestRun_InteractiveCommandsHeredocHistoryAndCtrlC(t *testing.T) {
	defer goleak.VerifyNone(t)

	input := strings.Join([]string{
		"uname -a\r",
		"cat <<'EOF'\r",
		"hello\r",
		"EOF\r",
		"cat <<'ABORT'\r",
		"halfway\r",
		"\x03", // Ctrl-C cancels heredoc and stays in REPL
		"echo after-cancel\r",
		"echo cont \\\r",
		"line2\r",
		"\x04", // Ctrl-D exits cleanly
	}, "")

	term := &fakeRawTerminal{tty: true, in: bytes.NewBufferString(input)}
	hist := &memHistoryStore{disk: []string{"old-cmd"}}
	var stdout, stderr bytes.Buffer
	var subs []execrepl.Submission
	var editDrafts []string

	err := execrepl.Run(context.Background(), execrepl.Config{
		TargetLabel:  "web-1",
		Privileged:   true,
		Stdout:       &stdout,
		Stderr:       &stderr,
		RawTerminal:  term,
		StdoutIsTTY:  true,
		StdoutStyle:  termstyle.NewStyler(termstyle.ProfileANSI16),
		HistoryStore: hist,
		Text:         execrepl.Messages{Welcome: "Welcome to xops exec REPL"},
		EditScript: func(_ context.Context, draft string) (string, bool, error) {
			editDrafts = append(editDrafts, draft)
			return "", false, nil
		},
		Execute: func(_ context.Context, sub execrepl.Submission) error {
			subs = append(subs, sub)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if len(subs) != 4 {
		t.Fatalf("expected 4 submissions, got %d: %#v", len(subs), subs)
	}
	if subs[0].Kind != execrepl.SubmitCommand || subs[0].Text != "uname -a" {
		t.Fatalf("sub[0] = %#v", subs[0])
	}
	if subs[1].Kind != execrepl.SubmitScript || subs[1].Text != "cat <<'EOF'\nhello\nEOF" {
		t.Fatalf("sub[1] = %#v", subs[1])
	}
	if subs[2].Kind != execrepl.SubmitCommand || subs[2].Text != "echo after-cancel" {
		t.Fatalf("sub[2] = %#v", subs[2])
	}
	if subs[3].Kind != execrepl.SubmitScript || subs[3].Text != "echo cont \\\nline2" {
		t.Fatalf("sub[3] = %#v", subs[3])
	}

	// Verify prompts rendered (privileged primary prompt + heredoc + continuation).
	rendered := term.out.String()
	for _, want := range []string{"xops(web-1:priv)> ", "heredoc(EOF)> ", "heredoc(ABORT)> ", "... "} {
		if !strings.Contains(rendered, want) {
			t.Errorf("terminal output missing prompt %q", want)
		}
	}

	// Verify single-line commands were saved to history while multiline scripts were NOT.
	disk, loads, appends := hist.snapshot()
	if loads != 1 || appends == 0 {
		t.Fatalf("expected history load/append calls, got loads=%d appends=%d", loads, appends)
	}
	wantDisk := []string{"old-cmd", "uname -a", "echo after-cancel"}
	if !slices.Equal(disk, wantDisk) {
		t.Fatalf("history disk = %#v, want %#v", disk, wantDisk)
	}
	if !strings.Contains(stderr.String(), "Welcome to xops exec REPL") {
		t.Errorf("expected welcome banner on stderr, got %q", stderr.String())
	}
	_ = editDrafts
}

func TestRun_InteractiveBracketedPasteCoalescingAndCtrlC(t *testing.T) {
	defer goleak.VerifyNone(t)

	// 1. Multiline paste with trailing LF -> single SubmitScript.
	// 2. Multiline paste without trailing LF -> Enter submits single SubmitScript.
	// 3. Multiline paste without trailing LF -> Ctrl-C aborts and clears paste queue.
	// 4. Subsequent single command runs normally.
	input := "\x1b[200~FOO=1\necho $FOO\n\x1b[201~" +
		"\x1b[200~BAR=2\necho $BAR\x1b[201~\r" +
		"\x1b[200~DROP=1\necho $DROP\x1b[201~\x03" +
		"echo ok\r" +
		":quit\r"

	term := &fakeRawTerminal{tty: true, in: bytes.NewBufferString(input)}
	hist := &memHistoryStore{}
	var stdout, stderr bytes.Buffer
	var subs []execrepl.Submission

	err := execrepl.Run(context.Background(), execrepl.Config{
		TargetLabel:  "app-1",
		Stdout:       &stdout,
		Stderr:       &stderr,
		RawTerminal:  term,
		HistoryStore: hist,
		Execute: func(_ context.Context, sub execrepl.Submission) error {
			subs = append(subs, sub)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if len(subs) != 3 {
		t.Fatalf("expected 3 submissions, got %d: %#v", len(subs), subs)
	}
	if subs[0].Kind != execrepl.SubmitScript || subs[0].Text != "FOO=1\necho $FOO" {
		t.Fatalf("sub[0] = %#v", subs[0])
	}
	if subs[1].Kind != execrepl.SubmitScript || subs[1].Text != "BAR=2\necho $BAR" {
		t.Fatalf("sub[1] = %#v", subs[1])
	}
	if subs[2].Kind != execrepl.SubmitCommand || subs[2].Text != "echo ok" {
		t.Fatalf("sub[2] = %#v", subs[2])
	}
	disk, _, _ := hist.snapshot()
	if !slices.Equal(disk, []string{"echo ok"}) {
		t.Fatalf("multiline pastes must not pollute single-line history, got %#v", disk)
	}
}

func TestRun_MetaCommandsAndLastScriptAndTabCompletion(t *testing.T) {
	defer goleak.VerifyNone(t)

	input := strings.Join([]string{
		":h\t\r", // Tab completes :h -> :help
		":?\r",
		":targets\r",
		":mode\r",
		":mode script\r",
		"single-as-script\r",
		":mode command\r",
		"echo a \\\r",
		"b\r",
		":mode auto\r",
		":stream\r",
		":stream on\r",
		":argv printf '%s' \"hello world\" ''\r",
		":stream off\r",
		":argv 'unclosed\r", // stays in REPL
		":edit -- arg1 \"arg 2\"\r",
		":edit\r", // second edit receives lastScript draft and cancels
		":script -- s1\r",
		"echo from-script\r",
		"\x04",
		":exec :help\r",
		":exec exit\r",
		":clear\r",
		":unknown\r",
		"exit\r",
	}, "")

	term := &fakeRawTerminal{tty: true, in: bytes.NewBufferString(input)}
	var stdout, stderr bytes.Buffer
	var subs []execrepl.Submission
	var seenDrafts []string
	editCalls := 0

	err := execrepl.Run(context.Background(), execrepl.Config{
		TargetLabel:    "prod",
		TargetsSummary: "prod-1, prod-2 (2 nodes)",
		IsBatch:        true,
		InitialStream:  false,
		Stdout:         &stdout,
		Stderr:         &stderr,
		RawTerminal:    term,
		StdoutIsTTY:    true,
		NoHistory:      true,
		EditScript: func(_ context.Context, draft string) (string, bool, error) {
			editCalls++
			seenDrafts = append(seenDrafts, draft)
			if editCalls == 1 {
				return "#!/usr/bin/env bash\necho edited\n", true, nil
			}
			return "", false, nil
		},
		Execute: func(_ context.Context, sub execrepl.Submission) error {
			subs = append(subs, sub)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}

	assertMetaSubmissions(t, subs, seenDrafts)
	assertMetaOutputs(t, stdout.String(), stderr.String())
}

func assertMetaSubmissions(t *testing.T, subs []execrepl.Submission, seenDrafts []string) {
	t.Helper()
	if len(subs) != 7 {
		t.Fatalf("expected 7 submissions, got %d: %#v", len(subs), subs)
	}
	if subs[0].Kind != execrepl.SubmitScript || subs[0].Text != "single-as-script" || subs[0].StreamOverride.IsSome() {
		t.Fatalf("sub[0] = %#v", subs[0])
	}
	if subs[1].Kind != execrepl.SubmitCommand || subs[1].Text != "echo a \\\nb" {
		t.Fatalf("sub[1] = %#v", subs[1])
	}
	if subs[2].Kind != execrepl.SubmitArgv ||
		!slices.Equal(subs[2].Argv, []string{"printf", "%s", "hello world", ""}) ||
		!algebraic.EqualOption(subs[2].StreamOverride, algebraic.Some(true)) {
		t.Fatalf("sub[2] = %#v", subs[2])
	}
	if subs[3].Kind != execrepl.SubmitScript ||
		subs[3].Text != "#!/usr/bin/env bash\necho edited\n" ||
		!slices.Equal(subs[3].Argv, []string{"arg1", "arg 2"}) ||
		!algebraic.EqualOption(subs[3].StreamOverride, algebraic.Some(false)) {
		t.Fatalf("sub[3] = %#v", subs[3])
	}
	if subs[4].Kind != execrepl.SubmitScript ||
		subs[4].Text != "echo from-script" ||
		!slices.Equal(subs[4].Argv, []string{"s1"}) {
		t.Fatalf("sub[4] = %#v", subs[4])
	}
	if subs[5].Kind != execrepl.SubmitCommand || subs[5].Text != ":help" {
		t.Fatalf("sub[5] = %#v", subs[5])
	}
	if subs[6].Kind != execrepl.SubmitCommand || subs[6].Text != "exit" {
		t.Fatalf("sub[6] = %#v", subs[6])
	}
	if len(seenDrafts) != 2 || seenDrafts[1] != "#!/usr/bin/env bash\necho edited\n" {
		t.Fatalf("edit drafts = %#v", seenDrafts)
	}
}

func assertMetaOutputs(t *testing.T, outStr, errStr string) {
	t.Helper()
	for _, want := range []string{
		"Exec REPL meta-commands:", "prod-1, prod-2 (2 nodes)",
		"mode: auto", "mode: script", "stream: off", "stream: on", "\x1b[2J\x1b[H",
	} {
		if !strings.Contains(outStr, want) {
			t.Errorf("stdout missing %q\nfull stdout:\n%s", want, outStr)
		}
	}
	for _, want := range []string{"invalid :argv syntax", "edit canceled", "unknown meta-command :unknown"} {
		if !strings.Contains(errStr, want) {
			t.Errorf("stderr missing %q\nfull stderr:\n%s", want, errStr)
		}
	}
}

func TestRun_NoHistoryAndHistoryWarningsAndErrors(t *testing.T) {
	defer goleak.VerifyNone(t)

	// NoHistory=true must never touch HistoryStore.
	histNo := &memHistoryStore{}
	termNo := &fakeRawTerminal{tty: true, in: bytes.NewBufferString("echo hi\rquit\r")}
	var stdout, stderr bytes.Buffer
	err := execrepl.Run(context.Background(), execrepl.Config{
		Stdout:       &stdout,
		Stderr:       &stderr,
		RawTerminal:  termNo,
		HistoryStore: histNo,
		NoHistory:    true,
		Execute:      func(context.Context, execrepl.Submission) error { return nil },
	})
	if err != nil {
		t.Fatalf("NoHistory Run failed: %v", err)
	}
	_, loads, appends := histNo.snapshot()
	if loads != 0 || appends != 0 {
		t.Fatalf("NoHistory=true touched HistoryStore: loads=%d appends=%d", loads, appends)
	}

	// Load/save failures warn on stderr without crashing REPL; non-fatal Execute error stays in REPL.
	histFail := &memHistoryStore{
		loadErr:   domi18n.E(domi18n.KeyCommonPermissionDeny),
		appendErr: domi18n.E(domi18n.KeyCommonPermissionDeny),
	}
	termWarn := &fakeRawTerminal{tty: true, in: bytes.NewBufferString("cmd1\rcmd2\r:q\r")}
	stdout.Reset()
	stderr.Reset()
	calls := 0
	err = execrepl.Run(context.Background(), execrepl.Config{
		Stdout:       &stdout,
		Stderr:       &stderr,
		RawTerminal:  termWarn,
		HistoryStore: histFail,
		Execute: func(_ context.Context, sub execrepl.Submission) error {
			calls++
			if sub.Text == "cmd1" {
				return domi18n.E(domi18n.KeyCommonOpFailed, domi18n.Str("op", "exec"))
			}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("non-fatal errors should stay in REPL, got err=%v", err)
	}
	if calls != 2 {
		t.Fatalf("expected both cmd1 and cmd2 executed, got %d", calls)
	}
	if !strings.Contains(stderr.String(), "failed to load history") || !strings.Contains(stderr.String(), "failed to save history") {
		t.Fatalf("expected history warnings in stderr, got %q", stderr.String())
	}

	// Fatal engine.ErrEngineHalted terminates REPL immediately.
	termFatal := &fakeRawTerminal{tty: true, in: bytes.NewBufferString("cmd1\rcmd2\r")}
	err = execrepl.Run(context.Background(), execrepl.Config{
		Stdout:      &stdout,
		Stderr:      &stderr,
		RawTerminal: termFatal,
		Execute: func(context.Context, execrepl.Submission) error {
			return engine.ErrEngineHalted
		},
	})
	if !errors.Is(err, engine.ErrEngineHalted) {
		t.Fatalf("expected ErrEngineHalted, got %v", err)
	}
}

func TestRun_NonTTYBatchFallbackAndEdgeCases(t *testing.T) {
	defer goleak.VerifyNone(t)

	// Non-TTY stream executes commands, heredocs, :argv, :stream non-batch warning, and ignores unterminated heredoc at EOF.
	batchInput := strings.Join([]string{
		"uname -a",
		"cat <<EOF",
		"line 1",
		"EOF",
		":stream on", // non-batch -> warning on stderr
		":edit",      // EditScript nil -> unavailable on stderr
		":argv echo 'hi there'",
		"cat <<UNCLOSED",
		"truncated body",
	}, "\n")

	var stdout, stderr bytes.Buffer
	var subs []execrepl.Submission
	err := execrepl.Run(context.Background(), execrepl.Config{
		TargetLabel: "node-1",
		IsBatch:     false,
		Stdin:       strings.NewReader(batchInput),
		Stdout:      &stdout,
		Stderr:      &stderr,
		Text: execrepl.Messages{
			StreamBatchOnly: "CUSTOM_BATCH_ONLY",
			EditUnavailable: "CUSTOM_NO_EDIT",
		},
		Execute: func(_ context.Context, sub execrepl.Submission) error {
			subs = append(subs, sub)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("batch Run failed: %v", err)
	}
	if len(subs) != 3 {
		t.Fatalf("expected 3 submissions (unclosed heredoc must not run), got %d: %#v", len(subs), subs)
	}
	if subs[0].Kind != execrepl.SubmitCommand || subs[0].Text != "uname -a" {
		t.Fatalf("sub[0] = %#v", subs[0])
	}
	if subs[1].Kind != execrepl.SubmitScript || subs[1].Text != "cat <<EOF\nline 1\nEOF" {
		t.Fatalf("sub[1] = %#v", subs[1])
	}
	if subs[2].Kind != execrepl.SubmitArgv || !slices.Equal(subs[2].Argv, []string{"echo", "hi there"}) {
		t.Fatalf("sub[2] = %#v", subs[2])
	}
	if !strings.Contains(stderr.String(), "CUSTOM_BATCH_ONLY") || !strings.Contains(stderr.String(), "CUSTOM_NO_EDIT") {
		t.Fatalf("custom messages not used: %q", stderr.String())
	}

	// Non-TTY :script shares bufio.Reader without losing buffered bytes.
	var scriptSubs []execrepl.Submission
	err = execrepl.Run(context.Background(), execrepl.Config{
		Stdin:  strings.NewReader(":script -- x1\necho s1\necho s2\n"),
		Stdout: &stdout,
		Stderr: &stderr,
		Execute: func(_ context.Context, sub execrepl.Submission) error {
			scriptSubs = append(scriptSubs, sub)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("batch :script failed: %v", err)
	}
	if len(scriptSubs) != 1 || scriptSubs[0].Kind != execrepl.SubmitScript || scriptSubs[0].Text != "echo s1\necho s2" || !slices.Equal(scriptSubs[0].Argv, []string{"x1"}) {
		t.Fatalf("batch :script sub = %#v", scriptSubs)
	}

	// Non-TTY BatchStopOnError stops on oversized line with ErrLimitExceeded.
	err = execrepl.Run(context.Background(), execrepl.Config{
		Stdin:            strings.NewReader(strings.Repeat("x", 32) + "\necho never\n"),
		Stdout:           &stdout,
		Stderr:           &stderr,
		MaxLineBytes:     8,
		BatchStopOnError: true,
		Execute: func(context.Context, execrepl.Submission) error {
			t.Fatal("oversized line must not execute")
			return nil
		},
	})
	if !errors.Is(err, engine.ErrLimitExceeded) {
		t.Fatalf("BatchStopOnError oversized line = %v, want ErrLimitExceeded", err)
	}
}
