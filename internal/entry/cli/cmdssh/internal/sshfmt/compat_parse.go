package sshfmt

import (
	"strings"
	"unicode"

	"github.com/wentf9/xops-cli/core/domain/option"
	"github.com/wentf9/xops-cli/internal/cliflag"
	"github.com/wentf9/xops-cli/internal/entry/cli/clikit"
	"github.com/wentf9/xops-cli/internal/entry/cli/clispec"
	"github.com/wentf9/xops-cli/internal/i18n"
)

//xops:failclosed
type CompatSessionMode uint8

const (
	CompatSessionModeInvalid CompatSessionMode = iota
	CompatSessionModeExec
	CompatSessionModeSubsystem
	CompatSessionModeDumpConfig
)

func (m CompatSessionMode) IsValid() bool {
	return m == CompatSessionModeExec || m == CompatSessionModeSubsystem || m == CompatSessionModeDumpConfig
}

func (m CompatSessionMode) IsZero() bool {
	return m == CompatSessionModeInvalid
}

func (m CompatSessionMode) String() string {
	switch m {
	case CompatSessionModeExec:
		return "exec"
	case CompatSessionModeSubsystem:
		return "subsystem"
	case CompatSessionModeDumpConfig:
		return "dump_config"
	default:
		return "invalid"
	}
}

type SSHCompatArgs struct {
	TargetSpec string
	Mode       CompatSessionMode
	Subsystem  string
	Command    string
	CLIOptions option.OptionLayer
	Diag       clikit.DiagnosticFlags
	Common     clikit.CommonFlags
	ShowHelp   bool
}

type sshCompatParser struct {
	layer        option.OptionLayer
	common       clikit.CommonFlags
	diag         clikit.DiagnosticFlags
	diagExplicit bool
	logLevelSet  bool
	subsystem    bool
	dumpConfig   bool
}

// ParseSSHCompatArgs parses OpenSSH-compatible argv for `xops ssh-compat`
// using fail-closed flag/option classification and transport lock composition.
func ParseSSHCompatArgs(args []string) (SSHCompatArgs, error) {
	spec := clispec.SSHCompat()
	parsed, err := cliflag.Parse(spec, args)
	if err != nil {
		return SSHCompatArgs{}, err
	}
	wantHelp, err := inspectCompatHelpAndJSON(parsed.Occurrences)
	if err != nil {
		return SSHCompatArgs{}, err
	}
	if wantHelp {
		helpCommon, hErr := clikit.ResolveHelpCommon(spec, args, clikit.CommonFlags{})
		if hErr != nil {
			return SSHCompatArgs{}, hErr
		}
		return SSHCompatArgs{
			Common:   helpCommon,
			ShowHelp: true,
		}, nil
	}
	p := &sshCompatParser{
		layer: option.UnsetOptionLayer(),
	}
	for _, occ := range parsed.Occurrences {
		if err := p.applyOccurrence(occ); err != nil {
			return SSHCompatArgs{}, err
		}
	}
	pos := make([]string, 0, len(parsed.Positionals)+len(parsed.PassThrough))
	pos = append(pos, parsed.Positionals...)
	pos = append(pos, parsed.PassThrough...)
	return p.finish(pos)
}

func inspectCompatHelpAndJSON(occs []cliflag.Occurrence) (bool, error) {
	wantHelp := false
	for _, occ := range occs {
		switch occ.ID {
		case "help":
			if occ.IsShort {
				return false, i18n.EF(clikit.ErrUsage, i18n.KeyCLISSHCompatUnsupportedFlag, i18n.Str("flag", "-h"))
			}
			wantHelp = true
		case "json":
			return false, i18n.EF(clikit.ErrUsage, i18n.KeyCLISSHCompatNoJSON)
		}
	}
	return wantHelp, nil
}

func (p *sshCompatParser) applyOccurrence(occ cliflag.Occurrence) error {
	if handled, err := p.applyCommonOccurrence(occ); handled || err != nil {
		return err
	}
	if handled, err := p.applyValueFlag(occ); handled || err != nil {
		return err
	}
	if handled, err := p.applyBoolFlag(occ); handled || err != nil {
		return err
	}
	return i18n.EF(clikit.ErrUsage, i18n.KeyCLISSHCompatUnsupportedFlag, i18n.BoundStr("flag", clikit.OccFlagLabel(occ)))
}

func (p *sshCompatParser) applyCommonOccurrence(occ cliflag.Occurrence) (bool, error) {
	switch occ.ID {
	case "lang", "color":
		return clikit.ApplyCommonOccurrence(occ, &p.common)
	case "json":
		return true, i18n.EF(clikit.ErrUsage, i18n.KeyCLISSHCompatNoJSON)
	case "help":
		if occ.IsShort {
			return true, i18n.EF(clikit.ErrUsage, i18n.KeyCLISSHCompatUnsupportedFlag, i18n.Str("flag", "-h"))
		}
		return true, nil
	default:
		return false, nil
	}
}

func (p *sshCompatParser) applyValueFlag(occ cliflag.Occurrence) (bool, error) {
	switch occ.ID {
	case "port":
		return true, clikit.ApplyOptionKV(&p.layer, "Port", occ.Value, "-p")
	case "user":
		return true, clikit.ApplyOptionKV(&p.layer, "User", occ.Value, "-l")
	case "identity":
		return true, p.applyIdentityFlag(occ.Value)
	case "config-file":
		return true, validateCompatConfigFileFlag(occ.Value)
	case "jump":
		return true, p.applyJumpFlag(occ.Value)
	case "option":
		return true, applyCompatOption(occ.Value, p)
	case "cipher":
		return true, clikit.ApplyOptionKV(&p.layer, "Ciphers", occ.Value, "-c")
	case "macs":
		return true, clikit.ApplyOptionKV(&p.layer, "MACs", occ.Value, "-m")
	case "control-path":
		return true, p.applyControlPathFlag(occ.Value)
	default:
		return false, nil
	}
}

func (p *sshCompatParser) applyBoolFlag(occ cliflag.Occurrence) (bool, error) {
	switch occ.ID {
	case "subsystem":
		p.subsystem = true
		p.layer = p.layer.WithSessionType(option.SessionTypeSubsystem)
		return true, nil
	case "dump-config":
		p.dumpConfig = true
		return true, nil
	case "no-tty":
		p.layer = p.layer.Compose(option.UnsetOptionLayer().WithRequestTTY(option.RequestTTYNo))
		return true, nil
	case "ipv4":
		p.layer = p.layer.WithAddressFamily(option.AddressFamilyInet)
		return true, nil
	case "ipv6":
		p.layer = p.layer.WithAddressFamily(option.AddressFamilyInet6)
		return true, nil
	case "verbose":
		p.diag.AddVerbose()
		p.diagExplicit = true
		return true, nil
	case "quiet":
		p.diag.SetQuiet()
		p.diagExplicit = true
		return true, nil
	case "no-forward-x11":
		p.layer = p.layer.Compose(option.UnsetOptionLayer().WithForwardX11(false))
		return true, nil
	case "no-forward-agent":
		p.layer = p.layer.Compose(option.UnsetOptionLayer().WithForwardAgent(false))
		return true, nil
	case "no-gssapi-delegation", "compression":
		return true, nil
	case "stdin-null":
		return true, clikit.ApplyOptionKV(&p.layer, "StdinNull", "yes", "-n")
	default:
		return false, nil
	}
}

func (p *sshCompatParser) applyIdentityFlag(val string) error {
	pl, err := option.ParsePathListEntries([]string{val})
	if err != nil {
		return i18n.WrapS(clikit.ErrUsage, err, i18n.KeyCLIInvalidFlagValue, i18n.Str("flag", "-i"), i18n.BoundStr("value", val))
	}
	p.layer = p.layer.Compose(option.UnsetOptionLayer().WithIdentityFiles(pl))
	return nil
}

func (p *sshCompatParser) applyJumpFlag(val string) error {
	if !option.EqualProxyRoute(p.layer.Proxy(), option.NewProxyUnset()) {
		return i18n.EF(clikit.ErrUsage, i18n.KeyCLISSHCompatDuplicateJump)
	}
	return clikit.ApplyOptionKV(&p.layer, "ProxyJump", val, "-J")
}

func (p *sshCompatParser) applyControlPathFlag(val string) error {
	cp, err := option.ParseControlPath(val)
	if err != nil {
		return i18n.WrapS(clikit.ErrUsage, err, i18n.KeyCLIInvalidFlagValue, i18n.Str("flag", "-S"), i18n.BoundStr("value", val))
	}
	p.layer = p.layer.Compose(option.UnsetOptionLayer().WithControlPolicy(option.UnsetControlPolicy().WithPath(cp)))
	return nil
}

func validateCompatConfigFileFlag(val string) error {
	if asciiEqualFold(val, "none") || val == "/dev/null" || asciiEqualFold(val, "nul") {
		return nil
	}
	return i18n.EF(clikit.ErrUsage, i18n.KeyCLISSHCompatConfigFileUnsupported, i18n.BoundStr("path", val))
}

func (p *sshCompatParser) finish(pos []string) (SSHCompatArgs, error) {
	if len(pos) == 0 {
		return SSHCompatArgs{}, i18n.EF(clikit.ErrUsage, i18n.KeyCLISSHMissingTarget)
	}
	targetSpec, uriLayer, err := parseCompatTarget(pos[0])
	if err != nil {
		return SSHCompatArgs{}, err
	}
	// CLI flags win over URI User/Port, and CLI flags win over transportLockLayer defaults.
	p.layer = p.layer.Compose(uriLayer).Compose(transportLockLayer())
	if err := p.layer.Validate(); err != nil {
		return SSHCompatArgs{}, i18n.WrapS(clikit.ErrUsage, err, i18n.KeyCLIInvalidOptionLayer)
	}
	mode, subsystem, command, err := resolveCompatSessionMode(p, pos[1:])
	if err != nil {
		return SSHCompatArgs{}, err
	}
	return SSHCompatArgs{
		TargetSpec: targetSpec,
		Mode:       mode,
		Subsystem:  subsystem,
		Command:    command,
		CLIOptions: p.layer,
		Diag:       p.diag,
		Common:     p.common,
	}, nil
}

func resolveCompatSessionMode(p *sshCompatParser, cmdTokens []string) (CompatSessionMode, string, string, error) {
	isSubsystem := p.subsystem || p.layer.SessionType().OrElse(option.SessionTypeUnset) == option.SessionTypeSubsystem
	if p.dumpConfig {
		if isSubsystem {
			return CompatSessionModeInvalid, "", "", i18n.EF(clikit.ErrUsage, i18n.KeyCLISSHCompatDumpConflictSubsystem)
		}
		if len(cmdTokens) > 0 {
			return CompatSessionModeInvalid, "", "", i18n.EF(clikit.ErrUsage, i18n.KeyCLISSHFlagConflictCmd, i18n.Str("flag", "-G"))
		}
		return CompatSessionModeDumpConfig, "", "", nil
	}
	if isSubsystem {
		if len(cmdTokens) != 1 {
			return CompatSessionModeInvalid, "", "", i18n.EF(clikit.ErrUsage, i18n.KeyCLISSHCompatSubsystemArgCount)
		}
		sub := cmdTokens[0]
		if sub == "" || hasForbiddenCompatControlChar(sub) || strings.ContainsFunc(sub, unicode.IsSpace) {
			return CompatSessionModeInvalid, "", "", i18n.EF(clikit.ErrUsage, i18n.KeyCLISSHCompatInvalidSubsystem, i18n.BoundStr("value", sub))
		}
		return CompatSessionModeSubsystem, sub, "", nil
	}
	if len(cmdTokens) == 0 {
		return CompatSessionModeInvalid, "", "", i18n.EF(clikit.ErrUsage, i18n.KeyCLISSHCompatMissingCommand)
	}
	cmd := cmdTokens[0]
	if len(cmdTokens) > 1 {
		cmd = strings.Join(cmdTokens, " ")
	}
	if strings.TrimSpace(cmd) == "" || strings.IndexByte(cmd, 0) >= 0 {
		return CompatSessionModeInvalid, "", "", i18n.EF(clikit.ErrUsage, i18n.KeyCLISSHCompatInvalidCommand)
	}
	return CompatSessionModeExec, "", cmd, nil
}
