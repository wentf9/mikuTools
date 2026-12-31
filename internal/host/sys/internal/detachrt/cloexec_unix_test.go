//go:build unix

package detachrt

import (
	"math"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestMarkExtraFDsCloexec_EndToEndPreservesStdioFlags(t *testing.T) {
	var beforeStd [minExtraFD]int
	var hasStd [minExtraFD]bool
	for fd := range minExtraFD {
		if flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0); err == nil {
			beforeStd[fd] = flags
			hasStd[fd] = true
		}
	}
	fds := newNonCloexecSocketpair(t)
	markExtraFDsCloexec()
	assertFDMarkedCloexecAndIntact(t, fds)
	for fd := range minExtraFD {
		if !hasStd[fd] {
			continue
		}
		after, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0)
		if err != nil {
			t.Fatalf("markExtraFDsCloexec 后标准描述符 %d 失效: %v", fd, err)
		}
		if after != beforeStd[fd] {
			t.Fatalf("markExtraFDsCloexec 不得篡改标准描述符 %d 标志: before=0x%x after=0x%x", fd, beforeStd[fd], after)
		}
	}
}

func TestMarkExtraFDsCloexec_DirAndFallbackScan(t *testing.T) {
	t.Run("ProcessFDDir", func(t *testing.T) {
		fdDir := processFDDirPath()
		if fdDir == "" {
			t.Skip("当前平台未配置进程 FD 目录路径")
		}
		fds := newNonCloexecSocketpair(t)
		if err := markFDsCloexecFromDir(fdDir); err != nil {
			t.Fatalf("markFDsCloexecFromDir(%q) 失败: %v", fdDir, err)
		}
		assertFDMarkedCloexecAndIntact(t, fds)
	})

	t.Run("BoundedRLimitScan", func(t *testing.T) {
		fds := newNonCloexecSocketpair(t)
		markFDsCloexecByScan(fdScanLimit())
		assertFDMarkedCloexecAndIntact(t, fds)
	})

	t.Run("InvalidOrStaticDirFallsBack", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "does-not-exist")
		if err := markFDsCloexecFromDir(missing); err == nil {
			t.Fatalf("不存在目录 %q 期望返回错误", missing)
		}
		emptyDir := t.TempDir()
		if err := markFDsCloexecFromDir(emptyDir); err == nil {
			t.Fatalf("空目录 %q 期望返回错误", emptyDir)
		}
		// 模拟未挂载 fdescfs 的 /dev/fd（仅包含 0/1/2）必须返回错误触发回退扫描。
		staticDir := t.TempDir()
		for _, name := range []string{"0", "1", "2"} {
			if err := os.WriteFile(filepath.Join(staticDir, name), nil, 0o600); err != nil {
				t.Fatalf("写入占位文件 %s 失败: %v", name, err)
			}
		}
		if err := markFDsCloexecFromDir(staticDir); err == nil {
			t.Fatalf("仅含 0/1/2 的静态目录 %q 期望返回错误", staticDir)
		}
	})
}

func TestClampFDScanLimit(t *testing.T) {
	if got := clampFDScanLimit(int64(-1)); got != defaultMaxScanFDs {
		t.Fatalf("clampFDScanLimit(-1) = %d, want %d", got, defaultMaxScanFDs)
	}
	if got := clampFDScanLimit(int64(0)); got != defaultMaxScanFDs {
		t.Fatalf("clampFDScanLimit(0) = %d, want %d", got, defaultMaxScanFDs)
	}
	if got := clampFDScanLimit(uint64(0)); got != defaultMaxScanFDs {
		t.Fatalf("clampFDScanLimit(uint64(0)) = %d, want %d", got, defaultMaxScanFDs)
	}
	if got := clampFDScanLimit(uint64(256)); got != 256 {
		t.Fatalf("clampFDScanLimit(256) = %d, want 256", got)
	}
	if got := clampFDScanLimit(int64(4096)); got != 4096 {
		t.Fatalf("clampFDScanLimit(4096) = %d, want 4096", got)
	}
	if got := clampFDScanLimit(int64(math.MaxInt64)); got != hardMaxScanFDs {
		t.Fatalf("clampFDScanLimit(MaxInt64) = %d, want %d", got, hardMaxScanFDs)
	}
	if got := clampFDScanLimit(uint64(math.MaxUint64)); got != hardMaxScanFDs {
		t.Fatalf("clampFDScanLimit(MaxUint64) = %d, want %d", got, hardMaxScanFDs)
	}
}

func newNonCloexecSocketpair(t *testing.T) [2]int {
	t.Helper()
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err != nil {
		t.Fatalf("Socketpair 失败: %v", err)
	}
	t.Cleanup(func() {
		_ = unix.Close(fds[0])
		_ = unix.Close(fds[1])
	})
	if fds[1] < minExtraFD {
		t.Fatalf("期望测试 FD >= %d，实际=%d", minExtraFD, fds[1])
	}
	if _, err := unix.FcntlInt(uintptr(fds[1]), unix.F_SETFD, 0); err != nil {
		t.Fatalf("F_SETFD(0) 失败: %v", err)
	}
	return fds
}

func assertFDMarkedCloexecAndIntact(t *testing.T, fds [2]int) {
	t.Helper()
	flags, err := unix.FcntlInt(uintptr(fds[1]), unix.F_GETFD, 0)
	if err != nil {
		t.Fatalf("F_GETFD(%d) 失败（句柄疑似被意外关闭）: %v", fds[1], err)
	}
	if flags&unix.FD_CLOEXEC == 0 {
		t.Fatalf("FD %d 期望已标记 FD_CLOEXEC，实际 flags=0x%x", fds[1], flags)
	}
	msg := []byte("ok")
	if n, err := unix.Write(fds[1], msg); err != nil || n != len(msg) {
		t.Fatalf("标记后向 FD %d 写入失败: n=%d err=%v", fds[1], n, err)
	}
	var buf [2]byte
	if n, err := unix.Read(fds[0], buf[:]); err != nil || n != len(msg) || string(buf[:]) != "ok" {
		t.Fatalf("对端读取失配: n=%d buf=%q err=%v", n, buf[:n], err)
	}
}
