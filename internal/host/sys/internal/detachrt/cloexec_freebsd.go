//go:build freebsd

package detachrt

import "golang.org/x/sys/unix"

// freebsdCloseRangeCloexec 对应 FreeBSD <unistd.h> 的 CLOSE_RANGE_CLOEXEC (1 << 2)。
const freebsdCloseRangeCloexec = 1 << 2

func tryMarkExtraFDsCloexecFast() error {
	for {
		_, _, errno := unix.Syscall(
			unix.SYS_CLOSE_RANGE,
			uintptr(minExtraFD),
			uintptr(^uint32(0)),
			uintptr(freebsdCloseRangeCloexec),
		)
		if errno == unix.EINTR {
			continue
		}
		if errno != 0 {
			return errno
		}
		return nil
	}
}
