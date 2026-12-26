package cmdtransfer

import (
	"strconv"
	"strings"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/domain/option"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	domzmodem "github.com/wentf9/xops-cli/core/domain/zmodem"
	"github.com/wentf9/xops-cli/internal/cliflag"
	"github.com/wentf9/xops-cli/internal/entry/cli/clikit"
	"github.com/wentf9/xops-cli/internal/entry/cli/clispec"
	"github.com/wentf9/xops-cli/internal/entry/internal/termkit"
	"github.com/wentf9/xops-cli/internal/i18n"
)

type zmodemSendArgs struct {
	common          clikit.CommonFlags
	diag            clikit.DiagnosticFlags
	cliOpts         option.OptionLayer
	priv            clikit.PrivilegeFlags
	remember        clikit.RememberFlags
	target          string
	localFilesRaw   []string
	remoteDirRaw    string
	remoteCmd       string
	usePTY          bool
	term            string
	remoteOverwrite bool
	escapeCtrl      bool
	escapeCtrlSet   bool
	windowSize      algebraic.Option[uint32]
	blockSize       algebraic.Option[uint16]
	symlinkPolicy   pathalg.SymlinkPolicy
	timeout         algebraic.Option[algebraic.Duration]
	noProgress      bool
}

type zmodemRecvArgs struct {
	common          clikit.CommonFlags
	diag            clikit.DiagnosticFlags
	cliOpts         option.OptionLayer
	priv            clikit.PrivilegeFlags
	remember        clikit.RememberFlags
	target          string
	remoteFilesRaw  []string
	localDirRaw     string
	remoteDirRaw    string
	remoteCmd       string
	usePTY          bool
	term            string
	escapeCtrl      bool
	escapeCtrlSet   bool
	windowSize      algebraic.Option[uint32]
	blockSize       algebraic.Option[uint16]
	overwrite       algebraic.Option[domzmodem.OverwriteMode]
	confirmDownload bool
	maxBytes        algebraic.Option[uint64]
	maxFiles        algebraic.Option[uint32]
	timeout         algebraic.Option[algebraic.Duration]
	noProgress      bool
}

type zmodemRZArgs struct {
	common        clikit.CommonFlags
	localDirRaw   string
	overwrite     algebraic.Option[domzmodem.OverwriteMode]
	escapeCtrl    bool
	windowSize    algebraic.Option[uint32]
	blockSize     algebraic.Option[uint16]
	maxBytes      algebraic.Option[uint64]
	maxFiles      algebraic.Option[uint32]
	timeout       algebraic.Option[algebraic.Duration]
	disableRawTTY bool
	noProgress    bool
	quiet         bool
}

type zmodemSZArgs struct {
	common        clikit.CommonFlags
	localFilesRaw []string
	escapeCtrl    bool
	windowSize    algebraic.Option[uint32]
	blockSize     algebraic.Option[uint16]
	symlinkPolicy pathalg.SymlinkPolicy
	timeout       algebraic.Option[algebraic.Duration]
	disableRawTTY bool
	noProgress    bool
	quiet         bool
}

type rawZModemOverwriteFlags struct {
	force      bool
	forceLabel string
	noClobber  bool
	rename     bool
	resume     bool
}

type rawZModemConfirmFlags struct {
	noConfirmSet bool
	noConfirmVal bool
	confirmSet   bool
	confirmVal   bool
}

func zmodemSendSpec() cliflag.CommandSpec {
	spec, _ := clispec.Lookup("zmodem", "send")
	return spec
}

func zmodemRecvSpec() cliflag.CommandSpec {
	spec, _ := clispec.Lookup("zmodem", "recv")
	return spec
}

func parseZModemSendArgs(args []string) (zmodemSendArgs, error) {
	spec := zmodemSendSpec()
	parsed, err := cliflag.Parse(spec, args)
	if err != nil {
		return zmodemSendArgs{}, err
	}
	if parsed.ShowHelp {
		helpCommon, hErr := clikit.ResolveHelpCommon(spec, args, clikit.CommonFlags{})
		if hErr != nil {
			return zmodemSendArgs{}, hErr
		}
		return zmodemSendArgs{common: helpCommon}, nil
	}
	out := zmodemSendArgs{
		cliOpts:       option.UnsetOptionLayer(),
		symlinkPolicy: pathalg.SymlinkReject,
	}
	var rawPriv clikit.RawPrivilegeFlags
	for _, occ := range parsed.Occurrences {
		if err := applyZModemSendOccurrence(occ, &out, &rawPriv); err != nil {
			return zmodemSendArgs{}, err
		}
	}
	return finalizeZModemSendArgs(out, rawPriv, parsed.Positionals)
}

func applyZModemSendOccurrence(occ cliflag.Occurrence, out *zmodemSendArgs, rawPriv *clikit.RawPrivilegeFlags) error {
	if handled, err := clikit.ApplyCommonOccurrence(occ, &out.common); handled || err != nil {
		return err
	}
	if handled, err := clikit.ApplyCommonSSHOccurrence(occ, &out.cliOpts); handled || err != nil {
		return err
	}
	if clikit.ApplyDiagOccurrence(occ, &out.diag) {
		return nil
	}
	if handled, err := clikit.ApplyPrivilegeOccurrence(occ, rawPriv, false); handled || err != nil {
		return err
	}
	if clikit.ApplyRememberOccurrence(occ, &out.remember) {
		return nil
	}
	return applyZModemSendCustomOccurrence(occ, out)
}

func applyZModemSendCustomOccurrence(occ cliflag.Occurrence, out *zmodemSendArgs) (err error) {
	switch occ.ID {
	case "remote-dir":
		out.remoteDirRaw = occ.Value
	case "remote-cmd":
		out.remoteCmd = occ.Value
	case "pty":
		out.usePTY = occ.BoolVal
	case "term":
		out.term = occ.Value
	case "escape-ctrl":
		out.escapeCtrl = occ.BoolVal
		out.escapeCtrlSet = true
	case "force":
		out.remoteOverwrite = occ.BoolVal
	case "window":
		var w uint32
		if w, err = parseZModemWindowFlag(occ.Value); err == nil {
			out.windowSize = algebraic.Some(w)
		}
	case "block-size":
		var b uint16
		if b, err = parseZModemBlockSizeFlag(occ.Value); err == nil {
			out.blockSize = algebraic.Some(b)
		}
	case "symlink-policy":
		out.symlinkPolicy, err = parseZModemUploadSymlinkPolicy(occ.Value)
	case "timeout":
		var d algebraic.Duration
		if d, err = clikit.ParsePositiveDuration("--timeout", occ.Value); err == nil {
			out.timeout = algebraic.Some(d)
		}
	case "no-progress":
		out.noProgress = occ.BoolVal
	default:
		return i18n.EF(clikit.ErrUsage, i18n.KeyCLIUnknownLongFlag, i18n.BoundStr("flag", clikit.OccFlagLabel(occ)))
	}
	return err
}

func finalizeZModemSendArgs(out zmodemSendArgs, rawPriv clikit.RawPrivilegeFlags, pos []string) (zmodemSendArgs, error) {
	if len(pos) < 2 || strings.TrimSpace(pos[0]) == "" {
		return zmodemSendArgs{}, i18n.EF(clikit.ErrUsage, i18n.KeyCLIZModemNeedTargetAndFile, i18n.Str("cmd", "zmodem send"))
	}
	out.target = strings.TrimSpace(pos[0])
	out.localFilesRaw = make([]string, 0, len(pos)-1)
	for _, raw := range pos[1:] {
		if strings.TrimSpace(raw) == "" {
			return zmodemSendArgs{}, i18n.EF(
				clikit.ErrUsage,
				i18n.KeyCLIInvalidField,
				i18n.Msg("field", i18n.NewMessage(i18n.KeyCLIFieldLocalSourcePath)),
				i18n.BoundStr("value", raw),
			)
		}
		out.localFilesRaw = append(out.localFilesRaw, raw)
	}
	priv, err := clikit.FinalizePrivilegeFlags(rawPriv)
	if err != nil {
		return zmodemSendArgs{}, err
	}
	out.priv = priv
	rem, err := clikit.FinalizeRememberFlags(out.remember)
	if err != nil {
		return zmodemSendArgs{}, err
	}
	out.remember = rem
	if err := out.cliOpts.Validate(); err != nil {
		return zmodemSendArgs{}, i18n.WrapS(clikit.ErrUsage, err, i18n.KeyCLIInvalidOptionLayer)
	}
	return out, nil
}

func parseZModemRecvArgs(args []string) (zmodemRecvArgs, error) {
	spec := zmodemRecvSpec()
	parsed, err := cliflag.Parse(spec, args)
	if err != nil {
		return zmodemRecvArgs{}, err
	}
	if parsed.ShowHelp {
		helpCommon, hErr := clikit.ResolveHelpCommon(spec, args, clikit.CommonFlags{})
		if hErr != nil {
			return zmodemRecvArgs{}, hErr
		}
		return zmodemRecvArgs{common: helpCommon}, nil
	}
	out := zmodemRecvArgs{
		cliOpts: option.UnsetOptionLayer(),
	}
	var rawPriv clikit.RawPrivilegeFlags
	var rawOv rawZModemOverwriteFlags
	var rawConfirm rawZModemConfirmFlags
	for _, occ := range parsed.Occurrences {
		if err := applyZModemRecvOccurrence(occ, &out, &rawPriv, &rawOv, &rawConfirm); err != nil {
			return zmodemRecvArgs{}, err
		}
	}
	return finalizeZModemRecvArgs(out, rawPriv, rawOv, rawConfirm, parsed.Positionals)
}

func applyZModemRecvOccurrence(
	occ cliflag.Occurrence,
	out *zmodemRecvArgs,
	rawPriv *clikit.RawPrivilegeFlags,
	rawOv *rawZModemOverwriteFlags,
	rawConfirm *rawZModemConfirmFlags,
) error {
	if handled, err := clikit.ApplyCommonOccurrence(occ, &out.common); handled || err != nil {
		return err
	}
	if handled, err := clikit.ApplyCommonSSHOccurrence(occ, &out.cliOpts); handled || err != nil {
		return err
	}
	if clikit.ApplyDiagOccurrence(occ, &out.diag) {
		return nil
	}
	if handled, err := clikit.ApplyPrivilegeOccurrence(occ, rawPriv, false); handled || err != nil {
		return err
	}
	if clikit.ApplyRememberOccurrence(occ, &out.remember) {
		return nil
	}
	return applyZModemRecvCustomOccurrence(occ, out, rawOv, rawConfirm)
}

func applyZModemRecvCustomOccurrence(
	occ cliflag.Occurrence,
	out *zmodemRecvArgs,
	rawOv *rawZModemOverwriteFlags,
	rawConfirm *rawZModemConfirmFlags,
) (err error) {
	switch occ.ID {
	case "dir":
		out.localDirRaw = occ.Value
	case "remote-dir":
		out.remoteDirRaw = occ.Value
	case "remote-cmd":
		out.remoteCmd = occ.Value
	case "pty":
		out.usePTY = occ.BoolVal
	case "term":
		out.term = occ.Value
	case "escape-ctrl":
		out.escapeCtrl = occ.BoolVal
		out.escapeCtrlSet = true
	case "window":
		var w uint32
		if w, err = parseZModemWindowFlag(occ.Value); err == nil {
			out.windowSize = algebraic.Some(w)
		}
	case "block-size":
		var b uint16
		if b, err = parseZModemBlockSizeFlag(occ.Value); err == nil {
			out.blockSize = algebraic.Some(b)
		}
	case "force":
		rawOv.force = occ.BoolVal
		rawOv.forceLabel = clikit.OccFlagLabel(occ)
	case "no-clobber":
		rawOv.noClobber = occ.BoolVal
	case "rename":
		rawOv.rename = occ.BoolVal
	case "resume":
		rawOv.resume = occ.BoolVal
	case "no-confirm":
		rawConfirm.noConfirmSet = true
		rawConfirm.noConfirmVal = occ.BoolVal
	case "confirm":
		rawConfirm.confirmSet = true
		rawConfirm.confirmVal = occ.BoolVal
	case "max-bytes":
		var m uint64
		if m, err = parseZModemMaxBytesFlag(occ.Value); err == nil {
			out.maxBytes = algebraic.Some(m)
		}
	case "max-files":
		var mf uint32
		if mf, err = parseZModemMaxFilesFlag(occ.Value); err == nil {
			out.maxFiles = algebraic.Some(mf)
		}
	case "timeout":
		var d algebraic.Duration
		if d, err = clikit.ParsePositiveDuration("--timeout", occ.Value); err == nil {
			out.timeout = algebraic.Some(d)
		}
	case "no-progress":
		out.noProgress = occ.BoolVal
	default:
		return i18n.EF(clikit.ErrUsage, i18n.KeyCLIUnknownLongFlag, i18n.BoundStr("flag", clikit.OccFlagLabel(occ)))
	}
	return err
}

func finalizeZModemRecvArgs(
	out zmodemRecvArgs,
	rawPriv clikit.RawPrivilegeFlags,
	rawOv rawZModemOverwriteFlags,
	rawConfirm rawZModemConfirmFlags,
	pos []string,
) (zmodemRecvArgs, error) {
	ov, err := resolveZModemOverwriteFlag(rawOv, "--force")
	if err != nil {
		return zmodemRecvArgs{}, err
	}
	out.overwrite = ov
	confirm, err := resolveZModemConfirmFlag(rawConfirm)
	if err != nil {
		return zmodemRecvArgs{}, err
	}
	out.confirmDownload = confirm

	minPos := 2
	if strings.TrimSpace(out.remoteCmd) != "" {
		minPos = 1
	}
	if len(pos) < minPos || strings.TrimSpace(pos[0]) == "" {
		return zmodemRecvArgs{}, i18n.EF(clikit.ErrUsage, i18n.KeyCLIZModemNeedTargetAndFile, i18n.Str("cmd", "zmodem recv"))
	}
	out.target = strings.TrimSpace(pos[0])
	out.remoteFilesRaw = make([]string, 0, max(len(pos)-1, 0))
	for _, raw := range pos[1:] {
		if strings.TrimSpace(raw) == "" {
			return zmodemRecvArgs{}, i18n.EF(
				clikit.ErrUsage,
				i18n.KeyCLIInvalidField,
				i18n.Msg("field", i18n.NewMessage(i18n.KeyCLIFieldRemoteSourcePath)),
				i18n.BoundStr("value", raw),
			)
		}
		out.remoteFilesRaw = append(out.remoteFilesRaw, raw)
	}
	priv, err := clikit.FinalizePrivilegeFlags(rawPriv)
	if err != nil {
		return zmodemRecvArgs{}, err
	}
	out.priv = priv
	rem, err := clikit.FinalizeRememberFlags(out.remember)
	if err != nil {
		return zmodemRecvArgs{}, err
	}
	out.remember = rem
	if err := out.cliOpts.Validate(); err != nil {
		return zmodemRecvArgs{}, i18n.WrapS(clikit.ErrUsage, err, i18n.KeyCLIInvalidOptionLayer)
	}
	return out, nil
}

func parseZModemRZArgs(args []string) (zmodemRZArgs, error) {
	spec := clispec.RZ()
	parsed, err := cliflag.Parse(spec, args)
	if err != nil {
		return zmodemRZArgs{}, err
	}
	if parsed.ShowHelp {
		helpCommon, hErr := clikit.ResolveHelpCommon(spec, args, clikit.CommonFlags{})
		if hErr != nil {
			return zmodemRZArgs{}, hErr
		}
		return zmodemRZArgs{common: helpCommon}, nil
	}
	var out zmodemRZArgs
	var rawOv rawZModemOverwriteFlags
	for _, occ := range parsed.Occurrences {
		if err := applyZModemRZOccurrence(occ, &out, &rawOv); err != nil {
			return zmodemRZArgs{}, err
		}
	}
	ov, err := resolveZModemOverwriteFlag(rawOv, "--overwrite")
	if err != nil {
		return zmodemRZArgs{}, err
	}
	out.overwrite = ov
	if len(parsed.Positionals) > 0 {
		return zmodemRZArgs{}, i18n.EF(clikit.ErrUsage, i18n.KeyCLIUnexpectedArg, i18n.BoundStr("arg", parsed.Positionals[0]))
	}
	return out, nil
}

func applyZModemRZOccurrence(occ cliflag.Occurrence, out *zmodemRZArgs, rawOv *rawZModemOverwriteFlags) (err error) {
	if handled, cErr := clikit.ApplyCommonOccurrence(occ, &out.common); handled || cErr != nil {
		return cErr
	}
	switch occ.ID {
	case "dir":
		out.localDirRaw = occ.Value
	case "overwrite":
		rawOv.force = occ.BoolVal
		rawOv.forceLabel = clikit.OccFlagLabel(occ)
	case "no-clobber":
		rawOv.noClobber = occ.BoolVal
	case "rename":
		rawOv.rename = occ.BoolVal
	case "resume":
		rawOv.resume = occ.BoolVal
	case "binary":
		// ZMODEM is always 8-bit binary; accepted as a compatibility no-op.
	case "escape-ctrl":
		out.escapeCtrl = occ.BoolVal
	case "window":
		var w uint32
		if w, err = parseZModemWindowFlag(occ.Value); err == nil {
			out.windowSize = algebraic.Some(w)
		}
	case "block-size":
		var b uint16
		if b, err = parseZModemBlockSizeFlag(occ.Value); err == nil {
			out.blockSize = algebraic.Some(b)
		}
	case "max-bytes":
		var m uint64
		if m, err = parseZModemMaxBytesFlag(occ.Value); err == nil {
			out.maxBytes = algebraic.Some(m)
		}
	case "max-files":
		var mf uint32
		if mf, err = parseZModemMaxFilesFlag(occ.Value); err == nil {
			out.maxFiles = algebraic.Some(mf)
		}
	case "timeout":
		var d algebraic.Duration
		if d, err = clikit.ParsePositiveDuration("--timeout", occ.Value); err == nil {
			out.timeout = algebraic.Some(d)
		}
	case "no-raw-tty":
		out.disableRawTTY = occ.BoolVal
	case "no-progress":
		out.noProgress = occ.BoolVal
	case "quiet":
		out.quiet = occ.BoolVal
	default:
		return i18n.EF(clikit.ErrUsage, i18n.KeyCLIUnknownLongFlag, i18n.BoundStr("flag", clikit.OccFlagLabel(occ)))
	}
	return err
}

func parseZModemSZArgs(args []string, cmdLabel string) (zmodemSZArgs, error) {
	spec := clispec.SZ()
	parsed, err := cliflag.Parse(spec, args)
	if err != nil {
		return zmodemSZArgs{}, err
	}
	if parsed.ShowHelp {
		helpCommon, hErr := clikit.ResolveHelpCommon(spec, args, clikit.CommonFlags{})
		if hErr != nil {
			return zmodemSZArgs{}, hErr
		}
		return zmodemSZArgs{common: helpCommon}, nil
	}
	out := zmodemSZArgs{
		symlinkPolicy: pathalg.SymlinkReject,
	}
	for _, occ := range parsed.Occurrences {
		if err := applyZModemSZOccurrence(occ, &out); err != nil {
			return zmodemSZArgs{}, err
		}
	}
	if len(parsed.Positionals) == 0 {
		return zmodemSZArgs{}, i18n.EF(clikit.ErrUsage, i18n.KeyCLIZModemNeedFile, i18n.Str("cmd", cmdLabel))
	}
	out.localFilesRaw = make([]string, 0, len(parsed.Positionals))
	for _, raw := range parsed.Positionals {
		if strings.TrimSpace(raw) == "" {
			return zmodemSZArgs{}, i18n.EF(
				clikit.ErrUsage,
				i18n.KeyCLIInvalidField,
				i18n.Msg("field", i18n.NewMessage(i18n.KeyCLIFieldLocalSourcePath)),
				i18n.BoundStr("value", raw),
			)
		}
		out.localFilesRaw = append(out.localFilesRaw, raw)
	}
	return out, nil
}

func applyZModemSZOccurrence(occ cliflag.Occurrence, out *zmodemSZArgs) (err error) {
	if handled, cErr := clikit.ApplyCommonOccurrence(occ, &out.common); handled || cErr != nil {
		return cErr
	}
	switch occ.ID {
	case "binary":
		// ZMODEM is always 8-bit binary; accepted as a compatibility no-op.
	case "escape-ctrl":
		out.escapeCtrl = occ.BoolVal
	case "window":
		var w uint32
		if w, err = parseZModemWindowFlag(occ.Value); err == nil {
			out.windowSize = algebraic.Some(w)
		}
	case "block-size":
		var b uint16
		if b, err = parseZModemBlockSizeFlag(occ.Value); err == nil {
			out.blockSize = algebraic.Some(b)
		}
	case "symlink-policy":
		out.symlinkPolicy, err = parseZModemUploadSymlinkPolicy(occ.Value)
	case "timeout":
		var d algebraic.Duration
		if d, err = clikit.ParsePositiveDuration("--timeout", occ.Value); err == nil {
			out.timeout = algebraic.Some(d)
		}
	case "no-raw-tty":
		out.disableRawTTY = occ.BoolVal
	case "no-progress":
		out.noProgress = occ.BoolVal
	case "quiet":
		out.quiet = occ.BoolVal
	default:
		return i18n.EF(clikit.ErrUsage, i18n.KeyCLIUnknownLongFlag, i18n.BoundStr("flag", clikit.OccFlagLabel(occ)))
	}
	return err
}

func resolveZModemOverwriteFlag(raw rawZModemOverwriteFlags, defaultForceLabel string) (algebraic.Option[domzmodem.OverwriteMode], error) {
	type choice struct {
		label string
		mode  domzmodem.OverwriteMode
	}
	forceLabel := raw.forceLabel
	if forceLabel == "" {
		forceLabel = defaultForceLabel
	}
	var active []choice
	if raw.force {
		active = append(active, choice{label: forceLabel, mode: domzmodem.OverwriteForce})
	}
	if raw.noClobber {
		active = append(active, choice{label: "--no-clobber", mode: domzmodem.OverwriteNoClobber})
	}
	if raw.rename {
		active = append(active, choice{label: "--rename", mode: domzmodem.OverwriteRename})
	}
	if raw.resume {
		active = append(active, choice{label: "--resume", mode: domzmodem.OverwriteResume})
	}
	if len(active) > 1 {
		return algebraic.None[domzmodem.OverwriteMode](), i18n.EF(
			clikit.ErrUsage,
			i18n.KeyCLIMutuallyExclusiveFlags,
			i18n.Str("flag_a", active[0].label),
			i18n.Str("flag_b", active[1].label),
		)
	}
	if len(active) == 1 {
		return algebraic.Some(active[0].mode), nil
	}
	return algebraic.None[domzmodem.OverwriteMode](), nil
}

func resolveZModemConfirmFlag(raw rawZModemConfirmFlags) (bool, error) {
	if raw.confirmSet && raw.confirmVal && raw.noConfirmSet && raw.noConfirmVal {
		return false, i18n.EF(
			clikit.ErrUsage,
			i18n.KeyCLIMutuallyExclusiveFlags,
			i18n.Str("flag_a", "--confirm"),
			i18n.Str("flag_b", "--no-confirm"),
		)
	}
	if raw.confirmSet {
		return raw.confirmVal, nil
	}
	if raw.noConfirmSet {
		return !raw.noConfirmVal, nil
	}
	return false, nil
}

func parseZModemUploadSymlinkPolicy(raw string) (pathalg.SymlinkPolicy, error) {
	p, err := parseTransferSymlinkPolicyFlag(raw)
	if err != nil {
		return pathalg.SymlinkReject, err
	}
	if !p.AllowsOperatorRead() {
		return pathalg.SymlinkReject, i18n.EF(clikit.ErrUsage, i18n.KeyCLIZModemUploadSymlinkPolicy)
	}
	return p, nil
}

func parseZModemByteSizeFlag(flagName, raw string) (uint64, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, i18n.EF(clikit.ErrUsage, i18n.KeyCLIZModemInvalidByteSize, i18n.Str("flag", flagName), i18n.BoundStr("value", raw))
	}
	if v, err := strconv.ParseUint(trimmed, 10, 64); err == nil {
		return v, nil
	}
	if n, ok := termkit.ParseByteSize(trimmed); ok && n >= 0 {
		return uint64(n), nil
	}
	return 0, i18n.EF(clikit.ErrUsage, i18n.KeyCLIZModemInvalidByteSize, i18n.Str("flag", flagName), i18n.BoundStr("value", raw))
}

func parseZModemWindowFlag(raw string) (uint32, error) {
	v, err := parseZModemByteSizeFlag("--window", raw)
	if err != nil {
		return 0, err
	}
	if v != 0 && (v < uint64(domzmodem.MinWindowSize) || v > uint64(domzmodem.MaxWindowSize)) {
		return 0, i18n.EF(
			clikit.ErrUsage,
			i18n.KeyCLIZModemRangeFlag,
			i18n.Str("flag", "--window"),
			i18n.BoundStr("value", raw),
			i18n.Str("min", strconv.FormatUint(uint64(domzmodem.MinWindowSize), 10)),
			i18n.Str("max", strconv.FormatUint(uint64(domzmodem.MaxWindowSize), 10)),
		)
	}
	return uint32(v), nil
}

func parseZModemBlockSizeFlag(raw string) (uint16, error) {
	v, err := parseZModemByteSizeFlag("--block-size", raw)
	if err != nil {
		return 0, err
	}
	if v != 0 && (v < uint64(domzmodem.MinBlockSize) || v > uint64(domzmodem.MaxBlockSize)) {
		return 0, i18n.EF(
			clikit.ErrUsage,
			i18n.KeyCLIZModemRangeFlag,
			i18n.Str("flag", "--block-size"),
			i18n.BoundStr("value", raw),
			i18n.Str("min", strconv.FormatUint(uint64(domzmodem.MinBlockSize), 10)),
			i18n.Str("max", strconv.FormatUint(uint64(domzmodem.MaxBlockSize), 10)),
		)
	}
	return uint16(v), nil
}

func parseZModemMaxBytesFlag(raw string) (uint64, error) {
	v, err := parseZModemByteSizeFlag("--max-bytes", raw)
	if err != nil {
		return 0, err
	}
	if v == 0 || v > domzmodem.MaxAllowedFileSize {
		return 0, i18n.EF(
			clikit.ErrUsage,
			i18n.KeyCLIZModemRangeFlag,
			i18n.Str("flag", "--max-bytes"),
			i18n.BoundStr("value", raw),
			i18n.Str("min", "1"),
			i18n.Str("max", strconv.FormatUint(domzmodem.MaxAllowedFileSize, 10)),
		)
	}
	return v, nil
}

func parseZModemMaxFilesFlag(raw string) (uint32, error) {
	v, err := clikit.ParsePositiveInt("--max-files", raw)
	if err != nil {
		return 0, err
	}
	if uint64(v) > uint64(domzmodem.MaxAllowedFiles) {
		return 0, i18n.EF(
			clikit.ErrUsage,
			i18n.KeyCLIZModemRangeFlag,
			i18n.Str("flag", "--max-files"),
			i18n.BoundStr("value", raw),
			i18n.Str("min", "1"),
			i18n.Str("max", strconv.FormatUint(uint64(domzmodem.MaxAllowedFiles), 10)),
		)
	}
	return uint32(v), nil
}
