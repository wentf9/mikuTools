package events

import (
	"bytes"
	"fmt"
	"maps"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/domain/execution"
	"github.com/wentf9/xops-cli/core/domain/fsm"
	"github.com/wentf9/xops-cli/core/domain/netaddr"
	"github.com/wentf9/xops-cli/core/domain/plan"
	"github.com/wentf9/xops-cli/core/domain/playbook"
	"github.com/wentf9/xops-cli/core/domain/security"
)

func evBase(ev Event) (EventKind, EventClass, EventMeta) {
	if ev != nil && ev.IsValid() {
		return ev.rawBase()
	}
	return EventKindInvalid, EventClassInvalid, EventMeta{}
}
func evKind(ev Event) EventKind   { k, _, _ := evBase(ev); return k }
func evClass(ev Event) EventClass { _, c, _ := evBase(ev); return c }
func evMeta(ev Event) EventMeta   { _, _, m := evBase(ev); return m }

func (e *OperationStartedEvent) Capability() (v security.CapabilityKind) {
	if e.IsValid() {
		v = e.capability
	}
	return v
}
func (e *OperationStartedEvent) Tool() string {
	if !e.IsValid() {
		return ""
	}
	return e.tool
}
func (e *OperationStartedEvent) Action() string {
	if !e.IsValid() {
		return ""
	}
	return e.action
}
func (e *OperationStartedEvent) PlanDigest() (v algebraic.Option[plan.PlanDigest]) {
	if e.IsValid() {
		v = e.planDigest
	}
	return v
}
func (e *OperationStartedEvent) Summary() string {
	if !e.IsValid() {
		return ""
	}
	return e.sum
}
func (e *OperationCompletedEvent) Capability() (v security.CapabilityKind) {
	if e.IsValid() {
		v = e.capability
	}
	return v
}
func (e *OperationCompletedEvent) Duration() (v algebraic.Duration) {
	if e.IsValid() {
		v = e.duration
	}
	return v
}
func (e *OperationCompletedEvent) Outcome() (v algebraic.Option[execution.ExecutionOutcome]) {
	if e.IsValid() {
		v = e.outcome
	}
	return v
}
func (e *OperationCompletedEvent) Succeeded() bool { return e.IsValid() && e.succeeded }
func (e *OperationCompletedEvent) Code() string {
	if !e.IsValid() {
		return ""
	}
	return e.code
}
func (e *OperationCompletedEvent) Message() string {
	if !e.IsValid() {
		return ""
	}
	return e.message
}
func (e *OutputChunkEvent) Stream() OutputStreamKind {
	if !e.IsValid() {
		return OutputStreamInvalid
	}
	return e.stream
}
func (e *OutputChunkEvent) ChunkIndex() uint64 {
	if !e.IsValid() {
		return 0
	}
	return e.chunkIndex
}
func (e *OutputChunkEvent) Data() []byte {
	if !e.IsValid() {
		return nil
	}
	return bytes.Clone(e.data)
}
func (e *OutputChunkEvent) Truncated() bool { return e.IsValid() && e.truncated }
func (e *StepEvent) PlaybookID() (v algebraic.Option[playbook.PlaybookID]) {
	if e.IsValid() {
		v = e.playbookID
	}
	return v
}
func (e *StepEvent) StepID() (v playbook.StepID) {
	if e.IsValid() {
		v = e.stepID
	}
	return v
}
func (e *StepEvent) Status() (v playbook.StepStatus) {
	if e.IsValid() {
		v = e.status
	}
	return v
}
func (e *StepEvent) Duration() (v algebraic.Duration) {
	if e.IsValid() {
		v = e.duration
	}
	return v
}
func (e *StepEvent) Outcome() (v algebraic.Option[execution.ExecutionOutcome]) {
	if e.IsValid() {
		v = e.outcome
	}
	return v
}
func (e *StepEvent) Message() string {
	if !e.IsValid() {
		return ""
	}
	return e.message
}
func (e *FSMTransitionEvent) Machine() FSMMachineKind {
	if !e.IsValid() {
		return FSMMachineInvalid
	}
	return e.machine
}
func (e *FSMTransitionEvent) FromState() string {
	if !e.IsValid() {
		return ""
	}
	return e.fromState
}
func (e *FSMTransitionEvent) ToState() string {
	if !e.IsValid() {
		return ""
	}
	return e.toState
}
func (e *FSMTransitionEvent) EventName() string {
	if !e.IsValid() {
		return ""
	}
	return e.eventName
}
func (e *FSMTransitionEvent) Detail() string {
	if !e.IsValid() {
		return ""
	}
	return e.detail
}
func (e *FSMTransitionEvent) Terminal() bool { return e.IsValid() && e.terminal }
func (e *ApprovalChallengeEvent) Envelope() (v security.ApprovalEnvelope) {
	if e.IsValid() {
		v = e.envelope
	}
	return v
}
func (e *ApprovalChallengeEvent) Phase() (v fsm.ApprovalPhase) {
	if e.IsValid() {
		v = e.phase
	}
	return v
}
func (e *ApprovalChallengeEvent) Escalated() bool { return e.IsValid() && e.escalated }
func (e *ApprovalChallengeEvent) Reason() string {
	if !e.IsValid() {
		return ""
	}
	return e.reason
}
func (e *TransferProgressEvent) TransferID() (v security.OperationID) {
	if e.IsValid() {
		v = e.transferID
	}
	return v
}
func (e *TransferProgressEvent) Direction() (v fsm.TransferDirection) {
	if e.IsValid() {
		v = e.direction
	}
	return v
}
func (e *TransferProgressEvent) BytesTransferred() uint64 {
	if !e.IsValid() {
		return 0
	}
	return e.bytesTransferred
}
func (e *TransferProgressEvent) TotalBytes() uint64 {
	if !e.IsValid() {
		return 0
	}
	return e.totalBytes
}
func (e *TransferProgressEvent) ChunksCompleted() uint64 {
	if !e.IsValid() {
		return 0
	}
	return e.chunksCompleted
}
func (e *TransferProgressEvent) Elapsed() (v algebraic.Duration) {
	if e.IsValid() {
		v = e.elapsed
	}
	return v
}
func (e *TransferProgressEvent) RateBytesPerSec() uint64 {
	if !e.IsValid() {
		return 0
	}
	return e.rateBytesPerSec
}
func (e *TransferProgressEvent) Stage() string {
	if !e.IsValid() {
		return ""
	}
	return e.stage
}
func (e *TransferProgressEvent) FilePath() string {
	if !e.IsValid() {
		return ""
	}
	return e.filePath
}
func (e *TransferProgressEvent) FileBytesTransferred() uint64 {
	if !e.IsValid() {
		return 0
	}
	return e.fileBytesTransferred
}
func (e *TransferProgressEvent) FileTotalBytes() uint64 {
	if !e.IsValid() {
		return 0
	}
	return e.fileTotalBytes
}
func (e *TransferProgressEvent) FilesCompleted() uint32 {
	if !e.IsValid() {
		return 0
	}
	return e.filesCompleted
}
func (e *TransferProgressEvent) FilesTotal() uint32 {
	if !e.IsValid() {
		return 0
	}
	return e.filesTotal
}
func (e *MetricSampleEvent) MetricName() string {
	if !e.IsValid() {
		return ""
	}
	return e.metricName
}
func (e *MetricSampleEvent) Unit() string {
	if !e.IsValid() {
		return ""
	}
	return e.unit
}
func (e *MetricSampleEvent) Value() float64 {
	if !e.IsValid() {
		return 0
	}
	return e.value
}
func (e *MetricSampleEvent) Interval() (v algebraic.Duration) {
	if e.IsValid() {
		v = e.interval
	}
	return v
}
func (e *MetricSampleEvent) Labels() map[string]string {
	if !e.IsValid() {
		return nil
	}
	return cloneStringMap(e.labels)
}
func (e *AuditRecordEvent) Stage() AuditStage {
	if !e.IsValid() {
		return AuditStageInvalid
	}
	return e.stage
}
func (e *AuditRecordEvent) ProcessInstanceID() string {
	if !e.IsValid() {
		return ""
	}
	return e.processInstanceID
}
func (e *AuditRecordEvent) Capability() (v security.CapabilityKind) {
	if e.IsValid() {
		v = e.capability
	}
	return v
}
func (e *AuditRecordEvent) Decision() security.GuardrailDecision {
	if !e.IsValid() {
		return security.NewDecisionDenyWithCode("invalid_audit_event", "audit event is invalid")
	}
	return security.NormalizeDecision(e.decision)
}
func (e *AuditRecordEvent) Risk() (v security.RiskLevel) {
	if e.IsValid() {
		v = e.risk
	}
	return v
}
func (e *AuditRecordEvent) Binding() (v algebraic.Option[security.OperationBinding]) {
	if e.IsValid() {
		v = e.binding
	}
	return v
}
func (e *AuditRecordEvent) Outcome() (v algebraic.Option[execution.ExecutionOutcome]) {
	if e.IsValid() {
		v = e.outcome
	}
	return v
}
func (e *AuditRecordEvent) Duration() (v algebraic.Duration) {
	if e.IsValid() {
		v = e.duration
	}
	return v
}
func (e *AuditRecordEvent) Reason() string {
	if !e.IsValid() {
		return ""
	}
	return e.reason
}
func (e *PoolStateEvent) Action() PoolEventAction {
	if !e.IsValid() {
		return PoolActionInvalid
	}
	return e.action
}
func (e *PoolStateEvent) PlanDigest() (v algebraic.Option[plan.PlanDigest]) {
	if e.IsValid() {
		v = e.planDigest
	}
	return v
}
func (e *PoolStateEvent) HopDigest() (v algebraic.Option[plan.HopDigest]) {
	if e.IsValid() {
		v = e.hopDigest
	}
	return v
}
func (e *PoolStateEvent) Endpoint() (v algebraic.Option[netaddr.Endpoint]) {
	if e.IsValid() {
		v = e.endpoint
	}
	return v
}
func (e *PoolStateEvent) HandleKind() (v algebraic.Option[plan.HandleKindCode]) {
	if e.IsValid() {
		v = e.handleKind
	}
	return v
}
func (e *PoolStateEvent) HandleID() (v algebraic.Option[plan.HandleID]) {
	if e.IsValid() {
		v = e.handleID
	}
	return v
}
func (e *PoolStateEvent) Generation() uint64 {
	if !e.IsValid() {
		return 0
	}
	return e.generation
}
func (e *PoolStateEvent) ActiveLeases() uint32 {
	if !e.IsValid() {
		return 0
	}
	return e.activeLeases
}
func (e *PoolStateEvent) Latency() (v algebraic.Duration) {
	if e.IsValid() {
		v = e.latency
	}
	return v
}
func (e *PoolStateEvent) Detail() string {
	if !e.IsValid() {
		return ""
	}
	return e.detail
}
func (e *DiagnosticEvent) Scope() DiagnosticScope {
	if !e.IsValid() {
		return DiagnosticScopeInvalid
	}
	return e.scope
}
func (e *DiagnosticEvent) Severity() Severity {
	if !e.IsValid() {
		return SeverityInvalid
	}
	return e.severity
}
func (e *DiagnosticEvent) Code() string {
	if !e.IsValid() {
		return ""
	}
	return e.code
}
func (e *DiagnosticEvent) Message() string {
	if !e.IsValid() {
		return ""
	}
	return e.message
}
func (e *DiagnosticEvent) Attrs() map[string]string {
	if !e.IsValid() {
		return nil
	}
	return cloneStringMap(e.attrs)
}
func (e *BusDroppedEvent) Scope() DiagnosticScope {
	if !e.IsValid() {
		return DiagnosticScopeInvalid
	}
	return e.scope
}
func (e *BusDroppedEvent) DroppedTotal() uint64 {
	if !e.IsValid() {
		return 0
	}
	return e.droppedTotal
}
func (e *BusDroppedEvent) DroppedDelta() uint64 {
	if !e.IsValid() {
		return 0
	}
	return e.droppedDelta
}
func (e *BusDroppedEvent) Reason() string {
	if !e.IsValid() {
		return ""
	}
	return e.reason
}

func EqualEvent(a, b Event) bool {
	if a == nil || b == nil || !a.IsValid() || !b.IsValid() || !a.Meta().Equal(b.Meta()) {
		return false
	}
	switch va := a.(type) {
	case *OperationStartedEvent:
		vb, ok := b.(*OperationStartedEvent)
		return ok && va.capability == vb.capability && va.tool == vb.tool && va.action == vb.action && equalOptComparable(va.planDigest, vb.planDigest) && va.sum == vb.sum
	case *OperationCompletedEvent:
		vb, ok := b.(*OperationCompletedEvent)
		return ok && va.capability == vb.capability && va.duration.Equal(vb.duration) &&
			equalOptOutcome(va.outcome, vb.outcome) && va.succeeded == vb.succeeded && va.code == vb.code && va.message == vb.message
	case *OutputChunkEvent:
		vb, ok := b.(*OutputChunkEvent)
		return ok && va.stream == vb.stream && va.chunkIndex == vb.chunkIndex && va.truncated == vb.truncated && bytes.Equal(va.data, vb.data)
	case *StepEvent:
		vb, ok := b.(*StepEvent)
		return ok && equalOptComparable(
			va.playbookID,
			vb.playbookID,
		) && va.stepID.Equal(vb.stepID) && va.status == vb.status && va.duration.Equal(vb.duration) && equalOptOutcome(va.outcome, vb.outcome) && va.message == vb.message
	case *FSMTransitionEvent:
		vb, ok := b.(*FSMTransitionEvent)
		return ok && va.machine == vb.machine && va.fromState == vb.fromState && va.toState == vb.toState && va.eventName == vb.eventName && va.detail == vb.detail && va.terminal == vb.terminal
	case *ApprovalChallengeEvent:
		vb, ok := b.(*ApprovalChallengeEvent)
		return ok && va.envelope.Equal(vb.envelope) && va.phase == vb.phase && va.escalated == vb.escalated && va.reason == vb.reason
	case *TransferProgressEvent:
		vb, ok := b.(*TransferProgressEvent)
		return ok && equalTransferProgressEvent(va, vb)
	case *MetricSampleEvent:
		vb, ok := b.(*MetricSampleEvent)
		return ok && va.metricName == vb.metricName && va.unit == vb.unit && va.value == vb.value && va.interval.Equal(vb.interval) && maps.Equal(va.labels, vb.labels)
	case *AuditRecordEvent:
		vb, ok := b.(*AuditRecordEvent)
		return ok && va.stage == vb.stage && va.processInstanceID == vb.processInstanceID && va.capability == vb.capability && security.EqualDecision(
			va.decision,
			vb.decision,
		) && va.risk == vb.risk && equalOptComparable(va.binding, vb.binding) && equalOptOutcome(va.outcome, vb.outcome) && va.duration.Equal(vb.duration) && va.reason == vb.reason
	case *PoolStateEvent:
		vb, ok := b.(*PoolStateEvent)
		return ok && equalPoolStateEvent(va, vb)
	case *DiagnosticEvent:
		vb, ok := b.(*DiagnosticEvent)
		return ok && va.scope == vb.scope && va.severity == vb.severity && va.code == vb.code && va.message == vb.message && maps.Equal(va.attrs, vb.attrs)
	case *BusDroppedEvent:
		vb, ok := b.(*BusDroppedEvent)
		return ok && va.scope == vb.scope && va.droppedTotal == vb.droppedTotal && va.droppedDelta == vb.droppedDelta && va.reason == vb.reason
	default:
		return false
	}
}

func requireOpMeta(meta EventMeta) error {
	if !meta.IsValid() || meta.OperationID().IsNone() {
		return fmt.Errorf("%w: operation_id is required", ErrInvalidEventMeta)
	}
	return nil
}

func approvalOpMatches(meta EventMeta, env security.ApprovalEnvelope) bool {
	opID, ok := meta.OperationID().Get()
	return ok && opID.Equal(env.OperationID())
}

func completedOutcomeConsistent(succeeded bool, opt algebraic.Option[execution.ExecutionOutcome]) bool {
	out, ok := opt.Get()
	if !ok {
		return true
	}
	if out == nil || !out.IsValid() {
		return false
	}
	switch v := out.(type) {
	case *execution.OutcomeUnknown, *execution.OutcomeNotStarted:
		return !succeeded
	case *execution.OutcomeCompleted:
		return succeeded == v.Succeeded()
	default:
		return false
	}
}

func validateCompletedOutcomeConsistency(succeeded bool, opt algebraic.Option[execution.ExecutionOutcome]) error {
	if !completedOutcomeConsistent(succeeded, opt) {
		return fmt.Errorf("%w: event status conflicts with execution outcome", ErrInvalidEvent)
	}
	return nil
}

func stepOutcomeConsistent(status playbook.StepStatus, opt algebraic.Option[execution.ExecutionOutcome]) bool {
	out, ok := opt.Get()
	if !ok {
		return true
	}
	if out == nil || !out.IsValid() {
		return false
	}
	switch v := out.(type) {
	case *execution.OutcomeUnknown:
		return status == playbook.StepStatusOutcomeUnknown
	case *execution.OutcomeNotStarted:
		return status == playbook.StepStatusFailed || status == playbook.StepStatusAborted
	case *execution.OutcomeCompleted:
		if v.Succeeded() {
			return status == playbook.StepStatusSucceeded || status == playbook.StepStatusChanged
		}
		return status == playbook.StepStatusFailed || status == playbook.StepStatusAborted
	default:
		return false
	}
}

func validateStepOutcomeConsistency(status playbook.StepStatus, opt algebraic.Option[execution.ExecutionOutcome]) error {
	if !stepOutcomeConsistent(status, opt) {
		return fmt.Errorf("%w: event status conflicts with execution outcome", ErrInvalidEvent)
	}
	return nil
}

func auditStageDecisionOK(stage AuditStage, dec security.GuardrailDecision) bool {
	if dec == nil || !dec.IsValid() {
		return false
	}
	switch stage {
	case AuditStageAuthorized, AuditStageFinalized, AuditStageAbortedByCrash:
		return dec.Kind() != security.DecisionKindDeny
	case AuditStageDenied:
		return dec.Kind() != security.DecisionKindAllow
	case AuditStageHalted:
		return dec.Kind() == security.DecisionKindDeny
	case AuditStageNeedApproval:
		return dec.Kind() == security.DecisionKindNeedApproval
	default:
		return false
	}
}

func auditCrossFieldsValid(
	stage AuditStage,
	capKind security.CapabilityKind,
	dec security.GuardrailDecision,
	binding algebraic.Option[security.OperationBinding],
	outcome algebraic.Option[execution.ExecutionOutcome],
) bool {
	if !auditStageDecisionOK(stage, dec) || optOutcomeInvalid(outcome) {
		return false
	}
	b, hasB := binding.Get()
	if hasB && (!b.IsValid() || b.Capability() != capKind) {
		return false
	}
	if !hasB && (stage == AuditStageAuthorized || stage == AuditStageFinalized || stage == AuditStageAbortedByCrash) {
		return false
	}
	return true
}

func decisionKindText(dec security.GuardrailDecision) string {
	if dec == nil {
		return "invalid"
	}
	return dec.Kind().String()
}

func validateAuditOptionals(
	stage AuditStage,
	capKind security.CapabilityKind,
	dec security.GuardrailDecision,
	binding algebraic.Option[security.OperationBinding],
	outcome algebraic.Option[execution.ExecutionOutcome],
) error {
	if !auditStageDecisionOK(stage, dec) {
		return fmt.Errorf("%w: audit stage %s conflicts with decision %s", ErrInvalidEvent, stage.String(), decisionKindText(dec))
	}
	b, hasB := binding.Get()
	if hasB && (!b.IsValid() || b.Capability() != capKind) {
		return fieldErr(ErrInvalidEvent, "binding")
	}
	if !hasB && (stage == AuditStageAuthorized || stage == AuditStageFinalized || stage == AuditStageAbortedByCrash) {
		return fmt.Errorf("%w: binding is required", ErrInvalidEvent)
	}
	if optOutcomeInvalid(outcome) {
		return fieldErr(ErrInvalidEvent, "outcome")
	}
	return nil
}

func equalTransferProgressEvent(a, b *TransferProgressEvent) bool {
	return a.transferID.Equal(b.transferID) && a.direction == b.direction &&
		a.bytesTransferred == b.bytesTransferred && a.totalBytes == b.totalBytes &&
		a.chunksCompleted == b.chunksCompleted && a.elapsed.Equal(b.elapsed) &&
		a.rateBytesPerSec == b.rateBytesPerSec && a.stage == b.stage &&
		a.filePath == b.filePath && a.fileBytesTransferred == b.fileBytesTransferred &&
		a.fileTotalBytes == b.fileTotalBytes && a.filesCompleted == b.filesCompleted &&
		a.filesTotal == b.filesTotal
}

func equalPoolStateEvent(a, b *PoolStateEvent) bool {
	return a.action == b.action && equalOptComparable(a.planDigest, b.planDigest) && equalOptComparable(a.hopDigest, b.hopDigest) &&
		equalOptComparable(a.endpoint, b.endpoint) && equalOptVal(a.handleKind, b.handleKind) &&
		equalOptComparable(a.handleID, b.handleID) && a.generation == b.generation &&
		a.activeLeases == b.activeLeases && a.latency.Equal(b.latency) && a.detail == b.detail
}
