//go:build windows

package osfs

import (
	"errors"

	"golang.org/x/sys/windows"
)

// IsPeerDisconnectErr 判定底层 Windows 错误是否属于对端已断连类错误。
// 仅限连接/通道关闭清理路径收敛良性断连错误，不得用于业务 Read/Write/Dial 吞错。
func IsPeerDisconnectErr(err error) bool {
	return errors.Is(err, windows.WSAECONNRESET) ||
		errors.Is(err, windows.WSAECONNABORTED) ||
		errors.Is(err, windows.WSAENOTCONN) ||
		errors.Is(err, windows.ERROR_BROKEN_PIPE) ||
		errors.Is(err, windows.ERROR_NO_DATA)
}
