package sshfmt

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/wentf9/xops-cli/core/domain/option"
	"github.com/wentf9/xops-cli/internal/entry/cli/clikit"
	"github.com/wentf9/xops-cli/internal/i18n"
)

const maxCompatOptionKeyLen = 64

//xops:failclosed
type CompatOptionAction uint8

const (
	CompatOptionInvalid CompatOptionAction = iota
	CompatOptionHonor
	CompatOptionSafeLock
	CompatOptionBenignNoOp
	CompatOptionReject
)

func (a CompatOptionAction) IsValid() bool {
	return a >= CompatOptionHonor && a <= CompatOptionReject
}

func (a CompatOptionAction) IsZero() bool {
	return a == CompatOptionInvalid
}

func (a CompatOptionAction) String() string {
	switch a {
	case CompatOptionHonor:
		return "honor"
	case CompatOptionSafeLock:
		return "safe_lock"
	case CompatOptionBenignNoOp:
		return "benign_noop"
	case CompatOptionReject:
		return "reject"
	default:
		return "invalid"
	}
}

// ClassifyCompatOption classifies a single OpenSSH -o option name into its
// fail-closed compatibility action using 7-bit ASCII case folding only.
func ClassifyCompatOption(rawKey string) CompatOptionAction {
	lower, ok := asciiLowerOptionKey(rawKey)
	if !ok {
		return CompatOptionInvalid
	}
	return classifyLowerCompatOption(lower)
}

func classifyLowerCompatOption(lower string) CompatOptionAction {
	switch lower {
	// Group A: Honor (32 OpenSSH options delegated to core/domain/option).
	case "hostname", "port", "user", "proxyjump", "addressfamily",
		"connecttimeout", "serveraliveinterval", "serveralivecountmax", "tcpkeepalive",
		"ciphers", "macs", "kexalgorithms", "hostkeyalgorithms",
		"identityfile", "certificatefile", "identityagent",
		"pubkeyauthentication", "passwordauthentication",
		"kbdinteractiveauthentication", "challengeresponseauthentication",
		"identitiesonly", "preferredauthentications", "batchmode",
		"stricthostkeychecking", "userknownhostsfile", "globalknownhostsfile",
		"hashknownhosts", "verifyhostkeydns",
		"sendenv", "setenv", "controlpath", "stdinnull":
		return CompatOptionHonor

	// Group B: SafeLock (14 OpenSSH options restricted to safe non-interactive values).
	case "forwardx11", "forwardx11trusted", "forwardagent",
		"permitlocalcommand", "clearallforwardings", "remotecommand",
		"requesttty", "controlmaster", "proxycommand", "tunnel",
		"forkafterauthentication", "escapechar", "gatewayports", "sessiontype":
		return CompatOptionSafeLock

	// Group C: BenignNoOp (11 OpenSSH options syntax-validated without polluting transport).
	case "protocol", "compression", "loglevel", "checkhostip",
		"gssapiauthentication", "visualhostkey", "updatehostkeys",
		"connectionattempts", "numberofpasswordprompts",
		"controlpersist", "proxyusefdpass":
		return CompatOptionBenignNoOp

	// Group D: Explicitly rejected high-risk options + fail-closed default catch-all.
	case "localcommand", "localforward", "remoteforward", "dynamicforward",
		"tunneldevice", "knownhostscommand", "forwardx11timeout", "xauthlocation",
		"permitremoteopen", "streamlocalbindunlink", "streamlocalbindmask",
		"match", "include", "canonicalizehostname", "canonicaldomains",
		"pkcs11provider", "securitykeyprovider":
		return CompatOptionReject
	default:
		return CompatOptionReject
	}
}

func transportLockLayer() option.OptionLayer {
	return option.UnsetOptionLayer().
		WithRequestTTY(option.RequestTTYNo).
		WithRemoteCommand(option.DisabledRemoteCommand()).
		WithSessionType(option.SessionTypeDefault).
		WithStdinNull(false).
		WithPermitLocalCommand(false).
		WithClearAllForwardings(true).
		WithForwardX11(false).
		WithForwardX11Trusted(false).
		WithForwardAgent(false).
		WithControlPolicy(option.UnsetControlPolicy().WithMaster(option.ControlMasterNo)).
		WithForkAfterAuthentication(false).
		WithTunnel(option.TunnelNo).
		WithEscapeChar(option.DisabledEscapeCharSpec())
}

func applyCompatOption(directive string, p *sshCompatParser) error {
	rawKey, lowerKey, rawVal, err := splitCompatOptionDirective(directive)
	if err != nil {
		return err
	}
	switch classifyLowerCompatOption(lowerKey) {
	case CompatOptionHonor:
		// Preserve rawVal quotes so option.ParseOptionKV handles quoted paths/tokens.
		return applyCompatHonorOption(rawKey, lowerKey, rawVal, p)
	case CompatOptionSafeLock:
		return applyCompatSafeLockOption(rawKey, lowerKey, rawVal, p)
	case CompatOptionBenignNoOp:
		return applyCompatBenignNoOpOption(rawKey, lowerKey, rawVal, p)
	case CompatOptionReject:
		return i18n.EF(clikit.ErrUsage, i18n.KeyCLISSHCompatOptionUnsupported, i18n.BoundStr("option", rawKey))
	default:
		return i18n.EF(clikit.ErrUsage, i18n.KeyCLISSHCompatOptionUnsupported, i18n.BoundStr("option", rawKey))
	}
}

func applyCompatHonorOption(rawKey, lowerKey, rawVal string, p *sshCompatParser) error {
	parsed, err := option.ParseOptionKV(lowerKey, rawVal)
	if err != nil {
		return i18n.WrapS(
			clikit.ErrUsage, err, i18n.KeyCLISSHCompatOptionInvalidValue,
			i18n.BoundStr("option", rawKey), i18n.BoundStr("value", rawVal),
		)
	}
	p.layer = p.layer.ApplyParsedOption(parsed)
	return nil
}

func applyCompatSafeLockOption(rawKey, lowerKey, rawVal string, p *sshCompatParser) error {
	val, ok := unquoteCompatScalar(rawVal)
	if !ok {
		// Whole-line command options (ProxyCommand, RemoteCommand) legitimately contain spaces
		// in OpenSSH syntax (e.g. "nc %h %p"); reject them as unsafe values rather than syntax errors.
		if (lowerKey == "proxycommand" || lowerKey == "remotecommand") && !hasUnbalancedQuoteStart(rawVal) {
			return unsafeCompatOptionValueErr(rawKey, rawVal)
		}
		return invalidCompatOptionValueErr(rawKey, rawVal)
	}
	canonVal, safe := validateCompatSafeLockValue(lowerKey, val)
	if !safe {
		return unsafeCompatOptionValueErr(rawKey, rawVal)
	}
	parsed, err := option.ParseOptionKV(lowerKey, canonVal)
	if err != nil {
		return i18n.WrapS(
			clikit.ErrUsage, err, i18n.KeyCLISSHCompatOptionInvalidValue,
			i18n.BoundStr("option", rawKey), i18n.BoundStr("value", rawVal),
		)
	}
	p.layer = p.layer.ApplyParsedOption(parsed)
	return nil
}

func hasUnbalancedQuoteStart(raw string) bool {
	return raw != "" && (raw[0] == '"' || raw[0] == '\'')
}

func validateCompatSafeLockValue(lowerKey, val string) (string, bool) {
	vLower, ok := asciiLowerText(val)
	if !ok {
		return "", false
	}
	switch lowerKey {
	case "forwardx11", "forwardx11trusted", "forwardagent",
		"permitlocalcommand", "requesttty", "controlmaster",
		"tunnel", "forkafterauthentication", "gatewayports":
		if vLower == "no" || vLower == "false" {
			return "no", true
		}
		return "", false
	case "clearallforwardings":
		if vLower == "yes" || vLower == "true" {
			return "yes", true
		}
		return "", false
	case "remotecommand", "proxycommand", "escapechar":
		if vLower == "none" {
			return "none", true
		}
		return "", false
	case "sessiontype":
		if vLower == "default" || vLower == "subsystem" {
			return vLower, true
		}
		return "", false
	default:
		return "", false
	}
}

func applyCompatBenignNoOpOption(rawKey, lowerKey, rawVal string, p *sshCompatParser) error {
	val, ok := unquoteCompatScalar(rawVal)
	if !ok {
		return invalidCompatOptionValueErr(rawKey, rawVal)
	}
	vLower, asciiOK := asciiLowerText(val)
	if !asciiOK {
		return invalidCompatOptionValueErr(rawKey, rawVal)
	}
	switch lowerKey {
	case "protocol":
		if val != "2" {
			return unsafeCompatOptionValueErr(rawKey, rawVal)
		}
		return nil
	case "compression", "checkhostip":
		if !isCompatBoolWord(vLower) {
			return invalidCompatOptionValueErr(rawKey, rawVal)
		}
		return nil
	case "gssapiauthentication", "visualhostkey", "proxyusefdpass":
		if vLower != "no" && vLower != "false" {
			return unsafeCompatOptionValueErr(rawKey, rawVal)
		}
		return nil
	case "updatehostkeys":
		if !isCompatBoolWord(vLower) && vLower != "ask" {
			return invalidCompatOptionValueErr(rawKey, rawVal)
		}
		return nil
	case "connectionattempts":
		if _, ok := parseStrictCompatInt(val, 1, 100); !ok {
			return invalidCompatOptionValueErr(rawKey, rawVal)
		}
		return nil
	case "numberofpasswordprompts":
		if _, ok := parseStrictCompatInt(val, 0, 100); !ok {
			return invalidCompatOptionValueErr(rawKey, rawVal)
		}
		return nil
	case "controlpersist":
		if vLower != "no" && vLower != "false" && val != "0" {
			return unsafeCompatOptionValueErr(rawKey, rawVal)
		}
		return nil
	case "loglevel":
		return applyCompatLogLevel(rawKey, rawVal, vLower, p)
	default:
		return i18n.EF(clikit.ErrUsage, i18n.KeyCLISSHCompatOptionUnsupported, i18n.BoundStr("option", rawKey))
	}
}

func applyCompatLogLevel(rawKey, rawVal, vLower string, p *sshCompatParser) error {
	var quiet bool
	var verbosity uint8
	switch vLower {
	case "quiet":
		quiet = true
	case "fatal", "error", "info":
		// Normal non-verbose stderr behavior.
	case "verbose", "debug", "debug1":
		verbosity = 1
	case "debug2":
		verbosity = 2
	case "debug3":
		verbosity = 3
	default:
		return invalidCompatOptionValueErr(rawKey, rawVal)
	}
	if p.diagExplicit || p.logLevelSet {
		return nil
	}
	p.logLevelSet = true
	if quiet {
		p.diag.SetQuiet()
		return nil
	}
	p.diag.Quiet = false
	p.diag.Verbosity = verbosity
	return nil
}

func invalidCompatOptionValueErr(rawKey, rawVal string) error {
	return i18n.EF(
		clikit.ErrUsage, i18n.KeyCLISSHCompatOptionInvalidValue,
		i18n.BoundStr("option", rawKey), i18n.BoundStr("value", rawVal),
	)
}

func unsafeCompatOptionValueErr(rawKey, rawVal string) error {
	return i18n.EF(
		clikit.ErrUsage, i18n.KeyCLISSHCompatOptionUnsafeValue,
		i18n.BoundStr("option", rawKey), i18n.BoundStr("value", rawVal),
	)
}

func splitCompatOptionDirective(raw string) (rawKey, lowerKey, rawVal string, err error) {
	if hasForbiddenCompatControlChar(raw) {
		return "", "", "", i18n.EF(clikit.ErrUsage, i18n.KeyCLISSHCompatOptionDirectiveInvalid, i18n.BoundStr("value", raw))
	}
	trimmed := strings.Trim(raw, " ")
	if trimmed == "" || trimmed[0] == '#' || trimmed[0] == '-' {
		return "", "", "", i18n.EF(clikit.ErrUsage, i18n.KeyCLISSHCompatOptionDirectiveInvalid, i18n.BoundStr("value", raw))
	}
	i := 0
	for i < len(trimmed) && isCompatASCIIAlphaNum(trimmed[i]) {
		i++
	}
	if i == 0 || i > maxCompatOptionKeyLen || i >= len(trimmed) {
		return "", "", "", i18n.EF(clikit.ErrUsage, i18n.KeyCLISSHCompatOptionDirectiveInvalid, i18n.BoundStr("value", raw))
	}
	rawKey = trimmed[:i]
	rest := trimmed[i:]
	switch rest[0] {
	case '=':
		rawVal = strings.Trim(rest[1:], " ")
	case ' ':
		after := strings.TrimLeft(rest, " ")
		if strings.HasPrefix(after, "=") {
			rawVal = strings.Trim(after[1:], " ")
		} else {
			rawVal = strings.Trim(after, " ")
		}
	default:
		return "", "", "", i18n.EF(clikit.ErrUsage, i18n.KeyCLISSHCompatOptionDirectiveInvalid, i18n.BoundStr("value", raw))
	}
	if rawVal == "" {
		return "", "", "", i18n.EF(clikit.ErrUsage, i18n.KeyCLISSHCompatOptionDirectiveInvalid, i18n.BoundStr("value", raw))
	}
	lowerKey, ok := asciiLowerOptionKey(rawKey)
	if !ok {
		return "", "", "", i18n.EF(clikit.ErrUsage, i18n.KeyCLISSHCompatOptionDirectiveInvalid, i18n.BoundStr("value", raw))
	}
	return rawKey, lowerKey, rawVal, nil
}

func unquoteCompatScalar(raw string) (string, bool) {
	if raw == "" {
		return "", false
	}
	if raw[0] != '"' && raw[0] != '\'' {
		if strings.ContainsAny(raw, " \t\"'") {
			return "", false
		}
		return raw, true
	}
	q := raw[0]
	buf := make([]byte, 0, len(raw)-1)
	for i := 1; i < len(raw); i++ {
		if q == '"' && raw[i] == '\\' && i+1 < len(raw) && (raw[i+1] == '"' || raw[i+1] == '\\') {
			i++
			buf = append(buf, raw[i])
			continue
		}
		if raw[i] == q {
			if i != len(raw)-1 || len(buf) == 0 {
				return "", false
			}
			return string(buf), true
		}
		buf = append(buf, raw[i])
	}
	return "", false
}

func asciiLowerOptionKey(s string) (string, bool) {
	if s == "" || len(s) > maxCompatOptionKeyLen {
		return "", false
	}
	buf := make([]byte, len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'A' && c <= 'Z':
			buf[i] = c + ('a' - 'A')
		case (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9'):
			buf[i] = c
		default:
			return "", false
		}
	}
	return string(buf), true
}

func asciiLowerText(s string) (string, bool) {
	if s == "" {
		return "", false
	}
	buf := make([]byte, len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 0x80 {
			return "", false
		}
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		buf[i] = c
	}
	return string(buf), true
}

func asciiEqualFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		ca, cb := a[i], b[i]
		if ca >= 0x80 || cb >= 0x80 {
			return false
		}
		if ca >= 'A' && ca <= 'Z' {
			ca += 'a' - 'A'
		}
		if cb >= 'A' && cb <= 'Z' {
			cb += 'a' - 'A'
		}
		if ca != cb {
			return false
		}
	}
	return true
}

func isCompatASCIIAlphaNum(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

func isCompatBoolWord(lower string) bool {
	return lower == "yes" || lower == "no" || lower == "true" || lower == "false"
}

func parseStrictCompatInt(raw string, minVal, maxVal int) (int, bool) {
	if raw == "" || (raw[0] == '0' && len(raw) > 1) {
		return 0, false
	}
	v := 0
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if c < '0' || c > '9' {
			return 0, false
		}
		v = v*10 + int(c-'0')
		if v > maxVal {
			return 0, false
		}
	}
	if v < minVal {
		return 0, false
	}
	return v, true
}

func hasForbiddenCompatControlChar(s string) bool {
	if !utf8.ValidString(s) {
		return true
	}
	return strings.ContainsFunc(s, func(r rune) bool {
		return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029'
	})
}
