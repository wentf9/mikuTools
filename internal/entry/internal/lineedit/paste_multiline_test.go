package lineedit_test

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"go.uber.org/goleak"

	"github.com/wentf9/xops-cli/core/conc"
	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/internal/entry/internal/history"
	"github.com/wentf9/xops-cli/internal/entry/internal/lineedit"
	"github.com/wentf9/xops-cli/internal/i18n"
)

func TestReadLine_PreservePasteNewlinesHeredocWithoutTrailingLF(t *testing.T) {
	defer goleak.VerifyNone(t)

	sess := lineedit.NewSessionState()
	paste := "\x1b[200~cat <<'EOF' >> /etc/hosts\n10.10.1.101 k8s-node1\n\t10.10.1.102 k8s-node2\n\nEOF\x1b[201~\r"
	term := newFakeTerm(paste, 80, 24)
	cfg := lineedit.Config{
		Prompt:                "xops> ",
		Session:               sess,
		ErrSyntax:             i18n.Sentinel(i18n.KeySFTPSyntax),
		PreservePasteNewlines: true,
	}

	want := []string{
		"cat <<'EOF' >> /etc/hosts",
		"10.10.1.101 k8s-node1",
		"\t10.10.1.102 k8s-node2",
		"",
		"EOF",
	}
	for i, w := range want {
		prompt := "xops> "
		if i > 0 {
			prompt = "heredoc(EOF)> "
		}
		cfg.Prompt = prompt
		res, err := lineedit.ReadLine(context.Background(), cfg, term)
		if err != nil {
			t.Fatalf("line %d ReadLine failed: %v", i, err)
		}
		if res.Line != w {
			t.Fatalf("line %d got %q, want %q", i, res.Line, w)
		}
		if i < len(want)-1 && !res.FromPaste {
			t.Fatalf("line %d expected FromPaste=true", i)
		}
	}
	if sess.HasQueuedPaste() {
		t.Fatal("expected paste queue to be fully drained")
	}
}

func TestReadLine_PreservePasteNewlinesTrailingLFAndClearQueue(t *testing.T) {
	defer goleak.VerifyNone(t)

	sess := lineedit.NewSessionState()
	term := newFakeTerm("\x1b[200~echo one\r\necho two\r\n\x1b[201~", 80, 24)
	cfg := lineedit.Config{
		Prompt:                "xops> ",
		Session:               sess,
		ErrSyntax:             i18n.Sentinel(i18n.KeySFTPSyntax),
		PreservePasteNewlines: true,
	}

	r1, err := lineedit.ReadLine(context.Background(), cfg, term)
	if err != nil || r1.Line != "echo one" || !r1.FromPaste {
		t.Fatalf("r1 mismatch: res=%+v err=%v", r1, err)
	}
	if !sess.HasQueuedPaste() {
		t.Fatal("expected second line queued")
	}
	r2, err := lineedit.ReadLine(context.Background(), cfg, term)
	if err != nil || r2.Line != "echo two" || !r2.FromPaste {
		t.Fatalf("r2 mismatch: res=%+v err=%v", r2, err)
	}
	if sess.HasQueuedPaste() {
		t.Fatal("expected queue empty after r2")
	}

	// Single-line paste remains editable until Enter.
	term2 := newFakeTerm("echo \x1b[200~hello world\x1b[201~!\r", 80, 24)
	r3, err := lineedit.ReadLine(context.Background(), cfg, term2)
	if err != nil || r3.Line != "echo hello world!" || r3.FromPaste {
		t.Fatalf("single-line paste mismatch: res=%+v err=%v", r3, err)
	}

	// Oversized multiline paste fails closed.
	errSyntax := i18n.Sentinel(i18n.KeySFTPSyntax)
	cfgSmall := cfg
	cfgSmall.MaxPasteBytes = 8
	cfgSmall.ErrSyntax = errSyntax
	term3 := newFakeTerm("\x1b[200~12345\n67890\x1b[201~", 80, 24)
	if _, err := lineedit.ReadLine(context.Background(), cfgSmall, term3); !errors.Is(err, errSyntax) {
		t.Fatalf("oversized paste expected errSyntax, got %v", err)
	}

	// ClearPasteQueue discards remaining queued lines.
	sess2 := lineedit.NewSessionState()
	cfg2 := cfg
	cfg2.Session = sess2
	term4 := newFakeTerm("\x1b[200~a\nb\nc\n\x1b[201~", 80, 24)
	if _, err := lineedit.ReadLine(context.Background(), cfg2, term4); err != nil {
		t.Fatalf("ReadLine(term4): %v", err)
	}
	if !sess2.HasQueuedPaste() {
		t.Fatal("expected queued lines before ClearPasteQueue")
	}
	sess2.ClearPasteQueue()
	if sess2.HasQueuedPaste() {
		t.Fatal("ClearPasteQueue did not clear queue")
	}
}

func TestReadLine_PreservePasteTabsOnFinalLineSingleLineAndEditing(t *testing.T) {
	defer goleak.VerifyNone(t)

	// Repro: cat <<-'EOF'\n\thello\n\tEOF without trailing LF + Enter must preserve \t on final line.
	sess := lineedit.NewSessionState()
	term := newFakeTerm("\x1b[200~cat <<-'EOF'\n\thello\n\tEOF\x1b[201~\r", 80, 24)
	cfg := lineedit.Config{
		Prompt:                "xops> ",
		Session:               sess,
		ErrSyntax:             i18n.Sentinel(i18n.KeySFTPSyntax),
		PreservePasteNewlines: true,
	}
	want := []string{"cat <<-'EOF'", "\thello", "\tEOF"}
	for i, w := range want {
		if i > 0 {
			cfg.Prompt = "heredoc(EOF)> "
		}
		res, err := lineedit.ReadLine(context.Background(), cfg, term)
		if err != nil {
			t.Fatalf("line %d ReadLine failed: %v", i, err)
		}
		if res.Line != w {
			t.Fatalf("line %d got %q, want %q", i, res.Line, w)
		}
	}
	rendered := term.out.String()
	if strings.ContainsRune(rendered, '\t') {
		t.Fatalf("rendered terminal output must expand tabs visually, got literal tab in %q", rendered)
	}
	if !strings.Contains(rendered, "    EOF") {
		t.Fatalf("rendered terminal output must display expanded tab before EOF, got %q", rendered)
	}

	// Single-line paste on heredoc continuation prompt preserves \t.
	termSingle := newFakeTerm("\x1b[200~\tEOF\x1b[201~\r", 80, 24)
	resSingle, err := lineedit.ReadLine(context.Background(), cfg, termSingle)
	if err != nil || resSingle.Line != "\tEOF" {
		t.Fatalf("single-line tab paste = (%+v, %v), want %q", resSingle, err, "\tEOF")
	}
	if strings.ContainsRune(termSingle.out.String(), '\t') || !strings.Contains(termSingle.out.String(), "    EOF") {
		t.Fatalf("single-line tab paste visual render mismatch: %q", termSingle.out.String())
	}

	// Cursor movement and backspace treat \t as a standalone cluster (never merged with preceding rune).
	termEdit := newFakeTerm("\x1b[200~a\tb\x1b[201~\x1b[D\x7f\r", 80, 24)
	resEdit, err := lineedit.ReadLine(context.Background(), cfg, termEdit)
	if err != nil || resEdit.Line != "ab" {
		t.Fatalf("backspace on pasted tab = (%+v, %v), want %q", resEdit, err, "ab")
	}

	// Unsafe escapes/bidi are still stripped on final pasted tab line while preserving \t.
	sessUnsafe := lineedit.NewSessionState()
	cfgUnsafe := cfg
	cfgUnsafe.Session = sessUnsafe
	termUnsafe := newFakeTerm("\x1b[200~head\n\x1b[31m\tEOF\x1b[0m\u202e\x1b[201~\r", 80, 24)
	if r1, err := lineedit.ReadLine(context.Background(), cfgUnsafe, termUnsafe); err != nil || r1.Line != "head" {
		t.Fatalf("unsafe line 1 = (%+v, %v)", r1, err)
	}
	if r2, err := lineedit.ReadLine(context.Background(), cfgUnsafe, termUnsafe); err != nil || r2.Line != "\tEOF" {
		t.Fatalf("unsafe line 2 = (%+v, %v), want %q", r2, err, "\tEOF")
	}

	// PreservePasteNewlines=false (sftpshell) continues folding pasted tabs to spaces.
	cfgSFTP := lineedit.Config{
		Prompt:                "sftp:/> ",
		PreservePasteNewlines: false,
	}
	termSFTP := newFakeTerm("\x1b[200~\tEOF\x1b[201~\r", 80, 24)
	resSFTP, err := lineedit.ReadLine(context.Background(), cfgSFTP, termSFTP)
	if err != nil || resSFTP.Line != " EOF" {
		t.Fatalf("sftpshell paste mode = (%+v, %v), want %q", resSFTP, err, " EOF")
	}
}

func TestReadLine_LargeMidLinePasteAndCursorMotionLinearTime(t *testing.T) {
	defer goleak.VerifyNone(t)

	const payloadSize = 64 << 10
	payload := strings.Repeat("x", payloadSize)
	want := `echo "` + strings.Repeat("x", payloadSize-1) + `"`

	for _, preserveNewlines := range []bool{false, true} {
		name := "sftpshell_mode"
		if preserveNewlines {
			name = "multiline_mode"
		}
		t.Run(name, func(t *testing.T) {
			// Type echo "", move Left before closing quote, paste 64 KiB mid-line,
			// then move Left and Backspace on the 64 KiB line.
			input := `echo ""` + "\x1b[D\x1b[200~" + payload + "\x1b[201~\x1b[D\x7f\r"
			term := newFakeTerm(input, 80, 24)
			start := time.Now()
			res, err := lineedit.ReadLine(context.Background(), lineedit.Config{
				Prompt:                "xops> ",
				MaxPasteBytes:         payloadSize,
				PreservePasteNewlines: preserveNewlines,
				SuppressOutput:        true,
			}, term)
			elapsed := time.Since(start)
			if err != nil {
				t.Fatalf("ReadLine failed: %v", err)
			}
			if res.Line != want {
				t.Fatalf("line len=%d, want len=%d", len(res.Line), len(want))
			}
			if elapsed > 5*time.Second {
				t.Fatalf("64 KiB mid-line paste + Left/Backspace took too long: %v", elapsed)
			}
		})
	}
}

func TestReadLine_NestedPasteStartAndStrayPasteEnd(t *testing.T) {
	defer goleak.VerifyNone(t)

	errSyntax := i18n.Sentinel(i18n.KeySFTPSyntax)

	// Nested \x1b[200~ in multiline paste must not discard earlier lines.
	sess := lineedit.NewSessionState()
	cfg := lineedit.Config{
		Prompt:                "xops> ",
		Session:               sess,
		ErrSyntax:             errSyntax,
		PreservePasteNewlines: true,
	}
	term := newFakeTerm("\x1b[200~line1\nline2\n\x1b[200~line3\x1b[201~\r", 80, 24)
	want := []string{"line1", "line2", "line3"}
	for i, w := range want {
		res, err := lineedit.ReadLine(context.Background(), cfg, term)
		if err != nil || res.Line != w {
			t.Fatalf("nested multiline line %d = (%+v, %v), want %q", i, res, err, w)
		}
	}

	// Nested \x1b[200~ after exceeding MaxPasteBytes must not clear pasteExceed.
	cfgSmall := cfg
	cfgSmall.Session = lineedit.NewSessionState()
	cfgSmall.MaxPasteBytes = 8
	termOver := newFakeTerm("\x1b[200~123456789\x1b[200~ok\x1b[201~", 80, 24)
	_, err := lineedit.ReadLine(context.Background(), cfgSmall, termOver)
	if !errors.Is(err, errSyntax) || !domi18n.HasErrorID(err, i18n.KeySFTPPasteTooLarge) {
		t.Fatalf("nested paste bypass expected KeySFTPPasteTooLarge, got %v", err)
	}

	// Single-line paste mode (PreservePasteNewlines=false) cannot bypass MaxPasteBytes via nested \x1b[200~.
	termSingleOver := newFakeTerm("\x1b[200~12345\x1b[200~67890\x1b[201~", 80, 24)
	_, err = lineedit.ReadLine(context.Background(), lineedit.Config{
		Prompt:                "sftp:/> ",
		MaxPasteBytes:         8,
		ErrSyntax:             errSyntax,
		PreservePasteNewlines: false,
	}, termSingleOver)
	if !errors.Is(err, errSyntax) || !domi18n.HasErrorID(err, i18n.KeySFTPPasteTooLarge) {
		t.Fatalf("single-line nested paste bypass expected KeySFTPPasteTooLarge, got %v", err)
	}

	// Stray \x1b[201~ outside paste is ignored cleanly.
	termStray := newFakeTerm("echo \x1b[201~ok\r", 80, 24)
	resStray, err := lineedit.ReadLine(context.Background(), lineedit.Config{
		Prompt:                "xops> ",
		PreservePasteNewlines: true,
	}, termStray)
	if err != nil || resStray.Line != "echo ok" {
		t.Fatalf("stray paste end = (%+v, %v), want %q", resStray, err, "echo ok")
	}
}

func TestReadLine_MultilinePasteOversizedLineFailsClosed(t *testing.T) {
	defer goleak.VerifyNone(t)

	errSyntax := i18n.Sentinel(i18n.KeySFTPSyntax)
	cases := []struct {
		name  string
		input string
	}{
		{
			name:  "first_line_with_prefix_exceeds_max_line_bytes",
			input: "prefix \x1b[200~123456\necho ok\n\x1b[201~",
		},
		{
			name:  "mid_line_exceeds_max_line_bytes",
			input: "\x1b[200~ok\n0123456789abc\ntail\n\x1b[201~",
		},
		{
			name:  "tail_line_with_suffix_exceeds_max_line_bytes",
			input: "SUFFIX\x01\x1b[200~ok\n1234567\x1b[201~",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sess := lineedit.NewSessionState()
			term := newFakeTerm(tc.input, 80, 24)
			res, err := lineedit.ReadLine(context.Background(), lineedit.Config{
				Prompt:                "xops> ",
				MaxLineBytes:          12,
				MaxPasteBytes:         128,
				Session:               sess,
				ErrSyntax:             errSyntax,
				PreservePasteNewlines: true,
			}, term)
			if !errors.Is(err, errSyntax) {
				t.Fatalf("expected errSyntax, got res=%+v err=%v", res, err)
			}
			if !domi18n.HasErrorID(err, i18n.KeySFTPLineTooLong) {
				id, ok := domi18n.ErrorID(err)
				t.Fatalf("ErrorID = (%q, %v), want %q", id, ok, i18n.KeySFTPLineTooLong)
			}
			if res.Line != "" || res.FromPaste {
				t.Fatalf("oversized multiline paste must not submit partial line: %+v", res)
			}
			if sess.HasQueuedPaste() {
				t.Fatal("oversized multiline paste must not enqueue partial lines")
			}
		})
	}
}

func TestReadLine_MultilinePastePrefixAndSuffix(t *testing.T) {
	defer goleak.VerifyNone(t)

	// Without trailing LF: prefix attaches to first line, suffix attaches to editable tail.
	sess1 := lineedit.NewSessionState()
	cfg1 := lineedit.Config{
		Prompt:                "xops> ",
		Session:               sess1,
		PreservePasteNewlines: true,
	}
	term1 := newFakeTerm("echo ()\x1b[D\x1b[200~a\nb\nc\x1b[201~!\r", 80, 24)
	r1, err := lineedit.ReadLine(context.Background(), cfg1, term1)
	if err != nil || r1.Line != "echo (a" || !r1.FromPaste {
		t.Fatalf("line 1 = (%+v, %v), want %q", r1, err, "echo (a")
	}
	r2, err := lineedit.ReadLine(context.Background(), cfg1, term1)
	if err != nil || r2.Line != "b" || !r2.FromPaste {
		t.Fatalf("line 2 = (%+v, %v), want %q", r2, err, "b")
	}
	r3, err := lineedit.ReadLine(context.Background(), cfg1, term1)
	if err != nil || r3.Line != "c)!" || r3.FromPaste {
		t.Fatalf("line 3 = (%+v, %v), want %q", r3, err, "c)!")
	}

	// With trailing LF: suffix alone remains editable on final line.
	sess2 := lineedit.NewSessionState()
	cfg2 := lineedit.Config{
		Prompt:                "xops> ",
		Session:               sess2,
		PreservePasteNewlines: true,
	}
	term2 := newFakeTerm("echo ()\x1b[D\x1b[200~a\nb\n\x1b[201~!\r", 80, 24)
	r1, err = lineedit.ReadLine(context.Background(), cfg2, term2)
	if err != nil || r1.Line != "echo (a" || !r1.FromPaste {
		t.Fatalf("trailing-LF line 1 = (%+v, %v)", r1, err)
	}
	r2, err = lineedit.ReadLine(context.Background(), cfg2, term2)
	if err != nil || r2.Line != "b" || !r2.FromPaste {
		t.Fatalf("trailing-LF line 2 = (%+v, %v)", r2, err)
	}
	r3, err = lineedit.ReadLine(context.Background(), cfg2, term2)
	if err != nil || r3.Line != ")!" || r3.FromPaste {
		t.Fatalf("trailing-LF line 3 = (%+v, %v), want %q", r3, err, ")!")
	}
}

func TestReadLine_DisconnectDuringQueuedPasteDrain(t *testing.T) {
	defer goleak.VerifyNone(t)

	sess := lineedit.NewSessionState()
	discCh := make(chan struct{})
	term := newFakeTerm("\x1b[200~one\ntwo\nthree\n\x1b[201~", 80, 24)
	cfg := lineedit.Config{
		Prompt:                "xops> ",
		Session:               sess,
		DisconnectCh:          discCh,
		PreservePasteNewlines: true,
	}

	r1, err := lineedit.ReadLine(context.Background(), cfg, term)
	if err != nil || r1.Line != "one" || !r1.FromPaste {
		t.Fatalf("first pasted line = (%+v, %v)", r1, err)
	}
	if !sess.HasQueuedPaste() {
		t.Fatal("expected remaining pasted lines queued")
	}

	close(discCh)
	beforeOut := term.out.Len()
	r2, err := lineedit.ReadLine(context.Background(), cfg, term)
	if err != nil || !r2.Disconnected || r2.Line != "" || r2.FromPaste {
		t.Fatalf("closed DisconnectCh during queuedPaste drain = (%+v, %v), want Disconnected=true", r2, err)
	}
	if strings.Contains(term.out.String()[beforeOut:], "two") {
		t.Fatalf("disconnected ReadLine must not echo queued paste line: %q", term.out.String()[beforeOut:])
	}
	if !sess.HasQueuedPaste() {
		t.Fatal("disconnected ReadLine must not pop queued paste line")
	}
}

func TestReadLine_NarrowViewportAndResizeShrinkWithTabs(t *testing.T) {
	defer goleak.VerifyNone(t)

	// Narrow viewport with tabs and cursor motion across tabs.
	termNarrow := newFakeTerm("\x1b[200~a\tb\tc\x1b[201~\x1b[D\x1b[D\x1b[D\x1b[D\r", 10, 4)
	resNarrow, err := lineedit.ReadLine(context.Background(), lineedit.Config{
		Prompt:                "> ",
		PreservePasteNewlines: true,
	}, termNarrow)
	if err != nil || resNarrow.Line != "a\tb\tc" {
		t.Fatalf("narrow tab ReadLine = (%+v, %v), want %q", resNarrow, err, "a\tb\tc")
	}
	if strings.ContainsRune(termNarrow.out.String(), '\t') {
		t.Fatalf("narrow tab render leaked literal tab: %q", termNarrow.out.String())
	}
	assertAllFramesWithinBounds(t, termNarrow.out.String(), 10, 4)

	// Resize shrink with expanded tabs in buffer computes exact physical rewind rows.
	// Prompt "> " (2 cols) + 4 tabs (16 cols) + "abcd" (4 cols) = 22 cols.
	// Shrinking from 40 to 10 cols wraps 22 cols onto 3 physical rows -> rewind 2 rows.
	term := newAsyncTerm(40, 24)
	doneCh := make(chan lineedit.Result, 1)
	err = conc.RunScoped(context.Background(), func(_ context.Context, n *conc.Nursery) error {
		if gErr := n.Go(func(gCtx context.Context) error {
			res, rErr := lineedit.ReadLine(gCtx, lineedit.Config{
				Prompt:                "> ",
				PreservePasteNewlines: true,
			}, term)
			if rErr != nil {
				return rErr
			}
			doneCh <- res
			return nil
		}); gErr != nil {
			return gErr
		}

		term.waitOutputContains(t, "> ")
		term.feed("\x1b[200~\t\t\t\tabcd\x1b[201~")
		term.waitOutputContains(t, "                abcd")
		before := len(term.outputString())

		term.setSize(10, 24)
		waitOutputAfterContains(t, term, before, "\x1b[2A\r\x1b[J")

		term.feed("\r")
		res := <-doneCh
		if res.Line != "\t\t\t\tabcd" {
			t.Fatalf("tab resize shrink line = %q, want %q", res.Line, "\t\t\t\tabcd")
		}
		if strings.ContainsRune(term.outputString(), '\t') {
			t.Fatalf("tab resize shrink leaked literal tab: %q", term.outputString())
		}
		return nil
	})
	if err != nil {
		t.Fatalf("tab resize shrink test failed: %v", err)
	}
}

func TestReadLine_KittyCSIuInsideBracketedPasteStripped(t *testing.T) {
	defer goleak.VerifyNone(t)

	// Multiline paste mode: Kitty CSI u Enter/Tab (7-bit & 8-bit CSI) must be stripped,
	// never splitting lines, inserting tabs, or auto-submitting.
	sess := lineedit.NewSessionState()
	termMulti := newFakeTerm("\x1b[200~echo \x1b[13urm -rf /\x1b[9u\x1b[13;1u\xc2\x9b13u\x1b[201~\r", 80, 24)
	resMulti, err := lineedit.ReadLine(context.Background(), lineedit.Config{
		Prompt:                "xops> ",
		Session:               sess,
		PreservePasteNewlines: true,
	}, termMulti)
	if err != nil || resMulti.Line != "echo rm -rf /" || resMulti.FromPaste {
		t.Fatalf("CSI u in multiline paste = (%+v, %v), want %q with FromPaste=false", resMulti, err, "echo rm -rf /")
	}
	if sess.HasQueuedPaste() {
		t.Fatal("CSI u Enter inside paste must not split or queue lines")
	}

	// Single-line paste mode: Kitty CSI u Enter/Tab must be stripped, not folded to spaces.
	termSingle := newFakeTerm("\x1b[200~echo\x1b[13uworld\x1b[9utab\x1b[201~\r", 80, 24)
	resSingle, err := lineedit.ReadLine(context.Background(), lineedit.Config{
		Prompt:                "sftp:/> ",
		PreservePasteNewlines: false,
	}, termSingle)
	if err != nil || resSingle.Line != "echoworldtab" {
		t.Fatalf("CSI u in single-line paste = (%+v, %v), want %q", resSingle, err, "echoworldtab")
	}
}

type stagedAbortTerm struct {
	mu           sync.Mutex
	firstPayload []byte
	firstSent    bool
	blockedCh    chan struct{}
	blockedOnce  sync.Once
	out          strings.Builder
}

func (s *stagedAbortTerm) ReadContext(ctx context.Context, p []byte) (int, error) {
	s.mu.Lock()
	if !s.firstSent {
		s.firstSent = true
		n := copy(p, s.firstPayload)
		s.mu.Unlock()
		return n, nil
	}
	s.mu.Unlock()
	s.blockedOnce.Do(func() { close(s.blockedCh) })
	<-ctx.Done()
	return 0, ctx.Err()
}

func (s *stagedAbortTerm) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.out.Write(p)
}
func (s *stagedAbortTerm) Size() (int, int, bool)        { return 80, 24, true }
func (s *stagedAbortTerm) ResizeEvents() <-chan struct{} { return nil }

func abortActivePasteCall(t *testing.T, sess *lineedit.SessionState, partialPaste string) {
	t.Helper()
	term := &stagedAbortTerm{
		firstPayload: []byte(partialPaste),
		blockedCh:    make(chan struct{}),
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	err := conc.RunScoped(context.Background(), func(_ context.Context, n *conc.Nursery) error {
		if gErr := n.Go(func(context.Context) error {
			<-term.blockedCh
			cancel()
			return nil
		}); gErr != nil {
			return gErr
		}
		_, rErr := lineedit.ReadLine(ctx, lineedit.Config{
			Prompt:                "xops> ",
			Session:               sess,
			PreservePasteNewlines: true,
		}, term)
		if !errors.Is(rErr, context.Canceled) {
			t.Fatalf("aborted paste ReadLine got err=%v, want context.Canceled", rErr)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("RunScoped abort paste failed: %v", err)
	}
}

func TestReadLine_AbortedPasteDropsTrailingBytesAcrossSessionReuse(t *testing.T) {
	defer goleak.VerifyNone(t)

	// Subcase 1: Aborted ReadLine mid-paste -> subsequent ReadLine reusing SessionState
	// drops buffered stale lines and trailing paste bytes up to \x1b[201~.
	sess1 := lineedit.NewSessionState()
	abortActivePasteCall(t, sess1, "\x1b[200~rm -rf /tmp/x\n")
	termNext := newFakeTerm("stale tail\n\x1b[200~nested\x1b[201~echo ok\r", 80, 24)
	resNext, err := lineedit.ReadLine(context.Background(), lineedit.Config{
		Prompt:                "xops> ",
		Session:               sess1,
		PreservePasteNewlines: true,
	}, termNext)
	if err != nil || resNext.Line != "echo ok" || resNext.FromPaste {
		t.Fatalf("ReadLine after aborted paste = (%+v, %v), want %q", resNext, err, "echo ok")
	}
	if sess1.HasQueuedPaste() {
		t.Fatal("stale paste lines must not leak into paste queue")
	}

	// Subcase 2: Aborted ReadLine mid-paste -> subsequent ReadConfirm reusing SessionState
	// drops trailing paste bytes up to \x1b[201~ and reads real confirmation input.
	sess2 := lineedit.NewSessionState()
	abortActivePasteCall(t, sess2, "\x1b[200~rm -rf /tmp/x\n")
	termConfirm := newFakeTerm("stale tail\x1b[201~y\r", 80, 24)
	cRes, err := lineedit.ReadConfirm(context.Background(), lineedit.ConfirmConfig{
		Prompt:  "Continue? [y/N]: ",
		Session: sess2,
	}, termConfirm)
	if err != nil || cRes.Outcome != lineedit.ConfirmYes || cRes.Answer != "y" {
		t.Fatalf("ReadConfirm after aborted paste = (%+v, %v), want ConfirmYes('y')", cRes, err)
	}

	// Subcase 3: Aborted ReadLine mid-paste -> subsequent ReadLine hits EOF before \x1b[201~.
	sess3 := lineedit.NewSessionState()
	abortActivePasteCall(t, sess3, "\x1b[200~rm -rf /tmp/x\n")
	termEOF := newFakeTerm("stale tail without end", 80, 24)
	resEOF, err := lineedit.ReadLine(context.Background(), lineedit.Config{
		Prompt:                "xops> ",
		Session:               sess3,
		PreservePasteNewlines: true,
	}, termEOF)
	if err != nil || !resEOF.EOF || resEOF.Line != "" {
		t.Fatalf("EOF after aborted paste = (%+v, %v), want EOF with empty line", resEOF, err)
	}
}

func TestReadLine_MultilinePasteInCtrlRSearchAndUnclosedEOF(t *testing.T) {
	defer goleak.VerifyNone(t)

	// Bracketed paste during Ctrl+R search with PreservePasteNewlines=true strips newlines/tabs.
	sessSearch := lineedit.NewSessionState()
	hist := history.New(10, []string{"echo alpha", "echo beta", "echo gamma"})
	termSearch := newFakeTerm("\x12\x1b[200~beta\n\t\x1b[201~\x1b\r", 80, 24)
	resSearch, err := lineedit.ReadLine(context.Background(), lineedit.Config{
		Prompt:                "xops> ",
		History:               hist,
		Session:               sessSearch,
		EscTimeout:            10 * time.Millisecond,
		PreservePasteNewlines: true,
	}, termSearch)
	if err != nil || resSearch.Line != "echo beta" {
		t.Fatalf("Ctrl+R paste in multiline mode = (%+v, %v), want %q", resSearch, err, "echo beta")
	}
	if sessSearch.HasQueuedPaste() {
		t.Fatal("Ctrl+R paste must not queue multiline paste lines")
	}

	// Unclosed multiline paste hitting EOF fails closed without submitting or queueing lines.
	sessEOF := lineedit.NewSessionState()
	termEOF := newFakeTerm("\x1b[200~rm -rf /\necho second", 80, 24)
	resEOF, err := lineedit.ReadLine(context.Background(), lineedit.Config{
		Prompt:                "xops> ",
		Session:               sessEOF,
		PreservePasteNewlines: true,
	}, termEOF)
	if err != nil || !resEOF.EOF || resEOF.Line != "" {
		t.Fatalf("unclosed multiline paste EOF = (%+v, %v), want EOF with empty line", resEOF, err)
	}
	if sessEOF.HasQueuedPaste() {
		t.Fatal("unclosed multiline paste EOF must not queue lines")
	}
}

func TestReadLineAndConfirm_NilContextUsesCommonNilContextError(t *testing.T) {
	defer goleak.VerifyNone(t)

	var nilCtx context.Context
	_, err := lineedit.ReadLine(nilCtx, lineedit.Config{Prompt: "xops> "}, newFakeTerm("", 80, 24))
	if err == nil {
		t.Fatal("ReadLine(nil) must return error")
	}
	if id, ok := domi18n.ErrorID(err); !ok || id != domi18n.KeyCommonNilContext {
		t.Fatalf("ReadLine(nil) ErrorID = (%q, %v), want %q", id, ok, domi18n.KeyCommonNilContext)
	}
	if strings.Contains(err.Error(), "sftpshell") {
		t.Fatalf("ReadLine(nil) leaked sftpshell identity: %q", err.Error())
	}

	_, err = lineedit.ReadConfirm(nilCtx, lineedit.ConfirmConfig{Prompt: "Continue? "}, newFakeTerm("", 80, 24))
	if err == nil {
		t.Fatal("ReadConfirm(nil) must return error")
	}
	if id, ok := domi18n.ErrorID(err); !ok || id != domi18n.KeyCommonNilContext {
		t.Fatalf("ReadConfirm(nil) ErrorID = (%q, %v), want %q", id, ok, domi18n.KeyCommonNilContext)
	}
	if strings.Contains(err.Error(), "sftpshell") {
		t.Fatalf("ReadConfirm(nil) leaked sftpshell identity: %q", err.Error())
	}
}

func TestReadLine_LargeCtrlRPasteAndCtrlWLinearTime(t *testing.T) {
	defer goleak.VerifyNone(t)

	const wordBytes = 128 << 10
	payload := "alpha " + strings.Repeat("x", wordBytes)
	hist := history.New(10, []string{"echo alpha", "echo beta"})

	// Ctrl+R, paste 128 KiB two-word query, Ctrl+W deletes the 128 KiB word,
	// Backspace removes the trailing space leaving "alpha", Esc accepts match, Enter submits.
	// SuppressOutput=false also exercises scrolled status rendering (scanBackwardClusters).
	input := "\x12\x1b[200~" + payload + "\x1b[201~\x17\x7f\x1b\r"
	term := newFakeTerm(input, 80, 24)
	start := time.Now()
	res, err := lineedit.ReadLine(context.Background(), lineedit.Config{
		Prompt:                "xops> ",
		History:               hist,
		MaxLineBytes:          256 << 10,
		MaxPasteBytes:         256 << 10,
		EscTimeout:            10 * time.Millisecond,
		PreservePasteNewlines: true,
	}, term)
	elapsed := time.Since(start)
	if err != nil || res.Line != "echo alpha" {
		t.Fatalf("large Ctrl+R paste + Ctrl+W = (%+v, %v), want %q", res, err, "echo alpha")
	}
	if elapsed > 5*time.Second {
		t.Fatalf("large Ctrl+R paste + Ctrl+W took too long: %v", elapsed)
	}
}

func TestReadLine_LargeBarrierFreeUnicodeCtrlWLinearTime(t *testing.T) {
	defer goleak.VerifyNone(t)

	cases := []struct {
		name  string
		token string
	}{
		{
			name:  "regional_indicator_128k",
			token: strings.Repeat("🇺🇸", 16384), // 32,768 RI runes = 128 KiB, zero cluster barriers
		},
		{
			name:  "combining_marks_64k",
			token: "a" + strings.Repeat("\u0301", 32768), // 32,768 Mn combining marks = 64 KiB, zero cluster barriers
		},
		{
			name:  "emoji_skin_tone_128k",
			token: "👍" + strings.Repeat("\U0001f3fb", 32768), // 32,768 Sk modifiers = 128 KiB, zero cluster barriers
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Verify the barrier-free payload actually enters the line buffer unsanitized before Ctrl+W.
			termKeep := newFakeTerm("keep \x1b[200~"+tc.token+"\x1b[201~\r", 80, 24)
			resKeep, err := lineedit.ReadLine(context.Background(), lineedit.Config{
				Prompt:                "xops> ",
				MaxLineBytes:          256 << 10,
				MaxPasteBytes:         256 << 10,
				PreservePasteNewlines: true,
				SuppressOutput:        true,
			}, termKeep)
			if err != nil || len(resKeep.Line) != len("keep ")+len(tc.token) {
				t.Fatalf("barrier-free paste len = (%d, %v), want %d", len(resKeep.Line), err, len("keep ")+len(tc.token))
			}

			input := "keep \x1b[200~" + tc.token + "\x1b[201~\x17\r"
			term := newFakeTerm(input, 80, 24)
			start := time.Now()
			res, err := lineedit.ReadLine(context.Background(), lineedit.Config{
				Prompt:                "xops> ",
				MaxLineBytes:          256 << 10,
				MaxPasteBytes:         256 << 10,
				PreservePasteNewlines: true,
				SuppressOutput:        true,
			}, term)
			elapsed := time.Since(start)
			if err != nil || res.Line != "keep " {
				t.Fatalf("barrier-free Ctrl+W = (%q, %v), want %q", res.Line, err, "keep ")
			}
			if elapsed > 5*time.Second {
				t.Fatalf("barrier-free Ctrl+W took too long: %v", elapsed)
			}
		})
	}
}

func TestReadLine_C1CSIPasteEndCannotBreakOut(t *testing.T) {
	defer goleak.VerifyNone(t)

	// VTParser discards all UTF-8 C1 CSI (U+009B) sequences so pasted \xc2\x9b201~ cannot spoof EventPasteEnd.
	for _, seq := range []string{"\xc2\x9b200~", "\xc2\x9b201~", "\xc2\x9b13u", "\xc2\x9bA"} {
		var p lineedit.VTParser
		if evs := p.Feed([]byte(seq)); len(evs) != 0 {
			t.Fatalf("C1 CSI %q emitted events %+v, want none", seq, evs)
		}
	}

	// Pressing Esc immediately before a bracketed paste (\x1b\x1b[200~) must still
	// enter bracketed paste so pasted newlines are never executed as live keystrokes.
	{
		var p lineedit.VTParser
		evs := p.Feed([]byte("\x1b\x1b[200~"))
		if len(evs) != 2 || evs[0].Kind != lineedit.EventEscape || evs[1].Kind != lineedit.EventPasteStart {
			t.Fatalf("Esc before paste start emitted %+v, want [EventEscape, EventPasteStart]", evs)
		}
		term := newFakeTerm("\x1b\x1b[200~rm -rf /tmp/x\r\x1b[201~\x03", 80, 24)
		res, err := lineedit.ReadLine(context.Background(), lineedit.Config{
			Prompt:                "sftp:/> ",
			PreservePasteNewlines: false,
		}, term)
		if err != nil || !res.Interrupted || res.Line != "" {
			t.Fatalf("Esc+paste broke bracketed paste protection: res=%+v err=%v", res, err)
		}
	}

	// Single-line paste mode (sftpshell): \xc2\x9b201~ cannot break out to execute !id\r.
	termAbort := newFakeTerm("\x1b[200~safe\xc2\x9b201~\x15!id\r\x1b[201~\x03", 80, 24)
	resAbort, err := lineedit.ReadLine(context.Background(), lineedit.Config{
		Prompt:                "sftp:/> ",
		PreservePasteNewlines: false,
	}, termAbort)
	if err != nil || !resAbort.Interrupted || resAbort.Line != "" {
		t.Fatalf("single-line C1 spoof broke out of paste: res=%+v err=%v", resAbort, err)
	}
	termSubmit := newFakeTerm("\x1b[200~safe\xc2\x9b201~\x15!id\r\x1b[201~\r", 80, 24)
	resSubmit, err := lineedit.ReadLine(context.Background(), lineedit.Config{
		Prompt:                "sftp:/> ",
		PreservePasteNewlines: false,
	}, termSubmit)
	if err != nil || resSubmit.Line != "safe!id " {
		t.Fatalf("single-line C1 spoof line = (%+v, %v), want %q", resSubmit, err, "safe!id ")
	}

	// Multiline paste mode (execrepl): \xc2\x9b201~ cannot break out or submit before Ctrl+C.
	sess := lineedit.NewSessionState()
	term := newFakeTerm("\x1b[200~safe\xc2\x9b201~\x15rm -rf /\x1b[201~\x03", 80, 24)
	res, err := lineedit.ReadLine(context.Background(), lineedit.Config{
		Prompt:                "xops> ",
		Session:               sess,
		PreservePasteNewlines: true,
	}, term)
	if err != nil || !res.Interrupted || res.Line != "" || sess.HasQueuedPaste() {
		t.Fatalf("multiline C1 spoof broke out of paste: res=%+v err=%v queued=%v", res, err, sess.HasQueuedPaste())
	}

	// ReadConfirm: \xc2\x9b201~ cannot break out to wipe 'n' and submit 'y'.
	cRes, err := lineedit.ReadConfirm(context.Background(), lineedit.ConfirmConfig{
		Prompt: "Delete? [y/N]: ",
	}, newFakeTerm("\x1b[200~n\xc2\x9b201~\x15y\r\x1b[201~\r", 80, 24))
	if err != nil || cRes.Outcome != lineedit.ConfirmNo || cRes.Answer != "ny" {
		t.Fatalf("ReadConfirm C1 spoof = (%+v, %v), want ConfirmNo('ny')", cRes, err)
	}

	// Aborted paste drain: \xc2\x9b201~ inside stale paste body cannot exit pasteAborted early.
	sessAborted := lineedit.NewSessionState()
	abortActivePasteCall(t, sessAborted, "\x1b[200~rm -rf /tmp/x\n")
	resAfter, err := lineedit.ReadLine(context.Background(), lineedit.Config{
		Prompt:                "xops> ",
		Session:               sessAborted,
		PreservePasteNewlines: true,
	}, newFakeTerm("stale\xc2\x9b201~rm -rf /\r\x1b[201~echo ok\r", 80, 24))
	if err != nil || resAfter.Line != "echo ok" || resAfter.FromPaste || sessAborted.HasQueuedPaste() {
		t.Fatalf("aborted paste C1 spoof leaked = (%+v, %v, queued=%v), want %q", resAfter, err, sessAborted.HasQueuedPaste(), "echo ok")
	}
}

func TestReadLine_EscTimeoutMidPasteDoesNotSplitPasteEnd(t *testing.T) {
	defer goleak.VerifyNone(t)

	for _, preserveNewlines := range []bool{false, true} {
		name := "sftpshell_mode"
		if preserveNewlines {
			name = "multiline_mode"
		}
		t.Run(name, func(t *testing.T) {
			term := newAsyncTerm(80, 24)
			doneCh := make(chan lineedit.Result, 1)
			err := conc.RunScoped(context.Background(), func(_ context.Context, n *conc.Nursery) error {
				if gErr := n.Go(func(gCtx context.Context) error {
					res, rErr := lineedit.ReadLine(gCtx, lineedit.Config{
						Prompt:                "xops> ",
						EscTimeout:            15 * time.Millisecond,
						PreservePasteNewlines: preserveNewlines,
					}, term)
					if rErr != nil {
						return rErr
					}
					doneCh <- res
					return nil
				}); gErr != nil {
					return gErr
				}

				term.waitOutputContains(t, "xops> ")
				term.feed("\x1b[200~echo ok\x1b")
				wait := time.NewTimer(50 * time.Millisecond)
				<-wait.C
				wait.Stop()
				term.feed("[201~\r")

				res := <-doneCh
				if res.Line != "echo ok" || res.EOF || res.Interrupted {
					t.Fatalf("chunked paste end across EscTimeout = %+v, want %q", res, "echo ok")
				}
				return nil
			})
			if err != nil {
				t.Fatalf("chunked paste end test failed: %v", err)
			}
		})
	}
}

func TestReadLine_SingleLinePasteOversizedFailsClosed(t *testing.T) {
	defer goleak.VerifyNone(t)

	errSyntax := i18n.Sentinel(i18n.KeySFTPSyntax)
	for _, preserveNewlines := range []bool{false, true} {
		for _, tc := range []struct {
			name  string
			input string
		}{
			{name: "single_line_exceeds_max_line_bytes", input: "\x1b[200~0123456789abc\x1b[201~"},
			{name: "single_line_with_prefix_exceeds_max_line_bytes", input: "prefix \x1b[200~123456\x1b[201~"},
		} {
			mode := "sftpshell"
			if preserveNewlines {
				mode = "multiline"
			}
			t.Run(mode+"_"+tc.name, func(t *testing.T) {
				term := newFakeTerm(tc.input, 80, 24)
				res, err := lineedit.ReadLine(context.Background(), lineedit.Config{
					Prompt:                "xops> ",
					MaxLineBytes:          12,
					MaxPasteBytes:         128,
					ErrSyntax:             errSyntax,
					PreservePasteNewlines: preserveNewlines,
				}, term)
				if !errors.Is(err, errSyntax) || !domi18n.HasErrorID(err, i18n.KeySFTPLineTooLong) {
					t.Fatalf("oversized single-line paste = (%+v, %v), want KeySFTPLineTooLong", res, err)
				}
				if res.Line != "" {
					t.Fatalf("oversized single-line paste must fail closed with empty line: %+v", res)
				}
			})
		}
	}
}

func TestReadLine_QueuedPasteTightenedMaxLineBytesFailsClosed(t *testing.T) {
	defer goleak.VerifyNone(t)

	errSyntax := i18n.Sentinel(i18n.KeySFTPSyntax)
	cases := []struct {
		name  string
		input string
	}{
		{name: "complete_queued_line", input: "\x1b[200~ok\n0123456789abcdef\ntail\x1b[201~"},
		{name: "incomplete_queued_tail", input: "\x1b[200~ok\n0123456789abcdef\x1b[201~"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sess := lineedit.NewSessionState()
			term := newFakeTerm(tc.input, 80, 24)
			r1, err := lineedit.ReadLine(context.Background(), lineedit.Config{
				Prompt:                "xops> ",
				MaxLineBytes:          64,
				MaxPasteBytes:         128,
				Session:               sess,
				ErrSyntax:             errSyntax,
				PreservePasteNewlines: true,
			}, term)
			if err != nil || r1.Line != "ok" || !sess.HasQueuedPaste() {
				t.Fatalf("first line = (%+v, %v, queued=%v)", r1, err, sess.HasQueuedPaste())
			}

			r2, err := lineedit.ReadLine(context.Background(), lineedit.Config{
				Prompt:                "> ",
				MaxLineBytes:          12,
				MaxPasteBytes:         128,
				Session:               sess,
				ErrSyntax:             errSyntax,
				PreservePasteNewlines: true,
			}, term)
			if !errors.Is(err, errSyntax) || !domi18n.HasErrorID(err, i18n.KeySFTPLineTooLong) {
				t.Fatalf("tightened MaxLineBytes on queued paste = (%+v, %v), want KeySFTPLineTooLong", r2, err)
			}
			if r2.Line != "" || r2.FromPaste || sess.HasQueuedPaste() {
				t.Fatalf("tightened MaxLineBytes must fail closed and clear queue: res=%+v queued=%v", r2, sess.HasQueuedPaste())
			}
		})
	}
}

type escTimeoutRaceTerm struct {
	mu        sync.Mutex
	chunks    []string
	waitOnIdx int
	readIdx   int
	out       strings.Builder
}

func (r *escTimeoutRaceTerm) ReadContext(ctx context.Context, p []byte) (int, error) {
	r.mu.Lock()
	idx := r.readIdx
	r.readIdx++
	if idx >= len(r.chunks) {
		r.mu.Unlock()
		return 0, io.EOF
	}
	chunk := r.chunks[idx]
	waitCancel := idx == r.waitOnIdx
	r.mu.Unlock()

	if waitCancel {
		<-ctx.Done()
		if len(chunk) == 0 {
			return 0, ctx.Err()
		}
		n := copy(p, chunk)
		return n, ctx.Err()
	}
	n := copy(p, chunk)
	return n, nil
}

func (r *escTimeoutRaceTerm) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.out.Write(p)
}
func (r *escTimeoutRaceTerm) Size() (int, int, bool)        { return 80, 24, true }
func (r *escTimeoutRaceTerm) ResizeEvents() <-chan struct{} { return nil }

func TestReadLine_EscTimeoutRaceWithSplitPasteStartAndEnd(t *testing.T) {
	defer goleak.VerifyNone(t)

	for _, preserveNewlines := range []bool{false, true} {
		mode := "sftpshell_mode"
		if preserveNewlines {
			mode = "multiline_mode"
		}
		for _, tc := range []struct {
			name   string
			chunks []string
		}{
			{
				name:   "split_paste_start_and_end",
				chunks: []string{"\x1b", "[200~echo ok\x1b", "[201~\r"},
			},
			{
				name:   "esc_then_paste_split_end",
				chunks: []string{"\x1b", "\x1b[200~echo ok\x1b", "[201~\r"},
			},
		} {
			t.Run(mode+"_"+tc.name, func(t *testing.T) {
				term := &escTimeoutRaceTerm{chunks: tc.chunks, waitOnIdx: 1}
				res, err := lineedit.ReadLine(context.Background(), lineedit.Config{
					Prompt:                "xops> ",
					EscTimeout:            10 * time.Millisecond,
					PreservePasteNewlines: preserveNewlines,
				}, term)
				if err != nil {
					t.Fatalf("ReadLine failed: %v", err)
				}
				if res.Line != "echo ok" || res.EOF || res.Interrupted {
					t.Fatalf("EscTimeout race wedged paste: got=%+v, want Line=%q", res, "echo ok")
				}
			})
		}
	}

	// Multiline paste split across EscTimeout closes cleanly and queues remaining lines.
	sess := lineedit.NewSessionState()
	termMulti := &escTimeoutRaceTerm{
		chunks:    []string{"\x1b", "[200~line1\nline2\x1b", "[201~\r"},
		waitOnIdx: 1,
	}
	cfg := lineedit.Config{
		Prompt:                "xops> ",
		Session:               sess,
		EscTimeout:            10 * time.Millisecond,
		PreservePasteNewlines: true,
	}
	r1, err := lineedit.ReadLine(context.Background(), cfg, termMulti)
	if err != nil || r1.Line != "line1" || !r1.FromPaste {
		t.Fatalf("multiline EscTimeout race line 1 = (%+v, %v), want %q (FromPaste=true)", r1, err, "line1")
	}
	r2, err := lineedit.ReadLine(context.Background(), cfg, termMulti)
	if err != nil || r2.Line != "line2" || r2.FromPaste {
		t.Fatalf("multiline EscTimeout race line 2 = (%+v, %v), want %q (FromPaste=false)", r2, err, "line2")
	}
}

func TestReadLine_EscTimeoutRaceDoesNotFlushNewerEsc(t *testing.T) {
	defer goleak.VerifyNone(t)

	// Chunk 2 delivers second ESC of macOS Meta+Left (\x1b\x1b[D) right as EscTimeout fires.
	termMeta := &escTimeoutRaceTerm{
		chunks:    []string{"foo bar\x1b", "\x1b", "[D\x7f\r"},
		waitOnIdx: 1,
	}
	resMeta, err := lineedit.ReadLine(context.Background(), lineedit.Config{
		Prompt:     "xops> ",
		EscTimeout: 10 * time.Millisecond,
	}, termMeta)
	if err != nil || resMeta.Line != "foobar" {
		t.Fatalf("EscTimeout race with second ESC = (%+v, %v), want %q", resMeta, err, "foobar")
	}

	// Chunk 2 completes first Left arrow (\x1b[D) and opens a newer ESC for second Left arrow.
	termArrow := &escTimeoutRaceTerm{
		chunks:    []string{"abc\x1b", "[D\x1b", "[D\x7f\r"},
		waitOnIdx: 1,
	}
	resArrow, err := lineedit.ReadLine(context.Background(), lineedit.Config{
		Prompt:     "xops> ",
		EscTimeout: 10 * time.Millisecond,
	}, termArrow)
	if err != nil || resArrow.Line != "bc" {
		t.Fatalf("EscTimeout race with [D\\x1b = (%+v, %v), want %q", resArrow, err, "bc")
	}

	// Genuine standalone ESC timeout with no new bytes still flushes EventEscape cleanly.
	hist := history.New(10, []string{"echo alpha"})
	termStandalone := &escTimeoutRaceTerm{
		chunks:    []string{"\x12alpha\x1b", "", "\r"},
		waitOnIdx: 1,
	}
	resStandalone, err := lineedit.ReadLine(context.Background(), lineedit.Config{
		Prompt:     "xops> ",
		History:    hist,
		EscTimeout: 10 * time.Millisecond,
	}, termStandalone)
	if err != nil || resStandalone.Line != "echo alpha" {
		t.Fatalf("standalone ESC timeout = (%+v, %v), want %q", resStandalone, err, "echo alpha")
	}
}

func TestReadLine_UnterminatedOSCAndSS3BeforePasteEndCloseCleanly(t *testing.T) {
	defer goleak.VerifyNone(t)

	cases := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "unterminated_osc_before_paste_end",
			input: "\x1b[200~hello\x1b]0;foo\x1b[201~\r",
			want:  "hello",
		},
		{
			name:  "unterminated_osc_at_256_byte_boundary_before_paste_end",
			input: "\x1b[200~hello\x1b]" + strings.Repeat("a", 256) + "\x1b[201~\r",
			want:  "hello",
		},
		{
			name:  "st_terminated_osc_then_paste_end",
			input: "\x1b[200~hello\x1b]0;foo\x1b\\ world\x1b[201~\r",
			want:  "hello world",
		},
		{
			name:  "incomplete_ss3_before_paste_end",
			input: "\x1b[200~hello\x1bO\x1b[201~\r",
			want:  "hello",
		},
	}

	for _, preserveNewlines := range []bool{false, true} {
		mode := "sftpshell_mode"
		if preserveNewlines {
			mode = "multiline_mode"
		}
		for _, tc := range cases {
			t.Run(mode+"_"+tc.name, func(t *testing.T) {
				term := newFakeTerm(tc.input, 80, 24)
				res, err := lineedit.ReadLine(context.Background(), lineedit.Config{
					Prompt:                "xops> ",
					PreservePasteNewlines: preserveNewlines,
				}, term)
				if err != nil {
					t.Fatalf("ReadLine failed: %v", err)
				}
				if res.Line != tc.want || res.EOF || res.Interrupted {
					t.Fatalf("got=%+v, want Line=%q (EOF=false, Interrupted=false)", res, tc.want)
				}
			})
		}
	}

	// Direct VTParser verification: unterminated OSC followed by CSI/SS3/double-ESC recovers ESC cleanly.
	var p lineedit.VTParser
	evs := p.Feed([]byte("\x1b]0;foo\x1b[201~\x1b]0;bar\x1bOA\x1b]0;baz\x1b\x1b[D"))
	want := []lineedit.Event{
		{Kind: lineedit.EventPasteEnd, FromCSI: true},
		{Kind: lineedit.EventUp, FromCSI: true},
		{Kind: lineedit.EventWordLeft, FromCSI: true},
	}
	if len(evs) != len(want) {
		t.Fatalf("VTParser stepOSCEsc recovery = %+v, want %+v", evs, want)
	}
	for i := range want {
		if evs[i] != want[i] {
			t.Fatalf("VTParser stepOSCEsc recovery[%d] = %+v, want %+v", i, evs[i], want[i])
		}
	}
}

func TestReadLine_TabBarrierCombiningAndVS16CursorAndResize(t *testing.T) {
	defer goleak.VerifyNone(t)

	// a\t\u0301 + Left: cursor must stay after expanded tab (col 7), not snap onto space #4 (col 6).
	termComb := newFakeTerm("\x1b[200~a\t\u0301\x1b[201~\x1b[D\r", 80, 24)
	resComb, err := lineedit.ReadLine(context.Background(), lineedit.Config{
		Prompt:                "> ",
		PreservePasteNewlines: true,
	}, termComb)
	if err != nil || resComb.Line != "a\t\u0301" {
		t.Fatalf("a\\t\\u0301 ReadLine = (%+v, %v), want %q", resComb, err, "a\t\u0301")
	}
	outComb := termComb.out.String()
	if strings.ContainsRune(outComb, '\t') || !strings.Contains(outComb, "> a    \u0301\r\x1b[7C") {
		t.Fatalf("a\\t\\u0301 frame did not keep cursor at col 7: %q", outComb)
	}

	// a\t\ufe0f: cursor at end must be col 7 (not 8), and shrinking 40 -> 7 cols must not rewind.
	termVS := newAsyncTerm(40, 24)
	doneCh := make(chan lineedit.Result, 1)
	err = conc.RunScoped(context.Background(), func(_ context.Context, n *conc.Nursery) error {
		if gErr := n.Go(func(gCtx context.Context) error {
			res, rErr := lineedit.ReadLine(gCtx, lineedit.Config{
				Prompt:                "> ",
				PreservePasteNewlines: true,
			}, termVS)
			if rErr != nil {
				return rErr
			}
			doneCh <- res
			return nil
		}); gErr != nil {
			return gErr
		}

		termVS.waitOutputContains(t, "> ")
		termVS.feed("\x1b[200~a\t\ufe0f\x1b[201~")
		termVS.waitOutputContains(t, "> a    \ufe0f\r\x1b[7C")

		before7 := len(termVS.outputString())
		termVS.setSize(7, 24)
		waitOutputAfterContains(t, termVS, before7, "\r\x1b[J")
		if strings.Contains(termVS.outputString()[before7:], "\x1b[1A") {
			t.Fatalf("a\\t\\ufe0f shrink to 7 cols unexpectedly rewound: %q", termVS.outputString()[before7:])
		}

		termVS.feed("\r")
		res := <-doneCh
		if res.Line != "a\t\ufe0f" {
			t.Fatalf("a\\t\\ufe0f line = %q, want %q", res.Line, "a\t\ufe0f")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("a\\t\\ufe0f resize test failed: %v", err)
	}
}

func TestReadLine_DeleteMergeKeepsCursorAlignedNoClusterTear(t *testing.T) {
	defer goleak.VerifyNone(t)

	cases := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "tab_backspace_merge_then_ctrl_u_clears_whole_cluster",
			input: "\x1b[200~e\t\u0301\x1b[201~\x1b[D\x7f\x15\r",
			want:  "",
		},
		{
			name:  "tab_backspace_merge_then_ctrl_d_keeps_cluster_intact",
			input: "\x1b[200~e\t\u0301\x1b[201~\x1b[D\x7f\x04\r",
			want:  "e\u0301",
		},
		{
			name:  "flag_backspace_merge_then_ctrl_u_clears_whole_flag",
			input: "🇨a🇺\x1b[D\x7f\x15\r",
			want:  "",
		},
		{
			name:  "flag_delete_merge_then_ctrl_k_keeps_flag_intact",
			input: "🇨a🇺x\x1b[D\x1b[D\x1b[D\x1b[3~\x0b\r",
			want:  "🇨🇺",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			term := newFakeTerm(tc.input, 80, 24)
			res, err := lineedit.ReadLine(context.Background(), lineedit.Config{
				Prompt:                "> ",
				PreservePasteNewlines: true,
			}, term)
			if err != nil || res.Line != tc.want {
				t.Fatalf("got=(%+v, %v), want Line=%q", res, err, tc.want)
			}
		})
	}
}

func abortActivePasteConfirmCall(t *testing.T, sess *lineedit.SessionState, partialPaste string) {
	t.Helper()
	term := &stagedAbortTerm{
		firstPayload: []byte(partialPaste),
		blockedCh:    make(chan struct{}),
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	err := conc.RunScoped(context.Background(), func(_ context.Context, n *conc.Nursery) error {
		if gErr := n.Go(func(context.Context) error {
			<-term.blockedCh
			cancel()
			return nil
		}); gErr != nil {
			return gErr
		}
		_, rErr := lineedit.ReadConfirm(ctx, lineedit.ConfirmConfig{
			Prompt:  "Continue? [y/N]: ",
			Session: sess,
		}, term)
		if !errors.Is(rErr, context.Canceled) {
			t.Fatalf("aborted paste ReadConfirm got err=%v, want context.Canceled", rErr)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("RunScoped abort confirm paste failed: %v", err)
	}
}

func TestReadLine_QueuedPasteNotPoppedWhileSessionInPaste(t *testing.T) {
	defer goleak.VerifyNone(t)

	sess := lineedit.NewSessionState()
	cfg := lineedit.Config{
		Prompt:                "xops> ",
		Session:               sess,
		PreservePasteNewlines: true,
	}

	r1, err := lineedit.ReadLine(context.Background(), cfg, newFakeTerm("\x1b[200~cmd1\ncmd2\n\x1b[201~", 80, 24))
	if err != nil || r1.Line != "cmd1" || !r1.FromPaste || !sess.HasQueuedPaste() {
		t.Fatalf("r1 = (%+v, %v, queued=%v), want cmd1 queued", r1, err, sess.HasQueuedPaste())
	}

	// Intervening ReadConfirm aborts mid-paste, leaving SessionState inPaste+pasteAborted.
	abortActivePasteConfirmCall(t, sess, "\x1b[200~stale\n")

	// Next ReadLine must drain the aborted paste to \x1b[201~ instead of emitting queued cmd2 mid-paste.
	r2, err := lineedit.ReadLine(context.Background(), cfg, newFakeTerm("trailing\x1b[201~echo live\r", 80, 24))
	if err != nil || r2.Line != "echo live" || r2.FromPaste {
		t.Fatalf("r2 while inPaste = (%+v, %v), want live line 'echo live'", r2, err)
	}
	if !sess.HasQueuedPaste() {
		t.Fatal("queued cmd2 should remain intact until paste drain completes")
	}

	// Once paste is closed, subsequent ReadLine drains the remaining queued line cleanly.
	r3, err := lineedit.ReadLine(context.Background(), cfg, newFakeTerm("", 80, 24))
	if err != nil || r3.Line != "cmd2" || !r3.FromPaste || sess.HasQueuedPaste() {
		t.Fatalf("r3 after paste drain = (%+v, %v, queued=%v), want cmd2 FromPaste=true", r3, err, sess.HasQueuedPaste())
	}
}

func TestVTParser_BoundedDiscard7BitAnd8BitStringSequences(t *testing.T) {
	defer goleak.VerifyNone(t)

	discardAll := []struct {
		name string
		seq  string
	}{
		{name: "8bit_osc_st", seq: "\xc2\x9d0;title\xc2\x9c"},
		{name: "8bit_osc_bel", seq: "\xc2\x9d0;title\x07"},
		{name: "8bit_osc_c2_before_st", seq: "\xc2\x9d0;title\xc2\xc2\x9c"},
		{name: "7bit_dcs_st", seq: "\x1bP1$r\x07still-dcs\x1b\\"},
		{name: "7bit_sos_st", seq: "\x1bXpayload\x07more\x1b\\"},
		{name: "7bit_pm_st", seq: "\x1b^payload\x07more\x1b\\"},
		{name: "7bit_apc_st", seq: "\x1b_payload\x07more\x1b\\"},
		{name: "8bit_dcs_st", seq: "\xc2\x90payload\x07more\xc2\x9c"},
		{name: "8bit_sos_st", seq: "\xc2\x98payload\x07more\xc2\x9c"},
		{name: "8bit_pm_st", seq: "\xc2\x9epayload\x07more\x1b\\"},
		{name: "8bit_apc_st", seq: "\xc2\x9fpayload\x07more\xc2\x9c"},
	}
	for _, tc := range discardAll {
		t.Run(tc.name, func(t *testing.T) {
			var p lineedit.VTParser
			evs := p.Feed([]byte("a" + tc.seq + "b"))
			if len(evs) != 2 || evs[0].Rune != 'a' || evs[1].Rune != 'b' {
				t.Fatalf("Feed(%q) = %+v, want ['a', 'b']", tc.seq, evs)
			}
		})
	}

	// Unterminated 7-bit DCS / 8-bit OSC right before \x1b[201~ must recover ESC and close paste cleanly.
	pasteCases := []struct {
		name  string
		input string
	}{
		{name: "unterminated_7bit_dcs", input: "\x1b[200~ok\x1bP1$r\x1b[201~\r"},
		{name: "unterminated_8bit_osc_256", input: "\x1b[200~ok\xc2\x9d" + strings.Repeat("a", 256) + "\x1b[201~\r"},
		{name: "unterminated_8bit_dcs_c2_tail", input: "\x1b[200~ok\xc2\x90body\xc2\x1b[201~\r"},
	}
	for _, tc := range pasteCases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := lineedit.ReadLine(context.Background(), lineedit.Config{
				Prompt:                "xops> ",
				PreservePasteNewlines: true,
			}, newFakeTerm(tc.input, 80, 24))
			if err != nil || res.Line != "ok" || res.EOF {
				t.Fatalf("ReadLine(%s) = (%+v, %v), want Line=%q", tc.name, res, err, "ok")
			}
		})
	}
}

func TestReadLine_CtrlREmptyOrNewlinePastePreservesSelection(t *testing.T) {
	defer goleak.VerifyNone(t)

	hist := history.New(10, []string{"echo one", "echo two", "echo three"})

	// Navigate to older match ("echo two"), paste newline/tab-only content, accept with Esc + Enter.
	termEmpty := newFakeTerm("\x12\x12\x1b[200~\n\t\x1b[201~\x1b\r", 80, 24)
	resEmpty, err := lineedit.ReadLine(context.Background(), lineedit.Config{
		Prompt:                "xops> ",
		History:               hist,
		EscTimeout:            10 * time.Millisecond,
		PreservePasteNewlines: true,
	}, termEmpty)
	if err != nil || resEmpty.Line != "echo two" {
		t.Fatalf("newline-only Ctrl+R paste reset selection: got=(%+v, %v), want %q", resEmpty, err, "echo two")
	}

	// Query already at MaxLineBytes: further paste adds zero runes and must keep current selection.
	histCase := history.New(10, []string{"abcd", "ABCD", "aBcD"})
	termFull := newFakeTerm("\x12abcd\x12\x1b[200~xyz\x1b[201~\x1b\r", 80, 24)
	resFull, err := lineedit.ReadLine(context.Background(), lineedit.Config{
		Prompt:       "xops> ",
		History:      histCase,
		MaxLineBytes: 4,
		EscTimeout:   10 * time.Millisecond,
	}, termFull)
	if err != nil || resFull.Line != "ABCD" {
		t.Fatalf("full-query Ctrl+R paste reset selection: got=(%+v, %v), want %q", resFull, err, "ABCD")
	}
}
