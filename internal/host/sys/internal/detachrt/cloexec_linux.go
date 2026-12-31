//go:build linux

package detachrt

import (
	"errors"

	"golang.org/x/sys/unix"
)

func tryMarkExtraFDsCloexecFast() error {
	for {
		err := unix.CloseRange(minExtraFD, uint(^uint32(0)), unix.CLOSE_RANGE_CLOEXEC)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		return err
	}
}
