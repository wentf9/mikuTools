//go:build unix

package main

import (
	"context"
	"io"
	"os"
	"testing"

	"go.uber.org/goleak"

	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/engine"
	"github.com/wentf9/xops-cli/internal/entry/cli"
	"github.com/wentf9/xops-cli/internal/i18n"
	"github.com/wentf9/xops-cli/internal/termstyle"
)

func TestWireRuntime_TTYBlockingForJSONAndStrictAgentNonTTY(t *testing.T) {
	defer goleak.VerifyNone(t)
	setupInitializedRootEnv(t)

	master, slave := openRealUnixPTYPair(t, 80, 24)
	defer func() {
		_ = slave.Close()
		_ = master.Close()
	}()
	devNull, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatalf("open %s: %v", os.DevNull, err)
	}
	defer func() { _ = devNull.Close() }()

	cases := []struct {
		name           string
		opts           cli.EngineInitOptions
		stdin          io.Reader
		stdout         io.Writer
		wantCanApprove bool
	}{
		{
			name:           "json_strict_agent_on_tty_blocks_tty",
			opts:           cli.EngineInitOptions{PolicyProfile: engine.PolicyProfileStrictAgent, JSONOut: true},
			stdin:          slave,
			stdout:         slave,
			wantCanApprove: false,
		},
		{
			name:           "json_strict_operator_on_tty_blocks_tty",
			opts:           cli.EngineInitOptions{PolicyProfile: engine.PolicyProfileStrictOperator, JSONOut: true},
			stdin:          slave,
			stdout:         slave,
			wantCanApprove: false,
		},
		{
			name:           "json_direct_operator_on_tty_blocks_tty",
			opts:           cli.EngineInitOptions{PolicyProfile: engine.PolicyProfileDirectOperator, JSONOut: true},
			stdin:          slave,
			stdout:         slave,
			wantCanApprove: false,
		},
		{
			name:           "strict_agent_non_tty_stdin_blocks_tty",
			opts:           cli.EngineInitOptions{PolicyProfile: engine.PolicyProfileStrictAgent},
			stdin:          devNull,
			stdout:         slave,
			wantCanApprove: false,
		},
		{
			name:           "strict_agent_interactive_tty_keeps_approval",
			opts:           cli.EngineInitOptions{PolicyProfile: engine.PolicyProfileStrictAgent},
			stdin:          slave,
			stdout:         slave,
			wantCanApprove: true,
		},
		{
			name:           "strict_operator_interactive_tty_keeps_approval",
			opts:           cli.EngineInitOptions{PolicyProfile: engine.PolicyProfileStrictOperator},
			stdin:          slave,
			stdout:         slave,
			wantCanApprove: true,
		},
		{
			name:           "direct_operator_interactive_tty_keeps_approval",
			opts:           cli.EngineInitOptions{PolicyProfile: engine.PolicyProfileDirectOperator},
			stdin:          slave,
			stdout:         slave,
			wantCanApprove: true,
		},
		{
			name:           "force_tty_blocked_on_tty_blocks_tty",
			opts:           cli.EngineInitOptions{PolicyProfile: engine.PolicyProfileDirectOperator, ForceTTYBlocked: true},
			stdin:          slave,
			stdout:         slave,
			wantCanApprove: false,
		},
	}

	ctx := context.Background()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assertWireTTYBlockCase(t, ctx, tc.opts, tc.stdin, tc.stdout, tc.wantCanApprove)
		})
	}

	t.Run("disable_auto_remember_on_tty_keeps_interaction_but_disables_remember", func(t *testing.T) {
		cat, cErr := i18n.LoadCatalog()
		if cErr != nil {
			t.Fatalf("LoadCatalog: %v", cErr)
		}
		rt, wErr := wireRuntimeWith(ctx, cli.EngineInitOptions{
			PolicyProfile:       engine.PolicyProfileDirectOperator,
			DisableAutoRemember: true,
		}, runtimeModeCLI, slave, slave, runtimeWireExtra{
			stderr: slave,
			loc:    cat.For(domi18n.LocaleEn),
		})
		if wErr != nil {
			t.Fatalf("wireRuntimeWith: %v", wErr)
		}
		defer func() {
			if cErr := rt.Close(ctx); cErr != nil {
				t.Errorf("rt.Close: %v", cErr)
			}
		}()
		if !rt.interaction.CanInteract() || !rt.interaction.CanApprove() {
			t.Fatal("DisableAutoRemember=true alone must keep interactive TTY unlock/approval available")
		}
		if rt.engineCfg.Storage.RememberPrompted != engine.RememberNever || rt.engineCfg.Storage.OnRememberNotice != nil {
			t.Fatalf("DisableAutoRemember=true must suppress remember prompt and notice: mode=%v notice=%v",
				rt.engineCfg.Storage.RememberPrompted, rt.engineCfg.Storage.OnRememberNotice != nil)
		}

		h, hErr := wireEngineWithColor(ctx, cli.EngineInitOptions{
			PolicyProfile:       engine.PolicyProfileDirectOperator,
			DisableAutoRemember: true,
		}, slave, slave, slave, cat, domi18n.LocaleEn, termstyle.HostCaps{})
		if hErr != nil {
			t.Fatalf("wireEngineWithColor: %v", hErr)
		}
		defer func() {
			if cErr := h.Close(ctx); cErr != nil {
				t.Errorf("h.Close: %v", cErr)
			}
		}()
		if h.InteractiveRememberActive {
			t.Fatal("wireEngineWithColor(DisableAutoRemember=true) on real TTY must set InteractiveRememberActive=false")
		}
	})
}

func assertWireTTYBlockCase(
	t *testing.T,
	ctx context.Context,
	opts cli.EngineInitOptions,
	stdin io.Reader,
	stdout io.Writer,
	wantCanApprove bool,
) {
	t.Helper()
	rt, err := wireRuntime(ctx, opts, runtimeModeCLI, stdin, stdout)
	if err != nil {
		t.Fatalf("wireRuntime: %v", err)
	}
	defer func() {
		if cErr := rt.Close(ctx); cErr != nil {
			t.Errorf("rt.Close: %v", cErr)
		}
	}()
	if rt.interaction == nil || rt.engineCfg.Security.Approver == nil {
		t.Fatal("CLI mode must still wire interaction and approver adapters")
	}
	if got := rt.interaction.CanApprove(); got != wantCanApprove {
		t.Fatalf("CanApprove() = %v, want %v", got, wantCanApprove)
	}
	if got := rt.interaction.CanInteract(); got != wantCanApprove {
		t.Fatalf("CanInteract() = %v, want %v", got, wantCanApprove)
	}
	if !wantCanApprove && rt.engineCfg.Storage.RememberPrompted != engine.RememberNever {
		t.Fatalf("RememberPrompted = %v, want RememberNever when TTY is blocked", rt.engineCfg.Storage.RememberPrompted)
	}
}
