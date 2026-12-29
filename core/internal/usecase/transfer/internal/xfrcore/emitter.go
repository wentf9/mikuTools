package xfrcore

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/wentf9/xops-cli/core/conc"
	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/domain/execution"
	"github.com/wentf9/xops-cli/core/domain/fsm"
	"github.com/wentf9/xops-cli/core/domain/plan"
	"github.com/wentf9/xops-cli/core/domain/security"
	"github.com/wentf9/xops-cli/core/events"
	"github.com/wentf9/xops-cli/core/internal/gate"
	"github.com/wentf9/xops-cli/core/internal/usecase/internal/opstream"
	"github.com/wentf9/xops-cli/core/ports"
)

type rateStreamKey struct {
	transferID security.OperationID
	dir        fsm.TransferDirection
	isDir      bool
}

type emitterRateState struct {
	tracker         *RateTracker
	initialized     bool
	lastBytes       uint64
	lastTotalBytes  uint64
	fallbackStarted time.Time
	fallbackUntil   time.Time
}

type Emitter struct {
	base       *opstream.Emitter
	clock      ports.Clock
	createdAt  time.Time
	capability security.CapabilityKind
	rateMu     sync.Mutex
	rates      map[rateStreamKey]*emitterRateState
}

func NewEmitter(stream *events.OperationStream, clock ports.Clock, traceID security.TraceID, opID security.OperationID, capKind security.CapabilityKind, nodeLabel string) *Emitter {
	base := opstream.New(opstream.EmitterSpec{
		Stream: stream, Clock: clock, TraceID: traceID, OperationID: opID, NodeLabel: nodeLabel, Capability: capKind,
	})
	if base == nil {
		return nil
	}
	return &Emitter{
		base:       base,
		clock:      clock,
		createdAt:  clock.Now(),
		capability: capKind,
	}
}

func (e *Emitter) Now() time.Time {
	if e == nil || e.clock == nil {
		return time.Time{}
	}
	return e.clock.Now()
}

//xops:syncclosure
func (e *Emitter) EmitBuilt(ctx context.Context, build func(events.EventMeta) (events.Event, error)) {
	if e != nil {
		e.base.Emit(ctx, build)
	}
}

type DirProgressSnapshot struct {
	BytesTransferred, TotalBytes, ChunksCompleted uint64
	FilePath                                      string
	FileBytesTransferred, FileTotalBytes          uint64
	FilesCompleted, FilesTotal                    uint32
}

func (e *Emitter) EmitProgress(ctx context.Context, transferID security.OperationID, dir fsm.TransferDirection, transferred, total, chunks uint64, startedAt time.Time, stage string) {
	e.EmitDirProgress(ctx, transferID, dir, DirProgressSnapshot{
		BytesTransferred: transferred,
		TotalBytes:       total,
		ChunksCompleted:  chunks,
	}, startedAt, stage)
}

func (e *Emitter) EmitProgressWithDelta(
	ctx context.Context,
	transferID security.OperationID,
	dir fsm.TransferDirection,
	transferred, total, chunks, deltaBytes uint64,
	startedAt time.Time,
	stage string,
) {
	e.emitDirProgress(ctx, transferID, dir, DirProgressSnapshot{
		BytesTransferred: transferred,
		TotalBytes:       total,
		ChunksCompleted:  chunks,
	}, true, deltaBytes, startedAt, stage)
}

func (e *Emitter) EmitDirProgress(ctx context.Context, transferID security.OperationID, dir fsm.TransferDirection, snap DirProgressSnapshot, startedAt time.Time, stage string) {
	e.emitDirProgress(ctx, transferID, dir, snap, false, 0, startedAt, stage)
}

func (e *Emitter) emitDirProgress(
	ctx context.Context,
	transferID security.OperationID,
	dir fsm.TransferDirection,
	snap DirProgressSnapshot,
	hasDelta bool,
	explicitDelta uint64,
	startedAt time.Time,
	stage string,
) {
	if e == nil || e.clock == nil || !transferID.IsValid() || !dir.IsValid() {
		return
	}
	transferred := snap.BytesTransferred
	if snap.TotalBytes > 0 {
		transferred = min(transferred, snap.TotalBytes)
	}
	fileDone := snap.FileBytesTransferred
	if snap.FileTotalBytes > 0 {
		fileDone = min(fileDone, snap.FileTotalBytes)
	}
	filesDone := snap.FilesCompleted
	if snap.FilesTotal > 0 {
		filesDone = min(filesDone, snap.FilesTotal)
	}
	now := e.clock.Now()
	elapsed := max(now.Sub(startedAt), 0)
	key := rateStreamKey{transferID: transferID, dir: dir, isDir: snap.FilesTotal > 0}
	rate := e.observeRate(key, transferred, snap.TotalBytes, hasDelta, explicitDelta, startedAt, now)
	e.EmitBuilt(ctx, func(m events.EventMeta) (events.Event, error) {
		return events.NewTransferProgressEvent(events.TransferProgressSpec{
			Meta:                 m,
			TransferID:           transferID,
			Direction:            dir,
			BytesTransferred:     transferred,
			TotalBytes:           snap.TotalBytes,
			ChunksCompleted:      snap.ChunksCompleted,
			Elapsed:              algebraic.FromStdDuration(elapsed),
			RateBytesPerSec:      rate,
			Stage:                stage,
			FilePath:             snap.FilePath,
			FileBytesTransferred: fileDone,
			FileTotalBytes:       snap.FileTotalBytes,
			FilesCompleted:       filesDone,
			FilesTotal:           snap.FilesTotal,
		})
	})
}

func (e *Emitter) observeRate(
	key rateStreamKey,
	transferred, total uint64,
	hasDelta bool,
	explicitDelta uint64,
	startedAt, now time.Time,
) uint64 {
	e.rateMu.Lock()
	defer e.rateMu.Unlock()
	if e.rates == nil {
		e.rates = make(map[rateStreamKey]*emitterRateState, 2)
	}
	st, ok := e.rates[key]
	if !ok {
		st = newEmitterRateState(e.createdAt, startedAt, now, transferred, hasDelta)
		e.rates[key] = st
	}
	return st.observe(now, transferred, total, hasDelta, explicitDelta)
}

func newEmitterRateState(emitterCreatedAt, startedAt, now time.Time, initialTransferred uint64, hasDelta bool) *emitterRateState {
	if !hasDelta && initialTransferred > 0 && !startedAt.IsZero() && emitterCreatedAt.Sub(startedAt) >= defaultRateColdStart {
		return &emitterRateState{
			tracker:         NewRateTracker(now),
			fallbackStarted: startedAt,
			fallbackUntil:   now.Add(defaultRateColdStart),
		}
	}
	anchor := startedAt
	if anchor.IsZero() {
		anchor = now
	}
	return &emitterRateState{
		tracker: NewRateTracker(anchor),
	}
}

func (st *emitterRateState) observe(now time.Time, transferred, total uint64, hasDelta bool, explicitDelta uint64) uint64 {
	var delta uint64
	if hasDelta {
		delta = explicitDelta
		st.initialized = true
		st.lastBytes = transferred
		st.lastTotalBytes = total
	} else if !st.initialized {
		st.initialized = true
		st.lastBytes = transferred
		st.lastTotalBytes = total
		if st.fallbackUntil.IsZero() {
			delta = transferred
		}
	} else if isNewSequentialStream(st.lastBytes, st.lastTotalBytes, transferred, total) {
		delta = transferred
		st.lastBytes = transferred
		st.lastTotalBytes = total
	} else if transferred > st.lastBytes {
		delta = transferred - st.lastBytes
		st.lastBytes = transferred
		if total > 0 {
			st.lastTotalBytes = total
		}
	}
	rate := st.tracker.Record(now, delta)
	if !st.fallbackUntil.IsZero() && now.Before(st.fallbackUntil) {
		return calcBytesPerSec(transferred, now.Sub(st.fallbackStarted))
	}
	return rate
}

func isNewSequentialStream(lastBytes, lastTotal, transferred, total uint64) bool {
	if total > 0 && lastTotal > 0 && total != lastTotal {
		return true
	}
	return lastTotal > 0 && lastBytes >= lastTotal && transferred < lastBytes
}

func (e *Emitter) EmitFSMTransitions(ctx context.Context, from fsm.TransferStateKind, to fsm.TransferState, evs []fsm.TransferEvent) {
	if e == nil || to == nil || !to.IsValid() {
		return
	}
	for _, ev := range evs {
		e.EmitBuilt(ctx, func(m events.EventMeta) (events.Event, error) {
			return events.NewTransferTransitionEvent(m, from, to.Kind(), ev, to.IsTerminal())
		})
	}
}

func (e *Emitter) EmitCompleted(ctx context.Context, startedAt time.Time, finalErr error) {
	if e == nil {
		return
	}
	code, msg := "", "completed"
	if finalErr != nil {
		code = ClassifyErrorCode(finalErr)
		msg = ErrText(finalErr)
	}
	var outcome execution.ExecutionOutcome
	if errors.Is(finalErr, ErrUncertainCommit) || errors.Is(finalErr, ErrCorruptJournal) {
		if unk, uErr := execution.NewOutcomeUnknown(execution.ExecPhaseTransportLost, code, msg); uErr == nil {
			outcome = unk
		}
	}
	e.base.EmitCompleted(ctx, e.capability, startedAt, outcome, finalErr == nil, code, msg)
}

func ClassifyErrorCode(err error) string {
	for _, m := range [...]struct {
		t error
		c string
	}{
		{ErrUncertainCommit, "uncertain_commit"},
		{ErrCorruptJournal, "corrupt_journal"},
		{ErrPatchConflict, "patch_conflict"},
	} {
		if errors.Is(err, m.t) {
			return m.c
		}
	}
	return opstream.ClassifyErrorCode(err, "transfer_error")
}

func ReportUnknownOutcome(
	//xops:borrowed
	auth gate.Authorized[security.CapTransfer],
	code, reason string,
) {
	if out, err := execution.NewOutcomeUnknown(execution.ExecPhaseTransportLost, code, reason); err == nil {
		_ = auth.ReportOutcome(out)
	}
}

type SessionFence interface {
	Mu() *conc.CtxMutex
	State() fsm.TransferState
	IsCommitInProgress() bool
	IsCommitUncertain() bool
	MarkSuperseded()
}

type HandleEntry struct {
	Handle plan.ManagedHandle[plan.KindTransfer]
	Fence  SessionFence
}

type HandleTable struct {
	mu      sync.Mutex
	items   map[security.OperationID]HandleEntry
	pending map[security.OperationID]struct{}
}

func NewHandleTable() *HandleTable {
	return &HandleTable{
		items:   map[security.OperationID]HandleEntry{},
		pending: map[security.OperationID]struct{}{},
	}
}

func (t *HandleTable) TryBeginRegistration(tid security.OperationID) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, busy := t.pending[tid]; busy {
		return false
	}
	t.pending[tid] = struct{}{}
	return true
}

func (t *HandleTable) EndRegistration(tid security.OperationID) {
	t.mu.Lock()
	delete(t.pending, tid)
	t.mu.Unlock()
}

func (t *HandleTable) Get(tid security.OperationID) (HandleEntry, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	entry, ok := t.items[tid]
	return entry, ok
}

func (t *HandleTable) TryPut(tid security.OperationID, h plan.ManagedHandle[plan.KindTransfer], fence SessionFence) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, dup := t.items[tid]; dup {
		return false
	}
	t.items[tid] = HandleEntry{Handle: h, Fence: fence}
	return true
}

func (t *HandleTable) Drop(tid security.OperationID, h plan.ManagedHandle[plan.KindTransfer]) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if cur, ok := t.items[tid]; ok && cur.Handle.Equal(h) {
		delete(t.items, tid)
	}
}
