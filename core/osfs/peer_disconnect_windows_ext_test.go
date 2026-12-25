//go:build windows

package osfs_test

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/wentf9/xops-cli/core/osfs"
)

func TestIsPeerDisconnectErr_Windows(t *testing.T) {
	t.Parallel()
	benign := []error{
		windows.WSAECONNRESET,
		windows.WSAECONNABORTED,
		windows.WSAENOTCONN,
		windows.ERROR_BROKEN_PIPE,
		windows.ERROR_NO_DATA,
		fmt.Errorf("wrapped: %w", windows.WSAECONNRESET),
		&net.OpError{
			Op:  "write",
			Net: "tcp",
			Err: &os.SyscallError{Syscall: "wsasend", Err: windows.WSAECONNRESET},
		},
	}
	for _, err := range benign {
		if !osfs.IsPeerDisconnectErr(err) {
			t.Fatalf("IsPeerDisconnectErr(%v) = false, want true", err)
		}
	}
	nonBenign := []error{
		nil,
		io.EOF,
		net.ErrClosed,
		windows.WSAECONNREFUSED,
		windows.WSAETIMEDOUT,
		windows.ERROR_ACCESS_DENIED,
		errors.New("unexpected close failure"),
	}
	for _, err := range nonBenign {
		if osfs.IsPeerDisconnectErr(err) {
			t.Fatalf("IsPeerDisconnectErr(%v) = true, want false", err)
		}
	}
}
