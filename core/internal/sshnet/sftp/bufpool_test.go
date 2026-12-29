package sftp

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"runtime"
	"testing"

	"go.uber.org/goleak"

	"github.com/wentf9/xops-cli/core/conc"
	"github.com/wentf9/xops-cli/core/ports"
)

func TestFrameBufPool_SurvivesGCWithoutRealloc(t *testing.T) {
	var pool frameBufPool
	pool.init()

	s1 := pool.get(128)
	l1 := pool.get(maxChunkBytes)
	*s1 = append(*s1, 1, 2, 3)
	*l1 = append(*l1, 4, 5, 6)
	s1Addr := &(*s1)[:1][0]
	l1Addr := &(*l1)[:1][0]

	pool.put(s1)
	pool.put(l1)

	runtime.GC()
	runtime.GC()

	s2 := pool.get(128)
	l2 := pool.get(maxChunkBytes)
	if s2 != s1 || &(*s2)[:1][0] != s1Addr || len(*s2) != 0 || cap(*s2) != smallFrameBufCap {
		t.Fatalf("small buffer did not survive GC: got ptr=%p len=%d cap=%d, want ptr=%p", s2, len(*s2), cap(*s2), s1)
	}
	if l2 != l1 || &(*l2)[:1][0] != l1Addr || len(*l2) != 0 || cap(*l2) != largeFrameBufCap {
		t.Fatalf("large buffer did not survive GC: got ptr=%p len=%d cap=%d, want ptr=%p", l2, len(*l2), cap(*l2), l1)
	}
	pool.put(s2)
	pool.put(l2)

	smallAllocs := testing.AllocsPerRun(100, func() {
		bp := pool.get(128)
		pool.put(bp)
	})
	if smallAllocs != 0 {
		t.Fatalf("warm small get/put allocs = %.1f, want 0", smallAllocs)
	}
	largeAllocs := testing.AllocsPerRun(100, func() {
		bp := pool.get(maxChunkBytes)
		pool.put(bp)
	})
	if largeAllocs != 0 {
		t.Fatalf("warm large get/put allocs = %.1f, want 0", largeAllocs)
	}
}

func TestFrameBufPool_BoundedDropAndTierValidation(t *testing.T) {
	var pool frameBufPool
	pool.init()

	// 超出容量时非阻塞丢弃，不得阻塞或 panic。
	smalls := make([]*[]byte, smallFramePoolCap+8)
	for i := range smalls {
		smalls[i] = pool.get(smallFrameBufCap)
	}
	for _, bp := range smalls {
		pool.put(bp)
	}
	if got := len(pool.small); got != smallFramePoolCap {
		t.Fatalf("small freelist len = %d, want %d", got, smallFramePoolCap)
	}

	larges := make([]*[]byte, largeFramePoolCap+8)
	for i := range larges {
		larges[i] = pool.get(largeFrameBufCap)
	}
	for _, bp := range larges {
		pool.put(bp)
	}
	if got := len(pool.large); got != largeFramePoolCap {
		t.Fatalf("large freelist len = %d, want %d", got, largeFramePoolCap)
	}

	pool.drain()

	// 校验非标准/扩容/缩容/超限切片不会污染任一档位。
	var fresh frameBufPool
	fresh.init()
	grown := fresh.get(64)
	*grown = append(*grown, make([]byte, smallFrameBufCap+128)...)
	fresh.put(grown)

	shifted := fresh.get(smallFrameBufCap)
	*shifted = (*shifted)[1:1]
	fresh.put(shifted)

	oversized := fresh.get(largeFrameBufCap + 1024)
	fresh.put(oversized)

	if len(fresh.small) != 0 || len(fresh.large) != 0 {
		t.Fatalf("non-tier buffers polluted freelist: small=%d large=%d", len(fresh.small), len(fresh.large))
	}
}

func TestFrameBufPool_ZeroValueAndNilSafety(t *testing.T) {
	var nilPool *frameBufPool
	nilPool.init()
	nilPool.put(nil)
	nilPool.drain()
	if bp := nilPool.get(64); cap(*bp) != smallFrameBufCap {
		t.Fatalf("nil pool small cap = %d, want %d", cap(*bp), smallFrameBufCap)
	}
	if bp := nilPool.get(maxChunkBytes); cap(*bp) != largeFrameBufCap {
		t.Fatalf("nil pool large cap = %d, want %d", cap(*bp), largeFrameBufCap)
	}
	if bp := nilPool.get(largeFrameBufCap + 64); cap(*bp) < largeFrameBufCap+64 {
		t.Fatalf("nil pool oversized cap = %d", cap(*bp))
	}

	// 零值 frameBufPool 未调用 init() 时仍可安全复用、跨 GC 且可 drain。
	var zero frameBufPool
	zero.put(nil)
	bp := zero.get(maxChunkBytes)
	zero.put(bp)
	runtime.GC()
	if reused := zero.get(maxChunkBytes); reused != bp {
		t.Fatalf("zero-value pool did not reuse buffer across GC")
	}
	zero.put(bp)
	zero.drain()
	if len(zero.small) != 0 || len(zero.large) != 0 {
		t.Fatalf("zero-value drain left buffers: small=%d large=%d", len(zero.small), len(zero.large))
	}
	// drain 后再次 put 不得重新填充，get 不得 panic。
	zero.put(bp)
	if len(zero.small) != 0 || len(zero.large) != 0 {
		t.Fatalf("put after drain re-populated pool: small=%d large=%d", len(zero.small), len(zero.large))
	}
	if after := zero.get(maxChunkBytes); cap(*after) != largeFrameBufCap {
		t.Fatalf("get after drain cap = %d, want %d", cap(*after), largeFrameBufCap)
	}
}

func runPoolRaceWorker(pool *frameBufPool, worker int) error {
	for i := range 200 {
		bp := pool.get(poolRaceReqSize(worker + i))
		*bp = append(*bp, byte(i))
		if i == 100 && worker == 0 {
			pool.drain()
		}
		if i%25 == 0 {
			runtime.GC()
		}
		pool.put(bp)
	}
	return nil
}

func poolRaceReqSize(n int) int {
	switch n % 3 {
	case 0:
		return 128
	case 1:
		return maxChunkBytes
	default:
		return largeFrameBufCap + 64
	}
}

func TestFrameBufPool_ConcurrentGetPutDrainRace(t *testing.T) {
	defer goleak.VerifyNone(t)
	var pool frameBufPool

	err := conc.RunWait(context.Background(), func(_ context.Context, n *conc.Nursery) error {
		for worker := range 8 {
			w := worker
			if err := n.Go(func(context.Context) error {
				return runPoolRaceWorker(&pool, w)
			}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("RunWait: %v", err)
	}
	// 并发 drain 后所有后续/竞态 put 结束后滞留必为 0。
	if len(pool.small) != 0 || len(pool.large) != 0 {
		t.Fatalf("retained buffers after concurrent drain: small=%d large=%d", len(pool.small), len(pool.large))
	}
}

func serveWhiteboxReadSource(srvRW io.ReadWriteCloser, data []byte) {
	defer func() { _ = srvRW.Close() }()
	pt, _, rErr := readRawPacket(srvRW)
	if rErr != nil || pt != fxpInit {
		return
	}
	ver := appendWireUint32(nil, sftpProtocolVersion)
	pkt := make([]byte, 4+1+len(ver))
	binary.BigEndian.PutUint32(pkt[0:4], uint32(1+len(ver)))
	pkt[4] = fxpVersion
	copy(pkt[5:], ver)
	if writeFull(srvRW, pkt) != nil {
		return
	}
	for {
		pt, body, err := readRawPacket(srvRW)
		if err != nil || len(body) < 4 {
			return
		}
		reqID := binary.BigEndian.Uint32(body[:4])
		if pt != fxpRead {
			if writeWhiteboxOK(srvRW, reqID) != nil {
				return
			}
			continue
		}
		if writeWhiteboxReadReply(srvRW, reqID, body[4:], data) != nil {
			return
		}
	}
}

func writeWhiteboxReadReply(w io.Writer, reqID uint32, body, data []byte) error {
	rd := newWireReader(body)
	if _, err := rd.readBytes(); err != nil {
		return err
	}
	off, err := rd.readUint64()
	if err != nil {
		return err
	}
	want, err := rd.readUint32()
	if err != nil {
		return err
	}
	if off >= uint64(len(data)) {
		st := make([]byte, 4+1+4+4)
		binary.BigEndian.PutUint32(st[0:4], 9)
		st[4] = fxpStatus
		binary.BigEndian.PutUint32(st[5:9], reqID)
		binary.BigEndian.PutUint32(st[9:13], fxEOF)
		return writeFull(w, st)
	}
	end := min(off+uint64(want), uint64(len(data)))
	chunk := data[off:end]
	pkt := make([]byte, 4+1+4+4+len(chunk))
	binary.BigEndian.PutUint32(pkt[0:4], uint32(1+4+4+len(chunk)))
	pkt[4] = fxpData
	binary.BigEndian.PutUint32(pkt[5:9], reqID)
	binary.BigEndian.PutUint32(pkt[9:13], uint32(len(chunk)))
	copy(pkt[13:], chunk)
	return writeFull(w, pkt)
}

type gcTriggerWriter struct {
	dst    bytes.Buffer
	writes int
}

func (w *gcTriggerWriter) Write(p []byte) (int, error) {
	w.writes++
	if w.writes%2 == 0 {
		runtime.GC()
	}
	return w.dst.Write(p)
}

func snapshotPoolPtrs(ch chan *[]byte) map[*[]byte]struct{} {
	n := len(ch)
	bufs := make([]*[]byte, 0, n)
	ptrs := make(map[*[]byte]struct{}, n)
	for range n {
		select {
		case bp := <-ch:
			bufs = append(bufs, bp)
			ptrs[bp] = struct{}{}
		default:
		}
	}
	for _, bp := range bufs {
		ch <- bp
	}
	return ptrs
}

func TestClientClose_DrainsFrameBufPool(t *testing.T) {
	defer goleak.VerifyNone(t)
	cR, sW := io.Pipe()
	sR, cW := io.Pipe()
	cliRW := &whiteboxPipeRWC{r: cR, w: cW}
	srvRW := &whiteboxPipeRWC{r: sR, w: sW}

	// 8 个 256 KiB 分片 = 2 MiB，确保同时使用 small（请求）与 large（260 KiB 响应）两档缓冲池。
	payload := bytes.Repeat([]byte("sftp-gc-resistant-frame-pool-0123"), 64*1024)
	n, err := conc.NewNursery(context.Background())
	if err != nil {
		t.Fatalf("NewNursery: %v", err)
	}
	if err := n.Go(func(context.Context) error {
		serveWhiteboxReadSource(srvRW, payload)
		return nil
	}); err != nil {
		_ = n.Close()
		t.Fatalf("Nursery.Go: %v", err)
	}

	cli, err := OpenStream(context.Background(), cliRW, Config{MaxPacketSize: maxChunkBytes})
	if err != nil {
		_ = cliRW.Close()
		_ = n.Close()
		t.Fatalf("OpenStream: %v", err)
	}

	var firstDst bytes.Buffer
	got, err := cli.readHandlePipelined(
		context.Background(), []byte("h-read"), 0, &firstDst, int64(len(payload)), nil,
		ports.StreamTransferOptions{MaxInFlight: 8},
	)
	if err != nil || got != int64(len(payload)) || !bytes.Equal(firstDst.Bytes(), payload) {
		_ = cli.Close()
		_ = n.Close()
		t.Fatalf("first readHandlePipelined: got=%d err=%v", got, err)
	}

	// 活跃连接在多次 GC 后仍保留已回收的大/小帧缓冲，且二次传输期间触发 GC 仍继续复用原大帧缓冲。
	runtime.GC()
	runtime.GC()
	if len(cli.pool.large) == 0 || len(cli.pool.small) == 0 {
		_ = cli.Close()
		_ = n.Close()
		t.Fatalf("expected live client to retain pooled buffers across GC: small=%d large=%d", len(cli.pool.small), len(cli.pool.large))
	}
	beforePtrs := snapshotPoolPtrs(cli.pool.large)

	var secondDst gcTriggerWriter
	got2, err := cli.readHandlePipelined(
		context.Background(), []byte("h-read"), 0, &secondDst, int64(len(payload)), nil,
		ports.StreamTransferOptions{MaxInFlight: 8},
	)
	if err != nil || got2 != int64(len(payload)) || !bytes.Equal(secondDst.dst.Bytes(), payload) {
		_ = cli.Close()
		_ = n.Close()
		t.Fatalf("second readHandlePipelined: got=%d err=%v", got2, err)
	}
	afterPtrs := snapshotPoolPtrs(cli.pool.large)
	reused := 0
	for ptr := range afterPtrs {
		if _, ok := beforePtrs[ptr]; ok {
			reused++
		}
	}
	if reused == 0 {
		_ = cli.Close()
		_ = n.Close()
		t.Fatalf("expected large buffers to be reused across mid-transfer GC, before=%d after=%d reused=0", len(beforePtrs), len(afterPtrs))
	}

	if err := cli.Close(); err != nil {
		_ = n.Close()
		t.Fatalf("Client.Close: %v", err)
	}
	if err := n.Close(); err != nil {
		t.Fatalf("Nursery.Close: %v", err)
	}
	if len(cli.pool.large) != 0 || len(cli.pool.small) != 0 {
		t.Fatalf("expected Client.Close to drain all pooled buffers: small=%d large=%d", len(cli.pool.small), len(cli.pool.large))
	}
}
