//go:build unix

package osfs

import (
	"errors"
	"syscall"
)

// IsPeerDisconnectErr 判定底层 OS 错误是否属于对端已断连类错误（EPIPE/ECONNRESET/ECONNABORTED）。
// 仅限连接/通道关闭清理路径收敛良性断连错误，不得用于业务 Read/Write/Dial 吞错。
func IsPeerDisconnectErr(err error) bool {
	return errors.Is(err, syscall.EPIPE) ||
		errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, syscall.ECONNABORTED)
}
