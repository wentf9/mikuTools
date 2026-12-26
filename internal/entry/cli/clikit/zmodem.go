package clikit

import (
	"errors"
	"strings"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	domzmodem "github.com/wentf9/xops-cli/core/domain/zmodem"
	"github.com/wentf9/xops-cli/core/engine"
	"github.com/wentf9/xops-cli/internal/cliflag"
	"github.com/wentf9/xops-cli/internal/entry/internal/xferpolicy"
	"github.com/wentf9/xops-cli/internal/i18n"
)

const (
	zmodemPickerAllowedValues    = "auto|native|tui|prompt"
	zmodemOverwriteAllowedValues = "ask|no-clobber|rename|force|overwrite|resume"
)

// ZModemFlags captures parsed per-session inline ZMODEM CLI override flags shared by ssh and tui.
type ZModemFlags struct {
	EnabledSet     bool
	Enabled        bool
	DisabledSet    bool
	Disabled       bool
	DownloadDirSet bool
	DownloadDirRaw string
	Picker         algebraic.Option[domzmodem.FilePickerMode]
	Overwrite      algebraic.Option[domzmodem.OverwriteMode]
	NoConfirmSet   bool
	NoConfirm      bool
}

// HasAny reports whether any inline ZMODEM override flag was supplied on the command line.
func (f ZModemFlags) HasAny() bool {
	return f.EnabledSet || f.DisabledSet || f.DownloadDirSet ||
		f.Picker.IsSome() || f.Overwrite.IsSome() || f.NoConfirmSet
}

// ApplyZModemOccurrence parses a single ZMODEM session override flag occurrence into dst.
func ApplyZModemOccurrence(occ cliflag.Occurrence, dst *ZModemFlags) (bool, error) {
	if dst == nil {
		return false, nil
	}
	switch occ.ID {
	case "zmodem":
		dst.EnabledSet = true
		dst.Enabled = occ.BoolVal
		return true, nil
	case "no-zmodem":
		dst.DisabledSet = true
		dst.Disabled = occ.BoolVal
		return true, nil
	case "zmodem-dir":
		dst.DownloadDirSet = true
		dst.DownloadDirRaw = occ.Value
		return true, nil
	case "zmodem-picker":
		mode, err := ParseZModemPickerFlag(OccFlagLabel(occ), occ.Value)
		if err != nil {
			return true, err
		}
		dst.Picker = algebraic.Some(mode)
		return true, nil
	case "zmodem-overwrite":
		mode, err := ParseZModemOverwriteFlag(OccFlagLabel(occ), occ.Value)
		if err != nil {
			return true, err
		}
		dst.Overwrite = algebraic.Some(mode)
		return true, nil
	case "zmodem-no-confirm":
		dst.NoConfirmSet = true
		dst.NoConfirm = occ.BoolVal
		return true, nil
	default:
		return false, nil
	}
}

// ParseZModemPickerFlag validates --zmodem-picker against domain FilePickerMode values.
func ParseZModemPickerFlag(flagName, raw string) (domzmodem.FilePickerMode, error) {
	mode, err := domzmodem.ParseFilePickerMode(raw)
	if err != nil {
		return domzmodem.FilePickerInvalid, i18n.WrapS(
			ErrUsage,
			err,
			i18n.KeyCLIInvalidFlagValueEnum,
			i18n.BoundStr("flag", flagName),
			i18n.Str("allowed", zmodemPickerAllowedValues),
			i18n.BoundStr("value", raw),
		)
	}
	return mode, nil
}

// ParseZModemOverwriteFlag validates --zmodem-overwrite, normalizing '-' to '_' and
// accepting both "force" and "overwrite" as aliases for OverwriteForce.
func ParseZModemOverwriteFlag(flagName, raw string) (domzmodem.OverwriteMode, error) {
	norm := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(raw)), "-", "_")
	if norm == "overwrite" {
		return domzmodem.OverwriteForce, nil
	}
	mode, err := domzmodem.ParseOverwriteMode(norm)
	if err != nil {
		return domzmodem.OverwriteInvalid, i18n.WrapS(
			ErrUsage,
			err,
			i18n.KeyCLIInvalidFlagValueEnum,
			i18n.BoundStr("flag", flagName),
			i18n.Str("allowed", zmodemOverwriteAllowedValues),
			i18n.BoundStr("value", raw),
		)
	}
	return mode, nil
}

// FinalizeZModemFlags validates mutual exclusions and parse-time download dir syntax.
func FinalizeZModemFlags(in ZModemFlags) (ZModemFlags, error) {
	if in.EnabledSet && in.Enabled && in.DisabledSet && in.Disabled {
		return ZModemFlags{}, i18n.EF(
			ErrUsage,
			i18n.KeyCLIMutuallyExclusiveFlags,
			i18n.Str("flag_a", "--zmodem"),
			i18n.Str("flag_b", "--no-zmodem"),
		)
	}
	if in.DownloadDirSet {
		if err := validateZModemDownloadDirSyntax(in.DownloadDirRaw); err != nil {
			return ZModemFlags{}, err
		}
	}
	return in, nil
}

// ResolveZModemDownloadDir anchors raw against Runtime's home dir (for ~/) or working dir.
func ResolveZModemDownloadDir(rt *Runtime, raw string) (pathalg.LocalDir, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return algebraic.Zero[pathalg.LocalDir](), invalidZModemDownloadDirErr(raw, nil)
	}
	if err := xferpolicy.RejectDisallowedLocalInput(trimmed, ErrUsage); err != nil {
		return algebraic.Zero[pathalg.LocalDir](), invalidZModemDownloadDirErr(raw, err)
	}
	flavor := engine.HostLocalPathFlavor()
	if isTildeDirInput(trimmed) {
		return resolveZModemTildeDir(rt, raw, trimmed, flavor)
	}
	if xferpolicy.IsAbsLocalInput(trimmed) {
		dir, err := xferpolicy.ResolveLocalDirFor(algebraic.Zero[pathalg.LocalDir](), trimmed, flavor, ErrUsage)
		if err != nil {
			return algebraic.Zero[pathalg.LocalDir](), invalidZModemDownloadDirErr(raw, err)
		}
		return dir, nil
	}
	wd, err := resolveZModemWorkDir(rt, flavor)
	if err != nil {
		return algebraic.Zero[pathalg.LocalDir](), err
	}
	dir, err := xferpolicy.ResolveLocalDirFor(wd, trimmed, flavor, ErrUsage)
	if err != nil {
		return algebraic.Zero[pathalg.LocalDir](), invalidZModemDownloadDirErr(raw, err)
	}
	return dir, nil
}

// ResolveZModemSessionOverride resolves and validates per-session CLI overrides into an optional SessionOverride.
func ResolveZModemSessionOverride(rt *Runtime, flags ZModemFlags) (algebraic.Option[domzmodem.SessionOverride], error) {
	finalized, err := FinalizeZModemFlags(flags)
	if err != nil {
		return algebraic.None[domzmodem.SessionOverride](), err
	}
	var spec domzmodem.SessionOverrideSpec
	if finalized.DisabledSet && finalized.Disabled {
		spec.Enabled = algebraic.Some(false)
	} else if finalized.EnabledSet {
		spec.Enabled = algebraic.Some(finalized.Enabled)
	}
	if finalized.DownloadDirSet {
		dir, dErr := ResolveZModemDownloadDir(rt, finalized.DownloadDirRaw)
		if dErr != nil {
			return algebraic.None[domzmodem.SessionOverride](), dErr
		}
		spec.DownloadDir = algebraic.Some(dir)
	}
	spec.FilePicker = finalized.Picker
	spec.Overwrite = finalized.Overwrite
	if finalized.NoConfirmSet {
		spec.ConfirmDownload = algebraic.Some(!finalized.NoConfirm)
	}
	ov, err := domzmodem.NewSessionOverride(spec)
	if err != nil {
		return algebraic.None[domzmodem.SessionOverride](), i18n.WrapS(ErrUsage, err, i18n.KeyCLIInvalidConfig)
	}
	if ov.IsEmpty() {
		return algebraic.None[domzmodem.SessionOverride](), nil
	}
	return algebraic.Some(ov), nil
}

// IsUnsupportedDirectTTYError reports whether err represents an explicit --zmodem rejection
// on a direct native OpenSSH ControlMaster TTY session.
func IsUnsupportedDirectTTYError(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, domzmodem.ErrUnsupportedDirectTTY) ||
		domi18n.HasErrorID(err, domi18n.KeyZModemUnsupportedDirectTTY)
}

func isTildeDirInput(trimmed string) bool {
	return trimmed == "~" || strings.HasPrefix(trimmed, "~/") || strings.HasPrefix(trimmed, `~\`)
}

func validateZModemDownloadDirSyntax(raw string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return invalidZModemDownloadDirErr(raw, nil)
	}
	if err := xferpolicy.RejectDisallowedLocalInput(trimmed, ErrUsage); err != nil {
		return invalidZModemDownloadDirErr(raw, err)
	}
	flavor := engine.HostLocalPathFlavor()
	if isTildeDirInput(trimmed) {
		if trimmed == "~" || trimmed == "~/" || trimmed == `~\` {
			return nil
		}
		rest := trimmed[2:]
		if err := validateTildeSubpath(rest, flavor); err != nil {
			return invalidZModemDownloadDirErr(raw, err)
		}
		return nil
	}
	if xferpolicy.IsAbsLocalInput(trimmed) {
		if _, err := pathalg.ParseLocalDirFor(trimmed, flavor); err != nil {
			return invalidZModemDownloadDirErr(raw, err)
		}
		return nil
	}
	return validateRelativeLocalDirComponents(raw, trimmed, flavor)
}

func validateTildeSubpath(rest string, flavor pathalg.LocalPathFlavor) error {
	if strings.TrimSpace(rest) == "" {
		return i18n.EF(ErrUsage, i18n.KeySFTPEmptyLocalPath)
	}
	if strings.HasPrefix(rest, "/") || strings.HasPrefix(rest, `\`) || xferpolicy.IsAbsLocalInput(rest) {
		return i18n.EF(ErrUsage, i18n.KeySFTPDisallowedLocalPrefix, i18n.BoundStr("path", rest))
	}
	if err := xferpolicy.RejectDisallowedLocalInput(rest, ErrUsage); err != nil {
		return err
	}
	norm := strings.ReplaceAll(rest, `\`, "/")
	for part := range strings.SplitSeq(norm, "/") {
		if part == "" || part == "." || part == ".." {
			continue
		}
		if err := pathalg.ValidateLocalComponentFor(part, flavor); err != nil {
			return i18n.WrapS(ErrUsage, err, i18n.KeySFTPInvalidLocalComponent, i18n.BoundStr("component", part))
		}
	}
	return nil
}

func validateRelativeLocalDirComponents(raw, trimmed string, flavor pathalg.LocalPathFlavor) error {
	norm := strings.ReplaceAll(trimmed, `\`, "/")
	for part := range strings.SplitSeq(norm, "/") {
		if part == "" || part == "." || part == ".." {
			continue
		}
		if err := pathalg.ValidateLocalComponentFor(part, flavor); err != nil {
			return invalidZModemDownloadDirErr(raw, i18n.WrapS(ErrUsage, err, i18n.KeySFTPInvalidLocalComponent, i18n.BoundStr("component", part)))
		}
	}
	return nil
}

func resolveZModemTildeDir(rt *Runtime, raw, trimmed string, flavor pathalg.LocalPathFlavor) (pathalg.LocalDir, error) {
	if rt == nil || rt.Hooks.ResolveHomeDir == nil {
		return algebraic.Zero[pathalg.LocalDir](), i18n.EF(ErrNotConfigured, i18n.KeyCLIHookNotConfigured, i18n.Str("hook", "ResolveHomeDir"))
	}
	homeDir, err := rt.Hooks.ResolveHomeDir()
	if err != nil {
		return algebraic.Zero[pathalg.LocalDir](), err
	}
	if !homeDir.IsValid() {
		return algebraic.Zero[pathalg.LocalDir](), invalidZModemDownloadDirErr(raw, nil)
	}
	if trimmed == "~" || trimmed == "~/" || trimmed == `~\` {
		return homeDir, nil
	}
	rest := trimmed[2:]
	if err := validateTildeSubpath(rest, flavor); err != nil {
		return algebraic.Zero[pathalg.LocalDir](), invalidZModemDownloadDirErr(raw, err)
	}
	dir, err := xferpolicy.ResolveLocalDirFor(homeDir, rest, flavor, ErrUsage)
	if err != nil {
		return algebraic.Zero[pathalg.LocalDir](), invalidZModemDownloadDirErr(raw, err)
	}
	return dir, nil
}

func resolveZModemWorkDir(rt *Runtime, flavor pathalg.LocalPathFlavor) (pathalg.LocalDir, error) {
	if rt != nil && rt.Hooks.ResolveWorkDir != nil {
		wd, err := rt.Hooks.ResolveWorkDir()
		if err != nil {
			return algebraic.Zero[pathalg.LocalDir](), err
		}
		if !wd.IsValid() {
			return algebraic.Zero[pathalg.LocalDir](), invalidZModemDownloadDirErr(".", nil)
		}
		return wd, nil
	}
	return pathalg.ParseLocalDirFor(".", flavor)
}

func invalidZModemDownloadDirErr(raw string, cause error) error {
	field := i18n.Msg("field", i18n.NewMessage(i18n.KeyCLIZModemFieldLocalDir))
	val := i18n.BoundStr("value", raw)
	if cause == nil {
		return i18n.EF(ErrUsage, i18n.KeyCLIInvalidField, field, val)
	}
	return i18n.WrapS(ErrUsage, cause, i18n.KeyCLIInvalidField, field, val)
}
