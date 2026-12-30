package sshfmt

import (
	"strings"
	"unicode"

	"github.com/wentf9/xops-cli/core/domain/netaddr"
	"github.com/wentf9/xops-cli/core/domain/option"
	"github.com/wentf9/xops-cli/internal/entry/cli/clikit"
	"github.com/wentf9/xops-cli/internal/i18n"
)

const maxCompatTargetBytes = 512

func parseCompatTarget(raw string) (string, option.OptionLayer, error) {
	if raw == "" || len(raw) > maxCompatTargetBytes || hasForbiddenCompatControlChar(raw) || strings.ContainsFunc(raw, unicode.IsSpace) {
		return "", option.UnsetOptionLayer(), invalidCompatTargetErr(raw, nil)
	}
	if strings.Contains(raw, "://") {
		return parseCompatSSHTargetURI(raw)
	}
	return validateCompatPlainTarget(raw)
}

func parseCompatSSHTargetURI(raw string) (string, option.OptionLayer, error) {
	scheme, authority, _ := strings.Cut(raw, "://")
	if !asciiEqualFold(scheme, "ssh") || authority == "" || strings.ContainsAny(authority, "/?#\\") {
		return "", option.UnsetOptionLayer(), invalidCompatURIErr(raw, nil)
	}
	uriLayer := option.UnsetOptionLayer()
	hostPort := authority
	if strings.ContainsRune(authority, '@') {
		userPart, rest, _ := strings.Cut(authority, "@")
		if userPart == "" || rest == "" || strings.ContainsRune(rest, '@') || strings.ContainsRune(userPart, ':') {
			return "", option.UnsetOptionLayer(), invalidCompatURIErr(raw, nil)
		}
		u, err := option.ParseUsername(userPart)
		if err != nil {
			return "", option.UnsetOptionLayer(), invalidCompatURIErr(raw, err)
		}
		uriLayer = uriLayer.WithUser(u)
		hostPort = rest
	}
	host, port, hasPort, err := parseCompatURIHostPort(hostPort, raw)
	if err != nil {
		return "", option.UnsetOptionLayer(), err
	}
	if hasPort {
		uriLayer = uriLayer.WithPort(port)
	}
	return host, uriLayer, nil
}

func parseCompatURIHostPort(hostPort, full string) (host string, port uint16, hasPort bool, err error) {
	if hostPort == "" {
		return "", 0, false, invalidCompatURIErr(full, nil)
	}
	if hostPort[0] == '-' {
		return "", 0, false, leadingDashTargetErr(full)
	}
	if hostPort[0] == '[' {
		return parseCompatBracketedHostPort(hostPort, full, true)
	}
	if strings.ContainsAny(hostPort, "[]") || strings.Count(hostPort, ":") > 1 {
		return "", 0, false, invalidCompatURIErr(full, nil)
	}
	hostPart, portStr, hasColon := strings.Cut(hostPort, ":")
	if hostPart == "" {
		return "", 0, false, invalidCompatURIErr(full, nil)
	}
	if hostPart[0] == '-' {
		return "", 0, false, leadingDashTargetErr(full)
	}
	orig, err := option.ParseOriginalHost(hostPart)
	if err != nil {
		return "", 0, false, invalidCompatURIErr(full, err)
	}
	if !hasColon {
		return orig.String(), 0, false, nil
	}
	p, err := netaddr.ParsePort(portStr)
	if err != nil {
		return "", 0, false, invalidCompatURIErr(full, err)
	}
	return orig.String(), p, true, nil
}

func validateCompatPlainTarget(raw string) (string, option.OptionLayer, error) {
	if raw[0] == '-' {
		return "", option.UnsetOptionLayer(), leadingDashTargetErr(raw)
	}
	hostPart := raw
	if strings.ContainsRune(raw, '@') {
		userPart, rest, _ := strings.Cut(raw, "@")
		if userPart == "" || rest == "" || strings.ContainsRune(rest, '@') {
			return "", option.UnsetOptionLayer(), invalidCompatTargetErr(raw, nil)
		}
		if _, err := option.ParseUsername(userPart); err != nil {
			return "", option.UnsetOptionLayer(), invalidCompatTargetErr(raw, err)
		}
		hostPart = rest
	}
	if hostPart[0] == '-' {
		return "", option.UnsetOptionLayer(), leadingDashTargetErr(raw)
	}
	if err := validateCompatPlainHostPort(hostPart, raw); err != nil {
		return "", option.UnsetOptionLayer(), err
	}
	return raw, option.UnsetOptionLayer(), nil
}

func validateCompatPlainHostPort(hostPart, full string) error {
	if hostPart[0] == '[' {
		_, _, _, err := parseCompatBracketedHostPort(hostPart, full, false)
		return err
	}
	if strings.ContainsAny(hostPart, "[]") {
		return invalidCompatTargetErr(full, nil)
	}
	switch strings.Count(hostPart, ":") {
	case 0:
		if _, err := option.ParseOriginalHost(hostPart); err != nil {
			return invalidCompatTargetErr(full, err)
		}
		return nil
	case 1:
		h, pStr, _ := strings.Cut(hostPart, ":")
		if h == "" {
			return invalidCompatTargetErr(full, nil)
		}
		if h[0] == '-' {
			return leadingDashTargetErr(full)
		}
		if _, err := option.ParseOriginalHost(h); err != nil {
			return invalidCompatTargetErr(full, err)
		}
		if _, err := netaddr.ParsePort(pStr); err != nil {
			return invalidCompatTargetErr(full, err)
		}
		return nil
	default:
		ch, err := netaddr.ParseCanonicalHost(hostPart)
		if err != nil || !ch.IsIPv6() {
			return invalidCompatTargetErr(full, err)
		}
		return nil
	}
}

func parseCompatBracketedHostPort(hostPort, full string, isURI bool) (host string, port uint16, hasPort bool, err error) {
	fail := func(cause error) error {
		if isURI {
			return invalidCompatURIErr(full, cause)
		}
		return invalidCompatTargetErr(full, cause)
	}
	closeIdx := strings.IndexByte(hostPort, ']')
	if closeIdx < 2 {
		return "", 0, false, fail(nil)
	}
	ch, err := netaddr.ParseCanonicalHost(hostPort[:closeIdx+1])
	if err != nil || !ch.IsIPv6() {
		return "", 0, false, fail(err)
	}
	rest := hostPort[closeIdx+1:]
	if rest == "" {
		return ch.String(), 0, false, nil
	}
	if len(rest) < 2 || rest[0] != ':' {
		return "", 0, false, fail(nil)
	}
	p, err := netaddr.ParsePort(rest[1:])
	if err != nil {
		return "", 0, false, fail(err)
	}
	return ch.String(), p, true, nil
}

func leadingDashTargetErr(raw string) error {
	return i18n.EF(clikit.ErrUsage, i18n.KeyCLISSHCompatTargetLeadingDash, i18n.BoundStr("target", raw))
}

func invalidCompatTargetErr(raw string, cause error) error {
	if cause == nil {
		return i18n.EF(clikit.ErrUsage, i18n.KeyCLISSHCompatInvalidTarget, i18n.BoundStr("target", raw))
	}
	return i18n.WrapS(clikit.ErrUsage, cause, i18n.KeyCLISSHCompatInvalidTarget, i18n.BoundStr("target", raw))
}

func invalidCompatURIErr(raw string, cause error) error {
	if cause == nil {
		return i18n.EF(clikit.ErrUsage, i18n.KeyCLISSHCompatInvalidURI, i18n.BoundStr("target", raw))
	}
	return i18n.WrapS(clikit.ErrUsage, cause, i18n.KeyCLISSHCompatInvalidURI, i18n.BoundStr("target", raw))
}
