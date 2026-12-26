package zrelay

import (
	"fmt"
	"math"
	"strings"
	"sync"
	"time"

	domzmodem "github.com/wentf9/xops-cli/core/domain/zmodem"
	"github.com/wentf9/xops-cli/core/internal/usecase/zmodem/internal/zproto"
	"github.com/wentf9/xops-cli/core/ports"
)

const (
	defaultProgressInterval = 100 * time.Millisecond
	progressBarWidth        = 20
	progressMaxNameBytes    = 36
)

type progressRenderer struct {
	mu          sync.Mutex
	emit        func([]byte)
	clk         ports.Clock
	dir         domzmodem.Direction
	minInterval time.Duration
	startedAt   time.Time
	lastRender  time.Time
	lastWidth   int
	rendered    bool
}

func newProgressRenderer(emit func([]byte), clk ports.Clock, dir domzmodem.Direction, minInterval time.Duration) *progressRenderer {
	if minInterval <= 0 {
		minInterval = defaultProgressInterval
	}
	now := nowFromClock(clk)
	return &progressRenderer{
		emit:        emit,
		clk:         clk,
		dir:         dir,
		minInterval: minInterval,
		startedAt:   now,
	}
}

func (p *progressRenderer) OnProgress(ev zproto.ProgressEvent) {
	if p == nil || p.emit == nil {
		return
	}
	p.mu.Lock()
	now := nowFromClock(p.clk)
	isComplete := ev.TotalBytes >= 0 && ev.Bytes >= ev.TotalBytes
	if p.rendered && !isComplete && now.Sub(p.lastRender) < p.minInterval {
		p.mu.Unlock()
		return
	}
	p.lastRender = now
	p.rendered = true

	elapsed := max(now.Sub(p.startedAt), 0)
	wireBytes := uint64(max(ev.Bytes-ev.ResumedFrom, 0))
	rate := computeRate(wireBytes, elapsed)
	body := formatProgressLine(p.dir, ev, rate)
	pad := ""
	if p.lastWidth > len(body) {
		pad = strings.Repeat(" ", p.lastWidth-len(body))
	}
	p.lastWidth = len(body)
	line := "\r" + body + pad
	p.mu.Unlock()
	p.emit([]byte(line))
}

func (p *progressRenderer) ClearSeq() string {
	if p == nil {
		return ""
	}
	p.mu.Lock()
	wasRendered := p.rendered
	width := p.lastWidth
	p.rendered = false
	p.lastWidth = 0
	p.mu.Unlock()
	if !wasRendered {
		return ""
	}
	return "\r" + strings.Repeat(" ", width) + "\r"
}

func formatProgressLine(dir domzmodem.Direction, ev zproto.ProgressEvent, rate uint64) string {
	verb := "receiving"
	if dir == domzmodem.DirectionSend {
		verb = "sending"
	}
	name := truncateLabel(domzmodem.DisplaySafeName(ev.FileName), progressMaxNameBytes)
	done := uint64(max(ev.Bytes, 0))
	if ev.TotalBytes > 0 {
		total := uint64(ev.TotalBytes)
		clamped := min(done, total)
		pct := (clamped * 100) / total
		bar := renderBar(clamped, total, progressBarWidth)
		eta := FormatETA(total-clamped, rate)
		return fmt.Sprintf("[zmodem] %s %s  [%s] %3d%%  %s/s  ETA %s",
			verb, name, bar, pct, FormatByteCount(rate), eta)
	}
	return fmt.Sprintf("[zmodem] %s %s  %s  %s/s",
		verb, name, FormatByteCount(done), FormatByteCount(rate))
}

func renderBar(done, total uint64, width int) string {
	if width <= 0 {
		return ""
	}
	filled := 0
	if total > 0 {
		filled = int((done * uint64(width)) / total)
	}
	filled = min(max(filled, 0), width)
	return strings.Repeat("#", filled) + strings.Repeat("-", width-filled)
}

func truncateLabel(s string, maxLen int) string {
	if len(s) <= maxLen || maxLen <= 3 {
		return s
	}
	return s[:maxLen-3] + "..."
}

// FormatByteCount formats a byte count into a compact human-readable string.
func FormatByteCount(n uint64) string {
	const (
		kib = 1024
		mib = 1024 * kib
		gib = 1024 * mib
	)
	switch {
	case n >= gib:
		return fmt.Sprintf("%.1f GiB", float64(n)/float64(gib))
	case n >= mib:
		return fmt.Sprintf("%.1f MiB", float64(n)/float64(mib))
	case n >= kib:
		return fmt.Sprintf("%.1f KiB", float64(n)/float64(kib))
	default:
		return fmt.Sprintf("%d B", n)
	}
}

// FormatETA formats remaining transfer time from remaining bytes and throughput.
func FormatETA(remainingBytes, rateBytesPerSec uint64) string {
	if remainingBytes == 0 {
		return "0s"
	}
	if rateBytesPerSec == 0 {
		return "--"
	}
	secs := (remainingBytes + rateBytesPerSec - 1) / rateBytesPerSec
	if secs >= 3600 {
		return fmt.Sprintf("%dh%02dm", secs/3600, (secs%3600)/60)
	}
	if secs >= 60 {
		return fmt.Sprintf("%dm%02ds", secs/60, secs%60)
	}
	return fmt.Sprintf("%ds", secs)
}

func formatTransferSummary(dir domzmodem.Direction, records []AuditFileRecord, runErr error) string {
	verb := "download"
	if dir == domzmodem.DirectionSend {
		verb = "upload"
	}
	var succeeded, skipped int
	var totalBytes uint64
	for _, rec := range records {
		totalBytes += rec.BytesTransferred
		switch rec.Status {
		case "completed", "resumed":
			succeeded++
		case "skipped":
			skipped++
		}
	}
	if runErr != nil {
		if isAbortLike(runErr) {
			return fmt.Sprintf("\r\n[zmodem] %s canceled (%d file(s), %s)\r\n", verb, succeeded, FormatByteCount(totalBytes))
		}
		return fmt.Sprintf("\r\n[zmodem] %s failed: %s\r\n", verb, domzmodem.DisplaySafeName(runErr.Error()))
	}
	if skipped > 0 {
		return fmt.Sprintf("\r\n[zmodem] %s complete: %d file(s), %d skipped (%s)\r\n",
			verb, succeeded, skipped, FormatByteCount(totalBytes))
	}
	return fmt.Sprintf("\r\n[zmodem] %s complete: %d file(s) (%s)\r\n",
		verb, succeeded, FormatByteCount(totalBytes))
}

func computeRate(bytesDone uint64, elapsed time.Duration) uint64 {
	if elapsed <= 0 || bytesDone == 0 {
		return 0
	}
	rateF := float64(bytesDone) / elapsed.Seconds()
	if rateF >= float64(math.MaxUint64) || math.IsInf(rateF, 0) || math.IsNaN(rateF) {
		return math.MaxUint64
	}
	return uint64(rateF)
}

func nowFromClock(clk ports.Clock) time.Time {
	if clk != nil {
		return clk.Now().UTC().Round(0)
	}
	return time.Now().UTC().Round(0)
}
