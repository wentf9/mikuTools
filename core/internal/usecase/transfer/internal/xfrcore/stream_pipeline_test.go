package xfrcore

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"math"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.uber.org/goleak"

	"github.com/wentf9/xops-cli/core/conc"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	"github.com/wentf9/xops-cli/core/domain/security"
	"github.com/wentf9/xops-cli/core/events"
	"github.com/wentf9/xops-cli/core/internal/sim"
	"github.com/wentf9/xops-cli/core/ports"
)

type uploadCallRecord struct {
	path            pathalg.RemotePath
	startOffset     int64
	length          int64
	maxInFlight     int
	exclusiveCreate bool
}

type downloadCallRecord struct {
	path        pathalg.RemotePath
	startOffset int64
	length      int64
	maxInFlight int
}

type fakeUploadConfig struct {
	pktSize   int64
	adv       time.Duration
	onStep    func()
	skipProg  bool
	injectErr error
}

type fakeDownloadConfig struct {
	pktSize    int64
	adv        time.Duration
	onStep     func()
	skipProg   bool
	injectErr  error
	trunc      int64
	overRep    int64
	shortNoEOF bool
}

type fakePipelinedRemoteFS struct {
	*sim.SimRemoteFS
	clk *sim.SimClock

	mu                    sync.Mutex
	uploadCalls           []uploadCallRecord
	downloadCalls         []downloadCallRecord
	uploadPacketSize      int64
	downloadPacketSize    int64
	advancePerPacket      time.Duration
	onStep                func()
	skipUploadProgress    bool
	skipDownloadProgress  bool
	uploadErr             error
	onBeforeUploadReturn  func() error
	downloadErr           error
	downloadTruncateBytes int64
	downloadOverReport    int64
	downloadShortNoEOF    bool
	panicOnDownload       bool
	blockDownloadUntilCtx bool
	downloadCtxCanceled   atomic.Bool
}

func newFakePipelinedRemoteFS(clk *sim.SimClock) *fakePipelinedRemoteFS {
	return &fakePipelinedRemoteFS{
		SimRemoteFS:        sim.NewSimRemoteFS(clk),
		clk:                clk,
		uploadPacketSize:   32 << 10,
		downloadPacketSize: 32 << 10,
	}
}

func (f *fakePipelinedRemoteFS) snapshotUploadCfg(p pathalg.RemotePath, startOffset, length int64, opts ports.StreamTransferOptions) fakeUploadConfig {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.uploadCalls = append(f.uploadCalls, uploadCallRecord{
		path: p, startOffset: startOffset, length: length,
		maxInFlight: opts.MaxInFlight, exclusiveCreate: opts.ExclusiveCreate,
	})
	return fakeUploadConfig{
		pktSize: max(f.uploadPacketSize, int64(1)), adv: f.advancePerPacket,
		onStep: f.onStep, skipProg: f.skipUploadProgress, injectErr: f.uploadErr,
	}
}

func (f *fakePipelinedRemoteFS) snapshotDownloadCfg(p pathalg.RemotePath, startOffset, length int64, opts ports.StreamTransferOptions) fakeDownloadConfig {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.downloadCalls = append(f.downloadCalls, downloadCallRecord{
		path: p, startOffset: startOffset, length: length, maxInFlight: opts.MaxInFlight,
	})
	return fakeDownloadConfig{
		pktSize: max(f.downloadPacketSize, int64(1)), adv: f.advancePerPacket, onStep: f.onStep,
		skipProg: f.skipDownloadProgress, injectErr: f.downloadErr, trunc: f.downloadTruncateBytes,
		overRep: f.downloadOverReport, shortNoEOF: f.downloadShortNoEOF,
	}
}

func (f *fakePipelinedRemoteFS) checkExclusive(ctx context.Context, p pathalg.RemotePath, exclusive bool) error {
	if !exclusive {
		return nil
	}
	if _, err := f.Lstat(ctx, p); err == nil {
		return ports.ErrAlreadyExists
	} else if !errors.Is(err, ports.ErrNotFound) {
		return err
	}
	return nil
}

func (f *fakePipelinedRemoteFS) notifyStep(adv time.Duration, skipProg bool, onProg func(int64), onStep func(), n int64) {
	if adv > 0 && f.clk != nil {
		f.clk.Advance(adv)
	}
	if !skipProg && onProg != nil {
		onProg(n)
	}
	if onStep != nil {
		onStep()
	}
}

func (f *fakePipelinedRemoteFS) StreamUploadRange(
	ctx context.Context,
	p pathalg.RemotePath,
	startOffset int64,
	r io.Reader,
	length int64,
	opts ports.StreamTransferOptions,
) error {
	if ctx == nil {
		return ports.ErrNilContext
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	cfg := f.snapshotUploadCfg(p, startOffset, length, opts)
	if cfg.onStep != nil {
		cfg.onStep()
	}
	if cfg.injectErr != nil {
		return cfg.injectErr
	}
	if err := f.checkExclusive(ctx, p, opts.ExclusiveCreate); err != nil {
		return err
	}
	if length == 0 {
		return f.WriteChunk(ctx, p, startOffset, bytes.NewReader(nil), 0)
	}
	if err := f.pumpUploadPackets(ctx, p, startOffset, r, length, opts.OnProgress, cfg); err != nil {
		return err
	}
	f.mu.Lock()
	afterHook := f.onBeforeUploadReturn
	f.mu.Unlock()
	if afterHook != nil {
		return afterHook()
	}
	return nil
}

func (f *fakePipelinedRemoteFS) pumpUploadPackets(
	ctx context.Context,
	p pathalg.RemotePath,
	startOffset int64,
	r io.Reader,
	length int64,
	onProg func(int64),
	cfg fakeUploadConfig,
) error {
	buf := make([]byte, min(cfg.pktSize, length))
	for written := int64(0); written < length; {
		if err := ctx.Err(); err != nil {
			return err
		}
		step := min(int64(len(buf)), length-written)
		if _, err := io.ReadFull(r, buf[:step]); err != nil {
			if errors.Is(err, io.EOF) {
				return io.ErrUnexpectedEOF
			}
			return err
		}
		if err := f.WriteChunk(ctx, p, startOffset+written, bytes.NewReader(buf[:step]), step); err != nil {
			return err
		}
		written += step
		f.notifyStep(cfg.adv, cfg.skipProg, onProg, cfg.onStep, step)
	}
	return nil
}

func (f *fakePipelinedRemoteFS) StreamDownloadRange(
	ctx context.Context,
	p pathalg.RemotePath,
	startOffset int64,
	dst io.Writer,
	length int64,
	opts ports.StreamTransferOptions,
) (int64, error) {
	if ctx == nil {
		return 0, ports.ErrNilContext
	}
	if err := ctx.Err(); err != nil {
		f.downloadCtxCanceled.Store(true)
		return 0, err
	}
	f.mu.Lock()
	shouldPanic := f.panicOnDownload
	blockUntilCtx := f.blockDownloadUntilCtx
	f.mu.Unlock()
	if shouldPanic {
		panic("injected download stream panic")
	}
	if blockUntilCtx {
		<-ctx.Done()
		f.downloadCtxCanceled.Store(true)
		return 0, ctx.Err()
	}
	cfg := f.snapshotDownloadCfg(p, startOffset, length, opts)
	if cfg.onStep != nil {
		cfg.onStep()
	}
	if cfg.injectErr != nil {
		return 0, cfg.injectErr
	}
	limit, truncated := length, false
	if cfg.trunc > 0 && cfg.trunc < limit {
		limit, truncated = cfg.trunc, true
	}
	total, err := f.pumpDownloadPackets(ctx, p, startOffset, dst, limit, opts.OnProgress, cfg)
	if err != nil {
		return total, err
	}
	if truncated {
		if cfg.shortNoEOF {
			return total, nil
		}
		return total, io.EOF
	}
	return total + cfg.overRep, nil
}

func (f *fakePipelinedRemoteFS) pumpDownloadPackets(
	ctx context.Context,
	p pathalg.RemotePath,
	startOffset int64,
	dst io.Writer,
	limit int64,
	onProg func(int64),
	cfg fakeDownloadConfig,
) (int64, error) {
	var total int64
	for total < limit {
		if err := ctx.Err(); err != nil {
			f.downloadCtxCanceled.Store(true)
			return total, err
		}
		var chunk bytes.Buffer
		got, rErr := f.ReadChunk(ctx, p, startOffset+total, &chunk, min(cfg.pktSize, limit-total))
		if got > 0 {
			if _, wErr := dst.Write(chunk.Bytes()); wErr != nil {
				if ctx.Err() != nil {
					f.downloadCtxCanceled.Store(true)
				}
				return total, wErr
			}
			total += got
			f.notifyStep(cfg.adv, cfg.skipProg, onProg, cfg.onStep, got)
		}
		if rErr != nil {
			return total, rErr
		}
	}
	return total, nil
}

type stagedWriteCall struct {
	dest   pathalg.LocalRootedDest
	offset int64
	perm   fs.FileMode
}

type fakeStreamingRootHandle struct {
	ports.RootHandle
	sfs        *sim.SimScopedRootFS
	localRoot  pathalg.LocalDir
	mu         sync.Mutex
	calls      []stagedWriteCall
	syncErr    error
	onSyncHook func() error
}

type guardedRootWriter struct {
	sfs       *sim.SimScopedRootFS
	localRoot pathalg.LocalDir
	dest      pathalg.LocalRootedDest
	perm      fs.FileMode
	offset    int64
	active    *atomic.Bool
}

func (w *guardedRootWriter) Write(p []byte) (int, error) {
	if !w.active.Load() {
		return 0, ports.ErrHandleExpired
	}
	if len(p) == 0 {
		return 0, nil
	}
	var written int64
	err := w.sfs.WithRoot(w.localRoot, func(root ports.RootHandle) error {
		n, wErr := root.WriteChunk(w.dest, w.offset, bytes.NewReader(p), int64(len(p)), w.perm)
		written = n
		return wErr
	})
	w.offset += written
	return int(written), err
}

func (h *fakeStreamingRootHandle) Remove(dest pathalg.LocalRootedDest) error {
	return h.sfs.WithRoot(h.localRoot, func(root ports.RootHandle) error {
		return root.Remove(dest)
	})
}

func (h *fakeStreamingRootHandle) WithStagedFileWriter(dest pathalg.LocalRootedDest, offset int64, perm fs.FileMode, fn func(w io.Writer) error) error {
	h.mu.Lock()
	h.calls = append(h.calls, stagedWriteCall{dest: dest, offset: offset, perm: perm})
	syncErr := h.syncErr
	syncHook := h.onSyncHook
	h.mu.Unlock()

	if offset < 0 || perm == 0 || perm != perm.Perm() {
		return ports.ErrInvalidArgument
	}
	if fn == nil {
		return ports.ErrNilCallback
	}
	if offset == 0 {
		if err := h.sfs.WithRoot(h.localRoot, func(root ports.RootHandle) error {
			_, wErr := root.WriteChunk(dest, 0, bytes.NewReader(nil), 0, perm)
			return wErr
		}); err != nil {
			return err
		}
	}
	var active atomic.Bool
	active.Store(true)
	gw := &guardedRootWriter{sfs: h.sfs, localRoot: h.localRoot, dest: dest, perm: perm, offset: offset, active: &active}
	err := fn(gw)
	active.Store(false)
	if err != nil {
		return err
	}
	if syncHook != nil {
		if hErr := syncHook(); hErr != nil {
			return hErr
		}
	}
	return syncErr
}

func makeDeterministicBytes(n int) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = byte((i*31 + 17) & 0xff)
	}
	return out
}

func mustParseRemote(t *testing.T, raw string) pathalg.RemotePath {
	t.Helper()
	p, err := pathalg.ParseRemotePath(raw)
	if err != nil {
		t.Fatalf("ParseRemotePath(%q): %v", raw, err)
	}
	return p
}

func mustParseLocalDest(t *testing.T, raw string) pathalg.LocalRootedDest {
	t.Helper()
	d, err := pathalg.ParseLocalRootedDest(raw)
	if err != nil {
		t.Fatalf("ParseLocalRootedDest(%q): %v", raw, err)
	}
	return d
}

func readRemoteAll(t *testing.T, rfs ports.RemoteFSPort, p pathalg.RemotePath) []byte {
	t.Helper()
	lim, err := ports.NewReadLimits(16 << 20)
	if err != nil {
		t.Fatalf("NewReadLimits: %v", err)
	}
	var data []byte
	if err := rfs.WithReadFile(context.Background(), p, lim, func(r io.Reader, _ int64) error {
		var rErr error
		data, rErr = io.ReadAll(r)
		return rErr
	}); err != nil {
		t.Fatalf("WithReadFile(%s): %v", p, err)
	}
	return data
}

func prepareDownloadTestEnv(t *testing.T, t0 time.Time) (*sim.SimClock, *fakePipelinedRemoteFS, *sim.SimScopedRootFS, pathalg.LocalDir) {
	t.Helper()
	ctx := context.Background()
	clk := sim.NewSimClock(t0)
	prfs := newFakePipelinedRemoteFS(clk)
	sfs := sim.NewSimScopedRootFS(clk)
	localRoot, err := pathalg.ParseLocalDir("/work")
	if err != nil {
		t.Fatalf("ParseLocalDir: %v", err)
	}
	if err := sfs.EnsureRoot(localRoot, 0o700); err != nil {
		t.Fatalf("EnsureRoot: %v", err)
	}
	if err := prfs.MkdirAll(ctx, mustParseRemote(t, "/pub"), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	return clk, prfs, sfs, localRoot
}

func TestTryStreamUploadPipelined_FreshUploadProgressThrottleAndDigest(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx := context.Background()
	t0 := sim.DefaultBaseTime()
	clk := sim.NewSimClock(t0)
	prfs := newFakePipelinedRemoteFS(clk)
	prfs.uploadPacketSize = 32 << 10
	prfs.advancePerPacket = 10 * time.Millisecond

	em, stream, opID := mustTestEmitter(t, clk)
	var evs []*events.TransferProgressEvent
	prfs.onStep = func() { evs = append(evs, popAvailableProgress(t, stream)...) }

	payload := makeDeterministicBytes((1 << 20) + 123)
	stagePath := mustParseRemote(t, "/srv/.xops-stage-fresh.part")
	if err := prfs.MkdirAll(ctx, mustParseRemote(t, "/srv"), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}

	dig, resumed, chunks, handled, err := TryStreamUploadPipelined(ctx, prfs, em, bytes.NewReader(payload), int64(len(payload)), 0, UploadChunkParams{
		StagePath: stagePath, ChunkSize: 256 << 10, Concurrency: 4, ExclusiveCreate: true,
		TransferID: opID, StartedAt: t0,
	})
	if err != nil || !handled || resumed != 0 || chunks != 5 || !dig.Equal(security.DigestBytes(payload)) {
		t.Fatalf("fresh upload unexpected: handled=%v res=%d ch=%d dig=%s err=%v", handled, resumed, chunks, dig, err)
	}
	if got := readRemoteAll(t, prfs, stagePath); !bytes.Equal(got, payload) {
		t.Fatalf("remote stage content mismatch (len=%d vs %d)", len(got), len(payload))
	}
	if len(prfs.uploadCalls) != 1 || !prfs.uploadCalls[0].exclusiveCreate || prfs.uploadCalls[0].startOffset != 0 {
		t.Fatalf("unexpected uploadCalls: %+v", prfs.uploadCalls)
	}

	evs = append(evs, drainProgressEvents(t, stream)...)
	assertUploadFreshProgress(t, evs, uint64(len(payload)), 33)
}

func assertUploadFreshProgress(t *testing.T, evs []*events.TransferProgressEvent, wantTotal uint64, rawPackets int) {
	t.Helper()
	if len(evs) < 3 || len(evs) >= rawPackets {
		t.Fatalf("expected throttled progress events in [3,%d), got %d", rawPackets, len(evs))
	}
	if evs[0].BytesTransferred() != 0 || evs[0].TotalBytes() != wantTotal {
		t.Fatalf("first event must be immediate 0%% frame: got %d/%d", evs[0].BytesTransferred(), evs[0].TotalBytes())
	}
	if evs[len(evs)-1].BytesTransferred() != wantTotal {
		t.Fatalf("final event bytes = %d, want %d", evs[len(evs)-1].BytesTransferred(), wantTotal)
	}
	if evs[len(evs)-2].BytesTransferred() == wantTotal {
		t.Fatalf("duplicate final 100%% event emitted")
	}
}

func TestTryStreamUploadPipelined_ZeroByteAndResumeExclusiveGuard(t *testing.T) {
	defer goleak.VerifyNone(t)
	t.Run("zero_byte_fresh_uses_exclusive_create", testUploadZeroByteFresh)
	t.Run("resume_true_zero_byte_removes_stale_stage", testUploadZeroByteResume)
	t.Run("resume_true_disables_exclusive_create_even_at_offset_zero", testUploadResumeOffsetZeroGuard)
}

func testUploadZeroByteFresh(t *testing.T) {
	ctx, t0 := context.Background(), sim.DefaultBaseTime()
	clk := sim.NewSimClock(t0)
	prfs := newFakePipelinedRemoteFS(clk)
	_ = prfs.MkdirAll(ctx, mustParseRemote(t, "/srv"), 0o755)
	em, stream, opID := mustTestEmitter(t, clk)
	stage := mustParseRemote(t, "/srv/.xops-stage-zero.part")

	dig, resumed, chunks, handled, err := TryStreamUploadPipelined(ctx, prfs, em, bytes.NewReader(nil), 0, 0, UploadChunkParams{
		StagePath: stage, ChunkSize: 4096, Concurrency: 4, ExclusiveCreate: true, TransferID: opID, StartedAt: t0,
	})
	if err != nil || !handled || resumed != 0 || chunks != 0 || !dig.Equal(security.DigestBytes(nil)) {
		t.Fatalf("zero-byte upload unexpected: dig=%s res=%d ch=%d handled=%v err=%v", dig, resumed, chunks, handled, err)
	}
	if len(readRemoteAll(t, prfs, stage)) != 0 || !prfs.uploadCalls[0].exclusiveCreate {
		t.Fatalf("expected 0-byte remote stage with ExclusiveCreate=true")
	}
	evs := drainProgressEvents(t, stream)
	if len(evs) != 1 || evs[0].BytesTransferred() != 0 || evs[0].TotalBytes() != 0 {
		t.Fatalf("expected single 0/0 frame, got %d events", len(evs))
	}
}

func testUploadZeroByteResume(t *testing.T) {
	ctx, t0 := context.Background(), sim.DefaultBaseTime()
	prfs := newFakePipelinedRemoteFS(sim.NewSimClock(t0))
	_ = prfs.MkdirAll(ctx, mustParseRemote(t, "/srv"), 0o755)
	stage := mustParseRemote(t, "/srv/.xops-stage-zero-res.part")
	if err := prfs.WriteChunk(ctx, stage, 0, bytes.NewReader([]byte("stale-data")), 10); err != nil {
		t.Fatalf("seed stale stage: %v", err)
	}
	dig, resumed, chunks, handled, err := TryStreamUploadPipelined(ctx, prfs, nil, bytes.NewReader(nil), 0, 0, UploadChunkParams{
		StagePath: stage, ChunkSize: 4096, Concurrency: 4, Resume: true, ExclusiveCreate: true,
	})
	if err != nil || !handled || resumed != 0 || chunks != 0 || !dig.Equal(security.DigestBytes(nil)) {
		t.Fatalf("resume zero-byte upload failed: dig=%s res=%d ch=%d handled=%v err=%v", dig, resumed, chunks, handled, err)
	}
	if len(readRemoteAll(t, prfs, stage)) != 0 || prfs.uploadCalls[0].exclusiveCreate {
		t.Fatalf("expected stale stage replaced with 0 bytes and ExclusiveCreate=false")
	}
}

func testUploadResumeOffsetZeroGuard(t *testing.T) {
	ctx, t0 := context.Background(), sim.DefaultBaseTime()
	prfs := newFakePipelinedRemoteFS(sim.NewSimClock(t0))
	_ = prfs.MkdirAll(ctx, mustParseRemote(t, "/srv"), 0o755)
	stage := mustParseRemote(t, "/srv/.xops-stage-resume0.part")
	if err := prfs.WriteChunk(ctx, stage, 0, bytes.NewReader([]byte("partial")), 7); err != nil {
		t.Fatalf("seed partial stage: %v", err)
	}
	payload := makeDeterministicBytes(10_000)
	dig, resumed, chunks, handled, err := TryStreamUploadPipelined(ctx, prfs, nil, bytes.NewReader(payload), int64(len(payload)), 0, UploadChunkParams{
		StagePath: stage, ChunkSize: 4096, Concurrency: 4, Resume: true, ExclusiveCreate: true,
	})
	if err != nil || !handled || resumed != 0 || chunks != 3 || !dig.Equal(security.DigestBytes(payload)) {
		t.Fatalf("resume=true offset=0 failed: dig=%s res=%d ch=%d handled=%v err=%v", dig, resumed, chunks, handled, err)
	}
	if prfs.uploadCalls[0].exclusiveCreate || !bytes.Equal(readRemoteAll(t, prfs, stage), payload) {
		t.Fatalf("expected ExclusiveCreate=false and exact stage content")
	}
}

func TestTryStreamUploadPipelined_ResumePrefixMatchMismatchRollbackAndFallback(t *testing.T) {
	defer goleak.VerifyNone(t)
	t.Run("matching_prefix_resumes_tail", testUploadResumeMatchingPrefix)
	t.Run("full_file_already_matched_skips_upload", testUploadResumeFullMatch)
	t.Run("mid_prefix_mismatch_rolls_back_chunk_and_hash_without_canceling_ctx", testUploadResumeMismatchRollback)
	t.Run("remote_stage_shorter_than_resumeOffset_rolls_back_and_uploads_tail", testUploadResumeShortStage)
	t.Run("verify_download_panic_returns_err_without_deadlock", testUploadResumeVerifyPanicNoDeadlock)
	t.Run("verify_local_read_err_or_panic_unblocks_stalled_download", testUploadResumeLocalFailWhileDownloadStalled)
	t.Run("stream_upload_chunks_auto_dispatches_to_pipelined", testStreamUploadChunksAutoDispatch)
	t.Run("non_pipelined_rfs_falls_back_cleanly", testUploadNonPipelinedFallback)
}

func testUploadResumeMatchingPrefix(t *testing.T) {
	ctx, t0 := context.Background(), sim.DefaultBaseTime()
	prfs := newFakePipelinedRemoteFS(sim.NewSimClock(t0))
	_ = prfs.MkdirAll(ctx, mustParseRemote(t, "/srv"), 0o755)
	stage := mustParseRemote(t, "/srv/.xops-stage-match.part")
	payload := makeDeterministicBytes(20*1024 + 333)
	if err := prfs.WriteChunk(ctx, stage, 0, bytes.NewReader(payload[:12*1024]), 12*1024); err != nil {
		t.Fatalf("seed stage: %v", err)
	}

	dig, resumed, chunks, handled, err := TryStreamUploadPipelined(ctx, prfs, nil, bytes.NewReader(payload), int64(len(payload)), 12*1024, UploadChunkParams{
		StagePath: stage, ChunkSize: 4096, Concurrency: 4, Resume: true,
	})
	if err != nil || !handled || resumed != 12*1024 || chunks != 3 || !dig.Equal(security.DigestBytes(payload)) {
		t.Fatalf("resume upload unexpected: handled=%v res=%d ch=%d dig=%s err=%v", handled, resumed, chunks, dig, err)
	}
	if len(prfs.uploadCalls) != 1 || prfs.uploadCalls[0].startOffset != 12*1024 || prfs.uploadCalls[0].length != int64(len(payload)-12*1024) {
		t.Fatalf("unexpected uploadCalls: %+v", prfs.uploadCalls)
	}
	if !bytes.Equal(readRemoteAll(t, prfs, stage), payload) {
		t.Fatalf("final remote stage mismatch")
	}
}

func testUploadResumeFullMatch(t *testing.T) {
	ctx, t0 := context.Background(), sim.DefaultBaseTime()
	clk := sim.NewSimClock(t0)
	prfs := newFakePipelinedRemoteFS(clk)
	em, stream, opID := mustTestEmitter(t, clk)
	_ = prfs.MkdirAll(ctx, mustParseRemote(t, "/srv"), 0o755)
	stage := mustParseRemote(t, "/srv/.xops-stage-full.part")
	payload := makeDeterministicBytes(12 * 1024)
	if err := prfs.WriteChunk(ctx, stage, 0, bytes.NewReader(payload), int64(len(payload))); err != nil {
		t.Fatalf("seed stage: %v", err)
	}

	dig, resumed, chunks, handled, err := TryStreamUploadPipelined(ctx, prfs, em, bytes.NewReader(payload), int64(len(payload)), int64(len(payload)), UploadChunkParams{
		StagePath: stage, ChunkSize: 4096, Concurrency: 4, Resume: true, TransferID: opID, StartedAt: t0,
	})
	if err != nil || !handled || resumed != int64(len(payload)) || chunks != 0 || !dig.Equal(security.DigestBytes(payload)) {
		t.Fatalf("full-match resume unexpected: res=%d ch=%d handled=%v err=%v", resumed, chunks, handled, err)
	}
	if len(prfs.uploadCalls) != 0 {
		t.Fatalf("expected 0 StreamUploadRange calls on full match, got %d", len(prfs.uploadCalls))
	}
	evs := drainProgressEvents(t, stream)
	if len(evs) == 0 || evs[len(evs)-1].BytesTransferred() != uint64(len(payload)) {
		t.Fatalf("expected final 100%% progress event, got %d events", len(evs))
	}
}

func testUploadResumeMismatchRollback(t *testing.T) {
	ctx, t0 := context.Background(), sim.DefaultBaseTime()
	clk := sim.NewSimClock(t0)
	prfs := newFakePipelinedRemoteFS(clk)
	em, stream, opID := mustTestEmitter(t, clk)
	_ = prfs.MkdirAll(ctx, mustParseRemote(t, "/srv"), 0o755)
	stage := mustParseRemote(t, "/srv/.xops-stage-corrupt.part")

	// ChunkSize = 300 KiB (> 256 KiB sub-block buffer); corrupt byte past 256 KiB inside chunk 1.
	const chunkSize = int64(300 << 10)
	payload := makeDeterministicBytes(int(4*chunkSize + 1024))
	corrupted := append([]byte(nil), payload[:3*chunkSize]...)
	corrupted[chunkSize+(260<<10)] ^= 0xFF
	if err := prfs.WriteChunk(ctx, stage, 0, bytes.NewReader(corrupted), int64(len(corrupted))); err != nil {
		t.Fatalf("seed corrupted stage: %v", err)
	}

	dp := NewDirProgress(uint64(len(payload)), 1)
	dig, resumed, chunks, handled, err := TryStreamUploadPipelined(ctx, prfs, em, bytes.NewReader(payload), int64(len(payload)), 3*chunkSize, UploadChunkParams{
		StagePath: stage, ChunkSize: chunkSize, Concurrency: 4, Resume: true,
		TransferID: opID, StartedAt: t0, DirProgress: dp, FilePath: "big.bin",
	})
	if err != nil || !handled || resumed != chunkSize || chunks != 4 {
		t.Fatalf("mismatch rollback unexpected: handled=%v res=%d ch=%d err=%v", handled, resumed, chunks, err)
	}
	if prfs.downloadCtxCanceled.Load() {
		t.Fatalf("verify rollback must NOT cancel ctx (would abort healthy SFTP session)")
	}
	if len(prfs.uploadCalls) != 1 || prfs.uploadCalls[0].startOffset != chunkSize {
		t.Fatalf("expected re-upload from chunk 1 offset %d, got %+v", chunkSize, prfs.uploadCalls)
	}
	if !dig.Equal(security.DigestBytes(payload)) || !bytes.Equal(readRemoteAll(t, prfs, stage), payload) {
		t.Fatalf("SHA-256 or remote content corrupted by mismatched chunk")
	}
	if dp.dirBytes.Load() != int64(len(payload)) {
		t.Fatalf("DirProgress.dirBytes = %d, want %d (no double-count)", dp.dirBytes.Load(), len(payload))
	}
	evs := drainProgressEvents(t, stream)
	if len(evs) == 0 || evs[len(evs)-1].BytesTransferred() != uint64(len(payload)) {
		t.Fatalf("final progress mismatch")
	}
}

func testUploadResumeShortStage(t *testing.T) {
	ctx, t0 := context.Background(), sim.DefaultBaseTime()
	prfs := newFakePipelinedRemoteFS(sim.NewSimClock(t0))
	_ = prfs.MkdirAll(ctx, mustParseRemote(t, "/srv"), 0o755)
	stage := mustParseRemote(t, "/srv/.xops-stage-short.part")
	payload := makeDeterministicBytes(16*1024 + 77)
	if err := prfs.WriteChunk(ctx, stage, 0, bytes.NewReader(payload[:4096]), 4096); err != nil {
		t.Fatalf("seed short stage: %v", err)
	}
	dig, resumed, chunks, handled, err := TryStreamUploadPipelined(ctx, prfs, nil, bytes.NewReader(payload), int64(len(payload)), 12*1024, UploadChunkParams{
		StagePath: stage, ChunkSize: 4096, Concurrency: 4, Resume: true,
	})
	if err != nil || !handled || resumed != 4096 || chunks != 4 || !dig.Equal(security.DigestBytes(payload)) {
		t.Fatalf("short stage resume failed: dig=%s res=%d ch=%d handled=%v err=%v", dig, resumed, chunks, handled, err)
	}
	if !bytes.Equal(readRemoteAll(t, prfs, stage), payload) {
		t.Fatalf("stage mismatch after short-stage resume")
	}
}

func testUploadResumeVerifyPanicNoDeadlock(t *testing.T) {
	ctx, t0 := context.Background(), sim.DefaultBaseTime()
	prfs := newFakePipelinedRemoteFS(sim.NewSimClock(t0))
	prfs.panicOnDownload = true
	_ = prfs.MkdirAll(ctx, mustParseRemote(t, "/srv"), 0o755)
	stage := mustParseRemote(t, "/srv/.xops-stage-panic.part")
	payload := makeDeterministicBytes(16 * 1024)

	_, _, _, handled, err := TryStreamUploadPipelined(ctx, prfs, nil, bytes.NewReader(payload), int64(len(payload)), 8192, UploadChunkParams{
		StagePath: stage, ChunkSize: 4096, Concurrency: 4, Resume: true,
	})
	if !handled || !errors.Is(err, conc.ErrTaskPanicked) {
		t.Fatalf("expected conc.ErrTaskPanicked without deadlock, got handled=%v err=%v", handled, err)
	}
}

type failingBoundedReadHandle struct {
	err   error
	panic bool
}

func (f failingBoundedReadHandle) Read([]byte) (int, error) {
	if f.panic {
		panic("injected local read panic")
	}
	return 0, f.err
}

func (f failingBoundedReadHandle) ReadAt([]byte, int64) (int, error) {
	if f.panic {
		panic("injected local ReadAt panic")
	}
	return 0, f.err
}

func testUploadResumeLocalFailWhileDownloadStalled(t *testing.T) {
	ctx, t0 := context.Background(), sim.DefaultBaseTime()
	stage := mustParseRemote(t, "/srv/.xops-stage-stalled.part")

	// Local ReadAt error while StreamDownloadRange is blocked on <-ctx.Done() under context.Background().
	prfsErr := newFakePipelinedRemoteFS(sim.NewSimClock(t0))
	prfsErr.blockDownloadUntilCtx = true
	_, _, _, handled, err := TryStreamUploadPipelined(ctx, prfsErr, nil, failingBoundedReadHandle{err: ports.ErrHandleExpired}, 16*1024, 8192, UploadChunkParams{
		StagePath: stage, ChunkSize: 4096, Concurrency: 4, Resume: true,
	})
	if !handled || !errors.Is(err, ports.ErrHandleExpired) {
		t.Fatalf("stalled download + local ReadAt err: handled=%v err=%v, want ErrHandleExpired", handled, err)
	}
	if !prfsErr.downloadCtxCanceled.Load() {
		t.Fatalf("expected nursery cancel to unblock stalled StreamDownloadRange")
	}

	// Local ReadAt panic while StreamDownloadRange is blocked on <-ctx.Done() under context.Background().
	prfsPanic := newFakePipelinedRemoteFS(sim.NewSimClock(t0))
	prfsPanic.blockDownloadUntilCtx = true
	_, _, _, handled, err = TryStreamUploadPipelined(ctx, prfsPanic, nil, failingBoundedReadHandle{panic: true}, 16*1024, 8192, UploadChunkParams{
		StagePath: stage, ChunkSize: 4096, Concurrency: 4, Resume: true,
	})
	if !handled || !errors.Is(err, conc.ErrTaskPanicked) {
		t.Fatalf("stalled download + local ReadAt panic: handled=%v err=%v, want conc.ErrTaskPanicked", handled, err)
	}
	if !prfsPanic.downloadCtxCanceled.Load() {
		t.Fatalf("expected nursery cancel on panic to unblock stalled StreamDownloadRange")
	}
}

func testStreamUploadChunksAutoDispatch(t *testing.T) {
	ctx, t0 := context.Background(), sim.DefaultBaseTime()
	prfs := newFakePipelinedRemoteFS(sim.NewSimClock(t0))
	_ = prfs.MkdirAll(ctx, mustParseRemote(t, "/srv"), 0o755)
	stage := mustParseRemote(t, "/srv/.xops-stage-dispatch.part")
	payload := makeDeterministicBytes(18_000)

	dig, resumed, chunks, err := StreamUploadChunks(ctx, prfs, nil, bytes.NewReader(payload), int64(len(payload)), 0, UploadChunkParams{
		StagePath: stage, ChunkSize: 4096, Concurrency: 8, ExclusiveCreate: true,
	})
	if err != nil || resumed != 0 || chunks != 5 || !dig.Equal(security.DigestBytes(payload)) {
		t.Fatalf("StreamUploadChunks pipelined dispatch failed: dig=%s res=%d ch=%d err=%v", dig, resumed, chunks, err)
	}
	if len(prfs.uploadCalls) != 1 || prfs.uploadCalls[0].maxInFlight != 32 || !prfs.uploadCalls[0].exclusiveCreate {
		t.Fatalf("expected pipelined dispatch with MaxInFlight=32, ExclusiveCreate=true; got %+v", prfs.uploadCalls)
	}
}

func testUploadNonPipelinedFallback(t *testing.T) {
	ctx, t0 := context.Background(), sim.DefaultBaseTime()
	plainRFS := sim.NewSimRemoteFS(sim.NewSimClock(t0))
	_ = plainRFS.MkdirAll(ctx, mustParseRemote(t, "/srv"), 0o755)
	stage := mustParseRemote(t, "/srv/.xops-stage-plain.part")
	payload := makeDeterministicBytes(10_000)

	_, _, _, handled, err := TryStreamUploadPipelined(ctx, plainRFS, nil, bytes.NewReader(payload), int64(len(payload)), 0, UploadChunkParams{
		StagePath: stage, ChunkSize: 4096, Concurrency: 2,
	})
	if handled || err != nil {
		t.Fatalf("plain RFS must return handled=false, err=nil; got handled=%v err=%v", handled, err)
	}
	dig, resumed, chunks, err := StreamUploadChunks(ctx, plainRFS, nil, bytes.NewReader(payload), int64(len(payload)), 0, UploadChunkParams{
		StagePath: stage, ChunkSize: 4096, Concurrency: 2,
	})
	if err != nil || resumed != 0 || chunks != 3 || !dig.Equal(security.DigestBytes(payload)) {
		t.Fatalf("StreamUploadChunks fallback failed: dig=%s res=%d ch=%d err=%v", dig, resumed, chunks, err)
	}
}

func TestTryStreamDownloadPipelined_FreshResumeTruncatedAndFallback(t *testing.T) {
	defer goleak.VerifyNone(t)
	t.Run("fresh_download_inline_sha256_and_progress", testDownloadFreshInlineSHA256)
	t.Run("resume_download_sets_hasInlineDigest_false_and_seeks_offset", testDownloadResumeOffset)
	t.Run("truncated_early_eof_and_corrupt_overread_and_sync_err", testDownloadTruncatedAndErrors)
	t.Run("zero_byte_dir_progress_and_capability_fallbacks", testDownloadZeroByteDirAndFallbacks)
	t.Run("invalid_guards_and_rehash_fallback", testPipelinedInvalidGuardsAndRehash)
}

func testDownloadFreshInlineSHA256(t *testing.T) {
	ctx, t0 := context.Background(), sim.DefaultBaseTime()
	clk, prfs, sfs, localRoot := prepareDownloadTestEnv(t, t0)
	prfs.downloadPacketSize = 32 << 10
	prfs.advancePerPacket = 10 * time.Millisecond
	em, stream, opID := mustTestEmitter(t, clk)
	var evs []*events.TransferProgressEvent
	prfs.onStep = func() { evs = append(evs, popAvailableProgress(t, stream)...) }

	payload := makeDeterministicBytes((1 << 20) + 555)
	remoteSrc := mustParseRemote(t, "/pub/pkg.bin")
	if err := prfs.WriteChunk(ctx, remoteSrc, 0, bytes.NewReader(payload), int64(len(payload))); err != nil {
		t.Fatalf("seed remote: %v", err)
	}
	stageDest := mustParseLocalDest(t, ".xops-stage-dl.part")
	sw := &fakeStreamingRootHandle{sfs: sfs, localRoot: localRoot}

	if err := sfs.WithRoot(localRoot, func(root ports.RootHandle) error {
		chunksN, dig, hasInline, handled, dErr := TryStreamDownloadPipelined(ctx, prfs, sw, em, stageDest, int64(len(payload)), 0, DownloadChunkParams{
			RemoteSource: remoteSrc, RemotePerm: 0o640, ChunkSize: 256 << 10, Concurrency: 4,
			TransferID: opID, StartedAt: t0,
		})
		if dErr != nil || !handled || !hasInline || chunksN != 5 || !dig.Equal(security.DigestBytes(payload)) {
			t.Fatalf("fresh download unexpected: handled=%v inline=%v ch=%d dig=%s err=%v", handled, hasInline, chunksN, dig, dErr)
		}
		if len(sw.calls) != 1 || sw.calls[0].offset != 0 || sw.calls[0].perm != 0o640 {
			t.Fatalf("unexpected staged writer calls: %+v", sw.calls)
		}
		gotLocal, hErr := HashLocalStagedFile(root, stageDest, int64(len(payload)))
		if hErr != nil || !gotLocal.Equal(dig) {
			t.Fatalf("local staged file hash mismatch: got=%s err=%v", gotLocal, hErr)
		}
		return nil
	}); err != nil {
		t.Fatalf("WithRoot: %v", err)
	}
	evs = append(evs, drainProgressEvents(t, stream)...)
	if len(evs) < 3 || evs[0].BytesTransferred() != 0 || evs[len(evs)-1].BytesTransferred() != uint64(len(payload)) {
		t.Fatalf("unexpected progress events: count=%d", len(evs))
	}
}

func testDownloadResumeOffset(t *testing.T) {
	ctx, t0 := context.Background(), sim.DefaultBaseTime()
	clk, prfs, sfs, localRoot := prepareDownloadTestEnv(t, t0)
	em, stream, opID := mustTestEmitter(t, clk)
	var evs []*events.TransferProgressEvent
	prfs.onStep = func() { evs = append(evs, popAvailableProgress(t, stream)...) }

	payload := makeDeterministicBytes(20*1024 + 111)
	remoteSrc := mustParseRemote(t, "/pub/resume.bin")
	_ = prfs.WriteChunk(ctx, remoteSrc, 0, bytes.NewReader(payload), int64(len(payload)))
	stageDest := mustParseLocalDest(t, ".xops-stage-res.part")
	const resumeOff = int64(8 * 1024)
	sw := &fakeStreamingRootHandle{sfs: sfs, localRoot: localRoot}

	if err := sfs.WithRoot(localRoot, func(root ports.RootHandle) error {
		if _, wErr := root.WriteChunk(stageDest, 0, bytes.NewReader(payload[:resumeOff]), resumeOff, 0o600); wErr != nil {
			return wErr
		}
		chunksN, dig, hasInline, handled, dErr := TryStreamDownloadPipelined(ctx, prfs, sw, em, stageDest, int64(len(payload)), resumeOff, DownloadChunkParams{
			RemoteSource: remoteSrc, RemotePerm: 0o600, ChunkSize: 4096, Concurrency: 4,
			TransferID: opID, StartedAt: t0,
		})
		if dErr != nil || !handled || hasInline || !dig.IsZero() || chunksN != 4 {
			t.Fatalf("resume download unexpected: handled=%v inline=%v dig=%s ch=%d err=%v", handled, hasInline, dig, chunksN, dErr)
		}
		if len(sw.calls) != 1 || sw.calls[0].offset != resumeOff || len(prfs.downloadCalls) != 1 || prfs.downloadCalls[0].startOffset != resumeOff {
			t.Fatalf("unexpected offset calls: sw=%+v dl=%+v", sw.calls, prfs.downloadCalls)
		}
		fullDig, hErr := HashLocalStagedFile(root, stageDest, int64(len(payload)))
		if hErr != nil || !fullDig.Equal(security.DigestBytes(payload)) {
			t.Fatalf("HashLocalStagedFile mismatch: got=%s err=%v", fullDig, hErr)
		}
		return nil
	}); err != nil {
		t.Fatalf("WithRoot: %v", err)
	}
	evs = append(evs, drainProgressEvents(t, stream)...)
	if len(evs) < 2 || evs[0].BytesTransferred() != uint64(resumeOff) || evs[0].RateBytesPerSec() != 0 || evs[len(evs)-1].BytesTransferred() != uint64(len(payload)) {
		t.Fatalf("unexpected resume progress events: count=%d", len(evs))
	}
}

func testDownloadTruncatedAndErrors(t *testing.T) {
	ctx, t0 := context.Background(), sim.DefaultBaseTime()
	_, prfs, sfs, localRoot := prepareDownloadTestEnv(t, t0)
	payload := makeDeterministicBytes(16 * 1024)
	remoteSrc := mustParseRemote(t, "/pub/trunc.bin")
	_ = prfs.WriteChunk(ctx, remoteSrc, 0, bytes.NewReader(payload), int64(len(payload)))
	stageDest := mustParseLocalDest(t, ".xops-stage-trunc.part")
	sw := &fakeStreamingRootHandle{sfs: sfs, localRoot: localRoot}
	dp := DownloadChunkParams{RemoteSource: remoteSrc, RemotePerm: 0o600, ChunkSize: 4096, Concurrency: 4}

	prfs.downloadTruncateBytes = 6000
	_, _, hasInline, handled, err := TryStreamDownloadPipelined(ctx, prfs, sw, nil, stageDest, int64(len(payload)), 0, dp)
	if !handled || hasInline || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("truncated EOF: handled=%v inline=%v err=%v", handled, hasInline, err)
	}

	prfs.downloadShortNoEOF = true
	_, _, _, handled, err = TryStreamDownloadPipelined(ctx, prfs, sw, nil, stageDest, int64(len(payload)), 0, dp)
	if !handled || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("short count without EOF: handled=%v err=%v", handled, err)
	}

	prfs.downloadTruncateBytes, prfs.downloadShortNoEOF, prfs.downloadOverReport = 0, false, 1
	_, _, _, handled, err = TryStreamDownloadPipelined(ctx, prfs, sw, nil, stageDest, int64(len(payload)), 0, dp)
	if !handled || !errors.Is(err, ports.ErrCorruptData) {
		t.Fatalf("over-report: handled=%v err=%v", handled, err)
	}

	prfs.downloadOverReport = 0
	sw.syncErr = ports.ErrPermissionDenied
	_, _, hasInline, handled, err = TryStreamDownloadPipelined(ctx, prfs, sw, nil, stageDest, int64(len(payload)), 0, dp)
	if !handled || hasInline || !errors.Is(err, ports.ErrPermissionDenied) {
		t.Fatalf("sync error: handled=%v inline=%v err=%v", handled, hasInline, err)
	}
}

func testDownloadZeroByteDirAndFallbacks(t *testing.T) {
	ctx, t0 := context.Background(), sim.DefaultBaseTime()
	clk, prfs, sfs, localRoot := prepareDownloadTestEnv(t, t0)
	em, stream, opID := mustTestEmitter(t, clk)
	p1, p2 := makeDeterministicBytes(10_000), makeDeterministicBytes(5_000)
	r1, r2 := mustParseRemote(t, "/pub/f1.bin"), mustParseRemote(t, "/pub/f2.bin")
	_ = prfs.WriteChunk(ctx, r1, 0, bytes.NewReader(p1), int64(len(p1)))
	_ = prfs.WriteChunk(ctx, r2, 0, bytes.NewReader(p2), int64(len(p2)))

	dp := NewDirProgress(uint64(len(p1)+len(p2)), 2)
	sw := &fakeStreamingRootHandle{sfs: sfs, localRoot: localRoot}

	if err := sfs.WithRoot(localRoot, func(root ports.RootHandle) error {
		zDest := mustParseLocalDest(t, ".xops-stage-z.part")
		_, _ = root.WriteChunk(zDest, 0, bytes.NewReader([]byte("stale")), 5, 0o600)
		ch, dig, hasInline, handled, dErr := TryStreamDownloadPipelined(ctx, prfs, sw, nil, zDest, 0, 0, DownloadChunkParams{
			RemoteSource: r1, RemotePerm: 0o600, ChunkSize: 4096, Concurrency: 4,
		})
		if dErr != nil || !handled || !hasInline || ch != 0 || !dig.Equal(security.DigestBytes(nil)) {
			t.Fatalf("0-byte download unexpected: ch=%d dig=%s inline=%v handled=%v err=%v", ch, dig, hasInline, handled, dErr)
		}
		// Non-streaming root fallback
		if _, _, _, fb, fbErr := TryStreamDownloadPipelined(ctx, prfs, root, nil, zDest, int64(len(p1)), 0, DownloadChunkParams{
			RemoteSource: r1, RemotePerm: 0o600, ChunkSize: 4096, Concurrency: 2,
		}); fb || fbErr != nil {
			t.Fatalf("non-streaming root must return handled=false, err=nil; got %v, %v", fb, fbErr)
		}
		return nil
	}); err != nil {
		t.Fatalf("WithRoot: %v", err)
	}

	// Shared DirProgress: f1 emits OnProgress, f2 skips OnProgress (exercises flushFinal without double-count).
	if _, _, _, handled, err := TryStreamDownloadPipelined(ctx, prfs, sw, em, mustParseLocalDest(t, ".xops-stage-f1.part"), int64(len(p1)), 0, DownloadChunkParams{
		RemoteSource: r1, RemotePerm: 0o600, ChunkSize: 4096, Concurrency: 2, TransferID: opID, StartedAt: t0, DirProgress: dp, FilePath: "f1.bin",
	}); err != nil || !handled {
		t.Fatalf("f1 download: handled=%v err=%v", handled, err)
	}
	prfs.skipDownloadProgress = true
	if _, _, _, handled, err := TryStreamDownloadPipelined(ctx, prfs, sw, em, mustParseLocalDest(t, ".xops-stage-f2.part"), int64(len(p2)), 0, DownloadChunkParams{
		RemoteSource: r2, RemotePerm: 0o600, ChunkSize: 4096, Concurrency: 2, TransferID: opID, StartedAt: t0, DirProgress: dp, FilePath: "f2.bin",
	}); err != nil || !handled {
		t.Fatalf("f2 download: handled=%v err=%v", handled, err)
	}
	if dp.dirBytes.Load() != int64(len(p1)+len(p2)) {
		t.Fatalf("DirProgress.dirBytes = %d, want %d (double-count detected)", dp.dirBytes.Load(), len(p1)+len(p2))
	}

	// Non-pipelined RFS fallback
	plainRFS := sim.NewSimRemoteFS(clk)
	if _, _, _, handled, err := TryStreamDownloadPipelined(ctx, plainRFS, sw, nil, mustParseLocalDest(t, ".xops-stage-fb.part"), int64(len(p1)), 0, DownloadChunkParams{
		RemoteSource: r1, RemotePerm: 0o600, ChunkSize: 4096, Concurrency: 2,
	}); handled || err != nil {
		t.Fatalf("non-pipelined rfs must return handled=false, err=nil; got %v, %v", handled, err)
	}
	_ = drainProgressEvents(t, stream)
}

func testPipelinedInvalidGuardsAndRehash(t *testing.T) {
	ctx, t0 := context.Background(), sim.DefaultBaseTime()
	_, prfs, sfs, localRoot := prepareDownloadTestEnv(t, t0)
	p1 := makeDeterministicBytes(10_000)
	r1 := mustParseRemote(t, "/pub/f1.bin")
	sw := &fakeStreamingRootHandle{sfs: sfs, localRoot: localRoot}
	doneDest := mustParseLocalDest(t, ".xops-stage-already.part")

	ch, dig, hasInline, handled, err := TryStreamDownloadPipelined(ctx, prfs, sw, nil, doneDest, int64(len(p1)), int64(len(p1)), DownloadChunkParams{
		RemoteSource: r1, RemotePerm: 0o600, ChunkSize: 4096, Concurrency: 2,
	})
	if err != nil || !handled || hasInline || ch != 0 || !dig.IsZero() {
		t.Fatalf("already-complete resume unexpected: ch=%d dig=%s inline=%v handled=%v err=%v", ch, dig, hasInline, handled, err)
	}

	var nilCtx context.Context
	dlGuardParams := DownloadChunkParams{RemoteSource: r1, ChunkSize: 4096, Concurrency: 2}
	if _, _, _, h, e := TryStreamDownloadPipelined(nilCtx, prfs, sw, nil, doneDest, 10, 0, dlGuardParams); !h || !errors.Is(e, ErrNilContext) {
		t.Fatalf("nil ctx download: handled=%v err=%v", h, e)
	}
	upGuardParams := UploadChunkParams{StagePath: r1, ChunkSize: 4096, Concurrency: 2}
	if _, _, _, h, e := TryStreamUploadPipelined(nilCtx, prfs, nil, bytes.NewReader(p1), int64(len(p1)), 0, upGuardParams); !h || !errors.Is(e, ErrNilContext) {
		t.Fatalf("nil ctx upload: handled=%v err=%v", h, e)
	}
	if _, _, _, h, e := TryStreamUploadPipelined(ctx, prfs, nil, nil, 10, 0, upGuardParams); !h || !errors.Is(e, ErrInvalidRequest) {
		t.Fatalf("nil reader upload: handled=%v err=%v", h, e)
	}
	rebuilt, rErr := restoreVerifiedHash(nil, bytes.NewReader(p1), 4096)
	if rErr != nil || !DigestFromHash(rebuilt).Equal(security.DigestBytes(p1[:4096])) {
		t.Fatalf("restoreVerifiedHash(nil) mismatch: err=%v", rErr)
	}
}

func TestMaxInFlightBudgetResolution(t *testing.T) {
	defer goleak.VerifyNone(t)

	for _, tc := range []struct {
		workers int
		want    int
	}{
		{0, 0}, {1, 0}, {2, 32}, {4, 16}, {8, 8}, {16, 4}, {128, 1},
	} {
		if got := DirWorkerMaxInFlight(tc.workers); got != tc.want {
			t.Fatalf("DirWorkerMaxInFlight(%d) = %d, want %d", tc.workers, got, tc.want)
		}
	}

	for _, tc := range []struct {
		override, conc int
		isDir          bool
		want           int
	}{
		{0, 4, false, 0},
		{0, 2, false, 0},
		{0, 8, false, 32},
		{0, 12, false, 48},
		{0, 16, false, 64},
		{0, 32, false, 64},
		{0, math.MaxInt, false, 64},
		{16, 4, false, 16},
		{99, 4, false, 64},
		{math.MaxInt, 4, false, 64},
		{0, 8, true, 0},
		{16, 1, true, 16},
	} {
		if got := resolveStreamMaxInFlight(tc.override, tc.conc, tc.isDir); got != tc.want {
			t.Fatalf("resolveStreamMaxInFlight(%d, %d, %v) = %d, want %d", tc.override, tc.conc, tc.isDir, got, tc.want)
		}
	}
	if got := logicalChunkCount(math.MaxInt64, 4096); got != (math.MaxInt64-1)/4096+1 {
		t.Fatalf("logicalChunkCount(MaxInt64, 4096) = %d", got)
	}
}

func assertNoFullProgress(t *testing.T, label string, evs []*events.TransferProgressEvent, total uint64) {
	t.Helper()
	for i, ev := range evs {
		if total > 0 && ev.BytesTransferred() >= total {
			t.Fatalf("%s: event[%d] prematurely reached 100%% (%d/%d)", label, i, ev.BytesTransferred(), ev.TotalBytes())
		}
	}
}

func TestStreamProgress_InStreamCappedBeforeSyncAndDeferredUntilCommit(t *testing.T) {
	defer goleak.VerifyNone(t)
	t.Run("download_pipelined_caps_before_sync_and_defers_to_committer", testDownloadCappedBeforeSyncAndCommit)
	t.Run("upload_pipelined_caps_before_fsync_and_defers_to_committer", testUploadCappedBeforeFsyncAndCommit)
	t.Run("already_complete_resume_zero_and_one_byte_defer_100_until_commit", testResumeZeroAndOneByteDeferredCommit)
	t.Run("relay_defers_100_until_after_hash_and_rename_and_suppresses_on_failure", testRelayDeferredCommitAndFailure)
}

func testDownloadCappedBeforeSyncAndCommit(t *testing.T) {
	ctx, t0 := context.Background(), sim.DefaultBaseTime()
	clk, prfs, sfs, localRoot := prepareDownloadTestEnv(t, t0)
	prfs.downloadPacketSize = 32 << 10
	prfs.advancePerPacket = 10 * time.Millisecond

	payload := makeDeterministicBytes(600*1024 + 77)
	remoteSrc := mustParseRemote(t, "/pub/sync_cap.bin")
	if err := prfs.WriteChunk(ctx, remoteSrc, 0, bytes.NewReader(payload), int64(len(payload))); err != nil {
		t.Fatalf("seed remote: %v", err)
	}
	wantTotal := uint64(len(payload))

	// Case 1: Sync error after all bytes received must NEVER emit 100%.
	emErr, streamErr, opErr := mustTestEmitter(t, clk)
	var preSyncEvs []*events.TransferProgressEvent
	prfs.onStep = func() { preSyncEvs = append(preSyncEvs, popAvailableProgress(t, streamErr)...) }
	swErr := &fakeStreamingRootHandle{
		sfs: sfs, localRoot: localRoot,
		onSyncHook: func() error {
			preSyncEvs = append(preSyncEvs, popAvailableProgress(t, streamErr)...)
			assertNoFullProgress(t, "download before sync error", preSyncEvs, wantTotal)
			return ports.ErrPermissionDenied
		},
	}
	var commitErr ProgressCommitter
	_, _, _, handled, err := TryStreamDownloadPipelined(ctx, prfs, swErr, emErr, mustParseLocalDest(t, ".sync-err.part"), int64(len(payload)), 0, DownloadChunkParams{
		RemoteSource: remoteSrc, RemotePerm: 0o600, ChunkSize: 256 << 10, Concurrency: 4,
		TransferID: opErr, StartedAt: t0, Committer: &commitErr,
	})
	if !handled || !errors.Is(err, ports.ErrPermissionDenied) {
		t.Fatalf("expected ErrPermissionDenied on sync, got handled=%v err=%v", handled, err)
	}
	commitErr.Commit(ctx) // must be a no-op since transfer failed
	allErrEvs := append(preSyncEvs, drainProgressEvents(t, streamErr)...)
	assertNoFullProgress(t, "download sync failure total stream", allErrEvs, wantTotal)

	// Case 2: Sync succeeds with Committer -> still capped at total-1 until Commit(ctx), and Commit is idempotent.
	emOK, streamOK, opOK := mustTestEmitter(t, clk)
	var okEvs []*events.TransferProgressEvent
	prfs.onStep = func() { okEvs = append(okEvs, popAvailableProgress(t, streamOK)...) }
	var maxAtSync uint64
	swOK := &fakeStreamingRootHandle{
		sfs: sfs, localRoot: localRoot,
		onSyncHook: func() error {
			okEvs = append(okEvs, popAvailableProgress(t, streamOK)...)
			assertNoFullProgress(t, "download at sync boundary", okEvs, wantTotal)
			for _, e := range okEvs {
				maxAtSync = max(maxAtSync, e.BytesTransferred())
			}
			return nil
		},
	}
	var commitOK ProgressCommitter
	_, _, _, handled, err = TryStreamDownloadPipelined(ctx, prfs, swOK, emOK, mustParseLocalDest(t, ".sync-ok.part"), int64(len(payload)), 0, DownloadChunkParams{
		RemoteSource: remoteSrc, RemotePerm: 0o600, ChunkSize: 256 << 10, Concurrency: 4,
		TransferID: opOK, StartedAt: t0, Committer: &commitOK,
	})
	if err != nil || !handled {
		t.Fatalf("download with committer failed: handled=%v err=%v", handled, err)
	}
	if maxAtSync != wantTotal-1 {
		t.Fatalf("max progress at sync boundary = %d, want %d (total-1)", maxAtSync, wantTotal-1)
	}
	okEvs = append(okEvs, popAvailableProgress(t, streamOK)...)
	assertNoFullProgress(t, "download before Commit(ctx)", okEvs, wantTotal)

	commitOK.Commit(ctx)
	afterCommit := popAvailableProgress(t, streamOK)
	if len(afterCommit) != 1 || afterCommit[0].BytesTransferred() != wantTotal || afterCommit[0].TotalBytes() != wantTotal {
		t.Fatalf("Commit(ctx) must emit exact single 100%% frame, got %d events", len(afterCommit))
	}
	commitOK.Commit(ctx) // idempotent no-op
	if extra := drainProgressEvents(t, streamOK); len(extra) != 0 {
		t.Fatalf("second Commit(ctx) must be a no-op, got %d extra events", len(extra))
	}
}

func testUploadCappedBeforeFsyncAndCommit(t *testing.T) {
	ctx, t0 := context.Background(), sim.DefaultBaseTime()
	clk := sim.NewSimClock(t0)
	prfs := newFakePipelinedRemoteFS(clk)
	prfs.uploadPacketSize = 32 << 10
	prfs.advancePerPacket = 10 * time.Millisecond
	_ = prfs.MkdirAll(ctx, mustParseRemote(t, "/srv"), 0o755)

	payload := makeDeterministicBytes(600*1024 + 55)
	wantTotal := uint64(len(payload))

	// Case 1: fsync error after last write packet must NEVER emit 100%.
	emErr, streamErr, opErr := mustTestEmitter(t, clk)
	var preFsyncEvs []*events.TransferProgressEvent
	prfs.onStep = func() { preFsyncEvs = append(preFsyncEvs, popAvailableProgress(t, streamErr)...) }
	prfs.onBeforeUploadReturn = func() error {
		preFsyncEvs = append(preFsyncEvs, popAvailableProgress(t, streamErr)...)
		assertNoFullProgress(t, "upload before fsync error", preFsyncEvs, wantTotal)
		return ports.ErrPermissionDenied
	}
	var commitErr ProgressCommitter
	_, _, _, handled, err := TryStreamUploadPipelined(ctx, prfs, emErr, bytes.NewReader(payload), int64(len(payload)), 0, UploadChunkParams{
		StagePath: mustParseRemote(t, "/srv/.up-fsync-err.part"), ChunkSize: 256 << 10, Concurrency: 4,
		TransferID: opErr, StartedAt: t0, Committer: &commitErr,
	})
	if !handled || !errors.Is(err, ports.ErrPermissionDenied) {
		t.Fatalf("expected ErrPermissionDenied on fsync, got handled=%v err=%v", handled, err)
	}
	commitErr.Commit(ctx)
	allErrEvs := append(preFsyncEvs, drainProgressEvents(t, streamErr)...)
	assertNoFullProgress(t, "upload fsync failure total stream", allErrEvs, wantTotal)

	// Case 2: fsync succeeds with Committer -> stays capped at total-1 until Commit(ctx).
	emOK, streamOK, opOK := mustTestEmitter(t, clk)
	var okEvs []*events.TransferProgressEvent
	prfs.onStep = func() { okEvs = append(okEvs, popAvailableProgress(t, streamOK)...) }
	var maxAtFsync uint64
	prfs.onBeforeUploadReturn = func() error {
		okEvs = append(okEvs, popAvailableProgress(t, streamOK)...)
		assertNoFullProgress(t, "upload at fsync boundary", okEvs, wantTotal)
		for _, e := range okEvs {
			maxAtFsync = max(maxAtFsync, e.BytesTransferred())
		}
		return nil
	}
	var commitOK ProgressCommitter
	_, _, _, handled, err = TryStreamUploadPipelined(ctx, prfs, emOK, bytes.NewReader(payload), int64(len(payload)), 0, UploadChunkParams{
		StagePath: mustParseRemote(t, "/srv/.up-fsync-ok.part"), ChunkSize: 256 << 10, Concurrency: 4,
		TransferID: opOK, StartedAt: t0, Committer: &commitOK,
	})
	if err != nil || !handled {
		t.Fatalf("upload with committer failed: handled=%v err=%v", handled, err)
	}
	if maxAtFsync != wantTotal-1 {
		t.Fatalf("max progress at fsync boundary = %d, want %d (total-1)", maxAtFsync, wantTotal-1)
	}
	okEvs = append(okEvs, popAvailableProgress(t, streamOK)...)
	assertNoFullProgress(t, "upload before Commit(ctx)", okEvs, wantTotal)

	commitOK.Commit(ctx)
	afterCommit := drainProgressEvents(t, streamOK)
	if len(afterCommit) != 1 || afterCommit[0].BytesTransferred() != wantTotal || afterCommit[0].TotalBytes() != wantTotal {
		t.Fatalf("Commit(ctx) must emit exact single 100%% frame, got %d events", len(afterCommit))
	}
}

func testResumeZeroAndOneByteDeferredCommit(t *testing.T) {
	ctx, t0 := context.Background(), sim.DefaultBaseTime()
	clk, prfs, sfs, localRoot := prepareDownloadTestEnv(t, t0)
	_ = prfs.MkdirAll(ctx, mustParseRemote(t, "/srv"), 0o755)
	sw := &fakeStreamingRootHandle{sfs: sfs, localRoot: localRoot}

	payload := makeDeterministicBytes(12 * 1024)
	assertDownloadFullResumeDeferredCommit(t, ctx, t0, clk, prfs, sfs, localRoot, sw, payload)
	assertUploadFullResumeDeferredCommit(t, ctx, t0, clk, prfs, payload)
	assertSmallFileDeferredCommit(t, ctx, t0, clk, prfs)
}

func assertDownloadFullResumeDeferredCommit(
	t *testing.T, ctx context.Context, t0 time.Time, clk *sim.SimClock,
	prfs *fakePipelinedRemoteFS, sfs *sim.SimScopedRootFS, localRoot pathalg.LocalDir,
	sw *fakeStreamingRootHandle, payload []byte,
) {
	t.Helper()
	rSrc := mustParseRemote(t, "/pub/res_done.bin")
	_ = prfs.WriteChunk(ctx, rSrc, 0, bytes.NewReader(payload), int64(len(payload)))
	for _, usePipeline := range []bool{true, false} {
		em, stream, opID := mustTestEmitter(t, clk)
		clk.Advance(100 * time.Millisecond)
		var commitProg ProgressCommitter
		dlP := DownloadChunkParams{
			RemoteSource: rSrc, RemotePerm: 0o600, ChunkSize: 4096, Concurrency: 2,
			TransferID: opID, StartedAt: t0, Committer: &commitProg,
		}
		runDownloadFullResumeCase(t, ctx, prfs, sfs, localRoot, sw, em, int64(len(payload)), dlP, usePipeline)
		pre := popAvailableProgress(t, stream)
		if len(pre) != 1 || pre[0].BytesTransferred() != uint64(len(payload)-1) || pre[0].RateBytesPerSec() != 0 {
			t.Fatalf("usePipeline=%v pre-commit full resume = %+v, want single (total-1, rate=0)", usePipeline, pre)
		}
		commitProg.Commit(ctx)
		post := drainProgressEvents(t, stream)
		if len(post) != 1 || post[0].BytesTransferred() != uint64(len(payload)) || post[0].RateBytesPerSec() != 0 {
			t.Fatalf("usePipeline=%v post-commit full resume = %+v, want single (total, rate=0)", usePipeline, post)
		}
	}
}

func runDownloadFullResumeCase(
	t *testing.T, ctx context.Context, prfs *fakePipelinedRemoteFS, sfs *sim.SimScopedRootFS,
	localRoot pathalg.LocalDir, sw *fakeStreamingRootHandle, em *Emitter, size int64,
	dlP DownloadChunkParams, usePipeline bool,
) {
	t.Helper()
	if usePipeline {
		_, _, _, handled, err := TryStreamDownloadPipelined(ctx, prfs, sw, em, mustParseLocalDest(t, ".res-done-p.part"), size, size, dlP)
		if err != nil || !handled {
			t.Fatalf("pipelined full resume download: handled=%v err=%v", handled, err)
		}
		return
	}
	if err := sfs.WithRoot(localRoot, func(root ports.RootHandle) error {
		_, dErr := StreamDownloadChunks(ctx, prfs, root, em, mustParseLocalDest(t, ".res-done-c.part"), size, size, dlP)
		return dErr
	}); err != nil {
		t.Fatalf("chunked full resume download: %v", err)
	}
}

func assertUploadFullResumeDeferredCommit(t *testing.T, ctx context.Context, t0 time.Time, clk *sim.SimClock, prfs *fakePipelinedRemoteFS, payload []byte) {
	t.Helper()
	plainRFS := sim.NewSimRemoteFS(clk)
	_ = plainRFS.MkdirAll(ctx, mustParseRemote(t, "/srv"), 0o755)
	stageP := mustParseRemote(t, "/srv/.res-up-p.part")
	stageC := mustParseRemote(t, "/srv/.res-up-c.part")
	_ = prfs.WriteChunk(ctx, stageP, 0, bytes.NewReader(payload), int64(len(payload)))
	_ = plainRFS.WriteChunk(ctx, stageC, 0, bytes.NewReader(payload), int64(len(payload)))
	for _, usePipeline := range []bool{true, false} {
		em, stream, opID := mustTestEmitter(t, clk)
		clk.Advance(100 * time.Millisecond)
		var commitProg ProgressCommitter
		var targetRFS ports.RemoteFSPort = plainRFS
		targetStage := stageC
		if usePipeline {
			targetRFS, targetStage = prfs, stageP
		}
		if _, _, _, err := StreamUploadChunks(ctx, targetRFS, em, bytes.NewReader(payload), int64(len(payload)), int64(len(payload)), UploadChunkParams{
			StagePath: targetStage, ChunkSize: 4096, Concurrency: 2, Resume: true,
			TransferID: opID, StartedAt: t0, Committer: &commitProg,
		}); err != nil {
			t.Fatalf("usePipeline=%v full resume upload: %v", usePipeline, err)
		}
		pre := popAvailableProgress(t, stream)
		assertNoFullProgress(t, "upload full resume pre-commit", pre, uint64(len(payload)))
		if len(pre) == 0 || pre[len(pre)-1].BytesTransferred() != uint64(len(payload)-1) || pre[len(pre)-1].RateBytesPerSec() != 0 {
			t.Fatalf("usePipeline=%v upload full resume pre-commit = %+v", usePipeline, pre)
		}
		commitProg.Commit(ctx)
		post := drainProgressEvents(t, stream)
		if len(post) != 1 || post[0].BytesTransferred() != uint64(len(payload)) || post[0].RateBytesPerSec() != 0 {
			t.Fatalf("usePipeline=%v upload full resume post-commit = %+v", usePipeline, post)
		}
	}
}

func assertSmallFileDeferredCommit(t *testing.T, ctx context.Context, t0 time.Time, clk *sim.SimClock, prfs *fakePipelinedRemoteFS) {
	t.Helper()
	// 1-byte upload with Committer.
	em1, stream1, op1 := mustTestEmitter(t, clk)
	var commit1 ProgressCommitter
	if _, _, _, err := StreamUploadChunks(ctx, prfs, em1, bytes.NewReader([]byte{'x'}), 1, 0, UploadChunkParams{
		StagePath: mustParseRemote(t, "/srv/.one.part"), ChunkSize: 4096, Concurrency: 2,
		TransferID: op1, StartedAt: t0, Committer: &commit1,
	}); err != nil {
		t.Fatalf("1-byte upload: %v", err)
	}
	pre1 := popAvailableProgress(t, stream1)
	if len(pre1) != 1 || pre1[0].BytesTransferred() != 0 || pre1[0].TotalBytes() != 1 {
		t.Fatalf("1-byte pre-commit = %+v, want single 0/1", pre1)
	}
	commit1.Commit(ctx)
	post1 := drainProgressEvents(t, stream1)
	if len(post1) != 1 || post1[0].BytesTransferred() != 1 || post1[0].TotalBytes() != 1 {
		t.Fatalf("1-byte post-commit = %+v, want single 1/1", post1)
	}

	// 0-byte upload with Committer: 0/0 at start and final 0/0 after commit.
	em0, stream0, op0 := mustTestEmitter(t, clk)
	var commit0 ProgressCommitter
	if _, _, _, err := StreamUploadChunks(ctx, prfs, em0, bytes.NewReader(nil), 0, 0, UploadChunkParams{
		StagePath: mustParseRemote(t, "/srv/.zero.part"), ChunkSize: 4096, Concurrency: 2,
		TransferID: op0, StartedAt: t0, Committer: &commit0,
	}); err != nil {
		t.Fatalf("0-byte upload: %v", err)
	}
	pre0 := popAvailableProgress(t, stream0)
	if len(pre0) != 1 || pre0[0].BytesTransferred() != 0 || pre0[0].TotalBytes() != 0 {
		t.Fatalf("0-byte pre-commit = %+v, want start 0/0", pre0)
	}
	commit0.Commit(ctx)
	post0 := drainProgressEvents(t, stream0)
	if len(post0) != 1 || post0[0].BytesTransferred() != 0 || post0[0].TotalBytes() != 0 {
		t.Fatalf("0-byte post-commit = %+v, want final 0/0", post0)
	}
}

type spyRelayRemoteFS struct {
	*sim.SimRemoteFS
	onBeforeRename func() error
}

func (s *spyRelayRemoteFS) RenameAtomic(ctx context.Context, oldPath, newPath pathalg.RemotePath, spec ports.RemoteRenameSpec) error {
	if s.onBeforeRename != nil {
		if err := s.onBeforeRename(); err != nil {
			return err
		}
	}
	return s.SimRemoteFS.RenameAtomic(ctx, oldPath, newPath, spec)
}

func testRelayDeferredCommitAndFailure(t *testing.T) {
	ctx, t0 := context.Background(), sim.DefaultBaseTime()
	clk := sim.NewSimClock(t0)
	baseRFS := sim.NewSimRemoteFS(clk)
	_ = baseRFS.MkdirAll(ctx, mustParseRemote(t, "/r"), 0o755)
	payload := makeDeterministicBytes(10_000)
	srcPath := mustParseRemote(t, "/r/src.bin")
	_ = baseRFS.WriteChunk(ctx, srcPath, 0, bytes.NewReader(payload), int64(len(payload)))
	renameSpec, _ := ports.NewRemoteRenameSpec(ports.RemoteRenameSpecInput{})

	// Success: NO 100% before RenameAtomic; 100% emitted immediately after RenameAtomic succeeds.
	em, stream, opID := mustTestEmitter(t, clk)
	var preRename []*events.TransferProgressEvent
	dstSpy := &spyRelayRemoteFS{
		SimRemoteFS: baseRFS,
		onBeforeRename: func() error {
			preRename = append(preRename, popAvailableProgress(t, stream)...)
			assertNoFullProgress(t, "relay before RenameAtomic", preRename, uint64(len(payload)))
			if len(preRename) == 0 || preRename[len(preRename)-1].BytesTransferred() != uint64(len(payload)-1) {
				t.Errorf("relay before RenameAtomic last bytes = %+v, want %d", preRename, len(payload)-1)
			}
			return nil
		},
	}
	if _, _, err := StreamRemoteToRemoteFile(ctx, baseRFS, dstSpy, em, RelayFileStreamParams{
		SrcPath: srcPath, DstPath: mustParseRemote(t, "/r/dst_ok.bin"), StagePath: mustParseRemote(t, "/r/.stage-ok.part"),
		Size: int64(len(payload)), ChunkSize: 4096, RenameSpec: renameSpec, TransferID: opID, StartedAt: t0,
	}); err != nil {
		t.Fatalf("StreamRemoteToRemoteFile(ok): %v", err)
	}
	postRename := drainProgressEvents(t, stream)
	if len(postRename) != 1 || postRename[0].BytesTransferred() != uint64(len(payload)) {
		t.Fatalf("relay post-commit must emit 100%%, got %+v", postRename)
	}

	// Failure on RenameAtomic: NO 100% ever emitted.
	emFail, streamFail, opFail := mustTestEmitter(t, clk)
	dstFail := &spyRelayRemoteFS{
		SimRemoteFS:    baseRFS,
		onBeforeRename: func() error { return ports.ErrPermissionDenied },
	}
	if _, _, err := StreamRemoteToRemoteFile(ctx, baseRFS, dstFail, emFail, RelayFileStreamParams{
		SrcPath: srcPath, DstPath: mustParseRemote(t, "/r/dst_fail.bin"), StagePath: mustParseRemote(t, "/r/.stage-fail.part"),
		Size: int64(len(payload)), ChunkSize: 4096, RenameSpec: renameSpec, TransferID: opFail, StartedAt: t0,
	}); !errors.Is(err, ports.ErrPermissionDenied) {
		t.Fatalf("StreamRemoteToRemoteFile(fail) = %v, want ErrPermissionDenied", err)
	}
	assertNoFullProgress(t, "relay rename failure", drainProgressEvents(t, streamFail), uint64(len(payload)))
}
