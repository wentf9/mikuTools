package remotesess_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"go.uber.org/goleak"
	"golang.org/x/crypto/ssh"

	"github.com/wentf9/xops-cli/core/conc"
	"github.com/wentf9/xops-cli/core/internal/sshnet/dial/remotesess"
)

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

type closeErrChannel struct {
	closeErr      error
	closeWriteErr error
	once          sync.Once
	closedCh      chan struct{}
}

func newCloseErrChannel(closeErr, closeWriteErr error) *closeErrChannel {
	return &closeErrChannel{
		closeErr:      closeErr,
		closeWriteErr: closeWriteErr,
		closedCh:      make(chan struct{}),
	}
}

func (c *closeErrChannel) Read([]byte) (int, error) {
	<-c.closedCh
	return 0, io.EOF
}

func (c *closeErrChannel) Write(p []byte) (int, error) { return len(p), nil }
func (c *closeErrChannel) CloseWrite() error           { return c.closeWriteErr }
func (c *closeErrChannel) Close() error {
	c.once.Do(func() { close(c.closedCh) })
	return c.closeErr
}
func (*closeErrChannel) SendRequest(string, bool, []byte) (bool, error) { return true, nil }
func (*closeErrChannel) Stderr() io.ReadWriter                          { return bytes.NewBuffer(nil) }

func TestSessionAndStdinPipe_CloseConvergesPeerDisconnectAndPreservesUnexpectedErr(t *testing.T) {
	defer goleak.VerifyNone(t)
	peerErr := mustRealPeerDisconnectErr(t)
	errUnexpected := errors.New("unexpected session close error")

	n, err := conc.NewNursery(context.Background())
	if err != nil {
		t.Fatalf("NewNursery: %v", err)
	}
	defer func() { _ = n.Close() }()

	// 1. 对端断连导致的 Close / CloseWrite 错误均收敛为 nil。
	chBenign := newCloseErrChannel(peerErr, peerErr)
	reqsBenign := make(chan *ssh.Request)
	close(reqsBenign)
	sessBenign, err := remotesess.NewFromChannel(n, func() bool { return true }, chBenign, reqsBenign, remotesess.SessionHooks{})
	if err != nil {
		t.Fatalf("NewFromChannel(benign): %v", err)
	}
	stdinPipe, err := sessBenign.StdinPipe()
	if err != nil {
		t.Fatalf("StdinPipe(benign): %v", err)
	}
	if pErr := stdinPipe.Close(); pErr != nil {
		t.Fatalf("StdinPipe.Close(%v) 应收敛为 nil，实际 %v", peerErr, pErr)
	}
	if cErr := sessBenign.Close(); cErr != nil {
		t.Fatalf("Session.Close(%v) 应收敛为 nil，实际 %v", peerErr, cErr)
	}

	// 2. 非良性关闭错误必须保留透传。
	chBad := newCloseErrChannel(errUnexpected, errUnexpected)
	reqsBad := make(chan *ssh.Request)
	close(reqsBad)
	sessBad, err := remotesess.NewFromChannel(n, func() bool { return true }, chBad, reqsBad, remotesess.SessionHooks{})
	if err != nil {
		t.Fatalf("NewFromChannel(bad): %v", err)
	}
	stdinBad, err := sessBad.StdinPipe()
	if err != nil {
		t.Fatalf("StdinPipe(bad): %v", err)
	}
	if pErr := stdinBad.Close(); !errors.Is(pErr, errUnexpected) {
		t.Fatalf("StdinPipe.Close(unexpected) 必须透传，实际 %v", pErr)
	}
	if cErr := sessBad.Close(); !errors.Is(cErr, errUnexpected) {
		t.Fatalf("Session.Close(unexpected) 必须透传，实际 %v", cErr)
	}
}
