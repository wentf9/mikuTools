package sftp

import "github.com/wentf9/xops-cli/core/ports"

// PendingCountForTest 返回当前 Client 未完成的 pending 请求数，用于断言零泄漏。
func PendingCountForTest(c *Client) int {
	if c == nil {
		return 0
	}
	c.pendMu.Lock()
	defer c.pendMu.Unlock()
	return len(c.pending)
}

// NewScopedRemoteFSForTest 构造受撤回保护的 scopedRemoteFS 及撤回函数，供外部单测覆盖流中撤回路径。
func NewScopedRemoteFSForTest(c *Client) (ports.RemoteFSPort, func()) {
	s := &scopedRemoteFS{inner: c}
	return s, s.revoke
}
