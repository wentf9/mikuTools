//go:build unix

package nativemux_test

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"go.uber.org/goleak"

	"github.com/wentf9/xops-cli/core/conc"
	"github.com/wentf9/xops-cli/core/domain/execution"
	"github.com/wentf9/xops-cli/core/internal/sshnet/mux/muxstream"
	"github.com/wentf9/xops-cli/core/internal/sshnet/mux/nativemux"
	"github.com/wentf9/xops-cli/core/ports"
	"github.com/wentf9/xops-cli/core/ports/tck"
)

func makeNativePayload(size int) []byte {
	buf := make([]byte, size)
	for i := range buf {
		buf[i] = byte((i*37 + 7) & 0xff)
	}
	return buf
}

func serveNativePayloadMaster(ctx context.Context, ln net.Listener, payload []byte) error {
	return conc.RunScoped(ctx, func(wCtx context.Context, n *conc.Nursery) error {
		_ = n.Go(func(c context.Context) error {
			<-c.Done()
			_ = ln.Close()
			return nil
		})
		for {
			conn, err := ln.Accept()
			if err != nil {
				if wCtx.Err() != nil || muxstream.IsBenignIOErr(err) {
					return nil
				}
				return err
			}
			_ = n.Go(func(context.Context) error {
				defer func() { _ = conn.Close() }()
				handleNativePayloadConn(conn, payload)
				return nil
			})
		}
	})
}

func handleNativePayloadConn(conn net.Conn, payload []byte) {
	if err := muxstream.WriteHello(conn, false); err != nil {
		return
	}
	if _, err := muxstream.ReadHello(conn); err != nil {
		return
	}
	msgType, body, err := muxstream.ReadPacket(conn)
	if err != nil || msgType != nativemux.CNewSession {
		return
	}
	wire, err := nativemux.DecodeNewSession(body)
	if err != nil {
		return
	}
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return
	}
	fds, err := nativemux.RecvFDs(uc, 3)
	if err != nil {
		return
	}
	defer func() {
		for _, f := range fds {
			if f != nil {
				_ = f.Close()
			}
		}
	}()
	const sessID uint32 = 17
	if err := muxstream.WritePacket(conn, nativemux.SSessionOpened, muxstream.AppendU32(muxstream.AppendU32(nil, wire.ReqID), sessID)); err != nil {
		return
	}
	_, _ = fds[1].Write(payload)
	_ = fds[0].Close()
	_ = fds[1].Close()
	_ = fds[2].Close()
	fds[0], fds[1], fds[2] = nil, nil, nil
	_ = muxstream.WritePacket(conn, nativemux.SExitMessage, muxstream.AppendU32(muxstream.AppendU32(nil, sessID), 0))
}

func runNativeOutputCase(
	ctx context.Context,
	deps nativemux.ClientDeps,
	cmd execution.CommandPlan,
	unbounded bool,
) (*execution.OutcomeCompleted, []byte, error) {
	sess, err := nativemux.NewRemoteSession(deps)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = sess.Close() }()
	if !sess.ClosesOutputOnExit() {
		return nil, nil, errors.New("有效 nativemux.RemoteSession.ClosesOutputOnExit() 必须返回 true")
	}
	var outBuf bytes.Buffer
	if sErr := sess.Start(ctx, cmd, ports.ExecStreams{Stdout: &outBuf, UnboundedOutput: unbounded}); sErr != nil {
		return nil, nil, sErr
	}
	out, wErr := sess.Wait(ctx)
	if wErr != nil {
		return nil, nil, wErr
	}
	comp, ok := out.(*execution.OutcomeCompleted)
	if !ok {
		return nil, nil, errors.New("期望 OutcomeCompleted")
	}
	return comp, outBuf.Bytes(), nil
}

func TestNativeMux_ClosesOutputOnExitAndUnboundedOutputOver4MiB(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	var zero nativemux.RemoteSession
	if zero.ClosesOutputOnExit() {
		t.Fatal("零值 nativemux.RemoteSession.ClosesOutputOnExit() 必须返回 false")
	}

	dir, err := os.MkdirTemp("/tmp", "nmux-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sockPath := filepath.Join(dir, "m.sock")

	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "unix", sockPath)
	if err != nil {
		t.Fatalf("Listen unix: %v", err)
	}
	defer func() { _ = ln.Close() }()

	const payloadSize = 5 << 20 // 5 MiB > DefaultMaxOutputBytes (4 MiB)
	payload := makeNativePayload(payloadSize)
	cmd := tck.MustCommandPlan(t, "emit-5m-native")

	srvCtx, cancelSrv := context.WithCancel(ctx)
	defer cancelSrv()

	runErr := conc.RunWait(ctx, func(_ context.Context, n *conc.Nursery) error {
		if gErr := n.Go(func(context.Context) error {
			return serveNativePayloadMaster(srvCtx, ln, payload)
		}); gErr != nil {
			return gErr
		}
		defer cancelSrv()

		deps := newTestNativeClientDeps(n, sockPath)

		compB, gotB, bErr := runNativeOutputCase(ctx, deps, cmd, false)
		if bErr != nil {
			return bErr
		}
		if !compB.Succeeded() || !compB.Truncated() || uint64(len(gotB)) != execution.DefaultMaxOutputBytes || !bytes.Equal(gotB, payload[:execution.DefaultMaxOutputBytes]) {
			return errors.New("nativemux 默认有界模式截断长度或字节前缀不匹配")
		}

		compU, gotU, uErr := runNativeOutputCase(ctx, deps, cmd, true)
		if uErr != nil {
			return uErr
		}
		if !compU.Succeeded() || compU.Truncated() || !bytes.Equal(gotU, payload) {
			return errors.New("nativemux UnboundedOutput=true 输出字节不匹配")
		}
		return nil
	})
	if runErr != nil {
		t.Fatalf("nativemux UnboundedOutput 验证失败: %v", runErr)
	}
}

func newTestNativeClientDeps(n *conc.Nursery, sockPath string) nativemux.ClientDeps {
	return nativemux.ClientDeps{
		LifeNursery: n,
		IsAlive:     func() bool { return true },
		MasterPID:   uint32(os.Getpid()),
		Endpoint:    "127.0.0.1:22",
		DialUnix: func(dCtx context.Context) (*net.UnixConn, error) {
			var d net.Dialer
			c, dErr := d.DialContext(dCtx, "unix", sockPath)
			if dErr != nil {
				return nil, dErr
			}
			uc, ok := c.(*net.UnixConn)
			if !ok {
				_ = c.Close()
				return nil, errors.New("not unix conn")
			}
			return uc, nil
		},
	}
}
