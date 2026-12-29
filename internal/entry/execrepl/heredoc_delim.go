package execrepl

import "unicode/utf8"

func isDelimLeadTerminator(line string, pos int) bool {
	if pos >= len(line) {
		return true
	}
	ch := line[pos]
	return ch == '#' || isShellMetaByte(ch)
}

func (sc *shellLineScanner) stepLessLess(inCmdSubst bool) {
	if inCmdSubst {
		top := &sc.frames[len(sc.frames)-1]
		top.cmdPos = false
		top.allowEsac = false
		top.cmdPrefix = cmdPrefixNone
	}
	if hasPrefixAt(sc.line, sc.pos, "<<<") {
		for sc.pos < len(sc.line) && sc.line[sc.pos] == '<' {
			sc.pos++
		}
		sc.wordStart = true
		return
	}
	i := sc.pos + 2
	st := pendingDelimState{active: true}
	if i < len(sc.line) && sc.line[i] == '-' {
		st.stripTabs = true
		i++
	}
	for i < len(sc.line) && (sc.line[i] == ' ' || sc.line[i] == '\t') {
		st.sawSpaceAfter = true
		i++
	}
	if isDelimLeadTerminator(sc.line, i) {
		sc.pos = i
		sc.wordStart = true
		return
	}
	sc.pendingDelim = st
	sc.pos = i
	sc.continueHeredocDelimWord()
}

func (sc *shellLineScanner) resumePendingDelim() {
	st := &sc.pendingDelim
	if st.quoteMode != delimQuoteNone {
		if !sc.resumeQuotedDelim() {
			return
		}
		sc.continueHeredocDelimWord()
		return
	}
	if len(st.buf) == 0 && !st.sawQuote {
		if !st.stripTabs && !st.sawSpaceAfter && sc.pos < len(sc.line) && sc.line[sc.pos] == '-' {
			st.stripTabs = true
			sc.pos++
		}
		for sc.pos < len(sc.line) && (sc.line[sc.pos] == ' ' || sc.line[sc.pos] == '\t') {
			st.sawSpaceAfter = true
			sc.pos++
		}
		if isDelimLeadTerminator(sc.line, sc.pos) {
			*st = pendingDelimState{}
			sc.wordStart = true
			return
		}
	}
	sc.continueHeredocDelimWord()
}

func (sc *shellLineScanner) resumeQuotedDelim() bool {
	st := &sc.pendingDelim
	var nextIdx int
	var closed, cont bool
	switch st.quoteMode {
	case delimQuoteDouble:
		st.buf, nextIdx, closed, cont = readHeredocDoubleQuoted(sc.line, sc.pos, st.buf)
	case delimQuoteSingle:
		st.buf, nextIdx, closed = readArgvSingleQuoted(sc.line, sc.pos, st.buf)
	case delimQuoteANSIC:
		st.buf, nextIdx, closed = readANSICQuoted(sc.line, sc.pos, st.buf)
	}
	_, stopWord := sc.finishQuotedDelimSegment(st.quoteMode, nextIdx, closed, cont)
	return !stopWord
}

func (sc *shellLineScanner) finishQuotedDelimSegment(
	mode delimQuoteMode,
	nextIdx int,
	closed, cont bool,
) (int, bool) {
	st := &sc.pendingDelim
	if cont {
		st.quoteMode = mode
		sc.pos = nextIdx
		sc.trailingCont = true
		sc.stop = true
		return nextIdx, true
	}
	if !closed {
		*st = pendingDelimState{}
		sc.pos = nextIdx
		sc.wordStart = true
		return nextIdx, true
	}
	st.quoteMode = delimQuoteNone
	sc.pos = nextIdx
	return nextIdx, false
}

func (sc *shellLineScanner) continueHeredocDelimWord() {
	st := &sc.pendingDelim
	i := sc.pos
	for i < len(sc.line) {
		ch := sc.line[i]
		if ch == ' ' || ch == '\t' || ch == '\r' || isShellMetaByte(ch) {
			break
		}
		nextIdx, done := sc.stepDelimSegment(ch, i+1)
		i = nextIdx
		if done {
			return
		}
	}
	sc.pos = i
	if len(st.buf) == 0 && !st.sawQuote {
		*st = pendingDelimState{}
		sc.wordStart = true
		return
	}
	sc.appendHeredoc(heredocSpec{
		delim:            string(st.buf),
		stripTabs:        st.stripTabs,
		inBacktick:       sc.inBacktick,
		backtickInDouble: sc.backtickInDouble,
	})
	*st = pendingDelimState{}
	sc.wordStart = false
}

func (sc *shellLineScanner) stepDelimSegment(ch byte, nxt int) (nextIdx int, stopWord bool) {
	st := &sc.pendingDelim
	switch ch {
	case '\'':
		st.sawQuote = true
		var closed bool
		st.buf, nextIdx, closed = readArgvSingleQuoted(sc.line, nxt, st.buf)
		return sc.finishQuotedDelimSegment(delimQuoteSingle, nextIdx, closed, false)
	case '$':
		return sc.stepDelimDollar(nxt)
	case '`':
		var closed bool
		st.buf, nextIdx, closed = readLiteralBacktickDelim(sc.line, nxt, st.buf)
		return sc.finishQuotedDelimSegment(delimQuoteNone, nextIdx, closed, false)
	case '"':
		st.sawQuote = true
		var closed, cont bool
		st.buf, nextIdx, closed, cont = readHeredocDoubleQuoted(sc.line, nxt, st.buf)
		return sc.finishQuotedDelimSegment(delimQuoteDouble, nextIdx, closed, cont)
	case '\\':
		return sc.consumeUnquotedDelimEscape(nxt)
	default:
		st.buf = append(st.buf, ch)
		return nxt, false
	}
}

func (sc *shellLineScanner) stepDelimDollar(nxt int) (nextIdx int, stopWord bool) {
	st := &sc.pendingDelim
	if nxt < len(sc.line) {
		switch sc.line[nxt] {
		case '\'':
			st.sawQuote = true
			var closed bool
			st.buf, nextIdx, closed = readANSICQuoted(sc.line, nxt+1, st.buf)
			return sc.finishQuotedDelimSegment(delimQuoteANSIC, nextIdx, closed, false)
		case '"':
			st.sawQuote = true
			var closed, cont bool
			st.buf, nextIdx, closed, cont = readHeredocDoubleQuoted(sc.line, nxt+1, st.buf)
			return sc.finishQuotedDelimSegment(delimQuoteDouble, nextIdx, closed, cont)
		case '(':
			var closed bool
			st.buf, nextIdx, closed = readLiteralPairedDelim(sc.line, nxt-1, '(', ')', st.buf)
			return sc.finishQuotedDelimSegment(delimQuoteNone, nextIdx, closed, false)
		case '{':
			var closed bool
			st.buf, nextIdx, closed = readLiteralPairedDelim(sc.line, nxt-1, '{', '}', st.buf)
			return sc.finishQuotedDelimSegment(delimQuoteNone, nextIdx, closed, false)
		}
	}
	st.buf = append(st.buf, '$')
	return nxt, false
}

func readLiteralBacktickDelim(raw string, start int, dst []byte) ([]byte, int, bool) {
	dst = append(dst, '`')
	for i := start; i < len(raw); {
		ch := raw[i]
		if ch == '`' {
			dst = append(dst, '`')
			return dst, i + 1, true
		}
		if ch == '\\' && i+1 < len(raw) {
			dst = append(dst, raw[i], raw[i+1])
			i += 2
			continue
		}
		dst = append(dst, ch)
		i++
	}
	return dst, len(raw), false
}

func readLiteralPairedDelim(raw string, start int, openCh, closeCh byte, dst []byte) ([]byte, int, bool) {
	// start points at '$'; start+1 is openCh.
	dst = append(dst, raw[start], openCh)
	depth := 1
	quote := delimQuoteNone
	for i := start + 2; i < len(raw); {
		ch := raw[i]
		if quote != delimQuoteNone {
			dst, quote, i = appendLiteralDelimQuoted(raw, i, quote, dst)
			continue
		}
		if ch == '\\' && i+1 < len(raw) {
			dst = append(dst, raw[i], raw[i+1])
			i += 2
			continue
		}
		if ch == '\'' {
			dst = append(dst, ch)
			quote = delimQuoteSingle
			i++
			continue
		}
		if ch == '"' {
			dst = append(dst, ch)
			quote = delimQuoteDouble
			i++
			continue
		}
		if ch == '$' && i+1 < len(raw) && raw[i+1] == '\'' {
			dst = append(dst, raw[i], raw[i+1])
			quote = delimQuoteANSIC
			i += 2
			continue
		}
		if ch == openCh {
			depth++
		} else if ch == closeCh {
			depth--
			dst = append(dst, ch)
			if depth == 0 {
				return dst, i + 1, true
			}
			i++
			continue
		}
		dst = append(dst, ch)
		i++
	}
	return dst, len(raw), false
}

func appendLiteralDelimQuoted(raw string, i int, quote delimQuoteMode, dst []byte) ([]byte, delimQuoteMode, int) {
	ch := raw[i]
	switch quote {
	case delimQuoteSingle:
		dst = append(dst, ch)
		if ch == '\'' {
			return dst, delimQuoteNone, i + 1
		}
		return dst, quote, i + 1
	case delimQuoteDouble:
		if ch == '\\' && i+1 < len(raw) {
			return append(dst, raw[i], raw[i+1]), quote, i + 2
		}
		dst = append(dst, ch)
		if ch == '"' {
			return dst, delimQuoteNone, i + 1
		}
		return dst, quote, i + 1
	case delimQuoteANSIC:
		if ch == '\\' && i+1 < len(raw) {
			return append(dst, raw[i], raw[i+1]), quote, i + 2
		}
		dst = append(dst, ch)
		if ch == '\'' {
			return dst, delimQuoteNone, i + 1
		}
		return dst, quote, i + 1
	default:
		return append(dst, ch), delimQuoteNone, i + 1
	}
}

func (sc *shellLineScanner) consumeUnquotedDelimEscape(pos int) (nextIdx int, stopWord bool) {
	st := &sc.pendingDelim
	if pos >= len(sc.line) {
		sc.pos = pos
		sc.trailingCont = true
		sc.stop = true
		return pos, true
	}
	ch := sc.line[pos]
	if ch >= utf8.RuneSelf {
		_, sz := utf8.DecodeRuneInString(sc.line[pos:])
		st.buf = append(st.buf, sc.line[pos:pos+sz]...)
		return pos + sz, false
	}
	st.buf = append(st.buf, ch)
	return pos + 1, false
}

func readHeredocDoubleQuoted(raw string, start int, dst []byte) (out []byte, nextIdx int, closed, trailingCont bool) {
	for i := start; i < len(raw); {
		ch := raw[i]
		if ch == '"' {
			return dst, i + 1, true, false
		}
		if ch == '\\' {
			if i+1 >= len(raw) {
				return dst, len(raw), false, true
			}
			nxt := raw[i+1]
			if nxt == '"' || nxt == '\\' || nxt == '$' || nxt == '`' {
				dst = append(dst, nxt)
				i += 2
				continue
			}
			dst = append(dst, '\\', nxt)
			i += 2
			continue
		}
		dst = append(dst, ch)
		i++
	}
	return dst, len(raw), false, false
}

func readANSICQuoted(raw string, start int, dst []byte) ([]byte, int, bool) {
	for i := start; i < len(raw); {
		ch := raw[i]
		if ch == '\'' {
			return dst, i + 1, true
		}
		if ch != '\\' {
			dst = append(dst, ch)
			i++
			continue
		}
		if i+1 >= len(raw) {
			return dst, len(raw), false
		}
		dst, i = appendANSICEscape(raw, i+1, dst)
	}
	return dst, len(raw), false
}

func appendANSICEscape(raw string, escPos int, dst []byte) ([]byte, int) {
	ch := raw[escPos]
	if single, ok := simpleANSICEscape(ch); ok {
		return append(dst, single), escPos + 1
	}
	switch ch {
	case 'x':
		if val, end, ok := scanHexDigits(raw, escPos+1, 2); ok {
			return append(dst, byte(val)), end
		}
	case 'u':
		if val, end, ok := scanHexDigits(raw, escPos+1, 4); ok {
			return utf8.AppendRune(dst, rune(val)), end
		}
	case 'U':
		if val, end, ok := scanHexDigits(raw, escPos+1, 8); ok {
			return utf8.AppendRune(dst, rune(val)), end
		}
	case 'c':
		if out, end, ok := appendANSICCtrlEscape(raw, escPos+1, dst); ok {
			return out, end
		}
	case '0', '1', '2', '3', '4', '5', '6', '7':
		val, end := scanOctalDigits(raw, escPos, 3)
		return append(dst, byte(val&0xff)), end
	}
	_, sz := utf8.DecodeRuneInString(raw[escPos:])
	dst = append(dst, '\\')
	dst = append(dst, raw[escPos:escPos+sz]...)
	return dst, escPos + sz
}

func appendANSICCtrlEscape(raw string, pos int, dst []byte) ([]byte, int, bool) {
	if pos >= len(raw) || raw[pos] == '\'' {
		return dst, pos, false
	}
	if raw[pos] == '\\' && pos+1 < len(raw) {
		switch raw[pos+1] {
		case '\\':
			return append(dst, '\\'&0x1f), pos + 2, true
		case '\'':
			return append(dst, '\\'&0x1f, '\''), pos + 2, true
		}
	}
	ctrl := raw[pos] & 0x1f
	if raw[pos] == '?' {
		ctrl = 0x7f
	}
	return append(dst, ctrl), pos + 1, true
}

func simpleANSICEscape(ch byte) (byte, bool) {
	switch ch {
	case 'a':
		return '\a', true
	case 'b':
		return '\b', true
	case 'e', 'E':
		return 0x1b, true
	case 'f':
		return '\f', true
	case 'n':
		return '\n', true
	case 'r':
		return '\r', true
	case 't':
		return '\t', true
	case 'v':
		return '\v', true
	case '\\', '\'', '"', '?':
		return ch, true
	default:
		return 0, false
	}
}

func scanHexDigits(s string, start, maxDigits int) (val uint32, end int, ok bool) {
	i := start
	for i < len(s) && i-start < maxDigits {
		d, valid := hexDigitValue(s[i])
		if !valid {
			break
		}
		val = (val << 4) | d
		i++
	}
	return val, i, i > start
}

func hexDigitValue(ch byte) (uint32, bool) {
	switch {
	case ch >= '0' && ch <= '9':
		return uint32(ch - '0'), true
	case ch >= 'a' && ch <= 'f':
		return uint32(ch-'a') + 10, true
	case ch >= 'A' && ch <= 'F':
		return uint32(ch-'A') + 10, true
	default:
		return 0, false
	}
}

func scanOctalDigits(s string, start, maxDigits int) (val uint32, end int) {
	i := start
	for i < len(s) && i-start < maxDigits && s[i] >= '0' && s[i] <= '7' {
		val = (val << 3) | uint32(s[i]-'0')
		i++
	}
	return val, i
}

func matchBareWord(line string, pos int) (word string, end int, ok bool) {
	if pos >= len(line) {
		return "", pos, false
	}
	ch := line[pos]
	if ch == '!' || ch == '{' || ch == '}' {
		if pos+1 == len(line) || isWordBoundaryByte(line[pos+1]) {
			return line[pos : pos+1], pos + 1, true
		}
		return "", pos, false
	}
	if ch < 'a' || ch > 'z' {
		return "", pos, false
	}
	i := pos
	for i < len(line) && isWordCharByte(line[i]) {
		i++
	}
	if i < len(line) && !isWordBoundaryByte(line[i]) {
		return "", pos, false
	}
	return line[pos:i], i, true
}

func isWordCharByte(ch byte) bool {
	return (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '_'
}

func isWordBoundaryByte(ch byte) bool {
	return ch == ' ' || ch == '\t' || ch == '\r' || ch == '`' || isShellMetaByte(ch)
}

func hasPrefixAt(s string, idx int, prefix string) bool {
	return idx+len(prefix) <= len(s) && s[idx:idx+len(prefix)] == prefix
}

func isShellMetaByte(ch byte) bool {
	switch ch {
	case ';', '&', '|', '(', ')', '<', '>':
		return true
	default:
		return false
	}
}

func (sc *shellLineScanner) stepArraySubscript() {
	top, _ := sc.topFrame()
	ch := sc.line[sc.pos]
	if ok, spec := sc.isDollarArithAt(); ok {
		sc.pushArithFrame(spec, sc.pos, 3)
		return
	}
	switch {
	case ch == '[':
		top.bracketDepth++
		sc.pos++
	case ch == ']':
		top.bracketDepth--
		sc.pos++
		if top.bracketDepth <= 0 {
			sc.popFrame()
			sc.wordStart = false
		}
	case ch == '\'':
		sc.pushFrame(scanFrame{kind: frameSingleQuote})
		sc.pos++
	case ch == '"':
		sc.pushFrame(scanFrame{kind: frameDoubleQuote})
		sc.pos++
	case hasPrefixAt(sc.line, sc.pos, "$'"):
		sc.pushFrame(scanFrame{kind: frameANSICQuote})
		sc.pos += 2
	case ch == '\\':
		if sc.pos+1 >= len(sc.line) {
			sc.trailingCont = true
			sc.stop = true
			return
		}
		_, sz := utf8.DecodeRuneInString(sc.line[sc.pos+1:])
		sc.pos += 1 + sz
	case hasPrefixAt(sc.line, sc.pos, "$("):
		sc.pushCmdSubst()
	case hasPrefixAt(sc.line, sc.pos, "${"):
		sc.pushFrame(scanFrame{kind: frameParamExpand})
		sc.pos += 2
	case ch == '`':
		sc.pushBacktick(false)
	default:
		sc.pos++
	}
}

func (sc *shellLineScanner) tryStepArraySubscript(inCmdSubst bool) bool {
	if sc.matchParensOnly || !sc.wordStart || sc.pos >= len(sc.line) {
		return false
	}
	ch := sc.line[sc.pos]
	var bracketPos int
	switch {
	case ch == '[':
		bracketPos = sc.pos
	case isIdentStartByte(ch):
		i := sc.pos + 1
		for i < len(sc.line) && isWordCharByte(sc.line[i]) {
			i++
		}
		if i >= len(sc.line) || sc.line[i] != '[' {
			return false
		}
		bracketPos = i
	default:
		return false
	}
	if !sc.isValidArraySubscriptOpen(bracketPos) {
		return false
	}
	sc.noteNonKeywordWord(inCmdSubst)
	sc.pushFrame(scanFrame{
		kind:         frameArraySubscript,
		bracketDepth: 1,
	})
	sc.wordStart = false
	sc.pos = bracketPos + 1
	return true
}

func (sc *shellLineScanner) isValidArraySubscriptOpen(bracketPos int) bool {
	if !sc.subReady {
		sc.buildSubscriptEndTable()
	}
	_, ok := sc.subValid[bracketPos]
	return ok
}

func (sc *shellLineScanner) buildSubscriptEndTable() {
	sc.subReady = true
	var bStack []int
	quote := delimQuoteNone
	for i := sc.pos; i < len(sc.line); {
		ch := sc.line[i]
		if quote != delimQuoteNone {
			quote, i = advanceSubscriptQuote(sc.line, i, quote)
			continue
		}
		switch ch {
		case '\\':
			if i+1 < len(sc.line) {
				_, sz := utf8.DecodeRuneInString(sc.line[i+1:])
				i += 1 + sz
				continue
			}
			i++
		case '\'':
			quote = delimQuoteSingle
			i++
		case '"':
			quote = delimQuoteDouble
			i++
		case '`':
			i = skipBacktickSpan(sc.line, i+1)
		case '$':
			if i+1 < len(sc.line) && sc.line[i+1] == '\'' {
				quote = delimQuoteANSIC
				i += 2
				continue
			}
			i++
		case '[':
			bStack = append(bStack, i)
			i++
		case ']':
			if len(bStack) > 0 {
				openIdx := bStack[len(bStack)-1]
				bStack = bStack[:len(bStack)-1]
				if isArrayAssignAfterBracket(sc.line, i+1) {
					if sc.subValid == nil {
						sc.subValid = make(map[int]struct{}, 2)
					}
					sc.subValid[openIdx] = struct{}{}
				}
			}
			i++
		default:
			i++
		}
	}
}

func advanceSubscriptQuote(line string, i int, quote delimQuoteMode) (delimQuoteMode, int) {
	ch := line[i]
	switch quote {
	case delimQuoteSingle:
		if ch == '\'' {
			return delimQuoteNone, i + 1
		}
		return quote, i + 1
	case delimQuoteDouble:
		if ch == '\\' && i+1 < len(line) {
			_, sz := utf8.DecodeRuneInString(line[i+1:])
			return quote, i + 1 + sz
		}
		if ch == '"' {
			return delimQuoteNone, i + 1
		}
		return quote, i + 1
	case delimQuoteANSIC:
		if ch == '\\' && i+1 < len(line) {
			_, sz := utf8.DecodeRuneInString(line[i+1:])
			return quote, i + 1 + sz
		}
		if ch == '\'' {
			return delimQuoteNone, i + 1
		}
		return quote, i + 1
	default:
		return delimQuoteNone, i + 1
	}
}

func skipBacktickSpan(line string, start int) int {
	for i := start; i < len(line); {
		ch := line[i]
		if ch == '`' {
			return i + 1
		}
		if ch == '\\' && i+1 < len(line) {
			_, sz := utf8.DecodeRuneInString(line[i+1:])
			i += 1 + sz
			continue
		}
		i++
	}
	return len(line)
}

func isArrayAssignAfterBracket(line string, pos int) bool {
	if pos >= len(line) {
		return false
	}
	if line[pos] == '=' {
		return true
	}
	return line[pos] == '+' && pos+1 < len(line) && line[pos+1] == '='
}

func isIdentStartByte(ch byte) bool {
	return (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || ch == '_'
}
