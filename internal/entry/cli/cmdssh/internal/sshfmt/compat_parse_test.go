package sshfmt_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"go.uber.org/goleak"

	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/domain/option"
	"github.com/wentf9/xops-cli/internal/cliflag"
	"github.com/wentf9/xops-cli/internal/entry/cli/clikit"
	"github.com/wentf9/xops-cli/internal/entry/cli/clispec"
	"github.com/wentf9/xops-cli/internal/entry/cli/cmdssh/internal/sshfmt"
	rooti18n "github.com/wentf9/xops-cli/internal/i18n"
	"github.com/wentf9/xops-cli/internal/termstyle"
)

func assertTransportLocks(t *testing.T, label string, layer option.OptionLayer) {
	t.Helper()
	if err := layer.Validate(); err != nil {
		t.Fatalf("%s: OptionLayer.Validate failed: %v", label, err)
	}
	if got := layer.RequestTTY().OrElse(option.RequestTTYUnset); got != option.RequestTTYNo {
		t.Fatalf("%s: RequestTTY=%v, want no", label, got)
	}
	if rc, ok := layer.RemoteCommand().Get(); !ok || !rc.IsDisabled() {
		t.Fatalf("%s: RemoteCommand=(%v,%v), want disabled", label, rc, ok)
	}
	if got := layer.PermitLocalCommand().OrElse(true); got {
		t.Fatalf("%s: PermitLocalCommand=%v, want false", label, got)
	}
	if got := layer.ClearAllForwardings().OrElse(false); !got {
		t.Fatalf("%s: ClearAllForwardings=%v, want true", label, got)
	}
	if got := layer.ForwardX11().OrElse(true); got {
		t.Fatalf("%s: ForwardX11=%v, want false", label, got)
	}
	if got := layer.ForwardX11Trusted().OrElse(true); got {
		t.Fatalf("%s: ForwardX11Trusted=%v, want false", label, got)
	}
	if got := layer.ForwardAgent().OrElse(true); got {
		t.Fatalf("%s: ForwardAgent=%v, want false", label, got)
	}
	if got := layer.Control().Master(); got != option.ControlMasterNo {
		t.Fatalf("%s: ControlMaster=%v, want no", label, got)
	}
	if got := layer.ForkAfterAuthentication().OrElse(true); got {
		t.Fatalf("%s: ForkAfterAuthentication=%v, want false", label, got)
	}
	if got := layer.Tunnel().OrElse(option.TunnelUnset); got != option.TunnelNo {
		t.Fatalf("%s: Tunnel=%v, want no", label, got)
	}
	if ec, ok := layer.EscapeChar().Get(); !ok || !ec.IsDisabled() {
		t.Fatalf("%s: EscapeChar=(%v,%v), want disabled", label, ec, ok)
	}
}

func TestSSHCompatSpecValidationAndPreScan(t *testing.T) {
	defer goleak.VerifyNone(t)

	spec := clispec.SSHCompat()
	if err := cliflag.ValidateSpec(spec); err != nil {
		t.Fatalf("ValidateSpec(clispec.SSHCompat()) failed: %v", err)
	}
	if spec.Name != "ssh-compat" || spec.StopPolicy != cliflag.StopAtFirstPositional ||
		spec.CommonFlags != cliflag.CommonFlagsHelpOnly || !spec.DisableHelpShort {
		t.Fatalf("unexpected SSHCompat header: %+v", spec)
	}
	if len(spec.Flags) != 47 {
		t.Fatalf("expected 47 OpenSSH short flags, got %d", len(spec.Flags))
	}
	for _, f := range spec.Flags {
		if f.Long != "" || len(f.Aliases) != 0 || len(f.Shorts) != 1 || f.Shorts[0] == 'h' {
			t.Fatalf("flag %q must be short-only without 'h': %+v", f.ID, f)
		}
	}

	// PreScan must stop at the first positional host and never pollute JSON/lang/color from remote args.
	pre1, err := cliflag.PreScanCommand(spec, []string{
		"-l", "alice", "-o", "SendEnv=GIT_PROTOCOL",
		"prod", "rsync", "--server", "--json", "--lang", "zh", "--color", "always",
	})
	if err != nil || pre1.JSON || pre1.JSONExplicit.IsSome() || pre1.Locale.IsSome() || pre1.Color.IsSome() {
		t.Fatalf("PreScan polluted by remote args: res=%+v err=%v", pre1, err)
	}
	// Value flag -L must consume its arg cleanly before stopping at host.
	pre2, err := cliflag.PreScanCommand(spec, []string{"-L", "8080:127.0.0.1:80", "prod", "--json"})
	if err != nil || pre2.JSON || pre2.JSONExplicit.IsSome() {
		t.Fatalf("PreScan with -L arity polluted: res=%+v err=%v", pre2, err)
	}
	// Attached -o values before host.
	pre3, err := cliflag.PreScanCommand(spec, []string{"-oForwardX11 no", "-oPort 2222", "prod", "--json"})
	if err != nil || pre3.JSON || pre3.JSONExplicit.IsSome() {
		t.Fatalf("PreScan with attached -o polluted: res=%+v err=%v", pre3, err)
	}
	// Flags before host are scanned, flags after host are ignored.
	pre4, err := cliflag.PreScanCommand(spec, []string{"--lang", "zh", "--color", "never", "prod", "--lang", "en", "--json"})
	if err != nil || pre4.JSON || pre4.Locale.OrElse(domi18n.LocaleInvalid) != domi18n.LocaleZh ||
		pre4.Color.OrElse(termstyle.ModeUnset) != termstyle.ModeNever {
		t.Fatalf("PreScan before-host flags mismatch: res=%+v err=%v", pre4, err)
	}
	pre5, err := cliflag.PreScanCommand(spec, []string{"--json", "prod", "id"})
	if err != nil || !pre5.JSON || !pre5.JSONExplicit.OrElse(false) {
		t.Fatalf("PreScan explicit --json before host expected true: res=%+v err=%v", pre5, err)
	}
}

type realToolArgvCase struct {
	name          string
	args          []string
	wantTarget    string
	wantMode      sshfmt.CompatSessionMode
	wantSubsystem string
	wantCommand   string
	wantUser      string
	wantPort      uint16
	wantBatch     bool
	wantStdinNull bool
	wantSendEnv   string
}

func assertRealToolArgvCase(t *testing.T, tc realToolArgvCase) {
	t.Helper()
	got, err := sshfmt.ParseSSHCompatArgs(tc.args)
	if err != nil {
		t.Fatalf("ParseSSHCompatArgs(%v) failed: %v", tc.args, err)
	}
	if got.ShowHelp {
		t.Fatalf("unexpected ShowHelp=true")
	}
	if got.TargetSpec != tc.wantTarget || got.Mode != tc.wantMode ||
		got.Subsystem != tc.wantSubsystem || got.Command != tc.wantCommand {
		t.Fatalf("parsed mismatch: got=(target=%q mode=%v sub=%q cmd=%q) want=(target=%q mode=%v sub=%q cmd=%q)",
			got.TargetSpec, got.Mode, got.Subsystem, got.Command,
			tc.wantTarget, tc.wantMode, tc.wantSubsystem, tc.wantCommand)
	}
	assertRealToolOptions(t, tc, got)
}

func assertRealToolOptions(t *testing.T, tc realToolArgvCase, got sshfmt.SSHCompatArgs) {
	t.Helper()
	if optUserString(got.CLIOptions) != tc.wantUser {
		t.Fatalf("User=%q, want %q", optUserString(got.CLIOptions), tc.wantUser)
	}
	if got.CLIOptions.Port().OrElse(0) != tc.wantPort {
		t.Fatalf("Port=%d, want %d", got.CLIOptions.Port().OrElse(0), tc.wantPort)
	}
	if got.CLIOptions.BatchMode().OrElse(false) != tc.wantBatch {
		t.Fatalf("BatchMode=%v, want %v", got.CLIOptions.BatchMode().OrElse(false), tc.wantBatch)
	}
	if got.CLIOptions.StdinNull().OrElse(false) != tc.wantStdinNull {
		t.Fatalf("StdinNull=%v, want %v", got.CLIOptions.StdinNull().OrElse(false), tc.wantStdinNull)
	}
	if tc.wantSendEnv != "" && !got.CLIOptions.SendEnv().Match(tc.wantSendEnv) {
		t.Fatalf("SendEnv should match %q", tc.wantSendEnv)
	}
	if !option.EqualProxyRoute(got.CLIOptions.Proxy(), option.NewProxyUnset()) {
		t.Fatalf("ProxyRoute must remain unset when not given on CLI")
	}
	wantST := option.SessionTypeDefault
	if tc.wantMode == sshfmt.CompatSessionModeSubsystem {
		wantST = option.SessionTypeSubsystem
	}
	if got.CLIOptions.SessionType().OrElse(option.SessionTypeUnset) != wantST {
		t.Fatalf("SessionType=%v, want %v", got.CLIOptions.SessionType(), wantST)
	}
	assertTransportLocks(t, tc.name, got.CLIOptions)
}

func TestParseSSHCompatArgs_RealToolArgvs(t *testing.T) {
	defer goleak.VerifyNone(t)

	cases := []realToolArgvCase{
		{
			name: "rsync_alias_multitoken",
			args: []string{
				"-l", "alice", "example-host",
				"rsync", "--server", "-vlogDtprze.iLsfxCIvu", "--json", ".", "/tmp/dst",
			},
			wantTarget:  "example-host",
			wantMode:    sshfmt.CompatSessionModeExec,
			wantCommand: "rsync --server -vlogDtprze.iLsfxCIvu --json . /tmp/dst",
			wantUser:    "alice",
		},
		{
			name: "rsync_bare_ipv6",
			args: []string{
				"-l", "alice", "2001:db8::1",
				"rsync", "--server", "-vlogDtprze.iLsfxCIvu", ".", "/tmp/dst",
			},
			wantTarget:  "2001:db8::1",
			wantMode:    sshfmt.CompatSessionModeExec,
			wantCommand: "rsync --server -vlogDtprze.iLsfxCIvu . /tmp/dst",
			wantUser:    "alice",
		},
		{
			name: "git_probe_G",
			args: []string{
				"-G", "-o", "SendEnv=GIT_PROTOCOL", "-p", "2222", "alice@example-host",
			},
			wantTarget:  "alice@example-host",
			wantMode:    sshfmt.CompatSessionModeDumpConfig,
			wantPort:    2222,
			wantSendEnv: "GIT_PROTOCOL",
		},
		{
			name: "git_probe_G_ipv6",
			args: []string{
				"-G", "-o", "SendEnv=GIT_PROTOCOL", "-p", "2222", "alice@2001:db8::1",
			},
			wantTarget:  "alice@2001:db8::1",
			wantMode:    sshfmt.CompatSessionModeDumpConfig,
			wantPort:    2222,
			wantSendEnv: "GIT_PROTOCOL",
		},
		{
			name: "git_upload_pack_verbatim",
			args: []string{
				"-o", "SendEnv=GIT_PROTOCOL", "-p", "2222", "alice@example-host",
				"git-upload-pack '/org/repo.git'",
			},
			wantTarget:  "alice@example-host",
			wantMode:    sshfmt.CompatSessionModeExec,
			wantCommand: "git-upload-pack '/org/repo.git'",
			wantPort:    2222,
			wantSendEnv: "GIT_PROTOCOL",
		},
		{
			name: "scp_default_sftp_subsystem",
			args: []string{
				"-x", "-oPermitLocalCommand=no", "-oClearAllForwardings=yes",
				"-oRemoteCommand=none", "-oRequestTTY=no", "-oControlMaster=no",
				"-oForwardAgent=no", "-s", "--", "host1", "sftp",
			},
			wantTarget:    "host1",
			wantMode:      sshfmt.CompatSessionModeSubsystem,
			wantSubsystem: "sftp",
		},
		{
			name: "scp_legacy_O_single_token",
			args: []string{
				"-x", "-oPermitLocalCommand=no", "-oClearAllForwardings=yes",
				"-oRemoteCommand=none", "-oRequestTTY=no", "-oControlMaster=no",
				"-oForwardAgent=no", "--", "host1", "scp -f '/tmp/a b;id'",
			},
			wantTarget:  "host1",
			wantMode:    sshfmt.CompatSessionModeExec,
			wantCommand: "scp -f '/tmp/a b;id'",
		},
		{
			name: "scp_3_sftp_subsystem",
			args: []string{
				"-x", "-oPermitLocalCommand=no", "-oClearAllForwardings=yes",
				"-oRemoteCommand=none", "-oRequestTTY=no", "-oControlMaster=no",
				"-oForwardAgent=no", "-s", "--", "host2", "sftp",
			},
			wantTarget:    "host2",
			wantMode:      sshfmt.CompatSessionModeSubsystem,
			wantSubsystem: "sftp",
		},
		{
			name: "scp_R_O_stdin_null_multitoken",
			args: []string{
				"-x", "-oClearAllForwardings=yes", "-n", "--",
				"host1", "scp", "/tmp/a", "host2:/tmp/b",
			},
			wantTarget:    "host1",
			wantMode:      sshfmt.CompatSessionModeExec,
			wantCommand:   "scp /tmp/a host2:/tmp/b",
			wantStdinNull: true,
		},
		{
			name: "sftp_attached_space_options",
			args: []string{
				"-oForwardX11 no", "-oPermitLocalCommand no", "-oClearAllForwardings yes",
				"-oControlMaster no", "-obatchmode yes", "-oForwardAgent no",
				"-oPort 2222", "-l", "alice", "-s", "--", "host1", "sftp",
			},
			wantTarget:    "host1",
			wantMode:      sshfmt.CompatSessionModeSubsystem,
			wantSubsystem: "sftp",
			wantUser:      "alice",
			wantPort:      2222,
			wantBatch:     true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assertRealToolArgvCase(t, tc)
		})
	}
}

func TestParseSSHCompatArgs_HelpAndCommonFlags(t *testing.T) {
	defer goleak.VerifyNone(t)

	for _, tc := range []struct {
		name      string
		args      []string
		wantLoc   domi18n.Locale
		wantColor termstyle.Mode
	}{
		{"bare_help", []string{"--help"}, domi18n.LocaleInvalid, termstyle.ModeUnset},
		{"help_after_lang", []string{"--lang", "zh", "--help"}, domi18n.LocaleZh, termstyle.ModeUnset},
		{"help_before_lang", []string{"--help", "--lang", "zh"}, domi18n.LocaleZh, termstyle.ModeUnset},
		{"help_with_color", []string{"--help", "--color", "never"}, domi18n.LocaleInvalid, termstyle.ModeNever},
		{"help_overrides_invalid_port_val", []string{"-p", "abc", "--help"}, domi18n.LocaleInvalid, termstyle.ModeUnset},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := sshfmt.ParseSSHCompatArgs(tc.args)
			if err != nil {
				t.Fatalf("ParseSSHCompatArgs(%v) failed: %v", tc.args, err)
			}
			if !got.ShowHelp || !got.Common.ShowHelp {
				t.Fatalf("expected ShowHelp=true, got %+v", got)
			}
			if got.Common.Locale.OrElse(domi18n.LocaleInvalid) != tc.wantLoc {
				t.Fatalf("Locale=%v, want %v", got.Common.Locale, tc.wantLoc)
			}
			if got.Common.Color.OrElse(termstyle.ModeUnset) != tc.wantColor {
				t.Fatalf("Color=%v, want %v", got.Common.Color, tc.wantColor)
			}
		})
	}

	// Valid --lang and --color with real execution.
	got, err := sshfmt.ParseSSHCompatArgs([]string{"--lang", "zh", "--color", "never", "prod", "id"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.ShowHelp || got.Common.Locale.OrElse(domi18n.LocaleInvalid) != domi18n.LocaleZh ||
		got.Common.Color.OrElse(termstyle.ModeUnset) != termstyle.ModeNever {
		t.Fatalf("common flags mismatch: %+v", got.Common)
	}

	// -lh must bind "h" as username to -l, NOT trigger help.
	lh, err := sshfmt.ParseSSHCompatArgs([]string{"-lh", "prod", "id"})
	if err != nil || lh.ShowHelp || optUserString(lh.CLIOptions) != "h" {
		t.Fatalf("-lh expected User=h, got %+v err=%v", lh, err)
	}

	// --help after host is part of the remote command, NOT local help.
	remoteHelp, err := sshfmt.ParseSSHCompatArgs([]string{"prod", "--help"})
	if err != nil || remoteHelp.ShowHelp || remoteHelp.Mode != sshfmt.CompatSessionModeExec || remoteHelp.Command != "--help" {
		t.Fatalf("prod --help expected remote command, got %+v err=%v", remoteHelp, err)
	}

	// Fail-closed -h, --help=..., --json, and non-compat long flags (--port/--user).
	for _, tc := range []struct {
		name   string
		args   []string
		wantID domi18n.MessageID
	}{
		{"short_h", []string{"-h"}, rooti18n.KeyCLISSHCompatUnsupportedFlag},
		{"short_h_with_host", []string{"-h", "prod", "id"}, rooti18n.KeyCLISSHCompatUnsupportedFlag},
		{"help_and_short_h", []string{"--help", "-h"}, rooti18n.KeyCLISSHCompatUnsupportedFlag},
		{"short_h_and_help", []string{"-h", "--help"}, rooti18n.KeyCLISSHCompatUnsupportedFlag},
		{"cluster_vh", []string{"-vh", "prod", "id"}, rooti18n.KeyCLIShortHelpNoCluster},
		{"help_with_eq", []string{"--help=true"}, rooti18n.KeyCLIHelpNoValue},
		{"help_bad_lang", []string{"--help", "--lang", "fr"}, rooti18n.KeyCLIInvalidFlagValue},
		{"json_before_host", []string{"--json", "prod", "id"}, rooti18n.KeyCLISSHCompatNoJSON},
		{"json_false_before_host", []string{"--json=false", "prod", "id"}, rooti18n.KeyCLISSHCompatNoJSON},
		{"json_with_help", []string{"--json", "--help"}, rooti18n.KeyCLISSHCompatNoJSON},
		{"help_with_json", []string{"--help", "--json"}, rooti18n.KeyCLISSHCompatNoJSON},
		{"long_port_rejected", []string{"--port", "2222", "prod", "id"}, rooti18n.KeyCLIUnknownLongFlag},
		{"long_user_rejected", []string{"--user", "alice", "prod", "id"}, rooti18n.KeyCLIUnknownLongFlag},
		{"long_option_rejected", []string{"--option", "Port=22", "prod", "id"}, rooti18n.KeyCLIUnknownLongFlag},
		{"long_policy_rejected", []string{"--policy", "strict_agent", "prod", "id"}, rooti18n.KeyCLIUnknownLongFlag},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := sshfmt.ParseSSHCompatArgs(tc.args)
			assertUsageErrID(t, tc.name, err, tc.wantID)
		})
	}
}

func TestParseSSHCompatArgs_ConfigFileFlagF(t *testing.T) {
	defer goleak.VerifyNone(t)

	for _, okVal := range []string{"none", "NONE", "None", "/dev/null", "nul", "NUL", "Nul"} {
		got, err := sshfmt.ParseSSHCompatArgs([]string{"-F", okVal, "prod", "id"})
		if err != nil || got.Mode != sshfmt.CompatSessionModeExec || got.Command != "id" {
			t.Fatalf("-F %q should succeed as no-op: got=%+v err=%v", okVal, got, err)
		}
	}

	cat, err := rooti18n.LoadCatalog()
	if err != nil {
		t.Fatalf("LoadCatalog: %v", err)
	}
	for _, badVal := range []string{"/etc/ssh/ssh_config", "~/.ssh/config", "/DEV/NULL", "", " none ", "./ssh_config"} {
		_, err := sshfmt.ParseSSHCompatArgs([]string{"-F", badVal, "prod", "id"})
		assertUsageErrID(t, "-F "+badVal, err, rooti18n.KeyCLISSHCompatConfigFileUnsupported)
		for _, loc := range []domi18n.Locale{domi18n.LocaleEn, domi18n.LocaleZh} {
			rendered := cat.For(loc).RenderError(err)
			if !strings.Contains(rendered, "xops config import --format openssh") {
				t.Fatalf("-F %q (%s) must cite import command, got: %q", badVal, loc, rendered)
			}
		}
	}
}

func TestParseSSHCompatArgs_PrecedenceAndAllowedFlags(t *testing.T) {
	defer goleak.VerifyNone(t)

	// First-Match-Wins for -p, -l, -c, -m, -S, -o; accumulation for -i; last-wins for -4/-6.
	got, err := sshfmt.ParseSSHCompatArgs([]string{
		"-p", "2201", "-o", "Port=2202", "-p", "2203",
		"-o", "User=first", "-l", "second",
		"-i", "/tmp/my key 1",
		"-o", `IdentityFile="/tmp/my key 2"`,
		"-o", "IdentityFile '/tmp/my key 3'",
		"-o", `IdentityFile = "/tmp/my key 4"`,
		"-c", "aes256-gcm@openssh.com", "-c", "aes128-ctr",
		"-m", "hmac-sha2-256-etm@openssh.com", "-m", "hmac-sha2-512",
		"-S", "/tmp/my sock", "-S", "/tmp/second.sock",
		"-o", "AddressFamily=inet6", "-4",
		"-T", "-x", "-a", "-k", "-C", "-n",
		"prod", "id",
	})
	if err != nil {
		t.Fatalf("ParseSSHCompatArgs failed: %v", err)
	}
	if got.CLIOptions.Port().OrElse(0) != 2201 {
		t.Fatalf("Port=%d, want 2201", got.CLIOptions.Port().OrElse(0))
	}
	if optUserString(got.CLIOptions) != "first" {
		t.Fatalf("User=%q, want first", optUserString(got.CLIOptions))
	}
	wantKeys := []string{"/tmp/my key 1", "/tmp/my key 2", "/tmp/my key 3", "/tmp/my key 4"}
	if !slices.Equal(got.CLIOptions.IdentityFiles().RawItems(), wantKeys) {
		t.Fatalf("IdentityFiles=%v, want %v", got.CLIOptions.IdentityFiles().RawItems(), wantKeys)
	}
	if !slices.Equal(got.CLIOptions.Ciphers().Tokens(), []string{"aes256-gcm@openssh.com"}) {
		t.Fatalf("Ciphers=%v, want aes256-gcm@openssh.com", got.CLIOptions.Ciphers().Tokens())
	}
	if !slices.Equal(got.CLIOptions.MACs().Tokens(), []string{"hmac-sha2-256-etm@openssh.com"}) {
		t.Fatalf("MACs=%v, want hmac-sha2-256-etm@openssh.com", got.CLIOptions.MACs().Tokens())
	}
	if !got.CLIOptions.Control().Path().IsEnabled() || got.CLIOptions.Control().Path().String() != "/tmp/my sock" {
		t.Fatalf("ControlPath=%+v, want /tmp/my sock", got.CLIOptions.Control().Path())
	}
	if got.CLIOptions.AddressFamily().OrElse(option.AddressFamilyUnset) != option.AddressFamilyInet {
		t.Fatalf("AddressFamily=%v, want inet", got.CLIOptions.AddressFamily())
	}
	if !got.CLIOptions.StdinNull().OrElse(false) {
		t.Fatalf("StdinNull expected true")
	}
	assertTransportLocks(t, "precedence", got.CLIOptions)

	// -4/-6 last-wins, and -4 beats subsequent -o AddressFamily.
	for _, tc := range []struct {
		args []string
		want option.AddressFamily
	}{
		{[]string{"-4", "-6", "prod", "id"}, option.AddressFamilyInet6},
		{[]string{"-6", "-4", "prod", "id"}, option.AddressFamilyInet},
		{[]string{"-4", "-o", "AddressFamily=inet6", "prod", "id"}, option.AddressFamilyInet},
		{[]string{"-o", "AddressFamily=inet", "-o", "AddressFamily=inet6", "prod", "id"}, option.AddressFamilyInet},
	} {
		p, err := sshfmt.ParseSSHCompatArgs(tc.args)
		if err != nil || p.CLIOptions.AddressFamily().OrElse(option.AddressFamilyUnset) != tc.want {
			t.Fatalf("args=%v: got=%v want=%v err=%v", tc.args, p.CLIOptions.AddressFamily(), tc.want, err)
		}
	}

	// Single -J rule & First-Wins with subsequent -o ProxyJump.
	j1, err := sshfmt.ParseSSHCompatArgs([]string{"-J", "jump1,jump2", "-o", "ProxyJump=jump3", "prod", "id"})
	if err != nil {
		t.Fatalf("-J with later -o ProxyJump failed: %v", err)
	}
	jc, ok := j1.CLIOptions.Proxy().(*option.ProxyJumpChain)
	if !ok || jc.Hops().Len() != 2 {
		t.Fatalf("expected 2-hop ProxyJumpChain, got %#v", j1.CLIOptions.Proxy())
	}
	for _, dupJump := range [][]string{
		{"-J", "jump1", "-J", "jump2", "prod", "id"},
		{"-J", "none", "-J", "jump2", "prod", "id"},
		{"-o", "ProxyJump=jump1", "-J", "jump2", "prod", "id"},
		{"-o", "ProxyCommand=none", "-J", "jump2", "prod", "id"},
	} {
		_, err := sshfmt.ParseSSHCompatArgs(dupJump)
		assertUsageErrID(t, strings.Join(dupJump, " "), err, rooti18n.KeyCLISSHCompatDuplicateJump)
	}

	// -v, -q, and LogLevel first-wins interactions.
	for _, tc := range []struct {
		args      []string
		wantVerb  uint8
		wantQuiet bool
	}{
		{[]string{"-vvv", "prod", "id"}, 3, false},
		{[]string{"-vv", "-q", "prod", "id"}, 0, true},
		{[]string{"-q", "-v", "prod", "id"}, 1, false},
		{[]string{"-o", "LogLevel=DEBUG2", "prod", "id"}, 2, false},
		{[]string{"-o", "LogLevel=DEBUG2", "-o", "LogLevel=QUIET", "prod", "id"}, 2, false},
		{[]string{"-o", "LogLevel=QUIET", "-o", "LogLevel=DEBUG3", "prod", "id"}, 0, true},
		{[]string{"-o", "LogLevel=INFO", "-o", "LogLevel=DEBUG3", "prod", "id"}, 0, false},
		{[]string{"-o", "LogLevel=QUIET", "-v", "prod", "id"}, 1, false},
		{[]string{"-o", "LogLevel=DEBUG2", "-q", "prod", "id"}, 0, true},
		{[]string{"-v", "-o", "LogLevel=DEBUG3", "prod", "id"}, 1, false},
		{[]string{"-q", "-o", "LogLevel=DEBUG3", "prod", "id"}, 0, true},
	} {
		p, err := sshfmt.ParseSSHCompatArgs(tc.args)
		if err != nil || p.Diag.Verbosity != tc.wantVerb || p.Diag.Quiet != tc.wantQuiet {
			t.Fatalf("diag args=%v: got=(v=%d q=%v) want=(v=%d q=%v) err=%v",
				tc.args, p.Diag.Verbosity, p.Diag.Quiet, tc.wantVerb, tc.wantQuiet, err)
		}
	}
}

func TestParseSSHCompatArgs_FourGroupOptionClassifier(t *testing.T) {
	defer goleak.VerifyNone(t)

	assertCompatGroupAHonorOptions(t)
	assertCompatGroupBSafeLockOptions(t)
	assertCompatGroupCBenignOptions(t)
	assertCompatGroupDRejectAndMalformedOptions(t)
}

func assertCompatGroupAHonorOptions(t *testing.T) {
	t.Helper()
	honorSamples := [][2]string{
		{"HostName", "10.0.0.5"},
		{"Port", "2222"},
		{"User", "alice"},
		{"ProxyJump", "bastion"},
		{"AddressFamily", "inet"},
		{"ConnectTimeout", "15"},
		{"ServerAliveInterval", "30"},
		{"ServerAliveCountMax", "3"},
		{"TCPKeepAlive", "yes"},
		{"Ciphers", "aes256-gcm@openssh.com"},
		{"MACs", "hmac-sha2-256-etm@openssh.com"},
		{"KexAlgorithms", "curve25519-sha256"},
		{"HostKeyAlgorithms", "ssh-ed25519"},
		{"IdentityFile", `"/tmp/my key"`},
		{"CertificateFile", `"/tmp/my cert.pub"`},
		{"IdentityAgent", "none"},
		{"PubkeyAuthentication", "yes"},
		{"PasswordAuthentication", "no"},
		{"KbdInteractiveAuthentication", "no"},
		{"ChallengeResponseAuthentication", "no"},
		{"IdentitiesOnly", "yes"},
		{"PreferredAuthentications", "publickey"},
		{"BatchMode", "yes"},
		{"StrictHostKeyChecking", "accept-new"},
		{"UserKnownHostsFile", `"/tmp/my hosts" /dev/null`},
		{"GlobalKnownHostsFile", "none"},
		{"HashKnownHosts", "yes"},
		{"VerifyHostKeyDNS", "no"},
		{"SendEnv", "GIT_PROTOCOL LANG"},
		{"SetEnv", `FOO="a b" BAR=2`},
		{"ControlPath", "/tmp/ctrl.sock"},
		{"StdinNull", "yes"},
	}
	if len(honorSamples) != 32 {
		t.Fatalf("expected 32 Group A honor samples, got %d", len(honorSamples))
	}
	for _, kv := range honorSamples {
		if act := sshfmt.ClassifyCompatOption(kv[0]); act != sshfmt.CompatOptionHonor {
			t.Fatalf("ClassifyCompatOption(%q)=%v, want honor", kv[0], act)
		}
		if _, err := sshfmt.ParseSSHCompatArgs([]string{"-o", kv[0] + "=" + kv[1], "prod", "id"}); err != nil {
			t.Fatalf("Group A %s=%s failed: %v", kv[0], kv[1], err)
		}
	}
}

func assertCompatGroupBSafeLockOptions(t *testing.T) {
	t.Helper()
	safeLockCases := []struct {
		key    string
		okVals []string
		badVal string
	}{
		{"ForwardX11", []string{"no", "false", `"no"`, "'FALSE'"}, "yes"},
		{"ForwardX11Trusted", []string{"no", "false"}, "yes"},
		{"ForwardAgent", []string{"no", "false"}, "yes"},
		{"PermitLocalCommand", []string{"no", "false"}, "yes"},
		{"ClearAllForwardings", []string{"yes", "true", `"YES"`}, "no"},
		{"RemoteCommand", []string{"none", "NONE", `"none"`}, "bash"},
		{"RequestTTY", []string{"no", "false"}, "yes"},
		{"ControlMaster", []string{"no", "false"}, "auto"},
		{"ProxyCommand", []string{"none", `"none"`}, "nc %h %p"},
		{"Tunnel", []string{"no", "false"}, "point-to-point"},
		{"ForkAfterAuthentication", []string{"no", "false"}, "yes"},
		{"EscapeChar", []string{"none"}, "~"},
		{"GatewayPorts", []string{"no", "false"}, "yes"},
		{"SessionType", []string{"default"}, "none"},
	}
	if len(safeLockCases) != 14 {
		t.Fatalf("expected 14 Group B SafeLock keys, got %d", len(safeLockCases))
	}
	for _, tc := range safeLockCases {
		if act := sshfmt.ClassifyCompatOption(tc.key); act != sshfmt.CompatOptionSafeLock {
			t.Fatalf("ClassifyCompatOption(%q)=%v, want safe_lock", tc.key, act)
		}
		for _, okVal := range tc.okVals {
			if _, err := sshfmt.ParseSSHCompatArgs([]string{"-o", tc.key + "=" + okVal, "prod", "id"}); err != nil {
				t.Fatalf("SafeLock %s=%s should succeed: %v", tc.key, okVal, err)
			}
		}
		_, err := sshfmt.ParseSSHCompatArgs([]string{"-o", tc.key + "=" + tc.badVal, "prod", "id"})
		assertUsageErrID(t, "SafeLock "+tc.key+"="+tc.badVal, err, rooti18n.KeyCLISSHCompatOptionUnsafeValue)
		// Per-occurrence check: safe first occurrence MUST NOT shadow unsafe second occurrence!
		_, err2 := sshfmt.ParseSSHCompatArgs([]string{
			"-o", tc.key + "=" + tc.okVals[0],
			"-o", tc.key + "=" + tc.badVal,
			"prod", "id",
		})
		assertUsageErrID(t, "SafeLock shadow "+tc.key, err2, rooti18n.KeyCLISSHCompatOptionUnsafeValue)
	}
	if got, err := sshfmt.ParseSSHCompatArgs([]string{"-o", "SessionType=subsystem", "prod", "sftp"}); err != nil ||
		got.Mode != sshfmt.CompatSessionModeSubsystem || got.Subsystem != "sftp" {
		t.Fatalf("SessionType=subsystem failed: got=%+v err=%v", got, err)
	}
	_, err := sshfmt.ParseSSHCompatArgs([]string{"-T", "-o", "RequestTTY=yes", "prod", "id"})
	assertUsageErrID(t, "-T + RequestTTY=yes", err, rooti18n.KeyCLISSHCompatOptionUnsafeValue)
}

func assertCompatGroupCBenignOptions(t *testing.T) {
	t.Helper()
	benignCases := []struct {
		key     string
		okVals  []string
		badVals []string
		badID   domi18n.MessageID
	}{
		{"Protocol", []string{"2", `"2"`}, []string{"1", "2,1", "02"}, rooti18n.KeyCLISSHCompatOptionUnsafeValue},
		{"Compression", []string{"yes", "no", "true", "false"}, []string{"maybe", "1"}, rooti18n.KeyCLISSHCompatOptionInvalidValue},
		{"LogLevel", []string{"quiet", "fatal", "error", "info", "verbose", "debug", "debug1", "debug2", "debug3"}, []string{"trace", "debug4"}, rooti18n.KeyCLISSHCompatOptionInvalidValue},
		{"CheckHostIP", []string{"yes", "no", "true", "false"}, []string{"auto"}, rooti18n.KeyCLISSHCompatOptionInvalidValue},
		{"GSSAPIAuthentication", []string{"no", "false"}, []string{"yes", "true"}, rooti18n.KeyCLISSHCompatOptionUnsafeValue},
		{"VisualHostKey", []string{"no", "false"}, []string{"yes", "true"}, rooti18n.KeyCLISSHCompatOptionUnsafeValue},
		{"UpdateHostKeys", []string{"yes", "no", "ask", "true", "false"}, []string{"never"}, rooti18n.KeyCLISSHCompatOptionInvalidValue},
		{"ConnectionAttempts", []string{"1", "3", "100"}, []string{"0", "101", "01", "-1", "+1", "abc"}, rooti18n.KeyCLISSHCompatOptionInvalidValue},
		{"NumberOfPasswordPrompts", []string{"0", "1", "100"}, []string{"101", "00", "01", "-1", "+0"}, rooti18n.KeyCLISSHCompatOptionInvalidValue},
		{"ControlPersist", []string{"no", "false", "0"}, []string{"yes", "true", "10m", "1", "00"}, rooti18n.KeyCLISSHCompatOptionUnsafeValue},
		{"ProxyUseFdPass", []string{"no", "false"}, []string{"yes", "true"}, rooti18n.KeyCLISSHCompatOptionUnsafeValue},
	}
	if len(benignCases) != 11 {
		t.Fatalf("expected 11 Group C BenignNoOp keys, got %d", len(benignCases))
	}
	for _, tc := range benignCases {
		if act := sshfmt.ClassifyCompatOption(tc.key); act != sshfmt.CompatOptionBenignNoOp {
			t.Fatalf("ClassifyCompatOption(%q)=%v, want benign_noop", tc.key, act)
		}
		for _, okVal := range tc.okVals {
			if _, err := sshfmt.ParseSSHCompatArgs([]string{"-o", tc.key + "=" + okVal, "prod", "id"}); err != nil {
				t.Fatalf("BenignNoOp %s=%s should succeed: %v", tc.key, okVal, err)
			}
		}
		for _, badVal := range tc.badVals {
			_, err := sshfmt.ParseSSHCompatArgs([]string{"-o", tc.key + "=" + badVal, "prod", "id"})
			assertUsageErrID(t, "BenignNoOp "+tc.key+"="+badVal, err, tc.badID)
		}
	}
	_, err := sshfmt.ParseSSHCompatArgs([]string{"-o", "LogLevel=INFO", "-o", "LogLevel=BOGUS", "prod", "id"})
	assertUsageErrID(t, "2nd invalid LogLevel", err, rooti18n.KeyCLISSHCompatOptionInvalidValue)
}

func assertCompatGroupDRejectAndMalformedOptions(t *testing.T) {
	t.Helper()
	rejectKeys := []string{
		"LocalCommand", "LocalForward", "RemoteForward", "DynamicForward",
		"TunnelDevice", "KnownHostsCommand", "ForwardX11Timeout", "XAuthLocation",
		"PermitRemoteOpen", "StreamLocalBindUnlink", "StreamLocalBindMask",
		"Match", "Include", "CanonicalizeHostname", "CanonicalDomains",
		"PKCS11Provider", "SecurityKeyProvider",
		"ExitOnForwardFailure", "UnknownCustomOption",
	}
	for _, k := range rejectKeys {
		if act := sshfmt.ClassifyCompatOption(k); act != sshfmt.CompatOptionReject {
			t.Fatalf("ClassifyCompatOption(%q)=%v, want reject", k, act)
		}
		_, err := sshfmt.ParseSSHCompatArgs([]string{"-o", k + "=foo", "prod", "id"})
		assertUsageErrID(t, "Reject "+k, err, rooti18n.KeyCLISSHCompatOptionUnsupported)
	}
	if sshfmt.ClassifyCompatOption("") != sshfmt.CompatOptionInvalid ||
		sshfmt.ClassifyCompatOption("\u212aexAlgorithms") != sshfmt.CompatOptionInvalid ||
		sshfmt.ClassifyCompatOption("host_name") != sshfmt.CompatOptionInvalid {
		t.Fatalf("invalid option keys must return CompatOptionInvalid")
	}
	for _, badDir := range []string{
		"", "   ", "Port", "Port=", "Port = ", "#Port=22", "-Port=22",
		"Port\t22", "Port=22\n", "Port=22\x00", "Port=22\u202e", "\u212aexAlgorithms=curve25519-sha256",
	} {
		_, err := sshfmt.ParseSSHCompatArgs([]string{"-o", badDir, "prod", "id"})
		assertUsageErrID(t, "bad directive "+badDir, err, rooti18n.KeyCLISSHCompatOptionDirectiveInvalid)
	}
}

func TestParseSSHCompatArgs_All26RejectedShortFlags(t *testing.T) {
	defer goleak.VerifyNone(t)

	rejectedValFlags := []string{"-L", "-R", "-D", "-W", "-O", "-w", "-e", "-b", "-B", "-E", "-I", "-P", "-Q"}
	for _, fl := range rejectedValFlags {
		_, err := sshfmt.ParseSSHCompatArgs([]string{fl, "argval", "prod", "id"})
		assertUsageErrID(t, "rejected value "+fl, err, rooti18n.KeyCLISSHCompatUnsupportedFlag)
	}

	rejectedBoolFlags := []string{"-t", "-M", "-f", "-N", "-X", "-Y", "-A", "-V", "-g", "-K", "-y", "-1", "-2"}
	for _, fl := range rejectedBoolFlags {
		_, err := sshfmt.ParseSSHCompatArgs([]string{fl, "prod", "id"})
		assertUsageErrID(t, "rejected bool "+fl, err, rooti18n.KeyCLISSHCompatUnsupportedFlag)
	}

	// Clustered allowed + rejected short flags & unknown short flag.
	_, errClusterBool := sshfmt.ParseSSHCompatArgs([]string{"-xA", "prod", "id"})
	assertUsageErrID(t, "-xA", errClusterBool, rooti18n.KeyCLISSHCompatUnsupportedFlag)

	_, errClusterVal := sshfmt.ParseSSHCompatArgs([]string{"-xL8080:127.0.0.1:80", "prod", "id"})
	assertUsageErrID(t, "-xL...", errClusterVal, rooti18n.KeyCLISSHCompatUnsupportedFlag)

	_, errUnknown := sshfmt.ParseSSHCompatArgs([]string{"-z", "prod", "id"})
	assertUsageErrID(t, "-z", errUnknown, rooti18n.KeyCLIUnknownShortFlag)
}

func TestParseSSHCompatArgs_ModesAndCommandBoundaries(t *testing.T) {
	defer goleak.VerifyNone(t)

	// Valid -G cases.
	for _, args := range [][]string{
		{"-G", "prod"},
		{"-G", "--", "prod"},
		{"-G", "-o", "SessionType=default", "prod"},
	} {
		got, err := sshfmt.ParseSSHCompatArgs(args)
		if err != nil || got.Mode != sshfmt.CompatSessionModeDumpConfig || got.Command != "" || got.Subsystem != "" {
			t.Fatalf("-G(%v) failed: got=%+v err=%v", args, got, err)
		}
	}

	// -G conflicts.
	_, err := sshfmt.ParseSSHCompatArgs([]string{"-G", "-s", "prod"})
	assertUsageErrID(t, "-G -s", err, rooti18n.KeyCLISSHCompatDumpConflictSubsystem)
	_, err = sshfmt.ParseSSHCompatArgs([]string{"-G", "-o", "SessionType=subsystem", "prod"})
	assertUsageErrID(t, "-G SessionType=subsystem", err, rooti18n.KeyCLISSHCompatDumpConflictSubsystem)
	_, err = sshfmt.ParseSSHCompatArgs([]string{"-G", "prod", "uname"})
	assertUsageErrID(t, "-G with cmd", err, rooti18n.KeyCLISSHFlagConflictCmd)

	// Subsystem valid & override interactions.
	for _, args := range [][]string{
		{"-s", "prod", "sftp"},
		{"-o", "SessionType=default", "-s", "prod", "sftp"},
		{"-s", "-o", "SessionType=default", "prod", "sftp"},
		{"-o", "SessionType=subsystem", "-o", "SessionType=default", "prod", "sftp"},
	} {
		got, err := sshfmt.ParseSSHCompatArgs(args)
		if err != nil || got.Mode != sshfmt.CompatSessionModeSubsystem || got.Subsystem != "sftp" ||
			got.CLIOptions.SessionType().OrElse(option.SessionTypeUnset) != option.SessionTypeSubsystem {
			t.Fatalf("subsystem(%v) mismatch: got=%+v err=%v", args, got, err)
		}
	}
	// First-Match-Wins: SessionType=default before SessionType=subsystem stays default (Exec mode).
	gotDef, err := sshfmt.ParseSSHCompatArgs([]string{"-o", "SessionType=default", "-o", "SessionType=subsystem", "prod", "id"})
	if err != nil || gotDef.Mode != sshfmt.CompatSessionModeExec || gotDef.Command != "id" {
		t.Fatalf("SessionType first-wins expected Exec: got=%+v err=%v", gotDef, err)
	}

	// Subsystem rejections.
	for _, tc := range []struct {
		args   []string
		wantID domi18n.MessageID
	}{
		{[]string{"-s", "prod"}, rooti18n.KeyCLISSHCompatSubsystemArgCount},
		{[]string{"-s", "prod", "sftp", "extra"}, rooti18n.KeyCLISSHCompatSubsystemArgCount},
		{[]string{"-o", "SessionType=subsystem", "prod"}, rooti18n.KeyCLISSHCompatSubsystemArgCount},
		{[]string{"-s", "prod", ""}, rooti18n.KeyCLISSHCompatInvalidSubsystem},
		{[]string{"-s", "prod", "sf tp"}, rooti18n.KeyCLISSHCompatInvalidSubsystem},
		{[]string{"-s", "prod", "sftp\n"}, rooti18n.KeyCLISSHCompatInvalidSubsystem},
		{[]string{"-s", "prod", "sftp\x00"}, rooti18n.KeyCLISSHCompatInvalidSubsystem},
		{[]string{"-s", "prod", "sftp\u202e"}, rooti18n.KeyCLISSHCompatInvalidSubsystem},
	} {
		_, err := sshfmt.ParseSSHCompatArgs(tc.args)
		assertUsageErrID(t, strings.Join(tc.args, " "), err, tc.wantID)
	}

	// Exec rejections (no interactive shell fallback, empty/whitespace/NUL command, missing target).
	for _, tc := range []struct {
		args   []string
		wantID domi18n.MessageID
	}{
		{nil, rooti18n.KeyCLISSHMissingTarget},
		{[]string{"--"}, rooti18n.KeyCLISSHMissingTarget},
		{[]string{"prod"}, rooti18n.KeyCLISSHCompatMissingCommand},
		{[]string{"--", "prod"}, rooti18n.KeyCLISSHCompatMissingCommand},
		{[]string{"prod", ""}, rooti18n.KeyCLISSHCompatInvalidCommand},
		{[]string{"prod", "   "}, rooti18n.KeyCLISSHCompatInvalidCommand},
		{[]string{"prod", "echo\x00hi"}, rooti18n.KeyCLISSHCompatInvalidCommand},
		{[]string{"prod", "echo", "a\x00b"}, rooti18n.KeyCLISSHCompatInvalidCommand},
	} {
		_, err := sshfmt.ParseSSHCompatArgs(tc.args)
		assertUsageErrID(t, strings.Join(tc.args, " "), err, tc.wantID)
	}
}

func TestParseSSHCompatArgs_TargetsAndSSHURI(t *testing.T) {
	defer goleak.VerifyNone(t)

	// Valid plain targets.
	for _, target := range []string{
		"prod", "web_01", "alice@prod", "prod:2222", "alice@prod:2222",
		"10.0.0.1", "2001:db8::1", "alice@2001:db8::1",
		"[2001:db8::1]", "[2001:db8::1]:2222", "alice@[2001:db8::1]:2222",
	} {
		got, err := sshfmt.ParseSSHCompatArgs([]string{target, "id"})
		if err != nil || got.TargetSpec != target || got.Command != "id" {
			t.Fatalf("plain target %q failed: got=%+v err=%v", target, got, err)
		}
	}

	// Valid ssh:// URIs & CLI precedence over URI.
	u1, err := sshfmt.ParseSSHCompatArgs([]string{"ssh://alice@prod:2222", "id"})
	if err != nil || u1.TargetSpec != "prod" || optUserString(u1.CLIOptions) != "alice" || u1.CLIOptions.Port().OrElse(0) != 2222 {
		t.Fatalf("ssh://alice@prod:2222 mismatch: got=%+v err=%v", u1, err)
	}
	u2, err := sshfmt.ParseSSHCompatArgs([]string{"-l", "bob", "-p", "2200", "SSH://alice@prod:2222", "id"})
	if err != nil || u2.TargetSpec != "prod" || optUserString(u2.CLIOptions) != "bob" || u2.CLIOptions.Port().OrElse(0) != 2200 {
		t.Fatalf("CLI -l/-p must win over URI: got=%+v err=%v", u2, err)
	}
	u3, err := sshfmt.ParseSSHCompatArgs([]string{"-o", "User=carol", "-o", "Port=2201", "ssh://alice@prod:2222", "id"})
	if err != nil || u3.TargetSpec != "prod" || optUserString(u3.CLIOptions) != "carol" || u3.CLIOptions.Port().OrElse(0) != 2201 {
		t.Fatalf("CLI -o User/Port must win over URI: got=%+v err=%v", u3, err)
	}
	u4, err := sshfmt.ParseSSHCompatArgs([]string{"ssh://alice@[2001:db8::1]:2222", "id"})
	if err != nil || u4.TargetSpec != "2001:db8::1" || optUserString(u4.CLIOptions) != "alice" || u4.CLIOptions.Port().OrElse(0) != 2222 {
		t.Fatalf("IPv6 ssh:// URI mismatch: got=%+v err=%v", u4, err)
	}
	u5, err := sshfmt.ParseSSHCompatArgs([]string{"ssh://[2001:db8::1]", "id"})
	if err != nil || u5.TargetSpec != "2001:db8::1" || optUserString(u5.CLIOptions) != "" || u5.CLIOptions.Port().OrElse(0) != 0 {
		t.Fatalf("IPv6 ssh:// without port mismatch: got=%+v err=%v", u5, err)
	}

	// Leading '-' hostnames must fail closed (plain, user@, and ssh://).
	for _, args := range [][]string{
		{"--", "-badhost", "id"},
		{"--", "-badhost:2222", "id"},
		{"alice@-badhost", "id"},
		{"alice@-badhost:2222", "id"},
		{"ssh://-badhost", "id"},
		{"ssh://alice@-badhost:2222", "id"},
		{"-G", "--", "-badhost"},
	} {
		_, err := sshfmt.ParseSSHCompatArgs(args)
		assertUsageErrID(t, strings.Join(args, " "), err, rooti18n.KeyCLISSHCompatTargetLeadingDash)
	}

	// Invalid URIs (path, query, fragment, password, non-ssh scheme, unbracketed IPv6, bad port).
	for _, badURI := range []string{
		"http://prod",
		"ssh://",
		"ssh://alice:secret@prod",
		"ssh://alice@prod/repo.git",
		"ssh://prod?foo=bar",
		"ssh://prod#frag",
		"ssh://2001:db8::1",
		"ssh://[127.0.0.1]:22",
		"ssh://prod:0",
		"ssh://prod:70000",
		"ssh://prod:",
		"ssh://@prod",
		"ssh://a@b@prod",
	} {
		_, err := sshfmt.ParseSSHCompatArgs([]string{badURI, "id"})
		assertUsageErrID(t, badURI, err, rooti18n.KeyCLISSHCompatInvalidURI)
	}

	// Invalid plain targets (whitespace, control, BiDi, empty, bad syntax).
	for _, badTarget := range []string{
		"", "   ", " prod", "a b", "prod\x00", "prod\n", "prod\u202e",
		"@prod", "alice@", "a@b@c", "[127.0.0.1]:22", "prod:0", "prod:abc", "prod/sub",
	} {
		_, err := sshfmt.ParseSSHCompatArgs([]string{"--", badTarget, "id"})
		assertUsageErrID(t, "badTarget "+badTarget, err, rooti18n.KeyCLISSHCompatInvalidTarget)
	}
}

func assertFuzzCompatInvariants(t *testing.T, args []string, got sshfmt.SSHCompatArgs) {
	t.Helper()
	if got.Common.JSON {
		t.Fatalf("Common.JSON must never be true for args=%q", args)
	}
	if got.ShowHelp {
		return
	}
	if !got.Mode.IsValid() {
		t.Fatalf("Mode must be valid when !ShowHelp, got %v for args=%q", got.Mode, args)
	}
	if got.TargetSpec == "" || got.TargetSpec[0] == '-' {
		t.Fatalf("invalid TargetSpec %q for args=%q", got.TargetSpec, args)
	}
	assertTransportLocks(t, "fuzz", got.CLIOptions)
	switch got.Mode {
	case sshfmt.CompatSessionModeDumpConfig:
		if got.Command != "" || got.Subsystem != "" {
			t.Fatalf("DumpConfig must have empty Command/Subsystem: %+v", got)
		}
	case sshfmt.CompatSessionModeSubsystem:
		if got.Subsystem == "" || got.Command != "" {
			t.Fatalf("Subsystem mode invariant violated: %+v", got)
		}
	case sshfmt.CompatSessionModeExec:
		if strings.TrimSpace(got.Command) == "" || strings.IndexByte(got.Command, 0) >= 0 || got.Subsystem != "" {
			t.Fatalf("Exec mode invariant violated: %+v", got)
		}
	default:
		t.Fatalf("unexpected mode %v", got.Mode)
	}
}

func FuzzParseSSHCompatArgs(f *testing.F) {
	seeds := []string{
		"-l\x1falice\x1fprod\x1frsync\x1f--server\x1f--json",
		"-G\x1f-o\x1fSendEnv=GIT_PROTOCOL\x1f-p\x1f2222\x1falice@2001:db8::1",
		"-x\x1f-oPermitLocalCommand=no\x1f-s\x1f--\x1fprod\x1fsftp",
		"-oForwardX11 no\x1f-oPort 2222\x1f-s\x1f--\x1fhost1\x1fsftp",
		"-F\x1f/etc/ssh/ssh_config\x1fprod\x1fid",
		"-A\x1fprod\x1fid",
		"-h\x1fprod\x1fid",
		"--help\x1f--lang\x1fzh",
		"--json\x1fprod\x1fid",
		"ssh://alice@[2001:db8::1]:2222\x1fid",
		"--\x1f-badhost\x1fid",
		"-o\x1fForwardX11=no\x1f-o\x1fForwardX11=yes\x1fprod\x1fid",
	}
	for _, s := range seeds {
		f.Add(s)
	}

	f.Fuzz(func(t *testing.T, raw string) {
		var args []string
		if raw != "" {
			args = strings.Split(raw, "\x1f")
		}
		got, err := sshfmt.ParseSSHCompatArgs(args)
		if err != nil {
			if !errors.Is(err, clikit.ErrUsage) {
				t.Fatalf("expected ErrUsage on failure, got %v for args=%q", err, args)
			}
			return
		}
		assertFuzzCompatInvariants(t, args, got)
	})
}
