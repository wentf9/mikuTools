package zrelay

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"

	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	domzmodem "github.com/wentf9/xops-cli/core/domain/zmodem"
	"github.com/wentf9/xops-cli/core/internal/usecase/zmodem/internal/zproto"
	"github.com/wentf9/xops-cli/core/ports"
)

// --- Phase 2 & 3: Upload (remote rz sent ZRINIT) ---

func (st *sessionState) handleUploadTrigger(initialZRInit zproto.Header) (bool, error) {
	st.notifyPhase("pick_or_confirm")
	if st.ctrl.cfg.FilePicker == nil {
		st.abortRemoteProtocol("\r\n[zmodem] upload unavailable: no local file picker configured\r\n")
		return false, nil
	}

	hostLabel := ""
	if strings.TrimSpace(st.ctrl.cfg.HostLabel) != "" {
		hostLabel = domzmodem.DisplaySafeName(st.ctrl.cfg.HostLabel)
	}
	reqSpec := ports.FilePickerRequestSpec{
		Title:         "Select file(s) to upload via ZMODEM",
		InitialDir:    st.ctrl.cfg.Config.DownloadDir(),
		MultiSelect:   true,
		PreferredMode: st.ctrl.cfg.Config.FilePicker(),
		HostLabel:     hostLabel,
		MaxFiles:      st.ctrl.cfg.Config.MaxFiles(),
	}
	pickerReq, err := ports.NewFilePickerRequest(reqSpec)
	if err != nil {
		st.abortRemoteProtocol(fmt.Sprintf("\r\n[zmodem] upload canceled: %s\r\n", domzmodem.DisplaySafeName(err.Error())))
		return false, nil
	}

	var (
		pickRes ports.FilePickerResult
		pickErr error
	)
	keeperOut, err := WithHeartbeatKeeper(
		st.sessCtx, st.remoteReader, st.ctrl.cfg.Clock, KeeperModeUpload,
		st.ctrl.cfg.Config.EscapeCtrlChars(),
		st.ctrl.cfg.Config.IdleTimeout().Std(), st.ctrl.cfg.Hooks,
		func(pickCtx context.Context) error {
			pickRes, pickErr = st.ctrl.cfg.FilePicker.PickFiles(pickCtx, pickerReq)
			return nil
		},
	)
	if st.sessCtx.Err() != nil {
		return false, st.sessCtx.Err()
	}
	if err != nil {
		return false, err
	}
	if keeperOut.RemoteEOF {
		return true, nil
	}
	if keeperOut.RemoteAborted {
		st.drainLeadingCancelNoise()
		st.pendingNotice = "\r\n[zmodem] upload canceled by remote\r\n"
		return false, nil
	}
	if pickErr != nil || !pickRes.IsValid() {
		msg := "\r\n[zmodem] upload canceled\r\n"
		if pickErr != nil && !errors.Is(pickErr, ports.ErrInteractionCanceled) && !errors.Is(pickErr, domzmodem.ErrNoFilesSelected) {
			msg = fmt.Sprintf("\r\n[zmodem] upload canceled: %s\r\n", domzmodem.DisplaySafeName(pickErr.Error()))
		}
		st.abortRemoteProtocol(msg)
		return false, nil
	}

	batch, prepErr := st.ctrl.cfg.Backend.PrepareUpload(st.sessCtx, pickRes.Paths())
	if prepErr != nil {
		st.abortRemoteProtocol(fmt.Sprintf("\r\n[zmodem] upload failed: %s\r\n", domzmodem.DisplaySafeName(prepErr.Error())))
		return false, nil
	}
	defer batch.Release()

	zrinitHdr := initialZRInit
	if keeperOut.LatestZRInit != nil {
		zrinitHdr = *keeperOut.LatestZRInit
	}
	return st.runActiveUpload(batch, zrinitHdr)
}

func (st *sessionState) runActiveUpload(batch UploadBatch, zrinitHdr zproto.Header) (bool, error) {
	st.notifyPhase("active_transfer")
	if st.ctrl.cfg.Hooks != nil && st.ctrl.cfg.Hooks.OnTransferStarting != nil {
		st.ctrl.cfg.Hooks.OnTransferStarting(domzmodem.DirectionSend)
	}

	startedAt := nowFromClock(st.ctrl.cfg.Clock)
	var (
		protoResults []zproto.FileResult
		sendErr      error
		records      []AuditFileRecord
		userCanceled atomic.Bool
	)
	rawErr := st.runRawTransferPhase(domzmodem.DirectionSend, &userCanceled, func(txCtx context.Context, prog *progressRenderer) (string, error) {
		sender := zproto.NewSender(zproto.SenderOptions{
			Clock:            st.ctrl.cfg.Clock,
			EscapeCtrlChars:  st.ctrl.cfg.Config.EscapeCtrlChars(),
			WindowSize:       st.ctrl.cfg.Config.WindowSize(),
			BlockSize:        st.ctrl.cfg.Config.BlockSize(),
			HandshakeTimeout: st.ctrl.cfg.Config.HandshakeTimeout().Std(),
			IdleTimeout:      st.ctrl.cfg.Config.IdleTimeout().Std(),
			PassiveZRInit:    &zrinitHdr,
			OnProgress:       prog.OnProgress,
			OnUnconsumed:     st.remoteReader.Unread,
		})
		protoResults, sendErr = sender.Send(txCtx, st.remoteReader, st.remoteIn, batch.Sources())
		if userCanceled.Load() {
			if sendErr == nil {
				_ = zproto.SendCancel(st.remoteIn)
			}
			if sendErr == nil || errors.Is(sendErr, context.Canceled) {
				sendErr = domzmodem.ErrAborted
			}
		}
		dur := max(nowFromClock(st.ctrl.cfg.Clock).Sub(startedAt), 0)
		records = batch.Finalize(context.WithoutCancel(st.sessCtx), protoResults, dur)
		return formatTransferSummary(domzmodem.DirectionSend, records, sendErr), nil
	})
	var auditErr error
	if len(records) > 0 {
		auditErr = recordInlineBatchSubAudits(st.auditCtx, st.ctrl.cfg.Gate, st.ctrl.cfg.Baseline, records)
	}
	if isCriticalAuditErr(auditErr) {
		st.abortSession()
		return false, auditErr
	}
	if rawErr != nil {
		return false, rawErr
	}
	if st.sessCtx.Err() != nil {
		return false, st.sessCtx.Err()
	}
	if isRemoteEOF(sendErr) {
		return true, nil
	}
	if sendErr != nil {
		if !errors.Is(sendErr, zproto.ErrAborted) && !errors.Is(sendErr, domzmodem.ErrAborted) && !userCanceled.Load() {
			_ = zproto.SendCancel(st.remoteIn)
		}
		st.drainLeadingCancelNoise()
	}
	return false, nil
}

// --- Phase 2 & 3: Download (remote sz sent ZRQINIT) ---

type downloadAuditTracker struct {
	st           *sessionState
	mu           sync.Mutex
	auditedCount int
	criticalErr  error
}

func (t *downloadAuditTracker) flushPending(records []AuditFileRecord) error {
	for t.auditedCount < len(records) {
		rec := records[t.auditedCount]
		t.auditedCount++
		if aErr := recordInlineFileSubAudit(t.st.auditCtx, t.st.ctrl.cfg.Gate, t.st.ctrl.cfg.Baseline, rec); isCriticalAuditErr(aErr) {
			t.mu.Lock()
			if t.criticalErr == nil {
				t.criticalErr = aErr
			}
			t.mu.Unlock()
			return aErr
		}
	}
	return nil
}

func (t *downloadAuditTracker) critical() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.criticalErr
}

type progressSlot struct {
	mu  sync.Mutex
	cur *progressRenderer
}

func (s *progressSlot) set(p *progressRenderer) {
	s.mu.Lock()
	s.cur = p
	s.mu.Unlock()
}

func (s *progressSlot) onProgress(ev zproto.ProgressEvent) {
	s.mu.Lock()
	p := s.cur
	s.mu.Unlock()
	if p != nil {
		p.OnProgress(ev)
	}
}

func (st *sessionState) handleDownloadTrigger() (bool, error) {
	st.notifyPhase("pick_or_confirm")
	var remoteEOF atomic.Bool
	dlSess, err := st.ctrl.cfg.Backend.NewDownloadSession(
		st.makeConfirmPrompt(&remoteEOF),
		st.makeOverwritePrompt(&remoteEOF),
	)
	if err != nil {
		st.abortRemoteProtocol(fmt.Sprintf("\r\n[zmodem] download failed: %s\r\n", domzmodem.DisplaySafeName(err.Error())))
		return false, nil
	}
	defer dlSess.Cleanup()

	auditor := &downloadAuditTracker{st: st}
	progSlot := &progressSlot{}
	onFileComplete := func(cCtx context.Context, res zproto.FileResult) error {
		if cErr := dlSess.OnFileComplete(cCtx, res); cErr != nil {
			return cErr
		}
		return auditor.flushPending(dlSess.Results())
	}

	rx := zproto.NewReceiver(zproto.ReceiverOptions{
		Clock:            st.ctrl.cfg.Clock,
		EscapeCtrlChars:  st.ctrl.cfg.Config.EscapeCtrlChars(),
		BufSize:          clampBufSize(st.ctrl.cfg.Config.WindowSize()),
		HandshakeTimeout: st.ctrl.cfg.Config.HandshakeTimeout().Std(),
		IdleTimeout:      st.ctrl.cfg.Config.IdleTimeout().Std(),
		MaxFiles:         st.ctrl.cfg.Config.MaxFiles(),
		MaxFileSize:      st.ctrl.cfg.Config.MaxFileSize(),
		OnFileOffer:      dlSess.OnFileOffer,
		OnFileComplete:   onFileComplete,
		OnProgress:       progSlot.onProgress,
		OnUnconsumed:     st.remoteReader.Unread,
		WrapFileTransfer: st.makeDownloadTransferWrapper(progSlot),
	})

	_, rxErr := rx.Receive(st.sessCtx, st.remoteReader, st.remoteIn)
	all := dlSess.Results()
	_ = auditor.flushPending(all)
	if critErr := auditor.critical(); critErr != nil {
		st.abortSession()
		return false, critErr
	}
	if st.sessCtx.Err() != nil {
		return false, st.sessCtx.Err()
	}
	if remoteEOF.Load() || isRemoteEOF(rxErr) {
		return true, nil
	}
	if rxErr != nil {
		st.drainLeadingCancelNoise()
	}
	st.pendingNotice = formatTransferSummary(domzmodem.DirectionReceive, all, rxErr)
	return false, nil
}

func (st *sessionState) makeDownloadTransferWrapper(
	progSlot *progressSlot,
) func(context.Context, zproto.FileMeta, func(context.Context) error) error {
	return func(_ context.Context, _ zproto.FileMeta, runData func(context.Context) error) error {
		st.notifyPhase("active_transfer")
		if st.ctrl.cfg.Hooks != nil && st.ctrl.cfg.Hooks.OnTransferStarting != nil {
			st.ctrl.cfg.Hooks.OnTransferStarting(domzmodem.DirectionReceive)
		}
		var userCanceled atomic.Bool
		var fileErr error
		rawErr := st.runRawTransferPhase(domzmodem.DirectionReceive, &userCanceled, func(txCtx context.Context, prog *progressRenderer) (string, error) {
			progSlot.set(prog)
			defer progSlot.set(nil)
			fileErr = runData(txCtx)
			return "", nil
		})
		if rawErr != nil {
			return rawErr
		}
		if userCanceled.Load() {
			if fileErr == nil {
				_ = zproto.SendCancel(st.remoteIn)
			}
			return domzmodem.ErrAborted
		}
		return fileErr
	}
}

func (st *sessionState) makeConfirmPrompt(remoteEOF *atomic.Bool) ConfirmFunc {
	return func(ctx context.Context, meta domzmodem.FileMeta, destDir pathalg.LocalDir) (ConfirmAction, error) {
		st.notifyPhase("pick_or_confirm")
		if st.ctrl.cfg.Interaction == nil || !st.ctrl.cfg.Interaction.CanInteract() {
			return ConfirmInvalid, domi18n.WrapSentinel(domzmodem.ErrRejected, ports.ErrInteractionUnavailable)
		}
		sizeLabel := "unknown size"
		if sz, ok := meta.Size().Get(); ok {
			sizeLabel = FormatByteCount(sz)
		}
		hostPrefix := ""
		if st.ctrl.cfg.HostLabel != "" {
			hostPrefix = fmt.Sprintf(" from %s", domzmodem.DisplaySafeName(st.ctrl.cfg.HostLabel))
		}
		promptText := fmt.Sprintf("Receive %s (%s)%s into %s? [y]es / [n]o / [a]ll / [c]ancel",
			meta.DisplayName(), sizeLabel, hostPrefix, domzmodem.DisplaySafeName(destDir.String()))
		req, err := ports.NewTextPromptRequest(ports.TextPromptRequestSpec{
			Title:      "ZMODEM download confirmation",
			Prompt:     promptText,
			Subject:    meta.DisplayName(),
			AllowEmpty: true,
		})
		if err != nil {
			return ConfirmInvalid, err
		}

		var (
			ans    string
			ansErr error
		)
		keeperOut, kErr := WithHeartbeatKeeper(
			ctx, st.remoteReader, st.ctrl.cfg.Clock, KeeperModeDownload,
			st.ctrl.cfg.Config.EscapeCtrlChars(),
			st.ctrl.cfg.Config.IdleTimeout().Std(), st.ctrl.cfg.Hooks,
			func(promptCtx context.Context) error {
				ans, ansErr = st.ctrl.cfg.Interaction.PromptText(promptCtx, req)
				return nil
			},
		)
		if kErr != nil {
			return ConfirmInvalid, kErr
		}
		if keeperOut.RemoteEOF {
			remoteEOF.Store(true)
			return ConfirmAbort, io.EOF
		}
		if keeperOut.RemoteAborted {
			return ConfirmAbort, zproto.ErrAborted
		}
		if ansErr != nil {
			return ConfirmAbort, ansErr
		}
		return parseConfirmAnswer(ans), nil
	}
}

func (st *sessionState) makeOverwritePrompt(remoteEOF *atomic.Bool) OverwriteFunc {
	return func(ctx context.Context, meta domzmodem.FileMeta, existingSize int64, canResume bool) (OverwriteAction, error) {
		st.notifyPhase("pick_or_confirm")
		if st.ctrl.cfg.Interaction == nil || !st.ctrl.cfg.Interaction.CanInteract() {
			return OverwriteInvalid, domi18n.WrapSentinel(domzmodem.ErrRejected, ports.ErrInteractionUnavailable)
		}
		opts := "[o]verwrite / [r]ename / [s]kip / [a]ll / [c]ancel"
		if canResume {
			opts = "[o]verwrite / [r]ename / [u]resume / [s]kip / [a]ll / [c]ancel"
		}
		promptText := fmt.Sprintf("File %s already exists (%s). %s",
			meta.DisplayName(), FormatByteCount(uint64(max(existingSize, 0))), opts)
		req, err := ports.NewTextPromptRequest(ports.TextPromptRequestSpec{
			Title:      "ZMODEM file conflict",
			Prompt:     promptText,
			Subject:    meta.DisplayName(),
			AllowEmpty: true,
		})
		if err != nil {
			return OverwriteInvalid, err
		}

		var (
			ans    string
			ansErr error
		)
		keeperOut, kErr := WithHeartbeatKeeper(
			ctx, st.remoteReader, st.ctrl.cfg.Clock, KeeperModeDownload,
			st.ctrl.cfg.Config.EscapeCtrlChars(),
			st.ctrl.cfg.Config.IdleTimeout().Std(), st.ctrl.cfg.Hooks,
			func(promptCtx context.Context) error {
				ans, ansErr = st.ctrl.cfg.Interaction.PromptText(promptCtx, req)
				return nil
			},
		)
		if kErr != nil {
			return OverwriteInvalid, kErr
		}
		if keeperOut.RemoteEOF {
			remoteEOF.Store(true)
			return OverwriteAbort, io.EOF
		}
		if keeperOut.RemoteAborted {
			return OverwriteAbort, zproto.ErrAborted
		}
		if ansErr != nil {
			return OverwriteAbort, ansErr
		}
		act := parseOverwriteAnswer(ans)
		if act == OverwriteResume && !canResume {
			return OverwriteSkip, nil
		}
		return act, nil
	}
}

func parseConfirmAnswer(raw string) ConfirmAction {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "y", "yes":
		return ConfirmAccept
	case "a", "all":
		return ConfirmAcceptAll
	case "n", "no", "s", "skip", "":
		return ConfirmSkip
	case "c", "cancel", "q", "quit":
		return ConfirmAbort
	default:
		return ConfirmSkip
	}
}

func parseOverwriteAnswer(raw string) OverwriteAction {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "o", "overwrite", "y", "yes":
		return OverwriteReplace
	case "a", "all", "overwrite-all":
		return OverwriteReplaceAll
	case "r", "rename":
		return OverwriteRename
	case "u", "resume":
		return OverwriteResume
	case "skip-all":
		return OverwriteSkipAll
	case "c", "cancel", "q", "quit":
		return OverwriteAbort
	default:
		return OverwriteSkip
	}
}

func (st *sessionState) abortRemoteProtocol(notice string) {
	st.notifyPhase("abort_to_normal")
	_ = zproto.SendCancel(st.remoteIn)
	st.drainLeadingCancelNoise()
	st.pendingNotice = notice
}

// drainLeadingCancelNoise skips immediate CAN/BS/NUL/XON/XOFF cancel echo
// bytes after an abort while preserving the first non-noise byte (such as a
// shell prompt) intact via Unread.
func (st *sessionState) drainLeadingCancelNoise() {
	if st.remoteReader == nil || st.sessCtx.Err() != nil {
		return
	}
	var buf [256]byte
	drained := 0
	for drained < maxPostCancelNoiseBytes {
		n, timedOut, err := st.remoteReader.ReadContextTimeout(st.sessCtx, st.ctrl.cfg.Clock, st.ctrl.cfg.PostCancelDrainTimeout, buf[:])
		if timedOut || n == 0 {
			return
		}
		idx := 0
		for idx < n && isCancelNoiseByte(buf[idx]) {
			idx++
		}
		drained += idx
		if idx < n {
			st.remoteReader.Unread(buf[idx:n])
			return
		}
		if err != nil {
			return
		}
	}
}

func isCancelNoiseByte(b byte) bool {
	return b == zproto.CAN || b == zproto.BS || b == 0x00 || b == zproto.XON || b == zproto.XOFF
}

func isAbortLike(err error) bool {
	return errors.Is(err, domzmodem.ErrAborted) ||
		errors.Is(err, zproto.ErrAborted) ||
		errors.Is(err, domzmodem.ErrRejected) ||
		errors.Is(err, ports.ErrInteractionCanceled) ||
		errors.Is(err, domzmodem.ErrNoFilesSelected)
}

func clampBufSize(win uint32) uint16 {
	if win == 0 {
		return 0
	}
	if win > 0xffff {
		return 0xffff
	}
	return uint16(win)
}
