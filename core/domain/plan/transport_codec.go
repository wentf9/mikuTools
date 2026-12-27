package plan

import (
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/domain/option"
)

type proxyRouteWire struct{ route option.ProxyRoute }

func (p proxyRouteWire) IsZero() bool {
	return p.route == nil || option.EqualProxyRoute(p.route, option.NewProxyUnset())
}
func (p proxyRouteWire) MarshalJSONTo(enc *jsontext.Encoder) error {
	return option.MarshalProxyRouteTo(enc, p.route)
}
func (p *proxyRouteWire) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	r, err := option.UnmarshalProxyRouteFrom(dec)
	if err != nil {
		p.route = nil
		return err
	}
	p.route = r
	return nil
}

type localCmdWire struct {
	cmd algebraic.Option[option.SanitizedCmd]
}

func (l localCmdWire) IsZero() bool { return l.cmd.IsNone() }
func (l localCmdWire) MarshalJSONTo(enc *jsontext.Encoder) error {
	c, ok := l.cmd.Get()
	if !ok {
		return enc.WriteToken(jsontext.Null)
	}
	if !c.IsValid() {
		return ErrInvalidTransportPolicy
	}
	return jsonv2.MarshalEncode(enc, c.String())
}
func (l *localCmdWire) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	if l == nil || dec == nil {
		return ErrNilReceiver
	}
	l.cmd = algebraic.None[option.SanitizedCmd]()
	if dec.PeekKind() == 'n' {
		_, err := dec.ReadToken()
		return err
	}
	var raw string
	if err := jsonv2.UnmarshalDecode(dec, &raw); err != nil {
		return err
	}
	c, err := option.NewLocalSanitizedCmd(raw)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidTransportPolicy, err)
	}
	l.cmd = algebraic.Some(c)
	return nil
}

type transportPolicyWire struct {
	Ciphers                      []string                             `json:"ciphers"`
	MACs                         []string                             `json:"macs"`
	KexAlgorithms                []string                             `json:"kex_algorithms"`
	HostKeyAlgorithms            []string                             `json:"host_key_algorithms"`
	AddressFamily                *option.AddressFamily                `json:"address_family"`
	TCPKeepAlive                 *bool                                `json:"tcp_keep_alive"`
	StrictHostKeyChecking        *option.StrictHostKeyCheckingMode    `json:"strict_host_key_checking"`
	UserKnownHostsFiles          option.KnownHostsList                `json:"user_known_hosts_files,omitzero"`
	GlobalKnownHostsFiles        option.KnownHostsList                `json:"global_known_hosts_files,omitzero"`
	HashKnownHosts               bool                                 `json:"hash_known_hosts,omitzero"`
	VerifyHostKeyDNS             *option.VerifyHostKeyDNSMode         `json:"verify_host_key_dns"`
	IdentityFiles                option.PathList                      `json:"identity_files,omitzero"`
	CertificateFiles             option.PathList                      `json:"certificate_files,omitzero"`
	IdentityAgent                *option.IdentityAgentSpec            `json:"identity_agent,omitzero"`
	PubkeyAuthentication         *bool                                `json:"pubkey_authentication"`
	PasswordAuthentication       *bool                                `json:"password_authentication"`
	KbdInteractiveAuthentication *bool                                `json:"kbd_interactive_authentication"`
	IdentitiesOnly               bool                                 `json:"identities_only,omitzero"`
	PreferredAuthentications     *option.PreferredAuthList            `json:"preferred_authentications,omitzero"`
	BatchMode                    bool                                 `json:"batch_mode,omitzero"`
	ForwardAgent                 bool                                 `json:"forward_agent,omitzero"`
	ForwardX11                   bool                                 `json:"forward_x11,omitzero"`
	ForwardX11Trusted            bool                                 `json:"forward_x11_trusted,omitzero"`
	ConnectTimeout               algebraic.Option[algebraic.Duration] `json:"connect_timeout,omitzero"`
	ServerAliveInterval          algebraic.Option[algebraic.Duration] `json:"server_alive_interval"`
	ServerAliveCountMax          *uint32                              `json:"server_alive_count_max"`
	ProxyRoute                   proxyRouteWire                       `json:"proxy_route,omitzero"`
	ControlPolicy                option.ControlPolicy                 `json:"control_policy,omitzero"`
	SendEnv                      option.EnvFilter                     `json:"send_env,omitzero"`
	PermitLocalCommand           bool                                 `json:"permit_local_command,omitzero"`
	LocalCommand                 localCmdWire                         `json:"local_command,omitzero"`
}

func (t TransportPolicySpec) MarshalJSONTo(enc *jsontext.Encoder) error {
	if !t.IsValid() {
		return ErrInvalidTransportPolicy
	}
	var ia *option.IdentityAgentSpec
	if v, ok := t.identityAgent.Get(); ok {
		ia = &v
	}
	var pa *option.PreferredAuthList
	if v, ok := t.preferredAuthentications.Get(); ok {
		pa = &v
	}
	return jsonv2.MarshalEncode(enc, transportPolicyWire{
		Ciphers: t.ciphers, MACs: t.macs, KexAlgorithms: t.kexAlgorithms, HostKeyAlgorithms: t.hostKeyAlgorithms,
		AddressFamily:                &t.addressFamily,
		TCPKeepAlive:                 &t.tcpKeepAlive,
		StrictHostKeyChecking:        &t.strictHostKeyChecking,
		UserKnownHostsFiles:          t.userKnownHostsFiles,
		GlobalKnownHostsFiles:        t.globalKnownHostsFiles,
		HashKnownHosts:               t.hashKnownHosts,
		VerifyHostKeyDNS:             &t.verifyHostKeyDNS,
		IdentityFiles:                t.identityFiles,
		CertificateFiles:             t.certificateFiles,
		IdentityAgent:                ia,
		PubkeyAuthentication:         &t.pubkeyAuthentication,
		PasswordAuthentication:       &t.passwordAuthentication,
		KbdInteractiveAuthentication: &t.kbdInteractiveAuthentication,
		IdentitiesOnly:               t.identitiesOnly,
		PreferredAuthentications:     pa,
		BatchMode:                    t.batchMode,
		ForwardAgent:                 t.forwardAgent,
		ForwardX11:                   t.forwardX11,
		ForwardX11Trusted:            t.forwardX11Trusted,
		ConnectTimeout:               t.connectTimeout,
		ServerAliveInterval:          algebraic.Some(t.serverAliveInterval),
		ServerAliveCountMax:          &t.serverAliveCountMax,
		ProxyRoute:                   proxyRouteWire{t.proxyRoute},
		ControlPolicy:                t.controlPolicy,
		SendEnv:                      t.sendEnv,
		PermitLocalCommand:           t.permitLocalCommand,
		LocalCommand:                 localCmdWire{t.localCommand},
	})
}

func (t *TransportPolicySpec) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	if t == nil || dec == nil {
		return ErrNilReceiver
	}
	*t = TransportPolicySpec{}
	var w transportPolicyWire
	if err := decodeJSONStrict(dec, &w, ErrInvalidTransportPolicy); err != nil {
		return err
	}
	parsed, err := decodeTransportPolicyWire(w)
	if err == nil {
		*t = parsed
	}
	return err
}

func decodeTransportPolicyWire(w transportPolicyWire) (TransportPolicySpec, error) {
	req, err := extractRequiredTransportFields(w)
	if err != nil {
		return TransportPolicySpec{}, err
	}
	if err := validateTransportWireConstraints(w, req.sal); err != nil {
		return TransportPolicySpec{}, err
	}
	lc, err := validateLocalCommandWire(w.PermitLocalCommand, w.LocalCommand.cmd)
	if err != nil {
		return TransportPolicySpec{}, err
	}
	var ia algebraic.Option[option.IdentityAgentSpec]
	if w.IdentityAgent != nil {
		ia = algebraic.Some(*w.IdentityAgent)
	}
	var pa algebraic.Option[option.PreferredAuthList]
	if w.PreferredAuthentications != nil {
		pa = algebraic.Some(*w.PreferredAuthentications)
	}
	return TransportPolicySpec{
		ciphers: slices.Clone(w.Ciphers), macs: slices.Clone(w.MACs),
		kexAlgorithms: slices.Clone(w.KexAlgorithms), hostKeyAlgorithms: slices.Clone(w.HostKeyAlgorithms),
		addressFamily: req.af, tcpKeepAlive: req.tcpKA,
		strictHostKeyChecking: req.shkc, userKnownHostsFiles: w.UserKnownHostsFiles,
		globalKnownHostsFiles: w.GlobalKnownHostsFiles, hashKnownHosts: w.HashKnownHosts,
		verifyHostKeyDNS: req.vhkDNS, identityFiles: w.IdentityFiles, certificateFiles: w.CertificateFiles,
		identityAgent: ia, pubkeyAuthentication: req.pubAuth,
		passwordAuthentication: req.pwAuth, kbdInteractiveAuthentication: req.kbdAuth,
		identitiesOnly: w.IdentitiesOnly, preferredAuthentications: pa,
		batchMode: w.BatchMode, forwardAgent: w.ForwardAgent,
		forwardX11: w.ForwardX11, forwardX11Trusted: w.ForwardX11Trusted,
		connectTimeout: w.ConnectTimeout, serverAliveInterval: req.sal, serverAliveCountMax: req.sacm,
		proxyRoute: option.ComposeProxyRoute(w.ProxyRoute.route, nil), controlPolicy: w.ControlPolicy,
		sendEnv: w.SendEnv, permitLocalCommand: w.PermitLocalCommand, localCommand: lc, valid: true,
	}, nil
}

type requiredTransportFields struct {
	af      option.AddressFamily
	tcpKA   bool
	shkc    option.StrictHostKeyCheckingMode
	vhkDNS  option.VerifyHostKeyDNSMode
	pubAuth bool
	pwAuth  bool
	kbdAuth bool
	sal     algebraic.Duration
	sacm    uint32
}

func extractRequiredTransportFields(w transportPolicyWire) (requiredTransportFields, error) {
	sal, ok := w.ServerAliveInterval.Get()
	if w.AddressFamily == nil || w.TCPKeepAlive == nil || w.StrictHostKeyChecking == nil ||
		w.VerifyHostKeyDNS == nil || w.PubkeyAuthentication == nil || w.PasswordAuthentication == nil ||
		w.KbdInteractiveAuthentication == nil || !ok || w.ServerAliveCountMax == nil ||
		!w.AddressFamily.IsSet() || !w.StrictHostKeyChecking.IsSet() || !w.VerifyHostKeyDNS.IsSet() ||
		len(w.Ciphers) == 0 || len(w.MACs) == 0 || len(w.KexAlgorithms) == 0 || len(w.HostKeyAlgorithms) == 0 {
		return requiredTransportFields{}, fmt.Errorf("%w: missing required field transport_policy", ErrInvalidTransportPolicy)
	}
	return requiredTransportFields{
		*w.AddressFamily, *w.TCPKeepAlive, *w.StrictHostKeyChecking, *w.VerifyHostKeyDNS,
		*w.PubkeyAuthentication, *w.PasswordAuthentication, *w.KbdInteractiveAuthentication,
		sal, *w.ServerAliveCountMax,
	}, nil
}

func validateTransportWireConstraints(w transportPolicyWire, sal algebraic.Duration) error {
	if sal.IsNegative() {
		return fmt.Errorf("%w: server_alive_interval cannot be negative", ErrInvalidTransportPolicy)
	}
	if ct, ok := w.ConnectTimeout.Get(); ok && ct.IsNegative() {
		return fmt.Errorf("%w: connect_timeout cannot be negative", ErrInvalidTransportPolicy)
	}
	if w.IdentityAgent != nil && !w.IdentityAgent.IsValid() {
		return fmt.Errorf("%w: identity_agent is invalid", ErrInvalidTransportPolicy)
	}
	if w.PreferredAuthentications != nil && !w.PreferredAuthentications.IsValid() {
		return fmt.Errorf("%w: preferred_authentications is invalid", ErrInvalidTransportPolicy)
	}
	if !w.ForwardX11 && w.ForwardX11Trusted {
		return fmt.Errorf("%w: forward_x11_trusted requires forward_x11", ErrInvalidTransportPolicy)
	}
	if err := option.ValidateProxyRoute(w.ProxyRoute.route); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidTransportPolicy, err)
	}
	for _, list := range [4][]string{w.Ciphers, w.MACs, w.KexAlgorithms, w.HostKeyAlgorithms} {
		if err := validateExactAlgoList(list); err != nil {
			return err
		}
	}
	return nil
}

func validateExactAlgoList(list []string) error {
	if len(list) == 0 {
		return fmt.Errorf("%w: algorithms must not be empty", ErrInvalidTransportPolicy)
	}
	for _, item := range list {
		if item == "" || strings.ContainsRune(item, ',') || strings.ContainsFunc(item, unicode.IsSpace) {
			return fmt.Errorf("%w: invalid algorithm: %s", ErrInvalidTransportPolicy, item)
		}
	}
	pol, err := option.ParseAlgoPolicy(strings.Join(list, ","))
	if err != nil || !pol.IsExact() || !slices.Equal(pol.Tokens(), list) {
		return fmt.Errorf("%w: algorithms is invalid", ErrInvalidTransportPolicy)
	}
	return nil
}

func validateLocalCommandWire(permit bool, opt algebraic.Option[option.SanitizedCmd]) (algebraic.Option[option.SanitizedCmd], error) {
	if !permit {
		return algebraic.None[option.SanitizedCmd](), nil
	}
	if c, ok := opt.Get(); ok && !c.IsValid() {
		return algebraic.None[option.SanitizedCmd](), fmt.Errorf("%w: local_command is invalid", ErrInvalidTransportPolicy)
	}
	return opt, nil
}
