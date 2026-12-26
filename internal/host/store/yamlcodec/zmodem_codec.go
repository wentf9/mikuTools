package yamlcodec

import (
	"strings"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	"github.com/wentf9/xops-cli/core/domain/zmodem"
	"github.com/wentf9/xops-cli/internal/i18n"
)

//xops:dto
type ZModemConfigDTO struct {
	Enabled          *bool               `yaml:"enabled,omitempty"`
	DownloadDir      string              `yaml:"download_dir,omitempty"`
	ConfirmDownload  *bool               `yaml:"confirm_download,omitempty"`
	Overwrite        string              `yaml:"overwrite,omitempty"`
	FilePicker       string              `yaml:"file_picker,omitempty"`
	EscapeCtrlChars  *bool               `yaml:"escape_ctrl_chars,omitempty"`
	MaxFileSize      *uint64             `yaml:"max_file_size,omitempty"`
	MaxFiles         *uint32             `yaml:"max_files,omitempty"`
	WindowSize       *uint32             `yaml:"window_size,omitempty"`
	BlockSize        *uint16             `yaml:"block_size,omitempty"`
	HandshakeTimeout *algebraic.Duration `yaml:"handshake_timeout,omitempty"`
	IdleTimeout      *algebraic.Duration `yaml:"idle_timeout,omitempty"`
}

func DecodeZModemConfigDTO(dto *ZModemConfigDTO) (zmodem.Config, error) {
	if dto == nil {
		return zmodem.DefaultConfig(), nil
	}
	spec := zmodem.DefaultConfigSpec()
	if dto.Enabled != nil {
		spec.Enabled = *dto.Enabled
	}
	if err := decodeZModemDirAndEnums(dto, &spec); err != nil {
		return algebraic.Zero[zmodem.Config](), err
	}
	if dto.ConfirmDownload != nil {
		spec.ConfirmDownload = *dto.ConfirmDownload
	}
	if dto.EscapeCtrlChars != nil {
		spec.EscapeCtrlChars = *dto.EscapeCtrlChars
	}
	applyZModemNumericAndTimeouts(dto, &spec)
	cfg, err := zmodem.NewConfig(spec)
	if err != nil {
		return algebraic.Zero[zmodem.Config](), wrapSectionError("zmodem", err)
	}
	return cfg, nil
}

func decodeZModemDirAndEnums(dto *ZModemConfigDTO, spec *zmodem.ConfigSpec) error {
	if dto.DownloadDir != "" {
		if err := validateOptionalNonBlankText("zmodem.download_dir", dto.DownloadDir); err != nil {
			return err
		}
		if strings.TrimSpace(dto.DownloadDir) != dto.DownloadDir {
			return i18n.E(i18n.KeyHostYAMLInvalidFieldValue, i18n.Str("field", "zmodem.download_dir"), i18n.BoundStr("value", dto.DownloadDir))
		}
		dir, err := pathalg.ParseLocalDir(dto.DownloadDir)
		if err != nil {
			return wrapSectionError("zmodem.download_dir", err)
		}
		spec.DownloadDir = algebraic.Some(dir)
	}
	if dto.Overwrite != "" {
		if hasForbiddenControl(dto.Overwrite) {
			return i18n.E(i18n.KeyHostYAMLInvalidFieldValue, i18n.Str("field", "zmodem.overwrite"), i18n.BoundStr("value", dto.Overwrite))
		}
		mode, err := zmodem.ParseOverwriteMode(dto.Overwrite)
		if err != nil {
			return wrapSectionError("zmodem.overwrite", err)
		}
		spec.Overwrite = mode
	}
	if dto.FilePicker != "" {
		if hasForbiddenControl(dto.FilePicker) {
			return i18n.E(i18n.KeyHostYAMLInvalidFieldValue, i18n.Str("field", "zmodem.file_picker"), i18n.BoundStr("value", dto.FilePicker))
		}
		mode, err := zmodem.ParseFilePickerMode(dto.FilePicker)
		if err != nil {
			return wrapSectionError("zmodem.file_picker", err)
		}
		spec.FilePicker = mode
	}
	return nil
}

func applyZModemNumericAndTimeouts(dto *ZModemConfigDTO, spec *zmodem.ConfigSpec) {
	if dto.MaxFileSize != nil {
		spec.MaxFileSize = *dto.MaxFileSize
	}
	if dto.MaxFiles != nil {
		spec.MaxFiles = *dto.MaxFiles
	}
	if dto.WindowSize != nil {
		spec.WindowSize = *dto.WindowSize
	}
	if dto.BlockSize != nil {
		spec.BlockSize = *dto.BlockSize
	}
	if dto.HandshakeTimeout != nil {
		spec.HandshakeTimeout = *dto.HandshakeTimeout
	}
	if dto.IdleTimeout != nil {
		spec.IdleTimeout = *dto.IdleTimeout
	}
}

func EncodeZModemConfigDTO(cfg zmodem.Config) (*ZModemConfigDTO, error) {
	if !cfg.IsValid() {
		return nil, zmodem.ErrInvalidConfig
	}
	def := zmodem.DefaultConfig()
	if cfg.Equal(def) {
		return nil, nil
	}
	dto := &ZModemConfigDTO{}
	if cfg.Enabled() != def.Enabled() {
		dto.Enabled = ptrOf(cfg.Enabled())
	}
	if dir, ok := cfg.DownloadDir().Get(); ok {
		dto.DownloadDir = dir.String()
	}
	if cfg.ConfirmDownload() != def.ConfirmDownload() {
		dto.ConfirmDownload = ptrOf(cfg.ConfirmDownload())
	}
	if cfg.Overwrite() != def.Overwrite() {
		dto.Overwrite = cfg.Overwrite().String()
	}
	if cfg.FilePicker() != def.FilePicker() {
		dto.FilePicker = cfg.FilePicker().String()
	}
	if cfg.EscapeCtrlChars() != def.EscapeCtrlChars() {
		dto.EscapeCtrlChars = ptrOf(cfg.EscapeCtrlChars())
	}
	if cfg.MaxFileSize() != def.MaxFileSize() {
		dto.MaxFileSize = ptrOf(cfg.MaxFileSize())
	}
	if cfg.MaxFiles() != def.MaxFiles() {
		dto.MaxFiles = ptrOf(cfg.MaxFiles())
	}
	if cfg.WindowSize() != def.WindowSize() {
		dto.WindowSize = ptrOf(cfg.WindowSize())
	}
	if cfg.BlockSize() != def.BlockSize() {
		dto.BlockSize = ptrOf(cfg.BlockSize())
	}
	if !cfg.HandshakeTimeout().Equal(def.HandshakeTimeout()) {
		dto.HandshakeTimeout = ptrOf(cfg.HandshakeTimeout())
	}
	if !cfg.IdleTimeout().Equal(def.IdleTimeout()) {
		dto.IdleTimeout = ptrOf(cfg.IdleTimeout())
	}
	return dto, nil
}
