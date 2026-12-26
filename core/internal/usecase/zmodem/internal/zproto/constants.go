package zproto

import (
	"fmt"
	"time"
)

// Control and framing bytes per Chuck Forsberg's ZMODEM specification and GNU lrzsz 0.12.20.
const (
	ZPAD    byte = '*'  // 0x2a: padding character beginning every frame header
	ZDLE    byte = 0x18 // CAN / Ctrl-X: ZMODEM Data Link Escape
	ZDLEE   byte = ZDLE ^ 0x40
	ZBIN    byte = 'A' // 0x41: binary header with 16-bit CRC
	ZHEX    byte = 'B' // 0x42: hexadecimal header with 16-bit CRC
	ZBIN32  byte = 'C' // 0x43: binary header with 32-bit CRC
	ZBINR32 byte = 'D' // 0x44: RLE binary header with 32-bit CRC (recognized, rejected)
	ZVBIN   byte = 'a'
	ZVHEX   byte = 'b'
	ZVBIN32 byte = 'c'

	// Line control bytes.
	BS   byte = 0x08 // Backspace
	LF   byte = 0x0a // Line Feed
	CR   byte = 0x0d // Carriage Return
	DLE  byte = 0x10 // Data Link Escape (Ctrl-P)
	XON  byte = 0x11 // DC1 / Ctrl-Q
	XOFF byte = 0x13 // DC3 / Ctrl-S
	CAN  byte = 0x18 // Cancel / Ctrl-X (identical to ZDLE)
	DEL  byte = 0x7f // ASCII Rubout
	LF8  byte = 0x8a // LF with high bit set (emitted by lrzsz zshhdr)
	CR8  byte = 0x8d // CR with high bit set

	// ZDLE escape codes following ZDLE (0x18).
	ZCRCE byte = 'h' // 0x68: CRC next, frame ends, header follows
	ZCRCG byte = 'i' // 0x69: CRC next, frame continues nonstop
	ZCRCQ byte = 'j' // 0x6a: CRC next, frame continues, ZACK expected
	ZCRCW byte = 'k' // 0x6b: CRC next, ZACK expected, end of frame
	ZRUB0 byte = 'l' // 0x6c: translate to 0x7f (DEL)
	ZRUB1 byte = 'm' // 0x6d: translate to 0xff (DEL | 0x80)
)

// FrameType identifies the ZMODEM header frame type byte.
type FrameType uint8

// Standard ZMODEM frame types (zmodem.h).
const (
	ZRQINIT    FrameType = 0  // Request receive init
	ZRINIT     FrameType = 1  // Receive init
	ZSINIT     FrameType = 2  // Send init sequence (optional)
	ZACK       FrameType = 3  // ACK to ZSINIT / ZCRCQ / ZCRCW / ZCHALLENGE
	ZFILE      FrameType = 4  // File name and metadata from sender
	ZSKIP      FrameType = 5  // Receiver skips offered file
	ZNAK       FrameType = 6  // Last header or data was garbled
	ZABORT     FrameType = 7  // Abort batch transfer
	ZFIN       FrameType = 8  // Finish session
	ZRPOS      FrameType = 9  // Resume data transmission at position
	ZDATA      FrameType = 10 // Data subpackets follow
	ZEOF       FrameType = 11 // End of file
	ZFERR      FrameType = 12 // Fatal read or write error detected
	ZCRC       FrameType = 13 // Request/response for file IEEE CRC-32
	ZCHALLENGE FrameType = 14 // Receiver challenge
	ZCOMPL     FrameType = 15 // Request complete
	ZCAN       FrameType = 16 // Session canceled by 5xCAN
	ZFREECNT   FrameType = 17 // Request for free bytes on filesystem
	ZCOMMAND   FrameType = 18 // Command from sender (not executed for safety)
	ZSTDERR    FrameType = 19 // Output to stderr
)

// String returns the canonical ZMODEM mnemonic for a FrameType.
func (ft FrameType) String() string {
	switch ft {
	case ZRQINIT:
		return "ZRQINIT"
	case ZRINIT:
		return "ZRINIT"
	case ZSINIT:
		return "ZSINIT"
	case ZACK:
		return "ZACK"
	case ZFILE:
		return "ZFILE"
	case ZSKIP:
		return "ZSKIP"
	case ZNAK:
		return "ZNAK"
	case ZABORT:
		return "ZABORT"
	case ZFIN:
		return "ZFIN"
	case ZRPOS:
		return "ZRPOS"
	case ZDATA:
		return "ZDATA"
	case ZEOF:
		return "ZEOF"
	case ZFERR:
		return "ZFERR"
	case ZCRC:
		return "ZCRC"
	case ZCHALLENGE:
		return "ZCHALLENGE"
	case ZCOMPL:
		return "ZCOMPL"
	case ZCAN:
		return "ZCAN"
	case ZFREECNT:
		return "ZFREECNT"
	case ZCOMMAND:
		return "ZCOMMAND"
	case ZSTDERR:
		return "ZSTDERR"
	default:
		return fmt.Sprintf("UNKNOWN(%d)", uint8(ft))
	}
}

// Header index conventions for the 4-byte payload after FrameType.
const (
	ZP0 = 0 // LSB of 32-bit position
	ZP1 = 1
	ZP2 = 2
	ZP3 = 3 // MSB of 32-bit position

	ZF3 = 0 // Extended flags
	ZF2 = 1 // Transport flags
	ZF1 = 2 // Management flags
	ZF0 = 3 // Conversion / capability flags
)

// ZRINIT capability flags in ZF0 (hdr.Data[3]).
const (
	CANFDX  byte = 0x01 // Receiver can send and receive true full-duplex
	CANOVIO byte = 0x02 // Receiver can receive data during disk I/O
	CANBRK  byte = 0x04 // Receiver can send a break signal
	CANCRY  byte = 0x08 // Receiver can decrypt
	CANLZW  byte = 0x10 // Receiver can uncompress
	CANFC32 byte = 0x20 // Receiver can use 32-bit CRC frame checks
	ESCCTL  byte = 0x40 // Receiver expects control characters to be escaped
	ESC8    byte = 0x80 // Receiver expects 8th bit to be escaped
)

// ZSINIT flags in ZF0 (hdr.Data[3]).
const (
	TESCCTL byte = 0x40 // Transmitter expects control characters to be escaped
	TESC8   byte = 0x80 // Transmitter expects 8th bit to be escaped
)

// ZFILE conversion flags in ZF0 (hdr.Data[3]).
const (
	ZCBIN   byte = 1 // Binary transfer (inhibit conversion)
	ZCNL    byte = 2 // Convert NL to local EOL
	ZCRESUM byte = 3 // Resume interrupted file transfer
)

// ZFILE management flags in ZF1 (hdr.Data[2]).
const (
	ZMSKNOLOC byte = 0x80 // Skip file if not present at receiver
	ZMMASK    byte = 0x1f // Mask for management option
	ZMNEWL    byte = 1    // Transfer if source newer or longer
	ZMCRC     byte = 2    // Transfer if different file CRC or length
	ZMAPND    byte = 3    // Append contents to existing file
	ZMCLOB    byte = 4    // Replace existing file
	ZMNEW     byte = 5    // Transfer if source newer
	ZMDIFF    byte = 6    // Transfer if dates or lengths different
	ZMPROT    byte = 7    // Protect destination file
	ZMCHNG    byte = 8    // Change filename if destination exists
)

// Protocol safety bounds and defaults.
const (
	MaxSubpacketBytes             = 65536           // Hard cap against OOM from malicious ZDATA subpackets
	MaxZFilePayloadBytes          = 8192            // Hard cap on ZFILE metadata subpacket
	MaxZSInitPayloadBytes         = 256             // Hard cap on ZSINIT attention string subpacket
	MaxHeaderGarbageBytes         = 65536           // Max garbage bytes skipped per normal ReadHeader scan
	MaxRecoveryHeaderGarbageBytes = 2 * 1024 * 1024 // Bounded cap during post-ZRPOS recovery of in-flight streaming data
	MaxRecoveryNoiseFrames        = 1024            // Max false-header CRC / stale-ZDATA hits absorbed during post-ZRPOS recovery
	DefaultStreamCheckpointWindow = 32768           // Default periodic ZCRCQ checkpoint window when WindowSize==0 (< MaxHeaderGarbageBytes)
	DetectorMaxSniffBytes         = 24              // Max bounded sniff buffer in Detector
	MinBlockSize                  = 64
	MinAdaptiveBlockSize          = 256
	InitialBlockSize              = 1024
	MaxBlockSize                  = 8192
	DefaultMaxFiles               = 1024
	DefaultMaxRetries             = 10
	CancelCANCount                = 8
	CancelBSCount                 = 10
	AbortCANThreshold             = 5
	DefaultHandshakeTimeout       = 30 * time.Second
	DefaultRetryInterval          = 3 * time.Second
	DefaultIdleTimeout            = 60 * time.Second
	DefaultSniffTimeout           = 500 * time.Millisecond
	DefaultOOAbsorbTimeout        = 2 * time.Second
)
