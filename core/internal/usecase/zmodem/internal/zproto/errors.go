package zproto

import "errors"

// Sentinel errors returned by the ZMODEM wire protocol engine.
var (
	// ErrAborted indicates the session was canceled locally or by peer 5xCAN/ZABORT/ZCAN.
	ErrAborted = errors.New("zproto: transfer aborted")
	// ErrProtocol indicates malformed wire framing, illegal state transition, or metadata violation.
	ErrProtocol = errors.New("zproto: protocol error")
	// ErrChecksum indicates a CRC-16 or CRC-32 verification failure.
	ErrChecksum = errors.New("zproto: checksum mismatch")
	// ErrTimeout indicates a handshake, header, or subpacket read timed out.
	ErrTimeout = errors.New("zproto: operation timed out")
	// ErrSkipped indicates the receiver skipped an offered file via ZSKIP.
	ErrSkipped = errors.New("zproto: file skipped")
	// ErrRejected indicates the transfer or file offer was rejected by policy.
	ErrRejected = errors.New("zproto: transfer rejected")
	// ErrLimitExceeded indicates a configured file count, file size, or subpacket size bound was exceeded.
	ErrLimitExceeded = errors.New("zproto: limit exceeded")
	// ErrResumeOffsetOverflow indicates a file offset exceeds the 32-bit ZMODEM header representation (> 4 GiB - 1).
	ErrResumeOffsetOverflow = errors.New("zproto: offset exceeds 32-bit ZMODEM header limit")
	// ErrInvalidConfig indicates invalid or incomplete caller options/arguments.
	ErrInvalidConfig = errors.New("zproto: invalid configuration")
)
