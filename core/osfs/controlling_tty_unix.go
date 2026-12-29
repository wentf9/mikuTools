//go:build unix

package osfs

import (
	"errors"
	"os"
	"sync"

	"github.com/wentf9/xops-cli/core/osfs/internal/osfsutil"
	"github.com/wentf9/xops-cli/core/ports"
	"golang.org/x/sys/unix"
)

// OpenControllingTTY opens /dev/tty without following symlinks or acquiring a new
// controlling terminal, verifies it is a TTY character device, and returns shared
// read/write handles with an idempotent cleanup function.
func OpenControllingTTY() (*os.File, *os.File, func() error, error) {
	return openControllingTTYPath("/dev/tty")
}

func openControllingTTYPath(path string) (*os.File, *os.File, func() error, error) {
	fd, err := openatNoFollow(unix.AT_FDCWD, path, unix.O_RDWR|unix.O_NOCTTY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, nil, nil, osfsutil.WrapS(ports.ErrInteractionUnavailable, err)
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		_ = unix.Close(fd)
		return nil, nil, nil, osfsutil.WrapS(ports.ErrInteractionUnavailable, err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFCHR {
		_ = unix.Close(fd)
		return nil, nil, nil, ports.ErrInteractionUnavailable
	}
	for {
		_, err = unix.IoctlGetWinsize(fd, unix.TIOCGWINSZ)
		if !errors.Is(err, unix.EINTR) {
			break
		}
	}
	if err != nil {
		_ = unix.Close(fd)
		return nil, nil, nil, osfsutil.WrapS(ports.ErrInteractionUnavailable, err)
	}
	f := os.NewFile(uintptr(fd), path)
	if f == nil {
		_ = unix.Close(fd)
		return nil, nil, nil, osfsutil.ErrFieldNil(ports.ErrInteractionUnavailable, "os.NewFile")
	}
	var once sync.Once
	var closeErr error
	cleanup := func() error {
		once.Do(func() {
			closeErr = f.Close()
		})
		return closeErr
	}
	return f, f, cleanup, nil
}
