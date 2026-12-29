package lineedit

import (
	"strings"

	"github.com/wentf9/xops-cli/core/domain/security"
	"github.com/wentf9/xops-cli/internal/entry/internal/termkit"
)

func SanitizeDisplay(s string) string {
	return termkit.SanitizeDisplay(s)
}

func isUnsafeDisplayRune(r rune) bool {
	return termkit.IsUnsafeDisplayRune(r)
}

func sanitizePreserveTabs(s string) string {
	stripped := security.StripTerminalEscapes(s, security.TerminalStripOptions{PreserveNewlines: true})
	if !strings.ContainsAny(stripped, "\r\n") {
		return stripped
	}
	var b strings.Builder
	b.Grow(len(stripped))
	for _, r := range stripped {
		if r == '\r' || r == '\n' {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}
