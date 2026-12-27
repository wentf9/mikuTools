package execution

import (
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"fmt"
)

type exitStatusWire struct {
	Kind       *ExitStatusKind `json:"kind"`
	Code       *int32          `json:"code,omitzero"`
	Signal     string          `json:"signal,omitzero"`
	CoreDumped bool            `json:"core_dumped,omitzero"`
	Message    string          `json:"message,omitzero"`
	Reason     string          `json:"reason,omitzero"`
}

func MarshalExitStatusTo(enc *jsontext.Encoder, status ExitStatus) error {
	if enc == nil {
		return ErrNilWriter
	}
	w, err := encodeExitStatusWire(status)
	if err != nil {
		return err
	}
	return jsonv2.MarshalEncode(enc, w)
}

func UnmarshalExitStatusFrom(dec *jsontext.Decoder) (ExitStatus, error) {
	var w exitStatusWire
	if err := decodeJSONNoNull(dec, &w, ErrInvalidExitStatus); err != nil {
		return nil, err
	}
	res, err := decodeExitStatusWire(w)
	if err != nil {
		return nil, err
	}
	return res, nil
}

func (e ExitCode) MarshalJSONTo(enc *jsontext.Encoder) error    { return MarshalExitStatusTo(enc, &e) }
func (e ExitSignal) MarshalJSONTo(enc *jsontext.Encoder) error  { return MarshalExitStatusTo(enc, &e) }
func (e ExitUnknown) MarshalJSONTo(enc *jsontext.Encoder) error { return MarshalExitStatusTo(enc, &e) }

func encodeExitStatusWire(s ExitStatus) (exitStatusWire, error) {
	if s == nil || !s.IsValid() {
		return exitStatusWire{}, ErrInvalidExitStatus
	}
	switch v := s.(type) {
	case *ExitCode:
		k, code := ExitStatusKindCode, v.code
		return exitStatusWire{Kind: &k, Code: &code}, nil
	case *ExitSignal:
		k := ExitStatusKindSignal
		return exitStatusWire{
			Kind: &k, Signal: v.signal,
			CoreDumped: v.coreDumped, Message: v.message,
		}, nil
	case *ExitUnknown:
		k := ExitStatusKindUnknown
		return exitStatusWire{Kind: &k, Reason: v.reason}, nil
	default:
		return exitStatusWire{}, ErrInvalidExitStatus
	}
}

func decodeExitStatusWire(w exitStatusWire) (ExitStatus, error) {
	if w.Kind == nil {
		return nil, fmt.Errorf("%w: missing required field exit_status.kind", ErrInvalidExitStatus)
	}
	switch *w.Kind {
	case ExitStatusKindCode:
		if w.Code == nil || w.Signal != "" || w.CoreDumped || w.Message != "" || w.Reason != "" {
			return nil, fmt.Errorf("%w: invalid field combination for variant code", ErrInvalidExitStatus)
		}
		return NewExitCode(*w.Code), nil
	case ExitStatusKindSignal:
		if w.Code != nil || w.Reason != "" || w.Signal == "" {
			return nil, fmt.Errorf("%w: invalid field combination for variant signal", ErrInvalidExitStatus)
		}
		res, err := NewExitSignal(w.Signal, w.CoreDumped, w.Message)
		if err != nil {
			return nil, err
		}
		return res, nil
	case ExitStatusKindUnknown:
		if w.Code != nil || w.Signal != "" || w.CoreDumped || w.Message != "" {
			return nil, fmt.Errorf("%w: invalid field combination for variant unknown", ErrInvalidExitStatus)
		}
		return NewExitUnknown(w.Reason), nil
	default:
		return nil, fmt.Errorf("%w: unknown exit_status.kind: %d", ErrInvalidExitStatus, uint64(*w.Kind))
	}
}

type outcomeWire struct {
	Kind       *OutcomeKind    `json:"kind"`
	StartPhase *StartPhase     `json:"start_phase,omitzero"`
	ExecPhase  *ExecPhase      `json:"exec_phase,omitzero"`
	Code       string          `json:"code,omitzero"`
	Reason     string          `json:"reason,omitzero"`
	ExitStatus *exitStatusWire `json:"exit_status,omitzero"`
	Truncated  bool            `json:"truncated,omitzero"`
}

func MarshalOutcomeTo(enc *jsontext.Encoder, outcome ExecutionOutcome) error {
	if enc == nil {
		return ErrNilWriter
	}
	w, err := encodeOutcomeWire(outcome)
	if err != nil {
		return err
	}
	return jsonv2.MarshalEncode(enc, w)
}

func UnmarshalOutcomeFrom(dec *jsontext.Decoder) (ExecutionOutcome, error) {
	var w outcomeWire
	if err := decodeJSONNoNull(dec, &w, ErrInvalidExecutionOutcome); err != nil {
		return nil, err
	}
	res, err := decodeOutcomeWire(w)
	if err != nil {
		return nil, err
	}
	return res, nil
}

func (o OutcomeNotStarted) MarshalJSONTo(enc *jsontext.Encoder) error {
	return MarshalOutcomeTo(enc, &o)
}
func (o OutcomeCompleted) MarshalJSONTo(enc *jsontext.Encoder) error {
	return MarshalOutcomeTo(enc, &o)
}
func (o OutcomeUnknown) MarshalJSONTo(enc *jsontext.Encoder) error {
	return MarshalOutcomeTo(enc, &o)
}

func encodeOutcomeWire(o ExecutionOutcome) (outcomeWire, error) {
	if o == nil || !o.IsValid() {
		return outcomeWire{}, ErrInvalidExecutionOutcome
	}
	switch v := o.(type) {
	case *OutcomeNotStarted:
		k, ph := OutcomeKindNotStarted, v.phase
		return outcomeWire{
			Kind: &k, StartPhase: &ph,
			Code: v.code, Reason: v.reason,
		}, nil
	case *OutcomeCompleted:
		ew, err := encodeExitStatusWire(v.status)
		if err != nil {
			return outcomeWire{}, err
		}
		k := OutcomeKindCompleted
		return outcomeWire{
			Kind: &k, ExitStatus: &ew,
			Truncated: v.truncated,
		}, nil
	case *OutcomeUnknown:
		k, ph := OutcomeKindUnknown, v.phase
		return outcomeWire{
			Kind: &k, ExecPhase: &ph,
			Code: v.code, Reason: v.reason,
		}, nil
	default:
		return outcomeWire{}, ErrInvalidExecutionOutcome
	}
}

func decodeOutcomeWire(w outcomeWire) (ExecutionOutcome, error) {
	if w.Kind == nil {
		return nil, fmt.Errorf("%w: missing required field outcome.kind", ErrInvalidExecutionOutcome)
	}
	switch *w.Kind {
	case OutcomeKindNotStarted:
		return decodeNotStartedWire(w)
	case OutcomeKindCompleted:
		return decodeCompletedWire(w)
	case OutcomeKindUnknown:
		return decodeUnknownWire(w)
	default:
		return nil, fmt.Errorf("%w: unknown outcome.kind: %d", ErrInvalidExecutionOutcome, uint64(*w.Kind))
	}
}

func decodeNotStartedWire(w outcomeWire) (ExecutionOutcome, error) {
	if w.StartPhase == nil || w.ExecPhase != nil || w.ExitStatus != nil || w.Truncated {
		return nil, fmt.Errorf("%w: invalid field combination for variant not_started", ErrInvalidExecutionOutcome)
	}
	res, err := NewOutcomeNotStarted(*w.StartPhase, w.Code, w.Reason)
	if err != nil {
		return nil, err
	}
	return res, nil
}

func decodeCompletedWire(w outcomeWire) (ExecutionOutcome, error) {
	if w.ExitStatus == nil || w.StartPhase != nil || w.ExecPhase != nil || w.Code != "" || w.Reason != "" {
		return nil, fmt.Errorf("%w: invalid field combination for variant completed", ErrInvalidExecutionOutcome)
	}
	st, err := decodeExitStatusWire(*w.ExitStatus)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidExecutionOutcome, err)
	}
	res, err := NewOutcomeCompleted(st, w.Truncated)
	if err != nil {
		return nil, err
	}
	return res, nil
}

func decodeUnknownWire(w outcomeWire) (ExecutionOutcome, error) {
	if w.ExecPhase == nil || w.StartPhase != nil || w.ExitStatus != nil || w.Truncated {
		return nil, fmt.Errorf("%w: invalid field combination for variant unknown", ErrInvalidExecutionOutcome)
	}
	res, err := NewOutcomeUnknown(*w.ExecPhase, w.Code, w.Reason)
	if err != nil {
		return nil, err
	}
	return res, nil
}
