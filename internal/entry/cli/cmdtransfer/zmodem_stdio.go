package cmdtransfer

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	domzmodem "github.com/wentf9/xops-cli/core/domain/zmodem"
	"github.com/wentf9/xops-cli/core/engine"
	"github.com/wentf9/xops-cli/internal/entry/cli/clikit"
	"github.com/wentf9/xops-cli/internal/entry/cli/clispec"
	"github.com/wentf9/xops-cli/internal/entry/cli/cmdtransfer/internal/xferfmt"
	"github.com/wentf9/xops-cli/internal/entry/internal/termkit"
	"github.com/wentf9/xops-cli/internal/i18n"
	"github.com/wentf9/xops-cli/internal/termstyle"
)

// RunRZ executes standalone local stdio ZMODEM receive (xops rz) without loading config.yaml.
func RunRZ(ctx context.Context, rt *clikit.Runtime, args []string) int {
	return runRZWithLabel(ctx, rt.WithCommandPath("rz"), args, "rz")
}

// RunSZ executes standalone local stdio ZMODEM send (xops sz) without loading config.yaml.
func RunSZ(ctx context.Context, rt *clikit.Runtime, args []string) int {
	return runSZWithLabel(ctx, rt.WithCommandPath("sz"), args, "sz")
}

func runRZWithLabel(ctx context.Context, rt *clikit.Runtime, args []string, cmdLabel string) int {
	parsed, err := parseZModemRZArgs(args)
	if err != nil {
		return rt.Fail(clikit.ExitUsage, rt.EffectiveJSONForSpec(clispec.RZ(), args), err)
	}
	rt = rt.WithCommon(parsed.common)
	if parsed.common.ShowHelp {
		_, _ = io.WriteString(rt.Stdout, RZHelpText(rt.Loc()))
		return clikit.ExitOK
	}
	if rt.EffectiveJSONFromCommon(parsed.common) {
		return rt.Fail(clikit.ExitUsage, true, i18n.EF(clikit.ErrUsage, i18n.KeyCLIZModemStdioNoJSON, i18n.Str("cmd", cmdLabel)))
	}
	localDir, err := resolveStdioDownloadDir(rt, parsed.localDirRaw)
	if err != nil {
		return rt.Fail(clikit.ExitUsage, false, err)
	}
	cfg, err := buildStdioRZConfig(parsed)
	if err != nil {
		return rt.Fail(clikit.ExitUsage, false, err)
	}
	if rt.Hooks.RunLocalZModem == nil {
		return rt.Fail(clikit.ExitGeneral, false, i18n.EF(clikit.ErrNotConfigured, i18n.KeyCLIHookNotConfigured, i18n.Str("hook", "RunLocalZModem")))
	}

	runCtx, cancel := withOptionalTimeout(ctx, parsed.timeout)
	defer cancel()

	sum, runErr := rt.Hooks.RunLocalZModem(runCtx, clikit.LocalZModemRequest{
		Direction:     domzmodem.DirectionReceive,
		DownloadDir:   algebraic.Some(localDir),
		Config:        cfg,
		DisableRawTTY: parsed.disableRawTTY,
		NoProgress:    parsed.noProgress || parsed.quiet,
		Quiet:         parsed.quiet,
		Locale:        rt.EffectiveLocale(),
		ColorMode:     rt.EffectiveColorMode(),
		Stdin:         rt.Stdin,
		Stdout:        rt.Stdout,
		Stderr:        rt.Stderr,
	})
	if runErr != nil {
		return failStdioZModemErr(rt, true, runErr)
	}
	if !parsed.quiet && rt.Stderr != nil {
		renderStdioRZSummary(rt, localDir, sum)
	}
	return clikit.ExitOK
}

func runSZWithLabel(ctx context.Context, rt *clikit.Runtime, args []string, cmdLabel string) int {
	parsed, err := parseZModemSZArgs(args, cmdLabel)
	if err != nil {
		return rt.Fail(clikit.ExitUsage, rt.EffectiveJSONForSpec(clispec.SZ(), args), err)
	}
	rt = rt.WithCommon(parsed.common)
	if parsed.common.ShowHelp {
		_, _ = io.WriteString(rt.Stdout, SZHelpText(rt.Loc()))
		return clikit.ExitOK
	}
	if rt.EffectiveJSONFromCommon(parsed.common) {
		return rt.Fail(clikit.ExitUsage, true, i18n.EF(clikit.ErrUsage, i18n.KeyCLIZModemStdioNoJSON, i18n.Str("cmd", cmdLabel)))
	}
	localFiles, err := resolveZModemLocalUploadPaths(rt, parsed.localFilesRaw)
	if err != nil {
		return rt.Fail(clikit.ExitUsage, false, err)
	}
	cfg, err := buildStdioSZConfig(parsed)
	if err != nil {
		return rt.Fail(clikit.ExitUsage, false, err)
	}
	if rt.Hooks.RunLocalZModem == nil {
		return rt.Fail(clikit.ExitGeneral, false, i18n.EF(clikit.ErrNotConfigured, i18n.KeyCLIHookNotConfigured, i18n.Str("hook", "RunLocalZModem")))
	}

	runCtx, cancel := withOptionalTimeout(ctx, parsed.timeout)
	defer cancel()

	sum, runErr := rt.Hooks.RunLocalZModem(runCtx, clikit.LocalZModemRequest{
		Direction:     domzmodem.DirectionSend,
		LocalFiles:    localFiles,
		SymlinkPolicy: parsed.symlinkPolicy,
		Config:        cfg,
		DisableRawTTY: parsed.disableRawTTY,
		NoProgress:    parsed.noProgress || parsed.quiet,
		Quiet:         parsed.quiet,
		SendRZPrefix:  true,
		Locale:        rt.EffectiveLocale(),
		ColorMode:     rt.EffectiveColorMode(),
		Stdin:         rt.Stdin,
		Stdout:        rt.Stdout,
		Stderr:        rt.Stderr,
	})
	if runErr != nil {
		return failStdioZModemErr(rt, false, runErr)
	}
	if !parsed.quiet && rt.Stderr != nil {
		renderStdioSZSummary(rt, sum)
	}
	return clikit.ExitOK
}

func resolveStdioDownloadDir(rt *clikit.Runtime, raw string) (pathalg.LocalDir, error) {
	explicit, err := resolveOptionalLocalDownloadDir(rt, raw)
	if err != nil {
		return algebraic.Zero[pathalg.LocalDir](), err
	}
	if d, ok := explicit.Get(); ok && d.IsValid() {
		return d, nil
	}
	return resolveWorkDirOrDot(rt)
}

func buildStdioRZConfig(parsed zmodemRZArgs) (domzmodem.Config, error) {
	spec := domzmodem.DefaultConfigSpec()
	spec.ConfirmDownload = false
	spec.Overwrite = domzmodem.OverwriteNoClobber
	if ov, ok := parsed.overwrite.Get(); ok {
		spec.Overwrite = ov
	}
	spec.EscapeCtrlChars = parsed.escapeCtrl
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

func buildStdioSZConfig(parsed zmodemSZArgs) (domzmodem.Config, error) {
	spec := domzmodem.DefaultConfigSpec()
	spec.ConfirmDownload = false
	spec.EscapeCtrlChars = parsed.escapeCtrl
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

func renderStdioRZSummary(rt *clikit.Runtime, dir pathalg.LocalDir, sum engine.ZModemTransferSummary) {
	loc := rt.Loc()
	st := rt.StderrStyle(false)
	line := loc.T(
		i18n.KeyCLIZModemStdioReceived,
		i18n.Int("files", sum.FilesSucceeded),
		i18n.Str("bytes", termkit.FormatIECUint64(sum.BytesTransferred)),
		i18n.BoundStr("dir", xferfmt.SanitizeParam(st, dir.String())),
	)
	_, _ = fmt.Fprintln(rt.Stderr, xferfmt.StyleArrowSplit(line, st, termstyle.RoleSuccess, termstyle.RoleAccent))
	writeZModemSkipSummary(rt.Stderr, loc, st, sum.FilesSkipped)
}

func renderStdioSZSummary(rt *clikit.Runtime, sum engine.ZModemTransferSummary) {
	loc := rt.Loc()
	st := rt.StderrStyle(false)
	line := loc.T(
		i18n.KeyCLIZModemStdioSent,
		i18n.Int("files", sum.FilesSucceeded),
		i18n.Str("bytes", termkit.FormatIECUint64(sum.BytesTransferred)),
	)
	_, _ = fmt.Fprintln(rt.Stderr, st.Success(line))
	writeZModemSkipSummary(rt.Stderr, loc, st, sum.FilesSkipped)
}

func failStdioZModemErr(rt *clikit.Runtime, isDownload bool, err error) int {
	code := clikit.ExitGeneral
	if errors.Is(err, clikit.ErrUsage) {
		code = clikit.ExitUsage
	}
	return failZModemErrWithTrace(rt, code, false, isDownload, clikit.OperationTrace{}, err)
}
