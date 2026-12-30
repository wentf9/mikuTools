package session

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"testing"

	"go.uber.org/goleak"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/domain/execution"
	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/domain/inventory"
	"github.com/wentf9/xops-cli/core/domain/netaddr"
	"github.com/wentf9/xops-cli/core/domain/option"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	"github.com/wentf9/xops-cli/core/domain/plan"
	"github.com/wentf9/xops-cli/core/domain/security"
	"github.com/wentf9/xops-cli/core/events"
	"github.com/wentf9/xops-cli/core/internal/gate"
	"github.com/wentf9/xops-cli/core/internal/pool"
	"github.com/wentf9/xops-cli/core/internal/sim"
	"github.com/wentf9/xops-cli/core/internal/usecase/session/internal/sessplan"
	"github.com/wentf9/xops-cli/core/internal/usecase/session/internal/sesspriv"
	"github.com/wentf9/xops-cli/core/internal/usecase/session/internal/sessrt"
	"github.com/wentf9/xops-cli/core/ports"
)

type spyUnboundedDialer struct {
	mu          sync.Mutex
	dialCount   int
	lastStreams ports.ExecStreams
}

func (d *spyUnboundedDialer) DialHop(_ context.Context, hop plan.HopSpec, dig plan.HopDigest, _ ports.TransportConn) (ports.TransportConn, error) {
	d.mu.Lock()
	d.dialCount++
	d.mu.Unlock()
	return &spyUnboundedConn{d: d, dig: dig, ep: hop.Endpoint()}, nil
}

type spyUnboundedConn struct {
	d   *spyUnboundedDialer
	dig plan.HopDigest
	ep  netaddr.Endpoint
}

func (c *spyUnboundedConn) HopDigest() plan.HopDigest           { return c.dig }
func (c *spyUnboundedConn) Endpoint() netaddr.Endpoint          { return c.ep }
func (c *spyUnboundedConn) IsAlive() bool                       { return true }
func (c *spyUnboundedConn) SendKeepalive(context.Context) error { return nil }
func (c *spyUnboundedConn) Close() error                        { return nil }
func (c *spyUnboundedConn) OpenRemoteFS(context.Context) (ports.RemoteFSPort, error) {
	return nil, ports.ErrUnsupported
}
func (c *spyUnboundedConn) DialTCP(context.Context, netaddr.HostPort) (net.Conn, error) {
	return nil, ports.ErrUnsupported
}
func (c *spyUnboundedConn) ListenTCP(context.Context, string) (net.Listener, error) {
	return nil, ports.ErrUnsupported
}
func (c *spyUnboundedConn) DialStreamLocal(context.Context, pathalg.RemotePath) (net.Conn, error) {
	return nil, ports.ErrUnsupported
}
func (c *spyUnboundedConn) ListenStreamLocal(context.Context, pathalg.RemotePath) (net.Listener, error) {
	return nil, ports.ErrUnsupported
}
func (c *spyUnboundedConn) OpenTUN(context.Context, ports.TUNSpec) (io.ReadWriteCloser, error) {
	return nil, ports.ErrUnsupported
}
func (c *spyUnboundedConn) OpenSession(context.Context) (ports.RemoteSession, error) {
	return &spyUnboundedSession{d: c.d}, nil
}

type spyUnboundedSession struct{ d *spyUnboundedDialer }

func (*spyUnboundedSession) StdinPipe() (io.WriteCloser, error)                  { return nil, ports.ErrUnsupported }
func (*spyUnboundedSession) StdoutPipe() (io.Reader, error)                      { return nil, ports.ErrUnsupported }
func (*spyUnboundedSession) StderrPipe() (io.Reader, error)                      { return nil, ports.ErrUnsupported }
func (*spyUnboundedSession) ResizePTY(context.Context, ports.TerminalSize) error { return nil }
func (*spyUnboundedSession) Signal(context.Context, string) error                { return nil }
func (*spyUnboundedSession) Close() error                                        { return nil }
func (s *spyUnboundedSession) Start(_ context.Context, _ execution.CommandPlan, streams ports.ExecStreams) error {
	s.d.mu.Lock()
	s.d.lastStreams = streams
	s.d.mu.Unlock()
	return nil
}
func (s *spyUnboundedSession) StartShell(_ context.Context, streams ports.ExecStreams) error {
	s.d.mu.Lock()
	s.d.lastStreams = streams
	s.d.mu.Unlock()
	return nil
}
func (*spyUnboundedSession) Wait(context.Context) (execution.ExecutionOutcome, error) {
	return execution.NewOutcomeCompleted(execution.NewExitCode(0), false)
}

func newUnboundedTestService(t *testing.T, dialer ports.DialerPort) (*Service, func()) {
	t.Helper()
	clk := sim.NewSimClock(sim.DefaultBaseTime())
	rng := sim.NewSeededRand(20261230)
	cluster := sim.NewSimAuditCluster()
	auditSink, err := cluster.NewSinkFromEntropy(rng)
	if err != nil {
		t.Fatalf("NewSinkFromEntropy: %v", err)
	}
	bus, err := events.NewSystemBus(events.SystemBusConfig{DefaultSubscriberBuffer: 16})
	if err != nil {
		t.Fatalf("NewSystemBus: %v", err)
	}
	p, err := pool.NewPool(context.Background(), pool.PoolConfig{
		Dialer:  dialer,
		Clock:   clk,
		Entropy: rng.Fork(),
		Bus:     bus,
	})
	if err != nil {
		bus.Close()
		t.Fatalf("NewPool: %v", err)
	}
	pol, err := gate.NewGuardrailPolicy(gate.GuardrailPolicySpec{ApprovalThreshold: security.RiskModerate})
	if err != nil {
		_ = p.Close()
		bus.Close()
		t.Fatalf("NewGuardrailPolicy: %v", err)
	}
	g, err := gate.NewGate(gate.GateConfig{
		Profile:    gate.PolicyProfileDirectOperator,
		Policy:     pol,
		AuditSink:  auditSink,
		Reconciler: cluster,
		Clock:      clk,
		Entropy:    rng.Fork(),
		SystemBus:  bus,
		OnHalt:     func(info gate.HaltInfo) { p.GateHalted(info.Cause()) },
	})
	if err != nil {
		_ = p.Close()
		bus.Close()
		t.Fatalf("NewGate: %v", err)
	}
	var zeroID ports.LocalIdentityInfo
	svc, err := NewService(ServiceConfig{
		Gate:  g,
		Pool:  p,
		Clock: clk,
		Env:   sim.NewSimEnvPort(map[string]string{"LANG": "C.UTF-8"}, zeroID),
	})
	if err != nil {
		_ = p.Close()
		bus.Close()
		t.Fatalf("NewService: %v", err)
	}
	return svc, func() {
		_ = p.Close()
		bus.Close()
	}
}

func mustInternalTestPlanAndPolicy(t *testing.T, layer option.OptionLayer) (plan.SealedConnectionPlan, option.EffectivePolicy) {
	t.Helper()
	ep, err := netaddr.ParseEndpoint("10.88.0.10:22")
	if err != nil {
		t.Fatalf("ParseEndpoint: %v", err)
	}
	pol, err := option.ResolveEffectivePolicy(option.OriginManaged, ep, option.UnsetOptionLayer(), layer, option.UnsetOptionLayer(), option.UnsetOptionLayer())
	if err != nil {
		t.Fatalf("ResolveEffectivePolicy: %v", err)
	}
	user, err := option.ParseUsername("ops")
	if err != nil {
		t.Fatalf("ParseUsername: %v", err)
	}
	auth, err := inventory.NewAuthAgent(algebraic.None[inventory.AgentSpec]())
	if err != nil {
		t.Fatalf("NewAuthAgent: %v", err)
	}
	hop, err := plan.NewHopSpecFromAuth(0, "node-1", user, auth, pol)
	if err != nil {
		t.Fatalf("NewHopSpecFromAuth: %v", err)
	}
	pl, err := plan.SealConnectionPlan(hop)
	if err != nil {
		t.Fatalf("SealConnectionPlan: %v", err)
	}
	return pl, pol
}

func TestSession_UnboundedOutputGuardsAndPropagation(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx := context.Background()

	dialer := &spyUnboundedDialer{}
	svc, cleanup := newUnboundedTestService(t, dialer)
	defer cleanup()

	cmd, err := execution.NewCommandPlan(execution.CommandPlanSpec{
		Kind:    execution.PlanKindCommand,
		Profile: execution.DefaultServerLaunchProfile(),
		Command: "rsync --server -vlogDtpr . /tmp/dst",
	})
	if err != nil {
		t.Fatalf("NewCommandPlan: %v", err)
	}

	// 1. 合法 ExplicitCLI + RequestTTYNo + 无提权 -> 透传 UnboundedOutput=true 至 ports.ExecStreams。
	noTTYLayer := option.UnsetOptionLayer().WithRequestTTY(option.RequestTTYNo)
	pl, noTTYPol := mustInternalTestPlanAndPolicy(t, noTTYLayer)
	out, err := svc.RunExplicitSSHSession(ctx, ExplicitSSHSessionRequest{
		ExplicitCLI:     true,
		UnboundedOutput: true,
		Plan:            pl,
		Policy:          noTTYPol,
		ExplicitCommand: algebraic.Some(cmd),
		Risk:            algebraic.Some(security.RiskSafe),
	})
	if err != nil || out.Kind() != execution.OutcomeKindCompleted {
		t.Fatalf("合法 UnboundedOutput 会话期望成功，实际 out=%#v err=%v", out, err)
	}
	if !dialer.lastStreams.UnboundedOutput {
		t.Fatal("UnboundedOutput=true 未透传至 ports.ExecStreams")
	}

	// 2. 默认 UnboundedOutput=false -> ports.ExecStreams.UnboundedOutput 保持 fail-closed false。
	if _, err := svc.RunExplicitSSHSession(ctx, ExplicitSSHSessionRequest{
		ExplicitCLI:     true,
		Plan:            pl,
		Policy:          noTTYPol,
		ExplicitCommand: algebraic.Some(cmd),
		Risk:            algebraic.Some(security.RiskSafe),
	}); err != nil {
		t.Fatalf("默认有界会话失败: %v", err)
	}
	if dialer.lastStreams.UnboundedOutput {
		t.Fatal("默认 UnboundedOutput 必须保持 fail-closed false")
	}

	// 3. ssh_policy.go 守卫：非 RequestTTYNo（含 Unset/Auto/Yes/Force）一律 fail-closed 拒绝且零拨号。
	_, unsetTTYPol := mustInternalTestPlanAndPolicy(t, option.UnsetOptionLayer())
	dialsBefore := dialer.dialCount
	for _, tc := range []struct {
		name string
		tty  RequestTTYMode
		pol  option.EffectivePolicy
	}{
		{"Unset", RequestTTYUnset, unsetTTYPol},
		{"Auto", RequestTTYAuto, unsetTTYPol},
		{"Yes", RequestTTYYes, noTTYPol},
		{"Force", RequestTTYForce, noTTYPol},
	} {
		out, rErr := svc.RunExplicitSSHSession(ctx, ExplicitSSHSessionRequest{
			ExplicitCLI:     true,
			UnboundedOutput: true,
			Plan:            pl,
			Policy:          tc.pol,
			RequestTTY:      tc.tty,
			ExplicitCommand: algebraic.Some(cmd),
		})
		if !errors.Is(rErr, ErrInvalidRequest) || !domi18n.HasErrorID(rErr, domi18n.KeyCommonMutuallyExclusive) || out.Kind() != execution.OutcomeKindNotStarted {
			t.Fatalf("tty=%s 期望 ErrInvalidRequest+KeyCommonMutuallyExclusive+NotStarted，实际 out=%#v err=%v", tc.name, out, rErr)
		}
	}

	// 4. ssh_policy.go 守卫：PrivilegePolicy.IsSome() 一律 fail-closed 拒绝且零拨号。
	sudoPol, err := inventory.NewPrivilegePolicy(inventory.PrivilegePolicySpec{Method: inventory.PrivilegePolicySudo})
	if err != nil {
		t.Fatalf("NewPrivilegePolicy: %v", err)
	}
	out, rErr := svc.RunExplicitSSHSession(ctx, ExplicitSSHSessionRequest{
		ExplicitCLI:     true,
		UnboundedOutput: true,
		Plan:            pl,
		Policy:          noTTYPol,
		RequestTTY:      RequestTTYNo,
		ExplicitCommand: algebraic.Some(cmd),
		PrivilegePolicy: algebraic.Some(sudoPol),
	})
	if !errors.Is(rErr, ErrInvalidRequest) || !domi18n.HasErrorID(rErr, domi18n.KeyCommonMutuallyExclusive) || out.Kind() != execution.OutcomeKindNotStarted {
		t.Fatalf("PrivilegePolicy.IsSome() 期望 ErrInvalidRequest+KeyCommonMutuallyExclusive+NotStarted，实际 out=%#v err=%v", out, rErr)
	}
	if dialer.dialCount != dialsBefore {
		t.Fatalf("被守卫拒绝的请求严禁拨号: delta=%d", dialer.dialCount-dialsBefore)
	}

	// 5. session_exec.go 纵深防御守卫：spillPlan.Enabled 与 wantPTY 一律 fail-closed 拒绝。
	outSpill, spillErr := svc.executeSession(ctx, sessionRunSpec{
		plan:            pl,
		action:          "exec",
		nodeID:          "node-1",
		unboundedOutput: true,
		spillPlan:       sesspriv.ResolvedSpillPlan{Enabled: true},
	})
	if !errors.Is(spillErr, ErrInvalidRequest) || !domi18n.HasErrorID(spillErr, domi18n.KeyCommonMutuallyExclusive) || outSpill.Kind() != execution.OutcomeKindNotStarted {
		t.Fatalf("executeSession(unbounded+spill) 期望 ErrInvalidRequest+KeyCommonMutuallyExclusive+NotStarted，实际 out=%#v err=%v", outSpill, spillErr)
	}

	targetHop, _ := pl.Target()
	conn := &spyUnboundedConn{d: dialer, ep: targetHop.Endpoint()}
	outPTY, ptyErr := svc.runSessionWithOpener(
		ctx, ctx, conn, conn, nil,
		sessionRunSpec{
			plan:            pl,
			action:          "exec",
			nodeID:          "node-1",
			requestTTY:      RequestTTYForce,
			unboundedOutput: true,
		},
		targetHop, "node-1",
		algebraic.None[inventory.AgentSpec](),
		algebraic.None[ports.X11ForwardSpec](),
		algebraic.Zero[gate.AuthorizedBaseline](),
		nil, nil,
	)
	if !errors.Is(ptyErr, ErrInvalidRequest) || !domi18n.HasErrorID(ptyErr, domi18n.KeyCommonMutuallyExclusive) || outPTY.Kind() != execution.OutcomeKindNotStarted {
		t.Fatalf("runSessionWithOpener(unbounded+wantPTY) 期望 ErrInvalidRequest+KeyCommonMutuallyExclusive+NotStarted，实际 out=%#v err=%v", outPTY, ptyErr)
	}

	// 6. sessrt.RunStreamSession 纵深防御守卫：wantPTY && unboundedOutput 必须拒绝。
	sess := &spyUnboundedSession{d: dialer}
	outStream, streamErr := sessrt.RunStreamSession(
		ctx, sess, sess.StartShell, sessplan.DefaultTTYTerm, nil,
		algebraic.None[inventory.AgentSpec](), algebraic.None[ports.X11ForwardSpec](),
		nil, io.Discard, io.Discard, nil, true, true, nil,
	)
	if !errors.Is(streamErr, sessplan.ErrInvalidRequest) || !domi18n.HasErrorID(streamErr, domi18n.KeyCommonMutuallyExclusive) || outStream.Kind() != execution.OutcomeKindNotStarted {
		t.Fatalf("RunStreamSession(wantPTY+unbounded) 期望 ErrInvalidRequest+KeyCommonMutuallyExclusive+NotStarted，实际 out=%#v err=%v", outStream, streamErr)
	}
}
