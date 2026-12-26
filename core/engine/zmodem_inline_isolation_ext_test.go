package engine_test

import (
	"context"
	"testing"

	"go.uber.org/goleak"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/domain/security"
	domzmodem "github.com/wentf9/xops-cli/core/domain/zmodem"
	"github.com/wentf9/xops-cli/core/engine"
	"github.com/wentf9/xops-cli/core/engine/internal/assembly"
	"github.com/wentf9/xops-cli/core/events"
	"github.com/wentf9/xops-cli/core/internal/gate"
	"github.com/wentf9/xops-cli/core/internal/pool"
	"github.com/wentf9/xops-cli/core/internal/sim"
	uczmodem "github.com/wentf9/xops-cli/core/internal/usecase/zmodem"
)

func TestEngine_ZModemInlineWiringAndMCPSandboxIsolation(t *testing.T) {
	defer goleak.VerifyNone(t)
	clk := sim.NewSimClock(sim.DefaultBaseTime())
	rng := sim.NewSeededRand(20261227)
	bus, err := events.NewSystemBus(events.SystemBusConfig{DefaultSubscriberBuffer: 64})
	if err != nil {
		t.Fatalf("NewSystemBus: %v", err)
	}
	defer bus.Close()

	auditClust := sim.NewSimAuditCluster()
	auditSink, err := auditClust.NewSinkFromEntropy(rng.Fork())
	if err != nil {
		t.Fatalf("NewSinkFromEntropy: %v", err)
	}
	defer func() { _ = auditSink.Close() }()

	dialer := sim.NewSimDialer(clk, rng.Fork())
	p, err := pool.NewPool(context.Background(), pool.PoolConfig{
		Dialer:  dialer,
		Clock:   clk,
		Entropy: rng.Fork(),
		Bus:     bus,
	})
	if err != nil {
		t.Fatalf("NewPool: %v", err)
	}
	defer func() { _ = p.Close() }()

	pol, err := gate.NewGuardrailPolicy(gate.GuardrailPolicySpec{ApprovalThreshold: security.RiskDangerous})
	if err != nil {
		t.Fatalf("NewGuardrailPolicy: %v", err)
	}
	g, err := gate.NewGate(gate.GateConfig{
		Profile:   gate.PolicyProfileDirectOperator,
		Policy:    pol,
		AuditSink: auditSink,
		Clock:     clk,
		Entropy:   rng.Fork(),
		SystemBus: bus,
	})
	if err != nil {
		t.Fatalf("NewGate: %v", err)
	}

	scopedFS := sim.NewSimScopedRootFS(clk)
	readFS := sim.NewSimOperatorReadFS()
	services, err := assembly.AssembleServices(assembly.ServicesWireInput{
		Gate: g,
		Pool: p,
		Bus:  bus,
		Runtime: assembly.RuntimeConfig{
			Clock:          clk,
			Entropy:        rng.Fork(),
			ScopedFS:       scopedFS,
			OperatorReadFS: readFS,
		},
		Storage: assembly.StorageConfig{
			ZModem: algebraic.Some(domzmodem.DefaultConfig()),
		},
		Limits: assembly.LimitsConfig{
			MaxJumpDepth:                 4,
			TransferDefaultChunkSize:     64 << 10,
			TransferDefaultMaxReadBytes:  16 << 20,
			TransferDefaultConcurrency:   2,
			AutomationDefaultConcurrency: 2,
			AutomationMaxScriptBytes:     64 << 10,
			AutomationMaxTemplateBytes:   64 << 10,
			AutomationMaxCopyBytes:       64 << 10,
		},
	})
	if err != nil {
		t.Fatalf("AssembleServices: %v", err)
	}
	if services.ZModem == nil || !services.ZModem.IsValid() {
		t.Fatal("expected ZModem service initialized")
	}
	if services.Session == nil || services.MCPSession == nil {
		t.Fatal("expected Session and MCPSession initialized")
	}

	// Verify ZModemOverride is wired cleanly on engine request structs.
	ov, err := domzmodem.NewSessionOverride(domzmodem.SessionOverrideSpec{
		Enabled: algebraic.Some(false),
	})
	if err != nil {
		t.Fatalf("NewSessionOverride: %v", err)
	}
	_ = engine.ExplicitSSHSessionRequest{ZModemOverride: algebraic.Some(ov)}
	_ = engine.InteractiveSSHRequest{ZModemOverride: algebraic.Some(ov)}
	_ = engine.PrivilegeExecRequest{ZModemOverride: algebraic.Some(ov)}

	// Verify strict_agent profile physically disables inline ZMODEM even when ZModem service exists.
	gStrict, err := gate.NewGate(gate.GateConfig{
		Profile:   gate.PolicyProfileStrictAgent,
		Policy:    pol,
		AuditSink: auditSink,
		Clock:     clk,
		Entropy:   rng.Fork(),
		SystemBus: bus,
	})
	if err != nil {
		t.Fatalf("NewGate(strict_agent): %v", err)
	}
	strictServices, err := assembly.AssembleServices(assembly.ServicesWireInput{
		Gate: gStrict,
		Pool: p,
		Bus:  bus,
		Runtime: assembly.RuntimeConfig{
			Clock:          clk,
			Entropy:        rng.Fork(),
			ScopedFS:       scopedFS,
			OperatorReadFS: readFS,
		},
		Storage: assembly.StorageConfig{
			ZModem: algebraic.Some(domzmodem.DefaultConfig()),
		},
		Limits: assembly.LimitsConfig{
			MaxJumpDepth:                 4,
			TransferDefaultChunkSize:     64 << 10,
			TransferDefaultMaxReadBytes:  16 << 20,
			TransferDefaultConcurrency:   2,
			AutomationDefaultConcurrency: 2,
			AutomationMaxScriptBytes:     64 << 10,
			AutomationMaxTemplateBytes:   64 << 10,
			AutomationMaxCopyBytes:       64 << 10,
		},
	})
	if err != nil {
		t.Fatalf("AssembleServices(strict_agent): %v", err)
	}
	h, err := strictServices.ZModem.NewInlineHandler(uczmodem.InlineSessionSpec{
		NodeID: "web-01",
	})
	if err != nil {
		t.Fatalf("NewInlineHandler under strict_agent: %v", err)
	}
	if h != nil {
		t.Fatal("expected nil InlineHandler under PolicyProfileStrictAgent")
	}
	var _ = strictServices.ZModem.FilePicker()
}
