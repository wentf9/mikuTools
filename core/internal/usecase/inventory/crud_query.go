package inventory

import (
	"context"
	"strings"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/domain/inventory"
	"github.com/wentf9/xops-cli/core/domain/option"
	"github.com/wentf9/xops-cli/core/domain/secret"
	"github.com/wentf9/xops-cli/core/domain/security"
	"github.com/wentf9/xops-cli/core/events"
	"github.com/wentf9/xops-cli/core/internal/usecase/inventory/internal/invresolve"
	"github.com/wentf9/xops-cli/core/internal/usecase/resolver"
	"github.com/wentf9/xops-cli/core/ports"
)

type (
	QueryRequest struct {
		Risk            algebraic.Option[security.RiskLevel]
		Approver        ports.ApprovalPort
		OperationStream *events.OperationStream
	}
	SecretRefCheckRequest struct {
		Ref             secret.Ref
		StoreID         string
		ExtraPending    []inventory.PendingSecretRef
		Risk            algebraic.Option[security.RiskLevel]
		Approver        ports.ApprovalPort
		OperationStream *events.OperationStream
	}
)

func (s *Service) GetSnapshot(ctx context.Context, req QueryRequest) (ports.InventorySnapshot, error) {
	var out ports.InventorySnapshot
	err := runInspect(ctx, s, "get_snapshot", "load inventory snapshot", req.Risk, req.Approver, req.OperationStream, func(c context.Context) (rErr error) {
		out, rErr = s.store.Load(c)
		return rErr
	})
	return out, err
}

func (s *Service) ListHosts(ctx context.Context, req QueryRequest) ([]inventory.Host, ports.Revision, error) {
	snap, err := s.GetSnapshot(ctx, req)
	if err != nil {
		return nil, algebraic.Zero[ports.Revision](), err
	}
	return snap.Graph().Hosts(), snap.Revision(), nil
}

func (s *Service) ListIdentities(ctx context.Context, req QueryRequest) ([]inventory.Identity, ports.Revision, error) {
	snap, err := s.GetSnapshot(ctx, req)
	if err != nil {
		return nil, algebraic.Zero[ports.Revision](), err
	}
	return snap.Graph().Identities(), snap.Revision(), nil
}

func (s *Service) ListProfiles(ctx context.Context, req QueryRequest) ([]inventory.Profile, ports.Revision, error) {
	snap, err := s.GetSnapshot(ctx, req)
	if err != nil {
		return nil, algebraic.Zero[ports.Revision](), err
	}
	return snap.Graph().Profiles(), snap.Revision(), nil
}

func (s *Service) ListNodes(ctx context.Context, req QueryRequest) ([]inventory.Node, ports.Revision, error) {
	snap, err := s.GetSnapshot(ctx, req)
	if err != nil {
		return nil, algebraic.Zero[ports.Revision](), err
	}
	return snap.Graph().Nodes(), snap.Revision(), nil
}

func loadAssetSnapshot(ctx context.Context, s *Service, req QueryRequest, kind string, idValid bool) (ports.InventorySnapshot, error) {
	if !idValid {
		closeIfNonNil(req.OperationStream)
		return algebraic.Zero[ports.InventorySnapshot](), domi18n.EF(ErrInvalidRequest, domi18n.KeyCommonFieldValueInvalid, domi18n.Str("field", kind+"_id"))
	}
	return s.GetSnapshot(ctx, req)
}

func (s *Service) GetHost(ctx context.Context, id inventory.HostID, req QueryRequest) (z inventory.Host, rev ports.Revision, err error) {
	snap, err := loadAssetSnapshot(ctx, s, req, "host", id.IsValid())
	if err != nil {
		return z, rev, err
	}
	for _, h := range snap.Graph().Hosts() {
		if h.ID().Equal(id) {
			return h, snap.Revision(), nil
		}
	}
	return z, algebraic.Zero[ports.Revision](), domi18n.WrapSentinelDetail(ErrAssetNotFound, nil, "host "+id.String())
}

func (s *Service) GetProfile(ctx context.Context, id inventory.ProfileID, req QueryRequest) (z inventory.Profile, rev ports.Revision, err error) {
	snap, err := loadAssetSnapshot(ctx, s, req, "profile", id.IsValid())
	if err != nil {
		return z, rev, err
	}
	for _, p := range snap.Graph().Profiles() {
		if p.ID().Equal(id) {
			return p, snap.Revision(), nil
		}
	}
	return z, algebraic.Zero[ports.Revision](), domi18n.EF(ErrAssetNotFound, domi18n.KeyUCInvProfileNotFound, domi18n.BoundStr("profile", id.String()))
}

func (s *Service) ResolveAssetCanonicalID(ctx context.Context, kind resolver.AssetKind, idOrAlias string) (string, bool, error) {
	if s == nil || !s.valid || s.store == nil || !kind.IsValid() || idOrAlias == "" || strings.TrimSpace(idOrAlias) != idOrAlias {
		return "", false, nil
	}
	snap, err := s.store.Load(ctx)
	if err != nil {
		return "", false, err
	}
	ref, err := resolver.ResolveAssetRef(snap.Graph(), kind, idOrAlias)
	if err != nil {
		return "", false, nil
	}
	return ref.CanonicalID(), true, nil
}

func (s *Service) lookupAssetOffline(ctx context.Context, kind resolver.AssetKind, idOrAlias string) (z resolver.ResolvedAsset, rev ports.Revision, err error) {
	if err = s.checkCtxReady(ctx); err != nil {
		return z, rev, err
	}
	if s.store == nil {
		return z, rev, ErrStoreUnavailable
	}
	if idOrAlias == "" || strings.TrimSpace(idOrAlias) != idOrAlias {
		return z, rev, domi18n.EF(ErrInvalidRequest, domi18n.KeyCommonFieldValueInvalid, domi18n.Str("field", "asset_ref"))
	}
	snap, err := s.store.Load(ctx)
	if err == nil {
		z, err = resolver.ResolveAssetRef(snap.Graph(), kind, idOrAlias)
	}
	if err != nil {
		return algebraic.Zero[resolver.ResolvedAsset](), rev, err
	}
	return z, snap.Revision(), nil
}

func (s *Service) LookupNodeOffline(ctx context.Context, idOrAlias string) (z inventory.Node, rev ports.Revision, err error) {
	ref, rev, err := s.lookupAssetOffline(ctx, resolver.AssetKindNode, idOrAlias)
	if err != nil {
		return z, rev, err
	}
	n, _ := ref.Node().Get()
	return n, rev, nil
}

func (s *Service) LookupHostOffline(ctx context.Context, idOrAlias string) (z inventory.Host, rev ports.Revision, err error) {
	ref, rev, err := s.lookupAssetOffline(ctx, resolver.AssetKindHost, idOrAlias)
	if err != nil {
		return z, rev, err
	}
	h, _ := ref.Host().Get()
	return h, rev, nil
}

func (s *Service) LookupIdentityOffline(ctx context.Context, idOrAlias string) (z inventory.Identity, rev ports.Revision, err error) {
	ref, rev, err := s.lookupAssetOffline(ctx, resolver.AssetKindIdentity, idOrAlias)
	if err != nil {
		return z, rev, err
	}
	ident, _ := ref.Identity().Get()
	return ident, rev, nil
}

func (s *Service) ResolveAssetRef(ctx context.Context, kind resolver.AssetKind, idOrAlias string, req QueryRequest) (z resolver.ResolvedAsset, rev ports.Revision, err error) {
	if !kind.IsValid() || idOrAlias == "" || strings.TrimSpace(idOrAlias) != idOrAlias {
		closeIfNonNil(req.OperationStream)
		return z, rev, domi18n.EF(ErrInvalidRequest, domi18n.KeyCommonFieldValueInvalid, domi18n.Str("field", "asset_ref"))
	}
	snap, err := s.GetSnapshot(ctx, req)
	if err == nil {
		z, err = resolver.ResolveAssetRef(snap.Graph(), kind, idOrAlias)
	}
	if err != nil {
		return algebraic.Zero[resolver.ResolvedAsset](), rev, err
	}
	return z, snap.Revision(), nil
}

func (s *Service) ResolveTargetAuthSubjectsOffline(ctx context.Context, rawTarget string) resolver.TargetAuthResolution {
	var g inventory.Graph
	if s != nil && s.valid && s.store != nil && ctx != nil && ctx.Err() == nil {
		if snap, err := s.store.Load(ctx); err == nil {
			g = snap.Graph()
		}
	}
	return resolver.ResolveTargetAuthSubjects(g, rawTarget)
}

func (s *Service) ResolveSelection(ctx context.Context, req resolver.SelectionRequest) (resolver.SelectionResult, error) {
	if err := s.checkCtxReady(ctx); err != nil {
		return algebraic.Zero[resolver.SelectionResult](), err
	}
	var g inventory.Graph
	var managedIdx *invresolve.ManagedGraphIndex
	if s.store != nil {
		snap, err := s.store.Load(ctx)
		if err != nil {
			return algebraic.Zero[resolver.SelectionResult](), err
		}
		g = snap.Graph()
		managedIdx = invresolve.BuildManagedGraphIndex(g)
	}
	return resolver.ResolveSelection(ctx, g, req, func(c context.Context, targetSpec string, cliOpts option.OptionLayer, allowDNS, allowAdHoc bool) (resolver.ResolvedTargetSummary, error) {
		rt, err := s.resolveTargetWithIndex(c, managedIdx, ResolveTargetRequest{
			Target: targetSpec, CLIOptions: cliOpts, AllowDNSResolve: allowDNS, AllowAdHocRules: allowAdHoc,
		})
		if err != nil {
			return resolver.ResolvedTargetSummary{}, err
		}
		return rt.ToSelectionSummary(targetSpec), nil
	})
}

func (s *Service) LookupHost(ctx context.Context, idOrAlias string, req QueryRequest) (inventory.Host, ports.Revision, error) {
	ref, rev, err := s.ResolveAssetRef(ctx, resolver.AssetKindHost, idOrAlias, req)
	if err != nil {
		return algebraic.Zero[inventory.Host](), algebraic.Zero[ports.Revision](), err
	}
	h, _ := ref.Host().Get()
	return h, rev, nil
}

func (s *Service) GetIdentity(ctx context.Context, id inventory.IdentityID, req QueryRequest) (z inventory.Identity, rev ports.Revision, err error) {
	snap, err := loadAssetSnapshot(ctx, s, req, "identity", id.IsValid())
	if err != nil {
		return z, rev, err
	}
	for _, item := range snap.Graph().Identities() {
		if item.ID().Equal(id) {
			return item, snap.Revision(), nil
		}
	}
	return z, algebraic.Zero[ports.Revision](), domi18n.WrapSentinelDetail(ErrAssetNotFound, nil, "identity "+id.String())
}

func (s *Service) GetNode(ctx context.Context, id inventory.NodeID, req QueryRequest) (z inventory.Node, rev ports.Revision, err error) {
	snap, err := loadAssetSnapshot(ctx, s, req, "node", id.IsValid())
	if err != nil {
		return z, rev, err
	}
	for _, n := range snap.Graph().Nodes() {
		if n.ID().Equal(id) {
			return n, snap.Revision(), nil
		}
	}
	return z, algebraic.Zero[ports.Revision](), domi18n.WrapSentinelDetail(ErrAssetNotFound, nil, "node "+id.String())
}

func (s *Service) LookupNode(ctx context.Context, idOrAlias string, req QueryRequest) (inventory.Node, ports.Revision, error) {
	ref, rev, err := s.ResolveAssetRef(ctx, resolver.AssetKindNode, idOrAlias, req)
	if err != nil {
		return algebraic.Zero[inventory.Node](), algebraic.Zero[ports.Revision](), err
	}
	n, _ := ref.Node().Get()
	return n, rev, nil
}

func (s *Service) ValidateDAG(ctx context.Context, req QueryRequest) (inventory.DAGReport, error) {
	var out inventory.DAGReport
	err := runInspect(ctx, s, "validate_dag", "validate proxy jump DAG", req.Risk, req.Approver, req.OperationStream, func(c context.Context) (rErr error) {
		snap, sErr := s.store.Load(c)
		if sErr != nil {
			return sErr
		}
		g := snap.Graph()
		out, rErr = inventory.ValidateProxyDAG(g.Nodes(), g.Profiles(), s.maxJumpDepth)
		return rErr
	})
	return out, err
}

func (s *Service) CheckSecretReferences(ctx context.Context, req SecretRefCheckRequest) ([]inventory.SecretReference, error) {
	hasRef := req.Ref.IsValid()
	if hasRef == (req.StoreID != "") {
		closeIfNonNil(req.OperationStream)
		return nil, domi18n.EF(ErrInvalidRequest, domi18n.KeyCommonOneOfRequired, domi18n.Str("options", "Ref, StoreID"))
	}
	if err := invresolve.ValidateExtraPending(req.ExtraPending); err != nil {
		closeIfNonNil(req.OperationStream)
		return nil, err
	}
	var out []inventory.SecretReference
	err := runInspect(ctx,
		s,
		"check_secret_references",
		"check 6-location secret references",
		req.Risk,
		req.Approver,
		req.OperationStream,
		func(c context.Context) error {
			snap, sErr := s.store.Load(c)
			if sErr != nil {
				return sErr
			}
			pending, pErr := s.mergePendingRefsExcluding(algebraic.Zero[security.OperationID](), req.ExtraPending)
			if pErr != nil {
				return pErr
			}
			if hasRef {
				out = snap.Graph().FindSecretReferences(req.Ref, pending...)
				return nil
			}
			out = snap.Graph().FindStoreReferences(req.StoreID, pending...)
			return nil
		})
	return out, err
}
