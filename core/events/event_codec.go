package events

import (
	"bytes"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"fmt"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/domain/fsm"
	"github.com/wentf9/xops-cli/core/domain/playbook"
	"github.com/wentf9/xops-cli/core/domain/security"
)

//xops:opaque
//xops:failclosed
type EventEnvelope struct {
	event Event
	valid bool
}

func NewEventEnvelope(ev Event) (EventEnvelope, error) {
	if ev == nil || !ev.IsValid() {
		return EventEnvelope{}, ErrInvalidEvent
	}
	return EventEnvelope{event: ev, valid: true}, nil
}

func (e EventEnvelope) IsValid() bool { return e.valid && e.event != nil && e.event.IsValid() }
func (e EventEnvelope) IsZero() bool  { return !e.IsValid() }
func (e EventEnvelope) Event() Event  { return algebraic.OrZero(e.IsValid(), e.event) }
func (e EventEnvelope) Equal(other EventEnvelope) bool {
	return e.IsValid() && other.IsValid() && EqualEvent(e.event, other.event)
}
func (e EventEnvelope) MarshalJSONTo(enc *jsontext.Encoder) error {
	return MarshalEventTo(enc, e.Event())
}
func (e *EventEnvelope) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	if e == nil || dec == nil {
		return ErrNilReceiver
	}
	*e = EventEnvelope{}
	ev, err := UnmarshalEventFrom(dec)
	if err == nil {
		*e = EventEnvelope{event: ev, valid: true}
	}
	return err
}

func MarshalEvent(ev Event) ([]byte, error) {
	if ev == nil || !ev.IsValid() {
		return nil, ErrInvalidEvent
	}
	var buf bytes.Buffer
	enc := jsontext.NewEncoder(&buf)
	if err := MarshalEventTo(enc, ev); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte{'\n'}), nil
}

func UnmarshalEvent(data []byte) (Event, error) {
	return decodeExactEventJSON(data)
}

func MarshalEventTo(enc *jsontext.Encoder, ev Event) error {
	if enc == nil {
		return ErrNilWriter
	}
	if ev == nil || !ev.IsValid() {
		return ErrInvalidEvent
	}
	wire, err := encodeEventWire(ev)
	if err != nil {
		return err
	}
	return jsonv2.MarshalEncode(enc, wire, jsonv2.Deterministic(true))
}

func UnmarshalEventFrom(dec *jsontext.Decoder) (Event, error) {
	if dec == nil {
		return nil, ErrNilReceiver
	}
	if isNull, err := rejectJSONNull(dec, ErrInvalidEvent); isNull {
		return nil, err
	}
	raw, err := dec.ReadValue()
	if err != nil {
		return nil, err
	}
	kindRaw, err := peekKindToken(raw, ErrInvalidEvent, ErrInvalidEventKind)
	if err != nil {
		return nil, err
	}
	kind, err := ParseEventKind(kindRaw)
	if err != nil {
		return nil, err
	}
	ev, err := decodeEventByKind(kind, raw)
	if err != nil {
		return nil, err
	}
	return ev, nil
}

func encodeEventWire(ev Event) (any, error) {
	switch v := ev.(type) {
	case *OperationStartedEvent:
		return opStartedWire{
			Kind:       kindPtr(EventKindOperationStarted),
			Meta:       &v.meta,
			Capability: &v.capability,
			Tool:       &v.tool,
			Action:     &v.action,
			PlanDigest: v.planDigest,
			Summary:    v.sum,
		}, nil
	case *OperationCompletedEvent:
		return opCompletedWire{
			Kind:       kindPtr(EventKindOperationCompleted),
			Meta:       &v.meta,
			Capability: &v.capability,
			Duration:   algebraic.Some(v.duration),
			Outcome:    optOutcomeToBox(v.outcome),
			Succeeded:  &v.succeeded,
			Code:       v.code,
			Message:    v.message,
		}, nil
	case *OutputChunkEvent:
		var dataPtr *[]byte
		if len(v.data) > 0 {
			dataPtr = &v.data
		}
		return outputChunkWire{
			Kind:       kindPtr(EventKindOutputChunk),
			Meta:       &v.meta,
			Stream:     &v.stream,
			ChunkIndex: &v.chunkIndex,
			Data:       dataPtr,
			Truncated:  v.truncated,
		}, nil
	case *StepEvent:
		return stepEventWire{
			Kind:       kindPtr(EventKindStep),
			Meta:       &v.meta,
			PlaybookID: v.playbookID,
			StepID:     &v.stepID,
			Status:     &v.status,
			Duration:   algebraic.Some(v.duration),
			Outcome:    optOutcomeToBox(v.outcome),
			Message:    v.message,
		}, nil
	case *FSMTransitionEvent:
		return fsmTransitionWire{
			Kind:      kindPtr(EventKindFSMTransition),
			Meta:      &v.meta,
			Machine:   &v.machine,
			FromState: &v.fromState,
			ToState:   &v.toState,
			EventName: &v.eventName,
			Detail:    v.detail,
			Terminal:  v.terminal,
		}, nil
	case *ApprovalChallengeEvent:
		return approvalChallengeWire{
			Kind:      kindPtr(EventKindApprovalChallenge),
			Meta:      &v.meta,
			Envelope:  &v.envelope,
			Phase:     &v.phase,
			Escalated: v.escalated,
			Reason:    v.reason,
		}, nil
	case *TransferProgressEvent:
		return transferProgressWire{
			Kind: kindPtr(EventKindTransferProgress), Meta: &v.meta,
			TransferID: &v.transferID, Direction: &v.direction,
			BytesTransferred: &v.bytesTransferred, TotalBytes: v.totalBytes,
			ChunksCompleted: v.chunksCompleted, Elapsed: algebraic.Some(v.elapsed),
			RateBytesPerSec: v.rateBytesPerSec, Stage: v.stage,
			FilePath: v.filePath, FileBytesTransferred: v.fileBytesTransferred,
			FileTotalBytes: v.fileTotalBytes, FilesCompleted: v.filesCompleted,
			FilesTotal: v.filesTotal,
		}, nil
	case *MetricSampleEvent:
		return metricSampleWire{
			Kind:       kindPtr(EventKindMetricSample),
			Meta:       &v.meta,
			MetricName: &v.metricName,
			Unit:       v.unit,
			Value:      &v.value,
			Interval:   algebraic.Some(v.interval),
			Labels:     v.labels,
		}, nil
	case *AuditRecordEvent:
		return auditRecordWire{
			Kind:              kindPtr(EventKindAuditRecord),
			Meta:              &v.meta,
			Stage:             &v.stage,
			ProcessInstanceID: &v.processInstanceID,
			Capability:        &v.capability,
			Decision:          &decisionJSONBox{Value: v.decision},
			Risk:              &v.risk,
			Binding:           v.binding,
			Outcome:           optOutcomeToBox(v.outcome),
			Duration:          algebraic.Some(v.duration),
			Reason:            v.reason,
		}, nil
	case *PoolStateEvent:
		return poolStateWire{
			Kind:         kindPtr(EventKindPoolState),
			Meta:         &v.meta,
			Action:       &v.action,
			PlanDigest:   v.planDigest,
			HopDigest:    v.hopDigest,
			Endpoint:     v.endpoint,
			HandleKind:   v.handleKind,
			HandleID:     v.handleID,
			Generation:   v.generation,
			ActiveLeases: v.activeLeases,
			Latency:      algebraic.Some(v.latency),
			Detail:       v.detail,
		}, nil
	case *DiagnosticEvent:
		return diagnosticWire{
			Kind:     kindPtr(EventKindDiagnostic),
			Meta:     &v.meta,
			Scope:    &v.scope,
			Severity: &v.severity,
			Code:     v.code,
			Message:  &v.message,
			Attrs:    v.attrs,
		}, nil
	case *BusDroppedEvent:
		return busDroppedWire{
			Kind:         kindPtr(EventKindBusDropped),
			Meta:         &v.meta,
			Scope:        &v.scope,
			DroppedTotal: &v.droppedTotal,
			DroppedDelta: &v.droppedDelta,
			Reason:       v.reason,
		}, nil
	default:
		return nil, ErrInvalidEvent
	}
}

func decodeEventByKind(kind EventKind, raw jsontext.Value) (Event, error) {
	var (
		ev  Event
		err error
	)
	switch kind {
	case EventKindOperationStarted:
		ev, err = decodeOpStartedWire(raw)
	case EventKindOperationCompleted:
		ev, err = decodeOpCompletedWire(raw)
	case EventKindOutputChunk:
		ev, err = decodeOutputChunkWire(raw)
	case EventKindStep:
		ev, err = decodeStepWire(raw)
	case EventKindFSMTransition:
		ev, err = decodeFSMTransitionWire(raw)
	case EventKindApprovalChallenge:
		ev, err = decodeApprovalChallengeWire(raw)
	case EventKindTransferProgress:
		ev, err = decodeTransferProgressWire(raw)
	case EventKindMetricSample:
		ev, err = decodeMetricSampleWire(raw)
	case EventKindAuditRecord:
		ev, err = decodeAuditRecordWire(raw)
	case EventKindPoolState:
		ev, err = decodePoolStateWire(raw)
	case EventKindDiagnostic:
		ev, err = decodeDiagnosticWire(raw)
	case EventKindBusDropped:
		ev, err = decodeBusDroppedWire(raw)
	default:
		return nil, fmt.Errorf("%w: unknown event_kind: %d", ErrInvalidEventKind, uint64(kind))
	}
	if err != nil {
		return nil, err
	}
	return ev, nil
}

func decodeOpStartedWire(raw jsontext.Value) (*OperationStartedEvent, error) {
	var w opStartedWire
	if err := unmarshalStrictWire(raw, &w); err != nil {
		return nil, err
	}
	return NewOperationStartedEvent(OperationStartedSpec{derefEventMeta(w.Meta), derefCapKind(w.Capability), derefStr(w.Tool), derefStr(w.Action), w.PlanDigest, w.Summary})
}
func decodeOpCompletedWire(raw jsontext.Value) (*OperationCompletedEvent, error) {
	var w opCompletedWire
	if err := unmarshalStrictWire(raw, &w); err != nil {
		return nil, err
	}
	dur, ok := w.Duration.Get()
	if !ok || w.Succeeded == nil {
		return nil, missingFieldErr(ErrInvalidEvent, "duration/succeeded")
	}
	return NewOperationCompletedEvent(OperationCompletedSpec{derefEventMeta(w.Meta), derefCapKind(w.Capability), dur, optOutcomeFromBox(w.Outcome), *w.Succeeded, w.Code, w.Message})
}
func decodeOutputChunkWire(raw jsontext.Value) (*OutputChunkEvent, error) {
	var w outputChunkWire
	if err := unmarshalStrictWire(raw, &w); err != nil {
		return nil, err
	}
	if w.ChunkIndex == nil {
		return nil, missingFieldErr(ErrInvalidEvent, "chunk_index")
	}
	var stream OutputStreamKind
	if w.Stream != nil {
		stream = *w.Stream
	}
	var data []byte
	if w.Data != nil {
		data = *w.Data
	}
	return NewOutputChunkEvent(OutputChunkSpec{derefEventMeta(w.Meta), stream, *w.ChunkIndex, data, w.Truncated})
}
func decodeStepWire(raw jsontext.Value) (*StepEvent, error) {
	var w stepEventWire
	if err := unmarshalStrictWire(raw, &w); err != nil {
		return nil, err
	}
	dur, ok := w.Duration.Get()
	if !ok {
		return nil, missingFieldErr(ErrInvalidEvent, "duration")
	}
	var stepID playbook.StepID
	if w.StepID != nil {
		stepID = *w.StepID
	}
	var status playbook.StepStatus
	if w.Status != nil {
		status = *w.Status
	}
	return NewStepEvent(StepEventSpec{derefEventMeta(w.Meta), w.PlaybookID, stepID, status, dur, optOutcomeFromBox(w.Outcome), w.Message})
}
func decodeFSMTransitionWire(raw jsontext.Value) (*FSMTransitionEvent, error) {
	var w fsmTransitionWire
	if err := unmarshalStrictWire(raw, &w); err != nil {
		return nil, err
	}
	var machine FSMMachineKind
	if w.Machine != nil {
		machine = *w.Machine
	}
	return NewFSMTransitionEvent(FSMTransitionSpec{derefEventMeta(w.Meta), machine, derefStr(w.FromState), derefStr(w.ToState), derefStr(w.EventName), w.Detail, w.Terminal})
}
func decodeApprovalChallengeWire(raw jsontext.Value) (*ApprovalChallengeEvent, error) {
	var w approvalChallengeWire
	if err := unmarshalStrictWire(raw, &w); err != nil {
		return nil, err
	}
	var env security.ApprovalEnvelope
	if w.Envelope != nil {
		env = *w.Envelope
	}
	var phase fsm.ApprovalPhase
	if w.Phase != nil {
		phase = *w.Phase
	}
	return NewApprovalChallengeEvent(ApprovalChallengeSpec{derefEventMeta(w.Meta), env, phase, w.Escalated, w.Reason})
}
func decodeTransferProgressWire(raw jsontext.Value) (*TransferProgressEvent, error) {
	var w transferProgressWire
	if err := unmarshalStrictWire(raw, &w); err != nil {
		return nil, err
	}
	elapsed, ok := w.Elapsed.Get()
	if w.BytesTransferred == nil || !ok {
		return nil, missingFieldErr(ErrInvalidEvent, "bytes_transferred/elapsed")
	}
	var tid security.OperationID
	if w.TransferID != nil {
		tid = *w.TransferID
	}
	var dir fsm.TransferDirection
	if w.Direction != nil {
		dir = *w.Direction
	}
	return NewTransferProgressEvent(TransferProgressSpec{
		Meta: derefEventMeta(w.Meta), TransferID: tid, Direction: dir,
		BytesTransferred: *w.BytesTransferred, TotalBytes: w.TotalBytes, ChunksCompleted: w.ChunksCompleted,
		Elapsed: elapsed, RateBytesPerSec: w.RateBytesPerSec, Stage: w.Stage,
		FilePath: w.FilePath, FileBytesTransferred: w.FileBytesTransferred, FileTotalBytes: w.FileTotalBytes,
		FilesCompleted: w.FilesCompleted, FilesTotal: w.FilesTotal,
	})
}
func decodeMetricSampleWire(raw jsontext.Value) (*MetricSampleEvent, error) {
	var w metricSampleWire
	if err := unmarshalStrictWire(raw, &w); err != nil {
		return nil, err
	}
	interval, ok := w.Interval.Get()
	if w.Value == nil || !ok {
		return nil, missingFieldErr(ErrInvalidEvent, "value/interval")
	}
	return NewMetricSampleEvent(MetricSampleSpec{derefEventMeta(w.Meta), derefStr(w.MetricName), w.Unit, *w.Value, interval, w.Labels})
}
func decodeAuditRecordWire(raw jsontext.Value) (*AuditRecordEvent, error) {
	var w auditRecordWire
	if err := unmarshalStrictWire(raw, &w); err != nil {
		return nil, err
	}
	dur, ok := w.Duration.Get()
	if !ok {
		return nil, missingFieldErr(ErrInvalidEvent, "duration")
	}
	var stage AuditStage
	if w.Stage != nil {
		stage = *w.Stage
	}
	var decision security.GuardrailDecision
	if w.Decision != nil {
		decision = w.Decision.Value
	}
	var risk security.RiskLevel
	if w.Risk != nil {
		risk = *w.Risk
	}
	return NewAuditRecordEvent(AuditRecordSpec{
		derefEventMeta(w.Meta),
		stage,
		derefStr(w.ProcessInstanceID),
		derefCapKind(w.Capability),
		decision,
		risk,
		w.Binding,
		optOutcomeFromBox(w.Outcome),
		dur,
		w.Reason,
	})
}
func decodePoolStateWire(raw jsontext.Value) (*PoolStateEvent, error) {
	var w poolStateWire
	if err := unmarshalStrictWire(raw, &w); err != nil {
		return nil, err
	}
	latency, ok := w.Latency.Get()
	if !ok {
		return nil, missingFieldErr(ErrInvalidEvent, "latency")
	}
	var action PoolEventAction
	if w.Action != nil {
		action = *w.Action
	}
	return NewPoolStateEvent(PoolStateSpec{
		derefEventMeta(w.Meta),
		action,
		w.PlanDigest,
		w.HopDigest,
		w.Endpoint,
		w.HandleKind,
		w.HandleID,
		w.Generation,
		w.ActiveLeases,
		latency,
		w.Detail,
	})
}
func decodeDiagnosticWire(raw jsontext.Value) (*DiagnosticEvent, error) {
	var w diagnosticWire
	if err := unmarshalStrictWire(raw, &w); err != nil {
		return nil, err
	}
	var sev Severity
	if w.Severity != nil {
		sev = *w.Severity
	}
	return NewDiagnosticEvent(DiagnosticSpec{derefEventMeta(w.Meta), derefDiagScope(w.Scope), sev, w.Code, derefStr(w.Message), w.Attrs})
}
func decodeBusDroppedWire(raw jsontext.Value) (*BusDroppedEvent, error) {
	var w busDroppedWire
	if err := unmarshalStrictWire(raw, &w); err != nil {
		return nil, err
	}
	return NewBusDroppedEvent(BusDroppedSpec{derefEventMeta(w.Meta), derefDiagScope(w.Scope), derefUint64(w.DroppedTotal), derefUint64(w.DroppedDelta), w.Reason})
}

func unmarshalEventKind(dec *jsontext.Decoder, want EventKind) (Event, error) {
	ev, err := UnmarshalEventFrom(dec)
	if err != nil {
		return nil, err
	}
	if ev.Kind() != want {
		return nil, fmt.Errorf("%w: kind mismatch: expected %s, got %s", ErrInvalidEventKind, want.String(), ev.Kind().String())
	}
	return ev, nil
}

func mEv(enc *jsontext.Encoder, ev Event) error { return MarshalEventTo(enc, ev) }

var (
	_ jsonv2.MarshalerTo     = OperationStartedEvent{}
	_ jsonv2.UnmarshalerFrom = (*OperationStartedEvent)(nil)
	_ jsonv2.MarshalerTo     = OperationCompletedEvent{}
	_ jsonv2.UnmarshalerFrom = (*OperationCompletedEvent)(nil)
	_ jsonv2.MarshalerTo     = OutputChunkEvent{}
	_ jsonv2.UnmarshalerFrom = (*OutputChunkEvent)(nil)
	_ jsonv2.MarshalerTo     = StepEvent{}
	_ jsonv2.UnmarshalerFrom = (*StepEvent)(nil)
	_ jsonv2.MarshalerTo     = FSMTransitionEvent{}
	_ jsonv2.UnmarshalerFrom = (*FSMTransitionEvent)(nil)
	_ jsonv2.MarshalerTo     = ApprovalChallengeEvent{}
	_ jsonv2.UnmarshalerFrom = (*ApprovalChallengeEvent)(nil)
	_ jsonv2.MarshalerTo     = TransferProgressEvent{}
	_ jsonv2.UnmarshalerFrom = (*TransferProgressEvent)(nil)
	_ jsonv2.MarshalerTo     = MetricSampleEvent{}
	_ jsonv2.UnmarshalerFrom = (*MetricSampleEvent)(nil)
	_ jsonv2.MarshalerTo     = AuditRecordEvent{}
	_ jsonv2.UnmarshalerFrom = (*AuditRecordEvent)(nil)
	_ jsonv2.MarshalerTo     = PoolStateEvent{}
	_ jsonv2.UnmarshalerFrom = (*PoolStateEvent)(nil)
	_ jsonv2.MarshalerTo     = DiagnosticEvent{}
	_ jsonv2.UnmarshalerFrom = (*DiagnosticEvent)(nil)
	_ jsonv2.MarshalerTo     = BusDroppedEvent{}
	_ jsonv2.UnmarshalerFrom = (*BusDroppedEvent)(nil)
)

func (e OperationStartedEvent) MarshalJSONTo(enc *jsontext.Encoder) error { return mEv(enc, &e) }
func (e *OperationStartedEvent) UnmarshalJSONFrom(d *jsontext.Decoder) error {
	if e == nil || d == nil {
		return ErrNilReceiver
	}
	*e = OperationStartedEvent{}
	ev, err := unmarshalEventKind(d, EventKindOperationStarted)
	if err != nil {
		return err
	}
	typed, ok := ev.(*OperationStartedEvent)
	if !ok || typed == nil {
		return ErrInvalidEvent
	}
	*e = *typed
	return nil
}
func (e OperationCompletedEvent) MarshalJSONTo(enc *jsontext.Encoder) error { return mEv(enc, &e) }
func (e *OperationCompletedEvent) UnmarshalJSONFrom(d *jsontext.Decoder) error {
	if e == nil || d == nil {
		return ErrNilReceiver
	}
	*e = OperationCompletedEvent{}
	ev, err := unmarshalEventKind(d, EventKindOperationCompleted)
	if err != nil {
		return err
	}
	typed, ok := ev.(*OperationCompletedEvent)
	if !ok || typed == nil {
		return ErrInvalidEvent
	}
	*e = *typed
	return nil
}
func (e OutputChunkEvent) MarshalJSONTo(enc *jsontext.Encoder) error { return mEv(enc, &e) }
func (e *OutputChunkEvent) UnmarshalJSONFrom(d *jsontext.Decoder) error {
	if e == nil || d == nil {
		return ErrNilReceiver
	}
	*e = OutputChunkEvent{}
	ev, err := unmarshalEventKind(d, EventKindOutputChunk)
	if err != nil {
		return err
	}
	typed, ok := ev.(*OutputChunkEvent)
	if !ok || typed == nil {
		return ErrInvalidEvent
	}
	*e = *typed
	return nil
}
func (e StepEvent) MarshalJSONTo(enc *jsontext.Encoder) error { return mEv(enc, &e) }
func (e *StepEvent) UnmarshalJSONFrom(d *jsontext.Decoder) error {
	if e == nil || d == nil {
		return ErrNilReceiver
	}
	*e = StepEvent{}
	ev, err := unmarshalEventKind(d, EventKindStep)
	if err != nil {
		return err
	}
	typed, ok := ev.(*StepEvent)
	if !ok || typed == nil {
		return ErrInvalidEvent
	}
	*e = *typed
	return nil
}
func (e FSMTransitionEvent) MarshalJSONTo(enc *jsontext.Encoder) error { return mEv(enc, &e) }
func (e *FSMTransitionEvent) UnmarshalJSONFrom(d *jsontext.Decoder) error {
	if e == nil || d == nil {
		return ErrNilReceiver
	}
	*e = FSMTransitionEvent{}
	ev, err := unmarshalEventKind(d, EventKindFSMTransition)
	if err != nil {
		return err
	}
	typed, ok := ev.(*FSMTransitionEvent)
	if !ok || typed == nil {
		return ErrInvalidEvent
	}
	*e = *typed
	return nil
}
func (e ApprovalChallengeEvent) MarshalJSONTo(enc *jsontext.Encoder) error { return mEv(enc, &e) }
func (e *ApprovalChallengeEvent) UnmarshalJSONFrom(d *jsontext.Decoder) error {
	if e == nil || d == nil {
		return ErrNilReceiver
	}
	*e = ApprovalChallengeEvent{}
	ev, err := unmarshalEventKind(d, EventKindApprovalChallenge)
	if err != nil {
		return err
	}
	typed, ok := ev.(*ApprovalChallengeEvent)
	if !ok || typed == nil {
		return ErrInvalidEvent
	}
	*e = *typed
	return nil
}
func (e TransferProgressEvent) MarshalJSONTo(enc *jsontext.Encoder) error { return mEv(enc, &e) }
func (e *TransferProgressEvent) UnmarshalJSONFrom(d *jsontext.Decoder) error {
	if e == nil || d == nil {
		return ErrNilReceiver
	}
	*e = TransferProgressEvent{}
	ev, err := unmarshalEventKind(d, EventKindTransferProgress)
	if err != nil {
		return err
	}
	typed, ok := ev.(*TransferProgressEvent)
	if !ok || typed == nil {
		return ErrInvalidEvent
	}
	*e = *typed
	return nil
}
func (e MetricSampleEvent) MarshalJSONTo(enc *jsontext.Encoder) error { return mEv(enc, &e) }
func (e *MetricSampleEvent) UnmarshalJSONFrom(d *jsontext.Decoder) error {
	if e == nil || d == nil {
		return ErrNilReceiver
	}
	*e = MetricSampleEvent{}
	ev, err := unmarshalEventKind(d, EventKindMetricSample)
	if err != nil {
		return err
	}
	typed, ok := ev.(*MetricSampleEvent)
	if !ok || typed == nil {
		return ErrInvalidEvent
	}
	*e = *typed
	return nil
}
func (e AuditRecordEvent) MarshalJSONTo(enc *jsontext.Encoder) error { return mEv(enc, &e) }
func (e *AuditRecordEvent) UnmarshalJSONFrom(d *jsontext.Decoder) error {
	if e == nil || d == nil {
		return ErrNilReceiver
	}
	*e = AuditRecordEvent{}
	ev, err := unmarshalEventKind(d, EventKindAuditRecord)
	if err != nil {
		return err
	}
	typed, ok := ev.(*AuditRecordEvent)
	if !ok || typed == nil {
		return ErrInvalidEvent
	}
	*e = *typed
	return nil
}
func (e PoolStateEvent) MarshalJSONTo(enc *jsontext.Encoder) error { return mEv(enc, &e) }
func (e *PoolStateEvent) UnmarshalJSONFrom(d *jsontext.Decoder) error {
	if e == nil || d == nil {
		return ErrNilReceiver
	}
	*e = PoolStateEvent{}
	ev, err := unmarshalEventKind(d, EventKindPoolState)
	if err != nil {
		return err
	}
	typed, ok := ev.(*PoolStateEvent)
	if !ok || typed == nil {
		return ErrInvalidEvent
	}
	*e = *typed
	return nil
}
func (e DiagnosticEvent) MarshalJSONTo(enc *jsontext.Encoder) error { return mEv(enc, &e) }
func (e *DiagnosticEvent) UnmarshalJSONFrom(d *jsontext.Decoder) error {
	if e == nil || d == nil {
		return ErrNilReceiver
	}
	*e = DiagnosticEvent{}
	ev, err := unmarshalEventKind(d, EventKindDiagnostic)
	if err != nil {
		return err
	}
	typed, ok := ev.(*DiagnosticEvent)
	if !ok || typed == nil {
		return ErrInvalidEvent
	}
	*e = *typed
	return nil
}
func (e BusDroppedEvent) MarshalJSONTo(enc *jsontext.Encoder) error { return mEv(enc, &e) }
func (e *BusDroppedEvent) UnmarshalJSONFrom(d *jsontext.Decoder) error {
	if e == nil || d == nil {
		return ErrNilReceiver
	}
	*e = BusDroppedEvent{}
	ev, err := unmarshalEventKind(d, EventKindBusDropped)
	if err != nil {
		return err
	}
	typed, ok := ev.(*BusDroppedEvent)
	if !ok || typed == nil {
		return ErrInvalidEvent
	}
	*e = *typed
	return nil
}
