package sshfmt_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"go.uber.org/goleak"

	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/domain/option"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	"github.com/wentf9/xops-cli/core/engine"
	"github.com/wentf9/xops-cli/internal/entry/cli/clikit"
	"github.com/wentf9/xops-cli/internal/entry/cli/cmdssh/internal/sshfmt"
	rooti18n "github.com/wentf9/xops-cli/internal/i18n"
)

func TestParseExecArgs_AllElevenOpenSSHLongAliasesAndOrder(t *testing.T) {
	defer goleak.VerifyNone(t)

	parsed, err := sshfmt.ParseExecArgs([]string{
		"node1",
		"--port", "2222", "-p", "2200",
		"--user", "ops", "-l", "root",
		"--identity", "/k1", "--identity-file", "/k2", "-i", "/k3",
		"--jump", "bastion1", "--proxy-jump", "bastion2", "-J", "bastion3",
		"--option", "ConnectTimeout=5", "-o", "ConnectTimeout=15",
		"--cipher", "aes256-gcm@openssh.com", "-c", "chacha20-poly1305@openssh.com",
		"--ipv4", "--ipv6",
		"--verbose", "-v", "--verbose=false", "-v", "--quiet", "--quiet=false", "--verbose",
		"--control-path", "/tmp/mux1.sock", "--socket", "/tmp/mux2.sock", "-S", "/tmp/mux3.sock",
		"-t", "-T", "-t", "-t",
		"uname", "-a",
	})
	if err != nil {
		t.Fatalf("ParseExecArgs 全量长别名失败: %v", err)
	}
	assertExecOpenSSHAliasLayer(t, parsed)
	assertExecOptionOrderingAndNoValueEq(t)
}

func assertExecOpenSSHAliasLayer(t *testing.T, parsed sshfmt.ExecArgs) {
	t.Helper()
	assertExecOpenSSHConnectionAliases(t, parsed)
	assertExecOpenSSHControlAndDiag(t, parsed)
}

func assertExecOpenSSHConnectionAliases(t *testing.T, parsed sshfmt.ExecArgs) {
	t.Helper()
	if !slices.Equal(parsed.Targets, []string{"node1"}) || !slices.Equal(parsed.CommandArgs, []string{"uname", "-a"}) {
		t.Fatalf("目标或远端命令失配: targets=%v cmd=%v", parsed.Targets, parsed.CommandArgs)
	}
	if p, ok := parsed.CLIOpts.Port().Get(); !ok || p != 2222 {
		t.Fatalf("Port 应遵守 First-Wins=2222, got=%v", parsed.CLIOpts.Port())
	}
	if u, ok := parsed.CLIOpts.User().Get(); !ok || u.String() != "ops" {
		t.Fatalf("User 应遵守 First-Wins=ops, got=%v", parsed.CLIOpts.User())
	}
	if !slices.Equal(parsed.CLIOpts.IdentityFiles().RawItems(), []string{"/k1", "/k2", "/k3"}) {
		t.Fatalf("IdentityFiles 应按出现顺序累加, got=%v", parsed.CLIOpts.IdentityFiles().RawItems())
	}
	jc, ok := parsed.CLIOpts.Proxy().(*option.ProxyJumpChain)
	if !ok || len(jc.Hops().Slice()) != 1 || jc.Hops().Slice()[0].Host() != "bastion1" {
		t.Fatalf("ProxyJump 应遵守 First-Wins=bastion1, got=%T %+v", parsed.CLIOpts.Proxy(), parsed.CLIOpts.Proxy())
	}
}

func assertExecOpenSSHControlAndDiag(t *testing.T, parsed sshfmt.ExecArgs) {
	t.Helper()
	if ct, ok := parsed.CLIOpts.ConnectTimeout().Get(); !ok || ct.Std() != 5*time.Second {
		t.Fatalf("ConnectTimeout 应遵守 First-Wins=5s, got=%v", parsed.CLIOpts.ConnectTimeout())
	}
	if !slices.Equal(parsed.CLIOpts.Ciphers().Tokens(), []string{"aes256-gcm@openssh.com"}) {
		t.Fatalf("Ciphers 应遵守 First-Wins, got=%v", parsed.CLIOpts.Ciphers().Tokens())
	}
	if af, ok := parsed.CLIOpts.AddressFamily().Get(); !ok || af != option.AddressFamilyInet6 {
		t.Fatalf("AddressFamily 应按末次 --ipv6 生效, got=(%v,%v)", af, ok)
	}
	if cp := parsed.CLIOpts.Control().Path(); !cp.IsEnabled() || cp.String() != "/tmp/mux1.sock" {
		t.Fatalf("ControlPath 应遵守 First-Wins=/tmp/mux1.sock, got=%q (enabled=%v)", cp.String(), cp.IsEnabled())
	}
	if parsed.Diag.Quiet || parsed.Diag.ActiveLevel() != 1 || parsed.RequestTTY != engine.RequestTTYForce {
		t.Fatalf("Diag/TTY 末次状态失配: diag=%+v tty=%v", parsed.Diag, parsed.RequestTTY)
	}
}

func assertExecOptionOrderingAndNoValueEq(t *testing.T) {
	t.Helper()
	p1, err := sshfmt.ParseExecArgs([]string{"-o", "ControlPath=/tmp/opt.sock", "--socket", "/tmp/cli.sock", "web", "id"})
	if err != nil {
		t.Fatalf("单趟 ControlPath 解析失败: %v", err)
	}
	if cp := p1.CLIOpts.Control().Path(); !cp.IsEnabled() || cp.String() != "/tmp/opt.sock" {
		t.Fatalf("First-Wins ControlPath 期望 /tmp/opt.sock，实际=%q (enabled=%v)", cp.String(), cp.IsEnabled())
	}
	for _, args := range [][]string{
		{"--ipv4=false", "web", "id"},
		{"--ipv6=true", "web", "id"},
	} {
		_, err := sshfmt.ParseExecArgs(args)
		assertExecUsageErrorID(t, strings.Join(args, " "), err, rooti18n.KeyCLIInvalidBoolFlag)
	}
}

func TestParseExecArgs_HelpShortCircuitAndClusterRejection(t *testing.T) {
	defer goleak.VerifyNone(t)

	for _, tc := range []struct {
		name     string
		args     []string
		wantLoc  domi18n.Locale
		wantSome bool
	}{
		{"short_h", []string{"-h"}, domi18n.LocaleInvalid, false},
		{"long_help", []string{"--help"}, domi18n.LocaleInvalid, false},
		{"target_then_h", []string{"node1", "-h"}, domi18n.LocaleInvalid, false},
		{"target_lang_h", []string{"node1", "--lang", "zh", "-h"}, domi18n.LocaleZh, true},
		{"target_h_then_lang", []string{"node1", "-h", "--lang", "zh"}, domi18n.LocaleZh, true},
		{"h_then_lang", []string{"-h", "--lang", "zh"}, domi18n.LocaleZh, true},
		{"lang_zh_h_lang_en", []string{"--lang", "zh", "-h", "--lang", "en"}, domi18n.LocaleEn, true},
		{"h_then_badflag", []string{"-h", "--badflag"}, domi18n.LocaleInvalid, false},
		{"bad_runtime_val_short_circuits_help", []string{"--concurrency", "0", "-h"}, domi18n.LocaleInvalid, false},
	} {
		parsed, err := sshfmt.ParseExecArgs(tc.args)
		if err != nil || !parsed.Common.ShowHelp {
			t.Fatalf("%s 期望 ShowHelp=true, err=nil; got=%+v err=%v", tc.name, parsed, err)
		}
		if loc, ok := parsed.Common.Locale.Get(); ok != tc.wantSome || (tc.wantSome && loc != tc.wantLoc) {
			t.Fatalf("%s Locale 失配: got=(%v,%v) want=(%v,%v)", tc.name, loc, ok, tc.wantLoc, tc.wantSome)
		}
	}
	assertExecHelpErrorMatrix(t)

	remoteH, err := sshfmt.ParseExecArgs([]string{"node1", "ls", "-h"})
	if err != nil || remoteH.Common.ShowHelp || !slices.Equal(remoteH.CommandArgs, []string{"ls", "-h"}) {
		t.Fatalf("远端 ls -h 不应触发本地帮助: %+v err=%v", remoteH, err)
	}
	attachedH, err := sshfmt.ParseExecArgs([]string{"-lh", "node1", "id"})
	if u, ok := attachedH.CLIOpts.User().Get(); err != nil || !ok || u.String() != "h" {
		t.Fatalf("-lh 应解析为 User=h: user=(%v,%v) err=%v", u, ok, err)
	}
	for _, args := range [][]string{
		{"-vh", "node1", "id"},
		{"-hl", "node1", "id"},
		{"-hh", "node1", "id"},
		{"-thl", "node1", "id"},
	} {
		_, err := sshfmt.ParseExecArgs(args)
		assertExecUsageErrorID(t, strings.Join(args, " "), err, rooti18n.KeyCLIShortHelpNoCluster)
	}
	_, eqHelpErr := sshfmt.ParseExecArgs([]string{"--help=true", "node1", "id"})
	assertExecUsageErrorID(t, "--help=true", eqHelpErr, rooti18n.KeyCLIHelpNoValue)
}

func assertExecHelpErrorMatrix(t *testing.T) {
	t.Helper()
	for _, tc := range []struct {
		args   []string
		wantID domi18n.MessageID
	}{
		{[]string{"--lang", "fr", "-h"}, rooti18n.KeyCLIInvalidFlagValue},
		{[]string{"-h", "--lang", "fr"}, rooti18n.KeyCLIInvalidFlagValue},
		{[]string{"-h", "--lang"}, rooti18n.KeyCLIMissingLongValue},
		{[]string{"--badflag", "-h"}, rooti18n.KeyCLIUnknownLongFlag},
	} {
		_, err := sshfmt.ParseExecArgs(tc.args)
		assertExecUsageErrorID(t, strings.Join(tc.args, " "), err, tc.wantID)
	}
}

func TestParseExecArgs_RB6SelectorsDashAndTargetBoundaries(t *testing.T) {
	defer goleak.VerifyNone(t)

	t.Run("all_reset_and_dash_promotion", assertExecAllResetAndPromotion)
	t.Run("selector_conflicts_and_missing_targets", assertExecSelectorConflictsAndMissingTargets)
}

func assertExecAllResetAndPromotion(t *testing.T) {
	t.Helper()
	p1, err := sshfmt.ParseExecArgs([]string{"--all", "--all=false", "web1", "id"})
	if err != nil || p1.AllNodes || p1.IsBatch() || !slices.Equal(p1.Targets, []string{"web1"}) || !slices.Equal(p1.CommandArgs, []string{"id"}) {
		t.Fatalf("--all --all=false web1 id 解析失配: %+v err=%v", p1, err)
	}
	p2, err := sshfmt.ParseExecArgs([]string{"web1", "--all", "--all=false", "id"})
	if err != nil || p2.AllNodes || !slices.Equal(p2.Targets, []string{"web1"}) || !slices.Equal(p2.CommandArgs, []string{"id"}) {
		t.Fatalf("web1 --all --all=false id 不应触发粘滞冲突: %+v err=%v", p2, err)
	}
	p3, err := sshfmt.ParseExecArgs([]string{"--nodes", "n1", "--all", "--all=false", "id"})
	if err != nil || p3.AllNodes || !slices.Equal(p3.Nodes, []string{"n1"}) || len(p3.Targets) != 0 || !slices.Equal(p3.CommandArgs, []string{"id"}) {
		t.Fatalf("--nodes n1 --all --all=false id 解析失配: %+v err=%v", p3, err)
	}
	p4, err := sshfmt.ParseExecArgs([]string{"--", "-weird-host", "uname", "-a"})
	if err != nil || !p4.HasDash || !slices.Equal(p4.Targets, []string{"-weird-host"}) || !slices.Equal(p4.CommandArgs, []string{"uname", "-a"}) {
		t.Fatalf("-- -weird-host uname -a 解析失配: %+v err=%v", p4, err)
	}
	p5, err := sshfmt.ParseExecArgs([]string{"node1", "--", "grep", "-v", "x"})
	if err != nil || !p5.HasDash || !slices.Equal(p5.Targets, []string{"node1"}) || !slices.Equal(p5.CommandArgs, []string{"grep", "-v", "x"}) {
		t.Fatalf("node1 -- grep -v x 解析失配: %+v err=%v", p5, err)
	}
	p6, err := sshfmt.ParseExecArgs([]string{"node1", "echo", "--shell", "deploy.sh"})
	if err != nil || p6.HasShell || !slices.Equal(p6.CommandArgs, []string{"echo", "--shell", "deploy.sh"}) {
		t.Fatalf("远端 --shell 不应触发脚本模式: %+v err=%v", p6, err)
	}
	assertExecTargetWhitespaceNormalization(t)
}

func assertExecTargetWhitespaceNormalization(t *testing.T) {
	t.Helper()
	p7, err := sshfmt.ParseExecArgs([]string{" web1 ", "id"})
	if err != nil || !slices.Equal(p7.Targets, []string{"web1"}) || !slices.Equal(p7.CommandArgs, []string{"id"}) {
		t.Fatalf("位置目标空白归一化失配: %+v err=%v", p7, err)
	}
	p8, err := sshfmt.ParseExecArgs([]string{"--", " -weird-host ", "uname", "-a"})
	if err != nil || !slices.Equal(p8.Targets, []string{"-weird-host"}) || !slices.Equal(p8.CommandArgs, []string{"uname", "-a"}) {
		t.Fatalf("-- 首词提升空白归一化失配: %+v err=%v", p8, err)
	}
}

func assertExecSelectorConflictsAndMissingTargets(t *testing.T) {
	t.Helper()
	for _, args := range [][]string{
		{"web1", "--nodes", "web2", "id"},
		{"web1", "--tags", "prod", "id"},
		{"web1", "--all", "id"},
		{"web1", "--target", "web2", "id"},
		{"web1", "--targets", "web2,web3", "id"},
		{"web1", "--nodes", "web2", "--shell", "deploy.sh"},
		{"", "--nodes", "n1", "reboot"},
		{"   ", "--all", "id"},
	} {
		_, err := sshfmt.ParseExecArgs(args)
		assertExecUsageErrorID(t, strings.Join(args, " "), err, rooti18n.KeyCLIExecPosTargetConflictSelector)
	}
	for _, args := range [][]string{
		{"--exclude-nodes", "web1", "--", "uname", "-a"},
		{"--exclude-tags", "canary", "--", "uname", "-a"},
		{"--shell", "deploy.sh", "--", "node1"},
		{"--shell", "-", "--", "arg1"},
		{"", "--", "rm", "-rf", "/tmp/x"},
		{"   ", "id"},
		{"--", "", "id"},
		{"--", "   ", "id"},
		{"--"},
		{},
	} {
		_, err := sshfmt.ParseExecArgs(args)
		assertExecUsageErrorID(t, strings.Join(args, " "), err, rooti18n.KeyCLIExecMissingTarget)
	}
	for _, args := range [][]string{
		{"node1", "--"},
		{"--nodes", "n1", "--"},
		{"--", "-weird-host"},
	} {
		_, err := sshfmt.ParseExecArgs(args)
		assertExecUsageErrorID(t, strings.Join(args, " "), err, rooti18n.KeyCLIExecMissingCommand)
	}
}

func TestParseExecArgs_ScriptArgsAndRB2SymlinkPolicy(t *testing.T) {
	defer goleak.VerifyNone(t)

	t.Run("shell_script_args_and_symlink_policy", assertExecScriptArgsAndSymlinkPolicyValid)
	t.Run("script_and_symlink_policy_errors", assertExecScriptAndSymlinkPolicyErrors)
}

func assertExecScriptArgsAndSymlinkPolicyValid(t *testing.T) {
	t.Helper()
	wantArgs := []string{"", "hello world", "a'b", "line1\nline2", "-v", "--flag"}
	args := append([]string{"--shell", "/scripts/deploy.sh", "--symlink-policy", "follow_operator_source", "node1", "--"}, wantArgs...)
	parsed, err := sshfmt.ParseExecArgs(args)
	if err != nil {
		t.Fatalf("--shell -- args 解析失败: %v", err)
	}
	if !parsed.HasShell || parsed.ShellPath != "/scripts/deploy.sh" || !parsed.HasDash || len(parsed.CommandArgs) != 0 {
		t.Fatalf("脚本状态失配: %+v", parsed)
	}
	if !slices.Equal(parsed.ScriptArgs, wantArgs) {
		t.Fatalf("ScriptArgs 失配: got=%q want=%q", parsed.ScriptArgs, wantArgs)
	}
	if !parsed.HasSymlinkPolicy || parsed.SymlinkPolicy != pathalg.SymlinkFollowOperatorSource {
		t.Fatalf("SymlinkPolicy 失配: has=%v policy=%v", parsed.HasSymlinkPolicy, parsed.SymlinkPolicy)
	}
	pZero, err := sshfmt.ParseExecArgs([]string{"node1", "--shell", "/scripts/deploy.sh", "--symlink-policy", "reject", "--"})
	if err != nil || !pZero.HasDash || len(pZero.ScriptArgs) != 0 || !pZero.HasSymlinkPolicy || pZero.SymlinkPolicy != pathalg.SymlinkReject {
		t.Fatalf("零参数 --shell -- 解析失配: %+v err=%v", pZero, err)
	}
}

func assertExecScriptAndSymlinkPolicyErrors(t *testing.T) {
	t.Helper()
	for _, args := range [][]string{
		{"--shell", "/scripts/deploy.sh", "node1", "arg1"},
		{"node1", "--shell", "/scripts/deploy.sh", "arg1"},
		{"--nodes", "n1", "--shell", "/scripts/deploy.sh", "arg1"},
		{"--shell", "-", "node1", "arg1"},
	} {
		_, err := sshfmt.ParseExecArgs(args)
		assertExecUsageErrorID(t, strings.Join(args, " "), err, rooti18n.KeyCLIExecScriptArgsRequireDash)
	}
	for _, badVal := range []string{"contained_relative", "follow", "invalid", ""} {
		_, err := sshfmt.ParseExecArgs([]string{"--shell", "/scripts/a.sh", "--symlink-policy", badVal, "node1"})
		assertExecUsageErrorID(t, "--symlink-policy="+badVal, err, rooti18n.KeyCLIInvalidFlagValueEnum)
	}
	for _, args := range [][]string{
		{"--symlink-policy", "follow_operator_source", "node1", "id"},
		{"--symlink-policy", "reject", "node1", "id"},
		{"--symlink-policy", "follow_operator_source", "--shell", "-", "node1"},
		{"--symlink-policy", "reject", "--shell", "-", "--nodes", "n1"},
	} {
		_, err := sshfmt.ParseExecArgs(args)
		assertExecUsageErrorID(t, strings.Join(args, " "), err, rooti18n.KeyCLIExecSymlinkPolicyRequiresFile)
	}
	_, emptyShellErr := sshfmt.ParseExecArgs([]string{"--shell", "   ", "node1"})
	assertExecUsageErrorID(t, "--shell empty", emptyShellErr, rooti18n.KeyCLIInvalidFlagValue)
	_, ptyErr := sshfmt.ParseExecArgs([]string{"-t", "--shell", "/scripts/a.sh", "node1"})
	assertExecUsageErrorID(t, "-t --shell", ptyErr, rooti18n.KeyCLIExecScriptNoPTY)
	if _, err := sshfmt.ParseExecArgs([]string{"-t", "-T", "--shell", "/scripts/a.sh", "node1"}); err != nil {
		t.Fatalf("-t -T 末次取消 PTY 应允许脚本模式: %v", err)
	}
	for _, args := range [][]string{
		{"--json", "-t", "node1", "--", "id"},
		{"--json", "-tt", "--sudo", "node1", "--", "id"},
	} {
		_, err := sshfmt.ParseExecArgs(args)
		assertExecUsageErrorID(t, strings.Join(args, " "), err, rooti18n.KeyCLIInteractiveNoJSON)
	}
	for _, okArgs := range [][]string{
		{"--json", "-t", "-T", "node1", "--", "id"},
		{"-t", "--json", "--json=false", "node1", "--", "id"},
	} {
		if _, err := sshfmt.ParseExecArgs(okArgs); err != nil {
			t.Fatalf("exec(%v) 应放行: %v", okArgs, err)
		}
	}
}

func TestParseExecArgs_NewInputModesAndValidationMatrix(t *testing.T) {
	defer goleak.VerifyNone(t)

	t.Run("input_modes_mutually_exclusive", assertExecModesMutuallyExclusive)
	t.Run("edit_and_prompt_mode", assertExecEditAndPromptMode)
	t.Run("repl_and_no_history_mode", assertExecREPLAndNoHistoryMode)
	t.Run("argv_mode", assertExecArgvMode)
	t.Run("broadcast_stdin_mode", assertExecBroadcastStdinMode)
}

func assertExecModesMutuallyExclusive(t *testing.T) {
	t.Helper()
	pairs := [][]string{
		{"--shell", "a.sh", "--edit", "node1"},
		{"--shell", "a.sh", "--prompt", "node1"},
		{"--shell", "a.sh", "--repl", "node1"},
		{"--shell", "a.sh", "--argv", "node1", "--", "id"},
		{"--shell", "a.sh", "--argv", "node1", "id"},
		{"--shell", "a.sh", "--edit", "node1", "id"},
		{"--shell", "a.sh", "--prompt", "node1", "id"},
		{"--shell", "a.sh", "--repl", "node1", "id"},
		{"--edit", "--prompt", "node1"},
		{"--edit", "--prompt", "node1", "id"},
		{"--edit", "--repl", "node1"},
		{"--edit", "--repl", "node1", "id"},
		{"--edit", "--argv", "node1", "--", "id"},
		{"--edit", "--argv", "node1", "id"},
		{"--nodes", "n1", "--edit", "--argv", "id"},
		{"--prompt", "--repl", "node1"},
		{"--prompt", "--repl", "node1", "id"},
		{"--prompt", "--argv", "node1", "--", "id"},
		{"--prompt", "--argv", "node1", "id"},
		{"--repl", "--argv", "node1", "--", "id"},
		{"--repl", "--argv", "node1", "id"},
	}
	for _, args := range pairs {
		_, err := sshfmt.ParseExecArgs(args)
		assertExecUsageErrorID(t, strings.Join(args, " "), err, rooti18n.KeyCLIExecModesConflict)
	}
	_, noHistErr := sshfmt.ParseExecArgs([]string{"--edit", "--no-history", "node1", "id"})
	assertExecUsageErrorID(t, "--edit --no-history node1 id", noHistErr, rooti18n.KeyCLIExecNoHistoryRequiresREPL)
	// Script modes combined with --stdin and an extra positional must surface --stdin conflict ahead of script_args_require_dash.
	for _, args := range [][]string{
		{"--edit", "--stdin", "node1", "echo", "hi"},
		{"--prompt", "--stdin", "node1", "echo", "hi"},
		{"--shell", "deploy.sh", "--stdin", "node1", "echo", "hi"},
		{"--nodes", "n1", "--edit", "--stdin", "echo", "hi"},
	} {
		_, err := sshfmt.ParseExecArgs(args)
		assertExecUsageErrorID(t, strings.Join(args, " "), err, rooti18n.KeyCLIExecStdinConflict)
	}
	_, modeOverStdinErr := sshfmt.ParseExecArgs([]string{"--edit", "--repl", "--stdin", "node1", "echo", "hi"})
	assertExecUsageErrorID(t, "--edit --repl --stdin node1 echo hi", modeOverStdinErr, rooti18n.KeyCLIExecModesConflict)
	// Single-mode script invocations without '--' must still report script_args_require_dash
	// (including when a conflicting mode flag appears only after the extra positional or is reset via =false).
	for _, args := range [][]string{
		{"--edit", "node1", "id"},
		{"--edit", "node1", "id", "--argv"},
		{"--edit", "node1", "echo", "--stdin"},
		{"--edit", "--argv", "--argv=false", "node1", "id"},
		{"--edit", "--stdin", "--stdin=false", "node1", "echo", "hi"},
	} {
		_, err := sshfmt.ParseExecArgs(args)
		assertExecUsageErrorID(t, strings.Join(args, " "), err, rooti18n.KeyCLIExecScriptArgsRequireDash)
	}
	// Resetting a bool mode flag with =false must not clobber --shell or trigger false conflict.
	pShell, err := sshfmt.ParseExecArgs([]string{"--shell", "a.sh", "--edit=false", "node1"})
	if err != nil || !pShell.HasShell || pShell.EditMode {
		t.Fatalf("--shell a.sh --edit=false node1 失配: %+v err=%v", pShell, err)
	}
	_, extraErr := sshfmt.ParseExecArgs([]string{"--shell", "a.sh", "--edit=false", "node1", "extra"})
	assertExecUsageErrorID(t, "--shell a.sh --edit=false node1 extra", extraErr, rooti18n.KeyCLIExecScriptArgsRequireDash)

	pReset, err := sshfmt.ParseExecArgs([]string{"--edit", "--edit=false", "--argv", "node1", "echo", "hi"})
	if err != nil || pReset.EditMode || !pReset.ArgvMode || !slices.Equal(pReset.CommandArgs, []string{"echo", "hi"}) {
		t.Fatalf("--edit --edit=false --argv 失配: %+v err=%v", pReset, err)
	}
	// Remote passthrough flags must never activate local modes.
	pRemote, err := sshfmt.ParseExecArgs([]string{"node1", "echo", "--argv", "--edit", "--prompt", "--repl", "--no-history", "--stdin"})
	if err != nil || pRemote.ArgvMode || pRemote.EditMode || pRemote.PromptMode || pRemote.REPLMode || pRemote.NoHistory || pRemote.BroadcastStdin {
		t.Fatalf("远端标志不应激活本地模式: %+v err=%v", pRemote, err)
	}
}

func assertExecEditAndPromptMode(t *testing.T) {
	t.Helper()
	pEdit, err := sshfmt.ParseExecArgs([]string{"--edit", "--json", "node1", "--", "arg1", "-v"})
	if err != nil || !pEdit.EditMode || !pEdit.Common.JSON || !pEdit.HasDash || !slices.Equal(pEdit.ScriptArgs, []string{"arg1", "-v"}) || len(pEdit.CommandArgs) != 0 {
		t.Fatalf("--edit 带脚本参数解析失配: %+v err=%v", pEdit, err)
	}
	pPrompt, err := sshfmt.ParseExecArgs([]string{"--prompt", "--nodes", "n1,n2", "--", "x"})
	if err != nil || !pPrompt.PromptMode || !slices.Equal(pPrompt.Nodes, []string{"n1", "n2"}) || !slices.Equal(pPrompt.ScriptArgs, []string{"x"}) {
		t.Fatalf("--prompt 批量模式解析失配: %+v err=%v", pPrompt, err)
	}
	if _, err := sshfmt.ParseExecArgs([]string{"-t", "-T", "--edit", "node1", "--"}); err != nil {
		t.Fatalf("-t -T --edit 应允许零参脚本模式: %v", err)
	}
	if _, err := sshfmt.ParseExecArgs([]string{"node1", "--prompt"}); err != nil {
		t.Fatalf("target 后置 --prompt 应允许: %v", err)
	}

	for _, modeFlag := range []string{"--edit", "--prompt"} {
		_, errPTY := sshfmt.ParseExecArgs([]string{"-t", modeFlag, "node1"})
		assertExecUsageErrorID(t, "-t "+modeFlag, errPTY, rooti18n.KeyCLIExecScriptNoPTY)

		_, errPos := sshfmt.ParseExecArgs([]string{modeFlag, "node1", "extra"})
		assertExecUsageErrorID(t, modeFlag+" extra", errPos, rooti18n.KeyCLIExecScriptArgsRequireDash)

		_, errSym := sshfmt.ParseExecArgs([]string{modeFlag, "--symlink-policy", "reject", "node1"})
		assertExecUsageErrorID(t, modeFlag+" --symlink-policy", errSym, rooti18n.KeyCLIExecSymlinkPolicyRequiresFile)

		_, errStdin := sshfmt.ParseExecArgs([]string{modeFlag, "--stdin", "node1"})
		assertExecUsageErrorID(t, modeFlag+" --stdin", errStdin, rooti18n.KeyCLIExecStdinConflict)

		_, errNoHist := sshfmt.ParseExecArgs([]string{modeFlag, "--no-history", "node1"})
		assertExecUsageErrorID(t, modeFlag+" --no-history", errNoHist, rooti18n.KeyCLIExecNoHistoryRequiresREPL)

		_, errDashNoTarget := sshfmt.ParseExecArgs([]string{modeFlag, "--", "node1"})
		assertExecUsageErrorID(t, modeFlag+" -- node1", errDashNoTarget, rooti18n.KeyCLIExecMissingTarget)
	}
}

func assertExecREPLAndNoHistoryMode(t *testing.T) {
	t.Helper()
	pSingle, err := sshfmt.ParseExecArgs([]string{"--repl", "--no-history", "--remember", "-t", "-T", "node1"})
	if err != nil || !pSingle.REPLMode || !pSingle.NoHistory || !pSingle.Remember.Enabled || !slices.Equal(pSingle.Targets, []string{"node1"}) {
		t.Fatalf("单目标 --repl --no-history --remember 解析失配: %+v err=%v", pSingle, err)
	}
	pBatch, err := sshfmt.ParseExecArgs([]string{"--repl", "--nodes", "n1,n2", "--stream", "--json", "--json=false"})
	if err != nil || !pBatch.REPLMode || !pBatch.Stream || pBatch.Common.JSON || !slices.Equal(pBatch.Nodes, []string{"n1", "n2"}) {
		t.Fatalf("批量 --repl 解析失配: %+v err=%v", pBatch, err)
	}
	for _, tc := range []struct {
		args   []string
		wantID domi18n.MessageID
	}{
		{[]string{"--repl", "-t", "node1"}, rooti18n.KeyCLIExecREPLNoPTY},
		{[]string{"--repl", "-tt", "node1"}, rooti18n.KeyCLIExecREPLNoPTY},
		{[]string{"--repl", "--json", "node1"}, rooti18n.KeyCLIExecREPLNoJSON},
		{[]string{"--repl", "--out-dir", "/tmp/out", "--nodes", "n1"}, rooti18n.KeyCLIExecREPLNoOutDir},
		{[]string{"--repl", "--symlink-policy", "reject", "node1"}, rooti18n.KeyCLIExecSymlinkPolicyRequiresFile},
		{[]string{"--repl", "--stdin", "node1"}, rooti18n.KeyCLIExecStdinConflict},
		{[]string{"--repl", "node1", "uname"}, rooti18n.KeyCLIExecREPLNoCommand},
		{[]string{"--repl", "--nodes", "n1", "uname"}, rooti18n.KeyCLIExecREPLNoCommand},
		{[]string{"--repl", "node1", "--"}, rooti18n.KeyCLIExecREPLNoCommand},
		{[]string{"--repl", "node1", "--", "uname"}, rooti18n.KeyCLIExecREPLNoCommand},
		{[]string{"--repl", "--nodes", "n1", "--"}, rooti18n.KeyCLIExecREPLNoCommand},
		{[]string{"--repl", "--", "node1"}, rooti18n.KeyCLIExecMissingTarget},
		{[]string{"--repl", "--nodes", "n1", "--remember"}, rooti18n.KeyCLIRememberConflictFlag},
		{[]string{"--no-history", "node1", "id"}, rooti18n.KeyCLIExecNoHistoryRequiresREPL},
		{[]string{"--no-history", "--shell", "a.sh", "node1"}, rooti18n.KeyCLIExecNoHistoryRequiresREPL},
		{[]string{"--no-history", "--argv", "node1", "id"}, rooti18n.KeyCLIExecNoHistoryRequiresREPL},
	} {
		_, err := sshfmt.ParseExecArgs(tc.args)
		assertExecUsageErrorID(t, strings.Join(tc.args, " "), err, tc.wantID)
	}
	if p, err := sshfmt.ParseExecArgs([]string{"--no-history", "--no-history=false", "node1", "id"}); err != nil || p.NoHistory {
		t.Fatalf("--no-history=false 应放行: %+v err=%v", p, err)
	}
}

func assertExecArgvMode(t *testing.T) {
	t.Helper()
	p1, err := sshfmt.ParseExecArgs([]string{
		"--argv", "--stdin", "--priv", "--workdir", "/srv/app", "--env", "K=V",
		"--dialect", "posix", "--interpreter", "bash", "node1", "--", "grep", "-F", "a b",
	})
	if err != nil || !p1.ArgvMode || !p1.BroadcastStdin || !p1.Privilege.IsActive() || !slices.Equal(p1.CommandArgs, []string{"grep", "-F", "a b"}) {
		t.Fatalf("--argv 全量合法组合失配: %+v err=%v", p1, err)
	}
	pDashTarget, err := sshfmt.ParseExecArgs([]string{"--argv", "--", "-weird-host", "uname", "-a"})
	if err != nil || !pDashTarget.ArgvMode || !slices.Equal(pDashTarget.Targets, []string{"-weird-host"}) || !slices.Equal(pDashTarget.CommandArgs, []string{"uname", "-a"}) {
		t.Fatalf("--argv -- -weird-host 目标提升失配: %+v err=%v", pDashTarget, err)
	}
	pPTY, err := sshfmt.ParseExecArgs([]string{"--argv", "-t", "node1", "vim", "my file.txt"})
	if err != nil || !pPTY.ArgvMode || pPTY.RequestTTY != engine.RequestTTYYes || !slices.Equal(pPTY.CommandArgs, []string{"vim", "my file.txt"}) {
		t.Fatalf("--argv -t 应允许 PTY: %+v err=%v", pPTY, err)
	}
	for _, tc := range []struct {
		args   []string
		wantID domi18n.MessageID
	}{
		{[]string{"--argv", "node1"}, rooti18n.KeyCLIExecArgvMissingCommand},
		{[]string{"--argv", "--nodes", "n1"}, rooti18n.KeyCLIExecArgvMissingCommand},
		{[]string{"--argv", "node1", "--"}, rooti18n.KeyCLIExecArgvMissingCommand},
		{[]string{"--argv", "--", "-weird-host"}, rooti18n.KeyCLIExecArgvMissingCommand},
		{[]string{"--argv", "--symlink-policy", "reject", "node1", "id"}, rooti18n.KeyCLIExecSymlinkPolicyRequiresFile},
		{[]string{"--argv", "--stdin", "-t", "node1", "cat"}, rooti18n.KeyCLIExecStdinNoPTY},
		{[]string{"--argv", "-t", "--json", "node1", "id"}, rooti18n.KeyCLIInteractiveNoJSON},
	} {
		_, err := sshfmt.ParseExecArgs(tc.args)
		assertExecUsageErrorID(t, strings.Join(tc.args, " "), err, tc.wantID)
	}
}

func assertExecBroadcastStdinMode(t *testing.T) {
	t.Helper()
	pBatch, err := sshfmt.ParseExecArgs([]string{"--stdin", "--nodes", "n1,n2", "--", "cat"})
	if err != nil || !pBatch.BroadcastStdin || !slices.Equal(pBatch.CommandArgs, []string{"cat"}) {
		t.Fatalf("--stdin 批量命令解析失配: %+v err=%v", pBatch, err)
	}
	if _, err := sshfmt.ParseExecArgs([]string{"--stdin", "-t", "-T", "node1", "cat"}); err != nil {
		t.Fatalf("--stdin -t -T 取消 PTY 应放行: %v", err)
	}
	if _, err := sshfmt.ParseExecArgs([]string{"--stdin", "--stdin=false", "--shell", "a.sh", "node1"}); err != nil {
		t.Fatalf("--stdin=false --shell 应放行: %v", err)
	}
	for _, tc := range []struct {
		args   []string
		wantID domi18n.MessageID
	}{
		{[]string{"--stdin", "node1"}, rooti18n.KeyCLIExecStdinMissingCommand},
		{[]string{"--stdin", "node1", "--"}, rooti18n.KeyCLIExecStdinMissingCommand},
		{[]string{"--stdin", "--nodes", "n1"}, rooti18n.KeyCLIExecStdinMissingCommand},
		{[]string{"--stdin", "-t", "node1", "cat"}, rooti18n.KeyCLIExecStdinNoPTY},
		{[]string{"--stdin", "-tt", "node1", "cat"}, rooti18n.KeyCLIExecStdinNoPTY},
		{[]string{"--stdin", "--shell", "a.sh", "node1"}, rooti18n.KeyCLIExecStdinConflict},
	} {
		_, err := sshfmt.ParseExecArgs(tc.args)
		assertExecUsageErrorID(t, strings.Join(tc.args, " "), err, tc.wantID)
	}
}

func TestParseExecArgs_UpfrontBatchPrivTimeoutEnvAndMaxOutputValidation(t *testing.T) {
	defer goleak.VerifyNone(t)

	for _, args := range [][]string{
		{"--edit", "--nodes", "n1,n2", "--sudo", "--privilege-timeout", "5s"},
		{"--prompt", "--nodes", "n1,n2", "--sudo", "--privilege-timeout", "5s"},
		{"--stdin", "--nodes", "n1,n2", "--sudo", "--privilege-timeout", "5s", "--", "cat"},
		{"--repl", "--nodes", "n1,n2", "--sudo", "--privilege-timeout", "5s"},
		{"--all", "--sudo", "--privilege-timeout", "5s", "--", "id"},
	} {
		_, err := sshfmt.ParseExecArgs(args)
		assertExecUsageErrorID(t, strings.Join(args, " "), err, rooti18n.KeyCLIExecBatchPrivTimeoutUnsupported)
	}

	tooManyArgs := append([]string{"--edit", "node1", "--"}, slices.Repeat([]string{"x"}, 1025)...)
	for _, args := range [][]string{
		{"--edit", "--env", "123=bad", "node1"},
		{"--prompt", "--env", "123=bad", "node1"},
		{"--repl", "--env", "123=bad", "node1"},
		{"--edit", "--max-output-bytes", "0", "node1"},
		{"--prompt", "--max-output-bytes", "0", "node1"},
		{"--repl", "--max-output-bytes", "0", "node1"},
		{"--repl", "--max-output-bytes", "67108865", "node1"},
		{"--edit", "node1", "--", "bad\x07arg"},
		{"--prompt", "node1", "--", "bad\x07arg"},
		{"--shell", "deploy.sh", "node1", "--", "bad\x07arg"},
		{"--edit", "node1", "--", strings.Repeat("a", (64<<10)+1)},
		tooManyArgs,
	} {
		_, err := sshfmt.ParseExecArgs(args)
		assertExecUsageErrorID(t, strings.Join(args[:min(len(args), 6)], " "), err, rooti18n.KeyCLIExecPlanFailed)
	}

	for _, okArgs := range [][]string{
		{"--edit", "--env", "APP_ENV=prod", "--max-output-bytes", "1", "node1"},
		{"--edit", "node1", "--", "", "hello world", "line1\nline2"},
		{"--repl", "--env", "APP_ENV=prod", "--max-output-bytes", "67108864", "node1"},
		{"--sudo", "--privilege-timeout", "5s", "node1", "--", "id"},
	} {
		if _, err := sshfmt.ParseExecArgs(okArgs); err != nil {
			t.Fatalf("合法参数 %v 不应失败: %v", okArgs, err)
		}
	}
}

func assertExecUsageErrorID(t *testing.T, label string, err error, wantID domi18n.MessageID) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s 期望错误 %s，实际返回 nil", label, wantID)
	}
	if !errors.Is(err, clikit.ErrUsage) {
		t.Fatalf("%s 期望匹配 ErrUsage，实际=%v", label, err)
	}
	gotID, ok := domi18n.ErrorID(err)
	if !ok || gotID != wantID {
		t.Fatalf("%s ErrorID got=(%q,%v), want=%q (err=%v)", label, gotID, ok, wantID, err)
	}
}
