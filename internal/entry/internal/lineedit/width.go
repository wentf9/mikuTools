package lineedit

import (
	"slices"

	"github.com/wentf9/xops-cli/internal/entry/internal/termkit"
)

const (
	regionalIndicatorStart rune = 0x1f1e6
	regionalIndicatorEnd   rune = 0x1f1ff
	emojiSkinToneStart     rune = 0x1f3fb
	emojiSkinToneEnd       rune = 0x1f3ff
	runeZeroWidthJoiner    rune = 0x200d
)

func RuneWidth(r rune) int {
	return termkit.RuneWidth(r)
}

func NextCluster(runes []rune, pos int) int {
	if pos < 0 {
		pos = 0
	}
	if pos >= len(runes) {
		return len(runes)
	}
	if runes[pos] == '\t' {
		return pos + 1
	}
	if pos+1 < len(runes) && runes[pos+1] == '\t' {
		return pos + 1
	}
	end := termkit.NextCluster(runes, pos)
	if relTab := slices.Index(runes[pos+1:end], '\t'); relTab >= 0 {
		return pos + 1 + relTab
	}
	return end
}

// isClusterBarrier reports whether idx is guaranteed to begin a grapheme cluster
// (no cluster starting before idx can extend across idx).
func isClusterBarrier(runes []rune, idx int) bool {
	if idx <= 0 {
		return true
	}
	r := runes[idx]
	if r == '\t' || runes[idx-1] == '\t' {
		return true
	}
	if runes[idx-1] == runeZeroWidthJoiner {
		return false
	}
	if r >= 0x20 && r <= 0x7e {
		return true
	}
	if (r >= regionalIndicatorStart && r <= regionalIndicatorEnd) ||
		(r >= emojiSkinToneStart && r <= emojiSkinToneEnd) {
		return false
	}
	return termkit.RuneWidth(r) > 0
}

func clusterAnchorAtOrBefore(runes []rune, pos int) int {
	for i := pos; i > 0; i-- {
		if isClusterBarrier(runes, i) {
			return i
		}
	}
	return 0
}

func PrevCluster(runes []rune, pos int) int {
	if pos <= 0 {
		return 0
	}
	if pos > len(runes) {
		pos = len(runes)
	}
	cur := clusterAnchorAtOrBefore(runes, pos-1)
	for cur < pos {
		next := NextCluster(runes, cur)
		if next >= pos {
			return cur
		}
		cur = next
	}
	return cur
}

func alignClusterStart(runes []rune, pos int) int {
	if pos <= 0 {
		return 0
	}
	if pos >= len(runes) {
		return len(runes)
	}
	cur := clusterAnchorAtOrBefore(runes, pos)
	for cur < pos {
		next := NextCluster(runes, cur)
		if next > pos {
			return cur
		}
		cur = next
	}
	return cur
}

// walkClustersBackward visits grapheme clusters in reverse order from end down to 0,
// stopping early if visit returns false. Stepping by barrier-anchored chunks guarantees
// O(N) worst-case work even on barrier-free Unicode runs (e.g. Regional Indicators or ZWJ chains).
func walkClustersBackward(runes []rune, end int, visit func(clusterStart, clusterEnd int) bool) {
	if end > len(runes) {
		end = len(runes)
	}
	var stackStarts [64]int
	starts := stackStarts[:0]
	for cur := end; cur > 0; {
		anchor := clusterAnchorAtOrBefore(runes, cur-1)
		starts = starts[:0]
		for c := anchor; c < cur; {
			starts = append(starts, c)
			next := NextCluster(runes, c)
			if next <= c || next >= cur {
				break
			}
			c = next
		}
		segEnd := cur
		for i := len(starts) - 1; i >= 0; i-- {
			segStart := starts[i]
			if !visit(segStart, segEnd) {
				return
			}
			segEnd = segStart
		}
		cur = anchor
	}
}

func alignClusterAfterInsert(runes []rune, pos int) int {
	if pos <= 0 {
		return 0
	}
	if pos >= len(runes) {
		return len(runes)
	}
	if start := alignClusterStart(runes, pos); start != pos {
		return NextCluster(runes, start)
	}
	return pos
}

func DisplayWidth(runes []rune) int {
	total := 0
	for pos := 0; pos < len(runes); {
		next := NextCluster(runes, pos)
		total += clusterWidth(runes[pos:next])
		pos = next
	}
	return total
}

func clusterWidth(cluster []rune) int {
	return termkit.ClusterWidth(cluster)
}

func StringWidth(s string) int {
	if s == "" {
		return 0
	}
	return DisplayWidth([]rune(s))
}
