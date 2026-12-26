package yamlcodec_test

import (
	"errors"
	"testing"
	"time"

	"go.uber.org/goleak"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	"github.com/wentf9/xops-cli/core/domain/zmodem"
	"github.com/wentf9/xops-cli/core/ports"
	"github.com/wentf9/xops-cli/internal/host/store/yamlcodec"
)

func TestZModemYAMLCodecRoundTripAndDefaults(t *testing.T) {
	defer goleak.VerifyNone(t)

	cfgNil, err := yamlcodec.DecodeZModemConfigDTO(nil)
	if err != nil || !cfgNil.Equal(zmodem.DefaultConfig()) {
		t.Fatalf("DecodeZModemConfigDTO(nil) = (%+v, %v), want DefaultConfig", cfgNil, err)
	}
	if encDef, err := yamlcodec.EncodeZModemConfigDTO(zmodem.DefaultConfig()); err != nil || encDef != nil {
		t.Fatalf("EncodeZModemConfigDTO(DefaultConfig()) = (%+v, %v), want (nil, nil)", encDef, err)
	}
	if _, err := yamlcodec.EncodeZModemConfigDTO(algebraic.Zero[zmodem.Config]()); !errors.Is(err, zmodem.ErrInvalidConfig) {
		t.Fatalf("EncodeZModemConfigDTO(zero) expected ErrInvalidConfig, got %v", err)
	}

	emptyDoc, _ := assertIdempotentYAMLDocument(t, []byte("version: 2\nzmodem: {}\ninventory: {}\n"))
	cfgEmpty, err := yamlcodec.DecodeZModemConfigDTO(emptyDoc.ZModem)
	if err != nil || !cfgEmpty.Equal(zmodem.DefaultConfig()) {
		t.Fatalf("empty zmodem: {} must decode to DefaultConfig: (%+v, %v)", cfgEmpty, err)
	}

	richYAML := []byte(`version: 2
zmodem:
  enabled: false
  download_dir: ~/Downloads
  confirm_download: false
  overwrite: no_clobber
  file_picker: tui
  escape_ctrl_chars: true
  max_file_size: 536870912
  max_files: 64
  window_size: 65536
  block_size: 4096
  handshake_timeout: 15s
  idle_timeout: 2m
inventory: {}
`)
	doc, _ := assertIdempotentYAMLDocument(t, richYAML)
	cfg, err := yamlcodec.DecodeZModemConfigDTO(doc.ZModem)
	if err != nil {
		t.Fatalf("DecodeZModemConfigDTO(rich): %v", err)
	}
	if cfg.Enabled() || cfg.ConfirmDownload() || cfg.Overwrite() != zmodem.OverwriteNoClobber ||
		cfg.FilePicker() != zmodem.FilePickerTUI || !cfg.EscapeCtrlChars() ||
		cfg.MaxFileSize() != 536870912 || cfg.MaxFiles() != 64 ||
		cfg.WindowSize() != 65536 || cfg.BlockSize() != 4096 ||
		cfg.HandshakeTimeout().Std() != 15*time.Second || cfg.IdleTimeout().Std() != 2*time.Minute {
		t.Fatalf("decoded rich zmodem.Config mismatch: %+v", cfg)
	}
	if dir, ok := cfg.DownloadDir().Get(); !ok || dir.String() != "~/Downloads" {
		t.Fatalf("download_dir mismatch: (%v, %v)", dir, ok)
	}

	encodedDTO, err := yamlcodec.EncodeZModemConfigDTO(cfg)
	if err != nil || encodedDTO == nil {
		t.Fatalf("EncodeZModemConfigDTO(rich) failed: (%+v, %v)", encodedDTO, err)
	}
	cfg2, err := yamlcodec.DecodeZModemConfigDTO(encodedDTO)
	if err != nil || !cfg2.Equal(cfg) {
		t.Fatalf("EncodeZModemConfigDTO -> DecodeZModemConfigDTO mismatch: err=%v got=%+v", err, cfg2)
	}

	partialYAML := []byte("version: 2\nzmodem:\n  download_dir: /tmp/dl\n  overwrite: no-clobber\ninventory: {}\n")
	partialDoc, _ := assertIdempotentYAMLDocument(t, partialYAML)
	partialCfg, err := yamlcodec.DecodeZModemConfigDTO(partialDoc.ZModem)
	if err != nil || !partialCfg.Enabled() || !partialCfg.ConfirmDownload() ||
		partialCfg.Overwrite() != zmodem.OverwriteNoClobber || partialCfg.FilePicker() != zmodem.FilePickerAuto {
		t.Fatalf("partial zmodem YAML must preserve secure defaults (enabled=true, confirm_download=true): (%+v, %v)", partialCfg, err)
	}
	wantDir, _ := pathalg.ParseLocalDir("/tmp/dl")
	if d, ok := partialCfg.DownloadDir().Get(); !ok || !d.Equal(wantDir) {
		t.Fatalf("partial download_dir mismatch: (%v, %v)", d, ok)
	}
}

func TestZModemYAMLCodecFailClosed(t *testing.T) {
	defer goleak.VerifyNone(t)

	rejectYAML := []struct {
		name string
		body string
	}{
		{"unknown_field", "  unknown_key: true\n"},
		{"blank_download_dir", "  download_dir: '   '\n"},
		{"leading_space_download_dir", "  download_dir: ' /tmp/dl'\n"},
		{"traversal_download_dir", "  download_dir: '/tmp/../etc'\n"},
		{"control_download_dir", "  download_dir: \"/tmp/dl\\n\"\n"},
		{"bidi_download_dir", "  download_dir: \"/tmp/dl\u202e\"\n"},
		{"invalid_overwrite", "  overwrite: bogus\n"},
		{"blank_overwrite", "  overwrite: '   '\n"},
		{"control_overwrite", "  overwrite: \"ask\\n\"\n"},
		{"invalid_file_picker", "  file_picker: gui\n"},
		{"blank_file_picker", "  file_picker: '   '\n"},
		{"max_file_size_zero", "  max_file_size: 0\n"},
		{"max_file_size_negative", "  max_file_size: -1\n"},
		{"max_file_size_over_10g", "  max_file_size: 10737418241\n"},
		{"max_files_zero", "  max_files: 0\n"},
		{"max_files_over_max", "  max_files: 65536\n"},
		{"window_size_below_min", "  window_size: 512\n"},
		{"window_size_above_max", "  window_size: 1048577\n"},
		{"block_size_below_min", "  block_size: 32\n"},
		{"block_size_above_max", "  block_size: 16384\n"},
		{"handshake_timeout_zero", "  handshake_timeout: 0s\n"},
		{"handshake_timeout_negative", "  handshake_timeout: -5s\n"},
		{"handshake_timeout_too_short", "  handshake_timeout: 50ms\n"},
		{"handshake_timeout_too_long", "  handshake_timeout: 20m\n"},
		{"idle_timeout_zero", "  idle_timeout: 0s\n"},
		{"idle_timeout_negative", "  idle_timeout: -1s\n"},
		{"idle_timeout_too_long", "  idle_timeout: 2h\n"},
	}
	for _, tc := range rejectYAML {
		t.Run("decode_"+tc.name, func(t *testing.T) {
			raw := "version: 2\nzmodem:\n" + tc.body + "inventory: {}\n"
			if _, _, err := yamlcodec.DecodeConfigDocumentYAML([]byte(raw)); !errors.Is(err, ports.ErrCorruptData) {
				t.Fatalf("DecodeConfigDocumentYAML(%s) expected ErrCorruptData, got %v", tc.name, err)
			}
		})
	}

	zeroDur := algebraic.ZeroDuration()
	badZero := uint64(0)
	badBlock := uint16(32)
	for _, tc := range []struct {
		name string
		dto  *yamlcodec.ZModemConfigDTO
	}{
		{"bad_overwrite", &yamlcodec.ZModemConfigDTO{Overwrite: "bogus"}},
		{"bad_file_picker", &yamlcodec.ZModemConfigDTO{FilePicker: "bogus"}},
		{"bad_download_dir", &yamlcodec.ZModemConfigDTO{DownloadDir: "/tmp/../etc"}},
		{"zero_max_file_size", &yamlcodec.ZModemConfigDTO{MaxFileSize: &badZero}},
		{"small_block_size", &yamlcodec.ZModemConfigDTO{BlockSize: &badBlock}},
		{"zero_handshake_timeout", &yamlcodec.ZModemConfigDTO{HandshakeTimeout: &zeroDur}},
	} {
		t.Run("encode_"+tc.name, func(t *testing.T) {
			doc := yamlcodec.ConfigDocument{Version: yamlcodec.SchemaVersionV2, ZModem: tc.dto}
			if _, err := yamlcodec.EncodeConfigDocumentYAML(doc); err == nil {
				t.Fatalf("EncodeConfigDocumentYAML(%s) must fail closed", tc.name)
			}
		})
	}
}
