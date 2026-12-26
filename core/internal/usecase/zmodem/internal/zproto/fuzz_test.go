package zproto_test

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/wentf9/xops-cli/core/internal/usecase/zmodem/internal/zproto"
)

func FuzzDecodeFrame(f *testing.F) {
	f.Add([]byte("**\x18B00000000000000\r\n\x11"))
	f.Add([]byte("**\x18B0100000023be50\r\n\x11"))
	f.Add([]byte("**\x18B0800000000022d\r\n"))
	f.Add([]byte("*\x18A\x04\x00\x00\x00\x01\x99\x27"))
	f.Add([]byte("*\x18C\x04\x00\x00\x00\x01\xaa\xbb\xcc\xdd"))
	f.Add([]byte("\x18\x18\x18\x18\x18"))
	f.Add([]byte("hello\x18h\x00\x00"))
	f.Add([]byte("hello\x18i\x00\x00\x00\x00"))

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 4096 {
			data = data[:4096]
		}
		ctx := context.Background()
		for _, esc := range []bool{false, true} {
			fs := zproto.NewFrameStream(bytes.NewReader(data), &bytes.Buffer{}, nil, esc)
			_, _ = fs.ReadHeader(ctx, time.Second)
			fsSub16 := zproto.NewFrameStream(bytes.NewReader(data), &bytes.Buffer{}, nil, esc)
			_, _, _ = fsSub16.ReadSubpacket(ctx, false, 1024, time.Second)
			fsSub32 := zproto.NewFrameStream(bytes.NewReader(data), &bytes.Buffer{}, nil, esc)
			_, _, _ = fsSub32.ReadSubpacket(ctx, true, 1024, time.Second)
		}
	})
}

func FuzzDetector(f *testing.F) {
	f.Add([]byte("hello world ** prompt$ "), uint8(1))
	f.Add([]byte("rz\r**\x18B00000000000000\r\n\x11"), uint8(1))
	f.Add([]byte("rz waiting.**\x18B0100000023be50\r\n\x11tail"), uint8(3))
	f.Add([]byte("*\x18B0100000022be50*\x18B00000000000000"), uint8(2))
	f.Add([]byte("*\x18\x18\x18\x18\x18"), uint8(1))
	f.Add([]byte("**\x18B0800000000022d\r\n"), uint8(4))

	f.Fuzz(func(t *testing.T, data []byte, step uint8) {
		if len(data) > 2048 {
			data = data[:2048]
		}
		chunkSize := int(step%16) + 1
		d := zproto.NewDetector(zproto.DetectorOptions{})
		var out []byte
		triggered := false
		for off := 0; off < len(data); off += chunkSize {
			end := min(off+chunkSize, len(data))
			det := d.Feed(data[off:end])
			out = append(out, det.Passthrough...)
			if det.Trigger != zproto.TriggerNone {
				triggered = true
				if det.Header.Type != zproto.ZRQINIT && det.Header.Type != zproto.ZRINIT {
					t.Fatalf("unexpected trigger header type: %v", det.Header.Type)
				}
				break
			}
		}
		if !triggered {
			out = append(out, d.Flush()...)
			if !bytes.Equal(out, data) {
				t.Fatalf("Detector lost or altered non-trigger bytes:\n in:  %x\n out: %x", data, out)
			}
		}
	})
}

func FuzzParseZFilePayload(f *testing.F) {
	f.Add([]byte("hello.txt\x0013 15241364000 100644 0 1 13\x00"))
	f.Add([]byte("onlyname.bin\x00"))
	f.Add([]byte("\x00123\x00"))
	f.Add([]byte("bad.txt\x00-5\x00"))
	f.Add([]byte("no_nul_at_all"))

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > zproto.MaxZFilePayloadBytes+64 {
			data = data[:zproto.MaxZFilePayloadBytes+64]
		}
		meta, err := zproto.ParseZFilePayload(data)
		if err != nil {
			return
		}
		if meta.Name == "" {
			t.Fatalf("ParseZFilePayload accepted empty name")
		}
		if meta.HasSize && meta.Size < 0 {
			t.Fatalf("ParseZFilePayload accepted negative size %d", meta.Size)
		}
		reenc, err := zproto.EncodeZFilePayload(meta)
		if err != nil {
			t.Fatalf("EncodeZFilePayload(%+v): %v", meta, err)
		}
		meta2, err := zproto.ParseZFilePayload(reenc)
		if err != nil {
			t.Fatalf("re-parse failed: %v", err)
		}
		if meta2.Name != meta.Name || meta2.HasSize != meta.HasSize || meta2.Size != meta.Size {
			t.Fatalf("ZFILE round-trip mismatch: got %+v, want %+v", meta2, meta)
		}
	})
}

func FuzzZDLERoundTrip(f *testing.F) {
	f.Add([]byte{0x00, 0x0d, 0x40, 0x0d, 0x10, 0x11, 0x13, 0x18, 0x18, 0x18, 0x18, 0x18, 0x7f, 0xff})
	f.Add([]byte("@\r@\x8d\r@\x90\x91\x93"))

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 2048 {
			data = data[:2048]
		}
		for _, esc := range []bool{false, true} {
			enc := zproto.ZDLEEncode(data, esc)
			if bytes.Contains(enc, []byte{zproto.ZDLE, zproto.ZDLE}) {
				t.Fatalf("ZDLEEncode(esc=%v) emitted adjacent CAN bytes on %x", esc, data)
			}
			dec, err := zproto.ZDLEDecode(enc, esc)
			if err != nil {
				t.Fatalf("ZDLEDecode(esc=%v) failed: %v", esc, err)
			}
			if !bytes.Equal(dec, data) {
				t.Fatalf("ZDLE round-trip mismatch (esc=%v): got %x, want %x", esc, dec, data)
			}
		}
	})
}
