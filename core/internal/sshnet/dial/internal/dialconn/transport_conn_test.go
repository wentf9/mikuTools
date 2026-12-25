package dialconn_test

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"go.uber.org/goleak"
	"golang.org/x/crypto/ssh"

	"github.com/wentf9/xops-cli/core/conc"
	"github.com/wentf9/xops-cli/core/internal/sshnet/dial/internal/dialconn"
	"github.com/wentf9/xops-cli/core/ports"
)

func TestNew_NilSSHConnFailsClosedAndClosesRawConn(t *testing.T) {
	t.Parallel()
	c1, c2 := net.Pipe()
	defer func() { _ = c2.Close() }()

	tc, err := dialconn.New(dialconn.Config{RawConn: c1})
	if !errors.Is(err, ports.ErrInvalidArgument) {
		t.Fatalf("New(nil SSHConn) err = %v, want ErrInvalidArgument", err)
	}
	if tc != nil {
		t.Fatalf("New(nil SSHConn) returned non-nil TransportConn")
	}
	if _, rErr := c2.Read(make([]byte, 1)); rErr == nil {
		t.Fatalf("expected peer net.Pipe read to fail after RawConn closed")
	}
}

func TestZeroValueTransportConn_FailsClosed(t *testing.T) {
	t.Parallel()
	var zero dialconn.TransportConn
	if zero.IsAlive() {
		t.Fatal("zero TransportConn must not be alive")
	}
	if zero.HopDigest().IsValid() {
		t.Fatal("zero TransportConn HopDigest must be invalid")
	}
	if zero.Endpoint().IsValid() {
		t.Fatal("zero TransportConn Endpoint must be invalid")
	}
	if zero.SSHClient() != nil {
		t.Fatal("zero TransportConn SSHClient must be nil")
	}
	select {
	case <-zero.WaitDone():
	default:
		t.Fatal("zero TransportConn WaitDone channel must be closed")
	}
	if err := zero.Close(); err != nil {
		t.Fatalf("zero TransportConn Close() err = %v, want nil", err)
	}
	ctx := context.Background()
	if _, _, err := zero.OpenChannel(ctx, "session", nil); !errors.Is(err, ports.ErrClosed) {
		t.Fatalf("OpenChannel err = %v, want ErrClosed", err)
	}
	if _, _, err := zero.SendGlobalRequest(ctx, "keepalive@openssh.com", true, nil); !errors.Is(err, ports.ErrClosed) {
		t.Fatalf("SendGlobalRequest err = %v, want ErrClosed", err)
	}
	if _, err := zero.OpenRemoteFS(ctx); !errors.Is(err, ports.ErrClosed) {
		t.Fatalf("OpenRemoteFS err = %v, want ErrClosed", err)
	}
	if _, err := zero.ActiveChannels(ctx); !errors.Is(err, ports.ErrClosed) {
		t.Fatalf("ActiveChannels err = %v, want ErrClosed", err)
	}
}

type stubCloseSSHConn struct {
	closeFn  func() error
	waitCh   chan struct{}
	closeSeq sync.Once
}

func newStubCloseSSHConn(closeFn func() error) *stubCloseSSHConn {
	return &stubCloseSSHConn{closeFn: closeFn, waitCh: make(chan struct{})}
}

func (*stubCloseSSHConn) User() string          { return "u" }
func (*stubCloseSSHConn) SessionID() []byte     { return []byte("sid") }
func (*stubCloseSSHConn) ClientVersion() []byte { return []byte("SSH-2.0-c") }
func (*stubCloseSSHConn) ServerVersion() []byte { return []byte("SSH-2.0-s") }
func (*stubCloseSSHConn) RemoteAddr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 22}
}
func (*stubCloseSSHConn) LocalAddr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 10000}
}
func (*stubCloseSSHConn) SendRequest(string, bool, []byte) (bool, []byte, error) {
	return false, nil, io.EOF
}
func (*stubCloseSSHConn) OpenChannel(string, []byte) (ssh.Channel, <-chan *ssh.Request, error) {
	return nil, nil, io.EOF
}
func (s *stubCloseSSHConn) Close() error {
	s.closeSeq.Do(func() { close(s.waitCh) })
	if s.closeFn != nil {
		return s.closeFn()
	}
	return nil
}
func (s *stubCloseSSHConn) Wait() error {
	<-s.waitCh
	return io.EOF
}

type cachingCloseNetConn struct {
	net.Conn
	once sync.Once
	err  error
}

func (c *cachingCloseNetConn) Close() error {
	c.once.Do(func() {
		if c.Conn != nil {
			_ = c.Conn.Close()
		}
	})
	return c.err
}

func mustRealPeerDisconnectErr(t *testing.T) error {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	defer func() { _ = ln.Close() }()

	dialed := make(chan struct{})
	accepted := make(chan error, 1)
	srvNursery, err := conc.NewNursery(context.Background())
	if err != nil {
		t.Fatalf("NewNursery: %v", err)
	}
	defer func() { _ = srvNursery.Close() }()
	if gErr := srvNursery.Go(func(context.Context) error {
		srv, aErr := ln.Accept()
		if aErr != nil {
			accepted <- aErr
			return nil
		}
		<-dialed
		if tcpSrv, ok := srv.(*net.TCPConn); ok {
			_ = tcpSrv.SetLinger(0)
		}
		_ = srv.Close()
		accepted <- nil
		return nil
	}); gErr != nil {
		t.Fatalf("srvNursery.Go: %v", gErr)
	}

	cli, err := net.DialTimeout("tcp", ln.Addr().String(), 2*time.Second)
	if err != nil {
		close(dialed)
		t.Fatalf("net.DialTimeout: %v", err)
	}
	close(dialed)
	defer func() { _ = cli.Close() }()
	if aErr := <-accepted; aErr != nil {
		t.Fatalf("Accept: %v", aErr)
	}

	_ = cli.SetDeadline(time.Now().Add(2 * time.Second))
	var buf [1]byte
	_, rErr := cli.Read(buf[:])
	if _, wErr := cli.Write([]byte("x")); wErr != nil {
		return wErr
	}
	if rErr != nil && !errors.Is(rErr, io.EOF) {
		return rErr
	}
	t.Fatal("expected real OS peer-disconnect error after TCP RST")
	return nil
}

func newTestTransportConn(t *testing.T, sshConn ssh.Conn, rawConn net.Conn) *dialconn.TransportConn {
	t.Helper()
	chans := make(chan ssh.NewChannel)
	reqs := make(chan *ssh.Request)
	close(chans)
	close(reqs)
	tc, err := dialconn.New(dialconn.Config{
		SSHConn: sshConn,
		Chans:   chans,
		Reqs:    reqs,
		RawConn: rawConn,
	})
	if err != nil {
		t.Fatalf("dialconn.New: %v", err)
	}
	return tc
}

func TestTransportConn_CloseConvergesPeerDisconnectAndDeduplicatesCachedErr(t *testing.T) {
	defer goleak.VerifyNone(t)
	peerErr := mustRealPeerDisconnectErr(t)

	// 1. 对端断连错经由 sshConn.Close 与 caching rawConn.Close 返回时应整体收敛为 nil。
	rawBenign := &cachingCloseNetConn{err: peerErr}
	sshBenign := newStubCloseSSHConn(rawBenign.Close)
	tcBenign := newTestTransportConn(t, sshBenign, rawBenign)
	if err := tcBenign.Close(); err != nil {
		t.Fatalf("TransportConn.Close(peerDisconnect=%v) = %v, want nil", peerErr, err)
	}

	// 2. 同一非良性错误被 caching rawConn 在 client.Close 与 rawConn.Close 两次返回时只保留一次。
	errCached := errors.New("unique-cached-close-error")
	rawDup := &cachingCloseNetConn{err: errCached}
	sshDup := newStubCloseSSHConn(rawDup.Close)
	tcDup := newTestTransportConn(t, sshDup, rawDup)
	dupErr := tcDup.Close()
	if !errors.Is(dupErr, errCached) {
		t.Fatalf("TransportConn.Close(cached) = %v, want %v", dupErr, errCached)
	}
	if count := strings.Count(dupErr.Error(), errCached.Error()); count != 1 {
		t.Fatalf("TransportConn.Close(cached) 重复拼接同一错误 %d 次: %q", count, dupErr.Error())
	}

	// 3. client.Close 与 rawConn.Close 返回两个不同非良性错误时，二者均须保留。
	errClient := errors.New("distinct-client-close-error")
	errRaw := errors.New("distinct-raw-close-error")
	rawDistinct := &cachingCloseNetConn{err: errRaw}
	sshDistinct := newStubCloseSSHConn(func() error { return errClient })
	tcDistinct := newTestTransportConn(t, sshDistinct, rawDistinct)
	bothErr := tcDistinct.Close()
	if !errors.Is(bothErr, errClient) || !errors.Is(bothErr, errRaw) {
		t.Fatalf("TransportConn.Close(distinct) = %v, want both %v and %v", bothErr, errClient, errRaw)
	}
}
