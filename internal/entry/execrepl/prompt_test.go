package execrepl_test

import (
	"bytes"
	"context"
	"errors"
	"math"
	"strings"
	"sync/atomic"
	"testing"

	"go.uber.org/goleak"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/engine"
	"github.com/wentf9/xops-cli/internal/entry/execrepl"
	"github.com/wentf9/xops-cli/internal/entry/internal/lineedit"
	"github.com/wentf9/xops-cli/internal/termstyle"
)

type fakeRawTerminal struct {
	tty        bool
	cols       int
	rows       int
	in         *bytes.Buffer
	out        bytes.Buffer
	enterCount atomic.Int32
	exitCount  atomic.Int32
}

func (t *fakeRawTerminal) IsTTY() bool { return t.tty }

func (t *fakeRawTerminal) Size() (int, int, bool) {
	if t.cols > 0 {
		rows := t.rows
		if rows <= 0 {
			rows = 24
		}
		return t.cols, rows, true
	}
	return 80, 24, true
}

//xops:syncclosure
//xops:borrowed
func (t *fakeRawTerminal) WithRaw(_ context.Context, fn func(term execrepl.RawTermHandle) error) error {
	t.enterCount.Add(1)
	defer t.exitCount.Add(1)
	return fn(&fakeRawHandle{parent: t, in: t.in, out: &t.out})
}

type fakeRawHandle struct {
	parent *fakeRawTerminal
	in     *bytes.Buffer
	out    *bytes.Buffer
}

func (h *fakeRawHandle) ReadContext(ctx context.Context, p []byte) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return h.in.Read(p)
}

func (h *fakeRawHandle) Write(p []byte) (int, error)   { return h.out.Write(p) }
func (h *fakeRawHandle) Size() (int, int, bool)        { return h.parent.Size() }
func (h *fakeRawHandle) ResizeEvents() <-chan struct{} { return nil }

func TestReadPromptScript_FallbackReader(t *testing.T) {
	defer goleak.VerifyNone(t)

	var promptOut bytes.Buffer
	got, canceled, err := execrepl.ReadPromptScript(context.Background(), execrepl.PromptConfig{
		Stdin:     strings.NewReader("echo line1\r\necho line2\n"),
		PromptOut: &promptOut,
		Banner:    "Enter script:",
	})
	if err != nil || canceled || got != "echo line1\necho line2" {
		t.Fatalf("got (%q, canceled=%v, err=%v)", got, canceled, err)
	}
	if !strings.Contains(promptOut.String(), "Enter script:") {
		t.Fatalf("expected banner in PromptOut, got %q", promptOut.String())
	}

	// Non-empty final line without trailing LF is included.
	got2, canceled2, err := execrepl.ReadPromptScript(context.Background(), execrepl.PromptConfig{
		Stdin: strings.NewReader("echo a\necho b"),
	})
	if err != nil || canceled2 || got2 != "echo a\necho b" {
		t.Fatalf("no-trailing-LF got (%q, %v, %v)", got2, canceled2, err)
	}

	// Whitespace-only input returns empty script, not canceled.
	got3, canceled3, err := execrepl.ReadPromptScript(context.Background(), execrepl.PromptConfig{
		Stdin: strings.NewReader("  \n\t\n"),
	})
	if err != nil || canceled3 || got3 != "" {
		t.Fatalf("whitespace-only got (%q, %v, %v)", got3, canceled3, err)
	}

	// Non-TTY RawTerminal falls back to Stdin reader.
	nonTTY := &fakeRawTerminal{tty: false, in: bytes.NewBufferString("ignored")}
	got4, canceled4, err := execrepl.ReadPromptScript(context.Background(), execrepl.PromptConfig{
		Stdin:       strings.NewReader("fallback"),
		RawTerminal: nonTTY,
	})
	if err != nil || canceled4 || got4 != "fallback" {
		t.Fatalf("non-TTY fallback got (%q, %v, %v)", got4, canceled4, err)
	}
}

func TestReadPromptScript_FallbackReaderLimitAndContext(t *testing.T) {
	defer goleak.VerifyNone(t)

	// Exact limit passes (5 + 1 + 4 = 10 bytes).
	got, canceled, err := execrepl.ReadPromptScript(context.Background(), execrepl.PromptConfig{
		Stdin:    strings.NewReader("12345\r\n6789\r\n"),
		MaxBytes: 10,
	})
	if err != nil || canceled || got != "12345\n6789" {
		t.Fatalf("exact MaxBytes got (%q, %v, %v)", got, canceled, err)
	}

	// Extra trailing blank line after exact limit pushes joined size to 11 > 10.
	_, _, err = execrepl.ReadPromptScript(context.Background(), execrepl.PromptConfig{
		Stdin:    strings.NewReader("12345\r\n6789\r\n\n"),
		MaxBytes: 10,
	})
	if !errors.Is(err, engine.ErrLimitExceeded) {
		t.Fatalf("extra blank line over MaxBytes got err=%v, want engine.ErrLimitExceeded", err)
	}

	// Exceeding limit by 1 byte returns engine.ErrLimitExceeded.
	_, _, err = execrepl.ReadPromptScript(context.Background(), execrepl.PromptConfig{
		Stdin:    strings.NewReader("12345\n67890"),
		MaxBytes: 10,
	})
	if !errors.Is(err, engine.ErrLimitExceeded) {
		t.Fatalf("over MaxBytes got err=%v, want engine.ErrLimitExceeded", err)
	}

	// Oversized single line without newline fails fast with ErrLimitExceeded.
	_, _, err = execrepl.ReadPromptScript(context.Background(), execrepl.PromptConfig{
		Stdin:    strings.NewReader(strings.Repeat("a", 64)),
		MaxBytes: 16,
	})
	if !errors.Is(err, engine.ErrLimitExceeded) {
		t.Fatalf("single oversized line got err=%v, want engine.ErrLimitExceeded", err)
	}

	var nilCtx context.Context
	if _, _, err := execrepl.ReadPromptScript(nilCtx, execrepl.PromptConfig{}); !errors.Is(err, execrepl.ErrNilContext) {
		t.Fatalf("nil ctx got err=%v, want ErrNilContext", err)
	}
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := execrepl.ReadPromptScript(cctx, execrepl.PromptConfig{Stdin: strings.NewReader("hi")}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled ctx got err=%v, want context.Canceled", err)
	}
}

func TestReadPromptScript_TTYAndPasteAndCancel(t *testing.T) {
	defer goleak.VerifyNone(t)

	// Multiple lines terminated by Ctrl-D on empty line.
	term := &fakeRawTerminal{tty: true, in: bytes.NewBufferString("echo one\recho two\r\x04")}
	got, canceled, err := execrepl.ReadPromptScript(context.Background(), execrepl.PromptConfig{
		RawTerminal: term,
		LinePrompt:  "> ",
	})
	if err != nil || canceled || got != "echo one\necho two" {
		t.Fatalf("TTY lines got (%q, %v, %v)", got, canceled, err)
	}

	// Non-empty line terminated by stream EOF is included.
	termEOF := &fakeRawTerminal{tty: true, in: bytes.NewBufferString("echo first\recho last")}
	gotEOF, canceledEOF, err := execrepl.ReadPromptScript(context.Background(), execrepl.PromptConfig{
		RawTerminal: termEOF,
	})
	if err != nil || canceledEOF || gotEOF != "echo first\necho last" {
		t.Fatalf("TTY non-empty EOF got (%q, %v, %v)", gotEOF, canceledEOF, err)
	}

	// Multiline bracketed paste preserves newlines and tabs, then Ctrl-D finishes.
	paste := "\x1b[200~cat <<-'EOF'\n\thello\n\tEOF\n\x1b[201~\x04"
	termPaste := &fakeRawTerminal{tty: true, in: bytes.NewBufferString(paste)}
	gotPaste, canceledPaste, err := execrepl.ReadPromptScript(context.Background(), execrepl.PromptConfig{
		RawTerminal: termPaste,
	})
	wantPaste := "cat <<-'EOF'\n\thello\n\tEOF"
	if err != nil || canceledPaste || gotPaste != wantPaste {
		t.Fatalf("TTY paste got (%q, %v, %v), want %q", gotPaste, canceledPaste, err, wantPaste)
	}

	// Ctrl-C clears queued paste lines and returns canceled=true.
	sess := lineedit.NewSessionState()
	termCancel := &fakeRawTerminal{tty: true, in: bytes.NewBufferString("\x1b[200~a\nb\x1b[201~\x03")}
	gotCancel, canceledFlag, err := execrepl.ReadPromptScript(context.Background(), execrepl.PromptConfig{
		RawTerminal: termCancel,
		Session:     sess,
	})
	if err != nil || !canceledFlag || gotCancel != "" {
		t.Fatalf("Ctrl-C got (%q, %v, %v), want (\"\", true, nil)", gotCancel, canceledFlag, err)
	}
	if sess.HasQueuedPaste() {
		t.Fatal("Ctrl-C must clear paste queue")
	}

	// TTY MaxBytes limit enforced on paste and lines.
	termBig := &fakeRawTerminal{tty: true, in: bytes.NewBufferString("\x1b[200~123456\n789012\n\x1b[201~\x04")}
	_, _, err = execrepl.ReadPromptScript(context.Background(), execrepl.PromptConfig{
		RawTerminal: termBig,
		MaxBytes:    8,
	})
	if !errors.Is(err, engine.ErrLimitExceeded) {
		t.Fatalf("TTY over MaxBytes got err=%v, want engine.ErrLimitExceeded", err)
	}

	// Disconnect channel interrupts TTY prompt read.
	discCh := make(chan struct{})
	close(discCh)
	termDisc := &fakeRawTerminal{tty: true, in: bytes.NewBufferString("echo hi\r")}
	_, _, err = execrepl.ReadPromptScript(context.Background(), execrepl.PromptConfig{
		RawTerminal:  termDisc,
		DisconnectCh: discCh,
	})
	if !errors.Is(err, execrepl.ErrDisconnected) {
		t.Fatalf("closed DisconnectCh got err=%v, want ErrDisconnected", err)
	}
}

type blockingRawTerminal struct {
	fakeRawTerminal
	onRead func()
}

//xops:syncclosure
//xops:borrowed
func (t *blockingRawTerminal) WithRaw(_ context.Context, fn func(term execrepl.RawTermHandle) error) error {
	t.enterCount.Add(1)
	defer t.exitCount.Add(1)
	return fn(&blockingRawHandle{parent: t})
}

type blockingRawHandle struct {
	parent *blockingRawTerminal
}

func (h *blockingRawHandle) ReadContext(ctx context.Context, p []byte) (int, error) {
	if h.parent.onRead != nil {
		h.parent.onRead()
	}
	<-ctx.Done()
	return 0, ctx.Err()
}

func (h *blockingRawHandle) Write(p []byte) (int, error)   { return h.parent.out.Write(p) }
func (h *blockingRawHandle) Size() (int, int, bool)        { return h.parent.Size() }
func (h *blockingRawHandle) ResizeEvents() <-chan struct{} { return nil }

func TestReadPromptScript_BannerSuppressStyleAndOversizedMultiChunk(t *testing.T) {
	defer goleak.VerifyNone(t)

	// SuppressOutput skips printing Banner.
	var promptOut bytes.Buffer
	got, canceled, err := execrepl.ReadPromptScript(context.Background(), execrepl.PromptConfig{
		Stdin:          strings.NewReader("echo ok\n"),
		PromptOut:      &promptOut,
		Banner:         "Should not appear",
		SuppressOutput: true,
	})
	if err != nil || canceled || got != "echo ok" {
		t.Fatalf("got (%q, %v, %v)", got, canceled, err)
	}
	if promptOut.Len() != 0 {
		t.Fatalf("SuppressOutput=true wrote banner: %q", promptOut.String())
	}

	// Separate BannerStyle keeps stderr banner uncolored while TTY prompt uses Style.
	promptOut.Reset()
	term := &fakeRawTerminal{tty: true, in: bytes.NewBufferString("echo hi\r\x04")}
	got, canceled, err = execrepl.ReadPromptScript(context.Background(), execrepl.PromptConfig{
		RawTerminal: term,
		PromptOut:   &promptOut,
		Banner:      "Enter script:",
		Style:       termstyle.NewStyler(termstyle.ProfileANSI16),
		BannerStyle: algebraic.Some(termstyle.Disabled()),
	})
	if err != nil || canceled || got != "echo hi" {
		t.Fatalf("separate BannerStyle got (%q, %v, %v)", got, canceled, err)
	}
	if strings.Contains(promptOut.String(), "\x1b[") || !strings.Contains(promptOut.String(), "Enter script:") {
		t.Fatalf("expected plain banner on PromptOut, got %q", promptOut.String())
	}
	if !strings.Contains(term.out.String(), "\x1b[") {
		t.Fatalf("expected colored prompt on TTY, got %q", term.out.String())
	}

	// Multi-chunk > 4096-byte oversized line fails fast with ErrLimitExceeded.
	_, _, err = execrepl.ReadPromptScript(context.Background(), execrepl.PromptConfig{
		Stdin:    strings.NewReader(strings.Repeat("x", 8192) + "tail\n"),
		MaxBytes: 16,
	})
	if !errors.Is(err, engine.ErrLimitExceeded) {
		t.Fatalf("multi-chunk oversized line got err=%v, want ErrLimitExceeded", err)
	}

	// Non-TTY closed DisconnectCh returns ErrDisconnected.
	discCh := make(chan struct{})
	close(discCh)
	_, _, err = execrepl.ReadPromptScript(context.Background(), execrepl.PromptConfig{
		Stdin:        strings.NewReader("echo hi\n"),
		DisconnectCh: discCh,
	})
	if !errors.Is(err, execrepl.ErrDisconnected) {
		t.Fatalf("non-TTY closed DisconnectCh got err=%v, want ErrDisconnected", err)
	}
}

func TestReadPromptScript_InterruptChCancelsCleanly(t *testing.T) {
	defer goleak.VerifyNone(t)

	// 1. Live SIGINT pulse while blocked in TTY ReadContext cancels cleanly without leaking goroutines.
	intCh := make(chan struct{}, 1)
	term := &blockingRawTerminal{
		fakeRawTerminal: fakeRawTerminal{tty: true},
		onRead: func() {
			select {
			case intCh <- struct{}{}:
			default:
			}
		},
	}
	got, canceled, err := execrepl.ReadPromptScript(context.Background(), execrepl.PromptConfig{
		RawTerminal: term,
		InterruptCh: intCh,
	})
	if err != nil || !canceled || got != "" {
		t.Fatalf("TTY InterruptCh got (%q, %v, %v), want (\"\", true, nil)", got, canceled, err)
	}
	if term.enterCount.Load() != 1 || term.exitCount.Load() != 1 {
		t.Fatalf("raw terminal enter/exit mismatch: enter=%d exit=%d", term.enterCount.Load(), term.exitCount.Load())
	}

	// 2. Pre-queued pulse cancels immediately without printing banner and clears paste queue.
	preCh := make(chan struct{}, 1)
	preCh <- struct{}{}
	sess := lineedit.NewSessionState()
	var promptOut bytes.Buffer
	got, canceled, err = execrepl.ReadPromptScript(context.Background(), execrepl.PromptConfig{
		Stdin:       strings.NewReader("echo never\n"),
		PromptOut:   &promptOut,
		Banner:      "Should not print",
		Session:     sess,
		InterruptCh: preCh,
	})
	if err != nil || !canceled || got != "" {
		t.Fatalf("pre-queued InterruptCh got (%q, %v, %v)", got, canceled, err)
	}
	if promptOut.Len() != 0 {
		t.Fatalf("pre-queued interrupt should not print banner: %q", promptOut.String())
	}

	// 3. Closed InterruptCh does not spuriously cancel.
	closedCh := make(chan struct{})
	close(closedCh)
	got, canceled, err = execrepl.ReadPromptScript(context.Background(), execrepl.PromptConfig{
		Stdin:       strings.NewReader("echo still-ok\n"),
		InterruptCh: closedCh,
	})
	if err != nil || canceled || got != "echo still-ok" {
		t.Fatalf("closed InterruptCh got (%q, %v, %v)", got, canceled, err)
	}

	// 4. Canceled parent ctx takes precedence over a buffered InterruptCh pulse.
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	bothCh := make(chan struct{}, 1)
	bothCh <- struct{}{}
	_, canceled, err = execrepl.ReadPromptScript(cctx, execrepl.PromptConfig{
		Stdin:       strings.NewReader("echo never\n"),
		InterruptCh: bothCh,
	})
	if !errors.Is(err, context.Canceled) || canceled {
		t.Fatalf("canceled ctx + InterruptCh got (canceled=%v, err=%v), want (false, context.Canceled)", canceled, err)
	}

	// 5. Non-cancel fn error (e.g. WithRaw / terminal error) is NOT swallowed when InterruptCh fires concurrently.
	ioErr := errors.New("terminal io failure")
	raceCh := make(chan struct{}, 1)
	errTerm := &errRawTerminal{
		fakeRawTerminal: fakeRawTerminal{tty: true},
		withRawErr:      ioErr,
		onWithRaw: func(runCtx context.Context) {
			raceCh <- struct{}{}
			<-runCtx.Done()
		},
	}
	_, canceled, err = execrepl.ReadPromptScript(context.Background(), execrepl.PromptConfig{
		RawTerminal: errTerm,
		InterruptCh: raceCh,
	})
	if !errors.Is(err, ioErr) || canceled {
		t.Fatalf("non-cancel WithRaw error racing InterruptCh got (canceled=%v, err=%v), want (false, %v)", canceled, err, ioErr)
	}

	// 6. Multiline paste exceeding MaxLineBytes (KeySFTPLineTooLong) maps to engine.ErrLimitExceeded.
	termLineLong := &fakeRawTerminal{tty: true, in: bytes.NewBufferString("\x1b[200~123456789012\nok\n\x1b[201~\x04")}
	_, _, err = execrepl.ReadPromptScript(context.Background(), execrepl.PromptConfig{
		RawTerminal:   termLineLong,
		MaxBytes:      10,
		MaxPasteBytes: 100,
	})
	if !errors.Is(err, engine.ErrLimitExceeded) {
		t.Fatalf("KeySFTPLineTooLong paste got err=%v, want engine.ErrLimitExceeded", err)
	}
}

type errRawTerminal struct {
	fakeRawTerminal
	withRawErr error
	onWithRaw  func(ctx context.Context)
}

//xops:syncclosure
//xops:borrowed
func (t *errRawTerminal) WithRaw(ctx context.Context, _ func(term execrepl.RawTermHandle) error) error {
	if t.onWithRaw != nil {
		t.onWithRaw(ctx)
	}
	return t.withRawErr
}

func TestReadPromptScript_MaxIntLimitAndBannerCRSanitization(t *testing.T) {
	defer goleak.VerifyNone(t)

	// MaxBytes = math.MaxInt must not overflow rawCap in fallback reader or MaxLineBytes in TTY mode.
	var promptOut bytes.Buffer
	got, canceled, err := execrepl.ReadPromptScript(context.Background(), execrepl.PromptConfig{
		Stdin:     strings.NewReader("echo one\r\necho two\n"),
		PromptOut: &promptOut,
		Banner:    "Line1\r\nLine2\rFAKE\x1b[31m!",
		MaxBytes:  math.MaxInt,
	})
	if err != nil || canceled || got != "echo one\necho two" {
		t.Fatalf("MaxInt fallback got (%q, canceled=%v, err=%v)", got, canceled, err)
	}
	if strings.Contains(promptOut.String(), "\r") || strings.Contains(promptOut.String(), "\x1b") {
		t.Fatalf("banner must strip bare CR and escapes: %q", promptOut.String())
	}
	if promptOut.String() != "Line1\nLine2FAKE!\n" {
		t.Fatalf("banner output = %q, want %q", promptOut.String(), "Line1\nLine2FAKE!\n")
	}

	// Escape-only or whitespace-only Banner must not emit a blank line.
	for _, blankBanner := range []string{"\x1b[31m   \x1b[0m", " \t\r\n "} {
		promptOut.Reset()
		gotBlank, canceledBlank, bErr := execrepl.ReadPromptScript(context.Background(), execrepl.PromptConfig{
			Stdin:     strings.NewReader("echo ok\n"),
			PromptOut: &promptOut,
			Banner:    blankBanner,
		})
		if bErr != nil || canceledBlank || gotBlank != "echo ok" {
			t.Fatalf("blank banner %q got (%q, %v, %v)", blankBanner, gotBlank, canceledBlank, bErr)
		}
		if promptOut.Len() != 0 {
			t.Fatalf("blank banner %q wrote unexpected output: %q", blankBanner, promptOut.String())
		}
	}

	term := &fakeRawTerminal{tty: true, in: bytes.NewBufferString("echo tty\r\x04")}
	gotTTY, canceledTTY, err := execrepl.ReadPromptScript(context.Background(), execrepl.PromptConfig{
		RawTerminal: term,
		MaxBytes:    math.MaxInt,
	})
	if err != nil || canceledTTY || gotTTY != "echo tty" {
		t.Fatalf("MaxInt TTY got (%q, canceled=%v, err=%v)", gotTTY, canceledTTY, err)
	}
}

type failAfterFirstReadTerminal struct {
	fakeRawTerminal
	firstData []byte
	readErr   error
	reads     int
}

//xops:syncclosure
//xops:borrowed
func (t *failAfterFirstReadTerminal) WithRaw(_ context.Context, fn func(term execrepl.RawTermHandle) error) error {
	return fn(&failAfterFirstReadHandle{parent: t})
}

type failAfterFirstReadHandle struct {
	parent *failAfterFirstReadTerminal
}

func (h *failAfterFirstReadHandle) ReadContext(ctx context.Context, p []byte) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	h.parent.reads++
	if h.parent.reads == 1 {
		return copy(p, h.parent.firstData), nil
	}
	return 0, h.parent.readErr
}

func (h *failAfterFirstReadHandle) Write(p []byte) (int, error)   { return h.parent.out.Write(p) }
func (h *failAfterFirstReadHandle) Size() (int, int, bool)        { return h.parent.Size() }
func (h *failAfterFirstReadHandle) ResizeEvents() <-chan struct{} { return nil }

func TestReadPromptScript_ErrorClearsPasteQueueAndReportsEffectivePasteLimit(t *testing.T) {
	defer goleak.VerifyNone(t)

	// 1. Non-limit I/O error while Session still holds queued paste lines must clear the paste queue.
	ioErr := errors.New("pty read failure")
	sess := lineedit.NewSessionState()
	term := &failAfterFirstReadTerminal{
		fakeRawTerminal: fakeRawTerminal{tty: true},
		firstData:       []byte("\x1b[200~line1\nline2\x1b[201~"),
		readErr:         ioErr,
	}
	_, _, err := execrepl.ReadPromptScript(context.Background(), execrepl.PromptConfig{
		RawTerminal: term,
		Session:     sess,
	})
	if !errors.Is(err, ioErr) {
		t.Fatalf("expected ioErr %v, got %v", ioErr, err)
	}
	if sess.HasQueuedPaste() {
		t.Fatal("readPromptTTY error path must clear Session paste queue")
	}

	// 2. Explicit MaxPasteBytes < MaxBytes reports effective paste limit (not MaxBytes).
	termPasteLimit := &fakeRawTerminal{
		tty: true,
		in:  bytes.NewBufferString("\x1b[200~" + strings.Repeat("p", 20) + "\x1b[201~"),
	}
	_, _, pasteErr := execrepl.ReadPromptScript(context.Background(), execrepl.PromptConfig{
		RawTerminal:   termPasteLimit,
		MaxBytes:      1000,
		MaxPasteBytes: 12,
	})
	if !errors.Is(pasteErr, engine.ErrLimitExceeded) {
		t.Fatalf("expected ErrLimitExceeded, got %v", pasteErr)
	}
	if !strings.Contains(pasteErr.Error(), "12") || strings.Contains(pasteErr.Error(), "1000") {
		t.Fatalf("paste limit error should report effective MaxPasteBytes=12, got %q", pasteErr.Error())
	}
}
