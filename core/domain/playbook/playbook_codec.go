package playbook

import (
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"strings"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/domain/execution"
	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/domain/inventory"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	"github.com/wentf9/xops-cli/core/domain/security"
)

type optActionWire struct {
	val *stepActionWire
	set bool
}

func (o optActionWire) IsZero() bool { return !o.set || o.val == nil }

func (o optActionWire) MarshalJSONTo(enc *jsontext.Encoder) error {
	if !o.set || o.val == nil {
		return enc.WriteToken(jsontext.Null)
	}
	return jsonv2.MarshalEncode(enc, o.val)
}

func (o *optActionWire) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	if o == nil || dec == nil {
		return ErrNilReceiver
	}
	o.val, o.set = nil, false
	var w stepActionWire
	if err := decodeJSONStrict(dec, &w, ErrInvalidStepAction); err != nil {
		return err
	}
	o.val, o.set = &w, true
	return nil
}

type (
	targetSelectorWire struct {
		All          bool               `json:"all,omitzero"`
		Nodes        []inventory.NodeID `json:"nodes,omitzero"`
		Tags         []inventory.Tag    `json:"tags,omitzero"`
		ExcludeNodes []inventory.NodeID `json:"exclude_nodes,omitzero"`
		ExcludeTags  []inventory.Tag    `json:"exclude_tags,omitzero"`
	}
	stepActionWire struct {
		Kind          *StepActionKind                      `json:"kind"`
		Command       string                               `json:"command,omitzero"`
		Source        *pathalg.LocalSourcePath             `json:"source,omitzero"`
		SymlinkPolicy *pathalg.SymlinkPolicy               `json:"symlink_policy,omitzero"`
		Dest          *pathalg.RemotePath                  `json:"dest,omitzero"`
		Args          []string                             `json:"args,omitzero"`
		Profile       *execution.LaunchProfile             `json:"profile,omitzero"`
		WorkDir       *pathalg.RemotePath                  `json:"work_dir,omitzero"`
		Env           map[string]string                    `json:"env,omitzero"`
		Timeout       algebraic.Option[algebraic.Duration] `json:"timeout,omitzero"`
		Privilege     *inventory.PrivilegePolicy           `json:"privilege,omitzero"`
		Vars          map[string]string                    `json:"vars,omitzero"`
		Mode          *FileMode                            `json:"mode,omitzero"`
		Overwrite     *bool                                `json:"overwrite,omitzero"`
		Atomic        *bool                                `json:"atomic,omitzero"`
		Check         optActionWire                        `json:"check,omitzero"`
		Action        optActionWire                        `json:"action,omitzero"`
		MaxRetries    *uint8                               `json:"max_retries,omitzero"`
	}
	stepWire struct {
		ID         *StepID                              `json:"id"`
		Name       string                               `json:"name,omitzero"`
		Action     optActionWire                        `json:"action"`
		OnError    *OnErrorPolicy                       `json:"on_error,omitzero"`
		WhenTags   []inventory.Tag                      `json:"when_tags,omitzero"`
		Retries    *uint8                               `json:"retries,omitzero"`
		RetryDelay algebraic.Option[algebraic.Duration] `json:"retry_delay,omitzero"`
	}
	playbookWire struct {
		Version     *uint32           `json:"version"`
		ID          *PlaybookID       `json:"id"`
		Name        *string           `json:"name"`
		Description string            `json:"description,omitzero"`
		OnError     *OnErrorPolicy    `json:"on_error"`
		Target      *TargetSelector   `json:"target"`
		Settings    *PlaybookSettings `json:"settings,omitzero"`
		Vars        map[string]string `json:"vars,omitzero"`
		Steps       []Step            `json:"steps"`
		Digest      *security.Digest  `json:"digest,omitzero"`
	}
)

func (s TargetSelector) MarshalJSONTo(enc *jsontext.Encoder) error {
	if !s.IsValid() {
		return ErrInvalidTargetSelector
	}
	return jsonv2.MarshalEncode(enc, targetSelectorWire{
		All: s.all, Nodes: s.nodes, Tags: s.tags, ExcludeNodes: s.excludeNodes, ExcludeTags: s.excludeTags,
	})
}

func (s *TargetSelector) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	if s == nil || dec == nil {
		return ErrNilReceiver
	}
	*s = TargetSelector{}
	var w targetSelectorWire
	if err := decodeJSONStrict(dec, &w, ErrInvalidTargetSelector); err != nil {
		return err
	}
	parsed, err := NewTargetSelector(TargetSelectorSpec(w))
	if err == nil {
		*s = parsed
	}
	return err
}

func MarshalStepActionTo(enc *jsontext.Encoder, action StepAction) error {
	if enc == nil {
		return ErrNilWriter
	}
	w, err := encodeStepActionWire(action, 0)
	if err != nil {
		return err
	}
	return jsonv2.MarshalEncode(enc, w)
}

func UnmarshalStepActionFrom(dec *jsontext.Decoder) (StepAction, error) {
	var w stepActionWire
	if err := decodeJSONStrict(dec, &w, ErrInvalidStepAction); err != nil {
		return nil, err
	}
	action, err := decodeStepActionWire(w, 0)
	if err != nil {
		return nil, err
	}
	return action, nil
}

func (s StepShell) MarshalJSONTo(enc *jsontext.Encoder) error    { return MarshalStepActionTo(enc, &s) }
func (s StepScript) MarshalJSONTo(enc *jsontext.Encoder) error   { return MarshalStepActionTo(enc, &s) }
func (s StepCopy) MarshalJSONTo(enc *jsontext.Encoder) error     { return MarshalStepActionTo(enc, &s) }
func (s StepTemplate) MarshalJSONTo(enc *jsontext.Encoder) error { return MarshalStepActionTo(enc, &s) }
func (s StepEnsure) MarshalJSONTo(enc *jsontext.Encoder) error   { return MarshalStepActionTo(enc, &s) }

func optProfilePtr(opt algebraic.Option[execution.LaunchProfile]) *execution.LaunchProfile {
	if v, ok := opt.Get(); ok {
		return &v
	}
	return nil
}

func optWorkDirPtr(opt algebraic.Option[pathalg.RemotePath]) *pathalg.RemotePath {
	if v, ok := opt.Get(); ok {
		return &v
	}
	return nil
}

func optPrivilegePtr(opt algebraic.Option[inventory.PrivilegePolicy]) *inventory.PrivilegePolicy {
	if v, ok := opt.Get(); ok {
		return &v
	}
	return nil
}

func optFileModePtr(opt algebraic.Option[FileMode]) *FileMode {
	if v, ok := opt.Get(); ok {
		return &v
	}
	return nil
}

func ptrProfileOpt(p *execution.LaunchProfile) algebraic.Option[execution.LaunchProfile] {
	if p != nil {
		return algebraic.Some(*p)
	}
	return algebraic.None[execution.LaunchProfile]()
}

func ptrWorkDirOpt(p *pathalg.RemotePath) algebraic.Option[pathalg.RemotePath] {
	if p != nil {
		return algebraic.Some(*p)
	}
	return algebraic.None[pathalg.RemotePath]()
}

func ptrPrivilegeOpt(p *inventory.PrivilegePolicy) algebraic.Option[inventory.PrivilegePolicy] {
	if p != nil {
		return algebraic.Some(*p)
	}
	return algebraic.None[inventory.PrivilegePolicy]()
}

func ptrFileModeOpt(p *FileMode) algebraic.Option[FileMode] {
	if p != nil {
		return algebraic.Some(*p)
	}
	return algebraic.None[FileMode]()
}

func encodeStepActionWire(a StepAction, depth int) (stepActionWire, error) {
	if a == nil || !a.IsValid() {
		return stepActionWire{}, ErrInvalidStepAction
	}
	if depth > 1 {
		return stepActionWire{}, ErrNestedEnsureForbidden
	}
	switch v := a.(type) {
	case *StepShell:
		k := StepActionKindShell
		return stepActionWire{
			Kind:      &k,
			Command:   v.command,
			Profile:   optProfilePtr(v.profile),
			WorkDir:   optWorkDirPtr(v.workDir),
			Env:       kvSliceToMap(v.env),
			Timeout:   v.timeout,
			Privilege: optPrivilegePtr(v.privilege),
		}, nil
	case *StepScript:
		k, src, sp := StepActionKindScript, v.source, v.symlinkPolicy
		return stepActionWire{
			Kind:          &k,
			Source:        &src,
			SymlinkPolicy: &sp,
			Args:          v.args,
			Profile:       optProfilePtr(v.profile),
			WorkDir:       optWorkDirPtr(v.workDir),
			Env:           kvSliceToMap(v.env),
			Timeout:       v.timeout,
			Privilege:     optPrivilegePtr(v.privilege),
		}, nil
	case *StepCopy:
		k, src, sp, dst := StepActionKindCopy, v.source, v.symlinkPolicy, v.dest
		return stepActionWire{
			Kind:          &k,
			Source:        &src,
			SymlinkPolicy: &sp,
			Dest:          &dst,
			Mode:          optFileModePtr(v.mode),
			Overwrite:     ptrTrue(v.overwrite),
			Atomic:        ptrTrue(v.atomic),
		}, nil
	case *StepTemplate:
		k, src, sp, dst := StepActionKindTemplate, v.source, v.symlinkPolicy, v.dest
		return stepActionWire{
			Kind:          &k,
			Source:        &src,
			SymlinkPolicy: &sp,
			Dest:          &dst,
			Vars:          kvSliceToMap(v.vars),
			Mode:          optFileModePtr(v.mode),
			Overwrite:     ptrTrue(v.overwrite),
			Atomic:        ptrTrue(v.atomic),
		}, nil
	case *StepEnsure:
		return encodeEnsureWire(v, depth)
	default:
		return stepActionWire{}, ErrInvalidStepAction
	}
}

func encodeEnsureWire(v *StepEnsure, depth int) (stepActionWire, error) {
	if depth > 0 {
		return stepActionWire{}, ErrNestedEnsureForbidden
	}
	cw, err := encodeStepActionWire(v.check, depth+1)
	if err != nil {
		return stepActionWire{}, err
	}
	aw, err := encodeStepActionWire(v.action, depth+1)
	if err != nil {
		return stepActionWire{}, err
	}
	k := StepActionKindEnsure
	w := stepActionWire{Kind: &k, Check: optActionWire{val: &cw, set: true}, Action: optActionWire{val: &aw, set: true}}
	if v.maxRetries > 0 {
		mr := v.maxRetries
		w.MaxRetries = &mr
	}
	return w, nil
}

func decodeStepActionWire(w stepActionWire, depth int) (StepAction, error) {
	if w.Kind == nil {
		return nil, domi18n.EF(ErrInvalidStepAction, domi18n.KeyCommonJSONMissingField, domi18n.Str("field", "action.kind"))
	}
	mask := stepActionFieldMask(w)
	switch *w.Kind {
	case StepActionKindShell:
		return decodeShellWire(w, mask)
	case StepActionKindScript:
		return decodeScriptWire(w, mask)
	case StepActionKindCopy:
		return decodeCopyWire(w, mask)
	case StepActionKindTemplate:
		return decodeTemplateWire(w, mask)
	case StepActionKindEnsure:
		return decodeEnsureWire(w, mask, depth)
	default:
		return nil, domi18n.EF(ErrInvalidStepAction, domi18n.KeyCommonUnknownValue, domi18n.Str("kind", "action.kind"), domi18n.Uint64("value", uint64(*w.Kind)))
	}
}

func ptrTrue(v bool) *bool {
	if v {
		b := true
		return &b
	}
	return nil
}

func derefBool(p *bool) bool { return p != nil && *p }

func derefUint8(p *uint8) uint8 {
	if p != nil {
		return *p
	}
	return 0
}

func derefSymlinkPolicy(p *pathalg.SymlinkPolicy) pathalg.SymlinkPolicy {
	if p != nil {
		return *p
	}
	return pathalg.SymlinkReject
}

func stepActionFieldMask(w stepActionWire) uint16 {
	return maskFlags(
		w.Command != "", w.Source != nil, w.SymlinkPolicy != nil, w.Dest != nil, w.Args != nil,
		w.Profile != nil || w.WorkDir != nil || w.Env != nil || w.Timeout.IsSome() || w.Privilege != nil,
		w.Vars != nil, w.Mode != nil || w.Overwrite != nil || w.Atomic != nil,
		w.Check.set || w.Action.set || w.MaxRetries != nil,
	)
}

func decodeShellWire(w stepActionWire, mask uint16) (StepAction, error) {
	const allowed = (1 << 0) | (1 << 5)
	if w.Command == "" {
		return nil, domi18n.EF(ErrInvalidStepAction, domi18n.KeyCommonJSONMissingField, domi18n.Str("field", "action.command"))
	}
	if mask&^allowed != 0 {
		return nil, domi18n.EF(ErrInvalidStepAction, domi18n.KeyCommonJSONVariantInvalid, domi18n.Str("variant", "shell"))
	}
	action, err := NewStepShell(StepShellSpec{
		Command: w.Command, Profile: ptrProfileOpt(w.Profile), WorkDir: ptrWorkDirOpt(w.WorkDir),
		Env: w.Env, Timeout: w.Timeout, Privilege: ptrPrivilegeOpt(w.Privilege),
	})
	if err != nil {
		return nil, err
	}
	return action, nil
}

func decodeScriptWire(w stepActionWire, mask uint16) (StepAction, error) {
	const allowed = (1 << 1) | (1 << 2) | (1 << 4) | (1 << 5)
	if w.Source == nil {
		return nil, domi18n.EF(ErrInvalidStepAction, domi18n.KeyCommonJSONMissingField, domi18n.Str("field", "action.source"))
	}
	if mask&^allowed != 0 {
		return nil, domi18n.EF(ErrInvalidStepAction, domi18n.KeyCommonJSONVariantInvalid, domi18n.Str("variant", "script"))
	}
	action, err := NewStepScript(StepScriptSpec{
		Source: *w.Source, SymlinkPolicy: derefSymlinkPolicy(w.SymlinkPolicy),
		Args: w.Args, Profile: ptrProfileOpt(w.Profile), WorkDir: ptrWorkDirOpt(w.WorkDir),
		Env: w.Env, Timeout: w.Timeout, Privilege: ptrPrivilegeOpt(w.Privilege),
	})
	if err != nil {
		return nil, err
	}
	return action, nil
}

func decodeCopyWire(w stepActionWire, mask uint16) (StepAction, error) {
	const allowed = (1 << 1) | (1 << 2) | (1 << 3) | (1 << 7)
	if w.Source == nil || w.Dest == nil {
		return nil, missingActionFieldsErr(w.Source != nil, "action.source", w.Dest != nil, "action.dest")
	}
	if mask&^allowed != 0 {
		return nil, domi18n.EF(ErrInvalidStepAction, domi18n.KeyCommonJSONVariantInvalid, domi18n.Str("variant", "copy"))
	}
	action, err := NewStepCopy(StepCopySpec{*w.Source, derefSymlinkPolicy(w.SymlinkPolicy), *w.Dest, ptrFileModeOpt(w.Mode), derefBool(w.Overwrite), derefBool(w.Atomic)})
	if err != nil {
		return nil, err
	}
	return action, nil
}

func decodeTemplateWire(w stepActionWire, mask uint16) (StepAction, error) {
	const allowed = (1 << 1) | (1 << 2) | (1 << 3) | (1 << 6) | (1 << 7)
	if w.Source == nil || w.Dest == nil {
		return nil, missingActionFieldsErr(w.Source != nil, "action.source", w.Dest != nil, "action.dest")
	}
	if mask&^allowed != 0 {
		return nil, domi18n.EF(ErrInvalidStepAction, domi18n.KeyCommonJSONVariantInvalid, domi18n.Str("variant", "template"))
	}
	action, err := NewStepTemplate(StepTemplateSpec{*w.Source, derefSymlinkPolicy(w.SymlinkPolicy), *w.Dest, w.Vars, ptrFileModeOpt(w.Mode), derefBool(w.Overwrite), derefBool(w.Atomic)})
	if err != nil {
		return nil, err
	}
	return action, nil
}

func decodeEnsureWire(w stepActionWire, mask uint16, depth int) (StepAction, error) {
	if depth > 0 {
		return nil, ErrNestedEnsureForbidden
	}
	hasCheck := w.Check.set && w.Check.val != nil
	hasAct := w.Action.set && w.Action.val != nil
	if !hasCheck || !hasAct {
		return nil, missingActionFieldsErr(hasCheck, "action.check", hasAct, "action.action")
	}
	if mask&^(1<<8) != 0 {
		return nil, domi18n.EF(ErrInvalidStepAction, domi18n.KeyCommonJSONVariantInvalid, domi18n.Str("variant", "ensure"))
	}
	check, err := decodeStepActionWire(*w.Check.val, depth+1)
	if err != nil {
		return nil, err
	}
	action, err := decodeStepActionWire(*w.Action.val, depth+1)
	if err != nil {
		return nil, err
	}
	ens, err := NewStepEnsure(StepEnsureSpec{check, action, derefUint8(w.MaxRetries)})
	if err != nil {
		return nil, err
	}
	return ens, nil
}

func missingActionFieldsErr(hasA bool, nameA string, hasB bool, nameB string) error {
	var missing []string
	if !hasA {
		missing = append(missing, nameA)
	}
	if !hasB {
		missing = append(missing, nameB)
	}
	return domi18n.EF(ErrInvalidStepAction, domi18n.KeyCommonJSONMissingField, domi18n.Str("field", strings.Join(missing, ", ")))
}

func (s Step) MarshalJSONTo(enc *jsontext.Encoder) error {
	if !s.IsValid() {
		return ErrInvalidStep
	}
	aw, err := encodeStepActionWire(s.action, 0)
	if err != nil {
		return err
	}
	var onErr *OnErrorPolicy
	if v, ok := s.onError.Get(); ok {
		onErr = &v
	}
	w := stepWire{
		ID: &s.id, Name: s.name, Action: optActionWire{val: &aw, set: true},
		OnError: onErr, WhenTags: s.whenTags, RetryDelay: s.retryDelay,
	}
	if s.retries > 0 {
		r := s.retries
		w.Retries = &r
	}
	return jsonv2.MarshalEncode(enc, w)
}

func (s *Step) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	if s == nil || dec == nil {
		return ErrNilReceiver
	}
	*s = Step{}
	var w stepWire
	if err := decodeJSONStrict(dec, &w, ErrInvalidStep); err != nil {
		return err
	}
	hasAction := w.Action.set && w.Action.val != nil
	if w.ID == nil || !hasAction {
		var missing []string
		if w.ID == nil {
			missing = append(missing, "step.id")
		}
		if !hasAction {
			missing = append(missing, "step.action")
		}
		return domi18n.EF(ErrInvalidStep, domi18n.KeyCommonJSONMissingField, domi18n.Str("field", strings.Join(missing, ", ")))
	}
	action, err := decodeStepActionWire(*w.Action.val, 0)
	if err != nil {
		return domi18n.WrapSentinel(ErrInvalidStep, err)
	}
	var onErr algebraic.Option[OnErrorPolicy]
	if w.OnError != nil {
		onErr = algebraic.Some(*w.OnError)
	}
	parsed, err := NewStep(StepSpec{
		ID: *w.ID, Name: w.Name, Action: action, OnError: onErr, WhenTags: w.WhenTags,
		Retries: derefUint8(w.Retries), RetryDelay: w.RetryDelay,
	})
	if err == nil {
		*s = parsed
	}
	return err
}

func (p Playbook) MarshalJSONTo(enc *jsontext.Encoder) error {
	if !p.IsValid() {
		return ErrInvalidPlaybook
	}
	var settings *PlaybookSettings
	if v, ok := p.settings.Get(); ok {
		settings = &v
	}
	return jsonv2.MarshalEncode(enc, playbookWire{
		Version: &p.version, ID: &p.id, Name: &p.name,
		Description: p.description, OnError: &p.onError, Target: &p.target,
		Settings: settings, Vars: p.Vars(), Steps: p.steps.Slice(), Digest: &p.snapshotDigest,
	})
}

func (p *Playbook) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	if p == nil || dec == nil {
		return ErrNilReceiver
	}
	*p = Playbook{}
	var w playbookWire
	if err := decodeJSONStrict(dec, &w, ErrInvalidPlaybook); err != nil {
		return err
	}
	parsed, err := buildPlaybookFromWire(w)
	if err == nil {
		*p = parsed
	}
	return err
}

func buildPlaybookFromWire(w playbookWire) (Playbook, error) {
	if missing := collectMissingTopFields(w.Version != nil, w.ID != nil, w.Name != nil, w.OnError != nil, w.Target != nil); len(missing) > 0 {
		return Playbook{}, domi18n.EF(ErrInvalidPlaybook, domi18n.KeyCommonJSONMissingField, domi18n.Str("field", strings.Join(missing, ", ")))
	}
	steps, err := algebraic.NonEmptyFromSlice(w.Steps)
	if err != nil {
		return Playbook{}, domi18n.WrapSentinel(ErrInvalidPlaybook, err)
	}
	var settings algebraic.Option[PlaybookSettings]
	if w.Settings != nil {
		settings = algebraic.Some(*w.Settings)
	}
	pb, err := NewPlaybook(PlaybookSpec{
		Version: *w.Version, ID: *w.ID, Name: *w.Name, Description: w.Description,
		OnError: *w.OnError, Target: *w.Target, Settings: settings, Vars: w.Vars, Steps: steps,
	})
	if err != nil {
		return Playbook{}, err
	}
	if w.Digest != nil && !w.Digest.Equal(pb.snapshotDigest) {
		return Playbook{}, ErrTamperedDigest
	}
	return pb, nil
}

func collectMissingTopFields(okV, okID, okN, okE, okT bool) []string {
	var missing []string
	if !okV {
		missing = append(missing, "version")
	}
	if !okID {
		missing = append(missing, "id")
	}
	if !okN {
		missing = append(missing, "name")
	}
	if !okE {
		missing = append(missing, "on_error")
	}
	if !okT {
		missing = append(missing, "target")
	}
	return missing
}
