// Command xops 是 XOps v2 主可执行入口，按运行模式隔离装配宿主适配器并按 LIFO 逆序停机。
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/wentf9/xops-cli/core/engine"
	"github.com/wentf9/xops-cli/internal/cliflag"
	"github.com/wentf9/xops-cli/internal/entry/cli"
	"github.com/wentf9/xops-cli/internal/entry/cli/clispec"
	"github.com/wentf9/xops-cli/internal/host/sys"
	sysvaultagent "github.com/wentf9/xops-cli/internal/host/sys/vaultagent"
	"github.com/wentf9/xops-cli/internal/host/vault/helper"
	"github.com/wentf9/xops-cli/internal/i18n"
	"github.com/wentf9/xops-cli/internal/termstyle"
)

func main() {
	os.Exit(runProcess(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func runProcess(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	catchHangup := !isDaemonOrHelperSubEntry(args)
	return runWithProcessSignals(context.Background(), catchHangup, func(ctx context.Context, sigRouter *sigIntRouter) int {
		return runProcessWithSignals(ctx, sigRouter, args, stdin, stdout, stderr)
	})
}

func isDaemonOrHelperSubEntry(args []string) bool {
	if len(args) == 1 && args[0] == kdfHelperFlag {
		return true
	}
	if _, ok := sysvaultagent.ParseHandshakeArg(args); ok {
		return true
	}
	if _, ok := parseDetachedHandshakeArg(args); ok {
		return true
	}
	return isMuxDaemonDetachedHandshakeArg(args)
}

func isMuxDaemonDetachedHandshakeArg(args []string) bool {
	rest, ok := consumePrefixToSubcommand(clispec.RootPrefix(), args, true)
	if !ok || len(rest) < 2 || rest[0] != "mux" {
		return false
	}
	muxPrefixSpec := cliflag.CommandSpec{
		Name:              "mux-prefix",
		StopPolicy:        cliflag.StopAtFirstPositional,
		CommonFlags:       cliflag.CommonFlagsFull,
		StopOnUnknownFlag: true,
	}
	subRest, ok := consumePrefixToSubcommand(muxPrefixSpec, rest[1:], false)
	if !ok || len(subRest) < 2 || subRest[0] != "daemon" {
		return false
	}
	daemonSpec, ok := clispec.MuxSubcommand("daemon")
	if !ok {
		return false
	}
	return scanMuxDaemonDetachedHandshake(daemonSpec, subRest[1:])
}

func consumePrefixToSubcommand(spec cliflag.CommandSpec, args []string, allowDashPassThrough bool) ([]string, bool) {
	flags := cliflag.EffectiveFlags(spec)
	for i := 0; i < len(args); i++ {
		tok := args[i]
		if tok == "--" {
			if allowDashPassThrough {
				return args[i+1:], true
			}
			return nil, false
		}
		if tok == "-" || !strings.HasPrefix(tok, "-") {
			return args[i:], true
		}
		name, _, hasEq, isLong := cliflag.ParseLongFlagName(tok)
		if !isLong {
			return nil, false
		}
		def, ok := findLongFlagDef(flags, name)
		if !ok || def.ID == "help" {
			return nil, false
		}
		if def.Kind == cliflag.FlagValue && !hasEq {
			if i+1 >= len(args) {
				return nil, false
			}
			i++
		}
	}
	return nil, false
}

func scanMuxDaemonDetachedHandshake(spec cliflag.CommandSpec, args []string) bool {
	flags := cliflag.EffectiveFlags(spec)
	hasDetached := false
	positionals := 0
	for i := 0; i < len(args); i++ {
		tok := args[i]
		if tok == "--" {
			positionals += len(args) - (i + 1)
			break
		}
		if tok == "-" || !strings.HasPrefix(tok, "-") {
			positionals++
			continue
		}
		if strings.HasPrefix(tok, "--") {
			nextIdx, matched, ok := stepMuxDaemonLongFlag(flags, args, i)
			if !ok {
				return false
			}
			if matched {
				hasDetached = true
			}
			i = nextIdx
			continue
		}
		nextIdx, ok := advanceShortFlags(flags, args, i)
		if !ok {
			return false
		}
		i = nextIdx
	}
	return hasDetached && positionals <= 1
}

func stepMuxDaemonLongFlag(flags []cliflag.FlagDef, args []string, idx int) (nextIdx int, matchedDetached bool, ok bool) {
	name, inlineVal, hasEq, isLong := cliflag.ParseLongFlagName(args[idx])
	if !isLong {
		return idx, false, false
	}
	def, found := findLongFlagDef(flags, name)
	if !found || def.ID == "help" {
		return idx, false, false
	}
	val := inlineVal
	nextIdx = idx
	if def.Kind == cliflag.FlagValue && !hasEq {
		if idx+1 >= len(args) {
			return idx, false, false
		}
		nextIdx = idx + 1
		val = args[nextIdx]
	}
	if def.ID == "detached-handshake" {
		if strings.TrimSpace(val) == "" {
			return idx, false, false
		}
		return nextIdx, true, true
	}
	return nextIdx, false, true
}

func advanceShortFlags(flags []cliflag.FlagDef, args []string, idx int) (int, bool) {
	cluster := args[idx][1:]
	for pos := 0; pos < len(cluster); pos++ {
		def, ok := findShortFlagDef(flags, cluster[pos])
		if !ok || def.ID == "help" {
			return idx, false
		}
		if def.Kind == cliflag.FlagValue {
			if pos+1 < len(cluster) {
				return idx, true
			}
			if idx+1 >= len(args) {
				return idx, false
			}
			return idx + 1, true
		}
	}
	return idx, true
}

func findLongFlagDef(flags []cliflag.FlagDef, name string) (cliflag.FlagDef, bool) {
	for _, f := range flags {
		if f.Long == name {
			return f, true
		}
		for _, alias := range f.Aliases {
			if alias == name {
				return f, true
			}
		}
	}
	return cliflag.FlagDef{}, false
}

func findShortFlagDef(flags []cliflag.FlagDef, short byte) (cliflag.FlagDef, bool) {
	for _, f := range flags {
		for _, s := range f.Shorts {
			if s == short {
				return f, true
			}
		}
	}
	return cliflag.FlagDef{}, false
}

func runKDFHelperSubEntry(stdin io.Reader, stdout, stderr io.Writer) int {
	if err := helper.ServeArgon2idWorker(stdin, stdout); err != nil {
		if stderr != nil {
			_, _ = fmt.Fprintf(stderr, "xops: %v\n", err)
		}
		return 1
	}
	return 0
}

func runProcessWithContext(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	return runProcessWithSignals(ctx, nil, args, stdin, stdout, stderr)
}

func runProcessWithSignals(ctx context.Context, sigRouter *sigIntRouter, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 1 && args[0] == kdfHelperFlag {
		return runKDFHelperSubEntry(stdin, stdout, stderr)
	}
	catalog, err := i18n.LoadCatalog()
	if err != nil {
		if stderr != nil {
			_, _ = fmt.Fprintf(stderr, "xops: %v\n", err)
		}
		return 1
	}
	env := sys.NewHomeAwareEnv(sys.NewSystemEnv())
	defaultLocale := sys.DetectLocale(env)
	if sockPath, ok := sysvaultagent.ParseHandshakeArg(args); ok {
		return runVaultAgentSubEntry(ctx, sockPath, catalog, defaultLocale, stderr)
	}
	if sockPath, ok := parseDetachedHandshakeArg(args); ok {
		if err := runDetachedHandshakeSubEntry(ctx, sockPath, catalog, defaultLocale); err != nil {
			if stderr != nil {
				_, _ = fmt.Fprintf(stderr, "xops: %s\n", catalog.For(defaultLocale).RenderError(err))
			}
			return 1
		}
		return 0
	}
	hostColor, restoreColor := sys.PrepareConsoleColor(env, stdout, stderr)
	defer restoreColor()
	buildInfo := currentBuildInfo()
	spawnerMgr := newProcessSpawnerManager(env)
	defer spawnerMgr.Close()

	app, err := cli.NewApp(cli.AppConfig{
		BuildInfo:     buildInfo,
		Catalog:       catalog,
		DefaultLocale: defaultLocale,
		EngineFactory: func(callCtx context.Context, opts cli.EngineInitOptions) (cli.EngineHandle, error) {
			return wireEngineWithColor(callCtx, opts, stdin, stdout, stderr, catalog, defaultLocale, hostColor)
		},
		RunTUI: func(callCtx context.Context, req cli.TUIStartRequest) error {
			return runTUISubEntry(callCtx, req, catalog, defaultLocale, hostColor)
		},
		RunSFTPShell: func(callCtx context.Context, req cli.SFTPShellStartRequest) error {
			return runSFTPShellSubEntryWithColor(callCtx, sigRouter, req, catalog, defaultLocale, hostColor)
		},
		EditExecScript: func(callCtx context.Context, req cli.ExecEditRequest) ([]byte, error) {
			return editExecScriptHook(callCtx, sigRouter, env, req)
		},
		ReadExecPrompt: func(callCtx context.Context, req cli.ExecPromptRequest) (string, bool, error) {
			return readExecPromptHook(callCtx, sigRouter, req)
		},
		RunExecREPL: func(callCtx context.Context, req cli.ExecREPLRequest) error {
			return runExecREPLHook(callCtx, sigRouter, env, req)
		},
		RunLocalZModem: func(callCtx context.Context, req cli.LocalZModemRequest) (engine.ZModemTransferSummary, error) {
			return runLocalZModemSubEntry(callCtx, req, hostColor)
		},
		RunMCP: func(callCtx context.Context, req cli.MCPStartRequest) error {
			return runMCPSubEntry(callCtx, req, buildInfo, catalog, defaultLocale)
		},
		RunMuxDaemon: func(callCtx context.Context, req cli.MuxDaemonStartRequest) error {
			return runMuxDaemonSubEntry(callCtx, req, catalog, defaultLocale)
		},
		SpawnDetachedMux:  spawnerMgr.Spawn,
		ReadAuditLog:      readAuditLogHook,
		ReadOperatorFile:  readOperatorFileHook,
		WriteOperatorFile: writeOperatorFileHook,
		InitConfig: func(callCtx context.Context, req cli.ConfigInitRequest) (cli.ConfigInitResult, error) {
			return initConfigHook(callCtx, req, catalog, defaultLocale, hostColor)
		},
		RunUpgrade:     buildUpgradeHook(buildInfo, env),
		ResolveWorkDir: resolveWorkDir,
		ResolveHomeDir: newHomeDirResolver(env),
		StdinIsTTY:     func() bool { return sys.IsStreamTTY(stdin) },
		StdoutIsTTY:    func() bool { return hostColor.Stdout.IsTTY },
		StderrIsTTY:    func() bool { return hostColor.Stderr.IsTTY },
		HostColor:      hostColor,
		Stdin:          stdin,
		Stdout:         stdout,
		Stderr:         stderr,
	})
	if err != nil {
		if stderr != nil {
			prefix := termstyle.Policy{Host: hostColor}.StderrStyler().ErrorStrong("xops:")
			_, _ = fmt.Fprintf(stderr, "%s %s\n", prefix, catalog.For(defaultLocale).RenderError(err))
		}
		return 1
	}
	return app.Run(ctx, args)
}
