package engine_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"math/rand/v2"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/wentf9/xops-cli/core/conc"
	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/domain/execution"
	"github.com/wentf9/xops-cli/core/domain/inventory"
	"github.com/wentf9/xops-cli/core/domain/netaddr"
	"github.com/wentf9/xops-cli/core/domain/option"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	"github.com/wentf9/xops-cli/core/domain/plan"
	"github.com/wentf9/xops-cli/core/domain/secret"
	"github.com/wentf9/xops-cli/core/domain/security"
	domzmodem "github.com/wentf9/xops-cli/core/domain/zmodem"
	"github.com/wentf9/xops-cli/core/events"
	"github.com/wentf9/xops-cli/core/internal/gate"
	"github.com/wentf9/xops-cli/core/internal/pool"
	"github.com/wentf9/xops-cli/core/internal/sim"
	ucsess "github.com/wentf9/xops-cli/core/internal/usecase/session"
	uczmodem "github.com/wentf9/xops-cli/core/internal/usecase/zmodem"
	"github.com/wentf9/xops-cli/core/ports"
)

const (
	dstZModemPAD    byte = '*'
	dstZModemDLE    byte = 0x18
	dstZModemBIN32  byte = 'C'
	dstZModemHEX    byte = 'B'
	dstZModemCRCW   byte = 'k'
	dstZModemRUB0   byte = 'l'
	dstZModemRUB1   byte = 'm'
	dstZModemBS     byte = 0x08
	dstZModemCR     byte = 0x0d
	dstZModemLF     byte = 0x0a
	dstZModemDLECtl byte = 0x10
	dstZModemXON    byte = 0x11
	dstZModemXOFF   byte = 0x13
	dstZModemCAN    byte = 0x18
	dstZModemDEL    byte = 0x7f

	dstZModemTypeZRQINIT byte = 0
	dstZModemTypeZRINIT  byte = 1
	dstZModemTypeZFILE   byte = 4
	dstZModemTypeZFIN    byte = 8

	dstZModemCANFDX  byte = 0x01
	dstZModemCANOVIO byte = 0x02
	dstZModemCANFC32 byte = 0x20
	dstZModemZCBIN   byte = 1

	dstDefaultZModemSeeds = 48
)

func newDSTPCGRand(seed uint64) *rand.Rand {
	return rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
}

func resolveZModemDSTSeeds(t *testing.T, offset uint64, maxBatchSeeds int, pinned ...uint64) []uint64 {
	t.Helper()
	if raw := os.Getenv("XOPS_DST_SEED"); raw != "" {
		v, err := strconv.ParseUint(raw, 10, 64)
		if err != nil {
			t.Fatalf("invalid XOPS_DST_SEED=%q: %v", raw, err)
		}
		return []uint64{v}
	}
	n := dstDefaultZModemSeeds
	if raw := os.Getenv("XOPS_DST_SEEDS"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v <= 0 {
			t.Fatalf("invalid XOPS_DST_SEEDS=%q", raw)
		}
		n = v
	}
	if maxBatchSeeds > 0 && n > maxBatchSeeds {
		n = maxBatchSeeds
	}
	seeds := make([]uint64, 0, n+len(pinned))
	seen := make(map[uint64]struct{}, n+len(pinned))
	for _, s := range pinned {
		if _, dup := seen[s]; !dup {
			seen[s] = struct{}{}
			seeds = append(seeds, s)
		}
	}
	for i := range n {
		s := offset + uint64(i) + 1
		if _, dup := seen[s]; !dup {
			seen[s] = struct{}{}
			seeds = append(seeds, s)
		}
	}
	return seeds
}

// --- Minimal ZMODEM wire codec helpers for DST fault injection & hostile frame synthesis ---

func dstCRC16(data []byte) uint16 {
	var crc uint16
	for _, b := range data {
		crc ^= uint16(b) << 8
		for range 8 {
			if crc&0x8000 != 0 {
				crc = (crc << 1) ^ 0x1021
			} else {
				crc <<= 1
			}
		}
	}
	return crc
}

func dstEncodeHexHeader(typ byte, data [4]byte) []byte {
	const hexDigits = "0123456789abcdef"
	raw := [5]byte{typ, data[0], data[1], data[2], data[3]}
	crc := dstCRC16(raw[:])
	out := make([]byte, 0, 21)
	out = append(out, dstZModemPAD, dstZModemPAD, dstZModemDLE, dstZModemHEX)
	for _, b := range raw {
		out = append(out, hexDigits[b>>4], hexDigits[b&0x0f])
	}
	hi, lo := byte(crc>>8), byte(crc)
	out = append(out, hexDigits[hi>>4], hexDigits[hi&0x0f], hexDigits[lo>>4], hexDigits[lo&0x0f])
	out = append(out, dstZModemCR, dstZModemLF)
	if typ != dstZModemTypeZFIN {
		out = append(out, dstZModemXON)
	}
	return out
}

func dstZRQInitBytes() []byte {
	return dstEncodeHexHeader(dstZModemTypeZRQINIT, [4]byte{})
}

func dstZRInitBytes(bufSize uint16, useCRC32 bool) []byte {
	var data [4]byte
	binary.LittleEndian.PutUint16(data[0:2], bufSize)
	zf0 := dstZModemCANFDX | dstZModemCANOVIO
	if useCRC32 {
		zf0 |= dstZModemCANFC32
	}
	data[3] = zf0
	return dstEncodeHexHeader(dstZModemTypeZRINIT, data)
}

func dstAppendZDLE(dst []byte, b byte, last *byte) []byte {
	needs := false
	switch b {
	case dstZModemDLE, dstZModemDLECtl, dstZModemDLECtl | 0x80,
		dstZModemXON, dstZModemXON | 0x80, dstZModemXOFF, dstZModemXOFF | 0x80,
		dstZModemCR, dstZModemCR | 0x80, dstZModemDEL, dstZModemDEL | 0x80:
		needs = true
	default:
		needs = (b & 0x60) == 0
	}
	if !needs {
		*last = b
		return append(dst, b)
	}
	var esc byte
	switch b {
	case dstZModemDEL:
		esc = dstZModemRUB0
	case dstZModemDEL | 0x80:
		esc = dstZModemRUB1
	default:
		esc = b ^ 0x40
	}
	*last = esc
	return append(dst, dstZModemDLE, esc)
}

func dstEncodeBin32Header(typ byte, data [4]byte) []byte {
	raw := [5]byte{typ, data[0], data[1], data[2], data[3]}
	crc := crc32.ChecksumIEEE(raw[:])
	out := make([]byte, 0, 24)
	out = append(out, dstZModemPAD, dstZModemDLE, dstZModemBIN32)
	var last byte
	for _, b := range raw {
		out = dstAppendZDLE(out, b, &last)
	}
	for shift := range 4 {
		out = dstAppendZDLE(out, byte(crc>>(uint(shift)*8)), &last)
	}
	return out
}

func dstEncodeSubpacket32(data []byte, frameEnd byte) []byte {
	out := make([]byte, 0, len(data)+len(data)/16+16)
	var last byte
	for _, b := range data {
		out = dstAppendZDLE(out, b, &last)
	}
	out = append(out, dstZModemDLE, frameEnd)
	last = frameEnd
	h := crc32.NewIEEE()
	_, _ = h.Write(data)
	_, _ = h.Write([]byte{frameEnd})
	sum := h.Sum32()
	for shift := range 4 {
		out = dstAppendZDLE(out, byte(sum>>(uint(shift)*8)), &last)
	}
	return out
}

func dstEncodeHostileZFileFrame(rawName string, size int64) []byte {
	var payload bytes.Buffer
	payload.WriteString(rawName)
	payload.WriteByte(0)
	fmt.Fprintf(&payload, "%d 0 100644 0 1 %d", size, size)
	payload.WriteByte(0)
	hdr := dstEncodeBin32Header(dstZModemTypeZFILE, [4]byte{0, 0, 0, dstZModemZCBIN})
	sub := dstEncodeSubpacket32(payload.Bytes(), dstZModemCRCW)
	return append(hdr, sub...)
}

func dstCancelSequence() []byte {
	out := make([]byte, 19)
	for i := range 8 {
		out[i] = dstZModemCAN
	}
	for i := 8; i < 18; i++ {
		out[i] = dstZModemBS
	}
	return out
}

func dstDecodeHexNibble(b byte) (byte, bool) {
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

func dstStripZRInitCRC32(chunk []byte) []byte {
	prefix := []byte{dstZModemPAD, dstZModemPAD, dstZModemDLE, dstZModemHEX, '0', '1'}
	idx := bytes.Index(chunk, prefix)
	if idx < 0 {
		return chunk
	}
	out := bytes.Clone(chunk)
	pos := 0
	for pos+18 <= len(out) {
		rel := bytes.Index(out[pos:], prefix)
		if rel < 0 {
			break
		}
		start := pos + rel
		if start+18 > len(out) {
			break
		}
		if raw, ok := dstParseHex5(out[start+4 : start+14]); ok {
			raw[4] &^= dstZModemCANFC32
			dstWriteHex5AndCRC(out[start+4:start+18], raw)
		}
		pos = start + 18
	}
	return out
}

func dstParseHex5(hexBytes []byte) ([5]byte, bool) {
	var raw [5]byte
	for i := range 5 {
		hi, ok1 := dstDecodeHexNibble(hexBytes[i*2])
		lo, ok2 := dstDecodeHexNibble(hexBytes[i*2+1])
		if !ok1 || !ok2 {
			return raw, false
		}
		raw[i] = (hi << 4) | lo
	}
	return raw, true
}

func dstWriteHex5AndCRC(dst []byte, raw [5]byte) {
	const hexDigits = "0123456789abcdef"
	for i, b := range raw {
		dst[i*2] = hexDigits[b>>4]
		dst[i*2+1] = hexDigits[b&0x0f]
	}
	crc := dstCRC16(raw[:])
	hi, lo := byte(crc>>8), byte(crc)
	dst[10], dst[11] = hexDigits[hi>>4], hexDigits[hi&0x0f]
	dst[12], dst[13] = hexDigits[lo>>4], hexDigits[lo&0x0f]
}

// --- Channel-backed synctest-safe fault-injecting wire pipe ---

type dstBitFlipEvent struct {
	offset int64
	burst  int
	mask   byte
	fired  bool
}

type dstWirePipeOptions struct {
	maxFragBytes   int
	fragRNG        *rand.Rand
	forceCRC16     bool
	flips          []dstBitFlipEvent
	abortAtByte    int64 // > 0: send CancelSequence + EOF once total written reaches this offset
	pauseAtByte    int64 // > 0: pause reads after pauseAtByte until pauseRelease is closed
	pauseRelease   <-chan struct{}
	onPauseReached func()
	recordWrites   bool
}

type dstWirePipe struct {
	chunks    chan []byte
	closed    chan struct{}
	closeOnce sync.Once
	opts      dstWirePipeOptions

	readMu        sync.Mutex
	rem           []byte
	readTotal     int64
	pauseFired    bool
	activeReaders atomic.Int32
	maxReaders    atomic.Int32

	writeMu      sync.Mutex
	writtenTotal int64
	abortedWire  bool
	writeLog     []byte
}

func newDSTWirePipe(opts dstWirePipeOptions) *dstWirePipe {
	return &dstWirePipe{
		chunks: make(chan []byte, 512),
		closed: make(chan struct{}),
		opts:   opts,
	}
}

func (p *dstWirePipe) Write(data []byte) (int, error) {
	if len(data) == 0 {
		return 0, nil
	}
	select {
	case <-p.closed:
		return 0, io.ErrClosedPipe
	default:
	}

	out, shouldAbort := p.transformWrite(data)
	if len(out) > 0 {
		if err := p.enqueueChunk(out); err != nil {
			return 0, err
		}
	}
	if shouldAbort {
		_ = p.enqueueChunk(dstCancelSequence())
		_ = p.Close()
		return len(data), nil
	}
	return len(data), nil
}

func (p *dstWirePipe) transformWrite(data []byte) ([]byte, bool) {
	p.writeMu.Lock()
	defer p.writeMu.Unlock()

	if p.abortedWire {
		return nil, false
	}
	if p.opts.recordWrites {
		p.writeLog = append(p.writeLog, data...)
	}
	buf := bytes.Clone(data)
	if p.opts.forceCRC16 {
		buf = dstStripZRInitCRC32(buf)
	}
	startOff := p.writtenTotal
	endOff := startOff + int64(len(buf))

	p.applyBitFlipsLocked(buf, startOff, endOff)

	shouldAbort := false
	if p.opts.abortAtByte > 0 && endOff >= p.opts.abortAtByte {
		keep := max(int(p.opts.abortAtByte-startOff), 0)
		if keep < len(buf) {
			buf = buf[:keep]
		}
		p.abortedWire = true
		shouldAbort = true
	}
	p.writtenTotal += int64(len(buf))
	return buf, shouldAbort
}

func (p *dstWirePipe) applyBitFlipsLocked(buf []byte, startOff, endOff int64) {
	for i := range p.opts.flips {
		ev := &p.opts.flips[i]
		if ev.fired || ev.offset < startOff || ev.offset >= endOff {
			continue
		}
		ev.fired = true
		pos := int(ev.offset - startOff)
		burst := max(ev.burst, 1)
		for k := 0; k < burst && pos+k < len(buf); k++ {
			flipped := buf[pos+k] ^ ev.mask
			if flipped == dstZModemCAN {
				flipped ^= 0x02
			}
			buf[pos+k] = flipped
		}
	}
}

func (p *dstWirePipe) enqueueChunk(chunk []byte) error {
	select {
	case <-p.closed:
		return io.ErrClosedPipe
	case p.chunks <- chunk:
		return nil
	}
}

func (p *dstWirePipe) Read(dst []byte) (int, error) {
	return p.ReadContext(context.Background(), dst)
}

func (p *dstWirePipe) ReadContext(ctx context.Context, dst []byte) (int, error) {
	if ctx == nil {
		return 0, ports.ErrNilContext
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if len(dst) == 0 {
		return 0, nil
	}
	p.trackReaderEnter()
	defer p.trackReaderLeave()

	if err := p.maybeWaitPause(ctx); err != nil {
		return 0, err
	}
	if n := p.popRemainder(dst); n > 0 {
		return n, nil
	}
	select {
	case chunk := <-p.chunks:
		return p.consumeChunk(dst, chunk), nil
	default:
	}
	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	case chunk := <-p.chunks:
		return p.consumeChunk(dst, chunk), nil
	case <-p.closed:
		select {
		case chunk := <-p.chunks:
			return p.consumeChunk(dst, chunk), nil
		default:
			return 0, io.EOF
		}
	}
}

func (p *dstWirePipe) maybeWaitPause(ctx context.Context) error {
	if p.opts.pauseAtByte <= 0 || p.opts.pauseRelease == nil {
		return nil
	}
	p.readMu.Lock()
	shouldPause := !p.pauseFired && p.readTotal >= p.opts.pauseAtByte
	if shouldPause {
		p.pauseFired = true
	}
	p.readMu.Unlock()
	if !shouldPause {
		return nil
	}
	if p.opts.onPauseReached != nil {
		p.opts.onPauseReached()
	}
	select {
	case <-p.opts.pauseRelease:
		return nil
	case <-p.closed:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *dstWirePipe) nextFragCap(dstLen int) int {
	if p.opts.maxFragBytes <= 0 || p.opts.fragRNG == nil {
		return dstLen
	}
	frag := 1 + p.opts.fragRNG.IntN(p.opts.maxFragBytes)
	return min(dstLen, frag)
}

func (p *dstWirePipe) popRemainder(dst []byte) int {
	p.readMu.Lock()
	defer p.readMu.Unlock()
	if len(p.rem) == 0 {
		return 0
	}
	lim := p.nextFragCap(len(dst))
	n := copy(dst[:lim], p.rem)
	p.rem = p.rem[n:]
	p.readTotal += int64(n)
	return n
}

func (p *dstWirePipe) consumeChunk(dst, chunk []byte) int {
	p.readMu.Lock()
	defer p.readMu.Unlock()
	lim := p.nextFragCap(len(dst))
	n := copy(dst[:lim], chunk)
	if n < len(chunk) {
		p.rem = chunk[n:]
	}
	p.readTotal += int64(n)
	return n
}

func (p *dstWirePipe) Close() error {
	p.closeOnce.Do(func() { close(p.closed) })
	return nil
}

func (p *dstWirePipe) WriteLogLen() int {
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	return len(p.writeLog)
}

func (p *dstWirePipe) WriteLogRange(start, end int) []byte {
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	if start < 0 {
		start = 0
	}
	if end > len(p.writeLog) {
		end = len(p.writeLog)
	}
	if start >= end {
		return nil
	}
	return bytes.Clone(p.writeLog[start:end])
}

func (p *dstWirePipe) MaxConcurrentReaders() int32 {
	return p.maxReaders.Load()
}

func (p *dstWirePipe) trackReaderEnter() {
	cur := p.activeReaders.Add(1)
	for {
		prev := p.maxReaders.Load()
		if cur <= prev || p.maxReaders.CompareAndSwap(prev, cur) {
			return
		}
	}
}

func (p *dstWirePipe) trackReaderLeave() {
	p.activeReaders.Add(-1)
}

// dstPlainPipeReader hides ports.ContextReader so BufferedContextReader exercises
// its persistent pump goroutine in inline SSH relay tests.
type dstPlainPipeReader struct {
	inner *dstWirePipe
}

func (r *dstPlainPipeReader) Read(p []byte) (int, error) {
	return r.inner.Read(p)
}

// --- Deterministic strict terminal, interaction, file picker & session doubles ---

type dstStdinOwnershipTracker struct {
	active        atomic.Int32
	maxConcurrent atomic.Int32
	inRawMode     atomic.Bool
	rawEntries    atomic.Int32
	cookedViol    atomic.Bool
}

func (s *dstStdinOwnershipTracker) enter(expectRaw bool) {
	if s.inRawMode.Load() != expectRaw {
		s.cookedViol.Store(true)
	}
	cur := s.active.Add(1)
	for {
		prev := s.maxConcurrent.Load()
		if cur <= prev || s.maxConcurrent.CompareAndSwap(prev, cur) {
			return
		}
	}
}

func (s *dstStdinOwnershipTracker) leave() {
	s.active.Add(-1)
}

type dstStrictTermPort struct {
	tracker     *dstStdinOwnershipTracker
	mu          sync.Mutex
	outBuf      bytes.Buffer
	inCh        chan []byte
	resizeCh    chan ports.TerminalSize
	onWriteFn   func(rawEntry int32, chunk []byte)
	onRawExitFn func(rawEntry int32)
}

func newDSTStrictTermPort(tracker *dstStdinOwnershipTracker) *dstStrictTermPort {
	if tracker == nil {
		tracker = &dstStdinOwnershipTracker{}
	}
	return &dstStrictTermPort{
		tracker:  tracker,
		inCh:     make(chan []byte, 64),
		resizeCh: make(chan ports.TerminalSize, 8),
	}
}

func (p *dstStrictTermPort) SetOnWrite(fn func(rawEntry int32, chunk []byte)) {
	p.mu.Lock()
	p.onWriteFn = fn
	p.mu.Unlock()
}

func (p *dstStrictTermPort) SetOnRawExit(fn func(rawEntry int32)) {
	p.mu.Lock()
	p.onRawExitFn = fn
	p.mu.Unlock()
}

func (p *dstStrictTermPort) PushKey(data []byte) {
	select {
	case p.inCh <- bytes.Clone(data):
	default:
	}
}

func (p *dstStrictTermPort) Output() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.outBuf.String()
}

func (p *dstStrictTermPort) IsInteractive() bool { return true }
func (p *dstStrictTermPort) Size() (ports.TerminalSize, error) {
	return ports.NewTerminalSize(80, 24)
}
func (p *dstStrictTermPort) CanSuspendProcessGroup() (security.Verdict, error) {
	return security.VerdictDeny, nil
}
func (p *dstStrictTermPort) WrapCancelableStdin(_ context.Context, src io.Reader, fn func(io.Reader) error) error {
	return fn(src)
}

func (p *dstStrictTermPort) WithRawTerminal(ctx context.Context, fn func(term ports.TerminalHandle) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	entry := p.tracker.rawEntries.Add(1)
	p.tracker.inRawMode.Store(true)
	err := fn(&dstStrictTermHandle{port: p, entry: entry})
	p.tracker.inRawMode.Store(false)
	p.mu.Lock()
	onExit := p.onRawExitFn
	p.mu.Unlock()
	if onExit != nil {
		onExit(entry)
	}
	return err
}

type dstStrictTermHandle struct {
	port  *dstStrictTermPort
	entry int32
}

func (h *dstStrictTermHandle) Read(b []byte) (int, error) {
	data, ok := <-h.port.inCh
	if !ok {
		return 0, io.EOF
	}
	return copy(b, data), nil
}

func (h *dstStrictTermHandle) Write(b []byte) (int, error) {
	h.port.mu.Lock()
	_, _ = h.port.outBuf.Write(b)
	cb := h.port.onWriteFn
	h.port.mu.Unlock()
	if cb != nil {
		cb(h.entry, b)
	}
	return len(b), nil
}

func (h *dstStrictTermHandle) Size() (ports.TerminalSize, error) {
	return ports.NewTerminalSize(80, 24)
}

func (h *dstStrictTermHandle) ResizeEvents() <-chan ports.TerminalSize {
	return h.port.resizeCh
}

func (h *dstStrictTermHandle) Relay(
	ctx context.Context,
	remoteIn io.Writer,
	remoteOut io.Reader,
	onResize func(context.Context, ports.TerminalSize) error,
) error {
	h.port.tracker.enter(true)
	defer h.port.tracker.leave()

	return conc.RunScoped(ctx, func(scopeCtx context.Context, n *conc.Nursery) error {
		if err := n.Go(func(c context.Context) error { return h.pumpKeys(c, remoteIn) }); err != nil {
			return err
		}
		if onResize != nil {
			if err := n.Go(func(c context.Context) error { return h.pumpResizes(c, onResize) }); err != nil {
				return err
			}
		}
		return h.drainRemoteOut(scopeCtx, remoteOut)
	})
}

func (h *dstStrictTermHandle) pumpKeys(ctx context.Context, remoteIn io.Writer) error {
	for {
		select {
		case <-ctx.Done():
			return nil
		case chunk, ok := <-h.port.inCh:
			if !ok {
				return nil
			}
			if _, wErr := remoteIn.Write(chunk); wErr != nil {
				return wErr
			}
		}
	}
}

func (h *dstStrictTermHandle) pumpResizes(ctx context.Context, onResize func(context.Context, ports.TerminalSize) error) error {
	for {
		select {
		case <-ctx.Done():
			return nil
		case sz, ok := <-h.port.resizeCh:
			if !ok {
				return nil
			}
			if rErr := onResize(ctx, sz); rErr != nil {
				return rErr
			}
		}
	}
}

func (h *dstStrictTermHandle) drainRemoteOut(ctx context.Context, remoteOut io.Reader) error {
	buf := make([]byte, 4096)
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		nr, rErr := remoteOut.Read(buf)
		if nr > 0 {
			_, _ = h.Write(buf[:nr])
		}
		if rErr != nil {
			if errors.Is(rErr, io.EOF) {
				return nil
			}
			return rErr
		}
	}
}

type dstInlineInteraction struct {
	tracker *dstStdinOwnershipTracker
	mu      sync.Mutex
	handler func(ctx context.Context, req ports.TextPromptRequest) (string, error)
}

func (i *dstInlineInteraction) SetHandler(fn func(ctx context.Context, req ports.TextPromptRequest) (string, error)) {
	i.mu.Lock()
	i.handler = fn
	i.mu.Unlock()
}

func (i *dstInlineInteraction) CanInteract() bool { return true }
func (i *dstInlineInteraction) Confirm(context.Context, ports.ConfirmRequest) (security.Verdict, error) {
	return security.VerdictDeny, ports.ErrUnsupported
}
func (i *dstInlineInteraction) PromptSecret(context.Context, ports.SecretPromptRequest, func(*secret.SecretBox) error) error {
	return ports.ErrUnsupported
}
func (i *dstInlineInteraction) PromptText(ctx context.Context, req ports.TextPromptRequest) (string, error) {
	if i.tracker != nil {
		i.tracker.enter(false)
		defer i.tracker.leave()
	}
	i.mu.Lock()
	fn := i.handler
	i.mu.Unlock()
	if fn == nil {
		return "y", nil
	}
	return fn(ctx, req)
}

type dstInlinePicker struct {
	tracker *dstStdinOwnershipTracker
	mu      sync.Mutex
	handler func(ctx context.Context, req ports.FilePickerRequest) (ports.FilePickerResult, error)
}

func (p *dstInlinePicker) SetHandler(fn func(ctx context.Context, req ports.FilePickerRequest) (ports.FilePickerResult, error)) {
	p.mu.Lock()
	p.handler = fn
	p.mu.Unlock()
}

func (p *dstInlinePicker) Capabilities() ports.FilePickerCaps {
	return ports.FilePickerCaps{Prompt: true}
}

func (p *dstInlinePicker) PickFiles(ctx context.Context, req ports.FilePickerRequest) (ports.FilePickerResult, error) {
	if p.tracker != nil {
		p.tracker.enter(false)
		defer p.tracker.leave()
	}
	p.mu.Lock()
	fn := p.handler
	p.mu.Unlock()
	if fn == nil {
		return algebraic.Zero[ports.FilePickerResult](), ports.ErrInteractionCanceled
	}
	return fn(ctx, req)
}

// --- Deterministic RemoteSession & Dialer for inline relay and remote rz/sz DST ---

type dstRemoteSessionRunner func(ctx context.Context, cmd string, remoteIn *dstWirePipe, remoteOut *dstWirePipe, remoteErr *dstWirePipe) int32

type dstZModemDialer struct {
	inOpts      dstWirePipeOptions
	outOpts     dstWirePipeOptions
	plainOut    bool
	run         dstRemoteSessionRunner
	dialCount   atomic.Int64
	mu          sync.Mutex
	lastSession *dstZModemSession
}

func (d *dstZModemDialer) DialHop(_ context.Context, hop plan.HopSpec, dig plan.HopDigest, _ ports.TransportConn) (ports.TransportConn, error) {
	d.dialCount.Add(1)
	c := &dstZModemConn{dialer: d, dig: dig, ep: hop.Endpoint()}
	c.alive.Store(true)
	return c, nil
}

func (d *dstZModemDialer) LastSession() *dstZModemSession {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.lastSession
}

type dstZModemConn struct {
	dialer *dstZModemDialer
	dig    plan.HopDigest
	ep     netaddr.Endpoint
	alive  atomic.Bool
}

func (c *dstZModemConn) HopDigest() plan.HopDigest           { return c.dig }
func (c *dstZModemConn) Endpoint() netaddr.Endpoint          { return c.ep }
func (c *dstZModemConn) IsAlive() bool                       { return c.alive.Load() }
func (c *dstZModemConn) SendKeepalive(context.Context) error { return nil }
func (c *dstZModemConn) Close() error                        { c.alive.Store(false); return nil }
func (c *dstZModemConn) OpenRemoteFS(context.Context) (ports.RemoteFSPort, error) {
	return nil, ports.ErrUnsupported
}
func (c *dstZModemConn) DialTCP(context.Context, netaddr.HostPort) (net.Conn, error) {
	return nil, ports.ErrUnsupported
}
func (c *dstZModemConn) ListenTCP(context.Context, string) (net.Listener, error) {
	return nil, ports.ErrUnsupported
}
func (c *dstZModemConn) DialStreamLocal(context.Context, pathalg.RemotePath) (net.Conn, error) {
	return nil, ports.ErrUnsupported
}
func (c *dstZModemConn) ListenStreamLocal(context.Context, pathalg.RemotePath) (net.Listener, error) {
	return nil, ports.ErrUnsupported
}
func (c *dstZModemConn) OpenTUN(context.Context, ports.TUNSpec) (io.ReadWriteCloser, error) {
	return nil, ports.ErrUnsupported
}

func (c *dstZModemConn) OpenSession(context.Context) (ports.RemoteSession, error) {
	s := &dstZModemSession{
		dialer: c.dialer,
		inP:    newDSTWirePipe(c.dialer.inOpts),
		outP:   newDSTWirePipe(c.dialer.outOpts),
		errP:   newDSTWirePipe(dstWirePipeOptions{}),
		doneCh: make(chan struct{}),
	}
	c.dialer.mu.Lock()
	c.dialer.lastSession = s
	c.dialer.mu.Unlock()
	return s, nil
}

type dstZModemSession struct {
	dialer    *dstZModemDialer
	inP       *dstWirePipe
	outP      *dstWirePipe
	errP      *dstWirePipe
	doneCh    chan struct{}
	nursery   *conc.Nursery
	closeOnce sync.Once
	mu        sync.Mutex
	outcome   execution.ExecutionOutcome
	started   bool
}

func (s *dstZModemSession) StdinPipe() (io.WriteCloser, error) { return s.inP, nil }
func (s *dstZModemSession) StdoutPipe() (io.Reader, error) {
	if s.dialer.plainOut {
		return &dstPlainPipeReader{inner: s.outP}, nil
	}
	return s.outP, nil
}
func (s *dstZModemSession) StderrPipe() (io.Reader, error)                      { return s.errP, nil }
func (s *dstZModemSession) ResizePTY(context.Context, ports.TerminalSize) error { return nil }
func (s *dstZModemSession) Signal(context.Context, string) error                { return nil }
func (s *dstZModemSession) StartSubsystem(context.Context, string, ports.ExecStreams) error {
	return ports.ErrUnsupported
}

func (s *dstZModemSession) Start(ctx context.Context, cmd execution.CommandPlan, _ ports.ExecStreams) error {
	return s.startRun(ctx, cmd.Command())
}

func (s *dstZModemSession) StartShell(ctx context.Context, _ ports.ExecStreams) error {
	return s.startRun(ctx, "")
}

func (s *dstZModemSession) startRun(ctx context.Context, cmd string) error {
	n, err := conc.NewNursery(context.WithoutCancel(ctx))
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.nursery = n
	s.started = true
	s.mu.Unlock()
	return n.Go(func(runCtx context.Context) error {
		defer func() {
			_ = s.outP.Close()
			_ = s.errP.Close()
			close(s.doneCh)
		}()
		code := int32(0)
		if s.dialer.run != nil {
			code = s.dialer.run(runCtx, cmd, s.inP, s.outP, s.errP)
		}
		out, _ := execution.NewOutcomeCompleted(execution.NewExitCode(code), false)
		s.mu.Lock()
		s.outcome = out
		s.mu.Unlock()
		return nil
	})
}

func (s *dstZModemSession) Wait(ctx context.Context) (execution.ExecutionOutcome, error) {
	select {
	case <-s.doneCh:
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.outcome, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (s *dstZModemSession) Close() error {
	s.closeOnce.Do(func() {
		s.mu.Lock()
		n := s.nursery
		started := s.started
		s.mu.Unlock()
		if n != nil {
			n.Cancel(context.Canceled)
		}
		_ = s.inP.Close()
		_ = s.outP.Close()
		_ = s.errP.Close()
		if started && n != nil {
			_ = n.Wait()
		}
	})
	return nil
}

// --- Shared filesystem, plan, and payload helpers ---

func dstBuildTargetPlan(host string) (plan.SealedConnectionPlan, error) {
	ch, err := netaddr.ParseCanonicalHost(host)
	if err != nil {
		return algebraic.Zero[plan.SealedConnectionPlan](), err
	}
	ep, err := netaddr.NewEndpoint(ch, 22)
	if err != nil {
		return algebraic.Zero[plan.SealedConnectionPlan](), err
	}
	u, err := option.ParseUsername("ops")
	if err != nil {
		return algebraic.Zero[plan.SealedConnectionPlan](), err
	}
	auth, err := inventory.NewAuthAgent(algebraic.None[inventory.AgentSpec]())
	if err != nil {
		return algebraic.Zero[plan.SealedConnectionPlan](), err
	}
	unset := option.UnsetOptionLayer()
	cliLayer := unset.WithServerAliveInterval(algebraic.ZeroDuration())
	eff, err := option.ResolveEffectivePolicy(option.OriginManaged, ep, cliLayer, unset, unset, unset)
	if err != nil {
		return algebraic.Zero[plan.SealedConnectionPlan](), err
	}
	hop, err := plan.NewHopSpecFromAuth(0, "zm-dst-node", u, auth, eff)
	if err != nil {
		return algebraic.Zero[plan.SealedConnectionPlan](), err
	}
	return plan.SealConnectionPlan(hop)
}

func dstListDirNames(scopedFS ports.ScopedRootFS, dir pathalg.LocalDir) ([]string, error) {
	var names []string
	err := scopedFS.WithRoot(dir, func(root ports.RootHandle) error {
		entries, rErr := root.ReadDir(algebraic.None[pathalg.LocalRootedDest]())
		if rErr != nil {
			return rErr
		}
		for _, e := range entries {
			names = append(names, e.Name())
		}
		return nil
	})
	return names, err
}

func dstAssertNoOrphanPartFiles(scopedFS ports.ScopedRootFS, dir pathalg.LocalDir) error {
	names, err := dstListDirNames(scopedFS, dir)
	if err != nil {
		return fmt.Errorf("list dir %s: %w", dir, err)
	}
	for _, name := range names {
		if strings.HasPrefix(name, ".xops-zmodem-") || strings.HasSuffix(name, ".part") {
			return fmt.Errorf("orphan staging file leaked in %s: %q (all=%v)", dir, name, names)
		}
	}
	return nil
}

func dstWriteScopedFile(scopedFS ports.ScopedRootFS, dir pathalg.LocalDir, name string, data []byte) error {
	if err := scopedFS.EnsureRoot(dir, 0o755); err != nil {
		return err
	}
	dest, err := pathalg.ParseLocalRootedDest(name)
	if err != nil {
		return err
	}
	return scopedFS.WithRoot(dir, func(root ports.RootHandle) error {
		return root.AtomicReplace(dest, 0o644, func(w io.Writer) error {
			_, wErr := w.Write(data)
			return wErr
		})
	})
}

func dstReadScopedFile(scopedFS ports.ScopedRootFS, dir pathalg.LocalDir, name string) ([]byte, error) {
	dest, err := pathalg.ParseLocalRootedDest(name)
	if err != nil {
		return nil, err
	}
	limits, err := ports.NewReadLimits(1 << 20)
	if err != nil {
		return nil, err
	}
	var out []byte
	err = scopedFS.WithRoot(dir, func(root ports.RootHandle) error {
		var rErr error
		out, rErr = root.ReadAllBounded(dest, limits)
		return rErr
	})
	return out, err
}

func dstAdversarialPayload(rng *rand.Rand, targetLen int) []byte {
	if targetLen <= 0 {
		return nil
	}
	buf := make([]byte, targetLen)
	for i := range buf {
		buf[i] = byte(rng.Uint32())
	}
	hazards := [][]byte{
		{0x18, 0x18, 0x18, 0x18, 0x18},
		[]byte("\r~."),
		[]byte("@\r"),
		[]byte("\r@"),
		{0x00, 0x03, 0x08, 0x10, 0x11, 0x13, 0x18, 0x7f, 0x8a, 0x8d, 0x90, 0x91, 0x93, 0x98, 0xff},
		dstZRQInitBytes(),
	}
	for _, hz := range hazards {
		if len(hz) <= len(buf) {
			pos := rng.IntN(len(buf) - len(hz) + 1)
			copy(buf[pos:], hz)
		}
	}
	return buf
}

func dstNewZModemSessionStack(
	clk ports.Clock,
	rng *sim.SeededRand,
	profile gate.PolicyProfileKind,
	dialer ports.DialerPort,
	termPort ports.TerminalPort,
	inter ports.InteractionPort,
	picker ports.FilePickerPort,
	zmCfg domzmodem.Config,
	approvalThreshold security.RiskLevel,
) (
	*sim.SimAuditCluster,
	*sim.SimAuditSink,
	*gate.Gate,
	*pool.Pool,
	*sim.SimScopedRootFS,
	*sim.SimOperatorReadFS,
	*uczmodem.Service,
	*ucsess.Service,
	func(),
	error,
) {
	bus, err := events.NewSystemBus(events.SystemBusConfig{DefaultSubscriberBuffer: 64})
	if err != nil {
		return nil, nil, nil, nil, nil, nil, nil, nil, nil, err
	}
	auditClust := sim.NewSimAuditCluster()
	auditSink, err := auditClust.NewSinkFromEntropy(rng.Fork())
	if err != nil {
		bus.Close()
		return nil, nil, nil, nil, nil, nil, nil, nil, nil, err
	}
	p, err := pool.NewPool(context.Background(), pool.PoolConfig{
		Dialer:  dialer,
		Clock:   clk,
		Entropy: rng.Fork(),
		Bus:     bus,
	})
	if err != nil {
		_ = auditSink.Close()
		bus.Close()
		return nil, nil, nil, nil, nil, nil, nil, nil, nil, err
	}
	pol, err := gate.NewGuardrailPolicy(gate.GuardrailPolicySpec{ApprovalThreshold: approvalThreshold})
	if err != nil {
		_ = p.Close()
		_ = auditSink.Close()
		bus.Close()
		return nil, nil, nil, nil, nil, nil, nil, nil, nil, err
	}
	g, err := gate.NewGate(gate.GateConfig{
		Profile:   profile,
		Policy:    pol,
		AuditSink: auditSink,
		Clock:     clk,
		Entropy:   rng.Fork(),
		SystemBus: bus,
		OnHalt:    func(info gate.HaltInfo) { p.GateHalted(info.Cause()) },
	})
	if err != nil {
		_ = p.Close()
		_ = auditSink.Close()
		bus.Close()
		return nil, nil, nil, nil, nil, nil, nil, nil, nil, err
	}
	scopedFS := sim.NewSimScopedRootFS(clk)
	readFS := sim.NewSimOperatorReadFS()
	zmSvc, err := uczmodem.NewService(uczmodem.ServiceConfig{
		Gate:           g,
		Pool:           p,
		Clock:          clk,
		Entropy:        rng.Fork(),
		ScopedFS:       scopedFS,
		OperatorReadFS: readFS,
		Terminal:       termPort,
		Interaction:    inter,
		FilePicker:     picker,
		SystemBus:      bus,
		DefaultConfig:  zmCfg,
	})
	if err != nil {
		_ = p.Close()
		_ = auditSink.Close()
		bus.Close()
		return nil, nil, nil, nil, nil, nil, nil, nil, nil, err
	}
	sessSvc, err := ucsess.NewService(ucsess.ServiceConfig{
		Gate:          g,
		Pool:          p,
		Clock:         clk,
		Terminal:      termPort,
		ZModemFactory: zmSvc,
	})
	if err != nil {
		_ = p.Close()
		_ = auditSink.Close()
		bus.Close()
		return nil, nil, nil, nil, nil, nil, nil, nil, nil, err
	}
	cleanup := func() {
		_ = p.Close()
		bus.Close()
		_ = auditSink.Close()
	}
	return auditClust, auditSink, g, p, scopedFS, readFS, zmSvc, sessSvc, cleanup, nil
}
