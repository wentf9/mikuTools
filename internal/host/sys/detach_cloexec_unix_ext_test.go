//go:build unix

package sys_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"testing"
	"time"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/internal/host/sys"
	"go.uber.org/goleak"
	"golang.org/x/sys/unix"
)

// TestDetachedMuxSpawnerDoesNotLeakNonCloexecExtraFD 复现 macOS Apple openrsync
// 将未设置 FD_CLOEXEC 的 AF_UNIX socketpair 句柄 (>=3) 遗留给子进程时，后台守护进程不得继承该句柄，
// 且父进程自身句柄在显式关闭前必须保持完好可用。
func TestDetachedMuxSpawnerDoesNotLeakNonCloexecExtraFD(t *testing.T) {
	defer goleak.VerifyNone(t)

	t.Run("NonInteractive", func(t *testing.T) {
		verifyDetachedSpawnDoesNotLeakExtraFD(t, false)
	})
	t.Run("Interactive", func(t *testing.T) {
		verifyDetachedSpawnDoesNotLeakExtraFD(t, true)
	})
}

func verifyDetachedSpawnDoesNotLeakExtraFD(t *testing.T, interactive bool) {
	t.Helper()
	spawner, _ := newTestDetachedSpawner(t)
	defer func() { _ = spawner.Close() }()

	// 复现 openrsync/main.c: socketpair(AF_UNIX, SOCK_STREAM, 0, fds) 且未设置 FD_CLOEXEC。
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err != nil {
		t.Fatalf("Socketpair 失败: %v", err)
	}
	peerFile := os.NewFile(uintptr(fds[0]), "socketpair-peer")
	if peerFile == nil {
		_ = unix.Close(fds[0])
		_ = unix.Close(fds[1])
		t.Fatal("os.NewFile(peer) 返回 nil")
	}
	peerConn, err := net.FileConn(peerFile)
	_ = peerFile.Close()
	if err != nil {
		_ = unix.Close(fds[1])
		t.Fatalf("net.FileConn(peer) 失败: %v", err)
	}
	defer func() { _ = peerConn.Close() }()

	leakedFD := fds[1]
	leakedClosed := false
	defer func() {
		if !leakedClosed {
			_ = unix.Close(leakedFD)
		}
	}()
	if leakedFD < 3 {
		t.Fatalf("期望泄漏测试 FD >= 3，实际=%d", leakedFD)
	}
	if _, err := unix.FcntlInt(uintptr(leakedFD), unix.F_SETFD, 0); err != nil {
		t.Fatalf("F_SETFD(0) 清除 FD_CLOEXEC 失败: %v", err)
	}
	if flags, err := unix.FcntlInt(uintptr(leakedFD), unix.F_GETFD, 0); err != nil || flags&unix.FD_CLOEXEC != 0 {
		t.Fatalf("清除后期望无 FD_CLOEXEC: flags=0x%x err=%v", flags, err)
	}

	req := buildLiveDetachedSpawnRequest(t, interactive)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res, err := spawner.Spawn(ctx, req)
	if err != nil {
		t.Fatalf("Spawn 失败: %v", err)
	}
	defer func() {
		_ = unix.Kill(res.PID, unix.SIGKILL)
		waitPIDGone(res.PID, 2*time.Second)
	}()

	if err := unix.Kill(res.PID, 0); err != nil {
		t.Fatalf("后台脱离进程 pid=%d 应保持存活: %v", res.PID, err)
	}

	// 验证父进程自身的 leakedFD 未被关闭，仍可正常写入对端。
	flagsAfterSpawn, err := unix.FcntlInt(uintptr(leakedFD), unix.F_GETFD, 0)
	if err != nil {
		t.Fatalf("Spawn 后父进程 leakedFD(%d) 被意外关闭或损坏: %v", leakedFD, err)
	}
	marker := []byte("parent-fd-intact")
	if n, err := unix.Write(leakedFD, marker); err != nil || n != len(marker) {
		t.Fatalf("Spawn 后向父进程 leakedFD 写入失败: n=%d err=%v", n, err)
	}
	if err := peerConn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatalf("SetReadDeadline(marker) 失败: %v", err)
	}
	gotMarker := make([]byte, len(marker))
	if _, err := io.ReadFull(peerConn, gotMarker); err != nil {
		t.Fatalf("对端读取父进程标记字节失败: %v", err)
	}
	if !bytes.Equal(gotMarker, marker) {
		t.Fatalf("对端标记字节失配: got=%q want=%q", gotMarker, marker)
	}

	// 关闭父进程持有的 leakedFD 副本；后台子进程仍存活时，对端必须立即收到 io.EOF。
	if err := unix.Close(leakedFD); err != nil {
		t.Fatalf("关闭父进程 leakedFD 失败: %v", err)
	}
	leakedClosed = true
	if err := unix.Kill(res.PID, 0); err != nil {
		t.Fatalf("验证 EOF 前后台脱离进程 pid=%d 意外退出: %v", res.PID, err)
	}

	if err := peerConn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatalf("SetReadDeadline(EOF) 失败: %v", err)
	}
	var eofBuf [1]byte
	n, err := peerConn.Read(eofBuf[:])
	if n != 0 || !errors.Is(err, io.EOF) {
		t.Fatalf("关闭父进程句柄后对端未立即收到 EOF（疑似后台守护进程泄漏继承了该 FD）: n=%d err=%v", n, err)
	}
	if flagsAfterSpawn&unix.FD_CLOEXEC == 0 {
		t.Fatalf("Spawn 后父进程 leakedFD(%d) 未标记 FD_CLOEXEC: flags=0x%x", leakedFD, flagsAfterSpawn)
	}
}

func buildLiveDetachedSpawnRequest(t *testing.T, interactive bool) sys.DetachedSpawnRequest {
	t.Helper()
	if !interactive {
		return sys.DetachedSpawnRequest{
			ArgsSpec: &sys.DetachedFixedArgs{Args: []string{"-test.run=^TestHelperProcess$", "--"}},
			Env:      map[string]string{helperEnvModeKey: "detached-live"},
			Payload:  []byte(`{"target":"cloexec-live"}`),
		}
	}
	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe(in) 失败: %v", err)
	}
	t.Cleanup(func() {
		_ = inR.Close()
		_ = inW.Close()
	})
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe(out) 失败: %v", err)
	}
	t.Cleanup(func() {
		_ = outR.Close()
		_ = outW.Close()
	})
	if _, err := io.WriteString(inW, "cloexec-ack\n"); err != nil {
		t.Fatalf("写入交互输入失败: %v", err)
	}
	return sys.DetachedSpawnRequest{
		ArgsSpec: &sys.DetachedFixedArgs{Args: []string{"-test.run=^TestHelperProcess$", "--"}},
		Env:      map[string]string{helperEnvModeKey: "detached-live-interactive"},
		InteractiveIO: algebraic.Some(sys.DetachedInteractiveStdio{
			Stdin:  inR,
			Stdout: outW,
			Stderr: io.Discard,
		}),
		Payload: []byte(`{"target":"cloexec-live-interactive"}`),
	}
}

func waitPIDGone(pid int, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		if err := unix.Kill(pid, 0); errors.Is(err, unix.ESRCH) {
			return
		}
		if time.Now().After(deadline) {
			return
		}
		<-ticker.C
	}
}
