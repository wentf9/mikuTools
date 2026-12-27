package option

import (
	"slices"
	"time"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/domain/netaddr"
)

//xops:failclosed
type OriginKind uint8

const (
	OriginInvalid OriginKind = iota
	OriginManaged
	OriginAdHoc
)

func ParseOriginKind(raw string) (OriginKind, error) {
	return parseOriginKindCode(raw, ErrInvalidOrigin)
}
func (o OriginKind) IsValid() bool { return o == OriginManaged || o == OriginAdHoc }

func (o OriginKind) IsPersistedInventory() bool {
	return o == OriginManaged
}
func (o OriginKind) String() string {
	return enumName(uint8(o), "managed", "ad_hoc")
}
func (o OriginKind) AppendText(b []byte) ([]byte, error) {
	return appendValidText(b, o.String(), o.IsValid(), ErrInvalidOrigin)
}
func (o OriginKind) MarshalText() ([]byte, error)  { return o.AppendText(nil) }
func (o *OriginKind) UnmarshalText(t []byte) error { return um(o, t, ParseOriginKind) }

const (
	DefaultConnectTimeout             = 15 * time.Second
	DefaultServerAliveInterval        = 30 * time.Second
	DefaultServerAliveCountMax uint32 = 3
)

func defaultBindMask() StreamLocalBindMask {
	return defaultStreamLocalBindMaskSpec()
}

// DefaultOptionLayer sits behind cli/node/profile/global (15s connect timeout, 30s x 3 keepalive); pass 0 or none to disable via FirstWins.
func DefaultOptionLayer() OptionLayer {
	return OptionLayer{d: &optionLayerData{
		ctrl:   UnsetControlPolicy().WithMaster(ControlMasterNo),
		af:     algebraic.NewFirstWins(AddressFamilyAny),
		ct:     algebraic.NewFirstWins(algebraic.FromStdDuration(DefaultConnectTimeout)),
		sai:    algebraic.NewFirstWins(algebraic.FromStdDuration(DefaultServerAliveInterval)),
		sacm:   algebraic.NewFirstWins(DefaultServerAliveCountMax),
		ka:     algebraic.NewFirstWins(true),
		pk:     algebraic.NewFirstWins(true),
		pw:     algebraic.NewFirstWins(true),
		ki:     algebraic.NewFirstWins(true),
		idOnly: algebraic.NewFirstWins(false),
		batch:  algebraic.NewFirstWins(false),
		shk:    algebraic.NewFirstWins(StrictHostKeyCheckingAsk),
		hkh:    algebraic.NewFirstWins(false),
		dns:    algebraic.NewFirstWins(VerifyHostKeyDNSNo),
		sf: sessionFwdLayer{
			fa:     algebraic.NewFirstWins(forwardAgentFromBool(false)),
			fx11:   algebraic.NewFirstWins(false),
			fx11Tr: algebraic.NewFirstWins(false),
			fx11To: algebraic.NewFirstWins(algebraic.FromStdDuration(DefaultForwardX11Timeout)),
			gp:     algebraic.NewFirstWins(GatewayPortsNo),
			eoff:   algebraic.NewFirstWins(false),
			caf:    algebraic.NewFirstWins(false),
			slbu:   algebraic.NewFirstWins(false),
			slbm:   algebraic.NewFirstWins(defaultBindMask()),
			tun:    algebraic.NewFirstWins(TunnelNo),
			tdev:   algebraic.NewFirstWins(DefaultTunnelDeviceSpec()),
			tty:    algebraic.NewFirstWins(RequestTTYAuto),
			esc:    algebraic.NewFirstWins(DefaultEscapeCharSpec()),
			st:     algebraic.NewFirstWins(SessionTypeDefault),
			sn:     algebraic.NewFirstWins(false),
			faa:    algebraic.NewFirstWins(false),
			plc:    algebraic.NewFirstWins(false),
		},
	}}
}

//xops:opaque
//xops:failclosed
type EffectivePolicy struct {
	origin                                     OriginKind
	endpoint                                   netaddr.Endpoint
	originalHost                               OriginalHostSpec
	o                                          OptionLayer
	ciphers, macs, kexAlgorithms, hostKeyAlgos []string
	v                                          bool
}

func ResolveEffectivePolicy(origin OriginKind, endpoint netaddr.Endpoint, cliOpts, nodeOpts, profileOpts, globalOpts OptionLayer) (EffectivePolicy, error) {
	if !origin.IsValid() {
		return EffectivePolicy{}, ErrInvalidOrigin
	}
	if !endpoint.IsValid() {
		return EffectivePolicy{}, ErrInvalidEndpoint
	}
	origHost := OriginalHostSpec{textToken{endpoint.Host().String(), true}, algebraic.Some(endpoint.Host())}
	return ResolveEffectivePolicyWithOriginalHost(origin, origHost, endpoint.Port(), cliOpts, nodeOpts, profileOpts, globalOpts)
}

func ResolveEffectivePolicyWithOriginalHost(origin OriginKind, originalHost OriginalHostSpec, defaultPort uint16, cliOpts, nodeOpts, profileOpts, globalOpts OptionLayer) (EffectivePolicy, error) {
	if !origin.IsValid() {
		return EffectivePolicy{}, ErrInvalidOrigin
	}
	if !originalHost.IsValid() || defaultPort == 0 {
		return EffectivePolicy{}, ErrInvalidEndpoint
	}
	for _, layer := range [4]OptionLayer{cliOpts, nodeOpts, profileOpts, globalOpts} {
		if err := layer.Validate(); err != nil {
			return EffectivePolicy{}, err
		}
	}
	if origin == OriginAdHoc {
		nodeOpts = UnsetOptionLayer()
	}
	merged := applyEffectiveGates(FoldOptionLayers(cliOpts, nodeOpts, profileOpts, globalOpts, DefaultOptionLayer()))
	resolvedEP, err := resolveEffectiveEndpoint(originalHost, defaultPort, merged)
	if err != nil {
		return EffectivePolicy{}, err
	}
	var algoPolicies [4]AlgoPolicy
	if merged.d != nil {
		algoPolicies = [4]AlgoPolicy{merged.d.ciph, merged.d.macs, merged.d.kex, merged.d.hka}
	}
	algos, err := applyAlgoPolicies(
		algoPolicies,
		[4][]string{DefaultCiphers(), DefaultMACs(), DefaultKexAlgorithms(), DefaultHostKeyAlgorithms()},
	)
	if err != nil {
		return EffectivePolicy{}, err
	}
	return EffectivePolicy{origin, resolvedEP, originalHost, merged, algos[0], algos[1], algos[2], algos[3], true}, nil
}

func applyEffectiveGates(merged OptionLayer) OptionLayer {
	if merged.d == nil {
		return merged
	}
	clearLocalCmd := !merged.d.sf.plc.OrElse(false) && merged.d.sf.lcmd.IsSet()
	clearForwards := merged.d.sf.caf.OrElse(false) &&
		(!merged.d.sf.lf.IsUnset() || !merged.d.sf.rf.IsUnset() || !merged.d.sf.df.IsUnset())
	if !clearLocalCmd && !clearForwards {
		return merged
	}
	next := *merged.d
	if clearLocalCmd {
		next.sf.lcmd = algebraic.UnsetFirstWins[SanitizedCmd]()
	}
	if clearForwards {
		next.sf.lf, next.sf.rf, next.sf.df = UnsetForwardList(), UnsetForwardList(), UnsetDynamicForwardList()
	}
	return wrapLayerData(&next)
}
func applyAlgoPolicies(policies [4]AlgoPolicy, defaults [4][]string) ([4][]string, error) {
	var out [4][]string
	for i := range policies {
		var err error
		if out[i], err = policies[i].Apply(defaults[i]); err != nil {
			return out, err
		}
	}
	return out, nil
}
func resolveEffectiveEndpoint(origHost OriginalHostSpec, defaultPort uint16, merged OptionLayer) (netaddr.Endpoint, error) {
	var zero netaddr.Endpoint
	var host netaddr.CanonicalHost
	var err error
	if spec, ok := merged.HostName().Get(); ok {
		host, err = spec.ResolveHostFor(origHost)
	} else {
		host, err = netaddr.ParseCanonicalHost(origHost.String())
	}
	if err != nil {
		return zero, domi18n.WrapSentinel(ErrInvalidEndpoint, err)
	}
	ep, err := netaddr.NewEndpoint(host, merged.Port().OrElse(defaultPort))
	if err != nil {
		return zero, domi18n.WrapSentinel(ErrInvalidEndpoint, err)
	}
	return ep, nil
}

func (p EffectivePolicy) ForIntermediateHop() EffectivePolicy {
	if !p.v {
		return EffectivePolicy{}
	}
	return EffectivePolicy{
		p.origin, p.endpoint, p.originalHost, p.o.StripIntermediateHopOptions(),
		slices.Clone(p.ciphers), slices.Clone(p.macs), slices.Clone(p.kexAlgorithms), slices.Clone(p.hostKeyAlgos), true,
	}
}
func vo[T any](ok bool, opt algebraic.Option[T], def T) T {
	var z T
	if ok {
		return opt.OrElse(def)
	}
	return z
}

func (p EffectivePolicy) IsValid() bool { return p.v }
func (p EffectivePolicy) Origin() OriginKind {
	return algebraic.OrZero(p.v, p.origin)
}
func (p EffectivePolicy) Endpoint() netaddr.Endpoint {
	return algebraic.OrZero(p.v, p.endpoint)
}
func (p EffectivePolicy) OriginalHost() OriginalHostSpec {
	return algebraic.OrZero(p.v, p.originalHost)
}
func (p EffectivePolicy) Options() OptionLayer {
	if !p.v {
		return UnsetOptionLayer()
	}
	return p.o.clone()
}
func (p EffectivePolicy) User() algebraic.Option[Username] {
	return algebraic.OrZero(p.v, p.o.User())
}
func (p EffectivePolicy) Proxy() ProxyRoute {
	if !p.v {
		return NewProxyUnset()
	}
	return p.o.Proxy()
}
func (p EffectivePolicy) Control() ControlPolicy {
	if !p.v {
		return UnsetControlPolicy()
	}
	return p.o.Control()
}
func (p EffectivePolicy) AddressFamily() AddressFamily {
	return vo(p.v, p.o.AddressFamily(), AddressFamilyAny)
}
func (p EffectivePolicy) ConnectTimeout() algebraic.Option[algebraic.Duration] {
	return algebraic.OrZero(p.v, p.o.ConnectTimeout())
}
func (p EffectivePolicy) ServerAliveInterval() algebraic.Duration {
	return vo(p.v, p.o.ServerAliveInterval(), algebraic.ZeroDuration())
}
func (p EffectivePolicy) ServerAliveCountMax() uint32 {
	return vo(p.v, p.o.ServerAliveCountMax(), DefaultServerAliveCountMax)
}
func (p EffectivePolicy) TCPKeepAlive() bool { return p.v && p.o.TCPKeepAlive().OrElse(true) }
func (p EffectivePolicy) Ciphers() []string {
	if !p.v {
		return nil
	}
	return slices.Clone(p.ciphers)
}
func (p EffectivePolicy) MACs() []string {
	if !p.v {
		return nil
	}
	return slices.Clone(p.macs)
}
func (p EffectivePolicy) KexAlgorithms() []string {
	if !p.v {
		return nil
	}
	return slices.Clone(p.kexAlgorithms)
}
func (p EffectivePolicy) HostKeyAlgorithms() []string {
	if !p.v {
		return nil
	}
	return slices.Clone(p.hostKeyAlgos)
}
func (p EffectivePolicy) IdentityFiles() PathList {
	if !p.v {
		return UnsetPathList()
	}
	return p.o.IdentityFiles()
}
func (p EffectivePolicy) CertificateFiles() PathList {
	if !p.v {
		return UnsetPathList()
	}
	return p.o.CertificateFiles()
}
func (p EffectivePolicy) IdentityAgent() algebraic.Option[IdentityAgentSpec] {
	return algebraic.OrZero(p.v, p.o.IdentityAgent())
}
func (p EffectivePolicy) PubkeyAuthentication() bool {
	return p.v && p.o.PubkeyAuthentication().OrElse(true)
}
func (p EffectivePolicy) PasswordAuthentication() bool {
	return p.v && p.o.PasswordAuthentication().OrElse(true)
}
func (p EffectivePolicy) KbdInteractiveAuthentication() bool {
	return p.v && p.o.KbdInteractiveAuthentication().OrElse(true)
}
func (p EffectivePolicy) IdentitiesOnly() bool { return p.v && p.o.IdentitiesOnly().OrElse(false) }
func (p EffectivePolicy) PreferredAuthentications() algebraic.Option[PreferredAuthList] {
	if !p.v {
		return algebraic.None[PreferredAuthList]()
	}
	return p.o.PreferredAuthentications()
}
func (p EffectivePolicy) BatchMode() bool { return p.v && p.o.BatchMode().OrElse(false) }
func (p EffectivePolicy) StrictHostKeyChecking() StrictHostKeyCheckingMode {
	return vo(p.v, p.o.StrictHostKeyChecking(), StrictHostKeyCheckingAsk)
}
func (p EffectivePolicy) UserKnownHostsFiles() KnownHostsList {
	if !p.v {
		return UnsetKnownHostsList()
	}
	return p.o.UserKnownHostsFiles()
}
func (p EffectivePolicy) GlobalKnownHostsFiles() KnownHostsList {
	if !p.v {
		return UnsetKnownHostsList()
	}
	return p.o.GlobalKnownHostsFiles()
}
func (p EffectivePolicy) HashKnownHosts() bool { return p.v && p.o.HashKnownHosts().OrElse(false) }
func (p EffectivePolicy) VerifyHostKeyDNS() VerifyHostKeyDNSMode {
	return vo(p.v, p.o.VerifyHostKeyDNS(), VerifyHostKeyDNSNo)
}
func (p EffectivePolicy) ForwardAgent() bool {
	return p.v && p.o.ForwardAgentSpec().OrElse(DisabledForwardAgent()).IsEnabled()
}
func (p EffectivePolicy) ForwardAgentSpec() ForwardAgentSpec {
	return vo(p.v, p.o.ForwardAgentSpec(), DisabledForwardAgent())
}
func (p EffectivePolicy) ForwardX11() bool {
	return p.v && p.o.ForwardX11().OrElse(false)
}
func (p EffectivePolicy) ForwardX11Trusted() bool {
	return p.v && p.o.ForwardX11Trusted().OrElse(false)
}
func (p EffectivePolicy) ForwardX11Timeout() algebraic.Duration {
	return vo(p.v, p.o.ForwardX11Timeout(), algebraic.FromStdDuration(DefaultForwardX11Timeout))
}
func (p EffectivePolicy) XAuthLocation() algebraic.Option[XAuthLocationSpec] {
	return algebraic.OrZero(p.v, p.o.XAuthLocation())
}
func (p EffectivePolicy) LocalForwards() ForwardList {
	if p.v && !p.ClearAllForwardings() {
		return p.o.LocalForwards()
	}
	return UnsetForwardList()
}
func (p EffectivePolicy) RemoteForwards() ForwardList {
	if p.v && !p.ClearAllForwardings() {
		return p.o.RemoteForwards()
	}
	return UnsetForwardList()
}
func (p EffectivePolicy) DynamicForwards() DynamicForwardList {
	if p.v && !p.ClearAllForwardings() {
		return p.o.DynamicForwards()
	}
	return UnsetDynamicForwardList()
}
func (p EffectivePolicy) GatewayPorts() GatewayPortsMode {
	return vo(p.v, p.o.GatewayPorts(), GatewayPortsNo)
}
func (p EffectivePolicy) ExitOnForwardFailure() bool {
	return p.v && p.o.ExitOnForwardFailure().OrElse(false)
}
func (p EffectivePolicy) ClearAllForwardings() bool {
	return p.v && p.o.ClearAllForwardings().OrElse(false)
}
func (p EffectivePolicy) StreamLocalBindUnlink() bool {
	return p.v && p.o.StreamLocalBindUnlink().OrElse(false)
}
func (p EffectivePolicy) StreamLocalBindMask() StreamLocalBindMask {
	return vo(p.v, p.o.StreamLocalBindMask(), defaultBindMask())
}
func (p EffectivePolicy) Tunnel() TunnelMode { return vo(p.v, p.o.Tunnel(), TunnelNo) }
func (p EffectivePolicy) TunnelDevice() TunnelDeviceSpec {
	return vo(p.v, p.o.TunnelDevice(), DefaultTunnelDeviceSpec())
}
func (p EffectivePolicy) RequestTTY() RequestTTYMode {
	return vo(p.v, p.o.RequestTTY(), RequestTTYAuto)
}
func (p EffectivePolicy) SendEnv() EnvFilter {
	if !p.v {
		return UnsetEnvFilter()
	}
	return p.o.SendEnv()
}
func (p EffectivePolicy) SetEnv() EnvSet {
	if !p.v {
		return UnsetEnvSet()
	}
	return p.o.SetEnv()
}
func (p EffectivePolicy) RemoteCommand() algebraic.Option[RemoteCommandSpec] {
	return algebraic.OrZero(p.v, p.o.RemoteCommand())
}
func (p EffectivePolicy) EscapeChar() EscapeCharSpec {
	return vo(p.v, p.o.EscapeChar(), DefaultEscapeCharSpec())
}
func (p EffectivePolicy) SessionType() SessionTypeMode {
	return vo(p.v, p.o.SessionType(), SessionTypeDefault)
}
func (p EffectivePolicy) StdinNull() bool { return p.v && p.o.StdinNull().OrElse(false) }
func (p EffectivePolicy) ForkAfterAuthentication() bool {
	return p.v && p.o.ForkAfterAuthentication().OrElse(false)
}
func (p EffectivePolicy) PermitLocalCommand() bool {
	return p.v && p.o.PermitLocalCommand().OrElse(false)
}
func (p EffectivePolicy) LocalCommand() algebraic.Option[SanitizedCmd] {
	if p.PermitLocalCommand() {
		return p.o.LocalCommand()
	}
	return algebraic.None[SanitizedCmd]()
}

func (p EffectivePolicy) PercentC(localHost, fallbackUser string) (string, error) {
	if !p.v {
		return "", ErrInvalidEndpoint
	}
	user := fallbackUser
	if u, ok := p.User().Get(); ok {
		user = u.String()
	}
	jumpHost, err := formatActiveJumpForPercentC(p.Proxy())
	if err != nil {
		return "", err
	}
	return ComputeConnectionHash(localHost, p.endpoint.Host().String(), p.endpoint.Port(), user, jumpHost)
}
func formatActiveJumpForPercentC(route ProxyRoute) (string, error) {
	if err := ValidateProxyRoute(route); err != nil {
		return "", err
	}
	switch v := route.(type) {
	case nil, *ProxyUnset, *ProxyDisabled, *ProxyCommandSpec:
		return "", nil
	case *ProxyJumpChain:
		hops := v.hops.Slice()
		return hops[len(hops)-1].Host(), nil
	default:
		return "", ErrInvalidProxyRoute
	}
}

func (p EffectivePolicy) Equal(o EffectivePolicy) bool {
	return p.v && o.v && p.origin == o.origin &&
		p.endpoint.Equal(o.endpoint) && p.originalHost.Equal(o.originalHost) && p.o.Equal(o.o) &&
		slices.Equal(p.ciphers, o.ciphers) && slices.Equal(p.macs, o.macs) &&
		slices.Equal(p.kexAlgorithms, o.kexAlgorithms) && slices.Equal(p.hostKeyAlgos, o.hostKeyAlgos)
}
