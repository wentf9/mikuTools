package cmdssh_test

import (
	"bytes"
	"context"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.uber.org/goleak"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/domain/execution"
	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/domain/inventory"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	"github.com/wentf9/xops-cli/core/engine"
	"github.com/wentf9/xops-cli/internal/entry/cli/clikit"
	"github.com/wentf9/xops-cli/internal/entry/cli/cmdssh"
	"github.com/wentf9/xops-cli/internal/entry/cli/cmdssh/internal/sshfmt"
	"github.com/wentf9/xops-cli/internal/entry/execrepl"
	"github.com/wentf9/xops-cli/internal/i18n"
)

type countingReader struct {
	r     io.Reader
	reads int
}

func (c *countingReader) Read(p []byte) (int, error) {
	c.reads++
	return c.r.Read(p)
}

type recordedSSHStub struct {
	sshStub
	recMu      sync.Mutex
	execReqs   []engine.ExecRequest
	privReqs   []engine.PrivilegeExecRequest
	batchReqs  []engine.BatchExecRequest
	execFn     func(context.Context, engine.ExecRequest) (execution.ExecutionOutcome, error)
	execPrivFn func(context.Context, engine.PrivilegeExecRequest) (execution.ExecutionOutcome, error)
}

func (s *recordedSSHStub) Exec(ctx context.Context, req engine.ExecRequest) (execution.ExecutionOutcome, error) {
	s.recMu.Lock()
	s.execReqs = append(s.execReqs, req)
	s.lastExecReq = req
	fn := s.execFn
	s.recMu.Unlock()
	if fn != nil {
		return fn(ctx, req)
	}
	out, _ := execution.NewOutcomeCompleted(execution.NewExitCode(0), false)
	return out, nil
}

func (s *recordedSSHStub) ExecPrivileged(ctx context.Context, req engine.PrivilegeExecRequest) (execution.ExecutionOutcome, error) {
	s.recMu.Lock()
	s.privReqs = append(s.privReqs, req)
	fn := s.execPrivFn
	s.recMu.Unlock()
	if fn != nil {
		return fn(ctx, req)
	}
	out, _ := execution.NewOutcomeCompleted(execution.NewExitCode(0), false)
	return out, nil
}

func (s *recordedSSHStub) BatchExec(ctx context.Context, req engine.BatchExecRequest) (rep engine.BatchExecReport, err error) {
	s.recMu.Lock()
	s.batchReqs = append(s.batchReqs, req)
	s.lastBatchReq = req
	s.recMu.Unlock()
	if s.batchExecFn != nil {
		return s.batchExecFn(ctx, req)
	}
	return rep, nil
}

func newModesRuntime(
	stub *recordedSSHStub,
	stdin io.Reader,
	stdinTTY bool,
	factoryCalls *int,
) (*clikit.Runtime, *bytes.Buffer, *bytes.Buffer) {
	var stdout, stderr bytes.Buffer
	rt := &clikit.Runtime{
		Stdin:           stdin,
		Stdout:          &stdout,
		Stderr:          &stderr,
		ShutdownTimeout: time.Second,
		Hooks: clikit.SubEntryHooks{
			StdinIsTTY: func() bool { return stdinTTY },
		},
		EngineFactory: func(context.Context, clikit.EngineInitOptions) (clikit.EngineHandle, error) {
			if factoryCalls != nil {
				*factoryCalls++
			}
			return sshHandle(stub), nil
		},
	}
	return rt, &stdout, &stderr
}

type errReader struct {
	fn func([]byte) (int, error)
}

func (e errReader) Read(p []byte) (int, error) { return e.fn(p) }

func TestRunExec_BroadcastStdinBatchAndSafety(t *testing.T) {
	defer goleak.VerifyNone(t)

	assertBroadcastStdinBatchDelivered(t)
	assertBatchWithoutStdinNeverReadsHostStdin(t)
	assertBroadcastStdinOversizeAndSingle(t)
	assertBroadcastStdinCanceledContextSkipsRead(t)
	assertBroadcastStdinMidReadCancelReturnsInterrupted(t)
}

func assertBroadcastStdinBatchDelivered(t *testing.T) {
	t.Helper()
	stub := &recordedSSHStub{}
	rt, _, stderr := newModesRuntime(stub, strings.NewReader("line1\nline2\n"), false, nil)
	_ = cmdssh.RunExec(context.Background(), rt, []string{"--stdin", "--nodes", "n1,n2", "--", "cat"})
	if stderr.Len() != 0 {
		t.Fatalf("批量 --stdin 不应报参数错误: stderr=%q", stderr.String())
	}
	if len(stub.batchReqs) != 1 || string(stub.batchReqs[0].StdinData) != "line1\nline2\n" {
		t.Fatalf("批量 --stdin StdinData 失配: reqs=%d data=%q", len(stub.batchReqs), string(stub.batchReqs[0].StdinData))
	}

	stubArgv := &recordedSSHStub{}
	rtArgv, _, errArgv := newModesRuntime(stubArgv, strings.NewReader("payload"), false, nil)
	_ = cmdssh.RunExec(context.Background(), rtArgv, []string{"--stdin", "--argv", "--sudo", "--nodes", "n1,n2", "--", "grep", "-F", "payload"})
	if errArgv.Len() != 0 {
		t.Fatalf("批量 --stdin --argv --sudo 不应报参数错误: stderr=%q", errArgv.String())
	}
	if len(stubArgv.batchReqs) != 1 || string(stubArgv.batchReqs[0].StdinData) != "payload" {
		t.Fatalf("批量 --stdin --argv StdinData 失配: %+v", stubArgv.batchReqs)
	}
	in, ok := stubArgv.batchReqs[0].CommandIntent.Get()
	pol, okPol := stubArgv.batchReqs[0].Privilege.Get()
	if !ok || !slices.Equal(in.Argv(), []string{"grep", "-F", "payload"}) || !okPol || pol.Method() != inventory.PrivilegePolicySudo {
		t.Fatalf("批量 --stdin --argv --sudo Intent/Policy 失配: ok=%v argv=%q pol=(%v,%v)", ok, in.Argv(), pol, okPol)
	}
}

func assertBatchWithoutStdinNeverReadsHostStdin(t *testing.T) {
	t.Helper()
	cr := &countingReader{r: strings.NewReader("should-not-be-consumed\n")}
	stub := &recordedSSHStub{}
	rt, _, _ := newModesRuntime(stub, cr, false, nil)
	_ = cmdssh.RunExec(context.Background(), rt, []string{"--nodes", "n1,n2", "--", "uptime"})
	if cr.reads != 0 {
		t.Fatalf("未传 --stdin 时批量位置命令绝不可读取 host stdin, reads=%d", cr.reads)
	}
	if len(stub.batchReqs) != 1 || stub.batchReqs[0].StdinData != nil {
		t.Fatalf("未传 --stdin 时 StdinData 必须为 nil: got=%q", string(stub.batchReqs[0].StdinData))
	}
}

func assertBroadcastStdinOversizeAndSingle(t *testing.T) {
	t.Helper()
	oversize := strings.Repeat("x", (1<<20)+16)
	var calls int
	rtOver, outOver, _ := newModesRuntime(&recordedSSHStub{}, strings.NewReader(oversize), false, &calls)
	code := cmdssh.RunExec(context.Background(), rtOver, []string{"--stdin", "--json", "--nodes", "n1,n2", "--", "cat"})
	if code != clikit.ExitGeneral || calls != 0 {
		t.Fatalf("超限 --stdin 应在建连前失败: code=%d calls=%d", code, calls)
	}
	var env clikit.ErrorEnvelope
	if err := jsonv2.Unmarshal(outOver.Bytes(), &env); err != nil || env.OK || env.ErrorCode != "limit_exceeded" {
		t.Fatalf("超限 --stdin JSON 错误信封失配: err=%v env=%+v raw=%q", err, env, outOver.String())
	}

	stubSingle := &recordedSSHStub{}
	rtSingle, _, errSingle := newModesRuntime(stubSingle, strings.NewReader("hello-single"), false, nil)
	if c := cmdssh.RunExec(context.Background(), rtSingle, []string{"--stdin", "node1", "--", "cat"}); c != clikit.ExitOK {
		t.Fatalf("单目标 --stdin 失败: code=%d stderr=%q", c, errSingle.String())
	}
	got, _ := io.ReadAll(stubSingle.execReqs[0].Stdin)
	if string(got) != "hello-single" {
		t.Fatalf("单目标 --stdin 透传失配: %q", string(got))
	}
}

func assertBroadcastStdinCanceledContextSkipsRead(t *testing.T) {
	t.Helper()

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	cr := &countingReader{r: strings.NewReader("never-read\n")}
	var calls int
	rtCancel, _, errCancel := newModesRuntime(&recordedSSHStub{}, cr, false, &calls)
	if code := cmdssh.RunExec(canceledCtx, rtCancel, []string{"--stdin", "--nodes", "n1,n2", "--", "cat"}); code != sshfmt.ExitInterrupted || cr.reads != 0 || calls != 0 {
		t.Fatalf("预取消上下文批量 --stdin 应跳过读取并返回 ExitInterrupted: code=%d reads=%d calls=%d stderr=%q",
			code, cr.reads, calls, errCancel.String())
	}

	deadlineCtx, cancelDL := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancelDL()
	crDL := &countingReader{r: strings.NewReader("never-read\n")}
	rtDL, outDL, _ := newModesRuntime(&recordedSSHStub{}, crDL, false, &calls)
	if code := cmdssh.RunExec(deadlineCtx, rtDL, []string{"--stdin", "--json", "--nodes", "n1,n2", "--", "cat"}); code != clikit.ExitGeneral || crDL.reads != 0 || calls != 0 {
		t.Fatalf("已超时上下文批量 --stdin 应跳过读取并返回 ExitGeneral: code=%d reads=%d calls=%d out=%q",
			code, crDL.reads, calls, outDL.String())
	}
	var env clikit.ErrorEnvelope
	if err := jsonv2.Unmarshal(outDL.Bytes(), &env); err != nil || env.OK || env.ExitCode != clikit.ExitGeneral {
		t.Fatalf("已超时上下文批量 --stdin JSON 信封失配: err=%v env=%+v raw=%q", err, env, outDL.String())
	}
}

func assertBroadcastStdinMidReadCancelReturnsInterrupted(t *testing.T) {
	t.Helper()

	var calls int
	// 1. Reader returns context.Canceled directly in text mode -> ExitInterrupted (130).
	rtDirect, _, errDirect := newModesRuntime(&recordedSSHStub{}, errReader{
		fn: func([]byte) (int, error) { return 0, context.Canceled },
	}, false, &calls)
	if code := cmdssh.RunExec(context.Background(), rtDirect, []string{"--stdin", "--nodes", "n1,n2", "--", "cat"}); code != sshfmt.ExitInterrupted || calls != 0 {
		t.Fatalf("读中返回 context.Canceled 应返回 ExitInterrupted 且不建连: code=%d calls=%d stderr=%q", code, calls, errDirect.String())
	}

	// 2. Context canceled mid-read while reader returns I/O error in --json mode -> ExitInterrupted (130) + error_code="canceled".
	midCtx, cancelMid := context.WithCancel(context.Background())
	defer cancelMid()
	rtMidJSON, outMidJSON, _ := newModesRuntime(&recordedSSHStub{}, errReader{
		fn: func([]byte) (int, error) {
			cancelMid()
			return 0, io.ErrClosedPipe
		},
	}, false, &calls)
	if code := cmdssh.RunExec(midCtx, rtMidJSON, []string{"--stdin", "--json", "--nodes", "n1,n2", "--", "cat"}); code != sshfmt.ExitInterrupted || calls != 0 {
		t.Fatalf("读中取消上下文 --json 应返回 ExitInterrupted 且不建连: code=%d calls=%d out=%q", code, calls, outMidJSON.String())
	}
	var env clikit.ErrorEnvelope
	if err := jsonv2.Unmarshal(outMidJSON.Bytes(), &env); err != nil || env.OK || env.ExitCode != sshfmt.ExitInterrupted || env.ErrorCode != "canceled" {
		t.Fatalf("读中取消上下文 --stdin JSON 信封失配: err=%v env=%+v raw=%q", err, env, outMidJSON.String())
	}

	// 3. Context canceled concurrently with reader returning EOF (ReadBounded err == nil) -> ExitInterrupted (130), never ExitSSHError (255).
	eofCancelCtx, cancelEOF := context.WithCancel(context.Background())
	defer cancelEOF()
	rtEOFCancel, _, errEOFCancel := newModesRuntime(&recordedSSHStub{}, errReader{
		fn: func(p []byte) (int, error) {
			cancelEOF()
			n := copy(p, "partial")
			return n, io.EOF
		},
	}, false, &calls)
	if code := cmdssh.RunExec(eofCancelCtx, rtEOFCancel, []string{"--stdin", "--nodes", "n1,n2", "--", "cat"}); code != sshfmt.ExitInterrupted || calls != 0 {
		t.Fatalf("取消与 EOF 并发竞争(text)应返回 ExitInterrupted 且不建连: code=%d calls=%d stderr=%q", code, calls, errEOFCancel.String())
	}

	eofCancelJSONCtx, cancelEOFJSON := context.WithCancel(context.Background())
	defer cancelEOFJSON()
	rtEOFCancelJSON, outEOFCancelJSON, _ := newModesRuntime(&recordedSSHStub{}, errReader{
		fn: func(p []byte) (int, error) {
			cancelEOFJSON()
			n := copy(p, "partial")
			return n, io.EOF
		},
	}, false, &calls)
	if code := cmdssh.RunExec(eofCancelJSONCtx, rtEOFCancelJSON, []string{"--stdin", "--json", "--nodes", "n1,n2", "--", "cat"}); code != sshfmt.ExitInterrupted || calls != 0 {
		t.Fatalf("取消与 EOF 并发竞争(--json)应返回 ExitInterrupted 且不建连: code=%d calls=%d out=%q", code, calls, outEOFCancelJSON.String())
	}
	var envEOFCancel clikit.ErrorEnvelope
	if err := jsonv2.Unmarshal(outEOFCancelJSON.Bytes(), &envEOFCancel); err != nil || envEOFCancel.OK ||
		envEOFCancel.ExitCode != sshfmt.ExitInterrupted || envEOFCancel.ErrorCode != "canceled" {
		t.Fatalf("取消与 EOF 并发竞争 JSON 信封失配: err=%v env=%+v raw=%q", err, envEOFCancel, outEOFCancelJSON.String())
	}

	// 4. Context deadline expires concurrently with reader returning EOF -> ExitGeneral (1), never ExitSSHError (255).
	dlCtx := newManualDeadlineCtx()
	rtEOFDL, outEOFDL, _ := newModesRuntime(&recordedSSHStub{}, errReader{
		fn: func(p []byte) (int, error) {
			dlCtx.expire()
			n := copy(p, "partial")
			return n, io.EOF
		},
	}, false, &calls)
	if code := cmdssh.RunExec(dlCtx, rtEOFDL, []string{"--stdin", "--json", "--nodes", "n1,n2", "--", "cat"}); code != clikit.ExitGeneral || calls != 0 {
		t.Fatalf("超时与 EOF 并发竞争(--json)应返回 ExitGeneral 且不建连: code=%d calls=%d out=%q", code, calls, outEOFDL.String())
	}
	var envEOFDL clikit.ErrorEnvelope
	if err := jsonv2.Unmarshal(outEOFDL.Bytes(), &envEOFDL); err != nil || envEOFDL.OK || envEOFDL.ExitCode != clikit.ExitGeneral {
		t.Fatalf("超时与 EOF 并发竞争 JSON 信封失配: err=%v env=%+v raw=%q", err, envEOFDL, outEOFDL.String())
	}
}

func TestRunExec_EditModeSingleBatchCancelAndErrors(t *testing.T) {
	defer goleak.VerifyNone(t)

	assertEditModeSingleAndBatchSuccess(t)
	assertEditModeCancelAndErrorPaths(t)
}

func assertEditModeSingleAndBatchSuccess(t *testing.T) {
	t.Helper()
	stub := &recordedSSHStub{}
	rt, _, stderr := newModesRuntime(stub, strings.NewReader("ignored"), true, nil)
	var gotTemplate string
	rt.Hooks.EditExecScript = func(_ context.Context, req clikit.ExecEditRequest) ([]byte, error) {
		gotTemplate = req.Template
		return []byte("#!/usr/bin/env bash\n# keep user comment\necho \"$1\"\n" + execrepl.ScissorsLine + "\n# stripped\n"), nil
	}
	if code := cmdssh.RunExec(context.Background(), rt, []string{"--edit", "web-01", "--", "arg1", "-v"}); code != clikit.ExitOK {
		t.Fatalf("--edit 单目标失败: code=%d stderr=%q", code, stderr.String())
	}
	if !strings.HasPrefix(gotTemplate, "\n"+execrepl.ScissorsLine+"\n") || !strings.Contains(gotTemplate, "web-01") {
		t.Fatalf("--edit 模板应首行留空并包含裁剪线与目标说明: %q", gotTemplate)
	}
	cp, ok := stub.execReqs[0].CommandPlan.Get()
	if !ok || cp.Kind() != execution.PlanKindScript || cp.Profile().Interpreter() != execution.InterpreterBash {
		t.Fatalf("--edit CommandPlan 失配: ok=%v kind=%v interp=%v", ok, cp.Kind(), cp.Profile().Interpreter())
	}
	if !strings.Contains(cp.Command(), "# keep user comment") || strings.Contains(cp.Command(), "# stripped") {
		t.Fatalf("--edit 裁剪线处理失配: %q", cp.Command())
	}
	if !slices.Equal(cp.Argv(), []string{"arg1", "-v"}) || stub.execReqs[0].Stdin != nil {
		t.Fatalf("--edit Argv/Stdin 失配: argv=%q stdin=%v", cp.Argv(), stub.execReqs[0].Stdin)
	}

	stubBatch := &recordedSSHStub{}
	rtBatch, _, errBatch := newModesRuntime(stubBatch, strings.NewReader(""), true, nil)
	rtBatch.Hooks.EditExecScript = func(_ context.Context, _ clikit.ExecEditRequest) ([]byte, error) {
		return []byte("echo batch\n" + execrepl.ScissorsLine + "\n"), nil
	}
	_ = cmdssh.RunExec(context.Background(), rtBatch, []string{"--edit", "--sudo", "--nodes", "n1,n2", "--", "p1"})
	if errBatch.Len() != 0 || len(stubBatch.batchReqs) != 1 {
		t.Fatalf("批量 --edit --sudo 失败: stderr=%q reqs=%d", errBatch.String(), len(stubBatch.batchReqs))
	}
	bReq := stubBatch.batchReqs[0]
	if bReq.Command.Kind() != execution.PlanKindScript || !slices.Equal(bReq.Command.Argv(), []string{"p1"}) || bReq.StdinData != nil {
		t.Fatalf("批量 --edit 请求失配: kind=%v argv=%q stdin=%v", bReq.Command.Kind(), bReq.Command.Argv(), bReq.StdinData)
	}
}

func assertEditModeCancelAndErrorPaths(t *testing.T) {
	t.Helper()
	cat, err := i18n.LoadCatalog()
	if err != nil {
		t.Fatalf("LoadCatalog: %v", err)
	}

	cases := []struct {
		name     string
		hook     clikit.ExecScriptEditor
		wantCode int
		wantSub  string
	}{
		{
			name: "empty_after_scissors_cancels",
			hook: func(_ context.Context, req clikit.ExecEditRequest) ([]byte, error) {
				return []byte(req.Template), nil
			},
			wantCode: sshfmt.ExitInterrupted,
			wantSub:  "已取消编辑",
		},
		{
			name: "non_tty_interaction_unavailable",
			hook: func(_ context.Context, _ clikit.ExecEditRequest) ([]byte, error) {
				return nil, domi18n.Sentinel(domi18n.KeyPortsInteractionUnavail)
			},
			wantCode: clikit.ExitUsage,
			wantSub:  "交互式终端",
		},
		{
			name: "editor_nonzero_exit_cancels",
			hook: func(_ context.Context, _ clikit.ExecEditRequest) ([]byte, error) {
				return nil, domi18n.Sentinel(domi18n.KeyPortsInteractionCanceled)
			},
			wantCode: sshfmt.ExitInterrupted,
			wantSub:  "已取消编辑",
		},
		{
			name: "deleted_temp_file_maps_to_canceled_not_no_editor",
			hook: func(_ context.Context, _ clikit.ExecEditRequest) ([]byte, error) {
				return nil, domi18n.WrapSentinel(engine.ErrInteractionCanceled, domi18n.Sentinel(domi18n.KeyPortsNotFound))
			},
			wantCode: sshfmt.ExitInterrupted,
			wantSub:  "已取消编辑",
		},
		{
			name: "no_editor_found",
			hook: func(_ context.Context, _ clikit.ExecEditRequest) ([]byte, error) {
				return nil, domi18n.Sentinel(domi18n.KeyPortsNotFound)
			},
			wantCode: clikit.ExitGeneral,
			wantSub:  "未找到可用的编辑器",
		},
		{
			name:     "nil_hook_fails_closed",
			hook:     nil,
			wantCode: clikit.ExitGeneral,
			wantSub:  "EditExecScript",
		},
		{
			name: "oversize_output_rejected",
			hook: func(_ context.Context, _ clikit.ExecEditRequest) ([]byte, error) {
				return bytes.Repeat([]byte("a"), (1<<20)+1), nil
			},
			wantCode: clikit.ExitGeneral,
			wantSub:  "1048576",
		},
		{
			name: "hook_limit_exceeded_maps_to_input_too_large",
			hook: func(_ context.Context, _ clikit.ExecEditRequest) ([]byte, error) {
				return nil, engine.ErrLimitExceeded
			},
			wantCode: clikit.ExitGeneral,
			wantSub:  "1048576",
		},
		{
			name: "hook_ports_limit_exceeded_maps_to_input_too_large",
			hook: func(_ context.Context, _ clikit.ExecEditRequest) ([]byte, error) {
				return nil, domi18n.Sentinel(domi18n.KeyPortsLimitExceeded)
			},
			wantCode: clikit.ExitGeneral,
			wantSub:  "1048576",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var calls int
			rt, _, stderr := newModesRuntime(&recordedSSHStub{}, strings.NewReader(""), true, &calls)
			rt.Catalog = cat
			rt.Localizer = cat.For(domi18n.LocaleZh)
			rt.Hooks.EditExecScript = tc.hook
			code := cmdssh.RunExec(context.Background(), rt, []string{"--edit", "web-01"})
			if code != tc.wantCode || calls != 0 {
				t.Fatalf("%s: code=%d want=%d engineCalls=%d stderr=%q", tc.name, code, tc.wantCode, calls, stderr.String())
			}
			if !strings.Contains(stderr.String(), tc.wantSub) {
				t.Fatalf("%s: stderr=%q missing %q", tc.name, stderr.String(), tc.wantSub)
			}
		})
	}
}

func TestRunExec_PromptModeMultilineCancelAndErrors(t *testing.T) {
	defer goleak.VerifyNone(t)

	// Fallback path (ReadExecPrompt == nil) reads multiline script from rt.Stdin when TTY is simulated.
	stub := &recordedSSHStub{}
	scriptInput := "#!/bin/sh\ncat <<'EOF' >> /etc/hosts\n10.0.0.1 app\nEOF\n"
	rt, _, stderr := newModesRuntime(stub, strings.NewReader(scriptInput), true, nil)
	if code := cmdssh.RunExec(context.Background(), rt, []string{"--prompt", "web-01", "--", "a1"}); code != clikit.ExitOK {
		t.Fatalf("--prompt fallback 失败: code=%d stderr=%q", code, stderr.String())
	}
	cp, ok := stub.execReqs[0].CommandPlan.Get()
	if !ok || cp.Kind() != execution.PlanKindScript || !strings.Contains(cp.Command(), "<<'EOF'") || !slices.Equal(cp.Argv(), []string{"a1"}) {
		t.Fatalf("--prompt CommandPlan 失配: ok=%v kind=%v cmd=%q argv=%q", ok, cp.Kind(), cp.Command(), cp.Argv())
	}
	if !strings.Contains(stderr.String(), "web-01") || stub.execReqs[0].Stdin != nil {
		t.Fatalf("--prompt 横幅或 Stdin 失配: stderr=%q stdin=%v", stderr.String(), stub.execReqs[0].Stdin)
	}

	// Non-TTY stdin must fail closed without calling EngineFactory.
	var calls int
	rtNonTTY, _, errNonTTY := newModesRuntime(&recordedSSHStub{}, strings.NewReader("echo hi\n"), false, &calls)
	if code := cmdssh.RunExec(context.Background(), rtNonTTY, []string{"--prompt", "web-01"}); code != clikit.ExitUsage || calls != 0 {
		t.Fatalf("非 TTY --prompt 应返回 ExitUsage 且不建连: code=%d calls=%d stderr=%q", code, calls, errNonTTY.String())
	}

	// Hook cancel (Ctrl-C) -> ExitInterrupted, no engine call.
	rtCancel, _, errCancel := newModesRuntime(&recordedSSHStub{}, strings.NewReader(""), true, &calls)
	rtCancel.Hooks.ReadExecPrompt = func(_ context.Context, _ clikit.ExecPromptRequest) (string, bool, error) {
		return "", true, nil
	}
	if code := cmdssh.RunExec(context.Background(), rtCancel, []string{"--prompt", "web-01"}); code != sshfmt.ExitInterrupted || calls != 0 {
		t.Fatalf("取消 --prompt 应返回 ExitInterrupted 且不建连: code=%d calls=%d stderr=%q", code, calls, errCancel.String())
	}

	// Empty input -> ExitUsage, no engine call.
	rtEmpty, _, errEmpty := newModesRuntime(&recordedSSHStub{}, strings.NewReader("   \n\n"), true, &calls)
	if code := cmdssh.RunExec(context.Background(), rtEmpty, []string{"--prompt", "web-01"}); code != clikit.ExitUsage || calls != 0 {
		t.Fatalf("空输入 --prompt 应返回 ExitUsage 且不建连: code=%d calls=%d stderr=%q", code, calls, errEmpty.String())
	}
}

func TestRunExec_REPLModeWarmEngineAndMetaCommands(t *testing.T) {
	defer goleak.VerifyNone(t)

	assertREPLSingleWarmEngineAndStdinSafety(t)
	assertREPLBatchStreamToggleAndArgv(t)
	assertREPLGlobalJSONAndHookWiring(t)
	assertREPLPropagatesFatalEngineErrors(t)
	assertREPLSingleTTYTrailingNewline(t)
}

func assertREPLSingleWarmEngineAndStdinSafety(t *testing.T) {
	t.Helper()
	sessionInput := strings.Join([]string{
		"uptime",
		"cat <<'EOF'",
		"line1",
		"line2",
		"EOF",
		":argv grep -F 'hello world' '$HOME'",
		":targets",
		":quit",
		"",
	}, "\n")
	var calls int
	stub := &recordedSSHStub{}
	rt, stdout, stderr := newModesRuntime(stub, strings.NewReader(sessionInput), false, &calls)
	rt.Hooks.EditExecScript = func(context.Context, clikit.ExecEditRequest) ([]byte, error) {
		t.Fatal("非 TTY 管道 REPL 不得触发外部编辑器")
		return nil, nil
	}

	code := cmdssh.RunExec(context.Background(), rt, []string{"--repl", "web-01"})
	if code != clikit.ExitOK || calls != 1 {
		t.Fatalf("单目标 --repl 失败或未复用热连接引擎: code=%d calls=%d stderr=%q", code, calls, stderr.String())
	}
	if len(stub.execReqs) != 3 {
		t.Fatalf("期望执行 3 次提交（uptime/heredoc/:argv），实际=%d stderr=%q", len(stub.execReqs), stderr.String())
	}
	for i, req := range stub.execReqs {
		if req.Stdin != nil {
			t.Fatalf("REPL 第 %d 次远端命令不得窃取 REPL stdin", i)
		}
	}
	cp0, ok0 := stub.execReqs[0].CommandPlan.Get()
	if !ok0 || cp0.Kind() != execution.PlanKindCommand || cp0.Command() != "uptime" {
		t.Fatalf("第 1 条命令失配: ok=%v plan=%+v", ok0, cp0)
	}
	cp1, ok1 := stub.execReqs[1].CommandPlan.Get()
	if !ok1 || cp1.Kind() != execution.PlanKindScript || !strings.Contains(cp1.Command(), "line1\nline2") {
		t.Fatalf("第 2 条 heredoc 应按脚本执行: ok=%v kind=%v cmd=%q", ok1, cp1.Kind(), cp1.Command())
	}
	in2, ok2 := stub.execReqs[2].CommandIntent.Get()
	if !ok2 || in2.Command() != "" || !slices.Equal(in2.Argv(), []string{"grep", "-F", "hello world", "$HOME"}) {
		t.Fatalf("第 3 条 :argv 应生成 CommandIntent(Argv): ok=%v cmd=%q argv=%q", ok2, in2.Command(), in2.Argv())
	}
	if !strings.Contains(stdout.String(), "web-01") {
		t.Fatalf(":targets 应输出目标摘要: stdout=%q", stdout.String())
	}

	// Interactive TTY REPL wires EditScript, pre-fills draft, and passes :edit script args.
	stubTTY := &recordedSSHStub{}
	rtTTY, _, stderrTTY := newModesRuntime(stubTTY, strings.NewReader(""), true, nil)
	var draftSeen string
	rtTTY.Hooks.EditExecScript = func(_ context.Context, req clikit.ExecEditRequest) ([]byte, error) {
		draftSeen = req.Template
		return []byte("#!/usr/bin/env bash\necho \"$1\"\n" + execrepl.ScissorsLine + "\n"), nil
	}
	rtTTY.Hooks.RunExecREPL = func(ctx context.Context, req clikit.ExecREPLRequest) error {
		if req.BatchStopOnError || req.EditScript == nil {
			t.Fatalf("交互式 TTY REPL 应注入 EditScript 且 BatchStopOnError=false: %+v", req)
		}
		script, ok, err := req.EditScript(ctx, "line1\nline2")
		if err != nil || !ok {
			t.Fatalf("TTY REPL EditScript 失败: ok=%v err=%v", ok, err)
		}
		return req.Execute(ctx, execrepl.Submission{Kind: execrepl.SubmitScript, Text: script, Argv: []string{"e1", "e2"}})
	}
	if code := cmdssh.RunExec(context.Background(), rtTTY, []string{"--repl", "web-01"}); code != clikit.ExitOK {
		t.Fatalf("交互式 TTY REPL :edit 失败: code=%d stderr=%q", code, stderrTTY.String())
	}
	cpEdit, okEdit := stubTTY.execReqs[0].CommandPlan.Get()
	if !okEdit || cpEdit.Kind() != execution.PlanKindScript || !slices.Equal(cpEdit.Argv(), []string{"e1", "e2"}) || !strings.Contains(draftSeen, "line1\nline2") {
		t.Fatalf("TTY :edit 请求失配: ok=%v kind=%v argv=%q draft=%q", okEdit, cpEdit.Kind(), cpEdit.Argv(), draftSeen)
	}
}

func assertREPLBatchStreamToggleAndArgv(t *testing.T) {
	t.Helper()
	sessionInput := strings.Join([]string{
		"hostname",
		":stream off",
		"uptime",
		":argv echo 'a b'",
		":quit",
		"",
	}, "\n")
	var calls int
	stub := &recordedSSHStub{
		sshStub: sshStub{
			batchExecFn: func(_ context.Context, _ engine.BatchExecRequest) (rep engine.BatchExecReport, err error) {
				return rep, errors.New("stub-batch-done")
			},
		},
	}
	rt, _, _ := newModesRuntime(stub, strings.NewReader(sessionInput), false, &calls)
	code := cmdssh.RunExec(context.Background(), rt, []string{"--repl", "--nodes", "n1,n2", "--stream"})
	if code != clikit.ExitGeneral || calls != 1 {
		t.Fatalf("非 TTY 批量 --repl 失败应透传 ExitGeneral 且复用引擎: code=%d calls=%d", code, calls)
	}
	if len(stub.batchReqs) != 3 {
		t.Fatalf("批量 --repl 期望 3 次提交，实际=%d", len(stub.batchReqs))
	}
	if stub.batchReqs[0].NodeStreamFactory == nil || stub.batchReqs[1].NodeStreamFactory != nil {
		t.Fatalf(":stream off 切换未生效: first=%v second=%v",
			stub.batchReqs[0].NodeStreamFactory != nil, stub.batchReqs[1].NodeStreamFactory != nil)
	}
	in2, ok2 := stub.batchReqs[2].CommandIntent.Get()
	if !ok2 || !slices.Equal(in2.Argv(), []string{"echo", "a b"}) {
		t.Fatalf("批量 :argv 失配: ok=%v argv=%q", ok2, in2.Argv())
	}
	for i, req := range stub.batchReqs {
		if req.StdinData != nil {
			t.Fatalf("批量 REPL 第 %d 次请求 StdinData 必须为 nil", i)
		}
	}
}

func assertREPLGlobalJSONAndHookWiring(t *testing.T) {
	t.Helper()
	var calls int
	rtJSON, outJSON, _ := newModesRuntime(&recordedSSHStub{}, strings.NewReader(""), true, &calls)
	rtJSON.Global = clikit.CommonFlags{JSON: true, JSONExplicit: algebraic.Some(true)}
	if code := cmdssh.RunExec(context.Background(), rtJSON, []string{"--repl", "web-01"}); code != clikit.ExitUsage || calls != 0 {
		t.Fatalf("全局 --json + --repl 应返回 ExitUsage 且不建连: code=%d calls=%d", code, calls)
	}
	var env clikit.ErrorEnvelope
	if err := jsonv2.Unmarshal(outJSON.Bytes(), &env); err != nil || env.OK || env.ErrorCode != "usage_error" {
		t.Fatalf("全局 --json + --repl 错误信封失配: err=%v env=%+v raw=%q", err, env, outJSON.String())
	}

	rtPrivTO, _, _ := newModesRuntime(&recordedSSHStub{}, strings.NewReader(""), true, &calls)
	if code := cmdssh.RunExec(context.Background(), rtPrivTO, []string{"--repl", "--nodes", "n1,n2", "--sudo", "--privilege-timeout", "5s"}); code != clikit.ExitUsage || calls != 0 {
		t.Fatalf("批量 --repl --privilege-timeout 应在建连前失败: code=%d calls=%d", code, calls)
	}

	cat, err := i18n.LoadCatalog()
	if err != nil {
		t.Fatalf("LoadCatalog: %v", err)
	}
	var gotReq clikit.ExecREPLRequest
	rtHook, _, _ := newModesRuntime(&recordedSSHStub{}, strings.NewReader(""), true, &calls)
	rtHook.Catalog = cat
	rtHook.Localizer = cat.For(domi18n.LocaleZh)
	rtHook.Hooks.RunExecREPL = func(_ context.Context, req clikit.ExecREPLRequest) error {
		gotReq = req
		return nil
	}
	if code := cmdssh.RunExec(context.Background(), rtHook, []string{"--repl", "--no-history", "--sudo", "--nodes", "n1,n2,n3"}); code != clikit.ExitOK || calls != 1 {
		t.Fatalf("自定义 RunExecREPL hook 调用失败: code=%d calls=%d", code, calls)
	}
	if !gotReq.IsBatch || !gotReq.Privileged || !gotReq.NoHistory || gotReq.TargetLabel != "3 台节点" || !strings.Contains(gotReq.Messages.Welcome, "n1,n2,n3") {
		t.Fatalf("RunExecREPL hook 参数与中文化文案失配: %+v", gotReq)
	}

	for _, tc := range []struct {
		name        string
		args        []string
		wantSummary string
	}{
		{"all_exclude_tags", []string{"--repl", "--all", "--exclude-tags", "prod"}, "exclude-tags=prod"},
		{"nodes_exclude_nodes", []string{"--repl", "--nodes", "n1,n2", "--exclude-nodes", "n2"}, "exclude-nodes=n2"},
	} {
		var exclReq clikit.ExecREPLRequest
		rtExcl, _, errExcl := newModesRuntime(&recordedSSHStub{}, strings.NewReader(""), true, nil)
		rtExcl.Catalog = cat
		rtExcl.Localizer = cat.For(domi18n.LocaleEn)
		rtExcl.Hooks.RunExecREPL = func(_ context.Context, req clikit.ExecREPLRequest) error {
			exclReq = req
			return nil
		}
		if code := cmdssh.RunExec(context.Background(), rtExcl, tc.args); code != clikit.ExitOK {
			t.Fatalf("%s 失败: code=%d stderr=%q", tc.name, code, errExcl.String())
		}
		if exclReq.TargetLabel != "batch" || !strings.Contains(exclReq.TargetsSummary, tc.wantSummary) {
			t.Fatalf("%s 含排除选择器时 TargetLabel 应为 batch 且保留完整摘要: label=%q summary=%q",
				tc.name, exclReq.TargetLabel, exclReq.TargetsSummary)
		}
	}

	rtUnav, _, errUnav := newModesRuntime(&recordedSSHStub{}, strings.NewReader(""), false, &calls)
	rtUnav.Hooks.RunExecREPL = func(_ context.Context, _ clikit.ExecREPLRequest) error {
		return domi18n.Sentinel(domi18n.KeyPortsInteractionUnavail)
	}
	if code := cmdssh.RunExec(context.Background(), rtUnav, []string{"--repl", "web-01"}); code != clikit.ExitUsage || !strings.Contains(errUnav.String(), "TTY") {
		t.Fatalf("RunExecREPL 返回 InteractionUnavailable 应映射为 ExitUsage: code=%d stderr=%q", code, errUnav.String())
	}
}

func assertREPLPropagatesFatalEngineErrors(t *testing.T) {
	t.Helper()
	twoCmds := "first\nsecond\n"

	for _, tc := range []struct {
		name     string
		args     []string
		fatalErr error
		isPriv   bool
		isBatch  bool
	}{
		{"single_halted", []string{"--repl", "web-01"}, engine.ErrEngineHalted, false, false},
		{"single_closed", []string{"--repl", "web-01"}, engine.ErrEngineClosed, false, false},
		{"single_priv_halted", []string{"--repl", "--sudo", "web-01"}, engine.ErrEngineHalted, true, false},
		{"batch_halted", []string{"--repl", "--nodes", "n1,n2"}, engine.ErrEngineHalted, false, true},
		{"batch_closed", []string{"--repl", "--nodes", "n1,n2"}, engine.ErrEngineClosed, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub := &recordedSSHStub{
				execFn: func(_ context.Context, _ engine.ExecRequest) (execution.ExecutionOutcome, error) {
					return nil, tc.fatalErr
				},
				execPrivFn: func(_ context.Context, _ engine.PrivilegeExecRequest) (execution.ExecutionOutcome, error) {
					return nil, tc.fatalErr
				},
				sshStub: sshStub{
					batchExecFn: func(_ context.Context, _ engine.BatchExecRequest) (rep engine.BatchExecReport, err error) {
						return rep, tc.fatalErr
					},
				},
			}
			rt, _, stderr := newModesRuntime(stub, strings.NewReader(twoCmds), false, nil)
			code := cmdssh.RunExec(context.Background(), rt, tc.args)
			if code != clikit.ExitGeneral {
				t.Fatalf("%s: 致命引擎错误应返回非零 ExitGeneral，实际=%d", tc.name, code)
			}
			gotCalls := len(stub.execReqs)
			if tc.isPriv {
				gotCalls = len(stub.privReqs)
			} else if tc.isBatch {
				gotCalls = len(stub.batchReqs)
			}
			if gotCalls != 1 {
				t.Fatalf("%s: 致命引擎错误后必须立即中止 REPL 不得执行第 2 条命令, calls=%d", tc.name, gotCalls)
			}
			errLines := strings.Split(strings.TrimSpace(stderr.String()), "\n")
			if len(errLines) != 1 || errLines[0] == "" {
				t.Fatalf("%s: 致命引擎错误不得重复输出多行 stderr: got=%q", tc.name, stderr.String())
			}
		})
	}
}

func assertREPLSingleTTYTrailingNewline(t *testing.T) {
	t.Helper()
	makeStub := func(outStr, errStr string) *recordedSSHStub {
		return &recordedSSHStub{
			execFn: func(_ context.Context, req engine.ExecRequest) (execution.ExecutionOutcome, error) {
				if outStr != "" {
					_, _ = io.WriteString(req.Stdout, outStr)
				}
				if errStr != "" {
					_, _ = io.WriteString(req.Stderr, errStr)
				}
				out, _ := execution.NewOutcomeCompleted(execution.NewExitCode(0), false)
				return out, nil
			},
		}
	}

	// TTY stdout/stderr without trailing LF gets a terminating LF before returning to prompt.
	rtTTY, outTTY, errTTY := newModesRuntime(makeStub("10.0.0.1", "warn"), strings.NewReader("printf\n:quit\n"), false, nil)
	rtTTY.Hooks.StdoutIsTTY = func() bool { return true }
	rtTTY.Hooks.StderrIsTTY = func() bool { return true }
	if code := cmdssh.RunExec(context.Background(), rtTTY, []string{"--repl", "web-01"}); code != clikit.ExitOK {
		t.Fatalf("TTY REPL 失败: code=%d stderr=%q", code, errTTY.String())
	}
	if outTTY.String() != "10.0.0.1\n" || errTTY.String() != "warn\n" {
		t.Fatalf("TTY REPL 缺少尾换行补齐: stdout=%q stderr=%q", outTTY.String(), errTTY.String())
	}

	// TTY output already ending in LF or empty must not get an extra LF.
	rtLF, outLF, _ := newModesRuntime(makeStub("ok\n", ""), strings.NewReader("echo\n:quit\n"), false, nil)
	rtLF.Hooks.StdoutIsTTY = func() bool { return true }
	if code := cmdssh.RunExec(context.Background(), rtLF, []string{"--repl", "web-01"}); code != clikit.ExitOK || outLF.String() != "ok\n" {
		t.Fatalf("已有尾换行不得重复补换行: code=%d stdout=%q", code, outLF.String())
	}

	// Non-TTY stdout must remain byte-for-byte untouched (no injected LF).
	rtPipe, outPipe, errPipe := newModesRuntime(makeStub("10.0.0.1", "warn"), strings.NewReader("printf\n:quit\n"), false, nil)
	if code := cmdssh.RunExec(context.Background(), rtPipe, []string{"--repl", "web-01"}); code != clikit.ExitOK {
		t.Fatalf("非 TTY REPL 失败: code=%d", code)
	}
	if outPipe.String() != "10.0.0.1" || errPipe.String() != "warn" {
		t.Fatalf("非 TTY 流不得注入额外换行: stdout=%q stderr=%q", outPipe.String(), errPipe.String())
	}

	// Shared TTY stdout/stderr: partial stdout must flush LF BEFORE signal diagnostic is emitted.
	var sharedTTY bytes.Buffer
	stubKilled := &recordedSSHStub{
		execFn: func(_ context.Context, req engine.ExecRequest) (execution.ExecutionOutcome, error) {
			_, _ = io.WriteString(req.Stdout, "partial")
			sig, sErr := execution.NewExitSignal("KILL", false, "")
			if sErr != nil {
				return nil, sErr
			}
			return execution.NewOutcomeCompleted(sig, false)
		},
	}
	rtShared, _, _ := newModesRuntime(stubKilled, strings.NewReader("cmd\n:quit\n"), false, nil)
	rtShared.Stdout = &sharedTTY
	rtShared.Stderr = &sharedTTY
	rtShared.Hooks.StdoutIsTTY = func() bool { return true }
	rtShared.Hooks.StderrIsTTY = func() bool { return true }
	if code := cmdssh.RunExec(context.Background(), rtShared, []string{"--repl", "web-01"}); code != 137 {
		t.Fatalf("共享 TTY 信号终止退出码期望 137，实际=%d out=%q", code, sharedTTY.String())
	}
	gotShared := sharedTTY.String()
	if !strings.HasPrefix(gotShared, "partial\nxops:") || strings.HasSuffix(gotShared, "\n\n") {
		t.Fatalf("partial stdout 必须在诊断行之前补齐换行且无多余空行: %q", gotShared)
	}
}

func TestRunExec_REPLNonTTYFailClosedAndPipedEdit(t *testing.T) {
	defer goleak.VerifyNone(t)

	cat, err := i18n.LoadCatalog()
	if err != nil {
		t.Fatalf("LoadCatalog: %v", err)
	}

	assertREPLNonTTYFailClosedCases(t, cat)
	assertREPLNonTTYRemoteFailureContinuesToEOF(t)
}

func assertREPLNonTTYFailClosedCases(t *testing.T, cat *i18n.Catalog) {
	t.Helper()
	oversizeLine := "echo " + strings.Repeat("a", (1<<20)+64) + "\n"
	oversizeScript := "cat <<EOF\n" + strings.Repeat(strings.Repeat("b", 4096)+"\n", 260) + "EOF\n"
	oversizeScriptMeta := ":script\n" + strings.Repeat(strings.Repeat("c", 4096)+"\n", 260)

	cases := []struct {
		name     string
		args     []string
		input    string
		wantCode int
		wantSub  string
		forbid   string
	}{
		{"incomplete_heredoc_eof", []string{"--repl", "web-01"}, "cat <<EOF\nhello\n", clikit.ExitUsage, "EOF", ""},
		{"trailing_backslash_eof", []string{"--repl", "web-01"}, "echo hi \\\n", clikit.ExitUsage, "EOF", ""},
		{"oversize_line", []string{"--repl", "web-01"}, oversizeLine, clikit.ExitGeneral, "1048576", ""},
		{"oversize_multiline_script", []string{"--repl", "web-01"}, oversizeScript, clikit.ExitGeneral, "1048576", ""},
		{"oversize_script_meta", []string{"--repl", "web-01"}, oversizeScriptMeta, clikit.ExitGeneral, "1048576", ""},
		{"unknown_meta", []string{"--repl", "web-01"}, ":bogus\n", clikit.ExitUsage, ":bogus", ""},
		{"invalid_argv_quote", []string{"--repl", "web-01"}, ":argv \"unclosed\n", clikit.ExitUsage, "invalid argument syntax", ":argv syntax"},
		{"invalid_script_dash_quote", []string{"--repl", "web-01"}, ":script -- \"unclosed\n", clikit.ExitUsage, "invalid argument syntax", ":argv"},
		{"invalid_mode", []string{"--repl", "web-01"}, ":mode bogus\n", clikit.ExitUsage, "bogus", ""},
		{"invalid_stream", []string{"--repl", "--nodes", "n1,n2"}, ":stream maybe\n", clikit.ExitUsage, "maybe", ""},
		{"piped_edit_fails_closed", []string{"--repl", "web-01"}, ":edit\n", clikit.ExitUsage, ":edit", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stub := &recordedSSHStub{}
			rt, _, stderr := newModesRuntime(stub, strings.NewReader(tc.input), false, nil)
			rt.Catalog = cat
			rt.Localizer = cat.For(domi18n.LocaleEn)
			rt.Hooks.EditExecScript = func(context.Context, clikit.ExecEditRequest) ([]byte, error) {
				t.Fatalf("%s: 非 TTY 管道 REPL 绝不可调用 EditExecScript", tc.name)
				return nil, nil
			}
			code := cmdssh.RunExec(context.Background(), rt, tc.args)
			if code != tc.wantCode {
				t.Fatalf("%s: code=%d want=%d stderr=%q", tc.name, code, tc.wantCode, stderr.String())
			}
			if len(stub.execReqs) != 0 || len(stub.batchReqs) != 0 {
				t.Fatalf("%s: 失败关闭时不得执行任何远端请求: exec=%d batch=%d", tc.name, len(stub.execReqs), len(stub.batchReqs))
			}
			errLines := strings.Split(strings.TrimSpace(stderr.String()), "\n")
			if len(errLines) != 1 || !strings.Contains(errLines[0], tc.wantSub) {
				t.Fatalf("%s: 期望单行 stderr 包含 %q（不得重复打印），实际=%q", tc.name, tc.wantSub, stderr.String())
			}
			if tc.forbid != "" && strings.Contains(errLines[0], tc.forbid) {
				t.Fatalf("%s: stderr 不应包含 %q: %q", tc.name, tc.forbid, stderr.String())
			}
		})
	}

	// Verify localized ZH generalized argument syntax message on :script -- "unclosed.
	rtZh, _, errZh := newModesRuntime(&recordedSSHStub{}, strings.NewReader(":script -- \"unclosed\n"), false, nil)
	rtZh.Catalog = cat
	rtZh.Localizer = cat.For(domi18n.LocaleZh)
	if code := cmdssh.RunExec(context.Background(), rtZh, []string{"--repl", "web-01"}); code != clikit.ExitUsage {
		t.Fatalf("zh :script 参数语法错误期望 ExitUsage，实际=%d stderr=%q", code, errZh.String())
	}
	if !strings.Contains(errZh.String(), "参数语法错误") || strings.Contains(errZh.String(), ":argv") {
		t.Fatalf("zh 参数语法错误文案失配: %q", errZh.String())
	}
}

func assertREPLNonTTYRemoteFailureContinuesToEOF(t *testing.T) {
	t.Helper()
	var n int
	stub := &recordedSSHStub{
		execFn: func(_ context.Context, _ engine.ExecRequest) (execution.ExecutionOutcome, error) {
			n++
			if n == 1 {
				return execution.NewOutcomeCompleted(execution.NewExitCode(7), false)
			}
			return execution.NewOutcomeCompleted(execution.NewExitCode(0), false)
		},
	}
	rt, _, stderr := newModesRuntime(stub, strings.NewReader("first\nsecond\n"), false, nil)
	if code := cmdssh.RunExec(context.Background(), rt, []string{"--repl", "web-01"}); code != 7 {
		t.Fatalf("非 TTY 普通远端非零退出后应继续执行后续行并透传 7，实际=%d stderr=%q", code, stderr.String())
	}
	if len(stub.execReqs) != 2 {
		t.Fatalf("普通远端非零退出后应执行全部 2 行提交，实际=%d", len(stub.execReqs))
	}
}

func TestRunExec_ModesUpfrontValidationBeforeHooksAndEngine(t *testing.T) {
	defer goleak.VerifyNone(t)

	assertUpfrontValidationBatchPrivTimeout(t)
	assertUpfrontValidationLaunchProfileEnvAndMaxOutput(t)
}

func assertUpfrontValidationBatchPrivTimeout(t *testing.T) {
	t.Helper()
	cr := &countingReader{r: strings.NewReader("payload")}
	var calls int
	rt, _, _ := newModesRuntime(&recordedSSHStub{}, cr, true, &calls)
	rt.Hooks.EditExecScript = func(context.Context, clikit.ExecEditRequest) ([]byte, error) {
		t.Fatal("批量 --privilege-timeout 应在拉起编辑器前失败")
		return nil, nil
	}
	rt.Hooks.ReadExecPrompt = func(context.Context, clikit.ExecPromptRequest) (string, bool, error) {
		t.Fatal("批量 --privilege-timeout 应在读取 --prompt 前失败")
		return "", false, nil
	}
	for _, args := range [][]string{
		{"--edit", "--nodes", "n1,n2", "--sudo", "--privilege-timeout", "5s"},
		{"--prompt", "--nodes", "n1,n2", "--sudo", "--privilege-timeout", "5s"},
		{"--stdin", "--nodes", "n1,n2", "--sudo", "--privilege-timeout", "5s", "--", "cat"},
	} {
		if code := cmdssh.RunExec(context.Background(), rt, args); code != clikit.ExitUsage {
			t.Fatalf("args=%v 期望 ExitUsage，实际=%d", args, code)
		}
	}
	if cr.reads != 0 || calls != 0 {
		t.Fatalf("前置校验失败不得读取 stdin 或初始化引擎: reads=%d calls=%d", cr.reads, calls)
	}
}

func assertUpfrontValidationLaunchProfileEnvAndMaxOutput(t *testing.T) {
	t.Helper()
	badCases := [][]string{
		{"--edit", "--interpreter", "sh", "--login", "login", "web-01"},
		{"--edit", "--dialect", "powershell", "--interpreter", "bash", "web-01"},
		{"--edit", "--dialect", "posix", "--interpreter", "cmd", "web-01"},
		{"--edit", "--interpreter", "cmd", "web-01"},
		{"--edit", "--interpreter", "server", "web-01"},
		{"--edit", "--dialect", "raw", "web-01"},
		{"--edit", "--dialect", "powershell", "--login", "login", "web-01"},
		{"--edit", "--dialect", "cmd", "--login", "login", "web-01"},
		{"--edit", "--env", "123=bad", "web-01"},
		{"--edit", "--max-output-bytes", "0", "web-01"},
		{"--edit", "web-01", "--", "bad\x07arg"},
		{"--edit", "web-01", "--", strings.Repeat("a", (64<<10)+1)},
		{"--prompt", "--interpreter", "sh", "--login", "login", "web-01"},
		{"--prompt", "--dialect", "powershell", "--interpreter", "bash", "web-01"},
		{"--prompt", "--interpreter", "cmd", "web-01"},
		{"--prompt", "--dialect", "raw", "web-01"},
		{"--prompt", "--env", "123=bad", "web-01"},
		{"--prompt", "--max-output-bytes", "0", "web-01"},
		{"--prompt", "web-01", "--", "bad\x07arg"},
		{"--prompt", "web-01", "--", strings.Repeat("a", (64<<10)+1)},
		{"--shell", "/tmp/should-not-be-read.sh", "web-01", "--", "bad\x07arg"},
		{"--repl", "--interpreter", "sh", "--login", "login", "web-01"},
		{"--repl", "--dialect", "powershell", "--interpreter", "bash", "web-01"},
		{"--repl", "--dialect", "raw", "--interpreter", "pwsh", "web-01"},
		{"--repl", "--dialect", "raw", "--workdir", "/tmp", "web-01"},
		{"--repl", "--dialect", "raw", "--env", "K=V", "web-01"},
		{"--repl", "--interpreter", "server", "--workdir", "/tmp", "web-01"},
		{"--repl", "--interpreter", "server", "--env", "K=V", "web-01"},
		{"--repl", "--dialect", "posix", "--interpreter", "cmd", "web-01"},
		{"--repl", "--interpreter", "cmd", "--env", "K=a&b", "win-01"},
		{"--repl", "--dialect", "cmd", "--login", "login", "web-01"},
		{"--repl", "--env", "123=bad", "web-01"},
		{"--repl", "--max-output-bytes", "0", "web-01"},
	}
	for _, args := range badCases {
		var calls int
		rt, _, stderr := newModesRuntime(&recordedSSHStub{}, strings.NewReader("echo hi\n"), true, &calls)
		rt.Hooks.EditExecScript = func(context.Context, clikit.ExecEditRequest) ([]byte, error) {
			t.Fatalf("args=%v 不得拉起编辑器", args)
			return nil, nil
		}
		rt.Hooks.ReadExecPrompt = func(context.Context, clikit.ExecPromptRequest) (string, bool, error) {
			t.Fatalf("args=%v 不得拉起 --prompt", args)
			return "", false, nil
		}
		rt.Hooks.RunExecREPL = func(context.Context, clikit.ExecREPLRequest) error {
			t.Fatalf("args=%v 不得启动 --repl", args)
			return nil
		}
		rt.Hooks.ReadOperatorFile = func(context.Context, pathalg.LocalSourcePath, pathalg.SymlinkPolicy, int64) ([]byte, error) {
			t.Fatalf("args=%v 不得读取本地脚本文件", args)
			return nil, nil
		}
		if code := cmdssh.RunExec(context.Background(), rt, args); code != clikit.ExitUsage || calls != 0 {
			t.Fatalf("args=%v 期望前置 ExitUsage 且不建连: code=%d calls=%d stderr=%q", args, code, calls, stderr.String())
		}
	}

	// Verify valid cross-OS combinations still succeed (POSIX outer + pwsh interpreter; REPL + cmd).
	stub := &recordedSSHStub{}
	rtValid, _, errValid := newModesRuntime(stub, strings.NewReader("ver\n:quit\n"), false, nil)
	rtValid.Hooks.EditExecScript = func(context.Context, clikit.ExecEditRequest) ([]byte, error) {
		return []byte("Write-Output ok\n" + execrepl.ScissorsLine + "\n"), nil
	}
	if code := cmdssh.RunExec(context.Background(), rtValid, []string{"--edit", "--dialect", "posix", "--interpreter", "pwsh", "linux-pwsh"}); code != clikit.ExitOK {
		t.Fatalf("合法 --edit --dialect posix --interpreter pwsh 不应失败: code=%d stderr=%q", code, errValid.String())
	}
	if code := cmdssh.RunExec(context.Background(), rtValid, []string{"--repl", "--interpreter", "cmd", "win-01"}); code != clikit.ExitOK {
		t.Fatalf("合法 --repl --interpreter cmd 不应失败: code=%d stderr=%q", code, errValid.String())
	}
	assertValidREPLPreLaunchProfiles(t)
}

func assertValidREPLPreLaunchProfiles(t *testing.T) {
	t.Helper()
	for _, tc := range []struct {
		name  string
		args  []string
		input string
	}{
		{"dialect_raw", []string{"--repl", "--dialect", "raw", "net-01"}, "show version\n:quit\n"},
		{"interp_server", []string{"--repl", "--interpreter", "server", "web-01"}, "uptime\n:quit\n"},
		{"posix_server_workdir_env", []string{"--repl", "--dialect", "posix", "--interpreter", "server", "--workdir", "/tmp", "--env", "K=V", "web-01"}, "pwd\n:quit\n"},
		{"cmd_dialect_amp_env_pwsh_script", []string{"--repl", "--dialect", "cmd", "--env", "K=a&b", "win-01"}, ":script\n#!/usr/bin/env pwsh\nWrite-Output $env:K\n"},
	} {
		stub := &recordedSSHStub{}
		rt, _, stderr := newModesRuntime(stub, strings.NewReader(tc.input), false, nil)
		if code := cmdssh.RunExec(context.Background(), rt, tc.args); code != clikit.ExitOK {
			t.Fatalf("合法 %s 不应失败: code=%d stderr=%q", tc.name, code, stderr.String())
		}
		if len(stub.execReqs) != 1 {
			t.Fatalf("合法 %s 期望执行 1 次提交，实际=%d", tc.name, len(stub.execReqs))
		}
	}
}

func TestRunExec_EditPostScissorsLimitAndJSONErrorEnvelopes(t *testing.T) {
	defer goleak.VerifyNone(t)

	// 1 MiB user script + scissors footer succeeds because limit is enforced AFTER stripping scissors.
	const maxScript = 1 << 20
	exactScript := strings.Repeat("a", maxScript-1) + "\n"
	stubOK := &recordedSSHStub{}
	rtExact, _, errExact := newModesRuntime(stubOK, strings.NewReader(""), true, nil)
	rtExact.Hooks.EditExecScript = func(_ context.Context, req clikit.ExecEditRequest) ([]byte, error) {
		footer := strings.TrimPrefix(req.Template, "\n")
		return []byte(exactScript + footer), nil
	}
	if code := cmdssh.RunExec(context.Background(), rtExact, []string{"--edit", "web-01"}); code != clikit.ExitOK {
		t.Fatalf("恰好 1 MiB 脚本 + 裁剪线尾注应放行: code=%d stderr=%q", code, errExact.String())
	}
	if cp, ok := stubOK.execReqs[0].CommandPlan.Get(); !ok || len(cp.Command()) != maxScript {
		t.Fatalf("1 MiB 脚本正文长度失配: ok=%v len=%d", ok, len(cp.Command()))
	}

	// 1 MiB + 1 byte post-scissors fails closed with limit_exceeded.
	oversizeScript := strings.Repeat("b", maxScript+1)
	var calls int
	rtOver, outOver, _ := newModesRuntime(&recordedSSHStub{}, strings.NewReader(""), true, &calls)
	rtOver.Hooks.EditExecScript = func(_ context.Context, req clikit.ExecEditRequest) ([]byte, error) {
		return []byte(oversizeScript + "\n" + req.Template), nil
	}
	if code := cmdssh.RunExec(context.Background(), rtOver, []string{"--edit", "--json", "web-01"}); code != clikit.ExitGeneral || calls != 0 {
		t.Fatalf("1 MiB + 1B 脚本应失败关闭且不建连: code=%d calls=%d", code, calls)
	}
	assertJSONErrorCode(t, "edit_oversize_json", outOver.Bytes(), "limit_exceeded")

	assertEditAndPromptJSONErrorMatrix(t)
}

func assertEditAndPromptJSONErrorMatrix(t *testing.T) {
	t.Helper()
	editCases := []struct {
		name      string
		hook      clikit.ExecScriptEditor
		wantExit  int
		wantError string
	}{
		{
			name: "edit_non_tty",
			hook: func(context.Context, clikit.ExecEditRequest) ([]byte, error) {
				return nil, domi18n.WrapSentinel(engine.ErrInteractionUnavailable, engine.ErrNotFound)
			},
			wantExit:  clikit.ExitUsage,
			wantError: "interaction_unavailable",
		},
		{
			name:      "edit_empty_canceled",
			hook:      func(_ context.Context, req clikit.ExecEditRequest) ([]byte, error) { return []byte(req.Template), nil },
			wantExit:  sshfmt.ExitInterrupted,
			wantError: "interaction_canceled",
		},
		{
			name: "edit_deleted_temp_file_canceled",
			hook: func(context.Context, clikit.ExecEditRequest) ([]byte, error) {
				return nil, domi18n.WrapSentinel(engine.ErrInteractionCanceled, engine.ErrNotFound)
			},
			wantExit:  sshfmt.ExitInterrupted,
			wantError: "interaction_canceled",
		},
		{
			name:      "edit_nil_hook",
			hook:      nil,
			wantExit:  clikit.ExitGeneral,
			wantError: "not_configured",
		},
	}
	for _, tc := range editCases {
		t.Run(tc.name, func(t *testing.T) {
			var calls int
			rt, stdout, _ := newModesRuntime(&recordedSSHStub{}, strings.NewReader(""), true, &calls)
			rt.Hooks.EditExecScript = tc.hook
			if code := cmdssh.RunExec(context.Background(), rt, []string{"--edit", "--json", "web-01"}); code != tc.wantExit || calls != 0 {
				t.Fatalf("%s: code=%d want=%d calls=%d out=%q", tc.name, code, tc.wantExit, calls, stdout.String())
			}
			assertJSONErrorCode(t, tc.name, stdout.Bytes(), tc.wantError)
		})
	}

	promptCases := []struct {
		name      string
		stdin     string
		stdinTTY  bool
		hook      clikit.ExecPromptReader
		wantExit  int
		wantError string
	}{
		{
			name:      "prompt_non_tty",
			stdin:     "echo hi\n",
			stdinTTY:  false,
			wantExit:  clikit.ExitUsage,
			wantError: "interaction_unavailable",
		},
		{
			name:      "prompt_canceled",
			stdinTTY:  true,
			hook:      func(context.Context, clikit.ExecPromptRequest) (string, bool, error) { return "", true, nil },
			wantExit:  sshfmt.ExitInterrupted,
			wantError: "interaction_canceled",
		},
		{
			name:      "prompt_empty",
			stdin:     "   \n",
			stdinTTY:  true,
			wantExit:  clikit.ExitUsage,
			wantError: "usage_error",
		},
		{
			name:      "prompt_oversize",
			stdin:     strings.Repeat("z", (1<<20)+16) + "\n",
			stdinTTY:  true,
			wantExit:  clikit.ExitGeneral,
			wantError: "limit_exceeded",
		},
	}
	for _, tc := range promptCases {
		t.Run(tc.name, func(t *testing.T) {
			var calls int
			rt, stdout, _ := newModesRuntime(&recordedSSHStub{}, strings.NewReader(tc.stdin), tc.stdinTTY, &calls)
			rt.Hooks.ReadExecPrompt = tc.hook
			if code := cmdssh.RunExec(context.Background(), rt, []string{"--prompt", "--json", "web-01"}); code != tc.wantExit || calls != 0 {
				t.Fatalf("%s: code=%d want=%d calls=%d out=%q", tc.name, code, tc.wantExit, calls, stdout.String())
			}
			assertJSONErrorCode(t, tc.name, stdout.Bytes(), tc.wantError)
		})
	}
}

func assertJSONErrorCode(t *testing.T, label string, raw []byte, wantCode string) {
	t.Helper()
	var env clikit.ErrorEnvelope
	if err := jsonv2.Unmarshal(raw, &env); err != nil || env.OK || env.ErrorCode != wantCode {
		t.Fatalf("%s JSON 信封失配: err=%v env=%+v wantCode=%q raw=%q", label, err, env, wantCode, string(raw))
	}
}

func TestRunExec_REPLSingleNonZeroExitSignalAndCapabilityGuards(t *testing.T) {
	defer goleak.VerifyNone(t)

	cat, err := i18n.LoadCatalog()
	if err != nil {
		t.Fatalf("LoadCatalog: %v", err)
	}

	assertREPLSingleExitCodeAndNoSignalDoublePrint(t, cat)
	assertREPLUpfrontCapabilitiesHookAndMessages(t, cat)
}

func assertREPLSingleExitCodeAndNoSignalDoublePrint(t *testing.T, cat *i18n.Catalog) {
	t.Helper()

	// Piped non-TTY single REPL: non-zero exit code prints FAIL status and propagates exit code.
	stubExit7 := &recordedSSHStub{
		execFn: func(_ context.Context, _ engine.ExecRequest) (execution.ExecutionOutcome, error) {
			return execution.NewOutcomeCompleted(execution.NewExitCode(7), false)
		},
	}
	rtFail, _, errFail := newModesRuntime(stubExit7, strings.NewReader("false\n"), false, nil)
	rtFail.Catalog = cat
	rtFail.Localizer = cat.For(domi18n.LocaleEn)
	if code := cmdssh.RunExec(context.Background(), rtFail, []string{"--repl", "web-01"}); code != 7 {
		t.Fatalf("非 TTY 单目标 REPL 非零退出应透传 7，实际=%d stderr=%q", code, errFail.String())
	}
	if !strings.Contains(errFail.String(), "FAIL exit=7") {
		t.Fatalf("单目标 REPL 非零退出缺少 stderr 状态行: %q", errFail.String())
	}

	// Signal-killed remote process: emits signal diagnostic once without duplicating FAIL exit=.
	stubSig := &recordedSSHStub{
		execFn: func(_ context.Context, _ engine.ExecRequest) (execution.ExecutionOutcome, error) {
			sig, sErr := execution.NewExitSignal("KILL", false, "")
			if sErr != nil {
				return nil, sErr
			}
			return execution.NewOutcomeCompleted(sig, false)
		},
	}
	rtSig, _, errSig := newModesRuntime(stubSig, strings.NewReader("kill -9 $$\n"), false, nil)
	rtSig.Catalog = cat
	rtSig.Localizer = cat.For(domi18n.LocaleEn)
	if code := cmdssh.RunExec(context.Background(), rtSig, []string{"--repl", "web-01"}); code != 137 {
		t.Fatalf("非 TTY 单目标 REPL 信号终止应透传 137，实际=%d stderr=%q", code, errSig.String())
	}
	if !strings.Contains(errSig.String(), "KILL") || strings.Contains(errSig.String(), "FAIL exit=") {
		t.Fatalf("信号终止应仅输出信号诊断不得重复输出 FAIL exit=: %q", errSig.String())
	}

	// Interactive TTY REPL: failed remote command emits localized status, stays alive, and exits 0 on clean quit.
	rtTTY, _, errTTY := newModesRuntime(stubExit7, strings.NewReader(""), true, nil)
	rtTTY.Catalog = cat
	rtTTY.Localizer = cat.For(domi18n.LocaleZh)
	rtTTY.Hooks.RunExecREPL = func(ctx context.Context, req clikit.ExecREPLRequest) error {
		return req.Execute(ctx, execrepl.Submission{Kind: execrepl.SubmitCommand, Text: "false"})
	}
	if code := cmdssh.RunExec(context.Background(), rtTTY, []string{"--repl", "web-01"}); code != clikit.ExitOK {
		t.Fatalf("交互式 TTY REPL 正常退出应返回 ExitOK，实际=%d stderr=%q", code, errTTY.String())
	}
	if !strings.Contains(errTTY.String(), "失败 exit=7") {
		t.Fatalf("交互式 TTY REPL 缺少中文失败状态行: %q", errTTY.String())
	}
}

func assertREPLUpfrontCapabilitiesHookAndMessages(t *testing.T, cat *i18n.Catalog) {
	t.Helper()

	// Nil RunExecREPL with TTY stdin fails closed before EngineFactory.
	var factoryCalls int
	rtNoHook, _, errNoHook := newModesRuntime(&recordedSSHStub{}, strings.NewReader(""), true, &factoryCalls)
	if code := cmdssh.RunExec(context.Background(), rtNoHook, []string{"--repl", "web-01"}); code != clikit.ExitGeneral || factoryCalls != 0 {
		t.Fatalf("TTY nil RunExecREPL 应在建连前失败: code=%d calls=%d stderr=%q", code, factoryCalls, errNoHook.String())
	}
	if !strings.Contains(errNoHook.String(), "RunExecREPL") {
		t.Fatalf("TTY nil RunExecREPL 报错缺少钩子名: %q", errNoHook.String())
	}

	// Missing engine capabilities fail upfront before invoking RunExecREPL.
	for _, tc := range []struct {
		name     string
		args     []string
		wantCode int
		wantCap  string
	}{
		{"missing_session_single", []string{"--repl", "web-01"}, clikit.ExitSSHError, "SSHExecClient"},
		{"missing_automation_batch", []string{"--repl", "--nodes", "n1,n2"}, clikit.ExitGeneral, "AutomationClient"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			rt := &clikit.Runtime{
				Stdin:           strings.NewReader("uname\n"),
				Stdout:          &stdout,
				Stderr:          &stderr,
				ShutdownTimeout: time.Second,
				Hooks: clikit.SubEntryHooks{
					StdinIsTTY: func() bool { return true },
					RunExecREPL: func(context.Context, clikit.ExecREPLRequest) error {
						t.Fatalf("%s 缺少能力接口时不得进入 RunExecREPL", tc.name)
						return nil
					},
				},
				EngineFactory: func(context.Context, clikit.EngineInitOptions) (clikit.EngineHandle, error) {
					var h clikit.EngineHandle
					clikit.BindAll(&h, struct{}{})
					return h, nil
				},
			}
			if code := cmdssh.RunExec(context.Background(), rt, tc.args); code != tc.wantCode {
				t.Fatalf("%s code=%d want=%d stderr=%q", tc.name, code, tc.wantCode, stderr.String())
			}
			if !strings.Contains(stderr.String(), tc.wantCap) {
				t.Fatalf("%s stderr=%q missing capability %q", tc.name, stderr.String(), tc.wantCap)
			}
		})
	}

	// Verify all newly wired execrepl.Messages fields and updated :targets help text.
	var gotReq clikit.ExecREPLRequest
	rtMsg, _, _ := newModesRuntime(&recordedSSHStub{}, strings.NewReader(""), true, nil)
	rtMsg.Catalog = cat
	rtMsg.Localizer = cat.For(domi18n.LocaleZh)
	rtMsg.Hooks.RunExecREPL = func(_ context.Context, req clikit.ExecREPLRequest) error {
		gotReq = req
		return nil
	}
	if code := cmdssh.RunExec(context.Background(), rtMsg, []string{"--repl", "web-01"}); code != clikit.ExitOK {
		t.Fatalf("REPL 消息注入检查失败: code=%d", code)
	}
	m := gotReq.Messages
	if m.Bye == "" || m.BufferCanceled == "" || m.IncompleteEOF == "" || m.PromptPrivTag == "" || m.PromptContinue == "" ||
		m.FormatModeSet == nil || m.FormatInvalidMode == nil || m.FormatStreamSet == nil || m.FormatInvalidStream == nil || m.FormatPromptHeredoc == nil {
		t.Fatalf("execrepl.Messages 存在未注入字段: %+v", m)
	}
	if !strings.Contains(m.FormatModeSet("script"), "script") ||
		!strings.Contains(m.FormatInvalidMode("bogus"), "bogus") ||
		!strings.Contains(m.FormatStreamSet(true), "开启") ||
		!strings.Contains(m.FormatInvalidStream("maybe"), "maybe") ||
		!strings.Contains(m.FormatPromptHeredoc("EOF"), "EOF") {
		t.Fatalf("execrepl.Messages 格式化回调异常: modeSet=%q modeBad=%q streamSet=%q streamBad=%q heredoc=%q",
			m.FormatModeSet("script"), m.FormatInvalidMode("bogus"), m.FormatStreamSet(true), m.FormatInvalidStream("maybe"), m.FormatPromptHeredoc("EOF"))
	}
	if strings.Contains(m.Help, "执行配置") || !strings.Contains(m.Help, "显示当前执行目标") {
		t.Fatalf("REPL :help 中 :targets 文案未对齐: %q", m.Help)
	}
}

func TestRunExec_WindowsCmdHintModeAware(t *testing.T) {
	defer goleak.VerifyNone(t)

	cat, err := i18n.LoadCatalog()
	if err != nil {
		t.Fatalf("LoadCatalog: %v", err)
	}
	cmdErr := domi18n.EF(execution.ErrUnsupportedExecutionCombination, domi18n.KeyExecutionCmdScriptUnsupported)

	// 1. --edit --interpreter cmd fails upfront with mode-aware --edit hint (no --shell).
	rtEditPre, _, errEditPre := newModesRuntime(&recordedSSHStub{}, strings.NewReader(""), true, nil)
	rtEditPre.Catalog = cat
	rtEditPre.Localizer = cat.For(domi18n.LocaleEn)
	rtEditPre.Hooks.EditExecScript = func(context.Context, clikit.ExecEditRequest) ([]byte, error) {
		t.Fatal("--edit --interpreter cmd 应在编辑器前失败")
		return nil, nil
	}
	if code := cmdssh.RunExec(context.Background(), rtEditPre, []string{"--edit", "--interpreter", "cmd", "win-01"}); code != clikit.ExitUsage {
		t.Fatalf("--edit --interpreter cmd 期望 ExitUsage，实际=%d stderr=%q", code, errEditPre.String())
	}
	editHint := errEditPre.String()
	if !strings.Contains(editHint, "script mode (--edit)") ||
		!strings.Contains(editHint, "xops exec --dialect powershell --edit win-01") ||
		strings.Contains(editHint, "--shell") {
		t.Fatalf("--edit Windows cmd 提示失配: %q", editHint)
	}

	// 2. --prompt hitting a Windows cmd host at exec time emits mode-aware --prompt hint (no --shell).
	stubCmd := &recordedSSHStub{
		execFn: func(context.Context, engine.ExecRequest) (execution.ExecutionOutcome, error) {
			out, _ := execution.NewOutcomeNotStarted(execution.StartPhaseValidate, "invalid_profile", cmdErr.Error())
			return out, cmdErr
		},
	}
	rtPrompt, _, errPrompt := newModesRuntime(stubCmd, strings.NewReader("echo hi\n"), true, nil)
	rtPrompt.Catalog = cat
	rtPrompt.Localizer = cat.For(domi18n.LocaleEn)
	if code := cmdssh.RunExec(context.Background(), rtPrompt, []string{"--prompt", "win-01"}); code != clikit.ExitUsage {
		t.Fatalf("--prompt Windows cmd 期望 ExitUsage，实际=%d stderr=%q", code, errPrompt.String())
	}
	promptHint := errPrompt.String()
	if !strings.Contains(promptHint, "script mode (--prompt)") ||
		!strings.Contains(promptHint, "xops exec --dialect powershell --prompt win-01") ||
		strings.Contains(promptHint, "--shell") {
		t.Fatalf("--prompt Windows cmd 提示失配: %q", promptHint)
	}

	// 3. --shell <path> preserves --shell <path> in hint.
	hint, hCode, matched := sshfmt.FormatExecHumanHint(cat.For(domi18n.LocaleEn), "win-01", "--shell deploy.sh", false, nil, cmdErr)
	if !matched || hCode != clikit.ExitUsage || !strings.Contains(hint, "script mode (--shell)") || !strings.Contains(hint, "xops exec --dialect powershell --shell deploy.sh win-01") {
		t.Fatalf("--shell <path> Windows cmd 提示失配: matched=%v code=%d hint=%q", matched, hCode, hint)
	}

	// 4. Multi-target batch (--target win-01 --target win-02) must not emit a truncated single-target hint naming only win-01.
	rtMultiTarget, _, errMultiTarget := newModesRuntime(&recordedSSHStub{}, strings.NewReader(""), true, nil)
	rtMultiTarget.Catalog = cat
	rtMultiTarget.Localizer = cat.For(domi18n.LocaleEn)
	rtMultiTarget.Hooks.EditExecScript = func(context.Context, clikit.ExecEditRequest) ([]byte, error) {
		t.Fatal("批量 --edit --interpreter cmd 应在编辑器前失败")
		return nil, nil
	}
	if code := cmdssh.RunExec(context.Background(), rtMultiTarget, []string{"--edit", "--interpreter", "cmd", "--target", "win-01", "--target", "win-02"}); code != clikit.ExitUsage {
		t.Fatalf("批量 --target --edit --interpreter cmd 期望 ExitUsage，实际=%d stderr=%q", code, errMultiTarget.String())
	}
	if strings.Contains(errMultiTarget.String(), "xops exec --dialect powershell --edit win-01") {
		t.Fatalf("多 --target 批量模式不得输出仅含首个目标的单机提示: %q", errMultiTarget.String())
	}
}

func TestRunExec_LoginModeScriptAndREPLInference(t *testing.T) {
	defer goleak.VerifyNone(t)

	assertLoginModeScriptModesInferBash(t)
	assertLoginModeREPLSingleHeredocAndArgv(t)
	assertLoginModeExplicitShebangAndSHRejection(t)
}

func assertLoginModeScriptModesInferBash(t *testing.T) {
	t.Helper()
	for _, tc := range []struct {
		name     string
		args     []string
		wantOv   bool
		useEdit  bool
		useShell bool
	}{
		{"edit_login", []string{"--edit", "--login", "login", "web-01"}, false, true, false},
		{"edit_posix_login", []string{"--edit", "--dialect", "posix", "--login", "login", "web-01"}, true, true, false},
		{"prompt_login", []string{"--prompt", "--login", "login", "web-01"}, false, false, false},
		{"prompt_posix_login", []string{"--prompt", "--dialect", "posix", "--login", "login", "web-01"}, true, false, false},
		{"shell_login", []string{"--shell", "/scripts/noshebang.sh", "--login", "login", "web-01"}, false, false, true},
		{"shell_posix_login", []string{"--shell", "/scripts/noshebang.sh", "--dialect", "posix", "--login", "login", "web-01"}, true, false, true},
	} {
		stub := &recordedSSHStub{}
		rt, _, stderr := newModesRuntime(stub, strings.NewReader("echo hi\n"), true, nil)
		if tc.useEdit {
			rt.Hooks.EditExecScript = func(context.Context, clikit.ExecEditRequest) ([]byte, error) {
				return []byte("echo hi\n" + execrepl.ScissorsLine + "\n"), nil
			}
		}
		if tc.useShell {
			rt.Hooks.ReadOperatorFile = func(context.Context, pathalg.LocalSourcePath, pathalg.SymlinkPolicy, int64) ([]byte, error) {
				return []byte("echo hi\n"), nil
			}
		}
		if code := cmdssh.RunExec(context.Background(), rt, tc.args); code != clikit.ExitOK {
			t.Fatalf("%s 失败: code=%d stderr=%q", tc.name, code, stderr.String())
		}
		cp, ok := stub.execReqs[0].CommandPlan.Get()
		if !ok || cp.Kind() != execution.PlanKindScript || cp.Profile().Interpreter() != execution.InterpreterBash || cp.Profile().LoginMode() != execution.LoginModeLogin {
			t.Fatalf("%s 应默认推断 bash + login: ok=%v kind=%v prof=%+v", tc.name, ok, cp.Kind(), cp.Profile())
		}
		if stub.execReqs[0].ExecutionOverride.IsSome() != tc.wantOv {
			t.Fatalf("%s ExecutionOverride.IsSome=%v want=%v", tc.name, stub.execReqs[0].ExecutionOverride.IsSome(), tc.wantOv)
		}
	}
}

func assertLoginModeREPLSingleHeredocAndArgv(t *testing.T) {
	t.Helper()
	session := strings.Join([]string{
		"echo $PATH",
		"cat <<'EOF'",
		"hello login",
		"EOF",
		":argv env",
		":quit",
		"",
	}, "\n")
	for _, tc := range []struct {
		name   string
		args   []string
		wantOv bool
	}{
		{"repl_login", []string{"--repl", "--login", "login", "web-01"}, false},
		{"repl_posix_login", []string{"--repl", "--dialect", "posix", "--login", "login", "web-01"}, true},
	} {
		stub := &recordedSSHStub{}
		rt, _, stderr := newModesRuntime(stub, strings.NewReader(session), false, nil)
		if code := cmdssh.RunExec(context.Background(), rt, tc.args); code != clikit.ExitOK {
			t.Fatalf("%s 混合提交失败: code=%d stderr=%q", tc.name, code, stderr.String())
		}
		if len(stub.execReqs) != 3 {
			t.Fatalf("%s 期望 3 次提交，实际=%d", tc.name, len(stub.execReqs))
		}
		wantKinds := []execution.PlanKind{execution.PlanKindCommand, execution.PlanKindScript, execution.PlanKindCommand}
		for i, wantKind := range wantKinds {
			cp, ok := stub.execReqs[i].CommandPlan.Get()
			if !ok || cp.Kind() != wantKind ||
				cp.Profile().Dialect() != execution.DialectPOSIX ||
				cp.Profile().Interpreter() != execution.InterpreterBash ||
				cp.Profile().LoginMode() != execution.LoginModeLogin {
				t.Fatalf("%s 第 %d 次提交失配: ok=%v kind=%v wantKind=%v prof=%+v", tc.name, i, ok, cp.Kind(), wantKind, cp.Profile())
			}
			if wantKind == execution.PlanKindScript && stub.execReqs[i].ExecutionOverride.IsSome() != tc.wantOv {
				t.Fatalf("%s 第 %d 次脚本提交 ExecutionOverride.IsSome=%v want=%v", tc.name, i, stub.execReqs[i].ExecutionOverride.IsSome(), tc.wantOv)
			}
			if wantKind == execution.PlanKindCommand && !stub.execReqs[i].ExecutionOverride.IsSome() {
				t.Fatalf("%s 第 %d 次命令提交 ExecutionOverride 应为 Some", tc.name, i)
			}
		}
	}

	for _, tc := range []struct {
		name string
		args []string
	}{
		{"argv_login", []string{"--argv", "--login", "login", "web-01", "--", "env", "-0"}},
		{"argv_posix_login", []string{"--argv", "--dialect", "posix", "--login", "login", "web-01", "--", "env", "-0"}},
	} {
		stub := &recordedSSHStub{}
		rt, _, stderr := newModesRuntime(stub, strings.NewReader(""), false, nil)
		if code := cmdssh.RunExec(context.Background(), rt, tc.args); code != clikit.ExitOK {
			t.Fatalf("%s 失败: code=%d stderr=%q", tc.name, code, stderr.String())
		}
		cp, ok := stub.execReqs[0].CommandPlan.Get()
		if !ok || cp.Kind() != execution.PlanKindCommand || !slices.Equal(cp.Argv(), []string{"env", "-0"}) ||
			cp.Profile().Dialect() != execution.DialectPOSIX || cp.Profile().Interpreter() != execution.InterpreterBash || cp.Profile().LoginMode() != execution.LoginModeLogin ||
			!stub.execReqs[0].ExecutionOverride.IsSome() {
			t.Fatalf("%s CommandPlan/Profile 失配: ok=%v kind=%v argv=%q prof=%+v ov=%v",
				tc.name, ok, cp.Kind(), cp.Argv(), cp.Profile(), stub.execReqs[0].ExecutionOverride.IsSome())
		}
	}
}

func assertLoginModeExplicitShebangAndSHRejection(t *testing.T) {
	t.Helper()
	// Explicit zsh shebang overrides the bash default under --login login.
	stubZsh := &recordedSSHStub{}
	rtZsh, _, errZsh := newModesRuntime(stubZsh, strings.NewReader(""), true, nil)
	rtZsh.Hooks.EditExecScript = func(context.Context, clikit.ExecEditRequest) ([]byte, error) {
		return []byte("#!/usr/bin/env zsh\necho hi\n" + execrepl.ScissorsLine + "\n"), nil
	}
	if code := cmdssh.RunExec(context.Background(), rtZsh, []string{"--edit", "--login", "login", "web-01"}); code != clikit.ExitOK {
		t.Fatalf("显式 zsh shebang + --login login 不应失败: code=%d stderr=%q", code, errZsh.String())
	}
	if cp, ok := stubZsh.execReqs[0].CommandPlan.Get(); !ok || cp.Profile().Interpreter() != execution.InterpreterZsh || cp.Profile().LoginMode() != execution.LoginModeLogin {
		t.Fatalf("显式 zsh shebang 失配: ok=%v prof=%+v", ok, cp.Profile())
	}

	// Explicit #!/bin/sh shebang with --login login remains rejected.
	var calls int
	rtSHShebang, _, _ := newModesRuntime(&recordedSSHStub{}, strings.NewReader(""), true, &calls)
	rtSHShebang.Hooks.EditExecScript = func(context.Context, clikit.ExecEditRequest) ([]byte, error) {
		return []byte("#!/bin/sh\necho hi\n" + execrepl.ScissorsLine + "\n"), nil
	}
	if code := cmdssh.RunExec(context.Background(), rtSHShebang, []string{"--edit", "--login", "login", "web-01"}); code != clikit.ExitUsage || calls != 0 {
		t.Fatalf("显式 #!/bin/sh + --login login 必须返回 ExitUsage 且不建连: code=%d calls=%d", code, calls)
	}

	// Explicit --interpreter sh --login login stays rejected upfront before reading script file.
	rtShellBad, _, _ := newModesRuntime(&recordedSSHStub{}, strings.NewReader(""), true, &calls)
	rtShellBad.Hooks.ReadOperatorFile = func(context.Context, pathalg.LocalSourcePath, pathalg.SymlinkPolicy, int64) ([]byte, error) {
		t.Fatal("--shell --interpreter sh --login login 不得读取脚本文件")
		return nil, nil
	}
	if code := cmdssh.RunExec(context.Background(), rtShellBad, []string{"--shell", "/scripts/a.sh", "--interpreter", "sh", "--login", "login", "web-01"}); code != clikit.ExitUsage || calls != 0 {
		t.Fatalf("--shell --interpreter sh --login login 应前置失败: code=%d calls=%d", code, calls)
	}
}

type manualDeadlineCtx struct {
	doneCh chan struct{}
	once   sync.Once
	errVal atomic.Pointer[error]
}

func newManualDeadlineCtx() *manualDeadlineCtx {
	return &manualDeadlineCtx{doneCh: make(chan struct{})}
}

func (c *manualDeadlineCtx) expire() {
	c.once.Do(func() {
		err := context.DeadlineExceeded
		c.errVal.Store(&err)
		close(c.doneCh)
	})
}

func (*manualDeadlineCtx) Deadline() (time.Time, bool) { return time.Time{}, false }
func (c *manualDeadlineCtx) Done() <-chan struct{}     { return c.doneCh }
func (*manualDeadlineCtx) Value(any) any               { return nil }
func (c *manualDeadlineCtx) Err() error {
	if p := c.errVal.Load(); p != nil {
		return *p
	}
	return nil
}

func emitREPLDiagBurst(t *testing.T, sink engine.DiagnosticSink, tag string, count int) {
	t.Helper()
	if sink == nil {
		t.Fatal("启用 -v 时必须注入非 nil DiagnosticSink")
	}
	for i := range count {
		ev, err := engine.NewDiagnosticEvent(engine.DiagnosticEventSpec{
			Level:   1,
			Scope:   "repl",
			Message: tag + "-" + strconv.Itoa(i),
		})
		if err != nil {
			t.Fatalf("NewDiagnosticEvent: %v", err)
		}
		sink.Emit(context.Background(), ev)
	}
}

func TestRunExec_REPLVerboseFlushesDiagnosticsBeforeStatusAndReturn(t *testing.T) {
	defer goleak.VerifyNone(t)

	cat, err := i18n.LoadCatalog()
	if err != nil {
		t.Fatalf("LoadCatalog: %v", err)
	}

	t.Run("single_flushes_before_fail_status_and_return", func(t *testing.T) {
		var sink engine.DiagnosticSink
		var stdout, stderr bytes.Buffer
		stub := &recordedSSHStub{
			execFn: func(_ context.Context, _ engine.ExecRequest) (execution.ExecutionOutcome, error) {
				emitREPLDiagBurst(t, sink, "single-diag", 12)
				return execution.NewOutcomeCompleted(execution.NewExitCode(7), false)
			},
		}
		var snapshotAfterExec string
		rt := &clikit.Runtime{
			Stdin:           strings.NewReader(""),
			Stdout:          &stdout,
			Stderr:          &stderr,
			ShutdownTimeout: time.Second,
			Catalog:         cat,
			Localizer:       cat.For(domi18n.LocaleEn),
			Hooks: clikit.SubEntryHooks{
				StdinIsTTY: func() bool { return true },
				RunExecREPL: func(ctx context.Context, req clikit.ExecREPLRequest) error {
					if execErr := req.Execute(ctx, execrepl.Submission{Kind: execrepl.SubmitCommand, Text: "false"}); execErr != nil {
						return execErr
					}
					snapshotAfterExec = stderr.String()
					return nil
				},
			},
			EngineFactory: func(_ context.Context, opts clikit.EngineInitOptions) (clikit.EngineHandle, error) {
				sink = opts.DiagnosticSink
				return sshHandle(stub), nil
			},
		}
		if code := cmdssh.RunExec(context.Background(), rt, []string{"--repl", "-v", "web-01"}); code != clikit.ExitOK {
			t.Fatalf("单目标 --repl -v 失败: code=%d stderr=%q", code, stderr.String())
		}
		lastDiagIdx := strings.Index(snapshotAfterExec, "single-diag-11")
		failIdx := strings.Index(snapshotAfterExec, "FAIL exit=7")
		if lastDiagIdx < 0 || failIdx < 0 || lastDiagIdx >= failIdx {
			t.Fatalf("所有排队诊断必须在 Execute 返回及 FAIL exit=7 之前落盘: snapshot=%q", snapshotAfterExec)
		}
	})

	t.Run("batch_flushes_before_execute_returns", func(t *testing.T) {
		var sink engine.DiagnosticSink
		var stdout, stderr bytes.Buffer
		stub := &recordedSSHStub{
			sshStub: sshStub{
				batchExecFn: func(_ context.Context, _ engine.BatchExecRequest) (rep engine.BatchExecReport, err error) {
					emitREPLDiagBurst(t, sink, "batch-diag", 12)
					return rep, nil
				},
			},
		}
		var snapshotAfterExec string
		rt := &clikit.Runtime{
			Stdin:           strings.NewReader(""),
			Stdout:          &stdout,
			Stderr:          &stderr,
			ShutdownTimeout: time.Second,
			Catalog:         cat,
			Localizer:       cat.For(domi18n.LocaleEn),
			Hooks: clikit.SubEntryHooks{
				StdinIsTTY: func() bool { return true },
				RunExecREPL: func(ctx context.Context, req clikit.ExecREPLRequest) error {
					if execErr := req.Execute(ctx, execrepl.Submission{Kind: execrepl.SubmitCommand, Text: "uptime"}); execErr != nil {
						return execErr
					}
					snapshotAfterExec = stderr.String()
					return nil
				},
			},
			EngineFactory: func(_ context.Context, opts clikit.EngineInitOptions) (clikit.EngineHandle, error) {
				sink = opts.DiagnosticSink
				return sshHandle(stub), nil
			},
		}
		if code := cmdssh.RunExec(context.Background(), rt, []string{"--repl", "-v", "--nodes", "n1,n2"}); code != clikit.ExitOK {
			t.Fatalf("批量 --repl -v 失败: code=%d stderr=%q", code, stderr.String())
		}
		if !strings.Contains(snapshotAfterExec, "batch-diag-11") {
			t.Fatalf("批量排队诊断必须在 Execute 返回 REPL 前全部落盘: snapshot=%q", snapshotAfterExec)
		}
	})
}

func TestRunExec_REPLDeadlineExceededNotDuplicated(t *testing.T) {
	defer goleak.VerifyNone(t)

	for _, tc := range []struct {
		name    string
		args    []string
		isBatch bool
		useHook bool
	}{
		{"single_non_tty_fallback", []string{"--repl", "web-01"}, false, false},
		{"batch_non_tty_fallback", []string{"--repl", "--nodes", "n1,n2"}, true, false},
		{"single_custom_hook", []string{"--repl", "web-01"}, false, true},
		{"batch_custom_hook", []string{"--repl", "--nodes", "n1,n2"}, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dlCtx := newManualDeadlineCtx()
			stub := &recordedSSHStub{
				execFn: func(_ context.Context, _ engine.ExecRequest) (execution.ExecutionOutcome, error) {
					dlCtx.expire()
					return nil, context.DeadlineExceeded
				},
				sshStub: sshStub{
					batchExecFn: func(_ context.Context, _ engine.BatchExecRequest) (rep engine.BatchExecReport, err error) {
						dlCtx.expire()
						return rep, context.DeadlineExceeded
					},
				},
			}
			rt, _, stderr := newModesRuntime(stub, strings.NewReader("first\nsecond\n"), tc.useHook, nil)
			if tc.useHook {
				rt.Hooks.RunExecREPL = func(ctx context.Context, req clikit.ExecREPLRequest) error {
					return req.Execute(ctx, execrepl.Submission{Kind: execrepl.SubmitCommand, Text: "first"})
				}
			}
			if code := cmdssh.RunExec(dlCtx, rt, tc.args); code != clikit.ExitGeneral {
				t.Fatalf("%s: 期望 ExitGeneral，实际=%d stderr=%q", tc.name, code, stderr.String())
			}
			errLines := strings.Split(strings.TrimSpace(stderr.String()), "\n")
			if len(errLines) != 1 || !strings.Contains(errLines[0], "deadline exceeded") {
				t.Fatalf("%s: 外层 context.DeadlineExceeded 仅应打印一次，实际=%q", tc.name, stderr.String())
			}
			gotCalls := len(stub.execReqs)
			if tc.isBatch {
				gotCalls = len(stub.batchReqs)
			}
			if gotCalls != 1 {
				t.Fatalf("%s: 超时后不得继续执行后续命令, calls=%d", tc.name, gotCalls)
			}
		})
	}

	// If outer ctx expires after a clean (runErr == nil) command, finishExecREPLRun must still report it once.
	dlAfterOK := newManualDeadlineCtx()
	stubOK := &recordedSSHStub{
		execFn: func(_ context.Context, _ engine.ExecRequest) (execution.ExecutionOutcome, error) {
			dlAfterOK.expire()
			return execution.NewOutcomeCompleted(execution.NewExitCode(0), false)
		},
	}
	rtAfterOK, _, errAfterOK := newModesRuntime(stubOK, strings.NewReader("ok\nsecond\n"), false, nil)
	if code := cmdssh.RunExec(dlAfterOK, rtAfterOK, []string{"--repl", "web-01"}); code != clikit.ExitGeneral {
		t.Fatalf("成功后外层超时应返回 ExitGeneral，实际=%d stderr=%q", code, errAfterOK.String())
	}
	linesAfterOK := strings.Split(strings.TrimSpace(errAfterOK.String()), "\n")
	if len(linesAfterOK) != 1 || !strings.Contains(linesAfterOK[0], "deadline exceeded") {
		t.Fatalf("成功后外层超时应打印一次超时错误，实际=%q", errAfterOK.String())
	}
}
