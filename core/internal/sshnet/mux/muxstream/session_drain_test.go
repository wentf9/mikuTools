package muxstream_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.uber.org/goleak"
	"golang.org/x/crypto/ssh"

	"github.com/wentf9/xops-cli/core/conc"
	"github.com/wentf9/xops-cli/core/domain/execution"
	"github.com/wentf9/xops-cli/core/internal/sshnet/dial/remotesess"
	"github.com/wentf9/xops-cli/core/internal/sshnet/mux/muxstream"
	"github.com/wentf9/xops-cli/core/ports"
	"github.com/wentf9/xops-cli/core/ports/tck"
)

type naturalCloserScriptedSession struct {
	*scriptedRemoteSession
	closesOnExit bool
}

func (s *naturalCloserScriptedSession) ClosesOutputOnExit() bool {
	return s.closesOnExit
}

type delayedSlowWriter struct {
	delayOnce sync.Once
	delay     time.Duration
	ctx       context.Context
	buf       bytes.Buffer
}

func (w *delayedSlowWriter) Write(p []byte) (int, error) {
	w.delayOnce.Do(func() {
		timer := time.NewTimer(w.delay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-w.ctx.Done():
		}
	})
	return w.buf.Write(p)
}

type failWriteAfterNConn struct {
	net.Conn
	allowWrites int32
	writes      atomic.Int32
	failErr     error
	blockReadCh chan struct{}
	closeOnce   sync.Once
}

func newFailWriteAfterNConn(inner net.Conn, allowWrites int32, failErr error) *failWriteAfterNConn {
	return &failWriteAfterNConn{
		Conn:        inner,
		allowWrites: allowWrites,
		failErr:     failErr,
		blockReadCh: make(chan struct{}),
	}
}

func (c *failWriteAfterNConn) Read(p []byte) (int, error) {
	// 前几次握手读正常透传；在写失败触发后阻塞直至 Close()，模拟客户端仅单向关闭读端（half-close read side）。
	if c.writes.Load() > c.allowWrites {
		<-c.blockReadCh
		return 0, net.ErrClosed
	}
	return c.Conn.Read(p)
}

func (c *failWriteAfterNConn) Write(p []byte) (int, error) {
	if c.writes.Add(1) > c.allowWrites {
		return 0, c.failErr
	}
	return c.Conn.Write(p)
}

func (c *failWriteAfterNConn) Close() error {
	c.closeOnce.Do(func() { close(c.blockReadCh) })
	return c.Conn.Close()
}

func makeDrainPayload(size int) []byte {
	buf := make([]byte, size)
	for i := range buf {
		buf[i] = byte((i*29 + 13) & 0xff)
	}
	return buf
}

func newMuxLoopbackSSHClient(t *testing.T, payload []byte) (*ssh.Client, func()) {
	t.Helper()
	_, hostPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	hostSigner, err := ssh.NewSignerFromKey(hostPriv)
	if err != nil {
		t.Fatalf("NewSignerFromKey: %v", err)
	}
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	srvN, err := conc.NewNursery(context.Background())
	if err != nil {
		_ = ln.Close()
		t.Fatalf("NewNursery(srv): %v", err)
	}
	_ = srvN.Go(func(context.Context) error {
		defer func() { _ = ln.Close() }()
		srvConn, aErr := ln.Accept()
		if aErr != nil {
			return nil
		}
		serveMuxLoopbackSSH(srvConn, hostSigner, payload)
		return nil
	})
	var nd net.Dialer
	cliConn, err := nd.DialContext(context.Background(), "tcp", ln.Addr().String())
	if err != nil {
		_ = ln.Close()
		_ = srvN.Close()
		t.Fatalf("DialContext: %v", err)
	}
	cc, cchans, creqs, err := ssh.NewClientConn(cliConn, ln.Addr().String(), &ssh.ClientConfig{
		User:            "ops",
		HostKeyCallback: ssh.FixedHostKey(hostSigner.PublicKey()),
	})
	if err != nil {
		_ = cliConn.Close()
		_ = ln.Close()
		_ = srvN.Close()
		t.Fatalf("NewClientConn: %v", err)
	}
	client := ssh.NewClient(cc, cchans, creqs)
	return client, func() {
		_ = client.Close()
		_ = cliConn.Close()
		_ = ln.Close()
		_ = srvN.Close()
	}
}

func serveMuxLoopbackSSH(srvConn net.Conn, hostSigner ssh.Signer, payload []byte) {
	defer func() { _ = srvConn.Close() }()
	cfg := &ssh.ServerConfig{NoClientAuth: true}
	cfg.AddHostKey(hostSigner)
	sc, chans, reqs, err := ssh.NewServerConn(srvConn, cfg)
	if err != nil {
		return
	}
	defer func() { _ = sc.Close() }()
	_ = conc.RunWait(context.Background(), func(_ context.Context, inner *conc.Nursery) error {
		_ = inner.Go(func(context.Context) error { ssh.DiscardRequests(reqs); return nil })
		for nc := range chans {
			acceptMuxPayloadChan(inner, nc, payload)
		}
		return nil
	})
}

func acceptMuxPayloadChan(inner *conc.Nursery, nc ssh.NewChannel, payload []byte) {
	ch, creqs, err := nc.Accept()
	if err != nil {
		return
	}
	_ = inner.Go(func(context.Context) error {
		defer func() { _ = ch.Close() }()
		for r := range creqs {
			if r.WantReply {
				_ = r.Reply(true, nil)
			}
			if r.Type != "exec" {
				continue
			}
			_, _ = ch.Write(payload)
			var status [4]byte
			binary.BigEndian.PutUint32(status[:], 0)
			_, _ = ch.SendRequest("exit-status", false, status[:])
			_ = ch.CloseWrite()
			return nil
		}
		return nil
	})
}

func TestMuxStream_WaitOutputDrainSlowClientOver50ms(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	const payloadSize = 640 << 10 // 640 KiB > 512 KiB
	payload := makeDrainPayload(payloadSize)

	t.Run("NaturalCloserDrainsFullPayloadPast50msCutoff", func(t *testing.T) {
		verifyNaturalCloserDrainOver50ms(t, ctx, payload)
	})
	t.Run("ProductionRemoteSessNewFromChannelDrainsPast50msCutoff", func(t *testing.T) {
		verifyRemoteSessDrainOver50ms(t, ctx, payload)
	})
	t.Run("FallbackStubWithoutNaturalCloserUses50msTimer", func(t *testing.T) {
		verifyFallbackStub50msTimer(t, ctx)
	})
}

func verifyNaturalCloserDrainOver50ms(t *testing.T, ctx context.Context, payload []byte) {
	t.Helper()
	base := newScriptedSession(func(_ context.Context, _ execution.CommandPlan, _ ports.ExecStreams, _, _ *io.PipeWriter) (execution.ExecutionOutcome, error) {
		return execution.NewOutcomeCompleted(execution.NewExitCode(0), false)
	}, nil)
	srvSess := &naturalCloserScriptedSession{scriptedRemoteSession: base, closesOnExit: true}
	cliPipe, srvPipe := net.Pipe()
	slowOut := &delayedSlowWriter{delay: 150 * time.Millisecond, ctx: ctx}

	start := time.Now()
	err := conc.RunWait(ctx, func(_ context.Context, n *conc.Nursery) error {
		if gErr := n.Go(func(c context.Context) error {
			muxstream.ServeSessionBridge(c, srvPipe, srvSess)
			return nil
		}); gErr != nil {
			return gErr
		}
		return runNaturalCloserDrainClient(t, ctx, n, cliPipe, base, payload, slowOut)
	})
	if err != nil {
		t.Fatalf("NaturalCloser 慢消费排空失败: %v", err)
	}
	if elapsed := time.Since(start); elapsed < 150*time.Millisecond {
		t.Fatalf("慢消费延迟未生效: elapsed=%v, 期望 >=150ms", elapsed)
	}
	if !bytes.Equal(slowOut.buf.Bytes(), payload) {
		t.Fatalf("输出截断或损坏: got=%d bytes, want=%d bytes", slowOut.buf.Len(), len(payload))
	}
}

func runNaturalCloserDrainClient(
	t *testing.T,
	ctx context.Context,
	n *conc.Nursery,
	cliPipe net.Conn,
	base *scriptedRemoteSession,
	payload []byte,
	slowOut io.Writer,
) error {
	rs, rErr := muxstream.NewRemoteSession(n, func() bool { return true }, cliPipe)
	if rErr != nil {
		return rErr
	}
	defer func() { _ = rs.Close() }()
	if sErr := rs.Start(ctx, tck.MustCommandPlan(t, "emit-640k"), ports.ExecStreams{Stdout: slowOut}); sErr != nil {
		return sErr
	}
	if gErr := n.Go(func(context.Context) error {
		_, _ = base.outW.Write(payload)
		_ = base.outW.Close()
		_ = base.errW.Close()
		return nil
	}); gErr != nil {
		return gErr
	}
	out, wErr := rs.Wait(ctx)
	if wErr != nil {
		return wErr
	}
	comp, ok := out.(*execution.OutcomeCompleted)
	if !ok || !comp.Succeeded() || comp.Truncated() {
		return errors.New("慢消费排空期望 OutcomeCompleted(0, truncated=false)")
	}
	return nil
}

func verifyRemoteSessDrainOver50ms(t *testing.T, ctx context.Context, payload []byte) {
	t.Helper()
	sshCli, closeSSH := newMuxLoopbackSSHClient(t, payload)
	defer closeSSH()

	cliPipe, srvPipe := net.Pipe()
	slowOut := &delayedSlowWriter{delay: 150 * time.Millisecond, ctx: ctx}

	err := conc.RunWait(ctx, func(_ context.Context, n *conc.Nursery) error {
		ch, reqs, oErr := sshCli.OpenChannel("session", nil)
		if oErr != nil {
			return oErr
		}
		upstream, uErr := remotesess.NewFromChannel(n, func() bool { return true }, ch, reqs, remotesess.SessionHooks{})
		if uErr != nil {
			return uErr
		}
		defer func() { _ = upstream.Close() }()

		if gErr := n.Go(func(c context.Context) error {
			muxstream.ServeSessionBridge(c, srvPipe, upstream)
			return nil
		}); gErr != nil {
			return gErr
		}
		return runSlowClientExec(t, ctx, n, cliPipe, "emit-640k-real", slowOut)
	})
	if err != nil {
		t.Fatalf("真实 remotesess.NewFromChannel 慢消费排空失败: %v", err)
	}
	if !bytes.Equal(slowOut.buf.Bytes(), payload) {
		t.Fatalf("真实 remotesess 输出截断或损坏: got=%d bytes, want=%d bytes", slowOut.buf.Len(), len(payload))
	}
}

func runSlowClientExec(t *testing.T, ctx context.Context, n *conc.Nursery, cliPipe net.Conn, cmdText string, dst io.Writer) error {
	rs, rErr := muxstream.NewRemoteSession(n, func() bool { return true }, cliPipe)
	if rErr != nil {
		return rErr
	}
	defer func() { _ = rs.Close() }()
	if sErr := rs.Start(ctx, tck.MustCommandPlan(t, cmdText), ports.ExecStreams{Stdout: dst}); sErr != nil {
		return sErr
	}
	out, wErr := rs.Wait(ctx)
	if wErr != nil {
		return wErr
	}
	comp, ok := out.(*execution.OutcomeCompleted)
	if !ok || !comp.Succeeded() || comp.Truncated() {
		return errors.New("真实 remotesess 慢消费排空期望 OutcomeCompleted(0, truncated=false)")
	}
	return nil
}

func verifyFallbackStub50msTimer(t *testing.T, ctx context.Context) {
	t.Helper()
	// 模拟 sim/memtree 壳会话：Wait 已返回但输出管道仅在 Close() 后才关闭。
	srvSess := newScriptedSession(func(_ context.Context, _ execution.CommandPlan, _ ports.ExecStreams, _, _ *io.PipeWriter) (execution.ExecutionOutcome, error) {
		return execution.NewOutcomeCompleted(execution.NewExitCode(0), false)
	}, nil)
	cliPipe, srvPipe := net.Pipe()
	err := conc.RunWait(ctx, func(_ context.Context, n *conc.Nursery) error {
		if gErr := n.Go(func(c context.Context) error {
			muxstream.ServeSessionBridge(c, srvPipe, srvSess)
			return nil
		}); gErr != nil {
			return gErr
		}
		rs, rErr := muxstream.NewRemoteSession(n, func() bool { return true }, cliPipe)
		if rErr != nil {
			return rErr
		}
		defer func() { _ = rs.Close() }()
		if sErr := rs.Start(ctx, tck.MustCommandPlan(t, "stub-shell"), ports.ExecStreams{}); sErr != nil {
			return sErr
		}
		out, wErr := rs.Wait(ctx)
		if wErr != nil {
			return wErr
		}
		if comp, ok := out.(*execution.OutcomeCompleted); !ok || !comp.Succeeded() {
			return errors.New("兜底 50ms 定时器路径期望 OutcomeCompleted(0)")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("未实现 naturalOutputEOFCloser 的兜底路径失败: %v", err)
	}
}

func TestMuxStream_ClientHalfCloseWriteErrorNoDeadlock(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	base := newScriptedSession(func(_ context.Context, _ execution.CommandPlan, _ ports.ExecStreams, _, _ *io.PipeWriter) (execution.ExecutionOutcome, error) {
		return execution.NewOutcomeCompleted(execution.NewExitCode(0), false)
	}, nil)
	srvSess := &naturalCloserScriptedSession{scriptedRemoteSession: base, closesOnExit: true}

	cliPipe, rawSrvPipe := net.Pipe()
	// 第 1 次 Write 为 SessMsgStarted，第 2 次为首帧 stdout，第 3 次起模拟客户端半关闭读端触发 EPIPE/ErrClosedPipe。
	srvPipe := newFailWriteAfterNConn(rawSrvPipe, 2, io.ErrClosedPipe)

	bridgeDone := make(chan struct{})
	producerDone := make(chan struct{})
	err := conc.RunWait(ctx, func(_ context.Context, n *conc.Nursery) error {
		if gErr := n.Go(func(c context.Context) error {
			defer close(bridgeDone)
			muxstream.ServeSessionBridge(c, srvPipe, srvSess)
			return nil
		}); gErr != nil {
			return gErr
		}
		rs, rErr := muxstream.NewRemoteSession(n, func() bool { return true }, cliPipe)
		if rErr != nil {
			return rErr
		}
		defer func() { _ = rs.Close() }()
		if sErr := rs.Start(ctx, tck.MustCommandPlan(t, "stream-big"), ports.ExecStreams{Stdout: io.Discard}); sErr != nil {
			return sErr
		}
		if gErr := n.Go(func(context.Context) error {
			defer close(producerDone)
			chunk := bytes.Repeat([]byte("Z"), 64*1024)
			for range 16 {
				if _, wErr := base.outW.Write(chunk); wErr != nil {
					return nil
				}
			}
			_ = base.outW.Close()
			_ = base.errW.Close()
			return nil
		}); gErr != nil {
			return gErr
		}
		timer := time.NewTimer(3 * time.Second)
		defer timer.Stop()
		select {
		case <-bridgeDone:
		case <-timer.C:
			return errors.New("客户端半关闭写失败后 ServeSessionBridge 死锁未收敛")
		}
		select {
		case <-producerDone:
		case <-timer.C:
			return errors.New("客户端半关闭写失败后上游输出泵未被 sess.Close 解除阻塞")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("客户端半关闭防死锁验证失败: %v", err)
	}
}

func runMuxUnboundedCase(
	t *testing.T,
	ctx context.Context,
	cmd execution.CommandPlan,
	payload []byte,
	unbounded bool,
) (*execution.OutcomeCompleted, []byte) {
	t.Helper()
	base := newScriptedSession(func(_ context.Context, _ execution.CommandPlan, _ ports.ExecStreams, _, _ *io.PipeWriter) (execution.ExecutionOutcome, error) {
		return execution.NewOutcomeCompleted(execution.NewExitCode(0), false)
	}, nil)
	srvSess := &naturalCloserScriptedSession{scriptedRemoteSession: base, closesOnExit: true}
	cliPipe, srvPipe := net.Pipe()
	var outBuf bytes.Buffer
	var gotComp *execution.OutcomeCompleted

	err := conc.RunWait(ctx, func(_ context.Context, n *conc.Nursery) error {
		if gErr := n.Go(func(c context.Context) error {
			muxstream.ServeSessionBridge(c, srvPipe, srvSess)
			return nil
		}); gErr != nil {
			return gErr
		}
		var runErr error
		gotComp, runErr = runMuxUnboundedClient(ctx, n, cliPipe, base, cmd, payload, &outBuf, unbounded)
		return runErr
	})
	if err != nil {
		t.Fatalf("muxstream runCase(unbounded=%v): %v", unbounded, err)
	}
	return gotComp, outBuf.Bytes()
}

func runMuxUnboundedClient(
	ctx context.Context,
	n *conc.Nursery,
	cliPipe net.Conn,
	base *scriptedRemoteSession,
	cmd execution.CommandPlan,
	payload []byte,
	outBuf *bytes.Buffer,
	unbounded bool,
) (*execution.OutcomeCompleted, error) {
	rs, rErr := muxstream.NewRemoteSession(n, func() bool { return true }, cliPipe)
	if rErr != nil {
		return nil, rErr
	}
	defer func() { _ = rs.Close() }()
	if !rs.ClosesOutputOnExit() {
		return nil, errors.New("有效 muxstream.RemoteSession.ClosesOutputOnExit() 必须返回 true")
	}
	if sErr := rs.Start(ctx, cmd, ports.ExecStreams{Stdout: outBuf, UnboundedOutput: unbounded}); sErr != nil {
		return nil, sErr
	}
	if gErr := n.Go(func(context.Context) error {
		_, _ = base.outW.Write(payload)
		_ = base.outW.Close()
		_ = base.errW.Close()
		return nil
	}); gErr != nil {
		return nil, gErr
	}
	out, wErr := rs.Wait(ctx)
	if wErr != nil {
		return nil, wErr
	}
	comp, ok := out.(*execution.OutcomeCompleted)
	if !ok {
		return nil, errors.New("期望 OutcomeCompleted")
	}
	return comp, nil
}

func TestMuxStream_UnboundedOutputAndBoundedCapOver4MiB(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	var zero muxstream.RemoteSession
	if zero.ClosesOutputOnExit() {
		t.Fatal("零值 muxstream.RemoteSession.ClosesOutputOnExit() 必须返回 false")
	}

	const payloadSize = 5 << 20 // 5 MiB > DefaultMaxOutputBytes (4 MiB)
	payload := makeDrainPayload(payloadSize)
	cmd := tck.MustCommandPlan(t, "emit-5m-mux")

	t.Run("BoundedCapsAtDefault4MiB", func(t *testing.T) {
		comp, got := runMuxUnboundedCase(t, ctx, cmd, payload, false)
		if !comp.Succeeded() || !comp.Truncated() {
			t.Fatalf("UnboundedOutput=false 期望 OutcomeCompleted(0, truncated=true)，实际=%#v", comp)
		}
		if uint64(len(got)) != execution.DefaultMaxOutputBytes || !bytes.Equal(got, payload[:execution.DefaultMaxOutputBytes]) {
			t.Fatalf("UnboundedOutput=false 输出长度=%d (期望 %d) 或字节内容不匹配", len(got), execution.DefaultMaxOutputBytes)
		}
	})

	t.Run("UnboundedStreamsOver4MiBCleanly", func(t *testing.T) {
		comp, got := runMuxUnboundedCase(t, ctx, cmd, payload, true)
		if !comp.Succeeded() || comp.Truncated() {
			t.Fatalf("UnboundedOutput=true 期望 OutcomeCompleted(0, truncated=false)，实际=%#v", comp)
		}
		if !bytes.Equal(got, payload) {
			t.Fatalf("UnboundedOutput=true 输出长度=%d (期望 %d) 或字节内容不匹配", len(got), len(payload))
		}
	})
}
