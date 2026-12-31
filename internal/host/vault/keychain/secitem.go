package keychain

import (
	"errors"

	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/ports"
	"github.com/wentf9/xops-cli/internal/i18n"
)

const (
	ErrSecSuccess               int32 = 0
	ErrSecUserCanceled          int32 = -128
	ErrSecAuthFailed            int32 = -25293
	ErrSecDuplicateItem         int32 = -25299
	ErrSecItemNotFound          int32 = -25300
	ErrSecInteractionNotAllowed int32 = -25308
	ErrSecMissingEntitlement    int32 = -34018

	secUnlockStateStatus = uint32(1)
	secReadPermStatus    = uint32(2)
	secWritePermStatus   = uint32(4)
)

type readOnlyProber interface {
	ProbeReadOnly(service, account string) error
}

func MapOSStatus(status int32) error {
	switch status {
	case ErrSecSuccess:
		return nil
	case ErrSecItemNotFound:
		return ports.ErrSecretNotFound
	case ErrSecAuthFailed:
		return domi18n.WrapSentinel(
			ports.ErrVaultLocked,
			i18n.EF(ports.ErrAuthFailed, i18n.KeyHostVaultKeychainOSStatus, i18n.Int("status", int(status))),
		)
	case ErrSecInteractionNotAllowed, ErrSecUserCanceled:
		return domi18n.WrapSentinel(
			ports.ErrVaultLocked,
			i18n.EF(ports.ErrInteractionUnavailable, i18n.KeyHostVaultKeychainOSStatus, i18n.Int("status", int(status))),
		)
	case ErrSecMissingEntitlement:
		return i18n.EF(ports.ErrPermissionDenied, i18n.KeyHostVaultKeychainOSStatus, i18n.Int("status", int(status)))
	default:
		return i18n.EF(ports.ErrUnsupported, i18n.KeyHostVaultKeychainOSStatus, i18n.Int("status", int(status)))
	}
}

type secItemConstants struct {
	secClass                uintptr
	secClassGenericPassword uintptr
	secAttrService          uintptr
	secAttrAccount          uintptr
	secValueData            uintptr
	secReturnData           uintptr
	secMatchLimit           uintptr
	secMatchLimitOne        uintptr
	secUseAuthUI            uintptr
	secUseAuthUIFail        uintptr
	cfBooleanTrue           uintptr
}

type secItemAPI interface {
	consts() secItemConstants
	makeCFString(s string) (uintptr, error)
	makeCFDict(keys, vals []uintptr) (uintptr, error)
	copyCFDataBytes(dataRef uintptr) []byte
	releaseCF(ref uintptr)
	disableUserInteraction()
	hasSoftProbe() bool
	softCopyDefault() (uintptr, int32)
	softGetStatus(kcRef uintptr) (uint32, int32)
	secItemCopyMatching(query uintptr) (uintptr, int32)
	secItemAdd(attrs uintptr) int32
	secItemUpdate(query, attrsToUpdate uintptr) int32
	secItemDelete(query uintptr) int32
}

func secItemProbeAvailable(api secItemAPI) error {
	if api.hasSoftProbe() {
		return secItemSoftProbe(api)
	}
	err := secItemProbeReadOnly(api, probeServiceName, probeAccountName)
	if err == nil || errors.Is(err, ports.ErrSecretNotFound) {
		return nil
	}
	return err
}

func secItemSoftProbe(api secItemAPI) error {
	api.disableUserInteraction()
	kcRef, status := api.softCopyDefault()
	if status != ErrSecSuccess {
		return MapOSStatus(status)
	}
	if kcRef == 0 {
		return ports.ErrUnsupported
	}
	defer api.releaseCF(kcRef)
	kcStatus, status := api.softGetStatus(kcRef)
	if status != ErrSecSuccess {
		return MapOSStatus(status)
	}
	if kcStatus&secUnlockStateStatus == 0 {
		return ports.ErrVaultLocked
	}
	if kcStatus&(secReadPermStatus|secWritePermStatus) != (secReadPermStatus | secWritePermStatus) {
		return ports.ErrPermissionDenied
	}
	return nil
}

// secItemReadQuery 构造面向默认 login.keychain-db 的 SecItemCopyMatching 查询字典；
// 刻意不设置 kSecUseDataProtectionKeychain，确保无签名/Homebrew CLI 与存量条目 100% 兼容。
func secItemReadQuery(api secItemAPI, service, account string) (uintptr, error) {
	cfSvc, err := api.makeCFString(service)
	if err != nil {
		return 0, err
	}
	defer api.releaseCF(cfSvc)
	cfAcct, err := api.makeCFString(account)
	if err != nil {
		return 0, err
	}
	defer api.releaseCF(cfAcct)
	c := api.consts()
	keys := []uintptr{
		c.secClass,
		c.secAttrService,
		c.secAttrAccount,
		c.secReturnData,
		c.secMatchLimit,
		c.secUseAuthUI,
	}
	vals := []uintptr{
		c.secClassGenericPassword,
		cfSvc,
		cfAcct,
		c.cfBooleanTrue,
		c.secMatchLimitOne,
		c.secUseAuthUIFail,
	}
	return api.makeCFDict(keys, vals)
}

func secItemIdentityDict(api secItemAPI, cfSvc, cfAcct uintptr) (uintptr, error) {
	c := api.consts()
	keys := []uintptr{c.secClass, c.secAttrService, c.secAttrAccount}
	vals := []uintptr{c.secClassGenericPassword, cfSvc, cfAcct}
	return api.makeCFDict(keys, vals)
}

func secItemProbeReadOnly(api secItemAPI, service, account string) error {
	api.disableUserInteraction()
	query, err := secItemReadQuery(api, service, account)
	if err != nil {
		return err
	}
	defer api.releaseCF(query)
	result, status := api.secItemCopyMatching(query)
	if result != 0 {
		defer api.releaseCF(result)
	}
	return MapOSStatus(status)
}

func secItemRead(api secItemAPI, service, account string) ([]byte, error) {
	api.disableUserInteraction()
	query, err := secItemReadQuery(api, service, account)
	if err != nil {
		return nil, err
	}
	defer api.releaseCF(query)
	result, status := api.secItemCopyMatching(query)
	if result != 0 {
		defer api.releaseCF(result)
	}
	if status != ErrSecSuccess {
		return nil, MapOSStatus(status)
	}
	if result == 0 {
		return []byte{}, nil
	}
	return api.copyCFDataBytes(result), nil
}

func secItemWriteDataRef(api secItemAPI, service, account string, cfData uintptr) error {
	api.disableUserInteraction()
	cfSvc, err := api.makeCFString(service)
	if err != nil {
		return err
	}
	defer api.releaseCF(cfSvc)
	cfAcct, err := api.makeCFString(account)
	if err != nil {
		return err
	}
	defer api.releaseCF(cfAcct)
	c := api.consts()
	addKeys := []uintptr{c.secClass, c.secAttrService, c.secAttrAccount, c.secValueData}
	addVals := []uintptr{c.secClassGenericPassword, cfSvc, cfAcct, cfData}
	addAttrs, err := api.makeCFDict(addKeys, addVals)
	if err != nil {
		return err
	}
	defer api.releaseCF(addAttrs)
	status := api.secItemAdd(addAttrs)
	if status == ErrSecSuccess {
		return nil
	}
	if status != ErrSecDuplicateItem {
		return MapOSStatus(status)
	}
	return secItemUpdateExisting(api, cfSvc, cfAcct, cfData)
}

func secItemUpdateExisting(api secItemAPI, cfSvc, cfAcct, cfData uintptr) error {
	query, err := secItemIdentityDict(api, cfSvc, cfAcct)
	if err != nil {
		return err
	}
	defer api.releaseCF(query)
	c := api.consts()
	updateAttrs, err := api.makeCFDict([]uintptr{c.secValueData}, []uintptr{cfData})
	if err != nil {
		return err
	}
	defer api.releaseCF(updateAttrs)
	return MapOSStatus(api.secItemUpdate(query, updateAttrs))
}

func secItemDelete(api secItemAPI, service, account string) error {
	api.disableUserInteraction()
	cfSvc, err := api.makeCFString(service)
	if err != nil {
		return err
	}
	defer api.releaseCF(cfSvc)
	cfAcct, err := api.makeCFString(account)
	if err != nil {
		return err
	}
	defer api.releaseCF(cfAcct)
	query, err := secItemIdentityDict(api, cfSvc, cfAcct)
	if err != nil {
		return err
	}
	defer api.releaseCF(query)
	return MapOSStatus(api.secItemDelete(query))
}
