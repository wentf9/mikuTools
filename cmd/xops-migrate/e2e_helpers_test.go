//go:build e2e

package main

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/wentf9/xops-cli/core/domain/secret"
	"github.com/wentf9/xops-cli/core/ports"
	"github.com/wentf9/xops-cli/internal/migrate/wizard"
)

type fileEntrySnap struct {
	rel     string
	size    int64
	modTime int64
	content []byte
}

func snapshotDirTree(t *testing.T, root string) []fileEntrySnap {
	t.Helper()
	var out []fileEntrySnap
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		var content []byte
		if info.Mode().IsRegular() {
			content, err = os.ReadFile(p)
			if err != nil {
				return err
			}
		}
		out = append(out, fileEntrySnap{
			rel:     rel,
			size:    info.Size(),
			modTime: info.ModTime().UnixNano(),
			content: content,
		})
		return nil
	})
	if err != nil {
		t.Fatalf("snapshotDirTree(%q): %v", root, err)
	}
	return out
}

func assertSourceTreeUntouched(t *testing.T, root string, before []fileEntrySnap) {
	t.Helper()
	after := snapshotDirTree(t, root)
	if len(before) != len(after) {
		t.Fatalf("旧源目录文件数量发生变化: before=%d after=%d", len(before), len(after))
	}
	for i := range before {
		a, b := before[i], after[i]
		if a.rel != b.rel || a.size != b.size || a.modTime != b.modTime || !bytes.Equal(a.content, b.content) {
			t.Fatalf("旧源目录被修改: before=%s(size=%d,mtime=%d) after=%s(size=%d,mtime=%d)",
				a.rel, a.size, a.modTime, b.rel, b.size, b.modTime)
		}
		if strings.HasSuffix(b.rel, ".lock") {
			t.Fatalf("旧源目录绝不允许出现 .lock 文件: %s", b.rel)
		}
	}
}

func assertVaultSecretEquals(t *testing.T, v ports.SecretVault, storeName, itemName, want string) {
	t.Helper()
	ref, err := secret.NewRef(storeName, itemName)
	if err != nil {
		t.Fatalf("secret.NewRef(%s/%s): %v", storeName, itemName, err)
	}
	matched := false
	err = v.WithSecret(context.Background(), ref, func(box *secret.SecretBox) error {
		return secret.WithBytes([]byte(want), func(wantBox *secret.SecretBox) error {
			matched = box.Equal(wantBox)
			return nil
		})
	})
	if err != nil || !matched {
		t.Fatalf("目标 v2 凭据 %s/%s 校验失败: err=%v matched=%v", storeName, itemName, err, matched)
	}
}

const (
	e2ePrebuiltBinEnv = "XOPS_E2E_PREBUILT_BIN"
	e2eCacheDirEnv    = "XOPS_E2E_CACHE_DIR"
)

func TestMain(m *testing.M) {
	var cacheDir string
	if strings.TrimSpace(os.Getenv(e2ePrebuiltBinEnv)) == "" &&
		strings.TrimSpace(os.Getenv(e2eCacheDirEnv)) == "" &&
		os.Getenv(e2eHelperModeEnv) != "serve" {
		if dir, err := os.MkdirTemp("", "xops-migrate-e2e-cache-*"); err == nil {
			if err := os.Setenv(e2eCacheDirEnv, dir); err == nil {
				cacheDir = dir
			} else {
				_ = os.RemoveAll(dir)
			}
		}
	}
	code := m.Run()
	if cacheDir != "" {
		_ = os.RemoveAll(cacheDir)
	}
	os.Exit(code)
}

func buildRealXopsBinary(t *testing.T) string {
	t.Helper()
	if prebuilt := strings.TrimSpace(os.Getenv(e2ePrebuiltBinEnv)); prebuilt != "" {
		info, err := os.Stat(prebuilt)
		if err != nil || info.IsDir() {
			t.Fatalf("预编译 cmd/xops 二进制不可用 (%s=%q): err=%v", e2ePrebuiltBinEnv, prebuilt, err)
		}
		return prebuilt
	}
	binName := "xops-e2e-check"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	if cacheDir := strings.TrimSpace(os.Getenv(e2eCacheDirEnv)); cacheDir != "" {
		if dirInfo, err := os.Stat(cacheDir); err == nil && dirInfo.IsDir() {
			return ensureCachedRealXopsBinary(t, cacheDir, binName)
		}
	}
	binPath := filepath.Join(t.TempDir(), binName)
	compileRealXopsBinaryTo(t, binPath)
	return binPath
}

func ensureCachedRealXopsBinary(t *testing.T, cacheDir, binName string) string {
	t.Helper()
	target := filepath.Join(cacheDir, binName)
	if info, err := os.Stat(target); err == nil && !info.IsDir() {
		return target
	}
	tmpDir, err := os.MkdirTemp(cacheDir, "build-*")
	if err != nil {
		t.Fatalf("创建临时编译目录失败: %v", err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()
	tmpBin := filepath.Join(tmpDir, binName)
	compileRealXopsBinaryTo(t, tmpBin)
	if err := os.Rename(tmpBin, target); err != nil {
		if info, statErr := os.Stat(target); statErr == nil && !info.IsDir() {
			return target
		}
		t.Fatalf("写入缓存 cmd/xops 二进制失败: %v", err)
	}
	return target
}

func compileRealXopsBinaryTo(t *testing.T, binPath string) {
	t.Helper()
	cmd := exec.Command("go", "build", "-o", binPath, "./cmd/xops")
	cmd.Dir = repoRootDir(t)
	cmd.Env = replaceOrAppendMigrateEnv(os.Environ(), "CGO_ENABLED", "0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("编译真实 cmd/xops 失败: %v\n%s", err, string(out))
	}
}

func replaceOrAppendMigrateEnv(base []string, key, val string) []string {
	out := make([]string, 0, len(base)+1)
	for _, kv := range base {
		k, _, ok := strings.Cut(kv, "=")
		if ok && strings.EqualFold(k, key) {
			continue
		}
		out = append(out, kv)
	}
	return append(out, key+"="+val)
}

func runRealXopsCommand(t *testing.T, binPath, xopsHome string, args ...string) (string, error) {
	t.Helper()
	isolatedHome := t.TempDir()
	cmd := exec.Command(binPath, args...)
	cmd.Env = append(os.Environ(),
		"HOME="+isolatedHome,
		"USERPROFILE="+isolatedHome,
		"XOPS_HOME="+xopsHome,
		"XOPS_CONFIG_DIR=",
		"XOPS_LANG=en",
	)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func hasFindingCategory(findings []wizard.FindingJSON, sev, cat string) bool {
	return slices.ContainsFunc(findings, func(f wizard.FindingJSON) bool {
		return f.Severity.String() == sev && f.Category.String() == cat
	})
}
