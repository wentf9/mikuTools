package zmodem_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.uber.org/goleak"

	"github.com/wentf9/xops-cli/core/conc"
	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	"github.com/wentf9/xops-cli/core/domain/security"
	domzmodem "github.com/wentf9/xops-cli/core/domain/zmodem"
	"github.com/wentf9/xops-cli/core/events"
	"github.com/wentf9/xops-cli/core/internal/sim"
	uczmodem "github.com/wentf9/xops-cli/core/internal/usecase/zmodem"
	"github.com/wentf9/xops-cli/core/internal/usecase/zmodem/internal/zproto"
	"github.com/wentf9/xops-cli/core/ports"
)

func mustLocalDir(t *testing.T, raw string) pathalg.LocalDir {
	t.Helper()
	d, err := pathalg.ParseLocalDir(raw)
	if err != nil {
		t.Fatalf("ParseLocalDir(%q): %v", raw, err)
	}
	return d
}

func mustLocalDest(t *testing.T, raw string) pathalg.LocalRootedDest {
	t.Helper()
	d, err := pathalg.ParseLocalRootedDest(raw)
	if err != nil {
		t.Fatalf("ParseLocalRootedDest(%q): %v", raw, err)
	}
	return d
}

func mustLocalSource(t *testing.T, raw string) pathalg.LocalSourcePath {
	t.Helper()
	p, err := pathalg.ParseLocalSourcePath(raw)
	if err != nil {
		t.Fatalf("ParseLocalSourcePath(%q): %v", raw, err)
	}
	return p
}

func mustZModemConfig(t *testing.T, mutate func(*domzmodem.ConfigSpec)) domzmodem.Config {
	t.Helper()
	spec := domzmodem.DefaultConfigSpec()
	spec.ConfirmDownload = false
	spec.Overwrite = domzmodem.OverwriteForce
	if mutate != nil {
		mutate(&spec)
	}
	cfg, err := domzmodem.NewConfig(spec)
	if err != nil {
		t.Fatalf("NewConfig: %v", err)
	}
	return cfg
}

func writeRootFile(t *testing.T, scopedFS ports.ScopedRootFS, dir pathalg.LocalDir, name string, data []byte) {
	t.Helper()
	dest := mustLocalDest(t, name)
	if err := scopedFS.EnsureRoot(dir, 0o755); err != nil {
		t.Fatalf("EnsureRoot(%q): %v", dir, err)
	}
	err := scopedFS.WithRoot(dir, func(root ports.RootHandle) error {
		return root.AtomicReplace(dest, 0o644, func(w io.Writer) error {
			_, wErr := w.Write(data)
			return wErr
		})
	})
	if err != nil {
		t.Fatalf("writeRootFile(%q): %v", name, err)
	}
}

func readRootFile(t *testing.T, scopedFS ports.ScopedRootFS, dir pathalg.LocalDir, name string) []byte {
	t.Helper()
	dest := mustLocalDest(t, name)
	limits, err := ports.NewReadLimits(16 << 20)
	if err != nil {
		t.Fatalf("NewReadLimits: %v", err)
	}
	var out []byte
	err = scopedFS.WithRoot(dir, func(root ports.RootHandle) error {
		var rErr error
		out, rErr = root.ReadAllBounded(dest, limits)
		return rErr
	})
	if err != nil {
		t.Fatalf("readRootFile(%q): %v", name, err)
	}
	return out
}

func listRootNames(t *testing.T, scopedFS ports.ScopedRootFS, dir pathalg.LocalDir) []string {
	t.Helper()
	var names []string
	err := scopedFS.WithRoot(dir, func(root ports.RootHandle) error {
		entries, rErr := root.ReadDir(algebraic.None[pathalg.LocalRootedDest]())
		if rErr != nil {
			return rErr
		}
		for _, e := range entries {
			names = append(names, e.Name())
		}
		return nil
	})
	if err != nil {
		t.Fatalf("listRootNames: %v", err)
	}
	return names
}

func deterministicPayload(size int, seed byte) []byte {
	buf := make([]byte, size)
	for i := range buf {
		buf[i] = byte((i*31 + int(seed)*17 + i/257) & 0xff)
	}
	return buf
}

type bufferedPipe struct {
	mu     sync.Mutex
	cond   *sync.Cond
	buf    bytes.Buffer
	closed bool
}

func newBufferedPipe() *bufferedPipe {
	p := &bufferedPipe{}
	p.cond = sync.NewCond(&p.mu)
	return p
}

func (p *bufferedPipe) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return 0, io.ErrClosedPipe
	}
	n, _ := p.buf.Write(b)
	p.cond.Broadcast()
	return n, nil
}

func (p *bufferedPipe) Read(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for p.buf.Len() == 0 && !p.closed {
		p.cond.Wait()
	}
	if p.buf.Len() == 0 {
		return 0, io.EOF
	}
	return p.buf.Read(b)
}

func (p *bufferedPipe) Close() error {
	p.mu.Lock()
	p.closed = true
	p.cond.Broadcast()
	p.mu.Unlock()
	return nil
}

func runLocalPair(
	ctx context.Context,
	deps uczmodem.LocalStdioDeps,
	szReq uczmodem.LocalSZRequest,
	rzReq uczmodem.LocalRZRequest,
) (szSum, rzSum uczmodem.TransferSummary, szErr, rzErr error) {
	sToR := newBufferedPipe()
	rToS := newBufferedPipe()
	szReq.Stdin = rToS
	szReq.Stdout = sToR
	rzReq.Stdin = sToR
	rzReq.Stdout = rToS

	_ = conc.RunWait(ctx, func(scopeCtx context.Context, n *conc.Nursery) error {
		_ = n.Go(func(gCtx context.Context) error {
			defer func() {
				_ = sToR.Close()
				_ = rToS.Close()
			}()
			szSum, szErr = uczmodem.RunLocalSZ(gCtx, deps, szReq)
			return nil
		})
		_ = n.Go(func(gCtx context.Context) error {
			defer func() {
				_ = rToS.Close()
				_ = sToR.Close()
			}()
			rzSum, rzErr = uczmodem.RunLocalRZ(gCtx, deps, rzReq)
			return nil
		})
		return nil
	})
	return szSum, rzSum, szErr, rzErr
}

func newTestOperationStream(t *testing.T, buf int) *events.OperationStream {
	t.Helper()
	tid, err := security.ParseTraceID("zmodem-test-trace")
	if err != nil {
		t.Fatalf("ParseTraceID: %v", err)
	}
	oid, err := security.ParseOperationID("zmodem-test-op")
	if err != nil {
		t.Fatalf("ParseOperationID: %v", err)
	}
	stream, err := events.NewOperationStream(events.OperationStreamConfig{
		TraceID:         tid,
		OperationID:     oid,
		OperationBuffer: buf,
	})
	if err != nil {
		t.Fatalf("NewOperationStream: %v", err)
	}
	return stream
}

func drainStreamEvents(ctx context.Context, stream *events.OperationStream) []events.Event {
	var out []events.Event
	for ev, err := range stream.All(ctx) {
		if err != nil {
			break
		}
		out = append(out, ev)
	}
	return out
}

func TestRunLocalSZAndRZ_MultiFileAndLargeStreaming(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx := context.Background()

	clk := sim.NewSimClock(sim.DefaultBaseTime())
	rng := sim.NewSeededRand(20261226)
	scopedFS := sim.NewSimScopedRootFS(clk)
	readFS := sim.NewSimOperatorReadFS()
	dstDir := mustLocalDir(t, "/local/dl-multi")

	emptyData := []byte{}
	ctrlData := make([]byte, 4096)
	for i := range ctrlData {
		ctrlData[i] = byte(i % 256)
	}
	ctrlData[0] = 0x18 // CAN
	ctrlData[1] = 0x11 // XON
	ctrlData[2] = 0x13 // XOFF
	ctrlData[3] = 0x10 // DLE
	ctrlData[4] = 0x8a // high-bit LF
	largeData := deterministicPayload(650<<10, 7)

	srcPaths := []pathalg.LocalSourcePath{
		mustLocalSource(t, "/local/src/empty.bin"),
		mustLocalSource(t, "/local/src/ctrl-bytes.bin"),
		mustLocalSource(t, "/local/src/large.bin"),
	}
	_ = readFS.PutFile(srcPaths[0], emptyData)
	_ = readFS.PutFile(srcPaths[1], ctrlData)
	_ = readFS.PutFile(srcPaths[2], largeData)
	cfg := mustZModemConfig(t, func(s *domzmodem.ConfigSpec) {
		s.EscapeCtrlChars = true
	})

	rxStream := newTestOperationStream(t, 128)
	var progressCount atomic.Int64
	deps := uczmodem.LocalStdioDeps{
		ScopedFS:       scopedFS,
		OperatorReadFS: readFS,
		Clock:          clk,
		Entropy:        rng,
	}
	szSum, rzSum, szErr, rzErr := runLocalPair(ctx, deps,
		uczmodem.LocalSZRequest{
			LocalFiles:    srcPaths,
			SymlinkPolicy: pathalg.SymlinkReject,
			Config:        algebraic.Some(cfg),
			DisableRawTTY: true,
		},
		uczmodem.LocalRZRequest{
			DownloadDir:     dstDir,
			Config:          algebraic.Some(cfg),
			OperationStream: rxStream,
			OnProgress: func(uczmodem.ProgressSnapshot) {
				progressCount.Add(1)
			},
			DisableRawTTY: true,
		},
	)
	if szErr != nil || rzErr != nil {
		t.Fatalf("pair failed: szErr=%v rzErr=%v", szErr, rzErr)
	}
	if szSum.FilesSucceeded != 3 || rzSum.FilesSucceeded != 3 || rzSum.FilesFailed != 0 || rzSum.FilesSkipped != 0 {
		t.Fatalf("unexpected summaries: sz=%+v rz=%+v", szSum, rzSum)
	}
	if progressCount.Load() == 0 {
		t.Fatal("expected OnProgress callbacks to fire")
	}

	evs := drainStreamEvents(ctx, rxStream)
	sawProgress := false
	for _, ev := range evs {
		if _, ok := ev.(*events.TransferProgressEvent); ok {
			sawProgress = true
		}
	}
	if !sawProgress {
		t.Fatalf("expected TransferProgressEvent in OperationStream, got %d events", len(evs))
	}

	wantFiles := map[string][]byte{
		"empty.bin":      emptyData,
		"ctrl-bytes.bin": ctrlData,
		"large.bin":      largeData,
	}
	for i, name := range []string{"empty.bin", "ctrl-bytes.bin", "large.bin"} {
		want := wantFiles[name]
		got := readRootFile(t, scopedFS, dstDir, name)
		if !bytes.Equal(got, want) {
			t.Fatalf("file %s content mismatch: got %d bytes, want %d bytes", name, len(got), len(want))
		}
		wantDig := security.DigestFromSHA256(sha256.Sum256(want))
		szDig, ok1 := szSum.Files[i].Digest.Get()
		rzDig, ok2 := rzSum.Files[i].Digest.Get()
		if !ok1 || !ok2 || szDig != wantDig || rzDig != wantDig {
			t.Fatalf("file %s digest mismatch: sz=%v(%v) rz=%v(%v) want=%v", name, szDig, ok1, rzDig, ok2, wantDig)
		}
	}

	for _, name := range listRootNames(t, scopedFS, dstDir) {
		if strings.HasPrefix(name, ".xops-zmodem-") {
			t.Fatalf("leaked staging file: %s", name)
		}
	}
}

func TestRunLocalRZ_ResumeCRCMatchMismatchAndAlreadyComplete(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx := context.Background()

	clk := sim.NewSimClock(sim.DefaultBaseTime())
	rng := sim.NewSeededRand(20261227)
	scopedFS := sim.NewSimScopedRootFS(clk)
	readFS := sim.NewSimOperatorReadFS()
	dstDir := mustLocalDir(t, "/downloads/resume")

	resumePayload := deterministicPayload(65536, 11)
	corruptPayload := deterministicPayload(32768, 22)
	completePayload := deterministicPayload(16384, 33)

	resumeSrc := mustLocalSource(t, "/src/resume.bin")
	corruptSrc := mustLocalSource(t, "/src/corrupt.bin")
	completeSrc := mustLocalSource(t, "/src/complete.bin")
	_ = readFS.PutFile(resumeSrc, resumePayload)
	_ = readFS.PutFile(corruptSrc, corruptPayload)
	_ = readFS.PutFile(completeSrc, completePayload)

	// Pre-seed valid partial prefix, corrupted partial prefix, and complete file.
	writeRootFile(t, scopedFS, dstDir, "resume.bin", resumePayload[:20480])
	badPrefix := bytes.Clone(corruptPayload[:12288])
	badPrefix[4096] ^= 0xff
	writeRootFile(t, scopedFS, dstDir, "corrupt.bin", badPrefix)
	writeRootFile(t, scopedFS, dstDir, "complete.bin", completePayload)

	cfg := mustZModemConfig(t, func(s *domzmodem.ConfigSpec) {
		s.Overwrite = domzmodem.OverwriteResume
	})
	deps := uczmodem.LocalStdioDeps{
		ScopedFS:       scopedFS,
		OperatorReadFS: readFS,
		Clock:          clk,
		Entropy:        rng,
	}

	// Case A & C: partial resume + already-complete file.
	_, rzSum, szErr, rzErr := runLocalPair(ctx, deps,
		uczmodem.LocalSZRequest{
			LocalFiles:    []pathalg.LocalSourcePath{resumeSrc, completeSrc},
			SymlinkPolicy: pathalg.SymlinkReject,
			Config:        algebraic.Some(cfg),
			DisableRawTTY: true,
		},
		uczmodem.LocalRZRequest{
			DownloadDir:   dstDir,
			Config:        algebraic.Some(cfg),
			DisableRawTTY: true,
		},
	)
	if szErr != nil || rzErr != nil {
		t.Fatalf("resume match failed: szErr=%v rzErr=%v", szErr, rzErr)
	}
	if len(rzSum.Files) != 2 {
		t.Fatalf("expected 2 results, got %d", len(rzSum.Files))
	}
	if rzSum.Files[0].Status != uczmodem.FileStatusResumed || rzSum.Files[0].ResumedFrom != 20480 || rzSum.Files[0].BytesTransferred != 45056 {
		t.Fatalf("unexpected partial resume result: %+v", rzSum.Files[0])
	}
	if !bytes.Equal(readRootFile(t, scopedFS, dstDir, "resume.bin"), resumePayload) {
		t.Fatal("resumed file content mismatch")
	}
	if dig, ok := rzSum.Files[0].Digest.Get(); !ok || dig != security.DigestFromSHA256(sha256.Sum256(resumePayload)) {
		t.Fatalf("resumed file SHA-256 mismatch: %v(%v)", dig, ok)
	}
	if rzSum.Files[1].Status != uczmodem.FileStatusResumed || rzSum.Files[1].ResumedFrom != 16384 || rzSum.Files[1].BytesTransferred != 0 {
		t.Fatalf("unexpected already-complete result: %+v", rzSum.Files[1])
	}

	// Case B: ZCRC mismatch must abort with ErrChecksum and leave local file untouched.
	_, _, _, rzErr = runLocalPair(ctx, deps,
		uczmodem.LocalSZRequest{
			LocalFiles:    []pathalg.LocalSourcePath{corruptSrc},
			SymlinkPolicy: pathalg.SymlinkReject,
			Config:        algebraic.Some(cfg),
			DisableRawTTY: true,
		},
		uczmodem.LocalRZRequest{
			DownloadDir:   dstDir,
			Config:        algebraic.Some(cfg),
			DisableRawTTY: true,
		},
	)
	if !errors.Is(rzErr, domzmodem.ErrChecksum) {
		t.Fatalf("expected ErrChecksum on resume ZCRC mismatch, got %v", rzErr)
	}
	if !bytes.Equal(readRootFile(t, scopedFS, dstDir, "corrupt.bin"), badPrefix) {
		t.Fatal("corrupted local prefix was modified after ZCRC mismatch")
	}
}

func TestRunLocalRZ_OverwritePoliciesAndConfirmPrompt(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx := context.Background()

	clk := sim.NewSimClock(sim.DefaultBaseTime())
	rng := sim.NewSeededRand(20261228)
	scopedFS := sim.NewSimScopedRootFS(clk)
	readFS := sim.NewSimOperatorReadFS()
	deps := uczmodem.LocalStdioDeps{
		ScopedFS:       scopedFS,
		OperatorReadFS: readFS,
		Clock:          clk,
		Entropy:        rng,
	}

	keepSrc := mustLocalSource(t, "/src/keep.txt")
	freshSrc := mustLocalSource(t, "/src/fresh.txt")
	dupSrc := mustLocalSource(t, "/src/dup.txt")
	_ = readFS.PutFile(keepSrc, []byte("new-keep"))
	_ = readFS.PutFile(freshSrc, []byte("new-fresh"))
	_ = readFS.PutFile(dupSrc, []byte("new-dup"))

	// 1. OverwriteNoClobber: skips existing, receives new.
	dirNC := mustLocalDir(t, "/dl/noclobber")
	writeRootFile(t, scopedFS, dirNC, "keep.txt", []byte("orig-keep"))
	cfgNC := mustZModemConfig(t, func(s *domzmodem.ConfigSpec) { s.Overwrite = domzmodem.OverwriteNoClobber })
	_, rzSum, szErr, rzErr := runLocalPair(ctx, deps,
		uczmodem.LocalSZRequest{LocalFiles: []pathalg.LocalSourcePath{keepSrc, freshSrc}, SymlinkPolicy: pathalg.SymlinkReject, Config: algebraic.Some(cfgNC), DisableRawTTY: true},
		uczmodem.LocalRZRequest{DownloadDir: dirNC, Config: algebraic.Some(cfgNC), DisableRawTTY: true},
	)
	if szErr != nil || rzErr != nil {
		t.Fatalf("noclobber failed: sz=%v rz=%v", szErr, rzErr)
	}
	if rzSum.FilesSkipped != 1 || rzSum.FilesSucceeded != 1 {
		t.Fatalf("expected 1 skipped 1 succeeded, got %+v", rzSum)
	}
	if string(readRootFile(t, scopedFS, dirNC, "keep.txt")) != "orig-keep" {
		t.Fatal("noclobber overwrote existing file")
	}
	if string(readRootFile(t, scopedFS, dirNC, "fresh.txt")) != "new-fresh" {
		t.Fatal("noclobber did not write new file")
	}

	// 2. OverwriteRename: reserves dup (2).txt when dup.txt and dup (1).txt exist.
	dirRen := mustLocalDir(t, "/dl/rename")
	writeRootFile(t, scopedFS, dirRen, "dup.txt", []byte("orig-0"))
	writeRootFile(t, scopedFS, dirRen, "dup (1).txt", []byte("orig-1"))
	cfgRen := mustZModemConfig(t, func(s *domzmodem.ConfigSpec) { s.Overwrite = domzmodem.OverwriteRename })
	_, rzSum, szErr, rzErr = runLocalPair(ctx, deps,
		uczmodem.LocalSZRequest{LocalFiles: []pathalg.LocalSourcePath{dupSrc}, SymlinkPolicy: pathalg.SymlinkReject, Config: algebraic.Some(cfgRen), DisableRawTTY: true},
		uczmodem.LocalRZRequest{DownloadDir: dirRen, Config: algebraic.Some(cfgRen), DisableRawTTY: true},
	)
	if szErr != nil || rzErr != nil {
		t.Fatalf("rename failed: sz=%v rz=%v", szErr, rzErr)
	}
	if len(rzSum.Files) != 1 || rzSum.Files[0].FileName != "dup (2).txt" {
		t.Fatalf("expected renamed file dup (2).txt, got %+v", rzSum.Files)
	}
	if string(readRootFile(t, scopedFS, dirRen, "dup (2).txt")) != "new-dup" {
		t.Fatal("renamed file content mismatch")
	}
	if string(readRootFile(t, scopedFS, dirRen, "dup.txt")) != "orig-0" {
		t.Fatal("original file modified during rename")
	}

	// 3. OverwriteAsk without callback fails closed with ErrAlreadyExists in local stdio mode.
	dirAsk := mustLocalDir(t, "/dl/ask")
	writeRootFile(t, scopedFS, dirAsk, "keep.txt", []byte("orig-ask"))
	cfgAsk := mustZModemConfig(t, func(s *domzmodem.ConfigSpec) { s.Overwrite = domzmodem.OverwriteAsk })
	_, _, _, rzErr = runLocalPair(ctx, deps,
		uczmodem.LocalSZRequest{LocalFiles: []pathalg.LocalSourcePath{keepSrc}, SymlinkPolicy: pathalg.SymlinkReject, Config: algebraic.Some(cfgAsk), DisableRawTTY: true},
		uczmodem.LocalRZRequest{DownloadDir: dirAsk, Config: algebraic.Some(cfgAsk), DisableRawTTY: true},
	)
	if !errors.Is(rzErr, ports.ErrAlreadyExists) {
		t.Fatalf("expected ErrAlreadyExists for non-interactive OverwriteAsk, got %v", rzErr)
	}

	// 4. OverwriteAsk with callback: OverwriteActionOverwriteAll + ConfirmDownload.
	writeRootFile(t, scopedFS, dirAsk, "fresh.txt", []byte("orig-fresh"))
	cfgConfirm := mustZModemConfig(t, func(s *domzmodem.ConfigSpec) {
		s.Overwrite = domzmodem.OverwriteAsk
		s.ConfirmDownload = true
	})
	var confirmCalls, overwriteCalls int
	_, rzSum, szErr, rzErr = runLocalPair(ctx, deps,
		uczmodem.LocalSZRequest{LocalFiles: []pathalg.LocalSourcePath{keepSrc, freshSrc, dupSrc}, SymlinkPolicy: pathalg.SymlinkReject, Config: algebraic.Some(cfgConfirm), DisableRawTTY: true},
		uczmodem.LocalRZRequest{
			DownloadDir: dirAsk,
			Config:      algebraic.Some(cfgConfirm),
			ConfirmPrompt: func(_ context.Context, meta domzmodem.FileMeta, _ pathalg.LocalDir) (uczmodem.ConfirmAction, error) {
				confirmCalls++
				if meta.Name().String() == "dup.txt" {
					return uczmodem.ConfirmActionSkip, nil
				}
				return uczmodem.ConfirmActionAccept, nil
			},
			OverwritePrompt: func(_ context.Context, _ domzmodem.FileMeta, _ int64, _ bool) (uczmodem.OverwriteAction, error) {
				overwriteCalls++
				return uczmodem.OverwriteActionOverwriteAll, nil
			},
			DisableRawTTY: true,
		},
	)
	if szErr != nil || rzErr != nil {
		t.Fatalf("ask+confirm failed: sz=%v rz=%v", szErr, rzErr)
	}
	if confirmCalls != 3 || overwriteCalls != 1 || rzSum.FilesSucceeded != 2 || rzSum.FilesSkipped != 1 {
		t.Fatalf("unexpected ask+confirm counts: confirm=%d overwrite=%d sum=%+v", confirmCalls, overwriteCalls, rzSum)
	}
	if string(readRootFile(t, scopedFS, dirAsk, "keep.txt")) != "new-keep" || string(readRootFile(t, scopedFS, dirAsk, "fresh.txt")) != "new-fresh" {
		t.Fatal("overwrite-all did not replace both files")
	}

	// 5. OverwriteAsk Abort returns ErrAborted.
	_, _, _, rzErr = runLocalPair(ctx, deps,
		uczmodem.LocalSZRequest{LocalFiles: []pathalg.LocalSourcePath{keepSrc}, SymlinkPolicy: pathalg.SymlinkReject, Config: algebraic.Some(cfgAsk), DisableRawTTY: true},
		uczmodem.LocalRZRequest{
			DownloadDir: dirAsk,
			Config:      algebraic.Some(cfgAsk),
			OverwritePrompt: func(_ context.Context, _ domzmodem.FileMeta, _ int64, _ bool) (uczmodem.OverwriteAction, error) {
				return uczmodem.OverwriteActionAbort, nil
			},
			DisableRawTTY: true,
		},
	)
	if !errors.Is(rzErr, domzmodem.ErrAborted) {
		t.Fatalf("expected ErrAborted on overwrite abort, got %v", rzErr)
	}
}

type windowsFlavorScopedFS struct {
	*sim.SimScopedRootFS
}

func (windowsFlavorScopedFS) LocalPathFlavor() pathalg.LocalPathFlavor {
	return pathalg.LocalPathFlavorWindows
}

type rawSendSource struct {
	meta zproto.FileMeta
	data []byte
}

func (r *rawSendSource) Meta() zproto.FileMeta { return r.meta }
func (r *rawSendSource) ReadAt(p []byte, off int64) (int, error) {
	if off >= int64(len(r.data)) {
		return 0, io.EOF
	}
	n := copy(p, r.data[off:])
	if off+int64(n) >= int64(len(r.data)) {
		return n, io.EOF
	}
	return n, nil
}

func runRawSenderAgainstLocalRZ(
	ctx context.Context,
	deps uczmodem.LocalStdioDeps,
	rzReq uczmodem.LocalRZRequest,
	rawSources ...zproto.SendSource,
) (uczmodem.TransferSummary, error) {
	sToR := newBufferedPipe()
	rToS := newBufferedPipe()
	rzReq.Stdin = sToR
	rzReq.Stdout = rToS

	var rzSum uczmodem.TransferSummary
	var rzErr error
	_ = conc.RunWait(ctx, func(scopeCtx context.Context, n *conc.Nursery) error {
		_ = n.Go(func(gCtx context.Context) error {
			defer func() {
				_ = sToR.Close()
				_ = rToS.Close()
			}()
			snd := zproto.NewSender(zproto.SenderOptions{Clock: deps.Clock})
			_, _ = snd.Send(gCtx, rToS, sToR, rawSources)
			return nil
		})
		_ = n.Go(func(gCtx context.Context) error {
			defer func() {
				_ = rToS.Close()
				_ = sToR.Close()
			}()
			rzSum, rzErr = uczmodem.RunLocalRZ(gCtx, deps, rzReq)
			return nil
		})
		return nil
	})
	return rzSum, rzErr
}

func TestRunLocalRZAndSZ_SecurityGuards(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx := context.Background()

	clk := sim.NewSimClock(sim.DefaultBaseTime())
	rng := sim.NewSeededRand(20261229)
	scopedFS := sim.NewSimScopedRootFS(clk)
	readFS := sim.NewSimOperatorReadFS()
	deps := uczmodem.LocalStdioDeps{
		ScopedFS:       scopedFS,
		OperatorReadFS: readFS,
		Clock:          clk,
		Entropy:        rng,
	}
	cfg := mustZModemConfig(t, nil)

	// 1. Symlink destination rejected on receive.
	symDir := mustLocalDir(t, "/dl/sym")
	if err := scopedFS.EnsureRoot(symDir, 0o755); err != nil {
		t.Fatalf("EnsureRoot: %v", err)
	}
	if err := scopedFS.WithRoot(symDir, func(root ports.RootHandle) error {
		return root.CreateSymlink(mustLocalDest(t, "evil.txt"), "target.txt")
	}); err != nil {
		t.Fatalf("CreateSymlink: %v", err)
	}
	_, err := runRawSenderAgainstLocalRZ(ctx, deps,
		uczmodem.LocalRZRequest{DownloadDir: symDir, Config: algebraic.Some(cfg), DisableRawTTY: true},
		&rawSendSource{meta: zproto.FileMeta{Name: "evil.txt", Size: 4, HasSize: true}, data: []byte("boom")},
	)
	if !errors.Is(err, ports.ErrSymlinkRejected) {
		t.Fatalf("expected ErrSymlinkRejected for symlink dest, got %v", err)
	}

	// 2. Directory destination rejected with ErrNotRegularFile.
	if err := scopedFS.WithRoot(symDir, func(root ports.RootHandle) error {
		return root.MkdirAll(mustLocalDest(t, "subdir"), 0o755)
	}); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	_, err = runRawSenderAgainstLocalRZ(ctx, deps,
		uczmodem.LocalRZRequest{DownloadDir: symDir, Config: algebraic.Some(cfg), DisableRawTTY: true},
		&rawSendSource{meta: zproto.FileMeta{Name: "subdir", Size: 4, HasSize: true}, data: []byte("boom")},
	)
	if !errors.Is(err, ports.ErrNotRegularFile) {
		t.Fatalf("expected ErrNotRegularFile for directory dest, got %v", err)
	}

	// 3. Symlink source rejected on send when SymlinkReject.
	realSrc := mustLocalSource(t, "/src/real.txt")
	linkSrc := mustLocalSource(t, "/src/link.txt")
	_ = readFS.PutFile(realSrc, []byte("secret"))
	_ = readFS.PutSymlink(linkSrc, realSrc)
	_, szErr := uczmodem.RunLocalSZ(ctx, deps, uczmodem.LocalSZRequest{
		Stdin:         bytes.NewReader(nil),
		Stdout:        io.Discard,
		LocalFiles:    []pathalg.LocalSourcePath{linkSrc},
		SymlinkPolicy: pathalg.SymlinkReject,
		Config:        algebraic.Some(cfg),
		DisableRawTTY: true,
	})
	if !errors.Is(szErr, ports.ErrSymlinkRejected) {
		t.Fatalf("expected ErrSymlinkRejected on symlink source, got %v", szErr)
	}

	// 4. Traversal / path separator filenames rejected with ErrInvalidFilename & zero disk writes.
	travDir := mustLocalDir(t, "/dl/traversal")
	for _, badName := range []string{"../escape.txt", "sub/dir.txt", `sub\dir.txt`, ".", ".."} {
		_, rErr := runRawSenderAgainstLocalRZ(ctx, deps,
			uczmodem.LocalRZRequest{DownloadDir: travDir, Config: algebraic.Some(cfg), DisableRawTTY: true},
			&rawSendSource{meta: zproto.FileMeta{Name: badName, Size: 3, HasSize: true}, data: []byte("bad")},
		)
		if !errors.Is(rErr, domzmodem.ErrInvalidFilename) {
			t.Fatalf("filename %q: expected ErrInvalidFilename, got %v", badName, rErr)
		}
	}
	if names := listRootNames(t, scopedFS, travDir); len(names) != 0 {
		t.Fatalf("traversal attempts wrote files: %v", names)
	}

	// 5. Windows reserved names rejected under Windows path flavor.
	winDeps := deps
	winDeps.ScopedFS = windowsFlavorScopedFS{SimScopedRootFS: scopedFS}
	winDir := mustLocalDir(t, "/dl/win")
	for _, badWin := range []string{"CON", "NUL.txt", "COM1.log"} {
		_, rErr := runRawSenderAgainstLocalRZ(ctx, winDeps,
			uczmodem.LocalRZRequest{DownloadDir: winDir, Config: algebraic.Some(cfg), DisableRawTTY: true},
			&rawSendSource{meta: zproto.FileMeta{Name: badWin, Size: 3, HasSize: true}, data: []byte("bad")},
		)
		if !errors.Is(rErr, domzmodem.ErrInvalidFilename) {
			t.Fatalf("windows filename %q: expected ErrInvalidFilename, got %v", badWin, rErr)
		}
	}

	// 6. MaxFiles and MaxFileSize limits enforced before disk write.
	limDir := mustLocalDir(t, "/dl/limits")
	limCfg := mustZModemConfig(t, func(s *domzmodem.ConfigSpec) {
		s.MaxFiles = 1
		s.MaxFileSize = 10
	})
	_, err = runRawSenderAgainstLocalRZ(ctx, deps,
		uczmodem.LocalRZRequest{DownloadDir: limDir, Config: algebraic.Some(limCfg), DisableRawTTY: true},
		&rawSendSource{meta: zproto.FileMeta{Name: "big.bin", Size: 11, HasSize: true}, data: make([]byte, 11)},
	)
	if !errors.Is(err, domzmodem.ErrLimitExceeded) {
		t.Fatalf("expected ErrLimitExceeded for MaxFileSize, got %v", err)
	}
	_, err = runRawSenderAgainstLocalRZ(ctx, deps,
		uczmodem.LocalRZRequest{DownloadDir: limDir, Config: algebraic.Some(limCfg), DisableRawTTY: true},
		&rawSendSource{meta: zproto.FileMeta{Name: "one.bin", Size: 4, HasSize: true}, data: []byte("1234")},
		&rawSendSource{meta: zproto.FileMeta{Name: "two.bin", Size: 4, HasSize: true}, data: []byte("5678")},
	)
	if !errors.Is(err, domzmodem.ErrLimitExceeded) {
		t.Fatalf("expected ErrLimitExceeded for MaxFiles, got %v", err)
	}

	// 7. Safe permissions mask out setuid/world-write/exec and preserve valid ModTime.
	permDir := mustLocalDir(t, "/dl/perm")
	wantMtime := time.Date(2025, 6, 15, 12, 30, 0, 0, time.UTC)
	rzSum, err := runRawSenderAgainstLocalRZ(ctx, deps,
		uczmodem.LocalRZRequest{DownloadDir: permDir, Config: algebraic.Some(cfg), DisableRawTTY: true},
		&rawSendSource{
			meta: zproto.FileMeta{
				Name:    "safe.sh",
				Size:    5,
				HasSize: true,
				Mode:    0o104777, // setuid + rwxrwxrwx
				ModTime: wantMtime.Unix(),
			},
			data: []byte("hello"),
		},
	)
	if err != nil {
		t.Fatalf("perm test failed: %v", err)
	}
	if len(rzSum.Files) != 1 || !rzSum.Files[0].ModTimePreserved {
		t.Fatalf("expected ModTimePreserved=true, got %+v", rzSum.Files)
	}
	var st ports.LocalFileInfo
	if err := scopedFS.WithRoot(permDir, func(root ports.RootHandle) error {
		var lErr error
		st, lErr = root.Lstat(mustLocalDest(t, "safe.sh"))
		return lErr
	}); err != nil {
		t.Fatalf("Lstat: %v", err)
	}
	if st.Mode().Perm() != 0o644 {
		t.Fatalf("expected sanitized perm 0644, got %04o", st.Mode().Perm())
	}
	if !st.ModTime().UTC().Equal(wantMtime) {
		t.Fatalf("expected mtime %v, got %v", wantMtime, st.ModTime().UTC())
	}
}

func TestRunLocalRZ_CancelMidTransferCleansUpStageAndZeroLeaks(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	clk := sim.NewSimClock(sim.DefaultBaseTime())
	rng := sim.NewSeededRand(20261230)
	scopedFS := sim.NewSimScopedRootFS(clk)
	readFS := sim.NewSimOperatorReadFS()
	dstDir := mustLocalDir(t, "/dl/cancel")

	bigSrc := mustLocalSource(t, "/src/big-cancel.bin")
	_ = readFS.PutFile(bigSrc, deterministicPayload(400<<10, 9))
	cfg := mustZModemConfig(t, func(s *domzmodem.ConfigSpec) {
		s.Overwrite = domzmodem.OverwriteRename
	})
	deps := uczmodem.LocalStdioDeps{
		ScopedFS:       scopedFS,
		OperatorReadFS: readFS,
		Clock:          clk,
		Entropy:        rng,
	}

	sToR := newBufferedPipe()
	rToS := newBufferedPipe()
	var cancelOnce sync.Once
	triggerCancel := func() {
		cancelOnce.Do(func() {
			cancel()
			_ = sToR.Close()
			_ = rToS.Close()
		})
	}

	var rzErr error
	_ = conc.RunWait(context.Background(), func(_ context.Context, n *conc.Nursery) error {
		_ = n.Go(func(context.Context) error {
			defer func() {
				_ = sToR.Close()
				_ = rToS.Close()
			}()
			_, _ = uczmodem.RunLocalSZ(ctx, deps, uczmodem.LocalSZRequest{
				Stdin:         rToS,
				Stdout:        sToR,
				LocalFiles:    []pathalg.LocalSourcePath{bigSrc},
				SymlinkPolicy: pathalg.SymlinkReject,
				Config:        algebraic.Some(cfg),
				DisableRawTTY: true,
			})
			return nil
		})
		_ = n.Go(func(context.Context) error {
			defer func() {
				_ = rToS.Close()
				_ = sToR.Close()
			}()
			_, rzErr = uczmodem.RunLocalRZ(ctx, deps, uczmodem.LocalRZRequest{
				Stdin:       sToR,
				Stdout:      rToS,
				DownloadDir: dstDir,
				Config:      algebraic.Some(cfg),
				OnProgress: func(snap uczmodem.ProgressSnapshot) {
					if snap.FileBytes > 0 {
						triggerCancel()
					}
				},
				DisableRawTTY: true,
			})
			return nil
		})
		return nil
	})
	if rzErr == nil {
		t.Fatal("expected cancellation error")
	}
	if names := listRootNames(t, scopedFS, dstDir); len(names) != 0 {
		t.Fatalf("expected staging and reserved files cleaned up, remaining: %v", names)
	}
}

type dummyTerminalHandle struct{}

func (dummyTerminalHandle) Read([]byte) (int, error)                { return 0, io.EOF }
func (dummyTerminalHandle) Write(p []byte) (int, error)             { return len(p), nil }
func (dummyTerminalHandle) Size() (ports.TerminalSize, error)       { return ports.NewTerminalSize(100, 32) }
func (dummyTerminalHandle) ResizeEvents() <-chan ports.TerminalSize { return nil }

//xops:syncclosure
func (dummyTerminalHandle) Relay(context.Context, io.Writer, io.Reader, func(context.Context, ports.TerminalSize) error) error {
	return ports.ErrUnsupported
}

type spyRawTerminalPort struct {
	*sim.SimTerminalPort
	rawEntries atomic.Int64
}

//xops:syncclosure
//xops:borrowed
func (s *spyRawTerminalPort) WithRawTerminal(_ context.Context, fn func(term ports.TerminalHandle) error) error {
	s.rawEntries.Add(1)
	return fn(dummyTerminalHandle{})
}

func TestRunLocalRZ_InteractiveRawTTYAndStatusParsing(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx := context.Background()

	clk := sim.NewSimClock(sim.DefaultBaseTime())
	rng := sim.NewSeededRand(20261231)
	scopedFS := sim.NewSimScopedRootFS(clk)
	readFS := sim.NewSimOperatorReadFS()
	dstDir := mustLocalDir(t, "/dl/tty")
	srcPath := mustLocalSource(t, "/src/small.txt")
	_ = readFS.PutFile(srcPath, []byte("tty-ok"))

	term := &spyRawTerminalPort{SimTerminalPort: sim.NewSimTerminalPort(true, 100, 32)}
	deps := uczmodem.LocalStdioDeps{
		ScopedFS:       scopedFS,
		OperatorReadFS: readFS,
		Terminal:       term,
		Clock:          clk,
		Entropy:        rng,
	}
	cfg := mustZModemConfig(t, nil)
	_, _, szErr, rzErr := runLocalPair(ctx, deps,
		uczmodem.LocalSZRequest{LocalFiles: []pathalg.LocalSourcePath{srcPath}, SymlinkPolicy: pathalg.SymlinkReject, Config: algebraic.Some(cfg), DisableRawTTY: true},
		uczmodem.LocalRZRequest{DownloadDir: dstDir, Config: algebraic.Some(cfg), DisableRawTTY: false},
	)
	if szErr != nil || rzErr != nil {
		t.Fatalf("raw tty pair failed: sz=%v rz=%v", szErr, rzErr)
	}
	if term.rawEntries.Load() != 1 {
		t.Fatalf("expected 1 WithRawTerminal entry, got %d", term.rawEntries.Load())
	}

	// DisabledConfig fails closed.
	_, err := uczmodem.RunLocalRZ(ctx, deps, uczmodem.LocalRZRequest{
		Stdin:         bytes.NewReader(nil),
		Stdout:        io.Discard,
		DownloadDir:   dstDir,
		Config:        algebraic.Some(domzmodem.DisabledConfig()),
		DisableRawTTY: true,
	})
	if !errors.Is(err, domzmodem.ErrDisabled) {
		t.Fatalf("expected ErrDisabled, got %v", err)
	}

	// FileTransferStatus text round-trip and fail-closed invalid parse.
	for _, st := range []uczmodem.FileTransferStatus{
		uczmodem.FileStatusCompleted,
		uczmodem.FileStatusResumed,
		uczmodem.FileStatusSkipped,
		uczmodem.FileStatusAborted,
		uczmodem.FileStatusFailed,
	} {
		txt, mErr := st.MarshalText()
		if mErr != nil {
			t.Fatalf("MarshalText(%v): %v", st, mErr)
		}
		var parsed uczmodem.FileTransferStatus
		if uErr := parsed.UnmarshalText(txt); uErr != nil || parsed != st {
			t.Fatalf("UnmarshalText(%q) = %v, %v", txt, parsed, uErr)
		}
	}
	if _, pErr := uczmodem.ParseFileTransferStatus("unknown"); !errors.Is(pErr, uczmodem.ErrInvalidRequest) {
		t.Fatalf("expected ErrInvalidRequest for invalid status, got %v", pErr)
	}
}

func TestRunLocalRZ_ConfirmDownloadFailClosedWithoutPrompt(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx := context.Background()

	clk := sim.NewSimClock(sim.DefaultBaseTime())
	rng := sim.NewSeededRand(20261232)
	scopedFS := sim.NewSimScopedRootFS(clk)
	readFS := sim.NewSimOperatorReadFS()
	dstDir := mustLocalDir(t, "/dl/confirm-closed")

	// Even when InteractionPort is interactive, local stdio RZ must never prompt
	// on ZMODEM wire stdin and must fail closed when ConfirmDownload=true & ConfirmPrompt=nil.
	deps := uczmodem.LocalStdioDeps{
		ScopedFS:       scopedFS,
		OperatorReadFS: readFS,
		Interaction:    sim.NewSimInteractionPort(true),
		Clock:          clk,
		Entropy:        rng,
	}
	cfg := mustZModemConfig(t, func(s *domzmodem.ConfigSpec) {
		s.ConfirmDownload = true
	})

	_, err := runRawSenderAgainstLocalRZ(ctx, deps,
		uczmodem.LocalRZRequest{
			DownloadDir:   dstDir,
			Config:        algebraic.Some(cfg),
			DisableRawTTY: true,
		},
		&rawSendSource{meta: zproto.FileMeta{Name: "secret.bin", Size: 6, HasSize: true}, data: []byte("secret")},
	)
	if !errors.Is(err, domzmodem.ErrRejected) || !errors.Is(err, ports.ErrInteractionUnavailable) {
		t.Fatalf("expected ErrRejected+ErrInteractionUnavailable, got %v", err)
	}
	if names := listRootNames(t, scopedFS, dstDir); len(names) != 0 {
		t.Fatalf("expected zero disk writes when confirm fails closed, got %v", names)
	}
}

func TestRunLocalSZ_MultiFileProgressMonotonicAndFilesCompleted(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx := context.Background()

	clk := sim.NewSimClock(sim.DefaultBaseTime())
	rng := sim.NewSeededRand(20261233)
	scopedFS := sim.NewSimScopedRootFS(clk)
	readFS := sim.NewSimOperatorReadFS()
	dstDir := mustLocalDir(t, "/dl/send-progress")

	sizes := []int{12 << 10, 16 << 10, 20 << 10}
	srcPaths := []pathalg.LocalSourcePath{
		mustLocalSource(t, "/src/f0.bin"),
		mustLocalSource(t, "/src/f1.bin"),
		mustLocalSource(t, "/src/f2.bin"),
	}
	var totalBytes uint64
	for i, sz := range sizes {
		_ = readFS.PutFile(srcPaths[i], deterministicPayload(sz, byte(i+1)))
		totalBytes += uint64(sz)
	}

	cfg := mustZModemConfig(t, nil)
	deps := uczmodem.LocalStdioDeps{
		ScopedFS:       scopedFS,
		OperatorReadFS: readFS,
		Clock:          clk,
		Entropy:        rng,
	}
	txStream := newTestOperationStream(t, 128)
	var mu sync.Mutex
	var snaps []uczmodem.ProgressSnapshot

	szSum, rzSum, szErr, rzErr := runLocalPair(ctx, deps,
		uczmodem.LocalSZRequest{
			LocalFiles:      srcPaths,
			SymlinkPolicy:   pathalg.SymlinkReject,
			Config:          algebraic.Some(cfg),
			OperationStream: txStream,
			OnProgress: func(snap uczmodem.ProgressSnapshot) {
				mu.Lock()
				snaps = append(snaps, snap)
				mu.Unlock()
			},
			DisableRawTTY: true,
		},
		uczmodem.LocalRZRequest{
			DownloadDir:   dstDir,
			Config:        algebraic.Some(cfg),
			DisableRawTTY: true,
		},
	)
	if szErr != nil || rzErr != nil {
		t.Fatalf("multi-file pair failed: sz=%v rz=%v", szErr, rzErr)
	}
	if szSum.FilesSucceeded != 3 || rzSum.FilesSucceeded != 3 {
		t.Fatalf("expected 3 files succeeded: sz=%+v rz=%+v", szSum, rzSum)
	}
	if len(snaps) < 3 {
		t.Fatalf("expected progress snapshots across all 3 files, got %d", len(snaps))
	}

	var prevBytes uint64
	var maxFilesCompleted uint32
	for i, snap := range snaps {
		if snap.BytesTransferred < prevBytes {
			t.Fatalf("sender progress jumped backwards at idx %d: prev=%d cur=%d (fileIdx=%d)", i, prevBytes, snap.BytesTransferred, snap.FileIndex)
		}
		prevBytes = snap.BytesTransferred
		if snap.FilesCompleted > maxFilesCompleted {
			maxFilesCompleted = snap.FilesCompleted
		}
	}
	if prevBytes != totalBytes {
		t.Fatalf("final sender progress bytes=%d, want %d", prevBytes, totalBytes)
	}
	if maxFilesCompleted < 2 {
		t.Fatalf("expected FilesCompleted to advance to >=2 during 3-file send, got %d", maxFilesCompleted)
	}

	sawStreamProgress := false
	for _, ev := range drainStreamEvents(ctx, txStream) {
		if tp, ok := ev.(*events.TransferProgressEvent); ok && tp.FilesCompleted() >= 2 {
			sawStreamProgress = true
		}
	}
	if !sawStreamProgress {
		t.Fatal("expected TransferProgressEvent with FilesCompleted >= 2 on sender OperationStream")
	}
}
