package execrepl

import (
	"strings"

	"github.com/wentf9/xops-cli/internal/entry/internal/lineedit"
	"github.com/wentf9/xops-cli/internal/entry/internal/termkit"
)

const (
	lineContinuationPrompt     = "... "
	maxHeredocPromptDelimCols  = 40
	maxSpeculativeArithReplays = 8
)

type heredocSpec struct {
	delim            string
	stripTabs        bool
	inBacktick       bool
	backtickInDouble bool
}

type arithPos struct {
	lineIdx int
	bytePos int
}

type delimQuoteMode uint8

const (
	delimQuoteNone delimQuoteMode = iota
	delimQuoteSingle
	delimQuoteDouble
	delimQuoteANSIC
)

type pendingDelimState struct {
	active        bool
	stripTabs     bool
	sawSpaceAfter bool
	sawQuote      bool
	quoteMode     delimQuoteMode
	buf           []byte
}

// MultilineBuffer deterministically accumulates POSIX heredocs and trailing-backslash
// line continuations across fed lines.
type MultilineBuffer struct {
	lines               []string
	lineMoreQueued      []bool
	pendingHeredocs     []heredocSpec
	pendingHeredocCount int
	lineContinuing      bool
	pasteContinuing     bool
	contFrames          []scanFrame
	contWordStart       bool
	pendingDelim        pendingDelimState
	rejectedArith       map[arithPos]struct{}
	arithReplays        int
	byteLen             int
}

// FeedLine appends one line and returns the completed multiline (or single-line) block
// once all open heredocs and line continuations have closed.
func (b *MultilineBuffer) FeedLine(line string) (block string, complete bool) {
	return b.feed(line, false)
}

// FeedPasteLine appends one line from a bracketed multiline paste. While moreQueued is
// true, completion is deferred so the entire pasted block is kept together.
func (b *MultilineBuffer) FeedPasteLine(line string, moreQueued bool) (block string, complete bool) {
	return b.feed(line, moreQueued)
}

func (b *MultilineBuffer) feed(raw string, moreQueued bool) (string, bool) {
	line := strings.TrimSuffix(raw, "\r")
	b.appendFedLine(line, moreQueued)

	inHeredocBody := !b.lineContinuing && b.activeHeredocQueue() != nil
	var rejectPos arithPos
	var rejected bool
	if inHeredocBody {
		rejectPos, rejected = b.consumeHeredocBodyLine(line, moreQueued)
	} else {
		rejectPos, rejected = b.scanCommandLine(line, len(b.lines)-1, true, moreQueued)
	}
	if rejected {
		b.replayRejectingArith(rejectPos)
	}

	b.pasteContinuing = moreQueued
	if !b.lineContinuing && b.pendingHeredocCount == 0 && !b.pasteContinuing {
		out := strings.Join(b.lines, "\n")
		b.Reset()
		return out, true
	}
	return "", false
}

func (b *MultilineBuffer) appendFedLine(line string, moreQueued bool) {
	if len(b.lines) > 0 {
		b.byteLen++ // '\n' separator
	}
	b.byteLen += len(line)
	b.lines = append(b.lines, line)
	b.lineMoreQueued = append(b.lineMoreQueued, moreQueued)
}

func (b *MultilineBuffer) replayRejectingArith(rejectPos arithPos) {
	if b.rejectedArith == nil {
		b.rejectedArith = make(map[arithPos]struct{}, 2)
	}
	b.rejectedArith[rejectPos] = struct{}{}
	b.arithReplays++

	lines := b.lines
	queued := b.lineMoreQueued
	rejected := b.rejectedArith
	replays := b.arithReplays

	for {
		b.Reset()
		b.rejectedArith = rejected
		b.arithReplays = replays

		restarted := false
		for i, l := range lines {
			mq := queued[i]
			b.appendFedLine(l, mq)
			inHeredocBody := !b.lineContinuing && b.activeHeredocQueue() != nil
			var nextReject arithPos
			var ok bool
			if inHeredocBody {
				nextReject, ok = b.consumeHeredocBodyLine(l, mq)
			} else {
				nextReject, ok = b.scanCommandLine(l, i, true, mq)
			}
			if ok && b.arithReplays < maxSpeculativeArithReplays {
				rejected[nextReject] = struct{}{}
				replays++
				restarted = true
				break
			}
			b.pasteContinuing = mq
		}
		if !restarted {
			return
		}
	}
}

func (b *MultilineBuffer) scanCommandLine(line string, lineIdx int, defaultWordStart, moreQueued bool) (arithPos, bool) {
	startFrames := b.contFrames
	startWordStart := defaultWordStart
	var startDelim pendingDelimState
	if b.lineContinuing {
		startWordStart = b.contWordStart
		startDelim = b.pendingDelim
	}
	// Transfer ownership to scanShellLineWithState to avoid per-line O(N) cloning.
	b.contFrames = nil
	b.pendingDelim = pendingDelimState{}
	allowReplay := b.arithReplays < maxSpeculativeArithReplays
	res := scanShellLineWithState(line, startFrames, startWordStart, startDelim, moreQueued, lineIdx, b.rejectedArith, allowReplay, false, false)
	if res.arithRejected {
		return res.rejectedArithPos, true
	}
	if len(res.heredocs) > 0 {
		b.pendingHeredocs = append(b.pendingHeredocs, res.heredocs...)
	}
	b.pendingHeredocCount += res.heredocDelta
	if b.pendingHeredocCount < 0 {
		b.pendingHeredocCount = 0
	}
	b.lineContinuing = res.trailingCont
	if res.trailingCont {
		b.contFrames = res.frames
		b.contWordStart = res.wordStart
		b.pendingDelim = res.pendingDelim
		return arithPos{}, false
	}
	if moreQueued || b.pendingHeredocCount > 0 {
		resetCmdPosForNewline(res.frames)
		b.contFrames = res.frames
		b.contWordStart = true
		return arithPos{}, false
	}
	b.contWordStart = true
	return arithPos{}, false
}

// consumeHeredocBodyLine matches one body line against the active heredoc delimiter.
// Matching follows POSIX 2.7.4 (exact line comparison after optional <<- leading-tab
// stripping), which stays safe on dash/ash/POSIX sh hosts; note that GNU Bash removes
// odd trailing '\' line continuations inside unquoted heredoc bodies before matching.
func (b *MultilineBuffer) consumeHeredocBodyLine(line string, moreQueued bool) (arithPos, bool) {
	q := b.activeHeredocQueue()
	if q == nil || len(*q) == 0 {
		return arithPos{}, false
	}
	cur := (*q)[0]
	if cur.inBacktick {
		return b.consumeBacktickHeredocBodyLine(cur, line, moreQueued)
	}
	candidate := line
	if cur.stripTabs {
		candidate = strings.TrimLeft(candidate, "\t")
	}
	if candidate == cur.delim {
		b.popActiveHeredoc()
	}
	return arithPos{}, false
}

func (b *MultilineBuffer) consumeBacktickHeredocBodyLine(cur heredocSpec, line string, moreQueued bool) (arithPos, bool) {
	unescaped, closeIdx := scanBacktickBodyLine(line, cur.backtickInDouble)
	if closeIdx < 0 {
		candidate := unescaped
		if cur.stripTabs {
			candidate = strings.TrimLeft(candidate, "\t")
		}
		if candidate == cur.delim {
			b.popActiveHeredoc()
		}
		return arithPos{}, false
	}
	// An unescaped closing '`' terminates the outer backtick's inner input stream,
	// closing any pending heredocs belonging to that backtick regardless of trailing text.
	var dropped int
	b.contFrames, dropped = popOutermostBacktickFrame(b.contFrames)
	b.pendingHeredocCount -= dropped
	if b.pendingHeredocCount < 0 {
		b.pendingHeredocCount = 0
	}
	rest := line[closeIdx+1:]
	if len(rest) > 0 {
		return b.scanCommandLine(rest, len(b.lines)-1, false, moreQueued)
	}
	if moreQueued || b.pendingHeredocCount > 0 {
		resetCmdPosForNewline(b.contFrames)
		b.contWordStart = true
		return arithPos{}, false
	}
	b.contFrames = nil
	b.contWordStart = true
	return arithPos{}, false
}

func (b *MultilineBuffer) activeHeredocQueue() *[]heredocSpec {
	return activeHeredocQueueIn(b.contFrames, &b.pendingHeredocs)
}

func activeHeredocQueueIn(frames []scanFrame, root *[]heredocSpec) *[]heredocSpec {
	if len(frames) == 0 {
		if len(*root) > 0 {
			return root
		}
		return nil
	}
	top := &frames[len(frames)-1]
	switch top.kind {
	case frameCmdSubst:
		if len(top.heredocs) > 0 {
			return &top.heredocs
		}
		return nil
	case frameBacktick:
		if top.bt != nil && len(top.bt.innerFrames) > 0 {
			return activeHeredocQueueIn(top.bt.innerFrames, &top.heredocs)
		}
		if len(top.heredocs) > 0 {
			return &top.heredocs
		}
		return nil
	default:
		// An unclosed quote, parameter expansion, arithmetic, or array subscript frame
		// defers any outer heredoc body until the construct closes and reaches a newline.
		return nil
	}
}

func (b *MultilineBuffer) popActiveHeredoc() {
	if popActiveHeredocIn(b.contFrames, &b.pendingHeredocs) {
		b.pendingHeredocCount--
		if b.pendingHeredocCount < 0 {
			b.pendingHeredocCount = 0
		}
	}
}

func popActiveHeredocIn(frames []scanFrame, root *[]heredocSpec) bool {
	if len(frames) == 0 {
		if len(*root) == 0 {
			return false
		}
		popHeredocSliceHead(root)
		return true
	}
	top := &frames[len(frames)-1]
	switch top.kind {
	case frameCmdSubst:
		if len(top.heredocs) == 0 {
			return false
		}
		popHeredocSliceHead(&top.heredocs)
		return true
	case frameBacktick:
		if top.bt != nil && len(top.bt.innerFrames) > 0 {
			if popActiveHeredocIn(top.bt.innerFrames, &top.heredocs) {
				top.bt.heredocCount--
				return true
			}
			return false
		}
		if len(top.heredocs) == 0 {
			return false
		}
		popHeredocSliceHead(&top.heredocs)
		if top.bt != nil {
			top.bt.heredocCount--
		}
		return true
	default:
		return false
	}
}

func popHeredocSliceHead(q *[]heredocSpec) {
	s := *q
	s[0] = heredocSpec{}
	s = s[1:]
	if len(s) == 0 {
		s = nil
	}
	*q = s
}

func popOutermostBacktickFrame(frames []scanFrame) ([]scanFrame, int) {
	for i := range frames {
		if frames[i].kind == frameBacktick {
			dropped := 0
			if frames[i].bt != nil {
				dropped = frames[i].bt.heredocCount
			}
			return frames[:i], dropped
		}
	}
	return frames, 0
}

// scanBacktickBodyLine scans one heredoc body line inside an unclosed outer backtick,
// applying POSIX outer backtick unescaping (\$, \`, \\, and \" when inDouble) up to the
// first unescaped closing '`'. closeIdx is the byte offset of that '`', or -1 if absent.
func scanBacktickBodyLine(line string, inDouble bool) (string, int) {
	var buf []byte
	for i := 0; i < len(line); {
		b := line[i]
		if b == '`' {
			if buf == nil {
				return line[:i], i
			}
			return string(buf), i
		}
		if b == '\\' && i+1 < len(line) {
			nxt := line[i+1]
			if nxt == '$' || nxt == '`' || nxt == '\\' || (inDouble && nxt == '"') {
				if buf == nil {
					buf = make([]byte, 0, len(line))
					buf = append(buf, line[:i]...)
				}
				buf = append(buf, nxt)
				i += 2
				continue
			}
		}
		if buf != nil {
			buf = append(buf, b)
		}
		i++
	}
	if buf == nil {
		return line, -1
	}
	return string(buf), -1
}

// Active reports whether the buffer is waiting for additional lines.
func (b *MultilineBuffer) Active() bool {
	return b != nil && (b.lineContinuing || b.pendingHeredocCount > 0 || b.pasteContinuing || len(b.lines) > 0)
}

// ByteLen returns the current accumulated script byte length including newline separators.
func (b *MultilineBuffer) ByteLen() int {
	if b == nil {
		return 0
	}
	return b.byteLen
}

// ContinuationPrompt returns the secondary prompt for the active continuation state,
// or an empty string when the buffer is idle.
func (b *MultilineBuffer) ContinuationPrompt() string {
	return b.FormatContinuationPrompt(lineContinuationPrompt, defaultFormatPromptHeredoc)
}

// FormatContinuationPrompt renders the active continuation prompt using caller-provided
// formatting hooks (falling back to English defaults when empty/nil). Rendered heredoc
// delimiters are sanitized and truncated to a bounded display width while preserving
// full delimiter matching internally.
func (b *MultilineBuffer) FormatContinuationPrompt(continuePrompt string, formatHeredoc func(delim string) string) string {
	if !b.Active() {
		return ""
	}
	if continuePrompt == "" {
		continuePrompt = lineContinuationPrompt
	}
	if formatHeredoc == nil {
		formatHeredoc = defaultFormatPromptHeredoc
	}
	if b.lineContinuing {
		return continuePrompt
	}
	if q := b.activeHeredocQueue(); q != nil && len(*q) > 0 {
		return formatHeredoc(truncatePromptDelim((*q)[0].delim, maxHeredocPromptDelimCols))
	}
	return continuePrompt
}

// Reset discards all accumulated lines and pending continuation state.
func (b *MultilineBuffer) Reset() {
	if b == nil {
		return
	}
	b.lines = nil
	b.lineMoreQueued = nil
	b.pendingHeredocs = nil
	b.pendingHeredocCount = 0
	b.lineContinuing = false
	b.pasteContinuing = false
	b.contFrames = nil
	b.contWordStart = true
	b.pendingDelim = pendingDelimState{}
	b.rejectedArith = nil
	b.arithReplays = 0
	b.byteLen = 0
}

func defaultFormatPromptHeredoc(delim string) string {
	return "heredoc(" + delim + ")> "
}

func truncatePromptDelim(raw string, maxCols int) string {
	return truncatePromptSegment(lineedit.SanitizeDisplay(raw), maxCols)
}

func truncatePromptSegment(clean string, maxCols int) string {
	if maxCols <= 0 || termkit.StringWidth(clean) <= maxCols {
		return clean
	}
	if maxCols <= 3 {
		return termkit.TruncateCols(clean, maxCols)
	}
	return termkit.TruncateCols(clean, maxCols-3) + "..."
}
