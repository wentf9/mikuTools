package clikit_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"go.uber.org/goleak"

	"github.com/wentf9/xops-cli/core/domain/execution"
	"github.com/wentf9/xops-cli/core/engine"
	"github.com/wentf9/xops-cli/internal/entry/cli/clikit"
)

type noopRunner struct{}

func (noopRunner) RunSSH(context.Context, engine.RunSSHRequest) (execution.ExecutionOutcome, error) {
	out, _ := execution.NewOutcomeCompleted(execution.NewExitCode(0), false)
	return out, nil
}

func (noopRunner) Close(context.Context) error { return nil }

func TestRuntime_WithEngine_ScopesLegacyConfigHintPathAndRestores(t *testing.T) {
	defer goleak.VerifyNone(t)

	var stdout, stderr bytes.Buffer
	rt := &clikit.Runtime{
		Stdin:           strings.NewReader(""),
		Stdout:          &stdout,
		Stderr:          &stderr,
		ShutdownTimeout: time.Second,
		EngineFactory: func(context.Context, clikit.EngineInitOptions) (clikit.EngineHandle, error) {
			return clikit.EngineHandle{
				Session:              noopRunner{},
				LegacyConfigHintPath: "/srv/dynamic/xops_config.yaml",
			}, nil
		},
	}
	var seenInCallback string
	code := rt.WithEngine(context.Background(), clikit.EngineInitOptions{}, clikit.ExitGeneral, false, func(clikit.EngineClients) int {
		seenInCallback = rt.LegacyConfigHintPath
		return clikit.ExitOK
	})
	if code != clikit.ExitOK || seenInCallback != "/srv/dynamic/xops_config.yaml" {
		t.Fatalf("WithEngine 作用域内未透传 EngineHandle.LegacyConfigHintPath: code=%d seen=%q", code, seenInCallback)
	}
	if rt.LegacyConfigHintPath != "" {
		t.Fatalf("WithEngine 退出后必须复原 LegacyConfigHintPath，实际残留=%q", rt.LegacyConfigHintPath)
	}
	if !strings.Contains(stderr.String(), "/srv/dynamic/xops_config.yaml") {
		t.Fatalf("未抑制时 stderr 应打印旧版配置提示: %q", stderr.String())
	}

	stderr.Reset()
	rt.LegacyConfigHintPath = "/orig/xops_config.yaml"
	rt.SuppressLegacyHint = true
	seenInCallback = ""
	code = rt.WithEngine(context.Background(), clikit.EngineInitOptions{}, clikit.ExitGeneral, false, func(clikit.EngineClients) int {
		seenInCallback = rt.LegacyConfigHintPath
		return clikit.ExitOK
	})
	if code != clikit.ExitOK || seenInCallback != "/srv/dynamic/xops_config.yaml" || stderr.Len() != 0 {
		t.Fatalf("SuppressLegacyHint 场景异常: code=%d seen=%q stderr=%q", code, seenInCallback, stderr.String())
	}
	if rt.LegacyConfigHintPath != "/orig/xops_config.yaml" {
		t.Fatalf("WithEngine 退出后未复原原有 LegacyConfigHintPath: got=%q", rt.LegacyConfigHintPath)
	}
}

func TestRuntime_WithEngineExactFailCode_AllFourFailurePaths(t *testing.T) {
	defer goleak.VerifyNone(t)

	t.Run("not_configured_returns_exact_fail_code", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		var seenOpts clikit.EngineInitOptions
		rt := &clikit.Runtime{
			Stdin:           strings.NewReader(""),
			Stdout:          &stdout,
			Stderr:          &stderr,
			ShutdownTimeout: time.Second,
			EngineFactory: func(_ context.Context, opts clikit.EngineInitOptions) (clikit.EngineHandle, error) {
				seenOpts = opts
				return clikit.EngineHandle{}, clikit.ErrNotConfigured
			},
		}
		code := rt.WithEngineExactFailCode(context.Background(), clikit.EngineInitOptions{
			JSONOut:             true,
			DisableAutoRemember: true,
			ForceTTYBlocked:     true,
		}, clikit.ExitSSHError, func(clikit.EngineClients) int {
			t.Fatal("callback must not execute on ErrNotConfigured")
			return clikit.ExitOK
		})
		if code != clikit.ExitSSHError {
			t.Fatalf("ErrNotConfigured exit code = %d, want %d", code, clikit.ExitSSHError)
		}
		if stdout.Len() != 0 || stderr.Len() == 0 {
			t.Fatalf("expected stderr-only diagnostic: stdout=%q stderr=%q", stdout.String(), stderr.String())
		}
		if seenOpts.JSONOut || !seenOpts.DisableAutoRemember || !seenOpts.ForceTTYBlocked {
			t.Fatalf("EngineInitOptions mismatch: %+v", seenOpts)
		}
	})

	t.Run("empty_clients_returns_exact_fail_code_and_closes_handle", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		closed := false
		rt := &clikit.Runtime{
			Stdin:           strings.NewReader(""),
			Stdout:          &stdout,
			Stderr:          &stderr,
			ShutdownTimeout: time.Second,
			EngineFactory: func(context.Context, clikit.EngineInitOptions) (clikit.EngineHandle, error) {
				return clikit.EngineHandle{
					Close: func(context.Context) error {
						closed = true
						return nil
					},
				}, nil
			},
		}
		code := rt.WithEngineExactFailCode(context.Background(), clikit.EngineInitOptions{}, clikit.ExitSSHError, func(clikit.EngineClients) int {
			t.Fatal("callback must not execute when clients are empty")
			return clikit.ExitOK
		})
		if code != clikit.ExitSSHError || !closed || stdout.Len() != 0 || stderr.Len() == 0 {
			t.Fatalf("empty clients path mismatch: code=%d closed=%v stdout=%q stderr=%q", code, closed, stdout.String(), stderr.String())
		}
	})

	t.Run("factory_error_returns_exact_fail_code", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		rt := &clikit.Runtime{
			Stdin:           strings.NewReader(""),
			Stdout:          &stdout,
			Stderr:          &stderr,
			ShutdownTimeout: time.Second,
			EngineFactory: func(context.Context, clikit.EngineInitOptions) (clikit.EngineHandle, error) {
				return clikit.EngineHandle{}, engine.ErrAuthFailed
			},
		}
		code := rt.WithEngineExactFailCode(context.Background(), clikit.EngineInitOptions{}, clikit.ExitSSHError, func(clikit.EngineClients) int {
			t.Fatal("callback must not execute on factory error")
			return clikit.ExitOK
		})
		if code != clikit.ExitSSHError || stdout.Len() != 0 || stderr.Len() == 0 {
			t.Fatalf("factory error path mismatch: code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
		}
	})

	t.Run("close_error_returns_exact_fail_code_and_preserves_nonzero_cb_code", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		rt := &clikit.Runtime{
			Stdin:           strings.NewReader(""),
			Stdout:          &stdout,
			Stderr:          &stderr,
			ShutdownTimeout: time.Second,
			EngineFactory: func(context.Context, clikit.EngineInitOptions) (clikit.EngineHandle, error) {
				return clikit.EngineHandle{
					Session: noopRunner{},
					Close: func(context.Context) error {
						return errors.New("close boom")
					},
				}, nil
			},
		}
		code := rt.WithEngineExactFailCode(context.Background(), clikit.EngineInitOptions{}, clikit.ExitSSHError, func(clikit.EngineClients) int {
			return clikit.ExitOK
		})
		if code != clikit.ExitSSHError || stdout.Len() != 0 || !strings.Contains(stderr.String(), "close boom") {
			t.Fatalf("close error on ExitOK mismatch: code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
		}

		stdout.Reset()
		stderr.Reset()
		codeNonZero := rt.WithEngineExactFailCode(context.Background(), clikit.EngineInitOptions{}, clikit.ExitSSHError, func(clikit.EngineClients) int {
			return 42
		})
		if codeNonZero != 42 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "close boom") {
			t.Fatalf("close error on nonzero callback mismatch: code=%d stdout=%q stderr=%q", codeNonZero, stdout.String(), stderr.String())
		}
	})

	t.Run("canceled_context_returns_exact_fail_code_without_factory_call", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		called := false
		rt := &clikit.Runtime{
			Stdin:           strings.NewReader(""),
			Stdout:          &stdout,
			Stderr:          &stderr,
			ShutdownTimeout: time.Second,
			EngineFactory: func(context.Context, clikit.EngineInitOptions) (clikit.EngineHandle, error) {
				called = true
				return clikit.EngineHandle{}, nil
			},
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		code := rt.WithEngineExactFailCode(ctx, clikit.EngineInitOptions{}, clikit.ExitSSHError, func(clikit.EngineClients) int {
			return clikit.ExitOK
		})
		if code != clikit.ExitSSHError || called || stdout.Len() != 0 || stderr.Len() == 0 {
			t.Fatalf("canceled ctx path mismatch: code=%d called=%v stdout=%q stderr=%q", code, called, stdout.String(), stderr.String())
		}
	})
}
