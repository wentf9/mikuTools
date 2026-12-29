package xfrcore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"hash"
	"io"
	"io/fs"
	"sync"
	"time"

	"github.com/wentf9/xops-cli/core/conc"
	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/domain/fsm"
	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	"github.com/wentf9/xops-cli/core/domain/security"
	"github.com/wentf9/xops-cli/core/ports"
)

const (
	DefaultPipelineTotalInFlight = 64
	DefaultPipelineConcurrency   = 4
	MaxPipelineInFlight          = 64

	streamProgressMinInterval = 40 * time.Millisecond
	streamProgressMinBytes    = 256 << 10
	resumeVerifyMaxBufBytes   = 256 << 10
)

// DirWorkerMaxInFlight divides the total SFTP in-flight budget across concurrent directory file workers.
func DirWorkerMaxInFlight(workers int) int {
	if workers <= 1 {
		return 0
	}
	return max(1, min(DefaultPipelineTotalInFlight/workers, MaxPipelineInFlight))
}

func resolveStreamMaxInFlight(override, concurrency int, isDir bool) int {
	if override > 0 {
		return min(override, MaxPipelineInFlight)
	}
	if !isDir && concurrency > DefaultPipelineConcurrency {
		if concurrency >= MaxPipelineInFlight/4 {
			return MaxPipelineInFlight
		}
		return (16 * concurrency) / DefaultPipelineConcurrency
	}
	return 0
}

func logicalChunkCount(transferredBytes, chunkSize int64) int64 {
	if transferredBytes <= 0 || chunkSize <= 0 {
		return 0
	}
	return (transferredBytes-1)/chunkSize + 1
}

type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

// ProgressCommitter releases held-back final progress byte(s) and emits the terminal
// 100% progress event after durable commit (Flush+Sync+Close+Rename/RenameAtomic) succeeds.
// Calling Commit on a zero value or more than once is a no-op.
type ProgressCommitter struct {
	reporter *streamProgressReporter
}

// Commit emits the final committed progress update (including any held-back bytes for DirProgress).
// Callers must invoke Commit ONLY after durable commit succeeds.
func (c ProgressCommitter) Commit(ctx context.Context) {
	if c.reporter != nil {
		c.reporter.flushFinal(ctx)
	}
}

func finishOrDeferProgress(ctx context.Context, prog *streamProgressReporter, committer *ProgressCommitter) {
	if committer != nil {
		*committer = ProgressCommitter{reporter: prog}
		return
	}
	prog.flushFinal(ctx)
}

type streamProgressReporter struct {
	mu             sync.Mutex
	emitter        *Emitter
	dirProg        *DirProgress
	transferID     security.OperationID
	direction      fsm.TransferDirection
	filePath       string
	totalBytes     int64
	chunkSize      int64
	startedAt      time.Time
	stage          string
	throttle       bool
	reportedBytes  int64
	pendingBytes   int64
	pendingWire    int64
	wireBytes      int64
	explicitChunks int64
	reportedChunks int64
	lastEmitAt     time.Time
	emittedInit    bool
	finalized      bool
}

func newStreamProgressReporter(
	emitter *Emitter,
	dirProg *DirProgress,
	transferID security.OperationID,
	direction fsm.TransferDirection,
	filePath string,
	totalBytes, chunkSize int64,
	startedAt time.Time,
	stage string,
	throttle bool,
) *streamProgressReporter {
	return &streamProgressReporter{
		emitter:    emitter,
		dirProg:    dirProg,
		transferID: transferID,
		direction:  direction,
		filePath:   filePath,
		totalBytes: totalBytes,
		chunkSize:  chunkSize,
		startedAt:  startedAt,
		stage:      stage,
		throttle:   throttle,
	}
}

func (p *streamProgressReporter) nowLocked() time.Time {
	if p.emitter != nil {
		return p.emitter.Now()
	}
	return time.Time{}
}

func (p *streamProgressReporter) emitInitial(ctx context.Context, initialDone int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.emittedInit || p.finalized {
		return
	}
	if initialDone < 0 {
		initialDone = 0
	}
	if p.totalBytes > 0 {
		initialDone = min(initialDone, p.totalBytes)
	} else {
		initialDone = 0
	}
	emitDone := initialDone
	var heldBack int64
	if p.totalBytes > 0 && emitDone >= p.totalBytes {
		emitDone = p.totalBytes - 1
		heldBack = p.totalBytes - emitDone
	}
	p.emittedInit = true
	p.reportedBytes = emitDone
	p.pendingBytes = heldBack
	p.pendingWire = 0
	p.lastEmitAt = p.nowLocked()
	if p.dirProg != nil {
		p.dirProg.AddBytes(ctx, p.emitter, p.transferID, p.direction, p.filePath, emitDone, uint64(emitDone), uint64(max(p.totalBytes, 0)), 0, p.startedAt, p.stage)
		return
	}
	p.emitter.EmitProgressWithDelta(ctx, p.transferID, p.direction, uint64(emitDone), uint64(max(p.totalBytes, 0)), 0, 0, p.startedAt, p.stage)
}

func (p *streamProgressReporter) reportVerifiedResume(ctx context.Context, verifiedDelta int64) {
	if verifiedDelta <= 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.finalized || p.totalBytes <= 0 {
		return
	}
	rem := max(p.totalBytes-(p.reportedBytes+p.pendingBytes), 0)
	verifiedDelta = min(verifiedDelta, rem)
	if verifiedDelta <= 0 {
		return
	}
	p.pendingBytes += verifiedDelta
	p.maybeFlushLocked(ctx, false)
}

func (p *streamProgressReporter) addWireBytes(ctx context.Context, delta int64) {
	if delta <= 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.finalized || p.totalBytes <= 0 {
		return
	}
	rem := max(p.totalBytes-(p.reportedBytes+p.pendingBytes), 0)
	delta = min(delta, rem)
	if delta <= 0 {
		return
	}
	p.pendingBytes += delta
	p.pendingWire += delta
	p.wireBytes += delta
	p.maybeFlushLocked(ctx, false)
}

func (p *streamProgressReporter) addChunkBytes(ctx context.Context, delta, chunks int64) {
	if delta <= 0 && chunks <= 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.finalized || p.totalBytes <= 0 {
		return
	}
	if chunks > 0 {
		p.explicitChunks += chunks
	}
	rem := max(p.totalBytes-(p.reportedBytes+p.pendingBytes), 0)
	delta = min(max(delta, 0), rem)
	if delta > 0 {
		p.pendingBytes += delta
		p.pendingWire += delta
		p.wireBytes += delta
	}
	p.maybeFlushLocked(ctx, false)
}

func (p *streamProgressReporter) flushFinal(ctx context.Context) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.finalized {
		return
	}
	p.finalized = true
	curDone := p.reportedBytes + p.pendingBytes
	if p.totalBytes > curDone {
		missing := p.totalBytes - curDone
		p.pendingBytes += missing
		p.pendingWire += missing
		p.wireBytes += missing
	}
	if p.totalBytes == 0 {
		if p.dirProg == nil || !p.emittedInit {
			p.maybeFlushLocked(ctx, true)
		}
		return
	}
	if p.pendingBytes > 0 || !p.emittedInit || p.reportedBytes < p.totalBytes {
		p.maybeFlushLocked(ctx, true)
	}
}

func (p *streamProgressReporter) logicalChunks() int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return logicalChunkCount(p.wireBytes, p.chunkSize)
}

func (p *streamProgressReporter) maybeFlushLocked(ctx context.Context, force bool) {
	maxFlush := p.pendingBytes
	if !force && p.totalBytes > 0 {
		capDone := p.totalBytes - 1
		if p.reportedBytes >= capDone {
			return
		}
		maxFlush = min(p.pendingBytes, capDone-p.reportedBytes)
		if maxFlush <= 0 {
			return
		}
	}
	now := p.nowLocked()
	if !force && p.throttle {
		reachedCap := p.totalBytes > 0 && p.reportedBytes+p.pendingBytes >= p.totalBytes
		timeReady := p.lastEmitAt.IsZero() || (!now.IsZero() && now.Sub(p.lastEmitAt) >= streamProgressMinInterval)
		bytesReady := p.pendingBytes >= streamProgressMinBytes
		if !reachedCap && !timeReady && !bytesReady {
			return
		}
	}
	flushBytes := maxFlush
	nonWire := p.pendingBytes - p.pendingWire
	flushWire := max(flushBytes-nonWire, 0)
	p.reportedBytes += flushBytes
	p.pendingBytes -= flushBytes
	p.pendingWire -= flushWire
	p.emittedInit = true

	targetChunks := p.explicitChunks
	if p.throttle {
		targetChunks = logicalChunkCount(p.wireBytes, p.chunkSize)
	}
	deltaChunks := max(targetChunks-p.reportedChunks, 0)
	p.reportedChunks += deltaChunks
	p.lastEmitAt = now
	if p.dirProg != nil {
		p.dirProg.AddBytes(ctx, p.emitter, p.transferID, p.direction, p.filePath, flushBytes, uint64(p.reportedBytes), uint64(max(p.totalBytes, 0)), deltaChunks, p.startedAt, p.stage)
		return
	}
	p.emitter.EmitProgressWithDelta(ctx, p.transferID, p.direction, uint64(p.reportedBytes), uint64(max(p.totalBytes, 0)), uint64(p.reportedChunks), uint64(flushWire), p.startedAt, p.stage)
}

// TryStreamUploadPipelined runs the single-handle pipelined upload fast path when rfs
// implements ports.PipelinedRemoteFS; otherwise it returns handled=false for chunked fallback.
func TryStreamUploadPipelined(
	ctx context.Context,
	rfs ports.RemoteFSPort,
	emitter *Emitter,
	//xops:borrowed
	r ports.BoundedReadHandle,
	size, resumeOffset int64,
	p UploadChunkParams,
) (security.Digest, int64, int64, bool, error) {
	prfs, ok := rfs.(ports.PipelinedRemoteFS)
	if !ok || prfs == nil {
		return algebraic.Zero[security.Digest](), 0, 0, false, nil
	}
	if err := validatePipelinedUploadArgs(ctx, r, size, resumeOffset, p); err != nil {
		return algebraic.Zero[security.Digest](), 0, 0, true, err
	}
	if resumeOffset > size {
		resumeOffset = size
	}
	maxInFlight := resolveStreamMaxInFlight(p.MaxInFlight, p.Concurrency, p.DirProgress != nil)
	exclusiveCreate := p.ExclusiveCreate && !p.Resume && resumeOffset == 0
	prog := newStreamProgressReporter(emitter, p.DirProgress, p.TransferID, fsm.TransferDirectionUpload, p.FilePath, size, p.ChunkSize, p.StartedAt, "uploading", true)
	if size == 0 {
		return uploadZeroBytePipelined(ctx, rfs, prfs, prog, p.StagePath, maxInFlight, exclusiveCreate, p.Committer)
	}
	prog.emitInitial(ctx, 0)
	hasher := sha256.New()
	var verifiedOffset int64
	if resumeOffset > 0 {
		var vErr error
		verifiedOffset, hasher, vErr = verifyUploadResumePrefix(
			ctx, prfs, p.StagePath, r, resumeOffset, p.ChunkSize, maxInFlight, hasher,
			func(chunkBytes int64) { prog.reportVerifiedResume(ctx, chunkBytes) },
		)
		if vErr != nil {
			return algebraic.Zero[security.Digest](), verifiedOffset, 0, true, vErr
		}
		if verifiedOffset == size {
			finishOrDeferProgress(ctx, prog, p.Committer)
			return DigestFromHash(hasher), verifiedOffset, 0, true, nil
		}
	}
	rem := size - verifiedOffset
	var rawSrc io.Reader
	if verifiedOffset == 0 {
		rawSrc = io.LimitReader(r, size)
	} else {
		rawSrc = io.NewSectionReader(r, verifiedOffset, rem)
	}
	cntHash := &countingWriter{w: hasher}
	tee := io.TeeReader(rawSrc, cntHash)
	uploadErr := prfs.StreamUploadRange(ctx, p.StagePath, verifiedOffset, tee, rem, ports.StreamTransferOptions{
		MaxInFlight:     maxInFlight,
		ExclusiveCreate: exclusiveCreate,
		OnProgress:      func(delta int64) { prog.addWireBytes(ctx, delta) },
	})
	if uploadErr != nil {
		return algebraic.Zero[security.Digest](), verifiedOffset, prog.logicalChunks(), true, uploadErr
	}
	if cntHash.n != rem {
		return algebraic.Zero[security.Digest](), verifiedOffset, prog.logicalChunks(), true, domi18n.EF(
			io.ErrUnexpectedEOF,
			domi18n.KeyCommonMismatch,
			domi18n.Str("field", "upload_stream_bytes"),
			domi18n.Int64("expected", rem),
			domi18n.Int64("actual", cntHash.n),
		)
	}
	finishOrDeferProgress(ctx, prog, p.Committer)
	return DigestFromHash(hasher), verifiedOffset, logicalChunkCount(rem, p.ChunkSize), true, nil
}

func validatePipelinedUploadArgs(
	ctx context.Context,
	//xops:borrowed
	r ports.BoundedReadHandle,
	size, resumeOffset int64,
	p UploadChunkParams,
) error {
	if ctx == nil {
		return ErrNilContext
	}
	if p.ChunkSize <= 0 || p.Concurrency <= 0 {
		return domi18n.EF(ErrInvalidRequest, domi18n.KeyCommonFieldPositive, domi18n.Str("field", "ChunkSize/Concurrency"))
	}
	if size < 0 || resumeOffset < 0 {
		return domi18n.EF(ErrInvalidRequest, domi18n.KeyCommonFieldValueInvalid, domi18n.Str("field", "size/resumeOffset"))
	}
	if size > 0 && r == nil {
		return domi18n.EF(ErrInvalidRequest, domi18n.KeyCommonFieldRequired, domi18n.Str("field", "reader"))
	}
	return nil
}

func uploadZeroBytePipelined(
	ctx context.Context,
	rfs ports.RemoteFSPort,
	prfs ports.PipelinedRemoteFS,
	prog *streamProgressReporter,
	stagePath pathalg.RemotePath,
	maxInFlight int,
	exclusiveCreate bool,
	committer *ProgressCommitter,
) (security.Digest, int64, int64, bool, error) {
	prog.emitInitial(ctx, 0)
	if !exclusiveCreate {
		_ = rfs.Remove(ctx, stagePath)
	}
	err := prfs.StreamUploadRange(ctx, stagePath, 0, bytes.NewReader(nil), 0, ports.StreamTransferOptions{
		MaxInFlight:     maxInFlight,
		ExclusiveCreate: exclusiveCreate,
	})
	if err != nil {
		return algebraic.Zero[security.Digest](), 0, 0, true, err
	}
	finishOrDeferProgress(ctx, prog, committer)
	return security.DigestBytes(nil), 0, 0, true, nil
}

// verifyUploadResumePrefix compares the remote stage prefix [0, resumeOffset) against local r
// chunk-by-chunk over a single pipelined read stream. On mid-prefix mismatch it closes the local
// pipe reader without canceling ctx so healthy SFTP sessions remain alive, and rolls back the
// SHA-256 state to the last fully matched chunk boundary.
//
//xops:syncclosure
func verifyUploadResumePrefix(
	ctx context.Context,
	prfs ports.PipelinedRemoteFS,
	stagePath pathalg.RemotePath,
	//xops:borrowed
	r ports.BoundedReadHandle,
	resumeOffset, chunkSize int64,
	maxInFlight int,
	hasher hash.Hash,
	onVerifiedChunk func(chunkBytes int64),
) (int64, hash.Hash, error) {
	pr, pw := io.Pipe()
	var verifiedOffset int64
	curHash := hasher
	runErr := conc.RunWait(ctx, func(wCtx context.Context, n *conc.Nursery) error {
		if err := n.Go(func(c context.Context) error {
			var dErr error
			defer func() {
				_ = pw.CloseWithError(dErr)
			}()
			_, dErr = prfs.StreamDownloadRange(c, stagePath, 0, pw, resumeOffset, ports.StreamTransferOptions{
				MaxInFlight: maxInFlight,
			})
			return nil
		}); err != nil {
			_ = pw.Close()
			return err
		}
		defer func() {
			_ = pr.Close()
		}()
		var localErr error
		verifiedOffset, curHash, localErr = compareResumePrefixStream(wCtx, pr, r, resumeOffset, chunkSize, curHash, onVerifiedChunk)
		return localErr
	})
	if runErr != nil {
		return verifiedOffset, curHash, runErr
	}
	return verifiedOffset, curHash, nil
}

//xops:syncclosure
func compareResumePrefixStream(
	ctx context.Context,
	remoteStream io.Reader,
	//xops:borrowed
	r ports.BoundedReadHandle,
	resumeOffset, chunkSize int64,
	hasher hash.Hash,
	onVerifiedChunk func(chunkBytes int64),
) (int64, hash.Hash, error) {
	bufCap := min(chunkSize, int64(resumeVerifyMaxBufBytes))
	localBuf := make([]byte, bufCap)
	remoteBuf := make([]byte, bufCap)
	var verifiedOffset int64
	for chunkOff := int64(0); chunkOff < resumeOffset; {
		if err := ctx.Err(); err != nil {
			return verifiedOffset, hasher, err
		}
		chunkLen := min(chunkSize, resumeOffset-chunkOff)
		snap := cloneHashOrNil(hasher)
		matched, localErr := compareOneResumeChunk(ctx, remoteStream, r, chunkOff, chunkLen, localBuf, remoteBuf, hasher)
		if localErr != nil {
			restored, rErr := restoreVerifiedHash(snap, r, verifiedOffset)
			if rErr == nil {
				hasher = restored
			}
			return verifiedOffset, hasher, localErr
		}
		if !matched {
			restored, rErr := restoreVerifiedHash(snap, r, verifiedOffset)
			if rErr != nil {
				return verifiedOffset, hasher, rErr
			}
			return verifiedOffset, restored, nil
		}
		verifiedOffset = chunkOff + chunkLen
		chunkOff += chunkLen
		if onVerifiedChunk != nil {
			onVerifiedChunk(chunkLen)
		}
	}
	return verifiedOffset, hasher, nil
}

func compareOneResumeChunk(
	ctx context.Context,
	remoteStream io.Reader,
	//xops:borrowed
	r ports.BoundedReadHandle,
	chunkOff, chunkLen int64,
	localBuf, remoteBuf []byte,
	hasher hash.Hash,
) (matched bool, localErr error) {
	bufCap := int64(len(localBuf))
	for sub := int64(0); sub < chunkLen; {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		step := min(bufCap, chunkLen-sub)
		if err := readAtFull(r, localBuf[:step], chunkOff+sub); err != nil {
			return false, err
		}
		if _, err := io.ReadFull(remoteStream, remoteBuf[:step]); err != nil {
			if ctx.Err() != nil {
				return false, ctx.Err()
			}
			return false, nil
		}
		if !bytes.Equal(localBuf[:step], remoteBuf[:step]) {
			return false, nil
		}
		_, _ = hasher.Write(localBuf[:step])
		sub += step
	}
	return true, nil
}

func cloneHashOrNil(h hash.Hash) hash.Hash {
	if c, ok := h.(hash.Cloner); ok {
		if cloned, err := c.Clone(); err == nil {
			return cloned
		}
	}
	return nil
}

func restoreVerifiedHash(
	snap hash.Hash,
	//xops:borrowed
	r ports.BoundedReadHandle,
	verifiedOffset int64,
) (hash.Hash, error) {
	if snap != nil {
		return snap, nil
	}
	rebuilt := sha256.New()
	if verifiedOffset <= 0 {
		return rebuilt, nil
	}
	n, err := io.Copy(rebuilt, io.NewSectionReader(r, 0, verifiedOffset))
	if err != nil {
		return nil, err
	}
	if n != verifiedOffset {
		return nil, io.ErrUnexpectedEOF
	}
	return rebuilt, nil
}

func readAtFull(
	//xops:borrowed
	r ports.BoundedReadHandle,
	buf []byte,
	off int64,
) error {
	var total int
	for total < len(buf) {
		n, err := r.ReadAt(buf[total:], off+int64(total))
		total += n
		if total == len(buf) {
			if err != nil && !errors.Is(err, io.EOF) {
				return err
			}
			return nil
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return io.ErrUnexpectedEOF
			}
			return err
		}
		if n == 0 {
			return io.ErrUnexpectedEOF
		}
	}
	return nil
}

// TryStreamDownloadPipelined runs the single-handle pipelined download fast path when both rfs
// implements ports.PipelinedRemoteFS and root implements ports.StreamingStagedWriter. For fresh
// downloads (resumeOffset == 0) it computes SHA-256 inline and returns hasInlineDigest=true; for
// resumed downloads (resumeOffset > 0) it returns hasInlineDigest=false so callers hash the full
// staged file via HashLocalStagedFile.
func TryStreamDownloadPipelined(
	ctx context.Context,
	rfs ports.RemoteFSPort,
	//xops:borrowed
	root ports.RootHandle,
	emitter *Emitter,
	stageDest pathalg.LocalRootedDest,
	fileSize, resumeOffset int64,
	p DownloadChunkParams,
) (chunksN int64, dig security.Digest, hasInlineDigest, handled bool, err error) {
	prfs, okR := rfs.(ports.PipelinedRemoteFS)
	sw, okW := root.(ports.StreamingStagedWriter)
	if !okR || prfs == nil || !okW || sw == nil {
		return 0, algebraic.Zero[security.Digest](), false, false, nil
	}
	if err = validatePipelinedDownloadArgs(ctx, fileSize, resumeOffset, p); err != nil {
		return 0, algebraic.Zero[security.Digest](), false, true, err
	}
	stagePerm := SanitizeLocalDownloadPerm(p.RemotePerm)
	prog := newStreamProgressReporter(emitter, p.DirProgress, p.TransferID, fsm.TransferDirectionDownload, p.FilePath, fileSize, p.ChunkSize, p.StartedAt, "downloading", true)
	if fileSize <= resumeOffset {
		return finishZeroRemainingDownload(ctx, root, sw, prog, stageDest, fileSize, stagePerm, p.Committer)
	}
	prog.emitInitial(ctx, resumeOffset)
	want := fileSize - resumeOffset
	maxInFlight := resolveStreamMaxInFlight(p.MaxInFlight, p.Concurrency, p.DirProgress != nil)
	var hasher hash.Hash
	var cntHash *countingWriter
	if resumeOffset == 0 {
		hasher = sha256.New()
		cntHash = &countingWriter{w: hasher}
	}
	wErr := sw.WithStagedFileWriter(stageDest, resumeOffset, stagePerm, func(w io.Writer) error {
		dst := w
		if cntHash != nil {
			dst = io.MultiWriter(w, cntHash)
		}
		got, dErr := prfs.StreamDownloadRange(ctx, p.RemoteSource, resumeOffset, dst, want, ports.StreamTransferOptions{
			MaxInFlight: maxInFlight,
			OnProgress:  func(delta int64) { prog.addWireBytes(ctx, delta) },
		})
		return verifyStreamDownloadCount(got, want, cntHash, dErr)
	})
	if wErr != nil {
		return 0, algebraic.Zero[security.Digest](), false, true, wErr
	}
	finishOrDeferProgress(ctx, prog, p.Committer)
	chunksN = logicalChunkCount(want, p.ChunkSize)
	if hasher != nil {
		return chunksN, DigestFromHash(hasher), true, true, nil
	}
	return chunksN, algebraic.Zero[security.Digest](), false, true, nil
}

func validatePipelinedDownloadArgs(ctx context.Context, fileSize, resumeOffset int64, p DownloadChunkParams) error {
	if ctx == nil {
		return ErrNilContext
	}
	if p.ChunkSize <= 0 || p.Concurrency <= 0 {
		return domi18n.EF(ErrInvalidRequest, domi18n.KeyCommonFieldPositive, domi18n.Str("field", "ChunkSize/Concurrency"))
	}
	if fileSize < 0 || resumeOffset < 0 {
		return domi18n.EF(ErrInvalidRequest, domi18n.KeyCommonFieldValueInvalid, domi18n.Str("field", "fileSize/resumeOffset"))
	}
	return nil
}

func finishZeroRemainingDownload(
	ctx context.Context,
	//xops:borrowed
	root ports.RootHandle,
	//xops:borrowed
	sw ports.StreamingStagedWriter,
	prog *streamProgressReporter,
	stageDest pathalg.LocalRootedDest,
	fileSize int64,
	stagePerm fs.FileMode,
	committer *ProgressCommitter,
) (int64, security.Digest, bool, bool, error) {
	if fileSize == 0 {
		prog.emitInitial(ctx, 0)
		_ = root.Remove(stageDest)
		if err := sw.WithStagedFileWriter(stageDest, 0, stagePerm, func(io.Writer) error { return nil }); err != nil {
			return 0, algebraic.Zero[security.Digest](), false, true, err
		}
		finishOrDeferProgress(ctx, prog, committer)
		return 0, security.DigestBytes(nil), true, true, nil
	}
	prog.emitInitial(ctx, fileSize)
	finishOrDeferProgress(ctx, prog, committer)
	return 0, algebraic.Zero[security.Digest](), false, true, nil
}

func verifyStreamDownloadCount(got, want int64, cntHash *countingWriter, dErr error) error {
	if dErr != nil && !errors.Is(dErr, io.EOF) {
		return dErr
	}
	if got > want {
		return domi18n.EF(
			ports.ErrCorruptData,
			domi18n.KeyCommonMismatch,
			domi18n.Str("field", "remote_chunk_bytes"),
			domi18n.Int64("expected", want),
			domi18n.Int64("actual", got),
		)
	}
	if got < want {
		return domi18n.EF(
			io.ErrUnexpectedEOF,
			domi18n.KeyCommonMismatch,
			domi18n.Str("field", "remote_chunk_bytes"),
			domi18n.Int64("expected", want),
			domi18n.Int64("actual", got),
		)
	}
	if cntHash != nil && cntHash.n != want {
		return domi18n.EF(
			io.ErrUnexpectedEOF,
			domi18n.KeyCommonMismatch,
			domi18n.Str("field", "remote_chunk_bytes"),
			domi18n.Int64("expected", want),
			domi18n.Int64("actual", cntHash.n),
		)
	}
	return nil
}
