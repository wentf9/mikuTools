package cmdtransfer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	"github.com/wentf9/xops-cli/core/domain/security"
	domzmodem "github.com/wentf9/xops-cli/core/domain/zmodem"
	"github.com/wentf9/xops-cli/core/engine"
	"github.com/wentf9/xops-cli/core/events"
	"github.com/wentf9/xops-cli/internal/cliflag"
	"github.com/wentf9/xops-cli/internal/entry/cli/clikit"
	"github.com/wentf9/xops-cli/internal/entry/cli/clispec"
	"github.com/wentf9/xops-cli/internal/entry/cli/cmdtransfer/internal/xferfmt"
	"github.com/wentf9/xops-cli/internal/entry/internal/termkit"
	"github.com/wentf9/xops-cli/internal/entry/internal/xferpolicy"
	"github.com/wentf9/xops-cli/internal/i18n"
	"github.com/wentf9/xops-cli/internal/termstyle"
)

type zmodemTransferClient interface {
	EffectiveZModemConfig(override algebraic.Option[domzmodem.SessionOverride]) (domzmodem.Config, error)
	SendRemote(ctx context.Context, req engine.ZModemSendRemoteRequest) (engine.ZModemTransferSummary, error)
	RecvRemote(ctx context.Context, req engine.ZModemRecvRemoteRequest) (engine.ZModemTransferSummary, error)
}

var _ zmodemTransferClient = (*engine.ZModemFacade)(nil)

type zmodemRemoteTransferView struct {
	OK               bool                              `json:"ok"`
	OperationID      security.OperationID              `json:"operation_id,omitzero"`
	TraceID          security.TraceID                  `json:"trace_id,omitzero"`
	Direction        domzmodem.Direction               `json:"direction"`
	Target           string                            `json:"target"`
	RemoteDir        string                            `json:"remote_dir,omitzero"`
	LocalDir         string                            `json:"local_dir,omitzero"`
	FilesSucceeded   int                               `json:"files_succeeded"`
	FilesSkipped     int                               `json:"files_skipped,omitzero"`
	FilesFailed      int                               `json:"files_failed,omitzero"`
	BytesTransferred uint64                            `json:"bytes_transferred"`
	Duration         algebraic.Duration                `json:"duration"`
	Files            []engine.ZModemFileTransferResult `json:"files"`
	RemoteStderr     string                            `json:"remote_stderr,omitzero"`
}

func RunZModem(ctx context.Context, rt *clikit.Runtime, args []string) int {
	rt = rt.WithCommandPath("zmodem")
	d := rt.PrepareSubcommand("zmodem", args, func(loc *i18n.Localizer) string {
		return zmodemHelpForArgs(loc, args)
	})
	if d.Handled {
		return d.ExitCode
	}
	rt = d.RT
	switch d.Sub {
	case "send", "upload":
		return runZModemSend(ctx, rt.WithCommandPath("zmodem send"), d.Rest)
	case "recv", "download":
		return runZModemRecv(ctx, rt.WithCommandPath("zmodem recv"), d.Rest)
	case "rz":
		return runRZWithLabel(ctx, rt.WithCommandPath("zmodem rz"), d.Rest, "zmodem rz")
	case "sz":
		return runSZWithLabel(ctx, rt.WithCommandPath("zmodem sz"), d.Rest, "zmodem sz")
	default:
		return rt.Fail(
			clikit.ExitUsage,
			rt.EffectiveJSONForSpec(clispec.ZModem(), args),
			i18n.EF(clikit.ErrUsage, i18n.KeyCLIUnknownSubcommand, i18n.Str("cmd", "zmodem"), i18n.BoundStr("sub", d.Sub)),
		)
	}
}

func zmodemHelpForArgs(loc *i18n.Localizer, args []string) string {
	spec := clispec.ZModem()
	sawHelp := false
	for i := 0; i < len(args); i++ {
		tok := args[i]
		if tok == "--" {
			break
		}
		if strings.HasPrefix(tok, "-") && tok != "-" {
			if tok == "--lang" || tok == "--policy" || tok == "--color" || tok == "--dns-server" {
				i++
			}
			continue
		}
		if !sawHelp {
			if tok != "help" {
				return ZModemHelpText(loc)
			}
			sawHelp = true
			continue
		}
		if matched, ok := cliflag.FindSubcommand(spec, tok); ok && matched.Name != "help" {
			return ZModemSubcommandHelpText(loc, matched.Name)
		}
		return ZModemHelpText(loc)
	}
	return ZModemHelpText(loc)
}

func runZModemSend(ctx context.Context, rt *clikit.Runtime, args []string) int {
	parsed, err := parseZModemSendArgs(args)
	if err != nil {
		return rt.Fail(clikit.ExitUsage, rt.EffectiveJSONForSpec(zmodemSendSpec(), args), err)
	}
	rt = rt.WithCommon(parsed.common)
	if parsed.common.ShowHelp {
		_, _ = io.WriteString(rt.Stdout, ZModemSubcommandHelpText(rt.Loc(), "send"))
		return clikit.ExitOK
	}
	jsonOut := rt.EffectiveJSONFromCommon(parsed.common)

	localFiles, err := resolveZModemLocalUploadPaths(rt, parsed.localFilesRaw)
	if err != nil {
		return rt.Fail(clikit.ExitUsage, jsonOut, err)
	}
	remoteDir, err := parseOptionalRemoteDir(parsed.remoteDirRaw)
	if err != nil {
		return rt.Fail(clikit.ExitUsage, jsonOut, err)
	}

	runCtx, cancel := withOptionalTimeout(ctx, parsed.timeout)
	defer cancel()

	initOpts := rt.EffectiveInitOptionsFromCommon(parsed.common)
	return rt.WithEngineDiagnostic(runCtx, initOpts, parsed.diag, clikit.ExitSSHError, jsonOut, func(scopedRT *clikit.Runtime, clients clikit.EngineClients) int {
		client, cErr := clikit.RequireCap[zmodemTransferClient](clients.ZModem, "ZModemClient")
		if cErr != nil {
			return scopedRT.Fail(clikit.ExitGeneral, jsonOut, cErr)
		}
		baseCfg, cfgErr := client.EffectiveZModemConfig(algebraic.None[domzmodem.SessionOverride]())
		if cfgErr != nil {
			return scopedRT.Fail(clikit.ExitSSHError, jsonOut, cfgErr)
		}
		effCfg, cfgErr := buildRemoteSendConfig(baseCfg, parsed)
		if cfgErr != nil {
			return scopedRT.Fail(clikit.ExitUsage, jsonOut, cfgErr)
		}
		remCall := clikit.RememberCallOptionsForRuntime(scopedRT, parsed.remember)
		req := engine.ZModemSendRemoteRequest{
			RemoteCall: engine.RemoteCall{
				TargetInput: engine.TargetInput{
					TargetSpec:      parsed.target,
					CLIOptions:      parsed.cliOpts,
					AllowDNSResolve: true,
					AllowAdHocRules: true,
				},
				CallOptions: remCall.CallOptions(),
			},
			Privilege:       clikit.ToZModemPrivilegeOptions(parsed.priv),
			LocalFiles:      localFiles,
			SymlinkPolicy:   parsed.symlinkPolicy,
			RemoteDir:       remoteDir,
			RemoteCmd:       strings.TrimSpace(parsed.remoteCmd),
			RemoteOverwrite: parsed.remoteOverwrite,
			UsePTY:          parsed.usePTY,
			Term:            strings.TrimSpace(parsed.term),
			Config:          algebraic.Some(effCfg),
		}
		label := parsed.target
		if d, ok := remoteDir.Get(); ok {
			label += ":" + d.String()
		}
		renderer := newTransferProgressRenderer(scopedRT, parsed.diag.Quiet, parsed.noProgress, jsonOut, label)
		var sum engine.ZModemTransferSummary
		trace, runErr := runWithTransferProgress(runCtx, clients.Streams, renderer, jsonOut, func(opCtx context.Context, stream *events.OperationStream) error {
			req.OperationStream = stream
			var sErr error
			sum, sErr = client.SendRemote(opCtx, req)
			return sErr
		})
		if runErr != nil {
			return failZModemErrWithTrace(scopedRT, clikit.ExitSSHError, jsonOut, false, trace, runErr)
		}
		return renderZModemSendResult(scopedRT, jsonOut, parsed.target, remoteDir, trace, sum)
	})
}

func runZModemRecv(ctx context.Context, rt *clikit.Runtime, args []string) int {
	parsed, err := parseZModemRecvArgs(args)
	if err != nil {
		return rt.Fail(clikit.ExitUsage, rt.EffectiveJSONForSpec(zmodemRecvSpec(), args), err)
	}
	rt = rt.WithCommon(parsed.common)
	if parsed.common.ShowHelp {
		_, _ = io.WriteString(rt.Stdout, ZModemSubcommandHelpText(rt.Loc(), "recv"))
		return clikit.ExitOK
	}
	jsonOut := rt.EffectiveJSONFromCommon(parsed.common)

	remoteFiles, err := parseZModemRemotePaths(parsed.remoteFilesRaw)
	if err != nil {
		return rt.Fail(clikit.ExitUsage, jsonOut, err)
	}
	remoteDir, err := parseOptionalRemoteDir(parsed.remoteDirRaw)
	if err != nil {
		return rt.Fail(clikit.ExitUsage, jsonOut, err)
	}
	explicitLocalDir, err := resolveOptionalLocalDownloadDir(rt, parsed.localDirRaw)
	if err != nil {
		return rt.Fail(clikit.ExitUsage, jsonOut, err)
	}

	runCtx, cancel := withOptionalTimeout(ctx, parsed.timeout)
	defer cancel()

	initOpts := rt.EffectiveInitOptionsFromCommon(parsed.common)
	return rt.WithEngineDiagnostic(runCtx, initOpts, parsed.diag, clikit.ExitSSHError, jsonOut, func(scopedRT *clikit.Runtime, clients clikit.EngineClients) int {
		client, cErr := clikit.RequireCap[zmodemTransferClient](clients.ZModem, "ZModemClient")
		if cErr != nil {
			return scopedRT.Fail(clikit.ExitGeneral, jsonOut, cErr)
		}
		baseCfg, cfgErr := client.EffectiveZModemConfig(algebraic.None[domzmodem.SessionOverride]())
		if cfgErr != nil {
			return scopedRT.Fail(clikit.ExitSSHError, jsonOut, cfgErr)
		}
		localDir, dirErr := resolveEffectiveRecvLocalDir(scopedRT, explicitLocalDir, baseCfg.DownloadDir())
		if dirErr != nil {
			return scopedRT.Fail(clikit.ExitUsage, jsonOut, dirErr)
		}
		nonInteractive := jsonOut || parsed.cliOpts.BatchMode().OrElse(false) || !scopedRT.IsStdinTTY()
		effCfg, cfgErr := buildRemoteRecvConfig(baseCfg, parsed, nonInteractive)
		if cfgErr != nil {
			return scopedRT.Fail(clikit.ExitUsage, jsonOut, cfgErr)
		}
		remCall := clikit.RememberCallOptionsForRuntime(scopedRT, parsed.remember)
		req := engine.ZModemRecvRemoteRequest{
			RemoteCall: engine.RemoteCall{
				TargetInput: engine.TargetInput{
					TargetSpec:      parsed.target,
					CLIOptions:      parsed.cliOpts,
					AllowDNSResolve: true,
					AllowAdHocRules: true,
				},
				CallOptions: remCall.CallOptions(),
			},
			Privilege:   clikit.ToZModemPrivilegeOptions(parsed.priv),
			RemoteFiles: remoteFiles,
			RemoteDir:   remoteDir,
			RemoteCmd:   strings.TrimSpace(parsed.remoteCmd),
			LocalDir:    algebraic.Some(localDir),
			UsePTY:      parsed.usePTY,
			Term:        strings.TrimSpace(parsed.term),
			Config:      algebraic.Some(effCfg),
		}
		label := parsed.target
		if len(remoteFiles) > 0 {
			label += ":" + remoteFiles[0].String()
		}
		renderer := newTransferProgressRenderer(scopedRT, parsed.diag.Quiet, parsed.noProgress, jsonOut, label)
		var sum engine.ZModemTransferSummary
		trace, runErr := runWithTransferProgress(runCtx, clients.Streams, renderer, jsonOut, func(opCtx context.Context, stream *events.OperationStream) error {
			req.OperationStream = stream
			var rErr error
			sum, rErr = client.RecvRemote(opCtx, req)
			return rErr
		})
		if runErr != nil {
			return failZModemErrWithTrace(scopedRT, clikit.ExitSSHError, jsonOut, true, trace, runErr)
		}
		return renderZModemRecvResult(scopedRT, jsonOut, parsed.target, remoteDir, localDir, trace, sum)
	})
}

func buildRemoteSendConfig(base domzmodem.Config, parsed zmodemSendArgs) (domzmodem.Config, error) {
	if !base.IsValid() {
		base = domzmodem.DefaultConfig()
	}
	spec := base.Spec()
	if parsed.escapeCtrlSet {
		spec.EscapeCtrlChars = parsed.escapeCtrl
	}
	if w, ok := parsed.windowSize.Get(); ok {
		spec.WindowSize = w
	}
	if b, ok := parsed.blockSize.Get(); ok {
		spec.BlockSize = b
	}
	cfg, err := domzmodem.NewConfig(spec)
	if err != nil {
		return domzmodem.DisabledConfig(), i18n.WrapS(clikit.ErrUsage, err, i18n.KeyCLIInvalidConfig)
	}
	return cfg, nil
}

func buildRemoteRecvConfig(base domzmodem.Config, parsed zmodemRecvArgs, nonInteractive bool) (domzmodem.Config, error) {
	if !base.IsValid() {
		base = domzmodem.DefaultConfig()
	}
	spec := base.Spec()
	spec.ConfirmDownload = parsed.confirmDownload
	if ov, ok := parsed.overwrite.Get(); ok {
		spec.Overwrite = ov
	} else if nonInteractive && spec.Overwrite == domzmodem.OverwriteAsk {
		spec.Overwrite = domzmodem.OverwriteNoClobber
	}
	if parsed.escapeCtrlSet {
		spec.EscapeCtrlChars = parsed.escapeCtrl
	}
	if w, ok := parsed.windowSize.Get(); ok {
		spec.WindowSize = w
	}
	if b, ok := parsed.blockSize.Get(); ok {
		spec.BlockSize = b
	}
	if m, ok := parsed.maxBytes.Get(); ok {
		spec.MaxFileSize = m
	}
	if mf, ok := parsed.maxFiles.Get(); ok {
		spec.MaxFiles = mf
	}
	cfg, err := domzmodem.NewConfig(spec)
	if err != nil {
		return domzmodem.DisabledConfig(), i18n.WrapS(clikit.ErrUsage, err, i18n.KeyCLIInvalidConfig)
	}
	return cfg, nil
}

func renderZModemSendResult(
	rt *clikit.Runtime,
	jsonOut bool,
	target string,
	remoteDir algebraic.Option[pathalg.RemotePath],
	trace clikit.OperationTrace,
	sum engine.ZModemTransferSummary,
) int {
	remoteDirStr := ""
	if d, ok := remoteDir.Get(); ok {
		remoteDirStr = d.String()
	}
	view := zmodemRemoteTransferView{
		OK:               true,
		OperationID:      trace.OperationID,
		TraceID:          trace.TraceID,
		Direction:        domzmodem.DirectionSend,
		Target:           target,
		RemoteDir:        remoteDirStr,
		FilesSucceeded:   sum.FilesSucceeded,
		FilesSkipped:     sum.FilesSkipped,
		FilesFailed:      sum.FilesFailed,
		BytesTransferred: sum.BytesTransferred,
		Duration:         sum.Duration,
		Files:            nonNilZModemFiles(sum.Files),
		RemoteStderr:     sum.RemoteStderr,
	}
	loc := rt.Loc()
	return rt.WriteResult(jsonOut, view, func(w io.Writer) {
		st := rt.StdoutStyle(false)
		var line string
		if remoteDirStr != "" {
			line = loc.T(
				i18n.KeyCLIZModemUploadedDir,
				i18n.Int("files", sum.FilesSucceeded),
				i18n.Str("bytes", termkit.FormatIECUint64(sum.BytesTransferred)),
				i18n.BoundStr("target", xferfmt.PaintParam(st, termstyle.RoleAccent, target)),
				i18n.BoundStr("dir", xferfmt.SanitizeParam(st, remoteDirStr)),
			)
		} else {
			line = loc.T(
				i18n.KeyCLIZModemUploaded,
				i18n.Int("files", sum.FilesSucceeded),
				i18n.Str("bytes", termkit.FormatIECUint64(sum.BytesTransferred)),
				i18n.BoundStr("target", xferfmt.PaintParam(st, termstyle.RoleAccent, target)),
			)
		}
		_, _ = fmt.Fprintln(w, xferfmt.StyleBeforeArrow(line, st, termstyle.RoleSuccess))
		writeZModemSkipSummary(w, loc, st, sum.FilesSkipped)
	})
}

func renderZModemRecvResult(
	rt *clikit.Runtime,
	jsonOut bool,
	target string,
	remoteDir algebraic.Option[pathalg.RemotePath],
	localDir pathalg.LocalDir,
	trace clikit.OperationTrace,
	sum engine.ZModemTransferSummary,
) int {
	remoteDirStr := ""
	if d, ok := remoteDir.Get(); ok {
		remoteDirStr = d.String()
	}
	view := zmodemRemoteTransferView{
		OK:               true,
		OperationID:      trace.OperationID,
		TraceID:          trace.TraceID,
		Direction:        domzmodem.DirectionReceive,
		Target:           target,
		RemoteDir:        remoteDirStr,
		LocalDir:         localDir.String(),
		FilesSucceeded:   sum.FilesSucceeded,
		FilesSkipped:     sum.FilesSkipped,
		FilesFailed:      sum.FilesFailed,
		BytesTransferred: sum.BytesTransferred,
		Duration:         sum.Duration,
		Files:            nonNilZModemFiles(sum.Files),
		RemoteStderr:     sum.RemoteStderr,
	}
	loc := rt.Loc()
	return rt.WriteResult(jsonOut, view, func(w io.Writer) {
		st := rt.StdoutStyle(false)
		line := loc.T(
			i18n.KeyCLIZModemDownloaded,
			i18n.Int("files", sum.FilesSucceeded),
			i18n.Str("bytes", termkit.FormatIECUint64(sum.BytesTransferred)),
			i18n.BoundStr("dir", xferfmt.SanitizeParam(st, localDir.String())),
		)
		_, _ = fmt.Fprintln(w, xferfmt.StyleArrowSplit(line, st, termstyle.RoleSuccess, termstyle.RoleAccent))
		writeZModemSkipSummary(w, loc, st, sum.FilesSkipped)
	})
}

func writeZModemSkipSummary(w io.Writer, loc *i18n.Localizer, st termstyle.Styler, skipped int) {
	if skipped > 0 {
		_, _ = fmt.Fprintln(w, st.Warn(loc.T(i18n.KeyCLIZModemFilesSkipped, i18n.Int("count", skipped))))
	}
}

func failZModemErrWithTrace(rt *clikit.Runtime, code int, jsonOut, isDownload bool, trace clikit.OperationTrace, err error) int {
	exitCode := rt.FailWithTrace(code, jsonOut, trace, err)
	if jsonOut || rt == nil || rt.Stderr == nil {
		return exitCode
	}
	errSt := rt.StderrStyle(false)
	loc := rt.Loc()
	if errors.Is(err, engine.ErrSymlinkRejected) && !isDownload {
		_, _ = fmt.Fprintln(rt.Stderr, errSt.Hint(loc.T(i18n.KeyCLIHintZModemSymlinkUpload)))
	}
	if errors.Is(err, engine.ErrAlreadyExists) {
		_, _ = fmt.Fprintln(rt.Stderr, errSt.Hint(loc.T(i18n.KeyCLIHintZModemOverwrite)))
	}
	if errors.Is(err, domzmodem.ErrUnsupportedDirectTTY) {
		_, _ = fmt.Fprintln(rt.Stderr, errSt.Hint(loc.T(i18n.KeyCLIHintZModemDirectTTY)))
	}
	return exitCode
}

func resolveZModemLocalUploadPaths(rt *clikit.Runtime, rawPaths []string) ([]pathalg.LocalSourcePath, error) {
	wd, err := resolveWorkDirOrDot(rt)
	if err != nil {
		return nil, err
	}
	flavor := engine.HostLocalPathFlavor()
	out := make([]pathalg.LocalSourcePath, 0, len(rawPaths))
	for _, raw := range rawPaths {
		p, pErr := xferpolicy.ResolveLocalUploadPathFor(wd, raw, flavor, clikit.ErrUsage)
		if pErr != nil {
			return nil, i18n.WrapS(
				clikit.ErrUsage,
				pErr,
				i18n.KeyCLIInvalidField,
				i18n.Msg("field", i18n.NewMessage(i18n.KeyCLIFieldLocalSourcePath)),
				i18n.BoundStr("value", raw),
			)
		}
		out = append(out, p)
	}
	return out, nil
}

func parseZModemRemotePaths(rawPaths []string) ([]pathalg.RemotePath, error) {
	out := make([]pathalg.RemotePath, 0, len(rawPaths))
	for _, raw := range rawPaths {
		rp, err := pathalg.ParseRemotePath(raw)
		if err != nil {
			return nil, i18n.WrapS(
				clikit.ErrUsage,
				err,
				i18n.KeyCLIInvalidField,
				i18n.Msg("field", i18n.NewMessage(i18n.KeyCLIFieldRemoteSourcePath)),
				i18n.BoundStr("value", raw),
			)
		}
		out = append(out, rp)
	}
	return out, nil
}

func parseOptionalRemoteDir(raw string) (algebraic.Option[pathalg.RemotePath], error) {
	if strings.TrimSpace(raw) == "" {
		return algebraic.None[pathalg.RemotePath](), nil
	}
	rp, err := pathalg.ParseRemotePath(raw)
	if err != nil {
		return algebraic.None[pathalg.RemotePath](), i18n.WrapS(
			clikit.ErrUsage,
			err,
			i18n.KeyCLIInvalidField,
			i18n.Msg("field", i18n.NewMessage(i18n.KeyCLIZModemFieldRemoteDir)),
			i18n.BoundStr("value", raw),
		)
	}
	return algebraic.Some(rp), nil
}

func resolveOptionalLocalDownloadDir(rt *clikit.Runtime, raw string) (algebraic.Option[pathalg.LocalDir], error) {
	if strings.TrimSpace(raw) == "" {
		return algebraic.None[pathalg.LocalDir](), nil
	}
	wd, err := resolveWorkDirOrDot(rt)
	if err != nil {
		return algebraic.None[pathalg.LocalDir](), err
	}
	dir, err := xferpolicy.ResolveLocalDirFor(wd, raw, engine.HostLocalPathFlavor(), clikit.ErrUsage)
	if err != nil {
		return algebraic.None[pathalg.LocalDir](), i18n.WrapS(
			clikit.ErrUsage,
			err,
			i18n.KeyCLIInvalidField,
			i18n.Msg("field", i18n.NewMessage(i18n.KeyCLIZModemFieldLocalDir)),
			i18n.BoundStr("value", raw),
		)
	}
	return algebraic.Some(dir), nil
}

func resolveEffectiveRecvLocalDir(
	rt *clikit.Runtime,
	explicit algebraic.Option[pathalg.LocalDir],
	cfgDefault algebraic.Option[pathalg.LocalDir],
) (pathalg.LocalDir, error) {
	if d, ok := explicit.Get(); ok && d.IsValid() {
		return d, nil
	}
	if d, ok := cfgDefault.Get(); ok && d.IsValid() {
		return d, nil
	}
	return resolveWorkDirOrDot(rt)
}

func withOptionalTimeout(ctx context.Context, timeout algebraic.Option[algebraic.Duration]) (context.Context, context.CancelFunc) {
	if d, ok := timeout.Get(); ok && d.IsPositive() {
		return context.WithTimeout(ctx, d.Std())
	}
	return ctx, func() {}
}

func nonNilZModemFiles(files []engine.ZModemFileTransferResult) []engine.ZModemFileTransferResult {
	if files == nil {
		return []engine.ZModemFileTransferResult{}
	}
	return files
}
