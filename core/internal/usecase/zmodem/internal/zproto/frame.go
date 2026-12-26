package zproto

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"io"
	"math"
	"strconv"
	"strings"
)

// Header represents a decoded or outgoing 5-byte ZMODEM frame header.
type Header struct {
	Encoding byte      // ZBIN, ZHEX, or ZBIN32
	Type     FrameType // ZRQINIT..ZSTDERR
	Data     [4]byte   // ZP0..ZP3 (little-endian position) or ZF3,ZF2,ZF1,ZF0 (flags)
}

// PositionHeader builds a header carrying a 32-bit little-endian position/value.
func PositionHeader(encoding byte, typ FrameType, pos uint32) Header {
	h := Header{Encoding: encoding, Type: typ}
	binary.LittleEndian.PutUint32(h.Data[:], pos)
	return h
}

// FlagHeader builds a header carrying flags ZF0..ZF3 (placed at Data[3..0]).
func FlagHeader(encoding byte, typ FrameType, zf0, zf1, zf2, zf3 byte) Header {
	return Header{
		Encoding: encoding,
		Type:     typ,
		Data:     [4]byte{zf3, zf2, zf1, zf0},
	}
}

// ZRInitHeader builds a standard ZHEX ZRINIT header advertising bufSize and flags.
func ZRInitHeader(bufSize uint16, zf0, zf1 byte) Header {
	var data [4]byte
	binary.LittleEndian.PutUint16(data[0:2], bufSize)
	data[ZF1] = zf1
	data[ZF0] = zf0
	return Header{Encoding: ZHEX, Type: ZRINIT, Data: data}
}

// Position returns the 32-bit little-endian value encoded in ZP0..ZP3.
func (h Header) Position() uint32 { return binary.LittleEndian.Uint32(h.Data[:]) }

// BufSize returns the 16-bit little-endian buffer size advertised in ZRINIT ZP0..ZP1.
func (h Header) BufSize() uint16 { return binary.LittleEndian.Uint16(h.Data[0:2]) }

// ZF0 returns the primary flags byte (Data[3]).
func (h Header) ZF0() byte { return h.Data[ZF0] }

// ZF1 returns the secondary flags byte (Data[2]).
func (h Header) ZF1() byte { return h.Data[ZF1] }

// ZF2 returns the transport flags byte (Data[1]).
func (h Header) ZF2() byte { return h.Data[ZF2] }

// ZF3 returns the extended flags byte (Data[0]).
func (h Header) ZF3() byte { return h.Data[ZF3] }

// RawBytes returns the 5-byte unencoded header body [Type, Data[0..3]].
func (h Header) RawBytes() [5]byte {
	return [5]byte{byte(h.Type), h.Data[0], h.Data[1], h.Data[2], h.Data[3]}
}

// EncodeHeader serializes h into its ZMODEM wire representation (ZHEX, ZBIN, or ZBIN32).
func EncodeHeader(h Header, escapeCtrl bool) ([]byte, error) {
	raw := h.RawBytes()
	switch h.Encoding {
	case ZHEX:
		return encodeHexHeader(h.Type, raw), nil
	case ZBIN:
		return encodeBinHeader(raw, escapeCtrl), nil
	case ZBIN32:
		return encodeBin32Header(raw, escapeCtrl), nil
	default:
		return nil, fmt.Errorf("%w: unsupported header encoding 0x%02x", ErrProtocol, h.Encoding)
	}
}

func encodeHexHeader(typ FrameType, raw [5]byte) []byte {
	const hexDigits = "0123456789abcdef"
	crc := CRC16(raw[:])
	// ZPAD ZPAD ZDLE ZHEX + 10 hex + 4 hex + CR LF [+ XON]
	out := make([]byte, 0, 21)
	out = append(out, ZPAD, ZPAD, ZDLE, ZHEX)
	for _, b := range raw {
		out = append(out, hexDigits[b>>4], hexDigits[b&0x0f])
	}
	hi, lo := byte(crc>>8), byte(crc)
	out = append(out, hexDigits[hi>>4], hexDigits[hi&0x0f], hexDigits[lo>>4], hexDigits[lo&0x0f])
	out = append(out, CR, LF)
	if typ != ZFIN && typ != ZACK {
		out = append(out, XON)
	}
	return out
}

func encodeBinHeader(raw [5]byte, escapeCtrl bool) []byte {
	crc := CRC16(raw[:])
	out := make([]byte, 0, 18)
	out = append(out, ZPAD, ZDLE, ZBIN)
	var last byte
	for _, b := range raw {
		out = appendZDLEByte(out, b, &last, escapeCtrl)
	}
	out = appendZDLEByte(out, byte(crc>>8), &last, escapeCtrl)
	out = appendZDLEByte(out, byte(crc), &last, escapeCtrl)
	return out
}

func encodeBin32Header(raw [5]byte, escapeCtrl bool) []byte {
	crc := CRC32(raw[:])
	out := make([]byte, 0, 22)
	out = append(out, ZPAD, ZDLE, ZBIN32)
	var last byte
	for _, b := range raw {
		out = appendZDLEByte(out, b, &last, escapeCtrl)
	}
	for shift := range 4 {
		out = appendZDLEByte(out, byte(crc>>(uint(shift)*8)), &last, escapeCtrl)
	}
	return out
}

// EncodeSubpacket serializes data followed by ZDLE+frameEnd and CRC-16 (BE) or CRC-32 (LE).
func EncodeSubpacket(data []byte, frameEnd byte, useCRC32, escapeCtrl bool) ([]byte, error) {
	if !isSubpacketEnd(frameEnd) {
		return nil, fmt.Errorf("%w: invalid subpacket frame end 0x%02x", ErrProtocol, frameEnd)
	}
	if len(data) > MaxSubpacketBytes {
		return nil, fmt.Errorf("%w: subpacket length %d exceeds max %d", ErrLimitExceeded, len(data), MaxSubpacketBytes)
	}
	out := make([]byte, 0, len(data)+len(data)/16+16)
	var last byte
	for _, b := range data {
		out = appendZDLEByte(out, b, &last, escapeCtrl)
	}
	out = append(out, ZDLE, frameEnd)
	last = frameEnd
	if useCRC32 {
		h := crc32.NewIEEE()
		_, _ = h.Write(data)
		_, _ = h.Write([]byte{frameEnd})
		sum := h.Sum32()
		for shift := range 4 {
			out = appendZDLEByte(out, byte(sum>>(uint(shift)*8)), &last, escapeCtrl)
		}
		return out, nil
	}
	sum := UpdateCRC16Byte(CRC16(data), frameEnd)
	out = appendZDLEByte(out, byte(sum>>8), &last, escapeCtrl)
	out = appendZDLEByte(out, byte(sum), &last, escapeCtrl)
	return out, nil
}

// CancelSequence returns the standard GNU lrzsz cancel bytes (8xCAN + 10xBS + NUL).
func CancelSequence() []byte {
	out := make([]byte, CancelCANCount+CancelBSCount+1)
	for i := range CancelCANCount {
		out[i] = CAN
	}
	for i := range CancelBSCount {
		out[CancelCANCount+i] = BS
	}
	return out
}

// SendCancel writes the standard ZMODEM cancel sequence (8xCAN + 10xBS + NUL) to w.
func SendCancel(w io.Writer) error {
	if w == nil {
		return ErrInvalidConfig
	}
	return writeAllBytes(w, CancelSequence())
}

// FileMeta holds the parsed or outgoing metadata carried in a ZFILE subpacket.
type FileMeta struct {
	Name           string // raw wire filename (non-empty)
	Size           int64  // file size in bytes when HasSize is true
	HasSize        bool
	ModTime        int64  // Unix modification timestamp in seconds (0 if unknown)
	Mode           uint32 // Unix mode bits (0 if unknown)
	Serial         uint32 // serial number (usually 0)
	FilesRemaining uint32 // remaining files in batch including this file
	BytesRemaining uint64 // remaining bytes in batch including this file
}

// EncodeZFilePayload formats meta into a NUL-terminated ZFILE data subpacket.
func EncodeZFilePayload(meta FileMeta) ([]byte, error) {
	if meta.Name == "" {
		return nil, fmt.Errorf("%w: ZFILE name is empty", ErrProtocol)
	}
	if strings.IndexByte(meta.Name, 0) >= 0 {
		return nil, fmt.Errorf("%w: ZFILE name contains NUL", ErrProtocol)
	}
	if meta.HasSize && meta.Size < 0 {
		return nil, fmt.Errorf("%w: ZFILE size is negative", ErrProtocol)
	}
	var buf bytes.Buffer
	buf.WriteString(meta.Name)
	buf.WriteByte(0)
	if meta.HasSize {
		mode := meta.Mode
		if mode == 0 {
			mode = 0o100644
		}
		mtime := max(meta.ModTime, 0)
		fmt.Fprintf(&buf, "%d %o %o %o %d %d",
			meta.Size, mtime, mode, meta.Serial, meta.FilesRemaining, meta.BytesRemaining)
	}
	buf.WriteByte(0)
	if buf.Len() > MaxZFilePayloadBytes {
		return nil, fmt.Errorf("%w: ZFILE payload length %d exceeds max %d", ErrLimitExceeded, buf.Len(), MaxZFilePayloadBytes)
	}
	return buf.Bytes(), nil
}

// ParseZFilePayload strictly parses a ZFILE metadata subpacket:
// `<name>\0[<size_dec> [<mtime_oct> [<mode_oct> [<serial_oct> [<rem_files_dec> [<rem_bytes_dec>]]]]]]\0`.
func ParseZFilePayload(payload []byte) (FileMeta, error) {
	if len(payload) == 0 {
		return FileMeta{}, fmt.Errorf("%w: empty ZFILE payload", ErrProtocol)
	}
	if len(payload) > MaxZFilePayloadBytes {
		return FileMeta{}, fmt.Errorf("%w: ZFILE payload exceeds max %d", ErrLimitExceeded, MaxZFilePayloadBytes)
	}
	nulIdx := bytes.IndexByte(payload, 0)
	if nulIdx <= 0 {
		return FileMeta{}, fmt.Errorf("%w: missing or empty ZFILE filename", ErrProtocol)
	}
	meta := FileMeta{Name: string(payload[:nulIdx])}
	rest := payload[nulIdx+1:]
	if endNul := bytes.IndexByte(rest, 0); endNul >= 0 {
		rest = rest[:endNul]
	}
	fields := strings.Fields(string(rest))
	if len(fields) == 0 {
		return meta, nil
	}
	sizeVal, err := strconv.ParseInt(fields[0], 10, 64)
	if err != nil || sizeVal < 0 {
		return FileMeta{}, fmt.Errorf("%w: invalid ZFILE size %q", ErrProtocol, fields[0])
	}
	meta.Size = sizeVal
	meta.HasSize = true
	if len(fields) >= 2 {
		if mtime, err := strconv.ParseInt(fields[1], 8, 64); err == nil && mtime >= 0 {
			meta.ModTime = mtime
		}
	}
	if len(fields) >= 3 {
		if mode, err := strconv.ParseUint(fields[2], 8, 32); err == nil {
			meta.Mode = uint32(mode)
		}
	}
	if len(fields) >= 4 {
		if serial, err := strconv.ParseUint(fields[3], 8, 32); err == nil {
			meta.Serial = uint32(serial)
		}
	}
	if len(fields) >= 5 {
		if rf, err := strconv.ParseUint(fields[4], 10, 32); err == nil {
			meta.FilesRemaining = uint32(rf)
		}
	}
	if len(fields) >= 6 {
		if rb, err := strconv.ParseUint(fields[5], 10, 64); err == nil {
			meta.BytesRemaining = rb
		}
	}
	return meta, nil
}

// ValidateOffset32 checks that offset fits in the unsigned 32-bit ZMODEM header
// position field [0, math.MaxUint32] without wraparound.
func ValidateOffset32(offset int64) (uint32, error) {
	if offset < 0 {
		return 0, fmt.Errorf("%w: negative offset %d", ErrProtocol, offset)
	}
	if offset > math.MaxUint32 {
		return 0, fmt.Errorf("%w: offset %d exceeds 32-bit limit", ErrResumeOffsetOverflow, offset)
	}
	return uint32(offset), nil
}

// VerifyEOFOffset validates a ZEOF 32-bit header position against the 64-bit
// received byte count without allowing silent 4 GiB+ uint32 wraparound.
func VerifyEOFOffset(received int64, meta FileMeta, eofPos uint32) error {
	if received < 0 {
		return fmt.Errorf("%w: negative received length %d", ErrProtocol, received)
	}
	if meta.HasSize && received != meta.Size {
		return fmt.Errorf("%w: EOF length mismatch: got %d, expected %d", ErrProtocol, received, meta.Size)
	}
	if received <= math.MaxUint32 {
		if uint32(received) != eofPos {
			return fmt.Errorf("%w: ZEOF offset mismatch: got %d, expected %d", ErrProtocol, eofPos, received)
		}
		return nil
	}
	if !meta.HasSize {
		return fmt.Errorf("%w: cannot verify >4GiB ZEOF without declared ZFILE size", ErrResumeOffsetOverflow)
	}
	if uint32(received) != eofPos {
		return fmt.Errorf("%w: ZEOF low-32 offset mismatch: got %d, expected %d", ErrProtocol, eofPos, uint32(received))
	}
	return nil
}

func decodeHexNibble(b byte) (byte, bool) {
	switch {
	case b >= '0' && b <= '9':
		return b - '0', true
	case b >= 'a' && b <= 'f':
		return b - 'a' + 10, true
	case b >= 'A' && b <= 'F':
		return b - 'A' + 10, true
	default:
		return 0, false
	}
}

func decodeHexPair(hi, lo byte) (byte, bool) {
	h, ok1 := decodeHexNibble(hi)
	l, ok2 := decodeHexNibble(lo)
	if !ok1 || !ok2 {
		return 0, false
	}
	return (h << 4) | l, true
}

func isHexDigit(b byte) bool {
	_, ok := decodeHexNibble(b)
	return ok
}
