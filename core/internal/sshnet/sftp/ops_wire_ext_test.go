package sftp_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math"
	"slices"
	"strings"
	"testing"

	"go.uber.org/goleak"

	"github.com/wentf9/xops-cli/core/internal/sshnet/sftp"
	"github.com/wentf9/xops-cli/core/ports"
)

func TestSFTP_WriteFileAtomic_PipelinedAndRevocation(t *testing.T) {
	defer goleak.VerifyNone(t)
	t.Run("pipelines_multi_packet_with_single_fsetstat_fsync_close_rename", testWriteFileAtomicPipelines)
	t.Run("empty_file_atomic_write", testWriteFileAtomicEmpty)
	t.Run("scoped_revocation_mid_write_cleans_temp", testWriteFileAtomicScopedRevoke)
}

func testWriteFileAtomicPipelines(t *testing.T) {
	ctx := context.Background()
	srv := newPipelineServer(pipelineServerCfg{advertisePosix: true, writeBarrierN: 4})
	cli := openPipelineClient(t, srv, sftp.Config{MaxPacketSize: 4096})

	payload := makePatternBytes(4096*6 + 511)
	ws, err := ports.NewRemoteWriteSpec(ports.RemoteWriteSpecInput{Perm: 0o640, AtomicRename: true})
	if err != nil {
		t.Fatal(err)
	}
	st, err := cli.WriteFileAtomic(ctx, mustParseRemotePath(t, "/atomic.bin"), ws, bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("WriteFileAtomic: %v", err)
	}
	if st.Size() != int64(len(payload)) {
		t.Fatalf("stat size = %d, want %d", st.Size(), len(payload))
	}
	got, ok := srv.fileData("/atomic.bin")
	if !ok || !bytes.Equal(got, payload) {
		t.Fatalf("atomic file content mismatch: ok=%v len=%d want=%d", ok, len(got), len(payload))
	}
	ops, openH, maxW, _, _, _ := srv.snapshotStats()
	if maxW < 4 || openH != 0 || sftp.PendingCountForTest(cli) != 0 {
		t.Fatalf("stats: maxW=%d openH=%d pending=%d", maxW, openH, sftp.PendingCountForTest(cli))
	}
	wantOps := []string{
		"lstat", "open", "fstat",
		"write", "write", "write", "write", "write", "write", "write",
		"fsetstat", "ext:fsync@openssh.com", "close", "ext:posix-rename@openssh.com", "lstat",
	}
	if !slices.Equal(ops, wantOps) {
		t.Fatalf("WriteFileAtomic ops = %v, want %v", ops, wantOps)
	}
}

func testWriteFileAtomicEmpty(t *testing.T) {
	ctx := context.Background()
	srv := newPipelineServer(pipelineServerCfg{advertisePosix: true})
	cli := openPipelineClient(t, srv, sftp.Config{MaxPacketSize: 4096})

	ws, _ := ports.NewRemoteWriteSpec(ports.RemoteWriteSpecInput{Perm: 0o600, AtomicRename: true})
	st, err := cli.WriteFileAtomic(ctx, mustParseRemotePath(t, "/empty.bin"), ws, strings.NewReader(""))
	if err != nil || st.Size() != 0 {
		t.Fatalf("empty WriteFileAtomic = (%+v, %v)", st, err)
	}
	ops, openH, _, _, _, _ := srv.snapshotStats()
	if slices.Contains(ops, "write") || openH != 0 || sftp.PendingCountForTest(cli) != 0 {
		t.Fatalf("empty WriteFileAtomic unexpected write or leak: ops=%v openH=%d pending=%d", ops, openH, sftp.PendingCountForTest(cli))
	}
}

func testWriteFileAtomicScopedRevoke(t *testing.T) {
	ctx := context.Background()
	var revokeFn func()
	srv := newPipelineServer(pipelineServerCfg{
		advertisePosix: true,
		onWriteNum: func(idx int) {
			if idx == 2 && revokeFn != nil {
				revokeFn()
			}
		},
	})
	cli := openPipelineClient(t, srv, sftp.Config{MaxPacketSize: 4096})
	scoped, rev := sftp.NewScopedRemoteFSForTest(cli)
	revokeFn = rev

	ws, _ := ports.NewRemoteWriteSpec(ports.RemoteWriteSpecInput{Perm: 0o600, AtomicRename: true})
	payload := makePatternBytes(4096 * 12)
	_, err := scoped.WriteFileAtomic(ctx, mustParseRemotePath(t, "/rev-atomic.bin"), ws, bytes.NewReader(payload))
	if !errors.Is(err, ports.ErrHandleExpired) {
		t.Fatalf("mid-write revoked WriteFileAtomic = %v, want ErrHandleExpired", err)
	}
	if _, exists := srv.fileData("/rev-atomic.bin"); exists {
		t.Fatal("revoked WriteFileAtomic must not commit target file")
	}
	_, openH, _, _, _, _ := srv.snapshotStats()
	if openH != 0 || sftp.PendingCountForTest(cli) != 0 {
		t.Fatalf("leak after revoked WriteFileAtomic: openH=%d pending=%d", openH, sftp.PendingCountForTest(cli))
	}
}

func TestSFTP_WriteChunk_PipelinedAndWALContract(t *testing.T) {
	defer goleak.VerifyNone(t)
	t.Run("multi_packet_chunk_pipelines_with_single_fsync_close", testWriteChunkPipelines)
	t.Run("premature_eof_overflow_and_scoped_revocation", testWriteChunkEdgeCasesAndRevoke)
}

func testWriteChunkPipelines(t *testing.T) {
	ctx := context.Background()
	srv := newPipelineServer(pipelineServerCfg{writeBarrierN: 4})
	srv.putFile("/chunk.part", []byte("PREFIX"))
	cli := openPipelineClient(t, srv, sftp.Config{MaxPacketSize: 4096})

	payload := makePatternBytes(4096*5 + 99)
	err := cli.WriteChunk(ctx, mustParseRemotePath(t, "/chunk.part"), 6, bytes.NewReader(payload), int64(len(payload)))
	if err != nil {
		t.Fatalf("WriteChunk: %v", err)
	}
	got, _ := srv.fileData("/chunk.part")
	want := append([]byte("PREFIX"), payload...)
	if !bytes.Equal(got, want) {
		t.Fatalf("WriteChunk data mismatch: len=%d want=%d", len(got), len(want))
	}
	ops, openH, maxW, _, _, _ := srv.snapshotStats()
	if maxW < 4 || openH != 0 || sftp.PendingCountForTest(cli) != 0 {
		t.Fatalf("WriteChunk stats: maxW=%d openH=%d pending=%d", maxW, openH, sftp.PendingCountForTest(cli))
	}
	wantOps := []string{"lstat", "open", "fstat", "write", "write", "write", "write", "write", "write", "ext:fsync@openssh.com", "close"}
	if !slices.Equal(ops, wantOps) {
		t.Fatalf("WriteChunk ops = %v, want %v", ops, wantOps)
	}
}

func testWriteChunkEdgeCasesAndRevoke(t *testing.T) {
	ctx := context.Background()
	var revokeFn func()
	srv := newPipelineServer(pipelineServerCfg{
		onWriteNum: func(idx int) {
			if idx == 2 && revokeFn != nil {
				revokeFn()
			}
		},
	})
	cli := openPipelineClient(t, srv, sftp.Config{MaxPacketSize: 4096})

	if err := cli.WriteChunk(ctx, mustParseRemotePath(t, "/ovf.part"), math.MaxInt64-2, strings.NewReader("abc"), 5); !errors.Is(err, ports.ErrInvalidArgument) {
		t.Fatalf("WriteChunk overflow = %v, want ErrInvalidArgument", err)
	}
	if err := cli.WriteChunk(ctx, mustParseRemotePath(t, "/eof.part"), 0, bytes.NewReader(makePatternBytes(100)), 8192); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("WriteChunk premature EOF = %v, want io.ErrUnexpectedEOF", err)
	}
	if !cli.IsAlive() || sftp.PendingCountForTest(cli) != 0 {
		t.Fatalf("after WriteChunk premature EOF: alive=%v pending=%d", cli.IsAlive(), sftp.PendingCountForTest(cli))
	}

	scoped, rev := sftp.NewScopedRemoteFSForTest(cli)
	revokeFn = rev
	err := scoped.WriteChunk(ctx, mustParseRemotePath(t, "/revchunk.part"), 0, bytes.NewReader(makePatternBytes(4096*10)), 4096*10)
	if !errors.Is(err, ports.ErrHandleExpired) {
		t.Fatalf("revoked WriteChunk = %v, want ErrHandleExpired", err)
	}
	_, openH, _, _, _, _ := srv.snapshotStats()
	if openH != 0 || sftp.PendingCountForTest(cli) != 0 {
		t.Fatalf("leak after revoked WriteChunk: openH=%d pending=%d", openH, sftp.PendingCountForTest(cli))
	}
}

func TestSFTP_ReadChunk_PipelinedShortReadAndRevocation(t *testing.T) {
	defer goleak.VerifyNone(t)
	t.Run("pipelines_out_of_order", testReadChunkPipelinesOutOfOrder)
	t.Run("short_read_seamless_refill", testReadChunkShortReadRefill)
	t.Run("early_eof_overflow_and_scoped_revocation", testReadChunkEdgeCasesAndRevoke)
}

func testReadChunkPipelinesOutOfOrder(t *testing.T) {
	srv := newPipelineServer(pipelineServerCfg{readReorderBatch: 4})
	payload := makePatternBytes(4096*7 + 333)
	srv.putFile("/rc.bin", payload)
	cli := openPipelineClient(t, srv, sftp.Config{MaxPacketSize: 4096})

	var dst bytes.Buffer
	n, err := cli.ReadChunk(context.Background(), mustParseRemotePath(t, "/rc.bin"), 0, &dst, int64(len(payload)))
	if err != nil || n != int64(len(payload)) || !bytes.Equal(dst.Bytes(), payload) {
		t.Fatalf("ReadChunk = (%d, %v, equal=%v)", n, err, bytes.Equal(dst.Bytes(), payload))
	}
	_, openH, _, maxR, _, _ := srv.snapshotStats()
	if maxR < 4 || openH != 0 || sftp.PendingCountForTest(cli) != 0 {
		t.Fatalf("ReadChunk stats: maxR=%d openH=%d pending=%d", maxR, openH, sftp.PendingCountForTest(cli))
	}
}

func testReadChunkShortReadRefill(t *testing.T) {
	const serverCap = 5 * 1024
	srv := newPipelineServer(pipelineServerCfg{readMaxChunk: serverCap})
	payload := makePatternBytes(32*1024*4 + 211)
	srv.putFile("/rc-short.bin", payload)
	cli := openPipelineClient(t, srv, sftp.Config{MaxPacketSize: 32 * 1024})

	var dst bytes.Buffer
	n, err := cli.ReadChunk(context.Background(), mustParseRemotePath(t, "/rc-short.bin"), 1024, &dst, int64(len(payload)-1024))
	if err != nil || n != int64(len(payload)-1024) || !bytes.Equal(dst.Bytes(), payload[1024:]) {
		t.Fatalf("ReadChunk short-read = (%d, %v, equal=%v)", n, err, bytes.Equal(dst.Bytes(), payload[1024:]))
	}
	_, openH, _, _, readLens, _ := srv.snapshotStats()
	if openH != 0 || sftp.PendingCountForTest(cli) != 0 {
		t.Fatalf("ReadChunk leak: openH=%d pending=%d", openH, sftp.PendingCountForTest(cli))
	}
	if !slices.Contains(readLens[1:], uint32(serverCap)) {
		t.Fatalf("expected adaptive shrink to %d, got readReqLens=%v", serverCap, readLens)
	}
}

func testReadChunkEdgeCasesAndRevoke(t *testing.T) {
	ctx := context.Background()
	payload := makePatternBytes(4096 * 12)
	srv := newPipelineServer(pipelineServerCfg{})
	srv.putFile("/rc-edge.bin", payload)
	cli := openPipelineClient(t, srv, sftp.Config{MaxPacketSize: 4096})

	var dst bytes.Buffer
	if _, err := cli.ReadChunk(ctx, mustParseRemotePath(t, "/rc-edge.bin"), math.MaxInt64-3, &dst, 10); !errors.Is(err, ports.ErrInvalidArgument) {
		t.Fatalf("ReadChunk overflow = %v, want ErrInvalidArgument", err)
	}
	n, err := cli.ReadChunk(ctx, mustParseRemotePath(t, "/rc-edge.bin"), 4096*10, &dst, 4096*8)
	if !errors.Is(err, io.EOF) || n != 4096*2 || !bytes.Equal(dst.Bytes(), payload[4096*10:]) {
		t.Fatalf("ReadChunk early EOF = (%d, %v, equal=%v)", n, err, bytes.Equal(dst.Bytes(), payload[4096*10:]))
	}

	var revokeFn func()
	srvRev := newPipelineServer(pipelineServerCfg{
		onReadNum: func(idx int) {
			if idx == 2 && revokeFn != nil {
				revokeFn()
			}
		},
	})
	srvRev.putFile("/rc-rev.bin", payload)
	cliRev := openPipelineClient(t, srvRev, sftp.Config{MaxPacketSize: 4096})
	scoped, rev := sftp.NewScopedRemoteFSForTest(cliRev)
	revokeFn = rev
	dst.Reset()
	if _, err := scoped.ReadChunk(ctx, mustParseRemotePath(t, "/rc-rev.bin"), 0, &dst, int64(len(payload))); !errors.Is(err, ports.ErrHandleExpired) {
		t.Fatalf("revoked ReadChunk = %v, want ErrHandleExpired", err)
	}
	_, openH, _, _, _, _ := srvRev.snapshotStats()
	if openH != 0 || sftp.PendingCountForTest(cliRev) != 0 || !cliRev.IsAlive() {
		t.Fatalf("after revoked ReadChunk: openH=%d pending=%d alive=%v", openH, sftp.PendingCountForTest(cliRev), cliRev.IsAlive())
	}
}

func TestSFTP_WithReadFile_AdaptivePrefetch(t *testing.T) {
	defer goleak.VerifyNone(t)
	t.Run("small_file_sends_single_read_packet", testWithReadFileSmallSinglePacket)
	t.Run("large_file_ramps_window_and_handles_small_and_large_caller_bufs", testWithReadFileLargePrefetchRamp)
	t.Run("rem_budget_exact_and_over_by_one", testWithReadFileExactBudget)
	t.Run("early_return_cleans_prefetched_pending_and_keeps_session_alive", testWithReadFileEarlyReturnCleanup)
	t.Run("non_eof_short_read_seamless_and_adapts_step", testWithReadFileShortReadAdapts)
	t.Run("oversized_data_fails_closed_with_ErrCorruptData", testWithReadFileOversizedCorrupt)
	t.Run("scoped_revocation_mid_prefetch_cleans_pending", testWithReadFileScopedRevokeMidPrefetch)
}

func testWithReadFileSmallSinglePacket(t *testing.T) {
	srv := newPipelineServer(pipelineServerCfg{})
	payload := makePatternBytes(512)
	srv.putFile("/small.bin", payload)
	cli := openPipelineClient(t, srv, sftp.Config{MaxPacketSize: 32 * 1024})

	lim, _ := ports.NewReadLimits(64 * 1024)
	buf := make([]byte, len(payload))
	err := cli.WithReadFile(context.Background(), mustParseRemotePath(t, "/small.bin"), lim, func(r io.Reader, size int64) error {
		if size != int64(len(payload)) {
			t.Fatalf("size = %d, want %d", size, len(payload))
		}
		_, rErr := io.ReadFull(r, buf)
		return rErr
	})
	if err != nil || !bytes.Equal(buf, payload) {
		t.Fatalf("small WithReadFile = (%v, equal=%v)", err, bytes.Equal(buf, payload))
	}
	_, openH, _, _, readLens, _ := srv.snapshotStats()
	if len(readLens) != 1 || openH != 0 || sftp.PendingCountForTest(cli) != 0 {
		t.Fatalf("small file must send exactly 1 READ packet: readCount=%d openH=%d pending=%d", len(readLens), openH, sftp.PendingCountForTest(cli))
	}
}

func testWithReadFileLargePrefetchRamp(t *testing.T) {
	for _, tc := range []struct {
		name      string
		callerBuf int
	}{
		{"small_caller_buf_1000", 1000},
		{"exact_pkt_buf_4096", 4096},
		{"large_caller_buf_32768", 32768},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Read #1 发 1 包 (win=1->2)，Read #2 发 2 包 (win=2->4)，第 4..7 包在窗口>=4 时并发到达服务端触发 4 包乱序回包！
			srv := newPipelineServer(pipelineServerCfg{
				readReorderAfter: 3,
				readReorderBatch: 4,
				readReorderOnce:  true,
			})
			payload := makePatternBytes(4096*20 + 777)
			srv.putFile("/large.bin", payload)
			cli := openPipelineClient(t, srv, sftp.Config{MaxPacketSize: 4096})

			lim, _ := ports.NewReadLimits(int64(len(payload)) + 1024)
			var got bytes.Buffer
			err := cli.WithReadFile(context.Background(), mustParseRemotePath(t, "/large.bin"), lim, func(r io.Reader, _ int64) error {
				buf := make([]byte, tc.callerBuf)
				_, cErr := io.CopyBuffer(&got, r, buf)
				return cErr
			})
			if err != nil || !bytes.Equal(got.Bytes(), payload) {
				t.Fatalf("large WithReadFile = (%v, got=%d want=%d)", err, got.Len(), len(payload))
			}
			_, openH, _, maxR, _, _ := srv.snapshotStats()
			if maxR < 4 || openH != 0 || sftp.PendingCountForTest(cli) != 0 {
				t.Fatalf("prefetch ramp failed or leaked: maxR=%d openH=%d pending=%d", maxR, openH, sftp.PendingCountForTest(cli))
			}
		})
	}
}

func testWithReadFileExactBudget(t *testing.T) {
	ctx := context.Background()
	exactData := makePatternBytes(4096 * 3)
	srvExact := newPipelineServer(pipelineServerCfg{})
	srvExact.putFile("/exact.bin", exactData)
	cliExact := openPipelineClient(t, srvExact, sftp.Config{MaxPacketSize: 4096})

	lim, _ := ports.NewReadLimits(int64(len(exactData)))
	var got []byte
	err := cliExact.WithReadFile(ctx, mustParseRemotePath(t, "/exact.bin"), lim, func(r io.Reader, _ int64) error {
		var rErr error
		got, rErr = io.ReadAll(r)
		return rErr
	})
	if err != nil || !bytes.Equal(got, exactData) || sftp.PendingCountForTest(cliExact) != 0 {
		t.Fatalf("exact budget read = (%v, len=%d, pending=%d)", err, len(got), sftp.PendingCountForTest(cliExact))
	}

	// 文件实际比 STAT 上报多 1 字节且超过 maxBytes：须在动态读取中精确触发 ErrLimitExceeded 且不杀连接。
	overData := makePatternBytes(4096*3 + 1)
	srvOver := newPipelineServer(pipelineServerCfg{reportedFileSize: uint64(len(exactData))})
	srvOver.putFile("/over1.bin", overData)
	cliOver := openPipelineClient(t, srvOver, sftp.Config{MaxPacketSize: 4096})
	err = cliOver.WithReadFile(ctx, mustParseRemotePath(t, "/over1.bin"), lim, func(r io.Reader, _ int64) error {
		_, rErr := io.ReadAll(r)
		return rErr
	})
	if !errors.Is(err, ports.ErrLimitExceeded) {
		t.Fatalf("over-by-1 WithReadFile = %v, want ErrLimitExceeded", err)
	}
	if !cliOver.IsAlive() || sftp.PendingCountForTest(cliOver) != 0 {
		t.Fatalf("after ErrLimitExceeded: alive=%v pending=%d", cliOver.IsAlive(), sftp.PendingCountForTest(cliOver))
	}
}

func testWithReadFileEarlyReturnCleanup(t *testing.T) {
	ctx := context.Background()
	srv := newPipelineServer(pipelineServerCfg{})
	payload := makePatternBytes(4096 * 40)
	srv.putFile("/early.bin", payload)
	cli := openPipelineClient(t, srv, sftp.Config{MaxPacketSize: 4096})

	lim, _ := ports.NewReadLimits(int64(len(payload)))
	err := cli.WithReadFile(ctx, mustParseRemotePath(t, "/early.bin"), lim, func(r io.Reader, _ int64) error {
		// 读满 5 个包使窗口爬升到 >= 8（产生未消费预取队列），再提前退出回调。
		buf := make([]byte, 4096)
		for range 5 {
			if _, rErr := io.ReadFull(r, buf); rErr != nil {
				return rErr
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("early return WithReadFile: %v", err)
	}
	_, openH, _, _, readLens, _ := srv.snapshotStats()
	if len(readLens) <= 5 {
		t.Fatalf("expected prefetched packets beyond 5 reads, got %d", len(readLens))
	}
	if openH != 0 || sftp.PendingCountForTest(cli) != 0 || !cli.IsAlive() {
		t.Fatalf("after early return: openH=%d pending=%d alive=%v", openH, sftp.PendingCountForTest(cli), cli.IsAlive())
	}
	if _, sErr := cli.Stat(ctx, mustParseRemotePath(t, "/early.bin")); sErr != nil {
		t.Fatalf("subsequent Stat on live session failed: %v", sErr)
	}
}

func testWithReadFileShortReadAdapts(t *testing.T) {
	const serverCap = 5 * 1024
	srv := newPipelineServer(pipelineServerCfg{readMaxChunk: serverCap})
	payload := makePatternBytes(32*1024*5 + 432)
	srv.putFile("/wrf-short.bin", payload)
	cli := openPipelineClient(t, srv, sftp.Config{MaxPacketSize: 32 * 1024})

	lim, _ := ports.NewReadLimits(int64(len(payload)) + 1024)
	var got []byte
	err := cli.WithReadFile(context.Background(), mustParseRemotePath(t, "/wrf-short.bin"), lim, func(r io.Reader, _ int64) error {
		var rErr error
		got, rErr = io.ReadAll(r)
		return rErr
	})
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("short-read WithReadFile = (%v, got=%d want=%d)", err, len(got), len(payload))
	}
	_, openH, _, _, readLens, _ := srv.snapshotStats()
	if openH != 0 || sftp.PendingCountForTest(cli) != 0 {
		t.Fatalf("short-read WithReadFile leak: openH=%d pending=%d", openH, sftp.PendingCountForTest(cli))
	}
	if !slices.Contains(readLens[2:], uint32(serverCap)) {
		t.Fatalf("expected adaptive shrink to %d, got readReqLens=%v", serverCap, readLens)
	}
}

func testWithReadFileOversizedCorrupt(t *testing.T) {
	srv := newPipelineServer(pipelineServerCfg{readOversizedAt: 4})
	payload := makePatternBytes(4096 * 16)
	srv.putFile("/wrf-over.bin", payload)
	cli := openPipelineClient(t, srv, sftp.Config{MaxPacketSize: 4096})

	lim, _ := ports.NewReadLimits(int64(len(payload)))
	err := cli.WithReadFile(context.Background(), mustParseRemotePath(t, "/wrf-over.bin"), lim, func(r io.Reader, _ int64) error {
		_, rErr := io.ReadAll(r)
		if !errors.Is(rErr, ports.ErrCorruptData) {
			return rErr
		}
		// 终态错误后再次 Read 须保持 fail-closed，不得发出错位读。
		var probe [8]byte
		if _, rErr2 := r.Read(probe[:]); !errors.Is(rErr2, ports.ErrCorruptData) {
			t.Fatalf("repeat Read after ErrCorruptData = %v, want ErrCorruptData", rErr2)
		}
		return rErr
	})
	if !errors.Is(err, ports.ErrCorruptData) {
		t.Fatalf("oversized WithReadFile = %v, want ErrCorruptData", err)
	}
	_, openH, _, _, _, _ := srv.snapshotStats()
	if openH != 0 || sftp.PendingCountForTest(cli) != 0 || !cli.IsAlive() {
		t.Fatalf("after oversized WithReadFile: openH=%d pending=%d alive=%v", openH, sftp.PendingCountForTest(cli), cli.IsAlive())
	}
}

func testWithReadFileScopedRevokeMidPrefetch(t *testing.T) {
	var revokeFn func()
	srv := newPipelineServer(pipelineServerCfg{
		onReadNum: func(idx int) {
			if idx == 5 && revokeFn != nil {
				revokeFn()
			}
		},
	})
	payload := makePatternBytes(4096 * 24)
	srv.putFile("/wrf-rev.bin", payload)
	cli := openPipelineClient(t, srv, sftp.Config{MaxPacketSize: 4096})

	scoped, rev := sftp.NewScopedRemoteFSForTest(cli)
	revokeFn = rev
	lim, _ := ports.NewReadLimits(int64(len(payload)))
	err := scoped.WithReadFile(context.Background(), mustParseRemotePath(t, "/wrf-rev.bin"), lim, func(r io.Reader, _ int64) error {
		_, rErr := io.ReadAll(r)
		return rErr
	})
	if !errors.Is(err, ports.ErrHandleExpired) {
		t.Fatalf("mid-prefetch revoked WithReadFile = %v, want ErrHandleExpired", err)
	}
	_, openH, _, _, _, _ := srv.snapshotStats()
	if openH != 0 || sftp.PendingCountForTest(cli) != 0 {
		t.Fatalf("after revoked WithReadFile: openH=%d pending=%d", openH, sftp.PendingCountForTest(cli))
	}
}
