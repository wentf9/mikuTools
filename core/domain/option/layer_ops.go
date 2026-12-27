package option

import (
	"github.com/wentf9/xops-cli/core/domain/algebraic"
	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
)

func (l OptionLayer) ApplyParsedOption(opt ParsedOption) OptionLayer {
	if !opt.valid {
		return l
	}
	if opt.key == KeySendEnv {
		var optSend EnvFilter
		if opt.layer.d != nil {
			optSend = opt.layer.d.sf.send
		}
		if l.d == nil && len(optSend.ops) == 0 {
			return l
		}
		next := l.copyData()
		next.sf.send = optSend.Compose(next.sf.send)
		return wrapLayerData(next)
	}
	return l.Compose(opt.layer)
}

func (l OptionLayer) clone() OptionLayer {
	return l
}

type (
	validChecker interface{ IsValid() bool }
	setChecker   interface{ IsSet() bool }
)

func badVal(v validChecker, ok bool) bool { return ok && !v.IsValid() }
func badEnum(v setChecker, ok bool) bool  { return ok && !v.IsSet() }

func (l OptionLayer) Validate() error {
	if l.d == nil {
		return nil
	}
	return l.d.validate()
}

func (d *optionLayerData) validate() error {
	if err := ValidateProxyRoute(d.proxy); err != nil {
		return err
	}
	if d.hasInvalidConnScalar() || d.sf.hasInvalidScalar() || !d.sf.hasValidContainers() {
		return domi18n.EF(ErrInvalidOption, domi18n.KeyCommonFieldValueInvalid, domi18n.Str("field", "option_layer"))
	}
	if cmd, ok := d.sf.lcmd.Get(); ok {
		if !cmd.IsValid() {
			return domi18n.EF(ErrInvalidOption, domi18n.KeyCommonFieldValueInvalid, domi18n.Str("field", "local_command"))
		}
		if _, err := validateLocalSanitizedCmd(cmd.raw, ErrInvalidOption, ErrInvalidPercentInput); err != nil {
			return err
		}
	}
	return nil
}

func (d *optionLayerData) hasInvalidConnScalar() bool {
	return (d.port.IsSet() && d.port.OrElse(0) == 0) || badVal(d.host.Get()) || badVal(d.user.Get()) ||
		badEnum(d.af.Get()) || badEnum(d.shk.Get()) || badEnum(d.dns.Get()) || badVal(d.ag.Get()) || badVal(d.pref.Get()) ||
		(d.ct.IsSet() && d.ct.OrElse(algebraic.ZeroDuration()).IsNegative()) ||
		(d.sai.IsSet() && d.sai.OrElse(algebraic.ZeroDuration()).IsNegative())
}
func (s *sessionFwdLayer) hasInvalidScalar() bool {
	return badVal(s.fa.Get()) ||
		(s.fx11To.IsSet() && !IsValidForwardX11Timeout(s.fx11To.OrElse(algebraic.ZeroDuration()))) ||
		badVal(s.xauthLoc.Get()) || badEnum(s.gp.Get()) || badVal(s.slbm.Get()) || badEnum(s.tun.Get()) || badVal(s.tdev.Get()) ||
		badEnum(s.tty.Get()) || badVal(s.rcmd.Get()) || badVal(s.esc.Get()) || badEnum(s.st.Get())
}
func (s *sessionFwdLayer) hasValidContainers() bool {
	return s.lf.IsValidLocal() && s.rf.IsValidRemote() && s.df.IsValidAll() && s.set.IsValidAll()
}

func (l OptionLayer) Compose(lo OptionLayer) OptionLayer {
	if l.d == nil {
		return lo
	}
	if lo.d == nil {
		return l
	}
	a, b := l.d, lo.d
	pref := a.pref.Combine(b.pref)
	if pa, ok := pref.Get(); ok {
		pref = algebraic.NewFirstWins(pa.Clone())
	}
	return wrapLayerData(&optionLayerData{
		a.host.Combine(b.host), a.port.Combine(b.port), a.user.Combine(b.user),
		ComposeProxyRoute(a.proxy, b.proxy), a.ctrl.Compose(b.ctrl),
		a.af.Combine(b.af), a.ct.Combine(b.ct), a.sai.Combine(b.sai), a.sacm.Combine(b.sacm), a.ka.Combine(b.ka),
		a.ciph.Compose(b.ciph), a.macs.Compose(b.macs), a.kex.Compose(b.kex), a.hka.Compose(b.hka),
		a.ids.Compose(b.ids), a.certs.Compose(b.certs),
		a.ag.Combine(b.ag), a.pk.Combine(b.pk), a.pw.Combine(b.pw), a.ki.Combine(b.ki),
		a.idOnly.Combine(b.idOnly), pref, a.batch.Combine(b.batch), a.shk.Combine(b.shk),
		a.ukh.Compose(b.ukh), a.gkh.Compose(b.gkh), a.hkh.Combine(b.hkh), a.dns.Combine(b.dns),
		a.sf.compose(&b.sf),
	})
}
func (s *sessionFwdLayer) compose(lo *sessionFwdLayer) sessionFwdLayer {
	return sessionFwdLayer{
		s.fa.Combine(lo.fa), s.fx11.Combine(lo.fx11), s.fx11Tr.Combine(lo.fx11Tr),
		s.fx11To.Combine(lo.fx11To), s.xauthLoc.Combine(lo.xauthLoc),
		s.lf.Compose(lo.lf), s.rf.Compose(lo.rf), s.df.Compose(lo.df),
		s.gp.Combine(lo.gp), s.eoff.Combine(lo.eoff), s.caf.Combine(lo.caf),
		s.slbu.Combine(lo.slbu), s.slbm.Combine(lo.slbm), s.tun.Combine(lo.tun), s.tdev.Combine(lo.tdev),
		s.tty.Combine(lo.tty), s.send.Compose(lo.send), s.set.Compose(lo.set),
		s.rcmd.Combine(lo.rcmd), s.esc.Combine(lo.esc), s.st.Combine(lo.st),
		s.sn.Combine(lo.sn), s.faa.Combine(lo.faa), s.plc.Combine(lo.plc), s.lcmd.Combine(lo.lcmd),
	}
}

func FoldOptionLayers(layers ...OptionLayer) OptionLayer {
	return foldMonoid(UnsetOptionLayer(), OptionLayer.Compose, layers)
}

func (l OptionLayer) StripIntermediateHopOptions() OptionLayer {
	if l.d == nil || l.d.sf.isUnset() {
		return l
	}
	next := *l.d
	next.sf = sessionFwdLayer{}
	return wrapLayerData(&next)
}

func (l OptionLayer) WithoutEntityTargetAndProxyFields() OptionLayer {
	if l.d == nil {
		return l
	}
	if l.d.host.IsUnset() && l.d.port.IsUnset() && l.d.user.IsUnset() && isProxyUnsetOrNil(l.d.proxy) {
		return l
	}
	next := *l.d
	next.host = algebraic.UnsetFirstWins[HostNameSpec]()
	next.port = algebraic.UnsetFirstWins[uint16]()
	next.user = algebraic.UnsetFirstWins[Username]()
	next.proxy = nil
	return wrapLayerData(&next)
}

func (l OptionLayer) FirstNodeForbiddenOptionField() (string, bool) {
	if l.d == nil {
		return "", false
	}
	switch {
	case l.d.host.IsSet():
		return "hostname", true
	case l.d.port.IsSet():
		return "port", true
	case l.d.user.IsSet():
		return "user", true
	case !isProxyUnsetOrNil(l.d.proxy):
		return "proxy", true
	default:
		return "", false
	}
}

func isProxyUnsetOrNil(route ProxyRoute) bool {
	if route == nil {
		return true
	}
	_, isUnset := route.(*ProxyUnset)
	return isUnset
}

func isControlPolicyZero(c ControlPolicy) bool {
	return c.master.IsUnset() && c.path == (ControlPathSpec{}) && c.persist == (ControlPersistSpec{})
}

func (d *optionLayerData) isUnset() bool {
	return d.isConnUnset() && d.isAuthTrustUnset() && d.sf.isUnset()
}
func (d *optionLayerData) isConnUnset() bool {
	return d.host.IsUnset() && d.port.IsUnset() && d.user.IsUnset() &&
		isProxyUnsetOrNil(d.proxy) && isControlPolicyZero(d.ctrl) &&
		d.af.IsUnset() && d.ct.IsUnset() && d.sai.IsUnset() && d.sacm.IsUnset() && d.ka.IsUnset() &&
		d.ciph.op == AlgoOpUnset && len(d.ciph.tokens) == 0 &&
		d.macs.op == AlgoOpUnset && len(d.macs.tokens) == 0 &&
		d.kex.op == AlgoOpUnset && len(d.kex.tokens) == 0 &&
		d.hka.op == AlgoOpUnset && len(d.hka.tokens) == 0
}
func (d *optionLayerData) isAuthTrustUnset() bool {
	return d.ids.state == PathListUnset && !d.ids.terminated && len(d.ids.items) == 0 &&
		d.certs.state == PathListUnset && !d.certs.terminated && len(d.certs.items) == 0 &&
		d.ag.IsUnset() && d.pk.IsUnset() && d.pw.IsUnset() && d.ki.IsUnset() &&
		d.idOnly.IsUnset() && d.pref.IsUnset() && d.batch.IsUnset() && d.shk.IsUnset() &&
		d.ukh.state == PathListUnset && len(d.ukh.items) == 0 &&
		d.gkh.state == PathListUnset && len(d.gkh.items) == 0 &&
		d.hkh.IsUnset() && d.dns.IsUnset()
}
func (s *sessionFwdLayer) isUnset() bool {
	return s.fa.IsUnset() && s.fx11.IsUnset() && s.fx11Tr.IsUnset() &&
		s.fx11To.IsUnset() && s.xauthLoc.IsUnset() &&
		len(s.lf.items) == 0 && len(s.rf.items) == 0 && len(s.df.items) == 0 &&
		s.gp.IsUnset() && s.eoff.IsUnset() && s.caf.IsUnset() && s.slbu.IsUnset() &&
		s.slbm.IsUnset() && s.tun.IsUnset() && s.tdev.IsUnset() && s.tty.IsUnset() &&
		len(s.send.ops) == 0 && len(s.set.pairs) == 0 &&
		s.rcmd.IsUnset() && s.esc.IsUnset() && s.st.IsUnset() &&
		s.sn.IsUnset() && s.faa.IsUnset() && s.plc.IsUnset() && s.lcmd.IsUnset()
}

func (l OptionLayer) Equal(o OptionLayer) bool {
	if l.d == nil && o.d == nil {
		return true
	}
	if l.d == nil {
		return o.d.isUnset()
	}
	if o.d == nil {
		return l.d.isUnset()
	}
	return l.d.eqTMT(o.d) && l.d.eqAT(o.d) && l.d.sf.equal(&o.d.sf)
}
func (d *optionLayerData) eqTMT(o *optionLayerData) bool {
	return algebraic.EqualFirstWins(d.host, o.host) && algebraic.EqualFirstWins(d.port, o.port) &&
		algebraic.EqualFirstWins(d.user, o.user) && EqualProxyRoute(d.proxy, o.proxy) &&
		d.ctrl.Equal(o.ctrl) && algebraic.EqualFirstWins(d.af, o.af) &&
		algebraic.EqualFirstWins(d.ct, o.ct) && algebraic.EqualFirstWins(d.sai, o.sai) &&
		algebraic.EqualFirstWins(d.sacm, o.sacm) && algebraic.EqualFirstWins(d.ka, o.ka) &&
		d.ciph.Equal(o.ciph) && d.macs.Equal(o.macs) && d.kex.Equal(o.kex) && d.hka.Equal(o.hka)
}
func (d *optionLayerData) eqAT(o *optionLayerData) bool {
	paA, okA := d.pref.Get()
	paB, okB := o.pref.Get()
	return d.ids.Equal(o.ids) && d.certs.Equal(o.certs) && algebraic.EqualFirstWins(d.ag, o.ag) &&
		algebraic.EqualFirstWins(d.pk, o.pk) && algebraic.EqualFirstWins(d.pw, o.pw) &&
		algebraic.EqualFirstWins(d.ki, o.ki) && algebraic.EqualFirstWins(d.idOnly, o.idOnly) &&
		okA == okB && (!okA || paA.Equal(paB)) && algebraic.EqualFirstWins(d.batch, o.batch) &&
		algebraic.EqualFirstWins(d.shk, o.shk) && d.ukh.Equal(o.ukh) && d.gkh.Equal(o.gkh) &&
		algebraic.EqualFirstWins(d.hkh, o.hkh) && algebraic.EqualFirstWins(d.dns, o.dns)
}
func (s *sessionFwdLayer) equal(o *sessionFwdLayer) bool {
	return algebraic.EqualFirstWins(s.fa, o.fa) &&
		algebraic.EqualFirstWins(s.fx11, o.fx11) && algebraic.EqualFirstWins(s.fx11Tr, o.fx11Tr) &&
		algebraic.EqualFirstWins(s.fx11To, o.fx11To) && algebraic.EqualFirstWins(s.xauthLoc, o.xauthLoc) &&
		s.lf.Equal(o.lf) && s.rf.Equal(o.rf) &&
		s.df.Equal(o.df) && algebraic.EqualFirstWins(s.gp, o.gp) && algebraic.EqualFirstWins(s.eoff, o.eoff) &&
		algebraic.EqualFirstWins(s.caf, o.caf) && algebraic.EqualFirstWins(s.slbu, o.slbu) &&
		algebraic.EqualFirstWins(s.slbm, o.slbm) && algebraic.EqualFirstWins(s.tun, o.tun) &&
		algebraic.EqualFirstWins(s.tdev, o.tdev) && algebraic.EqualFirstWins(s.tty, o.tty) &&
		s.send.Equal(o.send) && s.set.Equal(o.set) && algebraic.EqualFirstWins(s.rcmd, o.rcmd) &&
		algebraic.EqualFirstWins(s.esc, o.esc) && algebraic.EqualFirstWins(s.st, o.st) &&
		algebraic.EqualFirstWins(s.sn, o.sn) && algebraic.EqualFirstWins(s.faa, o.faa) &&
		algebraic.EqualFirstWins(s.plc, o.plc) && algebraic.EqualFirstWins(s.lcmd, o.lcmd)
}
