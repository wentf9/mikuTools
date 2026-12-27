package engine

import (
	"context"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/domain/secret"
	domzmodem "github.com/wentf9/xops-cli/core/domain/zmodem"
	"github.com/wentf9/xops-cli/core/engine/internal/assembly"
	"github.com/wentf9/xops-cli/core/engine/internal/engineutil"
	uczmodem "github.com/wentf9/xops-cli/core/internal/usecase/zmodem"
)

// EffectiveZModemConfig returns the engine's effective ZMODEM configuration
// after applying an optional per-session override.
func (f *ZModemFacade) EffectiveZModemConfig(override algebraic.Option[domzmodem.SessionOverride]) (domzmodem.Config, error) {
	e := f.engine()
	if e == nil || !e.initialized || e.zmodem == nil {
		return domzmodem.DisabledConfig(), ErrEngineNotInitialized
	}
	if e.IsClosed() {
		return domzmodem.DisabledConfig(), ErrEngineClosed
	}
	return mapRes(e.zmodem.EffectiveConfig(override))
}

// SendRemote transfers local files to a remote host over SSH via rz / ZMODEM.
func (f *ZModemFacade) SendRemote(ctx context.Context, req ZModemSendRemoteRequest) (ZModemTransferSummary, error) {
	e := f.engine()
	var out ZModemTransferSummary
	err := runTargetOpWithZModemPrivErr(e, ctx, req.RemoteCall, req.Privilege, func(c context.Context, r ResolvedTarget, effPriv uczmodem.PrivilegeOptions) error {
		var rErr error
		out, rErr = e.zmodem.SendRemote(c, uczmodem.RemoteSendRequest{
			Plan:            r.Plan(),
			NodeID:          r.NodeID(),
			LocalFiles:      req.LocalFiles,
			SymlinkPolicy:   req.SymlinkPolicy,
			RemoteDir:       req.RemoteDir,
			RemoteCmd:       req.RemoteCmd,
			RemoteOverwrite: req.RemoteOverwrite,
			UsePTY:          req.UsePTY,
			Term:            req.Term,
			Privilege:       effPriv,
			Config:          req.Config,
			Override:        req.Override,
			Risk:            req.Risk,
			Approver:        req.Approver,
			OperationStream: req.OperationStream,
			OnProgress:      req.OnProgress,
		})
		return rErr
	})
	return out, err
}

// RecvRemote downloads files from a remote host over SSH via sz / ZMODEM.
func (f *ZModemFacade) RecvRemote(ctx context.Context, req ZModemRecvRemoteRequest) (ZModemTransferSummary, error) {
	e := f.engine()
	var out ZModemTransferSummary
	err := runTargetOpWithZModemPrivErr(e, ctx, req.RemoteCall, req.Privilege, func(c context.Context, r ResolvedTarget, effPriv uczmodem.PrivilegeOptions) error {
		var rErr error
		out, rErr = e.zmodem.RecvRemote(c, uczmodem.RemoteRecvRequest{
			Plan:            r.Plan(),
			NodeID:          r.NodeID(),
			RemoteFiles:     req.RemoteFiles,
			RemoteDir:       req.RemoteDir,
			RemoteCmd:       req.RemoteCmd,
			LocalDir:        req.LocalDir,
			UsePTY:          req.UsePTY,
			Term:            req.Term,
			Privilege:       effPriv,
			Config:          req.Config,
			Override:        req.Override,
			ConfirmPrompt:   req.ConfirmPrompt,
			OverwritePrompt: req.OverwritePrompt,
			Risk:            req.Risk,
			Approver:        req.Approver,
			OperationStream: req.OperationStream,
			OnProgress:      req.OnProgress,
		})
		return rErr
	})
	return out, err
}

// RunLocalRZ runs a local stdio ZMODEM receiver using the engine's configured
// local filesystem, terminal, clock, entropy, and default ZMODEM config.
func (f *ZModemFacade) RunLocalRZ(ctx context.Context, req ZModemLocalRZRequest) (ZModemTransferSummary, error) {
	e := f.engine()
	var out ZModemTransferSummary
	err := runOpStreamErr(e, ctx, req.OperationStream, func(c context.Context) error {
		var rErr error
		out, rErr = e.zmodem.RunLocalRZ(c, req)
		return rErr
	})
	return out, err
}

// RunLocalSZ runs a local stdio ZMODEM sender using the engine's configured
// local filesystem, terminal, clock, entropy, and default ZMODEM config.
func (f *ZModemFacade) RunLocalSZ(ctx context.Context, req ZModemLocalSZRequest) (ZModemTransferSummary, error) {
	e := f.engine()
	var out ZModemTransferSummary
	err := runOpStreamErr(e, ctx, req.OperationStream, func(c context.Context) error {
		var rErr error
		out, rErr = e.zmodem.RunLocalSZ(c, req)
		return rErr
	})
	return out, err
}

// RunLocalRZ executes a standalone init-free local stdio ZMODEM receiver (xops rz)
// without requiring an initialized Engine or config.yaml.
func RunLocalRZ(ctx context.Context, deps ZModemLocalStdioDeps, req ZModemLocalRZRequest) (ZModemTransferSummary, error) {
	return mapRes(uczmodem.RunLocalRZ(ctx, deps, req))
}

// RunLocalSZ executes a standalone init-free local stdio ZMODEM sender (xops sz)
// without requiring an initialized Engine or config.yaml.
func RunLocalSZ(ctx context.Context, deps ZModemLocalStdioDeps, req ZModemLocalSZRequest) (ZModemTransferSummary, error) {
	return mapRes(uczmodem.RunLocalSZ(ctx, deps, req))
}

//xops:syncclosure
func runTargetOpWithZModemPrivErr(
	e *Engine,
	ctx context.Context,
	rc RemoteCall,
	priv uczmodem.PrivilegeOptions,
	fn func(context.Context, ResolvedTarget, uczmodem.PrivilegeOptions) error,
) error {
	return runOpStreamErr(e, ctx, rc.OperationStream, func(c context.Context) (err error) {
		resolved, err := e.resolveTargetInput(c, rc.TargetInput)
		if err != nil {
			return err
		}
		effPriv := engineutil.InheritZModemPrivilege(priv, resolved)
		extraRefs := []algebraic.Option[secret.Ref]{
			engineutil.ResolveZModemPrivilegeUnlockRef(resolved, effPriv),
			priv.PasswordRef,
		}
		if uErr := e.ensureTargetVaultsUnlockedInteractive(c, resolved, false, rc.Approver, extraRefs...); uErr != nil {
			return uErr
		}
		remCtx, remFinish, remErr := e.remember.BeginOp(c, assembly.RememberOpSpec{
			Resolved:            resolved,
			CLIOptions:          rc.CLIOptions,
			ModeOverride:        rc.RememberMode,
			AllowNonInteractive: rc.RememberAllowNonInteractive,
			Alias:               rc.RememberAlias,
			Approver:            rc.Approver,
			Stream:              rc.OperationStream,
		})
		if remErr != nil {
			return remErr
		}
		defer func() { remFinish(err == nil) }()
		return fn(remCtx, resolved, effPriv)
	})
}
