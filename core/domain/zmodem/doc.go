// Package zmodem defines pure-memory ZMODEM domain contracts, configuration,
// remote filename sanitization, file metadata, and sentinel errors.
package zmodem

import (
	"math"
	"time"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
)

const (
	DefaultMaxFileSize uint64 = 10 << 30 // 10 GiB
	MaxAllowedFileSize uint64 = 10 << 30 // 10 GiB

	DefaultMaxFiles uint32 = 1024
	MaxAllowedFiles uint32 = 65535

	MinWindowSize uint32 = 1024
	MaxWindowSize uint32 = 1 << 20 // 1 MiB

	MinBlockSize                uint16 = 64
	DefaultMinAdaptiveBlockSize uint16 = 1024
	MaxBlockSize                uint16 = 8192

	MinTimeout              = 100 * time.Millisecond
	DefaultHandshakeTimeout = 30 * time.Second
	MaxHandshakeTimeout     = 10 * time.Minute
	DefaultIdleTimeout      = 60 * time.Second
	MaxIdleTimeout          = 1 * time.Hour

	// MaxResumeOffset is the 32-bit ZMODEM wire header offset ceiling (4 GiB - 1).
	MaxResumeOffset uint64 = math.MaxUint32

	MaxDisplayNameBytes = 256
	MaxRawFilenameBytes = pathalg.MaxRemotePathBytes
)

func DefaultHandshakeTimeoutDuration() algebraic.Duration {
	return algebraic.FromStdDuration(DefaultHandshakeTimeout)
}

func DefaultIdleTimeoutDuration() algebraic.Duration {
	return algebraic.FromStdDuration(DefaultIdleTimeout)
}
