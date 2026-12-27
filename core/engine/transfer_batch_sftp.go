package engine

import (
	"context"

	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/engine/internal/assembly"
	"github.com/wentf9/xops-cli/core/engine/internal/engineutil"
	"github.com/wentf9/xops-cli/core/engine/internal/sftpsess"
	uctrans "github.com/wentf9/xops-cli/core/internal/usecase/transfer"
)

func (f *TransferFacade) BatchSCPUpload(ctx context.Context, req BatchSCPUploadRequest) (BatchSCPUploadReport, error) {
	defer engineutil.CloseOpStreams(req.OperationStream, req.NodeStreams)
	e := f.engine()
	var out BatchSCPUploadReport
	err := runOpErr(e, ctx, func(c context.Context) error {
		targets, err := engineutil.ToBatchSCPTargets(req.Targets, req.Privilege)
		if err != nil {
			return err
		}
		if uErr := e.ensureBatchSCPVaultsUnlockedInteractive(c, req.Targets, targets, req.Privilege, req.Approver); uErr != nil {
			return uErr
		}
		out, err = e.transfer.BatchSCPUpload(c, uctrans.BatchSCPUploadRequest{
			Targets: targets, Source: req.Source, RemoteDest: req.RemoteDest,
			Recursive: req.Recursive, ExpandIntoDir: req.ExpandIntoDir, NoClobber: req.NoClobber,
			OverwritePolicy: req.OverwritePolicy, OverwritePrompt: req.OverwritePrompt,
			Resume: req.Resume, PreserveMode: req.PreserveMode, PreserveTimes: req.PreserveTimes,
			SymlinkPolicy: req.SymlinkPolicy, Perm: req.Perm, ModTime: req.ModTime,
			ChunkSize: req.ChunkSize, Concurrency: req.Concurrency, NodeConcurrency: req.NodeConcurrency,
			MaxFiles: req.MaxFiles, MaxTotalBytes: req.MaxTotalBytes, ExpectedDigest: req.ExpectedDigest,
			FailFast: req.FailFast, Privilege: req.Privilege,
			Risk: req.Risk, Approver: req.Approver, OperationStream: req.OperationStream, NodeStreams: req.NodeStreams,
		})
		return err
	})
	return out, err
}

func (f *TransferFacade) RelayRemoteTransfer(ctx context.Context, req RelayRemoteTransferRequest) (RelayRemoteTransferResult, error) {
	e := f.engine()
	var out RelayRemoteTransferResult
	err := runOpStreamErr(e, ctx, req.OperationStream, func(c context.Context) error {
		src, err := e.resolveTargetInput(c, req.SrcTarget)
		if err != nil {
			return err
		}
		dst, err := e.resolveTargetInput(c, req.DstTarget)
		if err != nil {
			return err
		}
		srcPriv := engineutil.InheritTransferPrivilege(req.SrcPrivilege, src)
		dstPriv := engineutil.InheritTransferPrivilege(req.DstPrivilege, dst)
		if e.canPreUnlockInteractive() {
			srcStores, sErr := e.collectTargetUnlockStores(c, src, false, engineutil.ResolveTransferPrivilegeUnlockRef(src, srcPriv), req.SrcPrivilege.PasswordRef)
			if sErr != nil {
				return sErr
			}
			dstStores, dErr := e.collectTargetUnlockStores(c, dst, false, engineutil.ResolveTransferPrivilegeUnlockRef(dst, dstPriv), req.DstPrivilege.PasswordRef)
			if dErr != nil {
				return dErr
			}
			if uErr := e.ensureStoresUnlockedInteractive(c, engineutil.MergeSecretStores(srcStores, dstStores), req.Approver); uErr != nil {
				return uErr
			}
		}
		out, err = e.transfer.RelayRemoteTransfer(c, uctrans.RelayRemoteTransferRequest{
			SrcPlan: src.Plan(), SrcNodeID: src.NodeID(), SrcPath: req.SrcPath, SrcPrivilege: srcPriv,
			DstPlan: dst.Plan(), DstNodeID: dst.NodeID(), DstPath: req.DstPath, DstPrivilege: dstPriv,
			Recursive: req.Recursive, ExpandIntoDir: req.ExpandIntoDir, NoClobber: req.NoClobber,
			OverwritePolicy: req.OverwritePolicy, OverwritePrompt: req.OverwritePrompt,
			PreserveMode: req.PreserveMode, PreserveTimes: req.PreserveTimes, SymlinkPolicy: req.SymlinkPolicy,
			ChunkSize: req.ChunkSize, MaxFiles: req.MaxFiles, MaxTotalBytes: req.MaxTotalBytes,
			ExpectedDigest: req.ExpectedDigest, Risk: req.Risk, Approver: req.Approver, OperationStream: req.OperationStream,
		})
		return err
	})
	return out, err
}

func (f *TransferFacade) CopyRemoteFile(ctx context.Context, req CopyRemoteFileRequest) (CopyRemoteFileResult, error) {
	e := f.engine()
	var out CopyRemoteFileResult
	err := runTransErr(e, ctx, req.RemoteCall, req.Privilege, func(c context.Context, b uctrans.CallBase) error {
		var rErr error
		out, rErr = e.transfer.CopyRemoteFile(c, uctrans.CopyRemoteFileRequest{
			CallBase: b, SrcPath: req.SrcPath, DstPath: req.DstPath,
			NoClobber: req.NoClobber, OverwritePolicy: req.OverwritePolicy, OverwritePrompt: req.OverwritePrompt,
			PreserveMode: req.PreserveMode, PreserveTimes: req.PreserveTimes,
			ChunkSize: req.ChunkSize, ExpectedAnchor: req.ExpectedAnchor,
		})
		return rErr
	})
	return out, err
}

func (f *TransferFacade) StatTree(ctx context.Context, req RemoteStatTreeRequest) (StatTreeResult, error) {
	e := f.engine()
	var out StatTreeResult
	err := runTransErr(e, ctx, req.RemoteCall, req.Privilege, func(c context.Context, b uctrans.CallBase) error {
		var rErr error
		out, rErr = e.transfer.StatTree(c, uctrans.StatTreeRequest{
			CallBase: b, Path: req.Path, FollowSymlinks: req.FollowSymlinks,
			TreeDepth: req.TreeDepth, MaxEntries: req.MaxEntries, IgnorePatterns: req.IgnorePatterns,
		})
		return rErr
	})
	return out, err
}

func (f *TransferFacade) RemoveRemoteTree(ctx context.Context, req RemoveRemoteTreeRequest) (RemoveTreeResult, error) {
	e := f.engine()
	var out RemoveTreeResult
	err := runTransErr(e, ctx, req.RemoteCall, req.Privilege, func(c context.Context, b uctrans.CallBase) error {
		var rErr error
		out, rErr = e.transfer.RemoveTree(c, uctrans.RemoveTreeRequest{CallBase: b, Path: req.Path, MaxEntries: req.MaxEntries})
		return rErr
	})
	return out, err
}

func (f *TransferFacade) CopyRemoteTree(ctx context.Context, req CopyRemoteTreeRequest) (CopyTreeResult, error) {
	e := f.engine()
	var out CopyTreeResult
	err := runTransErr(e, ctx, req.RemoteCall, req.Privilege, func(c context.Context, b uctrans.CallBase) error {
		var rErr error
		out, rErr = e.transfer.CopyTree(c, uctrans.CopyRemoteTreeRequest{
			CallBase: b, SrcPath: req.SrcPath, DstPath: req.DstPath, ExpandIntoDir: req.ExpandIntoDir,
			NoClobber: req.NoClobber, OverwritePolicy: req.OverwritePolicy, OverwritePrompt: req.OverwritePrompt,
			PreserveMode: req.PreserveMode, PreserveTimes: req.PreserveTimes,
			SymlinkPolicy: req.SymlinkPolicy, ChunkSize: req.ChunkSize, MaxFiles: req.MaxFiles,
			MaxTotalBytes: req.MaxTotalBytes, ExpectedAnchor: req.ExpectedAnchor,
		})
		return rErr
	})
	return out, err
}

func (f *TransferFacade) LocalFsOp(ctx context.Context, req LocalFsOpRequest) (LocalFsOpResult, error) {
	e := f.engine()
	var out LocalFsOpResult
	err := runOpStreamErr(e, ctx, req.OperationStream, func(c context.Context) error {
		var rErr error
		if e.isMCPSandboxRestricted() {
			out, rErr = e.mcpTransfer.LocalFsOp(c, req)
			return rErr
		}
		out, rErr = e.transfer.LocalFsOp(c, req)
		return rErr
	})
	return out, err
}

func (f *TransferFacade) OpenSFTPSession(ctx context.Context, req OpenSFTPSessionRequest) (*SFTPSession, error) {
	e := f.engine()
	var out *SFTPSession
	err := runOpStreamErr(e, ctx, req.OperationStream, func(c context.Context) (err error) {
		if e.isMCPSandboxRestricted() || !req.ExplicitCLI {
			return domi18n.EF(ErrAuthorizationDenied, domi18n.KeyCommonNotSupported, domi18n.Str("feature", "open_sftp_session"))
		}
		kaInterval, err := engineutil.ResolveOptionalPosDuration(req.KeepAliveInterval, "KeepAliveInterval")
		if err != nil {
			return err
		}
		resolved, err := e.resolveTargetInput(c, req.TargetInput)
		if err != nil {
			return err
		}
		effPriv := engineutil.InheritTransferPrivilege(req.Privilege, resolved)
		if uErr := e.ensureTargetVaultsUnlockedInteractive(
			c,
			resolved,
			false,
			req.Approver,
			engineutil.ResolveTransferPrivilegeUnlockRef(resolved, effPriv),
			req.Privilege.PasswordRef,
		); uErr != nil {
			return uErr
		}
		remCtx, remFinish, remErr := e.remember.BeginOp(c, assembly.RememberOpSpec{
			Resolved: resolved, CLIOptions: req.CLIOptions, ModeOverride: req.RememberMode,
			AllowNonInteractive: req.RememberAllowNonInteractive,
			Alias:               req.RememberAlias, Approver: req.Approver, Stream: req.OperationStream,
		})
		if remErr != nil {
			return remErr
		}
		defer func() { remFinish(err == nil) }()
		lease, err := e.transfer.OpenSFTPSession(remCtx, uctrans.OpenSFTPSessionRequest{
			CallBase: uctrans.CallBase{
				Plan: resolved.Plan(), NodeID: resolved.NodeID(), Privilege: effPriv,
				Risk: req.Risk, Approver: req.Approver, OperationStream: req.OperationStream,
			},
			ExplicitCLI:       req.ExplicitCLI,
			KeepAliveInterval: kaInterval,
			KeepAliveCountMax: req.KeepAliveCountMax,
		})
		if err != nil {
			return err
		}
		out, err = e.wrapAndRegisterSFTPSession(resolved, effPriv, lease)
		return err
	})
	return out, err
}

func (e *Engine) wrapAndRegisterSFTPSession(resolved ResolvedTarget, priv TransferPrivilegeOptions, lease uctrans.SFTPSessionLease) (*SFTPSession, error) {
	rollback := func() { _ = e.transfer.CloseSFTPSession(context.Background(), lease.Handle()) }
	sess, err := sftpsess.New(e.sftpSessionDeps(), resolved, priv, lease)
	if err != nil {
		rollback()
		return nil, err
	}
	if err = registerChild(e, e.sftpSessions, sess, rollback); err != nil {
		return nil, err
	}
	return sess, nil
}

func (e *Engine) sftpSessionDeps() sftpsess.Deps {
	return sftpsess.Deps{
		Transfer:                 e.transfer,
		IsEngineClosed:           e.IsClosed,
		RunOp:                    func(opCtx context.Context, fn func(context.Context) error) error { return runOpErr(e, opCtx, fn) },
		NewOperationStream:       e.NewOperationStream,
		Exec:                     e.Session().Exec,
		ExecPrivileged:           e.Session().ExecPrivileged,
		InteractiveSSH:           e.Session().InteractiveSSH,
		LocalFsOp:                e.Transfer().LocalFsOp,
		RunLocalShellCommand:     e.Session().RunLocalShellCommand,
		RunInteractiveLocalShell: e.Session().RunInteractiveLocalShell,
		Unregister:               func(s *SFTPSession) { unregisterChild(e, e.sftpSessions, s) },
	}
}
