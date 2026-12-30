package engine_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"go.uber.org/goleak"

	"github.com/wentf9/xops-cli/core/conc"
	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/domain/execution"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	"github.com/wentf9/xops-cli/core/domain/security"
	domzmodem "github.com/wentf9/xops-cli/core/domain/zmodem"
	"github.com/wentf9/xops-cli/core/engine"
	"github.com/wentf9/xops-cli/core/internal/gate"
	"github.com/wentf9/xops-cli/core/internal/sim"
	ucsess "github.com/wentf9/xops-cli/core/internal/usecase/session"
	uczmodem "github.com/wentf9/xops-cli/core/internal/usecase/zmodem"
	"github.com/wentf9/xops-cli/core/ports"
)

// =============================================================================
// Suite 1: Wire & Transfer Fault-Injection + Resume Recovery DST
// =============================================================================

func TestDST_ZModem_WireFaultAndResumeRecovery(t *testing.T) {
	defer goleak.VerifyNone(t)
	seeds := resolveZModemDSTSeeds(t, 202631000, 192, 202631010, 202631028, 202631039, 202631040)
	runEngineSeedsInBubbles(t, seeds, func(seed uint64) error {
		return runDSTZModemWireFaultSeed(seed)
	})
}

type dstWireFileSpec struct {
	name    string
	srcPath pathalg.LocalSourcePath
	payload []byte
	digest  security.Digest
}

type dstWireProfile struct {
	useCRC16       bool
	escapeCtrl     bool
	windowSize     uint32
	blockSize      uint16
	maxFragBytes   int
	injectBitFlips bool
	burstFlip      bool
	resumeMode     int // 0=none, 1=abort+resume match, 2=corrupt partial ZCRC mismatch
}

func chooseDSTWireProfile(rng *rand.Rand, seed uint64) dstWireProfile {
	windows := []uint32{0, 0, 1024, 2048, 4096, 8192, 16384}
	blocks := []uint16{0, 0, 256, 512, 1024, 2048, 4096}
	frags := []int{1, 7, 19, 64, 257, 1024, 4096}
	return dstWireProfile{
		useCRC16:       rng.IntN(2) == 0,
		escapeCtrl:     rng.IntN(2) == 0,
		windowSize:     windows[rng.IntN(len(windows))],
		blockSize:      blocks[rng.IntN(len(blocks))],
		maxFragBytes:   frags[rng.IntN(len(frags))],
		injectBitFlips: rng.IntN(3) != 0,
		burstFlip:      rng.IntN(2) == 0,
		resumeMode:     int(seed % 3),
	}
}

func generateDSTWireFiles(rng *rand.Rand, seed uint64, readFS *sim.SimOperatorReadFS) ([]dstWireFileSpec, error) {
	fileCount := 1 + rng.IntN(5)
	files := make([]dstWireFileSpec, 0, fileCount)
	includeLarge := seed%6 == 0
	for i := range fileCount {
		size := chooseDSTPayloadSize(rng, i, includeLarge)
		data := dstAdversarialPayload(rng, size)
		name := fmt.Sprintf("f%d_s%d.bin", i, seed%997)
		srcPath, err := pathalg.ParseLocalSourcePath("/src/" + name)
		if err != nil {
			return nil, err
		}
		if err := readFS.PutFile(srcPath, data); err != nil {
			return nil, err
		}
		files = append(files, dstWireFileSpec{
			name:    name,
			srcPath: srcPath,
			payload: data,
			digest:  security.DigestFromSHA256(sha256.Sum256(data)),
		})
	}
	return files, nil
}

func chooseDSTPayloadSize(rng *rand.Rand, idx int, includeLarge bool) int {
	if idx == 0 && rng.IntN(4) == 0 {
		return 0
	}
	if includeLarge && idx == 0 {
		return 64<<10 + rng.IntN(64<<10+1)
	}
	switch rng.IntN(4) {
	case 0:
		return 1 + rng.IntN(128)
	case 1:
		return 512 + rng.IntN(2048)
	case 2:
		return 2048 + rng.IntN(8192)
	default:
		return 8192 + rng.IntN(16384)
	}
}

func buildDSTWireConfig(dlDir pathalg.LocalDir, prof dstWireProfile, overwrite domzmodem.OverwriteMode) (domzmodem.Config, error) {
	spec := domzmodem.DefaultConfigSpec()
	spec.DownloadDir = algebraic.Some(dlDir)
	spec.ConfirmDownload = false
	spec.Overwrite = overwrite
	spec.EscapeCtrlChars = prof.escapeCtrl
	spec.WindowSize = prof.windowSize
	spec.BlockSize = prof.blockSize
	return domzmodem.NewConfig(spec)
}

func runDSTZModemWireFaultSeed(seed uint64) error {
	rng := newDSTPCGRand(seed)
	simRNG := sim.NewSeededRand(seed)
	clk := sim.NewSynctestClock()
	prof := chooseDSTWireProfile(rng, seed)

	scopedFS := sim.NewSimScopedRootFS(clk)
	readFS := sim.NewSimOperatorReadFS()
	dlDir, err := pathalg.ParseLocalDir(fmt.Sprintf("/dst-wire/s%d", seed))
	if err != nil {
		return err
	}
	if err := scopedFS.EnsureRoot(dlDir, 0o755); err != nil {
		return err
	}
	files, err := generateDSTWireFiles(rng, seed, readFS)
	if err != nil {
		return err
	}

	deps := engine.ZModemLocalStdioDeps{
		ScopedFS:       scopedFS,
		OperatorReadFS: readFS,
		Clock:          clk,
		Entropy:        simRNG.Fork(),
	}

	// Phase A: Full multi-file transfer with randomized chunking, CRC-16/32, window/streaming, and wire bit-flips.
	if err := runDSTWireBatchTransfer(deps, dlDir, files, prof, rng); err != nil {
		return fmt.Errorf("wire batch (crc16=%v esc=%v win=%d blk=%d frag=%d flips=%v): %w",
			prof.useCRC16, prof.escapeCtrl, prof.windowSize, prof.blockSize, prof.maxFragBytes, prof.injectBitFlips, err)
	}
	if err := dstAssertNoOrphanPartFiles(scopedFS, dlDir); err != nil {
		return err
	}

	// Phase B: Mid-transfer abort & resume recovery (ZCRC match AND corrupted partial mismatch).
	if err := runDSTWireAbortAndResumeChecks(deps, scopedFS, readFS, seed, prof, rng); err != nil {
		return err
	}
	if pending := clk.PendingTimers(); pending != 0 {
		return fmt.Errorf("pending timers leaked after wire DST: %d", pending)
	}
	return nil
}

func runDSTWireBatchTransfer(
	deps engine.ZModemLocalStdioDeps,
	dlDir pathalg.LocalDir,
	files []dstWireFileSpec,
	prof dstWireProfile,
	rng *rand.Rand,
) error {
	cfg, err := buildDSTWireConfig(dlDir, prof, domzmodem.OverwriteForce)
	if err != nil {
		return err
	}
	var totalBytes int64
	srcPaths := make([]pathalg.LocalSourcePath, len(files))
	for i, f := range files {
		totalBytes += int64(len(f.payload))
		srcPaths[i] = f.srcPath
	}

	var flips []dstBitFlipEvent
	if prof.injectBitFlips && totalBytes > 64 {
		flips = planDSTWireBitFlips(rng, totalBytes, prof.burstFlip)
	}
	sToR := newDSTWirePipe(dstWirePipeOptions{
		maxFragBytes: prof.maxFragBytes,
		fragRNG:      newDSTPCGRand(rng.Uint64()),
		flips:        flips,
	})
	rToS := newDSTWirePipe(dstWirePipeOptions{
		maxFragBytes: prof.maxFragBytes,
		fragRNG:      newDSTPCGRand(rng.Uint64()),
		forceCRC16:   prof.useCRC16,
	})

	ctx := context.Background()
	var szErr, rzErr error
	var rzSum engine.ZModemTransferSummary
	_ = conc.RunWait(ctx, func(wCtx context.Context, n *conc.Nursery) error {
		_ = n.Go(func(gCtx context.Context) error {
			defer func() { _ = sToR.Close() }()
			_, szErr = engine.RunLocalSZ(gCtx, deps, engine.ZModemLocalSZRequest{
				Stdin:         rToS,
				Stdout:        sToR,
				LocalFiles:    srcPaths,
				SymlinkPolicy: pathalg.SymlinkReject,
				Config:        algebraic.Some(cfg),
				DisableRawTTY: true,
			})
			return nil
		})
		_ = n.Go(func(gCtx context.Context) error {
			defer func() { _ = rToS.Close() }()
			rzSum, rzErr = engine.RunLocalRZ(gCtx, deps, engine.ZModemLocalRZRequest{
				Stdin:         sToR,
				Stdout:        rToS,
				DownloadDir:   dlDir,
				Config:        algebraic.Some(cfg),
				DisableRawTTY: true,
			})
			return nil
		})
		return nil
	})
	if szErr != nil || rzErr != nil {
		return fmt.Errorf("RunLocalSZ/RZ failed: sz=%w rz=%w", szErr, rzErr)
	}
	return verifyDSTReceivedBatch(deps.ScopedFS, dlDir, files, rzSum)
}

func planDSTWireBitFlips(rng *rand.Rand, totalBytes int64, burst bool) []dstBitFlipEvent {
	count := 1 + rng.IntN(3)
	flips := make([]dstBitFlipEvent, 0, count)
	span := max(totalBytes, 256)
	for i := range count {
		base := int64(80) + (span*int64(i+1))/int64(count+2)
		jitter := int64(rng.IntN(64))
		burstLen := 1
		if burst && i == 0 {
			burstLen = 2 + rng.IntN(6)
		}
		mask := byte(1 << uint(rng.IntN(8)))
		flips = append(flips, dstBitFlipEvent{
			offset: base + jitter,
			burst:  burstLen,
			mask:   mask,
		})
	}
	return flips
}

func verifyDSTReceivedBatch(
	scopedFS ports.ScopedRootFS,
	dlDir pathalg.LocalDir,
	files []dstWireFileSpec,
	rzSum engine.ZModemTransferSummary,
) error {
	if rzSum.FilesSucceeded != len(files) || len(rzSum.Files) != len(files) {
		return fmt.Errorf("file count mismatch: got=%d/%d want=%d", rzSum.FilesSucceeded, len(rzSum.Files), len(files))
	}
	for i, want := range files {
		gotRes := rzSum.Files[i]
		dig, ok := gotRes.Digest.Get()
		if !ok || dig != want.digest {
			return fmt.Errorf("file[%d] %s digest mismatch: got=%v(%v) want=%v", i, want.name, dig, ok, want.digest)
		}
		gotBytes, err := dstReadScopedFile(scopedFS, dlDir, want.name)
		if err != nil {
			return fmt.Errorf("read %s: %w", want.name, err)
		}
		if !bytes.Equal(gotBytes, want.payload) {
			return fmt.Errorf("file[%d] %s content mismatch: gotLen=%d wantLen=%d", i, want.name, len(gotBytes), len(want.payload))
		}
	}
	return nil
}

func runDSTWireAbortAndResumeChecks(
	deps engine.ZModemLocalStdioDeps,
	scopedFS *sim.SimScopedRootFS,
	readFS *sim.SimOperatorReadFS,
	seed uint64,
	prof dstWireProfile,
	rng *rand.Rand,
) error {
	payloadSize := 4096 + rng.IntN(20480)
	fullPayload := dstAdversarialPayload(rng, payloadSize)
	wantDigest := security.DigestFromSHA256(sha256.Sum256(fullPayload))

	resumeDir, err := pathalg.ParseLocalDir(fmt.Sprintf("/dst-resume/s%d", seed))
	if err != nil {
		return err
	}
	if err := scopedFS.EnsureRoot(resumeDir, 0o755); err != nil {
		return err
	}
	srcPath, err := pathalg.ParseLocalSourcePath(fmt.Sprintf("/src/resume_%d.bin", seed))
	if err != nil {
		return err
	}
	if err := readFS.PutFile(srcPath, fullPayload); err != nil {
		return err
	}
	fileName := fmt.Sprintf("resume_%d.bin", seed)

	// Step 1: Mid-transfer wire abort must fail closed and leave ZERO orphan .part files.
	if err := runDSTWireMidAbortZeroOrphan(deps, scopedFS, resumeDir, srcPath, fileName, payloadSize, prof, rng); err != nil {
		return err
	}

	// Step 2: Partial file with valid prefix -> ZCRC match resume -> exact full SHA-256.
	prefixLen := 1 + rng.IntN(payloadSize-1)
	if prof.resumeMode == 1 {
		if err := runDSTWireResumeMatch(deps, scopedFS, resumeDir, srcPath, fileName, fullPayload, wantDigest, prefixLen, prof, rng); err != nil {
			return err
		}
		return dstAssertNoOrphanPartFiles(scopedFS, resumeDir)
	}

	// Step 3: Corrupted partial file -> ZCRC mismatch must fail closed with ErrChecksum and preserve file untouched.
	if err := runDSTWireResumeCorruptMismatch(deps, scopedFS, resumeDir, srcPath, fileName, fullPayload, prefixLen, prof, rng); err != nil {
		return err
	}
	if err := dstAssertNoOrphanPartFiles(scopedFS, resumeDir); err != nil {
		return err
	}

	// Also verify valid resume right after replacing corrupt file with clean prefix.
	if err := runDSTWireResumeMatch(deps, scopedFS, resumeDir, srcPath, fileName, fullPayload, wantDigest, prefixLen, prof, rng); err != nil {
		return err
	}
	return dstAssertNoOrphanPartFiles(scopedFS, resumeDir)
}

func runDSTWireMidAbortZeroOrphan(
	deps engine.ZModemLocalStdioDeps,
	scopedFS *sim.SimScopedRootFS,
	resumeDir pathalg.LocalDir,
	srcPath pathalg.LocalSourcePath,
	fileName string,
	payloadSize int,
	prof dstWireProfile,
	rng *rand.Rand,
) error {
	cfg, err := buildDSTWireConfig(resumeDir, prof, domzmodem.OverwriteForce)
	if err != nil {
		return err
	}
	abortAt := int64(256 + rng.IntN(max(payloadSize/2, 256)))
	sToR := newDSTWirePipe(dstWirePipeOptions{
		maxFragBytes: prof.maxFragBytes,
		fragRNG:      newDSTPCGRand(rng.Uint64()),
		abortAtByte:  abortAt,
	})
	rToS := newDSTWirePipe(dstWirePipeOptions{
		maxFragBytes: prof.maxFragBytes,
		fragRNG:      newDSTPCGRand(rng.Uint64()),
		forceCRC16:   prof.useCRC16,
	})

	var rzErr error
	_ = conc.RunWait(context.Background(), func(wCtx context.Context, n *conc.Nursery) error {
		_ = n.Go(func(gCtx context.Context) error {
			defer func() { _ = sToR.Close(); _ = rToS.Close() }()
			_, _ = engine.RunLocalSZ(gCtx, deps, engine.ZModemLocalSZRequest{
				Stdin:         rToS,
				Stdout:        sToR,
				LocalFiles:    []pathalg.LocalSourcePath{srcPath},
				SymlinkPolicy: pathalg.SymlinkReject,
				Config:        algebraic.Some(cfg),
				DisableRawTTY: true,
			})
			return nil
		})
		_ = n.Go(func(gCtx context.Context) error {
			defer func() { _ = rToS.Close(); _ = sToR.Close() }()
			_, rzErr = engine.RunLocalRZ(gCtx, deps, engine.ZModemLocalRZRequest{
				Stdin:         sToR,
				Stdout:        rToS,
				DownloadDir:   resumeDir,
				Config:        algebraic.Some(cfg),
				DisableRawTTY: true,
			})
			return nil
		})
		return nil
	})
	if rzErr == nil {
		return errors.New("mid-transfer wire abort expected non-nil receiver error")
	}
	if err := dstAssertNoOrphanPartFiles(scopedFS, resumeDir); err != nil {
		return fmt.Errorf("after mid-transfer abort: %w", err)
	}
	if _, rErr := dstReadScopedFile(scopedFS, resumeDir, fileName); !errors.Is(rErr, ports.ErrNotFound) {
		return fmt.Errorf("aborted download must not commit target %s, got err=%w", fileName, rErr)
	}
	return nil
}

func runDSTWireResumeMatch(
	deps engine.ZModemLocalStdioDeps,
	scopedFS *sim.SimScopedRootFS,
	resumeDir pathalg.LocalDir,
	srcPath pathalg.LocalSourcePath,
	fileName string,
	fullPayload []byte,
	wantDigest security.Digest,
	prefixLen int,
	prof dstWireProfile,
	rng *rand.Rand,
) error {
	if err := dstWriteScopedFile(scopedFS, resumeDir, fileName, fullPayload[:prefixLen]); err != nil {
		return err
	}
	cfg, err := buildDSTWireConfig(resumeDir, prof, domzmodem.OverwriteResume)
	if err != nil {
		return err
	}
	var flips []dstBitFlipEvent
	tailLen := int64(len(fullPayload) - prefixLen)
	if prof.injectBitFlips && tailLen > 512 {
		flips = []dstBitFlipEvent{{
			offset: int64(128 + rng.IntN(int(min(tailLen/2, 2048)))),
			burst:  1,
			mask:   byte(1 << uint(rng.IntN(8))),
		}}
	}
	sToR := newDSTWirePipe(dstWirePipeOptions{
		maxFragBytes: prof.maxFragBytes,
		fragRNG:      newDSTPCGRand(rng.Uint64()),
		flips:        flips,
	})
	rToS := newDSTWirePipe(dstWirePipeOptions{
		maxFragBytes: prof.maxFragBytes,
		fragRNG:      newDSTPCGRand(rng.Uint64()),
		forceCRC16:   prof.useCRC16,
	})
	var szErr, rzErr error
	var rzSum engine.ZModemTransferSummary
	_ = conc.RunWait(context.Background(), func(wCtx context.Context, n *conc.Nursery) error {
		_ = n.Go(func(gCtx context.Context) error {
			defer func() { _ = sToR.Close() }()
			_, szErr = engine.RunLocalSZ(gCtx, deps, engine.ZModemLocalSZRequest{
				Stdin:         rToS,
				Stdout:        sToR,
				LocalFiles:    []pathalg.LocalSourcePath{srcPath},
				SymlinkPolicy: pathalg.SymlinkReject,
				Config:        algebraic.Some(cfg),
				DisableRawTTY: true,
			})
			return nil
		})
		_ = n.Go(func(gCtx context.Context) error {
			defer func() { _ = rToS.Close() }()
			rzSum, rzErr = engine.RunLocalRZ(gCtx, deps, engine.ZModemLocalRZRequest{
				Stdin:         sToR,
				Stdout:        rToS,
				DownloadDir:   resumeDir,
				Config:        algebraic.Some(cfg),
				DisableRawTTY: true,
			})
			return nil
		})
		return nil
	})
	if szErr != nil || rzErr != nil {
		return fmt.Errorf("resume match failed (prefix=%d total=%d crc16=%v): sz=%w rz=%w",
			prefixLen, len(fullPayload), prof.useCRC16, szErr, rzErr)
	}
	if len(rzSum.Files) != 1 || rzSum.Files[0].Status != uczmodem.FileStatusResumed || rzSum.Files[0].ResumedFrom != uint64(prefixLen) {
		return fmt.Errorf("resume summary mismatch: got=%+v wantResumedFrom=%d", rzSum.Files, prefixLen)
	}
	dig, ok := rzSum.Files[0].Digest.Get()
	if !ok || dig != wantDigest {
		return fmt.Errorf("resumed SHA-256 mismatch: got=%v(%v) want=%v", dig, ok, wantDigest)
	}
	gotBytes, err := dstReadScopedFile(scopedFS, resumeDir, fileName)
	if err != nil || !bytes.Equal(gotBytes, fullPayload) {
		return fmt.Errorf("resumed bytes mismatch: err=%w gotLen=%d wantLen=%d", err, len(gotBytes), len(fullPayload))
	}
	return nil
}

func runDSTWireResumeCorruptMismatch(
	deps engine.ZModemLocalStdioDeps,
	scopedFS *sim.SimScopedRootFS,
	resumeDir pathalg.LocalDir,
	srcPath pathalg.LocalSourcePath,
	fileName string,
	fullPayload []byte,
	prefixLen int,
	prof dstWireProfile,
	rng *rand.Rand,
) error {
	corruptPrefix := bytes.Clone(fullPayload[:prefixLen])
	flipIdx := rng.IntN(prefixLen)
	corruptPrefix[flipIdx] ^= 0x55
	if err := dstWriteScopedFile(scopedFS, resumeDir, fileName, corruptPrefix); err != nil {
		return err
	}
	cfg, err := buildDSTWireConfig(resumeDir, prof, domzmodem.OverwriteResume)
	if err != nil {
		return err
	}
	sToR := newDSTWirePipe(dstWirePipeOptions{
		maxFragBytes: prof.maxFragBytes,
		fragRNG:      newDSTPCGRand(rng.Uint64()),
	})
	rToS := newDSTWirePipe(dstWirePipeOptions{
		maxFragBytes: prof.maxFragBytes,
		fragRNG:      newDSTPCGRand(rng.Uint64()),
		forceCRC16:   prof.useCRC16,
	})
	var rzErr error
	_ = conc.RunWait(context.Background(), func(wCtx context.Context, n *conc.Nursery) error {
		_ = n.Go(func(gCtx context.Context) error {
			defer func() { _ = sToR.Close(); _ = rToS.Close() }()
			_, _ = engine.RunLocalSZ(gCtx, deps, engine.ZModemLocalSZRequest{
				Stdin:         rToS,
				Stdout:        sToR,
				LocalFiles:    []pathalg.LocalSourcePath{srcPath},
				SymlinkPolicy: pathalg.SymlinkReject,
				Config:        algebraic.Some(cfg),
				DisableRawTTY: true,
			})
			return nil
		})
		_ = n.Go(func(gCtx context.Context) error {
			defer func() { _ = rToS.Close(); _ = sToR.Close() }()
			_, rzErr = engine.RunLocalRZ(gCtx, deps, engine.ZModemLocalRZRequest{
				Stdin:         sToR,
				Stdout:        rToS,
				DownloadDir:   resumeDir,
				Config:        algebraic.Some(cfg),
				DisableRawTTY: true,
			})
			return nil
		})
		return nil
	})
	if !errors.Is(rzErr, domzmodem.ErrChecksum) {
		return fmt.Errorf("corrupted partial resume expected ErrChecksum, got %w", rzErr)
	}
	gotAfter, err := dstReadScopedFile(scopedFS, resumeDir, fileName)
	if err != nil || !bytes.Equal(gotAfter, corruptPrefix) {
		return fmt.Errorf("corrupted partial file mutated on ZCRC mismatch: err=%w len=%d/%d", err, len(gotAfter), len(corruptPrefix))
	}
	return nil
}

// =============================================================================
// Suite 2: Inline Three-Stage Relay & Concurrency Interleaving DST
// =============================================================================

func TestDST_ZModem_InlineRelayPhaseHandoverAndFaults(t *testing.T) {
	defer goleak.VerifyNone(t)
	seeds := resolveZModemDSTSeeds(t, 202632000, 192, 202632022, 202632046, 202632164)
	runEngineSeedsInBubbles(t, seeds, func(seed uint64) error {
		return runDSTInlineRelaySeed(seed)
	})
}

type dstInlineStepKind uint8

const (
	dstInlineStepSZAcceptMix dstInlineStepKind = iota
	dstInlineStepSZConflict
	dstInlineStepSZRemoteAbortMidPrompt
	dstInlineStepRZUploadHeartbeats
	dstInlineStepRZPickerCancel
	dstInlineStepRZRemoteAbortMidPick
	dstInlineStepRZRemoteEOFMidPick
	dstInlineStepMidTransferCtrlC
	dstInlineStepCount
)

type dstInlineSeedContext struct {
	seed       uint64
	rng        *rand.Rand
	simRNG     *sim.SeededRand
	clk        *sim.SynctestClock
	dlDir      pathalg.LocalDir
	remoteDir  pathalg.LocalDir
	scopedFS   *sim.SimScopedRootFS
	readFS     *sim.SimOperatorReadFS
	remoteFS   *sim.SimScopedRootFS
	remoteRead *sim.SimOperatorReadFS
	termPort   *dstStrictTermPort
	inter      *dstInlineInteraction
	picker     *dstInlinePicker
	tracker    *dstStdinOwnershipTracker

	mu                  sync.Mutex
	expectedTermMarkers []string
	expectedStderrLines []string
	emittedStderrLines  []string
	expectedFiles       map[string][]byte
	expectedRemoteFiles map[string][]byte
	remoteAbortChecks   []dstRemoteAbortCheck
	promptUnblocked     atomic.Int32
	pickerUnblocked     atomic.Int32
	ctrlCTriggered      atomic.Bool
}

type dstRemoteAbortCheck struct {
	label         string
	remoteInStart int
	remoteInEnd   int
}

func (c *dstInlineSeedContext) expectMarker(m string) {
	c.mu.Lock()
	c.expectedTermMarkers = append(c.expectedTermMarkers, m)
	c.mu.Unlock()
}

func (c *dstInlineSeedContext) expectStderr(line string, required bool) {
	c.mu.Lock()
	c.emittedStderrLines = append(c.emittedStderrLines, line)
	if required {
		c.expectedStderrLines = append(c.expectedStderrLines, line)
	}
	c.mu.Unlock()
}

func (c *dstInlineSeedContext) expectDownload(name string, data []byte) {
	c.mu.Lock()
	c.expectedFiles[name] = bytes.Clone(data)
	c.mu.Unlock()
}

func (c *dstInlineSeedContext) expectRemoteUpload(name string, data []byte) {
	c.mu.Lock()
	c.expectedRemoteFiles[name] = bytes.Clone(data)
	c.mu.Unlock()
}

func (c *dstInlineSeedContext) recordAbortCheck(label string, startOff, endOff int) {
	c.mu.Lock()
	c.remoteAbortChecks = append(c.remoteAbortChecks, dstRemoteAbortCheck{
		label:         label,
		remoteInStart: startOff,
		remoteInEnd:   endOff,
	})
	c.mu.Unlock()
}

func runDSTInlineRelaySeed(seed uint64) error {
	rng := newDSTPCGRand(seed)
	simRNG := sim.NewSeededRand(seed)
	clk := sim.NewSynctestClock()

	dlDir, err := pathalg.ParseLocalDir(fmt.Sprintf("/inline-dl/s%d", seed))
	if err != nil {
		return err
	}
	remoteDir, err := pathalg.ParseLocalDir(fmt.Sprintf("/inline-rem/s%d", seed))
	if err != nil {
		return err
	}
	cfgSpec := domzmodem.DefaultConfigSpec()
	cfgSpec.DownloadDir = algebraic.Some(dlDir)
	cfgSpec.ConfirmDownload = true
	cfgSpec.Overwrite = domzmodem.OverwriteAsk
	cfgSpec.EscapeCtrlChars = rng.IntN(2) == 0
	zmCfg, err := domzmodem.NewConfig(cfgSpec)
	if err != nil {
		return err
	}

	tracker := &dstStdinOwnershipTracker{}
	termPort := newDSTStrictTermPort(tracker)
	inter := &dstInlineInteraction{tracker: tracker}
	picker := &dstInlinePicker{tracker: tracker}
	steps := buildDSTInlineStepSequence(seed, rng)

	sc := &dstInlineSeedContext{
		seed:                seed,
		rng:                 rng,
		simRNG:              simRNG,
		clk:                 clk,
		dlDir:               dlDir,
		remoteDir:           remoteDir,
		remoteFS:            sim.NewSimScopedRootFS(clk),
		remoteRead:          sim.NewSimOperatorReadFS(),
		termPort:            termPort,
		inter:               inter,
		picker:              picker,
		tracker:             tracker,
		expectedFiles:       make(map[string][]byte),
		expectedRemoteFiles: make(map[string][]byte),
	}
	if err := sc.remoteFS.EnsureRoot(remoteDir, 0o755); err != nil {
		return err
	}

	fragCap := []int{17, 64, 512, 4096}[rng.IntN(4)]
	dialer := &dstZModemDialer{
		inOpts:   dstWirePipeOptions{recordWrites: true},
		outOpts:  dstWirePipeOptions{maxFragBytes: fragCap, fragRNG: newDSTPCGRand(rng.Uint64())},
		plainOut: rng.IntN(2) == 0,
		run: func(rCtx context.Context, _ string, remoteIn, remoteOut, remoteErr *dstWirePipe) int32 {
			sc.runRemoteSessionScript(rCtx, steps, remoteIn, remoteOut, remoteErr)
			return 0
		},
	}

	auditClust, _, _, _, scopedFS, readFS, _, sessSvc, cleanup, err := dstNewZModemSessionStack(
		clk, simRNG, gate.PolicyProfileDirectOperator, dialer, termPort, inter, picker, zmCfg, security.RiskDangerous,
	)
	if err != nil {
		return err
	}
	defer cleanup()
	sc.scopedFS = scopedFS
	sc.readFS = readFS
	if err := scopedFS.EnsureRoot(dlDir, 0o755); err != nil {
		return err
	}

	targetPlan, err := dstBuildTargetPlan("198.51.100.41")
	if err != nil {
		return err
	}
	out, runErr := sessSvc.Interactive(context.Background(), ucsess.InteractiveRequest{
		Plan:   targetPlan,
		NodeID: "zm-dst-node",
	})
	if runErr != nil {
		return fmt.Errorf("Interactive(steps=%v) failed: %w", steps, runErr)
	}
	if out == nil || !out.IsValid() {
		return fmt.Errorf("invalid outcome: %#v", out)
	}
	if oc, ok := out.(*execution.OutcomeCompleted); ok && !oc.Succeeded() {
		return fmt.Errorf("unexpected non-zero exit (escape disconnect on \\r~.?): %+v", oc)
	}
	return verifyDSTInlineInvariants(sc, dialer, auditClust, steps)
}

func buildDSTInlineStepSequence(seed uint64, rng *rand.Rand) []dstInlineStepKind {
	primary := dstInlineStepKind(seed % uint64(dstInlineStepCount))
	steps := []dstInlineStepKind{primary}
	if primary == dstInlineStepRZRemoteEOFMidPick {
		return steps
	}
	// Optionally chain a second non-terminal ZMODEM phase inside the same persistent SSH session.
	if rng.IntN(2) == 0 {
		candidates := []dstInlineStepKind{
			dstInlineStepSZAcceptMix,
			dstInlineStepSZConflict,
			dstInlineStepRZUploadHeartbeats,
			dstInlineStepRZPickerCancel,
		}
		steps = append(steps, candidates[rng.IntN(len(candidates))])
	}
	return steps
}

func (c *dstInlineSeedContext) runRemoteSessionScript(
	ctx context.Context,
	steps []dstInlineStepKind,
	remoteIn, remoteOut, remoteErr *dstWirePipe,
) {
	endedEOF := false
	for idx, step := range steps {
		preMarker := fmt.Sprintf("PRE-BURST-%d-%d", c.seed, idx)
		errMarker := fmt.Sprintf("STDERR-%d-%d", c.seed, idx)
		c.expectMarker(preMarker)
		c.expectStderr(errMarker, true)
		_, _ = io.WriteString(remoteErr, errMarker+"\r\n")

		// Occasionally emit a partial '*' sniff false alarm before the real trigger.
		if c.rng.IntN(3) == 0 {
			falseAlarm := fmt.Sprintf("STAR*%d ", idx)
			c.expectMarker(falseAlarm)
			_, _ = io.WriteString(remoteOut, falseAlarm)
		}

		eof := c.executeRemoteStep(ctx, idx, step, preMarker, remoteIn, remoteOut)
		if eof {
			endedEOF = true
			break
		}
	}
	if !endedEOF {
		postPrompt := fmt.Sprintf("POST-ZFIN-SHELL-%d$ ", c.seed)
		postErr := fmt.Sprintf("POST-ZFIN-STDERR-%d", c.seed)
		c.expectMarker(postPrompt)
		c.expectStderr(postErr, true)
		_, _ = io.WriteString(remoteOut, "\r\n"+postPrompt)
		_, _ = io.WriteString(remoteErr, postErr+"\r\n")
	}
}

func (c *dstInlineSeedContext) executeRemoteStep(
	ctx context.Context,
	idx int,
	step dstInlineStepKind,
	preMarker string,
	remoteIn, remoteOut *dstWirePipe,
) bool {
	switch step {
	case dstInlineStepSZAcceptMix:
		c.runStepSZAcceptMix(ctx, idx, preMarker, remoteIn, remoteOut)
	case dstInlineStepSZConflict:
		c.runStepSZConflict(ctx, idx, preMarker, remoteIn, remoteOut)
	case dstInlineStepSZRemoteAbortMidPrompt:
		c.runStepSZRemoteAbortMidPrompt(ctx, idx, preMarker, remoteIn, remoteOut)
	case dstInlineStepRZUploadHeartbeats:
		c.runStepRZUploadHeartbeats(ctx, idx, preMarker, remoteIn, remoteOut)
	case dstInlineStepRZPickerCancel:
		c.runStepRZPickerCancel(ctx, idx, preMarker, remoteIn, remoteOut)
	case dstInlineStepRZRemoteAbortMidPick:
		c.runStepRZRemoteAbortMidPick(ctx, idx, preMarker, remoteIn, remoteOut)
	case dstInlineStepRZRemoteEOFMidPick:
		c.runStepRZRemoteEOFMidPick(ctx, idx, preMarker, remoteOut)
		return true
	case dstInlineStepMidTransferCtrlC:
		c.runStepMidTransferCtrlC(ctx, idx, preMarker, remoteIn, remoteOut)
	}
	return false
}

func (c *dstInlineSeedContext) runStepSZAcceptMix(ctx context.Context, idx int, preMarker string, remoteIn, remoteOut *dstWirePipe) {
	fileCount := 1 + c.rng.IntN(3)
	paths := make([]pathalg.LocalSourcePath, 0, fileCount)
	payloads := make([][]byte, 0, fileCount)
	names := make([]string, 0, fileCount)
	for i := range fileCount {
		name := fmt.Sprintf("dl_%d_%d.bin", idx, i)
		data := dstAdversarialPayload(c.rng, 64+c.rng.IntN(4096))
		src, _ := pathalg.ParseLocalSourcePath("/rem/" + name)
		_ = c.remoteRead.PutFile(src, data)
		paths = append(paths, src)
		payloads = append(payloads, data)
		names = append(names, name)
	}

	acceptAllMode := c.rng.IntN(3) == 0
	var promptIdx atomic.Int32
	c.inter.SetHandler(func(_ context.Context, _ ports.TextPromptRequest) (string, error) {
		k := int(promptIdx.Add(1) - 1)
		if acceptAllMode && k == 0 {
			for j := range names {
				c.expectDownload(names[j], payloads[j])
			}
			return "a", nil
		}
		if k < len(names) && (k == 0 || c.rng.IntN(2) == 0) {
			c.expectDownload(names[k], payloads[k])
			return "y", nil
		}
		return "n", nil
	})

	// Emit pre-trigger text and initial ZRQINIT in the exact same write burst.
	_, _ = remoteOut.Write(append([]byte(preMarker+"\r\n"), dstZRQInitBytes()...))
	_, _ = engine.RunLocalSZ(ctx, engine.ZModemLocalStdioDeps{
		OperatorReadFS: c.remoteRead,
		Clock:          c.clk,
		Entropy:        c.simRNG.Fork(),
	}, engine.ZModemLocalSZRequest{
		Stdin:         remoteIn,
		Stdout:        remoteOut,
		LocalFiles:    paths,
		SymlinkPolicy: pathalg.SymlinkReject,
		DisableRawTTY: true,
	})
}

func (c *dstInlineSeedContext) runStepSZConflict(ctx context.Context, idx int, preMarker string, remoteIn, remoteOut *dstWirePipe) {
	name := fmt.Sprintf("conflict_%d.bin", idx)
	fullData := dstAdversarialPayload(c.rng, 2048+c.rng.IntN(4096))
	src, _ := pathalg.ParseLocalSourcePath("/rem/" + name)
	_ = c.remoteRead.PutFile(src, fullData)

	variant := c.rng.IntN(4) // 0=overwrite, 1=rename, 2=resume, 3=skip
	existing := []byte("old-existing-content")
	if variant == 2 {
		existing = bytes.Clone(fullData[:512])
	}
	_ = dstWriteScopedFile(c.scopedFS, c.dlDir, name, existing)

	var callNum atomic.Int32
	c.inter.SetHandler(func(_ context.Context, _ ports.TextPromptRequest) (string, error) {
		if callNum.Add(1) == 1 {
			return "y", nil
		}
		switch variant {
		case 0:
			c.expectDownload(name, fullData)
			return "o", nil
		case 1:
			c.expectDownload(name, existing)
			c.expectDownload(fmt.Sprintf("conflict_%d (1).bin", idx), fullData)
			return "r", nil
		case 2:
			c.expectDownload(name, fullData)
			return "u", nil
		default:
			c.expectDownload(name, existing)
			return "s", nil
		}
	})

	_, _ = remoteOut.Write(append([]byte(preMarker+"\r\n"), dstZRQInitBytes()...))
	_, _ = engine.RunLocalSZ(ctx, engine.ZModemLocalStdioDeps{
		OperatorReadFS: c.remoteRead,
		Clock:          c.clk,
		Entropy:        c.simRNG.Fork(),
	}, engine.ZModemLocalSZRequest{
		Stdin:         remoteIn,
		Stdout:        remoteOut,
		LocalFiles:    []pathalg.LocalSourcePath{src},
		SymlinkPolicy: pathalg.SymlinkReject,
		DisableRawTTY: true,
	})
}

func (c *dstInlineSeedContext) runStepSZRemoteAbortMidPrompt(ctx context.Context, idx int, preMarker string, remoteIn, remoteOut *dstWirePipe) {
	entered := make(chan struct{})
	c.inter.SetHandler(func(pCtx context.Context, _ ports.TextPromptRequest) (string, error) {
		close(entered)
		<-pCtx.Done()
		c.promptUnblocked.Add(1)
		return "", pCtx.Err()
	})

	_, _ = remoteOut.Write(append([]byte(preMarker+"\r\n"), dstZRQInitBytes()...))
	// Wait for receiver's ZRINIT header (at least 18 bytes) on remoteIn.
	buf := make([]byte, 64)
	if _, err := remoteIn.ReadContext(ctx, buf); err != nil {
		return
	}
	// Send ZFILE offer to open the interactive download confirm prompt.
	_, _ = remoteOut.Write(dstEncodeHostileZFileFrame(fmt.Sprintf("aborted_%d.bin", idx), 1024))
	select {
	case <-entered:
	case <-ctx.Done():
		return
	}
	// Record remoteIn offset right before remote sends 5xCAN; wait until post-abort
	// shell prompt is rendered before snapshotting end offset so any subsequent step
	// doesn't pollute this abort's zero-CAN/BS assertion window.
	snapOff := remoteIn.WriteLogLen()
	afterMarker := fmt.Sprintf("AFTER-SZ-REMOTE-ABORT-%d-%d$ ", c.seed, idx)
	c.expectMarker(afterMarker)
	markerSeen := make(chan struct{})
	var seenOnce sync.Once
	c.termPort.SetOnWrite(func(_ int32, _ []byte) {
		if strings.Contains(c.termPort.Output(), afterMarker) {
			seenOnce.Do(func() { close(markerSeen) })
		}
	})
	defer c.termPort.SetOnWrite(nil)
	_, _ = remoteOut.Write(dstCancelSequence())
	_, _ = io.WriteString(remoteOut, afterMarker)
	select {
	case <-markerSeen:
	case <-ctx.Done():
	}
	c.recordAbortCheck(fmt.Sprintf("sz_mid_prompt_%d", idx), snapOff, remoteIn.WriteLogLen())
}

func (c *dstInlineSeedContext) runStepRZUploadHeartbeats(ctx context.Context, idx int, preMarker string, remoteIn, remoteOut *dstWirePipe) {
	fileCount := 1 + c.rng.IntN(2)
	paths := make([]pathalg.LocalSourcePath, 0, fileCount)
	for i := range fileCount {
		name := fmt.Sprintf("up_%d_%d.bin", idx, i)
		// Embed \r~. explicitly to guarantee zero escape disconnects during upload.
		data := append([]byte("\r~.\r\n"), dstAdversarialPayload(c.rng, 128+c.rng.IntN(4096))...)
		src, _ := pathalg.ParseLocalSourcePath("/local/" + name)
		_ = c.readFS.PutFile(src, data)
		paths = append(paths, src)
		c.expectRemoteUpload(name, data)
	}

	pickerEntered := make(chan struct{})
	heartbeatsSent := make(chan struct{})
	c.picker.SetHandler(func(pCtx context.Context, _ ports.FilePickerRequest) (ports.FilePickerResult, error) {
		close(pickerEntered)
		select {
		case <-heartbeatsSent:
		case <-pCtx.Done():
			return algebraic.Zero[ports.FilePickerResult](), pCtx.Err()
		}
		return ports.NewFilePickerResult(ports.FilePickerResultSpec{
			Backend: ports.FilePickerBackendPrompt,
			Paths:   paths,
		})
	})

	_, _ = remoteOut.Write(append([]byte(preMarker+"\r\n"), dstZRInitBytes(0, true)...))
	select {
	case <-pickerEntered:
	case <-ctx.Done():
		return
	}
	// Send 1..3 repeated ZRINIT heartbeats while operator is picking files.
	hbCount := 1 + c.rng.IntN(3)
	for range hbCount {
		_, _ = remoteOut.Write(dstZRInitBytes(0, true))
	}
	close(heartbeatsSent)

	remCfgSpec := domzmodem.DefaultConfigSpec()
	remCfgSpec.DownloadDir = algebraic.Some(c.remoteDir)
	remCfgSpec.ConfirmDownload = false
	remCfgSpec.Overwrite = domzmodem.OverwriteForce
	remCfg, _ := domzmodem.NewConfig(remCfgSpec)
	_, _ = engine.RunLocalRZ(ctx, engine.ZModemLocalStdioDeps{
		ScopedFS: c.remoteFS,
		Clock:    c.clk,
		Entropy:  c.simRNG.Fork(),
	}, engine.ZModemLocalRZRequest{
		Stdin:         remoteIn,
		Stdout:        remoteOut,
		DownloadDir:   c.remoteDir,
		Config:        algebraic.Some(remCfg),
		DisableRawTTY: true,
	})
}

func (c *dstInlineSeedContext) runStepRZPickerCancel(ctx context.Context, idx int, preMarker string, remoteIn, remoteOut *dstWirePipe) {
	c.picker.SetHandler(func(context.Context, ports.FilePickerRequest) (ports.FilePickerResult, error) {
		return algebraic.Zero[ports.FilePickerResult](), ports.ErrInteractionCanceled
	})
	_, _ = remoteOut.Write(append([]byte(preMarker+"\r\n"), dstZRInitBytes(0, true)...))
	// Read client's 8xCAN cancel bytes from remoteIn.
	readCancelBytes(ctx, remoteIn)
	// Echo cancel noise followed by a live shell prompt.
	_, _ = remoteOut.Write([]byte{dstZModemCAN, dstZModemBS, 0x00})
	afterMarker := fmt.Sprintf("AFTER-PICK-CANCEL-%d-%d$ ", c.seed, idx)
	c.expectMarker(afterMarker)
	_, _ = io.WriteString(remoteOut, afterMarker)
}

func (c *dstInlineSeedContext) runStepRZRemoteAbortMidPick(ctx context.Context, idx int, preMarker string, remoteIn, remoteOut *dstWirePipe) {
	pickerEntered := make(chan struct{})
	c.picker.SetHandler(func(pCtx context.Context, _ ports.FilePickerRequest) (ports.FilePickerResult, error) {
		close(pickerEntered)
		<-pCtx.Done()
		c.pickerUnblocked.Add(1)
		return algebraic.Zero[ports.FilePickerResult](), pCtx.Err()
	})
	_, _ = remoteOut.Write(append([]byte(preMarker+"\r\n"), dstZRInitBytes(0, true)...))
	select {
	case <-pickerEntered:
	case <-ctx.Done():
		return
	}
	snapOff := remoteIn.WriteLogLen()
	afterMarker := fmt.Sprintf("AFTER-RZ-REMOTE-ABORT-%d-%d$ ", c.seed, idx)
	c.expectMarker(afterMarker)
	markerSeen := make(chan struct{})
	var seenOnce sync.Once
	c.termPort.SetOnWrite(func(_ int32, _ []byte) {
		if strings.Contains(c.termPort.Output(), afterMarker) {
			seenOnce.Do(func() { close(markerSeen) })
		}
	})
	defer c.termPort.SetOnWrite(nil)
	_, _ = remoteOut.Write(dstCancelSequence())
	_, _ = io.WriteString(remoteOut, afterMarker)
	select {
	case <-markerSeen:
	case <-ctx.Done():
	}
	c.recordAbortCheck(fmt.Sprintf("rz_mid_pick_%d", idx), snapOff, remoteIn.WriteLogLen())
}

func (c *dstInlineSeedContext) runStepRZRemoteEOFMidPick(ctx context.Context, _ int, preMarker string, remoteOut *dstWirePipe) {
	pickerEntered := make(chan struct{})
	c.picker.SetHandler(func(pCtx context.Context, _ ports.FilePickerRequest) (ports.FilePickerResult, error) {
		close(pickerEntered)
		<-pCtx.Done()
		c.pickerUnblocked.Add(1)
		return algebraic.Zero[ports.FilePickerResult](), pCtx.Err()
	})
	_, _ = remoteOut.Write(append([]byte(preMarker+"\r\n"), dstZRInitBytes(0, true)...))
	select {
	case <-pickerEntered:
	case <-ctx.Done():
		return
	}
	_ = remoteOut.Close()
}

func (c *dstInlineSeedContext) runStepMidTransferCtrlC(ctx context.Context, idx int, preMarker string, remoteIn, remoteOut *dstWirePipe) {
	name := fmt.Sprintf("ctrlc_%d.bin", idx)
	bigPayload := dstAdversarialPayload(c.rng, 32<<10)
	src, _ := pathalg.ParseLocalSourcePath("/rem/" + name)
	_ = c.remoteRead.PutFile(src, bigPayload)

	var activeRawEntry atomic.Int32
	c.inter.SetHandler(func(context.Context, ports.TextPromptRequest) (string, error) {
		// Confirm prompt executes in cooked mode strictly after NormalRelay exits
		// WithRawTerminal and before ActiveTransfer enters it, so rawEntries+1 is exact.
		activeRawEntry.Store(c.tracker.rawEntries.Load() + 1)
		return "y", nil
	})

	// Throttle remoteOut after first data chunks until ActiveTransfer exits on Ctrl+C,
	// making mid-transfer Ctrl+C 100% deterministic under synctest without deadlocking
	// when slowOut.onPause fires before SetOnWrite.
	ctrlCRelease := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(ctrlCRelease) }) }
	defer release()

	var pushOnce sync.Once
	triggerCtrlC := func() {
		pushOnce.Do(func() {
			c.ctrlCTriggered.Store(true)
			c.termPort.PushKey([]byte{0x03})
		})
	}

	// Alternate between early terminal-write Ctrl+C and gate-pause Ctrl+C so DST deterministically
	// exercises both interleavings (including onPause firing before any ActiveTransfer write).
	if c.rng.IntN(2) == 0 {
		c.termPort.SetOnWrite(func(rawEntry int32, _ []byte) {
			if target := activeRawEntry.Load(); target > 0 && rawEntry == target {
				triggerCtrlC()
			}
		})
		defer c.termPort.SetOnWrite(nil)
	}

	c.termPort.SetOnRawExit(func(rawEntry int32) {
		if target := activeRawEntry.Load(); target > 0 && rawEntry >= target {
			release()
		}
	})
	defer c.termPort.SetOnRawExit(nil)

	slowOut := &dstGateWriter{
		ctx:        ctx,
		inner:      remoteOut,
		pauseAfter: 4096,
		onPause:    triggerCtrlC,
		release:    ctrlCRelease,
	}

	szCfgSpec := domzmodem.DefaultConfigSpec()
	szCfgSpec.WindowSize = 2048
	szCfgSpec.BlockSize = 1024
	szCfg, _ := domzmodem.NewConfig(szCfgSpec)

	_, _ = remoteOut.Write(append([]byte(preMarker+"\r\n"), dstZRQInitBytes()...))
	_, _ = engine.RunLocalSZ(ctx, engine.ZModemLocalStdioDeps{
		OperatorReadFS: c.remoteRead,
		Clock:          c.clk,
		Entropy:        c.simRNG.Fork(),
	}, engine.ZModemLocalSZRequest{
		Stdin:         remoteIn,
		Stdout:        slowOut,
		LocalFiles:    []pathalg.LocalSourcePath{src},
		SymlinkPolicy: pathalg.SymlinkReject,
		Config:        algebraic.Some(szCfg),
		DisableRawTTY: true,
	})
	release()
	_, _ = remoteOut.Write([]byte{dstZModemCAN, dstZModemBS})
	afterMarker := fmt.Sprintf("AFTER-CTRLC-%d-%d$ ", c.seed, idx)
	c.expectMarker(afterMarker)
	_, _ = io.WriteString(remoteOut, afterMarker)
}

type dstGateWriter struct {
	ctx        context.Context
	inner      io.Writer
	pauseAfter int
	written    int
	paused     bool
	onPause    func()
	release    <-chan struct{}
}

func (w *dstGateWriter) Write(p []byte) (int, error) {
	n, err := w.inner.Write(p)
	w.written += n
	if !w.paused && w.written >= w.pauseAfter {
		w.paused = true
		if w.onPause != nil {
			w.onPause()
		}
		select {
		case <-w.release:
		case <-w.ctx.Done():
			return n, w.ctx.Err()
		}
	}
	return n, err
}

func readCancelBytes(ctx context.Context, r *dstWirePipe) {
	buf := make([]byte, 64)
	cans := 0
	for cans < 5 {
		n, err := r.ReadContext(ctx, buf)
		for _, b := range buf[:n] {
			if b == dstZModemCAN {
				cans++
			}
		}
		if err != nil {
			return
		}
	}
}

func verifyDSTInlineInvariants(
	sc *dstInlineSeedContext,
	dialer *dstZModemDialer,
	auditClust *sim.SimAuditCluster,
	steps []dstInlineStepKind,
) error {
	if err := verifyDSTInlineOwnershipAndAbortInject(sc, dialer); err != nil {
		return err
	}
	if err := verifyDSTInlineTermMarkers(sc, steps); err != nil {
		return err
	}
	if err := verifyDSTInlineFilesAndParts(sc); err != nil {
		return err
	}
	if err := verifyInlineAbortStepCounters(sc, steps); err != nil {
		return err
	}
	if err := checkAuditZeroOrphan(auditClust.Entries()); err != nil {
		return err
	}
	if pending := sc.clk.PendingTimers(); pending != 0 {
		return fmt.Errorf("pending timers leaked after inline DST: %d", pending)
	}
	return nil
}

func verifyDSTInlineOwnershipAndAbortInject(sc *dstInlineSeedContext, dialer *dstZModemDialer) error {
	if sc.tracker.inRawMode.Load() {
		return errors.New("terminal left stuck in raw mode on session exit")
	}
	if sc.tracker.cookedViol.Load() {
		return errors.New("stdin read occurred in wrong terminal raw/cooked phase")
	}
	if maxIn := sc.tracker.maxConcurrent.Load(); maxIn > 1 {
		return fmt.Errorf("concurrent stdin readers detected: max=%d", maxIn)
	}
	sess := dialer.LastSession()
	if sess == nil {
		return nil
	}
	if maxOut := sess.outP.MaxConcurrentReaders(); maxOut > 1 {
		return fmt.Errorf("concurrent remoteOut readers detected: max=%d", maxOut)
	}
	for _, chk := range sc.remoteAbortChecks {
		window := sess.inP.WriteLogRange(chk.remoteInStart, chk.remoteInEnd)
		if bytes.ContainsAny(window, string([]byte{dstZModemCAN, dstZModemBS})) {
			return fmt.Errorf("remote abort %s leaked CAN/BS into live remote shell: %x", chk.label, window)
		}
	}
	return nil
}

func verifyDSTInlineTermMarkers(sc *dstInlineSeedContext, steps []dstInlineStepKind) error {
	termOut := sc.termPort.Output()
	for _, errLine := range sc.expectedStderrLines {
		if !strings.Contains(termOut, errLine) {
			return fmt.Errorf("dropped stderr marker %q (steps=%v); termOut=%q", errLine, steps, termOut)
		}
	}
	stdoutOnly := termOut
	for _, errLine := range sc.emittedStderrLines {
		stdoutOnly = strings.ReplaceAll(stdoutOnly, errLine+"\r\n", "")
		stdoutOnly = strings.ReplaceAll(stdoutOnly, errLine, "")
	}
	for _, marker := range sc.expectedTermMarkers {
		if !strings.Contains(stdoutOnly, marker) {
			return fmt.Errorf("dropped shell marker %q (steps=%v); stdoutOnly=%q termOut=%q", marker, steps, stdoutOnly, termOut)
		}
	}
	return nil
}

func verifyDSTInlineFilesAndParts(sc *dstInlineSeedContext) error {
	for name, want := range sc.expectedFiles {
		got, err := dstReadScopedFile(sc.scopedFS, sc.dlDir, name)
		if err != nil || !bytes.Equal(got, want) {
			return fmt.Errorf("downloaded %s mismatch: err=%w gotLen=%d wantLen=%d", name, err, len(got), len(want))
		}
	}
	for name, want := range sc.expectedRemoteFiles {
		got, err := dstReadScopedFile(sc.remoteFS, sc.remoteDir, name)
		if err != nil || !bytes.Equal(got, want) {
			return fmt.Errorf("uploaded %s mismatch (\\r~. payload intact check): err=%w gotLen=%d wantLen=%d", name, err, len(got), len(want))
		}
	}
	if err := dstAssertNoOrphanPartFiles(sc.scopedFS, sc.dlDir); err != nil {
		return err
	}
	return dstAssertNoOrphanPartFiles(sc.remoteFS, sc.remoteDir)
}

func verifyInlineAbortStepCounters(sc *dstInlineSeedContext, steps []dstInlineStepKind) error {
	for _, s := range steps {
		switch s {
		case dstInlineStepSZRemoteAbortMidPrompt:
			if sc.promptUnblocked.Load() == 0 {
				return errors.New("expected remote 5xCAN to unblock download confirm prompt")
			}
		case dstInlineStepRZRemoteAbortMidPick, dstInlineStepRZRemoteEOFMidPick:
			if sc.pickerUnblocked.Load() == 0 {
				return errors.New("expected remote 5xCAN/EOF to unblock upload file picker")
			}
		case dstInlineStepMidTransferCtrlC:
			if !sc.ctrlCTriggered.Load() {
				return errors.New("expected mid-transfer Ctrl+C trigger to fire")
			}
		}
	}
	return nil
}

// =============================================================================
// Suite 3: Gate Audit Fault Halt & Adversarial Path / Isolation DST
// =============================================================================

func TestDST_ZModem_AuditFaultHaltAndPathAdversarial(t *testing.T) {
	defer goleak.VerifyNone(t)
	seeds := resolveZModemDSTSeeds(t, 202633000, 192)
	runEngineSeedsInBubbles(t, seeds, func(seed uint64) error {
		return runDSTAuditAndAdversarialSeed(seed)
	})
}

func runDSTAuditAndAdversarialSeed(seed uint64) error {
	rng := newDSTPCGRand(seed)
	simRNG := sim.NewSeededRand(seed)
	clk := sim.NewSynctestClock()

	// 1. Hostile remote filename matrix (direct sanitization + wire ZFILE attack + symlink escape).
	if err := runDSTHostileFilenamesAndSymlinks(seed, rng, simRNG, clk); err != nil {
		return fmt.Errorf("hostile path/symlink check: %w", err)
	}

	// 2. strict_agent & MCP isolation checks.
	if err := runDSTStrictAgentAndMCPIsolation(seed, rng, simRNG, clk); err != nil {
		return fmt.Errorf("strict_agent/MCP isolation check: %w", err)
	}

	// 3. Fault-injected ErrAuditPostWrite / Gate.Halt mid-batch (both RecvRemote/SendRemote AND inline zrelay).
	switch seed % 3 {
	case 0:
		if err := runDSTRemoteRecvAuditPostWriteMidBatch(seed, rng, simRNG, clk); err != nil {
			return fmt.Errorf("remote recv audit fault mid-batch: %w", err)
		}
	case 1:
		if err := runDSTRemoteSendAuditPostWriteMidBatch(seed, rng, simRNG, clk); err != nil {
			return fmt.Errorf("remote send audit fault mid-batch: %w", err)
		}
	default:
		if err := runDSTInlineAuditPostWriteMidBatch(seed, rng, simRNG, clk); err != nil {
			return fmt.Errorf("inline relay audit fault mid-batch: %w", err)
		}
	}
	if pending := clk.PendingTimers(); pending != 0 {
		return fmt.Errorf("pending timers leaked after audit/adversarial DST: %d", pending)
	}
	return nil
}

func dstHostileFilenameCorpus(rng *rand.Rand) []string {
	pool := []string{
		"../escape.txt",
		"../../etc/passwd",
		`..\win\escape.txt`,
		"a/../../b",
		"/etc/passwd",
		`\Windows\System32\cmd.exe`,
		".",
		"..",
		"sub/dir/file.txt",
		`C:\evil.exe`,
		"C:evil.exe",
		"foo\x01bar.txt",
		"bell\x07file.bin",
		"line\nbreak.txt",
		"cr\rreturn.txt",
		"\x1b[31mred\x1b[0m.txt",
		"\x1b]0;pwned\x07title.bin",
		"csi\u009b2J.txt",
		"invoice\u202egnp.exe",
		"rlo\u202afile.sh",
		"isolate\u2066x\u2069.dat",
		"CON",
		"PRN.txt",
		"AUX.log",
		"NUL.tar.gz",
		fmt.Sprintf("COM%d", 1+rng.IntN(9)),
		fmt.Sprintf("LPT%d.txt", 1+rng.IntN(9)),
		"trailing.",
		"trailing ",
		"bad:colon.txt",
		"bad*star.txt",
		"bad?quest.txt",
		"bad<lt>.txt",
		"bad|pipe.txt",
		strings.Repeat("x", 256),
		"\xff\xfeinvalid.bin",
	}
	// Pick 6 deterministic randomized entries per seed.
	out := make([]string, 0, 6)
	for range 6 {
		out = append(out, pool[rng.IntN(len(pool))])
	}
	return out
}

func runDSTHostileFilenamesAndSymlinks(seed uint64, rng *rand.Rand, simRNG *sim.SeededRand, clk *sim.SynctestClock) error {
	scopedFS := sim.NewSimScopedRootFS(clk)
	dlDir, _ := pathalg.ParseLocalDir(fmt.Sprintf("/adv-dl/s%d", seed))
	outsideDir, _ := pathalg.ParseLocalDir(fmt.Sprintf("/adv-outside/s%d", seed))
	if err := scopedFS.EnsureRoot(dlDir, 0o755); err != nil {
		return err
	}
	canaryData := []byte("outside-canary-untouched")
	if err := dstWriteScopedFile(scopedFS, outsideDir, "canary.txt", canaryData); err != nil {
		return err
	}

	hostiles := dstHostileFilenameCorpus(rng)
	for _, raw := range hostiles {
		if _, err := domzmodem.SanitizeRemoteFilename(raw, pathalg.LocalPathFlavorWindows); !errors.Is(err, domzmodem.ErrInvalidFilename) {
			return fmt.Errorf("Windows sanitizer accepted hostile %q (err=%w)", raw, err)
		}
		disp := domzmodem.DisplaySafeName(raw)
		if strings.ContainsAny(disp, "\x1b\x00\x07\r\n") || strings.ContainsRune(disp, '\u202e') {
			return fmt.Errorf("DisplaySafeName(%q) leaked control/Bidi rune: %q", raw, disp)
		}
	}

	// Send one hostile ZFILE frame directly over the ZMODEM wire to RunLocalRZ.
	wireHostile := hostiles[0]
	if err := verifyHostileWireRejected(scopedFS, dlDir, simRNG, clk, wireHostile); err != nil {
		return err
	}
	// Verify symlink target in downloadDir is rejected across overwrite policies.
	if err := verifySymlinkDownloadAndUploadRejected(scopedFS, dlDir, simRNG, clk, rng); err != nil {
		return err
	}
	// Assert zero writes outside ScopedRootFS root and zero orphan .part files.
	gotCanary, err := dstReadScopedFile(scopedFS, outsideDir, "canary.txt")
	if err != nil || !bytes.Equal(gotCanary, canaryData) {
		return fmt.Errorf("outside canary modified: err=%w got=%q", err, gotCanary)
	}
	outsideNames, err := dstListDirNames(scopedFS, outsideDir)
	if err != nil || len(outsideNames) != 1 || outsideNames[0] != "canary.txt" {
		return fmt.Errorf("unexpected file created outside root: %v (err=%w)", outsideNames, err)
	}
	return dstAssertNoOrphanPartFiles(scopedFS, dlDir)
}

func verifyHostileWireRejected(
	scopedFS *sim.SimScopedRootFS,
	dlDir pathalg.LocalDir,
	simRNG *sim.SeededRand,
	clk *sim.SynctestClock,
	hostileName string,
) error {
	sToR := newDSTWirePipe(dstWirePipeOptions{})
	rToS := newDSTWirePipe(dstWirePipeOptions{})
	cfgSpec := domzmodem.DefaultConfigSpec()
	cfgSpec.DownloadDir = algebraic.Some(dlDir)
	cfgSpec.ConfirmDownload = false
	cfgSpec.Overwrite = domzmodem.OverwriteForce
	cfg, _ := domzmodem.NewConfig(cfgSpec)

	var rzErr error
	_ = conc.RunWait(context.Background(), func(wCtx context.Context, n *conc.Nursery) error {
		_ = n.Go(func(gCtx context.Context) error {
			defer func() { _ = sToR.Close(); _ = rToS.Close() }()
			_, _ = sToR.Write(dstZRQInitBytes())
			buf := make([]byte, 64)
			_, _ = rToS.ReadContext(gCtx, buf)
			_, _ = sToR.Write(dstEncodeHostileZFileFrame(hostileName, 16))
			readCancelBytes(gCtx, rToS)
			return nil
		})
		_ = n.Go(func(gCtx context.Context) error {
			defer func() { _ = rToS.Close(); _ = sToR.Close() }()
			_, rzErr = engine.RunLocalRZ(gCtx, engine.ZModemLocalStdioDeps{
				ScopedFS: scopedFS,
				Clock:    clk,
				Entropy:  simRNG.Fork(),
			}, engine.ZModemLocalRZRequest{
				Stdin:         sToR,
				Stdout:        rToS,
				DownloadDir:   dlDir,
				Config:        algebraic.Some(cfg),
				DisableRawTTY: true,
			})
			return nil
		})
		return nil
	})
	if !errors.Is(rzErr, domzmodem.ErrInvalidFilename) {
		return fmt.Errorf("wire hostile filename %q expected ErrInvalidFilename, got %w", hostileName, rzErr)
	}
	names, err := dstListDirNames(scopedFS, dlDir)
	if err != nil || len(names) != 0 {
		return fmt.Errorf("hostile wire offer wrote files into %s: %v (err=%w)", dlDir, names, err)
	}
	return nil
}

func verifySymlinkDownloadAndUploadRejected(
	scopedFS *sim.SimScopedRootFS,
	dlDir pathalg.LocalDir,
	simRNG *sim.SeededRand,
	clk *sim.SynctestClock,
	rng *rand.Rand,
) error {
	linkDest, _ := pathalg.ParseLocalRootedDest("sym.bin")
	if err := scopedFS.WithRoot(dlDir, func(root ports.RootHandle) error {
		return root.CreateSymlink(linkDest, "target.txt")
	}); err != nil {
		return err
	}
	modes := []domzmodem.OverwriteMode{
		domzmodem.OverwriteForce,
		domzmodem.OverwriteResume,
		domzmodem.OverwriteNoClobber,
		domzmodem.OverwriteRename,
	}
	cfgSpec := domzmodem.DefaultConfigSpec()
	cfgSpec.DownloadDir = algebraic.Some(dlDir)
	cfgSpec.ConfirmDownload = false
	cfgSpec.Overwrite = modes[rng.IntN(len(modes))]
	cfg, _ := domzmodem.NewConfig(cfgSpec)

	readFS := sim.NewSimOperatorReadFS()
	src, _ := pathalg.ParseLocalSourcePath("/rem/sym.bin")
	_ = readFS.PutFile(src, []byte("symlink-attack-payload"))

	sToR := newDSTWirePipe(dstWirePipeOptions{})
	rToS := newDSTWirePipe(dstWirePipeOptions{})
	var rzErr error
	_ = conc.RunWait(context.Background(), func(wCtx context.Context, n *conc.Nursery) error {
		_ = n.Go(func(gCtx context.Context) error {
			defer func() { _ = sToR.Close(); _ = rToS.Close() }()
			_, _ = engine.RunLocalSZ(gCtx, engine.ZModemLocalStdioDeps{
				OperatorReadFS: readFS,
				Clock:          clk,
				Entropy:        simRNG.Fork(),
			}, engine.ZModemLocalSZRequest{
				Stdin:         rToS,
				Stdout:        sToR,
				LocalFiles:    []pathalg.LocalSourcePath{src},
				SymlinkPolicy: pathalg.SymlinkReject,
				Config:        algebraic.Some(cfg),
				DisableRawTTY: true,
			})
			return nil
		})
		_ = n.Go(func(gCtx context.Context) error {
			defer func() { _ = rToS.Close(); _ = sToR.Close() }()
			_, rzErr = engine.RunLocalRZ(gCtx, engine.ZModemLocalStdioDeps{
				ScopedFS: scopedFS,
				Clock:    clk,
				Entropy:  simRNG.Fork(),
			}, engine.ZModemLocalRZRequest{
				Stdin:         sToR,
				Stdout:        rToS,
				DownloadDir:   dlDir,
				Config:        algebraic.Some(cfg),
				DisableRawTTY: true,
			})
			return nil
		})
		return nil
	})
	if !errors.Is(rzErr, ports.ErrSymlinkRejected) {
		return fmt.Errorf("download onto symlink (mode=%s) expected ErrSymlinkRejected, got %w", cfg.Overwrite(), rzErr)
	}

	// Upload symlink with SymlinkReject must also fail closed.
	upLink, _ := pathalg.ParseLocalSourcePath("/local/link.bin")
	upTarget, _ := pathalg.ParseLocalSourcePath("/local/real.bin")
	_ = readFS.PutFile(upTarget, []byte("secret"))
	_ = readFS.PutSymlink(upLink, upTarget)
	_, szErr := engine.RunLocalSZ(context.Background(), engine.ZModemLocalStdioDeps{
		OperatorReadFS: readFS,
		Clock:          clk,
		Entropy:        simRNG.Fork(),
	}, engine.ZModemLocalSZRequest{
		Stdin:         bytes.NewReader(nil),
		Stdout:        io.Discard,
		LocalFiles:    []pathalg.LocalSourcePath{upLink},
		SymlinkPolicy: pathalg.SymlinkReject,
		DisableRawTTY: true,
	})
	if !errors.Is(szErr, ports.ErrSymlinkRejected) {
		return fmt.Errorf("upload symlink expected ErrSymlinkRejected, got %w", szErr)
	}
	return nil
}

func runDSTStrictAgentAndMCPIsolation(seed uint64, rng *rand.Rand, simRNG *sim.SeededRand, clk *sim.SynctestClock) error {
	ctx := context.Background()
	pickerSpy := &spyFilePickerPort{}
	termPort := newDSTStrictTermPort(nil)

	// 1. Inline SSH session under strict_agent physically disables ZMODEM (passes ZRQINIT/ZRINIT raw).
	triggerBytes := dstZRQInitBytes()
	wantRawSubstr := "B00000000000000"
	if rng.IntN(2) == 0 {
		triggerBytes = dstZRInitBytes(0, true)
		wantRawSubstr = "B010000"
	}
	dialer := &dstZModemDialer{
		run: func(_ context.Context, _ string, _, remoteOut, _ *dstWirePipe) int32 {
			_, _ = remoteOut.Write(triggerBytes)
			return 0
		},
	}
	dlDir, _ := pathalg.ParseLocalDir(fmt.Sprintf("/strict-dl/s%d", seed))
	cfgSpec := domzmodem.DefaultConfigSpec()
	cfgSpec.DownloadDir = algebraic.Some(dlDir)
	cfgSpec.ConfirmDownload = false
	cfgSpec.Overwrite = domzmodem.OverwriteForce
	zmCfg, _ := domzmodem.NewConfig(cfgSpec)

	_, _, _, _, scopedFS, _, zmSvc, sessSvc, cleanup, err := dstNewZModemSessionStack(
		clk, simRNG, gate.PolicyProfileStrictAgent, dialer, termPort, nil, pickerSpy, zmCfg, security.RiskDangerous,
	)
	if err != nil {
		return err
	}
	defer cleanup()

	if h, hErr := zmSvc.NewInlineHandler(uczmodem.InlineSessionSpec{NodeID: "zm-dst-node"}); hErr != nil || h != nil {
		return fmt.Errorf("strict_agent NewInlineHandler expected (nil, nil), got (%v, %w)", h, hErr)
	}
	targetPlan, err := dstBuildTargetPlan("198.51.100.42")
	if err != nil {
		return err
	}
	if _, err := sessSvc.Interactive(ctx, ucsess.InteractiveRequest{
		Plan:   targetPlan,
		NodeID: "zm-dst-node",
	}); err != nil {
		return fmt.Errorf("strict_agent Interactive failed: %w", err)
	}
	if !strings.Contains(termPort.Output(), wantRawSubstr) {
		return fmt.Errorf("strict_agent must pass trigger raw untouched, got %q", termPort.Output())
	}
	if pickerSpy.calls.Load() != 0 {
		return fmt.Errorf("strict_agent touched FilePickerPort: calls=%d", pickerSpy.calls.Load())
	}
	if names, _ := dstListDirNames(scopedFS, dlDir); len(names) != 0 {
		return fmt.Errorf("strict_agent wrote files to downloadDir: %v", names)
	}

	// 2. MCP server exposes zero ZMODEM tools and rejects direct tool calls.
	return verifyDSTMCPServerZModemIsolation(ctx, seed, rng, simRNG, clk, zmCfg, pickerSpy)
}

func verifyDSTMCPServerZModemIsolation(
	ctx context.Context,
	seed uint64,
	rng *rand.Rand,
	simRNG *sim.SeededRand,
	clk *sim.SynctestClock,
	zmCfg domzmodem.Config,
	pickerSpy *spyFilePickerPort,
) error {
	auditClust := sim.NewSimAuditCluster()
	auditSink, err := auditClust.NewSinkFromEntropy(simRNG.Fork())
	if err != nil {
		return err
	}
	defer func() { _ = auditSink.Close() }()
	scopedFS := sim.NewSimScopedRootFS(clk)
	trRoot, _ := pathalg.ParseLocalDir(fmt.Sprintf("/mcp-tr/s%d", seed))
	if err := scopedFS.EnsureRoot(trRoot, 0o700); err != nil {
		return err
	}
	eng, err := engine.New(engine.Config{
		Security: engine.SecurityConfig{
			Profile:    engine.PolicyProfileStrictAgent,
			Guardrail:  engine.DefaultGuardrailConfig(),
			AuditSink:  auditSink,
			Reconciler: auditClust,
		},
		Runtime: engine.RuntimeConfig{
			Clock:          clk,
			Entropy:        simRNG.Fork(),
			ScopedFS:       scopedFS,
			OperatorReadFS: sim.NewSimOperatorReadFS(),
			FilePicker:     pickerSpy,
		},
		Storage: engine.StorageConfig{ZModem: algebraic.Some(zmCfg)},
		Network: engine.NetworkConfig{
			HostTrust: sim.NewSimHostTrust(),
			Dialer:    sim.NewSimDialer(clk, simRNG.Fork()),
		},
	})
	if err != nil {
		return err
	}
	defer func() { _ = eng.Close(ctx) }()

	srv, err := eng.NewMCPServer(engine.MCPConfig{TransferRoot: algebraic.Some(trRoot)})
	if err != nil {
		return err
	}
	defer func() { _ = srv.Close(ctx) }()
	if _, err := srv.Prepare(ctx); err != nil {
		return err
	}
	badTools := []string{"zmodem", "zmodem_send", "zmodem_recv", "rz", "sz", "file_picker"}
	chosen := badTools[rng.IntN(len(badTools))]
	rawCall, _ := jsonv2.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params":  map[string]any{"name": chosen, "arguments": map[string]any{}},
	})
	resp, ok, err := srv.HandleMessage(ctx, rawCall)
	if err != nil || !ok {
		return fmt.Errorf("MCP HandleMessage(%s): ok=%v err=%w", chosen, ok, err)
	}
	if !strings.Contains(string(resp), `"error"`) && !strings.Contains(string(resp), `"isError":true`) {
		return fmt.Errorf("MCP allowed forbidden tool %s: %s", chosen, resp)
	}
	if pickerSpy.calls.Load() != 0 {
		return fmt.Errorf("MCP path invoked FilePickerPort: calls=%d", pickerSpy.calls.Load())
	}
	return nil
}

func runDSTRemoteRecvAuditPostWriteMidBatch(seed uint64, rng *rand.Rand, simRNG *sim.SeededRand, clk *sim.SynctestClock) error {
	dlDir, _ := pathalg.ParseLocalDir(fmt.Sprintf("/audit-recv/s%d", seed))
	cfgSpec := domzmodem.DefaultConfigSpec()
	cfgSpec.DownloadDir = algebraic.Some(dlDir)
	cfgSpec.ConfirmDownload = false
	cfgSpec.Overwrite = domzmodem.OverwriteForce
	zmCfg, _ := domzmodem.NewConfig(cfgSpec)

	file1Data := dstAdversarialPayload(rng, 256+rng.IntN(1024))
	file2Data := dstAdversarialPayload(rng, 256+rng.IntN(1024))
	wantDig1 := security.DigestFromSHA256(sha256.Sum256(file1Data))

	remRead := sim.NewSimOperatorReadFS()
	src1, _ := pathalg.ParseLocalSourcePath("/rem/a1.bin")
	src2, _ := pathalg.ParseLocalSourcePath("/rem/a2.bin")
	_ = remRead.PutFile(src1, file1Data)
	_ = remRead.PutFile(src2, file2Data)

	// Also test masking resilience: remote returns exit code 1 on even seeds while audit fails!
	remoteExitCode := int32(0)
	if rng.IntN(2) == 0 {
		remoteExitCode = 1
	}
	dialer := &dstZModemDialer{
		run: func(rCtx context.Context, _ string, remoteIn, remoteOut, _ *dstWirePipe) int32 {
			_, _ = engine.RunLocalSZ(rCtx, engine.ZModemLocalStdioDeps{
				OperatorReadFS: remRead,
				Clock:          clk,
				Entropy:        simRNG.Fork(),
			}, engine.ZModemLocalSZRequest{
				Stdin:         remoteIn,
				Stdout:        remoteOut,
				LocalFiles:    []pathalg.LocalSourcePath{src1, src2},
				SymlinkPolicy: pathalg.SymlinkReject,
				DisableRawTTY: true,
			})
			return remoteExitCode
		},
	}

	prof := gate.PolicyProfileStrictOperator
	if rng.IntN(2) == 0 {
		prof = gate.PolicyProfileDirectOperator
	}
	auditClust, auditSink, g, _, scopedFS, _, zmSvc, _, cleanup, err := dstNewZModemSessionStack(
		clk, simRNG, prof, dialer, nil, nil, nil, zmCfg, security.RiskDangerous,
	)
	if err != nil {
		return err
	}
	defer cleanup()

	// Let sub-audit #1 finalize cleanly, then inject ENOSPC on sub-audit #2's Finalized write!
	var finCount atomic.Int32
	var authCount atomic.Int32
	injectHalt := rng.IntN(2) == 0
	auditSink.SetBoundaryHook(func(b sim.AuditBoundary, _ security.OperationID) {
		if b == sim.AuditBoundaryAfterFinalized && finCount.Add(1) == 1 {
			if injectHalt {
				g.Halt("dst_mid_batch_halt", ports.ErrAuditPostWrite)
			}
		}
		if b == sim.AuditBoundaryAfterAuthorized && authCount.Add(1) == 3 && !injectHalt {
			auditClust.SetENOSPC(true)
		}
	})

	targetPlan, err := dstBuildTargetPlan("198.51.100.43")
	if err != nil {
		return err
	}
	remPath1, _ := pathalg.ParseRemotePath("/rem/a1.bin")
	remPath2, _ := pathalg.ParseRemotePath("/rem/a2.bin")
	_, recvErr := zmSvc.RecvRemote(context.Background(), uczmodem.RemoteRecvRequest{
		Plan:        targetPlan,
		NodeID:      "zm-dst-node",
		RemoteFiles: []pathalg.RemotePath{remPath1, remPath2},
		LocalDir:    algebraic.Some(dlDir),
	})
	auditSink.SetBoundaryHook(nil)
	auditClust.SetENOSPC(false)

	if injectHalt {
		if !g.IsHalted() || (!errors.Is(recvErr, gate.ErrPermitRevoked) && !errors.Is(recvErr, gate.ErrGateHalted)) {
			return fmt.Errorf("mid-batch Gate.Halt not preserved on RecvRemote (exitCode=%d halted=%v): %w", remoteExitCode, g.IsHalted(), recvErr)
		}
	} else if !errors.Is(recvErr, ports.ErrAuditPostWrite) {
		return fmt.Errorf("ErrAuditPostWrite masked on RecvRemote (exitCode=%d): %w", remoteExitCode, recvErr)
	}
	if err := assertCompletedFileSHA256AuditPreserved(auditClust.Entries(), "zmodem_recv_file", "a1.bin", wantDig1); err != nil {
		return err
	}
	return dstAssertNoOrphanPartFiles(scopedFS, dlDir)
}

func runDSTRemoteSendAuditPostWriteMidBatch(seed uint64, rng *rand.Rand, simRNG *sim.SeededRand, clk *sim.SynctestClock) error {
	remDir, _ := pathalg.ParseLocalDir(fmt.Sprintf("/audit-send-rem/s%d", seed))
	remFS := sim.NewSimScopedRootFS(clk)
	_ = remFS.EnsureRoot(remDir, 0o755)

	remCfgSpec := domzmodem.DefaultConfigSpec()
	remCfgSpec.DownloadDir = algebraic.Some(remDir)
	remCfgSpec.ConfirmDownload = false
	remCfgSpec.Overwrite = domzmodem.OverwriteForce
	remCfg, _ := domzmodem.NewConfig(remCfgSpec)

	remoteExitCode := int32(0)
	if rng.IntN(2) == 0 {
		remoteExitCode = 1
	}
	dialer := &dstZModemDialer{
		run: func(rCtx context.Context, _ string, remoteIn, remoteOut, _ *dstWirePipe) int32 {
			_, _ = engine.RunLocalRZ(rCtx, engine.ZModemLocalStdioDeps{
				ScopedFS: remFS,
				Clock:    clk,
				Entropy:  simRNG.Fork(),
			}, engine.ZModemLocalRZRequest{
				Stdin:         remoteIn,
				Stdout:        remoteOut,
				DownloadDir:   remDir,
				Config:        algebraic.Some(remCfg),
				DisableRawTTY: true,
			})
			return remoteExitCode
		},
	}

	auditClust, auditSink, g, _, _, readFS, zmSvc, _, cleanup, err := dstNewZModemSessionStack(
		clk, simRNG, gate.PolicyProfileDirectOperator, dialer, nil, nil, nil, domzmodem.DefaultConfig(), security.RiskDangerous,
	)
	if err != nil {
		return err
	}
	defer cleanup()

	file1Data := dstAdversarialPayload(rng, 256+rng.IntN(1024))
	file2Data := dstAdversarialPayload(rng, 256+rng.IntN(1024))
	wantDig1 := security.DigestFromSHA256(sha256.Sum256(file1Data))
	src1, _ := pathalg.ParseLocalSourcePath("/local/s1.bin")
	src2, _ := pathalg.ParseLocalSourcePath("/local/s2.bin")
	_ = readFS.PutFile(src1, file1Data)
	_ = readFS.PutFile(src2, file2Data)

	var finCount, authCount atomic.Int32
	injectHalt := rng.IntN(2) == 0
	auditSink.SetBoundaryHook(func(b sim.AuditBoundary, _ security.OperationID) {
		if b == sim.AuditBoundaryAfterFinalized && finCount.Add(1) == 1 && injectHalt {
			g.Halt("dst_send_halt", ports.ErrAuditPostWrite)
		}
		if b == sim.AuditBoundaryAfterAuthorized && authCount.Add(1) == 3 && !injectHalt {
			auditClust.SetENOSPC(true)
		}
	})

	targetPlan, err := dstBuildTargetPlan("198.51.100.44")
	if err != nil {
		return err
	}
	_, sendErr := zmSvc.SendRemote(context.Background(), uczmodem.RemoteSendRequest{
		Plan:          targetPlan,
		NodeID:        "zm-dst-node",
		LocalFiles:    []pathalg.LocalSourcePath{src1, src2},
		SymlinkPolicy: pathalg.SymlinkReject,
	})
	auditSink.SetBoundaryHook(nil)
	auditClust.SetENOSPC(false)

	if injectHalt {
		if !g.IsHalted() || (!errors.Is(sendErr, gate.ErrPermitRevoked) && !errors.Is(sendErr, gate.ErrGateHalted)) {
			return fmt.Errorf("mid-batch Gate.Halt not preserved on SendRemote (exitCode=%d halted=%v): %w", remoteExitCode, g.IsHalted(), sendErr)
		}
	} else if !errors.Is(sendErr, ports.ErrAuditPostWrite) {
		return fmt.Errorf("ErrAuditPostWrite masked on SendRemote (exitCode=%d): %w", remoteExitCode, sendErr)
	}
	if err := assertCompletedFileSHA256AuditPreserved(auditClust.Entries(), "zmodem_send_file", "s1.bin", wantDig1); err != nil {
		return err
	}
	// If halted, subsequent SendRemote must fail closed with ErrGateHalted and 0 extra dials.
	if g.IsHalted() {
		beforeDials := dialer.dialCount.Load()
		_, postErr := zmSvc.SendRemote(context.Background(), uczmodem.RemoteSendRequest{
			Plan:          targetPlan,
			NodeID:        "zm-dst-node",
			LocalFiles:    []pathalg.LocalSourcePath{src1},
			SymlinkPolicy: pathalg.SymlinkReject,
		})
		if !errors.Is(postErr, gate.ErrGateHalted) || dialer.dialCount.Load() != beforeDials {
			return fmt.Errorf("halted Gate failed to block post-halt SendRemote: err=%w dials=%d->%d", postErr, beforeDials, dialer.dialCount.Load())
		}
	}
	return nil
}

func runDSTInlineAuditPostWriteMidBatch(seed uint64, rng *rand.Rand, simRNG *sim.SeededRand, clk *sim.SynctestClock) error {
	dlDir, _ := pathalg.ParseLocalDir(fmt.Sprintf("/audit-inline/s%d", seed))
	cfgSpec := domzmodem.DefaultConfigSpec()
	cfgSpec.DownloadDir = algebraic.Some(dlDir)
	cfgSpec.ConfirmDownload = false
	cfgSpec.Overwrite = domzmodem.OverwriteForce
	zmCfg, _ := domzmodem.NewConfig(cfgSpec)

	file1Data := dstAdversarialPayload(rng, 256+rng.IntN(1024))
	file2Data := dstAdversarialPayload(rng, 256+rng.IntN(1024))
	wantDig1 := security.DigestFromSHA256(sha256.Sum256(file1Data))

	remRead := sim.NewSimOperatorReadFS()
	src1, _ := pathalg.ParseLocalSourcePath("/rem/in1.bin")
	src2, _ := pathalg.ParseLocalSourcePath("/rem/in2.bin")
	_ = remRead.PutFile(src1, file1Data)
	_ = remRead.PutFile(src2, file2Data)

	tracker := &dstStdinOwnershipTracker{}
	termPort := newDSTStrictTermPort(tracker)
	dialer := &dstZModemDialer{
		run: func(rCtx context.Context, _ string, remoteIn, remoteOut, _ *dstWirePipe) int32 {
			_, _ = engine.RunLocalSZ(rCtx, engine.ZModemLocalStdioDeps{
				OperatorReadFS: remRead,
				Clock:          clk,
				Entropy:        simRNG.Fork(),
			}, engine.ZModemLocalSZRequest{
				Stdin:         remoteIn,
				Stdout:        remoteOut,
				LocalFiles:    []pathalg.LocalSourcePath{src1, src2},
				SymlinkPolicy: pathalg.SymlinkReject,
				DisableRawTTY: true,
			})
			return 0
		},
	}

	prof := gate.PolicyProfileStrictOperator
	if rng.IntN(2) == 0 {
		prof = gate.PolicyProfileDirectOperator
	}
	auditClust, auditSink, g, _, scopedFS, _, _, sessSvc, cleanup, err := dstNewZModemSessionStack(
		clk, simRNG, prof, dialer, termPort, nil, nil, zmCfg, security.RiskDangerous,
	)
	if err != nil {
		return err
	}
	defer cleanup()

	// Allow outer session Authorized (1) + sub-audit #1 Authorized (2) & Finalized (1),
	// then fault sub-audit #2 via Gate.Halt or ENOSPC on sub-audit #2 Finalized.
	var finCount, authCount atomic.Int32
	injectHalt := rng.IntN(2) == 0
	auditSink.SetBoundaryHook(func(b sim.AuditBoundary, _ security.OperationID) {
		if b == sim.AuditBoundaryAfterFinalized && finCount.Add(1) == 1 && injectHalt {
			g.Halt("dst_inline_mid_batch_halt", ports.ErrAuditPostWrite)
		}
		if b == sim.AuditBoundaryAfterAuthorized && authCount.Add(1) == 3 && !injectHalt {
			auditClust.SetENOSPC(true)
		}
	})

	targetPlan, err := dstBuildTargetPlan("198.51.100.45")
	if err != nil {
		return err
	}
	_, runErr := sessSvc.Interactive(context.Background(), ucsess.InteractiveRequest{
		Plan:   targetPlan,
		NodeID: "zm-dst-node",
	})
	auditSink.SetBoundaryHook(nil)
	auditClust.SetENOSPC(false)

	if injectHalt {
		if !g.IsHalted() || runErr == nil {
			return fmt.Errorf("inline relay did not abort on Gate.Halt (halted=%v): %w", g.IsHalted(), runErr)
		}
	} else if !errors.Is(runErr, ports.ErrAuditPostWrite) && !errors.Is(runErr, gate.ErrGateHalted) {
		return fmt.Errorf("inline relay masked critical ErrAuditPostWrite (prof=%s): %w", prof, runErr)
	}
	if tracker.inRawMode.Load() {
		return errors.New("terminal left in raw mode after inline mid-batch audit fault")
	}
	if err := assertCompletedFileSHA256AuditPreserved(auditClust.Entries(), "zmodem_inline_download", "in1.bin", wantDig1); err != nil {
		return err
	}
	return dstAssertNoOrphanPartFiles(scopedFS, dlDir)
}

func assertCompletedFileSHA256AuditPreserved(
	entries []ports.AuditEntry,
	wantAction, wantFile string,
	wantDigest security.Digest,
) error {
	for _, ent := range entries {
		if ent.Phase() != ports.AuditPhaseFinalized || ent.Binding().Action() != wantAction {
			continue
		}
		params := ent.Binding().Parameters()
		if params["file_name"] == wantFile && params["sha256"] == wantDigest.String() {
			return nil
		}
	}
	return fmt.Errorf("missing finalized %s sub-audit preserving sha256=%s for %s (total entries=%d)",
		wantAction, wantDigest, wantFile, len(entries))
}
