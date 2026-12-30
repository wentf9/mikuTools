package engine_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"go.uber.org/goleak"
	"golang.org/x/crypto/ssh"

	"github.com/wentf9/xops-cli/core/conc"
	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/domain/execution"
	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/domain/inventory"
	"github.com/wentf9/xops-cli/core/domain/option"
	"github.com/wentf9/xops-cli/core/engine"
)

type largePayloadLoopbackSSH struct {
	hostSigner ssh.Signer
	clientPub  ssh.PublicKey
	payload    []byte
	nursery    *conc.Nursery
	dialCount  atomic.Int32
}

func (s *largePayloadLoopbackSSH) dialFunc() engine.DialContextFunc {
	return func(ctx context.Context, _, _ string) (net.Conn, error) {
		s.dialCount.Add(1)
		var lc net.ListenConfig
		ln, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
		if err != nil {
			return nil, err
		}
		if err := s.nursery.Go(func(context.Context) error {
			defer func() { _ = ln.Close() }()
			srvConn, aErr := ln.Accept()
			if aErr != nil {
				return nil
			}
			s.serve(srvConn)
			return nil
		}); err != nil {
			_ = ln.Close()
			return nil, err
		}
		var nd net.Dialer
		cliConn, err := nd.DialContext(ctx, "tcp", ln.Addr().String())
		if err != nil {
			_ = ln.Close()
			return nil, err
		}
		return cliConn, nil
	}
}

func (s *largePayloadLoopbackSSH) serve(srvConn net.Conn) {
	defer func() { _ = srvConn.Close() }()
	cfg := &ssh.ServerConfig{
		PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if bytes.Equal(key.Marshal(), s.clientPub.Marshal()) {
				return &ssh.Permissions{}, nil
			}
			return nil, errors.New("unauthorized key")
		},
	}
	cfg.AddHostKey(s.hostSigner)
	sc, chans, reqs, err := ssh.NewServerConn(srvConn, cfg)
	if err != nil {
		return
	}
	defer func() { _ = sc.Close() }()
	_ = conc.RunWait(context.Background(), func(_ context.Context, n *conc.Nursery) error {
		_ = n.Go(func(context.Context) error { ssh.DiscardRequests(reqs); return nil })
		for nc := range chans {
			s.acceptSessionChan(n, nc)
		}
		return nil
	})
}

func (s *largePayloadLoopbackSSH) acceptSessionChan(n *conc.Nursery, nc ssh.NewChannel) {
	ch, creqs, err := nc.Accept()
	if err != nil {
		return
	}
	_ = n.Go(func(context.Context) error {
		defer func() { _ = ch.Close() }()
		for r := range creqs {
			if r.WantReply {
				_ = r.Reply(true, nil)
			}
			if r.Type != "exec" {
				continue
			}
			_, _ = ch.Write(s.payload)
			var status [4]byte
			binary.BigEndian.PutUint32(status[:], 0)
			_, _ = ch.SendRequest("exit-status", false, status[:])
			_ = ch.CloseWrite()
			return nil
		}
		return nil
	})
}

func TestEngine_ExplicitCLIUnboundedOutputAndGuards(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	rig := newLoopbackRigBase(t, false)
	clientPub, keyPath := writeTestKeyInRoot(t, rig.rootFS, rig.sshDir, "id_unbounded")
	hostSigner, _ := generateEd25519TestSigner(t)

	const payloadSize = 5 << 20 // 5 MiB > DefaultMaxOutputBytes (4 MiB)
	payload := make([]byte, payloadSize)
	for i := range payload {
		payload[i] = byte((i*41 + 9) & 0xff)
	}
	srvNursery, err := conc.NewNursery(ctx)
	if err != nil {
		t.Fatalf("NewNursery: %v", err)
	}
	defer func() { _ = srvNursery.Close() }()
	srv := &largePayloadLoopbackSSH{hostSigner: hostSigner, clientPub: clientPub, payload: payload, nursery: srvNursery}

	eng, err := engine.New(engine.Config{
		Security: engine.SecurityConfig{
			Profile:    engine.PolicyProfileDirectOperator,
			Guardrail:  engine.DefaultGuardrailConfig(),
			AuditSink:  rig.auditSink,
			Reconciler: rig.cluster,
		},
		Runtime: engine.RuntimeConfig{
			Clock:          rig.clk,
			Entropy:        rig.rng.Fork(),
			ScopedFS:       rig.rootFS,
			OperatorReadFS: rig.readFS,
			Env:            rig.env,
		},
		Network: engine.NetworkConfig{
			DialContext: srv.dialFunc(),
		},
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	defer closeEngineChecked(t, eng)

	cliOptsNoTTY := option.UnsetOptionLayer().
		WithIdentityFiles(mustIdentityPathList(t, keyPath)).
		WithIdentitiesOnly(true).
		WithStrictHostKeyChecking(option.StrictHostKeyCheckingAcceptNew).
		WithRequestTTY(option.RequestTTYNo)

	// 1. 守卫：UseNodePrivilegeDefault=true / PrivilegePolicy.IsSome() / 非 RequestTTYNo / ExplicitCLI=false 一律 fail-closed 拒绝且零拨号。
	sudoPol, err := inventory.NewPrivilegePolicy(inventory.PrivilegePolicySpec{Method: inventory.PrivilegePolicySudo})
	if err != nil {
		t.Fatalf("NewPrivilegePolicy: %v", err)
	}
	for _, tc := range []struct {
		name string
		req  engine.ExplicitSSHSessionRequest
		want domi18n.MessageID
	}{
		{
			name: "NonExplicitCLI",
			req: engine.ExplicitSSHSessionRequest{
				ExplicitCLI:     false,
				UnboundedOutput: true,
				TargetSpec:      "ops@127.0.0.1:22201",
				CLIOptions:      cliOptsNoTTY,
				Command:         "emit-5m",
			},
			want: domi18n.KeyCommonStateForbidden,
		},
		{
			name: "UseNodePrivilegeDefault",
			req: engine.ExplicitSSHSessionRequest{
				ExplicitCLI:             true,
				UnboundedOutput:         true,
				UseNodePrivilegeDefault: true,
				TargetSpec:              "ops@127.0.0.1:22201",
				CLIOptions:              cliOptsNoTTY,
				RequestTTY:              engine.RequestTTYNo,
				Command:                 "emit-5m",
			},
			want: domi18n.KeyCommonMutuallyExclusive,
		},
		{
			name: "ExplicitPrivilegePolicy",
			req: engine.ExplicitSSHSessionRequest{
				ExplicitCLI:     true,
				UnboundedOutput: true,
				PrivilegePolicy: algebraic.Some(sudoPol),
				TargetSpec:      "ops@127.0.0.1:22201",
				CLIOptions:      cliOptsNoTTY,
				RequestTTY:      engine.RequestTTYNo,
				Command:         "emit-5m",
			},
			want: domi18n.KeyCommonMutuallyExclusive,
		},
		{
			name: "RequestTTYYes",
			req: engine.ExplicitSSHSessionRequest{
				ExplicitCLI:     true,
				UnboundedOutput: true,
				TargetSpec:      "ops@127.0.0.1:22201",
				CLIOptions:      cliOptsNoTTY,
				RequestTTY:      engine.RequestTTYYes,
				Command:         "emit-5m",
			},
			want: domi18n.KeyCommonMutuallyExclusive,
		},
	} {
		out, rErr := eng.Session().RunExplicitSSHSession(ctx, tc.req)
		if !errors.Is(rErr, engine.ErrInvalidRequest) || !domi18n.HasErrorID(rErr, tc.want) || out.Kind() != execution.OutcomeKindNotStarted {
			t.Fatalf("%s: 期望 ErrInvalidRequest(%s)+NotStarted，实际 out=%#v err=%v", tc.name, tc.want, out, rErr)
		}
	}
	if srv.dialCount.Load() != 0 {
		t.Fatalf("守卫拦截路径严禁产生拨号，实际 dialCount=%d", srv.dialCount.Load())
	}

	// 2. UnboundedOutput=false 仍严格截断于默认 4 MiB。
	var boundedOut bytes.Buffer
	outB, err := eng.Session().RunExplicitSSHSession(ctx, engine.ExplicitSSHSessionRequest{
		ExplicitCLI: true,
		TargetSpec:  "ops@127.0.0.1:22201",
		CLIOptions:  cliOptsNoTTY,
		RequestTTY:  engine.RequestTTYNo,
		Command:     "emit-5m",
		Stdout:      &boundedOut,
	})
	if err != nil {
		t.Fatalf("RunExplicitSSHSession(bounded): %v", err)
	}
	compB, ok := outB.(*execution.OutcomeCompleted)
	if !ok || !compB.Succeeded() || !compB.Truncated() || uint64(boundedOut.Len()) != execution.DefaultMaxOutputBytes {
		t.Fatalf("有界模式期望 OutcomeCompleted(0, truncated=true, len=%d)，实际 out=%#v len=%d", execution.DefaultMaxOutputBytes, outB, boundedOut.Len())
	}

	// 3. UnboundedOutput=true 经真实 remotesess 无损透传 >4 MiB 负载。
	var unboundedOut bytes.Buffer
	outU, err := eng.Session().RunExplicitSSHSession(ctx, engine.ExplicitSSHSessionRequest{
		ExplicitCLI:     true,
		UnboundedOutput: true,
		TargetSpec:      "ops@127.0.0.1:22201",
		CLIOptions:      cliOptsNoTTY,
		RequestTTY:      engine.RequestTTYNo,
		Command:         "emit-5m",
		Stdout:          &unboundedOut,
	})
	if err != nil {
		t.Fatalf("RunExplicitSSHSession(unbounded): %v", err)
	}
	compU, ok := outU.(*execution.OutcomeCompleted)
	if !ok || !compU.Succeeded() || compU.Truncated() {
		t.Fatalf("UnboundedOutput=true 期望 OutcomeCompleted(0, truncated=false)，实际 out=%#v", outU)
	}
	if !bytes.Equal(unboundedOut.Bytes(), payload) {
		t.Fatalf("UnboundedOutput=true 字节不匹配: got=%d, want=%d", unboundedOut.Len(), len(payload))
	}
}
