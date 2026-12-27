package filepicker

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/wentf9/xops-cli/internal/entry/internal/termkit"
	"github.com/wentf9/xops-cli/internal/entry/tui/internal/tuiform"
	"github.com/wentf9/xops-cli/internal/entry/tui/internal/tuitheme"
	"github.com/wentf9/xops-cli/internal/entry/tui/internal/tuiview"
	"github.com/wentf9/xops-cli/internal/i18n"
)

const inputSlotMarker = "__XOPS_FP_INPUT_SLOT__"

func (m Model) resolvedTheme() *tuitheme.Theme {
	return tuitheme.OrDefault(m.theme)
}

func (m Model) View() tea.View {
	m.theme = m.resolvedTheme()
	loc := m.loc()
	var b strings.Builder
	curRow := 0

	header := m.renderHeader(loc)
	b.WriteString(header)
	b.WriteByte('\n')
	curRow++

	pathLine := m.renderPathLine(loc)
	b.WriteString(pathLine)
	b.WriteByte('\n')
	curRow++

	var cursor *tea.Cursor
	if inputLine, cx, hasCursor := m.renderInputBar(loc); inputLine != "" {
		b.WriteString(inputLine)
		b.WriteByte('\n')
		if hasCursor {
			cursor = tea.NewCursor(clampCol(cx, m.width), curRow)
		}
	}

	b.WriteString(m.renderEntries(loc))
	b.WriteByte('\n')
	b.WriteString(m.renderFooter(loc))

	view := tea.NewView(b.String())
	view.AltScreen = m.altScreen
	view.WindowTitle = loc.T(i18n.KeyTUIFilePickerWindowTitle)
	view.Cursor = cursor
	return view
}

func (m Model) renderHeader(loc *i18n.Localizer) string {
	titleText := m.title
	if titleText == "" {
		titleText = loc.T(i18n.KeyTUIFilePickerTitle)
	}
	if m.hostLabel != "" {
		titleText = loc.T(
			i18n.KeyTUIFilePickerTitleHost,
			i18n.BoundStr("title", titleText),
			i18n.BoundStr("host", m.hostLabel),
		)
	}
	var badge string
	if m.multiSelect && m.maxFiles > 0 && m.maxFiles < 1024 {
		badge = loc.T(i18n.KeyTUIFilePickerSelectedCap, i18n.Int("count", len(m.selectedOrder)), i18n.Int("max", m.maxFiles))
	} else {
		badge = loc.T(i18n.KeyTUIFilePickerSelectedCount, i18n.Int("count", len(m.selectedOrder)))
	}
	th := m.resolvedTheme()
	return th.Title.Render(termkit.SanitizeDisplay(titleText)) + "  " + th.MultiSelected.Render(badge)
}

func (m Model) renderPathLine(loc *i18n.Localizer) string {
	text := loc.T(i18n.KeyTUIFilePickerPathLabel, i18n.BoundStr("dir", termkit.SanitizeDisplay(m.currentDir.String())))
	return m.resolvedTheme().Section.Render(tuiview.TruncateColsEllipsis(text, m.width))
}

func (m Model) renderInputBar(loc *i18n.Localizer) (line string, cursorX int, hasCursor bool) {
	switch m.mode {
	case inputModeFilter:
		return m.renderEditableBar(loc.T(i18n.KeyTUIFilePickerFilterEditing, i18n.Str("query", inputSlotMarker)), m.filterBuf)
	case inputModeJump:
		return m.renderEditableBar(loc.T(i18n.KeyTUIFilePickerJumpEditing, i18n.Str("path", inputSlotMarker)), m.jumpBuf)
	default:
		if q := strings.TrimSpace(m.filterBuf.Text()); q != "" {
			txt := loc.T(i18n.KeyTUIFilePickerFilterLabel, i18n.BoundStr("query", termkit.SanitizeDisplay(q)))
			return m.resolvedTheme().Muted.Render(tuiview.TruncateColsEllipsis(txt, m.width)), 0, false
		}
		return "", 0, false
	}
}

func (m Model) renderEditableBar(template string, buf termkit.LineBuf) (string, int, bool) {
	prefix, suffix, ok := strings.Cut(template, inputSlotMarker)
	if !ok {
		return template, 0, false
	}
	prefixCols := termkit.StringWidth(prefix)
	avail := max(m.width-prefixCols-termkit.StringWidth(suffix), 1)
	cp := buf
	visible, col := cp.VisibleWindow(avail)
	th := m.resolvedTheme()
	return th.FieldActive.Render(prefix) + visible + th.Muted.Render(suffix), prefixCols + col, true
}

func (m Model) renderEntries(loc *i18n.Localizer) string {
	vis := m.VisibleEntries()
	if len(vis) == 0 {
		th := m.resolvedTheme()
		if strings.TrimSpace(m.filterBuf.Text()) != "" {
			return th.Muted.Render("  " + loc.T(i18n.KeyTUIFilePickerNoMatch))
		}
		return th.Muted.Render("  " + loc.T(i18n.KeyTUIFilePickerEmptyDir))
	}
	maxRows := m.listRows()
	cur := tuiform.ClampIndex(m.cursor, len(vis))
	start, end := tuiform.VisibleWindow(cur, len(vis), maxRows)

	lines := make([]string, 0, end-start)
	for i := start; i < end; i++ {
		lines = append(lines, m.renderEntryRow(loc, vis[i], i == cur))
	}
	return strings.Join(lines, "\n")
}

func (m Model) renderEntryRow(loc *i18n.Localizer, e Entry, isCurrent bool) string {
	pointer := " "
	if isCurrent {
		pointer = ">"
	}
	check := "   "
	isSelected := false
	if e.IsRegular() {
		if p, err := m.entrySourcePath(e.Name); err == nil {
			_, isSelected = m.selected[p.String()]
		}
		if m.multiSelect {
			if isSelected {
				check = "[x]"
			} else {
				check = "[ ]"
			}
		}
	}

	safeName := termkit.SanitizeDisplay(e.Name)
	var meta string
	switch {
	case e.IsDir():
		safeName += "/"
		meta = "[" + loc.T(i18n.KeyTUIFilePickerBadgeDir) + "]"
	case e.IsSymlink():
		meta = "[" + loc.T(i18n.KeyTUIFilePickerBadgeLink) + "]"
	case e.IsRegular():
		meta = formatByteSize(e.Size)
	default:
		meta = "[" + loc.T(i18n.KeyTUIFilePickerBadgeOther) + "]"
	}

	nameBudget := max(m.width-defaultFileSizeWidth-10, 16)
	displayName := tuiview.TruncateColsEllipsis(safeName, nameBudget)
	row := fmt.Sprintf("%s %s %-*s %*s", pointer, check, nameBudget, displayName, defaultFileSizeWidth, meta)
	th := m.resolvedTheme()
	switch {
	case isCurrent:
		return th.Selected.Render(row)
	case isSelected:
		return th.MultiSelected.Render(row)
	case !e.IsRegular() && !e.IsDir():
		return th.Muted.Render(row)
	default:
		return row
	}
}

func (m Model) renderFooter(loc *i18n.Localizer) string {
	th := m.resolvedTheme()
	status := loc.Render(m.statusMsg)
	if m.lastErr != nil {
		status = th.FieldErr.Render(loc.T(i18n.KeyTUIFooterErrPrefix, i18n.BoundStr("err", loc.RenderError(m.lastErr))))
	} else {
		status = th.Footer.Render(tuiview.TruncateColsEllipsis(status, m.width))
	}
	hintKey := i18n.KeyTUIFilePickerHintSingle
	if m.multiSelect {
		hintKey = i18n.KeyTUIFilePickerHintMulti
	}
	hint := th.Muted.Render(tuiview.TruncateColsEllipsis(loc.T(hintKey), m.width))
	return status + "\n" + hint
}

func formatByteSize(n int64) string {
	if n < 0 {
		return "-"
	}
	const (
		kib = 1024
		mib = 1024 * kib
		gib = 1024 * mib
	)
	switch {
	case n >= gib:
		return fmt.Sprintf("%.1f GiB", float64(n)/float64(gib))
	case n >= mib:
		return fmt.Sprintf("%.1f MiB", float64(n)/float64(mib))
	case n >= kib:
		return fmt.Sprintf("%.1f KiB", float64(n)/float64(kib))
	default:
		return fmt.Sprintf("%d B", n)
	}
}

func clampCol(x, width int) int {
	if x < 0 {
		return 0
	}
	if width > 0 && x >= width {
		return width - 1
	}
	return x
}
