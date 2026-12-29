package transfer_test

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"go.uber.org/goleak"

	"github.com/wentf9/xops-cli/core/conc"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	"github.com/wentf9/xops-cli/core/events"
	"github.com/wentf9/xops-cli/core/internal/usecase/transfer"
	"github.com/wentf9/xops-cli/core/ports"
)

func collectProgressWaitingForZero(
	t *testing.T,
	ctx context.Context,
	rig *transferTestRig,
	stream *events.OperationStream,
	op func(context.Context) error,
) ([]*events.TransferProgressEvent, error) {
	t.Helper()
	tCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	firstZeroCh := make(chan struct{})
	var firstZeroOnce sync.Once
	waitZero := func(ioCtx context.Context, _ pathalg.RemotePath, _, _ int64) error {
		select {
		case <-firstZeroCh:
			return nil
		case <-ioCtx.Done():
			return ioCtx.Err()
		}
	}
	rig.dialer.mu.Lock()
	prevWrite, prevRead := rig.dialer.onWriteChunk, rig.dialer.onReadChunk
	rig.dialer.onWriteChunk = waitZero
	rig.dialer.onReadChunk = waitZero
	rig.dialer.mu.Unlock()
	defer func() {
		rig.dialer.mu.Lock()
		rig.dialer.onWriteChunk = prevWrite
		rig.dialer.onReadChunk = prevRead
		rig.dialer.mu.Unlock()
	}()

	var prog []*events.TransferProgressEvent
	err := conc.RunWait(tCtx, func(wCtx context.Context, n *conc.Nursery) error {
		if gErr := n.Go(func(c context.Context) error {
			for {
				ev, ok, nErr := stream.Next(c)
				if nErr != nil || !ok {
					return nErr
				}
				if tp, isTP := ev.(*events.TransferProgressEvent); isTP {
					prog = append(prog, tp)
					if tp.BytesTransferred() == 0 {
						firstZeroOnce.Do(func() { close(firstZeroCh) })
					}
				}
			}
		}); gErr != nil {
			return gErr
		}
		return op(wCtx)
	})
	return prog, err
}

func TestService_ImmediateZeroProgress_SingleRecursiveAndRelay(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx := context.Background()
	rig := newTransferRig(t, rigOptions{})
	defer rig.close()

	payload := makePatternPayload(12*1024 + 77)
	requireNoErr(t, rig.remoteFS.MkdirAll(ctx, mustRemotePath(t, "/srv"), 0o755), "MkdirAll /srv")
	writeLocalFixture(t, rig, "single_up.bin", string(payload))

	t.Run("single_upload_emits_initial_zero_frame", func(t *testing.T) {
		stream := mustNewOpStream(t, rig.rng)
		src, err := transfer.NewScopedUploadSource(rig.localRoot, mustLocalDest(t, "single_up.bin"))
		requireNoErr(t, err, "NewScopedUploadSource")
		prog, err := collectProgressWaitingForZero(t, ctx, rig, stream, func(c context.Context) error {
			_, uErr := rig.svc.SCPUpload(c, transfer.SCPUploadRequest{
				CallBase: rig.callBase(stream), Source: src, RemoteDest: mustRemotePath(t, "/srv/single_up.bin"),
				ChunkSize: 4096, Concurrency: 2,
			})
			return uErr
		})
		requireNoErr(t, err, "SCPUpload")
		if len(prog) < 2 || prog[0].BytesTransferred() != 0 || prog[0].TotalBytes() != uint64(len(payload)) || prog[0].FilesTotal() != 0 {
			t.Fatalf("single upload must emit immediate 0%% frame: got len=%d first=%+v", len(prog), prog)
		}
		if prog[len(prog)-1].BytesTransferred() != uint64(len(payload)) {
			t.Fatalf("final single upload progress=%d, want %d", prog[len(prog)-1].BytesTransferred(), len(payload))
		}
	})

	t.Run("single_download_emits_initial_zero_frame", func(t *testing.T) {
		stream := mustNewOpStream(t, rig.rng)
		prog, err := collectProgressWaitingForZero(t, ctx, rig, stream, func(c context.Context) error {
			_, dErr := rig.svc.SCPDownload(c, transfer.SCPDownloadRequest{
				CallBase: rig.callBase(stream), RemoteSource: mustRemotePath(t, "/srv/single_up.bin"),
				LocalRoot: rig.localRoot, LocalDest: mustLocalDest(t, "single_dl.bin"),
				ChunkSize: 4096, Concurrency: 2,
			})
			return dErr
		})
		requireNoErr(t, err, "SCPDownload")
		if len(prog) < 2 || prog[0].BytesTransferred() != 0 || prog[0].TotalBytes() != uint64(len(payload)) || prog[0].FilesTotal() != 0 {
			t.Fatalf("single download must emit immediate 0%% frame: got len=%d first=%+v", len(prog), prog)
		}
	})

	t.Run("single_relay_and_copy_tree_emit_initial_zero_frame", func(t *testing.T) {
		relayStream := mustNewOpStream(t, rig.rng)
		prog, err := collectProgressWaitingForZero(t, ctx, rig, relayStream, func(c context.Context) error {
			_, rErr := rig.svc.RelayRemoteTransfer(c, transfer.RelayRemoteTransferRequest{
				SrcPlan: rig.plan, DstPlan: rig.plan,
				SrcPath: mustRemotePath(t, "/srv/single_up.bin"), DstPath: mustRemotePath(t, "/srv/relayed.bin"),
				SymlinkPolicy: pathalg.SymlinkReject, OperationStream: relayStream,
			})
			return rErr
		})
		requireNoErr(t, err, "RelayRemoteTransfer")
		if len(prog) < 2 || prog[0].BytesTransferred() != 0 || prog[0].TotalBytes() != uint64(len(payload)) || prog[0].Stage() != "relay" {
			t.Fatalf("single relay must emit immediate 0%% frame: got len=%d first=%+v", len(prog), prog)
		}

		mustWriteRemote(t, rig.remoteFS, "/ct_src/a.txt", []byte("aaaa"))
		mustWriteRemote(t, rig.remoteFS, "/ct_src/b.txt", []byte("bbbbbb"))
		ctStream := mustNewOpStream(t, rig.rng)
		ctProg, err := collectProgressWaitingForZero(t, ctx, rig, ctStream, func(c context.Context) error {
			_, cErr := rig.svc.CopyTree(c, transfer.CopyRemoteTreeRequest{
				CallBase: rig.callBase(ctStream), SrcPath: mustRemotePath(t, "/ct_src"), DstPath: mustRemotePath(t, "/ct_dst"),
			})
			return cErr
		})
		requireNoErr(t, err, "CopyTree")
		if len(ctProg) < 2 || ctProg[0].BytesTransferred() != 0 || ctProg[0].TotalBytes() != 10 ||
			ctProg[0].FilesCompleted() != 0 || ctProg[0].FilesTotal() != 2 || ctProg[0].FilePath() == "" {
			t.Fatalf("CopyTree must emit immediate 0%% dir frame: got len=%d first=%+v", len(ctProg), ctProg)
		}
	})
}

func TestService_SingleFileUploadUpfrontValidationPreserved(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx := context.Background()
	rig := newTransferRig(t, rigOptions{})
	defer rig.close()

	writeLocalFixture(t, rig, "upfront.txt", "new-content")
	src, err := transfer.NewScopedUploadSource(rig.localRoot, mustLocalDest(t, "upfront.txt"))
	requireNoErr(t, err, "NewScopedUploadSource")

	requireNoErr(t, rig.remoteFS.MkdirAll(ctx, mustRemotePath(t, "/existing_dir"), 0o755), "MkdirAll")
	mustWriteRemote(t, rig.remoteFS, "/existing_file.txt", []byte("keep-me"))

	var writeChunks int
	rig.dialer.mu.Lock()
	rig.dialer.onWriteChunk = func(_ context.Context, _ pathalg.RemotePath, _, _ int64) error {
		writeChunks++
		return nil
	}
	rig.dialer.mu.Unlock()

	if _, err := rig.svc.SCPUpload(ctx, transfer.SCPUploadRequest{
		CallBase: rig.callBase(nil), Source: src, RemoteDest: mustRemotePath(t, "/existing_dir"),
		ExpandIntoDir: false,
	}); !errors.Is(err, ports.ErrRemoteIsDir) {
		t.Fatalf("single upload onto dir must fail upfront with ErrRemoteIsDir, got %v", err)
	}
	if _, err := rig.svc.SCPUpload(ctx, transfer.SCPUploadRequest{
		CallBase: rig.callBase(nil), Source: src, RemoteDest: mustRemotePath(t, "/existing_file.txt"),
		NoClobber: true,
	}); !errors.Is(err, ports.ErrAlreadyExists) {
		t.Fatalf("single upload with NoClobber must fail upfront with ErrAlreadyExists, got %v", err)
	}
	resSkip, err := rig.svc.SCPUpload(ctx, transfer.SCPUploadRequest{
		CallBase: rig.callBase(nil), Source: src, RemoteDest: mustRemotePath(t, "/existing_file.txt"),
		OverwritePolicy: transfer.OverwriteSkip,
	})
	requireNoErr(t, err, "OverwriteSkip")
	if resSkip.FilesSkipped != 1 || resSkip.FilesUploaded != 0 {
		t.Fatalf("single upload OverwriteSkip unexpected: %+v", resSkip)
	}
	if writeChunks != 0 {
		t.Fatalf("upfront single-file rejections/skips must perform 0 WriteChunk calls, got %d", writeChunks)
	}
	if !bytes.Equal(mustReadRemote(t, rig.remoteFS, "/existing_file.txt"), []byte("keep-me")) {
		t.Fatalf("existing file must remain untouched")
	}
}
