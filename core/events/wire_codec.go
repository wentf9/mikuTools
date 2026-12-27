package events

import (
	"encoding/json/jsontext"
	"time"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/domain/execution"
	"github.com/wentf9/xops-cli/core/domain/fsm"
	"github.com/wentf9/xops-cli/core/domain/inventory"
	"github.com/wentf9/xops-cli/core/domain/netaddr"
	"github.com/wentf9/xops-cli/core/domain/plan"
	"github.com/wentf9/xops-cli/core/domain/playbook"
	"github.com/wentf9/xops-cli/core/domain/security"
)

type (
	outcomeJSONBox  struct{ Value execution.ExecutionOutcome }
	decisionJSONBox struct{ Value security.GuardrailDecision }
)

func (b outcomeJSONBox) MarshalJSONTo(enc *jsontext.Encoder) error {
	return execution.MarshalOutcomeTo(enc, b.Value)
}

func (b *outcomeJSONBox) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	if b == nil {
		return ErrNilReceiver
	}
	v, err := execution.UnmarshalOutcomeFrom(dec)
	if err != nil {
		b.Value = nil
		return err
	}
	b.Value = v
	return nil
}

func (b decisionJSONBox) MarshalJSONTo(enc *jsontext.Encoder) error {
	return security.MarshalDecisionTo(enc, b.Value)
}

func (b *decisionJSONBox) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	if b == nil {
		return ErrNilReceiver
	}
	v, err := security.UnmarshalDecisionFrom(dec)
	if err != nil {
		b.Value = nil
		return err
	}
	b.Value = v
	return nil
}

func optOutcomeToBox(opt algebraic.Option[execution.ExecutionOutcome]) *outcomeJSONBox {
	if v, ok := opt.Get(); ok {
		return &outcomeJSONBox{Value: v}
	}
	return nil
}

func optOutcomeFromBox(box *outcomeJSONBox) algebraic.Option[execution.ExecutionOutcome] {
	if box != nil {
		return algebraic.Some(box.Value)
	}
	return algebraic.None[execution.ExecutionOutcome]()
}

func kindPtr(k EventKind) *EventKind { return &k }

func derefEventMeta(p *EventMeta) EventMeta {
	if p == nil {
		return EventMeta{}
	}
	return *p
}

func derefStr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func derefUint64(p *uint64) uint64 {
	if p == nil {
		return 0
	}
	return *p
}

func derefCapKind(p *security.CapabilityKind) (v security.CapabilityKind) {
	if p != nil {
		v = *p
	}
	return v
}

func derefDiagScope(p *DiagnosticScope) DiagnosticScope {
	if p == nil {
		return 0
	}
	return *p
}

type eventMetaWire struct {
	TraceID     *security.TraceID                      `json:"trace_id"`
	OperationID algebraic.Option[security.OperationID] `json:"operation_id,omitzero"`
	OccurredAt  *time.Time                             `json:"occurred_at"`
	Seq         uint64                                 `json:"seq,omitzero"`
	NodeID      algebraic.Option[inventory.NodeID]     `json:"node_id,omitzero"`
}

type (
	opStartedWire struct {
		Kind       *EventKind                        `json:"kind"`
		Meta       *EventMeta                        `json:"meta"`
		Capability *security.CapabilityKind          `json:"capability"`
		Tool       *string                           `json:"tool"`
		Action     *string                           `json:"action"`
		PlanDigest algebraic.Option[plan.PlanDigest] `json:"plan_digest,omitzero"`
		Summary    string                            `json:"summary,omitzero"`
	}
	opCompletedWire struct {
		Kind       *EventKind                           `json:"kind"`
		Meta       *EventMeta                           `json:"meta"`
		Capability *security.CapabilityKind             `json:"capability"`
		Duration   algebraic.Option[algebraic.Duration] `json:"duration"`
		Outcome    *outcomeJSONBox                      `json:"outcome,omitzero"`
		Succeeded  *bool                                `json:"succeeded"`
		Code       string                               `json:"code,omitzero"`
		Message    string                               `json:"message,omitzero"`
	}
	outputChunkWire struct {
		Kind       *EventKind        `json:"kind"`
		Meta       *EventMeta        `json:"meta"`
		Stream     *OutputStreamKind `json:"stream"`
		ChunkIndex *uint64           `json:"chunk_index"`
		Data       *[]byte           `json:"data,omitzero"`
		Truncated  bool              `json:"truncated,omitzero"`
	}
	stepEventWire struct {
		Kind       *EventKind                            `json:"kind"`
		Meta       *EventMeta                            `json:"meta"`
		PlaybookID algebraic.Option[playbook.PlaybookID] `json:"playbook_id,omitzero"`
		StepID     *playbook.StepID                      `json:"step_id"`
		Status     *playbook.StepStatus                  `json:"status"`
		Duration   algebraic.Option[algebraic.Duration]  `json:"duration"`
		Outcome    *outcomeJSONBox                       `json:"outcome,omitzero"`
		Message    string                                `json:"message,omitzero"`
	}
	fsmTransitionWire struct {
		Kind      *EventKind      `json:"kind"`
		Meta      *EventMeta      `json:"meta"`
		Machine   *FSMMachineKind `json:"machine"`
		FromState *string         `json:"from_state"`
		ToState   *string         `json:"to_state"`
		EventName *string         `json:"event_name"`
		Detail    string          `json:"detail,omitzero"`
		Terminal  bool            `json:"terminal,omitzero"`
	}
	approvalChallengeWire struct {
		Kind      *EventKind                 `json:"kind"`
		Meta      *EventMeta                 `json:"meta"`
		Envelope  *security.ApprovalEnvelope `json:"envelope"`
		Phase     *fsm.ApprovalPhase         `json:"phase"`
		Escalated bool                       `json:"escalated,omitzero"`
		Reason    string                     `json:"reason,omitzero"`
	}
	transferProgressWire struct {
		Kind                 *EventKind                           `json:"kind"`
		Meta                 *EventMeta                           `json:"meta"`
		TransferID           *security.OperationID                `json:"transfer_id"`
		Direction            *fsm.TransferDirection               `json:"direction"`
		BytesTransferred     *uint64                              `json:"bytes_transferred"`
		TotalBytes           uint64                               `json:"total_bytes,omitzero"`
		ChunksCompleted      uint64                               `json:"chunks_completed,omitzero"`
		Elapsed              algebraic.Option[algebraic.Duration] `json:"elapsed"`
		RateBytesPerSec      uint64                               `json:"rate_bytes_per_sec,omitzero"`
		Stage                string                               `json:"stage,omitzero"`
		FilePath             string                               `json:"file_path,omitzero"`
		FileBytesTransferred uint64                               `json:"file_bytes_transferred,omitzero"`
		FileTotalBytes       uint64                               `json:"file_total_bytes,omitzero"`
		FilesCompleted       uint32                               `json:"files_completed,omitzero"`
		FilesTotal           uint32                               `json:"files_total,omitzero"`
	}
	metricSampleWire struct {
		Kind       *EventKind                           `json:"kind"`
		Meta       *EventMeta                           `json:"meta"`
		MetricName *string                              `json:"metric_name"`
		Unit       string                               `json:"unit,omitzero"`
		Value      *float64                             `json:"value"`
		Interval   algebraic.Option[algebraic.Duration] `json:"interval"`
		Labels     map[string]string                    `json:"labels,omitzero"`
	}
	auditRecordWire struct {
		Kind              *EventKind                                  `json:"kind"`
		Meta              *EventMeta                                  `json:"meta"`
		Stage             *AuditStage                                 `json:"stage"`
		ProcessInstanceID *string                                     `json:"process_instance_id"`
		Capability        *security.CapabilityKind                    `json:"capability"`
		Decision          *decisionJSONBox                            `json:"decision"`
		Risk              *security.RiskLevel                         `json:"risk"`
		Binding           algebraic.Option[security.OperationBinding] `json:"binding,omitzero"`
		Outcome           *outcomeJSONBox                             `json:"outcome,omitzero"`
		Duration          algebraic.Option[algebraic.Duration]        `json:"duration"`
		Reason            string                                      `json:"reason,omitzero"`
	}
	poolStateWire struct {
		Kind         *EventKind                            `json:"kind"`
		Meta         *EventMeta                            `json:"meta"`
		Action       *PoolEventAction                      `json:"action"`
		PlanDigest   algebraic.Option[plan.PlanDigest]     `json:"plan_digest,omitzero"`
		HopDigest    algebraic.Option[plan.HopDigest]      `json:"hop_digest,omitzero"`
		Endpoint     algebraic.Option[netaddr.Endpoint]    `json:"endpoint,omitzero"`
		HandleKind   algebraic.Option[plan.HandleKindCode] `json:"handle_kind,omitzero"`
		HandleID     algebraic.Option[plan.HandleID]       `json:"handle_id,omitzero"`
		Generation   uint64                                `json:"generation,omitzero"`
		ActiveLeases uint32                                `json:"active_leases,omitzero"`
		Latency      algebraic.Option[algebraic.Duration]  `json:"latency"`
		Detail       string                                `json:"detail,omitzero"`
	}
	diagnosticWire struct {
		Kind     *EventKind        `json:"kind"`
		Meta     *EventMeta        `json:"meta"`
		Scope    *DiagnosticScope  `json:"scope"`
		Severity *Severity         `json:"severity"`
		Code     string            `json:"code,omitzero"`
		Message  *string           `json:"message"`
		Attrs    map[string]string `json:"attrs,omitzero"`
	}
	busDroppedWire struct {
		Kind         *EventKind       `json:"kind"`
		Meta         *EventMeta       `json:"meta"`
		Scope        *DiagnosticScope `json:"scope"`
		DroppedTotal *uint64          `json:"dropped_total"`
		DroppedDelta *uint64          `json:"dropped_delta"`
		Reason       string           `json:"reason,omitzero"`
	}
)
