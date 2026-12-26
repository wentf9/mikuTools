package filepicker

import (
	"cmp"
	"context"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/wentf9/xops-cli/core/domain/algebraic"
	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	"github.com/wentf9/xops-cli/core/domain/zmodem"
	"github.com/wentf9/xops-cli/internal/entry/internal/termkit"
	"github.com/wentf9/xops-cli/internal/entry/internal/xferpolicy"
	"github.com/wentf9/xops-cli/internal/entry/tui/internal/tuiform"
	"github.com/wentf9/xops-cli/internal/entry/tui/internal/tuitheme"
	"github.com/wentf9/xops-cli/internal/entry/tui/internal/tuiview"
	"github.com/wentf9/xops-cli/internal/i18n"
	"github.com/wentf9/xops-cli/internal/termstyle"
)

type inputMode uint8

const (
	inputModeNone inputMode = iota
	inputModeFilter
	inputModeJump
)

// Model implements tea.Model for interactive local file browsing and multi-selection.
type Model struct {
	ctx        context.Context
	browser    LocalBrowser
	flavor     pathalg.LocalPathFlavor
	currentDir pathalg.LocalDir
	homeDir    algebraic.Option[pathalg.LocalDir]

	title       string
	hostLabel   string
	multiSelect bool
	maxFiles    int

	allEntries    []Entry
	cursor        int
	showHidden    bool
	selected      map[string]pathalg.LocalSourcePath
	selectedOrder []string

	mode      inputMode
	filterBuf termkit.LineBuf
	jumpBuf   termkit.LineBuf

	width        int
	height       int
	altScreen    bool
	colorProfile termstyle.Profile
	theme        tuitheme.Theme
	catalog      *i18n.Catalog
	locale       domi18n.Locale

	statusMsg domi18n.Message
	lastErr   error
	done      bool
	canceled  bool
	result    []pathalg.LocalSourcePath
}

// NewModel validates cfg, loads the initial directory via LocalBrowser, and initializes the TUI model.
func NewModel(ctx context.Context, cfg Config) (Model, error) {
	if ctx == nil {
		return Model{}, ErrNilContext
	}
	if err := ctx.Err(); err != nil {
		return Model{}, err
	}
	if err := validateConfig(cfg); err != nil {
		return Model{}, err
	}
	cat, err := tuiview.ResolveCatalogOrLoad(cfg.Catalog)
	if err != nil {
		return Model{}, err
	}
	flavor := cfg.Browser.PathFlavor()
	if !flavor.IsValid() {
		flavor = pathalg.LocalPathFlavorWindows
	}
	entries, err := cfg.Browser.BrowseDir(ctx, cfg.InitialDir)
	if err != nil {
		return Model{}, i18n.Wrap(err, i18n.KeyTUIFilePickerErrReadDir, i18n.BoundStr("dir", cfg.InitialDir.String()))
	}

	profile := tuiview.ResolveColorProfile(cfg.ColorProfile)
	w, h := cfg.InitialWidth, cfg.InitialHeight
	if w <= 0 {
		w = defaultPickerWidth
	}
	if h <= 0 {
		h = defaultPickerHeight
	}
	maxFiles := resolveEffectiveMaxFiles(cfg.MultiSelect, cfg.MaxFiles)

	m := Model{
		ctx:          ctx,
		browser:      cfg.Browser,
		flavor:       flavor,
		currentDir:   cfg.InitialDir,
		homeDir:      cfg.HomeDir,
		title:        strings.TrimSpace(cfg.Title),
		hostLabel:    strings.TrimSpace(cfg.HostLabel),
		multiSelect:  cfg.MultiSelect,
		maxFiles:     maxFiles,
		allEntries:   sortEntries(entries),
		selected:     make(map[string]pathalg.LocalSourcePath),
		filterBuf:    termkit.NewLineBuf(maxInputLineRunes),
		jumpBuf:      termkit.NewLineBuf(maxInputLineRunes),
		width:        w,
		height:       h,
		altScreen:    !cfg.DisableAltScreen,
		colorProfile: profile,
		theme:        tuitheme.NewThemeWithProfile(true, profile),
		catalog:      cat,
		locale:       tuiview.ResolveLocale(cfg.Locale),
	}
	m.statusMsg = m.readyStatusMsg()
	return m, nil
}

func resolveEffectiveMaxFiles(multiSelect bool, requested uint32) int {
	if !multiSelect {
		return 1
	}
	if requested > 0 {
		return int(requested)
	}
	return int(zmodem.MaxAllowedFiles)
}

func (m Model) Init() tea.Cmd {
	if m.colorProfile != termstyle.ProfileNone {
		return tea.RequestBackgroundColor
	}
	return nil
}

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch v := msg.(type) {
	case tea.WindowSizeMsg:
		if v.Width > 0 && v.Height > 0 {
			m.width, m.height = v.Width, v.Height
		}
		return m, nil
	case tea.BackgroundColorMsg:
		m.theme = tuitheme.NewThemeWithProfile(v.IsDark(), m.colorProfile)
		return m, nil
	case tea.KeyPressMsg:
		return m.handleKeyPress(v)
	case tea.PasteMsg:
		return m.handlePaste(v)
	}
	return m, nil
}

func (m Model) Result() Result {
	if m.canceled || !m.done || len(m.result) == 0 {
		return Result{Canceled: true}
	}
	return Result{Paths: slices.Clone(m.result)}
}

func (m Model) CurrentDir() pathalg.LocalDir { return m.currentDir }
func (m Model) Cursor() int                  { return m.cursor }
func (m Model) ShowHidden() bool             { return m.showHidden }
func (m Model) FilterQuery() string          { return m.filterBuf.Text() }
func (m Model) LastErr() error               { return m.lastErr }
func (m Model) Done() bool                   { return m.done }
func (m Model) Canceled() bool               { return m.canceled }

func (m Model) SelectedPaths() []pathalg.LocalSourcePath {
	out := make([]pathalg.LocalSourcePath, 0, len(m.selectedOrder))
	for _, key := range m.selectedOrder {
		if p, ok := m.selected[key]; ok {
			out = append(out, p)
		}
	}
	return out
}

func (m Model) VisibleEntries() []Entry {
	query := strings.ToLower(strings.TrimSpace(m.filterBuf.Text()))
	out := make([]Entry, 0, len(m.allEntries))
	for _, e := range m.allEntries {
		if !m.showHidden && strings.HasPrefix(e.Name, ".") {
			continue
		}
		if query != "" && !strings.Contains(strings.ToLower(e.Name), query) {
			continue
		}
		out = append(out, e)
	}
	return out
}

func (m Model) handleKeyPress(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if msg.String() == "ctrl+c" {
		m.done = true
		m.canceled = true
		return m, tea.Quit
	}
	switch m.mode {
	case inputModeFilter:
		return m.handleFilterKey(msg)
	case inputModeJump:
		return m.handleJumpKey(msg)
	default:
		return m.handleBrowseKey(msg)
	}
}

func (m Model) handlePaste(msg tea.PasteMsg) (tea.Model, tea.Cmd) {
	if msg.Content == "" {
		return m, nil
	}
	switch m.mode {
	case inputModeFilter:
		if m.filterBuf.InsertPaste(msg.Content) {
			m.lastErr = nil
			m.clampCursor()
		}
	case inputModeJump:
		if m.jumpBuf.InsertPaste(msg.Content) {
			m.lastErr = nil
		}
	}
	return m, nil
}

func (m Model) handleFilterKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.filterBuf.Clear()
		m.mode = inputModeNone
		m.cursor = 0
		m.lastErr = nil
		m.statusMsg = i18n.NewMessage(i18n.KeyTUIFilePickerStatusFilterCleared)
		return m, nil
	case "enter":
		m.mode = inputModeNone
		m.clampCursor()
		m.statusMsg = m.readyStatusMsg()
		return m, nil
	default:
		if tuiform.EditLineBuf(&m.filterBuf, msg) {
			m.lastErr = nil
			m.cursor = 0
			m.clampCursor()
		}
		return m, nil
	}
}

func (m Model) handleJumpKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.jumpBuf.Clear()
		m.mode = inputModeNone
		m.lastErr = nil
		return m, nil
	case "enter":
		m.applyJumpInput()
		return m, nil
	default:
		if tuiform.EditLineBuf(&m.jumpBuf, msg) {
			m.lastErr = nil
		}
		return m, nil
	}
}

func (m Model) handleBrowseKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.done = true
		m.canceled = true
		return m, tea.Quit
	case "up", "k":
		m.moveCursor(-1)
	case "down", "j":
		m.moveCursor(1)
	case "pgup":
		m.moveCursor(-m.listRows())
	case "pgdown":
		m.moveCursor(m.listRows())
	case "home":
		m.cursor = 0
	case "end", "G":
		if n := len(m.VisibleEntries()); n > 0 {
			m.cursor = n - 1
		}
	case "enter":
		return m.handleEnterKey()
	case "backspace", "h":
		m.goToParentDir()
	case "space", " ":
		m.toggleHighlightedFile()
	case "/":
		m.mode = inputModeFilter
		m.filterBuf.MoveEnd()
		m.lastErr = nil
	case ".":
		m.toggleHidden()
	case "g":
		m.mode = inputModeJump
		m.jumpBuf.Clear()
		m.lastErr = nil
	case "s", "ctrl+d":
		return m.confirmSelection()
	}
	return m, nil
}

func (m Model) handleEnterKey() (tea.Model, tea.Cmd) {
	vis := m.VisibleEntries()
	if len(vis) > 0 {
		entry := vis[tuiform.ClampIndex(m.cursor, len(vis))]
		if entry.IsDir() {
			m.enterSubdir(entry.Name)
			return m, nil
		}
		if len(m.selectedOrder) == 0 {
			return m.confirmSingleEntry(entry)
		}
	}
	if len(m.selectedOrder) > 0 {
		return m.confirmMultiSelection()
	}
	m.lastErr = i18n.E(i18n.KeyTUIFilePickerErrNoSelection)
	return m, nil
}

func (m *Model) enterSubdir(name string) {
	nextDir, err := m.currentDir.JoinComponentFor(name, m.flavor)
	if err != nil {
		m.lastErr = err
		return
	}
	m.loadDirectory(nextDir, "")
}

func (m *Model) goToParentDir() {
	parent, child, ok := m.currentDir.SplitParent()
	if !ok {
		return
	}
	m.loadDirectory(parent, child.String())
}

func (m *Model) loadDirectory(dir pathalg.LocalDir, focusName string) {
	entries, err := m.browser.BrowseDir(m.ctx, dir)
	if err != nil {
		m.lastErr = i18n.Wrap(err, i18n.KeyTUIFilePickerErrReadDir, i18n.BoundStr("dir", dir.String()))
		return
	}
	m.currentDir = dir
	m.allEntries = sortEntries(entries)
	m.filterBuf.Clear()
	m.lastErr = nil
	m.cursor = 0
	if focusName != "" {
		vis := m.VisibleEntries()
		if idx := slices.IndexFunc(vis, func(e Entry) bool { return e.Name == focusName }); idx >= 0 {
			m.cursor = idx
		}
	}
	m.statusMsg = m.readyStatusMsg()
}

func (m *Model) toggleHighlightedFile() {
	vis := m.VisibleEntries()
	if len(vis) == 0 {
		return
	}
	entry := vis[tuiform.ClampIndex(m.cursor, len(vis))]
	if !entry.IsRegular() {
		m.lastErr = i18n.E(i18n.KeyTUIFilePickerErrNonRegular, i18n.BoundStr("name", entry.Name))
		return
	}
	srcPath, err := m.entrySourcePath(entry.Name)
	if err != nil {
		m.lastErr = err
		return
	}
	key := srcPath.String()
	if _, exists := m.selected[key]; exists {
		delete(m.selected, key)
		m.selectedOrder = slices.DeleteFunc(m.selectedOrder, func(s string) bool { return s == key })
		m.lastErr = nil
		return
	}
	if !m.multiSelect {
		clear(m.selected)
		m.selectedOrder = m.selectedOrder[:0]
	} else if len(m.selectedOrder) >= m.maxFiles {
		m.lastErr = i18n.E(i18n.KeyTUIFilePickerErrMaxFiles, i18n.Int("max", m.maxFiles))
		return
	}
	m.selected[key] = srcPath
	m.selectedOrder = append(m.selectedOrder, key)
	m.lastErr = nil
}

func (m Model) confirmSelection() (tea.Model, tea.Cmd) {
	if len(m.selectedOrder) > 0 {
		return m.confirmMultiSelection()
	}
	vis := m.VisibleEntries()
	if len(vis) == 0 {
		m.lastErr = i18n.E(i18n.KeyTUIFilePickerErrNoSelection)
		return m, nil
	}
	entry := vis[tuiform.ClampIndex(m.cursor, len(vis))]
	return m.confirmSingleEntry(entry)
}

func (m Model) confirmMultiSelection() (tea.Model, tea.Cmd) {
	paths := m.SelectedPaths()
	if len(paths) == 0 {
		m.lastErr = i18n.E(i18n.KeyTUIFilePickerErrNoSelection)
		return m, nil
	}
	m.result = paths
	m.done = true
	m.canceled = false
	m.lastErr = nil
	return m, tea.Quit
}

func (m Model) confirmSingleEntry(entry Entry) (tea.Model, tea.Cmd) {
	if !entry.IsRegular() {
		m.lastErr = i18n.E(i18n.KeyTUIFilePickerErrNonRegular, i18n.BoundStr("name", entry.Name))
		return m, nil
	}
	srcPath, err := m.entrySourcePath(entry.Name)
	if err != nil {
		m.lastErr = err
		return m, nil
	}
	m.result = []pathalg.LocalSourcePath{srcPath}
	m.done = true
	m.canceled = false
	m.lastErr = nil
	return m, tea.Quit
}

func (m *Model) toggleHidden() {
	m.showHidden = !m.showHidden
	m.clampCursor()
	m.lastErr = nil
	m.statusMsg = i18n.NewMessage(
		i18n.KeyTUIFilePickerStatusHiddenToggled,
		i18n.Msg("hidden", i18n.NewMessage(hiddenStateKey(m.showHidden))),
	)
}

func (m *Model) applyJumpInput() {
	raw := strings.TrimSpace(m.jumpBuf.Text())
	if raw == "" {
		m.mode = inputModeNone
		return
	}
	targetDir, err := m.resolveJumpDir(raw)
	if err != nil {
		m.lastErr = i18n.Wrap(err, i18n.KeyTUIFilePickerErrInvalidJump, i18n.BoundStr("path", raw))
		return
	}
	info, exists, statErr := m.browser.StatPath(m.ctx, targetDir)
	if statErr != nil {
		m.lastErr = i18n.Wrap(statErr, i18n.KeyTUIFilePickerErrReadDir, i18n.BoundStr("dir", targetDir.String()))
		return
	}
	if !exists || !info.IsDir() {
		m.lastErr = i18n.E(i18n.KeyTUIFilePickerErrJumpNotDir, i18n.BoundStr("path", targetDir.String()))
		return
	}
	entries, readErr := m.browser.BrowseDir(m.ctx, targetDir)
	if readErr != nil {
		m.lastErr = i18n.Wrap(readErr, i18n.KeyTUIFilePickerErrReadDir, i18n.BoundStr("dir", targetDir.String()))
		return
	}
	m.currentDir = targetDir
	m.allEntries = sortEntries(entries)
	m.filterBuf.Clear()
	m.jumpBuf.Clear()
	m.mode = inputModeNone
	m.cursor = 0
	m.lastErr = nil
	m.statusMsg = i18n.NewMessage(i18n.KeyTUIFilePickerStatusJumped, i18n.BoundStr("dir", targetDir.String()))
}

func (m *Model) resolveJumpDir(raw string) (pathalg.LocalDir, error) {
	expanded := raw
	if raw == "~" || strings.HasPrefix(raw, "~/") || strings.HasPrefix(raw, `~\`) {
		home, ok := m.homeDir.Get()
		if !ok || !home.IsValid() {
			return algebraic.Zero[pathalg.LocalDir](), pathalg.ErrInvalidLocalDir
		}
		if raw == "~" {
			expanded = home.String()
		} else {
			expanded = strings.TrimRight(home.String(), `/\`) + "/" + raw[2:]
		}
	}
	return xferpolicy.ResolveLocalDirFor(m.currentDir, expanded, m.flavor, ErrInvalidConfig)
}

func (m *Model) entrySourcePath(name string) (pathalg.LocalSourcePath, error) {
	joined, err := m.currentDir.JoinComponentFor(name, m.flavor)
	if err != nil {
		return algebraic.Zero[pathalg.LocalSourcePath](), err
	}
	return pathalg.ParseLocalSourcePathFor(joined.String(), m.flavor)
}

func (m *Model) moveCursor(delta int) {
	vis := m.VisibleEntries()
	m.cursor = tuiform.ClampIndex(m.cursor+delta, len(vis))
}

func (m *Model) clampCursor() {
	m.cursor = tuiform.ClampIndex(m.cursor, len(m.VisibleEntries()))
}

func (m Model) listRows() int {
	return max(m.height-defaultChromeRows, minVisibleListRows)
}

func (m Model) loc() *i18n.Localizer {
	return m.catalog.For(m.locale)
}

func (m Model) readyStatusMsg() domi18n.Message {
	return i18n.NewMessage(
		i18n.KeyTUIFilePickerStatusReady,
		i18n.Int("entries", len(m.VisibleEntries())),
		i18n.Msg("hidden", i18n.NewMessage(hiddenStateKey(m.showHidden))),
	)
}

func hiddenStateKey(shown bool) domi18n.MessageID {
	if shown {
		return i18n.KeyTUIFilePickerHiddenShown
	}
	return i18n.KeyTUIFilePickerHiddenMuted
}

func sortEntries(entries []Entry) []Entry {
	out := slices.Clone(entries)
	slices.SortFunc(out, func(a, b Entry) int {
		if a.IsDir() != b.IsDir() {
			if a.IsDir() {
				return -1
			}
			return 1
		}
		la, lb := strings.ToLower(a.Name), strings.ToLower(b.Name)
		if c := cmp.Compare(la, lb); c != 0 {
			return c
		}
		return cmp.Compare(a.Name, b.Name)
	})
	return out
}
