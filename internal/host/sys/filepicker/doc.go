// Package filepicker implements OS-native desktop file selection dialogs across Windows, macOS, Linux, and FreeBSD.
package filepicker

import (
	"context"
	"os/exec"
	"strings"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	"github.com/wentf9/xops-cli/core/domain/security"
	"github.com/wentf9/xops-cli/core/ports"
	"github.com/wentf9/xops-cli/internal/host/sys"
	"github.com/wentf9/xops-cli/internal/i18n"
)

const (
	maxNativePickerOutputBytes uint64 = 1 << 20
	maxNativeDialogTitleBytes         = 128
	defaultDialogTitleFallback        = "Select files to upload"
)

// Spec configures a native OS desktop file picker adapter.
type Spec struct {
	Env        ports.EnvPort
	Process    ports.ProcessPort
	Entropy    ports.Entropy
	LookPath   func(string) (string, error)
	BusAddress string
}

// PickOptions specifies native file dialog parameters.
type PickOptions struct {
	Title       string
	InitialDir  algebraic.Option[pathalg.LocalDir]
	MultiSelect bool
}

// PickResult reports the outcome of a native file picker invocation.
type PickResult struct {
	Paths    []string
	Canceled bool
}

// NativePicker opens OS-native file selection dialogs when a local desktop session is available.
//
//xops:opaque
//xops:failclosed
type NativePicker struct {
	env        ports.EnvPort
	process    ports.ProcessPort
	entropy    ports.Entropy
	lookPath   func(string) (string, error)
	busAddress string
	platform   nativePlatformState
	valid      bool
}

// NewNativePicker creates a validated NativePicker with system defaults for unset ports.
func NewNativePicker(spec Spec) *NativePicker {
	env := spec.Env
	if env == nil {
		env = sys.NewSystemEnv()
	}
	proc := spec.Process
	if proc == nil {
		proc = sys.NewSystemProcess()
	}
	entropy := spec.Entropy
	if entropy == nil {
		entropy = sys.NewCryptoEntropy()
	}
	lookPath := spec.LookPath
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	return &NativePicker{
		env:        env,
		process:    proc,
		entropy:    entropy,
		lookPath:   lookPath,
		busAddress: strings.TrimSpace(spec.BusAddress),
		valid:      true,
	}
}

// HasLocalDesktop reports whether a local interactive desktop session is detected for this picker.
func (p *NativePicker) HasLocalDesktop() bool {
	if p == nil || !p.valid {
		return false
	}
	return HasLocalDesktop(p.env)
}

// PickFiles invokes the platform-native desktop file selection dialog.
func (p *NativePicker) PickFiles(ctx context.Context, opts PickOptions) (PickResult, error) {
	if ctx == nil {
		return PickResult{}, ports.ErrNilContext
	}
	if err := ctx.Err(); err != nil {
		return PickResult{}, err
	}
	if p == nil || !p.valid {
		return PickResult{}, i18n.EF(ports.ErrInvalidArgument, i18n.KeyHostNotInitialized, i18n.Str("component", "NativePicker"))
	}
	if dir, ok := opts.InitialDir.Get(); ok && !dir.IsValid() {
		return PickResult{}, i18n.EF(ports.ErrInvalidArgument, i18n.KeyHostInvalidField, i18n.Str("field", "InitialDir"))
	}
	opts.Title = sanitizeDialogTitle(opts.Title)
	return p.platform.pickFiles(ctx, p, opts)
}

func sanitizeDialogTitle(raw string) string {
	clean := strings.TrimSpace(security.SanitizePromptText(raw))
	if clean == "" {
		return ""
	}
	return strings.TrimSpace(security.TruncateUTF8Bytes(clean, maxNativeDialogTitleBytes))
}
