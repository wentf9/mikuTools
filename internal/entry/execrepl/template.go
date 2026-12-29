package execrepl

import "strings"

// ScissorsLine marks the boundary below which editor guidance comments are stripped.
const ScissorsLine = "# ------------------------ >8 ------------------------"

// BuildEditTemplate renders the initial buffer for --edit / :edit.
// When initialDraft is empty, line 1 is left blank so a shebang (e.g. #!/usr/bin/env bash)
// works on line 1, followed by ScissorsLine and commented guidance lines.
func BuildEditTemplate(initialDraft string, headerCommentLines []string) string {
	var b strings.Builder
	draft := normalizeTemplateNewlines(initialDraft)
	if draft == "" {
		b.WriteByte('\n')
	} else {
		b.WriteString(draft)
		if !strings.HasSuffix(draft, "\n") {
			b.WriteByte('\n')
		}
	}
	b.WriteString(ScissorsLine)
	b.WriteByte('\n')
	for _, rawLine := range headerCommentLines {
		norm := normalizeTemplateNewlines(rawLine)
		for _, sub := range strings.Split(norm, "\n") {
			switch {
			case sub == "":
				b.WriteString("#\n")
			case strings.HasPrefix(sub, "#"):
				b.WriteString(sub)
				b.WriteByte('\n')
			default:
				b.WriteString("# ")
				b.WriteString(sub)
				b.WriteByte('\n')
			}
		}
	}
	return b.String()
}

// ExtractEditedScript strips a leading UTF-8 BOM if present, normalizes CRLF and bare CR
// to LF, strips ScissorsLine and everything after it if present, and preserves user `#`
// comments above the scissors line intact.
// Following `git commit --cleanup=scissors` conventions, cutting occurs at the first line
// matching ScissorsLine; an initialDraft containing that literal line on its own line
// will therefore be truncated there on round-trip.
// When the remaining text is empty or whitespace-only, it returns ("", false) to signal cancel.
func ExtractEditedScript(raw string) (script string, ok bool) {
	cleaned := strings.TrimPrefix(raw, "\xef\xbb\xbf")
	cleaned = normalizeTemplateNewlines(cleaned)
	if cutIdx, found := findScissorsLineOffset(cleaned); found {
		cleaned = cleaned[:cutIdx]
	}
	if strings.TrimSpace(cleaned) == "" {
		return "", false
	}
	return cleaned, true
}

func normalizeTemplateNewlines(s string) string {
	norm := strings.ReplaceAll(s, "\r\n", "\n")
	return strings.ReplaceAll(norm, "\r", "\n")
}

func findScissorsLineOffset(text string) (int, bool) {
	offset := 0
	for offset <= len(text) {
		rel := strings.IndexByte(text[offset:], '\n')
		var line string
		var nextOffset int
		if rel < 0 {
			line = text[offset:]
			nextOffset = len(text) + 1
		} else {
			line = text[offset : offset+rel]
			nextOffset = offset + rel + 1
		}
		if strings.TrimRight(line, " \t") == ScissorsLine {
			return offset, true
		}
		offset = nextOffset
	}
	return 0, false
}
