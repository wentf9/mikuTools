package filepicker_test

import (
	"context"
	"errors"
	"image/color"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/wentf9/xops-cli/core/domain/algebraic"
	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	"github.com/wentf9/xops-cli/internal/entry/internal/termkit"
	"github.com/wentf9/xops-cli/internal/entry/tui/filepicker"
	"github.com/wentf9/xops-cli/internal/i18n"
	"github.com/wentf9/xops-cli/internal/termstyle"
)

type fakeBrowser struct {
	dirs   map[string][]filepicker.Entry
	stats  map[string]filepicker.Entry
	flavor pathalg.LocalPathFlavor
}

func (f *fakeBrowser) BrowseDir(_ context.Context, dir pathalg.LocalDir) ([]filepicker.Entry, error) {
	entries, ok := f.dirs[dir.String()]
	if !ok {
		return nil, fs.ErrNotExist
	}
	return slices.Clone(entries), nil
}

func (f *fakeBrowser) StatPath(_ context.Context, target pathalg.LocalDir) (filepicker.Entry, bool, error) {
	if e, ok := f.stats[target.String()]; ok {
		return e, true, nil
	}
	if _, ok := f.dirs[target.String()]; ok {
		return filepicker.Entry{Name: target.String(), Mode: fs.ModeDir | 0o755}, true, nil
	}
	return filepicker.Entry{}, false, nil
}

func (f *fakeBrowser) PathFlavor() pathalg.LocalPathFlavor {
	if f.flavor.IsValid() {
		return f.flavor
	}
	return pathalg.LocalPathFlavorPOSIX
}

func newSampleBrowser() *fakeBrowser {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	return &fakeBrowser{
		flavor: pathalg.LocalPathFlavorPOSIX,
		dirs: map[string][]filepicker.Entry{
			"/home/alice": {
				{Name: "work", Mode: fs.ModeDir | 0o755, ModTime: now},
				{Name: "docs", Mode: fs.ModeDir | 0o755, ModTime: now},
				{Name: ".secret", Mode: 0o600, Size: 64, ModTime: now},
			},
			"/home/alice/work": {
				{Name: "sub", Mode: fs.ModeDir | 0o755, ModTime: now},
				{Name: "alpha.txt", Mode: 0o644, Size: 128, ModTime: now},
				{Name: "beta.bin", Mode: 0o644, Size: 4096, ModTime: now},
				{Name: "link.txt", Mode: fs.ModeSymlink | 0o777, Size: 12, ModTime: now},
				{Name: "pipe.fifo", Mode: fs.ModeNamedPipe | 0o600, Size: 0, ModTime: now},
				{Name: ".env", Mode: 0o600, Size: 32, ModTime: now},
			},
			"/home/alice/work/sub": {
				{Name: "gamma.log", Mode: 0o644, Size: 2048, ModTime: now},
			},
			"/home/alice/docs": {
				{Name: "readme.md", Mode: 0o644, Size: 512, ModTime: now},
			},
		},
		stats: map[string]filepicker.Entry{
			"/home/alice/work/alpha.txt": {Name: "alpha.txt", Mode: 0o644, Size: 128},
		},
	}
}

func sendKey(t *testing.T, m filepicker.Model, key string) (filepicker.Model, tea.Cmd) {
	t.Helper()
	var msg tea.KeyPressMsg
	switch key {
	case "up":
		msg = tea.KeyPressMsg{Code: tea.KeyUp}
	case "down":
		msg = tea.KeyPressMsg{Code: tea.KeyDown}
	case "enter":
		msg = tea.KeyPressMsg{Code: tea.KeyEnter}
	case "backspace":
		msg = tea.KeyPressMsg{Code: tea.KeyBackspace}
	case "esc":
		msg = tea.KeyPressMsg{Code: tea.KeyEscape}
	case "space":
		msg = tea.KeyPressMsg{Code: tea.KeySpace, Text: " "}
	case "ctrl+c":
		msg = tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}
	case "ctrl+d":
		msg = tea.KeyPressMsg{Code: 'd', Mod: tea.ModCtrl}
	default:
		rs := []rune(key)
		msg = tea.KeyPressMsg{Code: rs[0], Text: key}
	}
	next, cmd := m.Update(msg)
	return next.(filepicker.Model), cmd
}

func typeString(t *testing.T, m filepicker.Model, text string) filepicker.Model {
	t.Helper()
	cur := m
	for _, r := range text {
		cur, _ = sendKey(t, cur, string(r))
	}
	return cur
}

func mustLocalDir(t *testing.T, raw string) pathalg.LocalDir {
	t.Helper()
	d, err := pathalg.ParseLocalDirFor(raw, pathalg.LocalPathFlavorPOSIX)
	if err != nil {
		t.Fatalf("ParseLocalDirFor(%q): %v", raw, err)
	}
	return d
}

func TestModelNavigationMultiSelectAndCrossDirConfirm(t *testing.T) {
	browser := newSampleBrowser()
	m, err := filepicker.NewModel(context.Background(), filepicker.Config{
		Browser:      browser,
		InitialDir:   mustLocalDir(t, "/home/alice/work"),
		HomeDir:      algebraic.Some(mustLocalDir(t, "/home/alice")),
		MultiSelect:  true,
		HostLabel:    "prod-01",
		ColorProfile: algebraic.Some(termstyle.ProfileNone),
	})
	if err != nil {
		t.Fatalf("NewModel: %v", err)
	}

	// Default listing: dirs first ("sub"), hidden ".env" excluded.
	vis := m.VisibleEntries()
	if len(vis) != 5 || vis[0].Name != "sub" || vis[1].Name != "alpha.txt" {
		t.Fatalf("unexpected initial entries: %+v", vis)
	}

	// Space on directory must fail closed with ErrNonRegular.
	m, _ = sendKey(t, m, "space")
	if m.LastErr() == nil || len(m.SelectedPaths()) != 0 {
		t.Fatalf("selecting directory must fail: err=%v sel=%v", m.LastErr(), m.SelectedPaths())
	}

	// Move down to alpha.txt and select with Space.
	m, _ = sendKey(t, m, "j")
	m, _ = sendKey(t, m, "space")
	if len(m.SelectedPaths()) != 1 || m.SelectedPaths()[0].String() != "/home/alice/work/alpha.txt" {
		t.Fatalf("expected alpha.txt selected, got %v", m.SelectedPaths())
	}

	// Move down to link.txt (index 3) and pipe.fifo (index 4) -> both rejected as non-regular!
	m, _ = sendKey(t, m, "down") // beta.bin
	m, _ = sendKey(t, m, "down") // link.txt
	m, _ = sendKey(t, m, "space")
	if m.LastErr() == nil || len(m.SelectedPaths()) != 1 {
		t.Fatalf("selecting symlink must be rejected: err=%v sel=%v", m.LastErr(), m.SelectedPaths())
	}
	m, _ = sendKey(t, m, "down") // pipe.fifo
	m, _ = sendKey(t, m, "space")
	if m.LastErr() == nil || len(m.SelectedPaths()) != 1 {
		t.Fatalf("selecting fifo must be rejected: err=%v sel=%v", m.LastErr(), m.SelectedPaths())
	}

	// Move back up to sub (index 0), press Enter to descend into /home/alice/work/sub.
	m, _ = sendKey(t, m, "k")
	m, _ = sendKey(t, m, "k")
	m, _ = sendKey(t, m, "k")
	m, _ = sendKey(t, m, "k")
	m, _ = sendKey(t, m, "enter")
	if m.CurrentDir().String() != "/home/alice/work/sub" {
		t.Fatalf("expected /home/alice/work/sub, got %s", m.CurrentDir())
	}

	// Select gamma.log inside sub, then confirm with Ctrl+D.
	m, _ = sendKey(t, m, "space")
	var cmd tea.Cmd
	m, cmd = sendKey(t, m, "ctrl+d")
	if cmd == nil || !m.Done() || m.Canceled() {
		t.Fatalf("ctrl+d must confirm selection and quit: done=%v canceled=%v", m.Done(), m.Canceled())
	}
	res := m.Result()
	if res.Canceled || len(res.Paths) != 2 ||
		res.Paths[0].String() != "/home/alice/work/alpha.txt" ||
		res.Paths[1].String() != "/home/alice/work/sub/gamma.log" {
		t.Fatalf("unexpected confirmed multi-selection: %+v", res)
	}
}

func TestModelEnterConfirmsCurrentFileAndParentNavigation(t *testing.T) {
	browser := newSampleBrowser()
	m, err := filepicker.NewModel(context.Background(), filepicker.Config{
		Browser:      browser,
		InitialDir:   mustLocalDir(t, "/home/alice/work/sub"),
		MultiSelect:  true,
		ColorProfile: algebraic.Some(termstyle.ProfileNone),
	})
	if err != nil {
		t.Fatalf("NewModel: %v", err)
	}

	// Backspace goes to parent and focuses "sub".
	m, _ = sendKey(t, m, "backspace")
	if m.CurrentDir().String() != "/home/alice/work" || m.VisibleEntries()[m.Cursor()].Name != "sub" {
		t.Fatalf("backspace parent nav failed: dir=%s cursor=%d", m.CurrentDir(), m.Cursor())
	}

	// 'h' goes up again to /home/alice and focuses "work".
	m, _ = sendKey(t, m, "h")
	if m.CurrentDir().String() != "/home/alice" || m.VisibleEntries()[m.Cursor()].Name != "work" {
		t.Fatalf("h parent nav failed: dir=%s cursor=%d", m.CurrentDir(), m.Cursor())
	}

	// Enter re-opens work, move down to alpha.txt, Enter confirms single file when nothing multi-selected.
	m, _ = sendKey(t, m, "enter")
	m, _ = sendKey(t, m, "j")
	var cmd tea.Cmd
	m, cmd = sendKey(t, m, "enter")
	if cmd == nil || !m.Done() || m.Canceled() {
		t.Fatalf("enter on regular file must confirm: done=%v canceled=%v", m.Done(), m.Canceled())
	}
	res := m.Result()
	if len(res.Paths) != 1 || res.Paths[0].String() != "/home/alice/work/alpha.txt" {
		t.Fatalf("unexpected enter result: %+v", res)
	}
}

func TestModelFilterHiddenToggleJumpAndMaxFiles(t *testing.T) {
	browser := newSampleBrowser()
	m, err := filepicker.NewModel(context.Background(), filepicker.Config{
		Browser:      browser,
		InitialDir:   mustLocalDir(t, "/home/alice/work"),
		HomeDir:      algebraic.Some(mustLocalDir(t, "/home/alice")),
		MultiSelect:  true,
		MaxFiles:     1,
		ColorProfile: algebraic.Some(termstyle.ProfileNone),
	})
	if err != nil {
		t.Fatalf("NewModel: %v", err)
	}

	// Toggle hidden files with '.' -> ".env" appears.
	m, _ = sendKey(t, m, ".")
	if !m.ShowHidden() {
		t.Fatal("expected ShowHidden=true after '.'")
	}
	if !slices.ContainsFunc(m.VisibleEntries(), func(e filepicker.Entry) bool { return e.Name == ".env" }) {
		t.Fatalf("expected .env visible after '.', got %+v", m.VisibleEntries())
	}

	// Live filter '/' for "beta".
	m, _ = sendKey(t, m, "/")
	m = typeString(t, m, "beta")
	if len(m.VisibleEntries()) != 1 || m.VisibleEntries()[0].Name != "beta.bin" {
		t.Fatalf("live filter 'beta' mismatch: %+v", m.VisibleEntries())
	}
	m, _ = sendKey(t, m, "enter") // apply filter
	m, _ = sendKey(t, m, "space") // select beta.bin (reaches MaxFiles=1)
	if len(m.SelectedPaths()) != 1 {
		t.Fatalf("expected 1 selected file, got %v", m.SelectedPaths())
	}

	// Clear filter with '/' then Esc, then try selecting alpha.txt -> rejected by MaxFiles=1!
	m, _ = sendKey(t, m, "/")
	m, _ = sendKey(t, m, "esc")
	if m.FilterQuery() != "" || m.Canceled() {
		t.Fatalf("esc in filter must clear filter without canceling picker")
	}
	m, _ = sendKey(t, m, "j") // move to .env (regular)
	m, _ = sendKey(t, m, "space")
	if m.LastErr() == nil || len(m.SelectedPaths()) != 1 {
		t.Fatalf("MaxFiles=1 must block second selection: err=%v sel=%v", m.LastErr(), m.SelectedPaths())
	}

	// Jump with 'g' to ~/docs.
	m, _ = sendKey(t, m, "g")
	m = typeString(t, m, "~/docs")
	m, _ = sendKey(t, m, "enter")
	if m.CurrentDir().String() != "/home/alice/docs" || m.LastErr() != nil {
		t.Fatalf("jump to ~/docs failed: dir=%s err=%v", m.CurrentDir(), m.LastErr())
	}

	// Jump to regular file fails cleanly without changing currentDir.
	m, _ = sendKey(t, m, "g")
	m = typeString(t, m, "/home/alice/work/alpha.txt")
	m, _ = sendKey(t, m, "enter")
	if m.CurrentDir().String() != "/home/alice/docs" || m.LastErr() == nil {
		t.Fatalf("jump to regular file must error and keep dir: dir=%s err=%v", m.CurrentDir(), m.LastErr())
	}
	m, _ = sendKey(t, m, "esc") // exit jump bar

	// Confirm with 's'.
	var cmd tea.Cmd
	m, cmd = sendKey(t, m, "s")
	if cmd == nil || !m.Done() || m.Canceled() {
		t.Fatalf("'s' must confirm selection")
	}
	if got := m.Result().Paths; len(got) != 1 || got[0].String() != "/home/alice/work/beta.bin" {
		t.Fatalf("unexpected result after jump+confirm: %+v", got)
	}
}

func TestModelCancelAndBilingualI18nAndMonochromeView(t *testing.T) {
	browser := newSampleBrowser()
	cat, err := i18n.LoadCatalog()
	if err != nil {
		t.Fatalf("LoadCatalog: %v", err)
	}

	enModel, err := filepicker.NewModel(context.Background(), filepicker.Config{
		Browser:      browser,
		InitialDir:   mustLocalDir(t, "/home/alice/work"),
		MultiSelect:  true,
		HostLabel:    "web-01",
		Catalog:      cat,
		Locale:       domi18n.LocaleEn,
		ColorProfile: algebraic.Some(termstyle.ProfileNone),
	})
	if err != nil {
		t.Fatalf("NewModel(en): %v", err)
	}
	enView := enModel.View().Content
	enPlain := termkit.SanitizeDisplay(enView)
	if !strings.Contains(enPlain, "Select local files") || !strings.Contains(enPlain, "Directory: /home/alice/work") {
		t.Fatalf("EN view missing expected localized labels:\n%s", enPlain)
	}
	// ProfileNone must not emit ANSI color codes (38;/48; color SGR).
	if strings.Contains(enView, "\x1b[38;") || strings.Contains(enView, "\x1b[48;") {
		t.Fatalf("ProfileNone view must not emit truecolor/256color SGR:\n%q", enView)
	}

	zhModel, err := filepicker.NewModel(context.Background(), filepicker.Config{
		Browser:      browser,
		InitialDir:   mustLocalDir(t, "/home/alice/work"),
		MultiSelect:  true,
		HostLabel:    "web-01",
		Catalog:      cat,
		Locale:       domi18n.LocaleZh,
		ColorProfile: algebraic.Some(termstyle.ProfileTrueColor),
	})
	if err != nil {
		t.Fatalf("NewModel(zh): %v", err)
	}
	zhView := zhModel.View().Content
	zhPlain := termkit.SanitizeDisplay(zhView)
	if !strings.Contains(zhPlain, "\u9009\u62e9\u672c\u5730\u6587\u4ef6") || !strings.Contains(zhPlain, "/home/alice/work") {
		t.Fatalf("ZH view missing expected localized labels:\n%s", zhPlain)
	}

	// Esc in browse mode cancels cleanly.
	cancelled, cmd := sendKey(t, enModel, "esc")
	if cmd == nil || !cancelled.Done() || !cancelled.Canceled() || !cancelled.Result().Canceled {
		t.Fatalf("Esc must cancel picker cleanly: done=%v canceled=%v", cancelled.Done(), cancelled.Canceled())
	}

	// Ctrl+C cancels cleanly even inside jump input mode.
	inJump, _ := sendKey(t, zhModel, "g")
	ctrlC, cmd := sendKey(t, inJump, "ctrl+c")
	if cmd == nil || !ctrlC.Done() || !ctrlC.Canceled() || !ctrlC.Result().Canceled {
		t.Fatalf("Ctrl+C must cancel picker cleanly")
	}
}

func TestModelFailClosedValidation(t *testing.T) {
	var nilCtx context.Context
	if _, err := filepicker.NewModel(nilCtx, filepicker.Config{}); !errors.Is(err, filepicker.ErrNilContext) {
		t.Fatalf("nil ctx expected ErrNilContext, got %v", err)
	}
	if _, err := filepicker.NewModel(context.Background(), filepicker.Config{}); !errors.Is(err, filepicker.ErrInvalidConfig) {
		t.Fatalf("nil browser expected ErrInvalidConfig, got %v", err)
	}
	if _, err := filepicker.NewModel(context.Background(), filepicker.Config{
		Browser:     newSampleBrowser(),
		InitialDir:  mustLocalDir(t, "/home/alice/work"),
		MultiSelect: false,
		MaxFiles:    2,
	}); !errors.Is(err, filepicker.ErrInvalidConfig) {
		t.Fatalf("single-select with MaxFiles=2 expected ErrInvalidConfig, got %v", err)
	}
}

func TestModelZeroValueThemeSafetyAndBackgroundColorImmutability(t *testing.T) {
	var zeroModel filepicker.Model
	if zeroModel.View().Content == "" {
		t.Fatalf("zero-value filepicker.Model.View() must not panic and should render fallback view")
	}

	m, err := filepicker.NewModel(context.Background(), filepicker.Config{
		Browser:      newSampleBrowser(),
		InitialDir:   mustLocalDir(t, "/home/alice/work"),
		ColorProfile: algebraic.Some(termstyle.ProfileTrueColor),
	})
	if err != nil {
		t.Fatalf("NewModel: %v", err)
	}
	darkViewBefore := m.View().Content

	next, _ := m.Update(tea.BackgroundColorMsg{Color: color.RGBA{R: 255, G: 255, B: 255, A: 255}})
	lightModel := next.(filepicker.Model)
	if m.View().Content != darkViewBefore {
		t.Fatalf("BackgroundColorMsg must replace *Theme pointer without mutating previous Model value")
	}
	if lightModel.View().Content == darkViewBefore {
		t.Fatalf("TrueColor filepicker should switch palette on light BackgroundColorMsg")
	}
}
