// Package zproto implements a pure-Go, zero-external-dependency ZMODEM wire
// protocol engine compatible with GNU lrzsz 0.12.20.
//
// It provides CRC-16-CCITT (XMODEM) and CRC-32 (IEEE) framing checks, ZDLE
// escaping and 5xCAN abort detection, ZHEX/ZBIN/ZBIN32 header and subpacket
// codecs, a zero-latency interactive stream detector, and full-duplex Sender
// and Receiver state machines with injectable ports.Clock timing.
package zproto
