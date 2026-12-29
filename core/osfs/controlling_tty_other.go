//go:build !unix && !windows

package osfs

import (
	"os"

	"github.com/wentf9/xops-cli/core/ports"
)

// OpenControllingTTY fails closed with ErrInteractionUnavailable on unsupported platforms.
func OpenControllingTTY() (*os.File, *os.File, func() error, error) {
	return nil, nil, nil, ports.ErrInteractionUnavailable
}
