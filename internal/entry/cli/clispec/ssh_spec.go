package clispec

import "github.com/wentf9/xops-cli/internal/cliflag"

func SSH() cliflag.CommandSpec {
	return cliflag.CommandSpec{
		Name:        "ssh",
		StopPolicy:  cliflag.StopAfterTargetBeforeCommand,
		CommonFlags: cliflag.CommonFlagsFull,
		Flags: cliflag.ConcatFlags(
			cliflag.CommonSSHFlagDefs(),
			cliflag.DiagFlagDefs(),
			cliflag.ControlSocketFlagDefs(),
			cliflag.PrivilegeFlagDefs(false),
			cliflag.RememberFlagDefs(),
			sshForwardFlagDefs(),
			zmodemSessionFlagDefs(),
			[]cliflag.FlagDef{
				{ID: "tty", Shorts: []byte{'t'}, Kind: cliflag.FlagCount},
				{ID: "no-tty", Shorts: []byte{'T'}, Kind: cliflag.FlagBool},
				{ID: "no-command", Shorts: []byte{'N'}, Kind: cliflag.FlagBool},
				{ID: "background", Shorts: []byte{'f'}, Kind: cliflag.FlagBool},
				{ID: "dump-config", Shorts: []byte{'G'}, Kind: cliflag.FlagBool},
				{ID: "control-master", Shorts: []byte{'M'}, Kind: cliflag.FlagCount},
				{ID: "forward-agent", Shorts: []byte{'A'}, Kind: cliflag.FlagBool},
				{ID: "no-forward-agent", Shorts: []byte{'a'}, Kind: cliflag.FlagBool},
				{ID: "forward-x11", Shorts: []byte{'X'}, Kind: cliflag.FlagBool},
				{ID: "forward-x11-trusted", Shorts: []byte{'Y'}, Kind: cliflag.FlagBool},
				{ID: "no-forward-x11", Shorts: []byte{'x'}, Kind: cliflag.FlagBool},
				{ID: "gateway-ports", Shorts: []byte{'g'}, Kind: cliflag.FlagBool},
				{ID: "stdin-null", Shorts: []byte{'n'}, Kind: cliflag.FlagBool},
				{ID: "subsystem", Shorts: []byte{'s'}, Kind: cliflag.FlagBool},
				{ID: "escape-char", Shorts: []byte{'e'}, Kind: cliflag.FlagValue},
				{ID: "mux-control", Shorts: []byte{'O'}, Kind: cliflag.FlagValue},
				{ID: "stdio-forward", Shorts: []byte{'W'}, Kind: cliflag.FlagValue},
			},
		),
	}
}

func SSHCompat() cliflag.CommandSpec {
	return cliflag.CommandSpec{
		Name:             "ssh-compat",
		StopPolicy:       cliflag.StopAtFirstPositional,
		CommonFlags:      cliflag.CommonFlagsHelpOnly,
		DisableHelpShort: true,
		Flags:            sshCompatFlagDefs(),
	}
}

func sshCompatFlagDefs() []cliflag.FlagDef {
	return []cliflag.FlagDef{
		// Allowed OpenSSH value flags (9).
		{ID: "port", Shorts: []byte{'p'}, Kind: cliflag.FlagValue},
		{ID: "user", Shorts: []byte{'l'}, Kind: cliflag.FlagValue},
		{ID: "identity", Shorts: []byte{'i'}, Kind: cliflag.FlagValue},
		{ID: "config-file", Shorts: []byte{'F'}, Kind: cliflag.FlagValue},
		{ID: "jump", Shorts: []byte{'J'}, Kind: cliflag.FlagValue},
		{ID: "option", Shorts: []byte{'o'}, Kind: cliflag.FlagValue},
		{ID: "cipher", Shorts: []byte{'c'}, Kind: cliflag.FlagValue},
		{ID: "macs", Shorts: []byte{'m'}, Kind: cliflag.FlagValue},
		{ID: "control-path", Shorts: []byte{'S'}, Kind: cliflag.FlagValue},
		// Allowed OpenSSH bool/count flags (12).
		{ID: "subsystem", Shorts: []byte{'s'}, Kind: cliflag.FlagBool},
		{ID: "dump-config", Shorts: []byte{'G'}, Kind: cliflag.FlagBool},
		{ID: "no-tty", Shorts: []byte{'T'}, Kind: cliflag.FlagBool},
		{ID: "ipv4", Shorts: []byte{'4'}, Kind: cliflag.FlagBool},
		{ID: "ipv6", Shorts: []byte{'6'}, Kind: cliflag.FlagBool},
		{ID: "verbose", Shorts: []byte{'v'}, Kind: cliflag.FlagCount},
		{ID: "quiet", Shorts: []byte{'q'}, Kind: cliflag.FlagBool},
		{ID: "no-forward-x11", Shorts: []byte{'x'}, Kind: cliflag.FlagBool},
		{ID: "no-forward-agent", Shorts: []byte{'a'}, Kind: cliflag.FlagBool},
		{ID: "no-gssapi-delegation", Shorts: []byte{'k'}, Kind: cliflag.FlagBool},
		{ID: "compression", Shorts: []byte{'C'}, Kind: cliflag.FlagBool},
		{ID: "stdin-null", Shorts: []byte{'n'}, Kind: cliflag.FlagBool},
		// Explicitly rejected OpenSSH value flags (13) registered with exact arity.
		{ID: "local-forward", Shorts: []byte{'L'}, Kind: cliflag.FlagValue},
		{ID: "remote-forward", Shorts: []byte{'R'}, Kind: cliflag.FlagValue},
		{ID: "dynamic-forward", Shorts: []byte{'D'}, Kind: cliflag.FlagValue},
		{ID: "stdio-forward", Shorts: []byte{'W'}, Kind: cliflag.FlagValue},
		{ID: "mux-control", Shorts: []byte{'O'}, Kind: cliflag.FlagValue},
		{ID: "tun-forward", Shorts: []byte{'w'}, Kind: cliflag.FlagValue},
		{ID: "escape-char", Shorts: []byte{'e'}, Kind: cliflag.FlagValue},
		{ID: "bind-address", Shorts: []byte{'b'}, Kind: cliflag.FlagValue},
		{ID: "bind-interface", Shorts: []byte{'B'}, Kind: cliflag.FlagValue},
		{ID: "log-file", Shorts: []byte{'E'}, Kind: cliflag.FlagValue},
		{ID: "pkcs11", Shorts: []byte{'I'}, Kind: cliflag.FlagValue},
		{ID: "tag", Shorts: []byte{'P'}, Kind: cliflag.FlagValue},
		{ID: "query-option", Shorts: []byte{'Q'}, Kind: cliflag.FlagValue},
		// Explicitly rejected OpenSSH bool/count flags (13).
		{ID: "tty", Shorts: []byte{'t'}, Kind: cliflag.FlagCount},
		{ID: "control-master", Shorts: []byte{'M'}, Kind: cliflag.FlagCount},
		{ID: "background", Shorts: []byte{'f'}, Kind: cliflag.FlagBool},
		{ID: "no-command", Shorts: []byte{'N'}, Kind: cliflag.FlagBool},
		{ID: "forward-x11", Shorts: []byte{'X'}, Kind: cliflag.FlagBool},
		{ID: "forward-x11-trusted", Shorts: []byte{'Y'}, Kind: cliflag.FlagBool},
		{ID: "forward-agent", Shorts: []byte{'A'}, Kind: cliflag.FlagBool},
		{ID: "version", Shorts: []byte{'V'}, Kind: cliflag.FlagBool},
		{ID: "gateway-ports", Shorts: []byte{'g'}, Kind: cliflag.FlagBool},
		{ID: "gssapi-delegation", Shorts: []byte{'K'}, Kind: cliflag.FlagBool},
		{ID: "syslog", Shorts: []byte{'y'}, Kind: cliflag.FlagBool},
		{ID: "proto-1", Shorts: []byte{'1'}, Kind: cliflag.FlagBool},
		{ID: "proto-2", Shorts: []byte{'2'}, Kind: cliflag.FlagBool},
	}
}

func Exec() cliflag.CommandSpec {
	return cliflag.CommandSpec{
		Name:        "exec",
		StopPolicy:  cliflag.StopExecAware,
		CommonFlags: cliflag.CommonFlagsFull,
		Flags: cliflag.ConcatFlags(
			cliflag.CommonSSHFlagDefs(),
			cliflag.DiagFlagDefs(),
			cliflag.ControlSocketFlagDefs(),
			cliflag.SelectorFlagDefs(true),
			cliflag.PrivilegeFlagDefs(false),
			cliflag.RememberFlagDefs(),
			[]cliflag.FlagDef{
				{ID: "tty", Shorts: []byte{'t'}, Kind: cliflag.FlagCount},
				{ID: "no-tty", Shorts: []byte{'T'}, Kind: cliflag.FlagBool},
				boolFlag("fail-fast"),
				boolFlag("stream"),
				valFlag("concurrency"),
				valFlag("max-output-bytes"),
				valFlag("out-dir"),
				valFlag("timeout"),
				valFlag("encoding"),
				{ID: "shell", Long: "shell", Kind: cliflag.FlagValue, Role: cliflag.FlagRoleScriptMode},
				boolFlag("argv"),
				{ID: "edit", Long: "edit", Kind: cliflag.FlagBool, Role: cliflag.FlagRoleScriptMode},
				{ID: "prompt", Long: "prompt", Kind: cliflag.FlagBool, Role: cliflag.FlagRoleScriptMode},
				boolFlag("repl"),
				boolFlag("no-history"),
				boolFlag("stdin"),
				valFlag("symlink-policy"),
				valFlag("dialect"),
				valFlag("interpreter"),
				valFlag("login"),
				valFlag("workdir"),
				valFlag("env"),
			},
		),
	}
}

func Tunnel() cliflag.CommandSpec {
	return cliflag.CommandSpec{
		Name:               "tunnel",
		Aliases:            []string{"forward"},
		StopPolicy:         cliflag.StopAtDash,
		CommonFlags:        cliflag.CommonFlagsFull,
		OptionalSubcommand: true,
		Flags: cliflag.ConcatFlags(
			cliflag.CommonSSHFlagDefs(),
			cliflag.DiagFlagDefs(),
			cliflag.RememberFlagDefs(),
			sshForwardFlagDefs(),
		),
		Subcommands: []cliflag.CommandSpec{
			{Name: "start", StopPolicy: cliflag.StopAtDash},
			{Name: "local", StopPolicy: cliflag.StopAtDash},
			{Name: "remote", StopPolicy: cliflag.StopAtDash},
			{Name: "dynamic", StopPolicy: cliflag.StopAtDash},
			{Name: "tun", StopPolicy: cliflag.StopAtDash},
			{Name: "help", StopPolicy: cliflag.StopAtDash, DisableHelpShort: true},
		},
	}
}

func Mux() cliflag.CommandSpec {
	flags := muxLeafFlagDefs()
	return parentCmd("mux", nil,
		leafCmd("start", nil, flags...),
		leafCmd("check", []string{"status"}, flags...),
		leafCmd("info", []string{"conninfo"}, flags...),
		leafCmd("channels", nil, flags...),
		leafCmd("forward", nil, flags...),
		leafCmd("cancel", nil, flags...),
		leafCmd("exit", nil, flags...),
		leafCmd("stop", nil, flags...),
		leafCmd("proxy", nil, flags...),
		leafCmd("daemon", nil, flags...),
	)
}

func MuxSubcommand(sub string) (cliflag.CommandSpec, bool) {
	return cliflag.FindSubcommand(Mux(), sub)
}

func sshForwardFlagDefs() []cliflag.FlagDef {
	return []cliflag.FlagDef{
		{ID: "local-forward", Shorts: []byte{'L'}, Kind: cliflag.FlagValue},
		{ID: "remote-forward", Shorts: []byte{'R'}, Kind: cliflag.FlagValue},
		{ID: "dynamic-forward", Shorts: []byte{'D'}, Kind: cliflag.FlagValue},
		{ID: "tun-forward", Shorts: []byte{'w'}, Kind: cliflag.FlagValue},
		valFlag("tun-mode"),
	}
}

func zmodemSessionFlagDefs() []cliflag.FlagDef {
	return []cliflag.FlagDef{
		boolFlag("zmodem"),
		boolFlag("no-zmodem"),
		valFlag("zmodem-dir"),
		valFlag("zmodem-picker"),
		valFlag("zmodem-overwrite"),
		boolFlag("zmodem-no-confirm"),
	}
}

func muxLeafFlagDefs() []cliflag.FlagDef {
	return cliflag.ConcatFlags(
		cliflag.CommonSSHFlagDefs(),
		cliflag.DiagFlagDefs(),
		cliflag.ControlSocketFlagDefs(),
		sshForwardFlagDefs(),
		[]cliflag.FlagDef{
			{ID: "daemon", Long: "daemon", Shorts: []byte{'f'}, Kind: cliflag.FlagBool},
			valFlag("detached-handshake"),
		},
	)
}
