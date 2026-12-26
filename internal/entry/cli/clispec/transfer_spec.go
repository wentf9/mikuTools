package clispec

import "github.com/wentf9/xops-cli/internal/cliflag"

func SCP() cliflag.CommandSpec {
	return cliflag.CommandSpec{
		Name:        "scp",
		StopPolicy:  cliflag.StopAtDash,
		CommonFlags: cliflag.CommonFlagsFull,
		Flags: cliflag.ConcatFlags(
			cliflag.CommonSSHFlagDefs('P'),
			cliflag.DiagFlagDefs(),
			cliflag.SelectorFlagDefs(true),
			cliflag.PrivilegeFlagDefs(true),
			cliflag.RememberFlagDefs(),
			[]cliflag.FlagDef{
				{ID: "ifile", Long: "ifile", Shorts: []byte{'I'}, Kind: cliflag.FlagValue},
				{ID: "recursive", Long: "recursive", Shorts: []byte{'r'}, Kind: cliflag.FlagBool},
				{ID: "preserve", Long: "preserve", Shorts: []byte{'p'}, Kind: cliflag.FlagBool},
				{ID: "force", Long: "force", Shorts: []byte{'f'}, Kind: cliflag.FlagBool},
				boolFlag("resume"),
				{ID: "no-clobber", Long: "no-clobber", Shorts: []byte{'n'}, Kind: cliflag.FlagBool},
				boolFlag("expand-into-dir"),
				boolFlag("fail-fast"),
				boolFlag("no-progress"),
				valFlag("src-privilege"),
				valFlag("dst-privilege"),
				valFlag("symlink-policy"),
				valFlag("local-root"),
				valFlag("perm"),
				valFlag("chunk-size"),
				valFlag("concurrency"),
				valFlag("max-files"),
				valFlag("max-bytes"),
				valFlag("expected-digest"),
			},
		),
	}
}

func SFTP() cliflag.CommandSpec {
	return cliflag.CommandSpec{
		Name:               "sftp",
		StopPolicy:         cliflag.StopAtDash,
		CommonFlags:        cliflag.CommonFlagsFull,
		OptionalSubcommand: true,
		Flags: cliflag.ConcatFlags(
			cliflag.CommonSSHFlagDefs('P', 'p'),
			cliflag.DiagFlagDefs(),
			cliflag.PrivilegeFlagDefs(true),
			cliflag.RememberFlagDefs(),
			[]cliflag.FlagDef{
				{ID: "recursive", Long: "recursive", Shorts: []byte{'r'}, Kind: cliflag.FlagBool},
				{ID: "force", Long: "force", Shorts: []byte{'f'}, Kind: cliflag.FlagBool},
				boolFlag("follow-symlinks"),
				{ID: "no-clobber", Long: "no-clobber", Shorts: []byte{'n'}, Kind: cliflag.FlagBool},
				boolFlag("create-parents"),
				boolFlag("all"),
				boolFlag("prune"),
				boolFlag("preserve"),
				boolFlag("resume"),
				boolFlag("no-progress"),
				boolFlag("no-history"),
				valFlag("dir"),
				valFlag("max-bytes"),
				valFlag("perm"),
				valFlag("local-root"),
				valFlag("file"),
				valFlag("symlink-policy"),
				valFlag("old"),
				valFlag("new"),
				valFlag("chunk-size"),
				valFlag("concurrency"),
				valFlag("max-files"),
				valFlag("expected-digest"),
			},
		),
		Subcommands: []cliflag.CommandSpec{
			{Name: "ls", StopPolicy: cliflag.StopAtDash},
			{Name: "stat", StopPolicy: cliflag.StopAtDash},
			{Name: "cat", Aliases: []string{"read"}, StopPolicy: cliflag.StopAtDash},
			{Name: "write", StopPolicy: cliflag.StopAtDash},
			{Name: "patch", StopPolicy: cliflag.StopAtDash},
			{Name: "mkdir", StopPolicy: cliflag.StopAtDash},
			{Name: "mv", Aliases: []string{"rename"}, StopPolicy: cliflag.StopAtDash},
			{Name: "rm", StopPolicy: cliflag.StopAtDash},
			{Name: "rmdir", StopPolicy: cliflag.StopAtDash},
			{Name: "chmod", StopPolicy: cliflag.StopAtDash},
			{Name: "realpath", StopPolicy: cliflag.StopAtDash},
			{Name: "readlink", StopPolicy: cliflag.StopAtDash},
			{Name: "recover", StopPolicy: cliflag.StopAtDash},
			{Name: "get", StopPolicy: cliflag.StopAtDash},
			{Name: "put", StopPolicy: cliflag.StopAtDash},
			{Name: "help", StopPolicy: cliflag.StopAtDash, DisableHelpShort: true},
		},
	}
}

func ZModem() cliflag.CommandSpec {
	return parentCmd("zmodem", nil,
		leafCmd("send", []string{"upload"}, zmodemSendFlagDefs()...),
		leafCmd("recv", []string{"download"}, zmodemRecvFlagDefs()...),
		RZ(),
		SZ(),
		cliflag.CommandSpec{
			Name:             "help",
			StopPolicy:       cliflag.StopAtDash,
			CommonFlags:      cliflag.CommonFlagsHelpOnly,
			DisableHelpShort: true,
		},
	)
}

func RZ() cliflag.CommandSpec {
	return cliflag.CommandSpec{
		Name:        "rz",
		StopPolicy:  cliflag.StopAtDash,
		CommonFlags: cliflag.CommonFlagsHelpOnly,
		Flags:       rzFlagDefs(),
	}
}

func SZ() cliflag.CommandSpec {
	return cliflag.CommandSpec{
		Name:        "sz",
		StopPolicy:  cliflag.StopAtDash,
		CommonFlags: cliflag.CommonFlagsHelpOnly,
		Flags:       szFlagDefs(),
	}
}

func zmodemSendFlagDefs() []cliflag.FlagDef {
	return cliflag.ConcatFlags(
		cliflag.CommonSSHFlagDefs('P', 'p'),
		cliflag.DiagFlagDefs(),
		cliflag.PrivilegeFlagDefs(false),
		cliflag.RememberFlagDefs(),
		[]cliflag.FlagDef{
			valFlag("remote-dir"),
			valFlag("remote-cmd"),
			boolFlag("pty"),
			valFlag("term"),
			{ID: "escape-ctrl", Long: "escape-ctrl", Shorts: []byte{'e'}, Kind: cliflag.FlagBool},
			{ID: "force", Long: "force", Aliases: []string{"overwrite"}, Shorts: []byte{'f', 'y'}, Kind: cliflag.FlagBool},
			{ID: "window", Long: "window", Shorts: []byte{'w'}, Kind: cliflag.FlagValue},
			valFlag("block-size"),
			valFlag("symlink-policy"),
			valFlag("timeout"),
			boolFlag("no-progress"),
		},
	)
}

func zmodemRecvFlagDefs() []cliflag.FlagDef {
	return cliflag.ConcatFlags(
		cliflag.CommonSSHFlagDefs('P', 'p'),
		cliflag.DiagFlagDefs(),
		cliflag.PrivilegeFlagDefs(false),
		cliflag.RememberFlagDefs(),
		[]cliflag.FlagDef{
			{ID: "dir", Long: "dir", Shorts: []byte{'d'}, Kind: cliflag.FlagValue},
			valFlag("remote-dir"),
			valFlag("remote-cmd"),
			boolFlag("pty"),
			valFlag("term"),
			{ID: "escape-ctrl", Long: "escape-ctrl", Shorts: []byte{'e'}, Kind: cliflag.FlagBool},
			{ID: "window", Long: "window", Shorts: []byte{'w'}, Kind: cliflag.FlagValue},
			valFlag("block-size"),
			{ID: "force", Long: "force", Aliases: []string{"overwrite"}, Shorts: []byte{'f', 'y'}, Kind: cliflag.FlagBool},
			{ID: "no-clobber", Long: "no-clobber", Shorts: []byte{'n'}, Kind: cliflag.FlagBool},
			boolFlag("rename"),
			boolFlag("resume"),
			boolFlag("no-confirm"),
			boolFlag("confirm"),
			valFlag("max-bytes"),
			valFlag("max-files"),
			valFlag("timeout"),
			boolFlag("no-progress"),
		},
	)
}

func rzFlagDefs() []cliflag.FlagDef {
	return []cliflag.FlagDef{
		{ID: "dir", Long: "dir", Shorts: []byte{'d'}, Kind: cliflag.FlagValue},
		{ID: "overwrite", Long: "overwrite", Aliases: []string{"force"}, Shorts: []byte{'y', 'f'}, Kind: cliflag.FlagBool},
		{ID: "no-clobber", Long: "no-clobber", Shorts: []byte{'n'}, Kind: cliflag.FlagBool},
		boolFlag("rename"),
		boolFlag("resume"),
		{ID: "binary", Long: "binary", Shorts: []byte{'b'}, Kind: cliflag.FlagBool},
		{ID: "escape-ctrl", Long: "escape-ctrl", Shorts: []byte{'e'}, Kind: cliflag.FlagBool},
		{ID: "window", Long: "window", Shorts: []byte{'w'}, Kind: cliflag.FlagValue},
		valFlag("block-size"),
		valFlag("max-bytes"),
		valFlag("max-files"),
		valFlag("timeout"),
		boolFlag("no-raw-tty"),
		boolFlag("no-progress"),
		{ID: "quiet", Long: "quiet", Shorts: []byte{'q'}, Kind: cliflag.FlagBool},
	}
}

func szFlagDefs() []cliflag.FlagDef {
	return []cliflag.FlagDef{
		{ID: "binary", Long: "binary", Shorts: []byte{'b'}, Kind: cliflag.FlagBool},
		{ID: "escape-ctrl", Long: "escape-ctrl", Shorts: []byte{'e'}, Kind: cliflag.FlagBool},
		{ID: "window", Long: "window", Shorts: []byte{'w'}, Kind: cliflag.FlagValue},
		valFlag("block-size"),
		valFlag("symlink-policy"),
		valFlag("timeout"),
		boolFlag("no-raw-tty"),
		boolFlag("no-progress"),
		{ID: "quiet", Long: "quiet", Shorts: []byte{'q'}, Kind: cliflag.FlagBool},
	}
}
