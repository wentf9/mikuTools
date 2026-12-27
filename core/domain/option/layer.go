package option

import "github.com/wentf9/xops-cli/core/domain/algebraic"

type sessionFwdLayer struct {
	fa        algebraic.FirstWins[ForwardAgentSpec]
	fx11      algebraic.FirstWins[bool]
	fx11Tr    algebraic.FirstWins[bool]
	fx11To    algebraic.FirstWins[algebraic.Duration]
	xauthLoc  algebraic.FirstWins[XAuthLocationSpec]
	lf, rf    ForwardList
	df        DynamicForwardList
	gp        algebraic.FirstWins[GatewayPortsMode]
	eoff, caf algebraic.FirstWins[bool]
	slbu      algebraic.FirstWins[bool]
	slbm      algebraic.FirstWins[StreamLocalBindMask]
	tun       algebraic.FirstWins[TunnelMode]
	tdev      algebraic.FirstWins[TunnelDeviceSpec]
	tty       algebraic.FirstWins[RequestTTYMode]
	send      EnvFilter
	set       EnvSet
	rcmd      algebraic.FirstWins[RemoteCommandSpec]
	esc       algebraic.FirstWins[EscapeCharSpec]
	st        algebraic.FirstWins[SessionTypeMode]
	sn, faa   algebraic.FirstWins[bool]
	plc       algebraic.FirstWins[bool]
	lcmd      algebraic.FirstWins[SanitizedCmd]
}

type optionLayerData struct {
	host       algebraic.FirstWins[HostNameSpec]
	port       algebraic.FirstWins[uint16]
	user       algebraic.FirstWins[Username]
	proxy      ProxyRoute
	ctrl       ControlPolicy
	af         algebraic.FirstWins[AddressFamily]
	ct, sai    algebraic.FirstWins[algebraic.Duration]
	sacm       algebraic.FirstWins[uint32]
	ka         algebraic.FirstWins[bool]
	ciph, macs AlgoPolicy
	kex, hka   AlgoPolicy
	ids, certs PathList
	ag         algebraic.FirstWins[IdentityAgentSpec]
	pk, pw, ki algebraic.FirstWins[bool]
	idOnly     algebraic.FirstWins[bool]
	pref       algebraic.FirstWins[PreferredAuthList]
	batch      algebraic.FirstWins[bool]
	shk        algebraic.FirstWins[StrictHostKeyCheckingMode]
	ukh, gkh   KnownHostsList
	hkh        algebraic.FirstWins[bool]
	dns        algebraic.FirstWins[VerifyHostKeyDNSMode]
	sf         sessionFwdLayer
}

//xops:opaque
//xops:failclosed
type OptionLayer struct {
	_ [0]func() // preserve compile-time non-comparability (must use Equal, never ==)
	d *optionLayerData
}

func UnsetOptionLayer() OptionLayer { return OptionLayer{} }

func setFW[T any](dst *algebraic.FirstWins[T], v T, ok bool) {
	if ok {
		*dst = algebraic.NewFirstWins(v)
	}
}

//go:noinline
func (l OptionLayer) copyData() *optionLayerData {
	next := new(optionLayerData)
	if l.d != nil {
		*next = *l.d
	}
	return next
}

func wrapLayerData(d *optionLayerData) OptionLayer {
	if d == nil || d.isUnset() {
		return OptionLayer{}
	}
	return OptionLayer{d: d}
}

func (l OptionLayer) withSet(ok bool, fn func(*optionLayerData)) OptionLayer {
	if !ok {
		return l
	}
	next := l.copyData()
	fn(next)
	return OptionLayer{d: next}
}

func (l OptionLayer) withAlgo(p AlgoPolicy, field func(*optionLayerData) *AlgoPolicy) OptionLayer {
	empty := p.op == AlgoOpUnset && len(p.tokens) == 0
	if empty && (l.d == nil || (field(l.d).op == AlgoOpUnset && len(field(l.d).tokens) == 0)) {
		return l
	}
	next := l.copyData()
	*field(next) = p.clone()
	if empty {
		return wrapLayerData(next)
	}
	return OptionLayer{d: next}
}

func (l OptionLayer) withPaths(p PathList, field func(*optionLayerData) *PathList) OptionLayer {
	empty := p.state == PathListUnset && !p.terminated && len(p.items) == 0
	if empty && (l.d == nil || (field(l.d).state == PathListUnset && !field(l.d).terminated && len(field(l.d).items) == 0)) {
		return l
	}
	next := l.copyData()
	*field(next) = p.clone()
	if empty {
		return wrapLayerData(next)
	}
	return OptionLayer{d: next}
}

func (l OptionLayer) withKnownHosts(p KnownHostsList, field func(*optionLayerData) *KnownHostsList) OptionLayer {
	empty := p.state == PathListUnset && len(p.items) == 0
	if empty && (l.d == nil || (field(l.d).state == PathListUnset && len(field(l.d).items) == 0)) {
		return l
	}
	next := l.copyData()
	*field(next) = p.clone()
	if empty {
		return wrapLayerData(next)
	}
	return OptionLayer{d: next}
}

func (l OptionLayer) withForwards(f ForwardList, field func(*optionLayerData) *ForwardList) OptionLayer {
	empty := len(f.items) == 0
	if empty && (l.d == nil || len(field(l.d).items) == 0) {
		return l
	}
	next := l.copyData()
	*field(next) = f.Clone()
	if empty {
		return wrapLayerData(next)
	}
	return OptionLayer{d: next}
}

func (l OptionLayer) WithHostName(h HostNameSpec) OptionLayer {
	return l.withSet(h.IsValid(), func(d *optionLayerData) { d.host = algebraic.NewFirstWins(h) })
}
func (l OptionLayer) WithPort(p uint16) OptionLayer {
	return l.withSet(p != 0, func(d *optionLayerData) { d.port = algebraic.NewFirstWins(p) })
}
func (l OptionLayer) WithUser(u Username) OptionLayer {
	return l.withSet(u.IsValid(), func(d *optionLayerData) { d.user = algebraic.NewFirstWins(u) })
}
func (l OptionLayer) WithProxyRoute(r ProxyRoute) OptionLayer {
	empty := isProxyUnsetOrNil(r)
	if empty && (l.d == nil || isProxyUnsetOrNil(l.d.proxy)) {
		return l
	}
	next := l.copyData()
	next.proxy = r
	if empty {
		return wrapLayerData(next)
	}
	return OptionLayer{d: next}
}
func (l OptionLayer) WithControlPolicy(c ControlPolicy) OptionLayer {
	empty := isControlPolicyZero(c)
	if empty && (l.d == nil || isControlPolicyZero(l.d.ctrl)) {
		return l
	}
	next := l.copyData()
	next.ctrl = c
	if empty {
		return wrapLayerData(next)
	}
	return OptionLayer{d: next}
}
func (l OptionLayer) WithAddressFamily(f AddressFamily) OptionLayer {
	return l.withSet(f.IsSet(), func(d *optionLayerData) { d.af = algebraic.NewFirstWins(f) })
}
func (l OptionLayer) WithConnectTimeout(d algebraic.Duration) OptionLayer {
	return l.withSet(!d.IsNegative(), func(dst *optionLayerData) { dst.ct = algebraic.NewFirstWins(d) })
}
func (l OptionLayer) WithServerAliveInterval(d algebraic.Duration) OptionLayer {
	return l.withSet(!d.IsNegative(), func(dst *optionLayerData) { dst.sai = algebraic.NewFirstWins(d) })
}
func (l OptionLayer) WithServerAliveCountMax(n uint32) OptionLayer {
	return l.withSet(true, func(d *optionLayerData) { d.sacm = algebraic.NewFirstWins(n) })
}
func (l OptionLayer) WithTCPKeepAlive(v bool) OptionLayer {
	return l.withSet(true, func(d *optionLayerData) { d.ka = algebraic.NewFirstWins(v) })
}
func (l OptionLayer) WithCiphers(p AlgoPolicy) OptionLayer {
	return l.withAlgo(p, func(d *optionLayerData) *AlgoPolicy { return &d.ciph })
}
func (l OptionLayer) WithMACs(p AlgoPolicy) OptionLayer {
	return l.withAlgo(p, func(d *optionLayerData) *AlgoPolicy { return &d.macs })
}
func (l OptionLayer) WithKexAlgorithms(p AlgoPolicy) OptionLayer {
	return l.withAlgo(p, func(d *optionLayerData) *AlgoPolicy { return &d.kex })
}
func (l OptionLayer) WithHostKeyAlgorithms(p AlgoPolicy) OptionLayer {
	return l.withAlgo(p, func(d *optionLayerData) *AlgoPolicy { return &d.hka })
}
func (l OptionLayer) WithIdentityFiles(p PathList) OptionLayer {
	return l.withPaths(p, func(d *optionLayerData) *PathList { return &d.ids })
}
func (l OptionLayer) WithCertificateFiles(p PathList) OptionLayer {
	return l.withPaths(p, func(d *optionLayerData) *PathList { return &d.certs })
}
func (l OptionLayer) WithIdentityAgent(a IdentityAgentSpec) OptionLayer {
	return l.withSet(a.IsValid(), func(d *optionLayerData) { d.ag = algebraic.NewFirstWins(a) })
}
func (l OptionLayer) WithPubkeyAuthentication(v bool) OptionLayer {
	return l.withSet(true, func(d *optionLayerData) { d.pk = algebraic.NewFirstWins(v) })
}
func (l OptionLayer) WithPasswordAuthentication(v bool) OptionLayer {
	return l.withSet(true, func(d *optionLayerData) { d.pw = algebraic.NewFirstWins(v) })
}
func (l OptionLayer) WithKbdInteractiveAuthentication(v bool) OptionLayer {
	return l.withSet(true, func(d *optionLayerData) { d.ki = algebraic.NewFirstWins(v) })
}
func (l OptionLayer) WithIdentitiesOnly(v bool) OptionLayer {
	return l.withSet(true, func(d *optionLayerData) { d.idOnly = algebraic.NewFirstWins(v) })
}
func (l OptionLayer) WithPreferredAuthentications(p PreferredAuthList) OptionLayer {
	return l.withSet(p.IsValid(), func(d *optionLayerData) { d.pref = algebraic.NewFirstWins(p.Clone()) })
}
func (l OptionLayer) WithBatchMode(v bool) OptionLayer {
	return l.withSet(true, func(d *optionLayerData) { d.batch = algebraic.NewFirstWins(v) })
}
func (l OptionLayer) WithStrictHostKeyChecking(m StrictHostKeyCheckingMode) OptionLayer {
	return l.withSet(m.IsSet(), func(d *optionLayerData) { d.shk = algebraic.NewFirstWins(m) })
}
func (l OptionLayer) WithUserKnownHostsFiles(p KnownHostsList) OptionLayer {
	return l.withKnownHosts(p, func(d *optionLayerData) *KnownHostsList { return &d.ukh })
}
func (l OptionLayer) WithGlobalKnownHostsFiles(p KnownHostsList) OptionLayer {
	return l.withKnownHosts(p, func(d *optionLayerData) *KnownHostsList { return &d.gkh })
}
func (l OptionLayer) WithHashKnownHosts(v bool) OptionLayer {
	return l.withSet(true, func(d *optionLayerData) { d.hkh = algebraic.NewFirstWins(v) })
}
func (l OptionLayer) WithVerifyHostKeyDNS(m VerifyHostKeyDNSMode) OptionLayer {
	return l.withSet(m.IsSet(), func(d *optionLayerData) { d.dns = algebraic.NewFirstWins(m) })
}
func (l OptionLayer) WithForwardAgent(v bool) OptionLayer {
	return l.withSet(true, func(d *optionLayerData) { d.sf.fa = algebraic.NewFirstWins(forwardAgentFromBool(v)) })
}
func (l OptionLayer) WithForwardAgentSpec(f ForwardAgentSpec) OptionLayer {
	return l.withSet(f.IsValid(), func(d *optionLayerData) { d.sf.fa = algebraic.NewFirstWins(f) })
}
func (l OptionLayer) WithForwardX11(v bool) OptionLayer {
	return l.withSet(true, func(d *optionLayerData) { d.sf.fx11 = algebraic.NewFirstWins(v) })
}
func (l OptionLayer) WithForwardX11Trusted(v bool) OptionLayer {
	return l.withSet(true, func(d *optionLayerData) { d.sf.fx11Tr = algebraic.NewFirstWins(v) })
}
func (l OptionLayer) WithForwardX11Timeout(d algebraic.Duration) OptionLayer {
	return l.withSet(IsValidForwardX11Timeout(d), func(dst *optionLayerData) { dst.sf.fx11To = algebraic.NewFirstWins(d) })
}
func (l OptionLayer) WithXAuthLocation(x XAuthLocationSpec) OptionLayer {
	return l.withSet(x.IsValid(), func(d *optionLayerData) { d.sf.xauthLoc = algebraic.NewFirstWins(x) })
}
func (l OptionLayer) WithLocalForwards(f ForwardList) OptionLayer {
	return l.withForwards(f, func(d *optionLayerData) *ForwardList { return &d.sf.lf })
}
func (l OptionLayer) WithRemoteForwards(f ForwardList) OptionLayer {
	return l.withForwards(f, func(d *optionLayerData) *ForwardList { return &d.sf.rf })
}
func (l OptionLayer) WithDynamicForwards(f DynamicForwardList) OptionLayer {
	empty := len(f.items) == 0
	if empty && (l.d == nil || len(l.d.sf.df.items) == 0) {
		return l
	}
	next := l.copyData()
	next.sf.df = f.Clone()
	if empty {
		return wrapLayerData(next)
	}
	return OptionLayer{d: next}
}
func (l OptionLayer) WithGatewayPorts(m GatewayPortsMode) OptionLayer {
	return l.withSet(m.IsSet(), func(d *optionLayerData) { d.sf.gp = algebraic.NewFirstWins(m) })
}
func (l OptionLayer) WithExitOnForwardFailure(v bool) OptionLayer {
	return l.withSet(true, func(d *optionLayerData) { d.sf.eoff = algebraic.NewFirstWins(v) })
}
func (l OptionLayer) WithClearAllForwardings(v bool) OptionLayer {
	return l.withSet(true, func(d *optionLayerData) { d.sf.caf = algebraic.NewFirstWins(v) })
}
func (l OptionLayer) WithStreamLocalBindUnlink(v bool) OptionLayer {
	return l.withSet(true, func(d *optionLayerData) { d.sf.slbu = algebraic.NewFirstWins(v) })
}
func (l OptionLayer) WithStreamLocalBindMask(m StreamLocalBindMask) OptionLayer {
	return l.withSet(m.IsValid(), func(d *optionLayerData) { d.sf.slbm = algebraic.NewFirstWins(m) })
}
func (l OptionLayer) WithTunnel(m TunnelMode) OptionLayer {
	return l.withSet(m.IsSet(), func(d *optionLayerData) { d.sf.tun = algebraic.NewFirstWins(m) })
}
func (l OptionLayer) WithTunnelDevice(d TunnelDeviceSpec) OptionLayer {
	return l.withSet(d.IsValid(), func(dst *optionLayerData) { dst.sf.tdev = algebraic.NewFirstWins(d) })
}
func (l OptionLayer) WithRequestTTY(m RequestTTYMode) OptionLayer {
	return l.withSet(m.IsSet(), func(d *optionLayerData) { d.sf.tty = algebraic.NewFirstWins(m) })
}
func (l OptionLayer) WithSendEnv(f EnvFilter) OptionLayer {
	empty := len(f.ops) == 0
	if empty && (l.d == nil || len(l.d.sf.send.ops) == 0) {
		return l
	}
	next := l.copyData()
	next.sf.send = f.Clone()
	if empty {
		return wrapLayerData(next)
	}
	return OptionLayer{d: next}
}
func (l OptionLayer) WithSetEnv(s EnvSet) OptionLayer {
	empty := len(s.pairs) == 0
	if empty && (l.d == nil || len(l.d.sf.set.pairs) == 0) {
		return l
	}
	next := l.copyData()
	next.sf.set = s.Clone()
	if empty {
		return wrapLayerData(next)
	}
	return OptionLayer{d: next}
}
func (l OptionLayer) WithRemoteCommand(c RemoteCommandSpec) OptionLayer {
	return l.withSet(c.IsValid(), func(d *optionLayerData) { d.sf.rcmd = algebraic.NewFirstWins(c) })
}
func (l OptionLayer) WithEscapeChar(e EscapeCharSpec) OptionLayer {
	return l.withSet(e.IsValid(), func(d *optionLayerData) { d.sf.esc = algebraic.NewFirstWins(e) })
}
func (l OptionLayer) WithSessionType(m SessionTypeMode) OptionLayer {
	return l.withSet(m.IsSet(), func(d *optionLayerData) { d.sf.st = algebraic.NewFirstWins(m) })
}
func (l OptionLayer) WithStdinNull(v bool) OptionLayer {
	return l.withSet(true, func(d *optionLayerData) { d.sf.sn = algebraic.NewFirstWins(v) })
}
func (l OptionLayer) WithForkAfterAuthentication(v bool) OptionLayer {
	return l.withSet(true, func(d *optionLayerData) { d.sf.faa = algebraic.NewFirstWins(v) })
}
func (l OptionLayer) WithPermitLocalCommand(v bool) OptionLayer {
	return l.withSet(true, func(d *optionLayerData) { d.sf.plc = algebraic.NewFirstWins(v) })
}
func (l OptionLayer) WithLocalCommand(c SanitizedCmd) OptionLayer {
	return l.withSet(c.IsValid(), func(d *optionLayerData) { d.sf.lcmd = algebraic.NewFirstWins(c) })
}

func (l OptionLayer) HostName() algebraic.Option[HostNameSpec] {
	if l.d == nil {
		return algebraic.None[HostNameSpec]()
	}
	return l.d.host.ToOption()
}
func (l OptionLayer) Port() algebraic.Option[uint16] {
	if l.d == nil {
		return algebraic.None[uint16]()
	}
	return l.d.port.ToOption()
}
func (l OptionLayer) User() algebraic.Option[Username] {
	if l.d == nil {
		return algebraic.None[Username]()
	}
	return l.d.user.ToOption()
}
func (l OptionLayer) Control() ControlPolicy {
	if l.d == nil {
		return UnsetControlPolicy()
	}
	return l.d.ctrl
}
func (l OptionLayer) AddressFamily() algebraic.Option[AddressFamily] {
	if l.d == nil {
		return algebraic.None[AddressFamily]()
	}
	return l.d.af.ToOption()
}
func (l OptionLayer) ConnectTimeout() algebraic.Option[algebraic.Duration] {
	if l.d == nil {
		return algebraic.None[algebraic.Duration]()
	}
	return l.d.ct.ToOption()
}
func (l OptionLayer) ServerAliveInterval() algebraic.Option[algebraic.Duration] {
	if l.d == nil {
		return algebraic.None[algebraic.Duration]()
	}
	return l.d.sai.ToOption()
}
func (l OptionLayer) ServerAliveCountMax() algebraic.Option[uint32] {
	if l.d == nil {
		return algebraic.None[uint32]()
	}
	return l.d.sacm.ToOption()
}
func (l OptionLayer) TCPKeepAlive() algebraic.Option[bool] {
	if l.d == nil {
		return algebraic.None[bool]()
	}
	return l.d.ka.ToOption()
}
func (l OptionLayer) Ciphers() AlgoPolicy {
	if l.d == nil {
		return UnsetAlgoPolicy()
	}
	return l.d.ciph.clone()
}
func (l OptionLayer) MACs() AlgoPolicy {
	if l.d == nil {
		return UnsetAlgoPolicy()
	}
	return l.d.macs.clone()
}
func (l OptionLayer) KexAlgorithms() AlgoPolicy {
	if l.d == nil {
		return UnsetAlgoPolicy()
	}
	return l.d.kex.clone()
}
func (l OptionLayer) HostKeyAlgorithms() AlgoPolicy {
	if l.d == nil {
		return UnsetAlgoPolicy()
	}
	return l.d.hka.clone()
}
func (l OptionLayer) IdentityFiles() PathList {
	if l.d == nil {
		return UnsetPathList()
	}
	return l.d.ids.clone()
}
func (l OptionLayer) CertificateFiles() PathList {
	if l.d == nil {
		return UnsetPathList()
	}
	return l.d.certs.clone()
}
func (l OptionLayer) IdentityAgent() algebraic.Option[IdentityAgentSpec] {
	if l.d == nil {
		return algebraic.None[IdentityAgentSpec]()
	}
	return l.d.ag.ToOption()
}
func (l OptionLayer) PubkeyAuthentication() algebraic.Option[bool] {
	if l.d == nil {
		return algebraic.None[bool]()
	}
	return l.d.pk.ToOption()
}
func (l OptionLayer) PasswordAuthentication() algebraic.Option[bool] {
	if l.d == nil {
		return algebraic.None[bool]()
	}
	return l.d.pw.ToOption()
}
func (l OptionLayer) KbdInteractiveAuthentication() algebraic.Option[bool] {
	if l.d == nil {
		return algebraic.None[bool]()
	}
	return l.d.ki.ToOption()
}
func (l OptionLayer) IdentitiesOnly() algebraic.Option[bool] {
	if l.d == nil {
		return algebraic.None[bool]()
	}
	return l.d.idOnly.ToOption()
}
func (l OptionLayer) BatchMode() algebraic.Option[bool] {
	if l.d == nil {
		return algebraic.None[bool]()
	}
	return l.d.batch.ToOption()
}
func (l OptionLayer) StrictHostKeyChecking() algebraic.Option[StrictHostKeyCheckingMode] {
	if l.d == nil {
		return algebraic.None[StrictHostKeyCheckingMode]()
	}
	return l.d.shk.ToOption()
}
func (l OptionLayer) UserKnownHostsFiles() KnownHostsList {
	if l.d == nil {
		return UnsetKnownHostsList()
	}
	return l.d.ukh.clone()
}
func (l OptionLayer) GlobalKnownHostsFiles() KnownHostsList {
	if l.d == nil {
		return UnsetKnownHostsList()
	}
	return l.d.gkh.clone()
}
func (l OptionLayer) HashKnownHosts() algebraic.Option[bool] {
	if l.d == nil {
		return algebraic.None[bool]()
	}
	return l.d.hkh.ToOption()
}
func (l OptionLayer) VerifyHostKeyDNS() algebraic.Option[VerifyHostKeyDNSMode] {
	if l.d == nil {
		return algebraic.None[VerifyHostKeyDNSMode]()
	}
	return l.d.dns.ToOption()
}
func (l OptionLayer) ForwardAgent() algebraic.Option[bool] {
	if l.d == nil {
		return algebraic.None[bool]()
	}
	if f, ok := l.d.sf.fa.Get(); ok {
		return algebraic.Some(f.IsEnabled())
	}
	return algebraic.None[bool]()
}
func (l OptionLayer) ForwardAgentSpec() algebraic.Option[ForwardAgentSpec] {
	if l.d == nil {
		return algebraic.None[ForwardAgentSpec]()
	}
	return l.d.sf.fa.ToOption()
}
func (l OptionLayer) ForwardX11() algebraic.Option[bool] {
	if l.d == nil {
		return algebraic.None[bool]()
	}
	return l.d.sf.fx11.ToOption()
}
func (l OptionLayer) ForwardX11Trusted() algebraic.Option[bool] {
	if l.d == nil {
		return algebraic.None[bool]()
	}
	return l.d.sf.fx11Tr.ToOption()
}
func (l OptionLayer) ForwardX11Timeout() algebraic.Option[algebraic.Duration] {
	if l.d == nil {
		return algebraic.None[algebraic.Duration]()
	}
	return l.d.sf.fx11To.ToOption()
}
func (l OptionLayer) XAuthLocation() algebraic.Option[XAuthLocationSpec] {
	if l.d == nil {
		return algebraic.None[XAuthLocationSpec]()
	}
	return l.d.sf.xauthLoc.ToOption()
}
func (l OptionLayer) LocalForwards() ForwardList {
	if l.d == nil {
		return UnsetForwardList()
	}
	return l.d.sf.lf.Clone()
}
func (l OptionLayer) RemoteForwards() ForwardList {
	if l.d == nil {
		return UnsetForwardList()
	}
	return l.d.sf.rf.Clone()
}
func (l OptionLayer) DynamicForwards() DynamicForwardList {
	if l.d == nil {
		return UnsetDynamicForwardList()
	}
	return l.d.sf.df.Clone()
}
func (l OptionLayer) GatewayPorts() algebraic.Option[GatewayPortsMode] {
	if l.d == nil {
		return algebraic.None[GatewayPortsMode]()
	}
	return l.d.sf.gp.ToOption()
}
func (l OptionLayer) ExitOnForwardFailure() algebraic.Option[bool] {
	if l.d == nil {
		return algebraic.None[bool]()
	}
	return l.d.sf.eoff.ToOption()
}
func (l OptionLayer) ClearAllForwardings() algebraic.Option[bool] {
	if l.d == nil {
		return algebraic.None[bool]()
	}
	return l.d.sf.caf.ToOption()
}
func (l OptionLayer) StreamLocalBindUnlink() algebraic.Option[bool] {
	if l.d == nil {
		return algebraic.None[bool]()
	}
	return l.d.sf.slbu.ToOption()
}
func (l OptionLayer) StreamLocalBindMask() algebraic.Option[StreamLocalBindMask] {
	if l.d == nil {
		return algebraic.None[StreamLocalBindMask]()
	}
	return l.d.sf.slbm.ToOption()
}
func (l OptionLayer) Tunnel() algebraic.Option[TunnelMode] {
	if l.d == nil {
		return algebraic.None[TunnelMode]()
	}
	return l.d.sf.tun.ToOption()
}
func (l OptionLayer) TunnelDevice() algebraic.Option[TunnelDeviceSpec] {
	if l.d == nil {
		return algebraic.None[TunnelDeviceSpec]()
	}
	return l.d.sf.tdev.ToOption()
}
func (l OptionLayer) RequestTTY() algebraic.Option[RequestTTYMode] {
	if l.d == nil {
		return algebraic.None[RequestTTYMode]()
	}
	return l.d.sf.tty.ToOption()
}
func (l OptionLayer) SendEnv() EnvFilter {
	if l.d == nil {
		return UnsetEnvFilter()
	}
	return l.d.sf.send.Clone()
}
func (l OptionLayer) SetEnv() EnvSet {
	if l.d == nil {
		return UnsetEnvSet()
	}
	return l.d.sf.set.Clone()
}
func (l OptionLayer) RemoteCommand() algebraic.Option[RemoteCommandSpec] {
	if l.d == nil {
		return algebraic.None[RemoteCommandSpec]()
	}
	return l.d.sf.rcmd.ToOption()
}
func (l OptionLayer) EscapeChar() algebraic.Option[EscapeCharSpec] {
	if l.d == nil {
		return algebraic.None[EscapeCharSpec]()
	}
	return l.d.sf.esc.ToOption()
}
func (l OptionLayer) SessionType() algebraic.Option[SessionTypeMode] {
	if l.d == nil {
		return algebraic.None[SessionTypeMode]()
	}
	return l.d.sf.st.ToOption()
}
func (l OptionLayer) StdinNull() algebraic.Option[bool] {
	if l.d == nil {
		return algebraic.None[bool]()
	}
	return l.d.sf.sn.ToOption()
}
func (l OptionLayer) ForkAfterAuthentication() algebraic.Option[bool] {
	if l.d == nil {
		return algebraic.None[bool]()
	}
	return l.d.sf.faa.ToOption()
}
func (l OptionLayer) PermitLocalCommand() algebraic.Option[bool] {
	if l.d == nil {
		return algebraic.None[bool]()
	}
	return l.d.sf.plc.ToOption()
}
func (l OptionLayer) LocalCommand() algebraic.Option[SanitizedCmd] {
	if l.d == nil {
		return algebraic.None[SanitizedCmd]()
	}
	return l.d.sf.lcmd.ToOption()
}
func (l OptionLayer) IsUnset() bool { return l.d == nil || l.d.isUnset() }
func (l OptionLayer) IsZero() bool  { return l.IsUnset() }
func (l OptionLayer) Proxy() ProxyRoute {
	if l.d == nil || l.d.proxy == nil {
		return NewProxyUnset()
	}
	return l.d.proxy
}
func (l OptionLayer) PreferredAuthentications() algebraic.Option[PreferredAuthList] {
	if l.d == nil {
		return algebraic.None[PreferredAuthList]()
	}
	if v, ok := l.d.pref.Get(); ok {
		return algebraic.Some(v.Clone())
	}
	return algebraic.None[PreferredAuthList]()
}
