package remotesess_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"net"
	"testing"
	"time"

	"go.uber.org/goleak"
	"golang.org/x/crypto/ssh"

	"github.com/wentf9/xops-cli/core/conc"
	"github.com/wentf9/xops-cli/core/domain/execution"
	"github.com/wentf9/xops-cli/core/internal/sshnet/dial/remotesess"
	"github.com/wentf9/xops-cli/core/ports"
	"github.com/wentf9/xops-cli/core/ports/tck"
)

func makeDeterministicPayload(size int) []byte {
	buf := make([]byte, size)
	for i := range buf {
		buf[i] = byte((i*31 + 17) & 0xff)
	}
	return buf
}

func newPayloadLoopbackSSHClient(t *testing.T, payload []byte) (*ssh.Client, func()) {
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
		servePayloadLoopbackSSH(srvConn, hostSigner, payload)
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

func servePayloadLoopbackSSH(srvConn net.Conn, hostSigner ssh.Signer, payload []byte) {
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
			acceptPayloadSessionChan(inner, nc, payload)
		}
		return nil
	})
}

func acceptPayloadSessionChan(inner *conc.Nursery, nc ssh.NewChannel, payload []byte) {
	ch, creqs, err := nc.Accept()
	if err != nil {
		return
	}
	_ = inner.Go(func(context.Context) error {
		defer func() { _ = ch.Close() }()
		for r := range creqs {
			if r.Type != "exec" {
				if r.WantReply {
					_ = r.Reply(true, nil)
				}
				continue
			}
			if r.WantReply {
				_ = r.Reply(true, nil)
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

func TestSession_ClosesOutputOnExitContract(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx := context.Background()

	var zero remotesess.Session
	if zero.ClosesOutputOnExit() {
		t.Fatal("零值 Session.ClosesOutputOnExit() 必须返回 false")
	}

	cli, closePair := newLoopbackSSHClient(t)
	defer closePair()

	n, err := conc.NewNursery(ctx)
	if err != nil {
		t.Fatalf("NewNursery: %v", err)
	}
	defer func() { _ = n.Close() }()

	sshSess, err := cli.NewSession()
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	legacySess, err := remotesess.New(n, func() bool { return true }, sshSess)
	if err != nil {
		t.Fatalf("remotesess.New: %v", err)
	}
	if legacySess.ClosesOutputOnExit() {
		t.Fatal("legacy New(s.ch==nil) Session.ClosesOutputOnExit() 必须返回 false")
	}
	_ = legacySess.Close()

	ch, reqs, err := cli.OpenChannel("session", nil)
	if err != nil {
		t.Fatalf("OpenChannel: %v", err)
	}
	chanSess, err := remotesess.NewFromChannel(n, func() bool { return true }, ch, reqs, remotesess.SessionHooks{})
	if err != nil {
		t.Fatalf("NewFromChannel: %v", err)
	}
	if !chanSess.ClosesOutputOnExit() {
		t.Fatal("生产 NewFromChannel Session.ClosesOutputOnExit() 必须返回 true")
	}
	_ = chanSess.Close()
}

func runChannelPayloadCase(
	t *testing.T,
	ctx context.Context,
	n *conc.Nursery,
	cli *ssh.Client,
	cmd execution.CommandPlan,
	unbounded bool,
) (*execution.OutcomeCompleted, []byte) {
	t.Helper()
	ch, reqs, err := cli.OpenChannel("session", nil)
	if err != nil {
		t.Fatalf("OpenChannel: %v", err)
	}
	sess, err := remotesess.NewFromChannel(n, func() bool { return true }, ch, reqs, remotesess.SessionHooks{})
	if err != nil {
		t.Fatalf("NewFromChannel: %v", err)
	}
	defer func() { _ = sess.Close() }()

	var outBuf bytes.Buffer
	if sErr := sess.Start(ctx, cmd, ports.ExecStreams{Stdout: &outBuf, UnboundedOutput: unbounded}); sErr != nil {
		t.Fatalf("Start(unbounded=%v): %v", unbounded, sErr)
	}
	out, wErr := sess.Wait(ctx)
	if wErr != nil {
		t.Fatalf("Wait(unbounded=%v): %v", unbounded, wErr)
	}
	comp, ok := out.(*execution.OutcomeCompleted)
	if !ok {
		t.Fatalf("期望 OutcomeCompleted，实际 %#v", out)
	}
	return comp, outBuf.Bytes()
}

func TestSession_UnboundedOutputAndDefaultCapOver4MiB(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	const payloadSize = 5 << 20 // 5 MiB > DefaultMaxOutputBytes (4 MiB)
	payload := makeDeterministicPayload(payloadSize)

	cli, closePair := newPayloadLoopbackSSHClient(t, payload)
	defer closePair()

	n, err := conc.NewNursery(ctx)
	if err != nil {
		t.Fatalf("NewNursery: %v", err)
	}
	defer func() { _ = n.Close() }()

	cmd := tck.MustCommandPlan(t, "emit-5m")
	if cmd.MaxOutputBytes() != execution.DefaultMaxOutputBytes {
		t.Fatalf("默认 MaxOutputBytes = %d, 期望 %d", cmd.MaxOutputBytes(), execution.DefaultMaxOutputBytes)
	}

	t.Run("BoundedDefaultCapsAtMaxOutputBytes", func(t *testing.T) {
		comp, got := runChannelPayloadCase(t, ctx, n, cli, cmd, false)
		if !comp.Succeeded() || !comp.Truncated() {
			t.Fatalf("默认有界模式期望 OutcomeCompleted(0, truncated=true)，实际 out=%#v", comp)
		}
		if uint64(len(got)) != execution.DefaultMaxOutputBytes || !bytes.Equal(got, payload[:execution.DefaultMaxOutputBytes]) {
			t.Fatalf("默认有界输出长度=%d (期望 %d) 或前缀字节内容不匹配", len(got), execution.DefaultMaxOutputBytes)
		}
	})

	t.Run("UnboundedStreamsOver4MiBCleanly", func(t *testing.T) {
		comp, got := runChannelPayloadCase(t, ctx, n, cli, cmd, true)
		if !comp.Succeeded() || comp.Truncated() {
			t.Fatalf("UnboundedOutput=true 期望 OutcomeCompleted(0, truncated=false)，实际 out=%#v", comp)
		}
		if !bytes.Equal(got, payload) {
			t.Fatalf("UnboundedOutput=true 输出长度=%d (期望 %d) 或字节内容不匹配", len(got), len(payload))
		}
	})
}
