//go:build !unix && !windows

package osfs

// IsPeerDisconnectErr 在非 Unix/Windows 平台上保守返回 false。
func IsPeerDisconnectErr(error) bool {
	return false
}
