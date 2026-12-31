//go:build unix

package detachrt

import (
	"errors"
	"runtime"
	"strconv"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	"github.com/wentf9/xops-cli/core/osfs"
	"github.com/wentf9/xops-cli/core/ports"
	"golang.org/x/sys/unix"
)

const (
	minExtraFD        = 3
	defaultMaxScanFDs = 1024
	hardMaxScanFDs    = 65536
)

// markExtraFDsCloexec 为当前进程中所有尚未设置 FD_CLOEXEC 的额外描述符 (>=3) 补齐 FD_CLOEXEC，
// 使内核在派生后台守护进程 execve 时原子关闭外部调用方（如 macOS openrsync）遗留的句柄，
// 同时保持父进程自身句柄完好不关闭。
func markExtraFDsCloexec() {
	if tryMarkExtraFDsCloexecFast() == nil {
		return
	}
	if fdDir := processFDDirPath(); fdDir != "" {
		if markFDsCloexecFromDir(fdDir) == nil {
			return
		}
	}
	markFDsCloexecByScan(fdScanLimit())
}

func processFDDirPath() string {
	if runtime.GOOS == "linux" {
		return "/proc/self/fd"
	}
	// Darwin 的 /dev/fd 为 XNU devfs，对 kqueue/特殊 FD 执行 fstatat 可能返回 EBADF；
	// FreeBSD 未挂载 fdescfs 时 /dev/fd 仅列出 0/1/2。非 Linux 统一走 close_range 快路径或受限 RLIMIT_NOFILE 扫描。
	return ""
}

func markFDsCloexecFromDir(dirPath string) error {
	dir, err := pathalg.ParseLocalDir(dirPath)
	if err != nil {
		return err
	}
	var fds []int
	err = osfs.NewScopedRootFS().WithRoot(dir, func(root ports.RootHandle) error {
		entries, rErr := root.ReadDir(algebraic.None[pathalg.LocalRootedDest]())
		if rErr != nil {
			return rErr
		}
		fds = make([]int, 0, len(entries))
		for _, entry := range entries {
			fd, pErr := strconv.Atoi(entry.Name())
			if pErr != nil || fd < minExtraFD {
				continue
			}
			fds = append(fds, fd)
		}
		return nil
	})
	if err != nil {
		return err
	}
	// 正常运行的进程在 WithRoot/ReadDir 期间必然至少打开了一个 >=3 的目录描述符；
	// 若未枚举到任何 >=3 条目（如静态占位目录或未挂载 fdescfs），返回错误以触发受限 FD 扫描。
	if len(fds) == 0 {
		return ports.ErrNotFound
	}
	for _, fd := range fds {
		markFDCloexec(fd)
	}
	return nil
}

func markFDsCloexecByScan(limit int) {
	for fd := minExtraFD; fd < limit; fd++ {
		markFDCloexec(fd)
	}
}

func fdScanLimit() int {
	var lim unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_NOFILE, &lim); err != nil {
		return defaultMaxScanFDs
	}
	return clampFDScanLimit(lim.Cur)
}

func clampFDScanLimit[T ~int64 | ~uint64](cur T) int {
	if cur <= 0 {
		return defaultMaxScanFDs
	}
	if cur > hardMaxScanFDs {
		return hardMaxScanFDs
	}
	return int(cur)
}

func markFDCloexec(fd int) {
	flags, err := fcntlIntRetryEINTR(fd, unix.F_GETFD, 0)
	if err != nil {
		// 忽略 EBADF 等状态（槽位未打开或已并发关闭）。
		return
	}
	if flags&unix.FD_CLOEXEC != 0 {
		return
	}
	_, _ = fcntlIntRetryEINTR(fd, unix.F_SETFD, flags|unix.FD_CLOEXEC)
}

func fcntlIntRetryEINTR(fd, cmd, arg int) (int, error) {
	for {
		res, err := unix.FcntlInt(uintptr(fd), cmd, arg)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		return res, err
	}
}
