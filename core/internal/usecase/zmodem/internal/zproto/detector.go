package zproto

import (
	"bytes"
	"encoding/binary"
	"time"

	"github.com/wentf9/xops-cli/core/ports"
)

// TriggerKind indicates whether Detector observed a verified ZMODEM session trigger.
type TriggerKind uint8

const (
	// TriggerNone indicates no verified ZMODEM trigger header completed in this feed.
	TriggerNone TriggerKind = iota
	// TriggerDownload indicates a CRC-16 verified ZRQINIT header (remote sz -> local receive).
	TriggerDownload
	// TriggerUpload indicates a CRC-16 verified ZRINIT header (remote rz -> local send).
	TriggerUpload
)

// Detection is the result of feeding a chunk into Detector.
type Detection struct {
	Passthrough []byte      // Bytes safe to forward immediately to the terminal
	Trigger     TriggerKind // Non-zero only after a CRC-16 verified ZRQINIT or ZRINIT ZHEX header
	Header      Header      // Verified trigger header when Trigger != TriggerNone
	Remainder   []byte      // Unconsumed bytes following the trigger header (for protocol engine)
}

// DetectorOptions configures a zero-latency interactive ZMODEM stream Detector.
type DetectorOptions struct {
	Clock        ports.Clock   // Optional; defaults to real-time timer clock
	SniffTimeout time.Duration // Max time to hold a partial "*\x18..." sniff before flushing; default 500ms
}

// Detector scans interactive terminal output with zero latency on normal text
// (including '*' and '**'), activating a bounded <=24B sniff only upon seeing
// "*\x18" and firing only after full ZHEX CRC-16 verification.
type Detector struct {
	clk          ports.Clock
	sniffTimeout time.Duration

	sniffing   bool
	sniffStart time.Time
	sniffBuf   [DetectorMaxSniffBytes]byte
	sniffLen   int
	hexOffset  int
	prevWasPad bool
}

// NewDetector constructs a Detector with bounded sniff timeout and injectable clock.
func NewDetector(opts DetectorOptions) *Detector {
	timeout := opts.SniffTimeout
	if timeout <= 0 {
		timeout = DefaultSniffTimeout
	}
	return &Detector{
		clk:          resolveClock(opts.Clock),
		sniffTimeout: timeout,
	}
}

// Sniffing reports whether Detector currently holds buffered sniff bytes.
func (d *Detector) Sniffing() bool { return d.sniffing }

// SniffDeadline returns the expiration time of the active sniff, if any.
func (d *Detector) SniffDeadline() (time.Time, bool) {
	if !d.sniffing || d.sniffTimeout <= 0 {
		return time.Time{}, false
	}
	return d.sniffStart.Add(d.sniffTimeout), true
}

// FlushExpired flushes buffered sniff bytes if the sniff timeout has elapsed.
func (d *Detector) FlushExpired() []byte {
	if !d.sniffing || d.sniffTimeout <= 0 {
		return nil
	}
	if d.clk.Since(d.sniffStart) < d.sniffTimeout {
		return nil
	}
	return d.Flush()
}

// Flush unconditionally flushes any buffered sniff bytes and resets the sniff state.
func (d *Detector) Flush() []byte {
	if !d.sniffing || d.sniffLen == 0 {
		d.sniffing = false
		d.sniffLen = 0
		d.hexOffset = 0
		return nil
	}
	out := bytes.Clone(d.sniffBuf[:d.sniffLen])
	d.prevWasPad = out[len(out)-1] == ZPAD
	d.sniffing = false
	d.sniffLen = 0
	d.hexOffset = 0
	return out
}

// Reset clears all buffered sniff and pad-tracking state.
func (d *Detector) Reset() {
	d.sniffing = false
	d.sniffLen = 0
	d.hexOffset = 0
	d.prevWasPad = false
}

// Feed processes the next chunk from the remote stream. Normal printable output
// (including trailing '*' or '**') is returned immediately in Detection.Passthrough.
func (d *Detector) Feed(chunk []byte) Detection {
	var passthrough []byte
	if expired := d.FlushExpired(); len(expired) > 0 {
		passthrough = append(passthrough, expired...)
	}
	if len(chunk) == 0 {
		return Detection{Passthrough: passthrough}
	}

	for i := 0; i < len(chunk); {
		if !d.sniffing {
			var done bool
			i, passthrough, done = d.scanIdle(chunk, i, passthrough)
			if done {
				return Detection{Passthrough: passthrough}
			}
			continue
		}
		var det Detection
		var triggered bool
		i, passthrough, det, triggered = d.stepSniff(chunk, i, passthrough)
		if triggered {
			return det
		}
	}
	return Detection{Passthrough: passthrough}
}

func (d *Detector) scanIdle(chunk []byte, i int, passthrough []byte) (int, []byte, bool) {
	idx := bytes.IndexByte(chunk[i:], ZDLE)
	if idx < 0 {
		passthrough = append(passthrough, chunk[i:]...)
		d.prevWasPad = chunk[len(chunk)-1] == ZPAD
		return len(chunk), passthrough, true
	}
	pos := i + idx
	precededByPad := (pos > i && chunk[pos-1] == ZPAD) || (pos == i && d.prevWasPad)
	if !precededByPad {
		passthrough = append(passthrough, chunk[i:pos+1]...)
		d.prevWasPad = false
		return pos + 1, passthrough, false
	}
	holdStart := findHoldPrefixStart(chunk, i, pos)
	if holdStart > i {
		passthrough = append(passthrough, chunk[i:holdStart]...)
	}
	d.startSniff(chunk[holdStart:pos+1], pos-holdStart)
	return pos + 1, passthrough, false
}

func (d *Detector) stepSniff(chunk []byte, i int, passthrough []byte) (int, []byte, Detection, bool) {
	b := chunk[i]
	framePos := d.sniffLen - d.hexOffset
	if (framePos == 1 && b != ZHEX) || (framePos > 1 && !isHexDigit(b)) {
		return i, d.abortSniff(passthrough), Detection{}, false
	}
	d.sniffBuf[d.sniffLen] = b
	d.sniffLen++
	i++
	if d.sniffLen-d.hexOffset < 16 {
		return i, passthrough, Detection{}, false
	}
	hdr, kind, ok := verifySniffedHexHeader(d.sniffBuf[d.hexOffset+2 : d.sniffLen])
	if !ok {
		return i, d.abortSniff(passthrough), Detection{}, false
	}
	d.Reset()
	var rem []byte
	if i < len(chunk) {
		rem = bytes.Clone(chunk[i:])
	}
	return i, nil, Detection{
		Passthrough: passthrough,
		Trigger:     kind,
		Header:      hdr,
		Remainder:   rem,
	}, true
}

// findHoldPrefixStart locates adjacent leading ZPAD ('*', up to 2) and optional
// immediately preceding "rz\r" within chunk[chunkStart:zdlePos] so valid trigger
// prefixes are cleanly suppressed without delaying normal text.
func findHoldPrefixStart(chunk []byte, chunkStart, zdlePos int) int {
	start := zdlePos
	pads := 0
	for start > chunkStart && pads < 2 && chunk[start-1] == ZPAD {
		start--
		pads++
	}
	if start-chunkStart >= 3 &&
		chunk[start-3] == 'r' &&
		chunk[start-2] == 'z' &&
		chunk[start-1] == CR {
		start -= 3
	}
	return start
}

func (d *Detector) startSniff(prefix []byte, hexOffset int) {
	// Prefix is bounded to at most 3 ("rz\r") + 2 ("**") + 1 (ZDLE) = 6 bytes.
	// Total sniff buffer size is at most 6 + 1 ('B') + 14 (hex) = 21 <= 24 bytes.
	d.sniffing = true
	d.sniffStart = d.clk.Now()
	copy(d.sniffBuf[:], prefix)
	d.sniffLen = len(prefix)
	d.hexOffset = hexOffset
	d.prevWasPad = false
}

func (d *Detector) abortSniff(passthrough []byte) []byte {
	passthrough = append(passthrough, d.sniffBuf[:d.sniffLen]...)
	// sniffBuf always ends with ZDLE, 'B', or a hex digit — never ZPAD.
	d.prevWasPad = false
	d.sniffing = false
	d.sniffLen = 0
	d.hexOffset = 0
	return passthrough
}

func verifySniffedHexHeader(hex14 []byte) (Header, TriggerKind, bool) {
	if len(hex14) != 14 {
		return Header{}, TriggerNone, false
	}
	var raw [7]byte
	for i := range 7 {
		b, ok := decodeHexPair(hex14[2*i], hex14[2*i+1])
		if !ok {
			return Header{}, TriggerNone, false
		}
		raw[i] = b
	}
	if CRC16(raw[:5]) != binary.BigEndian.Uint16(raw[5:7]) {
		return Header{}, TriggerNone, false
	}
	hdr := Header{
		Encoding: ZHEX,
		Type:     FrameType(raw[0]),
		Data:     [4]byte{raw[1], raw[2], raw[3], raw[4]},
	}
	switch hdr.Type {
	case ZRQINIT:
		return hdr, TriggerDownload, true
	case ZRINIT:
		return hdr, TriggerUpload, true
	default:
		return Header{}, TriggerNone, false
	}
}
