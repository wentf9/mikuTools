package zmodem

import (
	"context"
	"errors"
	"io"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wentf9/xops-cli/core/conc"
	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/domain/execution"
	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	"github.com/wentf9/xops-cli/core/domain/plan"
	"github.com/wentf9/xops-cli/core/domain/security"
	domzmodem "github.com/wentf9/xops-cli/core/domain/zmodem"
	"github.com/wentf9/xops-cli/core/internal/gate"
	"github.com/wentf9/xops-cli/core/internal/pool"
	"github.com/wentf9/xops-cli/core/internal/usecase/internal/opstream"
	"github.com/wentf9/xops-cli/core/internal/usecase/zmodem/internal/zproto"
	"github.com/wentf9/xops-cli/core/ports"
)

const (
	defaultPTYTerm = "xterm-256color"
	defaultPTYCols = 80
	defaultPTYRows = 24
)

// SendRemote transfers local files to a remote host by invoking rz (or a custom
// remote receiver command) over SSH and driving zproto.Sender under Gate CapTransfer.
func (s *Service) SendRemote(ctx context.Context, req RemoteSendRequest) (TransferSummary, error) {
	prep, err := s.validateSendRemote(ctx, req)
	if err != nil {
		opstream.CloseStream(req.OperationStream)
		return TransferSummary{Direction: domzmodem.DirectionSend}, err
	}
	return s.runAuthorizedTransfer(ctx, prep.authSpec, func(
		authCtx context.Context,
		auth gate.Authorized[security.CapTransfer],
		emitter *opstream.Emitter,
	) (TransferSummary, error) {
		return s.executeSendRemote(authCtx, auth, emitter, req, prep)
	})
}

// RecvRemote downloads files from a remote host by invoking sz (or a custom
// remote sender command) over SSH and driving zproto.Receiver under Gate CapTransfer.
func (s *Service) RecvRemote(ctx context.Context, req RemoteRecvRequest) (TransferSummary, error) {
	prep, err := s.validateRecvRemote(ctx, req)
	if err != nil {
		opstream.CloseStream(req.OperationStream)
		return TransferSummary{Direction: domzmodem.DirectionReceive}, err
	}
	return s.runAuthorizedTransfer(ctx, prep.authSpec, func(
		authCtx context.Context,
		auth gate.Authorized[security.CapTransfer],
		emitter *opstream.Emitter,
	) (TransferSummary, error) {
		return s.executeRecvRemote(authCtx, auth, emitter, req, prep)
	})
}

type preparedRemoteSend struct {
	targetHop plan.HopSpec
	nodeID    string
	cfg       domzmodem.Config
	cmdPlan   execution.CommandPlan
	priv      resolvedRemotePriv
	authSpec  remoteAuthSpec
}

type preparedRemoteRecv struct {
	targetHop   plan.HopSpec
	nodeID      string
	cfg         domzmodem.Config
	downloadDir pathalg.LocalDir
	cmdPlan     execution.CommandPlan
	priv        resolvedRemotePriv
	authSpec    remoteAuthSpec
}

func (s *Service) validateSendRemote(ctx context.Context, req RemoteSendRequest) (preparedRemoteSend, error) {
	if err := s.checkReadyCtx(ctx); err != nil {
		return preparedRemoteSend{}, err
	}
	hop, nodeID, err := validateRemotePlanAndRisk(req.Plan, req.NodeID, req.Risk)
	if err != nil {
		return preparedRemoteSend{}, err
	}
	if s.operatorReadFS == nil {
		return preparedRemoteSend{}, domi18n.EF(ports.ErrUnsupported, domi18n.KeyCommonMissingDep, domi18n.Str("component", "OperatorReadFS"))
	}
	cfg, err := resolveEffectiveConfig(s.defaultConfig, req.Config, req.Override)
	if err != nil {
		return preparedRemoteSend{}, err
	}
	if !cfg.Enabled() {
		return preparedRemoteSend{}, domzmodem.ErrDisabled
	}
	if err := validateLocalFilesSyntax(req.LocalFiles, req.SymlinkPolicy, cfg.MaxFiles()); err != nil {
		return preparedRemoteSend{}, err
	}
	remoteCmd, err := buildRemoteSendCommand(req.RemoteCmd, req.RemoteDir, cfg.EscapeCtrlChars() || req.UsePTY, req.RemoteOverwrite)
	if err != nil {
		return preparedRemoteSend{}, err
	}
	cmdPlan, err := buildRemoteCommandPlan(remoteCmd, req.UsePTY)
	if err != nil {
		return preparedRemoteSend{}, err
	}
	priv, err := s.resolveRemotePrivilege(req.Privilege)
	if err != nil {
		return preparedRemoteSend{}, err
	}

	var paths []string
	params := map[string]string{
		"remote_cmd": remoteCmd,
		"use_pty":    strconv.FormatBool(req.UsePTY),
		"file_count": strconv.Itoa(len(req.LocalFiles)),
	}
	if dir, ok := req.RemoteDir.Get(); ok {
		paths = []string{dir.String()}
		params["remote_dir"] = dir.String()
	}
	appendPrivParams(params, req.Privilege)
	summary := "zmodem send " + strconv.Itoa(len(req.LocalFiles)) + " file(s) -> " + nodeID
	if dir, ok := req.RemoteDir.Get(); ok {
		summary += ":" + dir.String()
	}
	return preparedRemoteSend{
		targetHop: hop,
		nodeID:    nodeID,
		cfg:       cfg,
		cmdPlan:   cmdPlan,
		priv:      priv,
		authSpec: remoteAuthSpec{
			plan:            req.Plan,
			nodeID:          nodeID,
			action:          "zmodem_send",
			summary:         summary,
			auditCommand:    remoteCmd,
			paths:           paths,
			params:          params,
			defaultRisk:     security.RiskModerate,
			requestedRisk:   req.Risk,
			privilegeActive: priv.active,
			approver:        req.Approver,
			stream:          req.OperationStream,
		},
	}, nil
}

func (s *Service) validateRecvRemote(ctx context.Context, req RemoteRecvRequest) (preparedRemoteRecv, error) {
	if err := s.checkReadyCtx(ctx); err != nil {
		return preparedRemoteRecv{}, err
	}
	hop, nodeID, err := validateRemotePlanAndRisk(req.Plan, req.NodeID, req.Risk)
	if err != nil {
		return preparedRemoteRecv{}, err
	}
	if s.scopedFS == nil {
		return preparedRemoteRecv{}, domi18n.EF(ports.ErrUnsupported, domi18n.KeyCommonMissingDep, domi18n.Str("component", "ScopedRootFS"))
	}
	cfg, err := resolveEffectiveConfig(s.defaultConfig, req.Config, req.Override)
	if err != nil {
		return preparedRemoteRecv{}, err
	}
	if !cfg.Enabled() {
		return preparedRemoteRecv{}, domzmodem.ErrDisabled
	}
	downloadDir, err := resolveDownloadDir(req.LocalDir, cfg.DownloadDir())
	if err != nil {
		return preparedRemoteRecv{}, err
	}
	remoteCmd, paths, err := buildRemoteRecvCommand(req.RemoteCmd, req.RemoteDir, req.RemoteFiles, cfg.EscapeCtrlChars() || req.UsePTY)
	if err != nil {
		return preparedRemoteRecv{}, err
	}
	cmdPlan, err := buildRemoteCommandPlan(remoteCmd, req.UsePTY)
	if err != nil {
		return preparedRemoteRecv{}, err
	}
	priv, err := s.resolveRemotePrivilege(req.Privilege)
	if err != nil {
		return preparedRemoteRecv{}, err
	}

	params := map[string]string{
		"remote_cmd": remoteCmd,
		"use_pty":    strconv.FormatBool(req.UsePTY),
		"local_dir":  downloadDir.String(),
		"file_count": strconv.Itoa(len(req.RemoteFiles)),
	}
	if dir, ok := req.RemoteDir.Get(); ok {
		params["remote_dir"] = dir.String()
	}
	appendPrivParams(params, req.Privilege)
	summary := "zmodem recv " + nodeID
	if len(paths) > 0 {
		summary += ":" + paths[0]
	}
	return preparedRemoteRecv{
		targetHop:   hop,
		nodeID:      nodeID,
		cfg:         cfg,
		downloadDir: downloadDir,
		cmdPlan:     cmdPlan,
		priv:        priv,
		authSpec: remoteAuthSpec{
			plan:            req.Plan,
			nodeID:          nodeID,
			action:          "zmodem_recv",
			summary:         summary,
			auditCommand:    remoteCmd,
			paths:           paths,
			params:          params,
			defaultRisk:     security.RiskSafe,
			requestedRisk:   req.Risk,
			privilegeActive: priv.active,
			approver:        req.Approver,
			stream:          req.OperationStream,
		},
	}, nil
}

func (s *Service) executeSendRemote(
	ctx context.Context,
	//xops:borrowed
	auth gate.Authorized[security.CapTransfer],
	emitter *opstream.Emitter,
	req RemoteSendRequest,
	prep preparedRemoteSend,
) (TransferSummary, error) {
	startedAt := s.clock.Now().UTC().Round(0)
	sources, totalBytes, err := prepareLocalSources(ctx, s.operatorReadFS, req.LocalFiles, req.SymlinkPolicy, prep.cfg.MaxFiles(), prep.cfg.MaxFileSize())
	if err != nil {
		return TransferSummary{Direction: domzmodem.DirectionSend}, err
	}
	defer func() {
		for _, src := range sources {
			src.Release()
		}
	}()

	tracker := newProgressTracker(ctx, s.clock, emitter, auth.OperationID(), domzmodem.DirectionSend, totalBytes, uint32(len(sources)), req.OnProgress)
	var protoResults []zproto.FileResult
	stderrText, runErr := s.runRemoteCommandStream(ctx, req.Plan, prep.targetHop, prep.nodeID, prep.cmdPlan, req.UsePTY, req.Term, prep.priv,
		func(runCtx context.Context, r ports.ContextReader, w io.Writer) error {
			sender := zproto.NewSender(zproto.SenderOptions{
				Clock:            s.clock,
				EscapeCtrlChars:  prep.cfg.EscapeCtrlChars() || req.UsePTY,
				WindowSize:       prep.cfg.WindowSize(),
				BlockSize:        prep.cfg.BlockSize(),
				HandshakeTimeout: prep.cfg.HandshakeTimeout().Std(),
				IdleTimeout:      prep.cfg.IdleTimeout().Std(),
				OnProgress:       tracker.OnProtoProgress,
			})
			var sErr error
			protoResults, sErr = sender.Send(runCtx, r, w, asProtoSendSources(sources))
			return mapProtoErr(sErr)
		},
	)
	auditCtx := context.WithoutCancel(ctx)
	files, auditErr := finalizeSendResults(auditCtx, sources, protoResults, elapsedSince(s.clock, startedAt), func(cbCtx context.Context, item FileTransferResult) error {
		return recordFileSubAudit(cbCtx, auth, req.Plan, prep.nodeID, "zmodem_send_file", item)
	})
	summary := buildTransferSummary(domzmodem.DirectionSend, files, elapsedSince(s.clock, startedAt), stderrText)
	return summary, combineRemoteAndAuditErr(runErr, stderrText, auditErr)
}

func (s *Service) executeRecvRemote(
	ctx context.Context,
	//xops:borrowed
	auth gate.Authorized[security.CapTransfer],
	emitter *opstream.Emitter,
	req RemoteRecvRequest,
	prep preparedRemoteRecv,
) (TransferSummary, error) {
	startedAt := s.clock.Now().UTC().Round(0)
	tracker := newProgressTracker(ctx, s.clock, emitter, auth.OperationID(), domzmodem.DirectionReceive, 0, uint32(len(req.RemoteFiles)), req.OnProgress)
	mgr, err := newLocalReceiveManager(localReceiveOptions{
		ScopedFS:         s.scopedFS,
		DownloadDir:      prep.downloadDir,
		Config:           prep.cfg,
		Clock:            s.clock,
		Entropy:          s.entropy,
		Interaction:      s.interaction,
		AllowInteraction: true,
		ConfirmPrompt:    req.ConfirmPrompt,
		OverwritePrompt:  req.OverwritePrompt,
		Progress:         tracker,
	})
	if err != nil {
		return TransferSummary{Direction: domzmodem.DirectionReceive}, err
	}
	defer mgr.cleanupActive()

	stderrText, runErr := s.runRemoteCommandStream(ctx, req.Plan, prep.targetHop, prep.nodeID, prep.cmdPlan, req.UsePTY, req.Term, prep.priv,
		func(runCtx context.Context, r ports.ContextReader, w io.Writer) error {
			rx := zproto.NewReceiver(zproto.ReceiverOptions{
				Clock:            s.clock,
				EscapeCtrlChars:  prep.cfg.EscapeCtrlChars() || req.UsePTY,
				BufSize:          clampReceiverBufSize(prep.cfg.WindowSize()),
				HandshakeTimeout: prep.cfg.HandshakeTimeout().Std(),
				IdleTimeout:      prep.cfg.IdleTimeout().Std(),
				MaxFiles:         prep.cfg.MaxFiles(),
				MaxFileSize:      prep.cfg.MaxFileSize(),
				OnFileOffer:      mgr.OnFileOffer,
				OnFileComplete:   mgr.OnFileComplete,
				OnProgress:       tracker.OnProtoProgress,
			})
			_, rErr := rx.Receive(runCtx, r, w)
			return mapProtoErr(rErr)
		},
	)
	auditCtx := context.WithoutCancel(ctx)
	var auditErr error
	for _, item := range mgr.Results() {
		if item.Status == FileStatusCompleted || item.Status == FileStatusResumed {
			if aErr := recordFileSubAudit(auditCtx, auth, req.Plan, prep.nodeID, "zmodem_recv_file", item); aErr != nil {
				if auditErr == nil || (!isCriticalAuditErr(auditErr) && isCriticalAuditErr(aErr)) {
					auditErr = aErr
				}
			}
		}
	}
	summary := mgr.Summary(startedAt, stderrText)
	return summary, combineRemoteAndAuditErr(runErr, stderrText, auditErr)
}

//xops:syncclosure
func (s *Service) runRemoteCommandStream(
	ctx context.Context,
	connPlan plan.SealedConnectionPlan,
	targetHop plan.HopSpec,
	nodeID string,
	cmdPlan execution.CommandPlan,
	usePTY bool,
	term string,
	priv resolvedRemotePriv,
	protoFn func(ctx context.Context, r ports.ContextReader, w io.Writer) error,
) (string, error) {
	if priv.active {
		return s.runPrivilegedRemoteCommandStream(ctx, connPlan, targetHop, nodeID, cmdPlan, usePTY, term, priv, protoFn)
	}
	var stderrText string
	err := s.pool.WithLease(ctx, connPlan, func(leaseCtx context.Context, lease *pool.Lease) error {
		var runErr error
		stderrText, runErr = s.runUnprivilegedOnOpener(leaseCtx, lease, nodeID, cmdPlan, usePTY, term, protoFn)
		return runErr
	})
	return stderrText, err
}

//xops:syncclosure
func (s *Service) runUnprivilegedOnOpener(
	ctx context.Context,
	//xops:borrowed
	opener ports.SessionOpener,
	nodeID string,
	cmdPlan execution.CommandPlan,
	usePTY bool,
	term string,
	protoFn func(ctx context.Context, r ports.ContextReader, w io.Writer) error,
) (string, error) {
	sess, err := opener.OpenSession(ctx)
	if err != nil {
		return "", err
	}
	var closeOnce sync.Once
	closeSess := func() { closeOnce.Do(func() { _ = sess.Close() }) }
	defer closeSess()

	if ports.UsesDirectNativeTTY(sess) {
		s.emitDiagnostic(ctx, nodeID, "direct native ControlMaster TTY cannot host zmodem stream")
		return "", domzmodem.ErrUnsupportedDirectTTY
	}

	stdinPipe, err := sess.StdinPipe()
	if err != nil {
		return "", err
	}
	stdoutPipe, err := sess.StdoutPipe()
	if err != nil {
		return "", err
	}
	stderrPipe, err := sess.StderrPipe()
	if err != nil {
		return "", err
	}

	streams, err := s.buildRemoteExecStreams(usePTY, term)
	if err != nil {
		return "", err
	}
	if err := sess.Start(ctx, cmdPlan, streams); err != nil {
		return "", err
	}

	return s.driveRemotePipes(ctx, stdinPipe, stdoutPipe, stderrPipe, closeSess, sess.Wait, protoFn)
}

//xops:syncclosure
func (s *Service) driveRemotePipes(
	ctx context.Context,
	stdinPipe io.WriteCloser,
	stdoutPipe io.Reader,
	stderrPipe io.Reader,
	closeSession func(),
	waitFn func(context.Context) (execution.ExecutionOutcome, error),
	protoFn func(ctx context.Context, r ports.ContextReader, w io.Writer) error,
) (string, error) {
	stderrBuf := newBoundedStderrBuffer(maxCapturedStderrBytes)
	stderrDone := make(chan struct{})

	var (
		protoErr, waitErr error
		waitTimedOut      bool
		outcome           execution.ExecutionOutcome
	)

	scopeErr := conc.RunScoped(ctx, func(scopeCtx context.Context, n *conc.Nursery) error {
		if stderrPipe != nil {
			if gErr := n.Go(func(context.Context) error {
				defer close(stderrDone)
				_, _ = io.Copy(stderrBuf, stderrPipe)
				return nil
			}); gErr != nil {
				close(stderrDone)
				return gErr
			}
		} else {
			close(stderrDone)
		}

		pErr := withPipeContextReader(scopeCtx, stdoutPipe, closeSession, func(r ports.ContextReader, drainStdout func()) error {
			protoErr = protoFn(scopeCtx, r, stdinPipe)
			drainStdout()
			_ = stdinPipe.Close()

			if protoErr == nil {
				outcome, waitErr, waitTimedOut = waitRemoteWithClockGrace(
					scopeCtx, s.clock, remoteWaitGraceDuration, stderrDone, closeSession, waitFn,
				)
				return nil
			}
			if isRemotePipeClosedErr(protoErr) {
				outcome, waitErr, _ = waitRemoteWithClockGrace(
					context.WithoutCancel(scopeCtx), s.clock, remoteWaitGraceDuration, stderrDone, closeSession, waitFn,
				)
			}
			closeSession()
			return nil
		})
		closeSession()
		return pErr
	})

	stderrText := stderrBuf.Text()
	if protoErr != nil {
		if isRemotePipeClosedErr(protoErr) {
			if exitErr := checkRemoteExitOutcome(outcome); exitErr != nil {
				return stderrText, exitErr
			}
			return stderrText, domi18n.WrapSentinel(domzmodem.ErrProtocol, protoErr)
		}
		return stderrText, protoErr
	}
	if scopeErr != nil {
		return stderrText, scopeErr
	}
	if waitTimedOut && ctx.Err() == nil {
		if waitErr != nil {
			return stderrText, domi18n.WrapSentinel(domzmodem.ErrTimeout, waitErr)
		}
		return stderrText, domzmodem.ErrTimeout
	}
	if waitErr != nil {
		return stderrText, waitErr
	}
	if exitErr := checkRemoteExitOutcome(outcome); exitErr != nil {
		return stderrText, exitErr
	}
	return stderrText, nil
}

func waitRemoteWithClockGrace(
	parent context.Context,
	clk ports.Clock,
	limit time.Duration,
	stderrDone <-chan struct{},
	onGraceExpire func(),
	waitFn func(context.Context) (execution.ExecutionOutcome, error),
) (execution.ExecutionOutcome, error, bool) {
	waitCtx, cancel := context.WithCancel(parent)
	defer cancel()
	var (
		outcome  execution.ExecutionOutcome
		waitErr  error
		timedOut atomic.Bool
	)
	_ = conc.RunScoped(waitCtx, func(_ context.Context, n *conc.Nursery) error {
		if clk != nil && limit > 0 {
			timer := clk.NewTimer(limit)
			if gErr := n.Go(func(tCtx context.Context) error {
				defer timer.Stop()
				select {
				case <-timer.C():
					timedOut.Store(true)
					cancel()
					if onGraceExpire != nil {
						onGraceExpire()
					}
				case <-tCtx.Done():
				}
				return nil
			}); gErr != nil {
				timer.Stop()
				return gErr
			}
		}
		outcome, waitErr = waitFn(waitCtx)
		if !timedOut.Load() {
			waitForSignalBounded(waitCtx, clk, stderrDone, limit)
		}
		return nil
	})
	return outcome, waitErr, timedOut.Load()
}

func combineRemoteAndAuditErr(runErr error, stderrText string, auditErr error) error {
	decorated := decorateRemoteErr(runErr, stderrText)
	if auditErr == nil {
		return decorated
	}
	if decorated == nil {
		return auditErr
	}
	if isCriticalAuditErr(auditErr) {
		return errors.Join(auditErr, decorated)
	}
	return errors.Join(decorated, auditErr)
}

func isCriticalAuditErr(err error) bool {
	return errors.Is(err, gate.ErrGateHalted) || errors.Is(err, ports.ErrAuditPostWrite)
}

func isRemotePipeClosedErr(err error) bool {
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrClosedPipe) || errors.Is(err, io.ErrUnexpectedEOF)
}

func waitForSignalBounded(ctx context.Context, clk ports.Clock, ch <-chan struct{}, limit time.Duration) {
	if clk == nil {
		select {
		case <-ch:
		default:
		}
		return
	}
	timer := clk.NewTimer(limit)
	defer timer.Stop()
	select {
	case <-ch:
	case <-timer.C():
	case <-ctx.Done():
	}
}

func checkRemoteExitOutcome(outcome execution.ExecutionOutcome) error {
	if outcome == nil || !outcome.IsValid() {
		return nil
	}
	switch v := outcome.(type) {
	case *execution.OutcomeCompleted:
		if v.Succeeded() {
			return nil
		}
		return domi18n.WrapSentinelDetail(domzmodem.ErrProtocol, nil, "remote exit "+formatExitStatus(v.Status()))
	case *execution.OutcomeNotStarted:
		return domi18n.WrapSentinelDetail(domzmodem.ErrProtocol, nil, v.Code()+": "+v.Reason())
	case *execution.OutcomeUnknown:
		return domi18n.WrapSentinelDetail(domzmodem.ErrProtocol, nil, v.Code()+": "+v.Reason())
	default:
		return domzmodem.ErrProtocol
	}
}

func formatExitStatus(st execution.ExitStatus) string {
	switch s := st.(type) {
	case *execution.ExitCode:
		code, _ := s.Code()
		return "code_" + strconv.FormatInt(int64(code), 10)
	case *execution.ExitSignal:
		return "signal_" + s.Signal()
	case *execution.ExitUnknown:
		return "unknown"
	default:
		return "invalid"
	}
}

func (s *Service) buildRemoteExecStreams(usePTY bool, term string) (ports.ExecStreams, error) {
	if !usePTY {
		return ports.ExecStreams{}, nil
	}
	termName := strings.TrimSpace(term)
	if termName == "" && s.env != nil {
		if envTerm, ok := s.env.LookupEnv("TERM"); ok && strings.TrimSpace(envTerm) != "" {
			termName = strings.TrimSpace(envTerm)
		}
	}
	if termName == "" {
		termName = defaultPTYTerm
	}
	size, err := ports.NewTerminalSize(defaultPTYCols, defaultPTYRows)
	if err != nil {
		return ports.ExecStreams{}, err
	}
	if s.terminal != nil && s.terminal.IsInteractive() {
		if sz, szErr := s.terminal.Size(); szErr == nil && sz.IsValid() {
			size = sz
		}
	}
	ptyReq, err := ports.NewPTYRequest(termName, size)
	if err != nil {
		return ports.ExecStreams{}, domi18n.WrapSentinel(ErrInvalidRequest, err)
	}
	return ports.ExecStreams{PTY: algebraic.Some(ptyReq)}, nil
}

//xops:syncclosure
func finalizeSendResults(
	ctx context.Context,
	sources []*localSendSource,
	protoResults []zproto.FileResult,
	totalDur time.Duration,
	onAudit func(context.Context, FileTransferResult) error,
) ([]FileTransferResult, error) {
	out := make([]FileTransferResult, 0, len(protoResults))
	var auditErr error
	for i, pr := range protoResults {
		var src *localSendSource
		if i < len(sources) {
			src = sources[i]
		}
		item := buildSendFileResult(ctx, src, pr, totalDur)
		out = append(out, item)
		if onAudit != nil && (auditErr == nil || !isCriticalAuditErr(auditErr)) {
			if aErr := onAudit(ctx, item); aErr != nil && (auditErr == nil || isCriticalAuditErr(aErr)) {
				auditErr = aErr
			}
		}
	}
	return out, auditErr
}

func buildSendFileResult(ctx context.Context, src *localSendSource, pr zproto.FileResult, dur time.Duration) FileTransferResult {
	status := FileStatusCompleted
	switch {
	case pr.Skipped:
		status = FileStatusSkipped
	case pr.ResumedFrom > 0:
		status = FileStatusResumed
	}
	var localPath string
	var digOpt algebraic.Option[security.Digest]
	if src != nil {
		localPath = src.path.String()
		if !pr.Skipped {
			if d, err := src.FinalizeDigest(ctx); err == nil {
				digOpt = d
			}
		}
	}
	return FileTransferResult{
		FileName:         pr.Meta.Name,
		RemoteName:       pr.Meta.Name,
		LocalPath:        localPath,
		BytesTransferred: uint64(max(pr.Bytes, 0)),
		TotalSize:        uint64(max(pr.TotalOffset, 0)),
		ResumedFrom:      uint64(max(pr.ResumedFrom, 0)),
		Status:           status,
		Digest:           digOpt,
		Duration:         algebraic.FromStdDuration(max(dur, 0)),
	}
}

func decorateRemoteErr(err error, stderrText string) error {
	if err == nil || stderrText == "" {
		return err
	}
	return domi18n.WrapSentinelDetail(err, nil, "remote stderr: "+stderrText)
}

func clampReceiverBufSize(win uint32) uint16 {
	if win == 0 {
		return 0
	}
	if win > 0xffff {
		return 0xffff
	}
	return uint16(win)
}
