package cmdssh

import (
	"context"
	"io"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/domain/execution"
	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/domain/inventory"
	"github.com/wentf9/xops-cli/core/engine"
	"github.com/wentf9/xops-cli/internal/entry/cli/clikit"
	"github.com/wentf9/xops-cli/internal/entry/cli/cmdssh/internal/sshfmt"
	"github.com/wentf9/xops-cli/internal/entry/internal/sshlaunch"
	"github.com/wentf9/xops-cli/internal/i18n"
)

// RunSSHCompat executes `xops ssh-compat` as an OpenSSH-compatible non-interactive
// raw transport adapter for external tools such as rsync, git, sshfs, and scp/sftp wrappers.
func RunSSHCompat(ctx context.Context, rt *clikit.Runtime, args []string) int {
	if rt == nil {
		return clikit.ExitSSHError
	}
	parsed, err := sshfmt.ParseSSHCompatArgs(args)
	if err != nil {
		return rt.Fail(clikit.ExitSSHError, false, err)
	}
	rt = rt.WithCommon(parsed.Common)
	if parsed.ShowHelp {
		if rt.Stdout != nil {
			_, _ = io.WriteString(rt.Stdout, SSHCompatHelpText(rt.Loc()))
		}
		return clikit.ExitOK
	}
	if rt.PreScannedJSON.OrElse(false) || rt.Global.JSON || parsed.Common.JSON {
		return rt.Fail(clikit.ExitSSHError, false, i18n.EF(clikit.ErrUsage, i18n.KeyCLISSHCompatNoJSON))
	}
	rt.SuppressLegacyHint = true
	initOpts := rt.EffectiveInitOptionsFromCommon(parsed.Common)
	initOpts.Quiet = parsed.Diag.Quiet
	initOpts.JSONOut = false
	initOpts.DisableAutoRemember = true
	initOpts.ForceTTYBlocked = parsed.Mode == sshfmt.CompatSessionModeDumpConfig || parsed.CLIOptions.BatchMode().OrElse(false)
	return rt.WithDiagnosticSink(ctx, parsed.Diag, clikit.ExitSSHError, false, func(scopedRT *clikit.Runtime, sink engine.DiagnosticSink) int {
		runOpts := initOpts
		if sink != nil {
			runOpts.DiagnosticSink = sink
		}
		return scopedRT.WithEngineExactFailCode(ctx, runOpts, clikit.ExitSSHError, func(clients clikit.EngineClients) int {
			switch parsed.Mode {
			case sshfmt.CompatSessionModeDumpConfig:
				return runSSHCompatDumpConfig(ctx, scopedRT, clients, parsed)
			case sshfmt.CompatSessionModeExec, sshfmt.CompatSessionModeSubsystem:
				return runSSHCompatSession(ctx, scopedRT, clients, parsed)
			default:
				return scopedRT.Fail(clikit.ExitSSHError, false, i18n.EF(clikit.ErrUsage, i18n.KeyCLISSHCompatMissingCommand))
			}
		})
	})
}

func runSSHCompatDumpConfig(
	ctx context.Context,
	rt *clikit.Runtime,
	clients clikit.EngineClients,
	parsed sshfmt.SSHCompatArgs,
) int {
	resolver, err := clikit.RequireCap[targetResolverClient](clients.Session, "TargetResolverClient")
	if err != nil {
		return rt.Fail(clikit.ExitSSHError, false, err)
	}
	resolved, err := resolver.ResolveTarget(ctx, engine.ResolveTargetRequest{
		Target:          parsed.TargetSpec,
		CLIOptions:      parsed.CLIOptions,
		AllowDNSResolve: false,
		AllowAdHocRules: true,
	})
	if err != nil {
		return rt.Fail(clikit.ExitSSHError, false, err)
	}
	if !resolved.IsValid() {
		return rt.Fail(clikit.ExitSSHError, false, domi18n.EF(engine.ErrInvalidRequest, domi18n.KeyCommonFieldValueInvalid, domi18n.Str("field", "resolved_target")))
	}
	return sshfmt.RenderSSHConfigDump(rt, resolved, false)
}

func runSSHCompatSession(
	ctx context.Context,
	rt *clikit.Runtime,
	clients clikit.EngineClients,
	parsed sshfmt.SSHCompatArgs,
) int {
	rawProfile, err := execution.NewLaunchProfile(execution.LaunchProfileSpec{
		Dialect:     algebraic.Some(execution.DialectRaw),
		Interpreter: execution.InterpreterServer,
		Login:       execution.LoginModeInherit,
	})
	if err != nil {
		return rt.Fail(clikit.ExitSSHError, false, err)
	}
	stdin := rt.Stdin
	if parsed.CLIOptions.StdinNull().OrElse(false) {
		stdin = nil
	}
	var cmdArgs []string
	var subsystem string
	switch parsed.Mode {
	case sshfmt.CompatSessionModeExec:
		cmdArgs = []string{parsed.Command}
	case sshfmt.CompatSessionModeSubsystem:
		subsystem = parsed.Subsystem
	default:
		return rt.Fail(clikit.ExitSSHError, false, i18n.EF(clikit.ErrUsage, i18n.KeyCLISSHCompatMissingCommand))
	}
	outcome, runErr := sshlaunch.RunExplicitSession(ctx, clients.SSHLaunchTarget(), sshlaunch.ExplicitSessionInput{
		RemoteCall: engine.RemoteCall{
			TargetInput: engine.TargetInput{
				TargetSpec:      parsed.TargetSpec,
				CLIOptions:      parsed.CLIOptions,
				AllowDNSResolve: true,
				AllowAdHocRules: true,
			},
			CallOptions: engine.CallOptions{
				RememberMode: algebraic.Some(inventory.RememberNever),
			},
		},
		Subsystem:         subsystem,
		CommandArgs:       cmdArgs,
		Stdin:             stdin,
		Stdout:            rt.Stdout,
		Stderr:            rt.Stderr,
		RequestTTY:        engine.RequestTTYNo,
		UnboundedOutput:   true,
		ExecutionOverride: algebraic.Some(rawProfile),
		Localizer:         rt.Loc(),
	})
	code, diag, _ := clikit.MapOutcomeToExitLocalized(rt.Loc(), outcome, runErr)
	if diag != "" {
		rt.WriteErr(diag)
	}
	rt.WriteErrorHints(runErr)
	return code
}
