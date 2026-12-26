package zmodem

import (
	"bytes"
	"cmp"
	"context"
	"io"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/wentf9/xops-cli/core/conc"
	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/domain/fsm"
	"github.com/wentf9/xops-cli/core/domain/security"
	domzmodem "github.com/wentf9/xops-cli/core/domain/zmodem"
	"github.com/wentf9/xops-cli/core/events"
	"github.com/wentf9/xops-cli/core/internal/usecase/internal/opstream"
	"github.com/wentf9/xops-cli/core/internal/usecase/zmodem/internal/zproto"
	"github.com/wentf9/xops-cli/core/ports"
)

const (
	pipeReadBufBytes        = 8192
	maxCapturedStderrBytes  = 8192
	stderrTruncatedSuffix   = "... [truncated]"
	remoteWaitGraceDuration = 2 * time.Second
)

var _ ports.ContextReader = (*pipeContextReader)(nil)

type pipeChunk struct {
	data []byte
	err  error
}

// pipeContextReader adapts a blocking io.Reader (such as an SSH StdoutPipe)
// into a preemptive ports.ContextReader backed by a single structured pump
// goroutine so zproto timeouts and cancellation return promptly without
// spawning per-read goroutines or dropping bytes.
type pipeContextReader struct {
	src       io.Reader
	chunks    chan pipeChunk
	drainCh   chan struct{}
	drainOnce sync.Once
	stopCh    chan struct{}
	stopOnce  sync.Once
	rem       []byte
	termErr   error
}

func (r *pipeContextReader) startDrain() {
	r.drainOnce.Do(func() { close(r.drainCh) })
}

func (r *pipeContextReader) stop() {
	r.stopOnce.Do(func() { close(r.stopCh) })
}

func (r *pipeContextReader) pump() {
	defer close(r.chunks)
	var buf [pipeReadBufBytes]byte
	draining := false
	for {
		n, err := r.src.Read(buf[:])
		if n > 0 && !draining {
			select {
			case <-r.drainCh:
				draining = true
			default:
			}
		}
		if n > 0 && !draining {
			cp := make([]byte, n)
			copy(cp, buf[:n])
			select {
			case r.chunks <- pipeChunk{data: cp}:
			case <-r.drainCh:
				draining = true
			case <-r.stopCh:
				return
			}
		}
		if err != nil {
			if !draining {
				select {
				case r.chunks <- pipeChunk{err: err}:
				case <-r.drainCh:
				case <-r.stopCh:
				}
			}
			return
		}
	}
}

func (r *pipeContextReader) Read(p []byte) (int, error) {
	return r.ReadContext(context.Background(), p)
}

func (r *pipeContextReader) ReadContext(ctx context.Context, p []byte) (int, error) {
	if ctx == nil {
		return 0, ports.ErrNilContext
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if len(p) == 0 {
		return 0, nil
	}
	if len(r.rem) > 0 {
		n := copy(p, r.rem)
		r.rem = r.rem[n:]
		return n, nil
	}
	if r.termErr != nil {
		return 0, r.termErr
	}
	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	case ch, ok := <-r.chunks:
		if !ok {
			r.termErr = io.EOF
			return 0, io.EOF
		}
		if len(ch.data) > 0 {
			n := copy(p, ch.data)
			r.rem = ch.data[n:]
			if ch.err != nil {
				r.termErr = ch.err
			}
			return n, nil
		}
		r.termErr = cmp.Or(ch.err, io.EOF)
		return 0, r.termErr
	}
}

// withPipeContextReader runs fn with a preemptive ports.ContextReader over src
// and a drain callback that switches the reader pump into discard mode so any
// post-protocol trailing stdout never back-pressures the remote process while
// waiting for it to exit. When src does not already implement ports.ContextReader,
// a single scoped reader goroutine pumps src and onAbort is invoked on exit to
// unblock any pending src.Read so zero goroutines can leak.
//
//xops:syncclosure
func withPipeContextReader(
	ctx context.Context,
	src io.Reader,
	onAbort func(),
	fn func(r ports.ContextReader, drain func()) error,
) error {
	if cr, ok := src.(ports.ContextReader); ok {
		return fn(cr, func() {})
	}
	p := &pipeContextReader{
		src:     src,
		chunks:  make(chan pipeChunk, 1),
		drainCh: make(chan struct{}),
		stopCh:  make(chan struct{}),
	}
	var fnErr error
	scopeErr := conc.RunScoped(ctx, func(_ context.Context, n *conc.Nursery) error {
		if err := n.Go(func(context.Context) error {
			p.pump()
			return nil
		}); err != nil {
			return err
		}
		defer func() {
			p.stop()
			if onAbort != nil {
				onAbort()
			}
		}()
		fnErr = fn(p, p.startDrain)
		return nil
	})
	return cmp.Or(fnErr, scopeErr)
}

// boundedStderrBuffer captures remote stderr up to limit bytes while discarding
// excess output so remote commands can never stall on a full stderr pipe.
type boundedStderrBuffer struct {
	mu        sync.Mutex
	limit     int
	buf       bytes.Buffer
	truncated bool
}

func newBoundedStderrBuffer(limit int) *boundedStderrBuffer {
	if limit <= 0 {
		limit = maxCapturedStderrBytes
	}
	return &boundedStderrBuffer{limit: limit}
}

func (b *boundedStderrBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if rem := b.limit - b.buf.Len(); rem > 0 {
		take := min(len(p), rem)
		_, _ = b.buf.Write(p[:take])
		if take < len(p) {
			b.truncated = true
		}
	} else if len(p) > 0 {
		b.truncated = true
	}
	return len(p), nil
}

func (b *boundedStderrBuffer) Text() string {
	b.mu.Lock()
	raw := b.buf.String()
	trunc := b.truncated
	b.mu.Unlock()
	cleaned := strings.TrimSpace(security.StripTerminalEscapes(raw, security.TerminalStripOptions{
		MaxBytes: b.limit,
	}))
	if cleaned == "" {
		return ""
	}
	if trunc {
		return cleaned + " " + stderrTruncatedSuffix
	}
	return cleaned
}

// progressTracker translates zproto per-file progress callbacks into both
// ProgressFunc callbacks and OperationStream TransferProgressEvent emissions.
type progressTracker struct {
	mu             sync.Mutex
	ctx            context.Context
	clk            ports.Clock
	emitter        *opstream.Emitter
	transferID     security.OperationID
	dir            domzmodem.Direction
	fsmDir         fsm.TransferDirection
	stage          string
	startedAt      time.Time
	onProgress     ProgressFunc
	totalBytes     uint64
	filesTotal     uint32
	filesDone      uint32
	completedBytes uint64
	lastFileIdx    int
	lastMarkedIdx  int
	lastFileBytes  uint64
	chunks         uint64
}

func newProgressTracker(
	ctx context.Context,
	clk ports.Clock,
	emitter *opstream.Emitter,
	transferID security.OperationID,
	dir domzmodem.Direction,
	totalBytes uint64,
	filesTotal uint32,
	onProgress ProgressFunc,
) *progressTracker {
	fsmDir := fsm.TransferDirectionDownload
	stage := "receiving"
	if dir == domzmodem.DirectionSend {
		fsmDir = fsm.TransferDirectionUpload
		stage = "sending"
	}
	now := time.Now().UTC().Round(0)
	if clk != nil {
		now = clk.Now().UTC().Round(0)
	}
	return &progressTracker{
		ctx:           ctx,
		clk:           clk,
		emitter:       emitter,
		transferID:    transferID,
		dir:           dir,
		fsmDir:        fsmDir,
		stage:         stage,
		startedAt:     now,
		onProgress:    onProgress,
		totalBytes:    totalBytes,
		filesTotal:    filesTotal,
		lastFileIdx:   -1,
		lastMarkedIdx: -1,
	}
}

func (p *progressTracker) ObserveOffer(meta zproto.FileMeta) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if meta.FilesRemaining > 0 {
		estFiles := p.filesDone + meta.FilesRemaining
		if estFiles > p.filesTotal {
			p.filesTotal = estFiles
		}
	}
	if meta.BytesRemaining > 0 {
		estBytes := p.completedBytes + meta.BytesRemaining
		if estBytes > p.totalBytes {
			p.totalBytes = estBytes
		}
	}
}

func (p *progressTracker) MarkFileDone(totalOffset int64) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.filesDone++
	if totalOffset > 0 {
		p.completedBytes += uint64(totalOffset)
	}
	if p.lastFileIdx > p.lastMarkedIdx {
		p.lastMarkedIdx = p.lastFileIdx
	} else {
		p.lastMarkedIdx++
	}
	p.lastFileBytes = 0
}

func (p *progressTracker) OnProtoProgress(ev zproto.ProgressEvent) {
	if p == nil {
		return
	}
	p.mu.Lock()
	snap, chunks := p.advanceLocked(ev)
	cb := p.onProgress
	p.mu.Unlock()

	if cb != nil {
		cb(snap)
	}
	p.emitStreamEvent(snap, chunks)
}

func (p *progressTracker) advanceLocked(ev zproto.ProgressEvent) (ProgressSnapshot, uint64) {
	if ev.FileIndex != p.lastFileIdx {
		// On send, zproto does not invoke MarkFileDone between files, so fold the
		// previous file's transferred bytes when advancing to a new file index.
		if p.lastFileIdx >= 0 && p.lastFileIdx > p.lastMarkedIdx {
			p.completedBytes += p.lastFileBytes
			p.filesDone++
			p.lastMarkedIdx = p.lastFileIdx
		}
		p.lastFileIdx = ev.FileIndex
		p.lastFileBytes = 0
	}
	fileBytes := uint64(max(ev.Bytes, 0))
	if fileBytes > p.lastFileBytes {
		p.lastFileBytes = fileBytes
	}
	p.chunks++
	chunks := p.chunks
	batchBytes := p.completedBytes + fileBytes
	totalBytes := p.totalBytes
	if totalBytes == 0 && ev.TotalBytes > 0 {
		totalBytes = p.completedBytes + uint64(ev.TotalBytes)
	}
	if totalBytes > 0 && batchBytes > totalBytes {
		totalBytes = batchBytes
	}
	filesTotal := p.filesTotal
	if filesTotal > 0 && p.filesDone > filesTotal {
		filesTotal = p.filesDone
	}
	elapsed := p.elapsedLocked()
	rate := computeRateBytesPerSec(batchBytes, elapsed)
	return ProgressSnapshot{
		Direction:        p.dir,
		FileIndex:        ev.FileIndex,
		FileName:         domzmodem.DisplaySafeName(ev.FileName),
		BytesTransferred: batchBytes,
		FileBytes:        fileBytes,
		FileTotalBytes:   ev.TotalBytes,
		ResumedFrom:      uint64(max(ev.ResumedFrom, 0)),
		TotalBytes:       totalBytes,
		FilesCompleted:   p.filesDone,
		FilesTotal:       filesTotal,
		Elapsed:          algebraic.FromStdDuration(elapsed),
		RateBytesPerSec:  rate,
		Stage:            p.stage,
	}, chunks
}

func (p *progressTracker) elapsedLocked() time.Duration {
	if p.clk != nil {
		return max(p.clk.Since(p.startedAt), 0)
	}
	return max(time.Since(p.startedAt), 0)
}

func (p *progressTracker) emitStreamEvent(snap ProgressSnapshot, chunks uint64) {
	if p.emitter == nil || !p.transferID.IsValid() || !p.fsmDir.IsValid() {
		return
	}
	fileTotal := uint64(0)
	if snap.FileTotalBytes > 0 {
		fileTotal = uint64(snap.FileTotalBytes)
	}
	fileDone := snap.FileBytes
	if fileTotal > 0 && fileDone > fileTotal {
		fileDone = fileTotal
	}
	bytesDone := snap.BytesTransferred
	if snap.TotalBytes > 0 && bytesDone > snap.TotalBytes {
		bytesDone = snap.TotalBytes
	}
	filesDone := snap.FilesCompleted
	if snap.FilesTotal > 0 && filesDone > snap.FilesTotal {
		filesDone = snap.FilesTotal
	}
	p.emitter.Emit(p.ctx, func(m events.EventMeta) (events.Event, error) {
		return events.NewTransferProgressEvent(events.TransferProgressSpec{
			Meta:                 m,
			TransferID:           p.transferID,
			Direction:            p.fsmDir,
			BytesTransferred:     bytesDone,
			TotalBytes:           snap.TotalBytes,
			ChunksCompleted:      chunks,
			Elapsed:              snap.Elapsed,
			RateBytesPerSec:      snap.RateBytesPerSec,
			Stage:                snap.Stage,
			FilePath:             snap.FileName,
			FileBytesTransferred: fileDone,
			FileTotalBytes:       fileTotal,
			FilesCompleted:       filesDone,
			FilesTotal:           snap.FilesTotal,
		})
	})
}

func computeRateBytesPerSec(bytesDone uint64, elapsed time.Duration) uint64 {
	if elapsed <= 0 || bytesDone == 0 {
		return 0
	}
	rateF := float64(bytesDone) / elapsed.Seconds()
	if rateF >= float64(math.MaxUint64) || math.IsInf(rateF, 0) || math.IsNaN(rateF) {
		return math.MaxUint64
	}
	return uint64(rateF)
}
