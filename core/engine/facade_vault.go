package engine

import (
	"context"

	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/domain/inventory"
	"github.com/wentf9/xops-cli/core/domain/secret"
	"github.com/wentf9/xops-cli/core/events"
	uccred "github.com/wentf9/xops-cli/core/internal/usecase/credential"
)

//xops:syncclosure
func runCredOpErr(e *Engine, ctx context.Context, stream *events.OperationStream, fn func(context.Context, *uccred.Service) error) error {
	defer closeStreamIfNonNil(stream)
	if e == nil || !e.initialized {
		return ErrEngineNotInitialized
	}
	if e.credential == nil {
		return ErrVaultUnavailable
	}
	return runOpErr(e, ctx, func(c context.Context) error { return fn(c, e.credential) })
}

func (f *VaultFacade) DefaultVaultStore() string {
	e := f.engine()
	if e == nil || !e.initialized || e.credential == nil || e.IsClosed() {
		return ""
	}
	return e.credential.DefaultVaultStore()
}

func (f *VaultFacade) ControlledStores() []string {
	e := f.engine()
	if e == nil || !e.initialized || e.credential == nil || e.IsClosed() {
		return nil
	}
	return e.credential.ControlledStores()
}

func (f *VaultFacade) VaultStatus(ctx context.Context, req VaultOpRequest) (VaultStatus, error) {
	statusReq := uccred.StatusRequest{
		Store: req.Store, Risk: req.Risk, Approver: req.Approver, OperationStream: req.OperationStream,
	}
	var out VaultStatus
	err := runCredOpErr(f.engine(), ctx, req.OperationStream, func(c context.Context, svc *uccred.Service) error {
		var rErr error
		out, rErr = svc.Status(c, statusReq)
		return rErr
	})
	return out, err
}

func (f *VaultFacade) VaultInit(ctx context.Context, req VaultOpRequest,
	//xops:borrowed
	pass *secret.SecretBox,
) error {
	return runCredOpErr(f.engine(), ctx, req.OperationStream, func(c context.Context, svc *uccred.Service) error { return svc.Init(c, req, pass) })
}

func (f *VaultFacade) VaultInitFromBytes(ctx context.Context, req VaultOpRequest, rawPassphrase []byte) error {
	return runCredOpErr(f.engine(), ctx, req.OperationStream, func(c context.Context, svc *uccred.Service) error {
		return svc.InitFromBytes(c, req, rawPassphrase)
	})
}

func (f *VaultFacade) VaultInitWithKeyFile(ctx context.Context, req VaultOpRequest) error {
	return runCredOpErr(f.engine(), ctx, req.OperationStream, func(c context.Context, svc *uccred.Service) error {
		return svc.InitWithKeyFile(c, req)
	})
}

func (f *VaultFacade) VaultInitInteractive(ctx context.Context, req InteractiveVaultOpRequest) error {
	return runCredOpErr(f.engine(), ctx, req.OperationStream, func(c context.Context, svc *uccred.Service) error {
		return svc.InitInteractive(c, req)
	})
}

func (f *VaultFacade) VaultUnlock(ctx context.Context, req VaultOpRequest,
	//xops:borrowed
	pass *secret.SecretBox,
) error {
	return runCredOpErr(f.engine(), ctx, req.OperationStream, func(c context.Context, svc *uccred.Service) error { return svc.Unlock(c, req, pass) })
}

func (f *VaultFacade) VaultUnlockFromBytes(ctx context.Context, req VaultOpRequest, rawPassphrase []byte) error {
	return runCredOpErr(f.engine(), ctx, req.OperationStream, func(c context.Context, svc *uccred.Service) error {
		return svc.UnlockFromBytes(c, req, rawPassphrase)
	})
}

func (f *VaultFacade) VaultUnlockWithKeyFile(ctx context.Context, req VaultOpRequest) error {
	return runCredOpErr(f.engine(), ctx, req.OperationStream, func(c context.Context, svc *uccred.Service) error {
		return svc.UnlockWithKeyFile(c, req)
	})
}

func (f *VaultFacade) VaultUnlockInteractive(ctx context.Context, req InteractiveVaultOpRequest) error {
	return runCredOpErr(f.engine(), ctx, req.OperationStream, func(c context.Context, svc *uccred.Service) error {
		return svc.UnlockInteractive(c, req)
	})
}

func (f *VaultFacade) VaultLock(ctx context.Context, req VaultOpRequest) error {
	return runCredOpErr(f.engine(), ctx, req.OperationStream, func(c context.Context, svc *uccred.Service) error {
		return svc.Lock(c, req)
	})
}

func (f *VaultFacade) VaultDoctor(ctx context.Context, req VaultDoctorRequest) (CredentialDoctorRep, error) {
	var out CredentialDoctorRep
	err := runCredOpErr(f.engine(), ctx, req.OperationStream, func(c context.Context, svc *uccred.Service) error {
		var rErr error
		out, rErr = svc.Doctor(c, req)
		return rErr
	})
	return out, err
}

func (f *VaultFacade) FindSecretReferences(ctx context.Context, req FindSecretReferencesRequest) ([]inventory.SecretReference, error) {
	var out []inventory.SecretReference
	err := runCredOpErr(f.engine(), ctx, req.OperationStream, func(c context.Context, svc *uccred.Service) error {
		var rErr error
		out, rErr = svc.FindReferences(c, req)
		return rErr
	})
	return out, err
}

//xops:syncclosure
//xops:borrowed
func (f *VaultFacade) WithSecret(ctx context.Context, req WithSecretRequest, fn func(box *secret.SecretBox) error) error {
	defer closeStreamIfNonNil(req.OperationStream)
	e := f.engine()
	if e == nil || !e.initialized {
		return ErrEngineNotInitialized
	}
	if fn == nil {
		return domi18n.EF(ErrInvalidRequest, domi18n.KeyCommonNilCallback)
	}
	return runCredOpErr(e, ctx, req.OperationStream, func(c context.Context, svc *uccred.Service) error {
		return svc.WithSecret(c, req, func(box *secret.SecretBox) error { return fn(box) })
	})
}

//xops:syncclosure
//xops:borrowed
func (f *VaultFacade) WithPromptedSecret(ctx context.Context, prompt SecretPromptRequest, fn func(box *secret.SecretBox) error) error {
	e := f.engine()
	if e == nil || !e.initialized {
		return ErrEngineNotInitialized
	}
	if fn == nil {
		return domi18n.EF(ErrInvalidRequest, domi18n.KeyCommonNilCallback)
	}
	return runCredOpErr(e, ctx, nil, func(c context.Context, svc *uccred.Service) error {
		return svc.WithPromptedSecret(c, prompt, func(box *secret.SecretBox) error { return fn(box) })
	})
}

func (f *VaultFacade) DeleteSecret(ctx context.Context, req DeleteSecretRequest) error {
	return runCredOpErr(f.engine(), ctx, req.OperationStream, func(c context.Context, svc *uccred.Service) error {
		return svc.DeleteSecret(c, req)
	})
}

func (f *VaultFacade) GCUnreferencedSecrets(ctx context.Context, req GCUnreferencedRequest) (GCUnreferencedResult, error) {
	var out GCUnreferencedResult
	err := runCredOpErr(f.engine(), ctx, req.OperationStream, func(c context.Context, svc *uccred.Service) error {
		var rErr error
		out, rErr = svc.GCUnreferencedSecrets(c, req)
		return rErr
	})
	return out, err
}

func (f *VaultFacade) ExecuteVaultSaga(ctx context.Context, req VaultSagaRequest,
	//xops:borrowed
	newSecret *secret.SecretBox,
) (SagaResult, error) {
	var out SagaResult
	err := runCredOpErr(f.engine(), ctx, req.OperationStream, func(c context.Context, svc *uccred.Service) error {
		var rErr error
		out, rErr = svc.ExecuteVaultSaga(c, req, newSecret)
		return rErr
	})
	return out, err
}

func (f *VaultFacade) ExecuteVaultSagaFromBytes(ctx context.Context, req VaultSagaRequest, rawSecret []byte) (SagaResult, error) {
	var out SagaResult
	err := runCredOpErr(f.engine(), ctx, req.OperationStream, func(c context.Context, svc *uccred.Service) error {
		var rErr error
		out, rErr = svc.ExecuteVaultSagaFromBytes(c, req, rawSecret)
		return rErr
	})
	return out, err
}

func (f *VaultFacade) ExecuteVaultSagaInteractive(ctx context.Context, req InteractiveVaultSagaRequest) (SagaResult, error) {
	var out SagaResult
	err := runCredOpErr(f.engine(), ctx, req.Saga.OperationStream, func(c context.Context, svc *uccred.Service) error {
		var rErr error
		out, rErr = svc.ExecuteVaultSagaInteractive(c, req)
		return rErr
	})
	return out, err
}

func (f *VaultFacade) RotateSecret(ctx context.Context, req RotateSecretRequest,
	//xops:borrowed
	newSecret *secret.SecretBox,
) (SagaResult, error) {
	var out SagaResult
	err := runCredOpErr(f.engine(), ctx, req.OperationStream, func(c context.Context, svc *uccred.Service) error {
		var rErr error
		out, rErr = svc.RotateSecret(c, req, newSecret)
		return rErr
	})
	return out, err
}

func (f *VaultFacade) RotateSecretInteractive(ctx context.Context, req InteractiveRotateSecretRequest) (SagaResult, error) {
	var out SagaResult
	err := runCredOpErr(f.engine(), ctx, req.Rotate.OperationStream, func(c context.Context, svc *uccred.Service) error {
		var rErr error
		out, rErr = svc.RotateSecretInteractive(c, req)
		return rErr
	})
	return out, err
}
