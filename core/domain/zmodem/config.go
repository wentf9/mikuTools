package zmodem

import (
	"cmp"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"math"
	"strconv"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
)

type ConfigSpec struct {
	Enabled          bool                               `json:"enabled"`
	DownloadDir      algebraic.Option[pathalg.LocalDir] `json:"download_dir,omitzero"`
	ConfirmDownload  bool                               `json:"confirm_download"`
	Overwrite        OverwriteMode                      `json:"overwrite"`
	FilePicker       FilePickerMode                     `json:"file_picker"`
	EscapeCtrlChars  bool                               `json:"escape_ctrl_chars"`
	MaxFileSize      uint64                             `json:"max_file_size"`
	MaxFiles         uint32                             `json:"max_files"`
	WindowSize       uint32                             `json:"window_size"`
	BlockSize        uint16                             `json:"block_size"`
	HandshakeTimeout algebraic.Duration                 `json:"handshake_timeout"`
	IdleTimeout      algebraic.Duration                 `json:"idle_timeout"`
}

// Config is the validated, immutable, fail-closed ZMODEM transfer configuration.
//
//xops:opaque
//xops:failclosed
type Config struct {
	enabled          bool
	downloadDir      algebraic.Option[pathalg.LocalDir]
	confirmDownload  bool
	overwrite        OverwriteMode
	filePicker       FilePickerMode
	escapeCtrlChars  bool
	maxFileSize      uint64
	maxFiles         uint32
	windowSize       uint32
	blockSize        uint16
	handshakeTimeout algebraic.Duration
	idleTimeout      algebraic.Duration
	valid            bool
}

func DefaultConfigSpec() ConfigSpec {
	return ConfigSpec{
		Enabled:          true,
		DownloadDir:      algebraic.None[pathalg.LocalDir](),
		ConfirmDownload:  true,
		Overwrite:        OverwriteAsk,
		FilePicker:       FilePickerAuto,
		EscapeCtrlChars:  false,
		MaxFileSize:      DefaultMaxFileSize,
		MaxFiles:         DefaultMaxFiles,
		WindowSize:       0,
		BlockSize:        0,
		HandshakeTimeout: DefaultHandshakeTimeoutDuration(),
		IdleTimeout:      DefaultIdleTimeoutDuration(),
	}
}

func DefaultConfig() Config {
	return Config{
		enabled:          true,
		downloadDir:      algebraic.None[pathalg.LocalDir](),
		confirmDownload:  true,
		overwrite:        OverwriteAsk,
		filePicker:       FilePickerAuto,
		escapeCtrlChars:  false,
		maxFileSize:      DefaultMaxFileSize,
		maxFiles:         DefaultMaxFiles,
		windowSize:       0,
		blockSize:        0,
		handshakeTimeout: DefaultHandshakeTimeoutDuration(),
		idleTimeout:      DefaultIdleTimeoutDuration(),
		valid:            true,
	}
}

func DisabledConfig() Config {
	cfg := DefaultConfig()
	cfg.enabled = false
	return cfg
}

func NewConfig(spec ConfigSpec) (Config, error) {
	if err := validateConfigSpec(spec); err != nil {
		return Config{}, err
	}
	return Config{
		enabled:          spec.Enabled,
		downloadDir:      spec.DownloadDir,
		confirmDownload:  spec.ConfirmDownload,
		overwrite:        spec.Overwrite,
		filePicker:       spec.FilePicker,
		escapeCtrlChars:  spec.EscapeCtrlChars,
		maxFileSize:      spec.MaxFileSize,
		maxFiles:         spec.MaxFiles,
		windowSize:       spec.WindowSize,
		blockSize:        spec.BlockSize,
		handshakeTimeout: spec.HandshakeTimeout,
		idleTimeout:      spec.IdleTimeout,
		valid:            true,
	}, nil
}

func validateConfigSpec(spec ConfigSpec) error {
	if dir, ok := spec.DownloadDir.Get(); ok && !dir.IsValid() {
		return domi18n.EF(ErrInvalidConfig, domi18n.KeyCommonFieldValueInvalid, domi18n.Str("field", "zmodem.download_dir"))
	}
	if !spec.Overwrite.IsValid() {
		return domi18n.EF(ErrInvalidConfig, domi18n.KeyCommonFieldValueInvalid, domi18n.Str("field", "zmodem.overwrite"))
	}
	if !spec.FilePicker.IsValid() {
		return domi18n.EF(ErrInvalidConfig, domi18n.KeyCommonFieldValueInvalid, domi18n.Str("field", "zmodem.file_picker"))
	}
	if err := validateConfigSizes(spec); err != nil {
		return err
	}
	return validateConfigTimeouts(spec)
}

func validateConfigSizes(spec ConfigSpec) error {
	if spec.MaxFileSize == 0 || spec.MaxFileSize > MaxAllowedFileSize {
		return domi18n.EF(
			ErrInvalidConfig,
			domi18n.KeyCommonFieldRange,
			domi18n.Str("field", "zmodem.max_file_size"),
			domi18n.Str("value", strconv.FormatUint(spec.MaxFileSize, 10)),
			domi18n.Int("min", 1),
			domi18n.Str("max", strconv.FormatUint(MaxAllowedFileSize, 10)),
		)
	}
	if spec.MaxFiles == 0 || spec.MaxFiles > MaxAllowedFiles {
		return domi18n.EF(
			ErrInvalidConfig,
			domi18n.KeyCommonFieldRange,
			domi18n.Str("field", "zmodem.max_files"),
			domi18n.Int("value", int(spec.MaxFiles)),
			domi18n.Int("min", 1),
			domi18n.Int("max", int(MaxAllowedFiles)),
		)
	}
	if spec.WindowSize != 0 && (spec.WindowSize < MinWindowSize || spec.WindowSize > MaxWindowSize) {
		return domi18n.EF(
			ErrInvalidConfig,
			domi18n.KeyCommonFieldRange,
			domi18n.Str("field", "zmodem.window_size"),
			domi18n.Int("value", int(spec.WindowSize)),
			domi18n.Int("min", int(MinWindowSize)),
			domi18n.Int("max", int(MaxWindowSize)),
		)
	}
	if spec.BlockSize != 0 && (spec.BlockSize < MinBlockSize || spec.BlockSize > MaxBlockSize) {
		return domi18n.EF(
			ErrInvalidConfig,
			domi18n.KeyCommonFieldRange,
			domi18n.Str("field", "zmodem.block_size"),
			domi18n.Int("value", int(spec.BlockSize)),
			domi18n.Int("min", int(MinBlockSize)),
			domi18n.Int("max", int(MaxBlockSize)),
		)
	}
	return nil
}

func validateConfigTimeouts(spec ConfigSpec) error {
	hs := spec.HandshakeTimeout.Std()
	if hs < MinTimeout || hs > MaxHandshakeTimeout {
		return domi18n.EF(
			ErrInvalidConfig,
			domi18n.KeyCommonFieldRange,
			domi18n.Str("field", "zmodem.handshake_timeout"),
			domi18n.Str("value", hs.String()),
			domi18n.Str("min", MinTimeout.String()),
			domi18n.Str("max", MaxHandshakeTimeout.String()),
		)
	}
	idle := spec.IdleTimeout.Std()
	if idle < MinTimeout || idle > MaxIdleTimeout {
		return domi18n.EF(
			ErrInvalidConfig,
			domi18n.KeyCommonFieldRange,
			domi18n.Str("field", "zmodem.idle_timeout"),
			domi18n.Str("value", idle.String()),
			domi18n.Str("min", MinTimeout.String()),
			domi18n.Str("max", MaxIdleTimeout.String()),
		)
	}
	return nil
}

func (c Config) IsValid() bool {
	if !c.valid {
		return false
	}
	if dir, ok := c.downloadDir.Get(); ok && !dir.IsValid() {
		return false
	}
	if !c.overwrite.IsValid() || !c.filePicker.IsValid() {
		return false
	}
	if c.maxFileSize == 0 || c.maxFileSize > MaxAllowedFileSize {
		return false
	}
	if c.maxFiles == 0 || c.maxFiles > MaxAllowedFiles {
		return false
	}
	if c.windowSize != 0 && (c.windowSize < MinWindowSize || c.windowSize > MaxWindowSize) {
		return false
	}
	if c.blockSize != 0 && (c.blockSize < MinBlockSize || c.blockSize > MaxBlockSize) {
		return false
	}
	hs := c.handshakeTimeout.Std()
	if hs < MinTimeout || hs > MaxHandshakeTimeout {
		return false
	}
	idle := c.idleTimeout.Std()
	return idle >= MinTimeout && idle <= MaxIdleTimeout
}

func (c Config) IsZero() bool  { return !c.IsValid() }
func (c Config) Enabled() bool { return c.IsValid() && c.enabled }
func (c Config) DownloadDir() algebraic.Option[pathalg.LocalDir] {
	return algebraic.OrZero(c.IsValid(), c.downloadDir)
}
func (c Config) ConfirmDownload() bool      { return !c.IsValid() || c.confirmDownload }
func (c Config) Overwrite() OverwriteMode   { return algebraic.OrZero(c.IsValid(), c.overwrite) }
func (c Config) FilePicker() FilePickerMode { return algebraic.OrZero(c.IsValid(), c.filePicker) }
func (c Config) EscapeCtrlChars() bool      { return c.IsValid() && c.escapeCtrlChars }
func (c Config) MaxFileSize() uint64        { return algebraic.OrZero(c.IsValid(), c.maxFileSize) }
func (c Config) MaxFiles() uint32           { return algebraic.OrZero(c.IsValid(), c.maxFiles) }
func (c Config) WindowSize() uint32         { return algebraic.OrZero(c.IsValid(), c.windowSize) }
func (c Config) BlockSize() uint16          { return algebraic.OrZero(c.IsValid(), c.blockSize) }
func (c Config) HandshakeTimeout() algebraic.Duration {
	return algebraic.OrZero(c.IsValid(), c.handshakeTimeout)
}
func (c Config) IdleTimeout() algebraic.Duration {
	return algebraic.OrZero(c.IsValid(), c.idleTimeout)
}

func (c Config) Spec() ConfigSpec {
	if !c.IsValid() {
		return ConfigSpec{}
	}
	return ConfigSpec{
		Enabled:          c.enabled,
		DownloadDir:      c.downloadDir,
		ConfirmDownload:  c.confirmDownload,
		Overwrite:        c.overwrite,
		FilePicker:       c.filePicker,
		EscapeCtrlChars:  c.escapeCtrlChars,
		MaxFileSize:      c.maxFileSize,
		MaxFiles:         c.maxFiles,
		WindowSize:       c.windowSize,
		BlockSize:        c.blockSize,
		HandshakeTimeout: c.handshakeTimeout,
		IdleTimeout:      c.idleTimeout,
	}
}

func (c Config) WithDownloadDir(dir pathalg.LocalDir) (Config, error) {
	if !c.IsValid() {
		return Config{}, ErrInvalidConfig
	}
	spec := c.Spec()
	spec.DownloadDir = algebraic.Some(dir)
	return NewConfig(spec)
}

func (c Config) ApplyOverride(ov SessionOverride) (Config, error) {
	if !c.IsValid() || !ov.IsValid() {
		return Config{}, ErrInvalidConfig
	}
	spec := c.Spec()
	if enabled, ok := ov.enabled.Get(); ok {
		spec.Enabled = enabled
	}
	if dir, ok := ov.downloadDir.Get(); ok {
		spec.DownloadDir = algebraic.Some(dir)
	}
	if confirm, ok := ov.confirmDownload.Get(); ok {
		spec.ConfirmDownload = confirm
	}
	if overwrite, ok := ov.overwrite.Get(); ok {
		spec.Overwrite = overwrite
	}
	if picker, ok := ov.filePicker.Get(); ok {
		spec.FilePicker = picker
	}
	if esc, ok := ov.escapeCtrlChars.Get(); ok {
		spec.EscapeCtrlChars = esc
	}
	return NewConfig(spec)
}

func (c Config) Equal(o Config) bool {
	return c.IsValid() && o.IsValid() &&
		c.enabled == o.enabled &&
		optLocalDirEqual(c.downloadDir, o.downloadDir) &&
		c.confirmDownload == o.confirmDownload &&
		c.overwrite == o.overwrite &&
		c.filePicker == o.filePicker &&
		c.escapeCtrlChars == o.escapeCtrlChars &&
		c.maxFileSize == o.maxFileSize &&
		c.maxFiles == o.maxFiles &&
		c.windowSize == o.windowSize &&
		c.blockSize == o.blockSize &&
		c.handshakeTimeout.Equal(o.handshakeTimeout) &&
		c.idleTimeout.Equal(o.idleTimeout)
}

func (c Config) MarshalJSONTo(enc *jsontext.Encoder) error {
	if enc == nil {
		return domi18n.EF(ErrInvalidConfig, domi18n.KeyCommonFieldNil, domi18n.Str("field", "encoder"))
	}
	if !c.IsValid() {
		return ErrInvalidConfig
	}
	return jsonv2.MarshalEncode(enc, c.Spec(), jsonv2.Deterministic(true))
}

func (c *Config) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	if c == nil || dec == nil {
		return ErrNilReceiver
	}
	*c = Config{}
	if dec.PeekKind() == 'n' {
		_, err := dec.ReadToken()
		return cmp.Or(err, domi18n.EF(ErrInvalidConfig, domi18n.KeyCommonJSONNullForbidden))
	}
	var spec ConfigSpec
	if err := jsonv2.UnmarshalDecode(dec, &spec, jsonv2.RejectUnknownMembers(true)); err != nil {
		return err
	}
	parsed, err := NewConfig(spec)
	if err != nil {
		*c = Config{}
		return err
	}
	*c = parsed
	return nil
}

// SessionOverrideSpec captures per-session CLI flag overrides applied over base Config.
type SessionOverrideSpec struct {
	Enabled         algebraic.Option[bool]             `json:"enabled,omitzero"`
	DownloadDir     algebraic.Option[pathalg.LocalDir] `json:"download_dir,omitzero"`
	ConfirmDownload algebraic.Option[bool]             `json:"confirm_download,omitzero"`
	Overwrite       algebraic.Option[OverwriteMode]    `json:"overwrite,omitzero"`
	FilePicker      algebraic.Option[FilePickerMode]   `json:"file_picker,omitzero"`
	EscapeCtrlChars algebraic.Option[bool]             `json:"escape_ctrl_chars,omitzero"`
}

// SessionOverride is a validated, immutable per-session override for ZMODEM settings.
//
//xops:opaque
//xops:failclosed
type SessionOverride struct {
	enabled         algebraic.Option[bool]
	downloadDir     algebraic.Option[pathalg.LocalDir]
	confirmDownload algebraic.Option[bool]
	overwrite       algebraic.Option[OverwriteMode]
	filePicker      algebraic.Option[FilePickerMode]
	escapeCtrlChars algebraic.Option[bool]
	valid           bool
}

func NewSessionOverride(spec SessionOverrideSpec) (SessionOverride, error) {
	if dir, ok := spec.DownloadDir.Get(); ok && !dir.IsValid() {
		return SessionOverride{}, domi18n.EF(ErrInvalidConfig, domi18n.KeyCommonFieldValueInvalid, domi18n.Str("field", "zmodem.download_dir"))
	}
	if ov, ok := spec.Overwrite.Get(); ok && !ov.IsValid() {
		return SessionOverride{}, domi18n.EF(ErrInvalidConfig, domi18n.KeyCommonFieldValueInvalid, domi18n.Str("field", "zmodem.overwrite"))
	}
	if fp, ok := spec.FilePicker.Get(); ok && !fp.IsValid() {
		return SessionOverride{}, domi18n.EF(ErrInvalidConfig, domi18n.KeyCommonFieldValueInvalid, domi18n.Str("field", "zmodem.file_picker"))
	}
	return SessionOverride{
		enabled:         spec.Enabled,
		downloadDir:     spec.DownloadDir,
		confirmDownload: spec.ConfirmDownload,
		overwrite:       spec.Overwrite,
		filePicker:      spec.FilePicker,
		escapeCtrlChars: spec.EscapeCtrlChars,
		valid:           true,
	}, nil
}

func (o SessionOverride) IsValid() bool {
	if !o.valid {
		return false
	}
	if dir, ok := o.downloadDir.Get(); ok && !dir.IsValid() {
		return false
	}
	if ov, ok := o.overwrite.Get(); ok && !ov.IsValid() {
		return false
	}
	if fp, ok := o.filePicker.Get(); ok && !fp.IsValid() {
		return false
	}
	return true
}

func (o SessionOverride) IsZero() bool { return !o.IsValid() }
func (o SessionOverride) IsEmpty() bool {
	return o.IsValid() &&
		o.enabled.IsNone() &&
		o.downloadDir.IsNone() &&
		o.confirmDownload.IsNone() &&
		o.overwrite.IsNone() &&
		o.filePicker.IsNone() &&
		o.escapeCtrlChars.IsNone()
}

func (o SessionOverride) Enabled() algebraic.Option[bool] {
	return algebraic.OrZero(o.IsValid(), o.enabled)
}
func (o SessionOverride) ExplicitEnabled() bool {
	v, ok := o.Enabled().Get()
	return ok && v
}
func (o SessionOverride) ExplicitDisabled() bool {
	v, ok := o.Enabled().Get()
	return ok && !v
}
func (o SessionOverride) DownloadDir() algebraic.Option[pathalg.LocalDir] {
	return algebraic.OrZero(o.IsValid(), o.downloadDir)
}
func (o SessionOverride) ConfirmDownload() algebraic.Option[bool] {
	return algebraic.OrZero(o.IsValid(), o.confirmDownload)
}
func (o SessionOverride) Overwrite() algebraic.Option[OverwriteMode] {
	return algebraic.OrZero(o.IsValid(), o.overwrite)
}
func (o SessionOverride) FilePicker() algebraic.Option[FilePickerMode] {
	return algebraic.OrZero(o.IsValid(), o.filePicker)
}
func (o SessionOverride) EscapeCtrlChars() algebraic.Option[bool] {
	return algebraic.OrZero(o.IsValid(), o.escapeCtrlChars)
}

func (o SessionOverride) Equal(other SessionOverride) bool {
	return o.IsValid() && other.IsValid() &&
		algebraic.EqualOption(o.enabled, other.enabled) &&
		optLocalDirEqual(o.downloadDir, other.downloadDir) &&
		algebraic.EqualOption(o.confirmDownload, other.confirmDownload) &&
		algebraic.EqualOption(o.overwrite, other.overwrite) &&
		algebraic.EqualOption(o.filePicker, other.filePicker) &&
		algebraic.EqualOption(o.escapeCtrlChars, other.escapeCtrlChars)
}

// CheckResumeOffset enforces the 32-bit ZMODEM header offset limit (4 GiB - 1) without wraparound.
func CheckResumeOffset(offset uint64) (uint32, error) {
	if offset > math.MaxUint32 {
		return 0, domi18n.EF(
			ErrResumeOffsetOverflow,
			domi18n.KeyCommonFieldMaxExceeded,
			domi18n.Str("field", "resume_offset"),
			domi18n.Str("value", strconv.FormatUint(offset, 10)),
			domi18n.Str("max", strconv.FormatUint(MaxResumeOffset, 10)),
		)
	}
	return uint32(offset), nil
}

func optLocalDirEqual(a, b algebraic.Option[pathalg.LocalDir]) bool {
	va, okA := a.Get()
	vb, okB := b.Get()
	return okA == okB && (!okA || va.Equal(vb))
}
