//go:build unix

package osfs_test

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"syscall"
	"testing"

	"github.com/wentf9/xops-cli/core/osfs"
)

func TestIsPeerDisconnectErr_Unix(t *testing.T) {
	t.Parallel()
	benign := []error{
		syscall.EPIPE,
		syscall.ECONNRESET,
		syscall.ECONNABORTED,
		fmt.Errorf("wrapped: %w", syscall.EPIPE),
		&net.OpError{
			Op:  "write",
			Net: "tcp",
			Err: &os.SyscallError{Syscall: "write", Err: syscall.EPIPE},
		},
		&net.OpError{
			Op:  "read",
			Net: "tcp",
			Err: &os.SyscallError{Syscall: "read", Err: syscall.ECONNRESET},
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
		syscall.EACCES,
		syscall.ECONNREFUSED,
		syscall.ETIMEDOUT,
		errors.New("unexpected close failure"),
	}
	for _, err := range nonBenign {
		if osfs.IsPeerDisconnectErr(err) {
			t.Fatalf("IsPeerDisconnectErr(%v) = true, want false", err)
		}
	}
}
