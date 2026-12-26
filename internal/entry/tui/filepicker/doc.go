// Package filepicker implements a pure-Go Bubble Tea terminal file browser for local upload selection.
package filepicker

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/wentf9/xops-cli/core/domain/algebraic"
	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	"github.com/wentf9/xops-cli/core/domain/zmodem"
	"github.com/wentf9/xops-cli/internal/entry/tui/internal/tuiview"
	"github.com/wentf9/xops-cli/internal/i18n"
	"github.com/wentf9/xops-cli/internal/termstyle"
)

const (
	defaultPickerWidth   = 96
	defaultPickerHeight  = 24
	maxInputLineRunes    = 512
	defaultChromeRows    = 7
	minVisibleListRows   = 4
	defaultFileSizeWidth = 10
)

var (
	ErrNilContext    = i18n.Sentinel(i18n.KeyTUINilContext)
	ErrInvalidConfig = i18n.Sentinel(i18n.KeyTUIInvalidConfig)
)

// Entry describes one local directory item exposed by LocalBrowser.
type Entry struct {
	Name    string
	Size    int64
	Mode    fs.FileMode
	ModTime time.Time
}

func (e Entry) IsDir() bool     { return e.Mode.IsDir() }
func (e Entry) IsSymlink() bool { return e.Mode&fs.ModeSymlink != 0 }
func (e Entry) IsRegular() bool { return e.Mode.IsRegular() }

// LocalBrowser provides scoped local directory browsing without importing OS packages or core/ports.
type LocalBrowser interface {
	BrowseDir(ctx context.Context, dir pathalg.LocalDir) ([]Entry, error)
	StatPath(ctx context.Context, target pathalg.LocalDir) (Entry, bool, error)
	PathFlavor() pathalg.LocalPathFlavor
}

// Config configures the Bubble Tea terminal file picker.
type Config struct {
	Browser     LocalBrowser
	InitialDir  pathalg.LocalDir
	HomeDir     algebraic.Option[pathalg.LocalDir]
	Title       string
	HostLabel   string
	MultiSelect bool
	MaxFiles    uint32

	Input                io.Reader
	Output               io.Writer
	Environment          []string
	ColorProfile         algebraic.Option[termstyle.Profile]
	DisableInput         bool
	DisableRenderer      bool
	DisableAltScreen     bool
	DisableSignalHandler bool
	InitialWidth         int
	InitialHeight        int

	Catalog *i18n.Catalog
	Locale  domi18n.Locale
}

// Result reports the final outcome of a TUI file picker session.
type Result struct {
	Paths    []pathalg.LocalSourcePath
	Canceled bool
}

// Run launches the interactive Bubble Tea file browser and blocks until selection, cancel, or ctx cancellation.
func Run(ctx context.Context, cfg Config) (Result, error) {
	if ctx == nil {
		return Result{}, ErrNilContext
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	model, err := NewModel(ctx, cfg)
	if err != nil {
		return Result{}, err
	}
	prog := tuiview.BuildTeaProgram(ctx, tuiview.ProgramOptions{
		Input:                cfg.Input,
		Output:               cfg.Output,
		Environment:          cfg.Environment,
		ColorProfile:         cfg.ColorProfile,
		DisableInput:         cfg.DisableInput,
		DisableRenderer:      cfg.DisableRenderer,
		DisableSignalHandler: cfg.DisableSignalHandler,
		InitialWidth:         cfg.InitialWidth,
		InitialHeight:        cfg.InitialHeight,
	}, model)

	outModel, runErr := prog.Run()
	if errors.Is(runErr, tea.ErrInterrupted) && ctx.Err() == nil {
		return Result{Canceled: true}, nil
	}
	if exitErr := tuiview.ClassifyProgramExitError(ctx, runErr); exitErr != nil {
		return Result{}, exitErr
	}
	if fm, ok := outModel.(Model); ok {
		return fm.Result(), nil
	}
	return Result{Canceled: true}, nil
}

func validateConfig(cfg Config) error {
	if cfg.Browser == nil {
		return i18n.EF(ErrInvalidConfig, i18n.KeyTUIFilePickerErrBrowserNil)
	}
	if !cfg.InitialDir.IsValid() {
		return i18n.EF(ErrInvalidConfig, domi18n.KeyCommonFieldValueInvalid, i18n.Str("field", "initial_dir"))
	}
	if hd, ok := cfg.HomeDir.Get(); ok && !hd.IsValid() {
		return i18n.EF(ErrInvalidConfig, domi18n.KeyCommonFieldValueInvalid, i18n.Str("field", "home_dir"))
	}
	if cfg.MaxFiles > zmodem.MaxAllowedFiles || (!cfg.MultiSelect && cfg.MaxFiles > 1) {
		return i18n.EF(ErrInvalidConfig, domi18n.KeyCommonFieldValueInvalid, i18n.Str("field", "max_files"))
	}
	if cfg.InitialWidth < 0 || cfg.InitialHeight < 0 {
		return i18n.EF(ErrInvalidConfig, i18n.KeyTUIConfigOutOfBounds)
	}
	if cp, ok := cfg.ColorProfile.Get(); ok && !cp.IsValid() {
		return i18n.EF(ErrInvalidConfig, domi18n.KeyCommonFieldInvalid, i18n.Str("field", "color_profile"), i18n.Int("value", int(cp)))
	}
	return nil
}
