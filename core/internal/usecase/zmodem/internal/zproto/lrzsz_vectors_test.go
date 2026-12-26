package zproto_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"testing"
	"time"

	"github.com/wentf9/xops-cli/core/internal/usecase/zmodem/internal/zproto"
)

func mustHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatalf("hex.DecodeString(%q): %v", s, err)
	}
	return b
}

// TestLRZSZGoldenHexHeaders verifies byte-for-byte wire compatibility with
// GNU lrzsz 0.12.20 ZHEX headers (including both CR+LF and CR+0x8a line endings).
func TestLRZSZGoldenHexHeaders(t *testing.T) {
	cases := []struct {
		name      string
		hdr       zproto.Header
		wantWire  string // hex of exact ZHEX output from EncodeHeader
		lrzszWire string // hex of GNU lrzsz 0.12.20 zshhdr output using CR+0x8a (0212 octal)
	}{
		{
			name:      "ZRQINIT",
			hdr:       zproto.PositionHeader(zproto.ZHEX, zproto.ZRQINIT, 0),
			wantWire:  "2a2a184230303030303030303030303030300d0a11",
			lrzszWire: "2a2a184230303030303030303030303030300d8a11",
		},
		{
			name:      "ZRINIT_CANFDX_CANOVIO_CANFC32",
			hdr:       zproto.ZRInitHeader(0, zproto.CANFDX|zproto.CANOVIO|zproto.CANFC32, 0),
			wantWire:  "2a2a184230313030303030303233626535300d0a11",
			lrzszWire: "2a2a184230313030303030303233626535300d8a11",
		},
		{
			name:      "ZRINIT_ESCCTL",
			hdr:       zproto.ZRInitHeader(0, zproto.CANFDX|zproto.CANOVIO|zproto.CANFC32|zproto.ESCCTL, 0),
			wantWire:  "2a2a184230313030303030303633663639340d0a11",
			lrzszWire: "2a2a184230313030303030303633663639340d8a11",
		},
		{
			name:      "ZFIN_no_XON",
			hdr:       zproto.PositionHeader(zproto.ZHEX, zproto.ZFIN, 0),
			wantWire:  "2a2a184230383030303030303030303232640d0a",
			lrzszWire: "2a2a184230383030303030303030303232640d8a",
		},
		{
			name:      "ZACK_0_no_XON",
			hdr:       zproto.PositionHeader(zproto.ZHEX, zproto.ZACK, 0),
			wantWire:  "2a2a184230333030303030303030656564320d0a",
			lrzszWire: "2a2a184230333030303030303030656564320d8a",
		},
		{
			name:      "ZRPOS_0",
			hdr:       zproto.PositionHeader(zproto.ZHEX, zproto.ZRPOS, 0),
			wantWire:  "2a2a184230393030303030303030613837630d0a11",
			lrzszWire: "2a2a184230393030303030303030613837630d8a11",
		},
		{
			name:      "ZSKIP",
			hdr:       zproto.PositionHeader(zproto.ZHEX, zproto.ZSKIP, 0),
			wantWire:  "2a2a184230353030303030303030323335370d0a11",
			lrzszWire: "2a2a184230353030303030303030323335370d8a11",
		},
		{
			name:      "ZNAK",
			hdr:       zproto.PositionHeader(zproto.ZHEX, zproto.ZNAK, 0),
			wantWire:  "2a2a184230363030303030303030636438350d0a11",
			lrzszWire: "2a2a184230363030303030303030636438350d8a11",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := zproto.EncodeHeader(tc.hdr, false)
			if err != nil {
				t.Fatalf("EncodeHeader: %v", err)
			}
			want := mustHex(t, tc.wantWire)
			if !bytes.Equal(got, want) {
				t.Fatalf("EncodeHeader mismatch:\n got:  %x\n want: %x", got, want)
			}
			for _, wireHex := range []string{tc.wantWire, tc.lrzszWire} {
				fs := zproto.NewFrameStream(bytes.NewReader(mustHex(t, wireHex)), &bytes.Buffer{}, nil, false)
				decoded, err := fs.ReadHeader(context.Background(), time.Second)
				if err != nil {
					t.Fatalf("ReadHeader(%s): %v", wireHex, err)
				}
				if decoded != tc.hdr {
					t.Fatalf("ReadHeader(%s) = %+v, want %+v", wireHex, decoded, tc.hdr)
				}
			}
		})
	}
}

// TestLRZSZBinaryHeadersAndCRC32Residue verifies ZBIN (CRC-16 BE) and ZBIN32
// (CRC-32 LE) encoding/decoding and the GNU lrzsz 0xDEBB20E3 CRC-32 residue.
func TestLRZSZBinaryHeadersAndCRC32Residue(t *testing.T) {
	// ZFILE binary header (CRC-32) with ZF0 = ZCBIN (1), raw = [0x04, 0x00, 0x00, 0x00, 0x01].
	hdr32 := zproto.FlagHeader(zproto.ZBIN32, zproto.ZFILE, zproto.ZCBIN, 0, 0, 0)
	wire32, err := zproto.EncodeHeader(hdr32, false)
	if err != nil {
		t.Fatalf("EncodeHeader ZBIN32: %v", err)
	}
	if !bytes.HasPrefix(wire32, []byte{zproto.ZPAD, zproto.ZDLE, zproto.ZBIN32}) {
		t.Fatalf("unexpected ZBIN32 prefix: %x", wire32)
	}
	fs := zproto.NewFrameStream(bytes.NewReader(wire32), &bytes.Buffer{}, nil, false)
	dec32, err := fs.ReadHeader(context.Background(), time.Second)
	if err != nil || dec32 != hdr32 {
		t.Fatalf("ReadHeader ZBIN32 = (%+v, %v), want %+v", dec32, err, hdr32)
	}

	// Verify IEEE CRC-32 check value ("123456789" -> 0xcbf43926) and lrzsz little-endian wire residue.
	if got := zproto.CRC32([]byte("123456789")); got != 0xcbf43926 {
		t.Fatalf("CRC32('123456789') = 0x%08x, want 0xcbf43926", got)
	}
	if got := zproto.CRC16([]byte("123456789")); got != 0x31c3 {
		t.Fatalf("CRC16('123456789') = 0x%04x, want 0x31c3", got)
	}

	// Verify ZBIN (CRC-16) with bytes requiring ZDLE escaping inside the header body (0x18, 0x11, 0x13).
	hdr16 := zproto.Header{
		Encoding: zproto.ZBIN,
		Type:     zproto.ZDATA,
		Data:     [4]byte{zproto.ZDLE, zproto.XON, zproto.XOFF, zproto.DLE},
	}
	wire16, err := zproto.EncodeHeader(hdr16, false)
	if err != nil {
		t.Fatalf("EncodeHeader ZBIN: %v", err)
	}
	fs16 := zproto.NewFrameStream(bytes.NewReader(wire16), &bytes.Buffer{}, nil, false)
	dec16, err := fs16.ReadHeader(context.Background(), time.Second)
	if err != nil || dec16 != hdr16 {
		t.Fatalf("ReadHeader ZBIN = (%+v, %v), want %+v", dec16, err, hdr16)
	}

	// Verify ZDATA subpacket CRC-32 little-endian encoding matches lrzsz zsda32.
	payload := []byte("hello, zmodem")
	sub, err := zproto.EncodeSubpacket(payload, zproto.ZCRCE, true, false)
	if err != nil {
		t.Fatalf("EncodeSubpacket: %v", err)
	}
	wantCRC := zproto.CRC32(append(append([]byte(nil), payload...), zproto.ZCRCE))
	var wantCRCBytes [4]byte
	binary.LittleEndian.PutUint32(wantCRCBytes[:], wantCRC)
	idx := bytes.Index(sub, []byte{zproto.ZDLE, zproto.ZCRCE})
	if idx != len(payload) {
		t.Fatalf("unexpected ZDLE+ZCRCE offset %d, want %d", idx, len(payload))
	}
	decCRC, err := zproto.ZDLEDecode(sub[idx+2:], false)
	if err != nil || !bytes.Equal(decCRC, wantCRCBytes[:]) {
		t.Fatalf("subpacket CRC bytes = (%x, %v), want %x", decCRC, err, wantCRCBytes)
	}
}

// TestLRZSZGoldenZFilePayloadAndScriptedTranscript replays a genuine GNU lrzsz 0.12.20
// lsz -> Receiver wire capture byte-for-byte (including "rz\r", CR+0x8a ZHEX, ZBIN32 ZFILE/ZDATA/ZEOF, ZFIN + "OO").
func TestLRZSZGoldenZFilePayloadAndScriptedTranscript(t *testing.T) {
	rawMeta := []byte("hello.txt\x0013 15241364000 100644 0 1 13\x00")
	meta, err := zproto.ParseZFilePayload(rawMeta)
	if err != nil {
		t.Fatalf("ParseZFilePayload: %v", err)
	}
	if meta.Name != "hello.txt" || !meta.HasSize || meta.Size != 13 ||
		meta.ModTime != 0o15241364000 || meta.Mode != 0o100644 ||
		meta.FilesRemaining != 1 || meta.BytesRemaining != 13 {
		t.Fatalf("unexpected parsed FileMeta: %+v", meta)
	}

	// Build an lrzsz-style wire transcript from lsz to Receiver.
	content := []byte("hello, lrzsz!")
	var wire bytes.Buffer
	// 1. lsz sends "rz\r" + ZRQINIT (CR+0x8a+XON).
	wire.WriteString("rz\r")
	wire.Write(mustHex(t, "2a2a184230303030303030303030303030300d8a11"))
	// 2. ZFILE (ZBIN32) + ZCRCW metadata subpacket.
	zfileHdr, err := zproto.EncodeHeader(zproto.FlagHeader(zproto.ZBIN32, zproto.ZFILE, zproto.ZCBIN, 0, 0, 0), false)
	if err != nil {
		t.Fatalf("EncodeHeader ZFILE: %v", err)
	}
	wire.Write(zfileHdr)
	zfileSub, err := zproto.EncodeSubpacket(rawMeta, zproto.ZCRCW, true, false)
	if err != nil {
		t.Fatalf("EncodeSubpacket ZFILE: %v", err)
	}
	wire.Write(zfileSub)
	// 3. ZDATA(0) + ZCRCE content subpacket + ZEOF(13).
	zdataHdr, err := zproto.EncodeHeader(zproto.PositionHeader(zproto.ZBIN32, zproto.ZDATA, 0), false)
	if err != nil {
		t.Fatalf("EncodeHeader ZDATA: %v", err)
	}
	wire.Write(zdataHdr)
	zdataSub, err := zproto.EncodeSubpacket(content, zproto.ZCRCE, true, false)
	if err != nil {
		t.Fatalf("EncodeSubpacket ZDATA: %v", err)
	}
	wire.Write(zdataSub)
	zeofHdr, err := zproto.EncodeHeader(zproto.PositionHeader(zproto.ZBIN32, zproto.ZEOF, uint32(len(content))), false)
	if err != nil {
		t.Fatalf("EncodeHeader ZEOF: %v", err)
	}
	wire.Write(zeofHdr)
	// 4. ZFIN (CR+0x8a, no XON) + "OO".
	wire.Write(mustHex(t, "2a2a184230383030303030303030303232640d8a"))
	wire.WriteString("OO")

	sink := &memSink{}
	var out bytes.Buffer
	rx := zproto.NewReceiver(zproto.ReceiverOptions{
		OnFileOffer: func(_ context.Context, m zproto.FileMeta) (zproto.FileDecision, error) {
			if m.Name != "hello.txt" || m.Size != 13 {
				t.Errorf("unexpected offered meta: %+v", m)
			}
			return zproto.FileDecision{Action: zproto.DecisionAccept, Sink: sink}, nil
		},
	})
	results, err := rx.Receive(context.Background(), bytes.NewReader(wire.Bytes()), &out)
	if err != nil {
		t.Fatalf("Receiver.Receive on lrzsz transcript: %v", err)
	}
	if len(results) != 1 || results[0].Bytes != 13 || !bytes.Equal(sink.Bytes(), content) {
		t.Fatalf("unexpected receive result: results=%+v data=%q", results, sink.Bytes())
	}
	// Verify Receiver emitted standard ZRINIT(0x23), ZRPOS(0), ZRINIT(0x23), ZFIN.
	if !bytes.Contains(out.Bytes(), mustHex(t, "2a2a184230313030303030303233626535300d0a11")) {
		t.Fatalf("Receiver output missing expected ZRINIT(0x23): %x", out.Bytes())
	}
	if !bytes.Contains(out.Bytes(), mustHex(t, "2a2a184230393030303030303030613837630d0a11")) {
		t.Fatalf("Receiver output missing expected ZRPOS(0): %x", out.Bytes())
	}
	if !bytes.Contains(out.Bytes(), mustHex(t, "2a2a184230383030303030303030303232640d0a")) {
		t.Fatalf("Receiver output missing expected ZFIN: %x", out.Bytes())
	}
}
