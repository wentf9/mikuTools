package dial

import (
	"context"
	"errors"
	"testing"

	"github.com/wentf9/xops-cli/core/ports"
)

func TestClassifyHandshakeErr(t *testing.T) {
	ctx := context.Background()

	authCases := []struct {
		name string
		raw  error
	}{
		{
			name: "openssh_too_many_auth_failures",
			raw:  errors.New(`ssh: handshake failed: ssh: disconnect, reason 2: "Too many authentication failures"`),
		},
		{
			name: "openssh_legacy_too_many_auth_failures_with_user",
			raw:  errors.New(`ssh: handshake failed: ssh: disconnect, reason 2: "Too many authentication failures for root"`),
		},
		{
			name: "xcrypto_server_too_many_auth_failures",
			raw:  errors.New(`ssh: handshake failed: ssh: disconnect, reason 2: "too many authentication failures"`),
		},
		{
			name: "xcrypto_client_too_many_auth_attempts",
			raw:  errors.New(`ssh: handshake failed: ssh: too many authentication attempts (65), aborting`),
		},
		{
			name: "xcrypto_server_too_many_auth_attempts",
			raw:  errors.New(`ssh: handshake failed: ssh: disconnect, reason 2: "too many authentication attempts"`),
		},
		{
			name: "rfc4253_no_more_auth_methods_available",
			raw:  errors.New(`ssh: handshake failed: ssh: disconnect, reason 14: "No more authentication methods available"`),
		},
		{
			name: "unable_to_authenticate",
			raw:  errors.New(`ssh: handshake failed: ssh: unable to authenticate, attempted methods [none publickey], no supported methods remain`),
		},
	}
	for _, tc := range authCases {
		t.Run(tc.name, func(t *testing.T) {
			got := classifyHandshakeErr(ctx, tc.raw)
			if !errors.Is(got, ports.ErrAuthFailed) {
				t.Fatalf("classifyHandshakeErr(%q) = %v, want ErrAuthFailed", tc.raw, got)
			}
			if errors.Is(got, ports.ErrDialFailed) {
				t.Fatalf("classifyHandshakeErr(%q) = %v, must not match ErrDialFailed", tc.raw, got)
			}
		})
	}

	dialCases := []struct {
		name string
		raw  error
	}{
		{
			name: "non_auth_reason_2_protocol_error",
			raw:  errors.New(`ssh: handshake failed: ssh: disconnect, reason 2: "Protocol error"`),
		},
		{
			name: "kex_no_common_algorithm",
			raw:  errors.New(`ssh: handshake failed: ssh: no common algorithm for key exchange`),
		},
		{
			name: "eof",
			raw:  errors.New(`ssh: handshake failed: EOF`),
		},
	}
	for _, tc := range dialCases {
		t.Run(tc.name, func(t *testing.T) {
			got := classifyHandshakeErr(ctx, tc.raw)
			if !errors.Is(got, ports.ErrDialFailed) {
				t.Fatalf("classifyHandshakeErr(%q) = %v, want ErrDialFailed", tc.raw, got)
			}
			if errors.Is(got, ports.ErrAuthFailed) {
				t.Fatalf("classifyHandshakeErr(%q) = %v, must not match ErrAuthFailed", tc.raw, got)
			}
		})
	}

	t.Run("preserves_hostkey_sentinel", func(t *testing.T) {
		got := classifyHandshakeErr(ctx, ports.ErrHostKeyMismatch)
		if !errors.Is(got, ports.ErrHostKeyMismatch) {
			t.Fatalf("got %v, want ErrHostKeyMismatch", got)
		}
	})

	t.Run("prefers_context_cause", func(t *testing.T) {
		cctx, cancel := context.WithCancelCause(ctx)
		cancel(context.DeadlineExceeded)
		got := classifyHandshakeErr(cctx, errors.New(`ssh: handshake failed: ssh: disconnect, reason 2: "Too many authentication failures"`))
		if !errors.Is(got, context.DeadlineExceeded) {
			t.Fatalf("got %v, want context.DeadlineExceeded", got)
		}
	})
}
