package zmodem_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"go.uber.org/goleak"

	"github.com/wentf9/xops-cli/core/conc"
	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/domain/execution"
	"github.com/wentf9/xops-cli/core/domain/inventory"
	"github.com/wentf9/xops-cli/core/domain/netaddr"
	"github.com/wentf9/xops-cli/core/domain/option"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	"github.com/wentf9/xops-cli/core/domain/plan"
	"github.com/wentf9/xops-cli/core/domain/secret"
	"github.com/wentf9/xops-cli/core/domain/security"
	domzmodem "github.com/wentf9/xops-cli/core/domain/zmodem"
	"github.com/wentf9/xops-cli/core/events"
	"github.com/wentf9/xops-cli/core/internal/gate"
	"github.com/wentf9/xops-cli/core/internal/pool"
	"github.com/wentf9/xops-cli/core/internal/sim"
	uczmodem "github.com/wentf9/xops-cli/core/internal/usecase/zmodem"
	"github.com/wentf9/xops-cli/core/internal/usecase/zmodem/internal/zproto"
	"github.com/wentf9/xops-cli/core/ports"
)

var (
	_ ports.DialerPort             = (*zmodemSSHTestDialer)(nil)
	_ ports.TransportConn          = (*zmodemSSHTestConn)(nil)
	_ ports.RemoteSession          = (*zmodemSSHTestSession)(nil)
	_ ports.DirectTTYRemoteSession = (*zmodemSSHTestSession)(nil)
)

type remoteSessionHandler func(ctx context.Context, cmd execution.CommandPlan, streams ports.ExecStreams, stdin io.Reader, stdout, stderr io.Writer) execution.ExecutionOutcome

type zmodemSSHTestDialer struct {
	mu              sync.Mutex
	handler         remoteSessionHandler
	directNativeTTY bool
	dialCount       atomic.Int64
	lastCommand     string
	lastPTY         algebraic.Option[ports.PTYRequest]
}

func (d *zmodemSSHTestDialer) DialHop(_ context.Context, hop plan.HopSpec, dig plan.HopDigest, _ ports.TransportConn) (ports.TransportConn, error) {
	d.dialCount.Add(1)
	c := &zmodemSSHTestConn{dialer: d, dig: dig, ep: hop.Endpoint()}
	c.alive.Store(true)
	return c, nil
}

func (d *zmodemSSHTestDialer) recordStart(cmd execution.CommandPlan, streams ports.ExecStreams) remoteSessionHandler {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.lastCommand = cmd.Command()
	d.lastPTY = streams.PTY
	return d.handler
}

func (d *zmodemSSHTestDialer) snapshotLast() (string, algebraic.Option[ports.PTYRequest]) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.lastCommand, d.lastPTY
}

type zmodemSSHTestConn struct {
	dialer *zmodemSSHTestDialer
	dig    plan.HopDigest
	ep     netaddr.Endpoint
	alive  atomic.Bool
}

func (c *zmodemSSHTestConn) HopDigest() plan.HopDigest           { return c.dig }
func (c *zmodemSSHTestConn) Endpoint() netaddr.Endpoint          { return c.ep }
func (c *zmodemSSHTestConn) IsAlive() bool                       { return c.alive.Load() }
func (c *zmodemSSHTestConn) SendKeepalive(context.Context) error { return nil }
func (c *zmodemSSHTestConn) Close() error                        { c.alive.Store(false); return nil }
func (c *zmodemSSHTestConn) DialTCP(context.Context, netaddr.HostPort) (net.Conn, error) {
	return nil, ports.ErrUnsupported
}
func (c *zmodemSSHTestConn) ListenTCP(context.Context, string) (net.Listener, error) {
	return nil, ports.ErrUnsupported
}
func (c *zmodemSSHTestConn) DialStreamLocal(context.Context, pathalg.RemotePath) (net.Conn, error) {
	return nil, ports.ErrUnsupported
}
func (c *zmodemSSHTestConn) ListenStreamLocal(context.Context, pathalg.RemotePath) (net.Listener, error) {
	return nil, ports.ErrUnsupported
}
func (c *zmodemSSHTestConn) OpenTUN(context.Context, ports.TUNSpec) (io.ReadWriteCloser, error) {
	return nil, ports.ErrUnsupported
}
func (c *zmodemSSHTestConn) OpenRemoteFS(context.Context) (ports.RemoteFSPort, error) {
	return nil, ports.ErrUnsupported
}
func (c *zmodemSSHTestConn) OpenSession(ctx context.Context) (ports.RemoteSession, error) {
	if !c.alive.Load() {
		return nil, ports.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return newZModemSSHTestSession(c.dialer), nil
}

type zmodemSSHTestSession struct {
	dialer    *zmodemSSHTestDialer
	inR       *io.PipeReader
	inW       *io.PipeWriter
	outR      *io.PipeReader
	outW      *io.PipeWriter
	errR      *io.PipeReader
	errW      *io.PipeWriter
	doneCh    chan struct{}
	nursery   *conc.Nursery
	closeOnce sync.Once
	mu        sync.Mutex
	outcome   execution.ExecutionOutcome
	started   bool
}

func newZModemSSHTestSession(d *zmodemSSHTestDialer) *zmodemSSHTestSession {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	errR, errW := io.Pipe()
	return &zmodemSSHTestSession{
		dialer: d,
		inR:    inR,
		inW:    inW,
		outR:   outR,
		outW:   outW,
		errR:   errR,
		errW:   errW,
		doneCh: make(chan struct{}),
	}
}

func (s *zmodemSSHTestSession) UsesDirectNativeTTY() bool {
	s.dialer.mu.Lock()
	defer s.dialer.mu.Unlock()
	return s.dialer.directNativeTTY
}
func (s *zmodemSSHTestSession) StdinPipe() (io.WriteCloser, error)                  { return s.inW, nil }
func (s *zmodemSSHTestSession) StdoutPipe() (io.Reader, error)                      { return s.outR, nil }
func (s *zmodemSSHTestSession) StderrPipe() (io.Reader, error)                      { return s.errR, nil }
func (s *zmodemSSHTestSession) ResizePTY(context.Context, ports.TerminalSize) error { return nil }
func (s *zmodemSSHTestSession) Signal(context.Context, string) error                { return nil }
func (s *zmodemSSHTestSession) StartShell(context.Context, ports.ExecStreams) error {
	return ports.ErrUnsupported
}
func (s *zmodemSSHTestSession) StartSubsystem(context.Context, string, ports.ExecStreams) error {
	return ports.ErrUnsupported
}

func (s *zmodemSSHTestSession) Start(ctx context.Context, cmd execution.CommandPlan, streams ports.ExecStreams) error {
	handler := s.dialer.recordStart(cmd, streams)
	if handler == nil {
		return ports.ErrUnsupported
	}
	nursery, err := conc.NewNursery(context.WithoutCancel(ctx))
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.nursery = nursery
	s.started = true
	s.mu.Unlock()

	return nursery.Go(func(runCtx context.Context) error {
		defer func() {
			_ = s.outW.Close()
			_ = s.errW.Close()
			_ = s.inR.Close()
			close(s.doneCh)
		}()
		out := handler(runCtx, cmd, streams, s.inR, s.outW, s.errW)
		s.mu.Lock()
		s.outcome = out
		s.mu.Unlock()
		return nil
	})
}

func (s *zmodemSSHTestSession) Wait(ctx context.Context) (execution.ExecutionOutcome, error) {
	select {
	case <-s.doneCh:
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.outcome, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (s *zmodemSSHTestSession) Close() error {
	s.closeOnce.Do(func() {
		s.mu.Lock()
		nursery := s.nursery
		started := s.started
		s.mu.Unlock()
		if nursery != nil {
			nursery.Cancel(context.Canceled)
		}
		_ = s.inW.Close()
		_ = s.inR.Close()
		_ = s.outR.Close()
		_ = s.outW.Close()
		_ = s.errR.Close()
		_ = s.errW.Close()
		if started && nursery != nil {
			_ = nursery.Wait()
		}
	})
	return nil
}

func exitOutcome(code int32) execution.ExecutionOutcome {
	st := execution.NewExitCode(code)
	out, _ := execution.NewOutcomeCompleted(st, false)
	return out
}

type memSink struct {
	mu  sync.Mutex
	buf []byte
}

func (m *memSink) WriteAt(p []byte, off int64) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	end := int(off) + len(p)
	if end > len(m.buf) {
		grown := make([]byte, end)
		copy(grown, m.buf)
		m.buf = grown
	}
	copy(m.buf[off:], p)
	return len(p), nil
}

type remoteTestRig struct {
	clk        ports.Clock
	rng        *sim.SeededRand
	bus        *events.SystemBus
	auditClust *sim.SimAuditCluster
	auditSink  *sim.SimAuditSink
	dialer     *zmodemSSHTestDialer
	scopedFS   *sim.SimScopedRootFS
	readFS     *sim.SimOperatorReadFS
	diagSink   *sim.SimDiagnosticSink
	pool       *pool.Pool
	gate       *gate.Gate
	svc        *uczmodem.Service
	plan       plan.SealedConnectionPlan
}

type remoteRigOpts struct {
	clock          ports.Clock
	profile        gate.PolicyProfileKind
	approvalThresh security.RiskLevel
	defaultConfig  algebraic.Option[domzmodem.Config]
	interaction    ports.InteractionPort
	auditSink      ports.AuditSink
}

func newRemoteTestRig(t *testing.T, opts remoteRigOpts) *remoteTestRig {
	t.Helper()
	clk := opts.clock
	if clk == nil {
		clk = sim.NewSimClock(sim.DefaultBaseTime())
	}
	rng := sim.NewSeededRand(20261231)
	bus, err := events.NewSystemBus(events.SystemBusConfig{DefaultSubscriberBuffer: 64})
	if err != nil {
		t.Fatalf("NewSystemBus: %v", err)
	}
	auditClust := sim.NewSimAuditCluster()
	auditSink, err := auditClust.NewSinkFromEntropy(rng.Fork())
	if err != nil {
		t.Fatalf("NewSinkFromEntropy: %v", err)
	}
	dialer := &zmodemSSHTestDialer{}
	p, err := pool.NewPool(context.Background(), pool.PoolConfig{
		Dialer:  dialer,
		Clock:   clk,
		Entropy: rng.Fork(),
		Bus:     bus,
	})
	if err != nil {
		t.Fatalf("NewPool: %v", err)
	}
	prof := opts.profile
	if !prof.IsValid() {
		prof = gate.PolicyProfileDirectOperator
	}
	thresh := opts.approvalThresh
	if !thresh.IsValid() {
		thresh = security.RiskDangerous
	}
	pol, err := gate.NewGuardrailPolicy(gate.GuardrailPolicySpec{
		ApprovalThreshold: thresh,
	})
	if err != nil {
		t.Fatalf("NewGuardrailPolicy: %v", err)
	}
	var gateAuditSink ports.AuditSink = auditSink
	if opts.auditSink != nil {
		gateAuditSink = opts.auditSink
	}
	g, err := gate.NewGate(gate.GateConfig{
		Profile:   prof,
		Policy:    pol,
		AuditSink: gateAuditSink,
		Clock:     clk,
		Entropy:   rng.Fork(),
		SystemBus: bus,
		OnHalt:    func(info gate.HaltInfo) { p.GateHalted(info.Cause()) },
	})
	if err != nil {
		t.Fatalf("NewGate: %v", err)
	}
	scopedFS := sim.NewSimScopedRootFS(clk)
	readFS := sim.NewSimOperatorReadFS()
	diagSink := sim.NewSimDiagnosticSink()
	defCfg := opts.defaultConfig.OrElse(mustZModemConfig(t, nil))
	svc, err := uczmodem.NewService(uczmodem.ServiceConfig{
		Gate:           g,
		Pool:           p,
		Clock:          clk,
		Entropy:        rng.Fork(),
		ScopedFS:       scopedFS,
		OperatorReadFS: readFS,
		Interaction:    opts.interaction,
		DiagnosticSink: diagSink,
		SystemBus:      bus,
		DefaultConfig:  defCfg,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	return &remoteTestRig{
		clk:        clk,
		rng:        rng,
		bus:        bus,
		auditClust: auditClust,
		auditSink:  auditSink,
		dialer:     dialer,
		scopedFS:   scopedFS,
		readFS:     readFS,
		diagSink:   diagSink,
		pool:       p,
		gate:       g,
		svc:        svc,
		plan:       mustRemotePlan(t, "node-zm-1", "198.51.100.50"),
	}
}

func (r *remoteTestRig) close() {
	if r.pool != nil {
		_ = r.pool.Close()
	}
	if r.auditSink != nil {
		_ = r.auditSink.Close()
	}
	if r.bus != nil {
		r.bus.Close()
	}
}

func mustRemotePlan(t *testing.T, nodeID, host string) plan.SealedConnectionPlan {
	t.Helper()
	ch, err := netaddr.ParseCanonicalHost(host)
	if err != nil {
		t.Fatalf("ParseCanonicalHost: %v", err)
	}
	ep, err := netaddr.NewEndpoint(ch, 22)
	if err != nil {
		t.Fatalf("NewEndpoint: %v", err)
	}
	u, err := option.ParseUsername("ops")
	if err != nil {
		t.Fatalf("ParseUsername: %v", err)
	}
	auth, err := inventory.NewAuthAgent(algebraic.None[inventory.AgentSpec]())
	if err != nil {
		t.Fatalf("NewAuthAgent: %v", err)
	}
	unset := option.UnsetOptionLayer()
	eff, err := option.ResolveEffectivePolicy(option.OriginManaged, ep, unset, unset, unset, unset)
	if err != nil {
		t.Fatalf("ResolveEffectivePolicy: %v", err)
	}
	hop, err := plan.NewHopSpecFromAuth(0, nodeID, u, auth, eff)
	if err != nil {
		t.Fatalf("NewHopSpecFromAuth: %v", err)
	}
	pl, err := plan.SealConnectionPlan(hop)
	if err != nil {
		t.Fatalf("SealConnectionPlan: %v", err)
	}
	return pl
}

func mustRemotePath(t *testing.T, raw string) pathalg.RemotePath {
	t.Helper()
	p, err := pathalg.ParseRemotePath(raw)
	if err != nil {
		t.Fatalf("ParseRemotePath(%q): %v", raw, err)
	}
	return p
}

func TestService_SendRemote_ExecModeAuditProgressAndQuoting(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx := context.Background()
	rig := newRemoteTestRig(t, remoteRigOpts{})
	defer rig.close()

	payload := deterministicPayload(24576, 41)
	srcPath := mustLocalSource(t, "/local/app.tar")
	_ = rig.readFS.PutFile(srcPath, payload)

	received := make(map[string][]byte)
	var recvMu sync.Mutex
	rig.dialer.handler = func(runCtx context.Context, _ execution.CommandPlan, _ ports.ExecStreams, stdin io.Reader, stdout, _ io.Writer) execution.ExecutionOutcome {
		var cur *memSink
		var curName string
		rx := zproto.NewReceiver(zproto.ReceiverOptions{
			Clock: rig.clk,
			OnFileOffer: func(_ context.Context, meta zproto.FileMeta) (zproto.FileDecision, error) {
				cur = &memSink{}
				curName = meta.Name
				return zproto.FileDecision{Action: zproto.DecisionAccept, Sink: cur}, nil
			},
			OnFileComplete: func(_ context.Context, _ zproto.FileResult) error {
				recvMu.Lock()
				received[curName] = bytes.Clone(cur.buf)
				recvMu.Unlock()
				return nil
			},
		})
		if _, err := rx.Receive(runCtx, stdin, stdout); err != nil {
			return exitOutcome(1)
		}
		return exitOutcome(0)
	}

	stream := newTestOperationStream(t, 64)
	sum, err := rig.svc.SendRemote(ctx, uczmodem.RemoteSendRequest{
		Plan:            rig.plan,
		NodeID:          "node-zm-1",
		LocalFiles:      []pathalg.LocalSourcePath{srcPath},
		SymlinkPolicy:   pathalg.SymlinkReject,
		RemoteDir:       algebraic.Some(mustRemotePath(t, "/tmp/my dir")),
		RemoteOverwrite: true,
		OperationStream: stream,
	})
	if err != nil {
		t.Fatalf("SendRemote: %v", err)
	}
	cmdStr, ptyOpt := rig.dialer.snapshotLast()
	if cmdStr != "cd -- '/tmp/my dir' && rz -y" {
		t.Fatalf("unexpected remote command: %q", cmdStr)
	}
	if ptyOpt.IsSome() {
		t.Fatal("expected non-PTY exec streams by default")
	}
	if sum.FilesSucceeded != 1 || len(sum.Files) != 1 {
		t.Fatalf("unexpected summary: %+v", sum)
	}
	wantDig := security.DigestFromSHA256(sha256.Sum256(payload))
	if dig, ok := sum.Files[0].Digest.Get(); !ok || dig != wantDig {
		t.Fatalf("digest mismatch: got=%v(%v) want=%v", dig, ok, wantDig)
	}
	recvMu.Lock()
	gotBytes := received["app.tar"]
	recvMu.Unlock()
	if !bytes.Equal(gotBytes, payload) {
		t.Fatal("remote received payload mismatch")
	}

	// Verify TransferProgressEvent emitted on OperationStream.
	sawProgress := false
	for _, ev := range drainStreamEvents(ctx, stream) {
		if _, ok := ev.(*events.TransferProgressEvent); ok {
			sawProgress = true
		}
	}
	if !sawProgress {
		t.Fatal("expected TransferProgressEvent in OperationStream")
	}

	// Verify Gate audit entries include per-file SHA-256 sub-audit.
	sawFileAudit := false
	for _, ent := range rig.auditClust.Entries() {
		if ent.Binding().Action() == "zmodem_send_file" {
			if params := ent.Binding().Parameters(); params["sha256"] == wantDig.String() {
				sawFileAudit = true
			}
		}
	}
	if !sawFileAudit {
		t.Fatalf("expected zmodem_send_file sub-audit entry with sha256=%s", wantDig)
	}
}

func TestService_RecvRemote_ExecModeAuditProgressAndQuoting(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx := context.Background()
	rig := newRemoteTestRig(t, remoteRigOpts{})
	defer rig.close()

	payload := deterministicPayload(18432, 55)
	rig.dialer.handler = func(runCtx context.Context, _ execution.CommandPlan, _ ports.ExecStreams, stdin io.Reader, stdout, _ io.Writer) execution.ExecutionOutcome {
		snd := zproto.NewSender(zproto.SenderOptions{Clock: rig.clk})
		_, err := snd.Send(runCtx, stdin, stdout, []zproto.SendSource{
			&rawSendSource{
				meta: zproto.FileMeta{Name: "report.log", Size: int64(len(payload)), HasSize: true, Mode: 0o100644},
				data: payload,
			},
		})
		if err != nil {
			return exitOutcome(1)
		}
		return exitOutcome(0)
	}

	dlDir := mustLocalDir(t, "/local/downloads")
	stream := newTestOperationStream(t, 64)
	sum, err := rig.svc.RecvRemote(ctx, uczmodem.RemoteRecvRequest{
		Plan:            rig.plan,
		NodeID:          "node-zm-1",
		RemoteDir:       algebraic.Some(mustRemotePath(t, "/var/log")),
		RemoteFiles:     []pathalg.RemotePath{mustRemotePath(t, "/var/log/a b.log")},
		LocalDir:        algebraic.Some(dlDir),
		OperationStream: stream,
	})
	if err != nil {
		t.Fatalf("RecvRemote: %v", err)
	}
	cmdStr, _ := rig.dialer.snapshotLast()
	if cmdStr != "cd -- '/var/log' && sz -- '/var/log/a b.log'" {
		t.Fatalf("unexpected remote recv command: %q", cmdStr)
	}
	if sum.FilesSucceeded != 1 || !bytes.Equal(readRootFile(t, rig.scopedFS, dlDir, "report.log"), payload) {
		t.Fatalf("received file mismatch: sum=%+v", sum)
	}
	wantDig := security.DigestFromSHA256(sha256.Sum256(payload))
	sawFileAudit := false
	for _, ent := range rig.auditClust.Entries() {
		if ent.Binding().Action() == "zmodem_recv_file" {
			if params := ent.Binding().Parameters(); params["sha256"] == wantDig.String() {
				sawFileAudit = true
			}
		}
	}
	if !sawFileAudit {
		t.Fatalf("expected zmodem_recv_file sub-audit with sha256=%s", wantDig)
	}
	sawProgress := false
	for _, ev := range drainStreamEvents(ctx, stream) {
		if _, ok := ev.(*events.TransferProgressEvent); ok {
			sawProgress = true
		}
	}
	if !sawProgress {
		t.Fatal("expected TransferProgressEvent for RecvRemote")
	}
}

func TestService_Remote_PTYModeForcesEscCtl(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx := context.Background()
	rig := newRemoteTestRig(t, remoteRigOpts{})
	defer rig.close()

	payload := []byte{0x18, 0x11, 0x13, 0x10, 0x0d, 0x8a, 'O', 'K'}
	srcPath := mustLocalSource(t, "/local/ctrl.bin")
	_ = rig.readFS.PutFile(srcPath, payload)

	var got []byte
	rig.dialer.handler = func(runCtx context.Context, _ execution.CommandPlan, _ ports.ExecStreams, stdin io.Reader, stdout, _ io.Writer) execution.ExecutionOutcome {
		sink := &memSink{}
		rx := zproto.NewReceiver(zproto.ReceiverOptions{
			Clock:           rig.clk,
			EscapeCtrlChars: true,
			OnFileOffer: func(_ context.Context, _ zproto.FileMeta) (zproto.FileDecision, error) {
				return zproto.FileDecision{Action: zproto.DecisionAccept, Sink: sink}, nil
			},
		})
		if _, err := rx.Receive(runCtx, stdin, stdout); err != nil {
			return exitOutcome(1)
		}
		got = bytes.Clone(sink.buf)
		return exitOutcome(0)
	}

	_, err := rig.svc.SendRemote(ctx, uczmodem.RemoteSendRequest{
		Plan:          rig.plan,
		NodeID:        "node-zm-1",
		LocalFiles:    []pathalg.LocalSourcePath{srcPath},
		SymlinkPolicy: pathalg.SymlinkReject,
		UsePTY:        true,
		Term:          "vt100",
	})
	if err != nil {
		t.Fatalf("SendRemote PTY: %v", err)
	}
	cmdStr, ptyOpt := rig.dialer.snapshotLast()
	if cmdStr != "rz -e" {
		t.Fatalf("expected 'rz -e' in PTY mode, got %q", cmdStr)
	}
	ptyReq, hasPTY := ptyOpt.Get()
	if !hasPTY || ptyReq.Term() != "vt100" {
		t.Fatalf("expected PTYRequest(vt100), got (%v, %v)", ptyReq, hasPTY)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("PTY binary payload mismatch: got %x want %x", got, payload)
	}
}

func TestService_Remote_DirectNativeTTYRejected(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx := context.Background()
	rig := newRemoteTestRig(t, remoteRigOpts{})
	defer rig.close()
	rig.dialer.directNativeTTY = true

	srcPath := mustLocalSource(t, "/local/a.txt")
	_ = rig.readFS.PutFile(srcPath, []byte("hello"))

	_, err := rig.svc.SendRemote(ctx, uczmodem.RemoteSendRequest{
		Plan:          rig.plan,
		NodeID:        "node-zm-1",
		LocalFiles:    []pathalg.LocalSourcePath{srcPath},
		SymlinkPolicy: pathalg.SymlinkReject,
	})
	if !errors.Is(err, domzmodem.ErrUnsupportedDirectTTY) {
		t.Fatalf("expected ErrUnsupportedDirectTTY, got %v", err)
	}
	if len(rig.diagSink.Records()) == 0 {
		t.Fatal("expected diagnostic record for DirectNativeTTY rejection")
	}
}

func TestService_Remote_StderrCaptureAndNonZeroExit(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx := context.Background()
	rig := newRemoteTestRig(t, remoteRigOpts{})
	defer rig.close()

	srcPath := mustLocalSource(t, "/local/a.txt")
	_ = rig.readFS.PutFile(srcPath, []byte("hello"))

	rig.dialer.handler = func(_ context.Context, _ execution.CommandPlan, _ ports.ExecStreams, _ io.Reader, _, stderr io.Writer) execution.ExecutionOutcome {
		_, _ = io.WriteString(stderr, "sh: rz: command not found\n")
		return exitOutcome(127)
	}

	sum, err := rig.svc.SendRemote(ctx, uczmodem.RemoteSendRequest{
		Plan:          rig.plan,
		NodeID:        "node-zm-1",
		LocalFiles:    []pathalg.LocalSourcePath{srcPath},
		SymlinkPolicy: pathalg.SymlinkReject,
	})
	if !errors.Is(err, domzmodem.ErrProtocol) {
		t.Fatalf("expected ErrProtocol when remote rz missing, got %v", err)
	}
	if sum.RemoteStderr != "sh: rz: command not found" {
		t.Fatalf("expected captured remote stderr, got %q", sum.RemoteStderr)
	}
	if !strings.Contains(err.Error(), "sh: rz: command not found") {
		t.Fatalf("expected error message to include remote stderr, got %q", err.Error())
	}
}

func TestService_Remote_PreemptiveTimeoutAndCancelZeroLeak(t *testing.T) {
	defer goleak.VerifyNone(t)

	// Subtest 1: Preemptive HandshakeTimeout via pipeContextReader inside synctest bubble.
	t.Run("handshake_timeout", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			rig := newRemoteTestRig(t, remoteRigOpts{clock: sim.NewSynctestClock()})
			defer rig.close()

			srcPath := mustLocalSource(t, "/local/hang.txt")
			_ = rig.readFS.PutFile(srcPath, []byte("hello"))

			rig.dialer.handler = func(runCtx context.Context, _ execution.CommandPlan, _ ports.ExecStreams, stdin io.Reader, _, _ io.Writer) execution.ExecutionOutcome {
				_, _ = io.Copy(io.Discard, stdin)
				<-runCtx.Done()
				return exitOutcome(130)
			}

			_, err := rig.svc.SendRemote(context.Background(), uczmodem.RemoteSendRequest{
				Plan:          rig.plan,
				NodeID:        "node-zm-1",
				LocalFiles:    []pathalg.LocalSourcePath{srcPath},
				SymlinkPolicy: pathalg.SymlinkReject,
			})
			if !errors.Is(err, domzmodem.ErrTimeout) {
				t.Fatalf("expected ErrTimeout on hung remote stdout, got %v", err)
			}
		})
	})

	// Subtest 2: Preemptive context cancellation unblocks hung stdout with zero goroutine leaks.
	t.Run("ctx_cancel", func(t *testing.T) {
		rig := newRemoteTestRig(t, remoteRigOpts{})
		defer rig.close()

		srcPath := mustLocalSource(t, "/local/hang-cancel.txt")
		_ = rig.readFS.PutFile(srcPath, []byte("hello"))

		started := make(chan struct{})
		rig.dialer.handler = func(runCtx context.Context, _ execution.CommandPlan, _ ports.ExecStreams, stdin io.Reader, _, _ io.Writer) execution.ExecutionOutcome {
			close(started)
			_, _ = io.Copy(io.Discard, stdin)
			<-runCtx.Done()
			return exitOutcome(130)
		}

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var err error
		_ = conc.RunWait(context.Background(), func(_ context.Context, n *conc.Nursery) error {
			_ = n.Go(func(context.Context) error {
				<-started
				cancel()
				return nil
			})
			_ = n.Go(func(context.Context) error {
				_, err = rig.svc.SendRemote(ctx, uczmodem.RemoteSendRequest{
					Plan:          rig.plan,
					NodeID:        "node-zm-1",
					LocalFiles:    []pathalg.LocalSourcePath{srcPath},
					SymlinkPolicy: pathalg.SymlinkReject,
				})
				return nil
			})
			return nil
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	})
}

func TestService_Remote_GateStrictAgentApprovalAndDenial(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx := context.Background()
	rig := newRemoteTestRig(t, remoteRigOpts{
		profile:        gate.PolicyProfileStrictAgent,
		approvalThresh: security.RiskSafe,
	})
	defer rig.close()

	srcPath := mustLocalSource(t, "/local/guarded.txt")
	_ = rig.readFS.PutFile(srcPath, []byte("guarded-data"))

	// 0. Nil approver fails closed with ErrApprovalRequired before dialing SSH.
	_, err := rig.svc.SendRemote(ctx, uczmodem.RemoteSendRequest{
		Plan:          rig.plan,
		NodeID:        "node-zm-1",
		LocalFiles:    []pathalg.LocalSourcePath{srcPath},
		SymlinkPolicy: pathalg.SymlinkReject,
	})
	if !errors.Is(err, gate.ErrApprovalRequired) {
		t.Fatalf("expected gate.ErrApprovalRequired without approver, got %v", err)
	}
	if rig.dialer.dialCount.Load() != 0 {
		t.Fatalf("SSH dialer must not be called when approval missing, dialCount=%d", rig.dialer.dialCount.Load())
	}

	// 1. Denied approver blocks with ErrApprovalRejected before dialing SSH.
	denyApprover := sim.NewSimApprovalPort(true, ports.ApprovalChannelTTY)
	denyApprover.SetDecision(ports.ApprovalDecisionDenied)
	_, err = rig.svc.SendRemote(ctx, uczmodem.RemoteSendRequest{
		Plan:          rig.plan,
		NodeID:        "node-zm-1",
		LocalFiles:    []pathalg.LocalSourcePath{srcPath},
		SymlinkPolicy: pathalg.SymlinkReject,
		Approver:      denyApprover,
	})
	if !errors.Is(err, gate.ErrApprovalRejected) {
		t.Fatalf("expected gate.ErrApprovalRejected, got %v", err)
	}
	if rig.dialer.dialCount.Load() != 0 {
		t.Fatalf("SSH dialer must not be called on Gate denial, dialCount=%d", rig.dialer.dialCount.Load())
	}

	// 2. Approved request succeeds.
	rig.dialer.handler = func(runCtx context.Context, _ execution.CommandPlan, _ ports.ExecStreams, stdin io.Reader, stdout, _ io.Writer) execution.ExecutionOutcome {
		rx := zproto.NewReceiver(zproto.ReceiverOptions{
			Clock: rig.clk,
			OnFileOffer: func(_ context.Context, _ zproto.FileMeta) (zproto.FileDecision, error) {
				return zproto.FileDecision{Action: zproto.DecisionAccept, Sink: &memSink{}}, nil
			},
		})
		if _, rErr := rx.Receive(runCtx, stdin, stdout); rErr != nil {
			return exitOutcome(1)
		}
		return exitOutcome(0)
	}
	allowApprover := sim.NewSimApprovalPort(true, ports.ApprovalChannelTTY)
	allowApprover.SetDecision(ports.ApprovalDecisionApproved)
	sum, err := rig.svc.SendRemote(ctx, uczmodem.RemoteSendRequest{
		Plan:          rig.plan,
		NodeID:        "node-zm-1",
		LocalFiles:    []pathalg.LocalSourcePath{srcPath},
		SymlinkPolicy: pathalg.SymlinkReject,
		Approver:      allowApprover,
	})
	if err != nil {
		t.Fatalf("approved SendRemote failed: %v", err)
	}
	if sum.FilesSucceeded != 1 || rig.dialer.dialCount.Load() != 1 {
		t.Fatalf("unexpected approved result: sum=%+v dialCount=%d", sum, rig.dialer.dialCount.Load())
	}
}

func TestService_Remote_DisabledAndUninitializedFailClosed(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx := context.Background()

	var zeroSvc uczmodem.Service
	if _, err := zeroSvc.EffectiveConfig(algebraic.None[domzmodem.SessionOverride]()); !errors.Is(err, uczmodem.ErrServiceNotInitialized) {
		t.Fatalf("expected ErrServiceNotInitialized on zero Service, got %v", err)
	}

	rig := newRemoteTestRig(t, remoteRigOpts{
		defaultConfig: algebraic.Some(domzmodem.DisabledConfig()),
	})
	defer rig.close()

	srcPath := mustLocalSource(t, "/local/disabled.txt")
	_ = rig.readFS.PutFile(srcPath, []byte("x"))
	_, err := rig.svc.SendRemote(ctx, uczmodem.RemoteSendRequest{
		Plan:          rig.plan,
		NodeID:        "node-zm-1",
		LocalFiles:    []pathalg.LocalSourcePath{srcPath},
		SymlinkPolicy: pathalg.SymlinkReject,
	})
	if !errors.Is(err, domzmodem.ErrDisabled) {
		t.Fatalf("expected ErrDisabled, got %v", err)
	}
	if rig.dialer.dialCount.Load() != 0 {
		t.Fatal("disabled service must not dial SSH")
	}
}

type spyConfirmInteraction struct {
	interactive bool
	verdict     security.Verdict
	mu          sync.Mutex
	lastReq     ports.ConfirmRequest
	calls       int
}

func (s *spyConfirmInteraction) CanInteract() bool { return s.interactive }
func (s *spyConfirmInteraction) Confirm(_ context.Context, req ports.ConfirmRequest) (security.Verdict, error) {
	if !s.interactive {
		return security.VerdictDeny, ports.ErrInteractionUnavailable
	}
	s.mu.Lock()
	s.lastReq = req
	s.calls++
	v := s.verdict
	s.mu.Unlock()
	return v, nil
}
func (s *spyConfirmInteraction) PromptText(context.Context, ports.TextPromptRequest) (string, error) {
	return "", ports.ErrUnsupported
}

//xops:syncclosure
//xops:borrowed
func (s *spyConfirmInteraction) PromptSecret(context.Context, ports.SecretPromptRequest, func(*secret.SecretBox) error) error {
	return ports.ErrUnsupported
}

func TestService_RecvRemote_ConfirmDownloadInteractionFallbackAndHeadlessFailClosed(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx := context.Background()

	payload := []byte("confirm-me-payload")
	confirmCfg := mustZModemConfig(t, func(s *domzmodem.ConfigSpec) {
		s.ConfirmDownload = true
	})
	serveOne := func(clk ports.Clock) remoteSessionHandler {
		return func(runCtx context.Context, _ execution.CommandPlan, _ ports.ExecStreams, stdin io.Reader, stdout, _ io.Writer) execution.ExecutionOutcome {
			snd := zproto.NewSender(zproto.SenderOptions{Clock: clk})
			if _, err := snd.Send(runCtx, stdin, stdout, []zproto.SendSource{
				&rawSendSource{
					meta: zproto.FileMeta{Name: "report.txt", Size: int64(len(payload)), HasSize: true},
					data: payload,
				},
			}); err != nil {
				return exitOutcome(1)
			}
			return exitOutcome(0)
		}
	}

	// 1. Interactive InteractionPort allows download and receives sanitized display name & dir.
	allowUI := &spyConfirmInteraction{interactive: true, verdict: security.VerdictAllow}
	rigAllow := newRemoteTestRig(t, remoteRigOpts{
		defaultConfig: algebraic.Some(confirmCfg),
		interaction:   allowUI,
	})
	defer rigAllow.close()
	rigAllow.dialer.handler = serveOne(rigAllow.clk)

	dlAllow := mustLocalDir(t, "/local/confirm-allow")
	sum, err := rigAllow.svc.RecvRemote(ctx, uczmodem.RemoteRecvRequest{
		Plan:        rigAllow.plan,
		NodeID:      "node-zm-1",
		RemoteFiles: []pathalg.RemotePath{mustRemotePath(t, "/tmp/report.txt")},
		LocalDir:    algebraic.Some(dlAllow),
	})
	if err != nil || sum.FilesSucceeded != 1 {
		t.Fatalf("interactive confirm allow failed: sum=%+v err=%v", sum, err)
	}
	allowUI.mu.Lock()
	gotCalls := allowUI.calls
	gotMsg := allowUI.lastReq.Message()
	gotSubj := allowUI.lastReq.Subject()
	allowUI.mu.Unlock()
	if gotCalls != 1 || gotSubj != "report.txt" || !strings.Contains(gotMsg, "report.txt") || !strings.Contains(gotMsg, dlAllow.String()) {
		t.Fatalf("unexpected interaction confirm prompt: calls=%d subj=%q msg=%q", gotCalls, gotSubj, gotMsg)
	}

	// 2. Interactive InteractionPort denies download -> ErrRejected, zero disk writes.
	denyUI := &spyConfirmInteraction{interactive: true, verdict: security.VerdictDeny}
	rigDeny := newRemoteTestRig(t, remoteRigOpts{
		defaultConfig: algebraic.Some(confirmCfg),
		interaction:   denyUI,
	})
	defer rigDeny.close()
	rigDeny.dialer.handler = serveOne(rigDeny.clk)

	dlDeny := mustLocalDir(t, "/local/confirm-deny")
	_, err = rigDeny.svc.RecvRemote(ctx, uczmodem.RemoteRecvRequest{
		Plan:        rigDeny.plan,
		NodeID:      "node-zm-1",
		RemoteFiles: []pathalg.RemotePath{mustRemotePath(t, "/tmp/report.txt")},
		LocalDir:    algebraic.Some(dlDeny),
	})
	if !errors.Is(err, domzmodem.ErrRejected) {
		t.Fatalf("expected ErrRejected when interaction denies, got %v", err)
	}
	if names := listRootNames(t, rigDeny.scopedFS, dlDeny); len(names) != 0 {
		t.Fatalf("expected zero disk writes on deny, got %v", names)
	}

	// 3. Headless (nil InteractionPort) -> fail-closed ErrRejected + ErrInteractionUnavailable, zero disk writes.
	rigHeadless := newRemoteTestRig(t, remoteRigOpts{
		defaultConfig: algebraic.Some(confirmCfg),
	})
	defer rigHeadless.close()
	rigHeadless.dialer.handler = serveOne(rigHeadless.clk)

	dlHeadless := mustLocalDir(t, "/local/confirm-headless")
	_, err = rigHeadless.svc.RecvRemote(ctx, uczmodem.RemoteRecvRequest{
		Plan:        rigHeadless.plan,
		NodeID:      "node-zm-1",
		RemoteFiles: []pathalg.RemotePath{mustRemotePath(t, "/tmp/report.txt")},
		LocalDir:    algebraic.Some(dlHeadless),
	})
	if !errors.Is(err, domzmodem.ErrRejected) || !errors.Is(err, ports.ErrInteractionUnavailable) {
		t.Fatalf("expected ErrRejected+ErrInteractionUnavailable headless, got %v", err)
	}
	if names := listRootNames(t, rigHeadless.scopedFS, dlHeadless); len(names) != 0 {
		t.Fatalf("expected zero disk writes headless, got %v", names)
	}
}

func TestService_Remote_PostZFIN_TrailingStdoutAndHungWaitBounded(t *testing.T) {
	defer goleak.VerifyNone(t)

	// Subtest 1: Remote emits >32 KiB trailing stdout after ZFIN before exiting cleanly.
	t.Run("trailing_stdout_64k", func(t *testing.T) {
		rig := newRemoteTestRig(t, remoteRigOpts{})
		defer rig.close()

		srcPath := mustLocalSource(t, "/local/trail.bin")
		_ = rig.readFS.PutFile(srcPath, []byte("trailing-ok"))

		rig.dialer.handler = func(runCtx context.Context, _ execution.CommandPlan, _ ports.ExecStreams, stdin io.Reader, stdout, _ io.Writer) execution.ExecutionOutcome {
			rx := zproto.NewReceiver(zproto.ReceiverOptions{
				Clock: rig.clk,
				OnFileOffer: func(_ context.Context, _ zproto.FileMeta) (zproto.FileDecision, error) {
					return zproto.FileDecision{Action: zproto.DecisionAccept, Sink: &memSink{}}, nil
				},
			})
			if _, rErr := rx.Receive(runCtx, stdin, stdout); rErr != nil {
				return exitOutcome(1)
			}
			// Emit 64 KiB of trailing post-ZFIN logout/banner stdout before exiting 0.
			_, _ = stdout.Write(bytes.Repeat([]byte("TRAILING-LOGOUT-BANNER\n"), 3000))
			return exitOutcome(0)
		}

		sum, err := rig.svc.SendRemote(context.Background(), uczmodem.RemoteSendRequest{
			Plan:          rig.plan,
			NodeID:        "node-zm-1",
			LocalFiles:    []pathalg.LocalSourcePath{srcPath},
			SymlinkPolicy: pathalg.SymlinkReject,
		})
		if err != nil || sum.FilesSucceeded != 1 {
			t.Fatalf("trailing stdout after ZFIN should complete cleanly: sum=%+v err=%v", sum, err)
		}
	})

	// Subtest 2: Remote hangs indefinitely in Wait after ZFIN -> bounded by s.clock grace with zero leaks.
	t.Run("hung_wait_after_zfin", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			rig := newRemoteTestRig(t, remoteRigOpts{clock: sim.NewSynctestClock()})
			defer rig.close()

			srcPath := mustLocalSource(t, "/local/hung-wait.bin")
			_ = rig.readFS.PutFile(srcPath, []byte("hung-after-zfin"))

			rig.dialer.handler = func(runCtx context.Context, _ execution.CommandPlan, _ ports.ExecStreams, stdin io.Reader, stdout, _ io.Writer) execution.ExecutionOutcome {
				rx := zproto.NewReceiver(zproto.ReceiverOptions{
					Clock: rig.clk,
					OnFileOffer: func(_ context.Context, _ zproto.FileMeta) (zproto.FileDecision, error) {
						return zproto.FileDecision{Action: zproto.DecisionAccept, Sink: &memSink{}}, nil
					},
				})
				if _, rErr := rx.Receive(runCtx, stdin, stdout); rErr != nil {
					return exitOutcome(1)
				}
				<-runCtx.Done()
				return exitOutcome(0)
			}

			sum, err := rig.svc.SendRemote(context.Background(), uczmodem.RemoteSendRequest{
				Plan:          rig.plan,
				NodeID:        "node-zm-1",
				LocalFiles:    []pathalg.LocalSourcePath{srcPath},
				SymlinkPolicy: pathalg.SymlinkReject,
			})
			if !errors.Is(err, domzmodem.ErrTimeout) {
				t.Fatalf("expected ErrTimeout when remote Wait hangs after ZFIN, got %v (sum=%+v)", err, sum)
			}
		})
	})
}

type failingSubAuditSink struct {
	inner     ports.AuditSink
	failAfter atomic.Int64
	calls     atomic.Int64
	failErr   error
}

func (s *failingSubAuditSink) ProcessInstanceID() ports.ProcessInstanceID {
	return s.inner.ProcessInstanceID()
}
func (s *failingSubAuditSink) StageOperation(ctx context.Context, opID security.OperationID) error {
	return s.inner.StageOperation(ctx, opID)
}
func (s *failingSubAuditSink) UnstageOperation(ctx context.Context, opID security.OperationID) error {
	return s.inner.UnstageOperation(ctx, opID)
}
func (s *failingSubAuditSink) Record(ctx context.Context, entry ports.AuditEntry) error {
	if n := s.calls.Add(1); n > s.failAfter.Load() && s.failErr != nil {
		return s.failErr
	}
	return s.inner.Record(ctx, entry)
}
func (s *failingSubAuditSink) Close() error { return s.inner.Close() }

func TestService_Remote_MidBatchCancelSubAuditsAndPropagatesCriticalAuditErr(t *testing.T) {
	defer goleak.VerifyNone(t)
	t.Run("send_mid_batch_cancel_sub_audits_file1", testSendMidBatchCancelSubAuditsFile1)
	t.Run("recv_mid_batch_cancel_sub_audits_file1", testRecvMidBatchCancelSubAuditsFile1)
	t.Run("critical_audit_err_not_masked_by_run_err", testCriticalAuditErrNotMaskedByRunErr)
}

func testSendMidBatchCancelSubAuditsFile1(t *testing.T) {
	rig := newRemoteTestRig(t, remoteRigOpts{})
	defer rig.close()

	p1 := deterministicPayload(8192, 61)
	p2 := deterministicPayload(16384, 62)
	s1 := mustLocalSource(t, "/local/f1.bin")
	s2 := mustLocalSource(t, "/local/f2.bin")
	_ = rig.readFS.PutFile(s1, p1)
	_ = rig.readFS.PutFile(s2, p2)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	rig.dialer.handler = func(runCtx context.Context, _ execution.CommandPlan, _ ports.ExecStreams, stdin io.Reader, stdout, _ io.Writer) execution.ExecutionOutcome {
		offerN := 0
		rx := zproto.NewReceiver(zproto.ReceiverOptions{
			Clock: rig.clk,
			OnFileOffer: func(_ context.Context, _ zproto.FileMeta) (zproto.FileDecision, error) {
				offerN++
				if offerN == 2 {
					cancel()
					return zproto.FileDecision{Action: zproto.DecisionAbort}, context.Canceled
				}
				return zproto.FileDecision{Action: zproto.DecisionAccept, Sink: &memSink{}}, nil
			},
		})
		_, _ = rx.Receive(runCtx, stdin, stdout)
		return exitOutcome(1)
	}

	_, err := rig.svc.SendRemote(ctx, uczmodem.RemoteSendRequest{
		Plan:          rig.plan,
		NodeID:        "node-zm-1",
		LocalFiles:    []pathalg.LocalSourcePath{s1, s2},
		SymlinkPolicy: pathalg.SymlinkReject,
	})
	if err == nil {
		t.Fatal("expected mid-batch cancel error")
	}
	assertAuditActionWithSHA256(t, rig.auditClust, "zmodem_send_file", p1)
}

func testRecvMidBatchCancelSubAuditsFile1(t *testing.T) {
	confirmCfg := mustZModemConfig(t, func(s *domzmodem.ConfigSpec) {
		s.ConfirmDownload = true
	})
	rig := newRemoteTestRig(t, remoteRigOpts{
		defaultConfig: algebraic.Some(confirmCfg),
	})
	defer rig.close()

	p1 := deterministicPayload(8192, 81)
	p2 := deterministicPayload(8192, 82)
	rig.dialer.handler = func(runCtx context.Context, _ execution.CommandPlan, _ ports.ExecStreams, stdin io.Reader, stdout, _ io.Writer) execution.ExecutionOutcome {
		snd := zproto.NewSender(zproto.SenderOptions{Clock: rig.clk})
		_, _ = snd.Send(runCtx, stdin, stdout, []zproto.SendSource{
			&rawSendSource{meta: zproto.FileMeta{Name: "r1.bin", Size: int64(len(p1)), HasSize: true}, data: p1},
			&rawSendSource{meta: zproto.FileMeta{Name: "r2.bin", Size: int64(len(p2)), HasSize: true}, data: p2},
		})
		return exitOutcome(1)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dlDir := mustLocalDir(t, "/local/recv-mid-cancel")
	offerN := 0
	_, err := rig.svc.RecvRemote(ctx, uczmodem.RemoteRecvRequest{
		Plan:        rig.plan,
		NodeID:      "node-zm-1",
		RemoteFiles: []pathalg.RemotePath{mustRemotePath(t, "/tmp/r1.bin"), mustRemotePath(t, "/tmp/r2.bin")},
		LocalDir:    algebraic.Some(dlDir),
		ConfirmPrompt: func(_ context.Context, _ domzmodem.FileMeta, _ pathalg.LocalDir) (uczmodem.ConfirmAction, error) {
			offerN++
			if offerN == 2 {
				cancel()
				return uczmodem.ConfirmActionAbort, context.Canceled
			}
			return uczmodem.ConfirmActionAccept, nil
		},
	})
	if err == nil {
		t.Fatal("expected mid-batch cancel error on RecvRemote")
	}
	assertAuditActionWithSHA256(t, rig.auditClust, "zmodem_recv_file", p1)
}

func testCriticalAuditErrNotMaskedByRunErr(t *testing.T) {
	clk := sim.NewSimClock(sim.DefaultBaseTime())
	rng := sim.NewSeededRand(20261234)
	clust := sim.NewSimAuditCluster()
	baseSink, err := clust.NewSinkFromEntropy(rng.Fork())
	if err != nil {
		t.Fatalf("NewSinkFromEntropy: %v", err)
	}
	faultSink := &failingSubAuditSink{
		inner:   baseSink,
		failErr: ports.ErrAuditPostWrite,
	}
	faultSink.failAfter.Store(1)

	rig := newRemoteTestRig(t, remoteRigOpts{
		clock:     clk,
		auditSink: faultSink,
	})
	defer rig.close()

	p1 := deterministicPayload(4096, 71)
	p2 := deterministicPayload(4096, 72)
	s1 := mustLocalSource(t, "/local/a1.bin")
	s2 := mustLocalSource(t, "/local/a2.bin")
	_ = rig.readFS.PutFile(s1, p1)
	_ = rig.readFS.PutFile(s2, p2)

	rig.dialer.handler = func(runCtx context.Context, _ execution.CommandPlan, _ ports.ExecStreams, stdin io.Reader, stdout, _ io.Writer) execution.ExecutionOutcome {
		offerN := 0
		rx := zproto.NewReceiver(zproto.ReceiverOptions{
			Clock: rig.clk,
			OnFileOffer: func(_ context.Context, _ zproto.FileMeta) (zproto.FileDecision, error) {
				offerN++
				if offerN == 2 {
					return zproto.FileDecision{Action: zproto.DecisionAbort}, nil
				}
				return zproto.FileDecision{Action: zproto.DecisionAccept, Sink: &memSink{}}, nil
			},
		})
		_, _ = rx.Receive(runCtx, stdin, stdout)
		return exitOutcome(1)
	}

	_, runErr := rig.svc.SendRemote(context.Background(), uczmodem.RemoteSendRequest{
		Plan:          rig.plan,
		NodeID:        "node-zm-1",
		LocalFiles:    []pathalg.LocalSourcePath{s1, s2},
		SymlinkPolicy: pathalg.SymlinkReject,
	})
	if !errors.Is(runErr, gate.ErrGateHalted) && !errors.Is(runErr, ports.ErrAuditPostWrite) {
		t.Fatalf("expected critical audit error (ErrGateHalted/ErrAuditPostWrite) to surface, got %v", runErr)
	}
}

func assertAuditActionWithSHA256(t *testing.T, clust *sim.SimAuditCluster, action string, data []byte) {
	t.Helper()
	wantDig := security.DigestFromSHA256(sha256.Sum256(data))
	for _, ent := range clust.Entries() {
		if ent.Binding().Action() == action && ent.Binding().Parameters()["sha256"] == wantDig.String() {
			return
		}
	}
	t.Fatalf("missing %s sub-audit for completed file (sha256=%s)", action, wantDig)
}

func TestService_Remote_CustomRemoteCmdHardening(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx := context.Background()
	rig := newRemoteTestRig(t, remoteRigOpts{})
	defer rig.close()

	srcPath := mustLocalSource(t, "/local/cmd.txt")
	_ = rig.readFS.PutFile(srcPath, []byte("ok"))

	// 1. C1 controls and Unicode Bidi overrides rejected.
	for _, badCmd := range []string{"rz \u0085-e", "rz \u202e-e", "rz\x00-e"} {
		_, err := rig.svc.SendRemote(ctx, uczmodem.RemoteSendRequest{
			Plan:          rig.plan,
			NodeID:        "node-zm-1",
			LocalFiles:    []pathalg.LocalSourcePath{srcPath},
			SymlinkPolicy: pathalg.SymlinkReject,
			RemoteCmd:     badCmd,
		})
		if !errors.Is(err, uczmodem.ErrInvalidRequest) {
			t.Fatalf("RemoteCmd %q: expected ErrInvalidRequest, got %v", badCmd, err)
		}
	}

	// 2. Custom command combined with RemoteDir is grouped inside { ...; } after cd &&.
	rig.dialer.handler = func(runCtx context.Context, _ execution.CommandPlan, _ ports.ExecStreams, stdin io.Reader, stdout, _ io.Writer) execution.ExecutionOutcome {
		rx := zproto.NewReceiver(zproto.ReceiverOptions{
			Clock: rig.clk,
			OnFileOffer: func(_ context.Context, _ zproto.FileMeta) (zproto.FileDecision, error) {
				return zproto.FileDecision{Action: zproto.DecisionAccept, Sink: &memSink{}}, nil
			},
		})
		if _, err := rx.Receive(runCtx, stdin, stdout); err != nil {
			return exitOutcome(1)
		}
		return exitOutcome(0)
	}
	_, err := rig.svc.SendRemote(ctx, uczmodem.RemoteSendRequest{
		Plan:          rig.plan,
		NodeID:        "node-zm-1",
		LocalFiles:    []pathalg.LocalSourcePath{srcPath},
		SymlinkPolicy: pathalg.SymlinkReject,
		RemoteDir:     algebraic.Some(mustRemotePath(t, "/tmp/custom dir")),
		RemoteCmd:     "rz -e || true",
	})
	if err != nil {
		t.Fatalf("SendRemote custom cmd: %v", err)
	}
	cmdStr, _ := rig.dialer.snapshotLast()
	if cmdStr != "cd -- '/tmp/custom dir' && { rz -e || true; }" {
		t.Fatalf("expected grouped custom remote command, got %q", cmdStr)
	}
}
