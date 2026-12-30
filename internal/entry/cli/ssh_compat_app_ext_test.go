package cli_test

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"

	"go.uber.org/goleak"

	"github.com/wentf9/xops-cli/core/domain/execution"
	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/engine"
	"github.com/wentf9/xops-cli/internal/entry/cli"
	"github.com/wentf9/xops-cli/internal/entry/cli/clikit"
	"github.com/wentf9/xops-cli/internal/i18n"
)

type explicitCompatAppStub struct {
	explicitCalls   int
	lastExplicitReq engine.ExplicitSSHSessionRequest
}

func (s *explicitCompatAppStub) RunExplicitSSHSession(_ context.Context, req engine.ExplicitSSHSessionRequest) (execution.ExecutionOutcome, error) {
	s.explicitCalls++
	s.lastExplicitReq = req
	return execution.NewOutcomeCompleted(execution.NewExitCode(0), false)
}

func TestApp_SSHCompatRoutingPreScanAndJSONRejection(t *testing.T) {
	defer goleak.VerifyNone(t)

	cat, err := i18n.LoadCatalog()
	if err != nil {
		t.Fatalf("LoadCatalog: %v", err)
	}

	t.Run("root_and_topic_help_include_ssh_compat", func(t *testing.T) {
		assertAppSSHCompatHelp(t, cat)
	})
	t.Run("prescan_does_not_pollute_remote_args", func(t *testing.T) {
		pre, pErr := clikit.ScanPreFlags([]string{"ssh-compat", "prod", "rsync", "--server", "--json", "--lang", "fr", "--color", "invalid"})
		if pErr != nil || pre.JSON || pre.JSONExplicit.IsSome() || pre.Locale.IsSome() || pre.Color.IsSome() {
			t.Fatalf("ScanPreFlags polluted by remote args: res=%+v err=%v", pre, pErr)
		}
	})
	t.Run("root_and_subcommand_json_fail_closed_255_zero_stdout", func(t *testing.T) {
		assertAppSSHCompatJSONRejection(t, cat)
	})
	t.Run("remote_rsync_json_and_global_opts_flow_through_app", func(t *testing.T) {
		assertAppSSHCompatRemoteArgsFlow(t, cat)
	})
}

func assertAppSSHCompatHelp(t *testing.T, cat *i18n.Catalog) {
	t.Helper()
	for _, tc := range []struct {
		args    []string
		wantSub string
	}{
		{[]string{"--help"}, "ssh-compat"},
		{[]string{"--help", "--lang", "zh"}, "ssh-compat"},
		{[]string{"ssh-compat", "--help"}, "xops ssh-compat"},
		{[]string{"ssh-compat", "--help", "--lang", "zh"}, "xops ssh-compat"},
		{[]string{"help", "ssh-compat"}, "xops ssh-compat"},
		{[]string{"help", "--lang", "zh", "ssh-compat"}, "xops ssh-compat"},
	} {
		out := runHelpAndRequireOK(t, cat, tc.args)
		if !strings.Contains(out, tc.wantSub) {
			t.Fatalf("args=%v stdout missing %q:\n%s", tc.args, tc.wantSub, out)
		}
	}
}

func assertAppSSHCompatJSONRejection(t *testing.T, cat *i18n.Catalog) {
	t.Helper()
	for _, args := range [][]string{
		{"--json", "ssh-compat", "prod", "id"},
		{"ssh-compat", "--json", "prod", "id"},
		{"--", "ssh-compat", "--json", "prod", "id"},
		{"--json", "ssh-compat", "-G", "prod"},
		{"ssh-compat", "--json", "-G", "prod"},
		{"ssh-compat"},
		{"ssh-compat", "prod"},
	} {
		h := newFullAppHarness(t, func(cfg *cli.AppConfig) { cfg.Catalog = cat }, nil)
		code := h.app.Run(context.Background(), args)
		if code != clikit.ExitSSHError || h.factoryCalls != 0 || h.stdout.Len() != 0 || h.stderr.Len() == 0 {
			t.Fatalf("args=%v expected exit 255, 0 calls, stderr-only: code=%d calls=%d out=%q err=%q",
				args, code, h.factoryCalls, h.stdout.String(), h.stderr.String())
		}
	}
}

func assertAppSSHCompatRemoteArgsFlow(t *testing.T, cat *i18n.Catalog) {
	t.Helper()
	for _, tc := range []struct {
		name string
		args []string
	}{
		{
			name: "direct_remote_json_lang_args",
			args: []string{"--policy", "strict_agent", "--dns-server", "1.1.1.1:53", "ssh-compat", "prod", "rsync", "--server", "--json", "--lang", "fr"},
		},
		{
			name: "post_root_dash_remote_json_lang_args",
			args: []string{"--policy", "strict_agent", "--dns-server", "1.1.1.1:53", "--", "ssh-compat", "prod", "rsync", "--server", "--json", "--lang", "fr"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertSingleCompatRemoteFlow(t, cat, tc.args)
		})
	}
}

func assertSingleCompatRemoteFlow(t *testing.T, cat *i18n.Catalog, args []string) {
	t.Helper()
	stub := &explicitCompatAppStub{}
	var stdout, stderr bytes.Buffer
	var gotInit clikit.EngineInitOptions
	app, aErr := cli.NewApp(cli.AppConfig{
		Catalog:       cat,
		DefaultLocale: domi18n.LocaleEn,
		Stdin:         strings.NewReader(""),
		Stdout:        &stdout,
		Stderr:        &stderr,
		EngineFactory: func(_ context.Context, opts clikit.EngineInitOptions) (clikit.EngineHandle, error) {
			gotInit = opts
			return clikit.EngineHandle{Session: stub}, nil
		},
	})
	if aErr != nil {
		t.Fatalf("NewApp: %v", aErr)
	}
	code := app.Run(context.Background(), args)
	if code != clikit.ExitOK || stdout.Len() != 0 || stderr.Len() != 0 {
		t.Fatalf("app.Run(%v) failed: code=%d out=%q err=%q", args, code, stdout.String(), stderr.String())
	}
	if stub.explicitCalls != 1 || !slices.Equal(stub.lastExplicitReq.CommandArgs, []string{"rsync --server --json --lang fr"}) {
		t.Fatalf("explicit call mismatch: calls=%d args=%v", stub.explicitCalls, stub.lastExplicitReq.CommandArgs)
	}
	if !gotInit.DisableAutoRemember || gotInit.JSONOut ||
		gotInit.PolicyProfile != engine.PolicyProfileStrictAgent ||
		!slices.Equal(gotInit.DNSServers, []string{"1.1.1.1:53"}) {
		t.Fatalf("initOpts mismatch: %+v", gotInit)
	}
}
