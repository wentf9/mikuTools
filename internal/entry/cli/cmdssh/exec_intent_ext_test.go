package cmdssh_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"go.uber.org/goleak"

	"github.com/wentf9/xops-cli/core/domain/execution"
	"github.com/wentf9/xops-cli/core/domain/inventory"
	"github.com/wentf9/xops-cli/internal/entry/cli/clikit"
	"github.com/wentf9/xops-cli/internal/entry/cli/cmdssh"
)

func TestRunExec_WorkDirAndEnvWithoutDialectUsesCommandIntent(t *testing.T) {
	defer goleak.VerifyNone(t)

	stub1 := &p3SSHStub{}
	rt1, _, err1 := newP3Runtime(stub1, "", true, nil)
	if code := cmdssh.RunExec(context.Background(), rt1, []string{"--workdir", "/srv/app", "--env", "APP_ENV=prod", "node1", "--", "pwd"}); code != clikit.ExitOK {
		t.Fatalf("单机 --workdir/--env 失败: code=%d stderr=%q", code, err1.String())
	}
	in1, ok1 := stub1.lastExecReq.CommandIntent.Get()
	if !ok1 || stub1.lastExecReq.CommandPlan.IsSome() || in1.Command() != "pwd" || in1.Env()["APP_ENV"] != "prod" {
		t.Fatalf("单机应透传 CommandIntent 而非提前绑定 CommandPlan: ok=%v plan=%v intent=%+v", ok1, stub1.lastExecReq.CommandPlan, in1)
	}

	stub2 := &p3SSHStub{}
	rt2, _, err2 := newP3Runtime(stub2, "", true, nil)
	if code := cmdssh.RunExec(context.Background(), rt2, []string{"--sudo", "--workdir", "/srv/app", "--env", "APP_ENV=prod", "node1", "--", "id"}); code != clikit.ExitOK {
		t.Fatalf("单机 --sudo --workdir/--env 失败: code=%d stderr=%q", code, err2.String())
	}
	pol2, okPol := stub2.lastPrivReq.Policy.Get()
	in2, okIn2 := stub2.lastPrivReq.CommandIntent.Get()
	if !okPol || pol2.Method() != inventory.PrivilegePolicySudo || !okIn2 || stub2.lastPrivReq.Privilege.IsValid() || in2.Env()["APP_ENV"] != "prod" {
		t.Fatalf("单机 --sudo 应透传 Policy(sudo)+CommandIntent: pol=%+v intent=%+v priv=%+v", stub2.lastPrivReq.Policy, stub2.lastPrivReq.CommandIntent, stub2.lastPrivReq.Privilege)
	}

	stub3 := &p3SSHStub{}
	rt3, _, err3 := newP3Runtime(stub3, "", true, nil)
	_ = cmdssh.RunExec(context.Background(), rt3, []string{"--nodes", "ubuntu,win", "--workdir", "/tmp", "--env", "K=V", "--", "echo ok"})
	if err3.Len() != 0 {
		t.Fatalf("批量 --workdir/--env 不应产生参数解析错误: stderr=%q", err3.String())
	}
	in3, okIn3 := stub3.lastBatchReq.CommandIntent.Get()
	if !okIn3 || stub3.lastBatchReq.Command.IsValid() || in3.Command() != "echo ok" || in3.Env()["K"] != "V" {
		t.Fatalf("批量模式应透传 CommandIntent: ok=%v cmd=%+v intent=%+v", okIn3, stub3.lastBatchReq.Command, in3)
	}
}

func TestRunExec_ArgvModeIntentPlanAndBoundaries(t *testing.T) {
	defer goleak.VerifyNone(t)

	wantArgv := []string{"grep", "-F", "hello 'world'", "$HOME"}
	assertArgvIntentPaths(t, wantArgv)
	assertArgvPlanAndFailClosed(t, wantArgv)
}

func assertArgvIntentPaths(t *testing.T, wantArgv []string) {
	t.Helper()

	// Single-target --argv without --dialect uses CommandIntent with Argv populated and Command empty.
	stub1 := &p3SSHStub{}
	rt1, _, err1 := newP3Runtime(stub1, "", true, nil)
	args1 := append([]string{"--argv", "--workdir", "/srv/app", "--env", "APP_ENV=prod", "-t", "node1", "--"}, wantArgv...)
	if code := cmdssh.RunExec(context.Background(), rt1, args1); code != clikit.ExitOK {
		t.Fatalf("单机 --argv 失败: code=%d stderr=%q", code, err1.String())
	}
	in1, ok1 := stub1.lastExecReq.CommandIntent.Get()
	if !ok1 || stub1.lastExecReq.CommandPlan.IsSome() || in1.Command() != "" || !slices.Equal(in1.Argv(), wantArgv) || !in1.NeedsKnownDialect() || !in1.PTY() {
		t.Fatalf("单机 --argv 应生成 CommandIntent(Argv): ok=%v plan=%v cmd=%q argv=%q pty=%v",
			ok1, stub1.lastExecReq.CommandPlan, in1.Command(), in1.Argv(), in1.PTY())
	}
	if wd, hasWD := in1.WorkDir().Get(); !hasWD || wd.String() != "/srv/app" || in1.Env()["APP_ENV"] != "prod" {
		t.Fatalf("单机 --argv WorkDir/Env 失配: wd=(%v,%v) env=%v", wd, hasWD, in1.Env())
	}

	// Single-target --argv --sudo uses Policy(sudo) + CommandIntent(Argv).
	stubPriv := &p3SSHStub{}
	rtPriv, _, errPriv := newP3Runtime(stubPriv, "", true, nil)
	privArgs := append([]string{"--argv", "--sudo", "node1", "--"}, wantArgv...)
	if code := cmdssh.RunExec(context.Background(), rtPriv, privArgs); code != clikit.ExitOK {
		t.Fatalf("单机 --argv --sudo 失败: code=%d stderr=%q", code, errPriv.String())
	}
	polPriv, okPol := stubPriv.lastPrivReq.Policy.Get()
	inPriv, okInPriv := stubPriv.lastPrivReq.CommandIntent.Get()
	if !okPol || polPriv.Method() != inventory.PrivilegePolicySudo || !okInPriv || inPriv.Command() != "" || !slices.Equal(inPriv.Argv(), wantArgv) {
		t.Fatalf("单机 --argv --sudo 失配: pol=%+v intent=%+v", stubPriv.lastPrivReq.Policy, stubPriv.lastPrivReq.CommandIntent)
	}

	// Batch --argv without --dialect passes CommandIntent(Argv) so each node binds to its own dialect.
	stubBatch := &p3SSHStub{}
	rtBatch, _, errBatch := newP3Runtime(stubBatch, "", true, nil)
	batchArgs := append([]string{"--argv", "--nodes", "ubuntu,win", "--"}, wantArgv...)
	_ = cmdssh.RunExec(context.Background(), rtBatch, batchArgs)
	if errBatch.Len() != 0 {
		t.Fatalf("批量 --argv 不应产生参数错误: stderr=%q", errBatch.String())
	}
	inBatch, okInBatch := stubBatch.lastBatchReq.CommandIntent.Get()
	if !okInBatch || stubBatch.lastBatchReq.Command.IsValid() || inBatch.Command() != "" || !slices.Equal(inBatch.Argv(), wantArgv) {
		t.Fatalf("批量 --argv 应透传 CommandIntent(Argv): ok=%v cmd=%+v intent=%+v", okInBatch, stubBatch.lastBatchReq.Command, inBatch)
	}
}

func assertArgvPlanAndFailClosed(t *testing.T, wantArgv []string) {
	t.Helper()

	// Explicit --dialect builds CommandPlan(Argv) with dialect-safe quoting.
	stubPOSIX := &p3SSHStub{}
	rtPOSIX, _, errPOSIX := newP3Runtime(stubPOSIX, "", true, nil)
	posixArgs := append([]string{"--argv", "--dialect", "posix", "node1", "--"}, wantArgv...)
	if code := cmdssh.RunExec(context.Background(), rtPOSIX, posixArgs); code != clikit.ExitOK {
		t.Fatalf("--argv --dialect posix 失败: code=%d stderr=%q", code, errPOSIX.String())
	}
	cpPOSIX, okPOSIX := stubPOSIX.lastExecReq.CommandPlan.Get()
	if !okPOSIX || stubPOSIX.lastExecReq.CommandIntent.IsSome() || cpPOSIX.Command() != "" || !slices.Equal(cpPOSIX.Argv(), wantArgv) {
		t.Fatalf("--argv --dialect posix CommandPlan 失配: ok=%v intent=%v cmd=%q argv=%q",
			okPOSIX, stubPOSIX.lastExecReq.CommandIntent, cpPOSIX.Command(), cpPOSIX.Argv())
	}
	if cpPOSIX.Profile().Dialect() != execution.DialectPOSIX {
		t.Fatalf("--argv --dialect posix 方言失配: %v", cpPOSIX.Profile().Dialect())
	}
	rendered, rErr := cpPOSIX.RenderCommand()
	if rErr != nil || !strings.Contains(rendered, "'$HOME'") {
		t.Fatalf("--argv POSIX 渲染必须安全转义 $HOME: rendered=%q err=%v", rendered, rErr)
	}

	// Explicit --dialect powershell and --interpreter bash both produce valid CommandPlan(Argv).
	for _, tc := range []struct {
		name     string
		args     []string
		wantDial execution.LaunchDialect
	}{
		{"powershell", []string{"--argv", "--dialect", "powershell", "win1", "--", "Write-Output", "hello world"}, execution.DialectPowerShell},
		{"bash_interp", []string{"--argv", "--interpreter", "bash", "node1", "--", "printf", "%s", "a'b"}, execution.DialectPOSIX},
	} {
		stub := &p3SSHStub{}
		rt, _, stderr := newP3Runtime(stub, "", true, nil)
		if code := cmdssh.RunExec(context.Background(), rt, tc.args); code != clikit.ExitOK {
			t.Fatalf("--argv %s 失败: code=%d stderr=%q", tc.name, code, stderr.String())
		}
		cp, ok := stub.lastExecReq.CommandPlan.Get()
		if !ok || cp.Command() != "" || len(cp.Argv()) == 0 || cp.Profile().Dialect() != tc.wantDial {
			t.Fatalf("--argv %s CommandPlan 失配: ok=%v cmd=%q argv=%q dial=%v", tc.name, ok, cp.Command(), cp.Argv(), cp.Profile().Dialect())
		}
	}

	// Incompatible profiles (--dialect raw / --interpreter server) and empty argv[0] must fail closed.
	for _, bad := range [][]string{
		{"--argv", "--dialect", "raw", "node1", "--", "echo", "hi"},
		{"--argv", "--interpreter", "server", "node1", "--", "echo", "hi"},
		{"--argv", "node1", "--", "", "arg"},
	} {
		rtBad, _, _ := newP3Runtime(&p3SSHStub{}, "", true, nil)
		if code := cmdssh.RunExec(context.Background(), rtBad, bad); code != clikit.ExitUsage {
			t.Fatalf("--argv 非法组合 %v 期望 ExitUsage，实际=%d", bad, code)
		}
	}
}
