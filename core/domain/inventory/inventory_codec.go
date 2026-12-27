package inventory

import (
	"encoding/json/jsontext"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/domain/execution"
	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/domain/netaddr"
	"github.com/wentf9/xops-cli/core/domain/option"
	"github.com/wentf9/xops-cli/core/domain/secret"
)

type (
	challengeRuleWire struct {
		Kind               ChallengeRuleKind                    `json:"kind"`
		Name               string                               `json:"name,omitzero"`
		PromptPattern      string                               `json:"prompt_pattern"`
		InstructionPattern string                               `json:"instruction_pattern,omitzero"`
		TOTPSecretRef      algebraic.Option[secret.Ref]         `json:"totp_secret_ref,omitzero"`
		SecretRef          algebraic.Option[secret.Ref]         `json:"secret_ref,omitzero"`
		Command            string                               `json:"command,omitzero"`
		Args               []string                             `json:"args,omitzero"`
		Timeout            algebraic.Option[algebraic.Duration] `json:"timeout,omitzero"`
	}
	authMethodWire struct {
		Kind                AuthMethodKind               `json:"kind"`
		PasswordRef         algebraic.Option[secret.Ref] `json:"password_ref,omitzero"`
		KeyPaths            []KeyPathSpec                `json:"key_paths,omitzero"`
		Passphrase          *KeyPassphraseBinding        `json:"passphrase,omitzero"`
		CertPaths           []CertPathSpec               `json:"cert_paths,omitzero"`
		AgentSpec           *AgentSpec                   `json:"agent_spec,omitzero"`
		AllowedFingerprints []KeyFingerprint             `json:"allowed_fingerprints,omitzero"`
		IdentitiesOnly      bool                         `json:"identities_only,omitzero"`
		Rules               []challengeRuleWire          `json:"rules,omitzero"`
		Methods             []authMethodWire             `json:"methods,omitzero"`
	}
	nodeOriginWire struct {
		Kind       option.OriginKind        `json:"kind"`
		ParentNode algebraic.Option[NodeID] `json:"parent_node,omitzero"`
	}
	hostWire struct {
		ID          HostID                       `json:"id"`
		Endpoint    netaddr.Endpoint             `json:"endpoint"`
		Aliases     []Alias                      `json:"aliases,omitzero"`
		Description string                       `json:"description,omitzero"`
		Tags        []Tag                        `json:"tags,omitzero"`
		SyncSource  algebraic.Option[SyncSource] `json:"sync_source,omitzero"`
	}
	identityWire struct {
		ID          IdentityID                   `json:"id"`
		User        option.Username              `json:"user"`
		Auth        authMethodWire               `json:"auth"`
		Description string                       `json:"description,omitzero"`
		Tags        []Tag                        `json:"tags,omitzero"`
		SyncSource  algebraic.Option[SyncSource] `json:"sync_source,omitzero"`
	}
	nodeWire struct {
		ID                   NodeID                                    `json:"id"`
		HostRef              HostID                                    `json:"host"`
		IdentityRef          algebraic.Option[IdentityID]              `json:"identity,omitzero"`
		Profiles             []ProfileID                               `json:"profiles,omitzero"`
		Aliases              []Alias                                   `json:"aliases,omitzero"`
		Tags                 []Tag                                     `json:"tags,omitzero"`
		Proxy                proxyRouteField                           `json:"proxy,omitzero"`
		Execution            algebraic.Option[execution.LaunchProfile] `json:"execution,omitzero"`
		Options              option.OptionLayer                        `json:"options,omitzero"`
		Privilege            algebraic.Option[PrivilegePolicy]         `json:"privilege,omitzero"`
		PrivilegePasswordRef algebraic.Option[secret.Ref]              `json:"privilege_password_ref,omitzero"`
		Origin               nodeOriginWire                            `json:"origin"`
		SyncSource           algebraic.Option[SyncSource]              `json:"sync_source,omitzero"`
		Description          string                                    `json:"description,omitzero"`
	}
	importBundleWire struct {
		SourceFormat               string          `json:"source_format"`
		Hosts                      []Host          `json:"hosts,omitzero"`
		Identities                 []Identity      `json:"identities,omitzero"`
		Nodes                      []Node          `json:"nodes,omitzero"`
		Warnings                   []ImportWarning `json:"warnings,omitzero"`
		PreferProfileIdentityNodes []NodeID        `json:"prefer_profile_identity_nodes,omitzero"`
	}
	proxyRouteField struct{ route option.ProxyRoute }
)

func (p proxyRouteField) IsZero() bool {
	return p.route == nil || option.EqualProxyRoute(p.route, option.NewProxyUnset())
}
func (p proxyRouteField) MarshalJSONTo(e *jsontext.Encoder) error {
	return option.MarshalProxyRouteTo(e, p.route)
}
func (p *proxyRouteField) UnmarshalJSONFrom(d *jsontext.Decoder) error {
	r, err := option.UnmarshalProxyRouteFrom(d)
	if err != nil {
		p.route = nil
		return err
	}
	p.route = r
	return nil
}

func MarshalChallengeRuleTo(e *jsontext.Encoder, r ChallengeRule) error {
	if e == nil {
		return ErrNilWriter
	}
	w, err := encodeChallengeRuleWire(r)
	return marshalValidWire(e, err == nil, err, w)
}
func UnmarshalChallengeRuleFrom(d *jsontext.Decoder) (ChallengeRule, error) {
	var w challengeRuleWire
	if err := decodeJSONNoNull(d, &w, ErrInvalidChallengeRule); err != nil {
		return nil, err
	}
	res, err := decodeChallengeRuleWire(w)
	if err != nil {
		return nil, err
	}
	return res, nil
}
func MarshalAuthMethodTo(e *jsontext.Encoder, a AuthMethod) error {
	if e == nil {
		return ErrNilWriter
	}
	w, err := encodeAuthMethodWire(a, 1)
	return marshalValidWire(e, err == nil, err, w)
}
func UnmarshalAuthMethodFrom(d *jsontext.Decoder) (AuthMethod, error) {
	var w authMethodWire
	if err := decodeJSONNoNull(d, &w, ErrInvalidAuthMethod); err != nil {
		return nil, err
	}
	res, err := decodeAuthMethodWire(w, 1)
	if err != nil {
		return nil, err
	}
	return res, nil
}
func MarshalNodeOriginTo(e *jsontext.Encoder, o NodeOrigin) error {
	if e == nil {
		return ErrNilWriter
	}
	w, err := encodeNodeOriginWire(o)
	return marshalValidWire(e, err == nil, err, w)
}
func UnmarshalNodeOriginFrom(d *jsontext.Decoder) (NodeOrigin, error) {
	var w nodeOriginWire
	if err := decodeJSONStrict(d, &w, ErrInvalidNodeOrigin); err != nil {
		return nil, err
	}
	res, err := decodeNodeOriginWire(w)
	if err != nil {
		return nil, err
	}
	return res, nil
}

func (r RuleTOTP) MarshalJSONTo(e *jsontext.Encoder) error      { return MarshalChallengeRuleTo(e, &r) }
func (r RuleSecretRef) MarshalJSONTo(e *jsontext.Encoder) error { return MarshalChallengeRuleTo(e, &r) }
func (r RuleCommand) MarshalJSONTo(e *jsontext.Encoder) error   { return MarshalChallengeRuleTo(e, &r) }
func (r RuleLoginPassword) MarshalJSONTo(e *jsontext.Encoder) error {
	return MarshalChallengeRuleTo(e, &r)
}
func (a AuthPassword) MarshalJSONTo(e *jsontext.Encoder) error   { return MarshalAuthMethodTo(e, &a) }
func (a AuthPrivateKey) MarshalJSONTo(e *jsontext.Encoder) error { return MarshalAuthMethodTo(e, &a) }
func (a AuthAgent) MarshalJSONTo(e *jsontext.Encoder) error      { return MarshalAuthMethodTo(e, &a) }
func (a AuthKeyboardInteractive) MarshalJSONTo(e *jsontext.Encoder) error {
	return MarshalAuthMethodTo(e, &a)
}
func (a AuthComposite) MarshalJSONTo(e *jsontext.Encoder) error { return MarshalAuthMethodTo(e, &a) }
func (o OriginManaged) MarshalJSONTo(e *jsontext.Encoder) error { return MarshalNodeOriginTo(e, &o) }
func (o OriginAdHoc) MarshalJSONTo(e *jsontext.Encoder) error   { return MarshalNodeOriginTo(e, &o) }

func encodeChallengeRuleWire(r ChallengeRule) (challengeRuleWire, error) {
	if r == nil || !r.IsValid() {
		return challengeRuleWire{}, ErrInvalidChallengeRule
	}
	w := challengeRuleWire{Kind: r.Kind(), Name: r.Name(), PromptPattern: r.PromptPattern(), InstructionPattern: r.InstructionPattern()}
	switch v := r.(type) {
	case *RuleTOTP:
		w.TOTPSecretRef = algebraic.Some(v.totpSecretRef)
	case *RuleSecretRef:
		w.SecretRef = algebraic.Some(v.secretRef)
	case *RuleCommand:
		w.Command, w.Args, w.Timeout = v.command, v.args, v.timeout
	case *RuleLoginPassword:
	default:
		return challengeRuleWire{}, ErrInvalidChallengeRule
	}
	return w, nil
}
func asChallengeRule[T ChallengeRule](v T, err error) (ChallengeRule, error) {
	if err != nil {
		return nil, err
	}
	return v, nil
}

func decodeChallengeRuleWire(w challengeRuleWire) (ChallengeRule, error) {
	meta := ChallengeRuleMeta{w.Name, w.PromptPattern, w.InstructionPattern}
	mask := maskFlags(w.TOTPSecretRef.IsSome(), w.SecretRef.IsSome(), w.Command != "" || len(w.Args) > 0 || w.Timeout.IsSome())
	switch w.Kind {
	case ChallengeRuleKindTOTP:
		if ref, ok := w.TOTPSecretRef.Get(); ok && mask == 1 {
			return asChallengeRule(NewRuleTOTP(meta, ref))
		}
	case ChallengeRuleKindSecretRef:
		if ref, ok := w.SecretRef.Get(); ok && mask == 2 {
			return asChallengeRule(NewRuleSecretRef(meta, ref))
		}
	case ChallengeRuleKindCommand:
		if mask == 4 && w.Command != "" {
			return asChallengeRule(NewRuleCommand(meta, w.Command, w.Args, w.Timeout))
		}
	case ChallengeRuleKindLoginPassword:
		if mask == 0 {
			return asChallengeRule(NewRuleLoginPassword(meta))
		}
	}
	return nil, domi18n.EF(ErrInvalidChallengeRule, domi18n.KeyCommonJSONVariantInvalid, domi18n.Str("variant", w.Kind.String()))
}
func encodeAuthMethodWire(m AuthMethod, depth int) (authMethodWire, error) {
	if m == nil || !m.IsValid() {
		return authMethodWire{}, ErrInvalidAuthMethod
	}
	if depth > maxAuthCompositeDepth+1 {
		return authMethodWire{}, ErrAuthCompositeTooDeep
	}
	switch v := m.(type) {
	case *AuthPassword:
		return authMethodWire{Kind: AuthMethodKindPassword, PasswordRef: v.passwordRef}, nil
	case *AuthPrivateKey:
		var pass *KeyPassphraseBinding
		if p, ok := v.passphrase.Get(); ok {
			pass = &p
		}
		return authMethodWire{Kind: AuthMethodKindPrivateKey, KeyPaths: v.keyPaths.Slice(), Passphrase: pass, CertPaths: v.certPaths}, nil
	case *AuthAgent:
		var spec *AgentSpec
		if s, ok := v.spec.Get(); ok {
			spec = &s
		}
		return authMethodWire{
			Kind:                AuthMethodKindAgent,
			AgentSpec:           spec,
			AllowedFingerprints: v.allowedFingerprints,
			IdentitiesOnly:      v.identitiesOnly,
		}, nil
	case *AuthKeyboardInteractive:
		src := v.rules.Slice()
		rules := make([]challengeRuleWire, len(src))
		for i, r := range src {
			rw, err := encodeChallengeRuleWire(r)
			if err != nil {
				return authMethodWire{}, err
			}
			rules[i] = rw
		}
		return authMethodWire{Kind: AuthMethodKindKeyboardInteractive, Rules: rules}, nil
	case *AuthComposite:
		src := v.methods.Slice()
		ms := make([]authMethodWire, len(src))
		for i, sub := range src {
			mw, err := encodeAuthMethodWire(sub, depth+1)
			if err != nil {
				return authMethodWire{}, err
			}
			ms[i] = mw
		}
		return authMethodWire{Kind: AuthMethodKindComposite, Methods: ms}, nil
	default:
		return authMethodWire{}, ErrInvalidAuthMethod
	}
}
func decodeAuthMethodWire(w authMethodWire, depth int) (AuthMethod, error) {
	if depth > maxAuthCompositeDepth+1 {
		return nil, ErrAuthCompositeTooDeep
	}
	mask := maskFlags(
		w.PasswordRef.IsSome(),
		len(w.KeyPaths) > 0 || w.Passphrase != nil || len(w.CertPaths) > 0,
		w.AgentSpec != nil || len(w.AllowedFingerprints) > 0 || w.IdentitiesOnly,
		len(w.Rules) > 0,
		len(w.Methods) > 0,
	)
	switch w.Kind {
	case AuthMethodKindPassword:
		return decodePasswordWire(w, mask)
	case AuthMethodKindPrivateKey:
		return decodePrivateKeyWire(w, mask)
	case AuthMethodKindAgent:
		return decodeAgentWire(w, mask)
	case AuthMethodKindKeyboardInteractive:
		return decodeKbdInteractiveWire(mask == 8, w.Rules)
	case AuthMethodKindComposite:
		if depth > maxAuthCompositeDepth {
			return nil, ErrAuthCompositeTooDeep
		}
		return decodeCompositeWire(mask == 16, w.Methods, depth+1)
	}
	return nil, domi18n.EF(ErrInvalidAuthMethod, domi18n.KeyCommonJSONVariantInvalid, domi18n.Str("variant", w.Kind.String()))
}
func decodePasswordWire(w authMethodWire, mask uint8) (AuthMethod, error) {
	if mask&^1 != 0 {
		return nil, domi18n.EF(ErrInvalidAuthMethod, domi18n.KeyCommonJSONVariantInvalid, domi18n.Str("variant", w.Kind.String()))
	}
	if ref, ok := w.PasswordRef.Get(); ok {
		res, err := NewAuthPassword(ref)
		if err != nil {
			return nil, err
		}
		return res, nil
	}
	return NewAuthPasswordPrompt(), nil
}
func decodePrivateKeyWire(w authMethodWire, mask uint8) (AuthMethod, error) {
	ne, err := algebraic.NonEmptyFromSlice(w.KeyPaths)
	if err != nil || mask != 2 {
		return nil, domi18n.EF(ErrInvalidAuthMethod, domi18n.KeyCommonJSONVariantInvalid, domi18n.Str("variant", w.Kind.String()))
	}
	var pass algebraic.Option[KeyPassphraseBinding]
	if w.Passphrase != nil {
		pass = algebraic.Some(*w.Passphrase)
	}
	res, err := NewAuthPrivateKey(ne, pass, w.CertPaths)
	if err != nil {
		return nil, err
	}
	return res, nil
}
func decodeAgentWire(w authMethodWire, mask uint8) (AuthMethod, error) {
	if mask&^4 != 0 {
		return nil, domi18n.EF(ErrInvalidAuthMethod, domi18n.KeyCommonJSONVariantInvalid, domi18n.Str("variant", w.Kind.String()))
	}
	var spec algebraic.Option[AgentSpec]
	if w.AgentSpec != nil {
		spec = algebraic.Some(*w.AgentSpec)
	}
	res, err := NewAuthAgentWithFilter(spec, w.AllowedFingerprints, w.IdentitiesOnly)
	if err != nil {
		return nil, err
	}
	return res, nil
}
func decodeKbdInteractiveWire(maskOK bool, raw []challengeRuleWire) (AuthMethod, error) {
	if !maskOK {
		return nil, domi18n.EF(ErrInvalidAuthMethod, domi18n.KeyCommonJSONVariantInvalid, domi18n.Str("variant", AuthMethodKindKeyboardInteractive.String()))
	}
	items := make([]ChallengeRule, len(raw))
	for i, rw := range raw {
		item, err := decodeChallengeRuleWire(rw)
		if err != nil {
			return nil, err
		}
		items[i] = item
	}
	ne, err := algebraic.NonEmptyFromSlice(items)
	if err != nil {
		return nil, domi18n.WrapSentinel(ErrInvalidAuthMethod, err)
	}
	res, err := NewAuthKeyboardInteractive(ne)
	if err != nil {
		return nil, err
	}
	return res, nil
}
func decodeCompositeWire(maskOK bool, raw []authMethodWire, nextDepth int) (AuthMethod, error) {
	if !maskOK {
		return nil, domi18n.EF(ErrInvalidAuthMethod, domi18n.KeyCommonJSONVariantInvalid, domi18n.Str("variant", "composite"))
	}
	items := make([]AuthMethod, len(raw))
	for i, mw := range raw {
		item, err := decodeAuthMethodWire(mw, nextDepth)
		if err != nil {
			return nil, err
		}
		items[i] = item
	}
	ne, err := algebraic.NonEmptyFromSlice(items)
	if err != nil {
		return nil, domi18n.WrapSentinel(ErrInvalidAuthMethod, err)
	}
	res, err := NewAuthComposite(ne)
	if err != nil {
		return nil, err
	}
	return res, nil
}
func encodeNodeOriginWire(origin NodeOrigin) (nodeOriginWire, error) {
	if origin == nil || !origin.IsValid() {
		return nodeOriginWire{}, ErrInvalidNodeOrigin
	}
	switch v := origin.(type) {
	case *OriginManaged:
		return nodeOriginWire{Kind: option.OriginManaged}, nil
	case *OriginAdHoc:
		return nodeOriginWire{Kind: option.OriginAdHoc, ParentNode: v.parentNode}, nil
	default:
		return nodeOriginWire{}, ErrInvalidNodeOrigin
	}
}
func decodeNodeOriginWire(w nodeOriginWire) (NodeOrigin, error) {
	switch w.Kind {
	case option.OriginManaged:
		if w.ParentNode.IsNone() {
			return NewOriginManaged(), nil
		}
	case option.OriginAdHoc:
		res, err := NewOriginAdHoc(w.ParentNode)
		if err != nil {
			return nil, err
		}
		return res, nil
	}
	return nil, domi18n.EF(ErrInvalidNodeOrigin, domi18n.KeyCommonJSONVariantInvalid, domi18n.Str("variant", w.Kind.String()))
}

func (h Host) MarshalJSONTo(e *jsontext.Encoder) error {
	return marshalValidWire(e, h.IsValid(), ErrInvalidHost, hostWire{
		ID: h.id, Endpoint: h.endpoint, Aliases: h.aliases, Description: h.description, Tags: h.tags, SyncSource: h.syncSource,
	})
}
func (h *Host) UnmarshalJSONFrom(d *jsontext.Decoder) error {
	if h == nil || d == nil {
		return ErrNilReceiver
	}
	*h = Host{}
	var w hostWire
	if err := decodeJSONNoNull(d, &w, ErrInvalidHost); err != nil {
		return err
	}
	parsed, err := NewHost(HostSpec(w))
	if err == nil {
		*h = parsed
	}
	return err
}
func (id Identity) MarshalJSONTo(e *jsontext.Encoder) error {
	if !id.IsValid() {
		return ErrInvalidIdentity
	}
	aw, err := encodeAuthMethodWire(id.auth, 1)
	return marshalValidWire(e, err == nil, err, identityWire{id.id, id.user, aw, id.description, id.tags, id.syncSource})
}
func (id *Identity) UnmarshalJSONFrom(d *jsontext.Decoder) error {
	if id == nil || d == nil {
		return ErrNilReceiver
	}
	*id = Identity{}
	var w identityWire
	if err := decodeJSONNoNull(d, &w, ErrInvalidIdentity); err != nil {
		return err
	}
	auth, err := decodeAuthMethodWire(w.Auth, 1)
	if err != nil {
		return domi18n.WrapSentinel(ErrInvalidIdentity, err)
	}
	parsed, err := NewIdentity(IdentitySpec{w.ID, w.User, auth, w.Description, w.Tags, w.SyncSource})
	if err == nil {
		*id = parsed
	}
	return err
}
func (n Node) MarshalJSONTo(e *jsontext.Encoder) error {
	if !n.IsValid() {
		return ErrInvalidNode
	}
	ow, err := encodeNodeOriginWire(n.origin)
	return marshalValidWire(e, err == nil, err, nodeWire{
		ID: n.id, HostRef: n.hostRef, IdentityRef: n.identityRef, Profiles: n.profiles, Aliases: n.aliases, Tags: n.tags,
		Proxy: proxyRouteField{n.proxy}, Execution: n.execution, Options: n.options,
		Privilege: n.privilege, PrivilegePasswordRef: n.privilegePasswordRef, Origin: ow, SyncSource: n.syncSource, Description: n.description,
	})
}
func (n *Node) UnmarshalJSONFrom(d *jsontext.Decoder) error {
	if n == nil || d == nil {
		return ErrNilReceiver
	}
	*n = Node{}
	var w nodeWire
	if err := decodeJSONStrict(d, &w, ErrInvalidNode); err != nil {
		return err
	}
	origin, err := decodeNodeOriginWire(w.Origin)
	if err != nil {
		return domi18n.WrapSentinel(ErrInvalidNode, err)
	}
	parsed, err := NewNode(NodeSpec{
		ID: w.ID, HostRef: w.HostRef, IdentityRef: w.IdentityRef, Profiles: w.Profiles, Aliases: w.Aliases, Tags: w.Tags,
		Proxy: w.Proxy.route, Execution: w.Execution, Options: w.Options,
		Privilege: w.Privilege, PrivilegePasswordRef: w.PrivilegePasswordRef, Origin: origin, SyncSource: w.SyncSource, Description: w.Description,
	})
	if err == nil {
		*n = parsed
	}
	return err
}
func (b ImportBundle) MarshalJSONTo(e *jsontext.Encoder) error {
	return marshalValidWire(e, b.IsValid(), ErrInvalidImportBundle, importBundleWire{
		SourceFormat:               b.sourceFormat,
		Hosts:                      b.hosts,
		Identities:                 b.identities,
		Nodes:                      b.nodes,
		Warnings:                   b.warnings,
		PreferProfileIdentityNodes: b.preferProfileIdentityNodes,
	})
}
func (b *ImportBundle) UnmarshalJSONFrom(d *jsontext.Decoder) error {
	if b == nil || d == nil {
		return ErrNilReceiver
	}
	*b = ImportBundle{}
	var w importBundleWire
	if err := decodeJSONNoNull(d, &w, ErrInvalidImportBundle); err != nil {
		return err
	}
	parsed, err := NewImportBundle(ImportBundleSpec(w))
	if err == nil {
		*b = parsed
	}
	return err
}
