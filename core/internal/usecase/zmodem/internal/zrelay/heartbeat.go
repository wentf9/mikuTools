package zrelay

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/wentf9/xops-cli/core/conc"
	domzmodem "github.com/wentf9/xops-cli/core/domain/zmodem"
	"github.com/wentf9/xops-cli/core/internal/usecase/zmodem/internal/zproto"
	"github.com/wentf9/xops-cli/core/ports"
)

// KeeperMode selects which remote retry frames RemoteHeartbeatKeeper absorbs
// while waiting for an operator decision in cooked terminal mode.
type KeeperMode uint8

const (
	KeeperModeUpload KeeperMode = iota + 1
	KeeperModeDownload
)

const maxKeeperChecksumNoise = 16

// KeeperOutcome summarizes what RemoteHeartbeatKeeper observed on remoteReader
// while the operator was picking files or confirming a download.
type KeeperOutcome struct {
	RemoteAborted bool
	RemoteEOF     bool
	RemoteErr     error
	LatestZRInit  *zproto.Header
	Heartbeats    int
}

// WithHeartbeatKeeper executes fn while a single scoped RemoteHeartbeatKeeper
// goroutine exclusively owns reader. If the remote peer sends 5xCAN/ZABORT or
// disconnects (EOF), decisionCtx passed to fn is canceled immediately so the
// file picker or confirmation prompt unblocks.
//
// conc.RunScoped enforces a strict stop-and-wait barrier: the keeper goroutine
// has completely exited and returned any unconsumed bytes to reader BEFORE
// WithHeartbeatKeeper returns.
//
//xops:syncclosure
func WithHeartbeatKeeper(
	ctx context.Context,
	reader *BufferedContextReader,
	clk ports.Clock,
	mode KeeperMode,
	escapeCtrl bool,
	idleTimeout time.Duration,
	hooks *TestHooks,
	fn func(decisionCtx context.Context) error,
) (KeeperOutcome, error) {
	if idleTimeout <= 0 {
		idleTimeout = zproto.DefaultIdleTimeout
	}
	decisionCtx, cancelDecision := context.WithCancelCause(ctx)
	defer cancelDecision(nil)
	keeperCtx, cancelKeeper := context.WithCancel(ctx)
	defer cancelKeeper()

	var (
		outcome KeeperOutcome
		fnErr   error
	)
	scopeErr := conc.RunScoped(ctx, func(_ context.Context, n *conc.Nursery) error {
		if err := n.Go(func(context.Context) error {
			outcome = runHeartbeatKeeper(keeperCtx, reader, clk, mode, escapeCtrl, idleTimeout, hooks, cancelDecision)
			return nil
		}); err != nil {
			return err
		}
		defer cancelKeeper()
		fnErr = fn(decisionCtx)
		return nil
	})
	if fnErr == nil && scopeErr != nil {
		return outcome, scopeErr
	}
	return outcome, fnErr
}

func runHeartbeatKeeper(
	keeperCtx context.Context,
	reader *BufferedContextReader,
	clk ports.Clock,
	mode KeeperMode,
	escapeCtrl bool,
	idleTimeout time.Duration,
	hooks *TestHooks,
	cancelDecision context.CancelCauseFunc,
) KeeperOutcome {
	if hooks != nil && hooks.OnKeeperStarted != nil {
		hooks.OnKeeperStarted()
	}
	fs := zproto.NewFrameStream(reader, io.Discard, clk, escapeCtrl)
	defer func() {
		if rem := fs.Unconsumed(); len(rem) > 0 {
			reader.Unread(rem)
		}
		if hooks != nil && hooks.OnKeeperStopped != nil {
			hooks.OnKeeperStopped()
		}
	}()

	var out KeeperOutcome
	checksumNoise := 0
	for {
		if keeperCtx.Err() != nil {
			return out
		}
		hdr, err := fs.ReadHeader(keeperCtx, 0)
		if err != nil {
			if handleKeeperReadErr(keeperCtx, err, &checksumNoise, &out, cancelDecision) != nil {
				return out
			}
			continue
		}
		checksumNoise = 0
		if handleKeeperHeader(keeperCtx, fs, mode, idleTimeout, hdr, &out, cancelDecision) != nil {
			return out
		}
	}
}

func handleKeeperReadErr(
	keeperCtx context.Context,
	err error,
	checksumNoise *int,
	out *KeeperOutcome,
	cancelDecision context.CancelCauseFunc,
) error {
	if cErr := keeperCtx.Err(); cErr != nil {
		return cErr
	}
	if errors.Is(err, zproto.ErrAborted) {
		out.RemoteAborted = true
		cancelDecision(domzmodem.ErrAborted)
		return domzmodem.ErrAborted
	}
	if isRemoteEOF(err) {
		out.RemoteEOF = true
		cancelDecision(io.EOF)
		return io.EOF
	}
	if errors.Is(err, zproto.ErrChecksum) {
		*checksumNoise++
		if *checksumNoise <= maxKeeperChecksumNoise {
			return nil
		}
	}
	out.RemoteErr = err
	cancelDecision(err)
	return err
}

func handleKeeperHeader(
	keeperCtx context.Context,
	fs *zproto.FrameStream,
	mode KeeperMode,
	idleTimeout time.Duration,
	hdr zproto.Header,
	out *KeeperOutcome,
	cancelDecision context.CancelCauseFunc,
) error {
	switch hdr.Type {
	case zproto.ZABORT, zproto.ZCAN, zproto.ZFERR:
		out.RemoteAborted = true
		cancelDecision(domzmodem.ErrAborted)
		return domzmodem.ErrAborted
	case zproto.ZRINIT:
		out.Heartbeats++
		h := hdr
		out.LatestZRInit = &h
		return nil
	case zproto.ZFILE:
		if mode == KeeperModeDownload {
			out.Heartbeats++
			_, _, err := fs.ReadSubpacket(keeperCtx, hdr.Encoding == zproto.ZBIN32, zproto.MaxZFilePayloadBytes, idleTimeout)
			if err != nil {
				var dummy int
				return handleKeeperReadErr(keeperCtx, err, &dummy, out, cancelDecision)
			}
		}
		return nil
	default:
		return nil
	}
}

func isRemoteEOF(err error) bool {
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrClosedPipe) || errors.Is(err, io.ErrUnexpectedEOF)
}
