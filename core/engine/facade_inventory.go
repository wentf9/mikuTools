package engine

import (
	"bytes"
	"context"
	"encoding/binary"
	"unicode/utf16"
	"unicode/utf8"

	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/domain/inventory"
	"github.com/wentf9/xops-cli/core/domain/secret"
	"github.com/wentf9/xops-cli/core/internal/foundation/textcodec"
	ucinv "github.com/wentf9/xops-cli/core/internal/usecase/inventory"
)

func (f *InventoryFacade) GetInventorySnapshot(ctx context.Context, req InventoryQueryRequest) (InventorySnapshot, error) {
	e := f.engine()
	var out InventorySnapshot
	err := runOpStreamErr(e, ctx, req.OperationStream, func(c context.Context) error {
		var rErr error
		out, rErr = e.inventory.GetSnapshot(c, req)
		return rErr
	})
	return out, err
}

func (f *InventoryFacade) GetHost(ctx context.Context, id inventory.HostID, req InventoryQueryRequest) (inventory.Host, Revision, error) {
	e := f.engine()
	var (
		out inventory.Host
		rev Revision
	)
	err := runOpStreamErr(e, ctx, req.OperationStream, func(c context.Context) error {
		var rErr error
		out, rev, rErr = e.inventory.GetHost(c, id, req)
		return rErr
	})
	return out, rev, err
}

func (f *InventoryFacade) LookupHost(ctx context.Context, idOrAlias string, req InventoryQueryRequest) (inventory.Host, Revision, error) {
	e := f.engine()
	var (
		out inventory.Host
		rev Revision
	)
	err := runOpStreamErr(e, ctx, req.OperationStream, func(c context.Context) error {
		var rErr error
		out, rev, rErr = e.inventory.LookupHost(c, idOrAlias, req)
		return rErr
	})
	return out, rev, err
}

func (f *InventoryFacade) GetIdentity(ctx context.Context, id inventory.IdentityID, req InventoryQueryRequest) (inventory.Identity, Revision, error) {
	e := f.engine()
	var (
		out inventory.Identity
		rev Revision
	)
	err := runOpStreamErr(e, ctx, req.OperationStream, func(c context.Context) error {
		var rErr error
		out, rev, rErr = e.inventory.GetIdentity(c, id, req)
		return rErr
	})
	return out, rev, err
}

func (f *InventoryFacade) GetProfile(ctx context.Context, id inventory.ProfileID, req InventoryQueryRequest) (inventory.Profile, Revision, error) {
	e := f.engine()
	var (
		out inventory.Profile
		rev Revision
	)
	err := runOpStreamErr(e, ctx, req.OperationStream, func(c context.Context) error {
		var rErr error
		out, rev, rErr = e.inventory.GetProfile(c, id, req)
		return rErr
	})
	return out, rev, err
}

func (f *InventoryFacade) GetNode(ctx context.Context, id inventory.NodeID, req InventoryQueryRequest) (inventory.Node, Revision, error) {
	e := f.engine()
	var (
		out inventory.Node
		rev Revision
	)
	err := runOpStreamErr(e, ctx, req.OperationStream, func(c context.Context) error {
		var rErr error
		out, rev, rErr = e.inventory.GetNode(c, id, req)
		return rErr
	})
	return out, rev, err
}

func (f *InventoryFacade) LookupNode(ctx context.Context, idOrAlias string, req InventoryQueryRequest) (inventory.Node, Revision, error) {
	e := f.engine()
	var (
		out inventory.Node
		rev Revision
	)
	err := runOpStreamErr(e, ctx, req.OperationStream, func(c context.Context) error {
		var rErr error
		out, rev, rErr = e.inventory.LookupNode(c, idOrAlias, req)
		return rErr
	})
	return out, rev, err
}

func (f *InventoryFacade) ResolveAssetRef(ctx context.Context, kind AssetKind, idOrAlias string, req InventoryQueryRequest) (ResolvedAsset, Revision, error) {
	e := f.engine()
	var (
		out ResolvedAsset
		rev Revision
	)
	err := runOpStreamErr(e, ctx, req.OperationStream, func(c context.Context) error {
		var rErr error
		out, rev, rErr = e.inventory.ResolveAssetRef(c, kind, idOrAlias, req)
		return rErr
	})
	return out, rev, err
}

func (f *InventoryFacade) ResolveSelection(ctx context.Context, req SelectionRequest) (SelectionResult, error) {
	e := f.engine()
	var out SelectionResult
	err := runOpErr(e, ctx, func(c context.Context) error {
		var rErr error
		out, rErr = e.inventory.ResolveSelection(c, req)
		return rErr
	})
	return out, err
}

func (f *InventoryFacade) ListHosts(ctx context.Context, req InventoryQueryRequest) ([]inventory.Host, Revision, error) {
	e := f.engine()
	var (
		out []inventory.Host
		rev Revision
	)
	err := runOpStreamErr(e, ctx, req.OperationStream, func(c context.Context) error {
		var rErr error
		out, rev, rErr = e.inventory.ListHosts(c, req)
		return rErr
	})
	return out, rev, err
}

func (f *InventoryFacade) ListIdentities(ctx context.Context, req InventoryQueryRequest) ([]inventory.Identity, Revision, error) {
	e := f.engine()
	var (
		out []inventory.Identity
		rev Revision
	)
	err := runOpStreamErr(e, ctx, req.OperationStream, func(c context.Context) error {
		var rErr error
		out, rev, rErr = e.inventory.ListIdentities(c, req)
		return rErr
	})
	return out, rev, err
}

func (f *InventoryFacade) ListProfiles(ctx context.Context, req InventoryQueryRequest) ([]inventory.Profile, Revision, error) {
	e := f.engine()
	var (
		out []inventory.Profile
		rev Revision
	)
	err := runOpStreamErr(e, ctx, req.OperationStream, func(c context.Context) error {
		var rErr error
		out, rev, rErr = e.inventory.ListProfiles(c, req)
		return rErr
	})
	return out, rev, err
}

func (f *InventoryFacade) ListNodes(ctx context.Context, req InventoryQueryRequest) ([]inventory.Node, Revision, error) {
	e := f.engine()
	var (
		out []inventory.Node
		rev Revision
	)
	err := runOpStreamErr(e, ctx, req.OperationStream, func(c context.Context) error {
		var rErr error
		out, rev, rErr = e.inventory.ListNodes(c, req)
		return rErr
	})
	return out, rev, err
}

func (f *InventoryFacade) CreateHost(ctx context.Context, req HostMutationRequest) (MutationResult, error) {
	e := f.engine()
	var out MutationResult
	err := runOpStreamErr(e, ctx, req.OperationStream, func(c context.Context) error {
		var rErr error
		out, rErr = e.inventory.CreateHost(c, req)
		return rErr
	})
	return out, err
}

func (f *InventoryFacade) UpdateHost(ctx context.Context, req HostMutationRequest) (MutationResult, error) {
	e := f.engine()
	var out MutationResult
	err := runOpStreamErr(e, ctx, req.OperationStream, func(c context.Context) error {
		var rErr error
		out, rErr = e.inventory.UpdateHost(c, req)
		return rErr
	})
	return out, err
}

func (f *InventoryFacade) DeleteHost(ctx context.Context, req DeleteAssetRequest) (MutationResult, error) {
	e := f.engine()
	var out MutationResult
	err := runOpStreamErr(e, ctx, req.OperationStream, func(c context.Context) error {
		id, err := inventory.ParseHostID(req.ID)
		if err != nil {
			return domi18n.WrapSentinel(ErrInvalidRequest, err)
		}
		out, err = e.inventory.DeleteHost(c, ucinv.DeleteHostRequest{
			ID:               id,
			ExpectedRevision: req.ExpectedRevision,
			ScopeSummary:     req.ScopeSummary,
			Risk:             req.Risk,
			Approver:         req.Approver,
			OperationStream:  req.OperationStream,
		})
		return err
	})
	return out, err
}

func (f *InventoryFacade) CreateIdentity(ctx context.Context, req IdentityMutationRequest) (MutationResult, error) {
	e := f.engine()
	var out MutationResult
	err := runOpStreamErr(e, ctx, req.OperationStream, func(c context.Context) error {
		var rErr error
		out, rErr = e.inventory.CreateIdentity(c, req)
		return rErr
	})
	return out, err
}

func (f *InventoryFacade) UpdateIdentity(ctx context.Context, req IdentityMutationRequest) (MutationResult, error) {
	e := f.engine()
	var out MutationResult
	err := runOpStreamErr(e, ctx, req.OperationStream, func(c context.Context) error {
		var rErr error
		out, rErr = e.inventory.UpdateIdentity(c, req)
		return rErr
	})
	return out, err
}

func (f *InventoryFacade) DeleteIdentity(ctx context.Context, req DeleteAssetRequest) (MutationResult, error) {
	e := f.engine()
	var out MutationResult
	err := runOpStreamErr(e, ctx, req.OperationStream, func(c context.Context) error {
		id, err := inventory.ParseIdentityID(req.ID)
		if err != nil {
			return domi18n.WrapSentinel(ErrInvalidRequest, err)
		}
		out, err = e.inventory.DeleteIdentity(c, ucinv.DeleteIdentityRequest{
			ID:                         id,
			ExpectedRevision:           req.ExpectedRevision,
			DeleteUnusedSecrets:        req.DeleteUnusedSecrets,
			RequireSecretsUnreferenced: req.RequireSecretsUnreferenced,
			ExtraPending:               req.ExtraPending,
			ScopeSummary:               req.ScopeSummary,
			Risk:                       req.Risk,
			Approver:                   req.Approver,
			OperationStream:            req.OperationStream,
		})
		return err
	})
	return out, err
}

func (f *InventoryFacade) CreateProfile(ctx context.Context, req ProfileMutationRequest) (MutationResult, error) {
	e := f.engine()
	var out MutationResult
	err := runOpStreamErr(e, ctx, req.OperationStream, func(c context.Context) error {
		var rErr error
		out, rErr = e.inventory.CreateProfile(c, req)
		return rErr
	})
	return out, err
}

func (f *InventoryFacade) UpdateProfile(ctx context.Context, req ProfileMutationRequest) (MutationResult, error) {
	e := f.engine()
	var out MutationResult
	err := runOpStreamErr(e, ctx, req.OperationStream, func(c context.Context) error {
		var rErr error
		out, rErr = e.inventory.UpdateProfile(c, req)
		return rErr
	})
	return out, err
}

func (f *InventoryFacade) UpsertProfile(ctx context.Context, req ProfileMutationRequest) (MutationResult, error) {
	e := f.engine()
	var out MutationResult
	err := runOpStreamErr(e, ctx, req.OperationStream, func(c context.Context) error {
		var rErr error
		out, rErr = e.inventory.UpsertProfile(c, req)
		return rErr
	})
	return out, err
}

func (f *InventoryFacade) DeleteProfile(ctx context.Context, req DeleteAssetRequest) (MutationResult, error) {
	e := f.engine()
	var out MutationResult
	err := runOpStreamErr(e, ctx, req.OperationStream, func(c context.Context) error {
		id, err := inventory.ParseProfileID(req.ID)
		if err != nil {
			return domi18n.WrapSentinel(ErrInvalidRequest, err)
		}
		out, err = e.inventory.DeleteProfile(c, ucinv.DeleteProfileRequest{
			ID:                         id,
			ExpectedRevision:           req.ExpectedRevision,
			DeleteUnusedSecrets:        req.DeleteUnusedSecrets,
			RequireSecretsUnreferenced: req.RequireSecretsUnreferenced,
			ExtraPending:               req.ExtraPending,
			ScopeSummary:               req.ScopeSummary,
			Risk:                       req.Risk,
			Approver:                   req.Approver,
			OperationStream:            req.OperationStream,
		})
		return err
	})
	return out, err
}

func (f *InventoryFacade) BatchAttachProfile(ctx context.Context, req BatchProfileRequest) (BatchProfileResult, error) {
	e := f.engine()
	var out BatchProfileResult
	err := runOpStreamErr(e, ctx, req.OperationStream, func(c context.Context) error {
		var rErr error
		out, rErr = e.inventory.BatchAttachProfile(c, req)
		return rErr
	})
	return out, err
}

func (f *InventoryFacade) BatchDetachProfile(ctx context.Context, req BatchProfileRequest) (BatchProfileResult, error) {
	e := f.engine()
	var out BatchProfileResult
	err := runOpStreamErr(e, ctx, req.OperationStream, func(c context.Context) error {
		var rErr error
		out, rErr = e.inventory.BatchDetachProfile(c, req)
		return rErr
	})
	return out, err
}

func (f *InventoryFacade) SetDefaultIdentity(ctx context.Context, req SetDefaultIdentityRequest) (MutationResult, error) {
	e := f.engine()
	var out MutationResult
	err := runOpStreamErr(e, ctx, req.OperationStream, func(c context.Context) error {
		var rErr error
		out, rErr = e.inventory.SetDefaultIdentity(c, req)
		return rErr
	})
	return out, err
}

func (f *InventoryFacade) CreateNode(ctx context.Context, req NodeMutationRequest) (MutationResult, error) {
	e := f.engine()
	var out MutationResult
	err := runOpStreamErr(e, ctx, req.OperationStream, func(c context.Context) error {
		var rErr error
		out, rErr = e.inventory.CreateNode(c, req)
		return rErr
	})
	return out, err
}

func (f *InventoryFacade) UpdateNode(ctx context.Context, req NodeMutationRequest) (MutationResult, error) {
	e := f.engine()
	var out MutationResult
	err := runOpStreamErr(e, ctx, req.OperationStream, func(c context.Context) error {
		var rErr error
		out, rErr = e.inventory.UpdateNode(c, req)
		return rErr
	})
	return out, err
}

func (f *InventoryFacade) RenameNode(ctx context.Context, req RenameNodeRequest) (RenameNodeResult, error) {
	e := f.engine()
	var out RenameNodeResult
	err := runOpStreamErr(e, ctx, req.OperationStream, func(c context.Context) error {
		var rErr error
		out, rErr = e.inventory.RenameNode(c, req)
		return rErr
	})
	return out, err
}

func (f *InventoryFacade) DeleteNode(ctx context.Context, req DeleteAssetRequest) (MutationResult, error) {
	e := f.engine()
	var out MutationResult
	err := runOpStreamErr(e, ctx, req.OperationStream, func(c context.Context) error {
		id, err := inventory.ParseNodeID(req.ID)
		if err != nil {
			return domi18n.WrapSentinel(ErrInvalidRequest, err)
		}
		out, err = e.inventory.DeleteNode(c, ucinv.DeleteNodeRequest{
			ID:                         id,
			ExpectedRevision:           req.ExpectedRevision,
			DeleteUnusedSecrets:        req.DeleteUnusedSecrets,
			RequireSecretsUnreferenced: req.RequireSecretsUnreferenced,
			PruneOrphanedEntities:      req.PruneOrphanedEntities,
			ExtraPending:               req.ExtraPending,
			ScopeSummary:               req.ScopeSummary,
			Risk:                       req.Risk,
			Approver:                   req.Approver,
			OperationStream:            req.OperationStream,
		})
		return err
	})
	return out, err
}

func (f *InventoryFacade) BatchDeleteNodes(ctx context.Context, req BatchDeleteNodesRequest) (MutationResult, error) {
	e := f.engine()
	var out MutationResult
	err := runOpStreamErr(e, ctx, req.OperationStream, func(c context.Context) error {
		if len(req.IDs) == 0 {
			return domi18n.EF(ErrInvalidRequest, domi18n.KeyCommonFieldValueInvalid, domi18n.Str("field", "IDs"))
		}
		ids := make([]inventory.NodeID, 0, len(req.IDs))
		for _, raw := range req.IDs {
			id, err := inventory.ParseNodeID(raw)
			if err != nil {
				return domi18n.WrapSentinel(ErrInvalidRequest, err)
			}
			ids = append(ids, id)
		}
		var rErr error
		out, rErr = e.inventory.BatchDeleteNodes(c, ucinv.BatchDeleteNodesRequest{
			IDs:                        ids,
			ExpectedRevision:           req.ExpectedRevision,
			DeleteUnusedSecrets:        req.DeleteUnusedSecrets,
			RequireSecretsUnreferenced: req.RequireSecretsUnreferenced,
			PruneOrphanedEntities:      req.PruneOrphanedEntities,
			ExtraPending:               req.ExtraPending,
			ScopeSummary:               req.ScopeSummary,
			Risk:                       req.Risk,
			Approver:                   req.Approver,
			OperationStream:            req.OperationStream,
		})
		return rErr
	})
	return out, err
}

func (f *InventoryFacade) ValidateDAG(ctx context.Context, req InventoryQueryRequest) (inventory.DAGReport, error) {
	e := f.engine()
	var out inventory.DAGReport
	err := runOpStreamErr(e, ctx, req.OperationStream, func(c context.Context) error {
		var rErr error
		out, rErr = e.inventory.ValidateDAG(c, req)
		return rErr
	})
	return out, err
}

func (f *InventoryFacade) CheckSecretReferences(ctx context.Context, req SecretRefCheckRequest) ([]inventory.SecretReference, error) {
	e := f.engine()
	var out []inventory.SecretReference
	err := runOpStreamErr(e, ctx, req.OperationStream, func(c context.Context) error {
		var rErr error
		out, rErr = e.inventory.CheckSecretReferences(c, req)
		return rErr
	})
	return out, err
}

func (f *InventoryFacade) InventoryDoctor(ctx context.Context, req InventoryDoctorRequest) (InventoryDoctorRep, error) {
	e := f.engine()
	var out InventoryDoctorRep
	err := runOpStreamErr(e, ctx, req.OperationStream, func(c context.Context) error {
		var rErr error
		out, rErr = e.inventory.Doctor(c, req)
		return rErr
	})
	return out, err
}

func (f *InventoryFacade) SupportedImportFormats() []string {
	e := f.engine()
	if e == nil || !e.initialized {
		return nil
	}
	return e.inventory.SupportedImportFormats()
}

func (f *InventoryFacade) PlanImport(ctx context.Context, req ImportRequest) (ImportPreview, error) {
	e := f.engine()
	var out ImportPreview
	err := runOpStreamErr(e, ctx, req.OperationStream, func(c context.Context) error {
		var rErr error
		out, rErr = e.inventory.PlanImport(c, toImportSourceReq(req))
		return rErr
	})
	return out, err
}

func (f *InventoryFacade) ApplyImport(ctx context.Context, req ImportRequest) (ImportResult, error) {
	e := f.engine()
	var out ImportResult
	err := runOpStreamErr(e, ctx, req.OperationStream, func(c context.Context) error {
		var rErr error
		out, rErr = e.inventory.ApplyImport(c, ucinv.ApplyImportRequest{
			Source:           toImportSourceReq(req),
			ExpectedRevision: req.ExpectedRevision,
			DryRun:           req.DryRun,
			ScopeSummary:     req.ScopeSummary,
		})
		return rErr
	})
	return out, err
}

func toImportSourceReq(req ImportRequest) ucinv.ImportSourceRequest {
	return ucinv.ImportSourceRequest{
		Format: req.Format, SourceName: req.SourceName, Reader: req.Reader,
		FilePath: req.FilePath, FollowIncludes: req.FollowIncludes, SymlinkPolicy: req.SymlinkPolicy,
		SyncMode: req.SyncMode, SyncScope: req.SyncScope, MergePolicy: req.MergePolicy,
		Bundle: req.Bundle, IgnoreUnknownColumns: req.IgnoreUnknownColumns, ColumnMap: req.ColumnMap,
		DefaultProfiles: req.DefaultProfiles, DefaultIdentity: req.DefaultIdentity,
		DefaultAuthKind: req.DefaultAuthKind, DefaultUser: req.DefaultUser, Sheet: req.Sheet,
		Risk: req.Risk, Approver: req.Approver, OperationStream: req.OperationStream,
	}
}

// DecodeImportSample decodes a bounded import sniff sample from UTF-8, UTF-8-BOM,
// UTF-16LE/BE-BOM, or strict GB18030/GBK (tolerating a truncated trailing multibyte sequence).
func DecodeImportSample(raw []byte) (string, bool) {
	if len(raw) == 0 {
		return "", true
	}
	if bytes.HasPrefix(raw, []byte{0xEF, 0xBB, 0xBF}) {
		return decodeSampleUTF8Only(raw[3:])
	}
	if bytes.HasPrefix(raw, []byte{0xFF, 0xFE}) {
		return decodeSampleUTF16(raw[2:], binary.LittleEndian)
	}
	if bytes.HasPrefix(raw, []byte{0xFE, 0xFF}) {
		return decodeSampleUTF16(raw[2:], binary.BigEndian)
	}
	return decodeSampleUTF8OrGB(raw)
}

func decodeSampleUTF8Only(raw []byte) (string, bool) {
	if bytes.IndexByte(raw, 0) >= 0 {
		return "", false
	}
	if utf8.Valid(raw) {
		return string(raw), true
	}
	maxDrop := min(utf8.UTFMax-1, len(raw)-1)
	for drop := 1; drop <= maxDrop; drop++ {
		cut := len(raw) - drop
		if utf8.RuneStart(raw[cut]) && !utf8.FullRune(raw[cut:]) && utf8.Valid(raw[:cut]) {
			return string(raw[:cut]), true
		}
	}
	return "", false
}

func decodeSampleUTF8OrGB(raw []byte) (string, bool) {
	if bytes.IndexByte(raw, 0) >= 0 {
		return "", false
	}
	if utf8.Valid(raw) {
		return string(raw), true
	}
	res := textcodec.DecodeWirePrefix(raw)
	if res.Lossy {
		return "", false
	}
	return res.Text, true
}

func decodeSampleUTF16(payload []byte, bo binary.ByteOrder) (string, bool) {
	if len(payload)%2 != 0 {
		if len(payload) < 2 {
			return "", false
		}
		payload = payload[:len(payload)-1]
	}
	var out []byte
	for i := 0; i < len(payload); i += 2 {
		u := bo.Uint16(payload[i:])
		if u == 0 {
			return "", false
		}
		r := rune(u)
		if utf16.IsSurrogate(r) {
			if i+2 >= len(payload) {
				break
			}
			dec := utf16.DecodeRune(r, rune(bo.Uint16(payload[i+2:])))
			if dec == utf8.RuneError {
				return "", false
			}
			r = dec
			i += 2
		}
		out = utf8.AppendRune(out, r)
	}
	return string(out), true
}

func (f *InventoryFacade) EnrollEncryptedPrivateKeyIdentity(ctx context.Context, req EnrollEncryptedPrivateKeyRequest) (EnrollEncryptedPrivateKeyResult, error) {
	e := f.engine()
	var out EnrollEncryptedPrivateKeyResult
	err := runOpStreamErr(e, ctx, req.OperationStream, func(c context.Context) error {
		var rErr error
		out, rErr = e.inventory.EnrollEncryptedPrivateKeyIdentity(c, req)
		return rErr
	})
	return out, err
}

func (f *InventoryFacade) EnrollEncryptedPrivateKeyIdentityFromBytes(ctx context.Context, req EnrollEncryptedPrivateKeyRequest, rawPassphrase []byte) (EnrollEncryptedPrivateKeyResult, error) {
	e := f.engine()
	var out EnrollEncryptedPrivateKeyResult
	err := runOpStreamErr(e, ctx, req.OperationStream, func(c context.Context) error {
		var rErr error
		out, rErr = e.inventory.EnrollEncryptedPrivateKeyIdentityFromBytes(c, req, rawPassphrase)
		return rErr
	})
	return out, err
}

func (f *InventoryFacade) EnrollEncryptedPrivateKeyIdentityWithSecret(ctx context.Context, req EnrollEncryptedPrivateKeyRequest,
	//xops:borrowed
	passphrase *secret.SecretBox,
) (EnrollEncryptedPrivateKeyResult, error) {
	e := f.engine()
	var out EnrollEncryptedPrivateKeyResult
	err := runOpStreamErr(e, ctx, req.OperationStream, func(c context.Context) error {
		var rErr error
		out, rErr = e.inventory.EnrollEncryptedPrivateKeyIdentityWithSecret(c, req, passphrase)
		return rErr
	})
	return out, err
}

func (f *InventoryFacade) UpsertManagedNodeBundle(ctx context.Context, req UpsertManagedNodeBundleRequest) (MutationResult, error) {
	e := f.engine()
	var out MutationResult
	err := runOpStreamErr(e, ctx, req.OperationStream, func(c context.Context) error {
		var rErr error
		out, rErr = e.inventory.UpsertManagedNodeBundle(c, req)
		return rErr
	})
	return out, err
}

func (f *InventoryFacade) RememberTarget(ctx context.Context, req RememberTargetRequest) (RememberTargetResult, error) {
	e := f.engine()
	var out RememberTargetResult
	err := runOpStreamErr(e, ctx, req.OperationStream, func(c context.Context) error {
		var rErr error
		out, rErr = e.inventory.RememberTarget(c, req)
		return rErr
	})
	return out, err
}
