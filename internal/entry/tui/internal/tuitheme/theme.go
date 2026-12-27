// Package tuitheme 提供基于 Lipgloss v2 的明暗自适应样式表、单色无障碍主题与进度条渲染器。
package tuitheme

import (
	"image/color"
	"math"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/wentf9/xops-cli/internal/termstyle"
)

const (
	DefaultProgressBarWidth = 18
	barWarnThreshold        = 60.0
	barCritThreshold        = 85.0
)

// Theme 保存 TUI 渲染所需的全量 Lipgloss 样式表。
// 由构造函数返回的 *Theme 视为不可变值：调用方严禁原地修改字段，切换主题时应整体替换指针。
type Theme struct {
	IsDark        bool
	Profile       termstyle.Profile
	Title         lipgloss.Style
	TabActive     lipgloss.Style
	TabIdle       lipgloss.Style
	BannerErr     lipgloss.Style
	BannerWrn     lipgloss.Style
	Selected      lipgloss.Style
	MultiSelected lipgloss.Style
	Muted         lipgloss.Style
	Section       lipgloss.Style
	Footer        lipgloss.Style
	BarLow        lipgloss.Style
	BarWarn       lipgloss.Style
	BarCrit       lipgloss.Style
	BarTrack      lipgloss.Style
	ModalBorder   lipgloss.Style
	ModalTitle    lipgloss.Style
	FieldActive   lipgloss.Style
	FieldIdle     lipgloss.Style
	FieldErr      lipgloss.Style
	Success       lipgloss.Style
	LogHighlight  lipgloss.Style
	PausedBadge   lipgloss.Style
}

// OrDefault 在 t 非空时原样返回，否则构造并返回默认主题，保证零值模型/快照永不空指针解引用。
func OrDefault(t *Theme) *Theme {
	if t != nil {
		return t
	}
	return NewDefaultTheme()
}

func NewDefaultTheme() *Theme {
	return NewTheme(true)
}

func NewTheme(isDark bool) *Theme {
	return NewThemeWithProfile(isDark, termstyle.ProfileTrueColor)
}

func NewThemeWithProfile(isDark bool, profile termstyle.Profile) *Theme {
	switch profile {
	case termstyle.ProfileANSI16, termstyle.ProfileANSI256, termstyle.ProfileTrueColor:
		return newColoredTheme(isDark, profile)
	case termstyle.ProfileNone:
		return newMonochromeTheme(isDark)
	default:
		return newMonochromeTheme(isDark)
	}
}

func pickColor(isDark bool, lightHex, darkHex string) color.Color {
	if isDark {
		return lipgloss.Color(darkHex)
	}
	return lipgloss.Color(lightHex)
}

func setColoredStyle(dst *lipgloss.Style, fg, bg color.Color, bold, padH bool) {
	s := lipgloss.NewStyle()
	if bold {
		s = s.Bold(true)
	}
	if fg != nil {
		s = s.Foreground(fg)
	}
	if bg != nil {
		s = s.Background(bg)
	}
	if padH {
		s = s.Padding(0, 1)
	}
	*dst = s
}

func setModalBorderStyle(dst *lipgloss.Style, borderFg color.Color) {
	s := lipgloss.NewStyle().Border(lipgloss.RoundedBorder())
	if borderFg != nil {
		s = s.BorderForeground(borderFg)
	}
	*dst = s.Padding(0, 1)
}

func setMonoStyle(dst *lipgloss.Style, bold, rev, under, faint, padH bool) {
	s := lipgloss.NewStyle()
	if bold {
		s = s.Bold(true)
	}
	if rev {
		s = s.Reverse(true)
	}
	if under {
		s = s.Underline(true)
	}
	if faint {
		s = s.Faint(true)
	}
	if padH {
		s = s.Padding(0, 1)
	}
	*dst = s
}

func newMonochromeTheme(isDark bool) *Theme {
	t := &Theme{
		IsDark:  isDark,
		Profile: termstyle.ProfileNone,
	}
	setMonoStyle(&t.Title, true, false, false, false, false)
	setMonoStyle(&t.TabActive, true, true, false, false, true)
	setMonoStyle(&t.TabIdle, false, false, false, false, true)
	setMonoStyle(&t.BannerWrn, true, false, true, false, true)
	setMonoStyle(&t.Selected, true, true, false, false, false)
	setMonoStyle(&t.MultiSelected, true, false, true, false, false)
	setMonoStyle(&t.Muted, false, false, false, true, false)
	setModalBorderStyle(&t.ModalBorder, nil)

	t.BannerErr = t.TabActive
	t.PausedBadge = t.TabActive
	t.Section = t.MultiSelected
	t.Footer = lipgloss.NewStyle()
	t.BarLow = t.Title
	t.BarWarn = t.Title
	t.BarCrit = t.Title
	t.BarTrack = t.Muted
	t.ModalTitle = t.Title
	t.FieldActive = t.Title
	t.FieldIdle = t.Footer
	t.FieldErr = t.Title
	t.Success = t.Title
	t.LogHighlight = t.Selected
	return t
}

func newColoredTheme(isDark bool, profile termstyle.Profile) *Theme {
	accent := pickColor(isDark, "#1D4ED8", "#7AA2F7")
	accentFg := pickColor(isDark, "#FFFFFF", "#1A1B26")
	titleFg := pickColor(isDark, "#0369A1", "#7DCFFF")
	idleFg := pickColor(isDark, "#475569", "#A9B1D6")
	mutedFg := pickColor(isDark, "#64748B", "#787C99")
	sectionFg := pickColor(isDark, "#6D28D9", "#BB9AF7")
	footerFg := pickColor(isDark, "#0F172A", "#C0CAF5")
	okFg := pickColor(isDark, "#15803D", "#9ECE6A")
	warnFg := pickColor(isDark, "#B45309", "#E0AF68")
	critFg := pickColor(isDark, "#B91C1C", "#F7768E")
	trackFg := pickColor(isDark, "#CBD5E1", "#3B4261")
	multiFg := pickColor(isDark, "#0F766E", "#2AC3DE")
	hlBg := pickColor(isDark, "#FDE047", "#E0AF68")
	hlFg := pickColor(isDark, "#0F172A", "#1A1B26")

	t := &Theme{
		IsDark:  isDark,
		Profile: profile,
	}
	setColoredStyle(&t.Title, titleFg, nil, true, false)
	setColoredStyle(&t.TabActive, accentFg, accent, true, true)
	setColoredStyle(&t.TabIdle, idleFg, nil, false, true)
	setColoredStyle(&t.BannerErr, lipgloss.Color("#FFFFFF"), critFg, true, true)
	setColoredStyle(&t.BannerWrn, hlFg, warnFg, true, true)
	setColoredStyle(&t.Selected, okFg, nil, true, false)
	setColoredStyle(&t.MultiSelected, multiFg, nil, true, false)
	setColoredStyle(&t.Muted, mutedFg, nil, false, false)
	setColoredStyle(&t.Section, sectionFg, nil, true, false)
	setColoredStyle(&t.Footer, footerFg, nil, false, false)
	setColoredStyle(&t.BarLow, okFg, nil, false, false)
	setColoredStyle(&t.BarWarn, warnFg, nil, false, false)
	setColoredStyle(&t.BarCrit, critFg, nil, false, false)
	setColoredStyle(&t.BarTrack, trackFg, nil, false, false)
	setModalBorderStyle(&t.ModalBorder, accent)
	setColoredStyle(&t.ModalTitle, accent, nil, true, false)
	setColoredStyle(&t.FieldErr, critFg, nil, true, false)
	setColoredStyle(&t.LogHighlight, hlFg, hlBg, true, false)

	t.FieldActive = t.ModalTitle
	t.FieldIdle = t.Footer
	t.Success = t.Selected
	t.PausedBadge = t.BannerWrn
	return t
}

func (t *Theme) progressStylePtr(percent float64) *lipgloss.Style {
	switch {
	case math.IsNaN(percent) || math.IsInf(percent, 0):
		return &t.Muted
	case percent > barCritThreshold:
		return &t.BarCrit
	case percent >= barWarnThreshold:
		return &t.BarWarn
	default:
		return &t.BarLow
	}
}

func (t *Theme) ProgressStyle(percent float64) lipgloss.Style {
	return *OrDefault(t).progressStylePtr(percent)
}

func RenderProgressBar(t *Theme, percent float64, width int) string {
	t = OrDefault(t)
	if width <= 0 {
		width = DefaultProgressBarWidth
	}
	if math.IsNaN(percent) || math.IsInf(percent, 0) {
		return "[" + t.BarTrack.Render(strings.Repeat("░", width)) + "]"
	}
	clamped := min(max(percent, 0.0), 100.0)
	filled := int(math.Round(clamped / 100.0 * float64(width)))
	filled = min(max(filled, 0), width)
	empty := width - filled

	var b strings.Builder
	b.WriteByte('[')
	if filled > 0 {
		b.WriteString(t.progressStylePtr(clamped).Render(strings.Repeat("█", filled)))
	}
	if empty > 0 {
		b.WriteString(t.BarTrack.Render(strings.Repeat("░", empty)))
	}
	b.WriteByte(']')
	return b.String()
}
