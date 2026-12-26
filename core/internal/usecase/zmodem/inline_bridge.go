package zmodem

import (
	"context"
	"time"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	domzmodem "github.com/wentf9/xops-cli/core/domain/zmodem"
	"github.com/wentf9/xops-cli/core/internal/gate"
	"github.com/wentf9/xops-cli/core/internal/usecase/zmodem/internal/zproto"
	"github.com/wentf9/xops-cli/core/internal/usecase/zmodem/internal/zrelay"
	"github.com/wentf9/xops-cli/core/ports"
)

// InlineTransport aliases zrelay.Transport for session runtime callers without
// leaking the internal zrelay package across usecase boundaries.
type InlineTransport = zrelay.Transport

// InlineSessionSpec carries session-scoped identity, authorization baseline,
// and optional per-session ZMODEM overrides into NewInlineHandler.
type InlineSessionSpec struct {
	NodeID       string
	Baseline     gate.AuthorizedBaseline
	AuditBaseCtx context.Context
	Override     algebraic.Option[domzmodem.SessionOverride]
}

// InlineHandlerFactory constructs session-scoped inline ZMODEM handlers for
// interactive CLI PTY sessions. MCP sandboxes leave this factory nil.
type InlineHandlerFactory interface {
	NewInlineHandler(spec InlineSessionSpec) (*InlineHandler, error)
}

var _ InlineHandlerFactory = (*Service)(nil)

// InlineHandler drives inline interactive SSH ZMODEM detection and three-stage
// phase handover for one interactive SSH session.
//
//xops:opaque
//xops:failclosed
type InlineHandler struct {
	ctrl            *zrelay.Controller
	explicitEnabled bool
	valid           bool
}

// IsValid reports whether h was constructed via NewInlineHandler.
func (h *InlineHandler) IsValid() bool { return h != nil && h.valid && h.ctrl != nil }

// IsZero reports whether h is nil or uninitialized.
func (h *InlineHandler) IsZero() bool { return !h.IsValid() }

// ExplicitEnabled reports whether the operator explicitly passed --zmodem for
// this session (used by DirectNativeTTY sessions to fail closed rather than
// silently skipping inline ZMODEM).
func (h *InlineHandler) ExplicitEnabled() bool {
	return h.IsValid() && h.explicitEnabled
}

// RunSession runs the interactive session relay loop with inline ZMODEM support.
func (h *InlineHandler) RunSession(ctx context.Context, tr InlineTransport) error {
	if !h.IsValid() {
		return ErrServiceNotInitialized
	}
	return h.ctrl.Run(ctx, tr)
}

// NewInlineHandler builds a session-scoped InlineHandler for an interactive
// SSH PTY session. It returns (nil, nil) when inline ZMODEM is disabled by
// config/override, when the service/gate runs under strict_agent policy, or
// when local filesystem adapters are absent (such as MCP sandboxes).
func (s *Service) NewInlineHandler(spec InlineSessionSpec) (*InlineHandler, error) {
	if !s.IsValid() {
		return nil, nil
	}
	if s.gate.Profile() == gate.PolicyProfileStrictAgent {
		return nil, nil
	}
	if spec.Baseline.IsValid() && spec.Baseline.Profile() == gate.PolicyProfileStrictAgent {
		return nil, nil
	}
	cfg, err := resolveEffectiveConfig(s.defaultConfig, algebraic.None[domzmodem.Config](), spec.Override)
	if err != nil {
		return nil, err
	}
	if !cfg.Enabled() {
		return nil, nil
	}
	if s.scopedFS == nil && s.operatorReadFS == nil {
		return nil, nil
	}
	explicitEnabled := false
	if ov, ok := spec.Override.Get(); ok && ov.IsValid() {
		explicitEnabled = ov.ExplicitEnabled()
	}

	backend := &inlineServiceBackend{
		scopedFS:       s.scopedFS,
		operatorReadFS: s.operatorReadFS,
		clock:          s.clock,
		entropy:        s.entropy,
		interaction:    s.interaction,
		cfg:            cfg,
	}
	ctrl, err := zrelay.NewController(zrelay.ControllerConfig{
		Config:       cfg,
		HostLabel:    spec.NodeID,
		Clock:        s.clock,
		FilePicker:   s.filePicker,
		Interaction:  s.interaction,
		Gate:         s.gate,
		Baseline:     spec.Baseline,
		AuditBaseCtx: spec.AuditBaseCtx,
		Backend:      backend,
	})
	if err != nil {
		return nil, err
	}
	return &InlineHandler{
		ctrl:            ctrl,
		explicitEnabled: explicitEnabled,
		valid:           true,
	}, nil
}

type inlineServiceBackend struct {
	scopedFS       ports.ScopedRootFS
	operatorReadFS ports.OperatorReadFS
	clock          ports.Clock
	entropy        ports.Entropy
	interaction    ports.InteractionPort
	cfg            domzmodem.Config
}

func (b *inlineServiceBackend) PrepareUpload(ctx context.Context, paths []pathalg.LocalSourcePath) (zrelay.UploadBatch, error) {
	sources, totalBytes, err := prepareLocalSources(ctx, b.operatorReadFS, paths, pathalg.SymlinkReject, b.cfg.MaxFiles(), b.cfg.MaxFileSize())
	if err != nil {
		return nil, err
	}
	return &inlineUploadBatch{
		sources:    sources,
		totalBytes: totalBytes,
	}, nil
}

func (b *inlineServiceBackend) NewDownloadSession(confirmFn zrelay.ConfirmFunc, overwriteFn zrelay.OverwriteFunc) (zrelay.DownloadSession, error) {
	if b.scopedFS == nil {
		return nil, domi18n.EF(ports.ErrUnsupported, domi18n.KeyCommonMissingDep, domi18n.Str("component", "ScopedRootFS"))
	}
	dlDir, ok := b.cfg.DownloadDir().Get()
	if !ok || !dlDir.IsValid() {
		var err error
		dlDir, err = pathalg.ParseLocalDirFor(".", ports.LocalPathFlavorOf(b.scopedFS))
		if err != nil {
			return nil, err
		}
	}
	mgr, err := newLocalReceiveManager(localReceiveOptions{
		ScopedFS:         b.scopedFS,
		DownloadDir:      dlDir,
		Config:           b.cfg,
		Clock:            b.clock,
		Entropy:          b.entropy,
		Interaction:      b.interaction,
		AllowInteraction: true,
		ConfirmPrompt:    adaptConfirmFunc(confirmFn),
		OverwritePrompt:  adaptOverwriteFunc(overwriteFn),
	})
	if err != nil {
		return nil, err
	}
	return &inlineDownloadSession{
		dir: dlDir,
		mgr: mgr,
	}, nil
}

type inlineUploadBatch struct {
	sources    []*localSendSource
	totalBytes uint64
}

func (b *inlineUploadBatch) Sources() []zproto.SendSource { return asProtoSendSources(b.sources) }
func (b *inlineUploadBatch) TotalBytes() uint64           { return b.totalBytes }

func (b *inlineUploadBatch) Finalize(ctx context.Context, protoResults []zproto.FileResult, dur time.Duration) []zrelay.AuditFileRecord {
	files, _ := finalizeSendResults(ctx, b.sources, protoResults, dur, nil)
	return toAuditRecords(domzmodem.DirectionSend, files)
}

func (b *inlineUploadBatch) Release() {
	for _, src := range b.sources {
		src.Release()
	}
}

type inlineDownloadSession struct {
	dir pathalg.LocalDir
	mgr *localReceiveManager
}

func (s *inlineDownloadSession) DownloadDir() pathalg.LocalDir { return s.dir }

func (s *inlineDownloadSession) OnFileOffer(ctx context.Context, raw zproto.FileMeta) (zproto.FileDecision, error) {
	return s.mgr.OnFileOffer(ctx, raw)
}

func (s *inlineDownloadSession) OnFileComplete(ctx context.Context, res zproto.FileResult) error {
	return s.mgr.OnFileComplete(ctx, res)
}

func (s *inlineDownloadSession) Cleanup() { s.mgr.cleanupActive() }

func (s *inlineDownloadSession) Results() []zrelay.AuditFileRecord {
	return toAuditRecords(domzmodem.DirectionReceive, s.mgr.Results())
}

func toAuditRecords(dir domzmodem.Direction, files []FileTransferResult) []zrelay.AuditFileRecord {
	out := make([]zrelay.AuditFileRecord, 0, len(files))
	for _, f := range files {
		out = append(out, zrelay.AuditFileRecord{
			Direction:        dir,
			FileName:         f.FileName,
			LocalPath:        f.LocalPath,
			BytesTransferred: f.BytesTransferred,
			TotalSize:        f.TotalSize,
			ResumedFrom:      f.ResumedFrom,
			Status:           f.Status.String(),
			Digest:           f.Digest,
			Error:            f.Error,
		})
	}
	return out
}

func adaptConfirmFunc(fn zrelay.ConfirmFunc) ConfirmDownloadFunc {
	if fn == nil {
		return nil
	}
	return func(ctx context.Context, meta domzmodem.FileMeta, destDir pathalg.LocalDir) (ConfirmAction, error) {
		act, err := fn(ctx, meta, destDir)
		if err != nil {
			return ConfirmActionInvalid, err
		}
		switch act {
		case zrelay.ConfirmAccept:
			return ConfirmActionAccept, nil
		case zrelay.ConfirmAcceptAll:
			return ConfirmActionAcceptAll, nil
		case zrelay.ConfirmSkip:
			return ConfirmActionSkip, nil
		case zrelay.ConfirmAbort:
			return ConfirmActionAbort, nil
		default:
			return ConfirmActionInvalid, domzmodem.ErrRejected
		}
	}
}

func adaptOverwriteFunc(fn zrelay.OverwriteFunc) OverwritePromptFunc {
	if fn == nil {
		return nil
	}
	return func(ctx context.Context, meta domzmodem.FileMeta, existingSize int64, canResume bool) (OverwriteAction, error) {
		act, err := fn(ctx, meta, existingSize, canResume)
		if err != nil {
			return OverwriteActionInvalid, err
		}
		switch act {
		case zrelay.OverwriteReplace:
			return OverwriteActionOverwrite, nil
		case zrelay.OverwriteRename:
			return OverwriteActionRename, nil
		case zrelay.OverwriteResume:
			return OverwriteActionResume, nil
		case zrelay.OverwriteSkip:
			return OverwriteActionSkip, nil
		case zrelay.OverwriteReplaceAll:
			return OverwriteActionOverwriteAll, nil
		case zrelay.OverwriteSkipAll:
			return OverwriteActionSkipAll, nil
		case zrelay.OverwriteAbort:
			return OverwriteActionAbort, nil
		default:
			return OverwriteActionInvalid, domzmodem.ErrRejected
		}
	}
}
