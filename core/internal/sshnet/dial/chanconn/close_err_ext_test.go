package chanconn_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"go.uber.org/goleak"
	"golang.org/x/crypto/ssh"

	"github.com/wentf9/xops-cli/core/conc"
	"github.com/wentf9/xops-cli/core/internal/sshnet/dial/chanconn"
)

// mustRealPeerDisconnectErrs 通过纯标准库 TCP SetLinger(0)+Close 强制产生真实 OS 对端断连错误
// （读端 ECONNRESET/WSAECONNRESET 与写端 EPIPE/WSAECONNRESET），零 syscall 导入。
func mustRealPeerDisconnectErrs(t *testing.T) []error {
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
	var out []error
	var buf [1]byte
	if _, rErr := cli.Read(buf[:]); rErr != nil && !errors.Is(rErr, io.EOF) {
		out = append(out, rErr)
	}
	if _, wErr := cli.Write([]byte("x")); wErr != nil {
		out = append(out, wErr)
	}
	if len(out) == 0 {
		t.Fatal("expected at least one real OS peer-disconnect error after TCP RST")
	}
	return out
}

type errInjectChannel struct {
	closeErr error
	readErr  error
	writeErr error
	once     sync.Once
	closedCh chan struct{}
}

func newErrInjectChannel(closeErr, readErr, writeErr error) *errInjectChannel {
	return &errInjectChannel{
		closeErr: closeErr,
		readErr:  readErr,
		writeErr: writeErr,
		closedCh: make(chan struct{}),
	}
}

func (c *errInjectChannel) Read([]byte) (int, error) {
	if c.readErr != nil {
		return 0, c.readErr
	}
	<-c.closedCh
	return 0, io.EOF
}

func (c *errInjectChannel) Write([]byte) (int, error) {
	if c.writeErr != nil {
		return 0, c.writeErr
	}
	return 0, io.EOF
}

func (c *errInjectChannel) CloseWrite() error { return c.closeErr }

func (c *errInjectChannel) Close() error {
	c.once.Do(func() { close(c.closedCh) })
	return c.closeErr
}

func (*errInjectChannel) SendRequest(string, bool, []byte) (bool, error) { return true, nil }
func (*errInjectChannel) Stderr() io.ReadWriter                          { return bytes.NewBuffer(nil) }

func TestIsBenignCloseErr_FailClosedSemantics(t *testing.T) {
	defer goleak.VerifyNone(t)
	realErrs := mustRealPeerDisconnectErrs(t)
	errBoom := errors.New("unexpected close failure")

	benign := []error{
		io.EOF,
		io.ErrClosedPipe,
		net.ErrClosed,
		fmt.Errorf("wrap: %w", io.EOF),
		errors.Join(io.EOF, net.ErrClosed),
	}
	benign = append(benign, realErrs...)
	for _, re := range realErrs {
		benign = append(benign, fmt.Errorf("wrap real: %w", re), errors.Join(io.EOF, re))
	}
	for _, err := range benign {
		if !chanconn.IsBenignCloseErr(err) {
			t.Fatalf("IsBenignCloseErr(%v) = false, want true", err)
		}
	}

	nonBenign := []error{
		nil,
		errBoom,
		errors.Join(io.EOF, errBoom),
		fmt.Errorf("outer: %w", errors.Join(io.EOF, errBoom)),
		errors.Join(realErrs[0], errBoom),
		fmt.Errorf("outer real: %w", errors.Join(realErrs[0], errBoom)),
	}
	for _, err := range nonBenign {
		if chanconn.IsBenignCloseErr(err) {
			t.Fatalf("IsBenignCloseErr(%v) = true, want false (must not mask non-benign errors)", err)
		}
	}
}

func TestWatchedConn_CloseConvergesPeerDisconnectAndPreservesIOAndUnexpectedErrs(t *testing.T) {
	defer goleak.VerifyNone(t)
	realErrs := mustRealPeerDisconnectErrs(t)

	n, err := conc.NewNursery(context.Background())
	if err != nil {
		t.Fatalf("NewNursery: %v", err)
	}
	defer func() { _ = n.Close() }()

	// 1. 业务 Read/Write 仍须 fail-closed 暴露对端断连错，而 Close() 将其收敛为 nil。
	for _, peerErr := range realErrs {
		ch := newErrInjectChannel(peerErr, peerErr, peerErr)
		reqs := make(chan *ssh.Request)
		wc, wErr := chanconn.WrapChannel(n, ch, reqs, chanconn.NewAddr("tcp", "l"), chanconn.NewAddr("tcp", "r"), nil)
		if wErr != nil {
			t.Fatalf("WrapChannel: %v", wErr)
		}
		if _, rErr := wc.Read(make([]byte, 4)); !errors.Is(rErr, peerErr) {
			t.Fatalf("Read 必须 fail-closed 透传 %v，实际 %v", peerErr, rErr)
		}
		if _, wrErr := wc.Write([]byte("hi")); !errors.Is(wrErr, peerErr) {
			t.Fatalf("Write 必须 fail-closed 透传 %v，实际 %v", peerErr, wrErr)
		}
		close(reqs)
		if cErr := wc.Close(); cErr != nil {
			t.Fatalf("WatchedConn.Close(%v) 应收敛为 nil，实际 %v", peerErr, cErr)
		}
	}

	// 2. 非良性关闭错（及含非良性错的组合错）不得被吞掉。
	errUnexpected := errors.New("unexpected channel teardown error")
	for _, bad := range []error{errUnexpected, errors.Join(realErrs[0], errUnexpected)} {
		ch := newErrInjectChannel(bad, nil, nil)
		reqs := make(chan *ssh.Request)
		wc, wErr := chanconn.WrapChannel(n, ch, reqs, chanconn.NewAddr("tcp", "l"), chanconn.NewAddr("tcp", "r"), nil)
		if wErr != nil {
			t.Fatalf("WrapChannel(bad): %v", wErr)
		}
		close(reqs)
		if cErr := wc.Close(); !errors.Is(cErr, errUnexpected) {
			t.Fatalf("WatchedConn.Close(%v) 必须保留非良性错误，实际 %v", bad, cErr)
		}
	}
}
