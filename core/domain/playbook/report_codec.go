package playbook

import (
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"slices"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/domain/execution"
	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/domain/inventory"
	"github.com/wentf9/xops-cli/core/domain/security"
)

type (
	outcomeFieldWire struct{ outcome execution.ExecutionOutcome }
	stepRecordWire   struct {
		NodeID        *inventory.NodeID                    `json:"node_id"`
		StepID        *StepID                              `json:"step_id"`
		Status        *StepStatus                          `json:"status"`
		Outcome       *outcomeFieldWire                    `json:"outcome,omitzero"`
		Duration      algebraic.Option[algebraic.Duration] `json:"duration"`
		Message       string                               `json:"message,omitzero"`
		StdoutPreview string                               `json:"stdout_preview,omitzero"`
		StderrPreview string                               `json:"stderr_preview,omitzero"`
	}
	nodeReportWire struct {
		NodeID            *inventory.NodeID                    `json:"node_id"`
		Status            *NodeStatus                          `json:"status"`
		Steps             []StepExecutionRecord                `json:"steps"`
		Counts            *StepCounts                          `json:"counts"`
		TotalDuration     algebraic.Option[algebraic.Duration] `json:"total_duration"`
		HasUnknownOutcome *bool                                `json:"has_unknown_outcome"`
	}
	playbookReportWire struct {
		PlaybookID        *PlaybookID      `json:"playbook_id"`
		PlaybookDigest    *security.Digest `json:"playbook_digest"`
		Status            *NodeStatus      `json:"status"`
		Nodes             []NodeReport     `json:"nodes"`
		StepCounts        *StepCounts      `json:"step_counts"`
		HasUnknownOutcome *bool            `json:"has_unknown_outcome"`
	}
)

func (o outcomeFieldWire) MarshalJSONTo(enc *jsontext.Encoder) error {
	return execution.MarshalOutcomeTo(enc, o.outcome)
}

func (o *outcomeFieldWire) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	val, err := execution.UnmarshalOutcomeFrom(dec)
	if err != nil {
		o.outcome = nil
		return err
	}
	o.outcome = val
	return nil
}

func (r StepExecutionRecord) MarshalJSONTo(enc *jsontext.Encoder) error {
	if !r.IsValid() {
		return ErrInvalidStepRecord
	}
	var ow *outcomeFieldWire
	if o, ok := r.outcome.Get(); ok {
		ow = &outcomeFieldWire{o}
	}
	return jsonv2.MarshalEncode(enc, stepRecordWire{
		NodeID:        &r.nodeID,
		StepID:        &r.stepID,
		Status:        &r.status,
		Outcome:       ow,
		Duration:      algebraic.Some(r.duration),
		Message:       r.message,
		StdoutPreview: r.stdoutPreview,
		StderrPreview: r.stderrPreview,
	})
}

func (r *StepExecutionRecord) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	if r == nil || dec == nil {
		return ErrNilReceiver
	}
	*r = StepExecutionRecord{}
	var w stepRecordWire
	if err := decodeJSONStrict(dec, &w, ErrInvalidStepRecord); err != nil {
		return err
	}
	dur, okDur := w.Duration.Get()
	if w.NodeID == nil || w.StepID == nil || w.Status == nil || !okDur {
		return domi18n.EF(ErrInvalidStepRecord, domi18n.KeyCommonJSONMissingField, domi18n.Str("field", "node_id/step_id/status/duration"))
	}
	var outOpt algebraic.Option[execution.ExecutionOutcome]
	if w.Outcome != nil {
		outOpt = algebraic.Some(w.Outcome.outcome)
	}
	parsed, err := NewStepExecutionRecord(StepExecutionRecordSpec{
		NodeID:        *w.NodeID,
		StepID:        *w.StepID,
		Status:        *w.Status,
		Outcome:       outOpt,
		Duration:      dur,
		Message:       w.Message,
		StdoutPreview: w.StdoutPreview,
		StderrPreview: w.StderrPreview,
	})
	if err == nil {
		*r = parsed
	}
	return err
}

func (r NodeReport) MarshalJSONTo(enc *jsontext.Encoder) error {
	if !r.IsValid() {
		return ErrEmptyReport
	}
	return jsonv2.MarshalEncode(enc, nodeReportWire{
		&r.nodeID, &r.status, r.steps,
		&r.counts, algebraic.Some(r.totalDuration), &r.hasUnknownOutcome,
	})
}

func (r *NodeReport) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	if r == nil || dec == nil {
		return ErrNilReceiver
	}
	*r = NodeReport{}
	var w nodeReportWire
	if err := decodeJSONStrict(dec, &w, ErrEmptyReport); err != nil {
		return err
	}
	parsed, err := decodeNodeReportWire(w)
	if err == nil {
		*r = parsed
	}
	return err
}

func decodeNodeReportWire(w nodeReportWire) (NodeReport, error) {
	totalDur, okDur := w.TotalDuration.Get()
	if w.NodeID == nil || w.Status == nil || w.Counts == nil || !okDur || w.HasUnknownOutcome == nil ||
		!w.NodeID.IsValid() || !w.Status.IsValid() || len(w.Steps) == 0 {
		return NodeReport{}, domi18n.EF(ErrEmptyReport, domi18n.KeyCommonJSONMissingField, domi18n.Str("field", "node_report"))
	}
	nodeID, status, counts, hasUnknown := *w.NodeID, *w.Status, *w.Counts, *w.HasUnknownOutcome
	reStatus, reDur, reUnknown := NodeStatusSucceeded, algebraic.ZeroDuration(), false
	var reCounts StepCounts
	seen := make(map[StepID]bool, len(w.Steps))
	for i, rec := range w.Steps {
		if !rec.IsValid() || !rec.nodeID.Equal(nodeID) || seen[rec.stepID] {
			return NodeReport{}, domi18n.EF(ErrInvalidStepRecord, domi18n.KeyCommonIndexInvalid, domi18n.Str("field", "steps"), domi18n.Int("index", i))
		}
		seen[rec.stepID] = true
		reStatus = JoinNodeStatus(reStatus, reCounts.addStatus(rec.status))
		if rec.IsOutcomeUnknown() {
			reStatus, reUnknown = NodeStatusOutcomeUnknown, true
		}
		nextDur, err := reDur.CheckedAdd(rec.duration)
		if err != nil {
			return NodeReport{}, domi18n.WrapS(ErrInvalidStepRecord, err, domi18n.KeyCommonFieldValueInvalid, domi18n.Str("field", "total_duration"))
		}
		reDur = nextDur
	}
	if reStatus != status || reCounts != counts || !reDur.Equal(totalDur) || reUnknown != hasUnknown {
		return NodeReport{}, domi18n.WrapSentinel(ErrOutcomeStatusMismatch, domi18n.E(domi18n.KeyCommonFieldValueInvalid, domi18n.Str("field", "node_report")))
	}
	return NodeReport{nodeID, status, slices.Clone(w.Steps), counts, totalDur, hasUnknown, true}, nil
}

func (r PlaybookReport) MarshalJSONTo(enc *jsontext.Encoder) error {
	if !r.IsValid() {
		return ErrEmptyReport
	}
	return jsonv2.MarshalEncode(enc, playbookReportWire{
		&r.playbookID, &r.playbookDigest, &r.status,
		r.nodes, &r.stepCounts, &r.hasUnknownOutcome,
	})
}

func (r *PlaybookReport) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	if r == nil || dec == nil {
		return ErrNilReceiver
	}
	*r = PlaybookReport{}
	var w playbookReportWire
	if err := decodeJSONStrict(dec, &w, ErrEmptyReport); err != nil {
		return err
	}
	parsed, err := decodePlaybookReportWire(w)
	if err == nil {
		*r = parsed
	}
	return err
}

func decodePlaybookReportWire(w playbookReportWire) (PlaybookReport, error) {
	if w.PlaybookID == nil || w.PlaybookDigest == nil || w.Status == nil || w.StepCounts == nil || w.HasUnknownOutcome == nil ||
		!w.PlaybookID.IsValid() || !w.PlaybookDigest.IsValid() || !w.Status.IsValid() || len(w.Nodes) == 0 {
		return PlaybookReport{}, domi18n.EF(ErrEmptyReport, domi18n.KeyCommonJSONMissingField, domi18n.Str("field", "playbook_report"))
	}
	pbID, pbDig, status, counts, hasUnknown := *w.PlaybookID, *w.PlaybookDigest, *w.Status, *w.StepCounts, *w.HasUnknownOutcome
	reStatus, reUnknown := NodeStatusSucceeded, false
	var reCounts StepCounts
	for i, nr := range w.Nodes {
		if !nr.IsValid() {
			return PlaybookReport{}, domi18n.EF(ErrEmptyReport, domi18n.KeyCommonIndexInvalid, domi18n.Str("field", "nodes"), domi18n.Int("index", i))
		}
		if i > 0 && w.Nodes[i-1].nodeID.Compare(nr.nodeID) >= 0 {
			return PlaybookReport{}, domi18n.EF(ErrDuplicateStepRecord, domi18n.KeyCommonDuplicateItem, domi18n.Str("kind", "node_id"), domi18n.BoundStr("value", nr.nodeID.String()))
		}
		reStatus = JoinNodeStatus(reStatus, nr.status)
		reCounts.merge(nr.counts)
		reUnknown = reUnknown || nr.hasUnknownOutcome
	}
	if reUnknown && reStatus != NodeStatusOutcomeUnknown {
		return PlaybookReport{}, domi18n.WrapSentinel(ErrOutcomeStatusMismatch, domi18n.E(domi18n.KeyCommonFieldValueInvalid, domi18n.Str("field", "has_unknown_outcome")))
	}
	if reStatus != status || reCounts != counts || reUnknown != hasUnknown {
		return PlaybookReport{}, domi18n.WrapSentinel(ErrOutcomeStatusMismatch, domi18n.E(domi18n.KeyCommonFieldValueInvalid, domi18n.Str("field", "playbook_report")))
	}
	return PlaybookReport{pbID, pbDig, status, slices.Clone(w.Nodes), counts, hasUnknown, true}, nil
}
