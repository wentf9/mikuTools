package ports_test

import (
	jsonv2 "encoding/json/v2"
	"errors"
	"strings"
	"testing"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	"github.com/wentf9/xops-cli/core/domain/zmodem"
	"github.com/wentf9/xops-cli/core/ports"
)

func TestFilePickerBackendAndCaps(t *testing.T) {
	var zero ports.FilePickerBackend
	if zero.IsValid() || !zero.IsZero() || zero.String() != "invalid" {
		t.Fatalf("zero FilePickerBackend must fail closed: %v", zero)
	}
	for _, tc := range []struct {
		raw  string
		want ports.FilePickerBackend
	}{
		{"native", ports.FilePickerBackendNative},
		{"tui", ports.FilePickerBackendTUI},
		{"prompt", ports.FilePickerBackendPrompt},
	} {
		got, err := ports.ParseFilePickerBackend(tc.raw)
		if err != nil || got != tc.want || !got.IsValid() || got.IsZero() || got.String() != tc.raw {
			t.Fatalf("ParseFilePickerBackend(%q) = (%v, %v)", tc.raw, got, err)
		}
		txt, err := got.MarshalText()
		if err != nil || string(txt) != tc.raw {
			t.Fatalf("MarshalText(%v) = (%q, %v)", got, string(txt), err)
		}
		var dec ports.FilePickerBackend
		if err := dec.UnmarshalText(txt); err != nil || dec != tc.want {
			t.Fatalf("UnmarshalText(%q) = (%v, %v)", string(txt), dec, err)
		}
	}
	if _, err := ports.ParseFilePickerBackend("auto"); !errors.Is(err, ports.ErrInvalidArgument) {
		t.Fatalf("ParseFilePickerBackend(auto) expected ErrInvalidArgument, got %v", err)
	}
	var nilPtr *ports.FilePickerBackend
	if err := nilPtr.UnmarshalText([]byte("tui")); !errors.Is(err, ports.ErrNilReceiver) {
		t.Fatalf("nil UnmarshalText expected ErrNilReceiver, got %v", err)
	}
	cur := ports.FilePickerBackendNative
	if err := cur.UnmarshalText([]byte("bogus")); !errors.Is(err, ports.ErrInvalidArgument) || cur != ports.FilePickerBackendInvalid {
		t.Fatalf("failed UnmarshalText must reset to Invalid: cur=%v err=%v", cur, err)
	}

	noneCaps := ports.FilePickerCaps{}
	if noneCaps.Any() || noneCaps.Supports(zmodem.FilePickerAuto) || noneCaps.Supports(zmodem.FilePickerInvalid) {
		t.Fatalf("empty FilePickerCaps must fail closed: %+v", noneCaps)
	}
	tuiOnly := ports.FilePickerCaps{TUI: true}
	if !tuiOnly.Any() || !tuiOnly.Supports(zmodem.FilePickerAuto) || !tuiOnly.Supports(zmodem.FilePickerTUI) ||
		tuiOnly.Supports(zmodem.FilePickerNative) || tuiOnly.Supports(zmodem.FilePickerPrompt) ||
		tuiOnly.Supports(zmodem.FilePickerInvalid) {
		t.Fatalf("tuiOnly FilePickerCaps.Supports mismatch: %+v", tuiOnly)
	}
}

func TestFilePickerRequestValidationJSONAndFailClosed(t *testing.T) {
	var zero ports.FilePickerRequest
	if zero.IsValid() || !zero.IsZero() || zero.Title() != "" || zero.HostLabel() != "" ||
		zero.InitialDir().IsSome() || zero.MultiSelect() || zero.PreferredMode().IsValid() ||
		zero.MaxFiles() != 0 || zero.Equal(zero) {
		t.Fatalf("zero FilePickerRequest must fail closed: %+v", zero)
	}

	initDir, err := pathalg.ParseLocalDir("/home/alice/work")
	if err != nil {
		t.Fatalf("ParseLocalDir: %v", err)
	}
	req, err := ports.NewFilePickerRequest(ports.FilePickerRequestSpec{
		Title:         " Select files ",
		InitialDir:    algebraic.Some(initDir),
		MultiSelect:   true,
		PreferredMode: zmodem.FilePickerAuto,
		HostLabel:     " prod-web-01 ",
		MaxFiles:      64,
	})
	if err != nil || !req.IsValid() || req.IsZero() {
		t.Fatalf("NewFilePickerRequest failed: (%+v, %v)", req, err)
	}
	if req.Title() != "Select files" || req.HostLabel() != "prod-web-01" ||
		!req.MultiSelect() || req.PreferredMode() != zmodem.FilePickerAuto || req.MaxFiles() != 64 {
		t.Fatalf("FilePickerRequest getters mismatch: %+v", req)
	}
	if gotDir, ok := req.InitialDir().Get(); !ok || !gotDir.Equal(initDir) {
		t.Fatalf("InitialDir mismatch: (%v, %v)", gotDir, ok)
	}

	raw, err := jsonv2.Marshal(req)
	if err != nil {
		t.Fatalf("jsonv2.Marshal(req): %v", err)
	}
	var dec ports.FilePickerRequest
	if err := jsonv2.Unmarshal(raw, &dec); err != nil || !dec.Equal(req) {
		t.Fatalf("jsonv2.Unmarshal(req) mismatch: err=%v dec=%+v", err, dec)
	}
	if _, err := jsonv2.Marshal(zero); !errors.Is(err, ports.ErrInvalidArgument) {
		t.Fatalf("Marshal(zero) expected ErrInvalidArgument, got %v", err)
	}
	if err := jsonv2.Unmarshal([]byte("null"), &dec); !errors.Is(err, ports.ErrInvalidArgument) || dec.IsValid() {
		t.Fatalf("Unmarshal(null) expected ErrInvalidArgument and reset: err=%v", err)
	}
	if err := jsonv2.Unmarshal([]byte(`{"preferred_mode":"auto","unknown":1}`), &dec); err == nil {
		t.Fatal("Unmarshal unknown JSON member must fail closed")
	}

	var zeroDir pathalg.LocalDir
	badSpecs := []struct {
		name string
		spec ports.FilePickerRequestSpec
	}{
		{"missing_preferred_mode", ports.FilePickerRequestSpec{}},
		{"blank_title", ports.FilePickerRequestSpec{Title: "   ", PreferredMode: zmodem.FilePickerAuto}},
		{"control_title", ports.FilePickerRequestSpec{Title: "bad\x1b[31m", PreferredMode: zmodem.FilePickerAuto}},
		{"bidi_title", ports.FilePickerRequestSpec{Title: "bad\u202e", PreferredMode: zmodem.FilePickerAuto}},
		{"oversized_title", ports.FilePickerRequestSpec{Title: strings.Repeat("a", 129), PreferredMode: zmodem.FilePickerAuto}},
		{"blank_host_label", ports.FilePickerRequestSpec{HostLabel: "  ", PreferredMode: zmodem.FilePickerAuto}},
		{"control_host_label", ports.FilePickerRequestSpec{HostLabel: "h\n1", PreferredMode: zmodem.FilePickerAuto}},
		{"invalid_initial_dir", ports.FilePickerRequestSpec{InitialDir: algebraic.Some(zeroDir), PreferredMode: zmodem.FilePickerAuto}},
		{"max_files_overflow", ports.FilePickerRequestSpec{MultiSelect: true, MaxFiles: zmodem.MaxAllowedFiles + 1, PreferredMode: zmodem.FilePickerAuto}},
		{"single_select_max_files_gt1", ports.FilePickerRequestSpec{MultiSelect: false, MaxFiles: 2, PreferredMode: zmodem.FilePickerAuto}},
	}
	for _, tc := range badSpecs {
		if _, err := ports.NewFilePickerRequest(tc.spec); !errors.Is(err, ports.ErrInvalidArgument) {
			t.Fatalf("NewFilePickerRequest(%s) expected ErrInvalidArgument, got %v", tc.name, err)
		}
	}
}

func TestFilePickerResultValidationDedupCopyAndJSON(t *testing.T) {
	var zero ports.FilePickerResult
	if zero.IsValid() || !zero.IsZero() || zero.Backend().IsValid() || len(zero.Paths()) != 0 || zero.Equal(zero) {
		t.Fatalf("zero FilePickerResult must fail closed: %+v", zero)
	}

	p1, err := pathalg.ParseLocalSourcePath("/tmp/a.bin")
	if err != nil {
		t.Fatalf("ParseLocalSourcePath(a): %v", err)
	}
	p2, err := pathalg.ParseLocalSourcePath("/tmp/b.bin")
	if err != nil {
		t.Fatalf("ParseLocalSourcePath(b): %v", err)
	}
	res, err := ports.NewFilePickerResult(ports.FilePickerResultSpec{
		Backend: ports.FilePickerBackendNative,
		Paths:   []pathalg.LocalSourcePath{p1, p2, p1},
	})
	if err != nil || !res.IsValid() || res.IsZero() || res.Backend() != ports.FilePickerBackendNative {
		t.Fatalf("NewFilePickerResult failed: (%+v, %v)", res, err)
	}
	paths := res.Paths()
	if len(paths) != 2 || !paths[0].Equal(p1) || !paths[1].Equal(p2) {
		t.Fatalf("deduplicated Paths mismatch: %+v", paths)
	}
	paths[0] = p2
	if !res.Paths()[0].Equal(p1) {
		t.Fatal("FilePickerResult.Paths() must return a defensive copy")
	}

	raw, err := jsonv2.Marshal(res)
	if err != nil {
		t.Fatalf("jsonv2.Marshal(res): %v", err)
	}
	var dec ports.FilePickerResult
	if err := jsonv2.Unmarshal(raw, &dec); err != nil || !dec.Equal(res) {
		t.Fatalf("jsonv2.Unmarshal(res) mismatch: err=%v dec=%+v", err, dec)
	}
	if _, err := jsonv2.Marshal(zero); !errors.Is(err, ports.ErrInvalidArgument) {
		t.Fatalf("Marshal(zero) expected ErrInvalidArgument, got %v", err)
	}
	if err := jsonv2.Unmarshal([]byte("null"), &dec); !errors.Is(err, ports.ErrInvalidArgument) || dec.IsValid() {
		t.Fatalf("Unmarshal(null) expected ErrInvalidArgument and reset: err=%v", err)
	}

	var zeroPath pathalg.LocalSourcePath
	for _, tc := range []struct {
		name string
		spec ports.FilePickerResultSpec
	}{
		{"invalid_backend", ports.FilePickerResultSpec{Paths: []pathalg.LocalSourcePath{p1}}},
		{"empty_paths", ports.FilePickerResultSpec{Backend: ports.FilePickerBackendPrompt}},
		{"invalid_path_elem", ports.FilePickerResultSpec{Backend: ports.FilePickerBackendTUI, Paths: []pathalg.LocalSourcePath{p1, zeroPath}}},
	} {
		if _, err := ports.NewFilePickerResult(tc.spec); !errors.Is(err, ports.ErrInvalidArgument) {
			t.Fatalf("NewFilePickerResult(%s) expected ErrInvalidArgument, got %v", tc.name, err)
		}
	}
}
