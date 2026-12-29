package xfrtree

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"

	"github.com/wentf9/xops-cli/core/conc"
	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	"github.com/wentf9/xops-cli/core/internal/usecase/internal/remotecanon"
	"github.com/wentf9/xops-cli/core/internal/usecase/transfer/internal/xfrcore"
	"github.com/wentf9/xops-cli/core/ports"
)

func ProbeLocalSingleDownloadTarget(
	//xops:borrowed
	root ports.RootHandle,
	dest pathalg.LocalRootedDest,
	requireRegular bool,
) (bool, error) {
	info, lErr := root.Lstat(dest)
	if errors.Is(lErr, ports.ErrNotFound) {
		return false, nil
	}
	if lErr != nil {
		return false, lErr
	}
	if info.IsDir() {
		return false, domi18n.EF(
			ports.ErrRemoteIsDir,
			domi18n.KeyCommonPathForbidden,
			domi18n.BoundStr("path", dest.String()),
			domi18n.Msg("reason", domi18n.NewMessage(domi18n.KeyUCTransferReasonTargetIsDir)),
		)
	}
	if requireRegular {
		if info.IsSymlink() {
			return false, domi18n.WrapS(
				xfrcore.ErrSymlinkPolicyDenied,
				ports.ErrSymlinkRejected,
				domi18n.KeyUCTransferSymlinkPol,
				domi18n.Str("policy", pathalg.SymlinkReject.String()),
				domi18n.BoundStr("path", dest.String()),
			)
		}
		if !info.IsRegular() {
			return false, domi18n.EF(
				ports.ErrNotRegularFile,
				domi18n.KeyCommonPathForbidden,
				domi18n.BoundStr("path", dest.String()),
				domi18n.Msg("reason", domi18n.NewMessage(domi18n.KeyUCTransferReasonNotRegular)),
			)
		}
	}
	return true, nil
}

func filterDownloadOverwriteConflicts(ctx context.Context, scopedFS ports.ScopedRootFS, pl *xfrcore.RecursiveDownloadPlan, p DirDownloadParams) error {
	existingFiles, existingSymlinks, err := probeExistingLocalTargets(scopedFS, p.LocalRoot, pl.Dirs, pl.Files, pl.Symlinks)
	if err != nil {
		return err
	}
	if !p.OverwritePolicy.NeedsOverwriteCheck() || (len(pl.Files) == 0 && len(pl.Symlinks) == 0) {
		return nil
	}
	decider := xfrcore.NewOverwriteDecider(p.OverwritePolicy, p.Interaction, p.OverwritePrompt, true)
	if err := filterPlannedDownloadFiles(ctx, pl, existingFiles, decider); err != nil {
		return err
	}
	return filterPlannedDownloadSymlinks(ctx, pl, existingSymlinks, decider)
}

func probeExistingLocalTargets(
	scopedFS ports.ScopedRootFS,
	localRoot pathalg.LocalDir,
	dirs []xfrcore.PlannedDir,
	files []xfrcore.PlannedFile,
	symlinks []xfrcore.PlannedSymlink,
) ([]bool, []bool, error) {
	existingFiles := make([]bool, len(files))
	existingSymlinks := make([]bool, len(symlinks))
	err := scopedFS.WithRoot(localRoot, func(root ports.RootHandle) error {
		if err := probeLocalPlannedDirs(root, dirs); err != nil {
			return err
		}
		for i, f := range files {
			ex, pErr := ProbeLocalSingleDownloadTarget(root, f.Local, true)
			if pErr != nil {
				return pErr
			}
			existingFiles[i] = ex
		}
		for i, sl := range symlinks {
			ex, pErr := ProbeLocalSingleDownloadTarget(root, sl.Local, false)
			if pErr != nil {
				return pErr
			}
			existingSymlinks[i] = ex
		}
		return nil
	})
	return existingFiles, existingSymlinks, err
}

func probeLocalPlannedDirs(
	//xops:borrowed
	root ports.RootHandle,
	dirs []xfrcore.PlannedDir,
) error {
	for _, d := range dirs {
		info, lErr := root.Lstat(d.Local)
		if errors.Is(lErr, ports.ErrNotFound) {
			continue
		}
		if lErr != nil {
			return lErr
		}
		if info.IsSymlink() {
			return domi18n.WrapS(
				xfrcore.ErrSymlinkPolicyDenied,
				ports.ErrSymlinkRejected,
				domi18n.KeyUCTransferSymlinkPol,
				domi18n.Str("policy", pathalg.SymlinkReject.String()),
				domi18n.BoundStr("path", d.Local.String()),
			)
		}
		if !info.IsDir() {
			return domi18n.EF(
				ports.ErrAlreadyExists,
				domi18n.KeyCommonPathForbidden,
				domi18n.BoundStr("path", d.Local.String()),
				domi18n.Msg("reason", domi18n.NewMessage(domi18n.KeyUCTransferReasonExistsNonDir)),
			)
		}
	}
	return nil
}

func filterPlannedDownloadFiles(ctx context.Context, pl *xfrcore.RecursiveDownloadPlan, existing []bool, decider *xfrcore.OverwriteDecider) error {
	kept := make([]xfrcore.PlannedFile, 0, len(pl.Files))
	var keptBytes uint64
	for i, f := range pl.Files {
		if existing[i] {
			ok, dErr := decider.Decide(ctx, f.Local.String())
			if dErr != nil {
				return dErr
			}
			if !ok {
				pl.FilesSkipped++
				continue
			}
		}
		kept = append(kept, f)
		keptBytes += uint64(f.Stat.Size())
	}
	pl.Files = kept
	pl.TotalBytes = keptBytes
	return nil
}

func filterPlannedDownloadSymlinks(ctx context.Context, pl *xfrcore.RecursiveDownloadPlan, existing []bool, decider *xfrcore.OverwriteDecider) error {
	kept := make([]xfrcore.PlannedSymlink, 0, len(pl.Symlinks))
	for i, sl := range pl.Symlinks {
		if existing[i] {
			ok, dErr := decider.Decide(ctx, sl.Local.String())
			if dErr != nil {
				return dErr
			}
			if !ok {
				pl.FilesSkipped++
				continue
			}
		}
		kept = append(kept, sl)
	}
	pl.Symlinks = kept
	return nil
}

func verifyUploadDirsAvailable(
	ctx context.Context,
	rfs ports.RemoteFSPort,
	ns remotecanon.RemoteNamespace,
	dirs []xfrcore.PlannedUploadDir,
	verifiedRoot pathalg.RemotePath,
	skipVerifiedRoot bool,
	p DirUploadParams,
	sent remotecanon.Sentinels,
) error {
	return runIndexedConcurrent(ctx, len(dirs), p.Concurrency, func(wCtx context.Context, i int) error {
		d := dirs[i]
		if err := remotecanon.VerifyPathAuthorizedWithNS(wCtx, p.StrictPaths, rfs, ns, p.Binding, d.Remote, sent); err != nil {
			return err
		}
		if skipVerifiedRoot && d.Remote.Equal(verifiedRoot) {
			return nil
		}
		exists, isDir, err := remotecanon.InspectUploadTarget(wCtx, rfs, d.Remote)
		if err != nil {
			return err
		}
		if exists && !isDir {
			return domi18n.EF(
				ports.ErrAlreadyExists,
				domi18n.KeyCommonPathForbidden,
				domi18n.BoundStr("path", d.Remote.String()),
				domi18n.Msg("reason", domi18n.NewMessage(domi18n.KeyUCTransferReasonExistsNonDir)),
			)
		}
		return nil
	})
}

func filterUploadOverwriteConflicts(
	ctx context.Context,
	rfs ports.RemoteFSPort,
	rootRemote pathalg.RemotePath,
	pl *xfrcore.RecursiveUploadPlan,
	p DirUploadParams,
) error {
	sent := canonSentinels()
	skipVerifiedRoot := false
	if !p.StrictPaths && rootRemote.IsValid() {
		rootExists, rootIsDir, err := remotecanon.InspectUploadTarget(ctx, rfs, rootRemote)
		if err != nil {
			return err
		}
		if !rootExists && allPlannedUnderRoot(rootRemote, pl) {
			// Fresh root directory (explicit ports.ErrNotFound): no sub-entries can pre-exist;
			// concurrent external creation is still caught fail-closed by MkdirAll/RenameAtomic.
			return nil
		}
		if rootExists && !rootIsDir {
			return domi18n.EF(
				ports.ErrAlreadyExists,
				domi18n.KeyCommonPathForbidden,
				domi18n.BoundStr("path", rootRemote.String()),
				domi18n.Msg("reason", domi18n.NewMessage(domi18n.KeyUCTransferReasonExistsNonDir)),
			)
		}
		skipVerifiedRoot = rootExists && rootIsDir
	}
	var ns remotecanon.RemoteNamespace
	if p.StrictPaths && (len(pl.Dirs) > 0 || len(pl.Files) > 0) {
		var nErr error
		ns, nErr = remotecanon.ProbeNamespace(ctx, rfs, sent.Invalid)
		if nErr != nil {
			return nErr
		}
	}
	if err := verifyUploadDirsAvailable(ctx, rfs, ns, pl.Dirs, rootRemote, skipVerifiedRoot, p, sent); err != nil {
		return err
	}
	existing, err := probeUploadFilesConcurrent(ctx, rfs, ns, pl.Files, p, sent)
	if err != nil {
		return err
	}
	if !p.OverwritePolicy.NeedsOverwriteCheck() || len(pl.Files) == 0 {
		return nil
	}
	return applyUploadOverwriteDecider(ctx, pl, existing, p)
}

func probeUploadFilesConcurrent(
	ctx context.Context,
	rfs ports.RemoteFSPort,
	ns remotecanon.RemoteNamespace,
	files []xfrcore.PlannedUploadFile,
	p DirUploadParams,
	sent remotecanon.Sentinels,
) ([]bool, error) {
	existing := make([]bool, len(files))
	err := runIndexedConcurrent(ctx, len(files), p.Concurrency, func(wCtx context.Context, i int) error {
		f := files[i]
		if err := remotecanon.VerifyPathAuthorizedWithNS(wCtx, p.StrictPaths, rfs, ns, p.Binding, f.Remote, sent); err != nil {
			return err
		}
		exists, isDir, err := remotecanon.InspectUploadTarget(wCtx, rfs, f.Remote)
		if err != nil {
			return err
		}
		if exists && isDir {
			return domi18n.EF(
				ports.ErrRemoteIsDir,
				domi18n.KeyCommonPathForbidden,
				domi18n.BoundStr("path", f.Remote.String()),
				domi18n.Msg("reason", domi18n.NewMessage(domi18n.KeyUCTransferReasonTargetIsDir)),
			)
		}
		existing[i] = exists
		return nil
	})
	if err != nil {
		return nil, err
	}
	return existing, nil
}

// runIndexedConcurrent runs fn(wCtx, i) over [0, count) bounded by concurrency and returns
// the deterministic smallest-index error without race-canceling smaller in-flight indices.
func runIndexedConcurrent(ctx context.Context, count, concurrency int, fn func(context.Context, int) error) error {
	if count <= 0 {
		return nil
	}
	workers := min(max(concurrency, 1), count)
	if workers == 1 {
		return runIndexedSequential(ctx, count, fn)
	}
	errs := make([]error, count)
	var nextIdx, firstErrIdx atomic.Int64
	firstErrIdx.Store(int64(count))
	runErr := conc.RunWait(ctx, func(_ context.Context, n *conc.Nursery) error {
		for range workers {
			if gErr := n.Go(func(wCtx context.Context) error {
				runIndexedWorker(wCtx, count, &nextIdx, &firstErrIdx, errs, fn)
				return nil
			}); gErr != nil {
				return gErr
			}
		}
		return nil
	})
	if runErr != nil {
		return runErr
	}
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

func runIndexedSequential(ctx context.Context, count int, fn func(context.Context, int) error) error {
	for i := range count {
		if err := fn(ctx, i); err != nil {
			return err
		}
	}
	return nil
}

func runIndexedWorker(
	wCtx context.Context,
	count int,
	nextIdx, firstErrIdx *atomic.Int64,
	errs []error,
	fn func(context.Context, int) error,
) {
	for {
		i := int(nextIdx.Add(1) - 1)
		if i >= count || int64(i) >= firstErrIdx.Load() {
			return
		}
		if cErr := wCtx.Err(); cErr != nil {
			errs[i] = cErr
			shrinkAtomicInt64(firstErrIdx, int64(i))
			return
		}
		if err := fn(wCtx, i); err != nil {
			errs[i] = err
			shrinkAtomicInt64(firstErrIdx, int64(i))
		}
	}
}

func shrinkAtomicInt64(target *atomic.Int64, candidate int64) {
	for {
		cur := target.Load()
		if candidate >= cur || target.CompareAndSwap(cur, candidate) {
			return
		}
	}
}

func allPlannedUnderRoot(rootRemote pathalg.RemotePath, pl *xfrcore.RecursiveUploadPlan) bool {
	if !rootRemote.IsValid() || pl == nil {
		return false
	}
	for _, d := range pl.Dirs {
		if !isRemoteSameOrUnder(rootRemote, d.Remote) {
			return false
		}
	}
	for _, f := range pl.Files {
		if !isRemoteSameOrUnder(rootRemote, f.Remote) {
			return false
		}
	}
	return true
}

func isRemoteSameOrUnder(root, candidate pathalg.RemotePath) bool {
	if !root.IsValid() || !candidate.IsValid() {
		return false
	}
	if candidate.Equal(root) {
		return true
	}
	rs, cs := root.String(), candidate.String()
	if rs == "/" {
		return strings.HasPrefix(cs, "/")
	}
	return strings.HasPrefix(cs, rs+"/")
}

func applyUploadOverwriteDecider(ctx context.Context, pl *xfrcore.RecursiveUploadPlan, existing []bool, p DirUploadParams) error {
	decider := xfrcore.NewOverwriteDecider(p.OverwritePolicy, p.Interaction, p.OverwritePrompt, true)
	kept := make([]xfrcore.PlannedUploadFile, 0, len(pl.Files))
	var keptBytes uint64
	for i, f := range pl.Files {
		if existing[i] {
			ok, dErr := decider.Decide(ctx, f.Remote.String())
			if dErr != nil {
				return dErr
			}
			if !ok {
				pl.FilesSkipped++
				continue
			}
		}
		kept = append(kept, f)
		keptBytes += uint64(f.Size)
	}
	pl.Files = kept
	pl.TotalBytes = keptBytes
	return nil
}

func filterCopyTreeOverwriteConflicts(
	ctx context.Context,
	rfs ports.RemoteFSPort,
	ns remotecanon.RemoteNamespace,
	pl *xfrcore.RelayTreePlan,
	p CopyRemoteTreeParams,
	sent remotecanon.Sentinels,
) (int, error) {
	if err := precheckCopyTreeDirs(ctx, rfs, ns, pl.Dirs, p, sent); err != nil {
		return 0, err
	}
	existing, err := precheckCopyTreeFiles(ctx, rfs, ns, pl.Files, p, sent)
	if err != nil {
		return 0, err
	}
	if !p.OverwritePolicy.NeedsOverwriteCheck() || len(pl.Files) == 0 {
		return 0, nil
	}
	return applyCopyTreeOverwriteDecider(ctx, pl, existing, p)
}

func precheckCopyTreeDirs(
	ctx context.Context,
	rfs ports.RemoteFSPort,
	ns remotecanon.RemoteNamespace,
	dirs []xfrcore.PlannedRelayDir,
	p CopyRemoteTreeParams,
	sent remotecanon.Sentinels,
) error {
	for _, d := range dirs {
		if err := remotecanon.VerifyPathAuthorizedWithNS(ctx, p.StrictPaths, rfs, ns, p.Binding, d.Dst, sent); err != nil {
			return err
		}
		if exists, isDir, err := remotecanon.InspectUploadTarget(ctx, rfs, d.Dst); err != nil || (exists && !isDir) {
			if err != nil {
				return err
			}
			return domi18n.EF(
				ports.ErrAlreadyExists,
				domi18n.KeyCommonPathForbidden,
				domi18n.BoundStr("path", d.Dst.String()),
				domi18n.Msg("reason", domi18n.NewMessage(domi18n.KeyUCTransferReasonExistsNonDir)),
			)
		}
	}
	return nil
}

func precheckCopyTreeFiles(
	ctx context.Context,
	rfs ports.RemoteFSPort,
	ns remotecanon.RemoteNamespace,
	files []xfrcore.PlannedRelayFile,
	p CopyRemoteTreeParams,
	sent remotecanon.Sentinels,
) ([]bool, error) {
	existing := make([]bool, len(files))
	for i, f := range files {
		if err := remotecanon.VerifyPathAuthorizedWithNS(ctx, p.StrictPaths, rfs, ns, p.Binding, f.Src, sent); err != nil {
			return nil, err
		}
		if err := remotecanon.VerifyPathAuthorizedWithNS(ctx, p.StrictPaths, rfs, ns, p.Binding, f.Dst, sent); err != nil {
			return nil, err
		}
		exists, isDir, err := remotecanon.InspectUploadTarget(ctx, rfs, f.Dst)
		if err != nil {
			return nil, err
		}
		if exists && isDir {
			return nil, domi18n.EF(
				ports.ErrRemoteIsDir,
				domi18n.KeyCommonPathForbidden,
				domi18n.BoundStr("path", f.Dst.String()),
				domi18n.Msg("reason", domi18n.NewMessage(domi18n.KeyUCTransferReasonTargetIsDir)),
			)
		}
		existing[i] = exists
	}
	return existing, nil
}

func applyCopyTreeOverwriteDecider(ctx context.Context, pl *xfrcore.RelayTreePlan, existing []bool, p CopyRemoteTreeParams) (int, error) {
	decider := xfrcore.NewOverwriteDecider(p.OverwritePolicy, p.Interaction, p.OverwritePrompt, true)
	kept := make([]xfrcore.PlannedRelayFile, 0, len(pl.Files))
	var keptBytes uint64
	skipped := 0
	for i, f := range pl.Files {
		if existing[i] {
			ok, dErr := decider.Decide(ctx, f.Dst.String())
			if dErr != nil {
				return skipped, dErr
			}
			if !ok {
				skipped++
				continue
			}
		}
		kept = append(kept, f)
		keptBytes += uint64(f.Size)
	}
	pl.Files = kept
	pl.TotalBytes = keptBytes
	return skipped, nil
}

func PrecheckRemoteWrite(
	ctx context.Context,
	rfs ports.RemoteFSPort,
	target pathalg.RemotePath,
	ovPol xfrcore.OverwritePolicy,
	interaction ports.InteractionPort,
	prompt xfrcore.OverwritePromptFunc,
) (bool, error) {
	if !ovPol.NeedsOverwriteCheck() {
		return true, nil
	}
	st, lErr := rfs.Lstat(ctx, target)
	if lErr != nil {
		if errors.Is(lErr, ports.ErrNotFound) {
			return true, nil
		}
		return false, lErr
	}
	if st.IsDir() {
		return false, domi18n.EF(
			ports.ErrRemoteIsDir,
			domi18n.KeyCommonPathForbidden,
			domi18n.BoundStr("path", target.String()),
			domi18n.Msg("reason", domi18n.NewMessage(domi18n.KeyUCTransferReasonTargetIsDir)),
		)
	}
	return xfrcore.NewOverwriteDecider(ovPol, interaction, prompt, false).Decide(ctx, target.String())
}
