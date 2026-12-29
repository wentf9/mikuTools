package execrepl

import (
	"unicode"
	"unicode/utf8"

	"github.com/wentf9/xops-cli/internal/i18n"
)

// ParseArgvLine lexes a shell-like argument line for `:argv <cmd> [args...]`.
// It supports single quotes, double quotes (with \", \\, \$, \` escapes), unquoted
// backslash escapes, concatenated segments (e.g. foo'bar'), and empty quoted args
// ("" and ”). Unclosed quotes and dangling trailing backslashes return ErrSyntax.
func ParseArgvLine(raw string) ([]string, error) {
	var args []string
	var cur []byte
	inToken := false

	for i := 0; i < len(raw); {
		r, sz := utf8.DecodeRuneInString(raw[i:])
		if unicode.IsSpace(r) {
			if inToken {
				args = append(args, string(cur))
				cur = cur[:0]
				inToken = false
			}
			i += sz
			continue
		}

		inToken = true
		switch r {
		case '\'':
			nextCur, nextIdx, ok := readArgvSingleQuoted(raw, i+sz, cur)
			if !ok {
				return nil, i18n.EF(ErrSyntax, i18n.KeySFTPUnclosedQuote)
			}
			cur = nextCur
			i = nextIdx
		case '"':
			nextCur, nextIdx, ok := readArgvDoubleQuoted(raw, i+sz, cur)
			if !ok {
				return nil, i18n.EF(ErrSyntax, i18n.KeySFTPUnclosedQuote)
			}
			cur = nextCur
			i = nextIdx
		case '\\':
			if i+sz >= len(raw) {
				return nil, i18n.EF(ErrSyntax, i18n.KeySFTPUnclosedQuote)
			}
			_, escSz := utf8.DecodeRuneInString(raw[i+sz:])
			cur = append(cur, raw[i+sz:i+sz+escSz]...)
			i += sz + escSz
		default:
			cur = append(cur, raw[i:i+sz]...)
			i += sz
		}
	}

	if inToken {
		args = append(args, string(cur))
	}
	return args, nil
}

func readArgvSingleQuoted(raw string, start int, dst []byte) ([]byte, int, bool) {
	for i := start; i < len(raw); i++ {
		if raw[i] == '\'' {
			return dst, i + 1, true
		}
		dst = append(dst, raw[i])
	}
	return dst, len(raw), false
}

func readArgvDoubleQuoted(raw string, start int, dst []byte) ([]byte, int, bool) {
	for i := start; i < len(raw); {
		ch := raw[i]
		if ch == '"' {
			return dst, i + 1, true
		}
		if ch == '\\' {
			if i+1 >= len(raw) {
				return dst, len(raw), false
			}
			nxt := raw[i+1]
			if nxt == '"' || nxt == '\\' || nxt == '$' || nxt == '`' {
				dst = append(dst, nxt)
				i += 2
				continue
			}
			dst = append(dst, '\\')
			i++
			continue
		}
		dst = append(dst, ch)
		i++
	}
	return dst, len(raw), false
}
