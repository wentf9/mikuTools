package ports

import (
	"context"
	"encoding"
	"slices"
	"strings"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	"github.com/wentf9/xops-cli/core/domain/zmodem"
)

var (
	_ encoding.TextAppender    = FilePickerBackend(0)
	_ encoding.TextMarshaler   = FilePickerBackend(0)
	_ encoding.TextUnmarshaler = (*FilePickerBackend)(nil)
)

// FilePickerBackend identifies which progressive local file picker tier served a PickFiles call.
//
//xops:opaque
//xops:failclosed
type FilePickerBackend uint8

const (
	FilePickerBackendInvalid FilePickerBackend = iota
	FilePickerBackendNative
	FilePickerBackendTUI
	FilePickerBackendPrompt
)

func ParseFilePickerBackend(s string) (FilePickerBackend, error) { return ep[FilePickerBackend](s) }
func (b FilePickerBackend) IsValid() bool {
	return inEnumRange(b, FilePickerBackendNative, FilePickerBackendPrompt)
}
func (b FilePickerBackend) IsZero() bool { return b == FilePickerBackendInvalid }
func (b FilePickerBackend) String() string {
	names := [FilePickerBackendPrompt + 1]string{
		FilePickerBackendInvalid: "invalid",
		FilePickerBackendNative:  "native",
		FilePickerBackendTUI:     "tui",
		FilePickerBackendPrompt:  "prompt",
	}
	return lookupKeyedName(uint8(b), names[:])
}
func (b FilePickerBackend) AppendText(dst []byte) ([]byte, error) { return ea(dst, b) }
func (b FilePickerBackend) MarshalText() ([]byte, error)          { return b.AppendText(nil) }
func (b *FilePickerBackend) UnmarshalText(t []byte) error         { return eu(b, t) }

// FilePickerCaps advertises which file picker tiers are available in the current environment.
type FilePickerCaps struct {
	NativeDesktop bool `json:"native_desktop"`
	TUI           bool `json:"tui"`
	Prompt        bool `json:"prompt"`
}

func (c FilePickerCaps) Any() bool {
	return c.NativeDesktop || c.TUI || c.Prompt
}

func (c FilePickerCaps) Supports(mode zmodem.FilePickerMode) bool {
	switch mode {
	case zmodem.FilePickerAuto:
		return c.Any()
	case zmodem.FilePickerNative:
		return c.NativeDesktop
	case zmodem.FilePickerTUI:
		return c.TUI
	case zmodem.FilePickerPrompt:
		return c.Prompt
	default:
		return false
	}
}

type FilePickerRequestSpec struct {
	Title         string                             `json:"title,omitzero"`
	InitialDir    algebraic.Option[pathalg.LocalDir] `json:"initial_dir,omitzero"`
	MultiSelect   bool                               `json:"multi_select,omitzero"`
	PreferredMode zmodem.FilePickerMode              `json:"preferred_mode"`
	HostLabel     string                             `json:"host_label,omitzero"`
	MaxFiles      uint32                             `json:"max_files,omitzero"`
}

// FilePickerRequest is a validated, immutable request to pick local files for upload.
//
//xops:opaque
//xops:failclosed
type FilePickerRequest struct {
	title         string
	initialDir    algebraic.Option[pathalg.LocalDir]
	multiSelect   bool
	preferredMode zmodem.FilePickerMode
	hostLabel     string
	maxFiles      uint32
	valid         bool
}

func NewFilePickerRequest(spec FilePickerRequestSpec) (FilePickerRequest, error) {
	if !spec.PreferredMode.IsValid() {
		return FilePickerRequest{}, domi18n.EF(ErrInvalidArgument, domi18n.KeyCommonFieldRequired, domi18n.Str("field", "preferred_mode"))
	}
	title, err := validateOptionalPickerToken(spec.Title, "title")
	if err != nil {
		return FilePickerRequest{}, err
	}
	hostLabel, err := validateOptionalPickerToken(spec.HostLabel, "host_label")
	if err != nil {
		return FilePickerRequest{}, err
	}
	if dir, ok := spec.InitialDir.Get(); ok && !dir.IsValid() {
		return FilePickerRequest{}, fieldErr(ErrInvalidArgument, "initial_dir")
	}
	if spec.MaxFiles > zmodem.MaxAllowedFiles {
		return FilePickerRequest{}, fieldErr(ErrInvalidArgument, "max_files")
	}
	if !spec.MultiSelect && spec.MaxFiles > 1 {
		return FilePickerRequest{}, fieldErr(ErrInvalidArgument, "max_files")
	}
	return FilePickerRequest{
		title:         title,
		initialDir:    spec.InitialDir,
		multiSelect:   spec.MultiSelect,
		preferredMode: spec.PreferredMode,
		hostLabel:     hostLabel,
		maxFiles:      spec.MaxFiles,
		valid:         true,
	}, nil
}

func validateOptionalPickerToken(raw, field string) (string, error) {
	if raw == "" {
		return "", nil
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(raw) > maxPortTokenLen || hasForbiddenControl(raw) {
		return "", fieldErr(ErrInvalidArgument, field)
	}
	return trimmed, nil
}

func (r FilePickerRequest) IsValid() bool {
	if !r.valid || !r.preferredMode.IsValid() {
		return false
	}
	if r.title != "" && (strings.TrimSpace(r.title) == "" || len(r.title) > maxPortTokenLen || hasForbiddenControl(r.title)) {
		return false
	}
	if r.hostLabel != "" && (strings.TrimSpace(r.hostLabel) == "" || len(r.hostLabel) > maxPortTokenLen || hasForbiddenControl(r.hostLabel)) {
		return false
	}
	if dir, ok := r.initialDir.Get(); ok && !dir.IsValid() {
		return false
	}
	if r.maxFiles > zmodem.MaxAllowedFiles || (!r.multiSelect && r.maxFiles > 1) {
		return false
	}
	return true
}

func (r FilePickerRequest) IsZero() bool      { return !r.IsValid() }
func (r FilePickerRequest) Title() string     { return algebraic.OrZero(r.IsValid(), r.title) }
func (r FilePickerRequest) HostLabel() string { return algebraic.OrZero(r.IsValid(), r.hostLabel) }
func (r FilePickerRequest) InitialDir() algebraic.Option[pathalg.LocalDir] {
	return algebraic.OrZero(r.IsValid(), r.initialDir)
}
func (r FilePickerRequest) MultiSelect() bool { return r.IsValid() && r.multiSelect }
func (r FilePickerRequest) PreferredMode() zmodem.FilePickerMode {
	return algebraic.OrZero(r.IsValid(), r.preferredMode)
}
func (r FilePickerRequest) MaxFiles() uint32 { return algebraic.OrZero(r.IsValid(), r.maxFiles) }

func (r FilePickerRequest) Equal(o FilePickerRequest) bool {
	return r.IsValid() && o.IsValid() &&
		r.title == o.title &&
		optEqualFunc(r.initialDir, o.initialDir, pathalg.LocalDir.Equal) &&
		r.multiSelect == o.multiSelect &&
		r.preferredMode == o.preferredMode &&
		r.hostLabel == o.hostLabel &&
		r.maxFiles == o.maxFiles
}

func (r FilePickerRequest) MarshalJSONTo(e jEnc) error {
	return enc(e, r.IsValid(), FilePickerRequestSpec{
		Title:         r.title,
		InitialDir:    r.initialDir,
		MultiSelect:   r.multiSelect,
		PreferredMode: r.preferredMode,
		HostLabel:     r.hostLabel,
		MaxFiles:      r.maxFiles,
	})
}

func (r *FilePickerRequest) UnmarshalJSONFrom(c jDec) error {
	if r == nil || c == nil {
		return ErrNilReceiver
	}
	*r = FilePickerRequest{}
	var w FilePickerRequestSpec
	if err := decodeWire(c, &w); err != nil {
		return err
	}
	v, err := NewFilePickerRequest(w)
	if err != nil {
		return err
	}
	*r = v
	return nil
}

type FilePickerResultSpec struct {
	Backend FilePickerBackend         `json:"backend"`
	Paths   []pathalg.LocalSourcePath `json:"paths"`
}

// FilePickerResult holds the validated, deduplicated local file paths chosen by the operator.
//
//xops:opaque
//xops:failclosed
type FilePickerResult struct {
	backend FilePickerBackend
	paths   []pathalg.LocalSourcePath
	valid   bool
}

func NewFilePickerResult(spec FilePickerResultSpec) (FilePickerResult, error) {
	if !spec.Backend.IsValid() {
		return FilePickerResult{}, fieldErr(ErrInvalidArgument, "backend")
	}
	if len(spec.Paths) == 0 {
		return FilePickerResult{}, domi18n.EF(ErrInvalidArgument, domi18n.KeyCommonFieldEmpty, domi18n.Str("field", "paths"))
	}
	if len(spec.Paths) > int(zmodem.MaxAllowedFiles) {
		return FilePickerResult{}, domi18n.EF(
			ErrInvalidArgument,
			domi18n.KeyCommonCountLimit,
			domi18n.Str("kind", "paths"),
			domi18n.Int("count", len(spec.Paths)),
			domi18n.Int("limit", int(zmodem.MaxAllowedFiles)),
		)
	}
	seen := make(map[string]bool, len(spec.Paths))
	out := make([]pathalg.LocalSourcePath, 0, len(spec.Paths))
	for i, p := range spec.Paths {
		if !p.IsValid() {
			return FilePickerResult{}, domi18n.EF(ErrInvalidArgument, domi18n.KeyCommonIndexInvalid, domi18n.Str("field", "paths"), domi18n.Int("index", i))
		}
		key := p.String()
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, p)
	}
	return FilePickerResult{
		backend: spec.Backend,
		paths:   slices.Clip(out),
		valid:   true,
	}, nil
}

func (r FilePickerResult) IsValid() bool {
	if !r.valid || !r.backend.IsValid() || len(r.paths) == 0 || len(r.paths) > int(zmodem.MaxAllowedFiles) {
		return false
	}
	for _, p := range r.paths {
		if !p.IsValid() {
			return false
		}
	}
	return true
}

func (r FilePickerResult) IsZero() bool { return !r.IsValid() }
func (r FilePickerResult) Backend() FilePickerBackend {
	return algebraic.OrZero(r.IsValid(), r.backend)
}
func (r FilePickerResult) Paths() []pathalg.LocalSourcePath {
	if !r.IsValid() {
		return nil
	}
	return slices.Clone(r.paths)
}

func (r FilePickerResult) Equal(o FilePickerResult) bool {
	if !r.IsValid() || !o.IsValid() || r.backend != o.backend || len(r.paths) != len(o.paths) {
		return false
	}
	for i := range r.paths {
		if !r.paths[i].Equal(o.paths[i]) {
			return false
		}
	}
	return true
}

func (r FilePickerResult) MarshalJSONTo(e jEnc) error {
	return enc(e, r.IsValid(), FilePickerResultSpec{
		Backend: r.backend,
		Paths:   r.paths,
	})
}

func (r *FilePickerResult) UnmarshalJSONFrom(c jDec) error {
	if r == nil || c == nil {
		return ErrNilReceiver
	}
	*r = FilePickerResult{}
	var w FilePickerResultSpec
	if err := decodeWire(c, &w); err != nil {
		return err
	}
	v, err := NewFilePickerResult(w)
	if err != nil {
		return err
	}
	*r = v
	return nil
}

// FilePickerPort provides progressive local file selection (native desktop -> TUI -> prompt)
// for interactive ZMODEM upload triggers. Must remain nil in MCP / headless agent runtimes.
type FilePickerPort interface {
	Capabilities() FilePickerCaps
	PickFiles(ctx context.Context, req FilePickerRequest) (FilePickerResult, error)
}
