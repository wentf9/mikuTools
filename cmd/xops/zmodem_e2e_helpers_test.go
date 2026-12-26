//go:build e2e

package main_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"testing"
)

// buildZModemHazardPayload generates a deterministic binary payload containing
// protocol/terminal edge sequences: 5xCAN (0x18), SSH escape ("\r~."),
// lrzsz "@\r" and "@\x8d", and all 256 byte values (0x00..0xff).
func buildZModemHazardPayload(repeat int) []byte {
	var unit bytes.Buffer
	unit.Write([]byte{0x18, 0x18, 0x18, 0x18, 0x18})
	unit.WriteString("\r~.\r\n")
	unit.WriteString("payload-marker\n@\r@\x8d\r\n")
	for i := range 256 {
		unit.WriteByte(byte(i))
	}
	unit.Write([]byte{0x18, 0x18, 0x18, 0x18, 0x18, 0x11, 0x13, 0x10, 0x7f, 0xff})
	raw := unit.Bytes()
	out := make([]byte, 0, len(raw)*max(repeat, 1))
	for i := range max(repeat, 1) {
		out = append(out, raw...)
		out = append(out, byte(i), byte(i>>8))
	}
	return out
}

func writeE2EFile(t *testing.T, dir, name string, data []byte) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatalf("WriteFile(%s): %v", p, err)
	}
	return p
}

func assertFileSHA256(t *testing.T, path string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(%s): %v", path, err)
	}
	wantSum := sha256.Sum256(want)
	gotSum := sha256.Sum256(got)
	if gotSum != wantSum {
		t.Fatalf("SHA-256 mismatch for %s: got=%x (%d B) want=%x (%d B)",
			path, gotSum, len(got), wantSum, len(want))
	}
}

func assertFileNotExist(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected %s not to exist, stat err=%v", path, err)
	}
}

func assertDirEmpty(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		t.Fatalf("ReadDir(%s): %v", dir, err)
	}
	if len(entries) != 0 {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("expected zero files in %s, found: %v", dir, names)
	}
}

// buildZModemZRQINITFrame returns the canonical GNU lrzsz ZHEX ZRQINIT frame.
func buildZModemZRQINITFrame() []byte {
	return []byte{
		0x2a, 0x2a, 0x18, 'B',
		'0', '0', '0', '0', '0', '0', '0', '0', '0', '0',
		'0', '0', '0', '0',
		'\r', '\n', 0x11,
	}
}

// buildZModemZFilePacket constructs a valid ZBIN32 ZFILE header + ZCRCW
// metadata subpacket with IEEE CRC-32 so adversarial E2E tests pass wire CRC
// verification and directly exercise filename sanitization.
func buildZModemZFilePacket(filename string, size int64) []byte {
	hdrRaw := [5]byte{0x04, 0x00, 0x00, 0x00, 0x01} // ZFILE, ZF0=ZCBIN
	hdrCRC := crc32.ChecksumIEEE(hdrRaw[:])
	var hdrBody [9]byte
	copy(hdrBody[:5], hdrRaw[:])
	binary.LittleEndian.PutUint32(hdrBody[5:], hdrCRC)

	var pkt bytes.Buffer
	pkt.Write([]byte{0x2a, 0x18, 'C'}) // ZPAD, ZDLE, ZBIN32
	pkt.Write(zmodemZDLEEncode(hdrBody[:]))

	meta := fmt.Sprintf("%s\x00%d 0 100644 0 1 %d\x00", filename, size, size)
	pkt.Write(zmodemZDLEEncode([]byte(meta)))
	pkt.Write([]byte{0x18, 'k'}) // ZDLE, ZCRCW

	crcInput := append([]byte(meta), 'k')
	var crcBytes [4]byte
	binary.LittleEndian.PutUint32(crcBytes[:], crc32.ChecksumIEEE(crcInput))
	pkt.Write(zmodemZDLEEncode(crcBytes[:]))
	return pkt.Bytes()
}

func zmodemZDLEEncode(src []byte) []byte {
	out := make([]byte, 0, len(src)+16)
	var prev byte
	for _, b := range src {
		needsEscape := b == 0x18 || b == 0x10 || b == 0x90 ||
			b == 0x11 || b == 0x91 || b == 0x13 || b == 0x93 ||
			((b == 0x0d || b == 0x8d) && (prev == 0x40 || prev == 0xc0))
		if needsEscape {
			out = append(out, 0x18, b^0x40)
		} else {
			out = append(out, b)
		}
		prev = b
	}
	return out
}
