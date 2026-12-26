package zmodem

import (
	"context"
	"io"
	"time"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/domain/plan"
	"github.com/wentf9/xops-cli/core/domain/security"
	domzmodem "github.com/wentf9/xops-cli/core/domain/zmodem"
	"github.com/wentf9/xops-cli/core/events"
	"github.com/wentf9/xops-cli/core/internal/foundation/trace"
	"github.com/wentf9/xops-cli/core/internal/usecase/internal/opstream"
	"github.com/wentf9/xops-cli/core/internal/usecase/zmodem/internal/zproto"
	"github.com/wentf9/xops-cli/core/ports"
)

// RunLocalRZ runs a standalone local stdio ZMODEM receiver (xops rz) using only
// lightweight local dependencies without requiring an Engine, Gate, or Pool.
func RunLocalRZ(ctx context.Context, deps LocalStdioDeps, req LocalRZRequest) (TransferSummary, error) {
	defer opstream.CloseStream(req.OperationStream)
	if ctx == nil {
		return TransferSummary{Direction: domzmodem.DirectionReceive}, ErrNilContext
	}
	if err := ctx.Err(); err != nil {
		return TransferSummary{Direction: domzmodem.DirectionReceive}, err
	}
	cfg, err := resolveEffectiveConfig(domzmodem.DefaultConfig(), req.Config, req.Override)
	if err != nil {
		return TransferSummary{Direction: domzmodem.DirectionReceive}, err
	}
	if !cfg.Enabled() {
		return TransferSummary{Direction: domzmodem.DirectionReceive}, domzmodem.ErrDisabled
	}
	downloadDir := req.DownloadDir
	if !downloadDir.IsValid() {
		if d, ok := cfg.DownloadDir().Get(); ok && d.IsValid() {
			downloadDir = d
		}
	}
	if !downloadDir.IsValid() {
		return TransferSummary{Direction: domzmodem.DirectionReceive}, domi18n.EF(
			ErrInvalidRequest,
			domi18n.KeyCommonFieldRequired,
			domi18n.Str("field", "download_dir"),
		)
	}

	startedAt := nowFromClock(deps.Clock)
	emitter, opID := buildLocalEmitter(req.OperationStream, deps.Clock, deps.Entropy)
	if emitter != nil {
		emitter.EmitStarted(ctx, security.CapabilityTransfer, "zmodem", "local_rz", algebraic.None[plan.PlanDigest](), "zmodem rz -> "+downloadDir.String())
	}
	tracker := newProgressTracker(ctx, deps.Clock, emitter, opID, domzmodem.DirectionReceive, 0, 0, req.OnProgress)

	mgr, err := newLocalReceiveManager(localReceiveOptions{
		ScopedFS:         deps.ScopedFS,
		DownloadDir:      downloadDir,
		Config:           cfg,
		Clock:            deps.Clock,
		Entropy:          deps.Entropy,
		Interaction:      deps.Interaction,
		AllowInteraction: false, // Never read interactive prompts from ZMODEM wire stdin.
		ConfirmPrompt:    req.ConfirmPrompt,
		OverwritePrompt:  req.OverwritePrompt,
		Progress:         tracker,
	})
	if err != nil {
		emitLocalCompleted(ctx, emitter, startedAt, err)
		return TransferSummary{Direction: domzmodem.DirectionReceive}, err
	}
	defer mgr.cleanupActive()

	runErr := withLocalStdioWire(ctx, deps.Terminal, req.Stdin, req.Stdout, req.DisableRawTTY, func(r io.Reader, w io.Writer) error {
		rx := zproto.NewReceiver(zproto.ReceiverOptions{
			Clock:            deps.Clock,
			EscapeCtrlChars:  cfg.EscapeCtrlChars(),
			BufSize:          clampReceiverBufSize(cfg.WindowSize()),
			HandshakeTimeout: cfg.HandshakeTimeout().Std(),
			IdleTimeout:      cfg.IdleTimeout().Std(),
			MaxFiles:         cfg.MaxFiles(),
			MaxFileSize:      cfg.MaxFileSize(),
			OnFileOffer:      mgr.OnFileOffer,
			OnFileComplete:   mgr.OnFileComplete,
			OnProgress:       tracker.OnProtoProgress,
		})
		_, rErr := rx.Receive(ctx, r, w)
		return mapProtoErr(rErr)
	})
	summary := mgr.Summary(startedAt, "")
	emitLocalCompleted(ctx, emitter, startedAt, runErr)
	return summary, runErr
}

// RunLocalSZ runs a standalone local stdio ZMODEM sender (xops sz) using only
// lightweight local dependencies without requiring an Engine, Gate, or Pool.
func RunLocalSZ(ctx context.Context, deps LocalStdioDeps, req LocalSZRequest) (TransferSummary, error) {
	defer opstream.CloseStream(req.OperationStream)
	if ctx == nil {
		return TransferSummary{Direction: domzmodem.DirectionSend}, ErrNilContext
	}
	if err := ctx.Err(); err != nil {
		return TransferSummary{Direction: domzmodem.DirectionSend}, err
	}
	cfg, err := resolveEffectiveConfig(domzmodem.DefaultConfig(), req.Config, req.Override)
	if err != nil {
		return TransferSummary{Direction: domzmodem.DirectionSend}, err
	}
	if !cfg.Enabled() {
		return TransferSummary{Direction: domzmodem.DirectionSend}, domzmodem.ErrDisabled
	}

	startedAt := nowFromClock(deps.Clock)
	sources, totalBytes, err := prepareLocalSources(ctx, deps.OperatorReadFS, req.LocalFiles, req.SymlinkPolicy, cfg.MaxFiles(), cfg.MaxFileSize())
	if err != nil {
		return TransferSummary{Direction: domzmodem.DirectionSend}, err
	}
	defer func() {
		for _, src := range sources {
			src.Release()
		}
	}()

	emitter, opID := buildLocalEmitter(req.OperationStream, deps.Clock, deps.Entropy)
	if emitter != nil {
		emitter.EmitStarted(ctx, security.CapabilityTransfer, "zmodem", "local_sz", algebraic.None[plan.PlanDigest](), "zmodem sz")
	}
	tracker := newProgressTracker(ctx, deps.Clock, emitter, opID, domzmodem.DirectionSend, totalBytes, uint32(len(sources)), req.OnProgress)

	var protoResults []zproto.FileResult
	runErr := withLocalStdioWire(ctx, deps.Terminal, req.Stdin, req.Stdout, req.DisableRawTTY, func(r io.Reader, w io.Writer) error {
		sender := zproto.NewSender(zproto.SenderOptions{
			Clock:            deps.Clock,
			EscapeCtrlChars:  cfg.EscapeCtrlChars(),
			WindowSize:       cfg.WindowSize(),
			BlockSize:        cfg.BlockSize(),
			HandshakeTimeout: cfg.HandshakeTimeout().Std(),
			IdleTimeout:      cfg.IdleTimeout().Std(),
			SendRZPrefix:     req.SendRZPrefix,
			OnProgress:       tracker.OnProtoProgress,
		})
		var sErr error
		protoResults, sErr = sender.Send(ctx, r, w, asProtoSendSources(sources))
		return mapProtoErr(sErr)
	})
	dur := elapsedSince(deps.Clock, startedAt)
	files, _ := finalizeSendResults(ctx, sources, protoResults, dur, nil)
	summary := buildTransferSummary(domzmodem.DirectionSend, files, dur, "")
	emitLocalCompleted(ctx, emitter, startedAt, runErr)
	return summary, runErr
}

// RunLocalRZ runs a local stdio ZMODEM receiver using the Service's configured
// local filesystem, terminal, clock, entropy, and default ZMODEM config.
func (s *Service) RunLocalRZ(ctx context.Context, req LocalRZRequest) (TransferSummary, error) {
	if err := s.checkReadyCtx(ctx); err != nil {
		opstream.CloseStream(req.OperationStream)
		return TransferSummary{Direction: domzmodem.DirectionReceive}, err
	}
	if req.Config.IsNone() {
		req.Config = algebraic.Some(s.defaultConfig)
	}
	return RunLocalRZ(ctx, s.localStdioDeps(), req)
}

// RunLocalSZ runs a local stdio ZMODEM sender using the Service's configured
// local filesystem, terminal, clock, entropy, and default ZMODEM config.
func (s *Service) RunLocalSZ(ctx context.Context, req LocalSZRequest) (TransferSummary, error) {
	if err := s.checkReadyCtx(ctx); err != nil {
		opstream.CloseStream(req.OperationStream)
		return TransferSummary{Direction: domzmodem.DirectionSend}, err
	}
	if req.Config.IsNone() {
		req.Config = algebraic.Some(s.defaultConfig)
	}
	return RunLocalSZ(ctx, s.localStdioDeps(), req)
}

//xops:syncclosure
func withLocalStdioWire(
	ctx context.Context,
	terminal ports.TerminalPort,
	stdin io.Reader,
	stdout io.Writer,
	disableRawTTY bool,
	fn func(r io.Reader, w io.Writer) error,
) error {
	if stdin == nil || stdout == nil {
		return domi18n.EF(ErrInvalidRequest, domi18n.KeyCommonFieldRequired, domi18n.Str("field", "stdin/stdout"))
	}
	if !disableRawTTY && terminal != nil && terminal.IsInteractive() {
		return terminal.WithRawTerminal(ctx, func(_ ports.TerminalHandle) error {
			return terminal.WrapCancelableStdin(ctx, stdin, func(cancelIn io.Reader) error {
				return fn(cancelIn, stdout)
			})
		})
	}
	if terminal != nil {
		return terminal.WrapCancelableStdin(ctx, stdin, func(cancelIn io.Reader) error {
			return fn(cancelIn, stdout)
		})
	}
	return fn(stdin, stdout)
}

func nowFromClock(clk ports.Clock) time.Time {
	if clk != nil {
		return clk.Now().UTC().Round(0)
	}
	return time.Now().UTC().Round(0)
}

func buildLocalEmitter(stream *events.OperationStream, clk ports.Clock, entropy ports.Entropy) (*opstream.Emitter, security.OperationID) {
	if stream == nil || clk == nil {
		return nil, algebraic.Zero[security.OperationID]()
	}
	tid := stream.TraceID()
	oid := stream.OperationID()
	if (!tid.IsValid() || !oid.IsValid()) && entropy != nil {
		if genT, err := trace.NewTraceIDFrom(entropy); err == nil {
			tid = genT
		}
		if genO, err := trace.NewOpIDFrom(entropy); err == nil {
			oid = genO
		}
	}
	em := opstream.New(opstream.EmitterSpec{
		Stream:      stream,
		Clock:       clk,
		TraceID:     tid,
		OperationID: oid,
		Capability:  security.CapabilityTransfer,
	})
	return em, oid
}

func emitLocalCompleted(ctx context.Context, emitter *opstream.Emitter, startedAt time.Time, finalErr error) {
	if emitter == nil {
		return
	}
	code, msg := "", "completed"
	if finalErr != nil {
		code = opstream.ClassifyErrorCode(finalErr, "zmodem_error")
		msg = finalErr.Error()
	}
	emitter.EmitCompleted(ctx, security.CapabilityTransfer, startedAt, nil, finalErr == nil, code, msg)
}
