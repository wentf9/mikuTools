package zproto

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"net"
	"time"

	"github.com/wentf9/xops-cli/core/conc"
	"github.com/wentf9/xops-cli/core/ports"
)

// --- Named I/O interfaces (no anonymous interface assertions per xopsvet) ---

type readDeadliner interface {
	SetReadDeadline(t time.Time) error
}

// --- Default real-time ports.Clock implementation (zero time.Sleep) ---

type stdTimer struct{ t *time.Timer }

func (s *stdTimer) C() <-chan time.Time        { return s.t.C }
func (s *stdTimer) Stop() bool                 { return s.t.Stop() }
func (s *stdTimer) Reset(d time.Duration) bool { return s.t.Reset(d) }

type stdClock struct{}

func (stdClock) Now() time.Time                  { return time.Now() }
func (stdClock) Since(t time.Time) time.Duration { return time.Since(t) }
func (stdClock) NewTimer(d time.Duration) ports.Timer {
	return &stdTimer{t: time.NewTimer(d)}
}
func (stdClock) Sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func resolveClock(clk ports.Clock) ports.Clock {
	if clk != nil {
		return clk
	}
	return stdClock{}
}

// --- Buffered, timeout-aware wire stream ---

type wireStream struct {
	r          io.Reader
	w          io.Writer
	clk        ports.Clock
	escapeCtrl bool

	rbuf [4096]byte
	rPos int
	rEnd int
}

func newWireStream(r io.Reader, w io.Writer, clk ports.Clock, escapeCtrl bool) *wireStream {
	return &wireStream{
		r:          r,
		w:          w,
		clk:        resolveClock(clk),
		escapeCtrl: escapeCtrl,
	}
}

func (s *wireStream) writeAll(ctx context.Context, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return writeAllBytes(s.w, data)
}

func writeAllBytes(w io.Writer, data []byte) error {
	for len(data) > 0 {
		n, err := w.Write(data)
		if err != nil {
			return err
		}
		if n <= 0 {
			return io.ErrShortWrite
		}
		data = data[n:]
	}
	return nil
}

func (s *wireStream) writeHeader(ctx context.Context, h Header) error {
	wire, err := EncodeHeader(h, s.escapeCtrl)
	if err != nil {
		return err
	}
	return s.writeAll(ctx, wire)
}

func (s *wireStream) writeSubpacket(ctx context.Context, data []byte, frameEnd byte, useCRC32 bool) error {
	wire, err := EncodeSubpacket(data, frameEnd, useCRC32, s.escapeCtrl)
	if err != nil {
		return err
	}
	return s.writeAll(ctx, wire)
}

func (s *wireStream) unreadByte(b byte) {
	if s.rPos > 0 {
		s.rPos--
		s.rbuf[s.rPos] = b
		return
	}
	if s.rEnd < len(s.rbuf) {
		copy(s.rbuf[1:s.rEnd+1], s.rbuf[:s.rEnd])
		s.rbuf[0] = b
		s.rEnd++
	}
}

func (s *wireStream) takeUnconsumed() []byte {
	if s.rPos >= s.rEnd {
		return nil
	}
	out := bytes.Clone(s.rbuf[s.rPos:s.rEnd])
	s.rPos = 0
	s.rEnd = 0
	return out
}

func (s *wireStream) readByteDeadline(ctx context.Context, hasDeadline bool, deadline time.Time) (byte, error) {
	if s.rPos < s.rEnd {
		b := s.rbuf[s.rPos]
		s.rPos++
		return b, nil
	}
	for range 100 {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		var rem time.Duration
		if hasDeadline {
			rem = deadline.Sub(s.clk.Now())
			if rem <= 0 {
				return 0, ErrTimeout
			}
		}
		n, err := s.fillBuf(ctx, hasDeadline, rem)
		if n > 0 {
			s.rPos = 1
			s.rEnd = n
			return s.rbuf[0], nil
		}
		if err != nil {
			return 0, err
		}
	}
	return 0, io.ErrNoProgress
}

func (s *wireStream) fillBuf(ctx context.Context, hasTimeout bool, timeout time.Duration) (int, error) {
	if cr, ok := s.r.(ports.ContextReader); ok {
		return s.fillBufContext(ctx, cr, hasTimeout, timeout)
	}
	if dl, ok := s.r.(readDeadliner); ok && hasTimeout {
		_ = dl.SetReadDeadline(s.clk.Now().Add(timeout))
		defer func() { _ = dl.SetReadDeadline(time.Time{}) }()
		n, err := s.r.Read(s.rbuf[:])
		if n == 0 && isNetTimeoutErr(err) {
			return 0, ErrTimeout
		}
		return n, err
	}
	return s.r.Read(s.rbuf[:])
}

func (s *wireStream) fillBufContext(ctx context.Context, cr ports.ContextReader, hasTimeout bool, timeout time.Duration) (int, error) {
	if !hasTimeout {
		return cr.ReadContext(ctx, s.rbuf[:])
	}
	readCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var (
		n   int
		err error
	)
	scopeErr := conc.RunScoped(ctx, func(scopeCtx context.Context, nursery *conc.Nursery) error {
		timer := s.clk.NewTimer(timeout)
		if gErr := nursery.Go(func(tCtx context.Context) error {
			defer timer.Stop()
			select {
			case <-timer.C():
				cancel(ErrTimeout)
			case <-tCtx.Done():
			}
			return nil
		}); gErr != nil {
			timer.Stop()
			return gErr
		}
		n, err = cr.ReadContext(readCtx, s.rbuf[:])
		return nil
	})
	if n == 0 && errors.Is(context.Cause(readCtx), ErrTimeout) && ctx.Err() == nil {
		return 0, ErrTimeout
	}
	if n == 0 && err == nil && scopeErr != nil {
		return 0, scopeErr
	}
	return n, err
}

func isNetTimeoutErr(err error) bool {
	if err == nil {
		return false
	}
	if ne, ok := errors.AsType[net.Error](err); ok {
		return ne.Timeout()
	}
	return false
}

// readZDLEToken reads one ZDLE-decoded token (data byte, subpacket terminator,
// or 5xCAN abort) before deadline.
func (s *wireStream) readZDLEToken(ctx context.Context, hasDeadline bool, deadline time.Time) (zdleTokenKind, byte, error) {
	for {
		b, err := s.readByteDeadline(ctx, hasDeadline, deadline)
		if err != nil {
			return 0, 0, err
		}
		if isIgnoredRawCtrl(b, s.escapeCtrl) {
			continue
		}
		if b != ZDLE {
			return zdleTokenData, b, nil
		}
		return s.readAfterZDLE(ctx, hasDeadline, deadline)
	}
}

func (s *wireStream) readAfterZDLE(ctx context.Context, hasDeadline bool, deadline time.Time) (zdleTokenKind, byte, error) {
	canCount := 1
	for {
		c, err := s.readByteDeadline(ctx, hasDeadline, deadline)
		if err != nil {
			return 0, 0, err
		}
		if c == ZDLE {
			canCount++
			if canCount >= AbortCANThreshold {
				return zdleTokenAbort, 0, ErrAborted
			}
			continue
		}
		if isIgnoredFlowCtrl(c) {
			continue
		}
		if canCount > 1 {
			return 0, 0, fmt.Errorf("%w: unexpected byte 0x%02x after %d CAN bytes", ErrProtocol, c, canCount)
		}
		if isSubpacketEnd(c) {
			return zdleTokenFrameEnd, c, nil
		}
		val, err := decodeZDLEEscaped(c)
		if err != nil {
			return 0, 0, err
		}
		return zdleTokenData, val, nil
	}
}

func (s *wireStream) readZDLEDataByte(ctx context.Context, hasDeadline bool, deadline time.Time) (byte, error) {
	kind, val, err := s.readZDLEToken(ctx, hasDeadline, deadline)
	if err != nil {
		return 0, err
	}
	if kind != zdleTokenData {
		return 0, fmt.Errorf("%w: expected ZDLE data byte, got frame end 0x%02x", ErrProtocol, val)
	}
	return val, nil
}

// readHeader scans for and decodes the next ZMODEM frame header (ZHEX/ZBIN/ZBIN32).
func (s *wireStream) readHeader(ctx context.Context, timeout time.Duration) (Header, error) {
	return s.readHeaderWithLimit(ctx, timeout, MaxHeaderGarbageBytes)
}

func (s *wireStream) readHeaderWithLimit(ctx context.Context, timeout time.Duration, maxGarbage int) (Header, error) {
	if maxGarbage <= 0 {
		maxGarbage = MaxHeaderGarbageBytes
	}
	hasDeadline, deadline := s.makeDeadline(timeout)
	garbage, canCount := 0, 0
	sawPad := false
	for {
		b, err := s.readByteDeadline(ctx, hasDeadline, deadline)
		if err != nil {
			return Header{}, err
		}
		if b != ZDLE {
			canCount = 0
			sawPad = b == ZPAD
		} else {
			hdr, matched, err := s.handleHeaderScanZDLE(ctx, hasDeadline, deadline, sawPad, &canCount)
			if err != nil || matched {
				return hdr, err
			}
			sawPad = false
		}
		garbage++
		if garbage > maxGarbage {
			return Header{}, fmt.Errorf("%w: exceeded max header garbage scan (%d bytes)", ErrProtocol, maxGarbage)
		}
	}
}

func (s *wireStream) makeDeadline(timeout time.Duration) (bool, time.Time) {
	if timeout <= 0 {
		return false, time.Time{}
	}
	return true, s.clk.Now().Add(timeout)
}

func (s *wireStream) handleHeaderScanZDLE(ctx context.Context, hasDeadline bool, deadline time.Time, sawPad bool, canCount *int) (Header, bool, error) {
	*canCount++
	if *canCount >= AbortCANThreshold {
		return Header{}, false, ErrAborted
	}
	if !sawPad {
		return Header{}, false, nil
	}
	return s.readHeaderAfterZDLE(ctx, hasDeadline, deadline, canCount)
}

func (s *wireStream) readHeaderAfterZDLE(ctx context.Context, hasDeadline bool, deadline time.Time, canCount *int) (Header, bool, error) {
	for {
		enc, err := s.readByteDeadline(ctx, hasDeadline, deadline)
		if err != nil {
			return Header{}, false, err
		}
		if enc == ZDLE {
			*canCount++
			if *canCount >= AbortCANThreshold {
				return Header{}, false, ErrAborted
			}
			continue
		}
		if isIgnoredFlowCtrl(enc) {
			continue
		}
		multiCAN := *canCount > 1
		*canCount = 0
		if multiCAN {
			if enc == ZPAD {
				s.unreadByte(enc)
			}
			return Header{}, false, nil
		}
		switch enc {
		case ZHEX:
			h, err := s.readHexHeaderBody(ctx, hasDeadline, deadline)
			return h, err == nil, err
		case ZBIN:
			h, err := s.readBinHeaderBody(ctx, hasDeadline, deadline)
			return h, err == nil, err
		case ZBIN32:
			h, err := s.readBin32HeaderBody(ctx, hasDeadline, deadline)
			return h, err == nil, err
		default:
			if enc == ZPAD {
				s.unreadByte(enc)
			}
			// Not a valid header encoding (e.g. '*' followed by ZDLE-escaped data);
			// resume scanning without failing.
			return Header{}, false, nil
		}
	}
}

func (s *wireStream) readHexHeaderBody(ctx context.Context, hasDeadline bool, deadline time.Time) (Header, error) {
	var raw [7]byte
	for i := range 7 {
		hi, err := s.readByteDeadline(ctx, hasDeadline, deadline)
		if err != nil {
			return Header{}, err
		}
		lo, err := s.readByteDeadline(ctx, hasDeadline, deadline)
		if err != nil {
			return Header{}, err
		}
		b, ok := decodeHexPair(hi&0x7f, lo&0x7f)
		if !ok {
			return Header{}, fmt.Errorf("%w: invalid hex byte in ZHEX header", ErrChecksum)
		}
		raw[i] = b
	}
	wantCRC := CRC16(raw[:5])
	gotCRC := binary.BigEndian.Uint16(raw[5:7])
	if wantCRC != gotCRC {
		return Header{}, fmt.Errorf("%w: ZHEX CRC-16 got 0x%04x, want 0x%04x", ErrChecksum, gotCRC, wantCRC)
	}
	hdr := Header{
		Encoding: ZHEX,
		Type:     FrameType(raw[0]),
		Data:     [4]byte{raw[1], raw[2], raw[3], raw[4]},
	}
	s.consumeOptionalHexEOL(ctx, hdr.Type, hasDeadline, deadline)
	return hdr, nil
}

func frameHasDataSubpacket(typ FrameType) bool {
	switch typ {
	case ZFILE, ZSINIT, ZDATA, ZCOMMAND, ZSTDERR:
		return true
	default:
		return false
	}
}

func (s *wireStream) consumeOptionalHexEOL(ctx context.Context, typ FrameType, hasDeadline bool, deadline time.Time) {
	// For header-only ZHEX frames, drain only already-buffered EOL bytes so peers
	// that send bare CR or omit EOL before awaiting our reply never cause a read stall.
	if !frameHasDataSubpacket(typ) {
		s.drainBufferedHexEOL()
		return
	}
	b, err := s.readByteDeadline(ctx, hasDeadline, deadline)
	if err != nil {
		return
	}
	switch b {
	case CR, CR8:
		next, err := s.readByteDeadline(ctx, hasDeadline, deadline)
		if err != nil {
			return
		}
		if next != LF && next != LF8 {
			s.unreadByte(next)
		}
	case LF, LF8:
		// Consumed single LF / LF8 terminator.
	default:
		s.unreadByte(b)
	}
}

func (s *wireStream) drainBufferedHexEOL() {
	if s.rPos >= s.rEnd {
		return
	}
	switch s.rbuf[s.rPos] {
	case CR, CR8:
		s.rPos++
		if s.rPos < s.rEnd && (s.rbuf[s.rPos] == LF || s.rbuf[s.rPos] == LF8) {
			s.rPos++
		}
	case LF, LF8:
		s.rPos++
	}
}

func (s *wireStream) readBinHeaderBody(ctx context.Context, hasDeadline bool, deadline time.Time) (Header, error) {
	var raw [7]byte
	for i := range 7 {
		b, err := s.readZDLEDataByte(ctx, hasDeadline, deadline)
		if err != nil {
			if errors.Is(err, ErrProtocol) {
				return Header{}, fmt.Errorf("%w: malformed ZBIN header: %w", ErrChecksum, err)
			}
			return Header{}, err
		}
		raw[i] = b
	}
	wantCRC := CRC16(raw[:5])
	gotCRC := binary.BigEndian.Uint16(raw[5:7])
	if wantCRC != gotCRC {
		return Header{}, fmt.Errorf("%w: ZBIN CRC-16 got 0x%04x, want 0x%04x", ErrChecksum, gotCRC, wantCRC)
	}
	return Header{
		Encoding: ZBIN,
		Type:     FrameType(raw[0]),
		Data:     [4]byte{raw[1], raw[2], raw[3], raw[4]},
	}, nil
}

func (s *wireStream) readBin32HeaderBody(ctx context.Context, hasDeadline bool, deadline time.Time) (Header, error) {
	var raw [9]byte
	for i := range 9 {
		b, err := s.readZDLEDataByte(ctx, hasDeadline, deadline)
		if err != nil {
			if errors.Is(err, ErrProtocol) {
				return Header{}, fmt.Errorf("%w: malformed ZBIN32 header: %w", ErrChecksum, err)
			}
			return Header{}, err
		}
		raw[i] = b
	}
	wantCRC := CRC32(raw[:5])
	gotCRC := binary.LittleEndian.Uint32(raw[5:9])
	if wantCRC != gotCRC {
		return Header{}, fmt.Errorf("%w: ZBIN32 CRC-32 got 0x%08x, want 0x%08x", ErrChecksum, gotCRC, wantCRC)
	}
	return Header{
		Encoding: ZBIN32,
		Type:     FrameType(raw[0]),
		Data:     [4]byte{raw[1], raw[2], raw[3], raw[4]},
	}, nil
}

// readSubpacket decodes a single ZDLE-escaped subpacket up to maxBytes,
// verifying its trailing CRC-16 or CRC-32 (which covers data + frameEnd).
func (s *wireStream) readSubpacket(ctx context.Context, useCRC32 bool, maxBytes int, timeout time.Duration) ([]byte, byte, error) {
	if maxBytes <= 0 || maxBytes > MaxSubpacketBytes {
		maxBytes = MaxSubpacketBytes
	}
	hasDeadline, deadline := s.makeDeadline(timeout)
	buf := make([]byte, 0, min(maxBytes, 4096))
	var crc16 uint16
	h32 := crc32.NewIEEE()
	var single [1]byte
	for {
		kind, val, err := s.readZDLEToken(ctx, hasDeadline, deadline)
		if err != nil {
			return nil, 0, err
		}
		if kind == zdleTokenFrameEnd {
			if err := s.verifySubpacketCRC(ctx, hasDeadline, deadline, useCRC32, val, crc16, h32.Sum32); err != nil {
				return nil, 0, err
			}
			return buf, val, nil
		}
		if len(buf) >= maxBytes {
			return nil, 0, fmt.Errorf("%w: subpacket exceeds max %d bytes", ErrLimitExceeded, maxBytes)
		}
		buf = append(buf, val)
		if useCRC32 {
			single[0] = val
			_, _ = h32.Write(single[:])
		} else {
			crc16 = UpdateCRC16Byte(crc16, val)
		}
	}
}

func (s *wireStream) verifySubpacketCRC(
	ctx context.Context,
	hasDeadline bool,
	deadline time.Time,
	useCRC32 bool,
	frameEnd byte,
	crc16 uint16,
	sum32BeforeEnd func() uint32,
) error {
	if useCRC32 {
		return s.verifySubpacketCRC32(ctx, hasDeadline, deadline, frameEnd, sum32BeforeEnd())
	}
	return s.verifySubpacketCRC16(ctx, hasDeadline, deadline, UpdateCRC16Byte(crc16, frameEnd))
}

func (s *wireStream) verifySubpacketCRC32(ctx context.Context, hasDeadline bool, deadline time.Time, frameEnd byte, prevCRC uint32) error {
	want := crc32.Update(prevCRC, crc32.IEEETable, []byte{frameEnd})
	var gotBytes [4]byte
	for i := range 4 {
		b, err := s.readZDLEDataByte(ctx, hasDeadline, deadline)
		if err != nil {
			return err
		}
		gotBytes[i] = b
	}
	got := binary.LittleEndian.Uint32(gotBytes[:])
	if got != want {
		return fmt.Errorf("%w: subpacket CRC-32 got 0x%08x, want 0x%08x", ErrChecksum, got, want)
	}
	return nil
}

func (s *wireStream) verifySubpacketCRC16(ctx context.Context, hasDeadline bool, deadline time.Time, want uint16) error {
	var gotBytes [2]byte
	for i := range 2 {
		b, err := s.readZDLEDataByte(ctx, hasDeadline, deadline)
		if err != nil {
			return err
		}
		gotBytes[i] = b
	}
	got := binary.BigEndian.Uint16(gotBytes[:])
	if got != want {
		return fmt.Errorf("%w: subpacket CRC-16 got 0x%04x, want 0x%04x", ErrChecksum, got, want)
	}
	return nil
}

// FrameStream provides exported buffered, timeout-aware ZMODEM frame and
// subpacket I/O for higher-level orchestrators (e.g. zrelay heartbeat keeper)
// and wire-level tests.
type FrameStream struct {
	ws *wireStream
}

// NewFrameStream constructs a FrameStream over (r, w) with injectable clock.
func NewFrameStream(r io.Reader, w io.Writer, clk ports.Clock, escapeCtrl bool) *FrameStream {
	return &FrameStream{ws: newWireStream(r, w, clk, escapeCtrl)}
}

// SetEscapeCtrl enables or disables ESCCTL escaping for subsequent frame writes and reads.
func (f *FrameStream) SetEscapeCtrl(enabled bool) { f.ws.escapeCtrl = enabled }

// ReadHeader scans for and decodes the next ZHEX/ZBIN/ZBIN32 header before timeout.
func (f *FrameStream) ReadHeader(ctx context.Context, timeout time.Duration) (Header, error) {
	return f.ws.readHeader(ctx, timeout)
}

// WriteHeader encodes and writes hdr to the underlying writer.
func (f *FrameStream) WriteHeader(ctx context.Context, hdr Header) error {
	return f.ws.writeHeader(ctx, hdr)
}

// ReadSubpacket decodes and CRC-verifies a single ZDLE subpacket up to maxBytes.
func (f *FrameStream) ReadSubpacket(ctx context.Context, useCRC32 bool, maxBytes int, timeout time.Duration) ([]byte, byte, error) {
	return f.ws.readSubpacket(ctx, useCRC32, maxBytes, timeout)
}

// WriteSubpacket encodes and writes a single ZDLE subpacket with trailing CRC.
func (f *FrameStream) WriteSubpacket(ctx context.Context, data []byte, frameEnd byte, useCRC32 bool) error {
	return f.ws.writeSubpacket(ctx, data, frameEnd, useCRC32)
}

// Unconsumed drains and returns any buffered unread bytes remaining in the
// FrameStream so callers can hand them back to a persistent stream reader.
func (f *FrameStream) Unconsumed() []byte {
	if f == nil || f.ws == nil {
		return nil
	}
	return f.ws.takeUnconsumed()
}
