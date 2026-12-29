package execrepl

import (
	"slices"
	"unicode/utf8"
)

type scanFrameKind uint8

const (
	frameSingleQuote scanFrameKind = iota + 1
	frameANSICQuote
	frameDoubleQuote
	frameParamExpand
	frameCmdSubst
	frameBacktick
	frameArith
	frameArraySubscript
)

type casePhase uint8

const (
	caseExpectIn casePhase = iota + 1
	caseInPattern
	caseInBody
)

type cmdPrefixKind uint8

const (
	cmdPrefixNone cmdPrefixKind = iota
	cmdPrefixFuncName
	cmdPrefixTime
	cmdPrefixCoproc
)

type paramExpandPhase uint8

const (
	paramInName paramExpandPhase = iota
	paramInSubscript
	paramAfterName
)

type caseFrame struct {
	phase              casePhase
	baseParenDepth     int
	sawSubject         bool
	patternStart       bool
	patternOpenedParen bool
	sawCaseTerminator  bool // true after ';;', ';&', or ';;&'
	swallowedClosePos  int  // 1-based index of ')' swallowed as caseInPattern close (matchParensOnly)
}

type backtickState struct {
	inDouble       bool
	spliceBuf      []byte
	innerFrames    []scanFrame
	innerWordStart bool
	innerLineCont  bool
	innerDelim     pendingDelimState
	heredocCount   int
}

type scanFrame struct {
	kind              scanFrameKind
	parenDepth        int
	pmBase            int
	openParenPos      int // 1-based index of the opening '(' for frameCmdSubst
	inDouble          bool
	cmdPos            bool
	allowEsac         bool
	allowEsacFromAmp  bool
	cmdPrefix         cmdPrefixKind
	paramPhase        paramExpandPhase
	paramSawName      bool
	bracketDepth      int
	pendingCloseParen bool // true after ')' + trailing '\' at parenDepth == 0 in frameArith
	speculativeArith  bool // true when frameArith was entered on unmatched '(' lookahead
	arithLineIdx      int
	arithBytePos      int
	caseStack         []caseFrame
	caseStackShared   bool // true when caseStack aliases parent scanner (cap == len)
	heredocs          []heredocSpec
	bt                *backtickState
}

func (f *scanFrame) topCaseMut() *caseFrame {
	if len(f.caseStack) == 0 {
		return nil
	}
	if f.caseStackShared {
		f.caseStack = slices.Clone(f.caseStack)
		f.caseStackShared = false
	}
	return &f.caseStack[len(f.caseStack)-1]
}

func (f *scanFrame) pushCase(cf caseFrame) {
	// When caseStackShared is true, cap == len so append allocates a fresh backing array.
	f.caseStack = append(f.caseStack, cf)
	f.caseStackShared = false
}

func (f *scanFrame) popCase() {
	n := len(f.caseStack) - 1
	if f.caseStackShared {
		f.caseStack = f.caseStack[:n:n]
		return
	}
	f.caseStack = f.caseStack[:n]
}

// cloneScanFramesForRemaining copies only the top frame suffix reachable within rem
// remaining bytes (at most 1 frame pop per byte; at most 1 caseStack pop per 4-byte
// "esac") and uses copy-on-write for caseStack to keep multiline scanning linear O(N).
func cloneScanFramesForRemaining(src []scanFrame, rem int) []scanFrame {
	if len(src) == 0 {
		return nil
	}
	if rem < 0 {
		rem = 0
	}
	keep := rem + 1
	start := 0
	if len(src) > keep {
		start = len(src) - keep
	}
	maxCase := rem/4 + 1
	out := make([]scanFrame, len(src)-start)
	for i, f := range src[start:] {
		f.pmBase = 0
		f.openParenPos = 0
		f.heredocs = nil
		if len(f.caseStack) > 0 {
			cs := f.caseStack
			if len(cs) > maxCase {
				cs = cs[len(cs)-maxCase:]
			}
			f.caseStack = cs[:len(cs):len(cs)]
			f.caseStackShared = true
		} else {
			f.caseStack = nil
			f.caseStackShared = false
		}
		out[i] = f
	}
	return out
}

func resetCmdPosForNewline(frames []scanFrame) {
	if len(frames) == 0 {
		return
	}
	top := &frames[len(frames)-1]
	if top.kind == frameCmdSubst {
		top.cmdPos = true
		top.allowEsac = true
		top.allowEsacFromAmp = false
		top.cmdPrefix = cmdPrefixNone
	}
}

type scanLineResult struct {
	heredocs         []heredocSpec
	heredocDelta     int
	trailingCont     bool
	frames           []scanFrame
	wordStart        bool
	pendingDelim     pendingDelimState
	arithRejected    bool
	rejectedArithPos arithPos
}

type shellLineScanner struct {
	line             string
	pos              int
	lineIdx          int
	frames           []scanFrame
	wordStart        bool
	heredocs         []heredocSpec
	heredocDelta     int
	inBacktick       bool
	backtickInDouble bool
	trailingCont     bool
	pendingDelim     pendingDelimState
	stop             bool
	moreQueued       bool
	rejectedArith    map[arithPos]struct{}
	allowArithReplay bool
	arithRejected    bool
	rejectedArithPos arithPos
	matchParensOnly  bool
	pmReady          bool
	pmTrailingCont   bool
	pmMatch          []int // 1-based closing ')' index for each '(' at index i (0 = unmatched)
	pmStack          []int
	subReady         bool
	subValid         map[int]struct{}
}

func scanShellLineWithState(
	line string,
	initialFrames []scanFrame,
	initialWordStart bool,
	initialDelim pendingDelimState,
	moreQueued bool,
	lineIdx int,
	rejectedArith map[arithPos]struct{},
	allowArithReplay bool,
	inBacktick bool,
	backtickInDouble bool,
) scanLineResult {
	sc := shellLineScanner{
		line:             line,
		lineIdx:          lineIdx,
		wordStart:        initialWordStart,
		frames:           initialFrames,
		pendingDelim:     initialDelim,
		moreQueued:       moreQueued,
		rejectedArith:    rejectedArith,
		allowArithReplay: allowArithReplay,
		inBacktick:       inBacktick,
		backtickInDouble: backtickInDouble,
	}
	if sc.pendingDelim.active {
		sc.resumePendingDelim()
	}
	if len(sc.line) == 0 {
		if top, ok := sc.topFrame(); ok {
			switch top.kind {
			case frameBacktick:
				sc.stepBacktick()
			case frameArith:
				if top.pendingCloseParen {
					sc.resolveArithPendingCloseNonParen(top)
				}
			}
		}
	}
	for sc.pos < len(sc.line) && !sc.stop {
		sc.step()
	}
	return scanLineResult{
		heredocs:         sc.heredocs,
		heredocDelta:     sc.heredocDelta,
		trailingCont:     sc.trailingCont,
		frames:           sc.frames,
		wordStart:        sc.wordStart,
		pendingDelim:     sc.pendingDelim,
		arithRejected:    sc.arithRejected,
		rejectedArithPos: sc.rejectedArithPos,
	}
}

func (sc *shellLineScanner) topFrame() (*scanFrame, bool) {
	if len(sc.frames) == 0 {
		return nil, false
	}
	return &sc.frames[len(sc.frames)-1], true
}

func (sc *shellLineScanner) pushFrame(f scanFrame) {
	sc.frames = append(sc.frames, f)
}

func (sc *shellLineScanner) popFrame() {
	if len(sc.frames) == 0 {
		return
	}
	top := sc.frames[len(sc.frames)-1]
	sc.frames = sc.frames[:len(sc.frames)-1]
	if sc.matchParensOnly && (top.kind == frameCmdSubst || top.kind == frameBacktick) && top.pmBase <= len(sc.pmStack) {
		sc.pmStack = sc.pmStack[:top.pmBase]
	}
	if !sc.matchParensOnly && top.kind == frameCmdSubst && len(top.heredocs) > 0 {
		sc.bubbleHeredocs(top.heredocs)
	}
}

func (sc *shellLineScanner) appendHeredoc(spec heredocSpec) {
	sc.heredocDelta++
	for i := len(sc.frames) - 1; i >= 0; i-- {
		if sc.frames[i].kind == frameCmdSubst {
			sc.frames[i].heredocs = append(sc.frames[i].heredocs, spec)
			return
		}
	}
	sc.heredocs = append(sc.heredocs, spec)
}

func (sc *shellLineScanner) bubbleHeredocs(specs []heredocSpec) {
	for i := len(sc.frames) - 1; i >= 0; i-- {
		if sc.frames[i].kind == frameCmdSubst {
			sc.frames[i].heredocs = append(sc.frames[i].heredocs, specs...)
			return
		}
	}
	sc.heredocs = append(sc.heredocs, specs...)
}

func (sc *shellLineScanner) step() {
	top, ok := sc.topFrame()
	if !ok {
		sc.stepUnquoted(false)
		return
	}
	switch top.kind {
	case frameSingleQuote:
		sc.stepSingle()
	case frameANSICQuote:
		sc.stepANSICQuote()
	case frameDoubleQuote:
		sc.stepDouble()
	case frameParamExpand:
		sc.stepParamExpand()
	case frameArith:
		sc.stepArith()
	case frameArraySubscript:
		sc.stepArraySubscript()
	case frameCmdSubst:
		sc.stepUnquoted(true)
	case frameBacktick:
		sc.stepBacktick()
	}
}

func (sc *shellLineScanner) stepSingle() {
	if sc.line[sc.pos] == '\'' {
		sc.popFrame()
		sc.wordStart = false
	}
	sc.pos++
}

func (sc *shellLineScanner) stepANSICQuote() {
	ch := sc.line[sc.pos]
	if ch == '\\' {
		if sc.pos+1 < len(sc.line) {
			_, sz := utf8.DecodeRuneInString(sc.line[sc.pos+1:])
			sc.pos += 1 + sz
			return
		}
		sc.pos++
		return
	}
	if ch == '\'' {
		sc.popFrame()
		sc.wordStart = false
	}
	sc.pos++
}

func (sc *shellLineScanner) stepDouble() {
	ch := sc.line[sc.pos]
	if ok, spec := sc.isDollarArithAt(); ok {
		sc.pushArithFrame(spec, sc.pos, 3)
		return
	}
	switch {
	case ch == '\\':
		if sc.pos+1 >= len(sc.line) {
			sc.trailingCont = true
			sc.stop = true
			return
		}
		_, sz := utf8.DecodeRuneInString(sc.line[sc.pos+1:])
		sc.pos += 1 + sz
	case ch == '"':
		sc.popFrame()
		sc.wordStart = false
		sc.pos++
	case hasPrefixAt(sc.line, sc.pos, "$("):
		sc.pushCmdSubst()
	case hasPrefixAt(sc.line, sc.pos, "${"):
		sc.pushFrame(scanFrame{kind: frameParamExpand, inDouble: true})
		sc.pos += 2
	case ch == '`':
		sc.pushBacktick(true)
	default:
		sc.pos++
	}
}

func (sc *shellLineScanner) stepParamExpand() {
	top, _ := sc.topFrame()
	ch := sc.line[sc.pos]
	if ok, spec := sc.isDollarArithAt(); ok {
		sc.advanceParamExpandPhase(top, '$')
		sc.pushArithFrame(spec, sc.pos, 3)
		return
	}
	switch {
	case ch == '}':
		sc.popFrame()
		sc.wordStart = false
		sc.pos++
	case ch == '\\':
		if sc.pos+1 >= len(sc.line) {
			sc.trailingCont = true
			sc.stop = true
			return
		}
		_, sz := utf8.DecodeRuneInString(sc.line[sc.pos+1:])
		sc.pos += 1 + sz
	case ch == '"':
		sc.advanceParamExpandPhase(top, ch)
		sc.pushFrame(scanFrame{kind: frameDoubleQuote})
		sc.pos++
	case ch == '\'' && (!top.inDouble || top.paramPhase == paramInSubscript):
		sc.advanceParamExpandPhase(top, ch)
		sc.pushFrame(scanFrame{kind: frameSingleQuote})
		sc.pos++
	case !top.inDouble && hasPrefixAt(sc.line, sc.pos, "$'"):
		sc.advanceParamExpandPhase(top, '$')
		sc.pushFrame(scanFrame{kind: frameANSICQuote})
		sc.pos += 2
	case hasPrefixAt(sc.line, sc.pos, "${"):
		sc.advanceParamExpandPhase(top, '$')
		sc.pushFrame(scanFrame{kind: frameParamExpand, inDouble: top.inDouble})
		sc.pos += 2
	case hasPrefixAt(sc.line, sc.pos, "$("):
		sc.advanceParamExpandPhase(top, '$')
		sc.pushCmdSubst()
	case ch == '`':
		sc.advanceParamExpandPhase(top, ch)
		sc.pushBacktick(top.inDouble)
	default:
		sc.advanceParamExpandPhase(top, ch)
		sc.pos++
	}
}

func (sc *shellLineScanner) advanceParamExpandPhase(top *scanFrame, ch byte) {
	switch top.paramPhase {
	case paramInName:
		if isWordCharByte(ch) {
			top.paramSawName = true
			return
		}
		if !top.paramSawName && (ch == '#' || ch == '!') {
			return
		}
		if top.paramSawName && ch == '[' {
			top.paramPhase = paramInSubscript
			top.bracketDepth = 1
			return
		}
		top.paramPhase = paramAfterName
	case paramInSubscript:
		switch ch {
		case '[':
			top.bracketDepth++
		case ']':
			top.bracketDepth--
			if top.bracketDepth <= 0 {
				top.bracketDepth = 0
				top.paramPhase = paramAfterName
			}
		}
	}
}

func (sc *shellLineScanner) stepUnquoted(inCmdSubst bool) {
	if inCmdSubst && sc.wordStart && sc.tryStepCmdSubstKeyword() {
		return
	}
	if sc.tryStepArraySubscript(inCmdSubst) {
		return
	}
	if ok, spec := sc.isDollarArithAt(); ok {
		sc.noteNonKeywordWord(inCmdSubst)
		sc.pushArithFrame(spec, sc.pos, 3)
		sc.wordStart = false
		return
	}
	if ok, spec := sc.isBareArithAt(); ok {
		sc.noteNonKeywordWord(inCmdSubst)
		sc.pushArithFrame(spec, sc.pos, 2)
		sc.wordStart = false
		return
	}
	ch := sc.line[sc.pos]
	switch {
	case ch == '#' && sc.wordStart:
		sc.trailingCont = false
		sc.stop = true
	case ch == ' ' || ch == '\t' || ch == '\r':
		sc.wordStart = true
		sc.pos++
	case ch == '`':
		sc.noteNonKeywordWord(inCmdSubst)
		sc.pushBacktick(false)
	case ch == '\'':
		sc.noteNonKeywordWord(inCmdSubst)
		sc.pushFrame(scanFrame{kind: frameSingleQuote})
		sc.wordStart = false
		sc.pos++
	case ch == '"':
		sc.noteNonKeywordWord(inCmdSubst)
		sc.pushFrame(scanFrame{kind: frameDoubleQuote})
		sc.wordStart = false
		sc.pos++
	case hasPrefixAt(sc.line, sc.pos, "$'"):
		sc.noteNonKeywordWord(inCmdSubst)
		sc.pushFrame(scanFrame{kind: frameANSICQuote})
		sc.wordStart = false
		sc.pos += 2
	case ch == '\\':
		sc.stepUnquotedBackslash(inCmdSubst)
	case hasPrefixAt(sc.line, sc.pos, "$("):
		sc.noteNonKeywordWord(inCmdSubst)
		sc.pushCmdSubst()
	case hasPrefixAt(sc.line, sc.pos, "${"):
		sc.noteNonKeywordWord(inCmdSubst)
		sc.pushFrame(scanFrame{kind: frameParamExpand})
		sc.wordStart = false
		sc.pos += 2
	case !sc.matchParensOnly && hasPrefixAt(sc.line, sc.pos, "<<"):
		sc.stepLessLess(inCmdSubst)
	case inCmdSubst && (ch == '(' || ch == ')'):
		sc.stepCmdSubstParen(ch)
	case ch == ';':
		sc.stepSemicolon(inCmdSubst)
	case isShellMetaByte(ch):
		sc.stepUnquotedMeta(inCmdSubst, ch)
	default:
		if sc.wordStart {
			sc.noteNonKeywordWord(inCmdSubst)
		}
		sc.wordStart = false
		sc.pos++
	}
}

func (sc *shellLineScanner) pushBacktick(inDouble bool) {
	sc.pushFrame(scanFrame{
		kind:     frameBacktick,
		inDouble: inDouble,
		pmBase:   len(sc.pmStack),
		bt:       &backtickState{inDouble: inDouble},
	})
	sc.wordStart = true
	sc.pos++
}

// stepBacktick implements the POSIX 2.6.3 two-layer backtick reader:
// it first locates the unescaped closing '`' (or outer \<newline> splice) while
// unescaping outer \$, \`, \\, and (when double-quoted) \", then feeds the resulting
// logical inner line into a nested shellLineScanner. Because nested backticks require
// 2^(d-1)-1 backslashes per depth d, maximum recursion depth is bounded by log2(N)+1.
func (sc *shellLineScanner) stepBacktick() {
	top := &sc.frames[len(sc.frames)-1]
	bt := top.bt
	if sc.matchParensOnly {
		sc.stepBacktickMatchParensOnly(bt)
		return
	}
	inDouble := bt.inDouble
	for sc.pos < len(sc.line) {
		b := sc.line[sc.pos]
		if b == '`' {
			sc.pos++
			innerLine := string(bt.spliceBuf)
			bt.spliceBuf = bt.spliceBuf[:0]
			sc.flushBacktickInnerLine(top, innerLine, true)
			sc.popFrame()
			sc.wordStart = false
			return
		}
		if b == '\\' {
			if sc.pos+1 >= len(sc.line) {
				sc.pos++
				sc.trailingCont = true
				sc.stop = true
				return
			}
			nxt := sc.line[sc.pos+1]
			if nxt == '$' || nxt == '`' || nxt == '\\' || (inDouble && nxt == '"') {
				bt.spliceBuf = append(bt.spliceBuf, nxt)
				sc.pos += 2
				continue
			}
			bt.spliceBuf = append(bt.spliceBuf, '\\')
			sc.pos++
			continue
		}
		bt.spliceBuf = append(bt.spliceBuf, b)
		sc.pos++
	}
	innerLine := string(bt.spliceBuf)
	bt.spliceBuf = bt.spliceBuf[:0]
	sc.flushBacktickInnerLine(top, innerLine, false)
}

func (sc *shellLineScanner) stepBacktickMatchParensOnly(bt *backtickState) {
	inDouble := bt.inDouble
	trailingBS := 0
	for sc.pos < len(sc.line) {
		b := sc.line[sc.pos]
		if b == '`' {
			sc.pos++
			sc.popFrame()
			sc.wordStart = false
			return
		}
		if b == '\\' {
			if sc.pos+1 >= len(sc.line) {
				sc.pos++
				sc.trailingCont = true
				sc.stop = true
				return
			}
			nxt := sc.line[sc.pos+1]
			if nxt == '$' || nxt == '`' || nxt == '\\' || (inDouble && nxt == '"') {
				if nxt == '\\' {
					trailingBS++
				} else {
					trailingBS = 0
				}
				sc.pos += 2
				continue
			}
			trailingBS++
			sc.pos++
			continue
		}
		trailingBS = 0
		sc.pos++
	}
	if trailingBS%2 == 1 {
		sc.trailingCont = true
		sc.stop = true
	}
}

func (sc *shellLineScanner) flushBacktickInnerLine(top *scanFrame, innerLine string, closed bool) {
	bt := top.bt
	startFrames := bt.innerFrames
	startWordStart := true
	var startDelim pendingDelimState
	if bt.innerLineCont {
		startWordStart = bt.innerWordStart
		startDelim = bt.innerDelim
	}
	bt.innerFrames = nil
	bt.innerDelim = pendingDelimState{}
	// Per POSIX 2.6.3, a closing '`' terminates the backtick's inner input stream,
	// so any heredoc opened inside it hits EOF at '`' and never reads outer lines.
	if closed {
		sc.heredocDelta -= bt.heredocCount
		bt.heredocCount = 0
		top.heredocs = nil
		bt.innerLineCont = false
		return
	}
	outerInDouble := bt.inDouble
	if sc.inBacktick {
		outerInDouble = sc.backtickInDouble
	}
	res := scanShellLineWithState(innerLine, startFrames, startWordStart, startDelim, sc.moreQueued, sc.lineIdx, nil, false, true, outerInDouble)
	if len(res.heredocs) > 0 {
		top.heredocs = append(top.heredocs, res.heredocs...)
	}
	if res.heredocDelta != 0 {
		bt.heredocCount += res.heredocDelta
		sc.heredocDelta += res.heredocDelta
	}
	bt.innerLineCont = res.trailingCont
	if res.trailingCont {
		bt.innerFrames = res.frames
		bt.innerWordStart = res.wordStart
		bt.innerDelim = res.pendingDelim
		sc.trailingCont = true
		sc.stop = true
		return
	}
	if sc.moreQueued || bt.heredocCount > 0 {
		resetCmdPosForNewline(res.frames)
		bt.innerFrames = res.frames
		bt.innerWordStart = true
	}
}

func (sc *shellLineScanner) stepUnquotedBackslash(inCmdSubst bool) {
	if sc.pos+1 >= len(sc.line) {
		sc.trailingCont = true
		sc.stop = true
		return
	}
	if sc.wordStart {
		sc.noteNonKeywordWord(inCmdSubst)
	}
	_, sz := utf8.DecodeRuneInString(sc.line[sc.pos+1:])
	sc.pos += 1 + sz
	sc.wordStart = false
}

func (sc *shellLineScanner) stepSemicolon(inCmdSubst bool) {
	isCaseTerminator := false
	step := 1
	switch {
	case hasPrefixAt(sc.line, sc.pos, ";;&"):
		isCaseTerminator = true
		step = 3
	case hasPrefixAt(sc.line, sc.pos, ";;"), hasPrefixAt(sc.line, sc.pos, ";&"):
		isCaseTerminator = true
		step = 2
	}
	if inCmdSubst {
		top := &sc.frames[len(sc.frames)-1]
		top.cmdPos = true
		top.allowEsac = true
		top.allowEsacFromAmp = false
		top.cmdPrefix = cmdPrefixNone
		if isCaseTerminator && len(top.caseStack) > 0 {
			cf := top.caseStack[len(top.caseStack)-1]
			if cf.phase == caseInBody && top.parenDepth == cf.baseParenDepth {
				cfMut := top.topCaseMut()
				cfMut.phase = caseInPattern
				cfMut.patternStart = true
				cfMut.patternOpenedParen = false
				cfMut.sawCaseTerminator = true
				cfMut.swallowedClosePos = 0
			}
		}
	}
	sc.wordStart = true
	sc.pos += step
}

func (sc *shellLineScanner) stepUnquotedMeta(inCmdSubst bool, ch byte) {
	if sc.matchParensOnly && (ch == '(' || ch == ')') {
		sc.recordMatchParen(ch)
	}
	step, cmdPos, allowEsac, clearCmd := scanMetaOperator(sc.line, sc.pos, ch)
	if inCmdSubst {
		sc.applyCmdSubstMeta(ch, cmdPos, allowEsac, clearCmd)
	}
	sc.wordStart = true
	sc.pos += step
}
