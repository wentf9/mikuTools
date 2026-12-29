package lineedit

import (
	"context"
	"slices"
	"unicode/utf8"

	"github.com/wentf9/xops-cli/internal/i18n"
)

func (st *editState) dispatchEvent(ctx context.Context, ev Event, tc *termChannel, sz termSize) (Result, bool, error) {
	if st.session.inPaste {
		if ev.Kind == EventPasteEnd {
			return st.finishPaste(tc, sz)
		}
		if ev.Kind == EventPasteStart {
			return Result{}, false, nil
		}
		st.handlePasteEvent(ev)
		return Result{}, false, nil
	}
	if ev.Kind == EventPasteStart {
		if !st.search.Active {
			st.closeCompletionUI()
		}
		st.session.startPaste()
		return Result{}, false, nil
	}
	if ev.Kind == EventPasteEnd {
		return Result{}, false, nil
	}
	if st.search.Active {
		return st.handleSearchEvent(ctx, ev, tc, sz)
	}
	if st.menu.Active {
		return st.handleMenuEvent(ctx, ev, tc, sz)
	}
	return st.handleNormalEvent(ctx, ev, tc, sz)
}

func (st *editState) handlePasteEvent(ev Event) {
	if st.session.pasteAborted || st.session.pasteExceed || ev.FromCSI {
		return
	}
	if st.preservePasteNewlines && !st.search.Active && !st.confirmMode {
		st.handleMultilinePasteEvent(ev)
		return
	}
	r, ok := decodePasteRune(ev, st.search.Active || st.confirmMode)
	if !ok {
		return
	}
	rLen := utf8.RuneLen(r)
	if rLen < 0 {
		return
	}
	st.session.pasteBytes += rLen
	if st.session.pasteBytes > st.maxPasteBytes {
		st.session.pasteExceed = true
		st.session.pasteCur = nil
		return
	}
	st.session.pasteCur = append(st.session.pasteCur, r)
}

func (st *editState) handleMultilinePasteEvent(ev Event) {
	switch ev.Kind {
	case EventEnter, EventCtrlJ:
		st.session.pasteBytes++
		if st.session.pasteBytes > st.maxPasteBytes {
			st.session.pasteExceed = true
			st.session.pasteLines = nil
			st.session.pasteCur = nil
			return
		}
		line := slices.Clone(st.session.pasteCur)
		st.session.pasteLines = append(st.session.pasteLines, line)
		st.session.pasteCur = nil
		st.session.pasteHasNewline = true
	case EventTab:
		st.session.pasteBytes++
		if st.session.pasteBytes > st.maxPasteBytes {
			st.session.pasteExceed = true
			st.session.pasteLines = nil
			st.session.pasteCur = nil
			return
		}
		st.session.pasteCur = append(st.session.pasteCur, '\t')
	case EventRune:
		if isUnsafeDisplayRune(ev.Rune) {
			return
		}
		rLen := utf8.RuneLen(ev.Rune)
		if rLen < 0 {
			return
		}
		st.session.pasteBytes += rLen
		if st.session.pasteBytes > st.maxPasteBytes {
			st.session.pasteExceed = true
			st.session.pasteLines = nil
			st.session.pasteCur = nil
			return
		}
		st.session.pasteCur = append(st.session.pasteCur, ev.Rune)
	}
}

func decodePasteRune(ev Event, stripLineBreak bool) (rune, bool) {
	if ev.FromCSI {
		return 0, false
	}
	switch ev.Kind {
	case EventEnter, EventCtrlJ, EventTab:
		if stripLineBreak {
			return 0, false
		}
		return ' ', true
	case EventRune:
		if isUnsafeDisplayRune(ev.Rune) {
			return 0, false
		}
		return ev.Rune, true
	default:
		return 0, false
	}
}

func (st *editState) finishPaste(tc *termChannel, sz termSize) (Result, bool, error) {
	aborted := st.session.pasteAborted
	exceeded := st.session.pasteExceed
	pasteLines := st.session.pasteLines
	pasteCur := st.session.pasteCur
	hasNewline := st.session.pasteHasNewline
	st.session.resetPaste()
	if aborted {
		return Result{}, false, nil
	}
	if exceeded {
		tc.write(buildTranscriptSeq(&st.rs, sz.cols, st.prompt, st.buf, "", st.style, st.confirmMode))
		return Result{}, true, i18n.EF(st.errSyntax, i18n.KeySFTPPasteTooLarge, i18n.Int("max", st.maxPasteBytes))
	}
	if st.preservePasteNewlines && !st.search.Active && !st.confirmMode {
		return st.finishMultilinePaste(tc, sz, pasteLines, pasteCur, hasNewline)
	}
	if st.search.Active {
		if st.search.AppendQueryRunes(pasteCur, st.maxLineBytes) {
			st.search.Refresh(st.historyLines())
			st.rs.viewOffset = 0
		}
		st.redraw(tc, sz)
		return Result{}, false, nil
	}
	if len(pasteCur) > 0 {
		if !st.confirmMode && st.bufBytes+runesUTF8Len(pasteCur) > st.maxLineBytes {
			return st.failPasteLineTooLong(tc, sz.cols)
		}
		st.resetHistoryBrowse()
		st.insertRunes(pasteCur)
	}
	st.redraw(tc, sz)
	return Result{}, false, nil
}

func (st *editState) finishMultilinePaste(
	tc *termChannel,
	sz termSize,
	pasteLines [][]rune,
	pasteCur []rune,
	hasNewline bool,
) (Result, bool, error) {
	if !hasNewline || len(pasteLines) == 0 {
		if len(pasteCur) > 0 {
			if st.bufBytes+runesUTF8Len(pasteCur) > st.maxLineBytes {
				return st.failPasteLineTooLong(tc, sz.cols)
			}
			st.resetHistoryBrowse()
			st.insertRunes(pasteCur)
		}
		st.redraw(tc, sz)
		return Result{}, false, nil
	}
	cur := alignClusterStart(st.buf, st.cursor)
	firstLine := string(st.buf[:cur]) + string(pasteLines[0])
	if len(firstLine) > st.maxLineBytes {
		return st.failPasteLineTooLong(tc, sz.cols)
	}
	midLines := make([]string, 0, len(pasteLines)-1)
	for _, mid := range pasteLines[1:] {
		s := string(mid)
		if len(s) > st.maxLineBytes {
			return st.failPasteLineTooLong(tc, sz.cols)
		}
		midLines = append(midLines, s)
	}
	tailLine := string(pasteCur) + string(st.buf[cur:])
	if len(tailLine) > st.maxLineBytes {
		return st.failPasteLineTooLong(tc, sz.cols)
	}
	for _, s := range midLines {
		st.session.enqueuePasteLine(s, true)
	}
	if len(tailLine) > 0 {
		st.session.enqueuePasteLine(tailLine, false)
	}
	st.closeCompletionUI()
	tc.write(buildTranscriptSeq(&st.rs, sz.cols, st.prompt, []rune(firstLine), "", st.style, st.confirmMode))
	return Result{Line: firstLine, FromPaste: true}, true, nil
}

func (st *editState) failPasteLineTooLong(tc *termChannel, cols int) (Result, bool, error) {
	st.closeCompletionUI()
	tc.write(buildTranscriptSeq(&st.rs, cols, st.prompt, st.buf, "", st.style, st.confirmMode))
	return Result{}, true, i18n.EF(st.errSyntax, i18n.KeySFTPLineTooLong, i18n.Int("max", st.maxLineBytes))
}

func (st *editState) handleNormalEvent(ctx context.Context, ev Event, tc *termChannel, sz termSize) (Result, bool, error) {
	switch ev.Kind {
	case EventEnter, EventCtrlJ:
		st.closeCompletionUI()
		tc.write(buildTranscriptSeq(&st.rs, sz.cols, st.prompt, st.buf, "", st.style, st.confirmMode))
		return Result{Line: string(st.buf)}, true, nil
	case EventCtrlC:
		st.closeCompletionUI()
		tc.write(buildTranscriptSeq(&st.rs, sz.cols, st.prompt, st.buf, "^C", st.style, st.confirmMode))
		return Result{Interrupted: true}, true, nil
	case EventCtrlD:
		if len(st.buf) == 0 {
			st.closeCompletionUI()
			tc.write(buildTranscriptSeq(&st.rs, sz.cols, st.prompt, nil, "", st.style, st.confirmMode))
			return Result{EOF: true}, true, nil
		}
		st.compStatus = ""
		st.resetHistoryBrowse()
		st.deleteAtCursor()
	case EventCtrlL:
		if !st.confirmMode {
			st.rs.prevRenderedLines = 0
			st.rs.prevCursorRow = 0
			tc.write(clearScreenAndHome)
		}
	case EventCtrlR, EventCtrlS:
		if !st.confirmMode {
			st.enterSearchMode()
		}
	case EventTab:
		if !st.confirmMode {
			st.triggerTabComplete(ctx, tc, sz)
			return Result{}, false, nil
		}
	case EventEscape, EventCtrlG:
		st.closeCompletionUI()
	case EventRune:
		st.compStatus = ""
		if !isUnsafeDisplayRune(ev.Rune) {
			st.resetHistoryBrowse()
			st.insertRune(ev.Rune)
		}
	default:
		st.compStatus = ""
		st.applyMotionOrEdit(ev.Kind, tc)
	}
	st.redraw(tc, sz)
	return Result{}, false, nil
}

func (st *editState) applyMotionOrEdit(kind EventKind, tc *termChannel) {
	switch kind {
	case EventLeft, EventCtrlB:
		st.cursor = PrevCluster(st.buf, st.cursor)
	case EventRight, EventCtrlF:
		st.cursor = NextCluster(st.buf, st.cursor)
	case EventHome, EventCtrlA:
		st.cursor = 0
	case EventEnd, EventCtrlE:
		st.cursor = len(st.buf)
	case EventWordLeft:
		st.cursor = findPrevWord(st.buf, st.cursor)
	case EventWordRight:
		st.cursor = findNextWord(st.buf, st.cursor)
	case EventBackspace:
		st.resetHistoryBrowse()
		st.backspaceCluster()
	case EventDelete:
		st.resetHistoryBrowse()
		st.deleteAtCursor()
	case EventCtrlU:
		st.resetHistoryBrowse()
		cur := alignClusterStart(st.buf, st.cursor)
		st.deleteRange(0, cur)
		st.cursor = 0
	case EventCtrlK:
		st.resetHistoryBrowse()
		cur := alignClusterStart(st.buf, st.cursor)
		st.deleteRange(cur, len(st.buf))
		st.cursor = cur
	case EventCtrlW, EventAltBackspace:
		st.resetHistoryBrowse()
		cur := alignClusterStart(st.buf, st.cursor)
		start := findPrevWord(st.buf, cur)
		st.deleteRange(start, cur)
		st.cursor = alignClusterAfterInsert(st.buf, start)
	case EventAltD:
		st.resetHistoryBrowse()
		cur := alignClusterStart(st.buf, st.cursor)
		end := findNextWord(st.buf, cur)
		st.deleteRange(cur, end)
		st.cursor = alignClusterAfterInsert(st.buf, cur)
	case EventUp, EventCtrlP:
		if !st.confirmMode {
			st.historyPrev(tc)
		}
	case EventDown, EventCtrlN:
		if !st.confirmMode {
			st.historyNext(tc)
		}
	}
}

func (st *editState) insertRune(r rune) {
	rLen := utf8.RuneLen(r)
	if rLen < 0 || st.bufBytes+rLen > st.maxLineBytes {
		return
	}
	cur := alignClusterStart(st.buf, st.cursor)
	st.buf = slices.Insert(st.buf, cur, r)
	st.bufBytes += rLen
	st.cursor = alignClusterAfterInsert(st.buf, cur+1)
}

func (st *editState) insertRunes(rs []rune) {
	if len(rs) == 0 {
		return
	}
	avail := st.maxLineBytes - st.bufBytes
	if avail <= 0 {
		return
	}
	addBytes := 0
	fit := make([]rune, 0, len(rs))
	for _, r := range rs {
		rLen := utf8.RuneLen(r)
		if rLen < 0 {
			continue
		}
		if addBytes+rLen > avail {
			break
		}
		fit = append(fit, r)
		addBytes += rLen
	}
	if len(fit) == 0 {
		return
	}
	cur := alignClusterStart(st.buf, st.cursor)
	updated := make([]rune, 0, len(st.buf)+len(fit))
	updated = append(updated, st.buf[:cur]...)
	updated = append(updated, fit...)
	updated = append(updated, st.buf[cur:]...)
	st.buf = updated
	st.bufBytes += addBytes
	st.cursor = alignClusterAfterInsert(st.buf, cur+len(fit))
}

func (st *editState) backspaceCluster() {
	cur := alignClusterStart(st.buf, st.cursor)
	if cur <= 0 {
		st.cursor = 0
		return
	}
	prev := PrevCluster(st.buf, cur)
	st.deleteRange(prev, cur)
	st.cursor = alignClusterAfterInsert(st.buf, prev)
}

func (st *editState) deleteAtCursor() {
	cur := alignClusterStart(st.buf, st.cursor)
	if cur >= len(st.buf) {
		st.cursor = cur
		return
	}
	next := NextCluster(st.buf, cur)
	st.deleteRange(cur, next)
	st.cursor = alignClusterAfterInsert(st.buf, cur)
}

func (st *editState) resetHistoryBrowse() {
	st.histBrowsing = false
	st.histPrefix = ""
	if st.hist != nil {
		st.histIdx = st.hist.Len()
		return
	}
	st.histIdx = 0
}

func (st *editState) historyPrev(tc *termChannel) {
	if st.hist == nil || st.hist.Len() == 0 {
		return
	}
	prefix := st.histPrefix
	startIdx := st.histIdx - 1
	if !st.histBrowsing {
		prefix = string(st.buf)
		startIdx = st.hist.Len() - 1
	}
	if startIdx < 0 {
		st.ringBell(tc)
		return
	}
	idx, entry, ok := st.hist.SearchPrefixReverse(prefix, startIdx)
	if !ok {
		st.ringBell(tc)
		return
	}
	if !st.histBrowsing {
		st.histBrowsing = true
		st.histPrefix = prefix
		st.savedDraft = slices.Clone(st.buf)
	}
	st.histIdx = idx
	st.setSanitizedLine(entry)
}

func (st *editState) historyNext(_ *termChannel) {
	if st.hist == nil || !st.histBrowsing {
		return
	}
	idx, entry, ok := st.hist.SearchPrefixForward(st.histPrefix, st.histIdx+1)
	if !ok {
		draft := slices.Clone(st.savedDraft)
		st.resetHistoryBrowse()
		st.setBuf(draft, len(draft))
		return
	}
	st.histIdx = idx
	st.setSanitizedLine(entry)
}
