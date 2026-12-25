package chanconn

import (
	"errors"
	"io"
	"net"

	"github.com/wentf9/xops-cli/core/osfs"
)

const maxCloseErrDepth = 32

type (
	singleCloseUnwrapper interface{ Unwrap() error }
	multiCloseUnwrapper  interface{ Unwrap() []error }
)

// IsBenignCloseErr 判定 SSH 通道或底层传输在 Close/CloseWrite 清理阶段返回的错误
// 是否完全由连接已关闭或对端已断连引起（io.EOF / io.ErrClosedPipe / net.ErrClosed /
// OS 对端断连 errno）。对组合错误（errors.Join 等）采用 fail-closed：仅当至少存在一个
// 非空子错误且全部非空子错误均为良性断连错误时才返回 true，绝不掩盖并存的非良性错误。
func IsBenignCloseErr(err error) bool {
	return isBenignCloseErrDepth(err, 0)
}

func isBenignCloseErrDepth(err error, depth int) bool {
	if err == nil || depth > maxCloseErrDepth {
		return false
	}
	isMulti := isMultiCloseErr(err)
	children := unwrapCloseChildren(err)
	if isMulti || len(children) > 0 {
		seen := false
		for _, sub := range children {
			if sub == nil {
				continue
			}
			seen = true
			if !isBenignCloseErrDepth(sub, depth+1) {
				return false
			}
		}
		return seen
	}
	return isBenignLeafCloseErr(err)
}

func isMultiCloseErr(err error) bool {
	u, ok := any(err).(multiCloseUnwrapper)
	return ok && u != nil
}

func unwrapCloseChildren(err error) []error {
	if u, ok := any(err).(multiCloseUnwrapper); ok && u != nil {
		return u.Unwrap()
	}
	if u, ok := any(err).(singleCloseUnwrapper); ok && u != nil {
		if inner := u.Unwrap(); inner != nil {
			return []error{inner}
		}
	}
	return nil
}

func isBenignLeafCloseErr(err error) bool {
	return errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrClosedPipe) ||
		errors.Is(err, net.ErrClosed) ||
		osfs.IsPeerDisconnectErr(err)
}
