package xfrtree

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.uber.org/goleak"

	"github.com/wentf9/xops-cli/core/conc"
	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	"github.com/wentf9/xops-cli/core/domain/security"
	"github.com/wentf9/xops-cli/core/events"
	"github.com/wentf9/xops-cli/core/internal/gate"
	"github.com/wentf9/xops-cli/core/internal/sim"
	"github.com/wentf9/xops-cli/core/internal/usecase/transfer/internal/xfrcore"
	"github.com/wentf9/xops-cli/core/ports"
)

type uploadPipeCall struct {
	path            pathalg.RemotePath
	offset          int64
	length          int64
	maxInFlight     int
	exclusiveCreate bool
}

type downloadPipeCall struct {
	path        pathalg.RemotePath
	offset      int64
	length      int64
	maxInFlight int
}

type spyPipelinedRemoteFS struct {
	*sim.SimRemoteFS

	mu              sync.Mutex
	lstatCounts     map[string]int
	uploadCalls     []uploadPipeCall
	downloadCalls   []downloadPipeCall
	onLstat         func(ctx context.Context, p pathalg.RemotePath) (ports.RemoteFileStat, bool, error)
	onBeforeRename  func(ctx context.Context, oldPath, newPath pathalg.RemotePath) error
	onBeforeDataIO  func(ctx context.Context) error
	packetChunkSize int64
}

func newSpyPipelinedRemoteFS(clk *sim.SimClock) *spyPipelinedRemoteFS {
	return &spyPipelinedRemoteFS{
		SimRemoteFS:     sim.NewSimRemoteFS(clk),
		lstatCounts:     make(map[string]int),
		packetChunkSize: 8 << 10,
	}
}

func (s *spyPipelinedRemoteFS) Lstat(ctx context.Context, p pathalg.RemotePath) (ports.RemoteFileStat, error) {
	s.mu.Lock()
	s.lstatCounts[p.String()]++
	hook := s.onLstat
	s.mu.Unlock()
	if hook != nil {
		if st, handled, err := hook(ctx, p); handled {
			return st, err
		}
	}
	return s.SimRemoteFS.Lstat(ctx, p)
}

func (s *spyPipelinedRemoteFS) RenameAtomic(ctx context.Context, oldPath, newPath pathalg.RemotePath, spec ports.RemoteRenameSpec) error {
	s.mu.Lock()
	hook := s.onBeforeRename
	s.mu.Unlock()
	if hook != nil {
		if err := hook(ctx, oldPath, newPath); err != nil {
			return err
		}
	}
	return s.SimRemoteFS.RenameAtomic(ctx, oldPath, newPath, spec)
}

func (s *spyPipelinedRemoteFS) waitBeforeDataIO(ctx context.Context) error {
	s.mu.Lock()
	hook := s.onBeforeDataIO
	s.mu.Unlock()
	if hook != nil {
		return hook(ctx)
	}
	return nil
}

func (s *spyPipelinedRemoteFS) ReadChunk(ctx context.Context, p pathalg.RemotePath, offset int64, dst io.Writer, length int64) (int64, error) {
	if err := s.waitBeforeDataIO(ctx); err != nil {
		return 0, err
	}
	return s.SimRemoteFS.ReadChunk(ctx, p, offset, dst, length)
}

func (s *spyPipelinedRemoteFS) StreamUploadRange(
	ctx context.Context, p pathalg.RemotePath, startOffset int64,
	//xops:borrowed
	r io.Reader, length int64, opts ports.StreamTransferOptions,
) error {
	if err := s.waitBeforeDataIO(ctx); err != nil {
		return err
	}
	s.mu.Lock()
	s.uploadCalls = append(s.uploadCalls, uploadPipeCall{
		path: p, offset: startOffset, length: length,
		maxInFlight: opts.MaxInFlight, exclusiveCreate: opts.ExclusiveCreate,
	})
	pkt := max(s.packetChunkSize, int64(1))
	s.mu.Unlock()
	if opts.ExclusiveCreate {
		if _, err := s.SimRemoteFS.Lstat(ctx, p); err == nil {
			return ports.ErrAlreadyExists
		} else if !errors.Is(err, ports.ErrNotFound) {
			return err
		}
	}
	if length == 0 {
		return s.WriteChunk(ctx, p, startOffset, bytes.NewReader(nil), 0)
	}
	buf := make([]byte, min(pkt, length))
	for off := int64(0); off < length; {
		step := min(int64(len(buf)), length-off)
		if _, err := io.ReadFull(r, buf[:step]); err != nil {
			return err
		}
		if err := s.WriteChunk(ctx, p, startOffset+off, bytes.NewReader(buf[:step]), step); err != nil {
			return err
		}
		off += step
		if opts.OnProgress != nil {
			opts.OnProgress(step)
		}
	}
	return nil
}

func (s *spyPipelinedRemoteFS) StreamDownloadRange(
	ctx context.Context, p pathalg.RemotePath, startOffset int64,
	//xops:borrowed
	dst io.Writer, length int64, opts ports.StreamTransferOptions,
) (int64, error) {
	if err := s.waitBeforeDataIO(ctx); err != nil {
		return 0, err
	}
	s.mu.Lock()
	s.downloadCalls = append(s.downloadCalls, downloadPipeCall{
		path: p, offset: startOffset, length: length, maxInFlight: opts.MaxInFlight,
	})
	pkt := max(s.packetChunkSize, int64(1))
	s.mu.Unlock()
	var total int64
	for total < length {
		var buf bytes.Buffer
		got, err := s.ReadChunk(ctx, p, startOffset+total, &buf, min(pkt, length-total))
		if got > 0 {
			if _, wErr := dst.Write(buf.Bytes()); wErr != nil {
				return total, wErr
			}
			total += got
			if opts.OnProgress != nil {
				opts.OnProgress(got)
			}
		}
		if err != nil {
			return total, err
		}
	}
	return total, nil
}

func (s *spyPipelinedRemoteFS) lstatCount(raw string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lstatCounts[raw]
}

func (s *spyPipelinedRemoteFS) resetLstatCounts() {
	s.mu.Lock()
	defer s.mu.Unlock()
	clear(s.lstatCounts)
}

type spyStreamingScopedFS struct {
	inner             *sim.SimScopedRootFS
	stagedWriterCalls atomic.Int64
	stagedReadCounts  sync.Map // map[string]*atomic.Int64
	lastStageOffset   atomic.Int64
}

func newSpyStreamingScopedFS(clk *sim.SimClock) *spyStreamingScopedFS {
	return &spyStreamingScopedFS{inner: sim.NewSimScopedRootFS(clk)}
}

func (s *spyStreamingScopedFS) EnsureRoot(dir pathalg.LocalDir, perm fs.FileMode) error {
	return s.inner.EnsureRoot(dir, perm)
}

//xops:syncclosure
//xops:borrowed
func (s *spyStreamingScopedFS) WithRoot(dir pathalg.LocalDir, fn func(root ports.RootHandle) error) error {
	return fn(&spyStreamingRootHandle{parent: s, dir: dir})
}

func (s *spyStreamingScopedFS) readCount(dest string) int64 {
	v, ok := s.stagedReadCounts.Load(dest)
	if !ok {
		return 0
	}
	return v.(*atomic.Int64).Load()
}

type spyStreamingRootHandle struct {
	parent *spyStreamingScopedFS
	dir    pathalg.LocalDir
}

var (
	_ ports.RootHandle            = (*spyStreamingRootHandle)(nil)
	_ ports.StreamingStagedWriter = (*spyStreamingRootHandle)(nil)
)

func (h *spyStreamingRootHandle) ReadAllBounded(dest pathalg.LocalRootedDest, limits ports.ReadLimits) (out []byte, err error) {
	err = h.parent.inner.WithRoot(h.dir, func(root ports.RootHandle) error {
		var rErr error
		out, rErr = root.ReadAllBounded(dest, limits)
		return rErr
	})
	return out, err
}

//xops:syncclosure
//xops:borrowed
func (h *spyStreamingRootHandle) WithReadRegular(dest pathalg.LocalRootedDest, limits ports.ReadLimits, fn func(r ports.BoundedReadHandle, size int64) error) error {
	key := dest.String()
	v, _ := h.parent.stagedReadCounts.LoadOrStore(key, &atomic.Int64{})
	v.(*atomic.Int64).Add(1)
	return h.parent.inner.WithRoot(h.dir, func(root ports.RootHandle) error {
		return root.WithReadRegular(dest, limits, func(r ports.BoundedReadHandle, size int64) error {
			return fn(r, size)
		})
	})
}

//xops:syncclosure
//xops:borrowed
func (h *spyStreamingRootHandle) CreateExclusive(dest pathalg.LocalRootedDest, perm fs.FileMode, fn func(w io.Writer) error) error {
	return h.parent.inner.WithRoot(h.dir, func(root ports.RootHandle) error {
		return root.CreateExclusive(dest, perm, func(w io.Writer) error { return fn(w) })
	})
}

//xops:syncclosure
//xops:borrowed
func (h *spyStreamingRootHandle) AtomicReplace(dest pathalg.LocalRootedDest, perm fs.FileMode, fn func(w io.Writer) error) error {
	return h.parent.inner.WithRoot(h.dir, func(root ports.RootHandle) error {
		return root.AtomicReplace(dest, perm, func(w io.Writer) error { return fn(w) })
	})
}

func (h *spyStreamingRootHandle) WriteChunk(dest pathalg.LocalRootedDest, offset int64, r io.Reader, length int64, perm fs.FileMode) (n int64, err error) {
	err = h.parent.inner.WithRoot(h.dir, func(root ports.RootHandle) error {
		var wErr error
		n, wErr = root.WriteChunk(dest, offset, r, length, perm)
		return wErr
	})
	return n, err
}

func (h *spyStreamingRootHandle) Rename(oldDest, newDest pathalg.LocalRootedDest) error {
	return h.parent.inner.WithRoot(h.dir, func(root ports.RootHandle) error { return root.Rename(oldDest, newDest) })
}

//xops:syncclosure
//xops:borrowed
func (h *spyStreamingRootHandle) WithLockedFile(ctx context.Context, dest pathalg.LocalRootedDest, mode ports.LockMode, create bool, perm fs.FileMode, fn func(f ports.LockedFile) error) error {
	return h.parent.inner.WithRoot(h.dir, func(root ports.RootHandle) error {
		return root.WithLockedFile(ctx, dest, mode, create, perm, func(f ports.LockedFile) error { return fn(f) })
	})
}

//xops:syncclosure
//xops:borrowed
func (h *spyStreamingRootHandle) TryWithLockedFile(dest pathalg.LocalRootedDest, mode ports.LockMode, create bool, perm fs.FileMode, fn func(f ports.LockedFile) error) (ok bool, err error) {
	err = h.parent.inner.WithRoot(h.dir, func(root ports.RootHandle) error {
		var lErr error
		ok, lErr = root.TryWithLockedFile(dest, mode, create, perm, func(f ports.LockedFile) error { return fn(f) })
		return lErr
	})
	return ok, err
}

func (h *spyStreamingRootHandle) AppendLine(dest pathalg.LocalRootedDest, perm fs.FileMode, line []byte) error {
	return h.parent.inner.WithRoot(h.dir, func(root ports.RootHandle) error { return root.AppendLine(dest, perm, line) })
}

func (h *spyStreamingRootHandle) Stat(dest pathalg.LocalRootedDest) (info ports.LocalFileInfo, err error) {
	err = h.parent.inner.WithRoot(h.dir, func(root ports.RootHandle) error {
		var sErr error
		info, sErr = root.Stat(dest)
		return sErr
	})
	return info, err
}

func (h *spyStreamingRootHandle) Lstat(dest pathalg.LocalRootedDest) (info ports.LocalFileInfo, err error) {
	err = h.parent.inner.WithRoot(h.dir, func(root ports.RootHandle) error {
		var sErr error
		info, sErr = root.Lstat(dest)
		return sErr
	})
	return info, err
}

func (h *spyStreamingRootHandle) ReadDir(dir algebraic.Option[pathalg.LocalRootedDest]) (ents []ports.LocalDirEntry, err error) {
	err = h.parent.inner.WithRoot(h.dir, func(root ports.RootHandle) error {
		var rErr error
		ents, rErr = root.ReadDir(dir)
		return rErr
	})
	return ents, err
}

func (h *spyStreamingRootHandle) MkdirAll(dir pathalg.LocalRootedDest, perm fs.FileMode) error {
	return h.parent.inner.WithRoot(h.dir, func(root ports.RootHandle) error { return root.MkdirAll(dir, perm) })
}

func (h *spyStreamingRootHandle) CreateSymlink(link pathalg.LocalRootedDest, target string) error {
	return h.parent.inner.WithRoot(h.dir, func(root ports.RootHandle) error { return root.CreateSymlink(link, target) })
}

func (h *spyStreamingRootHandle) Chtimes(dest pathalg.LocalRootedDest, atime, mtime time.Time) error {
	return h.parent.inner.WithRoot(h.dir, func(root ports.RootHandle) error { return root.Chtimes(dest, atime, mtime) })
}

func (h *spyStreamingRootHandle) Remove(dest pathalg.LocalRootedDest) error {
	return h.parent.inner.WithRoot(h.dir, func(root ports.RootHandle) error { return root.Remove(dest) })
}

//xops:syncclosure
//xops:borrowed
func (h *spyStreamingRootHandle) WithStagedFileWriter(dest pathalg.LocalRootedDest, offset int64, perm fs.FileMode, fn func(w io.Writer) error) error {
	h.parent.stagedWriterCalls.Add(1)
	h.parent.lastStageOffset.Store(offset)
	if offset == 0 {
		if _, err := h.WriteChunk(dest, 0, bytes.NewReader(nil), 0, perm); err != nil {
			return err
		}
	}
	curOff := offset
	w := &rootChunkAdapterWriter{h: h, dest: dest, perm: perm, offset: &curOff}
	return fn(w)
}

type rootChunkAdapterWriter struct {
	h      *spyStreamingRootHandle
	dest   pathalg.LocalRootedDest
	perm   fs.FileMode
	offset *int64
}

func (w *rootChunkAdapterWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	n, err := w.h.WriteChunk(w.dest, *w.offset, bytes.NewReader(p), int64(len(p)), w.perm)
	*w.offset += n
	return int(n), err
}

func mustTreeRemote(t *testing.T, raw string) pathalg.RemotePath {
	t.Helper()
	p, err := pathalg.ParseRemotePath(raw)
	if err != nil {
		t.Fatalf("ParseRemotePath(%q): %v", raw, err)
	}
	return p
}

func mustTreeLocalDir(t *testing.T, raw string) pathalg.LocalDir {
	t.Helper()
	d, err := pathalg.ParseLocalDir(raw)
	if err != nil {
		t.Fatalf("ParseLocalDir(%q): %v", raw, err)
	}
	return d
}

func mustTreeLocalDest(t *testing.T, raw string) pathalg.LocalRootedDest {
	t.Helper()
	d, err := pathalg.ParseLocalRootedDest(raw)
	if err != nil {
		t.Fatalf("ParseLocalRootedDest(%q): %v", raw, err)
	}
	return d
}

func makeTreeBytes(n int, seed byte) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = byte((i*37 + int(seed)*13 + 7) & 0xff)
	}
	return out
}

func newTreeEmitterAndStream(t *testing.T, clk *sim.SimClock) (*xfrcore.Emitter, *events.OperationStream, security.OperationID) {
	t.Helper()
	tid, err := security.ParseTraceID("trace-xfrtree-test")
	if err != nil {
		t.Fatalf("ParseTraceID: %v", err)
	}
	opID, err := security.ParseOperationID("0123456789abcdef")
	if err != nil {
		t.Fatalf("ParseOperationID: %v", err)
	}
	stream, err := events.NewOperationStream(events.OperationStreamConfig{
		TraceID: tid, OperationID: opID, OperationBuffer: 512,
	})
	if err != nil {
		t.Fatalf("NewOperationStream: %v", err)
	}
	em := xfrcore.NewEmitter(stream, clk, tid, opID, security.CapabilityTransfer, "node-a")
	return em, stream, opID
}

func runWithTreeProgress(
	t *testing.T,
	ctx context.Context,
	clk *sim.SimClock,
	rfs *spyPipelinedRemoteFS,
	op func(context.Context, *xfrcore.Emitter, security.OperationID) error,
) ([]*events.TransferProgressEvent, error) {
	t.Helper()
	em, stream, opID := newTreeEmitterAndStream(t, clk)
	firstZeroCh := make(chan struct{})
	var firstZeroOnce sync.Once
	if rfs != nil {
		rfs.mu.Lock()
		prevHook := rfs.onBeforeDataIO
		rfs.onBeforeDataIO = func(ioCtx context.Context) error {
			select {
			case <-firstZeroCh:
				return nil
			case <-ioCtx.Done():
				return ioCtx.Err()
			}
		}
		rfs.mu.Unlock()
		defer func() {
			rfs.mu.Lock()
			rfs.onBeforeDataIO = prevHook
			rfs.mu.Unlock()
		}()
	}
	var out []*events.TransferProgressEvent
	err := conc.RunWait(ctx, func(wCtx context.Context, n *conc.Nursery) error {
		if gErr := n.Go(func(c context.Context) error {
			for {
				ev, ok, nErr := stream.Next(c)
				if nErr != nil || !ok {
					return nErr
				}
				if tp, isTP := ev.(*events.TransferProgressEvent); isTP {
					out = append(out, tp)
					if tp.BytesTransferred() == 0 {
						firstZeroOnce.Do(func() { close(firstZeroCh) })
					}
				}
			}
		}); gErr != nil {
			stream.Close()
			return gErr
		}
		defer stream.Close()
		return op(wCtx, em, opID)
	})
	return out, err
}

func TestDownloadFileIntoRoot_PipelinedInlineDigestSkipsHashAndFallback(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx := context.Background()
	clk := sim.NewSimClock(sim.DefaultBaseTime())
	rfs := newSpyPipelinedRemoteFS(clk)
	sfs := newSpyStreamingScopedFS(clk)
	localRoot := mustTreeLocalDir(t, "/work")
	if err := sfs.EnsureRoot(localRoot, 0o700); err != nil {
		t.Fatalf("EnsureRoot: %v", err)
	}

	payload := makeTreeBytes(20*1024+123, 3)
	wantDig := security.DigestBytes(payload)
	remoteSrc := mustTreeRemote(t, "/pub/app.bin")
	if err := rfs.MkdirAll(ctx, mustTreeRemote(t, "/pub"), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := rfs.WriteChunk(ctx, remoteSrc, 0, bytes.NewReader(payload), int64(len(payload))); err != nil {
		t.Fatalf("seed remote: %v", err)
	}
	st, err := rfs.Lstat(ctx, remoteSrc)
	if err != nil {
		t.Fatalf("Lstat: %v", err)
	}

	t.Run("fresh_inline_digest_skips_HashLocalStagedFile_and_matches_ExpectedDigest", func(t *testing.T) {
		assertFreshInlineDownload(t, ctx, clk, rfs, sfs, localRoot, remoteSrc, st, payload, wantDig)
	})
	t.Run("expected_digest_mismatch_deletes_stage_even_with_resume_true", func(t *testing.T) {
		assertExpectedDigestMismatchDeletesStage(t, ctx, rfs, sfs, localRoot, remoteSrc, st)
	})
	t.Run("resumed_download_hashes_staged_file_and_plain_rfs_falls_back", func(t *testing.T) {
		assertResumedAndFallbackDownload(t, ctx, clk, rfs, sfs, localRoot, remoteSrc, st, payload, wantDig)
	})
}

func assertFreshInlineDownload(
	t *testing.T, ctx context.Context, clk *sim.SimClock,
	rfs *spyPipelinedRemoteFS, sfs *spyStreamingScopedFS, localRoot pathalg.LocalDir,
	remoteSrc pathalg.RemotePath, st ports.RemoteFileStat, payload []byte, wantDig security.Digest,
) {
	t.Helper()
	stageDest := mustTreeLocalDest(t, ".stage-fresh.part")
	finalDest := mustTreeLocalDest(t, "fresh.bin")
	var gotDig security.Digest
	var gotBytes, gotResumed, gotChunks int64
	evs, runErr := runWithTreeProgress(t, ctx, clk, rfs, func(wCtx context.Context, wEm *xfrcore.Emitter, wOpID security.OperationID) error {
		return sfs.WithRoot(localRoot, func(root ports.RootHandle) error {
			var dErr error
			gotBytes, gotResumed, gotChunks, gotDig, _, dErr = DownloadFileIntoRoot(wCtx, rfs, root, wEm, SingleDownloadParams{
				RemoteSource: remoteSrc, RemoteStat: st, LocalDest: finalDest, StageDest: algebraic.Some(stageDest),
				ExpectedDigest: algebraic.Some(wantDig), ChunkSize: 4096, Concurrency: 8,
				TransferID: wOpID, StartedAt: clk.Now(), Entropy: sim.NewSeededRand(1),
			})
			return dErr
		})
	})
	if runErr != nil {
		t.Fatalf("DownloadFileIntoRoot(fresh): %v", runErr)
	}
	if gotBytes != int64(len(payload)) || gotResumed != 0 || gotChunks != 6 || !gotDig.Equal(wantDig) {
		t.Fatalf("unexpected fresh result: bytes=%d res=%d ch=%d dig=%s", gotBytes, gotResumed, gotChunks, gotDig)
	}
	if reads := sfs.readCount(stageDest.String()); reads != 0 {
		t.Fatalf("fresh pipelined download must skip HashLocalStagedFile: WithReadRegular(stage)=%d, want 0", reads)
	}
	if len(rfs.downloadCalls) == 0 || rfs.downloadCalls[len(rfs.downloadCalls)-1].maxInFlight != 32 {
		t.Fatalf("single-file concurrency=8 should scale MaxInFlight=32, got %+v", rfs.downloadCalls)
	}
	if len(evs) == 0 || evs[0].BytesTransferred() != 0 || evs[0].TotalBytes() != uint64(len(payload)) {
		t.Fatalf("expected immediate 0%% progress frame, got %d events (first=%+v)", len(evs), evs)
	}
}

func assertExpectedDigestMismatchDeletesStage(
	t *testing.T, ctx context.Context, rfs *spyPipelinedRemoteFS,
	sfs *spyStreamingScopedFS, localRoot pathalg.LocalDir, remoteSrc pathalg.RemotePath, st ports.RemoteFileStat,
) {
	t.Helper()
	badDig := security.DigestBytes([]byte("wrong"))
	for _, resume := range []bool{false, true} {
		stageDest := mustTreeLocalDest(t, fmt.Sprintf(".stage-bad-%v.part", resume))
		finalDest := mustTreeLocalDest(t, fmt.Sprintf("bad-%v.bin", resume))
		err := sfs.WithRoot(localRoot, func(root ports.RootHandle) error {
			_, _, _, _, _, dErr := DownloadFileIntoRoot(ctx, rfs, root, nil, SingleDownloadParams{
				RemoteSource: remoteSrc, RemoteStat: st, LocalDest: finalDest, StageDest: algebraic.Some(stageDest),
				Resume: resume, ExpectedDigest: algebraic.Some(badDig), ChunkSize: 4096, Concurrency: 4,
				Entropy: sim.NewSeededRand(2),
			})
			return dErr
		})
		if !errors.Is(err, xfrcore.ErrDigestMismatch) {
			t.Fatalf("resume=%v expected ErrDigestMismatch, got %v", resume, err)
		}
		assertLocalStageAndDestAbsent(t, sfs, localRoot, stageDest, finalDest, resume)
	}
}

func assertLocalStageAndDestAbsent(t *testing.T, sfs *spyStreamingScopedFS, localRoot pathalg.LocalDir, stageDest, finalDest pathalg.LocalRootedDest, resume bool) {
	t.Helper()
	_ = sfs.WithRoot(localRoot, func(root ports.RootHandle) error {
		if _, lErr := root.Lstat(stageDest); !errors.Is(lErr, ports.ErrNotFound) {
			t.Fatalf("resume=%v staged file MUST be deleted on ExpectedDigest mismatch, lstat=%v", resume, lErr)
		}
		if _, lErr := root.Lstat(finalDest); !errors.Is(lErr, ports.ErrNotFound) {
			t.Fatalf("resume=%v final dest must not exist on mismatch, lstat=%v", resume, lErr)
		}
		return nil
	})
}

func assertResumedAndFallbackDownload(
	t *testing.T, ctx context.Context, clk *sim.SimClock,
	rfs *spyPipelinedRemoteFS, sfs *spyStreamingScopedFS, localRoot pathalg.LocalDir,
	remoteSrc pathalg.RemotePath, st ports.RemoteFileStat, payload []byte, wantDig security.Digest,
) {
	t.Helper()
	stageDest := mustTreeLocalDest(t, ".stage-res.part")
	finalDest := mustTreeLocalDest(t, "res.bin")
	err := sfs.WithRoot(localRoot, func(root ports.RootHandle) error {
		if _, wErr := root.WriteChunk(stageDest, 0, bytes.NewReader(payload[:8192]), 8192, 0o600); wErr != nil {
			return wErr
		}
		b, res, ch, dig, _, dErr := DownloadFileIntoRoot(ctx, rfs, root, nil, SingleDownloadParams{
			RemoteSource: remoteSrc, RemoteStat: st, LocalDest: finalDest, StageDest: algebraic.Some(stageDest),
			Resume: true, ExpectedDigest: algebraic.Some(wantDig), ChunkSize: 4096, Concurrency: 4,
			Entropy: sim.NewSeededRand(3),
		})
		if dErr != nil {
			return dErr
		}
		if b != int64(len(payload)) || res != 8192 || ch != 4 || !dig.Equal(wantDig) {
			t.Fatalf("resumed download unexpected: b=%d res=%d ch=%d dig=%s", b, res, ch, dig)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("resumed download failed: %v", err)
	}
	if sfs.lastStageOffset.Load() != 8192 || sfs.readCount(stageDest.String()) != 1 {
		t.Fatalf("resumed download must seek=8192 and hash staged file once: off=%d reads=%d",
			sfs.lastStageOffset.Load(), sfs.readCount(stageDest.String()))
	}

	// Fallback when root does not implement StreamingStagedWriter cleanly uses StreamDownloadChunks + initial 0% frame.
	fbDest := mustTreeLocalDest(t, "fallback.bin")
	evs, fbErr := runWithTreeProgress(t, ctx, clk, rfs, func(wCtx context.Context, wEm *xfrcore.Emitter, wOpID security.OperationID) error {
		return sfs.inner.WithRoot(localRoot, func(root ports.RootHandle) error {
			_, _, _, dig, _, dErr := DownloadFileIntoRoot(wCtx, rfs, root, wEm, SingleDownloadParams{
				RemoteSource: remoteSrc, RemoteStat: st, LocalDest: fbDest,
				ExpectedDigest: algebraic.Some(wantDig), ChunkSize: 4096, Concurrency: 2,
				TransferID: wOpID, StartedAt: clk.Now(), Entropy: sim.NewSeededRand(4),
			})
			if dErr == nil && !dig.Equal(wantDig) {
				return errors.New("fallback digest mismatch")
			}
			return dErr
		})
	})
	if fbErr != nil {
		t.Fatalf("fallback download failed: %v", fbErr)
	}
	if len(evs) == 0 || evs[0].BytesTransferred() != 0 {
		t.Fatalf("fallback download must emit initial 0%% frame, got %d events", len(evs))
	}
}

func TestUploadAndDownloadDirTree_WorkerMaxInFlightAndInitialZeroProgress(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx := context.Background()
	clk := sim.NewSimClock(sim.DefaultBaseTime())
	rfs := newSpyPipelinedRemoteFS(clk)
	sfs := newSpyStreamingScopedFS(clk)
	localRoot := mustTreeLocalDir(t, "/work")
	if err := sfs.EnsureRoot(localRoot, 0o700); err != nil {
		t.Fatalf("EnsureRoot: %v", err)
	}

	var totalBytes uint64
	if err := sfs.WithRoot(localRoot, func(root ports.RootHandle) error {
		if err := root.MkdirAll(mustTreeLocalDest(t, "src/sub"), 0o755); err != nil {
			return err
		}
		for i := range 8 {
			rel := fmt.Sprintf("src/f%d.bin", i)
			if i >= 4 {
				rel = fmt.Sprintf("src/sub/f%d.bin", i)
			}
			data := makeTreeBytes(6000+i*100, byte(i+1))
			totalBytes += uint64(len(data))
			if _, err := root.WriteChunk(mustTreeLocalDest(t, rel), 0, bytes.NewReader(data), int64(len(data)), 0o644); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed local dir: %v", err)
	}

	plannedRoot := assertRecursiveUploadInFlightAndZeroProg(t, ctx, clk, rfs, sfs, localRoot, totalBytes)
	assertRecursiveDownloadInFlightAndZeroProg(t, ctx, clk, rfs, sfs, localRoot, plannedRoot, totalBytes)
}

func assertRecursiveUploadInFlightAndZeroProg(
	t *testing.T, ctx context.Context, clk *sim.SimClock,
	rfs *spyPipelinedRemoteFS, sfs *spyStreamingScopedFS, localRoot pathalg.LocalDir, totalBytes uint64,
) pathalg.RemotePath {
	t.Helper()
	dirParams := makeDirUploadParams(t, localRoot, "src", "/dst_dir", false, xfrcore.OverwriteForce)
	dirParams.StartedAt = clk.Now()
	planned, err := PlanScopedRecursiveUpload(ctx, sfs, rfs, dirParams)
	if err != nil {
		t.Fatalf("PlanScopedRecursiveUpload: %v", err)
	}
	var upSum UploadSummary
	upEvs, err := runWithTreeProgress(t, ctx, clk, rfs, func(wCtx context.Context, wEm *xfrcore.Emitter, wOpID security.OperationID) error {
		pRun := dirParams
		pRun.TransferID = wOpID
		var uErr error
		upSum, uErr = ExecuteUploadDirectoryTree(wCtx, sfs, rfs, wEm, planned.RootRemote, planned.Plan, pRun)
		return uErr
	})
	if err != nil || upSum.FilesUploaded != 8 {
		t.Fatalf("ExecuteUploadDirectoryTree: sum=%+v err=%v", upSum, err)
	}
	wantWorkerInFlight := xfrcore.DirWorkerMaxInFlight(4)
	if len(rfs.uploadCalls) != 8 {
		t.Fatalf("uploadCalls=%d, want 8", len(rfs.uploadCalls))
	}
	for _, c := range rfs.uploadCalls {
		if c.maxInFlight != wantWorkerInFlight || !c.exclusiveCreate {
			t.Fatalf("recursive upload worker call=%+v, want maxInFlight=%d exclusiveCreate=true", c, wantWorkerInFlight)
		}
	}
	assertInitialZeroDirFrame(t, "recursive upload", upEvs, totalBytes, 8)
	return planned.RootRemote
}

func assertRecursiveDownloadInFlightAndZeroProg(
	t *testing.T, ctx context.Context, clk *sim.SimClock,
	rfs *spyPipelinedRemoteFS, sfs *spyStreamingScopedFS, localRoot pathalg.LocalDir,
	remoteRoot pathalg.RemotePath, totalBytes uint64,
) {
	t.Helper()
	rootStat, err := rfs.Lstat(ctx, remoteRoot)
	if err != nil {
		t.Fatalf("Lstat remote root: %v", err)
	}
	var dlSum DownloadSummary
	dlEvs, err := runWithTreeProgress(t, ctx, clk, rfs, func(wCtx context.Context, wEm *xfrcore.Emitter, wOpID security.OperationID) error {
		var dErr error
		dlSum, dErr = DownloadDirectoryTree(wCtx, sfs, rfs, wEm, rootStat, DirDownloadParams{
			RemoteSource: remoteRoot, LocalRoot: localRoot, LocalDest: mustTreeLocalDest(t, "dl_dir"),
			OverwritePolicy: xfrcore.OverwriteForce, SymlinkPolicy: pathalg.SymlinkReject,
			ChunkSize: 4096, Concurrency: 4, MaxFiles: 64, MaxBytes: 1 << 20,
			TransferID: wOpID, StartedAt: clk.Now(), LocalFlavor: pathalg.LocalPathFlavorPOSIX,
			Entropy: sim.NewSeededRand(7),
		})
		return dErr
	})
	if err != nil || dlSum.FilesDownloaded != 8 {
		t.Fatalf("DownloadDirectoryTree: sum=%+v err=%v", dlSum, err)
	}
	wantWorkerInFlight := xfrcore.DirWorkerMaxInFlight(4)
	if len(rfs.downloadCalls) != 8 {
		t.Fatalf("downloadCalls=%d, want 8", len(rfs.downloadCalls))
	}
	for _, c := range rfs.downloadCalls {
		if c.maxInFlight != wantWorkerInFlight {
			t.Fatalf("recursive download worker call=%+v, want maxInFlight=%d", c, wantWorkerInFlight)
		}
	}
	assertInitialZeroDirFrame(t, "recursive download", dlEvs, totalBytes, 8)
}

func assertInitialZeroDirFrame(t *testing.T, label string, evs []*events.TransferProgressEvent, totalBytes uint64, filesTotal uint32) {
	t.Helper()
	if len(evs) == 0 || evs[0].BytesTransferred() != 0 || evs[0].TotalBytes() != totalBytes ||
		evs[0].FilesCompleted() != 0 || evs[0].FilesTotal() != filesTotal || evs[0].FilePath() == "" {
		t.Fatalf("%s must emit immediate 0%% dir frame, got first=%+v (len=%d)", label, evs, len(evs))
	}
}

func TestRecursiveUpload_LstatReductionFreshRootAndConcurrentPrecheck(t *testing.T) {
	defer goleak.VerifyNone(t)
	t.Run("fresh_root_skips_per_entry_lstat_and_rename_catches_race", testFreshRootSkipsPrecheckAndRenameRace)
	t.Run("root_lstat_error_and_dangling_symlink_fail_closed", testRootLstatErrorAndDanglingSymlinkFailClosed)
	t.Run("existing_root_concurrent_precheck_deterministic_error_and_prompt_order", testExistingRootConcurrentPrecheck)
	t.Run("strict_paths_fresh_root_still_verifies_authorization", testStrictPathsFreshRootAuthorizesAll)
}

func seedLocalUploadTreeFixture(t *testing.T, sfs *spyStreamingScopedFS, localRoot pathalg.LocalDir, prefix string, fileCount int) {
	t.Helper()
	if err := sfs.WithRoot(localRoot, func(root ports.RootHandle) error {
		if err := root.MkdirAll(mustTreeLocalDest(t, prefix+"/d1/d2"), 0o755); err != nil {
			return err
		}
		for i := range fileCount {
			var rel string
			switch i % 3 {
			case 1:
				rel = fmt.Sprintf("%s/d1/f%02d.txt", prefix, i)
			case 2:
				rel = fmt.Sprintf("%s/d1/d2/f%02d.txt", prefix, i)
			default:
				rel = fmt.Sprintf("%s/f%02d.txt", prefix, i)
			}
			data := fmt.Appendf(nil, "payload-%02d", i)
			if _, err := root.WriteChunk(mustTreeLocalDest(t, rel), 0, bytes.NewReader(data), int64(len(data)), 0o644); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seedLocalUploadTreeFixture: %v", err)
	}
}

func makeDirUploadParams(t *testing.T, localRoot pathalg.LocalDir, localPrefix, remoteDest string, noClobber bool, ovPol xfrcore.OverwritePolicy) DirUploadParams {
	t.Helper()
	rs, _ := ports.NewRemoteRenameSpec(ports.RemoteRenameSpecInput{NoClobber: noClobber})
	return DirUploadParams{
		ScopedRoot: localRoot, ScopedPath: mustTreeLocalDest(t, localPrefix), SourceBase: localPrefix,
		RemoteDest: mustTreeRemote(t, remoteDest), NoClobber: noClobber, OverwritePolicy: ovPol,
		SymlinkPolicy: pathalg.SymlinkReject, Perm: 0o644, ChunkSize: 4096, Concurrency: 4,
		MaxFiles: 128, MaxBytes: 1 << 20, RenameSpec: rs, LocalFlavor: pathalg.LocalPathFlavorPOSIX,
		BuildStagePath: func(finalDest pathalg.RemotePath, _ bool) (pathalg.RemotePath, error) {
			b, _ := finalDest.Base()
			nm, nErr := pathalg.ParseRemoteName(".xops-stage-" + b.String() + ".part")
			if nErr != nil {
				return algebraic.Zero[pathalg.RemotePath](), nErr
			}
			return finalDest.Dir().Join(nm)
		},
	}
}

func testFreshRootSkipsPrecheckAndRenameRace(t *testing.T) {
	ctx := context.Background()
	clk := sim.NewSimClock(sim.DefaultBaseTime())
	rfs := newSpyPipelinedRemoteFS(clk)
	sfs := newSpyStreamingScopedFS(clk)
	localRoot := mustTreeLocalDir(t, "/work")
	_ = sfs.EnsureRoot(localRoot, 0o700)
	seedLocalUploadTreeFixture(t, sfs, localRoot, "tree", 12)

	p := makeDirUploadParams(t, localRoot, "tree", "/fresh_dst", false, xfrcore.OverwriteForce)
	planned, err := PlanScopedRecursiveUpload(ctx, sfs, rfs, p)
	if err != nil {
		t.Fatalf("PlanScopedRecursiveUpload: %v", err)
	}
	rfs.resetLstatCounts()

	sum, err := ExecuteUploadDirectoryTree(ctx, sfs, rfs, nil, planned.RootRemote, planned.Plan, p)
	if err != nil || sum.FilesUploaded != 12 || sum.DirsCreated != 3 {
		t.Fatalf("fresh ExecuteUploadDirectoryTree: sum=%+v err=%v", sum, err)
	}
	if got := rfs.lstatCount("/fresh_dst"); got != 1 {
		t.Fatalf("fresh root Lstat count = %d, want 1", got)
	}
	for _, d := range planned.Plan.Dirs[1:] {
		if got := rfs.lstatCount(d.Remote.String()); got != 0 {
			t.Fatalf("fresh subdir %s must not be Lstat'd, got %d", d.Remote, got)
		}
	}
	for _, f := range planned.Plan.Files {
		if got := rfs.lstatCount(f.Remote.String()); got != 0 {
			t.Fatalf("fresh subfile %s must not be Lstat'd in precheck/worker, got %d", f.Remote, got)
		}
	}

	// Concurrent external file creation under fresh root with NoClobber is caught fail-closed by RenameAtomic.
	pNC := makeDirUploadParams(t, localRoot, "tree", "/fresh_race", true, xfrcore.OverwriteNoClobber)
	plannedNC, err := PlanScopedRecursiveUpload(ctx, sfs, rfs, pNC)
	if err != nil {
		t.Fatalf("PlanScopedRecursiveUpload(race): %v", err)
	}
	raceTarget := mustTreeRemote(t, "/fresh_race/f00.txt")
	var injected atomic.Bool
	rfs.mu.Lock()
	rfs.onBeforeRename = func(rCtx context.Context, _, newPath pathalg.RemotePath) error {
		if newPath.Equal(raceTarget) && injected.CompareAndSwap(false, true) {
			return rfs.WriteChunk(rCtx, raceTarget, 0, bytes.NewReader([]byte("raced")), 5)
		}
		return nil
	}
	rfs.mu.Unlock()
	if _, err := ExecuteUploadDirectoryTree(ctx, sfs, rfs, nil, plannedNC.RootRemote, plannedNC.Plan, pNC); !errors.Is(err, ports.ErrAlreadyExists) {
		t.Fatalf("concurrent external creation under NoClobber must fail closed with ErrAlreadyExists, got %v", err)
	}
}

func testRootLstatErrorAndDanglingSymlinkFailClosed(t *testing.T) {
	ctx := context.Background()
	clk := sim.NewSimClock(sim.DefaultBaseTime())
	rfs := newSpyPipelinedRemoteFS(clk)
	sfs := newSpyStreamingScopedFS(clk)
	localRoot := mustTreeLocalDir(t, "/work")
	_ = sfs.EnsureRoot(localRoot, 0o700)
	seedLocalUploadTreeFixture(t, sfs, localRoot, "tree", 3)

	p := makeDirUploadParams(t, localRoot, "tree", "/denied_dst", false, xfrcore.OverwriteForce)
	planned, err := PlanScopedRecursiveUpload(ctx, sfs, rfs, p)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	rfs.mu.Lock()
	rfs.onLstat = func(_ context.Context, path pathalg.RemotePath) (ports.RemoteFileStat, bool, error) {
		if path.String() == "/denied_dst" {
			return algebraic.Zero[ports.RemoteFileStat](), true, ports.ErrPermissionDenied
		}
		return algebraic.Zero[ports.RemoteFileStat](), false, nil
	}
	rfs.mu.Unlock()
	if _, err := ExecuteUploadDirectoryTree(ctx, sfs, rfs, nil, planned.RootRemote, planned.Plan, p); !errors.Is(err, ports.ErrPermissionDenied) {
		t.Fatalf("root Lstat ErrPermissionDenied must fail closed, got %v", err)
	}
	if len(rfs.uploadCalls) != 0 {
		t.Fatalf("expected 0 uploads after root Lstat failure, got %d", len(rfs.uploadCalls))
	}

	// Dangling symlink at rootRemote must NOT be treated as fresh.
	rfs.mu.Lock()
	rfs.onLstat = nil
	rfs.mu.Unlock()
	danglingRoot := mustTreeRemote(t, "/dangling_root")
	if err := rfs.PutSymlink(danglingRoot, "/does/not/exist"); err != nil {
		t.Fatalf("PutSymlink: %v", err)
	}
	danglingPlan := &xfrcore.RecursiveUploadPlan{
		Dirs: []xfrcore.PlannedUploadDir{{Remote: danglingRoot, Perm: 0o755}},
		Files: []xfrcore.PlannedUploadFile{{
			PlannedUploadDir: xfrcore.PlannedUploadDir{Remote: mustTreeRemote(t, "/dangling_root/f00.txt"), Perm: 0o644},
			Local:            mustTreeLocalDest(t, "tree/f00.txt"),
			Size:             10,
		}},
	}
	if _, err := ExecuteUploadDirectoryTree(ctx, sfs, rfs, nil, danglingRoot, danglingPlan, p); !errors.Is(err, ports.ErrAlreadyExists) {
		t.Fatalf("dangling symlink rootRemote must fail closed with ErrAlreadyExists, got %v", err)
	}
	if len(rfs.uploadCalls) != 0 {
		t.Fatalf("expected 0 uploads for dangling symlink root, got %d", len(rfs.uploadCalls))
	}
}

func testExistingRootConcurrentPrecheck(t *testing.T) {
	ctx := context.Background()
	clk := sim.NewSimClock(sim.DefaultBaseTime())
	rfs := newSpyPipelinedRemoteFS(clk)
	sfs := newSpyStreamingScopedFS(clk)
	localRoot := mustTreeLocalDir(t, "/work")
	_ = sfs.EnsureRoot(localRoot, 0o700)
	seedLocalUploadTreeFixture(t, sfs, localRoot, "tree", 8)

	// Seed existing remote tree with all 8 files so every file triggers OverwritePrompt.
	if err := rfs.MkdirAll(ctx, mustTreeRemote(t, "/exist_dst/d1/d2"), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	p := makeDirUploadParams(t, localRoot, "tree", "/exist_dst", false, xfrcore.OverwriteAsk)
	planned, err := PlanScopedRecursiveUpload(ctx, sfs, rfs, p)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	wantOrder := make([]string, len(planned.Plan.Files))
	for i, f := range planned.Plan.Files {
		wantOrder[i] = f.Remote.String()
		if err := rfs.WriteChunk(ctx, f.Remote, 0, bytes.NewReader([]byte("old")), 3); err != nil {
			t.Fatalf("seed %s: %v", f.Remote, err)
		}
	}

	// Barrier verifies concurrent Lstat probing (peak >= 2).
	peakLstat := installConcurrentLstatBarrier(rfs, map[string]struct{}{
		"/exist_dst": {}, "/exist_dst/d1": {}, "/exist_dst/d1/d2": {},
	})
	rfs.resetLstatCounts()

	var prompted []string
	p.OverwritePrompt = func(_ context.Context, target string, _ bool) (xfrcore.OverwriteDecision, error) {
		prompted = append(prompted, target)
		return xfrcore.OverwriteDecisionOverwrite, nil
	}
	sum, err := ExecuteUploadDirectoryTree(ctx, sfs, rfs, nil, planned.RootRemote, planned.Plan, p)
	if err != nil || sum.FilesUploaded != 8 {
		t.Fatalf("existing-root ExecuteUploadDirectoryTree: sum=%+v err=%v", sum, err)
	}
	if peakLstat.Load() < 2 {
		t.Fatalf("expected concurrent Lstat precheck (peak >= 2), got peak=%d", peakLstat.Load())
	}
	if !slices.Equal(prompted, wantOrder) {
		t.Fatalf("OverwritePrompt order not deterministic:\ngot:  %v\nwant: %v", prompted, wantOrder)
	}
	for _, d := range planned.Plan.Dirs {
		if got := rfs.lstatCount(d.Remote.String()); got != 1 {
			t.Fatalf("dir %s must be Lstat'd exactly once across precheck+createDirs, got %d", d.Remote, got)
		}
	}
	assertDeterministicSmallestIndexError(t, ctx, sfs, rfs, planned, p, wantOrder)
}

func installConcurrentLstatBarrier(rfs *spyPipelinedRemoteFS, skipPaths map[string]struct{}) *atomic.Int64 {
	var activeLstat, peakLstat atomic.Int64
	barrierCh := make(chan struct{})
	var barrierOnce sync.Once
	rfs.mu.Lock()
	rfs.onLstat = func(_ context.Context, path pathalg.RemotePath) (ports.RemoteFileStat, bool, error) {
		if _, skip := skipPaths[path.String()]; !skip {
			cur := activeLstat.Add(1)
			defer activeLstat.Add(-1)
			for prev := peakLstat.Load(); cur > prev; prev = peakLstat.Load() {
				if peakLstat.CompareAndSwap(prev, cur) {
					break
				}
			}
			if cur >= 2 {
				barrierOnce.Do(func() { close(barrierCh) })
			} else {
				<-barrierCh
			}
		}
		return algebraic.Zero[ports.RemoteFileStat](), false, nil
	}
	rfs.mu.Unlock()
	return &peakLstat
}

func assertDeterministicSmallestIndexError(
	t *testing.T, ctx context.Context, sfs *spyStreamingScopedFS, rfs *spyPipelinedRemoteFS,
	planned PlanRecursiveUploadOutcome, p DirUploadParams, wantOrder []string,
) {
	t.Helper()
	errIdx1 := errors.New("err-index-1")
	errIdx4 := errors.New("err-index-4")
	idx4Done := make(chan struct{})
	var idx4Once sync.Once
	rfs.mu.Lock()
	rfs.onLstat = func(_ context.Context, path pathalg.RemotePath) (ports.RemoteFileStat, bool, error) {
		switch path.String() {
		case wantOrder[1]:
			<-idx4Done
			return algebraic.Zero[ports.RemoteFileStat](), true, errIdx1
		case wantOrder[4]:
			idx4Once.Do(func() { close(idx4Done) })
			return algebraic.Zero[ports.RemoteFileStat](), true, errIdx4
		default:
			return algebraic.Zero[ports.RemoteFileStat](), false, nil
		}
	}
	rfs.mu.Unlock()
	if _, err := ExecuteUploadDirectoryTree(ctx, sfs, rfs, nil, planned.RootRemote, planned.Plan, p); !errors.Is(err, errIdx1) {
		t.Fatalf("expected deterministic smallest-index error (errIdx1), got %v", err)
	}
}

func testStrictPathsFreshRootAuthorizesAll(t *testing.T) {
	ctx := context.Background()
	clk := sim.NewSimClock(sim.DefaultBaseTime())
	rfs := newSpyPipelinedRemoteFS(clk)
	sfs := newSpyStreamingScopedFS(clk)
	localRoot := mustTreeLocalDir(t, "/work")
	_ = sfs.EnsureRoot(localRoot, 0o700)
	seedLocalUploadTreeFixture(t, sfs, localRoot, "tree", 2)

	// Binding only authorizes "/other_allowed/**", NOT "/strict_fresh".
	binding, err := security.NewOperationBinding(security.OperationBindingSpec{
		Capability:     security.CapabilityTransfer,
		Tool:           "scp",
		Action:         "upload",
		NodeID:         "n1",
		RecursivePaths: []string{"/other_allowed"},
	})
	if err != nil {
		t.Fatalf("NewOperationBinding: %v", err)
	}
	p := makeDirUploadParams(t, localRoot, "tree", "/strict_fresh", false, xfrcore.OverwriteForce)
	p.StrictPaths = true
	p.Binding = binding

	pl := &xfrcore.RecursiveUploadPlan{
		Dirs: []xfrcore.PlannedUploadDir{{Remote: mustTreeRemote(t, "/strict_fresh"), Perm: 0o755}},
		Files: []xfrcore.PlannedUploadFile{{
			PlannedUploadDir: xfrcore.PlannedUploadDir{Remote: mustTreeRemote(t, "/strict_fresh/f00.txt"), Perm: 0o644},
			Local:            mustTreeLocalDest(t, "tree/f00.txt"),
			Size:             10,
		}},
	}
	if _, err := ExecuteUploadDirectoryTree(ctx, sfs, rfs, nil, mustTreeRemote(t, "/strict_fresh"), pl, p); !errors.Is(err, gate.ErrScopeEscalated) {
		t.Fatalf("StrictPaths on fresh root must fail closed with ErrScopeEscalated, got %v", err)
	}
	if _, lErr := rfs.SimRemoteFS.Lstat(ctx, mustTreeRemote(t, "/strict_fresh")); !errors.Is(lErr, ports.ErrNotFound) {
		t.Fatalf("unauthorized StrictPaths upload must not create root dir, lstat=%v", lErr)
	}
}
