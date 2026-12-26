package zproto

import "fmt"

// zdleTokenKind classifies a single decoded ZDLE token from the wire.
type zdleTokenKind uint8

const (
	zdleTokenData zdleTokenKind = iota
	zdleTokenFrameEnd
	zdleTokenAbort
)

// ZDLENeedsEscape reports whether raw byte b must be ZDLE-escaped given the
// last wire byte sent and whether ESCCTL mode is active.
//
// Matches GNU lrzsz 0.12.20 (src/zm.c:zsendline):
//   - Always escape ZDLE (0x18), DLE (0x10/0x90), XON (0x11/0x91), XOFF (0x13/0x93).
//   - Escape CR (0x0d/0x8d) following '@' (0x40/0xc0) to prevent Telenet "@\r" escape.
//   - In ESCCTL mode, additionally escape all control bytes (b&0x60 == 0) and DEL (0x7f/0xff).
func ZDLENeedsEscape(b, lastSent byte, escapeCtrl bool) bool {
	switch b {
	case ZDLE, DLE, DLE | 0x80, XON, XON | 0x80, XOFF, XOFF | 0x80:
		return true
	case CR, CR | 0x80:
		return escapeCtrl || (lastSent&0x7f) == '@'
	case DEL, DEL | 0x80:
		return escapeCtrl
	default:
		return escapeCtrl && (b&0x60) == 0
	}
}

// appendZDLEByte appends the ZDLE-encoded representation of b to dst and
// updates *lastSent to the final wire byte emitted.
func appendZDLEByte(dst []byte, b byte, lastSent *byte, escapeCtrl bool) []byte {
	prev := byte(0)
	if lastSent != nil {
		prev = *lastSent
	}
	if !ZDLENeedsEscape(b, prev, escapeCtrl) {
		if lastSent != nil {
			*lastSent = b
		}
		return append(dst, b)
	}
	var esc byte
	switch b {
	case DEL:
		esc = ZRUB0
	case DEL | 0x80:
		esc = ZRUB1
	default:
		esc = b ^ 0x40
	}
	if lastSent != nil {
		*lastSent = esc
	}
	return append(dst, ZDLE, esc)
}

// ZDLEEncode encodes src using ZMODEM ZDLE escaping.
// The output is guaranteed never to contain two (or five) consecutive 0x18 bytes.
func ZDLEEncode(src []byte, escapeCtrl bool) []byte {
	out := make([]byte, 0, len(src)+len(src)/16+8)
	var lastSent byte
	for _, b := range src {
		out = appendZDLEByte(out, b, &lastSent, escapeCtrl)
	}
	return out
}

// isIgnoredFlowCtrl reports whether b is a raw XON/XOFF serial flow-control byte
// that GNU lrzsz's zdlread strips from the wire.
func isIgnoredFlowCtrl(b byte) bool {
	switch b {
	case XON, XOFF, XON | 0x80, XOFF | 0x80:
		return true
	default:
		return false
	}
}

// isIgnoredRawCtrl reports whether b should be ignored as a spurious unescaped
// control byte in the current decoding mode.
func isIgnoredRawCtrl(b byte, escapeCtrl bool) bool {
	if isIgnoredFlowCtrl(b) {
		return true
	}
	return escapeCtrl && b != ZDLE && (b&0x60) == 0
}

// isSubpacketEnd reports whether b is one of the four ZMODEM subpacket
// terminator markers (ZCRCE, ZCRCG, ZCRCQ, ZCRCW).
func isSubpacketEnd(b byte) bool {
	switch b {
	case ZCRCE, ZCRCG, ZCRCQ, ZCRCW:
		return true
	default:
		return false
	}
}

// ZDLEDecode decodes a ZDLE-encoded byte slice (data bytes only; frame-end
// markers return ErrProtocol, and 5 consecutive CAN bytes return ErrAborted).
func ZDLEDecode(src []byte, escapeCtrl bool) ([]byte, error) {
	out := make([]byte, 0, len(src))
	i := 0
	for i < len(src) {
		b := src[i]
		i++
		if isIgnoredRawCtrl(b, escapeCtrl) {
			continue
		}
		if b != ZDLE {
			out = append(out, b)
			continue
		}
		canCount := 1
		decoded := false
		for i < len(src) {
			c := src[i]
			i++
			if c == ZDLE {
				canCount++
				if canCount >= AbortCANThreshold {
					return nil, ErrAborted
				}
				continue
			}
			if isIgnoredFlowCtrl(c) {
				continue
			}
			if canCount > 1 {
				return nil, fmt.Errorf("%w: unexpected byte 0x%02x after %d CAN bytes", ErrProtocol, c, canCount)
			}
			val, err := decodeZDLEEscaped(c)
			if err != nil {
				return nil, err
			}
			out = append(out, val)
			decoded = true
			break
		}
		if !decoded {
			return nil, fmt.Errorf("%w: truncated ZDLE escape sequence", ErrProtocol)
		}
	}
	return out, nil
}

// decodeZDLEEscaped decodes the byte immediately following a single ZDLE (0x18)
// into a data byte, rejecting subpacket terminators and invalid escape bytes.
func decodeZDLEEscaped(c byte) (byte, error) {
	switch {
	case c == ZRUB0:
		return DEL, nil
	case c == ZRUB1:
		return DEL | 0x80, nil
	case (c & 0x60) == 0x40:
		return c ^ 0x40, nil
	default:
		return 0, fmt.Errorf("%w: invalid ZDLE escape byte 0x%02x", ErrProtocol, c)
	}
}
