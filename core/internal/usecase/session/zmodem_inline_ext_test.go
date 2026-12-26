package session_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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
	ucsess "github.com/wentf9/xops-cli/core/internal/usecase/session"
	uczmodem "github.com/wentf9/xops-cli/core/internal/usecase/zmodem"
	"github.com/wentf9/xops-cli/core/ports"
)

// zmodemWireZRQINIT is a CRC-16 verified ZHEX ZRQINIT frame matching GNU lsz.
const zmodemWireZRQINIT = "**\x18B00000000000000\r\n\x11"

type zmSessionDialer struct {
	directTTY    bool
	runRemote    func(ctx context.Context, remoteIn io.Reader, remoteOut io.Writer) error
	runRemoteAll func(ctx context.Context, remoteIn io.Reader, remoteOut, remoteErr io.Writer) error
}

func (d *zmSessionDialer) DialHop(_ context.Context, hop plan.HopSpec, dig plan.HopDigest, _ ports.TransportConn) (ports.TransportConn, error) {
	return &zmSessionConn{owner: d, dig: dig, ep: hop.Endpoint()}, nil
}

type zmSessionConn struct {
	owner  *zmSessionDialer
	dig    plan.HopDigest
	ep     netaddr.Endpoint
	closed atomic.Bool
}

func (c *zmSessionConn) HopDigest() plan.HopDigest           { return c.dig }
func (c *zmSessionConn) Endpoint() netaddr.Endpoint          { return c.ep }
func (c *zmSessionConn) IsAlive() bool                       { return !c.closed.Load() }
func (c *zmSessionConn) SendKeepalive(context.Context) error { return nil }
func (c *zmSessionConn) Close() error                        { c.closed.Store(true); return nil }
func (c *zmSessionConn) OpenRemoteFS(context.Context) (ports.RemoteFSPort, error) {
	return nil, ports.ErrUnsupported
}
func (c *zmSessionConn) DialTCP(context.Context, netaddr.HostPort) (net.Conn, error) {
	return nil, ports.ErrUnsupported
}
func (c *zmSessionConn) ListenTCP(context.Context, string) (net.Listener, error) {
	return nil, ports.ErrUnsupported
}
func (c *zmSessionConn) DialStreamLocal(context.Context, pathalg.RemotePath) (net.Conn, error) {
	return nil, ports.ErrUnsupported
}
func (c *zmSessionConn) ListenStreamLocal(context.Context, pathalg.RemotePath) (net.Listener, error) {
	return nil, ports.ErrUnsupported
}
func (c *zmSessionConn) OpenTUN(context.Context, ports.TUNSpec) (io.ReadWriteCloser, error) {
	return nil, ports.ErrUnsupported
}
func (c *zmSessionConn) OpenSession(context.Context) (ports.RemoteSession, error) {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	errR, errW := io.Pipe()
	if c.owner.runRemoteAll == nil {
		_ = errW.Close()
	}
	return &zmRemoteSession{
		owner: c.owner,
		inR:   inR,
		inW:   inW,
		outR:  outR,
		outW:  outW,
		errR:  errR,
		errW:  errW,
		done:  make(chan struct{}),
	}, nil
}

type zmRemoteSession struct {
	owner   *zmSessionDialer
	inR     *io.PipeReader
	inW     *io.PipeWriter
	outR    *io.PipeReader
	outW    *io.PipeWriter
	errR    *io.PipeReader
	errW    *io.PipeWriter
	done    chan struct{}
	nursery *conc.Nursery
	waitMu  sync.Mutex
	err     error
	closed  atomic.Bool
}

func (s *zmRemoteSession) UsesDirectNativeTTY() bool          { return s.owner.directTTY }
func (s *zmRemoteSession) StdinPipe() (io.WriteCloser, error) { return s.inW, nil }
func (s *zmRemoteSession) StdoutPipe() (io.Reader, error)     { return s.outR, nil }
func (s *zmRemoteSession) StderrPipe() (io.Reader, error)     { return s.errR, nil }
func (s *zmRemoteSession) ResizePTY(context.Context, ports.TerminalSize) error {
	return nil
}
func (s *zmRemoteSession) Signal(context.Context, string) error { return nil }
func (s *zmRemoteSession) Close() error {
	if s.closed.CompareAndSwap(false, true) {
		_ = s.inW.Close()
		_ = s.inR.Close()
		_ = s.outW.Close()
		_ = s.outR.Close()
		_ = s.errW.Close()
		_ = s.errR.Close()
		if s.nursery != nil {
			_ = s.nursery.Wait()
		}
	}
	return nil
}

func (s *zmRemoteSession) Start(ctx context.Context, _ execution.CommandPlan, streams ports.ExecStreams) error {
	return s.startCommon(ctx, streams)
}

func (s *zmRemoteSession) StartShell(ctx context.Context, streams ports.ExecStreams) error {
	return s.startCommon(ctx, streams)
}

func (s *zmRemoteSession) startCommon(ctx context.Context, streams ports.ExecStreams) error {
	if s.owner.directTTY {
		close(s.done)
		return nil
	}
	outW := io.Writer(s.outW)
	if streams.Stdout != nil {
		outW = streams.Stdout
	}
	inR := io.Reader(s.inR)
	if streams.Stdin != nil {
		inR = streams.Stdin
	}
	n, err := conc.NewNursery(ctx)
	if err != nil {
		return err
	}
	s.nursery = n
	return n.Go(func(rCtx context.Context) error {
		defer func() {
			_ = s.outW.Close()
			_ = s.errW.Close()
			close(s.done)
		}()
		var rErr error
		switch {
		case s.owner.runRemoteAll != nil:
			rErr = s.owner.runRemoteAll(rCtx, inR, outW, s.errW)
		case s.owner.runRemote != nil:
			rErr = s.owner.runRemote(rCtx, inR, outW)
		}
		if rErr != nil {
			s.waitMu.Lock()
			s.err = rErr
			s.waitMu.Unlock()
		}
		return nil
	})
}

func (s *zmRemoteSession) Wait(ctx context.Context) (execution.ExecutionOutcome, error) {
	select {
	case <-s.done:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if s.nursery != nil {
		_ = s.nursery.Wait()
	}
	s.waitMu.Lock()
	rErr := s.err
	s.waitMu.Unlock()
	if rErr != nil {
		return execution.NewOutcomeCompleted(execution.NewExitCode(1), false)
	}
	return execution.NewOutcomeCompleted(execution.NewExitCode(0), false)
}

type zmFakeTermPort struct {
	interactive bool
	mu          sync.Mutex
	outBuf      bytes.Buffer
	rawEntries  atomic.Int32
}

func (t *zmFakeTermPort) IsInteractive() bool { return t.interactive }
func (t *zmFakeTermPort) Size() (ports.TerminalSize, error) {
	return ports.NewTerminalSize(80, 24)
}
func (t *zmFakeTermPort) CanSuspendProcessGroup() (security.Verdict, error) {
	return security.VerdictDeny, nil
}
func (t *zmFakeTermPort) WrapCancelableStdin(_ context.Context, src io.Reader, fn func(io.Reader) error) error {
	return fn(src)
}
func (t *zmFakeTermPort) WithRawTerminal(ctx context.Context, fn func(term ports.TerminalHandle) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	t.rawEntries.Add(1)
	return fn(&zmFakeTermHandle{owner: t})
}
func (t *zmFakeTermPort) Output() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.outBuf.String()
}

type zmFakeTermHandle struct{ owner *zmFakeTermPort }

func (h *zmFakeTermHandle) Read([]byte) (int, error) { return 0, io.EOF }
func (h *zmFakeTermHandle) Write(p []byte) (int, error) {
	h.owner.mu.Lock()
	_, _ = h.owner.outBuf.Write(p)
	h.owner.mu.Unlock()
	return len(p), nil
}
func (h *zmFakeTermHandle) Size() (ports.TerminalSize, error) {
	return ports.NewTerminalSize(80, 24)
}
func (h *zmFakeTermHandle) ResizeEvents() <-chan ports.TerminalSize { return nil }
func (h *zmFakeTermHandle) Relay(ctx context.Context, _ io.Writer, remoteOut io.Reader, _ func(context.Context, ports.TerminalSize) error) error {
	buf := make([]byte, 4096)
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		n, err := remoteOut.Read(buf)
		if n > 0 {
			_, _ = h.Write(buf[:n])
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

type zmFakePrivStreamPort struct {
	runRemote func(ctx context.Context, remoteIn io.Reader, remoteOut io.Writer) error
}

func (p *zmFakePrivStreamPort) RunPrivileged(context.Context, ports.SessionOpener, ports.PrivilegeRequest, *secret.SecretBox, ports.ExecStreams) (execution.ExecutionOutcome, error) {
	return nil, ports.ErrUnsupported
}

func (p *zmFakePrivStreamPort) OpenPrivilegedStream(
	context.Context,
	ports.SessionOpener,
	ports.PrivilegeStreamRequest,
	*secret.SecretBox,
	ports.ExecStreams,
) (ports.OwnedPrivilegedStream, error) {
	return nil, ports.ErrUnsupported
}

func (p *zmFakePrivStreamPort) WithPrivilegedStream(
	ctx context.Context,
	_ ports.SessionOpener,
	_ ports.PrivilegeStreamRequest,
	_ *secret.SecretBox,
	_ ports.ExecStreams,
	fn func(ctx context.Context, stream ports.PrivilegedStreamHandle) error,
) (execution.ExecutionOutcome, error) {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	errR, errW := io.Pipe()
	_ = errW.Close()

	h := &zmFakePrivHandle{inW: inW, outR: outR, errR: errR}
	var cbErr error
	scopeErr := conc.RunScoped(ctx, func(wCtx context.Context, n *conc.Nursery) error {
		if gErr := n.Go(func(rCtx context.Context) error {
			defer func() { _ = outW.Close() }()
			if p.runRemote != nil {
				_ = p.runRemote(rCtx, inR, outW)
			}
			return nil
		}); gErr != nil {
			return gErr
		}
		cbErr = fn(wCtx, h)
		_ = inW.Close()
		_ = inR.Close()
		return nil
	})
	if cbErr != nil {
		return nil, cbErr
	}
	if scopeErr != nil {
		return nil, scopeErr
	}
	return execution.NewOutcomeCompleted(execution.NewExitCode(0), false)
}

type zmFakePrivHandle struct {
	inW  *io.PipeWriter
	outR *io.PipeReader
	errR *io.PipeReader
}

func (h *zmFakePrivHandle) Stdin() io.WriteCloser                               { return h.inW }
func (h *zmFakePrivHandle) Stdout() io.Reader                                   { return h.outR }
func (h *zmFakePrivHandle) Stderr() io.Reader                                   { return h.errR }
func (h *zmFakePrivHandle) ResizePTY(context.Context, ports.TerminalSize) error { return nil }
func (h *zmFakePrivHandle) Signal(context.Context, string) error                { return nil }
func (h *zmFakePrivHandle) Wait(context.Context) (execution.ExecutionOutcome, error) {
	return execution.NewOutcomeCompleted(execution.NewExitCode(0), false)
}

type zmSessionRig struct {
	svc        *ucsess.Service
	zmSvc      *uczmodem.Service
	scopedFS   *sim.SimScopedRootFS
	readFS     *sim.SimOperatorReadFS
	auditClust *sim.SimAuditCluster
	diagSink   *sim.SimDiagnosticSink
	termPort   *zmFakeTermPort
	dlDir      pathalg.LocalDir
	cleanup    func()
}

type zmRigOpts struct {
	profile      gate.PolicyProfileKind
	directTTY    bool
	interactive  bool
	nilFactory   bool
	runRemote    func(ctx context.Context, remoteIn io.Reader, remoteOut io.Writer) error
	runRemoteAll func(ctx context.Context, remoteIn io.Reader, remoteOut, remoteErr io.Writer) error
	privRemote   func(ctx context.Context, remoteIn io.Reader, remoteOut io.Writer) error
}

func newZMSessionRig(t *testing.T, opts zmRigOpts) *zmSessionRig {
	t.Helper()
	clk := sim.NewSimClock(sim.DefaultBaseTime())
	rng := sim.NewSeededRand(20261226)
	bus, err := events.NewSystemBus(events.SystemBusConfig{DefaultSubscriberBuffer: 64})
	if err != nil {
		t.Fatalf("NewSystemBus: %v", err)
	}
	auditClust := sim.NewSimAuditCluster()
	auditSink, err := auditClust.NewSinkFromEntropy(rng.Fork())
	if err != nil {
		t.Fatalf("NewSinkFromEntropy: %v", err)
	}
	dialer := &zmSessionDialer{directTTY: opts.directTTY, runRemote: opts.runRemote, runRemoteAll: opts.runRemoteAll}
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
	pol, err := gate.NewGuardrailPolicy(gate.GuardrailPolicySpec{ApprovalThreshold: security.RiskDangerous})
	if err != nil {
		t.Fatalf("NewGuardrailPolicy: %v", err)
	}
	g, err := gate.NewGate(gate.GateConfig{
		Profile:   prof,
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
	diagSink := sim.NewSimDiagnosticSink()
	dlDir, _ := pathalg.ParseLocalDir("/downloads")
	if err := scopedFS.EnsureRoot(dlDir, 0o755); err != nil {
		t.Fatalf("EnsureRoot: %v", err)
	}
	cfgSpec := domzmodem.DefaultConfigSpec()
	cfgSpec.DownloadDir = algebraic.Some(dlDir)
	cfgSpec.ConfirmDownload = false
	cfgSpec.Overwrite = domzmodem.OverwriteForce
	zmCfg, err := domzmodem.NewConfig(cfgSpec)
	if err != nil {
		t.Fatalf("NewConfig: %v", err)
	}
	termPort := &zmFakeTermPort{interactive: opts.interactive}

	zmSvc, err := uczmodem.NewService(uczmodem.ServiceConfig{
		Gate:           g,
		Pool:           p,
		Clock:          clk,
		Entropy:        rng.Fork(),
		ScopedFS:       scopedFS,
		OperatorReadFS: readFS,
		Terminal:       termPort,
		DiagnosticSink: diagSink,
		SystemBus:      bus,
		DefaultConfig:  zmCfg,
	})
	if err != nil {
		t.Fatalf("uczmodem.NewService: %v", err)
	}
	var factory uczmodem.InlineHandlerFactory = zmSvc
	if opts.nilFactory {
		factory = nil
	}
	var esc ports.PrivilegeEscalationPort
	if opts.privRemote != nil {
		esc = &zmFakePrivStreamPort{runRemote: opts.privRemote}
	}
	sessSvc, err := ucsess.NewService(ucsess.ServiceConfig{
		Gate:           g,
		Pool:           p,
		Clock:          clk,
		Terminal:       termPort,
		Escalator:      esc,
		DiagnosticSink: diagSink,
		ZModemFactory:  factory,
	})
	if err != nil {
		t.Fatalf("ucsess.NewService: %v", err)
	}
	return &zmSessionRig{
		svc:        sessSvc,
		zmSvc:      zmSvc,
		scopedFS:   scopedFS,
		readFS:     readFS,
		auditClust: auditClust,
		diagSink:   diagSink,
		termPort:   termPort,
		dlDir:      dlDir,
		cleanup: func() {
			_ = p.Close()
			bus.Close()
			_ = auditSink.Close()
		},
	}
}

func runLocalSZAsRemote(ctx context.Context, in io.Reader, out io.Writer, name string, data []byte) error {
	readFS := sim.NewSimOperatorReadFS()
	src, _ := pathalg.ParseLocalSourcePath("/remote/" + name)
	if err := readFS.PutFile(src, data); err != nil {
		return err
	}
	_, err := uczmodem.RunLocalSZ(ctx, uczmodem.LocalStdioDeps{
		OperatorReadFS: readFS,
	}, uczmodem.LocalSZRequest{
		Stdin:         in,
		Stdout:        out,
		LocalFiles:    []pathalg.LocalSourcePath{src},
		SymlinkPolicy: pathalg.SymlinkReject,
		DisableRawTTY: true,
	})
	return err
}

func readDownloadedFile(t *testing.T, scopedFS ports.ScopedRootFS, dir pathalg.LocalDir, name string) []byte {
	t.Helper()
	dest, err := pathalg.ParseLocalRootedDest(name)
	if err != nil {
		t.Fatalf("ParseLocalRootedDest: %v", err)
	}
	limits, _ := ports.NewReadLimits(1 << 20)
	var out []byte
	if err := scopedFS.WithRoot(dir, func(root ports.RootHandle) error {
		var rErr error
		out, rErr = root.ReadAllBounded(dest, limits)
		return rErr
	}); err != nil {
		t.Fatalf("ReadAllBounded(%s): %v", name, err)
	}
	return out
}

func TestSession_InlineZModemNormalPTYDownloadAndSubAudit(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	wantData := []byte("inline-pty-zmodem-download-payload")
	rig := newZMSessionRig(t, zmRigOpts{
		interactive: true,
		runRemote: func(rCtx context.Context, rIn io.Reader, rOut io.Writer) error {
			if err := runLocalSZAsRemote(rCtx, rIn, rOut, "report.txt", wantData); err != nil {
				return err
			}
			_, _ = io.WriteString(rOut, "\r\nweb-01$ ")
			return nil
		},
	})
	defer rig.cleanup()

	out, err := rig.svc.Interactive(ctx, ucsess.InteractiveRequest{
		Plan:   mustTestPlan(t, ""),
		NodeID: "web-01",
	})
	if err != nil {
		t.Fatalf("Interactive failed: %v", err)
	}
	if out == nil || !out.IsValid() {
		t.Fatalf("expected valid outcome, got %#v", out)
	}
	got := readDownloadedFile(t, rig.scopedFS, rig.dlDir, "report.txt")
	if !bytes.Equal(got, wantData) {
		t.Fatalf("downloaded file mismatch: got %q, want %q", got, wantData)
	}
	if !strings.Contains(rig.termPort.Output(), "web-01$ ") {
		t.Fatalf("trailing shell prompt lost: %q", rig.termPort.Output())
	}
	var foundAudit bool
	for _, ent := range rig.auditClust.Entries() {
		if ent.Binding().Action() == "zmodem_inline_download" && ent.Phase() == ports.AuditPhaseFinalized {
			foundAudit = true
		}
	}
	if !foundAudit {
		t.Fatal("expected finalized zmodem_inline_download sub-audit record")
	}
}

func TestSession_InlineZModemPrivilegedInteractiveStream(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	wantData := []byte("privileged-sudo-zmodem-download-bytes")
	rig := newZMSessionRig(t, zmRigOpts{
		interactive: true,
		privRemote: func(rCtx context.Context, rIn io.Reader, rOut io.Writer) error {
			if err := runLocalSZAsRemote(rCtx, rIn, rOut, "sudo_out.log", wantData); err != nil {
				return err
			}
			_, _ = io.WriteString(rOut, "\r\nroot@web-01# ")
			return nil
		},
	})
	defer rig.cleanup()

	privPol, err := inventory.NewPrivilegePolicy(inventory.PrivilegePolicySpec{
		Method: inventory.PrivilegePolicySudo,
	})
	if err != nil {
		t.Fatalf("NewPrivilegePolicy: %v", err)
	}
	out, err := rig.svc.Interactive(ctx, ucsess.InteractiveRequest{
		Plan:            mustTestPlan(t, ""),
		NodeID:          "web-01",
		PrivilegePolicy: algebraic.Some(privPol),
		PromptMode:      ports.PrivilegePromptDeny,
	})
	if err != nil {
		t.Fatalf("Privileged Interactive failed: %v", err)
	}
	if out == nil || !out.IsValid() {
		t.Fatalf("expected valid outcome, got %#v", out)
	}
	got := readDownloadedFile(t, rig.scopedFS, rig.dlDir, "sudo_out.log")
	if !bytes.Equal(got, wantData) {
		t.Fatalf("privileged downloaded file mismatch: got %q, want %q", got, wantData)
	}
	if !strings.Contains(rig.termPort.Output(), "root@web-01# ") {
		t.Fatalf("privileged trailing prompt lost: %q", rig.termPort.Output())
	}
}

func TestSession_DirectNativeTTYExplicitFailClosedVsDefaultNotice(t *testing.T) {
	t.Run("explicit_zmodem_fails_closed", func(t *testing.T) {
		defer goleak.VerifyNone(t)
		rig := newZMSessionRig(t, zmRigOpts{interactive: true, directTTY: true})
		defer rig.cleanup()

		ov, err := domzmodem.NewSessionOverride(domzmodem.SessionOverrideSpec{
			Enabled: algebraic.Some(true),
		})
		if err != nil {
			t.Fatalf("NewSessionOverride: %v", err)
		}
		out, err := rig.svc.Interactive(context.Background(), ucsess.InteractiveRequest{
			Plan:           mustTestPlan(t, ""),
			NodeID:         "web-01",
			ZModemOverride: algebraic.Some(ov),
		})
		if !errors.Is(err, domzmodem.ErrUnsupportedDirectTTY) {
			t.Fatalf("expected ErrUnsupportedDirectTTY, got %v", err)
		}
		if out == nil || out.Kind() != execution.OutcomeKindNotStarted {
			t.Fatalf("expected OutcomeNotStarted, got %#v", out)
		}
	})

	t.Run("default_enabled_emits_diagnostic_and_runs_direct_tty", func(t *testing.T) {
		defer goleak.VerifyNone(t)
		rig := newZMSessionRig(t, zmRigOpts{interactive: true, directTTY: true})
		defer rig.cleanup()

		out, err := rig.svc.Interactive(context.Background(), ucsess.InteractiveRequest{
			Plan:   mustTestPlan(t, ""),
			NodeID: "web-01",
		})
		if err != nil {
			t.Fatalf("expected default DirectNativeTTY to succeed, got %v", err)
		}
		if out == nil || out.Kind() != execution.OutcomeKindCompleted {
			t.Fatalf("expected OutcomeCompleted, got %#v", out)
		}
		recs := rig.diagSink.Records()
		found := false
		for _, r := range recs {
			if r.Scope() == "zmodem" && r.Level() == ports.DiagnosticLevelMin {
				found = true
			}
		}
		if !found {
			t.Fatalf("expected level-1 zmodem diagnostic notice on DirectNativeTTY, got %#v", recs)
		}
	})
}

func TestSession_InlineZModemPhysicallyDisabledUnderStrictAgentNonTTYBatchMode(t *testing.T) {
	t.Run("strict_agent_physically_disabled", func(t *testing.T) {
		defer goleak.VerifyNone(t)
		rig := newZMSessionRig(t, zmRigOpts{
			profile:     gate.PolicyProfileStrictAgent,
			interactive: true,
			runRemote: func(_ context.Context, _ io.Reader, rOut io.Writer) error {
				_, _ = rOut.Write([]byte(zmodemWireZRQINIT))
				return nil
			},
		})
		defer rig.cleanup()

		_, err := rig.svc.Interactive(context.Background(), ucsess.InteractiveRequest{
			Plan:   mustTestPlan(t, ""),
			NodeID: "web-01",
		})
		if err != nil {
			t.Fatalf("Interactive under strict_agent: %v", err)
		}
		if !strings.Contains(rig.termPort.Output(), "B00000000000000") {
			t.Fatalf("expected ZRQINIT passed raw without interception under strict_agent, got %q", rig.termPort.Output())
		}
		if rig.termPort.rawEntries.Load() != 1 {
			t.Fatalf("expected single raw terminal entry, got %d", rig.termPort.rawEntries.Load())
		}
	})

	t.Run("non_tty_physically_disabled", func(t *testing.T) {
		defer goleak.VerifyNone(t)
		rig := newZMSessionRig(t, zmRigOpts{
			interactive: false,
			runRemote: func(_ context.Context, _ io.Reader, rOut io.Writer) error {
				_, _ = rOut.Write([]byte(zmodemWireZRQINIT))
				return nil
			},
		})
		defer rig.cleanup()

		var stdout bytes.Buffer
		_, err := rig.svc.Interactive(context.Background(), ucsess.InteractiveRequest{
			Plan:       mustTestPlan(t, ""),
			NodeID:     "web-01",
			RequestTTY: ucsess.RequestTTYNo,
			Stdout:     &stdout,
		})
		if err != nil {
			t.Fatalf("non-TTY Interactive: %v", err)
		}
		if !bytes.Equal(stdout.Bytes(), []byte(zmodemWireZRQINIT)) {
			t.Fatalf("expected raw stream bytes untouched in non-TTY mode, got %q", stdout.Bytes())
		}
	})

	t.Run("batch_mode_physically_disabled", func(t *testing.T) {
		defer goleak.VerifyNone(t)
		rig := newZMSessionRig(t, zmRigOpts{
			interactive: true,
			runRemote: func(_ context.Context, _ io.Reader, rOut io.Writer) error {
				_, _ = rOut.Write([]byte(zmodemWireZRQINIT))
				return nil
			},
		})
		defer rig.cleanup()

		ch, err := netaddr.ParseCanonicalHost("198.51.100.10")
		if err != nil {
			t.Fatalf("ParseCanonicalHost: %v", err)
		}
		ep, err := netaddr.NewEndpoint(ch, 22)
		if err != nil {
			t.Fatalf("NewEndpoint: %v", err)
		}
		cli := option.UnsetOptionLayer().WithBatchMode(true)
		pol, err := option.ResolveEffectivePolicy(
			option.OriginManaged, ep, cli,
			option.UnsetOptionLayer(), option.UnsetOptionLayer(), option.UnsetOptionLayer(),
		)
		if err != nil {
			t.Fatalf("ResolveEffectivePolicy: %v", err)
		}
		_, err = rig.svc.RunExplicitSSHSession(context.Background(), ucsess.ExplicitSSHSessionRequest{
			ExplicitCLI: true,
			Plan:        mustTestPlan(t, ""),
			Policy:      pol,
			NodeID:      "web-01",
		})
		if err != nil {
			t.Fatalf("RunExplicitSSHSession BatchMode: %v", err)
		}
		if !strings.Contains(rig.termPort.Output(), "B00000000000000") {
			t.Fatalf("expected ZRQINIT passed raw without interception in BatchMode, got %q", rig.termPort.Output())
		}
	})
}

func TestSession_InlineZModemStderrAndPreTriggerPassthroughThroughSessrt(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	wantData := []byte("sessrt-handover-payload")
	rig := newZMSessionRig(t, zmRigOpts{
		interactive: true,
		runRemoteAll: func(rCtx context.Context, rIn io.Reader, rOut, rErr io.Writer) error {
			_, _ = io.WriteString(rErr, "sessrt-stderr-visible\r\n")
			// Emit pre-trigger stdout text in the exact same write burst as ZRQINIT.
			_, _ = rOut.Write(append([]byte("PRE-TRIGGER-SESSRT-TEXT\r\n"), []byte(zmodemWireZRQINIT)...))
			if err := runLocalSZAsRemote(rCtx, rIn, rOut, "burst.txt", wantData); err != nil {
				return err
			}
			_, _ = io.WriteString(rOut, "\r\nweb-01-after$ ")
			_, _ = io.WriteString(rErr, "sessrt-stderr-trailing\r\n")
			return nil
		},
	})
	defer rig.cleanup()

	out, err := rig.svc.Interactive(ctx, ucsess.InteractiveRequest{
		Plan:   mustTestPlan(t, ""),
		NodeID: "web-01",
	})
	if err != nil {
		t.Fatalf("Interactive failed: %v", err)
	}
	if out == nil || !out.IsValid() {
		t.Fatalf("expected valid outcome, got %#v", out)
	}
	got := readDownloadedFile(t, rig.scopedFS, rig.dlDir, "burst.txt")
	if !bytes.Equal(got, wantData) {
		t.Fatalf("downloaded file mismatch: got %q, want %q", got, wantData)
	}
	termOut := rig.termPort.Output()
	for _, want := range []string{"PRE-TRIGGER-SESSRT-TEXT", "sessrt-stderr-visible", "sessrt-stderr-trailing", "web-01-after$ "} {
		if !strings.Contains(termOut, want) {
			t.Fatalf("missing %q in terminal output: %q", want, termOut)
		}
	}
}
