package sftp

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"sync/atomic"
	"testing"

	"go.uber.org/goleak"

	"github.com/wentf9/xops-cli/core/conc"
	"github.com/wentf9/xops-cli/core/ports"
)

func TestFrameBufPool_TiersAndPutSafety(t *testing.T) {
	var pool frameBufPool
	pool.put(nil)

	s1 := pool.get(64)
	if cap(*s1) != smallFrameBufCap || len(*s1) != 0 {
		t.Fatalf("small tier = (len=%d cap=%d), want (0, %d)", len(*s1), cap(*s1), smallFrameBufCap)
	}
	*s1 = append(*s1, "abc"...)
	pool.put(s1)

	s2 := pool.get(smallFrameBufCap)
	if cap(*s2) != smallFrameBufCap || len(*s2) != 0 {
		t.Fatalf("small tier reuse = (len=%d cap=%d), want (0, %d)", len(*s2), cap(*s2), smallFrameBufCap)
	}
	// 扩容至非标准容量后 put 必须丢弃，不得污染 small 档。
	*s2 = append(*s2, make([]byte, smallFrameBufCap+128)...)
	pool.put(s2)

	l1 := pool.get(smallFrameBufCap + 1)
	if cap(*l1) != largeFrameBufCap || len(*l1) != 0 {
		t.Fatalf("large tier = (len=%d cap=%d), want (0, %d)", len(*l1), cap(*l1), largeFrameBufCap)
	}
	pool.put(l1)

	big := pool.get(largeFrameBufCap + 1024)
	if cap(*big) < largeFrameBufCap+1024 || len(*big) != 0 {
		t.Fatalf("oversized tier cap=%d, want >= %d", cap(*big), largeFrameBufCap+1024)
	}
	pool.put(big)
}

func TestPipelineWindow_Boundaries(t *testing.T) {
	var c Client
	cases := []struct {
		name     string
		reqMax   int
		override int
		want     int
	}{
		{"limits_255k_auto", 255 * 1024, 0, 16},
		{"limits_256k_auto", 256 * 1024, 0, 16},
		{"limits_128k_auto", 128 * 1024, 0, 32},
		{"limits_64k_auto", 64 * 1024, 0, 64},
		{"legacy_32k_auto", 32 * 1024, 0, 64},
		{"tiny_4k_auto", 4 * 1024, 0, 64},
		{"zero_reqmax_clamped", 0, 0, 64},
		{"negative_override_auto", 256 * 1024, -5, 16},
		{"override_one", 32 * 1024, 1, 1},
		{"override_mid", 32 * 1024, 12, 12},
		{"override_above_max", 32 * 1024, 128, 64},
	}
	for _, tc := range cases {
		if got := c.pipelineWindow(tc.reqMax, tc.override); got != tc.want {
			t.Errorf("%s: pipelineWindow(%d, %d) = %d, want %d", tc.name, tc.reqMax, tc.override, got, tc.want)
		}
	}
}

func TestBoundedPipelineWindow_OverflowAndBoundaries(t *testing.T) {
	var c Client
	cases := []struct {
		name     string
		stepMax  int
		override int
		length   int64
		want     int
	}{
		{"max_int64_256k_no_overflow", 256 * 1024, 0, math.MaxInt64, 16},
		{"max_int64_32k_no_overflow", 32 * 1024, 0, math.MaxInt64, 64},
		{"max_int64_minus1_256k", 256 * 1024, 0, math.MaxInt64 - 1, 16},
		{"max_int64_override_8", 4 * 1024, 8, math.MaxInt64, 8},
		{"max_int64_step_1", 1, 8, math.MaxInt64, 8},
		{"length_1_single_pkt", 4096, 0, 1, 1},
		{"exact_1_pkt", 4096, 0, 4096, 1},
		{"exact_1_pkt_plus_1", 4096, 0, 4097, 2},
		{"exact_3_pkts", 4096, 0, 4096 * 3, 3},
		{"eof_driven_negative_length", 32 * 1024, 0, -1, 64},
	}
	for _, tc := range cases {
		if got := c.boundedPipelineWindow(tc.stepMax, tc.override, tc.length); got != tc.want {
			t.Errorf("%s: boundedPipelineWindow(%d, %d, %d) = %d, want %d", tc.name, tc.stepMax, tc.override, tc.length, got, tc.want)
		}
	}
}

type zeroProgressReader struct{}

func (zeroProgressReader) Read([]byte) (int, error) { return 0, nil }

type errAfterBytesReader struct {
	data []byte
	err  error
	done bool
}

func (r *errAfterBytesReader) Read(p []byte) (int, error) {
	if r.done {
		return 0, r.err
	}
	r.done = true
	n := copy(p, r.data)
	return n, r.err
}

func TestReadUpTo_Guards(t *testing.T) {
	buf := make([]byte, 32)
	if _, _, err := readUpTo(zeroProgressReader{}, buf); !errors.Is(err, io.ErrNoProgress) {
		t.Fatalf("zeroProgressReader err = %v, want io.ErrNoProgress", err)
	}
	// 底层 reader 主动返回 io.ErrUnexpectedEOF 不得被误判为正常 EOF。
	rd := &errAfterBytesReader{data: []byte("abc"), err: io.ErrUnexpectedEOF}
	n, eof, err := readUpTo(rd, buf)
	if n != 3 || eof || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("errAfterBytesReader = (%d, %v, %v), want (3, false, ErrUnexpectedEOF)", n, eof, err)
	}
}

type whiteboxPipeRWC struct {
	r *io.PipeReader
	w *io.PipeWriter
}

func (p *whiteboxPipeRWC) Read(b []byte) (int, error)  { return p.r.Read(b) }
func (p *whiteboxPipeRWC) Write(b []byte) (int, error) { return p.w.Write(b) }
func (p *whiteboxPipeRWC) Close() error {
	_ = p.w.Close()
	return p.r.Close()
}

func serveWhiteboxWriteSink(srvRW io.ReadWriteCloser, received *bytes.Buffer) {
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
		if pt == fxpWrite {
			if err := consumeWhiteboxWrite(body[4:], received); err != nil {
				return
			}
		}
		if writeWhiteboxOK(srvRW, reqID) != nil {
			return
		}
	}
}

func consumeWhiteboxWrite(body []byte, received *bytes.Buffer) error {
	rd := newWireReader(body)
	if _, err := rd.readBytes(); err != nil {
		return err
	}
	off, err := rd.readUint64()
	if err != nil {
		return err
	}
	data, err := rd.readBytes()
	if err != nil {
		return err
	}
	if int(off) != received.Len() {
		return io.ErrShortWrite
	}
	received.Write(data)
	return nil
}

func writeWhiteboxOK(w io.Writer, reqID uint32) error {
	st := make([]byte, 4+1+4+4)
	binary.BigEndian.PutUint32(st[0:4], 9)
	st[4] = fxpStatus
	binary.BigEndian.PutUint32(st[5:9], reqID)
	binary.BigEndian.PutUint32(st[9:13], fxOK)
	return writeFull(w, st)
}

func TestWriteHandlePipelined_EOFDrivenMode(t *testing.T) {
	defer goleak.VerifyNone(t)
	cR, sW := io.Pipe()
	sR, cW := io.Pipe()
	cliRW := &whiteboxPipeRWC{r: cR, w: cW}
	srvRW := &whiteboxPipeRWC{r: sR, w: sW}

	var received bytes.Buffer
	n, err := conc.NewNursery(context.Background())
	if err != nil {
		t.Fatalf("NewNursery: %v", err)
	}
	if err := n.Go(func(context.Context) error {
		serveWhiteboxWriteSink(srvRW, &received)
		return nil
	}); err != nil {
		_ = n.Close()
		t.Fatalf("Nursery.Go: %v", err)
	}

	cli, err := OpenStream(context.Background(), cliRW, Config{MaxPacketSize: 4096})
	if err != nil {
		_ = cliRW.Close()
		_ = n.Close()
		t.Fatalf("OpenStream: %v", err)
	}
	defer func() {
		_ = cli.Close()
		_ = n.Close()
	}()

	payload := bytes.Repeat([]byte("eof-driven-payload-"), 1500)
	var progressTotal atomic.Int64
	confirmed, err := cli.writeHandlePipelined(
		context.Background(), []byte("h-eof"), 0, bytes.NewReader(payload), -1, nil,
		ports.StreamTransferOptions{MaxInFlight: 8, OnProgress: func(d int64) { progressTotal.Add(d) }},
	)
	if err != nil {
		t.Fatalf("writeHandlePipelined EOF-driven: %v", err)
	}
	if confirmed != int64(len(payload)) || progressTotal.Load() != int64(len(payload)) || !bytes.Equal(received.Bytes(), payload) {
		t.Fatalf("EOF-driven mismatch: confirmed=%d progress=%d recv=%d want=%d", confirmed, progressTotal.Load(), received.Len(), len(payload))
	}
	if PendingCountForTest(cli) != 0 {
		t.Fatalf("pending leak: %d", PendingCountForTest(cli))
	}

	// EOF-driven 模式下 reader 主动返回 io.ErrUnexpectedEOF 须原样透传失败。
	badRd := &errAfterBytesReader{data: []byte("partial"), err: io.ErrUnexpectedEOF}
	if _, err := cli.writeHandlePipelined(context.Background(), []byte("h-eof"), 0, badRd, -1, nil, ports.StreamTransferOptions{}); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("expected io.ErrUnexpectedEOF from broken reader, got %v", err)
	}
	if PendingCountForTest(cli) != 0 || !cli.IsAlive() {
		t.Fatalf("expected alive=true pending=0, got alive=%v pending=%d", cli.IsAlive(), PendingCountForTest(cli))
	}
}
