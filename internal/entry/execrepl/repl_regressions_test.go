package execrepl_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"go.uber.org/goleak"

	"github.com/wentf9/xops-cli/core/conc"
	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/engine"
	"github.com/wentf9/xops-cli/internal/entry/execrepl"
	"github.com/wentf9/xops-cli/internal/i18n"
	"github.com/wentf9/xops-cli/internal/termstyle"
)

func TestRun_BatchOversizedLineNeverExecutesUndrainedTail(t *testing.T) {
	defer goleak.VerifyNone(t)

	// 1. Multi-chunk (> 4096) oversized line with BatchStopOnError=false fails closed with 0 executions.
	input := strings.Repeat("x", 4096) + "rm -rf /\necho safe\n"
	var stdout, stderr bytes.Buffer
	err := execrepl.Run(context.Background(), execrepl.Config{
		Stdin:        strings.NewReader(input),
		Stdout:       &stdout,
		Stderr:       &stderr,
		MaxLineBytes: 16,
		Execute: func(_ context.Context, sub execrepl.Submission) error {
			t.Fatalf("oversized batch line must fail closed, got execution: %#v", sub)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if !strings.Contains(stderr.String(), "exceeds maximum length") {
		t.Fatalf("expected line-too-long error on stderr, got %q", stderr.String())
	}

	// 2. Default 1 MiB MaxLineBytes oversized heredoc header line 1 must NEVER execute line 2 heredoc data.
	oversizedHeader := "echo \"" + strings.Repeat("a", 1<<20) + "\" && cat <<'EOF'\nrm -rf /\nEOF\n"
	stdout.Reset()
	stderr.Reset()
	err = execrepl.Run(context.Background(), execrepl.Config{
		Stdin:  strings.NewReader(oversizedHeader),
		Stdout: &stdout,
		Stderr: &stderr,
		Execute: func(_ context.Context, sub execrepl.Submission) error {
			t.Fatalf("oversized heredoc header leaked execution: %#v", sub)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("Run oversized heredoc header failed: %v", err)
	}
	if !strings.Contains(stderr.String(), "exceeds maximum length") {
		t.Fatalf("expected line-too-long error on stderr, got %q", stderr.String())
	}

	// 3. Line 1 exceeding MaxScriptBytes (< MaxLineBytes) with BatchStopOnError=false fails closed
	// so line 2 heredoc body is NEVER executed as a top-level command.
	scriptLimitHeader := "cat <<'EOF' > /tmp/longdata.txt\nrm -rf /\nEOF\n"
	stdout.Reset()
	stderr.Reset()
	err = execrepl.Run(context.Background(), execrepl.Config{
		Stdin:          strings.NewReader(scriptLimitHeader),
		Stdout:         &stdout,
		Stderr:         &stderr,
		MaxScriptBytes: 30,
		Execute: func(_ context.Context, sub execrepl.Submission) error {
			t.Fatalf("MaxScriptBytes header rejection leaked execution: %#v", sub)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("MaxScriptBytes header batch Run failed: %v", err)
	}
	if !strings.Contains(stderr.String(), "exceeds maximum length") {
		t.Fatalf("expected script-limit error on stderr, got %q", stderr.String())
	}

	// 4. Default 1 MiB MaxLineBytes + 4096 undrained-tail trigger fails closed with 0 executions.
	bigComment := "# " + strings.Repeat("a", (1<<20)+4094) + "rm -rf /\necho ok\n"
	stdout.Reset()
	stderr.Reset()
	err = execrepl.Run(context.Background(), execrepl.Config{
		Stdin:  strings.NewReader(bigComment),
		Stdout: &stdout,
		Stderr: &stderr,
		Execute: func(_ context.Context, sub execrepl.Submission) error {
			t.Fatalf("1 MiB oversized line must fail closed, got execution: %#v", sub)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("Run default 1 MiB oversized failed: %v", err)
	}
}

func TestRun_BatchScriptAbortNeverExecutesRemainingScriptLines(t *testing.T) {
	defer goleak.VerifyNone(t)

	payload := ":script\n12345678901\nif false; then\nrm -rf /var/data\nfi\n"

	// BatchStopOnError=false terminates batch loop without executing remaining lines.
	var stdout, stderr bytes.Buffer
	err := execrepl.Run(context.Background(), execrepl.Config{
		Stdin:          strings.NewReader(payload),
		Stdout:         &stdout,
		Stderr:         &stderr,
		MaxScriptBytes: 10,
		Execute: func(_ context.Context, sub execrepl.Submission) error {
			t.Fatalf("aborted :script leaked command execution: %#v", sub)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("BatchStopOnError=false got err=%v, want nil", err)
	}
	if stderr.Len() == 0 {
		t.Fatal("expected limit error written to stderr")
	}

	// BatchStopOnError=true propagates ErrLimitExceeded and never executes remaining lines.
	stdout.Reset()
	stderr.Reset()
	err = execrepl.Run(context.Background(), execrepl.Config{
		Stdin:            strings.NewReader(payload),
		Stdout:           &stdout,
		Stderr:           &stderr,
		MaxScriptBytes:   10,
		BatchStopOnError: true,
		Execute: func(_ context.Context, sub execrepl.Submission) error {
			t.Fatalf("aborted :script leaked command execution: %#v", sub)
			return nil
		},
	})
	if !errors.Is(err, engine.ErrLimitExceeded) {
		t.Fatalf("BatchStopOnError=true got err=%v, want ErrLimitExceeded", err)
	}

	// Non-TTY :script canceled via InterruptCh terminates batch loop without executing remaining lines.
	intCh := make(chan struct{}, 1)
	intCh <- struct{}{}
	stdout.Reset()
	stderr.Reset()
	err = execrepl.Run(context.Background(), execrepl.Config{
		Stdin:       strings.NewReader(":script\nrm -rf /should-not-run\n"),
		Stdout:      &stdout,
		Stderr:      &stderr,
		InterruptCh: intCh,
		Execute: func(_ context.Context, sub execrepl.Submission) error {
			t.Fatalf("canceled :script leaked command execution: %#v", sub)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("canceled non-TTY :script got err=%v, want nil", err)
	}
}

func TestRun_BatchHeredocOverflowFailsClosed(t *testing.T) {
	defer goleak.VerifyNone(t)

	// 1. Heredoc exceeding MaxScriptBytes with BatchStopOnError=false never executes heredoc body lines.
	heredocScriptOverflow := "cat <<'EOF' > /tmp/data.txt\n01234567890123456789\nrm -rf /\nEOF\n"
	var stdout, stderr bytes.Buffer
	err := execrepl.Run(context.Background(), execrepl.Config{
		Stdin:          strings.NewReader(heredocScriptOverflow),
		Stdout:         &stdout,
		Stderr:         &stderr,
		MaxScriptBytes: 30,
		Execute: func(_ context.Context, sub execrepl.Submission) error {
			t.Fatalf("heredoc overflow leaked execution: %#v", sub)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("heredoc MaxScriptBytes overflow got err=%v, want nil", err)
	}
	if !strings.Contains(stderr.String(), "exceeds maximum length") {
		t.Fatalf("expected script limit error on stderr, got %q", stderr.String())
	}

	// 2. Same with BatchStopOnError=true returns ErrLimitExceeded.
	stderr.Reset()
	err = execrepl.Run(context.Background(), execrepl.Config{
		Stdin:            strings.NewReader(heredocScriptOverflow),
		Stdout:           &stdout,
		Stderr:           &stderr,
		MaxScriptBytes:   30,
		BatchStopOnError: true,
		Execute: func(_ context.Context, sub execrepl.Submission) error {
			t.Fatalf("heredoc overflow leaked execution: %#v", sub)
			return nil
		},
	})
	if !errors.Is(err, engine.ErrLimitExceeded) {
		t.Fatalf("BatchStopOnError heredoc overflow = %v, want ErrLimitExceeded", err)
	}

	// 3. Heredoc body line exceeding MaxLineBytes with BatchStopOnError=false fails closed.
	heredocLineOverflow := "cat <<'EOF'\n" + strings.Repeat("a", 40) + "\nrm -rf /\nEOF\n"
	stderr.Reset()
	err = execrepl.Run(context.Background(), execrepl.Config{
		Stdin:        strings.NewReader(heredocLineOverflow),
		Stdout:       &stdout,
		Stderr:       &stderr,
		MaxLineBytes: 20,
		Execute: func(_ context.Context, sub execrepl.Submission) error {
			t.Fatalf("heredoc MaxLineBytes overflow leaked execution: %#v", sub)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("heredoc MaxLineBytes overflow got err=%v, want nil", err)
	}
	if !strings.Contains(stderr.String(), "exceeds maximum length") {
		t.Fatalf("expected line limit error on stderr, got %q", stderr.String())
	}
}

func TestRun_BatchStopOnErrorMetaCommandsAndEOFActiveBuffer(t *testing.T) {
	defer goleak.VerifyNone(t)

	editErr := domi18n.E(domi18n.KeyCommonOpFailed, domi18n.Str("op", "edit"))
	cases := []struct {
		name    string
		input   string
		isBatch bool
		editFn  execrepl.EditFunc
		wantErr error
	}{
		{"unknown_meta", ":unknown\necho never\n", false, nil, execrepl.ErrSyntax},
		{"mode_invalid", ":mode bogus\necho never\n", false, nil, execrepl.ErrSyntax},
		{"stream_non_batch", ":stream on\necho never\n", false, nil, execrepl.ErrSyntax},
		{"stream_invalid", ":stream bogus\necho never\n", true, nil, execrepl.ErrSyntax},
		{"argv_empty", ":argv\necho never\n", false, nil, execrepl.ErrSyntax},
		{"argv_syntax", ":argv 'unclosed\necho never\n", false, nil, execrepl.ErrSyntax},
		{"edit_unavailable", ":edit\necho never\n", false, nil, execrepl.ErrSyntax},
		{"edit_bad_args", ":edit badarg\necho never\n", false, func(context.Context, string) (string, bool, error) { return "", false, nil }, execrepl.ErrSyntax},
		{"edit_bad_argv", ":edit -- 'unclosed\necho never\n", false, func(context.Context, string) (string, bool, error) { return "", false, nil }, execrepl.ErrSyntax},
		{"edit_error", ":edit\necho never\n", false, func(context.Context, string) (string, bool, error) { return "", false, editErr }, editErr},
		{"script_bad_args", ":script badarg\necho never\n", false, nil, execrepl.ErrSyntax},
		{"script_bad_argv", ":script -- 'unclosed\necho never\n", false, nil, execrepl.ErrSyntax},
		{"exec_empty", ":exec\necho never\n", false, nil, execrepl.ErrSyntax},
		{"eof_active_heredoc_trailing_nl", "cat <<EOF\nhi\nEOFF\n", false, nil, execrepl.ErrSyntax},
		{"eof_active_heredoc_no_trailing_nl", "cat <<EOF\nhi\nEOFF", false, nil, execrepl.ErrSyntax},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			err := execrepl.Run(context.Background(), execrepl.Config{
				Stdin:            strings.NewReader(tc.input),
				Stdout:           &stdout,
				Stderr:           &stderr,
				IsBatch:          tc.isBatch,
				BatchStopOnError: true,
				EditScript:       tc.editFn,
				Execute: func(_ context.Context, sub execrepl.Submission) error {
					t.Fatalf("BatchStopOnError must not execute %#v", sub)
					return nil
				},
			})
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("got err=%v, want %v (stderr=%q)", err, tc.wantErr, stderr.String())
			}
			if stderr.Len() == 0 {
				t.Fatal("expected error/warning message on stderr")
			}
		})
	}

	// EOF with active buffer under BatchStopOnError=false still emits a stderr warning and returns nil.
	var stdout, stderr bytes.Buffer
	err := execrepl.Run(context.Background(), execrepl.Config{
		Stdin:  strings.NewReader("cat <<EOF\nhi\n"),
		Stdout: &stdout,
		Stderr: &stderr,
		Execute: func(_ context.Context, sub execrepl.Submission) error {
			t.Fatalf("unterminated heredoc must not execute: %#v", sub)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("EOF active buffer BatchStopOnError=false got err=%v", err)
	}
	if !strings.Contains(stderr.String(), "unexpected EOF") {
		t.Fatalf("expected EOF warning on stderr, got %q", stderr.String())
	}
}

func TestRun_BannerSuppressionStylingAndCaseCompletion(t *testing.T) {
	defer goleak.VerifyNone(t)

	// 1. Non-TTY :script omits interactive banner on stderr.
	var stdout, stderr bytes.Buffer
	err := execrepl.Run(context.Background(), execrepl.Config{
		Stdin:  strings.NewReader(":script\necho batch\n"),
		Stdout: &stdout,
		Stderr: &stderr,
		Execute: func(context.Context, execrepl.Submission) error {
			return nil
		},
	})
	if err != nil {
		t.Fatalf("non-TTY :script failed: %v", err)
	}
	if stderr.Len() != 0 {
		t.Fatalf("non-TTY :script must not print interactive banner, got stderr=%q", stderr.String())
	}

	// 2. TTY :script with SuppressEditOutput=true omits banner; StdoutIsTTY+!StderrIsTTY uses editStyle on TTY and plain banner on stderr.
	termSuppress := &fakeRawTerminal{tty: true, in: bytes.NewBufferString(":script\recho a\r\x04:q\r")}
	stderr.Reset()
	err = execrepl.Run(context.Background(), execrepl.Config{
		Stdout:             &stdout,
		Stderr:             &stderr,
		RawTerminal:        termSuppress,
		SuppressEditOutput: true,
		Text:               execrepl.Messages{Welcome: "WELCOME", Bye: "BYE"},
		Execute:            func(context.Context, execrepl.Submission) error { return nil },
	})
	if err != nil {
		t.Fatalf("SuppressEditOutput :script failed: %v", err)
	}
	if stderr.Len() != 0 {
		t.Fatalf("SuppressEditOutput=true must suppress welcome, script banner, and bye; got stderr=%q", stderr.String())
	}

	termSplit := &fakeRawTerminal{tty: true, in: bytes.NewBufferString(":script\recho b\r\x04:q\r")}
	stderr.Reset()
	err = execrepl.Run(context.Background(), execrepl.Config{
		Stdout:      &stdout,
		Stderr:      &stderr,
		RawTerminal: termSplit,
		StdoutIsTTY: true,
		StderrIsTTY: false,
		StdoutStyle: termstyle.NewStyler(termstyle.ProfileANSI16),
		StderrStyle: termstyle.Disabled(),
		Execute:     func(context.Context, execrepl.Submission) error { return nil },
	})
	if err != nil {
		t.Fatalf("split TTY :script failed: %v", err)
	}
	if strings.Contains(stderr.String(), "\x1b[") || !strings.Contains(stderr.String(), "Ctrl-D") {
		t.Fatalf("stderr banner should be plain text, got %q", stderr.String())
	}
	if !strings.Contains(termSplit.out.String(), "\x1b[") {
		t.Fatalf("stdout TTY prompt during :script should use colored editStyle, got %q", termSplit.out.String())
	}

	// 3. Case-insensitive meta commands/args + non-batch excludes :stream + Unicode space after --.
	nonBatchInput := ":s\t--\u3000u1\recho unicode-arg\r\x04:MODE s\t\recho m1\r:MODE AUTO\r:q\r"
	termCase := &fakeRawTerminal{tty: true, in: bytes.NewBufferString(nonBatchInput)}
	var subs []execrepl.Submission
	stdout.Reset()
	stderr.Reset()
	err = execrepl.Run(context.Background(), execrepl.Config{
		IsBatch:     false,
		Stdout:      &stdout,
		Stderr:      &stderr,
		RawTerminal: termCase,
		Execute: func(_ context.Context, sub execrepl.Submission) error {
			subs = append(subs, sub)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("case/completion Run failed: %v", err)
	}
	if len(subs) != 2 {
		t.Fatalf("expected 2 submissions, got %d: %#v (stderr=%q)", len(subs), subs, stderr.String())
	}
	if subs[0].Kind != execrepl.SubmitScript || !slices.Equal(subs[0].Argv, []string{"u1"}) {
		t.Fatalf("non-batch :s<Tab> should uniquely complete :script: %#v", subs[0])
	}
	if subs[1].Kind != execrepl.SubmitScript || subs[1].Text != "echo m1" {
		t.Fatalf(":MODE s<Tab> should switch to script mode: %#v", subs[1])
	}

	// 4. Batch completion includes :stream and exercises multi-candidate longestCommonPrefix.
	batchCompInput := ":st\t\r:stream \t\r\r:q\r"
	termBatchComp := &fakeRawTerminal{tty: true, in: bytes.NewBufferString(batchCompInput)}
	stdout.Reset()
	stderr.Reset()
	err = execrepl.Run(context.Background(), execrepl.Config{
		IsBatch:     true,
		Stdout:      &stdout,
		Stderr:      &stderr,
		RawTerminal: termBatchComp,
		Execute:     func(context.Context, execrepl.Submission) error { return nil },
	})
	if err != nil {
		t.Fatalf("batch completion Run failed: %v", err)
	}
	if strings.Count(stdout.String(), "stream: off") != 2 {
		t.Fatalf("expected :st<Tab> and :stream <Tab> LCP+menu confirm to emit stream: off twice, stdout=%q stderr=%q", stdout.String(), stderr.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("batch completion flow must produce zero stderr errors, got %q", stderr.String())
	}
}

type scriptedRawTerminal struct {
	fakeRawTerminal
	mu    sync.Mutex
	steps []func(ctx context.Context) ([]byte, error)
	idx   int
}

//xops:syncclosure
//xops:borrowed
func (t *scriptedRawTerminal) WithRaw(_ context.Context, fn func(term execrepl.RawTermHandle) error) error {
	t.enterCount.Add(1)
	defer t.exitCount.Add(1)
	return fn(&scriptedRawHandle{parent: t})
}

type scriptedRawHandle struct {
	parent *scriptedRawTerminal
}

func (h *scriptedRawHandle) ReadContext(ctx context.Context, p []byte) (int, error) {
	h.parent.mu.Lock()
	if h.parent.idx >= len(h.parent.steps) {
		h.parent.mu.Unlock()
		return 0, errors.New("unexpected read past scripted steps")
	}
	step := h.parent.steps[h.parent.idx]
	h.parent.idx++
	h.parent.mu.Unlock()

	data, err := step(ctx)
	if len(data) > 0 {
		n := copy(p, data)
		return n, err
	}
	return 0, err
}

func (h *scriptedRawHandle) Write(p []byte) (int, error)   { return h.parent.out.Write(p) }
func (h *scriptedRawHandle) Size() (int, int, bool)        { return h.parent.Size() }
func (h *scriptedRawHandle) ResizeEvents() <-chan struct{} { return nil }

func TestRun_InteractiveInterruptChIdleMultilineAndScript(t *testing.T) {
	defer goleak.VerifyNone(t)

	intCh := make(chan struct{}, 1)
	term := &scriptedRawTerminal{fakeRawTerminal: fakeRawTerminal{tty: true}}
	term.steps = []func(ctx context.Context) ([]byte, error){
		// 1. Idle at prompt -> OS SIGINT pulse arrives.
		func(ctx context.Context) ([]byte, error) {
			intCh <- struct{}{}
			<-ctx.Done()
			return nil, ctx.Err()
		},
		// 2. Start heredoc.
		func(context.Context) ([]byte, error) {
			return []byte("cat <<EOF\r"), nil
		},
		// 3. In heredoc continuation -> OS SIGINT cancels buffer.
		func(ctx context.Context) ([]byte, error) {
			intCh <- struct{}{}
			<-ctx.Done()
			return nil, ctx.Err()
		},
		// 4. Enter :script mode.
		func(context.Context) ([]byte, error) {
			return []byte(":script\r"), nil
		},
		// 5. Inside :script -> OS SIGINT cancels script cleanly.
		func(ctx context.Context) ([]byte, error) {
			intCh <- struct{}{}
			<-ctx.Done()
			return nil, ctx.Err()
		},
		// 6. Run real command and exit cleanly.
		func(context.Context) ([]byte, error) {
			return []byte("echo survived\r:quit\r"), nil
		},
	}

	var stdout, stderr bytes.Buffer
	var subs []execrepl.Submission
	err := execrepl.Run(context.Background(), execrepl.Config{
		TargetLabel: "srv-1",
		Stdout:      &stdout,
		Stderr:      &stderr,
		RawTerminal: term,
		InterruptCh: intCh,
		Text: execrepl.Messages{
			BufferCanceled: "CUSTOM_BUF_CANCELED",
			ScriptCanceled: "CUSTOM_SCRIPT_CANCELED",
			Bye:            "CUSTOM_BYE",
		},
		Execute: func(_ context.Context, sub execrepl.Submission) error {
			subs = append(subs, sub)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("Run with InterruptCh failed: %v", err)
	}
	if len(subs) != 1 || subs[0].Text != "echo survived" {
		t.Fatalf("expected single survived command, got %#v", subs)
	}
	errStr := stderr.String()
	for _, want := range []string{"CUSTOM_BUF_CANCELED", "CUSTOM_SCRIPT_CANCELED", "CUSTOM_BYE"} {
		if !strings.Contains(errStr, want) {
			t.Errorf("stderr missing %q, full stderr=%q", want, errStr)
		}
	}
}

func TestRun_HistoryEntryByteBoundAndLastScript(t *testing.T) {
	defer goleak.VerifyNone(t)

	hugeCmd := "echo " + strings.Repeat("A", execrepl.DefaultMaxHistoryEntryBytes+128)
	hugeArgv := ":argv printf %s " + strings.Repeat("B", execrepl.DefaultMaxHistoryEntryBytes+128)
	input := "echo small\r" +
		"\x1b[200~" + hugeCmd + "\x1b[201~\r" +
		":edit\r" +
		"\x1b[200~" + hugeArgv + "\x1b[201~\r" +
		":quit\r"

	term := &fakeRawTerminal{tty: true, in: bytes.NewBufferString(input)}
	hist := &memHistoryStore{}
	var stdout, stderr bytes.Buffer
	var subs []execrepl.Submission
	var seenDraft string

	err := execrepl.Run(context.Background(), execrepl.Config{
		Stdout:         &stdout,
		Stderr:         &stderr,
		RawTerminal:    term,
		HistoryStore:   hist,
		MaxLineBytes:   1 << 20,
		MaxScriptBytes: 1 << 20,
		EditScript: func(_ context.Context, draft string) (string, bool, error) {
			seenDraft = draft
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
	if len(subs) != 3 {
		t.Fatalf("expected 3 submissions, got %d", len(subs))
	}
	if seenDraft != hugeCmd {
		t.Fatalf("oversized single-line command should populate lastScript for :edit (len=%d, want %d)", len(seenDraft), len(hugeCmd))
	}
	disk, _, _ := hist.snapshot()
	wantHist := []string{"echo small", ":edit"}
	if !slices.Equal(disk, wantHist) {
		t.Fatalf("history must skip entries > DefaultMaxHistoryEntryBytes: got %#v, want %#v", disk, wantHist)
	}
}

func TestRun_LocalizedMessagesAndInteractiveErrorPaths(t *testing.T) {
	defer goleak.VerifyNone(t)

	// 1. Exercise all newly added Messages fields and interactive :script empty/cancel/limit + paste-too-large + stderr-only TTY.
	input := strings.Join([]string{
		":mode script\r",
		":mode bogus\r",
		":stream on\r",
		":stream bogus\r",
		"cat <<TAG\r",
		"\x03", // cancels heredoc -> BufferCanceled
		":script\r\x04",
		":script\r\x03",
		":script\r" + strings.Repeat("a", 64) + "\r",
		"\x1b[200~" + strings.Repeat("p", 64) + "\x1b[201~", // paste too large -> ErrSyntax recovery
		":clear\r",
		"cat <<UNCLOSED\r\x04", // EOF while active -> IncompleteEOF warning
	}, "")
	term := &fakeRawTerminal{tty: true, in: bytes.NewBufferString(input)}
	var stdout, stderr bytes.Buffer
	err := execrepl.Run(context.Background(), execrepl.Config{
		TargetLabel:    "db-1",
		Privileged:     true,
		IsBatch:        true,
		Stdout:         &stdout,
		Stderr:         &stderr,
		RawTerminal:    term,
		StdoutIsTTY:    false,
		StderrIsTTY:    true,
		StderrStyle:    termstyle.NewStyler(termstyle.ProfileANSI16),
		MaxLineBytes:   128,
		MaxScriptBytes: 32,
		Text: execrepl.Messages{
			Bye:            "CUSTOM_BYE",
			BufferCanceled: "CUSTOM_CANCEL_BUF",
			IncompleteEOF:  "CUSTOM_EOF_WARN",
			PromptPrivTag:  "SUDO",
			PromptContinue: "CONT> ",
			FormatModeSet: func(mode string) string {
				return "MODE_SWITCHED=" + mode
			},
			FormatInvalidMode: func(v string) string {
				return "BAD_MODE=" + v
			},
			FormatStreamSet: func(enabled bool) string {
				if enabled {
					return "STREAM_SWITCHED=ON"
				}
				return "STREAM_SWITCHED=OFF"
			},
			FormatInvalidStream: func(v string) string {
				return "BAD_STREAM=" + v
			},
			FormatPromptHeredoc: func(d string) string {
				return "HD<" + d + "> "
			},
		},
		Execute: func(context.Context, execrepl.Submission) error { return nil },
	})
	if err != nil {
		t.Fatalf("interactive Messages/errors Run failed: %v", err)
	}
	for _, want := range []string{"MODE_SWITCHED=script", "STREAM_SWITCHED=ON"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("stdout missing %q, full=%q", want, stdout.String())
		}
	}
	for _, want := range []string{"BAD_MODE=bogus", "BAD_STREAM=bogus", "CUSTOM_CANCEL_BUF", "CUSTOM_EOF_WARN", "CUSTOM_BYE", "\x1b[2J\x1b[H"} {
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("stderr missing %q, full=%q", want, stderr.String())
		}
	}
	for _, want := range []string{"xops(db-1:SUDO)> ", "HD<TAG> "} {
		if !strings.Contains(term.out.String(), want) {
			t.Errorf("terminal prompt missing %q, full=%q", want, term.out.String())
		}
	}

	// 2. Interactive DisconnectCh returns ErrDisconnected and does NOT print Bye.
	discCh := make(chan struct{})
	close(discCh)
	stderr.Reset()
	termDisc := &fakeRawTerminal{tty: true, in: bytes.NewBufferString("echo hi\r")}
	err = execrepl.Run(context.Background(), execrepl.Config{
		Stdout:       &stdout,
		Stderr:       &stderr,
		RawTerminal:  termDisc,
		DisconnectCh: discCh,
		Text:         execrepl.Messages{Bye: "SHOULD_NOT_PRINT_BYE"},
		Execute:      func(context.Context, execrepl.Submission) error { return nil },
	})
	if !errors.Is(err, execrepl.ErrDisconnected) {
		t.Fatalf("interactive DisconnectCh = %v, want ErrDisconnected", err)
	}
	if strings.Contains(stderr.String(), "SHOULD_NOT_PRINT_BYE") {
		t.Fatalf("Bye must not print on disconnect: %q", stderr.String())
	}

	// 3. Batch DisconnectCh returns ErrDisconnected.
	err = execrepl.Run(context.Background(), execrepl.Config{
		Stdin:        strings.NewReader("echo hi\n"),
		Stdout:       &stdout,
		Stderr:       &stderr,
		DisconnectCh: discCh,
		Execute:      func(context.Context, execrepl.Submission) error { return nil },
	})
	if !errors.Is(err, execrepl.ErrDisconnected) {
		t.Fatalf("batch DisconnectCh = %v, want ErrDisconnected", err)
	}

	// 4. Canceled context returns context.Canceled.
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	err = execrepl.Run(cctx, execrepl.Config{
		Stdin:   strings.NewReader("echo hi\n"),
		Stdout:  &stdout,
		Stderr:  &stderr,
		Execute: func(context.Context, execrepl.Submission) error { return nil },
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled ctx Run = %v, want context.Canceled", err)
	}
}

type failingAfterHeaderReader struct {
	prefix string
	sent   bool
	err    error
}

func (r *failingAfterHeaderReader) Read(p []byte) (int, error) {
	if !r.sent {
		r.sent = true
		n := copy(p, r.prefix)
		return n, nil
	}
	return 0, r.err
}

func TestRun_MetaEscapedTrailingWhitespacePreserved(t *testing.T) {
	defer goleak.VerifyNone(t)

	input := strings.Join([]string{
		`:argv echo hello\ `,
		`:exec echo world\ `,
		`:exec cat <<\ `,
		"body",
		" ",
		`:edit -- foo\ `,
		`:script -- bar\ `,
		"echo script-body",
	}, "\n") + "\n"

	var stdout, stderr bytes.Buffer
	var subs []execrepl.Submission
	err := execrepl.Run(context.Background(), execrepl.Config{
		Stdin:            strings.NewReader(input),
		Stdout:           &stdout,
		Stderr:           &stderr,
		BatchStopOnError: true,
		EditScript: func(context.Context, string) (string, bool, error) {
			return "echo edited\n", true, nil
		},
		Execute: func(_ context.Context, sub execrepl.Submission) error {
			subs = append(subs, sub)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("Run failed: %v (stderr=%q)", err, stderr.String())
	}
	if len(subs) != 5 {
		t.Fatalf("expected 5 submissions, got %d: %#v", len(subs), subs)
	}
	if subs[0].Kind != execrepl.SubmitArgv || !slices.Equal(subs[0].Argv, []string{"echo", "hello "}) {
		t.Fatalf("sub[0] = %#v", subs[0])
	}
	if subs[1].Kind != execrepl.SubmitCommand || subs[1].Text != `echo world\ ` {
		t.Fatalf("sub[1] = %#v", subs[1])
	}
	if subs[2].Kind != execrepl.SubmitScript || subs[2].Text != "cat <<\\ \nbody\n " {
		t.Fatalf("sub[2] = %#v", subs[2])
	}
	if subs[3].Kind != execrepl.SubmitScript || !slices.Equal(subs[3].Argv, []string{"foo "}) {
		t.Fatalf("sub[3] = %#v", subs[3])
	}
	if subs[4].Kind != execrepl.SubmitScript || !slices.Equal(subs[4].Argv, []string{"bar "}) {
		t.Fatalf("sub[4] = %#v", subs[4])
	}
}

func TestRun_ScriptPropagatesFatalIOErrorsAndReportedFlag(t *testing.T) {
	defer goleak.VerifyNone(t)

	ioErr := errors.New("stdin read broken pipe")
	var stdout, stderr bytes.Buffer

	// 1. Non-TTY :script fatal stdin I/O error must propagate even when BatchStopOnError=false and NOT be marked reported.
	err := execrepl.Run(context.Background(), execrepl.Config{
		Stdin:            &failingAfterHeaderReader{prefix: ":script\n", err: ioErr},
		Stdout:           &stdout,
		Stderr:           &stderr,
		BatchStopOnError: false,
		Execute:          func(context.Context, execrepl.Submission) error { return nil },
	})
	if !errors.Is(err, ioErr) {
		t.Fatalf("non-TTY :script I/O error got %v, want %v", err, ioErr)
	}
	if execrepl.IsReportedError(err) {
		t.Fatalf("unprinted fatal :script I/O error must not be marked reported: %v", err)
	}
	if stderr.Len() != 0 {
		t.Fatalf("unprinted fatal :script I/O error wrote unexpected stderr: %q", stderr.String())
	}

	// 2. Interactive TTY :script fatal RawTerminal error must propagate unmarked.
	ttyIOErr := errors.New("pty read eio")
	term := &scriptedRawTerminal{fakeRawTerminal: fakeRawTerminal{tty: true}}
	term.steps = []func(ctx context.Context) ([]byte, error){
		func(context.Context) ([]byte, error) { return []byte(":script\r"), nil },
		func(context.Context) ([]byte, error) { return nil, ttyIOErr },
	}
	stderr.Reset()
	err = execrepl.Run(context.Background(), execrepl.Config{
		Stdout:      &stdout,
		Stderr:      &stderr,
		RawTerminal: term,
		Execute:     func(context.Context, execrepl.Submission) error { return nil },
	})
	if !errors.Is(err, ttyIOErr) {
		t.Fatalf("TTY :script I/O error got %v, want %v", err, ttyIOErr)
	}
	if execrepl.IsReportedError(err) {
		t.Fatalf("unprinted fatal TTY :script I/O error must not be marked reported: %v", err)
	}
}

func TestRun_IsReportedErrorContract(t *testing.T) {
	defer goleak.VerifyNone(t)

	execErr := errors.New("command failed")
	reportedCases := []struct {
		name    string
		input   string
		maxLine int
		maxScr  int
		execFn  execrepl.ExecuteFunc
		wantErr error
	}{
		{"unknown_meta", ":bogus\n", 0, 0, nil, execrepl.ErrSyntax},
		{"line_too_long", strings.Repeat("a", 32) + "\n", 10, 0, nil, engine.ErrLimitExceeded},
		{"script_too_long", "cat <<EOF\n123456789012\nEOF\n", 0, 15, nil, engine.ErrLimitExceeded},
		{"script_meta_too_long", ":script\n123456789012\n", 0, 10, nil, engine.ErrLimitExceeded},
		{"incomplete_eof", "cat <<EOF\nhi\n", 0, 0, nil, execrepl.ErrSyntax},
		{"execute_non_fatal", "echo hi\n", 0, 0, func(context.Context, execrepl.Submission) error { return execErr }, execErr},
	}
	for _, tc := range reportedCases {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			fn := tc.execFn
			if fn == nil {
				fn = func(context.Context, execrepl.Submission) error { return nil }
			}
			err := execrepl.Run(context.Background(), execrepl.Config{
				Stdin:            strings.NewReader(tc.input),
				Stdout:           &stdout,
				Stderr:           &stderr,
				MaxLineBytes:     tc.maxLine,
				MaxScriptBytes:   tc.maxScr,
				BatchStopOnError: true,
				Execute:          fn,
			})
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("got err=%v, want %v", err, tc.wantErr)
			}
			if tc.name == "incomplete_eof" && !domi18n.HasErrorID(err, i18n.KeyCLIExecREPLIncompleteEOF) {
				t.Fatalf("incomplete_eof error missing KeyCLIExecREPLIncompleteEOF: %v", err)
			}
			if !execrepl.IsReportedError(err) {
				t.Fatalf("expected IsReportedError=true for printed error %v", err)
			}
			if stderr.Len() == 0 {
				t.Fatal("reported error must have written to stderr")
			}
		})
	}

	// Unprinted fatal errors must NOT be marked reported.
	for _, fatalErr := range []error{engine.ErrEngineHalted, engine.ErrEngineClosed, execrepl.ErrDisconnected} {
		var stdout, stderr bytes.Buffer
		err := execrepl.Run(context.Background(), execrepl.Config{
			Stdin:            strings.NewReader("echo hi\n"),
			Stdout:           &stdout,
			Stderr:           &stderr,
			BatchStopOnError: true,
			Execute:          func(context.Context, execrepl.Submission) error { return fatalErr },
		})
		if !errors.Is(err, fatalErr) || execrepl.IsReportedError(err) || stderr.Len() != 0 {
			t.Fatalf("fatal %v got err=%v reported=%v stderr=%q", fatalErr, err, execrepl.IsReportedError(err), stderr.String())
		}
	}
	if execrepl.IsReportedError(nil) || execrepl.IsReportedError(io.EOF) {
		t.Fatal("nil / plain errors must not be marked reported")
	}
}

func TestRun_ExactMaxScriptBytesPasteMaxIntEditLimitCancelAndCRSanitization(t *testing.T) {
	defer goleak.VerifyNone(t)

	// 1. Exact MaxScriptBytes multiline paste ending in '\n' must NOT be falsely rejected as paste-too-large.
	termPaste := &fakeRawTerminal{tty: true, in: bytes.NewBufferString("\x1b[200~12345\n6789\n\x1b[201~:q\r")}
	var stdout, stderr bytes.Buffer
	var subs []execrepl.Submission
	err := execrepl.Run(context.Background(), execrepl.Config{
		Stdout:         &stdout,
		Stderr:         &stderr,
		RawTerminal:    termPaste,
		MaxLineBytes:   64,
		MaxScriptBytes: 10,
		Execute: func(_ context.Context, sub execrepl.Submission) error {
			subs = append(subs, sub)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("exact MaxScriptBytes paste failed: %v (stderr=%q)", err, stderr.String())
	}
	if len(subs) != 1 || subs[0].Kind != execrepl.SubmitScript || subs[0].Text != "12345\n6789" {
		t.Fatalf("exact MaxScriptBytes paste subs = %#v (stderr=%q)", subs, stderr.String())
	}

	// 2. MaxLineBytes = MaxScriptBytes = math.MaxInt works without overflow in interactive & batch modes.
	var maxIntSubs []execrepl.Submission
	err = execrepl.Run(context.Background(), execrepl.Config{
		Stdin:          strings.NewReader("echo ok\n"),
		Stdout:         &stdout,
		Stderr:         &stderr,
		MaxLineBytes:   math.MaxInt,
		MaxScriptBytes: math.MaxInt,
		Execute: func(_ context.Context, sub execrepl.Submission) error {
			maxIntSubs = append(maxIntSubs, sub)
			return nil
		},
	})
	if err != nil || len(maxIntSubs) != 1 || maxIntSubs[0].Text != "echo ok" {
		t.Fatalf("MaxInt batch Run got (%#v, %v)", maxIntSubs, err)
	}

	// 3. :edit enforces MaxScriptBytes (does not overwrite lastScript) and treats ErrInteractionCanceled as cancel.
	editStep := 0
	var seenDrafts []string
	stdout.Reset()
	stderr.Reset()
	subs = nil
	err = execrepl.Run(context.Background(), execrepl.Config{
		Stdin:            strings.NewReader(":edit\n:edit\n:edit\n"),
		Stdout:           &stdout,
		Stderr:           &stderr,
		MaxScriptBytes:   12,
		BatchStopOnError: true,
		EditScript: func(_ context.Context, draft string) (string, bool, error) {
			editStep++
			seenDrafts = append(seenDrafts, draft)
			switch editStep {
			case 1:
				return "echo ok\n", true, nil
			case 2:
				return "", false, engine.ErrInteractionCanceled
			default:
				return strings.Repeat("z", 20), true, nil
			}
		},
		Execute: func(_ context.Context, sub execrepl.Submission) error {
			subs = append(subs, sub)
			return nil
		},
	})
	if !errors.Is(err, engine.ErrLimitExceeded) || !execrepl.IsReportedError(err) {
		t.Fatalf(":edit over MaxScriptBytes got err=%v reported=%v, want reported ErrLimitExceeded", err, execrepl.IsReportedError(err))
	}
	if len(subs) != 1 || subs[0].Text != "echo ok\n" {
		t.Fatalf(":edit subs = %#v, want only first edit executed", subs)
	}
	if len(seenDrafts) != 3 || seenDrafts[1] != "echo ok\n" || seenDrafts[2] != "echo ok\n" {
		t.Fatalf(":edit drafts = %#v, cancel must preserve lastScript", seenDrafts)
	}
	if !strings.Contains(stderr.String(), "edit canceled") || !strings.Contains(stderr.String(), "exceeds maximum length") {
		t.Fatalf(":edit stderr = %q", stderr.String())
	}

	// 4. Bare '\r' is stripped (while '\r\n' normalizes to '\n') across Welcome/Bye/:targets/error/warn/notice,
	//    and escape-wrapped PromptPrivTag falls back cleanly to "priv".
	termCR := &fakeRawTerminal{tty: true, in: bytes.NewBufferString(":targets\r:bogus\rcat <<EOF\r\x03cat <<EOF\r\x04")}
	stdout.Reset()
	stderr.Reset()
	err = execrepl.Run(context.Background(), execrepl.Config{
		TargetLabel:    "\x1b[31m  node-1  \x1b[0m",
		TargetsSummary: "line1\r\nline2\rSPOOF",
		Privileged:     true,
		Stdout:         &stdout,
		Stderr:         &stderr,
		RawTerminal:    termCR,
		Text: execrepl.Messages{
			Welcome:        "Welcome\r\nSpoof\rGone",
			Bye:            "Bye\rNow",
			BufferCanceled: "Canceled\rBuf",
			IncompleteEOF:  "Warn\rEOF",
			PromptPrivTag:  "\x1b[31m   \x1b[0m",
		},
		Execute: func(context.Context, execrepl.Submission) error { return nil },
	})
	if err != nil {
		t.Fatalf("CR sanitization Run failed: %v", err)
	}
	if strings.Contains(stdout.String(), "\r") || stdout.String() != "line1\nline2SPOOF\n" {
		t.Fatalf("stdout CR sanitization failed: %q", stdout.String())
	}
	if strings.Contains(stderr.String(), "\r") {
		t.Fatalf("stderr still contains bare CR: %q", stderr.String())
	}
	for _, want := range []string{"Welcome\nSpoofGone", "CanceledBuf", "WarnEOF", "ByeNow"} {
		if !strings.Contains(stderr.String(), want) {
			t.Fatalf("stderr missing %q, full=%q", want, stderr.String())
		}
	}
	if !strings.Contains(termCR.out.String(), "xops(node-1:priv)> ") {
		t.Fatalf("expected sanitized fallback priv prompt, got %q", termCR.out.String())
	}
}

func TestRun_BacktickCommentAndDoubleQuotedBacktickHeredoc(t *testing.T) {
	defer goleak.VerifyNone(t)

	// 1. Non-TTY batch REPL: '#' comment inside backticks must not drop '&& cat <<EOF'
	//    or execute heredoc body lines as top-level commands.
	batchInput := "out=`echo hi # comment` && cat <<EOF\nrm -rf /should-stay-heredoc-data\nEOF\necho after\n"
	var stdout, stderr bytes.Buffer
	var batchSubs []execrepl.Submission
	err := execrepl.Run(context.Background(), execrepl.Config{
		Stdin:            strings.NewReader(batchInput),
		Stdout:           &stdout,
		Stderr:           &stderr,
		BatchStopOnError: true,
		Execute: func(_ context.Context, sub execrepl.Submission) error {
			batchSubs = append(batchSubs, sub)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("batch backtick comment Run failed: %v (stderr=%q)", err, stderr.String())
	}
	if len(batchSubs) != 2 {
		t.Fatalf("expected 2 submissions (heredoc + echo after), got %d: %#v", len(batchSubs), batchSubs)
	}
	wantHeredoc := "out=`echo hi # comment` && cat <<EOF\nrm -rf /should-stay-heredoc-data\nEOF"
	if batchSubs[0].Kind != execrepl.SubmitScript || batchSubs[0].Text != wantHeredoc {
		t.Fatalf("batchSubs[0] = %#v, want SubmitScript %q", batchSubs[0], wantHeredoc)
	}
	if batchSubs[1].Kind != execrepl.SubmitCommand || batchSubs[1].Text != "echo after" {
		t.Fatalf("batchSubs[1] = %#v, want SubmitCommand %q", batchSubs[1], "echo after")
	}

	// 2. Interactive TTY REPL: pasted double-quoted backtick heredoc with \"EOF\" closes cleanly
	//    without trapping at heredoc("EOF")> and runs subsequent commands normally.
	pasted := "out=\"`cat <<\\\"EOF\\\"\nhello\nEOF\n`\""
	ttyInput := "\x1b[200~" + pasted + "\n\x1b[201~echo survived\r:quit\r"
	term := &fakeRawTerminal{tty: true, in: bytes.NewBufferString(ttyInput)}
	stdout.Reset()
	stderr.Reset()
	var ttySubs []execrepl.Submission
	err = execrepl.Run(context.Background(), execrepl.Config{
		Stdout:      &stdout,
		Stderr:      &stderr,
		RawTerminal: term,
		NoHistory:   true,
		Execute: func(_ context.Context, sub execrepl.Submission) error {
			ttySubs = append(ttySubs, sub)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("TTY double-quoted backtick heredoc Run failed: %v (stderr=%q)", err, stderr.String())
	}
	if len(ttySubs) != 2 {
		t.Fatalf("expected 2 TTY submissions, got %d: %#v", len(ttySubs), ttySubs)
	}
	if ttySubs[0].Kind != execrepl.SubmitScript || ttySubs[0].Text != pasted {
		t.Fatalf("ttySubs[0] = %#v, want SubmitScript %q", ttySubs[0], pasted)
	}
	if ttySubs[1].Kind != execrepl.SubmitCommand || ttySubs[1].Text != "echo survived" {
		t.Fatalf("ttySubs[1] = %#v, want SubmitCommand %q", ttySubs[1], "echo survived")
	}
}

type blockingHistoryStore struct {
	onLoad func(ctx context.Context) ([]string, error)
}

func (b *blockingHistoryStore) Load(ctx context.Context) ([]string, error) {
	return b.onLoad(ctx)
}

func (b *blockingHistoryStore) AppendAndMerge(_ context.Context, pending []string) ([]string, error) {
	return pending, nil
}

func TestRun_StartupHistoryLoadInterruptAndTimeout(t *testing.T) {
	defer goleak.VerifyNone(t)

	// 1. Ctrl-C via InterruptCh cancels a blocked HistoryStore.Load cleanly.
	intCh := make(chan struct{}, 1)
	termInt := &fakeRawTerminal{tty: true, in: bytes.NewBufferString("echo never\r")}
	var stdout, stderr bytes.Buffer
	err := execrepl.Run(context.Background(), execrepl.Config{
		Stdout:      &stdout,
		Stderr:      &stderr,
		RawTerminal: termInt,
		InterruptCh: intCh,
		HistoryStore: &blockingHistoryStore{
			onLoad: func(ctx context.Context) ([]string, error) {
				intCh <- struct{}{}
				<-ctx.Done()
				return nil, ctx.Err()
			},
		},
		Text: execrepl.Messages{Welcome: "WELCOME", Bye: "BYE"},
		Execute: func(_ context.Context, sub execrepl.Submission) error {
			t.Fatalf("interrupted startup must not execute %#v", sub)
			return nil
		},
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupted startup loadHistory got %v, want context.Canceled", err)
	}
	if termInt.enterCount.Load() != 0 {
		t.Fatalf("interrupted startup must not enter raw terminal, enterCount=%d", termInt.enterCount.Load())
	}
	if stderr.Len() != 0 {
		t.Fatalf("interrupted startup must not print welcome/bye/warn, got %q", stderr.String())
	}

	// 2. Unresponsive HistoryStore.Load hits bounded timeout, emits load warning, and starts REPL cleanly.
	synctest.Test(t, func(t *testing.T) {
		termTimeout := &fakeRawTerminal{tty: true, in: bytes.NewBufferString("echo survived\r:quit\r")}
		var outBuf, errBuf bytes.Buffer
		var subs []execrepl.Submission
		runErr := execrepl.Run(context.Background(), execrepl.Config{
			Stdout:      &outBuf,
			Stderr:      &errBuf,
			RawTerminal: termTimeout,
			HistoryStore: &blockingHistoryStore{
				onLoad: func(ctx context.Context) ([]string, error) {
					<-ctx.Done()
					return nil, ctx.Err()
				},
			},
			Execute: func(_ context.Context, sub execrepl.Submission) error {
				subs = append(subs, sub)
				return nil
			},
		})
		if runErr != nil {
			t.Fatalf("timed-out loadHistory should degrade cleanly, got %v", runErr)
		}
		if len(subs) != 1 || subs[0].Text != "echo survived" {
			t.Fatalf("expected survived command after load timeout, got %#v", subs)
		}
		if !strings.Contains(errBuf.String(), "failed to load history") {
			t.Fatalf("expected history load warning after timeout, got %q", errBuf.String())
		}
	})
}

func TestRun_LimitMessagesAndScriptMetaFormatting(t *testing.T) {
	defer goleak.VerifyNone(t)

	customMsgs := execrepl.Messages{
		FormatScriptLimit: func(maxBytes int) string {
			return "CUSTOM_SCRIPT_LIMIT=" + strconv.Itoa(maxBytes)
		},
		FormatLineTooLong: func(maxBytes int) string {
			return "CUSTOM_LINE_LIMIT=" + strconv.Itoa(maxBytes)
		},
	}

	// 1. Interactive paste exceeding MaxScriptBytes reports exact maxScriptBytes via FormatScriptLimit (never max+1).
	termPaste := &fakeRawTerminal{
		tty: true,
		in:  bytes.NewBufferString("\x1b[200~" + strings.Repeat("p", 24) + "\x1b[201~:quit\r"),
	}
	var stdout, stderr bytes.Buffer
	err := execrepl.Run(context.Background(), execrepl.Config{
		Stdout:         &stdout,
		Stderr:         &stderr,
		RawTerminal:    termPaste,
		MaxLineBytes:   64,
		MaxScriptBytes: 16,
		Text:           customMsgs,
		Execute:        func(context.Context, execrepl.Submission) error { return nil },
	})
	if err != nil {
		t.Fatalf("oversized paste Run failed: %v", err)
	}
	if !strings.Contains(stderr.String(), "CUSTOM_SCRIPT_LIMIT=16") || strings.Contains(stderr.String(), "17") {
		t.Fatalf("oversized paste stderr = %q, want CUSTOM_SCRIPT_LIMIT=16 without off-by-1", stderr.String())
	}

	// 2. Interactive paste line exceeding MaxLineBytes (< MaxScriptBytes) reports FormatLineTooLong.
	termLine := &fakeRawTerminal{
		tty: true,
		in:  bytes.NewBufferString("\x1b[200~" + strings.Repeat("x", 20) + "\nok\n\x1b[201~:quit\r"),
	}
	stderr.Reset()
	err = execrepl.Run(context.Background(), execrepl.Config{
		Stdout:         &stdout,
		Stderr:         &stderr,
		RawTerminal:    termLine,
		MaxLineBytes:   12,
		MaxScriptBytes: 64,
		Text:           customMsgs,
		Execute:        func(context.Context, execrepl.Submission) error { return nil },
	})
	if err != nil {
		t.Fatalf("oversized paste line Run failed: %v", err)
	}
	if !strings.Contains(stderr.String(), "CUSTOM_LINE_LIMIT=12") {
		t.Fatalf("oversized paste line stderr = %q, want CUSTOM_LINE_LIMIT=12", stderr.String())
	}

	// 3. Both interactive and batch :script overflow use FormatScriptLimit.
	termScript := &fakeRawTerminal{
		tty: true,
		in:  bytes.NewBufferString(":script\r" + strings.Repeat("s", 20) + "\r:quit\r"),
	}
	stderr.Reset()
	err = execrepl.Run(context.Background(), execrepl.Config{
		Stdout:         &stdout,
		Stderr:         &stderr,
		RawTerminal:    termScript,
		MaxScriptBytes: 12,
		Text:           customMsgs,
		Execute:        func(context.Context, execrepl.Submission) error { return nil },
	})
	if err != nil {
		t.Fatalf("interactive :script overflow Run failed: %v", err)
	}
	if !strings.Contains(stderr.String(), "CUSTOM_SCRIPT_LIMIT=12") {
		t.Fatalf("interactive :script overflow stderr = %q, want CUSTOM_SCRIPT_LIMIT=12", stderr.String())
	}

	stderr.Reset()
	err = execrepl.Run(context.Background(), execrepl.Config{
		Stdin:            strings.NewReader(":script\n" + strings.Repeat("s", 20) + "\n"),
		Stdout:           &stdout,
		Stderr:           &stderr,
		MaxScriptBytes:   12,
		BatchStopOnError: true,
		Text:             customMsgs,
		Execute:          func(context.Context, execrepl.Submission) error { return nil },
	})
	if !errors.Is(err, engine.ErrLimitExceeded) || !execrepl.IsReportedError(err) {
		t.Fatalf("batch :script overflow got err=%v reported=%v, want reported ErrLimitExceeded", err, execrepl.IsReportedError(err))
	}
	if !strings.Contains(stderr.String(), "CUSTOM_SCRIPT_LIMIT=12") {
		t.Fatalf("batch :script overflow stderr = %q, want CUSTOM_SCRIPT_LIMIT=12", stderr.String())
	}
}

func TestRun_MultilinePasteReusesSingleWithRawScope(t *testing.T) {
	defer goleak.VerifyNone(t)

	// 1. 5-line heredoc paste with trailing LF enters WithRaw once (not 5 times) and exits WithRaw before Execute.
	heredocPaste := "\x1b[200~cat <<EOF\nline1\nline2\nline3\nEOF\n\x1b[201~:quit\r"
	term := &fakeRawTerminal{tty: true, in: bytes.NewBufferString(heredocPaste)}
	var stdout, stderr bytes.Buffer
	var subs []execrepl.Submission
	err := execrepl.Run(context.Background(), execrepl.Config{
		Stdout:      &stdout,
		Stderr:      &stderr,
		RawTerminal: term,
		NoHistory:   true,
		Execute: func(_ context.Context, sub execrepl.Submission) error {
			if term.enterCount.Load() != term.exitCount.Load() {
				t.Fatalf("Execute ran while still inside WithRaw: enter=%d exit=%d", term.enterCount.Load(), term.exitCount.Load())
			}
			subs = append(subs, sub)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("heredoc paste Run failed: %v", err)
	}
	if len(subs) != 1 || subs[0].Kind != execrepl.SubmitScript || subs[0].Text != "cat <<EOF\nline1\nline2\nline3\nEOF" {
		t.Fatalf("unexpected subs: %#v", subs)
	}
	if term.enterCount.Load() != 2 || term.exitCount.Load() != 2 {
		t.Fatalf("5-line paste + :quit must enter WithRaw exactly twice, got enter=%d exit=%d", term.enterCount.Load(), term.exitCount.Load())
	}
	if !strings.Contains(term.out.String(), "heredoc(EOF)> ") {
		t.Fatalf("expected heredoc prompt rendered during single WithRaw drain, got %q", term.out.String())
	}

	// 2. 5-line paste without trailing LF + Enter also enters WithRaw once for all 5 lines.
	noTailLF := "\x1b[200~l1\nl2\nl3\nl4\nl5\x1b[201~\r:quit\r"
	term2 := &fakeRawTerminal{tty: true, in: bytes.NewBufferString(noTailLF)}
	subs = nil
	err = execrepl.Run(context.Background(), execrepl.Config{
		Stdout:      &stdout,
		Stderr:      &stderr,
		RawTerminal: term2,
		NoHistory:   true,
		Execute: func(_ context.Context, sub execrepl.Submission) error {
			if term2.enterCount.Load() != term2.exitCount.Load() {
				t.Fatalf("Execute ran while still inside WithRaw: enter=%d exit=%d", term2.enterCount.Load(), term2.exitCount.Load())
			}
			subs = append(subs, sub)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("no-tail-LF paste Run failed: %v", err)
	}
	if len(subs) != 1 || subs[0].Text != "l1\nl2\nl3\nl4\nl5" {
		t.Fatalf("unexpected no-tail-LF subs: %#v", subs)
	}
	if term2.enterCount.Load() != 2 || term2.exitCount.Load() != 2 {
		t.Fatalf("5-line no-tail-LF paste + :quit got enter=%d exit=%d, want 2/2", term2.enterCount.Load(), term2.exitCount.Load())
	}

	// 3. Paste exceeding MaxScriptBytes mid-drain exits WithRaw cleanly, prints limit error, and recovers.
	overflowPaste := "\x1b[200~cat <<EOF\n123456\n789012\nEOF\n\x1b[201~echo recovered\r:quit\r"
	term3 := &fakeRawTerminal{tty: true, in: bytes.NewBufferString(overflowPaste)}
	stderr.Reset()
	subs = nil
	err = execrepl.Run(context.Background(), execrepl.Config{
		Stdout:         &stdout,
		Stderr:         &stderr,
		RawTerminal:    term3,
		MaxLineBytes:   64,
		MaxScriptBytes: 18,
		NoHistory:      true,
		Execute: func(_ context.Context, sub execrepl.Submission) error {
			subs = append(subs, sub)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("mid-drain overflow Run failed: %v", err)
	}
	if len(subs) != 1 || subs[0].Text != "echo recovered" {
		t.Fatalf("expected only recovered command after overflow, got %#v", subs)
	}
	if !strings.Contains(stderr.String(), "exceeds maximum length of 18 bytes") {
		t.Fatalf("expected script limit error on stderr, got %q", stderr.String())
	}
	if term3.enterCount.Load() != 3 || term3.exitCount.Load() != 3 {
		t.Fatalf("mid-drain overflow + echo + :quit got enter=%d exit=%d, want 3/3", term3.enterCount.Load(), term3.exitCount.Load())
	}
}

func TestRun_ZeroArgMetaCommandsRejectTrailingArgsAndEscapeOnlyTargets(t *testing.T) {
	defer goleak.VerifyNone(t)

	// 1. BatchStopOnError rejects trailing arguments on every zero-arg meta-command with reported ErrSyntax.
	for _, line := range []string{
		":help extra",
		":? extra",
		":quit extra",
		":exit 1",
		":q now",
		":clear screen",
		":targets web-01",
	} {
		t.Run(line, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			err := execrepl.Run(context.Background(), execrepl.Config{
				Stdin:            strings.NewReader(line + "\necho never\n"),
				Stdout:           &stdout,
				Stderr:           &stderr,
				BatchStopOnError: true,
				Execute: func(_ context.Context, sub execrepl.Submission) error {
					t.Fatalf("%q must fail before executing %#v", line, sub)
					return nil
				},
			})
			if !errors.Is(err, execrepl.ErrSyntax) || !execrepl.IsReportedError(err) {
				t.Fatalf("%q got err=%v reported=%v, want reported ErrSyntax", line, err, execrepl.IsReportedError(err))
			}
			if stdout.Len() != 0 || stderr.Len() == 0 {
				t.Fatalf("%q stdout=%q stderr=%q", line, stdout.String(), stderr.String())
			}
		})
	}

	// 2. Interactive REPL stays open on ':exit 1' / ':targets extra' and sanitizes escape-only TargetsSummary to TargetLabel.
	term := &fakeRawTerminal{
		tty: true,
		in:  bytes.NewBufferString(":exit 1\r:targets extra\r:targets\recho stayed\r:quit\r"),
	}
	var stdout, stderr bytes.Buffer
	var subs []execrepl.Submission
	err := execrepl.Run(context.Background(), execrepl.Config{
		TargetLabel:    "fallback-node",
		TargetsSummary: "\x1b[31m   \x1b[0m",
		Stdout:         &stdout,
		Stderr:         &stderr,
		RawTerminal:    term,
		NoHistory:      true,
		Execute: func(_ context.Context, sub execrepl.Submission) error {
			subs = append(subs, sub)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("interactive zero-arg rejection Run failed: %v", err)
	}
	if len(subs) != 1 || subs[0].Text != "echo stayed" {
		t.Fatalf("expected REPL to stay open after ':exit 1' and run 'echo stayed', got %#v", subs)
	}
	if stdout.String() != "fallback-node\n" {
		t.Fatalf("escape-only TargetsSummary should fall back to TargetLabel, got stdout=%q", stdout.String())
	}
	if stderr.Len() == 0 {
		t.Fatal("expected usage errors on stderr for trailing meta-command args")
	}
}

func TestRun_ExecuteInterruptDoubleCtrlCAndJoinedErrors(t *testing.T) {
	defer goleak.VerifyNone(t)

	t.Run("DirectInterruptAndDoubleCtrlCDrained", testRunExecuteDirectInterruptAndDoubleCtrlC)
	t.Run("JoinedNonCancelErrorNotSwallowed", testRunExecuteJoinedNonCancelError)
	t.Run("FatalErrorsAndPanicPropagateOnInterrupt", testRunExecuteFatalErrorsAndPanicOnInterrupt)
	t.Run("ClosedInterruptChDoesNotCancelExecute", testRunExecuteClosedInterruptCh)
}

func testRunExecuteDirectInterruptAndDoubleCtrlC(t *testing.T) {
	defer goleak.VerifyNone(t)
	intCh := make(chan struct{}, 2)
	term := &fakeRawTerminal{tty: true, in: bytes.NewBufferString("sleep 30\recho after-double-ctrlc\r:quit\r")}
	var stdout, stderr bytes.Buffer
	var ran []string
	var firstCanceled atomic.Bool

	err := execrepl.Run(context.Background(), execrepl.Config{
		Stdout:      &stdout,
		Stderr:      &stderr,
		RawTerminal: term,
		InterruptCh: intCh,
		NoHistory:   true,
		Execute: func(execCtx context.Context, sub execrepl.Submission) error {
			ran = append(ran, sub.Text)
			if sub.Text == "sleep 30" {
				intCh <- struct{}{}
				<-execCtx.Done()
				firstCanceled.Store(true)
				// Second ^C arriving during slow teardown must be drained on exit,
				// not leaked to abort the next prompt read.
				intCh <- struct{}{}
				return execCtx.Err()
			}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("Run with interrupted Execute failed: %v (stderr=%q)", err, stderr.String())
	}
	if !firstCanceled.Load() {
		t.Fatal("first Execute was not canceled by InterruptCh")
	}
	if !slices.Equal(ran, []string{"sleep 30", "echo after-double-ctrlc"}) {
		t.Fatalf("ran = %#v, want [sleep 30, echo after-double-ctrlc]", ran)
	}
	select {
	case <-intCh:
		t.Fatal("stale second Ctrl-C pulse remained buffered in InterruptCh after Execute")
	default:
	}
}

func testRunExecuteJoinedNonCancelError(t *testing.T) {
	defer goleak.VerifyNone(t)
	intCh := make(chan struct{}, 1)
	realErr := errors.New("audit write failure")
	term := &fakeRawTerminal{tty: true, in: bytes.NewBufferString("sleep 30\recho next\r:quit\r")}
	var stdout, stderr bytes.Buffer
	err := execrepl.Run(context.Background(), execrepl.Config{
		Stdout:           &stdout,
		Stderr:           &stderr,
		RawTerminal:      term,
		InterruptCh:      intCh,
		BatchStopOnError: true,
		NoHistory:        true,
		Execute: func(execCtx context.Context, _ execrepl.Submission) error {
			intCh <- struct{}{}
			<-execCtx.Done()
			return errors.Join(realErr, execCtx.Err())
		},
	})
	if !errors.Is(err, realErr) || !execrepl.IsReportedError(err) {
		t.Fatalf("joined non-cancel + cancel got err=%v reported=%v, want reported %v", err, execrepl.IsReportedError(err), realErr)
	}
	if !strings.Contains(stderr.String(), realErr.Error()) {
		t.Fatalf("joined non-cancel error missing from stderr: %q", stderr.String())
	}
}

func testRunExecuteFatalErrorsAndPanicOnInterrupt(t *testing.T) {
	defer goleak.VerifyNone(t)
	cases := []struct {
		name    string
		execFn  func(context.Context, chan struct{}) error
		wantErr error
	}{
		{
			name: "EngineHalted",
			execFn: func(execCtx context.Context, intCh chan struct{}) error {
				intCh <- struct{}{}
				<-execCtx.Done()
				return engine.ErrEngineHalted
			},
			wantErr: engine.ErrEngineHalted,
		},
		{
			name: "JoinedEngineClosedAndCanceled",
			execFn: func(execCtx context.Context, intCh chan struct{}) error {
				intCh <- struct{}{}
				<-execCtx.Done()
				return errors.Join(engine.ErrEngineClosed, execCtx.Err())
			},
			wantErr: engine.ErrEngineClosed,
		},
		{
			name: "Disconnected",
			execFn: func(execCtx context.Context, intCh chan struct{}) error {
				intCh <- struct{}{}
				<-execCtx.Done()
				return execrepl.ErrDisconnected
			},
			wantErr: execrepl.ErrDisconnected,
		},
		{
			name: "PanicAfterInterrupt",
			execFn: func(execCtx context.Context, intCh chan struct{}) error {
				intCh <- struct{}{}
				<-execCtx.Done()
				panic("execute-boom")
			},
			wantErr: conc.ErrTaskPanicked,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			defer goleak.VerifyNone(t)
			intCh := make(chan struct{}, 1)
			term := &fakeRawTerminal{tty: true, in: bytes.NewBufferString("cmd\recho never\r")}
			var stdout, stderr bytes.Buffer
			err := execrepl.Run(context.Background(), execrepl.Config{
				Stdout:      &stdout,
				Stderr:      &stderr,
				RawTerminal: term,
				InterruptCh: intCh,
				NoHistory:   true,
				Execute: func(execCtx context.Context, _ execrepl.Submission) error {
					return tc.execFn(execCtx, intCh)
				},
			})
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("%s got err=%v, want %v", tc.name, err, tc.wantErr)
			}
		})
	}
}

func testRunExecuteClosedInterruptCh(t *testing.T) {
	defer goleak.VerifyNone(t)
	closedCh := make(chan struct{})
	close(closedCh)
	term := &fakeRawTerminal{tty: true, in: bytes.NewBufferString("echo ok\r:quit\r")}
	var stdout, stderr bytes.Buffer
	var ran []string
	err := execrepl.Run(context.Background(), execrepl.Config{
		Stdout:      &stdout,
		Stderr:      &stderr,
		RawTerminal: term,
		InterruptCh: closedCh,
		NoHistory:   true,
		Execute: func(execCtx context.Context, sub execrepl.Submission) error {
			if execCtx.Err() != nil {
				return execCtx.Err()
			}
			ran = append(ran, sub.Text)
			return nil
		},
	})
	if err != nil || !slices.Equal(ran, []string{"echo ok"}) {
		t.Fatalf("closed InterruptCh got (ran=%#v, err=%v)", ran, err)
	}
}

type scriptedHistoryStore struct {
	mu          sync.Mutex
	appendCalls int
	onAppend    func(call int, ctx context.Context, pending []string) ([]string, error)
}

func (s *scriptedHistoryStore) Load(context.Context) ([]string, error) { return nil, nil }

func (s *scriptedHistoryStore) AppendAndMerge(ctx context.Context, pending []string) ([]string, error) {
	s.mu.Lock()
	s.appendCalls++
	call := s.appendCalls
	fn := s.onAppend
	s.mu.Unlock()
	return fn(call, ctx, pending)
}

func TestRun_MidSessionHistoryFlushInterruptAndExitWithoutCancel(t *testing.T) {
	defer goleak.VerifyNone(t)

	// 1. Mid-session flush blocked on history lock unblocks immediately on InterruptCh,
	//    requeues the pending command, and persists it on final exit flush.
	intCh := make(chan struct{}, 1)
	var savedOnExit []string
	storeInt := &scriptedHistoryStore{
		onAppend: func(call int, ctx context.Context, pending []string) ([]string, error) {
			if call == 1 {
				intCh <- struct{}{}
				<-ctx.Done()
				return nil, ctx.Err()
			}
			savedOnExit = slices.Clone(pending)
			return pending, nil
		},
	}
	termInt := &fakeRawTerminal{tty: true, in: bytes.NewBufferString("echo hist-int\r:quit\r")}
	var stdout, stderr bytes.Buffer
	var ran []string
	err := execrepl.Run(context.Background(), execrepl.Config{
		Stdout:       &stdout,
		Stderr:       &stderr,
		RawTerminal:  termInt,
		HistoryStore: storeInt,
		InterruptCh:  intCh,
		Execute: func(_ context.Context, sub execrepl.Submission) error {
			ran = append(ran, sub.Text)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("mid-session history interrupt Run failed: %v", err)
	}
	if !slices.Equal(ran, []string{"echo hist-int"}) {
		t.Fatalf("ran = %#v, want [echo hist-int]", ran)
	}
	if !slices.Equal(savedOnExit, []string{"echo hist-int"}) {
		t.Fatalf("requeued pending history not saved on exit: got %#v", savedOnExit)
	}

	// 2. Mid-session flush unblocks immediately on parent ctx cancel (requeuing pending),
	//    while final exit defer still runs with context.WithoutCancel(ctx).
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var exitCtxAlive bool
	var exitSaved []string
	storeCtx := &scriptedHistoryStore{
		onAppend: func(call int, saveCtx context.Context, pending []string) ([]string, error) {
			if call == 1 {
				cancel()
				<-saveCtx.Done()
				return nil, saveCtx.Err()
			}
			exitCtxAlive = saveCtx.Err() == nil
			exitSaved = slices.Clone(pending)
			return pending, nil
		},
	}
	termCtx := &fakeRawTerminal{tty: true, in: bytes.NewBufferString("echo hist-ctx\r")}
	stdout.Reset()
	stderr.Reset()
	err = execrepl.Run(ctx, execrepl.Config{
		Stdout:       &stdout,
		Stderr:       &stderr,
		RawTerminal:  termCtx,
		HistoryStore: storeCtx,
		Execute:      func(context.Context, execrepl.Submission) error { return nil },
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled ctx mid-session flush expected context.Canceled, got %v", err)
	}
	if !exitCtxAlive || !slices.Equal(exitSaved, []string{"echo hist-ctx"}) {
		t.Fatalf("exit defer flush expected live WithoutCancel ctx and [echo hist-ctx], got alive=%v saved=%#v", exitCtxAlive, exitSaved)
	}
}

func TestRun_ErrSyntaxSentinelAndP3Fixes(t *testing.T) {
	defer goleak.VerifyNone(t)

	// 1. ErrSyntax sentinel uses KeySFTPSyntax (never polluting HasErrorID with KeySFTPUnclosedQuote),
	//    while actual unclosed quotes in :argv still match KeySFTPUnclosedQuote.
	if !domi18n.HasErrorID(execrepl.ErrSyntax, i18n.KeySFTPSyntax) {
		t.Fatalf("ErrSyntax missing KeySFTPSyntax: %v", execrepl.ErrSyntax)
	}
	if domi18n.HasErrorID(execrepl.ErrSyntax, i18n.KeySFTPUnclosedQuote) {
		t.Fatalf("ErrSyntax must not carry KeySFTPUnclosedQuote: %v", execrepl.ErrSyntax)
	}
	for _, line := range []string{":unknown\n", ":mode bogus\n", ":stream on\n", ":exec\n", "cat <<EOF\nhi\n"} {
		var outBuf, errBuf bytes.Buffer
		err := execrepl.Run(context.Background(), execrepl.Config{
			Stdin:            strings.NewReader(line),
			Stdout:           &outBuf,
			Stderr:           &errBuf,
			BatchStopOnError: true,
			Execute:          func(context.Context, execrepl.Submission) error { return nil },
		})
		if !errors.Is(err, execrepl.ErrSyntax) {
			t.Fatalf("%q got err=%v, want ErrSyntax", line, err)
		}
		if domi18n.HasErrorID(err, i18n.KeySFTPUnclosedQuote) {
			t.Fatalf("%q falsely matched KeySFTPUnclosedQuote: %v", line, err)
		}
	}
	var argvOut, argvErr bytes.Buffer
	quoteErr := execrepl.Run(context.Background(), execrepl.Config{
		Stdin:            strings.NewReader(":argv 'unclosed\n"),
		Stdout:           &argvOut,
		Stderr:           &argvErr,
		BatchStopOnError: true,
		Execute:          func(context.Context, execrepl.Submission) error { return nil },
	})
	if !errors.Is(quoteErr, execrepl.ErrSyntax) || !domi18n.HasErrorID(quoteErr, i18n.KeySFTPUnclosedQuote) {
		t.Fatalf("unclosed :argv quote expected ErrSyntax+KeySFTPUnclosedQuote, got %v", quoteErr)
	}

	// 2. handleEditMeta propagates fatal errors and checks DisconnectCh before executing.
	discCh := make(chan struct{})
	var stdout, stderr bytes.Buffer
	editDiscErr := execrepl.Run(context.Background(), execrepl.Config{
		Stdin:        strings.NewReader(":edit\n"),
		Stdout:       &stdout,
		Stderr:       &stderr,
		DisconnectCh: discCh,
		EditScript: func(context.Context, string) (string, bool, error) {
			close(discCh)
			return "echo should-not-run\n", true, nil
		},
		Execute: func(context.Context, execrepl.Submission) error {
			t.Fatal("Execute must not run when session disconnected during :edit")
			return nil
		},
	})
	if !errors.Is(editDiscErr, execrepl.ErrDisconnected) {
		t.Fatalf(":edit with DisconnectCh closed expected ErrDisconnected, got %v", editDiscErr)
	}

	editHaltedErr := execrepl.Run(context.Background(), execrepl.Config{
		Stdin:  strings.NewReader(":edit\n"),
		Stdout: &stdout,
		Stderr: &stderr,
		EditScript: func(context.Context, string) (string, bool, error) {
			return "", false, engine.ErrEngineHalted
		},
		Execute: func(context.Context, execrepl.Submission) error { return nil },
	})
	if !errors.Is(editHaltedErr, engine.ErrEngineHalted) {
		t.Fatalf(":edit returning ErrEngineHalted expected ErrEngineHalted, got %v", editHaltedErr)
	}

	// 3. stepInteractiveLine honors BatchStopOnError on lineedit paste/line limit errors.
	termBigPaste := &fakeRawTerminal{
		tty: true,
		in:  bytes.NewBufferString("\x1b[200~" + strings.Repeat("p", 32) + "\x1b[201~echo never\r"),
	}
	stderr.Reset()
	pasteStopErr := execrepl.Run(context.Background(), execrepl.Config{
		Stdout:           &stdout,
		Stderr:           &stderr,
		RawTerminal:      termBigPaste,
		MaxLineBytes:     64,
		MaxScriptBytes:   16,
		BatchStopOnError: true,
		NoHistory:        true,
		Execute: func(context.Context, execrepl.Submission) error {
			t.Fatal("BatchStopOnError TTY paste limit must not execute subsequent commands")
			return nil
		},
	})
	if !errors.Is(pasteStopErr, engine.ErrLimitExceeded) || !execrepl.IsReportedError(pasteStopErr) {
		t.Fatalf("TTY BatchStopOnError paste overflow got err=%v reported=%v, want reported ErrLimitExceeded", pasteStopErr, execrepl.IsReportedError(pasteStopErr))
	}

	// 4. Escape-only Welcome/Bye/BufferCanceled emit zero blank lines, :edit hidden from completion when nil,
	//    and default help specifies Ctrl-D on an empty line.
	termBlank := &fakeRawTerminal{
		tty: true,
		in:  bytes.NewBufferString(":help\r:ed\t\x15cat <<EOF\r\x03:quit\r"),
	}
	stdout.Reset()
	stderr.Reset()
	err := execrepl.Run(context.Background(), execrepl.Config{
		Stdout:      &stdout,
		Stderr:      &stderr,
		RawTerminal: termBlank,
		NoHistory:   true,
		Text: execrepl.Messages{
			Welcome:        "\x1b[31m   \x1b[0m",
			Bye:            "\x1b[32m\t \x1b[0m",
			BufferCanceled: "\x1b[33m  \x1b[0m",
		},
		Execute: func(context.Context, execrepl.Submission) error { return nil },
	})
	if err != nil {
		t.Fatalf("escape-only messages Run failed: %v", err)
	}
	if stderr.Len() != 0 {
		t.Fatalf("escape-only Welcome/Bye/BufferCanceled must emit zero stderr bytes, got %q", stderr.String())
	}
	if !strings.Contains(stdout.String(), "until Ctrl-D on an empty line") {
		t.Fatalf("default :help missing 'until Ctrl-D on an empty line': %q", stdout.String())
	}
	if strings.Contains(termBlank.out.String(), ":edit ") {
		t.Fatalf("Tab completion must omit :edit when EditScript is nil, term=%q", termBlank.out.String())
	}
}
