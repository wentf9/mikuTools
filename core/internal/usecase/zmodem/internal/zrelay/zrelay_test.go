package zrelay

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"go.uber.org/goleak"

	"github.com/wentf9/xops-cli/core/conc"
	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	"github.com/wentf9/xops-cli/core/domain/secret"
	"github.com/wentf9/xops-cli/core/domain/security"
	domzmodem "github.com/wentf9/xops-cli/core/domain/zmodem"
	"github.com/wentf9/xops-cli/core/internal/gate"
	"github.com/wentf9/xops-cli/core/internal/sim"
	"github.com/wentf9/xops-cli/core/internal/usecase/zmodem/internal/zproto"
	"github.com/wentf9/xops-cli/core/ports"
)

// --- Deterministic test harness primitives ---

type strictStdinTracker struct {
	active        atomic.Int32
	maxConcurrent atomic.Int32
	inRawMode     atomic.Bool
	rawEntries    atomic.Int32
	cookedViol    atomic.Bool
}

func (s *strictStdinTracker) enterStdin(expectRaw bool) {
	if s.inRawMode.Load() != expectRaw {
		s.cookedViol.Store(true)
	}
	cur := s.active.Add(1)
	for {
		prev := s.maxConcurrent.Load()
		if cur <= prev || s.maxConcurrent.CompareAndSwap(prev, cur) {
			break
		}
	}
}

func (s *strictStdinTracker) leaveStdin() {
	s.active.Add(-1)
}

type fakeTermPort struct {
	tracker      *strictStdinTracker
	mu           sync.Mutex
	outBuf       bytes.Buffer
	inCh         chan []byte
	resizeCh     chan ports.TerminalSize
	onWriteFn    func([]byte)
	onAfterRawFn func(entry int32) error
}

func newFakeTermPort(tracker *strictStdinTracker) *fakeTermPort {
	if tracker == nil {
		tracker = &strictStdinTracker{}
	}
	return &fakeTermPort{
		tracker:  tracker,
		inCh:     make(chan []byte, 32),
		resizeCh: make(chan ports.TerminalSize, 8),
	}
}

func (p *fakeTermPort) PushKey(data []byte) {
	p.inCh <- bytes.Clone(data)
}

func (p *fakeTermPort) Output() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.outBuf.String()
}

func (p *fakeTermPort) IsInteractive() bool { return true }
func (p *fakeTermPort) Size() (ports.TerminalSize, error) {
	return ports.NewTerminalSize(80, 24)
}
func (p *fakeTermPort) CanSuspendProcessGroup() (security.Verdict, error) {
	return security.VerdictDeny, nil
}
func (p *fakeTermPort) WrapCancelableStdin(_ context.Context, src io.Reader, fn func(io.Reader) error) error {
	return fn(src)
}

func (p *fakeTermPort) WithRawTerminal(ctx context.Context, fn func(term ports.TerminalHandle) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	entry := p.tracker.rawEntries.Add(1)
	p.tracker.inRawMode.Store(true)
	err := fn(&fakeTermHandle{port: p})
	p.tracker.inRawMode.Store(false)
	if err == nil && p.onAfterRawFn != nil {
		return p.onAfterRawFn(entry)
	}
	return err
}

type fakeTermHandle struct {
	port *fakeTermPort
}

func (h *fakeTermHandle) Read(b []byte) (int, error) {
	data, ok := <-h.port.inCh
	if !ok {
		return 0, io.EOF
	}
	return copy(b, data), nil
}

func (h *fakeTermHandle) Write(b []byte) (int, error) {
	h.port.mu.Lock()
	_, _ = h.port.outBuf.Write(b)
	cb := h.port.onWriteFn
	h.port.mu.Unlock()
	if cb != nil {
		cb(b)
	}
	return len(b), nil
}

func (h *fakeTermHandle) Size() (ports.TerminalSize, error) {
	return ports.NewTerminalSize(80, 24)
}

func (h *fakeTermHandle) ResizeEvents() <-chan ports.TerminalSize {
	return h.port.resizeCh
}

func (h *fakeTermHandle) pumpLocalKeys(ctx context.Context, remoteIn io.Writer) error {
	for {
		select {
		case <-ctx.Done():
			return nil
		case chunk, ok := <-h.port.inCh:
			if !ok {
				return nil
			}
			if _, wErr := remoteIn.Write(chunk); wErr != nil {
				return wErr
			}
		}
	}
}

func (h *fakeTermHandle) pumpResizeEvents(ctx context.Context, onResize func(context.Context, ports.TerminalSize) error) error {
	for {
		select {
		case <-ctx.Done():
			return nil
		case sz, ok := <-h.port.resizeCh:
			if !ok {
				return nil
			}
			if err := onResize(ctx, sz); err != nil {
				return err
			}
		}
	}
}

func (h *fakeTermHandle) drainRemoteOut(ctx context.Context, remoteOut io.Reader) error {
	buf := make([]byte, 4096)
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		nr, rErr := remoteOut.Read(buf)
		if nr > 0 {
			_, _ = h.Write(buf[:nr])
		}
		if rErr != nil {
			if errors.Is(rErr, io.EOF) {
				return nil
			}
			return rErr
		}
	}
}

func (h *fakeTermHandle) Relay(
	ctx context.Context,
	remoteIn io.Writer,
	remoteOut io.Reader,
	onResize func(ctx context.Context, size ports.TerminalSize) error,
) error {
	h.port.tracker.enterStdin(true)
	defer h.port.tracker.leaveStdin()

	return conc.RunScoped(ctx, func(scopeCtx context.Context, n *conc.Nursery) error {
		if err := n.Go(func(c context.Context) error { return h.pumpLocalKeys(c, remoteIn) }); err != nil {
			return err
		}
		if onResize != nil {
			if err := n.Go(func(c context.Context) error { return h.pumpResizeEvents(c, onResize) }); err != nil {
				return err
			}
		}
		return h.drainRemoteOut(scopeCtx, remoteOut)
	})
}

type fakePicker struct {
	tracker *strictStdinTracker
	fn      func(ctx context.Context, req ports.FilePickerRequest) (ports.FilePickerResult, error)
}

func (f *fakePicker) Capabilities() ports.FilePickerCaps {
	return ports.FilePickerCaps{Prompt: true}
}

func (f *fakePicker) PickFiles(ctx context.Context, req ports.FilePickerRequest) (ports.FilePickerResult, error) {
	if f.tracker != nil {
		f.tracker.enterStdin(false)
		defer f.tracker.leaveStdin()
	}
	return f.fn(ctx, req)
}

type fakeInteraction struct {
	tracker *strictStdinTracker
	mu      sync.Mutex
	answers []string
	prompts []string
	idx     int
	fn      func(ctx context.Context, req ports.TextPromptRequest) (string, error)
}

func (f *fakeInteraction) CanInteract() bool { return true }
func (f *fakeInteraction) Confirm(context.Context, ports.ConfirmRequest) (security.Verdict, error) {
	return security.VerdictDeny, ports.ErrUnsupported
}
func (f *fakeInteraction) PromptSecret(context.Context, ports.SecretPromptRequest, func(*secret.SecretBox) error) error {
	return ports.ErrUnsupported
}
func (f *fakeInteraction) PromptText(ctx context.Context, req ports.TextPromptRequest) (string, error) {
	if f.tracker != nil {
		f.tracker.enterStdin(false)
		defer f.tracker.leaveStdin()
	}
	f.mu.Lock()
	f.prompts = append(f.prompts, req.Prompt())
	fn := f.fn
	var ans string
	if fn == nil {
		if f.idx < len(f.answers) {
			ans = f.answers[f.idx]
			f.idx++
		}
	}
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, req)
	}
	return ans, nil
}

// --- In-memory Backend for deterministic zrelay tests ---

type memBackend struct {
	mu           sync.Mutex
	uploadFiles  map[string][]byte
	downloaded   map[string][]byte
	existing     map[string][]byte
	confirmCfg   bool
	overwriteCfg domzmodem.OverwriteMode
}

func newMemBackend(confirm bool, overwrite domzmodem.OverwriteMode) *memBackend {
	return &memBackend{
		uploadFiles:  make(map[string][]byte),
		downloaded:   make(map[string][]byte),
		existing:     make(map[string][]byte),
		confirmCfg:   confirm,
		overwriteCfg: overwrite,
	}
}

func (b *memBackend) PrepareUpload(_ context.Context, paths []pathalg.LocalSourcePath) (UploadBatch, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	sources := make([]zproto.SendSource, 0, len(paths))
	var total uint64
	for _, p := range paths {
		data, ok := b.uploadFiles[p.String()]
		if !ok {
			return nil, ports.ErrNotFound
		}
		sources = append(sources, zproto.NewBytesSource(zproto.FileMeta{
			Name:    p.Base(),
			Size:    int64(len(data)),
			HasSize: true,
			Mode:    0o100644,
		}, data))
		total += uint64(len(data))
	}
	return &memUploadBatch{sources: sources, total: total}, nil
}

func (b *memBackend) NewDownloadSession(confirmFn ConfirmFunc, overwriteFn OverwriteFunc) (DownloadSession, error) {
	dir, _ := pathalg.ParseLocalDir("/tmp/zrelay-test")
	return &memDownloadSession{
		b:           b,
		dir:         dir,
		confirmFn:   confirmFn,
		overwriteFn: overwriteFn,
	}, nil
}

type memUploadBatch struct {
	sources []zproto.SendSource
	total   uint64
}

func (m *memUploadBatch) Sources() []zproto.SendSource { return m.sources }
func (m *memUploadBatch) TotalBytes() uint64           { return m.total }
func (m *memUploadBatch) Release()                     {}
func (m *memUploadBatch) Finalize(_ context.Context, res []zproto.FileResult, _ time.Duration) []AuditFileRecord {
	out := make([]AuditFileRecord, 0, len(res))
	for _, r := range res {
		st := "completed"
		if r.Skipped {
			st = "skipped"
		}
		out = append(out, AuditFileRecord{
			Direction:        domzmodem.DirectionSend,
			FileName:         r.Meta.Name,
			LocalPath:        "/local/" + r.Meta.Name,
			BytesTransferred: uint64(max(r.Bytes, 0)),
			TotalSize:        uint64(max(r.TotalOffset, 0)),
			ResumedFrom:      uint64(max(r.ResumedFrom, 0)),
			Status:           st,
		})
	}
	return out
}

type memSink struct {
	mu  sync.Mutex
	buf []byte
}

func (s *memSink) WriteAt(p []byte, off int64) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	end := int(off) + len(p)
	if end > len(s.buf) {
		grown := make([]byte, end)
		copy(grown, s.buf)
		s.buf = grown
	}
	copy(s.buf[off:], p)
	return len(p), nil
}

type memDownloadSession struct {
	b            *memBackend
	dir          pathalg.LocalDir
	confirmFn    ConfirmFunc
	overwriteFn  OverwriteFunc
	confirmAll   bool
	overwriteAll bool
	activeName   string
	activeSink   *memSink
	results      []AuditFileRecord
}

func (s *memDownloadSession) DownloadDir() pathalg.LocalDir { return s.dir }
func (s *memDownloadSession) Cleanup()                      {}
func (s *memDownloadSession) Results() []AuditFileRecord    { return slices.Clone(s.results) }

func (s *memDownloadSession) OnFileOffer(ctx context.Context, raw zproto.FileMeta) (zproto.FileDecision, error) {
	dest, err := domzmodem.SanitizeRemoteFilename(raw.Name, pathalg.LocalPathFlavorPOSIX)
	if err != nil {
		return zproto.FileDecision{Action: zproto.DecisionAbort}, err
	}
	meta, err := domzmodem.NewFileMeta(domzmodem.FileMetaSpec{
		Name:    dest,
		RawName: raw.Name,
		Size:    algebraic.Some(uint64(max(raw.Size, 0))),
	})
	if err != nil {
		return zproto.FileDecision{Action: zproto.DecisionAbort}, err
	}
	if s.b.confirmCfg && !s.confirmAll && s.confirmFn != nil {
		act, err := s.confirmFn(ctx, meta, s.dir)
		if err != nil {
			return zproto.FileDecision{Action: zproto.DecisionAbort}, err
		}
		switch act {
		case ConfirmAccept:
		case ConfirmAcceptAll:
			s.confirmAll = true
		case ConfirmSkip:
			s.results = append(s.results, AuditFileRecord{
				Direction: domzmodem.DirectionReceive,
				FileName:  dest.String(),
				Status:    "skipped",
			})
			return zproto.FileDecision{Action: zproto.DecisionSkip}, nil
		default:
			return zproto.FileDecision{Action: zproto.DecisionAbort}, domzmodem.ErrAborted
		}
	}

	s.b.mu.Lock()
	existing, exists := s.b.existing[dest.String()]
	s.b.mu.Unlock()

	if exists && s.b.overwriteCfg == domzmodem.OverwriteAsk && !s.overwriteAll && s.overwriteFn != nil {
		canResume := len(existing) > 0 && raw.HasSize && int64(len(existing)) <= raw.Size
		act, err := s.overwriteFn(ctx, meta, int64(len(existing)), canResume)
		if err != nil {
			return zproto.FileDecision{Action: zproto.DecisionAbort}, err
		}
		switch act {
		case OverwriteResume:
			sink := &memSink{buf: bytes.Clone(existing)}
			s.activeName = dest.String()
			s.activeSink = sink
			return zproto.FileDecision{
				Action:          zproto.DecisionResume,
				Sink:            sink,
				ResumeOffset:    int64(len(existing)),
				VerifyResumeCRC: true,
				LocalPrefixCRC:  zproto.CRC32(existing),
				OnCRCMismatch:   zproto.DecisionAbort,
			}, nil
		case OverwriteReplaceAll:
			s.overwriteAll = true
		case OverwriteReplace:
		case OverwriteSkip:
			s.results = append(s.results, AuditFileRecord{
				Direction: domzmodem.DirectionReceive,
				FileName:  dest.String(),
				Status:    "skipped",
			})
			return zproto.FileDecision{Action: zproto.DecisionSkip}, nil
		default:
			return zproto.FileDecision{Action: zproto.DecisionAbort}, domzmodem.ErrAborted
		}
	}

	sink := &memSink{}
	s.activeName = dest.String()
	s.activeSink = sink
	return zproto.FileDecision{
		Action: zproto.DecisionAccept,
		Sink:   sink,
	}, nil
}

func (s *memDownloadSession) OnFileComplete(_ context.Context, res zproto.FileResult) error {
	data := bytes.Clone(s.activeSink.buf)
	s.b.mu.Lock()
	s.b.downloaded[s.activeName] = data
	s.b.mu.Unlock()
	sum := sha256.Sum256(data)
	st := "completed"
	if res.ResumedFrom > 0 {
		st = "resumed"
	}
	s.results = append(s.results, AuditFileRecord{
		Direction:        domzmodem.DirectionReceive,
		FileName:         s.activeName,
		LocalPath:        s.dir.String() + "/" + s.activeName,
		BytesTransferred: uint64(max(res.Bytes, 0)),
		TotalSize:        uint64(max(res.TotalOffset, 0)),
		ResumedFrom:      uint64(max(res.ResumedFrom, 0)),
		Status:           st,
		Digest:           algebraic.Some(security.DigestFromSHA256(sum)),
	})
	return nil
}

func newDefaultRelayNormal(escapeDisconnect func()) func(context.Context, ports.TerminalHandle, io.WriteCloser, io.Reader, func() bool, func()) error {
	return func(phaseCtx context.Context, term ports.TerminalHandle, rawRemoteIn io.WriteCloser, normalOut io.Reader, _ func() bool, onAbort func()) error {
		w := io.Writer(rawRemoteIn)
		if escapeDisconnect != nil {
			w = &escapeSpyWriter{dst: rawRemoteIn, onEscape: func() { escapeDisconnect(); onAbort() }}
		}
		return term.Relay(phaseCtx, w, normalOut, nil)
	}
}

type escapeSpyWriter struct {
	dst      io.Writer
	onEscape func()
	mu       sync.Mutex
	buf      []byte
}

func (e *escapeSpyWriter) Write(p []byte) (int, error) {
	e.mu.Lock()
	e.buf = append(e.buf, p...)
	hasEsc := bytes.Contains(e.buf, []byte("\r~."))
	e.mu.Unlock()
	if hasEsc {
		e.onEscape()
		return 0, errors.New("escape disconnect triggered")
	}
	return e.dst.Write(p)
}

func buildTestGateAndBaseline(t *testing.T, profile gate.PolicyProfileKind) (*gate.Gate, *sim.SimAuditCluster, gate.AuthorizedBaseline) {
	t.Helper()
	rng := sim.NewSeededRand(42)
	clk := sim.NewSimClock(sim.DefaultBaseTime())
	clust := sim.NewSimAuditCluster()
	sink, err := clust.NewSinkFromEntropy(rng.Fork())
	if err != nil {
		t.Fatalf("NewSinkFromEntropy: %v", err)
	}
	t.Cleanup(func() { _ = sink.Close() })
	pol, err := gate.NewGuardrailPolicy(gate.GuardrailPolicySpec{
		ApprovalThreshold: security.RiskDangerous,
	})
	if err != nil {
		t.Fatalf("NewGuardrailPolicy: %v", err)
	}
	g, err := gate.NewGate(gate.GateConfig{
		Profile:   profile,
		Policy:    pol,
		AuditSink: sink,
		Clock:     clk,
		Entropy:   rng.Fork(),
	})
	if err != nil {
		t.Fatalf("NewGate: %v", err)
	}
	bind, err := security.NewOperationBinding(security.OperationBindingSpec{
		Capability: security.CapabilityExecute,
		Tool:       "ssh",
		Action:     "shell",
		NodeID:     "web-01",
	})
	if err != nil {
		t.Fatalf("NewOperationBinding: %v", err)
	}
	req, err := gate.NewGateRequest[security.CapExecute](gate.GateRequestSpec[security.CapExecute]{
		Binding:      bind,
		Risk:         security.RiskSafe,
		ScopeSummary: "interactive shell web-01",
	})
	if err != nil {
		t.Fatalf("NewGateRequest: %v", err)
	}
	var base gate.AuthorizedBaseline
	if err := gate.WithAuthorized[security.CapExecute](context.Background(), g, req, func(_ context.Context, auth gate.Authorized[security.CapExecute]) error {
		base = auth.Baseline()
		return nil
	}); err != nil {
		t.Fatalf("WithAuthorized: %v", err)
	}
	return g, clust, base
}

func mustSourcePath(t *testing.T, raw string) pathalg.LocalSourcePath {
	t.Helper()
	p, err := pathalg.ParseLocalSourcePathFor(raw, pathalg.LocalPathFlavorPOSIX)
	if err != nil {
		t.Fatalf("ParseLocalSourcePathFor(%q): %v", raw, err)
	}
	return p
}

// --- TLA+ Hazard-Anchored Concurrency Tests ---

type testBufferedPipe struct {
	mu     sync.Mutex
	cond   *sync.Cond
	buf    bytes.Buffer
	closed bool
}

func newTestBufferedPipe() (*testBufferedPipe, *testBufferedPipe) {
	p := &testBufferedPipe{}
	p.cond = sync.NewCond(&p.mu)
	return p, p
}

func (p *testBufferedPipe) Read(dst []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for p.buf.Len() == 0 && !p.closed {
		p.cond.Wait()
	}
	if p.buf.Len() == 0 {
		return 0, io.EOF
	}
	return p.buf.Read(dst)
}

func (p *testBufferedPipe) Write(src []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return 0, io.ErrClosedPipe
	}
	n, err := p.buf.Write(src)
	p.cond.Broadcast()
	return n, err
}

func (p *testBufferedPipe) Close() error {
	p.mu.Lock()
	p.closed = true
	p.cond.Broadcast()
	p.mu.Unlock()
	return nil
}

func runFakeRemoteUploadWithHeartbeats(
	ctx context.Context,
	c2rR io.Reader,
	r2cW io.WriteCloser,
	keeperStarted <-chan struct{},
	allowPickDone chan struct{},
) ([]byte, error) {
	defer func() { _ = r2cW.Close() }()
	zrinit, _ := zproto.EncodeHeader(zproto.ZRInitHeader(0, zproto.CANFDX|zproto.CANOVIO|zproto.CANFC32, 0), false)
	if _, wErr := r2cW.Write(zrinit); wErr != nil {
		return nil, wErr
	}
	select {
	case <-keeperStarted:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	_, _ = r2cW.Write(zrinit)
	_, _ = r2cW.Write(zrinit)
	close(allowPickDone)

	sink := &memSink{}
	rx := zproto.NewReceiver(zproto.ReceiverOptions{
		OnFileOffer: func(context.Context, zproto.FileMeta) (zproto.FileDecision, error) {
			return zproto.FileDecision{Action: zproto.DecisionAccept, Sink: sink}, nil
		},
	})
	if _, rErr := rx.Receive(ctx, c2rR, r2cW); rErr != nil {
		return nil, rErr
	}
	_, _ = io.WriteString(r2cW, "\r\nuser@web-01:~$ ")
	return bytes.Clone(sink.buf), nil
}

// TestZRelay_SingleRemoteReaderOwnerOnPickerHandover anchors
// specs/tla/ZModemRelay_RemoteReadRaceHazard.cfg (SingleRemoteReaderOwner):
// proves RemoteHeartbeatKeeper is completely stopped and joined BEFORE
// zproto.Sender starts reading remoteReader, with zero concurrent readers.
func TestZRelay_SingleRemoteReaderOwnerOnPickerHandover(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	c2rR, c2rW := newTestBufferedPipe()
	r2cR, r2cW := newTestBufferedPipe()
	defer func() { _ = c2rR.Close(); _ = c2rW.Close(); _ = r2cR.Close(); _ = r2cW.Close() }()

	tracker := &strictStdinTracker{}
	termPort := newFakeTermPort(tracker)
	backend := newMemBackend(true, domzmodem.OverwriteAsk)
	srcPath := mustSourcePath(t, "/local/upload.bin")
	payload := bytes.Repeat([]byte("HANDOVER-OK-"), 200)
	backend.uploadFiles[srcPath.String()] = payload

	var (
		readerRef      *BufferedContextReader
		keeperStarted  = make(chan struct{}, 1)
		keeperStopped  atomic.Bool
		orderViolation atomic.Bool
		allowPickDone  = make(chan struct{})
	)

	picker := &fakePicker{
		tracker: tracker,
		fn: func(pickCtx context.Context, _ ports.FilePickerRequest) (ports.FilePickerResult, error) {
			select {
			case <-allowPickDone:
			case <-pickCtx.Done():
				return algebraic.Zero[ports.FilePickerResult](), pickCtx.Err()
			}
			return ports.NewFilePickerResult(ports.FilePickerResultSpec{
				Backend: ports.FilePickerBackendPrompt,
				Paths:   []pathalg.LocalSourcePath{srcPath},
			})
		},
	}

	ctrl, err := NewController(ControllerConfig{
		Config:     domzmodem.DefaultConfig(),
		HostLabel:  "web-01",
		FilePicker: picker,
		Backend:    backend,
		Hooks: &TestHooks{
			OnReaderCreated: func(r *BufferedContextReader) { readerRef = r },
			OnKeeperStarted: func() {
				select {
				case keeperStarted <- struct{}{}:
				default:
				}
			},
			OnKeeperStopped: func() { keeperStopped.Store(true) },
			OnTransferStarting: func(domzmodem.Direction) {
				if !keeperStopped.Load() || (readerRef != nil && readerRef.ActiveReaders() != 0) {
					orderViolation.Store(true)
				}
			},
		},
	})
	if err != nil {
		t.Fatalf("NewController: %v", err)
	}

	var received []byte
	var remoteErr error
	err = conc.RunWait(ctx, func(wCtx context.Context, n *conc.Nursery) error {
		if gErr := n.Go(func(rCtx context.Context) error {
			received, remoteErr = runFakeRemoteUploadWithHeartbeats(rCtx, c2rR, r2cW, keeperStarted, allowPickDone)
			return nil
		}); gErr != nil {
			return gErr
		}
		return ctrl.Run(wCtx, Transport{
			TermPort: termPort,
			Abort:    func() { _ = c2rW.Close(); _ = r2cR.Close() },
			StartSession: func(context.Context, ports.TerminalHandle) (io.WriteCloser, io.Reader, io.Reader, error) {
				return c2rW, r2cR, nil, nil
			},
			RelayNormal: newDefaultRelayNormal(nil),
		})
	})
	if err != nil {
		t.Fatalf("Controller.Run failed: %v", err)
	}
	if remoteErr != nil {
		t.Fatalf("remote receiver failed: %v", remoteErr)
	}
	if orderViolation.Load() {
		t.Fatal("SingleRemoteReaderOwner violated: transfer started while keeper still active")
	}
	if readerRef == nil || readerRef.MaxConcurrentReaders() != 1 {
		t.Fatalf("expected MaxConcurrentReaders==1, got %v", readerRef.MaxConcurrentReaders())
	}
	if !bytes.Equal(received, payload) {
		t.Fatalf("uploaded payload mismatch: got %d bytes, want %d", len(received), len(payload))
	}
	if !strings.Contains(termPort.Output(), "user@web-01:~$ ") {
		t.Fatalf("trailing shell prompt lost after upload: %q", termPort.Output())
	}
}

// TestZRelay_SingleStdinOwnerAcrossRawAndCookedPhases anchors
// specs/tla/ZModemRelay_StdinRaceHazard.cfg (SingleStdinOwner):
// proves term.Relay has completely exited and restored cooked mode BEFORE
// cooked FilePicker or download Confirm/Overwrite prompts read stdin.
func TestZRelay_SingleStdinOwnerAcrossRawAndCookedPhases(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	c2rR, c2rW := io.Pipe()
	r2cR, r2cW := io.Pipe()
	defer func() { _ = c2rR.Close(); _ = c2rW.Close(); _ = r2cR.Close(); _ = r2cW.Close() }()

	tracker := &strictStdinTracker{}
	termPort := newFakeTermPort(tracker)
	backend := newMemBackend(true, domzmodem.OverwriteAsk)
	srcPath := mustSourcePath(t, "/local/up.txt")
	backend.uploadFiles[srcPath.String()] = []byte("upload-data")

	picker := &fakePicker{
		tracker: tracker,
		fn: func(context.Context, ports.FilePickerRequest) (ports.FilePickerResult, error) {
			return ports.NewFilePickerResult(ports.FilePickerResultSpec{
				Backend: ports.FilePickerBackendPrompt,
				Paths:   []pathalg.LocalSourcePath{srcPath},
			})
		},
	}
	inter := &fakeInteraction{
		tracker: tracker,
		answers: []string{"y", "y"},
	}

	ctrl, err := NewController(ControllerConfig{
		Config:      domzmodem.DefaultConfig(),
		HostLabel:   "web-01",
		FilePicker:  picker,
		Interaction: inter,
		Backend:     backend,
	})
	if err != nil {
		t.Fatalf("NewController: %v", err)
	}

	err = conc.RunWait(ctx, func(wCtx context.Context, n *conc.Nursery) error {
		if gErr := n.Go(func(rCtx context.Context) error {
			defer func() { _ = r2cW.Close() }()
			// Cycle 1: remote sz sends 2 files (confirm #1, confirm #2 in cooked mode).
			s := zproto.NewSender(zproto.SenderOptions{})
			f1 := zproto.NewBytesSource(zproto.FileMeta{Name: "one.txt", Size: 5, HasSize: true}, []byte("hello"))
			f2 := zproto.NewBytesSource(zproto.FileMeta{Name: "two.txt", Size: 5, HasSize: true}, []byte("world"))
			if _, sErr := s.Send(rCtx, c2rR, r2cW, []zproto.SendSource{f1, f2}); sErr != nil {
				return sErr
			}
			// Cycle 2: remote rz triggers cooked FilePicker upload.
			rx := zproto.NewReceiver(zproto.ReceiverOptions{
				OnFileOffer: func(context.Context, zproto.FileMeta) (zproto.FileDecision, error) {
					return zproto.FileDecision{Action: zproto.DecisionAccept, Sink: &memSink{}}, nil
				},
			})
			if _, rErr := rx.Receive(rCtx, c2rR, r2cW); rErr != nil {
				return rErr
			}
			_, _ = io.WriteString(r2cW, "shell-ok>")
			return nil
		}); gErr != nil {
			return gErr
		}
		return ctrl.Run(wCtx, Transport{
			TermPort: termPort,
			Abort:    func() { _ = c2rW.Close(); _ = r2cR.Close() },
			StartSession: func(context.Context, ports.TerminalHandle) (io.WriteCloser, io.Reader, io.Reader, error) {
				return c2rW, r2cR, nil, nil
			},
			RelayNormal: newDefaultRelayNormal(nil),
		})
	})
	if err != nil {
		t.Fatalf("Controller.Run failed: %v", err)
	}
	if tracker.maxConcurrent.Load() != 1 {
		t.Fatalf("SingleStdinOwner violated: maxConcurrent=%d", tracker.maxConcurrent.Load())
	}
	if tracker.cookedViol.Load() {
		t.Fatal("TerminalModeConsistent violated: stdin read in mismatched raw/cooked mode")
	}
	if tracker.inRawMode.Load() {
		t.Fatal("TerminalModeConsistent violated: terminal left in raw mode after exit")
	}
	if string(backend.downloaded["one.txt"]) != "hello" || string(backend.downloaded["two.txt"]) != "world" {
		t.Fatalf("downloaded files mismatch: %#v", backend.downloaded)
	}
	if !strings.Contains(termPort.Output(), "shell-ok>") {
		t.Fatalf("expected final shell text, got %q", termPort.Output())
	}
}

// TestZRelay_NormalSessionEntersRawTerminalOnce verifies 0 extra WithRawTerminal
// cycles when no ZMODEM header appears, and partial "*\x18" sniff expires via synctest.
func TestZRelay_NormalSessionEntersRawTerminalOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		c2rR, c2rW := io.Pipe()
		r2cR, r2cW := io.Pipe()
		defer func() { _ = c2rR.Close(); _ = c2rW.Close(); _ = r2cR.Close(); _ = r2cW.Close() }()

		tracker := &strictStdinTracker{}
		termPort := newFakeTermPort(tracker)
		backend := newMemBackend(true, domzmodem.OverwriteAsk)
		ctrl, err := NewController(ControllerConfig{
			Config:       domzmodem.DefaultConfig(),
			Backend:      backend,
			SniffTimeout: 200 * time.Millisecond,
		})
		if err != nil {
			t.Fatalf("NewController: %v", err)
		}

		err = conc.RunWait(ctx, func(wCtx context.Context, n *conc.Nursery) error {
			if gErr := n.Go(func(context.Context) error {
				defer func() { _ = r2cW.Close() }()
				_, _ = r2cW.Write([]byte("stars * ** "))
				// Partial "*\x18" without valid hex header; must flush after SniffTimeout.
				_, _ = r2cW.Write([]byte{'*', zproto.ZDLE})
				time.Sleep(350 * time.Millisecond)
				_, _ = r2cW.Write([]byte("done\r\n"))
				return nil
			}); gErr != nil {
				return gErr
			}
			return ctrl.Run(wCtx, Transport{
				TermPort: termPort,
				Abort:    func() { _ = c2rW.Close(); _ = r2cR.Close() },
				StartSession: func(context.Context, ports.TerminalHandle) (io.WriteCloser, io.Reader, io.Reader, error) {
					return c2rW, r2cR, nil, nil
				},
				RelayNormal: newDefaultRelayNormal(nil),
			})
		})
		if err != nil {
			t.Fatalf("Controller.Run: %v", err)
		}
		if got := tracker.rawEntries.Load(); got != 1 {
			t.Fatalf("expected exactly 1 WithRawTerminal entry, got %d", got)
		}
		want := "stars * ** *\x18done\r\n"
		if termPort.Output() != want {
			t.Fatalf("output mismatch: got %q, want %q", termPort.Output(), want)
		}
	})
}

func TestZRelay_InlineDownloadConfirmSkipAllResumeAndAudit(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	c2rR, c2rW := io.Pipe()
	r2cR, r2cW := io.Pipe()
	defer func() { _ = c2rR.Close(); _ = c2rW.Close(); _ = r2cR.Close(); _ = r2cW.Close() }()

	g, auditSink, baseline := buildTestGateAndBaseline(t, gate.PolicyProfileDirectOperator)
	tracker := &strictStdinTracker{}
	termPort := newFakeTermPort(tracker)
	backend := newMemBackend(true, domzmodem.OverwriteAsk)
	// Existing prefix for resume test on file 3 ("res.bin").
	resumeFull := []byte("PREFIX-DATA-AND-TAIL-BYTES-1234567890")
	backend.existing["res.bin"] = bytes.Clone(resumeFull[:11])

	// Answers:
	// 1. confirm skip.txt -> "n" (skip)
	// 2. confirm accept.txt -> "a" (accept all)
	// 3. overwrite res.bin -> "u" (resume)
	inter := &fakeInteraction{
		tracker: tracker,
		answers: []string{"n", "a", "u"},
	}
	ctrl, err := NewController(ControllerConfig{
		Config:      domzmodem.DefaultConfig(),
		HostLabel:   "prod-01",
		Interaction: inter,
		Gate:        g,
		Baseline:    baseline,
		Backend:     backend,
	})
	if err != nil {
		t.Fatalf("NewController: %v", err)
	}

	err = conc.RunWait(ctx, func(wCtx context.Context, n *conc.Nursery) error {
		if gErr := n.Go(func(rCtx context.Context) error {
			defer func() { _ = r2cW.Close() }()
			sender := zproto.NewSender(zproto.SenderOptions{})
			files := []zproto.SendSource{
				zproto.NewBytesSource(zproto.FileMeta{Name: "skip.txt", Size: 4, HasSize: true}, []byte("skip")),
				zproto.NewBytesSource(zproto.FileMeta{Name: "accept.txt", Size: 6, HasSize: true}, []byte("accept")),
				zproto.NewBytesSource(zproto.FileMeta{Name: "res.bin", Size: int64(len(resumeFull)), HasSize: true}, resumeFull),
			}
			if _, sErr := sender.Send(rCtx, c2rR, r2cW, files); sErr != nil {
				return sErr
			}
			// Immediately emit shell prompt right after ZFIN/"OO" in the same stream.
			_, _ = io.WriteString(r2cW, "\r\nops@prod-01:~$ ")
			return nil
		}); gErr != nil {
			return gErr
		}
		return ctrl.Run(wCtx, Transport{
			TermPort: termPort,
			Abort:    func() { _ = c2rW.Close(); _ = r2cR.Close() },
			StartSession: func(context.Context, ports.TerminalHandle) (io.WriteCloser, io.Reader, io.Reader, error) {
				return c2rW, r2cR, nil, nil
			},
			RelayNormal: newDefaultRelayNormal(nil),
		})
	})
	if err != nil {
		t.Fatalf("Controller.Run: %v", err)
	}
	if _, ok := backend.downloaded["skip.txt"]; ok {
		t.Fatal("skipped file must not be downloaded")
	}
	if string(backend.downloaded["accept.txt"]) != "accept" {
		t.Fatalf("accept.txt mismatch: %q", backend.downloaded["accept.txt"])
	}
	if !bytes.Equal(backend.downloaded["res.bin"], resumeFull) {
		t.Fatalf("res.bin mismatch: %q", backend.downloaded["res.bin"])
	}
	if !strings.Contains(termPort.Output(), "ops@prod-01:~$ ") {
		t.Fatalf("trailing shell prompt after ZFIN/OO lost: %q", termPort.Output())
	}
	var inlineAudits int
	for _, rec := range auditSink.Entries() {
		if rec.Binding().Action() == "zmodem_inline_download" && rec.Phase() == ports.AuditPhaseFinalized {
			inlineAudits++
		}
	}
	if inlineAudits < 2 {
		t.Fatalf("expected >=2 finalized zmodem_inline_download sub-audit records, got %d", inlineAudits)
	}
}

func runUploadPickerAbortScenario(
	t *testing.T,
	pickerFn func(context.Context, ports.FilePickerRequest) (ports.FilePickerResult, error),
	remoteFn func(context.Context, io.Reader, io.WriteCloser),
) string {
	t.Helper()
	defer goleak.VerifyNone(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	c2rR, c2rW := io.Pipe()
	r2cR, r2cW := io.Pipe()
	defer func() { _ = c2rR.Close(); _ = c2rW.Close(); _ = r2cR.Close(); _ = r2cW.Close() }()

	termPort := newFakeTermPort(nil)
	ctrl, err := NewController(ControllerConfig{
		Config:     domzmodem.DefaultConfig(),
		FilePicker: &fakePicker{fn: pickerFn},
		Backend:    newMemBackend(true, domzmodem.OverwriteAsk),
	})
	if err != nil {
		t.Fatalf("NewController: %v", err)
	}

	err = conc.RunWait(ctx, func(wCtx context.Context, n *conc.Nursery) error {
		if gErr := n.Go(func(rCtx context.Context) error {
			remoteFn(rCtx, c2rR, r2cW)
			return nil
		}); gErr != nil {
			return gErr
		}
		return ctrl.Run(wCtx, Transport{
			TermPort: termPort,
			Abort:    func() { _ = c2rW.Close(); _ = r2cR.Close() },
			StartSession: func(context.Context, ports.TerminalHandle) (io.WriteCloser, io.Reader, io.Reader, error) {
				return c2rW, r2cR, nil, nil
			},
			RelayNormal: newDefaultRelayNormal(nil),
		})
	})
	if err != nil {
		t.Fatalf("Controller.Run: %v", err)
	}
	return termPort.Output()
}

func TestZRelay_UploadPickerCancelAndRemoteAbortUnblocksPicker(t *testing.T) {
	t.Run("user_cancel_sends_8xCAN_and_returns_to_shell", func(t *testing.T) {
		var sawCancel atomic.Bool
		out := runUploadPickerAbortScenario(t,
			func(context.Context, ports.FilePickerRequest) (ports.FilePickerResult, error) {
				return algebraic.Zero[ports.FilePickerResult](), ports.ErrInteractionCanceled
			},
			func(_ context.Context, c2rR io.Reader, r2cW io.WriteCloser) {
				defer func() { _ = r2cW.Close() }()
				zrinit, _ := zproto.EncodeHeader(zproto.ZRInitHeader(0, zproto.CANFDX|zproto.CANFC32, 0), false)
				_, _ = r2cW.Write(zrinit)
				buf := make([]byte, 64)
				nRead, _ := c2rR.Read(buf)
				if bytes.Contains(buf[:nRead], zproto.CancelSequence()[:zproto.CancelCANCount]) {
					sawCancel.Store(true)
				}
				_, _ = io.WriteString(r2cW, "\r\nback-to-shell$ ")
			},
		)
		if !sawCancel.Load() {
			t.Fatal("expected 8xCAN cancel sequence sent to remote on user picker cancel")
		}
		if !strings.Contains(out, "back-to-shell$ ") {
			t.Fatalf("expected shell prompt after picker cancel, got %q", out)
		}
	})

	t.Run("remote_5xCAN_unblocks_picker", func(t *testing.T) {
		pickerEntered := make(chan struct{})
		var pickerUnblocked atomic.Bool
		out := runUploadPickerAbortScenario(t,
			func(pickCtx context.Context, _ ports.FilePickerRequest) (ports.FilePickerResult, error) {
				close(pickerEntered)
				<-pickCtx.Done()
				pickerUnblocked.Store(true)
				return algebraic.Zero[ports.FilePickerResult](), pickCtx.Err()
			},
			func(rCtx context.Context, _ io.Reader, r2cW io.WriteCloser) {
				defer func() { _ = r2cW.Close() }()
				zrinit, _ := zproto.EncodeHeader(zproto.ZRInitHeader(0, zproto.CANFDX|zproto.CANFC32, 0), false)
				_, _ = r2cW.Write(zrinit)
				select {
				case <-pickerEntered:
				case <-rCtx.Done():
					return
				}
				_, _ = r2cW.Write(zproto.CancelSequence())
				_, _ = io.WriteString(r2cW, "shell-after-remote-can$ ")
			},
		)
		if !pickerUnblocked.Load() {
			t.Fatal("expected remote 5xCAN to unblock FilePicker immediately")
		}
		if !strings.Contains(out, "shell-after-remote-can$ ") {
			t.Fatalf("expected shell prompt after remote abort, got %q", out)
		}
	})

	t.Run("remote_EOF_unblocks_picker_and_exits_cleanly", func(t *testing.T) {
		pickerEntered := make(chan struct{})
		var pickerUnblocked atomic.Bool
		_ = runUploadPickerAbortScenario(t,
			func(pickCtx context.Context, _ ports.FilePickerRequest) (ports.FilePickerResult, error) {
				close(pickerEntered)
				<-pickCtx.Done()
				pickerUnblocked.Store(true)
				return algebraic.Zero[ports.FilePickerResult](), pickCtx.Err()
			},
			func(rCtx context.Context, _ io.Reader, r2cW io.WriteCloser) {
				zrinit, _ := zproto.EncodeHeader(zproto.ZRInitHeader(0, zproto.CANFDX|zproto.CANFC32, 0), false)
				_, _ = r2cW.Write(zrinit)
				select {
				case <-pickerEntered:
				case <-rCtx.Done():
					return
				}
				_ = r2cW.Close()
			},
		)
		if !pickerUnblocked.Load() {
			t.Fatal("expected remote EOF to unblock FilePicker")
		}
	})
}

func TestZRelay_BinaryPayloadWithEscapeSequenceNeverDisconnects(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	c2rR, c2rW := io.Pipe()
	r2cR, r2cW := io.Pipe()
	defer func() { _ = c2rR.Close(); _ = c2rW.Close(); _ = r2cR.Close(); _ = r2cW.Close() }()

	termPort := newFakeTermPort(nil)
	backend := newMemBackend(true, domzmodem.OverwriteAsk)
	srcPath := mustSourcePath(t, "/local/escape_payload.bin")
	payload := []byte("prefix\r~.\r\n~.\r\n~?\r\n\r~.\r\nsuffix")
	backend.uploadFiles[srcPath.String()] = payload

	picker := &fakePicker{
		fn: func(context.Context, ports.FilePickerRequest) (ports.FilePickerResult, error) {
			return ports.NewFilePickerResult(ports.FilePickerResultSpec{
				Backend: ports.FilePickerBackendPrompt,
				Paths:   []pathalg.LocalSourcePath{srcPath},
			})
		},
	}
	var escapeTriggered atomic.Bool
	ctrl, err := NewController(ControllerConfig{
		Config:     domzmodem.DefaultConfig(),
		FilePicker: picker,
		Backend:    backend,
	})
	if err != nil {
		t.Fatalf("NewController: %v", err)
	}

	var received []byte
	err = conc.RunWait(ctx, func(wCtx context.Context, n *conc.Nursery) error {
		if gErr := n.Go(func(rCtx context.Context) error {
			defer func() { _ = r2cW.Close() }()
			sink := &memSink{}
			rx := zproto.NewReceiver(zproto.ReceiverOptions{
				OnFileOffer: func(context.Context, zproto.FileMeta) (zproto.FileDecision, error) {
					return zproto.FileDecision{Action: zproto.DecisionAccept, Sink: sink}, nil
				},
			})
			if _, rErr := rx.Receive(rCtx, c2rR, r2cW); rErr != nil {
				return rErr
			}
			received = bytes.Clone(sink.buf)
			return nil
		}); gErr != nil {
			return gErr
		}
		return ctrl.Run(wCtx, Transport{
			TermPort: termPort,
			Abort:    func() { _ = c2rW.Close(); _ = r2cR.Close() },
			StartSession: func(context.Context, ports.TerminalHandle) (io.WriteCloser, io.Reader, io.Reader, error) {
				return c2rW, r2cR, nil, nil
			},
			RelayNormal: newDefaultRelayNormal(func() { escapeTriggered.Store(true) }),
		})
	})
	if err != nil {
		t.Fatalf("Controller.Run: %v", err)
	}
	if escapeTriggered.Load() {
		t.Fatal("ActiveTransfer must bypass EscapeFilter so \\r~. binary payload never disconnects SSH")
	}
	if !bytes.Equal(received, payload) {
		t.Fatalf("binary payload corrupted: got %q, want %q", received, payload)
	}
}

func TestZRelay_CtrlCMidTransferAbortsCleanlyAndReturnsToShell(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	c2rR, c2rW := io.Pipe()
	r2cR, r2cW := io.Pipe()
	defer func() { _ = c2rR.Close(); _ = c2rW.Close(); _ = r2cR.Close(); _ = r2cW.Close() }()

	termPort := newFakeTermPort(nil)
	backend := newMemBackend(false, domzmodem.OverwriteForce)
	transferStarted := make(chan struct{}, 1)

	cfgSpec := domzmodem.DefaultConfigSpec()
	cfgSpec.ConfirmDownload = false
	cfgSpec.Overwrite = domzmodem.OverwriteForce
	cfg, err := domzmodem.NewConfig(cfgSpec)
	if err != nil {
		t.Fatalf("NewConfig: %v", err)
	}
	ctrl, err := NewController(ControllerConfig{
		Config:  cfg,
		Backend: backend,
		Hooks: &TestHooks{
			OnTransferStarting: func(domzmodem.Direction) {
				select {
				case transferStarted <- struct{}{}:
				default:
				}
			},
		},
	})
	if err != nil {
		t.Fatalf("NewController: %v", err)
	}

	var remoteSawCancel atomic.Bool
	err = conc.RunWait(ctx, func(wCtx context.Context, n *conc.Nursery) error {
		if gErr := n.Go(func(rCtx context.Context) error {
			defer func() { _ = r2cW.Close() }()
			// Simulate remote sz offering a file, then waiting for data phase while client presses Ctrl+C.
			zrq, _ := zproto.EncodeHeader(zproto.PositionHeader(zproto.ZHEX, zproto.ZRQINIT, 0), false)
			_, _ = r2cW.Write(zrq)

			fs := zproto.NewFrameStream(c2rR, r2cW, nil, false)
			hdr, hErr := fs.ReadHeader(rCtx, 2*time.Second)
			if hErr != nil || hdr.Type != zproto.ZRINIT {
				return hErr
			}
			// Send ZFILE offer.
			payload, _ := zproto.EncodeZFilePayload(zproto.FileMeta{Name: "big.bin", Size: 1024 * 1024, HasSize: true})
			_ = fs.WriteHeader(rCtx, zproto.FlagHeader(zproto.ZBIN32, zproto.ZFILE, zproto.ZCBIN, 0, 0, 0))
			_ = fs.WriteSubpacket(rCtx, payload, zproto.ZCRCW, true)

			// Wait for ZRPOS from client.
			hdr, hErr = fs.ReadHeader(rCtx, 2*time.Second)
			if hErr != nil || hdr.Type != zproto.ZRPOS {
				return hErr
			}
			// Inject Ctrl+C into local raw terminal during active receive!
			termPort.PushKey([]byte{ctrlCByte})

			// Expect 5xCAN abort from local receiver!
			_, hErr = fs.ReadHeader(rCtx, 2*time.Second)
			if errors.Is(hErr, zproto.ErrAborted) {
				remoteSawCancel.Store(true)
			}
			_, _ = io.WriteString(r2cW, "\r\nshell-recovered$ ")
			return nil
		}); gErr != nil {
			return gErr
		}
		return ctrl.Run(wCtx, Transport{
			TermPort: termPort,
			Abort:    func() { _ = c2rW.Close(); _ = r2cR.Close() },
			StartSession: func(context.Context, ports.TerminalHandle) (io.WriteCloser, io.Reader, io.Reader, error) {
				return c2rW, r2cR, nil, nil
			},
			RelayNormal: newDefaultRelayNormal(nil),
		})
	})
	if err != nil {
		t.Fatalf("Controller.Run: %v", err)
	}
	if !remoteSawCancel.Load() {
		t.Fatal("expected remote to receive 5xCAN abort after Ctrl+C")
	}
	if !strings.Contains(termPort.Output(), "shell-recovered$ ") {
		t.Fatalf("expected working shell output after Ctrl+C abort, got %q", termPort.Output())
	}
}

func TestZRelay_GateHaltedSubAuditPropagatesCritically(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	c2rR, c2rW := io.Pipe()
	r2cR, r2cW := io.Pipe()
	defer func() { _ = c2rR.Close(); _ = c2rW.Close(); _ = r2cR.Close(); _ = r2cW.Close() }()

	g, _, baseline := buildTestGateAndBaseline(t, gate.PolicyProfileDirectOperator)
	g.Halt("audit_fault", errors.New("audit fault"))

	cfgSpec := domzmodem.DefaultConfigSpec()
	cfgSpec.ConfirmDownload = false
	cfgSpec.Overwrite = domzmodem.OverwriteForce
	cfg, err := domzmodem.NewConfig(cfgSpec)
	if err != nil {
		t.Fatalf("NewConfig: %v", err)
	}
	ctrl, err := NewController(ControllerConfig{
		Config:   cfg,
		Gate:     g,
		Baseline: baseline,
		Backend:  newMemBackend(false, domzmodem.OverwriteForce),
	})
	if err != nil {
		t.Fatalf("NewController: %v", err)
	}

	var runErr error
	_ = conc.RunScoped(ctx, func(wCtx context.Context, n *conc.Nursery) error {
		_ = n.Go(func(rCtx context.Context) error {
			defer func() { _ = r2cW.Close() }()
			s := zproto.NewSender(zproto.SenderOptions{})
			f := zproto.NewBytesSource(zproto.FileMeta{Name: "a.txt", Size: 3, HasSize: true}, []byte("abc"))
			_, _ = s.Send(rCtx, c2rR, r2cW, []zproto.SendSource{f})
			return nil
		})
		runErr = ctrl.Run(wCtx, Transport{
			TermPort: newFakeTermPort(nil),
			Abort:    func() { _ = c2rW.Close(); _ = r2cR.Close() },
			StartSession: func(context.Context, ports.TerminalHandle) (io.WriteCloser, io.Reader, io.Reader, error) {
				return c2rW, r2cR, nil, nil
			},
			RelayNormal: newDefaultRelayNormal(nil),
		})
		return nil
	})
	if !errors.Is(runErr, gate.ErrGateHalted) {
		t.Fatalf("expected critical gate.ErrGateHalted propagation, got %v", runErr)
	}
}
