package zproto_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"go.uber.org/goleak"

	"github.com/wentf9/xops-cli/core/conc"
	"github.com/wentf9/xops-cli/core/internal/sim"
	"github.com/wentf9/xops-cli/core/internal/usecase/zmodem/internal/zproto"
	"github.com/wentf9/xops-cli/core/ports"
)

func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m)
}

// --- Test doubles ---

type memSink struct {
	mu  sync.Mutex
	buf []byte
}

func (s *memSink) WriteAt(p []byte, off int64) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	end := int(off) + len(p)
	if end > len(s.buf) {
		grown := make([]byte, end)
		copy(grown, s.buf)
		s.buf = grown
	}
	copy(s.buf[off:end], p)
	return len(p), nil
}

func (s *memSink) Bytes() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return bytes.Clone(s.buf)
}

// bufferedPipe mimics a full-duplex SSH channel / OS pipe with bounded in-memory
// buffering and ContextReader support so tests run deterministically with zero leaks.
type bufferedPipe struct {
	mu     sync.Mutex
	buf    []byte
	closed bool
	notify chan struct{}
}

func newBufferedPipe() *bufferedPipe {
	return &bufferedPipe{notify: make(chan struct{})}
}

func (p *bufferedPipe) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return 0, io.ErrClosedPipe
	}
	p.buf = append(p.buf, b...)
	close(p.notify)
	p.notify = make(chan struct{})
	return len(b), nil
}

func (p *bufferedPipe) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.closed {
		p.closed = true
		close(p.notify)
	}
	return nil
}

func (p *bufferedPipe) Read(dst []byte) (int, error) {
	return p.ReadContext(context.Background(), dst)
}

func (p *bufferedPipe) ReadContext(ctx context.Context, dst []byte) (int, error) {
	for {
		p.mu.Lock()
		if len(p.buf) > 0 {
			n := copy(dst, p.buf)
			p.buf = p.buf[n:]
			p.mu.Unlock()
			return n, nil
		}
		if p.closed {
			p.mu.Unlock()
			return 0, io.EOF
		}
		ch := p.notify
		p.mu.Unlock()

		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-ch:
		}
	}
}

type oneByteReader struct{ r io.Reader }

func (o oneByteReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	return o.r.Read(p[:1])
}

// bitFlipWriter flips a single byte once after triggerOffset bytes have been written.
type bitFlipWriter struct {
	w             io.Writer
	triggerOffset int
	written       int
	flipped       bool
}

func (f *bitFlipWriter) Write(p []byte) (int, error) {
	buf := bytes.Clone(p)
	if !f.flipped && f.written+len(buf) > f.triggerOffset {
		idx := max(f.triggerOffset-f.written, 0)
		buf[idx] ^= 0x01
		f.flipped = true
	}
	f.written += len(buf)
	return f.w.Write(buf)
}

// testTimer implements ports.Timer backed by testClock.
type testTimer struct {
	clk      *testClock
	deadline time.Time
	ch       chan time.Time
	fired    bool
	stopped  bool
}

func (t *testTimer) C() <-chan time.Time { return t.ch }

func (t *testTimer) Stop() bool {
	t.clk.mu.Lock()
	defer t.clk.mu.Unlock()
	active := !t.fired && !t.stopped
	t.stopped = true
	return active
}

func (t *testTimer) Reset(d time.Duration) bool {
	t.clk.mu.Lock()
	defer t.clk.mu.Unlock()
	active := !t.fired && !t.stopped
	t.deadline = t.clk.now.Add(d)
	t.fired = false
	t.stopped = false
	return active
}

// testClock is a deterministic ports.Clock double for timeout and retry testing.
type testClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*testTimer
}

func newTestClock() *testClock {
	return &testClock{now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) Since(t time.Time) time.Duration {
	return c.Now().Sub(t)
}

func (c *testClock) NewTimer(d time.Duration) ports.Timer {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &testTimer{
		clk:      c,
		deadline: c.now.Add(d),
		ch:       make(chan time.Time, 1),
	}
	if d <= 0 {
		t.fired = true
		t.ch <- c.now
	} else {
		c.timers = append(c.timers, t)
	}
	return t
}

func (c *testClock) Sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := c.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C():
		return nil
	}
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	for _, t := range c.timers {
		if !t.stopped && !t.fired && !c.now.Before(t.deadline) {
			t.fired = true
			t.ch <- c.now
		}
	}
}

func (c *testClock) PendingTimers() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, t := range c.timers {
		if !t.stopped && !t.fired {
			n++
		}
	}
	return n
}

func all256Bytes() []byte {
	b := make([]byte, 256)
	for i := range 256 {
		b[i] = byte(i)
	}
	return b
}

// --- Unit Tests: CRC, ZDLE, 4GiB Bounds, Subpacket Caps, Detector ---

func TestCRC16AndCRC32IncrementalParity(t *testing.T) {
	data := append(all256Bytes(), []byte("123456789")...)
	want16 := zproto.CRC16(data)
	var got16 uint16
	for _, b := range data {
		got16 = zproto.UpdateCRC16Byte(got16, b)
	}
	if got16 != want16 {
		t.Fatalf("incremental CRC16 = 0x%04x, want 0x%04x", got16, want16)
	}
	if zproto.UpdateCRC16(zproto.CRC16(data[:100]), data[100:]) != want16 {
		t.Fatalf("split UpdateCRC16 mismatch")
	}

	want32 := zproto.CRC32(data)
	if zproto.UpdateCRC32(zproto.CRC32(data[:100]), data[100:]) != want32 {
		t.Fatalf("split UpdateCRC32 mismatch")
	}
}

func TestZDLEBijectionAndSpecialCases(t *testing.T) {
	// Test all 256 bytes + @\r, \r@, 0x7f, 0xff, 5xCAN in both normal and ESCCTL modes.
	payload := append(all256Bytes(),
		'@', '\r', '@'|0x80, '\r'|0x80,
		'\r', '@',
		0x7f, 0xff,
		zproto.CAN, zproto.CAN, zproto.CAN, zproto.CAN, zproto.CAN,
	)

	for _, escCtl := range []bool{false, true} {
		enc := zproto.ZDLEEncode(payload, escCtl)
		if bytes.Contains(enc, []byte{zproto.ZDLE, zproto.ZDLE}) {
			t.Fatalf("ZDLEEncode(escCtl=%v) emitted adjacent 0x18 bytes", escCtl)
		}
		dec, err := zproto.ZDLEDecode(enc, escCtl)
		if err != nil {
			t.Fatalf("ZDLEDecode(escCtl=%v): %v", escCtl, err)
		}
		if !bytes.Equal(dec, payload) {
			t.Fatalf("ZDLE round-trip mismatch (escCtl=%v)", escCtl)
		}
	}

	// Verify exact GNU lrzsz 0.12.20 CR-after-@ encoding (Lean 4 witness anchor).
	if got := zproto.ZDLEEncode([]byte{'@', '\r'}, false); !bytes.Equal(got, []byte{'@', zproto.ZDLE, 'M'}) {
		t.Fatalf("ZDLEEncode('@\\r') = %x, want 40184d", got)
	}
	if got := zproto.ZDLEEncode([]byte{'\r', '@'}, false); !bytes.Equal(got, []byte{'\r', '@'}) {
		t.Fatalf("ZDLEEncode('\\r@') = %x, want 0d40", got)
	}
	// Invalid escape [0x18, 0x00] (what inverted '@'-after-CR would produce) must fail closed.
	if _, err := zproto.ZDLEDecode([]byte{zproto.ZDLE, 0x00}, false); !errors.Is(err, zproto.ErrProtocol) {
		t.Fatalf("ZDLEDecode([0x18,0x00]) err = %v, want ErrProtocol", err)
	}
	// ESCCTL must encode 0x7f/0xff using ZRUB0/ZRUB1.
	if got := zproto.ZDLEEncode([]byte{0x7f, 0xff}, true); !bytes.Equal(got, []byte{zproto.ZDLE, zproto.ZRUB0, zproto.ZDLE, zproto.ZRUB1}) {
		t.Fatalf("ZDLEEncode(0x7f/0xff, escCtl=true) = %x", got)
	}
	// Raw 5xCAN triggers ErrAborted.
	if _, err := zproto.ZDLEDecode([]byte{zproto.CAN, zproto.CAN, zproto.CAN, zproto.CAN, zproto.CAN}, false); !errors.Is(err, zproto.ErrAborted) {
		t.Fatalf("ZDLEDecode(5xCAN) err = %v, want ErrAborted", err)
	}
	// Raw injected XON/XOFF bytes are stripped transparently.
	wireWithFlow := []byte{'a', zproto.XON, 'b', zproto.XOFF, zproto.ZDLE, zproto.XON, zproto.ZDLEE, 'c'}
	dec, err := zproto.ZDLEDecode(wireWithFlow, false)
	if err != nil || !bytes.Equal(dec, []byte{'a', 'b', zproto.ZDLE, 'c'}) {
		t.Fatalf("ZDLEDecode with XON/XOFF = (%x, %v)", dec, err)
	}
}

func TestOffset32And4GiBGuard(t *testing.T) {
	// Anchor tests matching Lean 4 theorems in specs/lean/ZModemWire.lean.
	if u, err := zproto.ValidateOffset32(0); err != nil || u != 0 {
		t.Fatalf("ValidateOffset32(0) = (%d, %v)", u, err)
	}
	if u, err := zproto.ValidateOffset32(math.MaxUint32); err != nil || u != math.MaxUint32 {
		t.Fatalf("ValidateOffset32(MaxUint32) = (%d, %v)", u, err)
	}
	if _, err := zproto.ValidateOffset32(int64(math.MaxUint32) + 1); !errors.Is(err, zproto.ErrResumeOffsetOverflow) {
		t.Fatalf("ValidateOffset32(4GiB) err = %v, want ErrResumeOffsetOverflow", err)
	}
	if _, err := zproto.ValidateOffset32(-1); !errors.Is(err, zproto.ErrProtocol) {
		t.Fatalf("ValidateOffset32(-1) err = %v, want ErrProtocol", err)
	}

	const fourGiBPlus100 int64 = (1 << 32) + 100
	metaKnown := zproto.FileMeta{Name: "big.img", Size: fourGiBPlus100, HasSize: true}
	metaUnknown := zproto.FileMeta{Name: "big.img", HasSize: false}

	// Exact 64-bit size + low-32 match succeeds.
	if err := zproto.VerifyEOFOffset(fourGiBPlus100, metaKnown, 100); err != nil {
		t.Fatalf("VerifyEOFOffset(4GiB+100 exact) unexpected err: %v", err)
	}
	// Truncated 100 bytes against declared 4GiB+100 must fail closed!
	if err := zproto.VerifyEOFOffset(100, metaKnown, 100); !errors.Is(err, zproto.ErrProtocol) {
		t.Fatalf("VerifyEOFOffset(truncated 100 vs 4GiB+100) err = %v, want ErrProtocol", err)
	}
	// >4GiB without declared ZFILE size must fail closed!
	if err := zproto.VerifyEOFOffset(fourGiBPlus100, metaUnknown, 100); !errors.Is(err, zproto.ErrResumeOffsetOverflow) {
		t.Fatalf("VerifyEOFOffset(>4GiB unknown size) err = %v, want ErrResumeOffsetOverflow", err)
	}
}

func TestSubpacketMaxSizeOOMGuard(t *testing.T) {
	// Malicious stream with 2048 bytes of 'A' without terminator against maxBytes=1024.
	malicious := bytes.Repeat([]byte{'A'}, 2048)
	fs := zproto.NewFrameStream(bytes.NewReader(malicious), &bytes.Buffer{}, nil, false)
	if _, _, err := fs.ReadSubpacket(context.Background(), true, 1024, time.Second); !errors.Is(err, zproto.ErrLimitExceeded) {
		t.Fatalf("ReadSubpacket overflow err = %v, want ErrLimitExceeded", err)
	}
}

func TestDetectorZeroLatencyAndTrigger(t *testing.T) {
	clk := newTestClock()
	d := zproto.NewDetector(zproto.DetectorOptions{
		Clock:        clk,
		SniffTimeout: 500 * time.Millisecond,
	})

	// 1. Normal text including '*' and '**' passes through immediately (0 bytes buffered).
	for _, s := range []string{"hello world", "*", "**", "ls -la *.go", "rz\rnormal"} {
		det := d.Feed([]byte(s))
		if det.Trigger != zproto.TriggerNone || string(det.Passthrough) != s || d.Sniffing() {
			t.Fatalf("Feed(%q) = %+v (sniffing=%v), want immediate passthrough", s, det, d.Sniffing())
		}
	}

	// 2. Adjacent "rz\r**" prefix stripped cleanly on single-chunk ZRQINIT.
	zrqWire, _ := zproto.EncodeHeader(zproto.PositionHeader(zproto.ZHEX, zproto.ZRQINIT, 0), false)
	chunk := append([]byte("prompt$ rz\r"), zrqWire...)
	chunk = append(chunk, []byte("AFTER")...)
	det := d.Feed(chunk)
	if det.Trigger != zproto.TriggerDownload || det.Header.Type != zproto.ZRQINIT {
		t.Fatalf("single-chunk ZRQINIT det = %+v", det)
	}
	if string(det.Passthrough) != "prompt$ " || !bytes.HasSuffix(det.Remainder, []byte("AFTER")) {
		t.Fatalf("unexpected passthrough/remainder: pass=%q rem=%q", det.Passthrough, det.Remainder)
	}

	// 3. 1-byte fragmented ZRINIT trigger.
	zrinitHdr := zproto.ZRInitHeader(4096, zproto.CANFDX|zproto.CANOVIO|zproto.CANFC32, 0)
	zrinitWire, _ := zproto.EncodeHeader(zrinitHdr, false)
	fired, pass := feedOneByteAtATime(d, zrinitWire)
	if fired.Trigger != zproto.TriggerUpload || fired.Header != zrinitHdr {
		t.Fatalf("1-byte ZRINIT fired = %+v, want %+v", fired, zrinitHdr)
	}
	if string(pass) != "**" {
		t.Fatalf("1-byte split passthrough = %q, want \"**\"", pass)
	}
}

func feedOneByteAtATime(d *zproto.Detector, data []byte) (zproto.Detection, []byte) {
	var pass []byte
	for _, b := range data {
		res := d.Feed([]byte{b})
		pass = append(pass, res.Passthrough...)
		if res.Trigger != zproto.TriggerNone {
			return res, pass
		}
	}
	return zproto.Detection{}, pass
}

func TestDetectorInvalidTimeoutAndRecovery(t *testing.T) {
	clk := newTestClock()
	d := zproto.NewDetector(zproto.DetectorOptions{
		Clock:        clk,
		SniffTimeout: 500 * time.Millisecond,
	})
	zrinitWire, _ := zproto.EncodeHeader(zproto.ZRInitHeader(4096, zproto.CANFDX|zproto.CANOVIO|zproto.CANFC32, 0), false)
	zrqWire, _ := zproto.EncodeHeader(zproto.PositionHeader(zproto.ZHEX, zproto.ZRQINIT, 0), false)

	// 1. Corrupted CRC-16 (1-bit flip) must NOT trigger and must flush verbatim.
	corrupted := bytes.Clone(zrinitWire)
	corrupted[13] ^= 0x01
	if det := d.Feed(corrupted); det.Trigger != zproto.TriggerNone || !bytes.Equal(det.Passthrough, corrupted) {
		t.Fatalf("corrupted ZHEX should pass through verbatim: det=%+v", det)
	}

	// 2. Valid CRC-16 but non-trigger ZFIN must NOT trigger.
	zfinWire, _ := zproto.EncodeHeader(zproto.PositionHeader(zproto.ZHEX, zproto.ZFIN, 0), false)
	if det := d.Feed(zfinWire); det.Trigger != zproto.TriggerNone || !bytes.Equal(det.Passthrough, zfinWire) {
		t.Fatalf("ZFIN should not trigger Detector: det=%+v", det)
	}

	// 3. Partial sniff timeout flushes buffered bytes via ports.Clock.
	partial := []byte("*\x18B0100")
	if det := d.Feed(partial); det.Trigger != zproto.TriggerNone || len(det.Passthrough) != 0 || !d.Sniffing() {
		t.Fatalf("partial sniff expected buffering: det=%+v sniffing=%v", det, d.Sniffing())
	}
	if _, active := d.SniffDeadline(); !active {
		t.Fatalf("SniffDeadline should be active")
	}
	clk.Advance(499 * time.Millisecond)
	if flushed := d.FlushExpired(); len(flushed) != 0 {
		t.Fatalf("unexpected early flush: %x", flushed)
	}
	clk.Advance(1 * time.Millisecond)
	if flushed := d.FlushExpired(); !bytes.Equal(flushed, partial) || d.Sniffing() {
		t.Fatalf("FlushExpired = %x (sniffing=%v), want %x", flushed, d.Sniffing(), partial)
	}

	// 4. Back-to-back invalid sniff immediately followed by valid ZRQINIT.
	combo := append([]byte("*\x18B00"), zrqWire...)
	if det := d.Feed(combo); det.Trigger != zproto.TriggerDownload || string(det.Passthrough) != "*\x18B00" {
		t.Fatalf("back-to-back recovery failed: det=%+v", det)
	}
}

// --- Full-Duplex Sender <-> Receiver Round-Trip Tests ---

func runFullDuplex(
	t *testing.T,
	sendOpts zproto.SenderOptions,
	recvOpts zproto.ReceiverOptions,
	files []zproto.SendSource,
	useOneByteRead bool,
) ([]zproto.FileResult, error, []zproto.FileResult, error) {
	t.Helper()
	s2r := newBufferedPipe()
	r2s := newBufferedPipe()
	defer func() {
		_ = s2r.Close()
		_ = r2s.Close()
	}()

	var sr io.Reader = r2s
	var rr io.Reader = s2r
	if useOneByteRead {
		sr = oneByteReader{r: r2s}
		rr = oneByteReader{r: s2r}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var (
		sendRes []zproto.FileResult
		sendErr error
		recvRes []zproto.FileResult
		recvErr error
	)

	_ = conc.RunWait(ctx, func(runCtx context.Context, n *conc.Nursery) error {
		if err := n.Go(func(gCtx context.Context) error {
			sendRes, sendErr = zproto.NewSender(sendOpts).Send(gCtx, sr, s2r, files)
			if sendErr != nil {
				_ = s2r.Close()
			}
			return nil
		}); err != nil {
			return err
		}
		return n.Go(func(gCtx context.Context) error {
			recvRes, recvErr = zproto.NewReceiver(recvOpts).Receive(gCtx, rr, r2s)
			if recvErr != nil {
				_ = r2s.Close()
			}
			return nil
		})
	})
	return sendRes, sendErr, recvRes, recvErr
}

func TestRoundTripEmptySmallLargeAll256And5xCAN(t *testing.T) {
	// Deterministic 128 KiB pseudo-random binary payload containing all 256 byte values,
	// embedded 10xCAN (0x18), @\r, \r@, 0x7f, 0xff.
	large := make([]byte, 128*1024)
	for i := range large {
		large[i] = byte((i*31 + 17) & 0xff)
	}
	copy(large[1000:], bytes.Repeat([]byte{zproto.CAN}, 10))
	copy(large[2000:], []byte{'@', '\r', '\r', '@', 0x7f, 0xff, zproto.XON, zproto.XOFF, zproto.DLE})

	files := []zproto.SendSource{
		zproto.NewBytesSource(zproto.FileMeta{Name: "empty.bin"}, nil),
		zproto.NewBytesSource(zproto.FileMeta{Name: "small.txt", ModTime: 1700000000, Mode: 0o100644}, []byte("hello, zmodem")),
		zproto.NewBytesSource(zproto.FileMeta{Name: "all256.bin"}, all256Bytes()),
		zproto.NewBytesSource(zproto.FileMeta{Name: "fivecan.bin"}, bytes.Repeat([]byte{zproto.CAN}, 12)),
		zproto.NewBytesSource(zproto.FileMeta{Name: "large.bin"}, large),
	}

	modes := []struct {
		name           string
		sendOpts       zproto.SenderOptions
		recvOpts       zproto.ReceiverOptions
		useOneByteRead bool
	}{
		{
			name:     "CRC32_streaming_adaptive",
			sendOpts: zproto.SenderOptions{SendRZPrefix: true},
		},
		{
			name:     "CRC16_fallback",
			recvOpts: zproto.ReceiverOptions{UseCRC16Only: true},
		},
		{
			name:     "ESCCTL_receiver_advertised",
			recvOpts: zproto.ReceiverOptions{EscapeCtrlChars: true},
		},
		{
			name:     "ESCCTL_sender_ZSINIT",
			sendOpts: zproto.SenderOptions{EscapeCtrlChars: true},
		},
		{
			name:     "sliding_window_bufsize_2048",
			sendOpts: zproto.SenderOptions{BlockSize: 512},
			recvOpts: zproto.ReceiverOptions{BufSize: 2048},
		},
		{
			name:           "one_byte_fragmented_reads",
			sendOpts:       zproto.SenderOptions{WindowSize: 4096, BlockSize: 1024},
			useOneByteRead: true,
		},
	}

	for _, m := range modes {
		t.Run(m.name, func(t *testing.T) {
			sinks := make(map[string]*memSink)
			recvOpts := m.recvOpts
			recvOpts.OnFileOffer = func(_ context.Context, meta zproto.FileMeta) (zproto.FileDecision, error) {
				s := &memSink{}
				sinks[meta.Name] = s
				return zproto.FileDecision{Action: zproto.DecisionAccept, Sink: s}, nil
			}

			sendRes, sendErr, recvRes, recvErr := runFullDuplex(t, m.sendOpts, recvOpts, files, m.useOneByteRead)
			assertRoundTripResults(t, files, sinks, sendRes, sendErr, recvRes, recvErr)
		})
	}
}

func assertRoundTripResults(
	t *testing.T,
	files []zproto.SendSource,
	sinks map[string]*memSink,
	sendRes []zproto.FileResult,
	sendErr error,
	recvRes []zproto.FileResult,
	recvErr error,
) {
	t.Helper()
	if sendErr != nil {
		t.Fatalf("Sender.Send: %v", sendErr)
	}
	if recvErr != nil {
		t.Fatalf("Receiver.Receive: %v", recvErr)
	}
	if len(sendRes) != len(files) || len(recvRes) != len(files) {
		t.Fatalf("file counts send=%d recv=%d want=%d", len(sendRes), len(recvRes), len(files))
	}
	for i, src := range files {
		meta := src.Meta()
		want := make([]byte, meta.Size)
		if meta.Size > 0 {
			if _, err := src.ReadAt(want, 0); err != nil && !errors.Is(err, io.EOF) {
				t.Fatalf("ReadAt(%s): %v", meta.Name, err)
			}
		}
		got := sinks[meta.Name].Bytes()
		if !bytes.Equal(got, want) {
			t.Fatalf("file %s content mismatch: got %d bytes, want %d bytes", meta.Name, len(got), len(want))
		}
		if recvRes[i].TotalOffset != meta.Size || sendRes[i].TotalOffset != meta.Size {
			t.Fatalf("file %s offset mismatch: send=%d recv=%d want=%d", meta.Name, sendRes[i].TotalOffset, recvRes[i].TotalOffset, meta.Size)
		}
	}
}

func TestRoundTripUnbufferedIOPipe(t *testing.T) {
	// Real 0-byte unbuffered io.Pipe() in both directions (passive Sender reading
	// Receiver's initial ZRINIT first so neither side blocks simultaneously on greeting).
	sr, sw := io.Pipe()
	rr, rw := io.Pipe()
	defer func() {
		_ = sr.Close()
		_ = sw.Close()
		_ = rr.Close()
		_ = rw.Close()
	}()

	payload := bytes.Repeat(all256Bytes(), 16) // 4 KiB
	files := []zproto.SendSource{zproto.NewBytesSource(zproto.FileMeta{Name: "iopipe.bin"}, payload)}
	sink := &memSink{}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var sErr, rErr error
	_ = conc.RunWait(ctx, func(runCtx context.Context, n *conc.Nursery) error {
		if err := n.Go(func(gCtx context.Context) error {
			fs := zproto.NewFrameStream(rr, sw, nil, false)
			zrinit, err := fs.ReadHeader(gCtx, 5*time.Second)
			if err != nil {
				sErr = err
				return nil
			}
			_, sErr = zproto.NewSender(zproto.SenderOptions{
				PassiveZRInit: &zrinit,
				WindowSize:    1024,
				BlockSize:     512,
			}).Send(gCtx, rr, sw, files)
			return nil
		}); err != nil {
			return err
		}
		return n.Go(func(gCtx context.Context) error {
			_, rErr = zproto.NewReceiver(zproto.ReceiverOptions{
				OnFileOffer: func(_ context.Context, _ zproto.FileMeta) (zproto.FileDecision, error) {
					return zproto.FileDecision{Action: zproto.DecisionAccept, Sink: sink}, nil
				},
			}).Receive(gCtx, sr, rw)
			return nil
		})
	})
	if sErr != nil || rErr != nil {
		t.Fatalf("io.Pipe round-trip failed: send=%v recv=%v", sErr, rErr)
	}
	if !bytes.Equal(sink.Bytes(), payload) {
		t.Fatalf("io.Pipe payload mismatch")
	}
}

func TestPassiveSenderHandoverFromDetector(t *testing.T) {
	s2r := newBufferedPipe()
	r2s := newBufferedPipe()
	defer func() {
		_ = s2r.Close()
		_ = r2s.Close()
	}()

	payload := []byte("passive upload triggered by remote rz")
	files := []zproto.SendSource{zproto.NewBytesSource(zproto.FileMeta{Name: "upload.txt"}, payload)}
	sink := &memSink{}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var sErr, rErr error
	_ = conc.RunWait(ctx, func(runCtx context.Context, n *conc.Nursery) error {
		if err := n.Go(func(gCtx context.Context) error {
			_, rErr = zproto.NewReceiver(zproto.ReceiverOptions{
				OnFileOffer: func(_ context.Context, _ zproto.FileMeta) (zproto.FileDecision, error) {
					return zproto.FileDecision{Action: zproto.DecisionAccept, Sink: sink}, nil
				},
			}).Receive(gCtx, s2r, r2s)
			return nil
		}); err != nil {
			return err
		}
		return n.Go(func(gCtx context.Context) error {
			det := zproto.NewDetector(zproto.DetectorOptions{})
			var buf [64]byte
			var trigger zproto.Detection
			for trigger.Trigger == zproto.TriggerNone {
				nr, err := r2s.ReadContext(gCtx, buf[:])
				if err != nil {
					sErr = err
					return nil
				}
				trigger = det.Feed(buf[:nr])
			}
			if trigger.Trigger != zproto.TriggerUpload {
				sErr = errors.New("expected TriggerUpload")
				return nil
			}
			combinedR := io.MultiReader(bytes.NewReader(trigger.Remainder), r2s)
			hdrCopy := trigger.Header
			_, sErr = zproto.NewSender(zproto.SenderOptions{
				PassiveZRInit: &hdrCopy,
			}).Send(gCtx, combinedR, s2r, files)
			return nil
		})
	})
	if sErr != nil || rErr != nil {
		t.Fatalf("passive handover failed: send=%v recv=%v", sErr, rErr)
	}
	if !bytes.Equal(sink.Bytes(), payload) {
		t.Fatalf("passive payload = %q, want %q", sink.Bytes(), payload)
	}
}

func TestBitFlipRecoveryViaZRPOS(t *testing.T) {
	s2r := newBufferedPipe()
	r2s := newBufferedPipe()
	defer func() {
		_ = s2r.Close()
		_ = r2s.Close()
	}()

	payload := bytes.Repeat(all256Bytes(), 40) // 10 KiB
	files := []zproto.SendSource{zproto.NewBytesSource(zproto.FileMeta{Name: "noisy.bin"}, payload)}
	sink := &memSink{}
	corruptW := &bitFlipWriter{w: s2r, triggerOffset: 1500}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var sErr, rErr error
	_ = conc.RunWait(ctx, func(runCtx context.Context, n *conc.Nursery) error {
		if err := n.Go(func(gCtx context.Context) error {
			_, sErr = zproto.NewSender(zproto.SenderOptions{BlockSize: 1024}).Send(gCtx, r2s, corruptW, files)
			return nil
		}); err != nil {
			return err
		}
		return n.Go(func(gCtx context.Context) error {
			_, rErr = zproto.NewReceiver(zproto.ReceiverOptions{
				OnFileOffer: func(_ context.Context, _ zproto.FileMeta) (zproto.FileDecision, error) {
					return zproto.FileDecision{Action: zproto.DecisionAccept, Sink: sink}, nil
				},
			}).Receive(gCtx, s2r, r2s)
			return nil
		})
	})
	if !corruptW.flipped {
		t.Fatalf("expected bit flip to be injected")
	}
	if sErr != nil || rErr != nil {
		t.Fatalf("bit-flip recovery failed: send=%v recv=%v", sErr, rErr)
	}
	if !bytes.Equal(sink.Bytes(), payload) {
		t.Fatalf("recovered payload mismatch")
	}
}

func TestZSkipAndZCRCResumeMatchAndMismatch(t *testing.T) {
	full := bytes.Repeat([]byte("0123456789abcdef"), 512) // 8192 bytes
	prefixLen := int64(3000)
	goodPrefixCRC := zproto.CRC32(full[:prefixLen])
	badPrefixCRC := goodPrefixCRC ^ 0xffffffff

	// 1. ZSKIP file 2 of 3 + ZCRC match resume on file 1.
	files := []zproto.SendSource{
		zproto.NewBytesSource(zproto.FileMeta{Name: "resume_ok.bin"}, full),
		zproto.NewBytesSource(zproto.FileMeta{Name: "skip_me.bin"}, []byte("should not be written")),
		zproto.NewBytesSource(zproto.FileMeta{Name: "normal.bin"}, []byte("third file")),
	}
	resumeSink := &memSink{}
	_, _ = resumeSink.WriteAt(full[:prefixLen], 0)
	normalSink := &memSink{}

	sendRes, sendErr, recvRes, recvErr := runFullDuplex(t,
		zproto.SenderOptions{},
		zproto.ReceiverOptions{
			OnFileOffer: func(_ context.Context, meta zproto.FileMeta) (zproto.FileDecision, error) {
				switch meta.Name {
				case "resume_ok.bin":
					return zproto.FileDecision{
						Action:          zproto.DecisionResume,
						Sink:            resumeSink,
						ResumeOffset:    prefixLen,
						VerifyResumeCRC: true,
						LocalPrefixCRC:  goodPrefixCRC,
					}, nil
				case "skip_me.bin":
					return zproto.FileDecision{Action: zproto.DecisionSkip}, nil
				default:
					return zproto.FileDecision{Action: zproto.DecisionAccept, Sink: normalSink}, nil
				}
			},
		},
		files, false,
	)
	if sendErr != nil || recvErr != nil {
		t.Fatalf("resume+skip failed: send=%v recv=%v", sendErr, recvErr)
	}
	if !bytes.Equal(resumeSink.Bytes(), full) {
		t.Fatalf("resumed file content mismatch")
	}
	if recvRes[0].ResumedFrom != prefixLen || recvRes[0].Bytes != int64(len(full))-prefixLen {
		t.Fatalf("unexpected resume stats: %+v", recvRes[0])
	}
	if !sendRes[1].Skipped || !recvRes[1].Skipped {
		t.Fatalf("expected file 2 skipped: send=%+v recv=%+v", sendRes[1], recvRes[1])
	}
	if string(normalSink.Bytes()) != "third file" {
		t.Fatalf("file 3 mismatch: %q", normalSink.Bytes())
	}

	// 2. ZCRC mismatch with fallback DecisionAccept restarts cleanly from 0.
	fallbackSink := &memSink{}
	_, sendErr, recvRes, recvErr = runFullDuplex(t,
		zproto.SenderOptions{},
		zproto.ReceiverOptions{
			OnFileOffer: func(_ context.Context, _ zproto.FileMeta) (zproto.FileDecision, error) {
				return zproto.FileDecision{
					Action:          zproto.DecisionResume,
					Sink:            &memSink{},
					ResumeOffset:    prefixLen,
					VerifyResumeCRC: true,
					LocalPrefixCRC:  badPrefixCRC,
					OnCRCMismatch:   zproto.DecisionAccept,
					FallbackSink:    fallbackSink,
				}, nil
			},
		},
		[]zproto.SendSource{zproto.NewBytesSource(zproto.FileMeta{Name: "mismatch_restart.bin"}, full)},
		false,
	)
	if sendErr != nil || recvErr != nil {
		t.Fatalf("ZCRC mismatch restart failed: send=%v recv=%v", sendErr, recvErr)
	}
	if recvRes[0].ResumedFrom != 0 || !bytes.Equal(fallbackSink.Bytes(), full) {
		t.Fatalf("expected full restart from 0 on ZCRC mismatch: res=%+v", recvRes[0])
	}

	// 3. ZCRC mismatch with default fail-closed aborts with ErrChecksum (receiver) and ErrAborted (sender).
	_, sendErr, _, recvErr = runFullDuplex(t,
		zproto.SenderOptions{},
		zproto.ReceiverOptions{
			OnFileOffer: func(_ context.Context, _ zproto.FileMeta) (zproto.FileDecision, error) {
				return zproto.FileDecision{
					Action:          zproto.DecisionResume,
					Sink:            &memSink{},
					ResumeOffset:    prefixLen,
					VerifyResumeCRC: true,
					LocalPrefixCRC:  badPrefixCRC,
				}, nil
			},
		},
		[]zproto.SendSource{zproto.NewBytesSource(zproto.FileMeta{Name: "mismatch_abort.bin"}, full)},
		false,
	)
	if !errors.Is(recvErr, zproto.ErrChecksum) || !errors.Is(sendErr, zproto.ErrAborted) {
		t.Fatalf("expected fail-closed ErrChecksum/ErrAborted, got send=%v recv=%v", sendErr, recvErr)
	}
}

func TestMidTransfer5xCANAbortAnd4GiBResumeGuard(t *testing.T) {
	// 1. Receiver DecisionAbort cancels mid-batch with 8xCAN+10xBS -> Sender gets ErrAborted.
	files := []zproto.SendSource{
		zproto.NewBytesSource(zproto.FileMeta{Name: "ok.txt"}, []byte("first")),
		zproto.NewBytesSource(zproto.FileMeta{Name: "abort.txt"}, []byte("second")),
	}
	_, sendErr, _, recvErr := runFullDuplex(t,
		zproto.SenderOptions{},
		zproto.ReceiverOptions{
			OnFileOffer: func(_ context.Context, meta zproto.FileMeta) (zproto.FileDecision, error) {
				if meta.Name == "abort.txt" {
					return zproto.FileDecision{Action: zproto.DecisionAbort}, nil
				}
				return zproto.FileDecision{Action: zproto.DecisionAccept, Sink: &memSink{}}, nil
			},
		},
		files, false,
	)
	if !errors.Is(sendErr, zproto.ErrAborted) || !errors.Is(recvErr, zproto.ErrAborted) {
		t.Fatalf("expected ErrAborted on both sides, got send=%v recv=%v", sendErr, recvErr)
	}

	// 2. Receiver attempting >4 GiB ResumeOffset fails closed with ErrResumeOffsetOverflow.
	_, sendErr, _, recvErr = runFullDuplex(t,
		zproto.SenderOptions{},
		zproto.ReceiverOptions{
			OnFileOffer: func(_ context.Context, _ zproto.FileMeta) (zproto.FileDecision, error) {
				return zproto.FileDecision{
					Action:       zproto.DecisionResume,
					Sink:         &memSink{},
					ResumeOffset: int64(math.MaxUint32) + 1,
				}, nil
			},
		},
		[]zproto.SendSource{zproto.NewBytesSource(zproto.FileMeta{Name: "huge.bin"}, []byte("x"))},
		false,
	)
	if !errors.Is(recvErr, zproto.ErrResumeOffsetOverflow) || !errors.Is(sendErr, zproto.ErrAborted) {
		t.Fatalf("expected ErrResumeOffsetOverflow/ErrAborted, got send=%v recv=%v", sendErr, recvErr)
	}

	// 3. Receiver MaxFileSize quota rejects oversized declared file fail-closed.
	_, sendErr, _, recvErr = runFullDuplex(t,
		zproto.SenderOptions{},
		zproto.ReceiverOptions{
			MaxFileSize: 10,
			OnFileOffer: func(_ context.Context, _ zproto.FileMeta) (zproto.FileDecision, error) {
				t.Errorf("OnFileOffer should not be called when declared size exceeds MaxFileSize")
				return zproto.FileDecision{Action: zproto.DecisionAccept, Sink: &memSink{}}, nil
			},
		},
		[]zproto.SendSource{zproto.NewBytesSource(zproto.FileMeta{Name: "oversize.bin"}, bytes.Repeat([]byte{'x'}, 100))},
		false,
	)
	if !errors.Is(recvErr, zproto.ErrLimitExceeded) || !errors.Is(sendErr, zproto.ErrAborted) {
		t.Fatalf("expected ErrLimitExceeded/ErrAborted, got send=%v recv=%v", sendErr, recvErr)
	}
}

func TestActiveSenderHandshakeRetryAndTimeoutWithClock(t *testing.T) {
	clk := newTestClock()
	s2r := newBufferedPipe()
	r2s := newBufferedPipe()
	defer func() {
		_ = s2r.Close()
		_ = r2s.Close()
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var sendErr error
	_ = conc.RunWait(ctx, func(runCtx context.Context, n *conc.Nursery) error {
		if err := n.Go(func(gCtx context.Context) error {
			_, sendErr = zproto.NewSender(zproto.SenderOptions{
				Clock:            clk,
				HandshakeTimeout: 6 * time.Second,
				RetryInterval:    2 * time.Second,
				MaxRetries:       5,
			}).Send(gCtx, r2s, s2r, []zproto.SendSource{
				zproto.NewBytesSource(zproto.FileMeta{Name: "timeout.txt"}, []byte("hi")),
			})
			return nil
		}); err != nil {
			return err
		}
		// Advance clock in 2-second steps until HandshakeTimeout (6s) triggers 3 ZRQINIT frames and ErrTimeout.
		for range 3 {
			for clk.PendingTimers() == 0 {
				runtimeYield()
			}
			clk.Advance(2 * time.Second)
		}
		return nil
	})
	if !errors.Is(sendErr, zproto.ErrTimeout) {
		t.Fatalf("expected ErrTimeout after clock advance, got %v", sendErr)
	}
	// Verify Sender emitted 3 ZRQINIT frames on the retry cadence.
	_ = s2r.Close()
	written, _ := io.ReadAll(s2r)
	zrqWire, _ := zproto.EncodeHeader(zproto.PositionHeader(zproto.ZHEX, zproto.ZRQINIT, 0), false)
	if count := bytes.Count(written, zrqWire); count != 3 {
		t.Fatalf("expected 3 ZRQINIT attempts, got %d", count)
	}
}

func runtimeYield() {
	t := time.NewTimer(time.Millisecond)
	defer t.Stop()
	<-t.C
}

func TestHalfDuplexZCRCWWindowAndContextCancelAndMaxFiles(t *testing.T) {
	// 1. Half-duplex peer (no CANFDX/CANOVIO, BufSize=1024) forces ZCRCW windowing & fresh ZDATA headers.
	s2r := newBufferedPipe()
	r2s := newBufferedPipe()
	defer func() {
		_ = s2r.Close()
		_ = r2s.Close()
	}()

	payload := bytes.Repeat([]byte("halfduplex-data!"), 256) // 4096 bytes
	files := []zproto.SendSource{zproto.NewBytesSource(zproto.FileMeta{Name: "half.bin"}, payload)}
	sink := &memSink{}
	halfZRInit := zproto.ZRInitHeader(1024, zproto.CANFC32, 0) // no CANFDX/CANOVIO

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var sErr, rErr error
	_ = conc.RunWait(ctx, func(runCtx context.Context, n *conc.Nursery) error {
		if err := n.Go(func(gCtx context.Context) error {
			hdr := halfZRInit
			_, sErr = zproto.NewSender(zproto.SenderOptions{
				PassiveZRInit: &hdr,
				BlockSize:     512,
			}).Send(gCtx, r2s, s2r, files)
			return nil
		}); err != nil {
			return err
		}
		return n.Go(func(gCtx context.Context) error {
			_, rErr = zproto.NewReceiver(zproto.ReceiverOptions{
				BufSize: 1024,
				OnFileOffer: func(_ context.Context, _ zproto.FileMeta) (zproto.FileDecision, error) {
					return zproto.FileDecision{Action: zproto.DecisionAccept, Sink: sink}, nil
				},
			}).Receive(gCtx, s2r, r2s)
			return nil
		})
	})
	if sErr != nil || rErr != nil || !bytes.Equal(sink.Bytes(), payload) {
		t.Fatalf("half-duplex ZCRCW failed: send=%v recv=%v len=%d", sErr, rErr, len(sink.Bytes()))
	}

	// 2. Receiver MaxFiles quota fails closed on 2nd file when MaxFiles=1.
	twoFiles := []zproto.SendSource{
		zproto.NewBytesSource(zproto.FileMeta{Name: "f1.txt"}, []byte("one")),
		zproto.NewBytesSource(zproto.FileMeta{Name: "f2.txt"}, []byte("two")),
	}
	_, sendErr, _, recvErr := runFullDuplex(t,
		zproto.SenderOptions{},
		zproto.ReceiverOptions{
			MaxFiles: 1,
			OnFileOffer: func(_ context.Context, _ zproto.FileMeta) (zproto.FileDecision, error) {
				return zproto.FileDecision{Action: zproto.DecisionAccept, Sink: &memSink{}}, nil
			},
		},
		twoFiles, false,
	)
	if !errors.Is(recvErr, zproto.ErrLimitExceeded) || !errors.Is(sendErr, zproto.ErrAborted) {
		t.Fatalf("expected MaxFiles ErrLimitExceeded/ErrAborted, got send=%v recv=%v", sendErr, recvErr)
	}

	// 3. Context cancellation cleanly stops Sender without leaking goroutines.
	cCtx, cCancel := context.WithCancel(context.Background())
	cCancel()
	if _, err := zproto.NewSender(zproto.SenderOptions{}).Send(cCtx, bytes.NewReader(nil), &bytes.Buffer{}, files); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled Sender err = %v, want context.Canceled", err)
	}
	if _, err := zproto.NewReceiver(zproto.ReceiverOptions{
		OnFileOffer: func(_ context.Context, _ zproto.FileMeta) (zproto.FileDecision, error) {
			return zproto.FileDecision{Action: zproto.DecisionSkip}, nil
		},
	}).Receive(cCtx, bytes.NewReader(nil), &bytes.Buffer{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled Receiver err = %v, want context.Canceled", err)
	}
}

type abortingSink struct {
	limit int64
	w     io.Writer
	wrote int64
}

func (a *abortingSink) WriteAt(p []byte, off int64) (int, error) {
	a.wrote = off + int64(len(p))
	if a.wrote >= a.limit {
		_ = zproto.SendCancel(a.w)
		return 0, zproto.ErrAborted
	}
	return len(p), nil
}

func TestLarge128KiBBitFlipRecoveryAndMidFileAbort(t *testing.T) {
	payload := make([]byte, 128*1024)
	for i := range payload {
		payload[i] = byte((i*73 + 19) & 0xff)
	}

	// 1. Default options (WindowSize==0, BufSize==0) must recover from a bit flip at byte 1500 of a 128 KiB file.
	s2r := newBufferedPipe()
	r2s := newBufferedPipe()
	defer func() {
		_ = s2r.Close()
		_ = r2s.Close()
	}()
	sink := &memSink{}
	corruptW := &bitFlipWriter{w: s2r, triggerOffset: 1500}
	files := []zproto.SendSource{zproto.NewBytesSource(zproto.FileMeta{Name: "large128k.bin"}, payload)}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var sErr, rErr error
	_ = conc.RunWait(ctx, func(runCtx context.Context, n *conc.Nursery) error {
		if err := n.Go(func(gCtx context.Context) error {
			_, sErr = zproto.NewSender(zproto.SenderOptions{}).Send(gCtx, r2s, corruptW, files)
			return nil
		}); err != nil {
			return err
		}
		return n.Go(func(gCtx context.Context) error {
			_, rErr = zproto.NewReceiver(zproto.ReceiverOptions{
				OnFileOffer: func(_ context.Context, _ zproto.FileMeta) (zproto.FileDecision, error) {
					return zproto.FileDecision{Action: zproto.DecisionAccept, Sink: sink}, nil
				},
			}).Receive(gCtx, s2r, r2s)
			return nil
		})
	})
	if !corruptW.flipped || sErr != nil || rErr != nil || !bytes.Equal(sink.Bytes(), payload) {
		t.Fatalf("128KiB default bit-flip recovery failed: flipped=%v send=%v recv=%v len=%d", corruptW.flipped, sErr, rErr, len(sink.Bytes()))
	}

	// 2. Mid-file 5xCAN abort on a 128 KiB file stops Sender promptly before EOF.
	s2r2 := newBufferedPipe()
	r2s2 := newBufferedPipe()
	defer func() {
		_ = s2r2.Close()
		_ = r2s2.Close()
	}()
	var maxProgress int64
	_ = conc.RunWait(ctx, func(runCtx context.Context, n *conc.Nursery) error {
		if err := n.Go(func(gCtx context.Context) error {
			_, sErr = zproto.NewSender(zproto.SenderOptions{
				OnProgress: func(ev zproto.ProgressEvent) {
					if ev.Bytes > maxProgress {
						maxProgress = ev.Bytes
					}
				},
			}).Send(gCtx, r2s2, s2r2, files)
			return nil
		}); err != nil {
			return err
		}
		return n.Go(func(gCtx context.Context) error {
			_, rErr = zproto.NewReceiver(zproto.ReceiverOptions{
				OnFileOffer: func(_ context.Context, _ zproto.FileMeta) (zproto.FileDecision, error) {
					return zproto.FileDecision{
						Action: zproto.DecisionAccept,
						Sink:   &abortingSink{limit: 4096, w: r2s2},
					}, nil
				},
			}).Receive(gCtx, s2r2, r2s2)
			return nil
		})
	})
	if !errors.Is(sErr, zproto.ErrAborted) || !errors.Is(rErr, zproto.ErrAborted) {
		t.Fatalf("128KiB mid-file abort expected ErrAborted on both sides, got send=%v recv=%v", sErr, rErr)
	}
	if maxProgress >= int64(len(payload)) {
		t.Fatalf("Sender streamed entire %d-byte file instead of aborting mid-file (maxProgress=%d)", len(payload), maxProgress)
	}
}

func TestZSkipNoSpuriousZRInitAndConsecutiveSkips(t *testing.T) {
	s2r := newBufferedPipe()
	r2s := newBufferedPipe()
	defer func() {
		_ = s2r.Close()
		_ = r2s.Close()
	}()

	var rxWire bytes.Buffer
	tapW := io.MultiWriter(r2s, &rxWire)

	files := []zproto.SendSource{
		zproto.NewBytesSource(zproto.FileMeta{Name: "skip1.txt"}, []byte("one")),
		zproto.NewBytesSource(zproto.FileMeta{Name: "skip2.txt"}, []byte("two")),
		zproto.NewBytesSource(zproto.FileMeta{Name: "keep3.txt"}, []byte("three")),
		zproto.NewBytesSource(zproto.FileMeta{Name: "skip4.txt"}, []byte("four")),
	}
	keepSink := &memSink{}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var (
		sendRes, recvRes []zproto.FileResult
		sErr, rErr       error
	)
	_ = conc.RunWait(ctx, func(runCtx context.Context, n *conc.Nursery) error {
		if err := n.Go(func(gCtx context.Context) error {
			sendRes, sErr = zproto.NewSender(zproto.SenderOptions{}).Send(gCtx, r2s, s2r, files)
			return nil
		}); err != nil {
			return err
		}
		return n.Go(func(gCtx context.Context) error {
			recvRes, rErr = zproto.NewReceiver(zproto.ReceiverOptions{
				OnFileOffer: func(_ context.Context, meta zproto.FileMeta) (zproto.FileDecision, error) {
					if meta.Name == "keep3.txt" {
						return zproto.FileDecision{Action: zproto.DecisionAccept, Sink: keepSink}, nil
					}
					return zproto.FileDecision{Action: zproto.DecisionSkip}, nil
				},
			}).Receive(gCtx, s2r, tapW)
			return nil
		})
	})
	if sErr != nil || rErr != nil {
		t.Fatalf("consecutive ZSKIP failed: send=%v recv=%v", sErr, rErr)
	}
	if len(sendRes) != 4 || len(recvRes) != 4 || !sendRes[0].Skipped || !sendRes[1].Skipped || sendRes[2].Skipped || !sendRes[3].Skipped {
		t.Fatalf("unexpected skip outcomes: send=%+v recv=%+v", sendRes, recvRes)
	}
	if string(keepSink.Bytes()) != "three" {
		t.Fatalf("kept file content = %q, want \"three\"", keepSink.Bytes())
	}

	// Decode every header emitted by Receiver and verify no ZRINIT immediately follows ZSKIP.
	fs := zproto.NewFrameStream(bytes.NewReader(rxWire.Bytes()), &bytes.Buffer{}, nil, false)
	var prev zproto.FrameType
	var hasPrev bool
	zskipCount := 0
	for {
		hdr, err := fs.ReadHeader(ctx, time.Second)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("decoding Receiver wire headers: %v", err)
		}
		if hasPrev && prev == zproto.ZSKIP && hdr.Type == zproto.ZRINIT {
			t.Fatalf("spurious ZRINIT emitted immediately after ZSKIP")
		}
		if hdr.Type == zproto.ZSKIP {
			zskipCount++
		}
		prev = hdr.Type
		hasPrev = true
	}
	if zskipCount != 3 {
		t.Fatalf("expected 3 ZSKIP headers on wire, got %d", zskipCount)
	}
}

func TestDoSBoundsPadFloodBadSubpacketsAndCtrlLoop(t *testing.T) {
	ctx := context.Background()

	// 1. Endless '*' (ZPAD) flood must hit MaxHeaderGarbageBytes and return ErrProtocol.
	padFlood := bytes.Repeat([]byte{zproto.ZPAD}, zproto.MaxHeaderGarbageBytes+32)
	fs := zproto.NewFrameStream(bytes.NewReader(padFlood), &bytes.Buffer{}, nil, false)
	if _, err := fs.ReadHeader(ctx, time.Second); !errors.Is(err, zproto.ErrProtocol) {
		t.Fatalf("ZPAD flood err = %v, want ErrProtocol", err)
	}

	// 2. Repeated corrupted ZFILE subpackets must fail closed with ErrChecksum after MaxRetries.
	zfileHdr, _ := zproto.EncodeHeader(zproto.FlagHeader(zproto.ZBIN32, zproto.ZFILE, zproto.ZCBIN, 0, 0, 0), false)
	badZFileSub, _ := zproto.EncodeSubpacket([]byte("a.txt\x005\x00"), zproto.ZCRCW, true, false)
	badZFileSub[len(badZFileSub)-1] ^= 0xff // corrupt CRC-32
	badZFileStream := bytes.Repeat(append(bytes.Clone(zfileHdr), badZFileSub...), 10)
	_, err := zproto.NewReceiver(zproto.ReceiverOptions{
		MaxRetries: 3,
		OnFileOffer: func(_ context.Context, _ zproto.FileMeta) (zproto.FileDecision, error) {
			return zproto.FileDecision{Action: zproto.DecisionSkip}, nil
		},
	}).Receive(ctx, bytes.NewReader(badZFileStream), &bytes.Buffer{})
	if !errors.Is(err, zproto.ErrChecksum) {
		t.Fatalf("repeated bad ZFILE err = %v, want ErrChecksum", err)
	}

	// 3. Repeated corrupted ZSINIT subpackets must fail closed with ErrChecksum after MaxRetries.
	zsinitHdr, _ := zproto.EncodeHeader(zproto.FlagHeader(zproto.ZBIN32, zproto.ZSINIT, zproto.TESCCTL, 0, 0, 0), false)
	badZSInitSub, _ := zproto.EncodeSubpacket([]byte{0}, zproto.ZCRCW, true, false)
	badZSInitSub[len(badZSInitSub)-1] ^= 0xff
	badZSInitStream := bytes.Repeat(append(bytes.Clone(zsinitHdr), badZSInitSub...), 10)
	_, err = zproto.NewReceiver(zproto.ReceiverOptions{
		MaxRetries: 3,
		OnFileOffer: func(_ context.Context, _ zproto.FileMeta) (zproto.FileDecision, error) {
			return zproto.FileDecision{Action: zproto.DecisionSkip}, nil
		},
	}).Receive(ctx, bytes.NewReader(badZSInitStream), &bytes.Buffer{})
	if !errors.Is(err, zproto.ErrChecksum) {
		t.Fatalf("repeated bad ZSINIT err = %v, want ErrChecksum", err)
	}

	// 4. Repeated ZRQINIT control-frame flood must fail closed with ErrProtocol.
	zrqWire, _ := zproto.EncodeHeader(zproto.PositionHeader(zproto.ZHEX, zproto.ZRQINIT, 0), false)
	zrqFlood := bytes.Repeat(zrqWire, 20)
	_, err = zproto.NewReceiver(zproto.ReceiverOptions{
		MaxRetries: 2,
		OnFileOffer: func(_ context.Context, _ zproto.FileMeta) (zproto.FileDecision, error) {
			return zproto.FileDecision{Action: zproto.DecisionSkip}, nil
		},
	}).Receive(ctx, bytes.NewReader(zrqFlood), &bytes.Buffer{})
	if !errors.Is(err, zproto.ErrProtocol) {
		t.Fatalf("repeated ZRQINIT flood err = %v, want ErrProtocol", err)
	}
}

func TestZHexBareCRAndNoEOLBlockingPipe(t *testing.T) {
	// Verify ZHEX headers with no EOL, bare CR (0x0d), or bare CR8 (0x8d) decode
	// immediately on a blocking io.Pipe without stalling for IdleTimeout.
	variants := []struct {
		name string
		eol  []byte
	}{
		{name: "no_eol", eol: nil},
		{name: "bare_cr", eol: []byte{zproto.CR}},
		{name: "bare_cr8", eol: []byte{zproto.CR8}},
	}
	zrinitNoEOL := mustHex(t, "2a2a18423031303030303030323362653530")
	zfinNoEOL := mustHex(t, "2a2a18423038303030303030303030323264")

	for _, tc := range variants {
		t.Run(tc.name, func(t *testing.T) {
			assertNonBlockingZHexDecode(t, tc.name, append(bytes.Clone(zrinitNoEOL), tc.eol...))
			assertZFinEOLRoundTrip(t, tc.name, append(bytes.Clone(zfinNoEOL), tc.eol...))
		})
	}
}

func assertNonBlockingZHexDecode(t *testing.T, label string, wire []byte) {
	t.Helper()
	sr, sw := io.Pipe()
	rr, rw := io.Pipe()
	defer func() {
		_ = sr.Close()
		_ = sw.Close()
		_ = rr.Close()
		_ = rw.Close()
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	var decErr error
	_ = conc.RunWait(ctx, func(runCtx context.Context, n *conc.Nursery) error {
		if err := n.Go(func(_ context.Context) error {
			_, _ = sw.Write(wire)
			var ack [1]byte
			_, _ = rr.Read(ack[:])
			return nil
		}); err != nil {
			return err
		}
		return n.Go(func(gCtx context.Context) error {
			fs := zproto.NewFrameStream(sr, rw, nil, false)
			hdr, err := fs.ReadHeader(gCtx, 2*time.Second)
			if err != nil {
				decErr = err
			} else if hdr.Type != zproto.ZRINIT {
				decErr = errors.New("expected ZRINIT")
			}
			_, _ = rw.Write([]byte{'!'})
			return nil
		})
	})
	if decErr != nil {
		t.Fatalf("ZRINIT %s decode stalled/failed: %v", label, decErr)
	}
}

func assertZFinEOLRoundTrip(t *testing.T, label string, zfinWire []byte) {
	t.Helper()
	sr, sw := io.Pipe()
	rr, rw := io.Pipe()
	defer func() {
		_ = sr.Close()
		_ = sw.Close()
		_ = rr.Close()
		_ = rw.Close()
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	var rxErr, peerErr error
	_ = conc.RunWait(ctx, func(runCtx context.Context, n *conc.Nursery) error {
		if err := n.Go(func(gCtx context.Context) error {
			_, rxErr = zproto.NewReceiver(zproto.ReceiverOptions{
				IdleTimeout: 5 * time.Second,
				OnFileOffer: func(_ context.Context, _ zproto.FileMeta) (zproto.FileDecision, error) {
					return zproto.FileDecision{Action: zproto.DecisionSkip}, nil
				},
			}).Receive(gCtx, sr, rw)
			return nil
		}); err != nil {
			return err
		}
		return n.Go(func(gCtx context.Context) error {
			peerErr = runPeerZFinOnly(gCtx, rr, sw, zfinWire)
			return nil
		})
	})
	if rxErr != nil || peerErr != nil {
		t.Fatalf("ZFIN %s round-trip failed: rx=%v peer=%v", label, rxErr, peerErr)
	}
}

func runPeerZFinOnly(ctx context.Context, r io.Reader, w io.Writer, zfinWire []byte) error {
	fs := zproto.NewFrameStream(r, w, nil, false)
	if _, err := fs.ReadHeader(ctx, 2*time.Second); err != nil {
		return err
	}
	if _, err := w.Write(zfinWire); err != nil {
		return err
	}
	reply, err := fs.ReadHeader(ctx, 2*time.Second)
	if err != nil {
		return err
	}
	if reply.Type != zproto.ZFIN {
		return errors.New("expected ZFIN reply")
	}
	_, err = w.Write([]byte("OO"))
	return err
}

func TestOnUnconsumedAndWrapFileTransfer(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	c2r := newBufferedPipe()
	r2c := newBufferedPipe()
	defer func() { _ = c2r.Close(); _ = r2c.Close() }()

	var (
		unconsumed []byte
		wrapCount  int
		sinkBuf    = &memSink{}
		tailPrompt = "\r\nuser@host:~$ "
	)
	err := conc.RunWait(ctx, func(wCtx context.Context, n *conc.Nursery) error {
		if gErr := n.Go(func(sCtx context.Context) error {
			defer func() { _ = r2c.Close() }()
			s := zproto.NewSender(zproto.SenderOptions{})
			src := zproto.NewBytesSource(zproto.FileMeta{Name: "tail.txt", Size: 4, HasSize: true}, []byte("data"))
			if _, sErr := s.Send(sCtx, c2r, r2c, []zproto.SendSource{src}); sErr != nil {
				return sErr
			}
			_, wErr := io.WriteString(r2c, tailPrompt)
			return wErr
		}); gErr != nil {
			return gErr
		}
		rx := zproto.NewReceiver(zproto.ReceiverOptions{
			OnFileOffer: func(context.Context, zproto.FileMeta) (zproto.FileDecision, error) {
				return zproto.FileDecision{Action: zproto.DecisionAccept, Sink: sinkBuf}, nil
			},
			WrapFileTransfer: func(txCtx context.Context, _ zproto.FileMeta, fn func(context.Context) error) error {
				wrapCount++
				return fn(txCtx)
			},
			OnUnconsumed: func(rem []byte) {
				unconsumed = append(unconsumed, rem...)
			},
		})
		_, rErr := rx.Receive(wCtx, r2c, c2r)
		return rErr
	})
	if err != nil {
		t.Fatalf("round-trip failed: %v", err)
	}
	if wrapCount != 1 {
		t.Fatalf("expected WrapFileTransfer called once, got %d", wrapCount)
	}
	if string(sinkBuf.Bytes()) != "data" {
		t.Fatalf("received data mismatch: %q", sinkBuf.Bytes())
	}
	rest, _ := io.ReadAll(r2c)
	fullTail := string(unconsumed) + string(rest)
	if fullTail != tailPrompt {
		t.Fatalf("trailing prompt mismatch: got %q, want %q", fullTail, tailPrompt)
	}
}

func TestReceiver_SendCancelExactOnceOnPreZRPosCancelAndTimeout(t *testing.T) {
	t.Run("cancel_right_before_ZRPOS_write_sends_cancel_once", func(t *testing.T) {
		defer goleak.VerifyNone(t)
		r2c := newBufferedPipe()
		var outBuf bytes.Buffer
		defer func() { _ = r2c.Close() }()

		zfileHdr, _ := zproto.EncodeHeader(zproto.FlagHeader(zproto.ZBIN32, zproto.ZFILE, zproto.ZCBIN, 0, 0, 0), false)
		payload, _ := zproto.EncodeZFilePayload(zproto.FileMeta{Name: "x.bin", Size: 8, HasSize: true})
		_, _ = r2c.Write(zfileHdr)
		fs := zproto.NewFrameStream(r2c, r2c, nil, false)
		_ = fs.WriteSubpacket(context.Background(), payload, zproto.ZCRCW, true)

		rx := zproto.NewReceiver(zproto.ReceiverOptions{
			OnFileOffer: func(context.Context, zproto.FileMeta) (zproto.FileDecision, error) {
				return zproto.FileDecision{Action: zproto.DecisionAccept, Sink: &memSink{}}, nil
			},
			WrapFileTransfer: func(_ context.Context, _ zproto.FileMeta, fn func(context.Context) error) error {
				canceledCtx, cancel := context.WithCancel(context.Background())
				cancel()
				return fn(canceledCtx)
			},
		})
		_, err := rx.Receive(context.Background(), r2c, &outBuf)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		if got := bytes.Count(outBuf.Bytes(), zproto.CancelSequence()); got != 1 {
			t.Fatalf("expected exactly 1 CancelSequence written, got %d (raw=%x)", got, outBuf.Bytes())
		}
	})

	t.Run("handshake_timeout_sends_cancel_once", func(t *testing.T) {
		defer goleak.VerifyNone(t)
		r2c := newBufferedPipe()
		var outBuf bytes.Buffer
		defer func() { _ = r2c.Close() }()

		rx := zproto.NewReceiver(zproto.ReceiverOptions{
			HandshakeTimeout: 30 * time.Millisecond,
			RetryInterval:    15 * time.Millisecond,
			OnFileOffer: func(context.Context, zproto.FileMeta) (zproto.FileDecision, error) {
				return zproto.FileDecision{Action: zproto.DecisionSkip}, nil
			},
		})
		_, err := rx.Receive(context.Background(), r2c, &outBuf)
		if !errors.Is(err, zproto.ErrTimeout) {
			t.Fatalf("expected ErrTimeout, got %v", err)
		}
		if got := bytes.Count(outBuf.Bytes(), zproto.CancelSequence()); got != 1 {
			t.Fatalf("expected exactly 1 CancelSequence on timeout, got %d", got)
		}
	})
}

type flipOnceWriter struct {
	inner     io.Writer
	mu        sync.Mutex
	written   int
	triggerAt int
	flipped   bool
}

func (w *flipOnceWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	buf := bytes.Clone(p)
	if !w.flipped && w.written+len(buf) > w.triggerAt {
		pos := max(w.triggerAt-w.written, 0)
		buf[pos] ^= 0x01
		if buf[pos] == zproto.CAN {
			buf[pos] ^= 0x02
		}
		w.flipped = true
	}
	w.written += len(buf)
	w.mu.Unlock()
	return w.inner.Write(buf)
}

type corruptZCRCQWriter struct {
	inner     io.Writer
	mu        sync.Mutex
	corrupted bool
}

func (w *corruptZCRCQWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	buf := bytes.Clone(p)
	if !w.corrupted {
		if idx := bytes.Index(buf, []byte{zproto.ZDLE, zproto.ZCRCQ}); idx >= 0 {
			// Flip the ZDLE introducer before ZCRCQ so the receiver sees no subpacket
			// terminator and must recover via its shorter subpacket timeout -> ZRPOS.
			buf[idx] ^= 0x01
			w.corrupted = true
		}
	}
	w.mu.Unlock()
	return w.inner.Write(buf)
}

func TestReceiver_RecoverySuppressesFalseHeaderStormAndStaleZData(t *testing.T) {
	t.Run("escctl_payload_packed_with_false_headers_recovers_cleanly", func(t *testing.T) {
		defer goleak.VerifyNone(t)
		// Pack payload with *\x01, *\x02, *\x03 sequences that ESCCTL encodes as
		// 2a 18 41 (ZBIN), 2a 18 42 (ZHEX), 2a 18 43 (ZBIN32) inside subpacket data
		// (~300x denser than uniform random binary data).
		unit := append([]byte{'*', 0x01, '*', 0x02, '*', 0x03, 0x18, 0x0d, '@', '\r'}, bytes.Repeat([]byte("Z"), 54)...)
		payload := bytes.Repeat(unit, 1200) // ~76.8 KiB

		sToR := newBufferedPipe()
		rToS := newBufferedPipe()
		faultyW := &flipOnceWriter{inner: sToR, triggerAt: 5000}

		var zrposCount atomic.Int32
		zrposPrefix := []byte{zproto.ZPAD, zproto.ZPAD, zproto.ZDLE, zproto.ZHEX, '0', '9'}
		countingRToS := &callbackWriter{
			inner: rToS,
			onWrite: func(b []byte) {
				zrposCount.Add(int32(bytes.Count(b, zrposPrefix)))
			},
		}

		sink := &memSink{}
		var szErr, rzErr error
		_ = conc.RunWait(context.Background(), func(wCtx context.Context, n *conc.Nursery) error {
			_ = n.Go(func(gCtx context.Context) error {
				defer func() { _ = sToR.Close() }()
				src := zproto.NewBytesSource(zproto.FileMeta{Name: "storm.bin", Size: int64(len(payload)), HasSize: true}, payload)
				_, szErr = zproto.NewSender(zproto.SenderOptions{
					EscapeCtrlChars: true,
				}).Send(gCtx, rToS, faultyW, []zproto.SendSource{src})
				return nil
			})
			_ = n.Go(func(gCtx context.Context) error {
				defer func() { _ = rToS.Close() }()
				_, rzErr = zproto.NewReceiver(zproto.ReceiverOptions{
					EscapeCtrlChars: true,
					OnFileOffer: func(context.Context, zproto.FileMeta) (zproto.FileDecision, error) {
						return zproto.FileDecision{Action: zproto.DecisionAccept, Sink: sink}, nil
					},
				}).Receive(gCtx, sToR, countingRToS)
				return nil
			})
			return nil
		})
		if szErr != nil || rzErr != nil {
			t.Fatalf("ESCCTL recovery failed: sz=%v rz=%v (zrpos=%d)", szErr, rzErr, zrposCount.Load())
		}
		if !bytes.Equal(sink.Bytes(), payload) {
			t.Fatalf("received payload mismatch: got=%d want=%d", len(sink.Bytes()), len(payload))
		}
		if zrposCount.Load() > 4 {
			t.Fatalf("expected bounded ZRPOS count (no storm), got %d", zrposCount.Load())
		}
	})

	t.Run("endless_bad_headers_during_recovery_still_fail_closed", func(t *testing.T) {
		defer goleak.VerifyNone(t)
		zfileHdr, _ := zproto.EncodeHeader(zproto.FlagHeader(zproto.ZBIN32, zproto.ZFILE, zproto.ZCBIN, 0, 0, 0), false)
		zfilePayload, _ := zproto.EncodeZFilePayload(zproto.FileMeta{Name: "dos.bin", Size: 1024, HasSize: true})
		zfileSub, _ := zproto.EncodeSubpacket(zfilePayload, zproto.ZCRCW, true, false)
		zdataHdr, _ := zproto.EncodeHeader(zproto.PositionHeader(zproto.ZBIN32, zproto.ZDATA, 0), false)
		badSub, _ := zproto.EncodeSubpacket([]byte("abcd"), zproto.ZCRCG, true, false)
		badSub[len(badSub)-1] ^= 0xff // enter st.recovering = true

		// Flood corrupt ZBIN headers well past MaxRecoveryNoiseFrames * (MaxRetries + 1).
		badHdr := []byte{zproto.ZPAD, zproto.ZDLE, zproto.ZBIN, 0x0a, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00}
		var wire bytes.Buffer
		wire.Write(zfileHdr)
		wire.Write(zfileSub)
		wire.Write(zdataHdr)
		wire.Write(badSub)
		wire.Write(bytes.Repeat(badHdr, (zproto.MaxRecoveryNoiseFrames+2)*4))

		_, err := zproto.NewReceiver(zproto.ReceiverOptions{
			MaxRetries: 2,
			OnFileOffer: func(context.Context, zproto.FileMeta) (zproto.FileDecision, error) {
				return zproto.FileDecision{Action: zproto.DecisionAccept, Sink: &memSink{}}, nil
			},
		}).Receive(context.Background(), bytes.NewReader(wire.Bytes()), &bytes.Buffer{})
		if !errors.Is(err, zproto.ErrChecksum) {
			t.Fatalf("corrupt header flood during recovery expected ErrChecksum, got %v", err)
		}
	})
}

type callbackWriter struct {
	inner   io.Writer
	onWrite func([]byte)
}

func (w *callbackWriter) Write(p []byte) (int, error) {
	if w.onWrite != nil {
		w.onWrite(p)
	}
	return w.inner.Write(p)
}

func TestReceiver_SubpacketTerminatorBitFlipRecoversViaTimeoutZRPOS(t *testing.T) {
	t.Run("corrupted_ZCRCQ_terminator_recovers_before_sender_idle_timeout", func(t *testing.T) {
		defer goleak.VerifyNone(t)
		synctest.Test(t, func(st *testing.T) {
			clk := sim.NewSynctestClock()
			payload := bytes.Repeat([]byte("window-timeout-recovery-01234567"), 512) // 16 KiB
			sToR := newBufferedPipe()
			rToS := newBufferedPipe()
			corruptW := &corruptZCRCQWriter{inner: sToR}
			sink := &memSink{}

			var szErr, rzErr error
			_ = conc.RunWait(context.Background(), func(wCtx context.Context, n *conc.Nursery) error {
				_ = n.Go(func(gCtx context.Context) error {
					defer func() { _ = sToR.Close() }()
					src := zproto.NewBytesSource(zproto.FileMeta{Name: "win.bin", Size: int64(len(payload)), HasSize: true}, payload)
					_, szErr = zproto.NewSender(zproto.SenderOptions{
						Clock:           clk,
						EscapeCtrlChars: true,
						WindowSize:      4096,
						BlockSize:       512,
					}).Send(gCtx, rToS, corruptW, []zproto.SendSource{src})
					return nil
				})
				_ = n.Go(func(gCtx context.Context) error {
					defer func() { _ = rToS.Close() }()
					_, rzErr = zproto.NewReceiver(zproto.ReceiverOptions{
						Clock:           clk,
						EscapeCtrlChars: true,
						BufSize:         4096,
						OnFileOffer: func(context.Context, zproto.FileMeta) (zproto.FileDecision, error) {
							return zproto.FileDecision{Action: zproto.DecisionAccept, Sink: sink}, nil
						},
					}).Receive(gCtx, sToR, rToS)
					return nil
				})
				return nil
			})
			if szErr != nil || rzErr != nil {
				st.Fatalf("ZCRCQ terminator bit-flip recovery failed: sz=%v rz=%v", szErr, rzErr)
			}
			if !bytes.Equal(sink.Bytes(), payload) {
				st.Fatalf("recovered payload mismatch: got=%d want=%d", len(sink.Bytes()), len(payload))
			}
			if clk.PendingTimers() != 0 {
				st.Fatalf("leaked timers: %d", clk.PendingTimers())
			}
		})
	})

	t.Run("dead_sender_mid_subpacket_still_fails_closed_within_idle_timeout", func(t *testing.T) {
		defer goleak.VerifyNone(t)
		synctest.Test(t, func(st *testing.T) {
			clk := sim.NewSynctestClock()
			sToR := newBufferedPipe()
			defer func() { _ = sToR.Close() }()
			var outBuf bytes.Buffer

			zfileHdr, _ := zproto.EncodeHeader(zproto.FlagHeader(zproto.ZBIN32, zproto.ZFILE, zproto.ZCBIN, 0, 0, 0), false)
			zfilePayload, _ := zproto.EncodeZFilePayload(zproto.FileMeta{Name: "hang.bin", Size: 1024, HasSize: true})
			zfileSub, _ := zproto.EncodeSubpacket(zfilePayload, zproto.ZCRCW, true, false)
			zdataHdr, _ := zproto.EncodeHeader(zproto.PositionHeader(zproto.ZBIN32, zproto.ZDATA, 0), false)
			_, _ = sToR.Write(zfileHdr)
			_, _ = sToR.Write(zfileSub)
			_, _ = sToR.Write(zdataHdr)
			_, _ = sToR.Write([]byte("partial-subpacket-without-terminator"))

			start := clk.Now()
			_, err := zproto.NewReceiver(zproto.ReceiverOptions{
				Clock:         clk,
				IdleTimeout:   10 * time.Second,
				RetryInterval: 3 * time.Second,
				MaxRetries:    10,
				OnFileOffer: func(context.Context, zproto.FileMeta) (zproto.FileDecision, error) {
					return zproto.FileDecision{Action: zproto.DecisionAccept, Sink: &memSink{}}, nil
				},
			}).Receive(context.Background(), sToR, &outBuf)
			elapsed := clk.Since(start)
			if !errors.Is(err, zproto.ErrTimeout) {
				st.Fatalf("dead sender mid-subpacket expected ErrTimeout, got %v", err)
			}
			if elapsed > 11*time.Second {
				st.Fatalf("dead sender exceeded IdleTimeout bound: elapsed=%v", elapsed)
			}
			if got := bytes.Count(outBuf.Bytes(), zproto.CancelSequence()); got != 1 {
				st.Fatalf("expected exactly 1 CancelSequence on dead sender timeout, got %d", got)
			}
			if clk.PendingTimers() != 0 {
				st.Fatalf("leaked timers: %d", clk.PendingTimers())
			}
		})
	})
}
