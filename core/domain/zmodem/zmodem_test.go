package zmodem

import (
	jsonv2 "encoding/json/v2"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
)

func TestEnumsParseMarshalAndFailClosed(t *testing.T) {
	t.Run("OverwriteMode", testOverwriteModeEnum)
	t.Run("FilePickerMode", testFilePickerModeEnum)
	t.Run("Direction", testDirectionEnum)
}

func testOverwriteModeEnum(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want OverwriteMode
		str  string
	}{
		{"ask", OverwriteAsk, "ask"},
		{" ASK ", OverwriteAsk, "ask"},
		{"no_clobber", OverwriteNoClobber, "no_clobber"},
		{"no-clobber", OverwriteNoClobber, "no_clobber"},
		{"noclobber", OverwriteNoClobber, "no_clobber"},
		{"rename", OverwriteRename, "rename"},
		{"force", OverwriteForce, "force"},
		{"resume", OverwriteResume, "resume"},
	} {
		got, err := ParseOverwriteMode(tc.raw)
		if err != nil || got != tc.want || !got.IsValid() || got.IsZero() || got.String() != tc.str {
			t.Fatalf("ParseOverwriteMode(%q) = (%v, %v), want (%v, nil)", tc.raw, got, err, tc.want)
		}
		txt, err := got.MarshalText()
		if err != nil || string(txt) != tc.str {
			t.Fatalf("MarshalText(%v) = (%q, %v)", got, string(txt), err)
		}
		var decoded OverwriteMode
		if err := decoded.UnmarshalText(txt); err != nil || decoded != tc.want {
			t.Fatalf("UnmarshalText(%q) = (%v, %v)", string(txt), decoded, err)
		}
	}
	assertInvalidOverwriteMode(t)
}

func testFilePickerModeEnum(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want FilePickerMode
	}{
		{"auto", FilePickerAuto},
		{"NATIVE", FilePickerNative},
		{" tui ", FilePickerTUI},
		{"prompt", FilePickerPrompt},
	} {
		got, err := ParseFilePickerMode(tc.raw)
		if err != nil || got != tc.want || !got.IsValid() || got.IsZero() {
			t.Fatalf("ParseFilePickerMode(%q) = (%v, %v)", tc.raw, got, err)
		}
		txt, err := got.MarshalText()
		if err != nil || string(txt) != got.String() {
			t.Fatalf("MarshalText(%v) = (%q, %v)", got, string(txt), err)
		}
		var decoded FilePickerMode
		if err := decoded.UnmarshalText(txt); err != nil || decoded != tc.want {
			t.Fatalf("UnmarshalText(%q) = (%v, %v)", string(txt), decoded, err)
		}
	}
	assertInvalidFilePickerMode(t)
}

func testDirectionEnum(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want Direction
		str  string
	}{
		{"send", DirectionSend, "send"},
		{"receive", DirectionReceive, "receive"},
		{"RECV", DirectionReceive, "receive"},
	} {
		got, err := ParseDirection(tc.raw)
		if err != nil || got != tc.want || !got.IsValid() || got.IsZero() || got.String() != tc.str {
			t.Fatalf("ParseDirection(%q) = (%v, %v)", tc.raw, got, err)
		}
		txt, err := got.MarshalText()
		if err != nil || string(txt) != tc.str {
			t.Fatalf("MarshalText(%v) = (%q, %v)", got, string(txt), err)
		}
		var decoded Direction
		if err := decoded.UnmarshalText(txt); err != nil || decoded != tc.want {
			t.Fatalf("UnmarshalText(%q) = (%v, %v)", string(txt), decoded, err)
		}
	}
	assertInvalidDirection(t)
}

func assertInvalidOverwriteMode(t *testing.T) {
	t.Helper()
	var zero OverwriteMode
	if zero.IsValid() || !zero.IsZero() || zero.String() != "invalid" {
		t.Fatalf("zero OverwriteMode must be invalid: %v", zero)
	}
	oor := OverwriteMode(99)
	if oor.IsValid() || oor.IsZero() || oor.String() != "invalid" {
		t.Fatalf("out-of-range OverwriteMode must fail closed without IsZero: %v", oor)
	}
	if _, err := oor.MarshalText(); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("out-of-range MarshalText expected ErrInvalidConfig, got %v", err)
	}
	if _, err := ParseOverwriteMode("overwrite"); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("ParseOverwriteMode(unknown) expected ErrInvalidConfig, got %v", err)
	}
	var nilPtr *OverwriteMode
	if err := nilPtr.UnmarshalText([]byte("ask")); !errors.Is(err, ErrNilReceiver) {
		t.Fatalf("nil UnmarshalText expected ErrNilReceiver, got %v", err)
	}
	cur := OverwriteForce
	if err := cur.UnmarshalText([]byte("bogus")); !errors.Is(err, ErrInvalidConfig) || cur != OverwriteInvalid {
		t.Fatalf("failed UnmarshalText must reset to Invalid: cur=%v err=%v", cur, err)
	}
}

func assertInvalidFilePickerMode(t *testing.T) {
	t.Helper()
	var zero FilePickerMode
	if zero.IsValid() || !zero.IsZero() || zero.String() != "invalid" {
		t.Fatalf("zero FilePickerMode must be invalid: %v", zero)
	}
	oor := FilePickerMode(200)
	if oor.IsValid() || oor.IsZero() || oor.String() != "invalid" {
		t.Fatalf("out-of-range FilePickerMode must fail closed: %v", oor)
	}
	if _, err := oor.MarshalText(); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("out-of-range MarshalText expected ErrInvalidConfig, got %v", err)
	}
	var nilPtr *FilePickerMode
	if err := nilPtr.UnmarshalText([]byte("auto")); !errors.Is(err, ErrNilReceiver) {
		t.Fatalf("nil UnmarshalText expected ErrNilReceiver, got %v", err)
	}
	cur := FilePickerTUI
	if err := cur.UnmarshalText([]byte("gui")); !errors.Is(err, ErrInvalidConfig) || cur != FilePickerInvalid {
		t.Fatalf("failed UnmarshalText must reset to Invalid: cur=%v err=%v", cur, err)
	}
}

func assertInvalidDirection(t *testing.T) {
	t.Helper()
	var zero Direction
	if zero.IsValid() || !zero.IsZero() || zero.String() != "invalid" {
		t.Fatalf("zero Direction must be invalid: %v", zero)
	}
	oor := Direction(77)
	if oor.IsValid() || oor.IsZero() || oor.String() != "invalid" {
		t.Fatalf("out-of-range Direction must fail closed: %v", oor)
	}
	if _, err := oor.MarshalText(); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("out-of-range MarshalText expected ErrInvalidConfig, got %v", err)
	}
	var nilPtr *Direction
	if err := nilPtr.UnmarshalText([]byte("send")); !errors.Is(err, ErrNilReceiver) {
		t.Fatalf("nil UnmarshalText expected ErrNilReceiver, got %v", err)
	}
	cur := DirectionSend
	if err := cur.UnmarshalText([]byte("upload")); !errors.Is(err, ErrInvalidConfig) || cur != DirectionInvalid {
		t.Fatalf("failed UnmarshalText must reset to Invalid: cur=%v err=%v", cur, err)
	}
}

func TestConfigDefaultsBoundsJSONAndFailClosed(t *testing.T) {
	var zero Config
	if zero.IsValid() || !zero.IsZero() || zero.Enabled() || !zero.ConfirmDownload() ||
		zero.Overwrite() != OverwriteInvalid || zero.FilePicker() != FilePickerInvalid ||
		zero.EscapeCtrlChars() || zero.MaxFileSize() != 0 || zero.MaxFiles() != 0 ||
		zero.WindowSize() != 0 || zero.BlockSize() != 0 || !zero.HandshakeTimeout().IsZero() ||
		!zero.IdleTimeout().IsZero() || zero.DownloadDir().IsSome() || zero.Equal(zero) {
		t.Fatalf("zero Config must fail closed: %+v", zero)
	}

	def := DefaultConfig()
	if !def.IsValid() || def.IsZero() || !def.Enabled() || !def.ConfirmDownload() ||
		def.Overwrite() != OverwriteAsk || def.FilePicker() != FilePickerAuto ||
		def.EscapeCtrlChars() || def.MaxFileSize() != DefaultMaxFileSize ||
		def.MaxFiles() != DefaultMaxFiles || def.WindowSize() != 0 || def.BlockSize() != 0 ||
		def.HandshakeTimeout().Std() != DefaultHandshakeTimeout ||
		def.IdleTimeout().Std() != DefaultIdleTimeout || def.DownloadDir().IsSome() {
		t.Fatalf("DefaultConfig mismatch: %+v", def)
	}
	fromDefSpec, err := NewConfig(DefaultConfigSpec())
	if err != nil || !def.Equal(fromDefSpec) {
		t.Fatalf("NewConfig(DefaultConfigSpec()) mismatch: (%+v, %v)", fromDefSpec, err)
	}
	dis := DisabledConfig()
	if !dis.IsValid() || dis.Enabled() || !dis.ConfirmDownload() || dis.Equal(def) {
		t.Fatalf("DisabledConfig mismatch: %+v", dis)
	}

	dlDir, err := pathalg.ParseLocalDir("/tmp/zmodem-dl")
	if err != nil {
		t.Fatalf("ParseLocalDir: %v", err)
	}
	customSpec := ConfigSpec{
		Enabled:          true,
		DownloadDir:      algebraic.Some(dlDir),
		ConfirmDownload:  false,
		Overwrite:        OverwriteResume,
		FilePicker:       FilePickerTUI,
		EscapeCtrlChars:  true,
		MaxFileSize:      1 << 20,
		MaxFiles:         16,
		WindowSize:       65536,
		BlockSize:        4096,
		HandshakeTimeout: algebraic.FromStdDuration(10 * time.Second),
		IdleTimeout:      algebraic.FromStdDuration(2 * time.Minute),
	}
	custom, err := NewConfig(customSpec)
	if err != nil || !custom.IsValid() || custom.ConfirmDownload() {
		t.Fatalf("NewConfig(custom) failed: (%+v, %v)", custom, err)
	}
	rawJSON, err := jsonv2.Marshal(custom)
	if err != nil {
		t.Fatalf("jsonv2.Marshal(custom): %v", err)
	}
	var roundTripped Config
	if err := jsonv2.Unmarshal(rawJSON, &roundTripped); err != nil || !roundTripped.Equal(custom) {
		t.Fatalf("jsonv2.Unmarshal(custom) mismatch: err=%v got=%+v", err, roundTripped)
	}
	if _, err := jsonv2.Marshal(zero); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("Marshal(zero) expected ErrInvalidConfig, got %v", err)
	}
	if err := jsonv2.Unmarshal([]byte("null"), &roundTripped); !errors.Is(err, ErrInvalidConfig) || roundTripped.IsValid() {
		t.Fatalf("Unmarshal(null) expected ErrInvalidConfig and reset: err=%v valid=%v", err, roundTripped.IsValid())
	}
	if err := jsonv2.Unmarshal([]byte(`{"unknown_key":true}`), &roundTripped); err == nil {
		t.Fatal("Unmarshal unknown JSON member must fail closed")
	}

	assertConfigInvalidCases(t)
	assertForgedConfigFailClosed(t)
}

func assertConfigInvalidCases(t *testing.T) {
	t.Helper()
	mutate := func(fn func(*ConfigSpec)) ConfigSpec {
		s := DefaultConfigSpec()
		fn(&s)
		return s
	}
	var zeroDir pathalg.LocalDir
	cases := []struct {
		name string
		spec ConfigSpec
	}{
		{"invalid_download_dir", mutate(func(s *ConfigSpec) { s.DownloadDir = algebraic.Some(zeroDir) })},
		{"invalid_overwrite", mutate(func(s *ConfigSpec) { s.Overwrite = OverwriteInvalid })},
		{"invalid_file_picker", mutate(func(s *ConfigSpec) { s.FilePicker = FilePickerInvalid })},
		{"max_file_size_zero", mutate(func(s *ConfigSpec) { s.MaxFileSize = 0 })},
		{"max_file_size_over", mutate(func(s *ConfigSpec) { s.MaxFileSize = MaxAllowedFileSize + 1 })},
		{"max_files_zero", mutate(func(s *ConfigSpec) { s.MaxFiles = 0 })},
		{"max_files_over", mutate(func(s *ConfigSpec) { s.MaxFiles = MaxAllowedFiles + 1 })},
		{"window_below_min", mutate(func(s *ConfigSpec) { s.WindowSize = MinWindowSize - 1 })},
		{"window_above_max", mutate(func(s *ConfigSpec) { s.WindowSize = MaxWindowSize + 1 })},
		{"block_below_min", mutate(func(s *ConfigSpec) { s.BlockSize = MinBlockSize - 1 })},
		{"block_above_max", mutate(func(s *ConfigSpec) { s.BlockSize = MaxBlockSize + 1 })},
		{"handshake_zero", mutate(func(s *ConfigSpec) { s.HandshakeTimeout = algebraic.ZeroDuration() })},
		{"handshake_too_short", mutate(func(s *ConfigSpec) { s.HandshakeTimeout = algebraic.FromStdDuration(MinTimeout - time.Millisecond) })},
		{"handshake_too_long", mutate(func(s *ConfigSpec) { s.HandshakeTimeout = algebraic.FromStdDuration(MaxHandshakeTimeout + time.Second) })},
		{"idle_zero", mutate(func(s *ConfigSpec) { s.IdleTimeout = algebraic.ZeroDuration() })},
		{"idle_too_short", mutate(func(s *ConfigSpec) { s.IdleTimeout = algebraic.FromStdDuration(MinTimeout - time.Millisecond) })},
		{"idle_too_long", mutate(func(s *ConfigSpec) { s.IdleTimeout = algebraic.FromStdDuration(MaxIdleTimeout + time.Second) })},
	}
	for _, tc := range cases {
		if _, err := NewConfig(tc.spec); !errors.Is(err, ErrInvalidConfig) {
			t.Fatalf("NewConfig(%s) expected ErrInvalidConfig, got %v", tc.name, err)
		}
	}
}

func assertForgedConfigFailClosed(t *testing.T) {
	t.Helper()
	forged := Config{
		enabled:          true,
		overwrite:        OverwriteAsk,
		filePicker:       FilePickerAuto,
		maxFileSize:      MaxAllowedFileSize + 1,
		maxFiles:         1,
		handshakeTimeout: DefaultHandshakeTimeoutDuration(),
		idleTimeout:      DefaultIdleTimeoutDuration(),
		valid:            true,
	}
	if forged.IsValid() || forged.Enabled() || !forged.ConfirmDownload() {
		t.Fatalf("forged oversized Config must fail closed: %+v", forged)
	}
}

func TestSessionOverrideAndCheckResumeOffset(t *testing.T) {
	var zeroOv SessionOverride
	if zeroOv.IsValid() || !zeroOv.IsZero() || zeroOv.IsEmpty() || zeroOv.ExplicitEnabled() || zeroOv.ExplicitDisabled() {
		t.Fatalf("zero SessionOverride must fail closed: %+v", zeroOv)
	}
	emptyOv, err := NewSessionOverride(SessionOverrideSpec{})
	if err != nil || !emptyOv.IsValid() || !emptyOv.IsEmpty() || emptyOv.ExplicitEnabled() || emptyOv.ExplicitDisabled() {
		t.Fatalf("empty SessionOverride mismatch: (%+v, %v)", emptyOv, err)
	}
	dlDir, _ := pathalg.ParseLocalDir("/tmp/override-dl")
	ov, err := NewSessionOverride(SessionOverrideSpec{
		Enabled:         algebraic.Some(true),
		DownloadDir:     algebraic.Some(dlDir),
		ConfirmDownload: algebraic.Some(false),
		Overwrite:       algebraic.Some(OverwriteRename),
		FilePicker:      algebraic.Some(FilePickerPrompt),
		EscapeCtrlChars: algebraic.Some(true),
	})
	if err != nil || !ov.ExplicitEnabled() || ov.ExplicitDisabled() || ov.IsEmpty() {
		t.Fatalf("NewSessionOverride mismatch: (%+v, %v)", ov, err)
	}
	merged, err := DisabledConfig().ApplyOverride(ov)
	if err != nil || !merged.Enabled() || merged.ConfirmDownload() || merged.Overwrite() != OverwriteRename ||
		merged.FilePicker() != FilePickerPrompt || !merged.EscapeCtrlChars() {
		t.Fatalf("ApplyOverride mismatch: (%+v, %v)", merged, err)
	}
	if gotDir, ok := merged.DownloadDir().Get(); !ok || !gotDir.Equal(dlDir) {
		t.Fatalf("ApplyOverride DownloadDir mismatch: (%v, %v)", gotDir, ok)
	}
	if _, err := DefaultConfig().ApplyOverride(zeroOv); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("ApplyOverride(zeroOv) expected ErrInvalidConfig, got %v", err)
	}
	if _, err := (Config{}).ApplyOverride(ov); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("zero.ApplyOverride expected ErrInvalidConfig, got %v", err)
	}

	var zeroDir pathalg.LocalDir
	if _, err := NewSessionOverride(SessionOverrideSpec{DownloadDir: algebraic.Some(zeroDir)}); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("invalid DownloadDir override expected ErrInvalidConfig, got %v", err)
	}
	if _, err := NewSessionOverride(SessionOverrideSpec{Overwrite: algebraic.Some(OverwriteInvalid)}); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("invalid Overwrite override expected ErrInvalidConfig, got %v", err)
	}
	if _, err := NewSessionOverride(SessionOverrideSpec{FilePicker: algebraic.Some(FilePickerInvalid)}); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("invalid FilePicker override expected ErrInvalidConfig, got %v", err)
	}

	if off, err := CheckResumeOffset(0); err != nil || off != 0 {
		t.Fatalf("CheckResumeOffset(0) = (%d, %v)", off, err)
	}
	if off, err := CheckResumeOffset(math.MaxUint32); err != nil || off != math.MaxUint32 {
		t.Fatalf("CheckResumeOffset(MaxUint32) = (%d, %v)", off, err)
	}
	if _, err := CheckResumeOffset(uint64(math.MaxUint32) + 1); !errors.Is(err, ErrResumeOffsetOverflow) {
		t.Fatalf("CheckResumeOffset(4GiB) expected ErrResumeOffsetOverflow, got %v", err)
	}
	if _, err := CheckResumeOffset(math.MaxUint64); !errors.Is(err, ErrResumeOffsetOverflow) {
		t.Fatalf("CheckResumeOffset(MaxUint64) expected ErrResumeOffsetOverflow, got %v", err)
	}
}

func TestSanitizeRemoteFilenameDisplaySafeNameAndFileMeta(t *testing.T) {
	for _, valid := range []string{"report.pdf", "my archive (1).tar.gz", "测试日志_2026.log", ".bashrc"} {
		dest, err := SanitizeRemoteFilename(valid, pathalg.LocalPathFlavorWindows)
		if err != nil || !dest.IsValid() || dest.Depth() != 1 || dest.String() != valid {
			t.Fatalf("SanitizeRemoteFilename(%q, windows) failed: (%v, %v)", valid, dest, err)
		}
	}

	if _, err := SanitizeRemoteFilename("ok.txt", pathalg.LocalPathFlavorInvalid); !errors.Is(err, ErrInvalidFilename) {
		t.Fatalf("invalid flavor expected ErrInvalidFilename, got %v", err)
	}
	universalRejects := []string{
		"",
		"   ",
		"\t",
		".",
		"..",
		"../evil",
		"sub/file.txt",
		`sub\file.txt`,
		"/etc/passwd",
		"bad\x00name",
		"bad\x07bell",
		"bad\nline",
		"bad\rline",
		"bad\x1b[31mred",
		"bad\x7fdel",
		"bad\u009bcsi",
		"bad\u202espf.exe",
		"bad\u2066lri.txt",
		string([]byte{0xff, 0xfe}),
		strings.Repeat("a", pathalg.MaxComponentBytes+1),
	}
	for _, bad := range universalRejects {
		for _, fl := range []pathalg.LocalPathFlavor{pathalg.LocalPathFlavorWindows, pathalg.LocalPathFlavorPOSIX} {
			if _, err := SanitizeRemoteFilename(bad, fl); !errors.Is(err, ErrInvalidFilename) {
				t.Fatalf("SanitizeRemoteFilename(%q, %v) expected ErrInvalidFilename, got %v", bad, fl, err)
			}
		}
	}

	winOnlyRejects := []string{
		"CON", "con.txt", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$",
		"COM1", "COM9.log", "LPT1", "COM\u00b9", "LPT\u00b3.txt",
		"trailing.", "trailing ", "ads:stream", "star*", "q?", `quote"`, "lt<", "gt>", "pipe|",
	}
	for _, name := range winOnlyRejects {
		if _, err := SanitizeRemoteFilename(name, pathalg.LocalPathFlavorWindows); !errors.Is(err, ErrInvalidFilename) {
			t.Fatalf("SanitizeRemoteFilename(%q, windows) expected ErrInvalidFilename, got %v", name, err)
		}
	}
	if dest, err := SanitizeRemoteFilename("CON", pathalg.LocalPathFlavorPOSIX); err != nil || dest.String() != "CON" {
		t.Fatalf("POSIX flavor must allow CON: (%v, %v)", dest, err)
	}

	if got := DisplaySafeName("\x1b[31mhello\x1b[0m\u202e.txt"); got != "hello.txt" {
		t.Fatalf("DisplaySafeName ANSI/Bidi strip mismatch: %q", got)
	}
	if got := DisplaySafeName("\x1b]0;spoof\x07\x1b[2J   "); got != "<unnamed>" {
		t.Fatalf("DisplaySafeName empty fallback mismatch: %q", got)
	}
	if got := DisplaySafeName(strings.Repeat("x", MaxDisplayNameBytes+50)); len(got) != MaxDisplayNameBytes {
		t.Fatalf("DisplaySafeName length bound mismatch: len=%d", len(got))
	}

	assertFileMetaContract(t)
}

func assertFileMetaContract(t *testing.T) {
	t.Helper()
	var zero FileMeta
	if zero.IsValid() || !zero.IsZero() || zero.Name().IsValid() || zero.RawName() != "" ||
		zero.DisplayName() != "<unnamed>" || zero.Size().IsSome() || zero.ModTime().IsSome() ||
		zero.Mode().IsSome() || zero.RemainingFiles().IsSome() || zero.RemainingBytes().IsSome() || zero.Equal(zero) {
		t.Fatalf("zero FileMeta must fail closed: %+v", zero)
	}

	name, err := SanitizeRemoteFilename("payload.bin", pathalg.LocalPathFlavorWindows)
	if err != nil {
		t.Fatalf("SanitizeRemoteFilename: %v", err)
	}
	mt := time.Date(2026, 4, 15, 10, 20, 30, 0, time.FixedZone("UTC+8", 8*3600))
	meta, err := NewFileMeta(FileMetaSpec{
		Name:           name,
		RawName:        "\x1b[31mpayload.bin\x1b[0m",
		Size:           algebraic.Some(uint64(4096)),
		ModTime:        algebraic.Some(mt),
		Mode:           algebraic.Some(uint32(0o644)),
		RemainingFiles: algebraic.Some(uint32(2)),
		RemainingBytes: algebraic.Some(uint64(8192)),
	})
	if err != nil || !meta.IsValid() || meta.DisplayName() != "payload.bin" {
		t.Fatalf("NewFileMeta failed: (%+v, %v)", meta, err)
	}
	if gotMT, ok := meta.ModTime().Get(); !ok || gotMT.Location() != time.UTC || !gotMT.Equal(mt) {
		t.Fatalf("FileMeta.ModTime must normalize to UTC: (%v, %v)", gotMT, ok)
	}

	nested, _ := pathalg.ParseLocalRootedDest("dir/file.bin")
	if _, err := NewFileMeta(FileMetaSpec{Name: nested}); !errors.Is(err, ErrInvalidFilename) {
		t.Fatalf("multi-segment Name expected ErrInvalidFilename, got %v", err)
	}
	if _, err := NewFileMeta(FileMetaSpec{Name: name, RawName: strings.Repeat("a", MaxRawFilenameBytes+1)}); !errors.Is(err, ErrInvalidFilename) {
		t.Fatalf("oversized RawName expected ErrInvalidFilename, got %v", err)
	}
	if _, err := NewFileMeta(FileMetaSpec{Name: name, ModTime: algebraic.Some(time.Time{})}); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("zero ModTime expected ErrInvalidConfig, got %v", err)
	}
}

func TestAllSentinelsDistinctAndLocalized(t *testing.T) {
	sentinels := []error{
		ErrInvalidConfig,
		ErrInvalidFilename,
		ErrDisabled,
		ErrAborted,
		ErrProtocol,
		ErrChecksum,
		ErrTimeout,
		ErrRejected,
		ErrNoFilesSelected,
		ErrUnsupportedDirectTTY,
		ErrLimitExceeded,
		ErrResumeOffsetOverflow,
	}
	for i, s := range sentinels {
		if s == nil || strings.TrimSpace(s.Error()) == "" {
			t.Fatalf("sentinel[%d] must be non-nil with non-empty message", i)
		}
		for j := i + 1; j < len(sentinels); j++ {
			if errors.Is(s, sentinels[j]) {
				t.Fatalf("sentinels[%d] (%v) and [%d] (%v) must be distinct", i, s, j, sentinels[j])
			}
		}
	}
}
