package option

import (
	"bytes"
	jsonv2 "encoding/json/v2"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
)

func TestOptionLayerZeroCanonicalAndNilSafeGetters(t *testing.T) {
	var zero OptionLayer
	unset := UnsetOptionLayer()
	allocEmpty := OptionLayer{d: &optionLayerData{}}
	allocUnsetProxy := OptionLayer{d: &optionLayerData{proxy: NewProxyUnset()}}

	if zero.d != nil || unset.d != nil {
		t.Fatalf("zero/UnsetOptionLayer must keep d == nil")
	}
	for name, l := range map[string]OptionLayer{
		"zero":            zero,
		"unset":           unset,
		"allocEmpty":      allocEmpty,
		"allocUnsetProxy": allocUnsetProxy,
	} {
		if !l.IsUnset() || !l.IsZero() {
			t.Fatalf("%s must report IsUnset()==true && IsZero()==true", name)
		}
		if err := l.Validate(); err != nil {
			t.Fatalf("%s.Validate() = %v, want nil", name, err)
		}
		if f, bad := l.FirstNodeForbiddenOptionField(); bad || f != "" {
			t.Fatalf("%s.FirstNodeForbiddenOptionField() = (%q, %v), want (\"\", false)", name, f, bad)
		}
		if !l.Equal(zero) || !zero.Equal(l) || !l.Equal(allocEmpty) || !allocEmpty.Equal(l) {
			t.Fatalf("%s equality with zero/allocEmpty failed", name)
		}
		assertUnsetLayerAllGetters(t, name, l)
	}

	raw, err := jsonv2.Marshal(zero, jsonv2.Deterministic(true))
	if err != nil || !bytes.Equal(raw, []byte("{}")) {
		t.Fatalf("Marshal(zero) = (%q, %v), want ({}, nil)", raw, err)
	}
	for _, input := range []string{"{}", "null"} {
		dec := buildTestRichLayer(t)
		if err := jsonv2.Unmarshal([]byte(input), &dec); err != nil {
			t.Fatalf("Unmarshal(%s): %v", input, err)
		}
		if dec.d != nil || !dec.IsUnset() {
			t.Fatalf("Unmarshal(%s) must canonicalize to d == nil", input)
		}
	}
}

func assertUnsetLayerAllGetters(t *testing.T, name string, l OptionLayer) {
	t.Helper()
	assertUnsetConnGetters(t, name, l)
	assertUnsetSessionGetters(t, name, l)
}

func assertUnsetConnGetters(t *testing.T, name string, l OptionLayer) {
	t.Helper()
	if l.HostName().IsSome() || l.Port().IsSome() || l.User().IsSome() ||
		!EqualProxyRoute(l.Proxy(), NewProxyUnset()) || !l.Control().IsUnset() ||
		l.AddressFamily().IsSome() || l.ConnectTimeout().IsSome() ||
		l.ServerAliveInterval().IsSome() || l.ServerAliveCountMax().IsSome() ||
		l.TCPKeepAlive().IsSome() || !l.Ciphers().IsUnset() || !l.MACs().IsUnset() ||
		!l.KexAlgorithms().IsUnset() || !l.HostKeyAlgorithms().IsUnset() ||
		!l.IdentityFiles().IsUnset() || !l.CertificateFiles().IsUnset() ||
		l.IdentityAgent().IsSome() || l.PubkeyAuthentication().IsSome() ||
		l.PasswordAuthentication().IsSome() || l.KbdInteractiveAuthentication().IsSome() ||
		l.IdentitiesOnly().IsSome() || l.PreferredAuthentications().IsSome() ||
		l.BatchMode().IsSome() || l.StrictHostKeyChecking().IsSome() ||
		!l.UserKnownHostsFiles().IsUnset() || !l.GlobalKnownHostsFiles().IsUnset() ||
		l.HashKnownHosts().IsSome() || l.VerifyHostKeyDNS().IsSome() {
		t.Fatalf("%s connection/auth/trust getter returned non-unset value", name)
	}
}

func assertUnsetSessionGetters(t *testing.T, name string, l OptionLayer) {
	t.Helper()
	if l.ForwardAgent().IsSome() || l.ForwardAgentSpec().IsSome() ||
		l.ForwardX11().IsSome() || l.ForwardX11Trusted().IsSome() ||
		l.ForwardX11Timeout().IsSome() || l.XAuthLocation().IsSome() ||
		!l.LocalForwards().IsUnset() || !l.RemoteForwards().IsUnset() ||
		!l.DynamicForwards().IsUnset() || l.GatewayPorts().IsSome() ||
		l.ExitOnForwardFailure().IsSome() || l.ClearAllForwardings().IsSome() ||
		l.StreamLocalBindUnlink().IsSome() || l.StreamLocalBindMask().IsSome() ||
		l.Tunnel().IsSome() || l.TunnelDevice().IsSome() || l.RequestTTY().IsSome() ||
		!l.SendEnv().IsUnset() || !l.SetEnv().IsUnset() || l.RemoteCommand().IsSome() ||
		l.EscapeChar().IsSome() || l.SessionType().IsSome() || l.StdinNull().IsSome() ||
		l.ForkAfterAuthentication().IsSome() || l.PermitLocalCommand().IsSome() ||
		l.LocalCommand().IsSome() {
		t.Fatalf("%s session/forwarding getter returned non-unset value", name)
	}
}

func TestOptionLayerCopyOnWriteImmutabilityAndInvalidNoAlloc(t *testing.T) {
	base := buildTestRichLayer(t)
	snapJSON, err := jsonv2.Marshal(base, jsonv2.Deterministic(true))
	if err != nil {
		t.Fatalf("Marshal(base): %v", err)
	}

	assertInvalidWithPreservesPointer(t, UnsetOptionLayer())
	assertInvalidWithPreservesPointer(t, base)

	hn, _ := ParseHostNameSpec("other.example.com")
	u, _ := ParseUsername("bob")
	pj, _ := ParseProxyJump("jump2.example.com")
	ia, _ := ParseIdentityAgent("SSH_AUTH_SOCK")
	pa, _ := ParsePreferredAuthentications("publickey")
	fa, _ := ParseForwardAgent("/tmp/other.sock")
	xa, _ := ParseXAuthLocation("/usr/local/bin/xauth")
	lf, _ := ParseLocalForwardList([]string{"18080 127.0.0.1:8080"})
	rf, _ := ParseRemoteForwardList([]string{"19000 127.0.0.1:9000"})
	df, _ := ParseDynamicForwardList([]string{"11080"})
	mask, _ := ParseStreamLocalBindMask("0022")
	tdev, _ := ParseTunnelDevice("3:4")
	se, _ := ParseEnvFilter("LANG")
	setEnv, _ := ParseEnvSet("K=V")
	rc, _ := ParseRemoteCommand("uptime")
	ec, _ := ParseEscapeChar("^b")
	lc, _ := NewLocalSanitizedCmd("echo hi")
	pl, _ := ParsePathListEntries([]string{"~/.ssh/id_other"})
	kh, _ := ParseKnownHostsList([]string{"~/.ssh/kh_other"})
	ap, _ := ParseAlgoPolicy("+aes256-ctr")

	variants := []OptionLayer{
		base.WithHostName(hn),
		base.WithPort(2201),
		base.WithUser(u),
		base.WithProxyRoute(pj),
		base.WithControlPolicy(UnsetControlPolicy().WithMaster(ControlMasterYes)),
		base.WithAddressFamily(AddressFamilyInet),
		base.WithConnectTimeout(algebraic.FromStdDuration(7 * time.Second)),
		base.WithServerAliveInterval(algebraic.FromStdDuration(11 * time.Second)),
		base.WithServerAliveCountMax(9),
		base.WithTCPKeepAlive(true),
		base.WithCiphers(ap),
		base.WithMACs(ap),
		base.WithKexAlgorithms(ap),
		base.WithHostKeyAlgorithms(ap),
		base.WithIdentityFiles(pl),
		base.WithCertificateFiles(pl),
		base.WithIdentityAgent(ia),
		base.WithPubkeyAuthentication(true),
		base.WithPasswordAuthentication(true),
		base.WithKbdInteractiveAuthentication(true),
		base.WithIdentitiesOnly(false),
		base.WithPreferredAuthentications(pa),
		base.WithBatchMode(false),
		base.WithStrictHostKeyChecking(StrictHostKeyCheckingYes),
		base.WithUserKnownHostsFiles(kh),
		base.WithGlobalKnownHostsFiles(kh),
		base.WithHashKnownHosts(false),
		base.WithVerifyHostKeyDNS(VerifyHostKeyDNSNo),
		base.WithForwardAgent(false),
		base.WithForwardAgentSpec(fa),
		base.WithForwardX11(true),
		base.WithForwardX11Trusted(true),
		base.WithForwardX11Timeout(algebraic.FromStdDuration(5 * time.Minute)),
		base.WithXAuthLocation(xa),
		base.WithLocalForwards(lf),
		base.WithRemoteForwards(rf),
		base.WithDynamicForwards(df),
		base.WithGatewayPorts(GatewayPortsNo),
		base.WithExitOnForwardFailure(false),
		base.WithClearAllForwardings(true),
		base.WithStreamLocalBindUnlink(false),
		base.WithStreamLocalBindMask(mask),
		base.WithTunnel(TunnelNo),
		base.WithTunnelDevice(tdev),
		base.WithRequestTTY(RequestTTYNo),
		base.WithSendEnv(se),
		base.WithSetEnv(setEnv),
		base.WithRemoteCommand(rc),
		base.WithEscapeChar(ec),
		base.WithSessionType(SessionTypeNone),
		base.WithStdinNull(false),
		base.WithForkAfterAuthentication(false),
		base.WithPermitLocalCommand(false),
		base.WithLocalCommand(lc),
		base.StripIntermediateHopOptions(),
		base.WithoutEntityTargetAndProxyFields(),
		applyEffectiveGates(base.WithPermitLocalCommand(false).WithClearAllForwardings(true)),
	}
	sendOpt, err := ParseOption("SendEnv -APP_* EXTRA_*")
	if err != nil {
		t.Fatalf("ParseOption(SendEnv): %v", err)
	}
	variants = append(variants, base.ApplyParsedOption(sendOpt))

	for i, v := range variants {
		if v.d == base.d {
			t.Fatalf("variant[%d] unexpectedly aliased base.d", i)
		}
		if v.Equal(base) {
			t.Fatalf("variant[%d] must differ from base", i)
		}
	}

	// UnmarshalJSONFrom must replace the handle without mutating previously shared copies.
	alias := base
	if err := jsonv2.Unmarshal([]byte(`{"port":2202}`), &alias); err != nil {
		t.Fatalf("Unmarshal into alias: %v", err)
	}
	if alias.Port().OrElse(0) != 2202 || base.Port().OrElse(0) != 2299 {
		t.Fatalf("Unmarshal mutated shared base layer: alias=%v base=%v", alias.Port(), base.Port())
	}

	afterJSON, err := jsonv2.Marshal(base, jsonv2.Deterministic(true))
	if err != nil || !bytes.Equal(snapJSON, afterJSON) {
		t.Fatalf("base layer mutated after copy-on-write derivations:\nbefore=%s\nafter=%s", snapJSON, afterJSON)
	}
}

func assertInvalidWithPreservesPointer(t *testing.T, base OptionLayer) {
	t.Helper()
	negDur := algebraic.FromStdDuration(-time.Second)
	noOps := []OptionLayer{
		base.WithHostName(HostNameSpec{}),
		base.WithPort(0),
		base.WithUser(Username{}),
		base.WithAddressFamily(AddressFamilyUnset),
		base.WithConnectTimeout(negDur),
		base.WithServerAliveInterval(negDur),
		base.WithIdentityAgent(IdentityAgentSpec{}),
		base.WithPreferredAuthentications(PreferredAuthList{}),
		base.WithStrictHostKeyChecking(StrictHostKeyCheckingUnset),
		base.WithVerifyHostKeyDNS(VerifyHostKeyDNSUnset),
		base.WithForwardAgentSpec(ForwardAgentSpec{}),
		base.WithForwardX11Timeout(negDur),
		base.WithXAuthLocation(XAuthLocationSpec{}),
		base.WithGatewayPorts(GatewayPortsUnset),
		base.WithStreamLocalBindMask(StreamLocalBindMask{}),
		base.WithTunnel(TunnelUnset),
		base.WithTunnelDevice(TunnelDeviceSpec{}),
		base.WithRequestTTY(RequestTTYUnset),
		base.WithRemoteCommand(RemoteCommandSpec{}),
		base.WithEscapeChar(EscapeCharSpec{}),
		base.WithSessionType(SessionTypeUnset),
		base.WithLocalCommand(SanitizedCmd{}),
		base.ApplyParsedOption(ParsedOption{}),
	}
	for i, got := range noOps {
		if got.d != base.d {
			t.Fatalf("invalid With* case[%d] allocated or changed backing pointer (base.d=%p got.d=%p)", i, base.d, got.d)
		}
	}
}

func TestOptionLayerCanonicalNilWhenClearingLastField(t *testing.T) {
	pj, _ := ParseProxyJump("bastion.example.com")
	ap, _ := ParseAlgoPolicy("+aes128-ctr")
	pl, _ := ParsePathListEntries([]string{"~/.ssh/id_a"})
	kh, _ := ParseKnownHostsList([]string{"~/.ssh/kh_a"})
	lf, _ := ParseLocalForwardList([]string{"8080 127.0.0.1:80"})
	df, _ := ParseDynamicForwardList([]string{"1080"})
	se, _ := ParseEnvFilter("LANG")
	setEnv, _ := ParseEnvSet("A=1")
	lc, _ := NewLocalSanitizedCmd("echo ok")

	cleared := map[string]OptionLayer{
		"proxy_nil":          UnsetOptionLayer().WithProxyRoute(pj).WithProxyRoute(nil),
		"proxy_unset":        UnsetOptionLayer().WithProxyRoute(pj).WithProxyRoute(NewProxyUnset()),
		"control_unset":      UnsetOptionLayer().WithControlPolicy(UnsetControlPolicy().WithMaster(ControlMasterAuto)).WithControlPolicy(UnsetControlPolicy()),
		"ciphers_unset":      UnsetOptionLayer().WithCiphers(ap).WithCiphers(UnsetAlgoPolicy()),
		"ids_unset":          UnsetOptionLayer().WithIdentityFiles(pl).WithIdentityFiles(UnsetPathList()),
		"ukh_unset":          UnsetOptionLayer().WithUserKnownHostsFiles(kh).WithUserKnownHostsFiles(UnsetKnownHostsList()),
		"lf_unset":           UnsetOptionLayer().WithLocalForwards(lf).WithLocalForwards(UnsetForwardList()),
		"df_unset":           UnsetOptionLayer().WithDynamicForwards(df).WithDynamicForwards(UnsetDynamicForwardList()),
		"send_unset":         UnsetOptionLayer().WithSendEnv(se).WithSendEnv(UnsetEnvFilter()),
		"set_unset":          UnsetOptionLayer().WithSetEnv(setEnv).WithSetEnv(UnsetEnvSet()),
		"strip_intermediate": UnsetOptionLayer().WithForwardAgent(true).StripIntermediateHopOptions(),
		"without_target":     UnsetOptionLayer().WithPort(2222).WithoutEntityTargetAndProxyFields(),
		"effective_gates":    applyEffectiveGates(UnsetOptionLayer().WithLocalCommand(lc)),
	}
	for name, l := range cleared {
		if l.d != nil || !l.IsUnset() {
			t.Fatalf("%s did not canonicalize back to d == nil (d=%p)", name, l.d)
		}
	}
	// Invalid ProxyRoute must never be treated as unset or reflexive-equal.
	badLayer := UnsetOptionLayer().WithProxyRoute((*ProxyCommandSpec)(nil))
	if badLayer.d == nil || badLayer.IsUnset() || badLayer.Equal(UnsetOptionLayer()) || UnsetOptionLayer().Equal(badLayer) || badLayer.Equal(badLayer) {
		t.Fatalf("invalid ProxyRoute layer must remain non-nil, non-unset, and non-reflexive")
	}
	if err := badLayer.Validate(); !errors.Is(err, ErrInvalidProxyRoute) {
		t.Fatalf("badLayer.Validate() = %v, want ErrInvalidProxyRoute", err)
	}
}

func TestOptionLayerComposeIdentityFastPathAndConcurrency(t *testing.T) {
	base := buildTestRichLayer(t)
	if got := base.Compose(UnsetOptionLayer()); got.d != base.d {
		t.Fatalf("base.Compose(Unset) must reuse immutable backing data")
	}
	if got := UnsetOptionLayer().Compose(base); got.d != base.d {
		t.Fatalf("Unset.Compose(base) must reuse immutable backing data")
	}

	for w := range 8 {
		t.Run("worker_"+strconv.Itoa(w), func(t *testing.T) {
			t.Parallel()
			port := uint16(2200 + w)
			derived := base.WithPort(port).Compose(UnsetOptionLayer())
			if derived.Port().OrElse(0) != port || base.Port().OrElse(0) != 2299 {
				t.Fatalf("worker %d port mismatch: derived=%v base=%v", w, derived.Port(), base.Port())
			}
			stripped := base.StripIntermediateHopOptions()
			if stripped.ForwardAgent().IsSome() || !base.ForwardAgent().OrElse(false) {
				t.Fatalf("worker %d strip mismatch", w)
			}
			if _, err := jsonv2.Marshal(derived, jsonv2.Deterministic(true)); err != nil {
				t.Fatalf("worker %d marshal: %v", w, err)
			}
		})
	}
}

func TestDefaultOptionLayerMatchesChainedBuilders(t *testing.T) {
	want := UnsetOptionLayer().WithControlPolicy(UnsetControlPolicy().WithMaster(ControlMasterNo)).
		WithAddressFamily(AddressFamilyAny).
		WithConnectTimeout(algebraic.FromStdDuration(DefaultConnectTimeout)).
		WithServerAliveInterval(algebraic.FromStdDuration(DefaultServerAliveInterval)).
		WithServerAliveCountMax(DefaultServerAliveCountMax).WithTCPKeepAlive(true).
		WithPubkeyAuthentication(true).WithPasswordAuthentication(true).WithKbdInteractiveAuthentication(true).
		WithIdentitiesOnly(false).WithBatchMode(false).
		WithStrictHostKeyChecking(StrictHostKeyCheckingAsk).WithHashKnownHosts(false).WithVerifyHostKeyDNS(VerifyHostKeyDNSNo).
		WithForwardAgent(false).WithForwardX11(false).WithForwardX11Trusted(false).
		WithForwardX11Timeout(algebraic.FromStdDuration(DefaultForwardX11Timeout)).
		WithGatewayPorts(GatewayPortsNo).WithExitOnForwardFailure(false).
		WithClearAllForwardings(false).WithStreamLocalBindUnlink(false).WithStreamLocalBindMask(defaultBindMask()).
		WithTunnel(TunnelNo).WithTunnelDevice(DefaultTunnelDeviceSpec()).
		WithRequestTTY(RequestTTYAuto).WithEscapeChar(DefaultEscapeCharSpec()).WithSessionType(SessionTypeDefault).
		WithStdinNull(false).WithForkAfterAuthentication(false).WithPermitLocalCommand(false)
	if got := DefaultOptionLayer(); !got.Equal(want) {
		t.Fatalf("DefaultOptionLayer() diverged from chained builder construction")
	}
}

func TestEffectivePolicyWithNilOptionsDataUsesDefaultFallbacks(t *testing.T) {
	raw := `{"origin":"managed","endpoint":"app.internal:22","original_host":"app.internal",` +
		`"options":{},"ciphers":["aes128-ctr"],"macs":["hmac-sha2-256"],` +
		`"kex_algorithms":["curve25519-sha256"],"host_key_algorithms":["ssh-ed25519"]}`
	var p EffectivePolicy
	if err := jsonv2.Unmarshal([]byte(raw), &p); err != nil {
		t.Fatalf("Unmarshal EffectivePolicy with empty options: %v", err)
	}
	if !p.IsValid() || p.o.d != nil {
		t.Fatalf("expected valid EffectivePolicy with canonical nil o.d, got v=%v d=%p", p.v, p.o.d)
	}
	if p.AddressFamily() != AddressFamilyAny ||
		p.ServerAliveInterval().Std() != 0 ||
		p.ServerAliveCountMax() != DefaultServerAliveCountMax ||
		!p.TCPKeepAlive() ||
		!p.PubkeyAuthentication() || !p.PasswordAuthentication() || !p.KbdInteractiveAuthentication() ||
		p.IdentitiesOnly() || p.BatchMode() ||
		p.StrictHostKeyChecking() != StrictHostKeyCheckingAsk ||
		p.HashKnownHosts() || p.VerifyHostKeyDNS() != VerifyHostKeyDNSNo ||
		p.ForwardAgent() || !p.ForwardAgentSpec().Equal(DisabledForwardAgent()) ||
		p.ForwardX11() || p.ForwardX11Trusted() ||
		p.ForwardX11Timeout().Std() != DefaultForwardX11Timeout ||
		p.GatewayPorts() != GatewayPortsNo ||
		p.StreamLocalBindMask().Value() != DefaultStreamLocalBindMask ||
		p.Tunnel() != TunnelNo || !p.TunnelDevice().Equal(DefaultTunnelDeviceSpec()) ||
		p.RequestTTY() != RequestTTYAuto || !p.EscapeChar().Equal(DefaultEscapeCharSpec()) ||
		p.SessionType() != SessionTypeDefault ||
		p.PermitLocalCommand() || p.LocalCommand().IsSome() {
		t.Fatalf("EffectivePolicy with nil o.d did not preserve default fallback values")
	}
}
