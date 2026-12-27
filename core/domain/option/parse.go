package option

import (
	"strings"

	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
)

//xops:opaque
//xops:failclosed
type ParsedOption struct {
	key      OptionKey
	spec     OptionSpec
	rawValue string
	layer    OptionLayer
	valid    bool
}

func (p ParsedOption) IsValid() bool      { return p.valid }
func (p ParsedOption) Key() OptionKey     { return p.key }
func (p ParsedOption) Spec() OptionSpec   { return p.spec }
func (p ParsedOption) RawValue() string   { return p.rawValue }
func (p ParsedOption) Layer() OptionLayer { return p.layer.clone() }

func ParseOption(directive string) (ParsedOption, error) {
	t := strings.TrimSpace(directive)
	if hasForbiddenControlChar(directive) || t == "" || t[0] == '#' || t[0] == '-' {
		return ParsedOption{}, domi18n.EF(ErrInvalidOption, domi18n.KeyCommonFieldInvalid, domi18n.Str("field", "directive"), domi18n.BoundStr("value", directive))
	}
	rawKey, rawVal, err := splitDirectiveKV(t, ErrInvalidOption)
	if err != nil {
		return ParsedOption{}, err
	}
	return parseOptionWithRawValue(rawKey, rawVal)
}
func ParseOptionKV(key, value string) (ParsedOption, error) {
	t := strings.TrimSpace(value)
	if hasForbiddenControlChar(key) || hasForbiddenControlChar(value) || t == "" {
		return ParsedOption{}, domi18n.EF(ErrInvalidOption, domi18n.KeyCommonFieldValueInvalid, domi18n.Str("field", "option"))
	}
	return parseOptionWithRawValue(key, t)
}
func ParseOptionLayer(directives ...string) (OptionLayer, error) {
	acc := UnsetOptionLayer()
	for _, raw := range directives {
		parsed, err := ParseOption(raw)
		if err != nil {
			return UnsetOptionLayer(), err
		}
		acc = acc.ApplyParsedOption(parsed)
	}
	return acc, nil
}

func parseOptionWithRawValue(rawKey, rawVal string) (ParsedOption, error) {
	key, ok := CanonicalOptionKey(rawKey)
	if !ok {
		return ParsedOption{}, domi18n.EF(ErrUnknownOption, domi18n.KeyCommonUnknownValue, domi18n.Str("kind", "option"), domi18n.BoundStr("value", rawKey))
	}
	spec, _ := LookupOptionSpec(key)
	tokens, rawOut, err := parseDirectiveValues(rawVal, spec, ErrInvalidOption)
	if err != nil {
		return ParsedOption{}, err
	}
	var l OptionLayer
	if err := applyOptionField(&l, spec.Key, tokens, rawOut); err != nil {
		return ParsedOption{}, err
	}
	return ParsedOption{spec.Key, spec, rawOut, l, true}, nil
}

func applyOptionField(l *OptionLayer, key OptionKey, tokens []string, val string) error {
	if handled, err := applyTokenOption(l, key, tokens); handled {
		return err
	}
	if handled, err := applyBoolOption(l, key, val); handled {
		return err
	}
	if handled, err := applyAlgoOption(l, key, val); handled {
		return err
	}
	if handled, err := applyCtrlOption(l, key, val); handled {
		return err
	}
	if handled, err := applyConnScalarOption(l, key, val); handled {
		return err
	}
	if handled, err := applyAuthFwdScalarOption(l, key, val); handled {
		return err
	}
	if handled, err := applySessionScalarOption(l, key, val); handled {
		return err
	}
	return domi18n.EF(ErrUnknownOption, domi18n.KeyCommonUnknownValue, domi18n.Str("kind", "option"), domi18n.BoundStr("value", string(key)))
}

func applyTokenOption(l *OptionLayer, key OptionKey, toks []string) (bool, error) {
	switch key {
	case KeyIdentityFile, KeyCertificateFile:
		v, err := ParsePathListEntries(toks)
		if err == nil {
			if key == KeyIdentityFile {
				*l = l.WithIdentityFiles(v)
			} else {
				*l = l.WithCertificateFiles(v)
			}
		}
		return true, err
	case KeyUserKnownHostsFile, KeyGlobalKnownHostsFile:
		v, err := ParseKnownHostsList(toks)
		if err == nil {
			if key == KeyUserKnownHostsFile {
				*l = l.WithUserKnownHostsFiles(v)
			} else {
				*l = l.WithGlobalKnownHostsFiles(v)
			}
		}
		return true, err
	case KeyLocalForward:
		v, err := ParseLocalForwardList(toks)
		if err == nil {
			*l = l.WithLocalForwards(v)
		}
		return true, err
	case KeyRemoteForward:
		v, err := ParseRemoteForwardList(toks)
		if err == nil {
			*l = l.WithRemoteForwards(v)
		}
		return true, err
	case KeyDynamicForward:
		v, err := ParseDynamicForwardList(toks)
		if err == nil {
			*l = l.WithDynamicForwards(v)
		}
		return true, err
	case KeySendEnv:
		v, err := ParseEnvFilterTokens(toks)
		if err == nil {
			*l = l.WithSendEnv(v)
		}
		return true, err
	case KeySetEnv:
		v, err := ParseEnvSetTokens(toks)
		if err == nil {
			*l = l.WithSetEnv(v)
		}
		return true, err
	default:
		return false, nil
	}
}

func applyBoolOption(l *OptionLayer, key OptionKey, val string) (bool, error) {
	var set func(OptionLayer, bool) OptionLayer
	switch key {
	case KeyTCPKeepAlive:
		set = OptionLayer.WithTCPKeepAlive
	case KeyPubkeyAuthentication:
		set = OptionLayer.WithPubkeyAuthentication
	case KeyPasswordAuthentication:
		set = OptionLayer.WithPasswordAuthentication
	case KeyKbdInteractiveAuthentication:
		set = OptionLayer.WithKbdInteractiveAuthentication
	case KeyIdentitiesOnly:
		set = OptionLayer.WithIdentitiesOnly
	case KeyBatchMode:
		set = OptionLayer.WithBatchMode
	case KeyHashKnownHosts:
		set = OptionLayer.WithHashKnownHosts
	case KeyForwardX11:
		set = OptionLayer.WithForwardX11
	case KeyForwardX11Trusted:
		set = OptionLayer.WithForwardX11Trusted
	case KeyExitOnForwardFailure:
		set = OptionLayer.WithExitOnForwardFailure
	case KeyClearAllForwardings:
		set = OptionLayer.WithClearAllForwardings
	case KeyStreamLocalBindUnlink:
		set = OptionLayer.WithStreamLocalBindUnlink
	case KeyStdinNull:
		set = OptionLayer.WithStdinNull
	case KeyForkAfterAuthentication:
		set = OptionLayer.WithForkAfterAuthentication
	case KeyPermitLocalCommand:
		set = OptionLayer.WithPermitLocalCommand
	default:
		return false, nil
	}
	v, err := parseSSHBool(val, ErrInvalidOption)
	if err == nil {
		*l = set(*l, v)
	}
	return true, err
}

func applyAlgoOption(l *OptionLayer, key OptionKey, val string) (bool, error) {
	var set func(OptionLayer, AlgoPolicy) OptionLayer
	switch key {
	case KeyCiphers:
		set = OptionLayer.WithCiphers
	case KeyMACs:
		set = OptionLayer.WithMACs
	case KeyKexAlgorithms:
		set = OptionLayer.WithKexAlgorithms
	case KeyHostKeyAlgorithms:
		set = OptionLayer.WithHostKeyAlgorithms
	default:
		return false, nil
	}
	v, err := ParseAlgoPolicy(val)
	if err == nil {
		*l = set(*l, v)
	}
	return true, err
}

func applyCtrlOption(l *OptionLayer, key OptionKey, val string) (bool, error) {
	switch key {
	case KeyControlMaster:
		v, err := ParseControlMasterMode(val)
		if err == nil {
			*l = l.WithControlPolicy(UnsetControlPolicy().WithMaster(v))
		}
		return true, err
	case KeyControlPath:
		v, err := ParseControlPath(val)
		if err == nil {
			*l = l.WithControlPolicy(UnsetControlPolicy().WithPath(v))
		}
		return true, err
	case KeyControlPersist:
		v, err := ParseControlPersist(val)
		if err == nil {
			*l = l.WithControlPolicy(UnsetControlPolicy().WithPersist(v))
		}
		return true, err
	default:
		return false, nil
	}
}

func applyConnScalarOption(l *OptionLayer, key OptionKey, val string) (bool, error) {
	switch key {
	case KeyHostName:
		v, err := ParseHostNameSpec(val)
		if err == nil {
			*l = l.WithHostName(v)
		}
		return true, err
	case KeyPort:
		v, err := parseStrictPortNumber(val, ErrInvalidOption)
		if err == nil {
			*l = l.WithPort(v)
		}
		return true, err
	case KeyUser:
		v, err := ParseUsername(val)
		if err == nil {
			*l = l.WithUser(v)
		}
		return true, err
	case KeyProxyJump:
		v, err := ParseProxyJump(val)
		if err == nil {
			*l = l.WithProxyRoute(v)
		}
		return true, err
	case KeyProxyCommand:
		v, err := ParseProxyCommand(val)
		if err == nil {
			*l = l.WithProxyRoute(v)
		}
		return true, err
	case KeyAddressFamily:
		v, err := ParseAddressFamily(val)
		if err == nil {
			*l = l.WithAddressFamily(v)
		}
		return true, err
	case KeyConnectTimeout:
		v, err := parseNonNegativeOpenSSHDuration(val, true, ErrInvalidOption)
		if err == nil {
			*l = l.WithConnectTimeout(v)
		}
		return true, err
	case KeyServerAliveInterval:
		v, err := parseNonNegativeOpenSSHDuration(val, false, ErrInvalidOption)
		if err == nil {
			*l = l.WithServerAliveInterval(v)
		}
		return true, err
	case KeyServerAliveCountMax:
		v, err := parseNonNegativeUint32(val, ErrInvalidOption)
		if err == nil {
			*l = l.WithServerAliveCountMax(v)
		}
		return true, err
	default:
		return false, nil
	}
}

func applyAuthFwdScalarOption(l *OptionLayer, key OptionKey, val string) (bool, error) {
	switch key {
	case KeyIdentityAgent:
		v, err := ParseIdentityAgent(val)
		if err == nil {
			*l = l.WithIdentityAgent(v)
		}
		return true, err
	case KeyPreferredAuthentications:
		v, err := ParsePreferredAuthentications(val)
		if err == nil {
			*l = l.WithPreferredAuthentications(v)
		}
		return true, err
	case KeyStrictHostKeyChecking:
		v, err := ParseStrictHostKeyChecking(val)
		if err == nil {
			*l = l.WithStrictHostKeyChecking(v)
		}
		return true, err
	case KeyVerifyHostKeyDNS:
		v, err := ParseVerifyHostKeyDNS(val)
		if err == nil {
			*l = l.WithVerifyHostKeyDNS(v)
		}
		return true, err
	case KeyForwardAgent:
		v, err := ParseForwardAgent(val)
		if err == nil {
			*l = l.WithForwardAgentSpec(v)
		}
		return true, err
	case KeyForwardX11Timeout:
		v, err := ParseForwardX11Timeout(val)
		if err == nil {
			*l = l.WithForwardX11Timeout(v)
		}
		return true, err
	case KeyXAuthLocation:
		v, err := ParseXAuthLocation(val)
		if err == nil {
			*l = l.WithXAuthLocation(v)
		}
		return true, err
	case KeyGatewayPorts:
		v, err := ParseGatewayPorts(val)
		if err == nil {
			*l = l.WithGatewayPorts(v)
		}
		return true, err
	default:
		return false, nil
	}
}

func applySessionScalarOption(l *OptionLayer, key OptionKey, val string) (bool, error) {
	switch key {
	case KeyStreamLocalBindMask:
		v, err := ParseStreamLocalBindMask(val)
		if err == nil {
			*l = l.WithStreamLocalBindMask(v)
		}
		return true, err
	case KeyTunnel:
		v, err := ParseTunnelMode(val)
		if err == nil {
			*l = l.WithTunnel(v)
		}
		return true, err
	case KeyTunnelDevice:
		v, err := ParseTunnelDevice(val)
		if err == nil {
			*l = l.WithTunnelDevice(v)
		}
		return true, err
	case KeyRequestTTY:
		v, err := ParseRequestTTYMode(val)
		if err == nil {
			*l = l.WithRequestTTY(v)
		}
		return true, err
	case KeyRemoteCommand:
		v, err := ParseRemoteCommand(val)
		if err == nil {
			*l = l.WithRemoteCommand(v)
		}
		return true, err
	case KeyEscapeChar:
		v, err := ParseEscapeChar(val)
		if err == nil {
			*l = l.WithEscapeChar(v)
		}
		return true, err
	case KeySessionType:
		v, err := ParseSessionTypeMode(val)
		if err == nil {
			*l = l.WithSessionType(v)
		}
		return true, err
	case KeyLocalCommand:
		v, err := NewLocalSanitizedCmd(val)
		if err == nil {
			*l = l.WithLocalCommand(v)
		}
		return true, err
	default:
		return false, nil
	}
}
