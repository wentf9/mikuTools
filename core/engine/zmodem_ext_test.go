package engine_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"go.uber.org/goleak"

	"github.com/wentf9/xops-cli/core/conc"
	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/domain/execution"
	"github.com/wentf9/xops-cli/core/domain/inventory"
	"github.com/wentf9/xops-cli/core/domain/netaddr"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	"github.com/wentf9/xops-cli/core/domain/plan"
	"github.com/wentf9/xops-cli/core/domain/security"
	domzmodem "github.com/wentf9/xops-cli/core/domain/zmodem"
	"github.com/wentf9/xops-cli/core/engine"
	"github.com/wentf9/xops-cli/core/events"
	"github.com/wentf9/xops-cli/core/internal/sim"
	"github.com/wentf9/xops-cli/core/osfs"
	"github.com/wentf9/xops-cli/core/ports"
)

type spyFilePickerPort struct {
	calls atomic.Int64
}

func (s *spyFilePickerPort) Capabilities() ports.FilePickerCaps {
	return ports.FilePickerCaps{Prompt: true}
}

func (s *spyFilePickerPort) PickFiles(_ context.Context, _ ports.FilePickerRequest) (ports.FilePickerResult, error) {
	s.calls.Add(1)
	return algebraic.Zero[ports.FilePickerResult](), ports.ErrUnsupported
}

func TestEngine_ZModemConfigOptionAndSessionOverride(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx := context.Background()

	// 1. Storage.ZModem = None -> defaults to zmodem.DefaultConfig() (Enabled=true).
	engDefault := newMinimalZModemEngine(t, engine.PolicyProfileDirectOperator, algebraic.None[domzmodem.Config](), nil, nil)
	defer closeEngineChecked(t, engDefault)

	effCfg, err := engDefault.ZModem().EffectiveZModemConfig(algebraic.None[domzmodem.SessionOverride]())
	if err != nil {
		t.Fatalf("EffectiveZModemConfig(None): %v", err)
	}
	if !effCfg.Enabled() {
		t.Fatal("expected Enabled()=true by default when Storage.ZModem is None")
	}

	ov, err := domzmodem.NewSessionOverride(domzmodem.SessionOverrideSpec{
		Overwrite:       algebraic.Some(domzmodem.OverwriteRename),
		EscapeCtrlChars: algebraic.Some(true),
	})
	if err != nil {
		t.Fatalf("NewSessionOverride: %v", err)
	}
	effOv, err := engDefault.ZModem().EffectiveZModemConfig(algebraic.Some(ov))
	if err != nil {
		t.Fatalf("EffectiveZModemConfig(override): %v", err)
	}
	if effOv.Overwrite() != domzmodem.OverwriteRename || !effOv.EscapeCtrlChars() {
		t.Fatalf("override not applied: overwrite=%v esc=%v", effOv.Overwrite(), effOv.EscapeCtrlChars())
	}

	// 2. Storage.ZModem = Some(DisabledConfig()) -> Enabled=false and SendRemote fails closed.
	engDisabled := newMinimalZModemEngine(t, engine.PolicyProfileDirectOperator, algebraic.Some(domzmodem.DisabledConfig()), nil, nil)
	defer closeEngineChecked(t, engDisabled)

	disCfg, err := engDisabled.ZModem().EffectiveZModemConfig(algebraic.None[domzmodem.SessionOverride]())
	if err != nil || disCfg.Enabled() {
		t.Fatalf("expected DisabledConfig, got enabled=%v err=%v", disCfg.Enabled(), err)
	}
	srcPath, _ := pathalg.ParseLocalSourcePath(t.TempDir() + "/dummy.txt")
	_, sendErr := engDisabled.ZModem().SendRemote(ctx, engine.ZModemSendRemoteRequest{
		RemoteCall: engine.RemoteCall{
			TargetInput: engine.TargetInput{TargetSpec: "ops@198.51.100.80:22"},
		},
		LocalFiles:    []pathalg.LocalSourcePath{srcPath},
		SymlinkPolicy: pathalg.SymlinkReject,
	})
	if !errors.Is(sendErr, domzmodem.ErrDisabled) {
		t.Fatalf("expected ErrDisabled from disabled engine, got %v", sendErr)
	}

	// 3. Storage.ZModem = Some(zero-invalid Config{}) -> engine.New fails closed with ErrInvalidConfig.
	clk := sim.NewSimClock(sim.DefaultBaseTime())
	rng := sim.NewSeededRand(20261231)
	auditClust := sim.NewSimAuditCluster()
	auditSink, _ := auditClust.NewSinkFromEntropy(rng.Fork())
	defer func() { _ = auditSink.Close() }()
	_, badErr := engine.New(engine.Config{
		Security: engine.SecurityConfig{
			Profile:    engine.PolicyProfileDirectOperator,
			Guardrail:  engine.DefaultGuardrailConfig(),
			AuditSink:  auditSink,
			Reconciler: auditClust,
		},
		Runtime: engine.RuntimeConfig{
			Clock:   clk,
			Entropy: rng.Fork(),
		},
		Storage: engine.StorageConfig{
			ZModem: algebraic.Some(algebraic.Zero[domzmodem.Config]()),
		},
	})
	if !errors.Is(badErr, engine.ErrInvalidConfig) {
		t.Fatalf("expected ErrInvalidConfig for invalid Storage.ZModem, got %v", badErr)
	}
}

func TestEngine_ZModem_MCPIsolation(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx := context.Background()

	pickerSpy := &spyFilePickerPort{}
	scopedFS := sim.NewSimScopedRootFS(sim.NewSimClock(sim.DefaultBaseTime()))
	transferRoot, _ := pathalg.ParseLocalDir("/mcp-zm-iso/transfers")
	if err := scopedFS.EnsureRoot(transferRoot, 0o700); err != nil {
		t.Fatalf("EnsureRoot: %v", err)
	}

	eng := newMinimalZModemEngine(t, engine.PolicyProfileStrictAgent, algebraic.Some(domzmodem.DefaultConfig()), pickerSpy, nil)
	defer closeEngineChecked(t, eng)

	srv, err := eng.NewMCPServer(engine.MCPConfig{
		TransferRoot: algebraic.Some(transferRoot),
	})
	if err != nil {
		t.Fatalf("NewMCPServer: %v", err)
	}
	if _, err := srv.Prepare(ctx); err != nil {
		t.Fatalf("Prepare: %v", err)
	}

	// Verify tools/list exposes zero ZMODEM tools.
	rawList, _ := jsonv2.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"})
	respBytes, hasResp, err := srv.HandleMessage(ctx, rawList)
	if err != nil || !hasResp {
		t.Fatalf("tools/list failed: hasResp=%v err=%v", hasResp, err)
	}
	lowerResp := strings.ToLower(string(respBytes))
	for _, forbidden := range []string{"zmodem", "filepicker", "\"rz\"", "\"sz\""} {
		if strings.Contains(lowerResp, forbidden) {
			t.Fatalf("MCP tools/list leaked forbidden tool %s: %s", forbidden, respBytes)
		}
	}

	// Verify invoking zmodem tools directly over MCP JSON-RPC fails closed.
	for i, toolName := range []string{"zmodem", "zmodem_send", "zmodem_recv"} {
		rawCall, _ := jsonv2.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      10 + i,
			"method":  "tools/call",
			"params":  map[string]any{"name": toolName, "arguments": map[string]any{}},
		})
		callResp, ok, cErr := srv.HandleMessage(ctx, rawCall)
		if cErr != nil || !ok {
			t.Fatalf("HandleMessage(%s): ok=%v err=%v", toolName, ok, cErr)
		}
		if !strings.Contains(string(callResp), `"error"`) && !strings.Contains(string(callResp), `"isError":true`) {
			t.Fatalf("expected MCP rejection for %s, got %s", toolName, callResp)
		}
	}
	if pickerSpy.calls.Load() != 0 {
		t.Fatalf("MCP path must never touch FilePickerPort, calls=%d", pickerSpy.calls.Load())
	}
}

type engineZModemDialer struct {
	clk        ports.Clock
	rng        *sim.SeededRand
	remoteRoot pathalg.LocalDir
	remoteFS   ports.ScopedRootFS
	remoteRead ports.OperatorReadFS
	dialCount  atomic.Int64
	mu         sync.Mutex
	lastCmd    string
}

func (d *engineZModemDialer) DialHop(_ context.Context, hop plan.HopSpec, dig plan.HopDigest, _ ports.TransportConn) (ports.TransportConn, error) {
	d.dialCount.Add(1)
	c := &engineZModemConn{dialer: d, dig: dig, ep: hop.Endpoint()}
	c.alive.Store(true)
	return c, nil
}

type engineZModemConn struct {
	dialer *engineZModemDialer
	dig    plan.HopDigest
	ep     netaddr.Endpoint
	alive  atomic.Bool
}

func (c *engineZModemConn) HopDigest() plan.HopDigest           { return c.dig }
func (c *engineZModemConn) Endpoint() netaddr.Endpoint          { return c.ep }
func (c *engineZModemConn) IsAlive() bool                       { return c.alive.Load() }
func (c *engineZModemConn) SendKeepalive(context.Context) error { return nil }
func (c *engineZModemConn) Close() error                        { c.alive.Store(false); return nil }
func (c *engineZModemConn) DialTCP(context.Context, netaddr.HostPort) (net.Conn, error) {
	return nil, ports.ErrUnsupported
}
func (c *engineZModemConn) ListenTCP(context.Context, string) (net.Listener, error) {
	return nil, ports.ErrUnsupported
}
func (c *engineZModemConn) DialStreamLocal(context.Context, pathalg.RemotePath) (net.Conn, error) {
	return nil, ports.ErrUnsupported
}
func (c *engineZModemConn) ListenStreamLocal(context.Context, pathalg.RemotePath) (net.Listener, error) {
	return nil, ports.ErrUnsupported
}
func (c *engineZModemConn) OpenTUN(context.Context, ports.TUNSpec) (io.ReadWriteCloser, error) {
	return nil, ports.ErrUnsupported
}
func (c *engineZModemConn) OpenRemoteFS(context.Context) (ports.RemoteFSPort, error) {
	return nil, ports.ErrUnsupported
}

type engineBufPipe struct {
	mu     sync.Mutex
	cond   *sync.Cond
	buf    bytes.Buffer
	closed bool
}

func newEngineBufPipe() *engineBufPipe {
	p := &engineBufPipe{}
	p.cond = sync.NewCond(&p.mu)
	return p
}

func (p *engineBufPipe) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return 0, io.ErrClosedPipe
	}
	n, _ := p.buf.Write(b)
	p.cond.Broadcast()
	return n, nil
}

func (p *engineBufPipe) Read(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for p.buf.Len() == 0 && !p.closed {
		p.cond.Wait()
	}
	if p.buf.Len() == 0 {
		return 0, io.EOF
	}
	return p.buf.Read(b)
}

func (p *engineBufPipe) Close() error {
	p.mu.Lock()
	p.closed = true
	p.cond.Broadcast()
	p.mu.Unlock()
	return nil
}

func (c *engineZModemConn) OpenSession(context.Context) (ports.RemoteSession, error) {
	return &engineZModemSession{
		dialer: c.dialer,
		inP:    newEngineBufPipe(),
		outP:   newEngineBufPipe(),
		errP:   newEngineBufPipe(),
		doneCh: make(chan struct{}),
	}, nil
}

type engineZModemSession struct {
	dialer    *engineZModemDialer
	inP       *engineBufPipe
	outP      *engineBufPipe
	errP      *engineBufPipe
	doneCh    chan struct{}
	nursery   *conc.Nursery
	closeOnce sync.Once
	mu        sync.Mutex
	outcome   execution.ExecutionOutcome
	started   bool
}

func (s *engineZModemSession) StdinPipe() (io.WriteCloser, error)                  { return s.inP, nil }
func (s *engineZModemSession) StdoutPipe() (io.Reader, error)                      { return s.outP, nil }
func (s *engineZModemSession) StderrPipe() (io.Reader, error)                      { return s.errP, nil }
func (s *engineZModemSession) ResizePTY(context.Context, ports.TerminalSize) error { return nil }
func (s *engineZModemSession) Signal(context.Context, string) error                { return nil }
func (s *engineZModemSession) StartShell(context.Context, ports.ExecStreams) error {
	return ports.ErrUnsupported
}
func (s *engineZModemSession) StartSubsystem(context.Context, string, ports.ExecStreams) error {
	return ports.ErrUnsupported
}

func (s *engineZModemSession) Start(ctx context.Context, cmd execution.CommandPlan, _ ports.ExecStreams) error {
	s.dialer.mu.Lock()
	s.dialer.lastCmd = cmd.Command()
	s.dialer.mu.Unlock()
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
			_ = s.outP.Close()
			_ = s.errP.Close()
			_ = s.inP.Close()
			close(s.doneCh)
		}()
		deps := engine.ZModemLocalStdioDeps{
			ScopedFS:       s.dialer.remoteFS,
			OperatorReadFS: s.dialer.remoteRead,
			Clock:          s.dialer.clk,
			Entropy:        s.dialer.rng.Fork(),
		}
		cfgSpec := domzmodem.DefaultConfigSpec()
		cfgSpec.ConfirmDownload = false
		cfgSpec.Overwrite = domzmodem.OverwriteForce
		cfg, _ := domzmodem.NewConfig(cfgSpec)

		var runErr error
		if strings.Contains(cmd.Command(), "rz") {
			_, runErr = engine.RunLocalRZ(runCtx, deps, engine.ZModemLocalRZRequest{
				Stdin:         s.inP,
				Stdout:        s.outP,
				DownloadDir:   s.dialer.remoteRoot,
				Config:        algebraic.Some(cfg),
				DisableRawTTY: true,
			})
		} else {
			remoteSrc, _ := pathalg.ParseLocalSourcePath(s.dialer.remoteRoot.String() + "/uploaded.bin")
			_, runErr = engine.RunLocalSZ(runCtx, deps, engine.ZModemLocalSZRequest{
				Stdin:         s.inP,
				Stdout:        s.outP,
				LocalFiles:    []pathalg.LocalSourcePath{remoteSrc},
				SymlinkPolicy: pathalg.SymlinkReject,
				Config:        algebraic.Some(cfg),
				DisableRawTTY: true,
			})
		}
		code := int32(0)
		if runErr != nil {
			code = 1
		}
		st := execution.NewExitCode(code)
		out, _ := execution.NewOutcomeCompleted(st, false)
		s.mu.Lock()
		s.outcome = out
		s.mu.Unlock()
		return nil
	})
}

func (s *engineZModemSession) Wait(ctx context.Context) (execution.ExecutionOutcome, error) {
	select {
	case <-s.doneCh:
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.outcome, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (s *engineZModemSession) Close() error {
	s.closeOnce.Do(func() {
		s.mu.Lock()
		nursery := s.nursery
		started := s.started
		s.mu.Unlock()
		if nursery != nil {
			nursery.Cancel(context.Canceled)
		}
		_ = s.inP.Close()
		_ = s.outP.Close()
		_ = s.errP.Close()
		if started && nursery != nil {
			_ = nursery.Wait()
		}
	})
	return nil
}

func TestEngine_ZModemFacade_SendAndRecvRemoteRoundTrip(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx := context.Background()

	clk := sim.NewSimClock(sim.DefaultBaseTime())
	rng := sim.NewSeededRand(20261231)
	localFS := osfs.NewScopedRootFS()
	localReadFS := osfs.NewOperatorReadFS()
	localSrcDir, _ := pathalg.ParseLocalDir(t.TempDir())
	localDstDir, _ := pathalg.ParseLocalDir(t.TempDir())
	remoteDir, _ := pathalg.ParseLocalDir(t.TempDir())

	payload := bytes.Repeat([]byte("zmodem-engine-roundtrip-0123456789\n"), 512)
	srcDest, _ := pathalg.ParseLocalRootedDest("uploaded.bin")
	if err := localFS.WithRoot(localSrcDir, func(root ports.RootHandle) error {
		return root.AtomicReplace(srcDest, 0o644, func(w io.Writer) error {
			_, wErr := w.Write(payload)
			return wErr
		})
	}); err != nil {
		t.Fatalf("seed upload file: %v", err)
	}

	dialer := &engineZModemDialer{
		clk:        clk,
		rng:        rng.Fork(),
		remoteRoot: remoteDir,
		remoteFS:   localFS,
		remoteRead: localReadFS,
	}

	auditClust := sim.NewSimAuditCluster()
	auditSink, err := auditClust.NewSinkFromEntropy(rng.Fork())
	if err != nil {
		t.Fatalf("NewSinkFromEntropy: %v", err)
	}
	cfgSpec := domzmodem.DefaultConfigSpec()
	cfgSpec.ConfirmDownload = false
	cfgSpec.Overwrite = domzmodem.OverwriteForce
	zmCfg, err := domzmodem.NewConfig(cfgSpec)
	if err != nil {
		t.Fatalf("NewConfig: %v", err)
	}
	var emptyGraph inventory.Graph
	invStore, _ := sim.NewSimInventoryStore(emptyGraph)
	eng, err := engine.New(engine.Config{
		Security: engine.SecurityConfig{
			Profile:    engine.PolicyProfileDirectOperator,
			Guardrail:  engine.DefaultGuardrailConfig(),
			AuditSink:  auditSink,
			Reconciler: auditClust,
		},
		Runtime: engine.RuntimeConfig{
			Clock:          clk,
			Entropy:        rng.Fork(),
			ScopedFS:       localFS,
			OperatorReadFS: localReadFS,
		},
		Storage: engine.StorageConfig{
			InventoryStore: invStore,
			ZModem:         algebraic.Some(zmCfg),
		},
		Network: engine.NetworkConfig{
			HostTrust: sim.NewSimHostTrust(),
			Dialer:    dialer,
		},
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	defer closeEngineChecked(t, eng)

	// 1. SendRemote
	srcPath, _ := pathalg.ParseLocalSourcePath(localSrcDir.String() + "/uploaded.bin")
	sendStream, err := eng.NewOperationStream(ctx, 64)
	if err != nil {
		t.Fatalf("NewOperationStream: %v", err)
	}
	sendSum, err := eng.ZModem().SendRemote(ctx, engine.ZModemSendRemoteRequest{
		RemoteCall: engine.RemoteCall{
			TargetInput: engine.TargetInput{TargetSpec: "ops@198.51.100.90:22"},
			CallOptions: engine.CallOptions{OperationStream: sendStream},
		},
		LocalFiles:    []pathalg.LocalSourcePath{srcPath},
		SymlinkPolicy: pathalg.SymlinkReject,
	})
	if err != nil {
		t.Fatalf("SendRemote: %v", err)
	}
	if sendSum.FilesSucceeded != 1 {
		t.Fatalf("unexpected send summary: %+v", sendSum)
	}
	sawSendProgress := false
	for ev, sErr := range sendStream.All(ctx) {
		if sErr != nil {
			break
		}
		if _, ok := ev.(*events.TransferProgressEvent); ok {
			sawSendProgress = true
		}
	}
	if !sawSendProgress {
		t.Fatal("expected TransferProgressEvent from SendRemote")
	}

	// 2. RecvRemote back from remoteDir to localDstDir
	remPath, _ := pathalg.ParseRemotePath("/remote/uploaded.bin")
	recvSum, err := eng.ZModem().RecvRemote(ctx, engine.ZModemRecvRemoteRequest{
		RemoteCall: engine.RemoteCall{
			TargetInput: engine.TargetInput{TargetSpec: "ops@198.51.100.90:22"},
		},
		RemoteFiles: []pathalg.RemotePath{remPath},
		LocalDir:    algebraic.Some(localDstDir),
	})
	if err != nil {
		t.Fatalf("RecvRemote: %v", err)
	}
	if recvSum.FilesSucceeded != 1 {
		t.Fatalf("unexpected recv summary: %+v", recvSum)
	}
	wantDig := security.DigestFromSHA256(sha256.Sum256(payload))
	gotDig, ok := recvSum.Files[0].Digest.Get()
	if !ok || gotDig != wantDig {
		t.Fatalf("round-trip SHA-256 mismatch: got=%v(%v) want=%v", gotDig, ok, wantDig)
	}
	limits, _ := ports.NewReadLimits(1 << 20)
	var roundTripped []byte
	if err := localFS.WithRoot(localDstDir, func(root ports.RootHandle) error {
		var rErr error
		roundTripped, rErr = root.ReadAllBounded(srcDest, limits)
		return rErr
	}); err != nil {
		t.Fatalf("read round-tripped file: %v", err)
	}
	if !bytes.Equal(roundTripped, payload) {
		t.Fatal("round-tripped bytes mismatch")
	}
}

func TestEngine_StandaloneRunLocalRZAndSZ_InitFree(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx := context.Background()

	clk := sim.NewSimClock(sim.DefaultBaseTime())
	rng := sim.NewSeededRand(20261231)
	scopedFS := sim.NewSimScopedRootFS(clk)
	readFS := sim.NewSimOperatorReadFS()
	dlDir, _ := pathalg.ParseLocalDir("/standalone/dl")
	srcPath, _ := pathalg.ParseLocalSourcePath("/standalone/in.txt")
	payload := []byte("init-free-standalone-zmodem")
	_ = readFS.PutFile(srcPath, payload)

	cfgSpec := domzmodem.DefaultConfigSpec()
	cfgSpec.ConfirmDownload = false
	cfgSpec.Overwrite = domzmodem.OverwriteForce
	cfg, _ := domzmodem.NewConfig(cfgSpec)

	deps := engine.ZModemLocalStdioDeps{
		ScopedFS:       scopedFS,
		OperatorReadFS: readFS,
		Clock:          clk,
		Entropy:        rng,
	}
	sToR := newEngineBufPipe()
	rToS := newEngineBufPipe()
	var szErr, rzErr error
	var rzSum engine.ZModemTransferSummary
	_ = conc.RunWait(ctx, func(scopeCtx context.Context, n *conc.Nursery) error {
		_ = n.Go(func(gCtx context.Context) error {
			defer func() {
				_ = sToR.Close()
				_ = rToS.Close()
			}()
			_, szErr = engine.RunLocalSZ(gCtx, deps, engine.ZModemLocalSZRequest{
				Stdin:         rToS,
				Stdout:        sToR,
				LocalFiles:    []pathalg.LocalSourcePath{srcPath},
				SymlinkPolicy: pathalg.SymlinkReject,
				Config:        algebraic.Some(cfg),
				DisableRawTTY: true,
			})
			return nil
		})
		_ = n.Go(func(gCtx context.Context) error {
			defer func() {
				_ = rToS.Close()
				_ = sToR.Close()
			}()
			rzSum, rzErr = engine.RunLocalRZ(gCtx, deps, engine.ZModemLocalRZRequest{
				Stdin:         sToR,
				Stdout:        rToS,
				DownloadDir:   dlDir,
				Config:        algebraic.Some(cfg),
				DisableRawTTY: true,
			})
			return nil
		})
		return nil
	})
	if szErr != nil || rzErr != nil {
		t.Fatalf("standalone RunLocal failed: sz=%v rz=%v", szErr, rzErr)
	}
	if rzSum.FilesSucceeded != 1 {
		t.Fatalf("expected 1 received file, got %+v", rzSum)
	}
}

func TestEngine_ZModemFacade_UninitializedAndClosedFailClosed(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx := context.Background()

	var zeroFacade engine.ZModemFacade
	if _, err := zeroFacade.EffectiveZModemConfig(algebraic.None[domzmodem.SessionOverride]()); !errors.Is(err, engine.ErrEngineNotInitialized) {
		t.Fatalf("expected ErrEngineNotInitialized on zero facade, got %v", err)
	}
	if _, err := zeroFacade.RunLocalRZ(ctx, engine.ZModemLocalRZRequest{}); !errors.Is(err, engine.ErrEngineNotInitialized) {
		t.Fatalf("expected ErrEngineNotInitialized on RunLocalRZ, got %v", err)
	}

	eng := newMinimalZModemEngine(t, engine.PolicyProfileDirectOperator, algebraic.None[domzmodem.Config](), nil, nil)
	if err := eng.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := eng.ZModem().EffectiveZModemConfig(algebraic.None[domzmodem.SessionOverride]()); !errors.Is(err, engine.ErrEngineClosed) {
		t.Fatalf("expected ErrEngineClosed after Close, got %v", err)
	}
	if _, err := eng.ZModem().RunLocalSZ(ctx, engine.ZModemLocalSZRequest{}); !errors.Is(err, engine.ErrEngineClosed) {
		t.Fatalf("expected ErrEngineClosed on RunLocalSZ after Close, got %v", err)
	}
}

func TestEngine_ZModemErrorCodeClassification(t *testing.T) {
	cases := []struct {
		src      error
		wantCode string
	}{
		{domzmodem.ErrDisabled, "zmodem_disabled"},
		{domzmodem.ErrAborted, "zmodem_aborted"},
		{domzmodem.ErrProtocol, "zmodem_protocol"},
		{domzmodem.ErrChecksum, "zmodem_checksum"},
		{domzmodem.ErrTimeout, "zmodem_timeout"},
		{domzmodem.ErrRejected, "zmodem_rejected"},
		{domzmodem.ErrNoFilesSelected, "zmodem_no_files_selected"},
		{domzmodem.ErrUnsupportedDirectTTY, "zmodem_unsupported_direct_tty"},
		{domzmodem.ErrResumeOffsetOverflow, "zmodem_resume_offset_overflow"},
		{domzmodem.ErrInvalidFilename, "zmodem_invalid_filename"},
		{domzmodem.ErrLimitExceeded, "limit_exceeded"},
		{domzmodem.ErrInvalidConfig, "invalid_config"},
	}
	for _, tc := range cases {
		if got := engine.ClassifyErrorCode(tc.src); got != tc.wantCode {
			t.Errorf("ClassifyErrorCode(%v) = %q, want %q", tc.src, got, tc.wantCode)
		}
	}
}

func newMinimalZModemEngine(
	t *testing.T,
	profile engine.PolicyProfile,
	zmCfg algebraic.Option[domzmodem.Config],
	picker ports.FilePickerPort,
	dialer ports.DialerPort,
) *engine.Engine {
	t.Helper()
	clk := sim.NewSimClock(sim.DefaultBaseTime())
	rng := sim.NewSeededRand(20261231)
	auditClust := sim.NewSimAuditCluster()
	auditSink, err := auditClust.NewSinkFromEntropy(rng.Fork())
	if err != nil {
		t.Fatalf("NewSinkFromEntropy: %v", err)
	}
	if dialer == nil {
		dialer = sim.NewSimDialer(clk, rng.Fork())
	}
	var emptyGraph inventory.Graph
	invStore, err := sim.NewSimInventoryStore(emptyGraph)
	if err != nil {
		t.Fatalf("NewSimInventoryStore: %v", err)
	}
	eng, err := engine.New(engine.Config{
		Security: engine.SecurityConfig{
			Profile:    profile,
			Guardrail:  engine.DefaultGuardrailConfig(),
			AuditSink:  auditSink,
			Reconciler: auditClust,
		},
		Runtime: engine.RuntimeConfig{
			Clock:          clk,
			Entropy:        rng.Fork(),
			ScopedFS:       sim.NewSimScopedRootFS(clk),
			OperatorReadFS: sim.NewSimOperatorReadFS(),
			FilePicker:     picker,
		},
		Storage: engine.StorageConfig{
			InventoryStore: invStore,
			ZModem:         zmCfg,
		},
		Network: engine.NetworkConfig{
			HostTrust: sim.NewSimHostTrust(),
			Dialer:    dialer,
		},
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	return eng
}
