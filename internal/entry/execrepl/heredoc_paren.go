package execrepl

import "unicode/utf8"

func (sc *shellLineScanner) recordMatchParen(ch byte) {
	if ch == '(' {
		sc.pmStack = append(sc.pmStack, sc.pos)
		return
	}
	if len(sc.pmStack) > 0 {
		openIdx := sc.pmStack[len(sc.pmStack)-1]
		sc.pmStack = sc.pmStack[:len(sc.pmStack)-1]
		sc.pmMatch[openIdx] = sc.pos + 1
	}
}

func (sc *shellLineScanner) ensureParenMatchTable() {
	if sc.pmReady {
		return
	}
	sc.pmReady = true
	rem := len(sc.line) - sc.pos
	frames := cloneScanFramesForRemaining(sc.frames, rem)
	sub := shellLineScanner{
		line:            sc.line,
		pos:             sc.pos,
		frames:          frames,
		wordStart:       sc.wordStart,
		matchParensOnly: true,
		pmMatch:         make([]int, len(sc.line)),
	}
	for sub.pos < len(sub.line) && !sub.stop {
		sub.step()
	}
	sc.pmMatch = sub.pmMatch
	sc.pmTrailingCont = sub.trailingCont
}

func (sc *shellLineScanner) pushCmdSubst() {
	sc.pushFrame(scanFrame{
		kind:         frameCmdSubst,
		cmdPos:       true,
		pmBase:       len(sc.pmStack),
		openParenPos: sc.pos + 2,
	})
	sc.wordStart = true
	sc.pos += 2
}

func (sc *shellLineScanner) isArithRejectedAt(pos int) bool {
	if len(sc.rejectedArith) == 0 {
		return false
	}
	_, rejected := sc.rejectedArith[arithPos{lineIdx: sc.lineIdx, bytePos: pos}]
	return rejected
}

func (sc *shellLineScanner) isDollarArithAt() (ok, speculative bool) {
	if sc.matchParensOnly || !hasPrefixAt(sc.line, sc.pos, "$((") || sc.isArithRejectedAt(sc.pos) {
		return false, false
	}
	return sc.isDollarArith(sc.pos + 1)
}

func (sc *shellLineScanner) isBareArithAt() (ok, speculative bool) {
	if sc.matchParensOnly || !hasPrefixAt(sc.line, sc.pos, "((") || sc.isArithRejectedAt(sc.pos) || !sc.canStartBareArith() {
		return false, false
	}
	return sc.isArithDoubleParen(sc.pos)
}

func (sc *shellLineScanner) isDollarArith(pos int) (ok, speculative bool) {
	if pos+1 >= len(sc.line) {
		return false, false
	}
	sc.ensureParenMatchTable()
	c0 := sc.pmMatch[pos] - 1
	c1 := sc.pmMatch[pos+1] - 1
	if c1 >= 0 {
		if c0 == c1+1 {
			return true, false
		}
		if c0 < 0 && sc.pmTrailingCont && c1 == len(sc.line)-2 && sc.line[c1+1] == '\\' {
			return true, true
		}
		return false, false
	}
	if c0 < 0 {
		return true, true
	}
	return false, false
}

func (sc *shellLineScanner) canStartBareArith() bool {
	if sc.wordStart {
		return true
	}
	if sc.pos == 0 {
		return false
	}
	prev := sc.line[sc.pos-1]
	if prev == '!' || prev == '{' {
		return sc.pos == 1 || isBareArithPreBoundary(sc.line[sc.pos-2])
	}
	if !isWordCharByte(prev) {
		return false
	}
	wStart := sc.pos
	for wStart > 0 && isWordCharByte(sc.line[wStart-1]) {
		wStart--
	}
	if wStart > 0 && !isBareArithPreBoundary(sc.line[wStart-1]) {
		return false
	}
	switch sc.line[wStart:sc.pos] {
	case "for", "if", "elif", "while", "until", "do", "then", "else", "time", "coproc":
		return true
	default:
		return false
	}
}

func isBareArithPreBoundary(ch byte) bool {
	return ch == ' ' || ch == '\t' || ch == '\r' || ch == '`' || ch == '{' || ch == '!' || isShellMetaByte(ch)
}

func (sc *shellLineScanner) isArithDoubleParen(pos int) (ok, speculative bool) {
	if pos+1 >= len(sc.line) {
		return false, false
	}
	sc.ensureParenMatchTable()
	c0 := sc.pmMatch[pos] - 1
	c1 := sc.pmMatch[pos+1] - 1
	if c1 >= 0 {
		if c0 == c1+1 {
			return true, false
		}
		if c0 < 0 && sc.pmTrailingCont && c1 == len(sc.line)-2 && sc.line[c1+1] == '\\' {
			return true, true
		}
		return false, false
	}
	if c0 < 0 && (sc.moreQueued || sc.pmTrailingCont) {
		return true, true
	}
	return false, false
}

func (sc *shellLineScanner) inActiveCasePattern(top *scanFrame) bool {
	if len(top.caseStack) == 0 {
		return false
	}
	cf := top.caseStack[len(top.caseStack)-1]
	return cf.phase == caseInPattern && top.parenDepth == cf.baseParenDepth
}

func (sc *shellLineScanner) noteNonKeywordWord(inCmdSubst bool) {
	if !inCmdSubst {
		return
	}
	top := &sc.frames[len(sc.frames)-1]
	if top.cmdPrefix == cmdPrefixFuncName || top.cmdPrefix == cmdPrefixCoproc {
		top.cmdPrefix = cmdPrefixNone
		top.cmdPos = true
		top.allowEsac = false
		return
	}
	top.cmdPrefix = cmdPrefixNone
	top.cmdPos = false
	top.allowEsac = false
	if len(top.caseStack) > 0 {
		cf := top.caseStack[len(top.caseStack)-1]
		if top.parenDepth == cf.baseParenDepth {
			switch cf.phase {
			case caseExpectIn:
				if !cf.sawSubject {
					top.topCaseMut().sawSubject = true
				}
			case caseInPattern:
				if cf.patternStart {
					top.topCaseMut().patternStart = false
				}
			}
		}
	}
}

func (sc *shellLineScanner) tryStepTimeFlag(top *scanFrame) bool {
	if top.cmdPrefix != cmdPrefixTime {
		return false
	}
	if hasPrefixAt(sc.line, sc.pos, "-p") && (sc.pos+2 == len(sc.line) || isWordBoundaryByte(sc.line[sc.pos+2])) {
		top.cmdPos = true
		top.allowEsac = false
		sc.wordStart = false
		sc.pos += 2
		return true
	}
	if hasPrefixAt(sc.line, sc.pos, "--") && (sc.pos+2 == len(sc.line) || isWordBoundaryByte(sc.line[sc.pos+2])) {
		top.cmdPrefix = cmdPrefixNone
		top.cmdPos = true
		top.allowEsac = false
		sc.wordStart = false
		sc.pos += 2
		return true
	}
	return false
}

func (sc *shellLineScanner) tryStepCmdSubstKeyword() bool {
	top := &sc.frames[len(sc.frames)-1]
	if sc.tryStepTimeFlag(top) {
		return true
	}
	word, end, ok := matchBareWord(sc.line, sc.pos)
	if !ok {
		return false
	}
	if top.cmdPrefix == cmdPrefixFuncName {
		top.cmdPrefix = cmdPrefixNone
		top.cmdPos = true
		top.allowEsac = false
		sc.wordStart = false
		sc.pos = end
		return true
	}
	if len(top.caseStack) > 0 {
		cf := top.caseStack[len(top.caseStack)-1]
		if top.parenDepth == cf.baseParenDepth {
			if sc.applyCaseKeyword(top, cf, word, end) {
				return true
			}
			if cf.phase != caseInBody {
				return false
			}
		}
	}
	if sc.applyCompoundEndKeyword(top, word, end) {
		return true
	}
	if !top.cmdPos {
		return false
	}
	return sc.applyCmdPosKeyword(top, word, end)
}

func (sc *shellLineScanner) applyCompoundEndKeyword(top *scanFrame, word string, end int) bool {
	if !top.cmdPos && !top.allowEsac {
		return false
	}
	switch word {
	case "}", "fi", "done":
		top.cmdPrefix = cmdPrefixNone
		top.cmdPos = false
		top.allowEsac = true
		top.allowEsacFromAmp = false
		sc.wordStart = false
		sc.pos = end
		return true
	default:
		return false
	}
}

func (sc *shellLineScanner) applyCmdPosKeyword(top *scanFrame, word string, end int) bool {
	switch word {
	case "case":
		top.pushCase(caseFrame{
			phase:          caseExpectIn,
			baseParenDepth: top.parenDepth,
		})
		top.cmdPrefix = cmdPrefixNone
		top.cmdPos = false
		top.allowEsac = false
		sc.wordStart = false
		sc.pos = end
		return true
	case "function":
		top.cmdPrefix = cmdPrefixFuncName
		top.cmdPos = false
		top.allowEsac = false
		sc.wordStart = false
		sc.pos = end
		return true
	case "time":
		top.cmdPrefix = cmdPrefixTime
		top.cmdPos = true
		top.allowEsac = false
		sc.wordStart = false
		sc.pos = end
		return true
	case "coproc":
		top.cmdPrefix = cmdPrefixCoproc
		top.cmdPos = true
		top.allowEsac = false
		sc.wordStart = false
		sc.pos = end
		return true
	case "if", "then", "elif", "else", "do", "while", "until", "!", "{":
		top.cmdPrefix = cmdPrefixNone
		top.cmdPos = true
		top.allowEsac = false
		sc.wordStart = false
		sc.pos = end
		return true
	default:
		if top.cmdPrefix == cmdPrefixCoproc {
			top.cmdPrefix = cmdPrefixNone
			top.cmdPos = true
			top.allowEsac = false
			sc.wordStart = false
			sc.pos = end
			return true
		}
		return false
	}
}

func (sc *shellLineScanner) applyCaseKeyword(top *scanFrame, cf caseFrame, word string, end int) bool {
	switch cf.phase {
	case caseExpectIn:
		if word == "in" && cf.sawSubject {
			cfMut := top.topCaseMut()
			cfMut.phase = caseInPattern
			cfMut.patternStart = true
			cfMut.patternOpenedParen = false
			sc.wordStart = false
			sc.pos = end
			return true
		}
	case caseInPattern:
		if word == "esac" && cf.patternStart {
			top.popCase()
			top.cmdPrefix = cmdPrefixNone
			top.cmdPos = false
			top.allowEsac = true
			top.allowEsacFromAmp = false
			sc.wordStart = false
			sc.pos = end
			return true
		}
	case caseInBody:
		if word == "esac" && top.allowEsac {
			if sc.matchParensOnly && cf.baseParenDepth > 0 && cf.swallowedClosePos > 0 && !cf.sawCaseTerminator && top.allowEsacFromAmp && !canAmpPopSpeculativeCase(sc.line, end) {
				return false
			}
			top.popCase()
			top.cmdPrefix = cmdPrefixNone
			top.cmdPos = false
			top.allowEsac = true
			top.allowEsacFromAmp = false
			sc.wordStart = false
			sc.pos = end
			return true
		}
	}
	return false
}

// canAmpPopSpeculativeCase distinguishes a real `case ... in a) cmd & esac)` ending
// from bitwise `&` followed by variable `esac` inside arithmetic (e.g.
// `$(( (case + in) & esac + (1 << 2) ))` or `$(( (case + in) & esac ))`).
func canAmpPopSpeculativeCase(line string, end int) bool {
	k := end
	for k < len(line) && (line[k] == ' ' || line[k] == '\t') {
		k++
	}
	if k >= len(line) {
		return true
	}
	switch line[k] {
	case ';', '#':
		return true
	case ')':
		return k+1 >= len(line) || line[k+1] != ')'
	default:
		return false
	}
}

func (sc *shellLineScanner) stepCmdSubstParen(ch byte) {
	top := &sc.frames[len(sc.frames)-1]
	top.cmdPrefix = cmdPrefixNone
	if ch == '(' {
		sc.stepCmdSubstOpenParen(top)
		return
	}
	sc.stepCmdSubstCloseParen(top)
}

func (sc *shellLineScanner) stepCmdSubstOpenParen(top *scanFrame) {
	if sc.matchParensOnly {
		sc.pmStack = append(sc.pmStack, sc.pos)
	}
	if len(top.caseStack) > 0 {
		cf := top.caseStack[len(top.caseStack)-1]
		if cf.phase == caseInPattern && top.parenDepth == cf.baseParenDepth && cf.patternStart {
			cfMut := top.topCaseMut()
			cfMut.patternOpenedParen = true
			cfMut.patternStart = false
		}
	}
	top.parenDepth++
	top.cmdPos = true
	top.allowEsac = false
	sc.wordStart = true
	sc.pos++
}

func (sc *shellLineScanner) stepCmdSubstCloseParen(top *scanFrame) {
	if sc.matchParensOnly {
		sc.unwindSpeculativeCaseFrames(top)
	}
	if sc.tryCloseCasePatternParen(top) {
		return
	}
	if top.parenDepth > 0 {
		sc.popCmdSubstMatchParen(top.pmBase)
		top.parenDepth--
		for len(top.caseStack) > 0 && top.caseStack[len(top.caseStack)-1].baseParenDepth > top.parenDepth {
			top.popCase()
		}
		top.allowEsac = true
		top.allowEsacFromAmp = false
		sc.wordStart = true
		sc.pos++
		return
	}
	if sc.matchParensOnly && top.openParenPos > 0 && top.openParenPos <= len(sc.pmMatch) {
		sc.pmMatch[top.openParenPos-1] = sc.pos + 1
	}
	sc.popFrame()
	sc.wordStart = false
	sc.pos++
}

func (sc *shellLineScanner) tryCloseCasePatternParen(top *scanFrame) bool {
	if len(top.caseStack) == 0 {
		return false
	}
	cf := top.caseStack[len(top.caseStack)-1]
	if cf.phase != caseInPattern {
		return false
	}
	if cf.patternOpenedParen && top.parenDepth == cf.baseParenDepth+1 {
		sc.popCmdSubstMatchParen(top.pmBase)
		top.parenDepth--
		cfMut := top.topCaseMut()
		cfMut.phase = caseInBody
		cfMut.patternOpenedParen = false
		top.cmdPos = true
		top.allowEsac = true
		top.allowEsacFromAmp = false
		sc.wordStart = true
		sc.pos++
		return true
	}
	if !cf.patternOpenedParen && top.parenDepth == cf.baseParenDepth {
		cfMut := top.topCaseMut()
		cfMut.phase = caseInBody
		if sc.matchParensOnly {
			cfMut.swallowedClosePos = sc.pos + 1
		}
		top.cmdPos = true
		top.allowEsac = true
		top.allowEsacFromAmp = false
		sc.wordStart = true
		sc.pos++
		return true
	}
	return false
}

// unwindSpeculativeCaseFrames runs in matchParensOnly mode when a closing ')' is about
// to drop parenDepth below an unclosed inner caseFrame (e.g. $(( case + in )) or
// $(( (case + in) )) where variable names "case"/"in" triggered case tracking).
// Each pushed caseFrame is popped at most once, keeping paren matching strictly O(N).
func (sc *shellLineScanner) unwindSpeculativeCaseFrames(top *scanFrame) {
	for len(top.caseStack) > 0 {
		cf := top.caseStack[len(top.caseStack)-1]
		if cf.baseParenDepth == 0 || top.parenDepth != cf.baseParenDepth || cf.sawCaseTerminator {
			break
		}
		if cf.phase == caseInPattern && !cf.patternOpenedParen {
			break
		}
		top.popCase()
		if cf.swallowedClosePos > 0 && top.parenDepth > 0 {
			sc.popCmdSubstMatchParenAt(top.pmBase, cf.swallowedClosePos)
			top.parenDepth--
		}
	}
}

func (sc *shellLineScanner) popCmdSubstMatchParen(pmBase int) {
	sc.popCmdSubstMatchParenAt(pmBase, sc.pos+1)
}

func (sc *shellLineScanner) popCmdSubstMatchParenAt(pmBase, closePos1Based int) {
	if !sc.matchParensOnly || len(sc.pmStack) <= pmBase {
		return
	}
	openIdx := sc.pmStack[len(sc.pmStack)-1]
	sc.pmStack = sc.pmStack[:len(sc.pmStack)-1]
	sc.pmMatch[openIdx] = closePos1Based
}

func (sc *shellLineScanner) pushArithFrame(speculative bool, bytePos int, advance int) {
	sc.pushFrame(scanFrame{
		kind:             frameArith,
		speculativeArith: speculative,
		arithLineIdx:     sc.lineIdx,
		arithBytePos:     bytePos,
	})
	sc.pos += advance
}

func (sc *shellLineScanner) stepArith() {
	top := &sc.frames[len(sc.frames)-1]
	ch := sc.line[sc.pos]
	if top.pendingCloseParen {
		if sc.stepArithPendingClose(top, ch) {
			return
		}
	}
	if ok, spec := sc.isDollarArithAt(); ok {
		sc.pushArithFrame(spec, sc.pos, 3)
		return
	}
	switch {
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
	case ch == '(':
		top.parenDepth++
		sc.pos++
	case ch == ')':
		sc.stepArithCloseParen()
	default:
		sc.pos++
	}
}

func (sc *shellLineScanner) stepArithPendingClose(top *scanFrame, ch byte) bool {
	if ch == ')' {
		top.pendingCloseParen = false
		sc.popFrame()
		sc.pos++
		sc.wordStart = false
		return true
	}
	if ch == '\\' && sc.pos+1 >= len(sc.line) {
		sc.trailingCont = true
		sc.stop = true
		return true
	}
	return sc.resolveArithPendingCloseNonParen(top)
}

func (sc *shellLineScanner) resolveArithPendingCloseNonParen(top *scanFrame) bool {
	top.pendingCloseParen = false
	if top.speculativeArith && !sc.matchParensOnly {
		if sc.rejectSpeculativeArith(top) {
			return true
		}
		sc.popFrame()
		sc.wordStart = false
		return true
	}
	return false
}

func (sc *shellLineScanner) stepArithCloseParen() {
	topIdx := len(sc.frames) - 1
	top := &sc.frames[topIdx]
	if top.parenDepth > 0 {
		top.parenDepth--
		sc.pos++
		return
	}
	if sc.pos+1 < len(sc.line) && sc.line[sc.pos+1] == ')' {
		sc.popFrame()
		sc.pos += 2
		sc.wordStart = false
		return
	}
	if sc.pos+1 == len(sc.line)-1 && sc.line[sc.pos+1] == '\\' {
		top.pendingCloseParen = true
		sc.pos = len(sc.line)
		sc.trailingCont = true
		sc.stop = true
		return
	}
	if top.speculativeArith && !sc.matchParensOnly {
		if sc.rejectSpeculativeArith(top) {
			return
		}
		sc.popFrame()
		sc.pos++
		sc.wordStart = false
		return
	}
	sc.pos++
}

func (sc *shellLineScanner) rejectSpeculativeArith(top *scanFrame) bool {
	if !sc.allowArithReplay {
		return false
	}
	sc.arithRejected = true
	sc.rejectedArithPos = arithPos{
		lineIdx: top.arithLineIdx,
		bytePos: top.arithBytePos,
	}
	sc.stop = true
	return true
}

func scanMetaOperator(line string, pos int, ch byte) (step int, cmdPos, allowEsac, clearCmd bool) {
	step = 1
	switch ch {
	case '<':
		if pos+1 < len(line) && (line[pos+1] == '&' || line[pos+1] == '>') {
			step = 2
		}
		clearCmd = true
	case '>':
		if pos+1 < len(line) && (line[pos+1] == '&' || line[pos+1] == '|' || line[pos+1] == '>') {
			step = 2
		}
		clearCmd = true
	case '&':
		switch {
		case hasPrefixAt(line, pos, "&>>"):
			step = 3
			clearCmd = true
		case hasPrefixAt(line, pos, "&>"):
			step = 2
			clearCmd = true
		case hasPrefixAt(line, pos, "&&"):
			step = 2
			cmdPos = true
		default:
			cmdPos = true
			allowEsac = true
		}
	case '|':
		if pos+1 < len(line) && (line[pos+1] == '|' || line[pos+1] == '&') {
			step = 2
		}
		cmdPos = true
	}
	return step, cmdPos, allowEsac, clearCmd
}

func (sc *shellLineScanner) applyCmdSubstMeta(ch byte, cmdPos, allowEsac, clearCmd bool) {
	top := &sc.frames[len(sc.frames)-1]
	if ch == '|' && sc.inActiveCasePattern(top) {
		if top.caseStack[len(top.caseStack)-1].patternStart {
			top.topCaseMut().patternStart = false
		}
		return
	}
	if clearCmd {
		top.cmdPos = false
		top.allowEsac = false
		top.allowEsacFromAmp = false
		top.cmdPrefix = cmdPrefixNone
		return
	}
	if cmdPos {
		top.cmdPos = true
		top.allowEsac = allowEsac
		top.allowEsacFromAmp = allowEsac && ch == '&'
		top.cmdPrefix = cmdPrefixNone
	}
}
