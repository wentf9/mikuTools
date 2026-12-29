package cli_test

import (
	"bytes"
	"context"
	jsonv2 "encoding/json/v2"
	"strings"
	"testing"

	"go.uber.org/goleak"

	"github.com/wentf9/xops-cli/internal/entry/cli"
	"github.com/wentf9/xops-cli/internal/entry/cli/clikit"
	"github.com/wentf9/xops-cli/internal/entry/execrepl"
)

func TestApp_ForwardsExecModeHooksAndRejectsGlobalJSONREPL(t *testing.T) {
	defer goleak.VerifyNone(t)

	var editCalled, promptCalled, replCalled bool
	var outBuf, errBuf bytes.Buffer
	fake := &fakeFullEngine{}
	app, err := cli.NewApp(cli.AppConfig{
		EngineFactory: func(context.Context, cli.EngineInitOptions) (cli.EngineHandle, error) {
			h := cli.EngineHandle{Close: fake.Close}
			clikit.BindAll(&h, fake)
			return h, nil
		},
		Stdin:  strings.NewReader(""),
		Stdout: &outBuf,
		Stderr: &errBuf,
		StdinIsTTY: func() bool {
			return true
		},
		EditExecScript: func(_ context.Context, _ cli.ExecEditRequest) ([]byte, error) {
			editCalled = true
			return []byte("echo edited\n" + execrepl.ScissorsLine + "\n"), nil
		},
		ReadExecPrompt: func(_ context.Context, _ cli.ExecPromptRequest) (string, bool, error) {
			promptCalled = true
			return "echo prompted\n", false, nil
		},
		RunExecREPL: func(ctx context.Context, req cli.ExecREPLRequest) error {
			replCalled = true
			return req.Execute(ctx, execrepl.Submission{Kind: execrepl.SubmitCommand, Text: "uname"})
		},
	})
	if err != nil {
		t.Fatalf("NewApp: %v", err)
	}

	if code := app.Run(context.Background(), []string{"exec", "--edit", "web-01"}); code != clikit.ExitOK || !editCalled {
		t.Fatalf("App --edit 转发失败: code=%d called=%v stderr=%q", code, editCalled, errBuf.String())
	}
	if code := app.Run(context.Background(), []string{"exec", "--prompt", "web-01"}); code != clikit.ExitOK || !promptCalled {
		t.Fatalf("App --prompt 转发失败: code=%d called=%v stderr=%q", code, promptCalled, errBuf.String())
	}
	if code := app.Run(context.Background(), []string{"exec", "--repl", "web-01"}); code != clikit.ExitOK || !replCalled {
		t.Fatalf("App --repl 转发失败: code=%d called=%v stderr=%q", code, replCalled, errBuf.String())
	}

	outBuf.Reset()
	errBuf.Reset()
	if code := app.Run(context.Background(), []string{"--json", "exec", "--repl", "web-01"}); code != clikit.ExitUsage {
		t.Fatalf("全局 --json exec --repl 应返回 ExitUsage，实际=%d", code)
	}
	var env clikit.ErrorEnvelope
	if uErr := jsonv2.Unmarshal(outBuf.Bytes(), &env); uErr != nil || env.OK || env.ErrorCode != "usage_error" {
		t.Fatalf("全局 --json exec --repl 应返回 usage_error: err=%v env=%+v raw=%q", uErr, env, outBuf.String())
	}

	// Global --json overridden by --json=false allows --repl to execute.
	replCalled = false
	outBuf.Reset()
	errBuf.Reset()
	if code := app.Run(context.Background(), []string{"--json", "exec", "--repl", "--json=false", "web-01"}); code != clikit.ExitOK || !replCalled {
		t.Fatalf("全局 --json exec --repl --json=false 应放行: code=%d called=%v stderr=%q", code, replCalled, errBuf.String())
	}
}

func TestApp_ExecModesNilHooksAndPromptNonTTYJSON(t *testing.T) {
	defer goleak.VerifyNone(t)

	var outBuf, errBuf bytes.Buffer
	var factoryCalls int
	app, err := cli.NewApp(cli.AppConfig{
		EngineFactory: func(context.Context, cli.EngineInitOptions) (cli.EngineHandle, error) {
			factoryCalls++
			fake := &fakeFullEngine{}
			h := cli.EngineHandle{Close: fake.Close}
			clikit.BindAll(&h, fake)
			return h, nil
		},
		Stdin:      strings.NewReader(""),
		Stdout:     &outBuf,
		Stderr:     &errBuf,
		StdinIsTTY: func() bool { return true },
	})
	if err != nil {
		t.Fatalf("NewApp: %v", err)
	}

	// Nil EditExecScript fails closed in text mode.
	if code := app.Run(context.Background(), []string{"exec", "--edit", "web-01"}); code != clikit.ExitGeneral {
		t.Fatalf("nil EditExecScript text 期望 ExitGeneral，实际=%d", code)
	}
	if !strings.Contains(errBuf.String(), "EditExecScript") {
		t.Fatalf("nil EditExecScript text stderr 缺少钩子名: %q", errBuf.String())
	}

	// Nil EditExecScript fails closed in JSON mode with not_configured.
	outBuf.Reset()
	errBuf.Reset()
	if code := app.Run(context.Background(), []string{"exec", "--edit", "--json", "web-01"}); code != clikit.ExitGeneral {
		t.Fatalf("nil EditExecScript JSON 期望 ExitGeneral，实际=%d", code)
	}
	var editEnv clikit.ErrorEnvelope
	if uErr := jsonv2.Unmarshal(outBuf.Bytes(), &editEnv); uErr != nil || editEnv.OK || editEnv.ErrorCode != "not_configured" {
		t.Fatalf("nil EditExecScript JSON 信封异常: err=%v env=%+v raw=%q", uErr, editEnv, outBuf.String())
	}

	// Nil RunExecREPL with TTY stdin fails closed without opening the engine.
	outBuf.Reset()
	errBuf.Reset()
	if code := app.Run(context.Background(), []string{"exec", "--repl", "web-01"}); code != clikit.ExitGeneral {
		t.Fatalf("TTY nil RunExecREPL 期望 ExitGeneral，实际=%d", code)
	}
	if !strings.Contains(errBuf.String(), "RunExecREPL") || factoryCalls != 0 {
		t.Fatalf("TTY nil RunExecREPL 应在建连前失败并报钩子名: calls=%d stderr=%q", factoryCalls, errBuf.String())
	}

	// Non-TTY --prompt --json emits interaction_unavailable.
	outBuf.Reset()
	errBuf.Reset()
	appNonTTY, err := cli.NewApp(cli.AppConfig{
		EngineFactory: func(context.Context, cli.EngineInitOptions) (cli.EngineHandle, error) {
			t.Fatal("非 TTY --prompt 不得初始化 Engine")
			return cli.EngineHandle{}, nil
		},
		Stdin:      strings.NewReader("echo hi\n"),
		Stdout:     &outBuf,
		Stderr:     &errBuf,
		StdinIsTTY: func() bool { return false },
	})
	if err != nil {
		t.Fatalf("NewApp(non-tty): %v", err)
	}
	if code := appNonTTY.Run(context.Background(), []string{"exec", "--prompt", "--json", "web-01"}); code != clikit.ExitUsage {
		t.Fatalf("非 TTY --prompt --json 期望 ExitUsage，实际=%d", code)
	}
	var promptEnv clikit.ErrorEnvelope
	if uErr := jsonv2.Unmarshal(outBuf.Bytes(), &promptEnv); uErr != nil || promptEnv.OK || promptEnv.ErrorCode != "interaction_unavailable" {
		t.Fatalf("非 TTY --prompt --json 信封异常: err=%v env=%+v raw=%q", uErr, promptEnv, outBuf.String())
	}
}
