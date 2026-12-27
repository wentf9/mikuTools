package engine

import (
	"context"

	"github.com/wentf9/xops-cli/core/domain/secret"
	uccred "github.com/wentf9/xops-cli/core/internal/usecase/credential"
)

func (f *VaultFacade) InspectVault(ctx context.Context, req VaultInspectRequest) (VaultInspectReport, error) {
	var out VaultInspectReport
	err := runCredOpErr(f.engine(), ctx, req.OperationStream, func(c context.Context, svc *uccred.Service) error {
		var rErr error
		out, rErr = svc.InspectVault(c, req)
		return rErr
	})
	return out, err
}

func (f *VaultFacade) RewrapVault(
	ctx context.Context, req VaultRewrapCallRequest,
	//xops:borrowed
	currentPass *secret.SecretBox,
	//xops:borrowed
	newPass *secret.SecretBox,
) (VaultRewrapCallResult, error) {
	var out VaultRewrapCallResult
	err := runCredOpErr(f.engine(), ctx, req.OperationStream, func(c context.Context, svc *uccred.Service) error {
		var rErr error
		out, rErr = svc.RewrapVault(c, req, currentPass, newPass)
		return rErr
	})
	return out, err
}

func (f *VaultFacade) RewrapVaultFromBytes(ctx context.Context, req VaultRewrapCallRequest, currentRaw, newRaw []byte) (VaultRewrapCallResult, error) {
	var out VaultRewrapCallResult
	err := runCredOpErr(f.engine(), ctx, req.OperationStream, func(c context.Context, svc *uccred.Service) error {
		var rErr error
		out, rErr = svc.RewrapVaultFromBytes(c, req, currentRaw, newRaw)
		return rErr
	})
	return out, err
}

func (f *VaultFacade) RewrapVaultInteractive(ctx context.Context, req InteractiveVaultRewrapRequest) (VaultRewrapCallResult, error) {
	var out VaultRewrapCallResult
	err := runCredOpErr(f.engine(), ctx, req.OperationStream, func(c context.Context, svc *uccred.Service) error {
		var rErr error
		out, rErr = svc.RewrapVaultInteractive(c, req)
		return rErr
	})
	return out, err
}

func (f *VaultFacade) ReencryptVault(
	ctx context.Context, req VaultReencryptCallRequest,
	//xops:borrowed
	pass *secret.SecretBox,
) (VaultReencryptReport, error) {
	var out VaultReencryptReport
	err := runCredOpErr(f.engine(), ctx, req.OperationStream, func(c context.Context, svc *uccred.Service) error {
		var rErr error
		out, rErr = svc.ReencryptVault(c, req, pass)
		return rErr
	})
	return out, err
}

func (f *VaultFacade) ReencryptVaultFromBytes(ctx context.Context, req VaultReencryptCallRequest, rawPass []byte) (VaultReencryptReport, error) {
	var out VaultReencryptReport
	err := runCredOpErr(f.engine(), ctx, req.OperationStream, func(c context.Context, svc *uccred.Service) error {
		var rErr error
		out, rErr = svc.ReencryptVaultFromBytes(c, req, rawPass)
		return rErr
	})
	return out, err
}

func (f *VaultFacade) ReencryptVaultInteractive(ctx context.Context, req InteractiveVaultReencryptRequest) (VaultReencryptReport, error) {
	var out VaultReencryptReport
	err := runCredOpErr(f.engine(), ctx, req.OperationStream, func(c context.Context, svc *uccred.Service) error {
		var rErr error
		out, rErr = svc.ReencryptVaultInteractive(c, req)
		return rErr
	})
	return out, err
}

func (f *VaultFacade) CloneVault(ctx context.Context, req VaultCloneCallRequest) (VaultCloneReport, error) {
	var out VaultCloneReport
	err := runCredOpErr(f.engine(), ctx, req.OperationStream, func(c context.Context, svc *uccred.Service) error {
		var rErr error
		out, rErr = svc.CloneVault(c, req)
		return rErr
	})
	return out, err
}

func (f *VaultFacade) RestoreVault(ctx context.Context, req VaultRestoreCallRequest) (VaultRestoreReport, error) {
	var out VaultRestoreReport
	err := runCredOpErr(f.engine(), ctx, req.OperationStream, func(c context.Context, svc *uccred.Service) error {
		var rErr error
		out, rErr = svc.RestoreVault(c, req)
		return rErr
	})
	return out, err
}

func (f *VaultFacade) PruneVault(ctx context.Context, req VaultPruneCallRequest) (VaultPruneReport, error) {
	var out VaultPruneReport
	err := runCredOpErr(f.engine(), ctx, req.OperationStream, func(c context.Context, svc *uccred.Service) error {
		var rErr error
		out, rErr = svc.PruneVault(c, req)
		return rErr
	})
	return out, err
}

func (f *VaultFacade) MigrateSecrets(ctx context.Context, req MigrateSecretsRequest) (MigrateSecretsResult, error) {
	var out MigrateSecretsResult
	err := runCredOpErr(f.engine(), ctx, req.OperationStream, func(c context.Context, svc *uccred.Service) error {
		var rErr error
		out, rErr = svc.MigrateSecrets(c, req)
		return rErr
	})
	return out, err
}

func (f *VaultFacade) DoctorFix(ctx context.Context, req DoctorFixRequest) (DoctorFixReport, error) {
	var out DoctorFixReport
	err := runCredOpErr(f.engine(), ctx, req.OperationStream, func(c context.Context, svc *uccred.Service) error {
		var rErr error
		out, rErr = svc.DoctorFix(c, req)
		return rErr
	})
	return out, err
}

func (f *VaultFacade) EnrollTOTP(
	ctx context.Context, req EnrollTOTPRequest,
	//xops:borrowed
	seed *secret.SecretBox,
) (EnrollTOTPResult, error) {
	e := f.engine()
	var out EnrollTOTPResult
	err := runOpStreamErr(e, ctx, req.OperationStream, func(c context.Context) error {
		var rErr error
		out, rErr = e.inventory.EnrollTOTP(c, req, seed)
		return rErr
	})
	return out, err
}

func (f *VaultFacade) EnrollTOTPFromBytes(ctx context.Context, req EnrollTOTPRequest, rawSeed []byte) (EnrollTOTPResult, error) {
	e := f.engine()
	var out EnrollTOTPResult
	err := runOpStreamErr(e, ctx, req.OperationStream, func(c context.Context) error {
		var rErr error
		out, rErr = e.inventory.EnrollTOTPFromBytes(c, req, rawSeed)
		return rErr
	})
	return out, err
}

func (f *VaultFacade) EnrollChallenge(ctx context.Context, req EnrollChallengeRequest) (EnrollChallengeResult, error) {
	e := f.engine()
	var out EnrollChallengeResult
	err := runOpStreamErr(e, ctx, req.OperationStream, func(c context.Context) error {
		var rErr error
		out, rErr = e.inventory.EnrollChallenge(c, req)
		return rErr
	})
	return out, err
}
