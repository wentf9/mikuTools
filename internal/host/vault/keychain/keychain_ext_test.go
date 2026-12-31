package keychain_test

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/wentf9/xops-cli/core/domain/secret"
	"github.com/wentf9/xops-cli/core/ports"
	"github.com/wentf9/xops-cli/core/ports/tck"
	"github.com/wentf9/xops-cli/internal/host/vault/keychain"
	"go.uber.org/goleak"
)

var _ ports.SecretVault = (*keychain.Store)(nil)

type memKeychainBackend struct {
	mu     sync.Mutex
	locked bool
	items  map[string][]byte
}

func newMemKeychainBackend(locked bool) *memKeychainBackend {
	return &memKeychainBackend{locked: locked, items: make(map[string][]byte)}
}

func (m *memKeychainBackend) Read(service, account string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.locked {
		return nil, ports.ErrVaultLocked
	}
	v, ok := m.items[service+"\x00"+account]
	if !ok {
		return nil, ports.ErrSecretNotFound
	}
	out := make([]byte, len(v))
	copy(out, v)
	return out, nil
}

func (m *memKeychainBackend) Write(service, account string, box *secret.SecretBox) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.locked {
		return ports.ErrVaultLocked
	}
	for _, tok := range []string{tck.TestSecretTokenA, tck.TestSecretTokenB} {
		var matched bool
		_ = secret.WithBytes([]byte(tok), func(cand *secret.SecretBox) error {
			matched = box.Equal(cand)
			return nil
		})
		if matched {
			m.items[service+"\x00"+account] = []byte(tok)
			return nil
		}
	}
	return ports.ErrInvalidArgument
}

func (m *memKeychainBackend) Delete(service, account string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.locked {
		return ports.ErrVaultLocked
	}
	k := service + "\x00" + account
	if _, ok := m.items[k]; !ok {
		return ports.ErrSecretNotFound
	}
	delete(m.items, k)
	return nil
}

func TestTCKSecretVault_Keychain(t *testing.T) {
	defer goleak.VerifyNone(t)
	tck.RunSecretVaultSuite(t, tck.SecretVaultFixture{
		NewVault: func(t *testing.T) ports.SecretVault {
			st, err := keychain.NewStoreWithBackend(newMemKeychainBackend(false))
			if err != nil {
				t.Fatalf("NewStoreWithBackend 失败: %v", err)
			}
			return st
		},
		NewLockedVault: func(t *testing.T) ports.SecretVault {
			st, err := keychain.NewStoreWithBackend(newMemKeychainBackend(true))
			if err != nil {
				t.Fatalf("NewStoreWithBackend(locked) 失败: %v", err)
			}
			return st
		},
	})
}

func TestKeychain_ZeroValueAndServiceAccount(t *testing.T) {
	defer goleak.VerifyNone(t)
	var zero keychain.Store
	ref := tck.MustRef(t, "mac", "token1")
	svc, acct := keychain.ServiceAccount(ref)
	if svc != "xops:mac" || acct != "token1" {
		t.Fatalf("ServiceAccount = (%q, %q), 期望 (xops:mac, token1)", svc, acct)
	}
	if err := zero.WithSecret(context.Background(), ref, func(*secret.SecretBox) error { return nil }); !errors.Is(err, ports.ErrInvalidArgument) {
		t.Fatalf("零值 WithSecret = %v, 期望 ErrInvalidArgument", err)
	}
}

type dropWriteKeychainBackend struct{}

func (dropWriteKeychainBackend) Read(string, string) ([]byte, error) {
	return nil, ports.ErrSecretNotFound
}
func (dropWriteKeychainBackend) Write(string, string, *secret.SecretBox) error { return nil }
func (dropWriteKeychainBackend) Delete(string, string) error                   { return ports.ErrSecretNotFound }

func TestKeychain_PutAndVerifyWrapsReadbackError(t *testing.T) {
	defer goleak.VerifyNone(t)
	st, err := keychain.NewStoreWithBackend(dropWriteKeychainBackend{})
	if err != nil {
		t.Fatalf("NewStoreWithBackend 失败: %v", err)
	}
	ref := tck.MustRef(t, "mac", "drop")
	err = secret.WithBytes([]byte("tok"), func(box *secret.SecretBox) error {
		return st.PutAndVerify(context.Background(), ref, box)
	})
	if !errors.Is(err, ports.ErrSecretVerifyFailed) {
		t.Fatalf("回读失败 PutAndVerify = %v, 期望 ErrSecretVerifyFailed", err)
	}
}

func TestKeychain_MapOSStatus(t *testing.T) {
	defer goleak.VerifyNone(t)
	if keychain.MapOSStatus(keychain.ErrSecSuccess) != nil {
		t.Fatal("MapOSStatus(0) 须返回 nil")
	}
	if err := keychain.MapOSStatus(keychain.ErrSecItemNotFound); !errors.Is(err, ports.ErrSecretNotFound) {
		t.Fatalf("MapOSStatus(-25300) = %v, 期望 ErrSecretNotFound", err)
	}
	authErr := keychain.MapOSStatus(keychain.ErrSecAuthFailed)
	if !errors.Is(authErr, ports.ErrVaultLocked) || !errors.Is(authErr, ports.ErrAuthFailed) || !strings.Contains(authErr.Error(), "-25293") {
		t.Fatalf("MapOSStatus(-25293) = %v, 期望同时匹配 ErrVaultLocked+ErrAuthFailed 并含 -25293", authErr)
	}
	interErr := keychain.MapOSStatus(keychain.ErrSecInteractionNotAllowed)
	if !errors.Is(interErr, ports.ErrVaultLocked) || !errors.Is(interErr, ports.ErrInteractionUnavailable) || !strings.Contains(interErr.Error(), "-25308") {
		t.Fatalf("MapOSStatus(-25308) = %v, 期望同时匹配 ErrVaultLocked+ErrInteractionUnavailable 并含 -25308", interErr)
	}
	cancelErr := keychain.MapOSStatus(keychain.ErrSecUserCanceled)
	if !errors.Is(cancelErr, ports.ErrVaultLocked) || !errors.Is(cancelErr, ports.ErrInteractionUnavailable) || !strings.Contains(cancelErr.Error(), "-128") {
		t.Fatalf("MapOSStatus(-128) = %v, 期望同时匹配 ErrVaultLocked+ErrInteractionUnavailable 并含 -128", cancelErr)
	}
	entErr := keychain.MapOSStatus(keychain.ErrSecMissingEntitlement)
	if !errors.Is(entErr, ports.ErrPermissionDenied) || !strings.Contains(entErr.Error(), "-34018") {
		t.Fatalf("MapOSStatus(-34018) = %v, 期望匹配 ErrPermissionDenied 并含 -34018", entErr)
	}
	if otherErr := keychain.MapOSStatus(-50); !errors.Is(otherErr, ports.ErrUnsupported) {
		t.Fatalf("MapOSStatus(-50) = %v, 期望 ErrUnsupported", otherErr)
	}
}

func TestKeychain_ProbeAvailable(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx := context.Background()

	okSt, err := keychain.NewStoreWithBackend(newMemKeychainBackend(false))
	if err != nil {
		t.Fatalf("NewStoreWithBackend(ok): %v", err)
	}
	if err := okSt.ProbeAvailable(ctx); err != nil {
		t.Fatalf("已解锁 Keychain ProbeAvailable = %v, 期望 nil", err)
	}

	lockedSt, err := keychain.NewStoreWithBackend(newMemKeychainBackend(true))
	if err != nil {
		t.Fatalf("NewStoreWithBackend(locked): %v", err)
	}
	if err := lockedSt.ProbeAvailable(ctx); !errors.Is(err, ports.ErrVaultLocked) {
		t.Fatalf("锁定态 Keychain ProbeAvailable = %v, 期望 ErrVaultLocked", err)
	}

	var nilCtx context.Context
	if err := okSt.ProbeAvailable(nilCtx); !errors.Is(err, ports.ErrNilContext) {
		t.Fatalf("nil ctx ProbeAvailable = %v, 期望 ErrNilContext", err)
	}
	var zero keychain.Store
	if err := zero.ProbeAvailable(ctx); !errors.Is(err, ports.ErrInvalidArgument) {
		t.Fatalf("零值 Store ProbeAvailable = %v, 期望 ErrInvalidArgument", err)
	}
	if runtime.GOOS != "darwin" {
		if err := keychain.NewStore().ProbeAvailable(ctx); !errors.Is(err, ports.ErrUnsupported) {
			t.Fatalf("非 Darwin ProbeAvailable = %v, 期望 ErrUnsupported", err)
		}
	}
}
