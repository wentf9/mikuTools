package zmodem

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"hash"
	"hash/crc32"
	"io"
	"io/fs"
	"strings"
	"time"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	"github.com/wentf9/xops-cli/core/domain/security"
	domzmodem "github.com/wentf9/xops-cli/core/domain/zmodem"
	"github.com/wentf9/xops-cli/core/internal/usecase/zmodem/internal/zproto"
	"github.com/wentf9/xops-cli/core/ports"
)

const (
	sinkFlushThresholdBytes = 256 << 10
	defaultReceivePerm      = fs.FileMode(0o644)
	defaultReceiveDirPerm   = fs.FileMode(0o755)
	maxRenameAttempts       = 999
	maxFilenameBytes        = 255
	stageTokenRandomBytes   = 12
	stageFilenamePrefix     = ".xops-zmodem-"
	stageFilenameSuffix     = ".part"
	fallbackSafePermMask    = fs.FileMode(0o644)
	ownerReadWritePermMask  = fs.FileMode(0o600)
)

type localReceiveOptions struct {
	ScopedFS         ports.ScopedRootFS
	DownloadDir      pathalg.LocalDir
	Config           domzmodem.Config
	Clock            ports.Clock
	Entropy          ports.Entropy
	Interaction      ports.InteractionPort
	AllowInteraction bool
	ConfirmPrompt    ConfirmDownloadFunc
	OverwritePrompt  OverwritePromptFunc
	Progress         *progressTracker
}

type localReceiveManager struct {
	opts         localReceiveOptions
	flavor       pathalg.LocalPathFlavor
	filesSeen    uint32
	confirmAll   bool
	overwriteAll bool
	skipAll      bool
	active       *localFileSink
	results      []FileTransferResult
}

func newLocalReceiveManager(opts localReceiveOptions) (*localReceiveManager, error) {
	if opts.ScopedFS == nil {
		return nil, domi18n.EF(ports.ErrUnsupported, domi18n.KeyCommonMissingDep, domi18n.Str("component", "ScopedRootFS"))
	}
	if !opts.DownloadDir.IsValid() {
		return nil, domi18n.EF(ErrInvalidRequest, domi18n.KeyCommonFieldValueInvalid, domi18n.Str("field", "download_dir"))
	}
	if !opts.Config.IsValid() {
		return nil, domzmodem.ErrInvalidConfig
	}
	if opts.Entropy == nil {
		return nil, domi18n.EF(ErrInvalidConfig, domi18n.KeyCommonMissingDep, domi18n.Str("component", "Entropy"))
	}
	if err := opts.ScopedFS.EnsureRoot(opts.DownloadDir, defaultReceiveDirPerm); err != nil {
		return nil, err
	}
	return &localReceiveManager{
		opts:   opts,
		flavor: ports.LocalPathFlavorOf(opts.ScopedFS),
	}, nil
}

func (m *localReceiveManager) now() time.Time {
	if m.opts.Clock != nil {
		return m.opts.Clock.Now().UTC().Round(0)
	}
	return time.Now().UTC().Round(0)
}

func (m *localReceiveManager) since(start time.Time) time.Duration {
	if m.opts.Clock != nil {
		return max(m.opts.Clock.Since(start), 0)
	}
	return max(time.Since(start), 0)
}

func (m *localReceiveManager) OnFileOffer(ctx context.Context, raw zproto.FileMeta) (zproto.FileDecision, error) {
	m.cleanupActive()
	if m.opts.Progress != nil {
		m.opts.Progress.ObserveOffer(raw)
	}
	if m.filesSeen >= m.opts.Config.MaxFiles() {
		return abortDecision(), domi18n.EF(
			domzmodem.ErrLimitExceeded,
			domi18n.KeyCommonCountLimit,
			domi18n.Str("kind", "zmodem_files"),
			domi18n.Int("count", int(m.filesSeen)+1),
			domi18n.Int("limit", int(m.opts.Config.MaxFiles())),
		)
	}
	m.filesSeen++

	if raw.HasSize && uint64(raw.Size) > m.opts.Config.MaxFileSize() {
		return abortDecision(), domi18n.EF(
			domzmodem.ErrLimitExceeded,
			domi18n.KeyCommonSizeLimit,
			domi18n.Str("kind", "zmodem_file"),
			domi18n.Int64("size", raw.Size),
			domi18n.Uint64("limit", m.opts.Config.MaxFileSize()),
		)
	}

	dest, err := domzmodem.SanitizeRemoteFilename(raw.Name, m.flavor)
	if err != nil {
		return abortDecision(), err
	}
	meta, err := buildDomainFileMeta(dest, raw)
	if err != nil {
		return abortDecision(), err
	}

	if dec, handled, err := m.maybeConfirmOffer(ctx, meta, raw); err != nil || handled {
		return dec, err
	}
	return m.prepareTargetAndDecision(ctx, dest, meta, raw)
}

func (m *localReceiveManager) maybeConfirmOffer(
	ctx context.Context,
	meta domzmodem.FileMeta,
	raw zproto.FileMeta,
) (zproto.FileDecision, bool, error) {
	if !m.opts.Config.ConfirmDownload() || m.confirmAll {
		return zproto.FileDecision{}, false, nil
	}
	act, err := m.promptConfirmOffer(ctx, meta)
	if err != nil {
		return abortDecision(), true, err
	}
	switch act {
	case ConfirmActionAccept:
		return zproto.FileDecision{}, false, nil
	case ConfirmActionAcceptAll:
		m.confirmAll = true
		return zproto.FileDecision{}, false, nil
	case ConfirmActionSkip:
		m.recordSkipped(meta.Name(), raw)
		return zproto.FileDecision{Action: zproto.DecisionSkip}, true, nil
	case ConfirmActionAbort:
		return abortDecision(), true, domzmodem.ErrAborted
	default:
		return abortDecision(), true, domzmodem.ErrRejected
	}
}

func (m *localReceiveManager) promptConfirmOffer(ctx context.Context, meta domzmodem.FileMeta) (ConfirmAction, error) {
	if m.opts.ConfirmPrompt != nil {
		return m.opts.ConfirmPrompt(ctx, meta, m.opts.DownloadDir)
	}
	if !m.opts.AllowInteraction || m.opts.Interaction == nil || !m.opts.Interaction.CanInteract() {
		return ConfirmActionInvalid, domi18n.WrapSentinel(domzmodem.ErrRejected, ports.ErrInteractionUnavailable)
	}
	safeName := meta.DisplayName()
	safeDir := domzmodem.DisplaySafeName(m.opts.DownloadDir.String())
	req, err := ports.NewConfirmRequest(ports.ConfirmRequestSpec{
		Title:   "ZMODEM download confirmation",
		Message: fmt.Sprintf("Receive %s into %s?", safeName, safeDir),
		Subject: safeName,
		Risk:    security.RiskSafe,
	})
	if err != nil {
		return ConfirmActionInvalid, err
	}
	verdict, err := m.opts.Interaction.Confirm(ctx, req)
	if err != nil {
		return ConfirmActionInvalid, err
	}
	if verdict == security.VerdictAllow {
		return ConfirmActionAccept, nil
	}
	return ConfirmActionInvalid, domzmodem.ErrRejected
}

func (m *localReceiveManager) prepareTargetAndDecision(
	ctx context.Context,
	dest pathalg.LocalRootedDest,
	meta domzmodem.FileMeta,
	raw zproto.FileMeta,
) (zproto.FileDecision, error) {
	perm := sanitizeReceivePerm(raw.Mode)
	existing, exists, err := m.probeExistingDest(dest)
	if err != nil {
		return abortDecision(), err
	}
	if !exists {
		if m.opts.Config.Overwrite() == domzmodem.OverwriteRename {
			return m.openRenamedOrNewSink(dest, perm, meta, raw)
		}
		return m.openStagedSink(dest, perm, meta, raw, false, m.opts.Config.Overwrite() == domzmodem.OverwriteNoClobber)
	}
	if existing.IsSymlink() {
		return abortDecision(), domi18n.EF(
			ports.ErrSymlinkRejected,
			domi18n.KeyCommonPathForbidden,
			domi18n.BoundStr("path", dest.String()),
			domi18n.Msg("reason", domi18n.NewMessage(domi18n.KeyPathalgReasonAncestorLink)),
		)
	}
	if !existing.IsRegular() {
		return abortDecision(), domi18n.EF(
			ports.ErrNotRegularFile,
			domi18n.KeyCommonPathForbidden,
			domi18n.BoundStr("path", dest.String()),
			domi18n.Msg("reason", domi18n.NewMessage(domi18n.KeyUCTransferReasonNotRegular)),
		)
	}
	return m.resolveExistingConflict(ctx, dest, existing, perm, meta, raw)
}

func (m *localReceiveManager) resolveExistingConflict(
	ctx context.Context,
	dest pathalg.LocalRootedDest,
	existing ports.LocalFileInfo,
	perm fs.FileMode,
	meta domzmodem.FileMeta,
	raw zproto.FileMeta,
) (zproto.FileDecision, error) {
	switch m.opts.Config.Overwrite() {
	case domzmodem.OverwriteNoClobber:
		m.recordSkipped(dest, raw)
		return zproto.FileDecision{Action: zproto.DecisionSkip}, nil
	case domzmodem.OverwriteForce:
		return m.openStagedSink(dest, perm, meta, raw, false, false)
	case domzmodem.OverwriteRename:
		return m.openRenamedSink(dest, perm, meta, raw)
	case domzmodem.OverwriteResume:
		return m.openResumeSink(dest, existing, perm, meta, raw)
	case domzmodem.OverwriteAsk:
		return m.resolveOverwriteAsk(ctx, dest, existing, perm, meta, raw)
	default:
		return abortDecision(), domzmodem.ErrInvalidConfig
	}
}

func (m *localReceiveManager) resolveOverwriteAsk(
	ctx context.Context,
	dest pathalg.LocalRootedDest,
	existing ports.LocalFileInfo,
	perm fs.FileMode,
	meta domzmodem.FileMeta,
	raw zproto.FileMeta,
) (zproto.FileDecision, error) {
	if m.overwriteAll {
		return m.openStagedSink(dest, perm, meta, raw, false, false)
	}
	if m.skipAll {
		m.recordSkipped(dest, raw)
		return zproto.FileDecision{Action: zproto.DecisionSkip}, nil
	}
	canResume := canResumeExisting(existing.Size(), raw)
	act, err := m.promptOverwrite(ctx, meta, existing.Size(), canResume)
	if err != nil {
		return abortDecision(), err
	}
	switch act {
	case OverwriteActionOverwrite:
		return m.openStagedSink(dest, perm, meta, raw, false, false)
	case OverwriteActionOverwriteAll:
		m.overwriteAll = true
		return m.openStagedSink(dest, perm, meta, raw, false, false)
	case OverwriteActionRename:
		return m.openRenamedSink(dest, perm, meta, raw)
	case OverwriteActionResume:
		return m.openResumeSink(dest, existing, perm, meta, raw)
	case OverwriteActionSkip:
		m.recordSkipped(dest, raw)
		return zproto.FileDecision{Action: zproto.DecisionSkip}, nil
	case OverwriteActionSkipAll:
		m.skipAll = true
		m.recordSkipped(dest, raw)
		return zproto.FileDecision{Action: zproto.DecisionSkip}, nil
	case OverwriteActionAbort:
		return abortDecision(), domzmodem.ErrAborted
	default:
		return abortDecision(), domzmodem.ErrRejected
	}
}

func (m *localReceiveManager) promptOverwrite(
	ctx context.Context,
	meta domzmodem.FileMeta,
	existingSize int64,
	canResume bool,
) (OverwriteAction, error) {
	if m.opts.OverwritePrompt != nil {
		return m.opts.OverwritePrompt(ctx, meta, existingSize, canResume)
	}
	if !m.opts.AllowInteraction || m.opts.Interaction == nil || !m.opts.Interaction.CanInteract() {
		return OverwriteActionInvalid, domi18n.EF(
			ports.ErrAlreadyExists,
			domi18n.KeyCommonPathForbidden,
			domi18n.BoundStr("path", meta.Name().String()),
			domi18n.Msg("reason", domi18n.NewMessage(domi18n.KeyUCTransferReasonAlreadyExist)),
		)
	}
	titleMsg := domi18n.NewMessage(domi18n.KeyUCTransferOverwriteTitle)
	bodyMsg := domi18n.NewMessage(domi18n.KeyUCTransferOverwriteMultiPrompt, domi18n.BoundStr("path", meta.DisplayName()))
	req, err := ports.NewTextPromptRequest(ports.TextPromptRequestSpec{
		Title:        titleMsg.Canonical(),
		Prompt:       bodyMsg.Canonical(),
		Subject:      meta.DisplayName(),
		AllowEmpty:   true,
		TitleMessage: algebraic.Some(titleMsg),
		BodyMessage:  algebraic.Some(bodyMsg),
	})
	if err != nil {
		return OverwriteActionInvalid, err
	}
	ans, err := m.opts.Interaction.PromptText(ctx, req)
	if err != nil {
		return OverwriteActionInvalid, err
	}
	return parseOverwriteAnswer(ans), nil
}

func parseOverwriteAnswer(raw string) OverwriteAction {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "y", "yes":
		return OverwriteActionOverwrite
	case "a", "all":
		return OverwriteActionOverwriteAll
	case "r", "rename":
		return OverwriteActionRename
	case "resume":
		return OverwriteActionResume
	case "s", "skip-all":
		return OverwriteActionSkipAll
	case "q", "quit", "c", "cancel":
		return OverwriteActionAbort
	default:
		return OverwriteActionSkip
	}
}

func (m *localReceiveManager) probeExistingDest(dest pathalg.LocalRootedDest) (info ports.LocalFileInfo, exists bool, err error) {
	err = m.opts.ScopedFS.WithRoot(m.opts.DownloadDir, func(root ports.RootHandle) error {
		st, lErr := root.Lstat(dest)
		if errors.Is(lErr, ports.ErrNotFound) {
			return nil
		}
		if lErr != nil {
			return lErr
		}
		info = st
		exists = true
		return nil
	})
	return info, exists, err
}

func (m *localReceiveManager) openRenamedOrNewSink(
	baseDest pathalg.LocalRootedDest,
	perm fs.FileMode,
	meta domzmodem.FileMeta,
	raw zproto.FileMeta,
) (zproto.FileDecision, error) {
	err := m.opts.ScopedFS.WithRoot(m.opts.DownloadDir, func(root ports.RootHandle) error {
		return root.CreateExclusive(baseDest, perm, func(io.Writer) error { return nil })
	})
	if err == nil {
		dec, sErr := m.openStagedSink(baseDest, perm, meta, raw, true, false)
		if sErr != nil {
			m.removeBestEffort(baseDest)
			return abortDecision(), sErr
		}
		return dec, nil
	}
	if errors.Is(err, ports.ErrAlreadyExists) {
		return m.openRenamedSink(baseDest, perm, meta, raw)
	}
	return abortDecision(), err
}

func (m *localReceiveManager) openRenamedSink(
	baseDest pathalg.LocalRootedDest,
	perm fs.FileMode,
	meta domzmodem.FileMeta,
	raw zproto.FileMeta,
) (zproto.FileDecision, error) {
	reserved, err := m.reserveUniqueRenameDest(baseDest.Base(), perm)
	if err != nil {
		return abortDecision(), err
	}
	dec, err := m.openStagedSink(reserved, perm, meta, raw, true, false)
	if err != nil {
		m.removeBestEffort(reserved)
		return abortDecision(), err
	}
	return dec, nil
}

func (m *localReceiveManager) reserveUniqueRenameDest(baseName string, perm fs.FileMode) (pathalg.LocalRootedDest, error) {
	var reserved pathalg.LocalRootedDest
	err := m.opts.ScopedFS.WithRoot(m.opts.DownloadDir, func(root ports.RootHandle) error {
		for n := 1; n <= maxRenameAttempts; n++ {
			candName := formatRenameCandidate(baseName, n)
			candDest, sErr := domzmodem.SanitizeRemoteFilename(candName, m.flavor)
			if sErr != nil {
				return sErr
			}
			cErr := root.CreateExclusive(candDest, perm, func(io.Writer) error { return nil })
			if cErr == nil {
				reserved = candDest
				return nil
			}
			if errors.Is(cErr, ports.ErrAlreadyExists) {
				continue
			}
			return cErr
		}
		return domi18n.EF(
			ports.ErrAlreadyExists,
			domi18n.KeyCommonPathForbidden,
			domi18n.BoundStr("path", baseName),
			domi18n.Msg("reason", domi18n.NewMessage(domi18n.KeyUCTransferReasonAlreadyExist)),
		)
	})
	return reserved, err
}

func (m *localReceiveManager) openStagedSink(
	finalDest pathalg.LocalRootedDest,
	perm fs.FileMode,
	meta domzmodem.FileMeta,
	raw zproto.FileMeta,
	reservedFinal bool,
	noClobberCommit bool,
) (zproto.FileDecision, error) {
	stageDest, err := m.createStageFile(perm)
	if err != nil {
		return abortDecision(), err
	}
	sink := &localFileSink{
		scopedFS:        m.opts.ScopedFS,
		downloadDir:     m.opts.DownloadDir,
		finalDest:       finalDest,
		stageDest:       stageDest,
		reservedFinal:   reservedFinal,
		noClobberCommit: noClobberCommit,
		perm:            perm,
		maxFileSize:     m.opts.Config.MaxFileSize(),
		meta:            meta,
		rawMeta:         raw,
		hasher:          sha256.New(),
		startedAt:       m.now(),
		buf:             make([]byte, 0, sinkFlushThresholdBytes),
	}
	m.active = sink
	return zproto.FileDecision{
		Action: zproto.DecisionAccept,
		Sink:   sink,
	}, nil
}

func (m *localReceiveManager) createStageFile(perm fs.FileMode) (pathalg.LocalRootedDest, error) {
	var raw [stageTokenRandomBytes]byte
	if _, err := io.ReadFull(m.opts.Entropy, raw[:]); err != nil {
		return algebraic.Zero[pathalg.LocalRootedDest](), domi18n.WrapSentinel(ports.ErrEntropyShortRead, err)
	}
	name := fmt.Sprintf("%s%x%s", stageFilenamePrefix, raw, stageFilenameSuffix)
	stageDest, err := pathalg.ParseLocalRootedDestFor(name, m.flavor)
	if err != nil {
		return algebraic.Zero[pathalg.LocalRootedDest](), err
	}
	err = m.opts.ScopedFS.WithRoot(m.opts.DownloadDir, func(root ports.RootHandle) error {
		return root.CreateExclusive(stageDest, perm, func(io.Writer) error { return nil })
	})
	if err != nil {
		return algebraic.Zero[pathalg.LocalRootedDest](), err
	}
	return stageDest, nil
}

func (m *localReceiveManager) openResumeSink(
	dest pathalg.LocalRootedDest,
	existing ports.LocalFileInfo,
	perm fs.FileMode,
	meta domzmodem.FileMeta,
	raw zproto.FileMeta,
) (zproto.FileDecision, error) {
	existingSize := existing.Size()
	if existingSize == 0 {
		return m.openStagedSink(dest, perm, meta, raw, false, false)
	}
	if !raw.HasSize || existingSize > raw.Size {
		return abortDecision(), domi18n.EF(
			ports.ErrAlreadyExists,
			domi18n.KeyCommonPathForbidden,
			domi18n.BoundStr("path", dest.String()),
			domi18n.Msg("reason", domi18n.NewMessage(domi18n.KeyUCTransferReasonAlreadyExist)),
		)
	}
	if _, err := domzmodem.CheckResumeOffset(uint64(existingSize)); err != nil {
		return abortDecision(), err
	}
	prefixCRC, hasher, err := m.hashExistingPrefix(dest, existingSize)
	if err != nil {
		return abortDecision(), err
	}
	sink := &localFileSink{
		scopedFS:      m.opts.ScopedFS,
		downloadDir:   m.opts.DownloadDir,
		finalDest:     dest,
		inPlaceResume: true,
		perm:          perm,
		maxFileSize:   m.opts.Config.MaxFileSize(),
		meta:          meta,
		rawMeta:       raw,
		hasher:        hasher,
		nextOffset:    existingSize,
		bufStart:      existingSize,
		startedAt:     m.now(),
		buf:           make([]byte, 0, sinkFlushThresholdBytes),
	}
	m.active = sink
	return zproto.FileDecision{
		Action:          zproto.DecisionResume,
		Sink:            sink,
		ResumeOffset:    existingSize,
		VerifyResumeCRC: true,
		LocalPrefixCRC:  prefixCRC,
		OnCRCMismatch:   zproto.DecisionAbort,
	}, nil
}

func (m *localReceiveManager) hashExistingPrefix(dest pathalg.LocalRootedDest, expectedSize int64) (uint32, hash.Hash, error) {
	limits, err := ports.NewReadLimits(max(expectedSize, 1))
	if err != nil {
		return 0, nil, err
	}
	crcH := crc32.NewIEEE()
	shaH := sha256.New()
	err = m.opts.ScopedFS.WithRoot(m.opts.DownloadDir, func(root ports.RootHandle) error {
		return root.WithReadRegular(dest, limits, func(r ports.BoundedReadHandle, size int64) error {
			if size != expectedSize {
				return domi18n.EF(
					ports.ErrCorruptData,
					domi18n.KeyCommonMismatch,
					domi18n.Str("field", "resume_prefix_size"),
					domi18n.Int64("expected", expectedSize),
					domi18n.Int64("actual", size),
				)
			}
			_, copyErr := io.Copy(io.MultiWriter(crcH, shaH), r)
			return copyErr
		})
	})
	if err != nil {
		return 0, nil, err
	}
	return crcH.Sum32(), shaH, nil
}

func (m *localReceiveManager) OnFileComplete(_ context.Context, res zproto.FileResult) error {
	sink := m.active
	if sink == nil {
		return domi18n.EF(domzmodem.ErrProtocol, domi18n.KeyCommonNotInitialized)
	}
	if err := sink.commit(res); err != nil {
		m.cleanupActive()
		return err
	}
	m.active = nil
	if m.opts.Progress != nil {
		m.opts.Progress.MarkFileDone(res.TotalOffset)
	}

	status := FileStatusCompleted
	if res.ResumedFrom > 0 {
		status = FileStatusResumed
	}
	localPath := joinLocalDisplayPath(m.opts.DownloadDir, sink.finalDest)
	dig := security.DigestFromSHA256([sha256.Size]byte(sink.hasher.Sum(nil)))
	m.results = append(m.results, FileTransferResult{
		FileName:         sink.finalDest.String(),
		RemoteName:       sink.rawMeta.Name,
		LocalPath:        localPath,
		BytesTransferred: uint64(max(res.Bytes, 0)),
		TotalSize:        uint64(max(res.TotalOffset, 0)),
		ResumedFrom:      uint64(max(res.ResumedFrom, 0)),
		Status:           status,
		Digest:           algebraic.Some(dig),
		ModTimePreserved: sink.modTimePreserved,
		Duration:         algebraic.FromStdDuration(m.since(sink.startedAt)),
	})
	return nil
}

func (m *localReceiveManager) recordSkipped(dest pathalg.LocalRootedDest, raw zproto.FileMeta) {
	total := uint64(0)
	if raw.HasSize && raw.Size > 0 {
		total = uint64(raw.Size)
	}
	m.results = append(m.results, FileTransferResult{
		FileName:   dest.String(),
		RemoteName: raw.Name,
		LocalPath:  joinLocalDisplayPath(m.opts.DownloadDir, dest),
		TotalSize:  total,
		Status:     FileStatusSkipped,
	})
}

func (m *localReceiveManager) cleanupActive() {
	sink := m.active
	m.active = nil
	if sink == nil || sink.committed {
		return
	}
	if !sink.inPlaceResume && sink.stageDest.IsValid() {
		m.removeBestEffort(sink.stageDest)
	}
	if sink.reservedFinal && sink.finalDest.IsValid() {
		m.removeBestEffort(sink.finalDest)
	}
}

func (m *localReceiveManager) removeBestEffort(dest pathalg.LocalRootedDest) {
	_ = m.opts.ScopedFS.WithRoot(m.opts.DownloadDir, func(root ports.RootHandle) error {
		return root.Remove(dest)
	})
}

func (m *localReceiveManager) Results() []FileTransferResult { return m.results }

func (m *localReceiveManager) Summary(startedAt time.Time, stderr string) TransferSummary {
	return buildTransferSummary(domzmodem.DirectionReceive, m.results, m.since(startedAt), stderr)
}
