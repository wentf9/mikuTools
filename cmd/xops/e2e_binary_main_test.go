//go:build e2e

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const (
	e2ePrebuiltBinEnv = "XOPS_E2E_PREBUILT_BIN"
	e2eCacheDirEnv    = "XOPS_E2E_CACHE_DIR"
)

func setupE2ECacheDir() func() {
	if strings.TrimSpace(os.Getenv(e2ePrebuiltBinEnv)) != "" ||
		strings.TrimSpace(os.Getenv(e2eCacheDirEnv)) != "" ||
		os.Getenv(spVaultHelperModeEnv) == "serve" {
		return nil
	}
	dir, err := os.MkdirTemp("", "xops-e2e-bin-cache-*")
	if err != nil {
		return nil
	}
	if err := os.Setenv(e2eCacheDirEnv, dir); err != nil {
		_ = os.RemoveAll(dir)
		return nil
	}
	return func() {
		_ = os.RemoveAll(dir)
	}
}

func resolveCompiledXopsMainBinary(t *testing.T) string {
	t.Helper()
	if prebuilt := strings.TrimSpace(os.Getenv(e2ePrebuiltBinEnv)); prebuilt != "" {
		info, err := os.Stat(prebuilt)
		if err != nil || info.IsDir() {
			t.Fatalf("预编译 xops 二进制不可用 (%s=%q): err=%v", e2ePrebuiltBinEnv, prebuilt, err)
		}
		return prebuilt
	}
	exeName := compiledXopsExeName()
	if cacheDir := strings.TrimSpace(os.Getenv(e2eCacheDirEnv)); cacheDir != "" {
		if dirInfo, err := os.Stat(cacheDir); err == nil && dirInfo.IsDir() {
			return ensureCachedXopsMainBinary(t, cacheDir, exeName)
		}
	}
	binPath := filepath.Join(t.TempDir(), exeName)
	compileXopsBinaryTo(t, binPath)
	return binPath
}

func ensureCachedXopsMainBinary(t *testing.T, cacheDir, exeName string) string {
	t.Helper()
	target := filepath.Join(cacheDir, exeName)
	if info, err := os.Stat(target); err == nil && !info.IsDir() {
		return target
	}
	tmpDir, err := os.MkdirTemp(cacheDir, "build-*")
	if err != nil {
		t.Fatalf("创建临时编译目录失败: %v", err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()
	tmpBin := filepath.Join(tmpDir, exeName)
	compileXopsBinaryTo(t, tmpBin)
	if err := os.Rename(tmpBin, target); err != nil {
		if info, statErr := os.Stat(target); statErr == nil && !info.IsDir() {
			return target
		}
		t.Fatalf("写入缓存 xops 二进制失败: %v", err)
	}
	return target
}

func compileXopsBinaryTo(t *testing.T, outPath string) {
	t.Helper()
	cmd := exec.Command("go", "build", "-o", outPath, ".")
	cmd.Env = replaceOrAppendTestEnv(os.Environ(), "CGO_ENABLED", "0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("编译真实 xops 二进制失败: %v\n%s", err, string(out))
	}
}

func compiledXopsExeName() string {
	if runtime.GOOS == "windows" {
		return "xops.exe"
	}
	return "xops"
}

func replaceOrAppendTestEnv(base []string, key, val string) []string {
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
