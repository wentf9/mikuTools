//go:build windows

package interact

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"

	"github.com/wentf9/xops-cli/core/domain/security"
	"github.com/wentf9/xops-cli/core/ports"
	"github.com/wentf9/xops-cli/internal/termstyle"
	"golang.org/x/sys/windows"
)

func TestBuildPromptConsoleModeWindows(t *testing.T) {
	const extraFlags uint32 = windows.ENABLE_EXTENDED_FLAGS
	const rawLike uint32 = windows.ENABLE_VIRTUAL_TERMINAL_INPUT | extraFlags

	echoMode := buildPromptConsoleModeWindows(rawLike, false)
	const wantEcho = windows.ENABLE_LINE_INPUT | windows.ENABLE_PROCESSED_INPUT | windows.ENABLE_ECHO_INPUT
	if echoMode&wantEcho != wantEcho {
		t.Fatalf("普通提示模式未开启 LINE/PROCESSED/ECHO: got=%#x", echoMode)
	}
	if echoMode&windows.ENABLE_VIRTUAL_TERMINAL_INPUT != 0 {
		t.Fatalf("普通提示模式必须清除 ENABLE_VIRTUAL_TERMINAL_INPUT: got=%#x", echoMode)
	}
	if echoMode&extraFlags != extraFlags {
		t.Fatalf("普通提示模式不应破坏无关控制台标志位: got=%#x", echoMode)
	}

	secretMode := buildPromptConsoleModeWindows(rawLike|windows.ENABLE_ECHO_INPUT, true)
	const wantSecret = windows.ENABLE_LINE_INPUT | windows.ENABLE_PROCESSED_INPUT
	if secretMode&wantSecret != wantSecret {
		t.Fatalf("无回显提示模式未开启 LINE/PROCESSED: got=%#x", secretMode)
	}
	if secretMode&windows.ENABLE_ECHO_INPUT != 0 {
		t.Fatalf("无回显提示模式必须清除 ENABLE_ECHO_INPUT: got=%#x", secretMode)
	}
	if secretMode&windows.ENABLE_VIRTUAL_TERMINAL_INPUT != 0 {
		t.Fatalf("无回显提示模式必须清除 ENABLE_VIRTUAL_TERMINAL_INPUT: got=%#x", secretMode)
	}
	if secretMode&extraFlags != extraFlags {
		t.Fatalf("无回显提示模式不应破坏无关控制台标志位: got=%#x", secretMode)
	}
}

func TestHasWindowsVTOutputFlags(t *testing.T) {
	if !hasWindowsVTOutputFlags(windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING | windows.ENABLE_PROCESSED_OUTPUT) {
		t.Fatal("双位均置位时必须返回 true")
	}
	if hasWindowsVTOutputFlags(windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING) {
		t.Fatal("缺少 ENABLE_PROCESSED_OUTPUT 时必须失败关闭返回 false")
	}
	if hasWindowsVTOutputFlags(windows.ENABLE_PROCESSED_OUTPUT) {
		t.Fatal("缺少 ENABLE_VIRTUAL_TERMINAL_PROCESSING 时必须失败关闭返回 false")
	}
	if hasWindowsVTOutputFlags(0) {
		t.Fatal("零模式必须返回 false")
	}
}

func TestPrepareWindowsPromptOutputWithOps_DualBitFailClosed(t *testing.T) {
	t.Run("already_dual_bit_no_set", verifyWinPromptAlreadyDualBit)
	t.Run("legacy_conhost_set_fails_closed", verifyWinPromptLegacyConHostFailsClosed)
	t.Run("enable_then_restore_original", verifyWinPromptEnableThenRestore)
	t.Run("non_output_handle_rejected", verifyWinPromptNonOutputHandleRejected)
	t.Run("silent_set_without_dual_bit_readback_fails_closed", verifyWinPromptSilentSetReadbackFailClosed)
}

func verifyWinPromptAlreadyDualBit(t *testing.T) {
	const handleVal windows.Handle = 0x1234
	setCalls := 0
	ops := windowsPromptOutputOps{
		verifyOutput: func(windows.Handle) error { return nil },
		getMode:      func(windows.Handle) (uint32, error) { return windowsVTOutputFlags, nil },
		setMode: func(windows.Handle, uint32) error {
			setCalls++
			return nil
		},
		handleOf: func(*os.File) windows.Handle { return handleVal },
	}
	prefix, caps, restore := prepareWindowsPromptOutputWithOps(os.Stdout, ops)
	if prefix != showCursorSeq || caps != (termstyle.StreamCaps{IsTTY: true, VTEnabled: true}) {
		t.Fatalf("已开启双位结果异常: prefix=%q caps=%+v", prefix, caps)
	}
	if err := restore(); err != nil || setCalls != 0 {
		t.Fatalf("已开启双位不应调用 SetConsoleMode: err=%v setCalls=%d", err, setCalls)
	}
}

func verifyWinPromptLegacyConHostFailsClosed(t *testing.T) {
	const handleVal windows.Handle = 0x1234
	ops := windowsPromptOutputOps{
		verifyOutput: func(windows.Handle) error { return nil },
		getMode:      func(windows.Handle) (uint32, error) { return windows.ENABLE_PROCESSED_OUTPUT, nil },
		setMode:      func(windows.Handle, uint32) error { return errors.New("unsupported") },
		handleOf:     func(*os.File) windows.Handle { return handleVal },
	}
	prefix, caps, restore := prepareWindowsPromptOutputWithOps(os.Stdout, ops)
	if prefix != "" || caps != (termstyle.StreamCaps{IsTTY: true, VTEnabled: false}) {
		t.Fatalf("老旧 ConHost 必须失败关闭为 VTEnabled=false 且空前缀: prefix=%q caps=%+v", prefix, caps)
	}
	_ = restore()
}

func verifyWinPromptEnableThenRestore(t *testing.T) {
	const handleVal windows.Handle = 0x1234
	curMode := uint32(windows.ENABLE_PROCESSED_OUTPUT)
	ops := windowsPromptOutputOps{
		verifyOutput: func(windows.Handle) error { return nil },
		getMode:      func(windows.Handle) (uint32, error) { return curMode, nil },
		setMode: func(_ windows.Handle, m uint32) error {
			curMode = m
			return nil
		},
		handleOf: func(*os.File) windows.Handle { return handleVal },
	}
	prefix, caps, restore := prepareWindowsPromptOutputWithOps(os.Stdout, ops)
	if prefix != showCursorSeq || caps != (termstyle.StreamCaps{IsTTY: true, VTEnabled: true}) {
		t.Fatalf("启用双位结果异常: prefix=%q caps=%+v", prefix, caps)
	}
	if !hasWindowsVTOutputFlags(curMode) {
		t.Fatalf("SetConsoleMode 未写入双位: mode=%#x", curMode)
	}
	if err := restore(); err != nil || curMode != windows.ENABLE_PROCESSED_OUTPUT {
		t.Fatalf("restore 未还原原 ConsoleMode: err=%v mode=%#x", err, curMode)
	}
}

func verifyWinPromptNonOutputHandleRejected(t *testing.T) {
	const handleVal windows.Handle = 0x1234
	setCalls := 0
	ops := windowsPromptOutputOps{
		verifyOutput: func(windows.Handle) error { return errors.New("not screen buffer") },
		getMode:      func(windows.Handle) (uint32, error) { return windowsVTOutputFlags, nil },
		setMode: func(windows.Handle, uint32) error {
			setCalls++
			return nil
		},
		handleOf: func(*os.File) windows.Handle { return handleVal },
	}
	prefix, caps, restore := prepareWindowsPromptOutputWithOps(os.Stdout, ops)
	if prefix != "" || caps != (termstyle.StreamCaps{}) || setCalls != 0 {
		t.Fatalf("非输出缓冲句柄必须失败关闭且零 SetConsoleMode: prefix=%q caps=%+v setCalls=%d", prefix, caps, setCalls)
	}
	_ = restore()
}

func verifyWinPromptSilentSetReadbackFailClosed(t *testing.T) {
	const handleVal windows.Handle = 0x1234
	var restored uint32
	setCalls := 0
	ops := windowsPromptOutputOps{
		verifyOutput: func(windows.Handle) error { return nil },
		getMode:      func(windows.Handle) (uint32, error) { return windows.ENABLE_PROCESSED_OUTPUT, nil },
		setMode: func(_ windows.Handle, m uint32) error {
			setCalls++
			restored = m
			return nil
		},
		handleOf: func(*os.File) windows.Handle { return handleVal },
	}
	prefix, caps, restore := prepareWindowsPromptOutputWithOps(os.Stdout, ops)
	if prefix != "" || caps != (termstyle.StreamCaps{IsTTY: true, VTEnabled: false}) {
		t.Fatalf("回读未生效双位必须失败关闭: prefix=%q caps=%+v", prefix, caps)
	}
	if setCalls != 2 || restored != windows.ENABLE_PROCESSED_OUTPUT {
		t.Fatalf("回读失败必须立即还原原始 ConsoleMode: setCalls=%d restored=%#x", setCalls, restored)
	}
	_ = restore()
}

func openWinTestPipePair(t *testing.T) (*os.File, *os.File) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe failed: %v", err)
	}
	t.Cleanup(func() {
		_ = r.Close()
		_ = w.Close()
	})
	return r, w
}

func TestWindowsControllingTTYFallback_ProbeMatrix(t *testing.T) {
	t.Run("direct_file_tty_available_skips_controlling_console", verifyWinProbeDirectSkipsFallback)
	t.Run("allow_dev_tty_false_fails_closed", verifyWinProbeAllowDevTTYFalse)
	t.Run("allow_dev_tty_true_opens_and_closes_controlling_console", verifyWinProbeFallbackOpensAndCloses)
	t.Run("open_error_or_non_tty_handle_fails_closed_with_cleanup", verifyWinProbeFallbackFailClosed)
}

func verifyWinProbeDirectSkipsFallback(t *testing.T) {
	pipeIn, pipeOut := openWinTestPipePair(t)
	ttyIn, ttyOut := openWinTestPipePair(t)
	openCalls := 0
	ops := windowsControllingTTYOps{
		probeFile: func(in, out *os.File) ttyAvailability {
			if in == pipeIn && out == pipeOut {
				return ttyAvailable
			}
			return ttyUnavailable
		},
		openControllingTTY: func() (*os.File, *os.File, func() error, error) {
			openCalls++
			return ttyIn, ttyOut, func() error { return nil }, nil
		},
	}
	if got := probeLiveTTYWindowsWithOps(pipeIn, pipeOut, true, ops); got != ttyAvailable {
		t.Fatalf("probeLiveTTYWindowsWithOps = %v, want ttyAvailable", got)
	}
	if openCalls != 0 {
		t.Fatalf("direct TTY available must not open controlling console: openCalls=%d", openCalls)
	}
}

func verifyWinProbeAllowDevTTYFalse(t *testing.T) {
	pipeIn, pipeOut := openWinTestPipePair(t)
	ttyIn, ttyOut := openWinTestPipePair(t)
	openCalls := 0
	ops := windowsControllingTTYOps{
		probeFile: func(*os.File, *os.File) ttyAvailability { return ttyUnavailable },
		openControllingTTY: func() (*os.File, *os.File, func() error, error) {
			openCalls++
			return ttyIn, ttyOut, func() error { return nil }, nil
		},
	}
	if got := probeLiveTTYWindowsWithOps(pipeIn, pipeOut, false, ops); got != ttyUnavailable {
		t.Fatalf("allowDevTTY=false must return ttyUnavailable, got %v", got)
	}
	if openCalls != 0 {
		t.Fatalf("allowDevTTY=false must not open controlling console: openCalls=%d", openCalls)
	}
}

func verifyWinProbeFallbackOpensAndCloses(t *testing.T) {
	pipeIn, pipeOut := openWinTestPipePair(t)
	ttyIn, ttyOut := openWinTestPipePair(t)
	openCalls, closeCalls := 0, 0
	ops := windowsControllingTTYOps{
		probeFile: func(in, out *os.File) ttyAvailability {
			if in == ttyIn && out == ttyOut {
				return ttyAvailable
			}
			return ttyUnavailable
		},
		openControllingTTY: func() (*os.File, *os.File, func() error, error) {
			openCalls++
			return ttyIn, ttyOut, func() error {
				closeCalls++
				return nil
			}, nil
		},
	}
	if got := probeLiveTTYWindowsWithOps(pipeIn, pipeOut, true, ops); got != ttyAvailable {
		t.Fatalf("allowDevTTY=true fallback = %v, want ttyAvailable", got)
	}
	if openCalls != 1 || closeCalls != 1 {
		t.Fatalf("expected single open and cleanup, got open=%d close=%d", openCalls, closeCalls)
	}
}

func verifyWinProbeFallbackFailClosed(t *testing.T) {
	pipeIn, pipeOut := openWinTestPipePair(t)
	ttyIn, ttyOut := openWinTestPipePair(t)
	cases := []struct {
		name   string
		retIn  *os.File
		retOut *os.File
		retErr error
	}{
		{name: "open_error", retErr: ports.ErrInteractionUnavailable},
		{name: "nil_in", retOut: ttyOut},
		{name: "nil_out", retIn: ttyIn},
		{name: "non_tty_handles", retIn: ttyIn, retOut: ttyOut},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			closeCalls := 0
			ops := windowsControllingTTYOps{
				probeFile: func(*os.File, *os.File) ttyAvailability { return ttyUnavailable },
				openControllingTTY: func() (*os.File, *os.File, func() error, error) {
					return tc.retIn, tc.retOut, func() error {
						closeCalls++
						return nil
					}, tc.retErr
				},
			}
			if got := probeLiveTTYWindowsWithOps(pipeIn, pipeOut, true, ops); got != ttyUnavailable {
				t.Fatalf("%s: got %v, want ttyUnavailable", tc.name, got)
			}
			if closeCalls != 1 {
				t.Fatalf("%s: expected cleanup to be called once, got %d", tc.name, closeCalls)
			}
		})
	}
}

func TestWindowsControllingTTYFallback_PromptMatrix(t *testing.T) {
	t.Run("direct_file_tty_prompt_skips_fallback", verifyWinPromptDirectSkipsFallback)
	t.Run("fallback_open_error_or_non_tty_fails_closed_with_cleanup", verifyWinPromptFallbackOpenFailClosed)
	t.Run("allow_dev_tty_false_returns_unavailable", verifyWinPromptAllowDevTTYFalse)
	t.Run("fallback_uses_console_handles_only_and_restores_before_cleanup", verifyWinPromptFallbackLIFOOrder)
	t.Run("prepare_or_read_error_restores_and_closes_console", verifyWinPromptFallbackErrorCleanup)
}

func verifyWinPromptDirectSkipsFallback(t *testing.T) {
	pipeIn, pipeOut := openWinTestPipePair(t)
	ttyIn, ttyOut := openWinTestPipePair(t)
	openCalls := 0
	ops := windowsControllingTTYOps{
		probeFile: func(in, out *os.File) ttyAvailability {
			if in == pipeIn && out == pipeOut {
				return ttyAvailable
			}
			return ttyUnavailable
		},
		openControllingTTY: func() (*os.File, *os.File, func() error, error) {
			openCalls++
			return ttyIn, ttyOut, func() error { return nil }, nil
		},
		prepareInput: func(in *os.File, _ bool) (func() error, error) {
			if in != pipeIn {
				t.Errorf("direct prompt expected pipeIn, got %p", in)
			}
			return func() error { return nil }, nil
		},
		prepareOutput: func(out *os.File) (string, termstyle.StreamCaps, func() error) {
			if out != pipeOut {
				t.Errorf("direct prompt expected pipeOut, got %p", out)
			}
			return "", termstyle.StreamCaps{IsTTY: true}, func() error { return nil }
		},
		writeOutput: func(out *os.File, _ string) error {
			if out != pipeOut {
				t.Errorf("direct prompt write expected pipeOut, got %p", out)
			}
			return nil
		},
		readLine: func(_ context.Context, in *os.File) ([]byte, error) {
			if in != pipeIn {
				t.Errorf("direct prompt read expected pipeIn, got %p", in)
			}
			return []byte("direct-ok"), nil
		},
	}
	render := func(termstyle.StreamCaps) string { return "Direct:" }
	got, err := promptTTYLineWindowsWithOps(context.Background(), pipeIn, pipeOut, true, render, false, ops)
	if err != nil || string(got) != "direct-ok" {
		t.Fatalf("direct prompt = (%q, %v), want (direct-ok, nil)", string(got), err)
	}
	if openCalls != 0 {
		t.Fatalf("direct TTY prompt must not open controlling console: openCalls=%d", openCalls)
	}
}

func verifyWinPromptFallbackOpenFailClosed(t *testing.T) {
	pipeIn, pipeOut := openWinTestPipePair(t)
	ttyIn, ttyOut := openWinTestPipePair(t)
	cases := []struct {
		name   string
		retIn  *os.File
		retOut *os.File
		retErr error
	}{
		{name: "open_error", retErr: ports.ErrInteractionUnavailable},
		{name: "non_tty_handles", retIn: ttyIn, retOut: ttyOut},
	}
	render := func(termstyle.StreamCaps) string { return "Pass:" }
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			closeCalls := 0
			ops := windowsControllingTTYOps{
				probeFile: func(*os.File, *os.File) ttyAvailability { return ttyUnavailable },
				openControllingTTY: func() (*os.File, *os.File, func() error, error) {
					return tc.retIn, tc.retOut, func() error {
						closeCalls++
						return nil
					}, tc.retErr
				},
			}
			_, err := promptTTYLineWindowsWithOps(context.Background(), pipeIn, pipeOut, true, render, true, ops)
			if !errors.Is(err, ports.ErrInteractionUnavailable) {
				t.Fatalf("%s: err = %v, want ErrInteractionUnavailable", tc.name, err)
			}
			if closeCalls != 1 {
				t.Fatalf("%s: expected cleanup once, got %d", tc.name, closeCalls)
			}
		})
	}
}

func verifyWinPromptAllowDevTTYFalse(t *testing.T) {
	pipeIn, pipeOut := openWinTestPipePair(t)
	ttyIn, ttyOut := openWinTestPipePair(t)
	openCalls := 0
	ops := windowsControllingTTYOps{
		probeFile: func(*os.File, *os.File) ttyAvailability { return ttyUnavailable },
		openControllingTTY: func() (*os.File, *os.File, func() error, error) {
			openCalls++
			return ttyIn, ttyOut, func() error { return nil }, nil
		},
	}
	render := func(termstyle.StreamCaps) string { return "Pass:" }
	_, err := promptTTYLineWindowsWithOps(context.Background(), pipeIn, pipeOut, false, render, true, ops)
	if !errors.Is(err, ports.ErrInteractionUnavailable) {
		t.Fatalf("allowDevTTY=false err = %v, want ErrInteractionUnavailable", err)
	}
	if openCalls != 0 {
		t.Fatalf("allowDevTTY=false must not open controlling console: openCalls=%d", openCalls)
	}
}

func buildWinPromptTraceOps(
	t *testing.T,
	ttyIn, ttyOut *os.File,
	wantNoEcho bool,
	events *[]string,
	readFn func(context.Context, *os.File) ([]byte, error),
) windowsControllingTTYOps {
	t.Helper()
	return windowsControllingTTYOps{
		probeFile: func(in, out *os.File) ttyAvailability {
			if in == ttyIn && out == ttyOut {
				return ttyAvailable
			}
			return ttyUnavailable
		},
		openControllingTTY: func() (*os.File, *os.File, func() error, error) {
			*events = append(*events, "open")
			return ttyIn, ttyOut, func() error {
				*events = append(*events, "cleanup")
				return nil
			}, nil
		},
		prepareInput: func(in *os.File, gotNoEcho bool) (func() error, error) {
			if in != ttyIn || gotNoEcho != wantNoEcho {
				t.Errorf("prepareInput(%p, %v), want (%p, %v)", in, gotNoEcho, ttyIn, wantNoEcho)
			}
			*events = append(*events, "prepIn")
			return func() error {
				*events = append(*events, "restoreIn")
				return nil
			}, nil
		},
		prepareOutput: func(out *os.File) (string, termstyle.StreamCaps, func() error) {
			if out != ttyOut {
				t.Errorf("prepareOutput(%p), want %p", out, ttyOut)
			}
			*events = append(*events, "prepOut")
			return showCursorSeq, termstyle.StreamCaps{IsTTY: true, VTEnabled: true}, func() error {
				*events = append(*events, "restoreOut")
				return nil
			}
		},
		writeOutput: func(out *os.File, s string) error {
			if out != ttyOut {
				t.Errorf("writeOutput wrote to non-console handle %p (polluted pipe?)", out)
			}
			*events = append(*events, "write:"+s)
			return nil
		},
		readLine: func(ctx context.Context, in *os.File) ([]byte, error) {
			if in != ttyIn {
				t.Errorf("readLine read from non-console handle %p (consumed pipe?)", in)
			}
			return readFn(ctx, in)
		},
	}
}

func verifyWinPromptFallbackLIFOOrder(t *testing.T) {
	pipeIn, pipeOut := openWinTestPipePair(t)
	ttyIn, ttyOut := openWinTestPipePair(t)
	render := func(caps termstyle.StreamCaps) string {
		if !caps.IsTTY || !caps.VTEnabled {
			t.Errorf("unexpected prompt caps: %+v", caps)
		}
		return "Pass:"
	}
	for _, noEcho := range []bool{false, true} {
		var events []string
		ops := buildWinPromptTraceOps(t, ttyIn, ttyOut, noEcho, &events, func(context.Context, *os.File) ([]byte, error) {
			events = append(events, "read")
			return []byte("secret-val"), nil
		})
		line, err := promptTTYLineWindowsWithOps(context.Background(), pipeIn, pipeOut, true, render, noEcho, ops)
		if err != nil || string(line) != "secret-val" {
			t.Fatalf("noEcho=%v: got (%q, %v), want (secret-val, nil)", noEcho, string(line), err)
		}
		want := []string{"open", "prepIn", "prepOut", "write:" + showCursorSeq + "Pass:", "read"}
		if noEcho {
			want = append(want, "write:\r\n")
		}
		want = append(want, "restoreOut", "restoreIn", "cleanup")
		if !slices.Equal(events, want) {
			t.Fatalf("noEcho=%v: LIFO event order = %v, want %v", noEcho, events, want)
		}
	}
}

func verifyWinPromptFallbackErrorCleanup(t *testing.T) {
	pipeIn, pipeOut := openWinTestPipePair(t)
	ttyIn, ttyOut := openWinTestPipePair(t)
	render := func(termstyle.StreamCaps) string { return "Confirm:" }

	var events []string
	ops := buildWinPromptTraceOps(t, ttyIn, ttyOut, false, &events, func(context.Context, *os.File) ([]byte, error) {
		events = append(events, "readErr")
		return nil, context.Canceled
	})
	if _, err := promptTTYLineWindowsWithOps(context.Background(), pipeIn, pipeOut, true, render, false, ops); !errors.Is(err, context.Canceled) {
		t.Fatalf("read error = %v, want context.Canceled", err)
	}
	want := []string{"open", "prepIn", "prepOut", "write:" + showCursorSeq + "Confirm:", "readErr", "write:\r\n", "restoreOut", "restoreIn", "cleanup"}
	if !slices.Equal(events, want) {
		t.Fatalf("error path LIFO events = %v, want %v", events, want)
	}

	closeOnPrepErr := 0
	opsPrepErr := ops
	opsPrepErr.openControllingTTY = func() (*os.File, *os.File, func() error, error) {
		return ttyIn, ttyOut, func() error {
			closeOnPrepErr++
			return nil
		}, nil
	}
	opsPrepErr.prepareInput = func(*os.File, bool) (func() error, error) {
		return nil, errors.New("console-mode-failed")
	}
	if _, err := promptTTYLineWindowsWithOps(context.Background(), pipeIn, pipeOut, true, render, false, opsPrepErr); err == nil {
		t.Fatal("expected prepareInput error")
	}
	if closeOnPrepErr != 1 {
		t.Fatalf("prepareInput error must still run cleanup once, got %d", closeOnPrepErr)
	}
}

func TestWindowsInteraction_TTYBlockedAndFileInteractionHonorFlags(t *testing.T) {
	pipeIn, pipeOut := openWinTestPipePair(t)
	cReq, err := ports.NewConfirmRequest(ports.ConfirmRequestSpec{Message: "Proceed?", Risk: security.RiskModerate})
	if err != nil {
		t.Fatalf("NewConfirmRequest: %v", err)
	}

	ttyUI := NewTTYInteractionWithOut(pipeOut)
	ttyUI.SetTTYBlocked(true)
	if ttyUI.CanInteract() || ttyUI.CanApprove() {
		t.Fatal("SetTTYBlocked(true) must disable CanInteract/CanApprove even with allowDevTTY=true")
	}
	if v, cErr := ttyUI.Confirm(context.Background(), cReq); v != security.VerdictDeny || !errors.Is(cErr, ports.ErrInteractionUnavailable) {
		t.Fatalf("blocked TTY Confirm = (%v, %v), want (Deny, ErrInteractionUnavailable)", v, cErr)
	}

	fileUI, err := NewFileInteraction(pipeIn, pipeOut)
	if err != nil {
		t.Fatalf("NewFileInteraction: %v", err)
	}
	if fileUI.CanInteract() {
		t.Fatal("NewFileInteraction on pipes (allowDevTTY=false) must not fall back to controlling console")
	}
	if v, cErr := fileUI.Confirm(context.Background(), cReq); v != security.VerdictDeny || !errors.Is(cErr, ports.ErrInteractionUnavailable) {
		t.Fatalf("pipe NewFileInteraction Confirm = (%v, %v), want (Deny, ErrInteractionUnavailable)", v, cErr)
	}
}
