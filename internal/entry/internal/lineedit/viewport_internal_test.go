package lineedit

import (
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/wentf9/xops-cli/internal/termstyle"
)

func TestComputeViewport_RetainsClusterUnderCursor(t *testing.T) {
	cases := []struct {
		name       string
		buf        string
		cursor     int
		viewOffset int
		promptW    int
		cols       int
		wantVis    string
		wantOff    int
		wantCol    int
	}{
		{
			name:       "wide_cjk_ab中_cursor2_cols10",
			buf:        "ab中",
			cursor:     2,
			viewOffset: 0,
			promptW:    6,
			cols:       10,
			wantVis:    "b中",
			wantOff:    1,
			wantCol:    7,
		},
		{
			name:       "ascii_abcd_cursor3_cols10",
			buf:        "abcd",
			cursor:     3,
			viewOffset: 0,
			promptW:    6,
			cols:       10,
			wantVis:    "bcd",
			wantOff:    1,
			wantCol:    8,
		},
		{
			name:       "cursor_at_end_keeps_curW_zero",
			buf:        "abc",
			cursor:     3,
			viewOffset: 0,
			promptW:    6,
			cols:       10,
			wantVis:    "abc",
			wantOff:    0,
			wantCol:    9,
		},
		{
			name:       "curW_exceeds_maxTextCols_scrolls_to_cursor",
			buf:        "a中",
			cursor:     1,
			viewOffset: 0,
			promptW:    8,
			cols:       10,
			wantVis:    "",
			wantOff:    1,
			wantCol:    8,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			vis, off, col := computeViewport([]rune(tc.buf), tc.cursor, tc.viewOffset, tc.promptW, tc.cols)
			if string(vis) != tc.wantVis || off != tc.wantOff || col != tc.wantCol {
				t.Fatalf("computeViewport(%q, cur=%d, off=%d, promptW=%d, cols=%d) = (%q, off=%d, col=%d), want (%q, off=%d, col=%d)",
					tc.buf, tc.cursor, tc.viewOffset, tc.promptW, tc.cols,
					string(vis), off, col, tc.wantVis, tc.wantOff, tc.wantCol)
			}
		})
	}
}

func TestEditState_InsertRuneClusterAlignment(t *testing.T) {
	st1 := &editState{maxLineBytes: 1024}
	st1.setBuf([]rune("\u0301"), 0)
	st1.insertRune('e')
	if string(st1.buf) != "e\u0301" || st1.cursor != 2 {
		t.Fatalf("在 \\u0301 前插入 'e' = (%q, cur=%d), want (%q, 2)", string(st1.buf), st1.cursor, "e\u0301")
	}
	st1.insertRune('z')
	if string(st1.buf) != "e\u0301z" || st1.cursor != 3 {
		t.Fatalf("后续插入 'z' 撕裂了合并字素簇: (%q, cur=%d)", string(st1.buf), st1.cursor)
	}

	st2 := &editState{maxLineBytes: 1024}
	st2.setBuf([]rune("🇺🇸"), 0)
	st2.insertRune('\U0001F1E8')
	if string(st2.buf) != "🇨🇺🇸" || st2.cursor != 2 {
		t.Fatalf("在 🇺🇸 前插入 🇨 = (%q, cur=%d), want (%q, 2)", string(st2.buf), st2.cursor, "🇨🇺🇸")
	}
	st2.insertRune('x')
	if string(st2.buf) != "🇨🇺x🇸" || st2.cursor != 3 {
		t.Fatalf("后续插入 'x' 撕裂了 🇨🇺 字素簇: (%q, cur=%d)", string(st2.buf), st2.cursor)
	}

	st3 := &editState{maxLineBytes: 1024}
	st3.setBuf([]rune("e\u0301"), 1)
	st3.insertRune('a')
	if string(st3.buf) != "ae\u0301" || st3.cursor != 1 {
		t.Fatalf("中段 cursor 插入前对齐失败: (%q, cur=%d), want (%q, 1)", string(st3.buf), st3.cursor, "ae\u0301")
	}
}

func TestDecodeKittyCSIu_StrictGrammarValidation(t *testing.T) {
	reject := []string{
		"13;1:",
		"13;:",
		"13:???;1",
		"13:;1",
		"13:13:;1",
		"13;1;extra;more",
		"13;1;13;14",
		"13;1;???",
		"13;1;extra",
		"13;1;",
		"13;",
		"13;1;:13",
		"13;1;13::10",
		"13;1;13:",
	}
	for _, p := range reject {
		if kind, ok := decodeKittyCSIu(p); ok || kind != EventInvalid {
			t.Errorf("decodeKittyCSIu(%q) = (%v, %v), want rejected (EventInvalid, false)", p, kind, ok)
		}
	}

	accept := []struct {
		params string
		want   EventKind
	}{
		{params: "13:13;1", want: EventEnter},
		{params: "13::13;1", want: EventEnter},
		{params: "13:13:13;1:1;13", want: EventEnter},
		{params: "13;1;13:10", want: EventEnter},
		{params: "13;;13", want: EventEnter},
	}
	for _, tc := range accept {
		if kind, ok := decodeKittyCSIu(tc.params); !ok || kind != tc.want {
			t.Errorf("decodeKittyCSIu(%q) = (%v, %v), want (%v, true)", tc.params, kind, ok, tc.want)
		}
	}
}

func linearRefPrevCluster(rs []rune, pos int) int {
	if pos <= 0 {
		return 0
	}
	if pos > len(rs) {
		pos = len(rs)
	}
	cur := 0
	for cur < pos {
		next := NextCluster(rs, cur)
		if next >= pos {
			return cur
		}
		cur = next
	}
	return 0
}

func linearRefAlignClusterStart(rs []rune, pos int) int {
	if pos <= 0 {
		return 0
	}
	if pos >= len(rs) {
		return len(rs)
	}
	cur := 0
	for cur < pos {
		next := NextCluster(rs, cur)
		if next > pos {
			return cur
		}
		cur = next
	}
	return cur
}

func TestClusterHelpers_MatchLinearReferenceAcrossUnicodeAndTabs(t *testing.T) {
	samples := []string{
		"",
		"a",
		"\t",
		"a\tb\t\tc",
		"a\t\ufe0f",
		"\t\ufe0f",
		"e\u0301\t\u0301x",
		"a\u200d\tb\u200dc",
		"\u200d\t🇺🇸\t🇨🇺🇸x",
		"🇺🇸🇨🇳🇯🇵a",
		"👍\U0001F3FD\u200d👩\u200d💻\t中文\u0301",
		"a\u200d\u200db\ufe0f\t\x00c",
	}

	for _, s := range samples {
		rs := []rune(s)
		wantW := 0
		for p := 0; p < len(rs); {
			next := NextCluster(rs, p)
			wantW += clusterWidth(rs[p:next])
			p = next
		}
		if gotW := DisplayWidth(rs); gotW != wantW {
			t.Fatalf("DisplayWidth(%q) = %d, want %d", s, gotW, wantW)
		}
		if gotSW := StringWidth(s); gotSW != wantW {
			t.Fatalf("StringWidth(%q) = %d, want %d", s, gotSW, wantW)
		}
		for pos := -1; pos <= len(rs)+1; pos++ {
			if got, want := PrevCluster(rs, pos), linearRefPrevCluster(rs, pos); got != want {
				t.Fatalf("PrevCluster(%q, %d) = %d, want %d", s, pos, got, want)
			}
			if got, want := alignClusterStart(rs, pos), linearRefAlignClusterStart(rs, pos); got != want {
				t.Fatalf("alignClusterStart(%q, %d) = %d, want %d", s, pos, got, want)
			}
		}
	}
}

func TestDisplayWidthAndViewport_TabWithVariationSelector(t *testing.T) {
	rs := []rune("a\t\ufe0f")
	if got := NextCluster(rs, 0); got != 1 {
		t.Fatalf("NextCluster(%q, 0) = %d, want 1", string(rs), got)
	}
	if got := NextCluster(rs, 1); got != 2 {
		t.Fatalf("NextCluster(%q, 1) = %d, want 2", string(rs), got)
	}
	if got := NextCluster(rs, 2); got != 3 {
		t.Fatalf("NextCluster(%q, 2) = %d, want 3", string(rs), got)
	}
	if got := DisplayWidth(rs); got != 1 {
		t.Fatalf("DisplayWidth(%q) = %d, want 1", string(rs), got)
	}
	if got := StringWidth("a\t\ufe0f"); got != 1 {
		t.Fatalf("StringWidth(%q) = %d, want 1", "a\t\ufe0f", got)
	}
	if got := StringWidth("a\ufe0f"); got != 2 {
		t.Fatalf("StringWidth(%q) = %d, want 2", "a\ufe0f", got)
	}

	buf := []rune("1234a\t\ufe0f")
	_, off, col := computeViewport(buf, len(buf), 0, 2, 4)
	wantCol := min(2+DisplayWidth(buf[off:]), 3)
	if col != wantCol {
		t.Fatalf("computeViewport(%q) col = %d (off=%d), want %d", string(buf), col, off, wantCol)
	}
}

func TestSessionState_PopQueuedPasteZerosSlot(t *testing.T) {
	sess := NewSessionState()
	sess.enqueuePasteLine("first", true)
	sess.enqueuePasteLine("second", false)
	if !sess.HasQueuedPaste() {
		t.Fatal("expected HasQueuedPaste() == true")
	}

	first, ok := sess.popQueuedPaste()
	if !ok || first.text != "first" || !first.complete {
		t.Fatalf("first pop = (%+v, %v), want (first, complete=true)", first, ok)
	}
	if sess.queuedPaste[0] != (queuedPasteLine{}) {
		t.Fatalf("popped slot was not zeroed: %+v", sess.queuedPaste[0])
	}
	if !sess.HasQueuedPaste() {
		t.Fatal("expected HasQueuedPaste() == true while second line remains")
	}

	second, ok := sess.popQueuedPaste()
	if !ok || second.text != "second" || second.complete {
		t.Fatalf("second pop = (%+v, %v), want (second, complete=false)", second, ok)
	}
	if sess.HasQueuedPaste() || sess.queuedPaste != nil || sess.queuedPasteHead != 0 {
		t.Fatalf("expected queue fully reset after drain: has=%v len=%d head=%d",
			sess.HasQueuedPaste(), len(sess.queuedPaste), sess.queuedPasteHead)
	}
}

func linearRefFindPrevWord(buf []rune, pos int) int {
	if pos <= 0 {
		return 0
	}
	if pos > len(buf) {
		pos = len(buf)
	}
	for pos > 0 && unicode.IsSpace(buf[pos-1]) {
		pos = linearRefPrevCluster(buf, pos)
	}
	for pos > 0 && !unicode.IsSpace(buf[pos-1]) {
		pos = linearRefPrevCluster(buf, pos)
	}
	return pos
}

func linearRefScanBackwardClusters(runes []rune, end, maxCols int) int {
	pos := min(end, len(runes))
	used := 0
	for pos > 0 {
		prev := linearRefPrevCluster(runes, pos)
		cw := clusterWidth(runes[prev:pos])
		if used+cw > maxCols {
			break
		}
		used += cw
		pos = prev
	}
	return pos
}

func TestFindPrevWordAndScanBackward_MatchPrevClusterReference(t *testing.T) {
	samples := []string{
		"",
		"   ",
		"foo",
		"foo   bar   ",
		"a \u0301b c",
		"a\tb\t\tc ",
		"keep 🇺🇸🇺🇸🇺🇸🇺🇸 ",
		"🇺🇸🇨🇳 🇯🇵🇰🇷\u200d🇺🇸",
		"a\u200d\u200db\u200d\u200dc   d\u200d\u200de",
		"👍\U0001F3FD\u200d👩\u200d💻 中文\u0301 \t x",
	}

	for _, s := range samples {
		rs := []rune(s)
		for pos := 0; pos <= len(rs)+1; pos++ {
			if got, want := findPrevWord(rs, pos), linearRefFindPrevWord(rs, pos); got != want {
				t.Fatalf("findPrevWord(%q, %d) = %d, want %d", s, pos, got, want)
			}
		}
		for _, maxCols := range []int{0, 1, 2, 5, 10, 80} {
			if got, want := scanBackwardClusters(rs, len(rs), maxCols), linearRefScanBackwardClusters(rs, len(rs), maxCols); got != want {
				t.Fatalf("scanBackwardClusters(%q, %d) = %d, want %d", s, maxCols, got, want)
			}
		}
	}
}

func TestFindPrevWordAndScanBackward_LargeBarrierFreeZWJLinearTime(t *testing.T) {
	prefix := "keep "
	rs := []rune(prefix + strings.Repeat("a\u200d\u200d", 12000))

	start := time.Now()
	if got := findPrevWord(rs, len(rs)); got != len(prefix) {
		t.Fatalf("findPrevWord on 36k barrier-free ZWJ chain = %d, want %d", got, len(prefix))
	}
	if pos := scanBackwardClusters(rs, len(rs), 10); pos < len(prefix) || pos > len(rs) {
		t.Fatalf("scanBackwardClusters on 36k barrier-free ZWJ chain = %d, out of bounds", pos)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("barrier-free ZWJ backward walks took too long: %v", elapsed)
	}
}

func TestBuildFrameSeqAndReflow_TabBarrierWithCombiningAndVS16(t *testing.T) {
	noStyle := termstyle.NewStyler(termstyle.ProfileNone)

	// a\t\u0301 with cursor=2 (between \t and \u0301): cursor must land at col 7, not snap back to col 6.
	var rs1 renderState
	seq1 := buildFrameSeq(&rs1, termSize{cols: 80, rows: 24}, "> ", []rune("a\t\u0301"), 2, nil, frameCursorOverride{}, noStyle, false)
	if strings.ContainsRune(seq1, '\t') {
		t.Fatalf("buildFrameSeq leaked literal tab: %q", seq1)
	}
	if !strings.Contains(seq1, "> a    \u0301") || !strings.HasSuffix(seq1, "\r\x1b[7C") {
		t.Fatalf("a\\t\\u0301 cursor=2 frame = %q, want rendered spaces and cursor at col 7", seq1)
	}
	if rs1.prevCursorCol != 7 || len(rs1.prevLines) != 1 || rs1.prevLines[0] != "> a\t\u0301" {
		t.Fatalf("a\\t\\u0301 prev state = (col=%d, lines=%#v)", rs1.prevCursorCol, rs1.prevLines)
	}

	// a\t\ufe0f with cursor=3 (at end): \ufe0f must not merge with expanded space into width 2.
	var rs2 renderState
	seq2 := buildFrameSeq(&rs2, termSize{cols: 40, rows: 24}, "> ", []rune("a\t\ufe0f"), 3, nil, frameCursorOverride{}, noStyle, false)
	if strings.ContainsRune(seq2, '\t') || !strings.Contains(seq2, "> a    \ufe0f") || !strings.HasSuffix(seq2, "\r\x1b[7C") {
		t.Fatalf("a\\t\\ufe0f cursor=3 frame = %q, want cursor at col 7 (not 8)", seq2)
	}
	if up7 := physicalRewindRows(&rs2, 7); up7 != 0 {
		t.Fatalf("physicalRewindRows(a\\t\\ufe0f, cols=7) = %d, want 0", up7)
	}
	if up6 := physicalRewindRows(&rs2, 6); up6 != 1 {
		t.Fatalf("physicalRewindRows(a\\t\\ufe0f, cols=6) = %d, want 1", up6)
	}

	// 4 tabs + "abcd" with "> " (22 cols): terminal wraps expanded spaces 1 cell at a time.
	var rs3 renderState
	_ = buildFrameSeq(&rs3, termSize{cols: 40, rows: 24}, "> ", []rune("\t\t\t\tabcd"), 8, nil, frameCursorOverride{}, noStyle, false)
	if up11 := physicalRewindRows(&rs3, 11); up11 != 1 {
		t.Fatalf("physicalRewindRows(4 tabs + abcd, cols=11) = %d, want 1", up11)
	}
	if up10 := physicalRewindRows(&rs3, 10); up10 != 2 {
		t.Fatalf("physicalRewindRows(4 tabs + abcd, cols=10) = %d, want 2", up10)
	}
}

func TestEditState_DeletionAndReplaceRangeClusterAlignment(t *testing.T) {
	assertBackspaceAndDeleteMergeAlignment(t)
	assertKillAndReplaceRangeClusterAlignment(t)
}

func assertBackspaceAndDeleteMergeAlignment(t *testing.T) {
	t.Helper()

	st1 := &editState{maxLineBytes: 1024}
	st1.setBuf([]rune("e\t\u0301"), 2)
	st1.backspaceCluster()
	if string(st1.buf) != "e\u0301" || st1.cursor != 2 {
		t.Fatalf("backspace on e\\t\\u0301 = (%q, cur=%d), want (%q, 2)", string(st1.buf), st1.cursor, "e\u0301")
	}

	st2 := &editState{maxLineBytes: 1024}
	st2.setBuf([]rune("e\t\u0301x"), 1)
	st2.deleteAtCursor()
	if string(st2.buf) != "e\u0301x" || st2.cursor != 2 {
		t.Fatalf("deleteAtCursor on e\\t\\u0301x = (%q, cur=%d), want (%q, 2)", string(st2.buf), st2.cursor, "e\u0301x")
	}
	st2.deleteAtCursor()
	if string(st2.buf) != "e\u0301" || st2.cursor != 2 {
		t.Fatalf("second deleteAtCursor = (%q, cur=%d), want (%q, 2)", string(st2.buf), st2.cursor, "e\u0301")
	}

	st3 := &editState{maxLineBytes: 1024}
	st3.setBuf([]rune("🇨a🇺"), 2)
	st3.backspaceCluster()
	if string(st3.buf) != "🇨🇺" || st3.cursor != 2 {
		t.Fatalf("backspace on 🇨a🇺 = (%q, cur=%d), want (%q, 2)", string(st3.buf), st3.cursor, "🇨🇺")
	}
	st3.deleteAtCursor()
	if string(st3.buf) != "🇨🇺" || st3.cursor != 2 {
		t.Fatalf("deleteAtCursor after flag merge tore cluster: (%q, cur=%d)", string(st3.buf), st3.cursor)
	}
}

func assertKillAndReplaceRangeClusterAlignment(t *testing.T) {
	t.Helper()

	// Unaligned mid-cluster cursor aligns to cluster start before Ctrl+U / Ctrl+K / Alt+D.
	stU := &editState{maxLineBytes: 1024}
	stU.setBuf([]rune("e\u0301"), 1)
	stU.applyMotionOrEdit(EventCtrlU, nil)
	if string(stU.buf) != "e\u0301" || stU.cursor != 0 {
		t.Fatalf("Ctrl+U from mid-cluster = (%q, cur=%d), want (%q, 0)", string(stU.buf), stU.cursor, "e\u0301")
	}

	stK := &editState{maxLineBytes: 1024}
	stK.setBuf([]rune("e\u0301"), 1)
	stK.applyMotionOrEdit(EventCtrlK, nil)
	if string(stK.buf) != "" || stK.cursor != 0 {
		t.Fatalf("Ctrl+K from mid-cluster = (%q, cur=%d), want (\"\", 0)", string(stK.buf), stK.cursor)
	}

	stAltD := &editState{maxLineBytes: 1024}
	stAltD.setBuf([]rune("e\u0301"), 1)
	stAltD.applyMotionOrEdit(EventAltD, nil)
	if string(stAltD.buf) != "" || stAltD.cursor != 0 {
		t.Fatalf("Alt+D from mid-cluster = (%q, cur=%d), want (\"\", 0)", string(stAltD.buf), stAltD.cursor)
	}

	// replaceRange before a combining mark aligns cursor after the merged cluster.
	stRep := &editState{maxLineBytes: 1024}
	stRep.setBuf([]rune("ls \t\u0301"), 3)
	if !stRep.replaceRange(3, 4, []rune("alpha")) {
		t.Fatal("replaceRange unexpectedly failed")
	}
	if string(stRep.buf) != "ls alpha\u0301" || stRep.cursor != len(stRep.buf) {
		t.Fatalf("replaceRange cluster alignment = (%q, cur=%d), want cur=%d", string(stRep.buf), stRep.cursor, len(stRep.buf))
	}
}
