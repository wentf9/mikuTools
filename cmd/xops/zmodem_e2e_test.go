//go:build e2e

package main_test

import (
	"bytes"
	"context"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.uber.org/goleak"

	"github.com/wentf9/xops-cli/core/conc"
)

type stdioPipeRunResult struct {
	szCode   int
	rzCode   int
	szStderr string
	rzStderr string
	szErr    error
	rzErr    error
}

func runStdioZModemPipePair(
	t *testing.T,
	binPath string,
	env []string,
	szArgs []string,
	rzArgs []string,
) stdioPipeRunResult {
	t.Helper()
	szToRzR, szToRzW, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe(sz->rz): %v", err)
	}
	rzToSzR, rzToSzW, err := os.Pipe()
	if err != nil {
		_ = szToRzR.Close()
		_ = szToRzW.Close()
		t.Fatalf("os.Pipe(rz->sz): %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	szCmd := exec.CommandContext(ctx, binPath, szArgs...)
	szCmd.Env = env
	szCmd.Stdin = rzToSzR
	szCmd.Stdout = szToRzW
	var szErrBuf bytes.Buffer
	szCmd.Stderr = &szErrBuf

	rzCmd := exec.CommandContext(ctx, binPath, rzArgs...)
	rzCmd.Env = env
	rzCmd.Stdin = szToRzR
	rzCmd.Stdout = rzToSzW
	var rzErrBuf bytes.Buffer
	rzCmd.Stderr = &rzErrBuf

	if err := szCmd.Start(); err != nil {
		_ = szToRzR.Close()
		_ = szToRzW.Close()
		_ = rzToSzR.Close()
		_ = rzToSzW.Close()
		t.Fatalf("Start sz %v: %v", szArgs, err)
	}
	if err := rzCmd.Start(); err != nil {
		_ = szCmd.Process.Kill()
		_ = szCmd.Wait()
		_ = szToRzR.Close()
		_ = szToRzW.Close()
		_ = rzToSzR.Close()
		_ = rzToSzW.Close()
		t.Fatalf("Start rz %v: %v", rzArgs, err)
	}
	// Close parent copies so EOF propagates when either child exits.
	_ = szToRzR.Close()
	_ = szToRzW.Close()
	_ = rzToSzR.Close()
	_ = rzToSzW.Close()

	var res stdioPipeRunResult
	_ = conc.RunWait(ctx, func(_ context.Context, n *conc.Nursery) error {
		_ = n.Go(func(context.Context) error {
			res.szCode, res.szErr = waitExitCode(szCmd)
			return nil
		})
		_ = n.Go(func(context.Context) error {
			res.rzCode, res.rzErr = waitExitCode(rzCmd)
			return nil
		})
		return nil
	})
	res.szStderr = szErrBuf.String()
	res.rzStderr = rzErrBuf.String()
	return res
}

func waitExitCode(cmd *exec.Cmd) (int, error) {
	err := cmd.Wait()
	if err == nil {
		return 0, nil
	}
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		return exitErr.ExitCode(), nil
	}
	return -1, err
}

func TestE2E_ZModemLocalStdioPipesAndInitFree(t *testing.T) {
	defer goleak.VerifyNone(t)
	binPath := buildCompiledXops(t, "-X 'main.buildVersion=v2.5.0-zmodem-stdio'")

	// Non-existent XOPS_HOME with NO config.yaml to prove init-free contract.
	emptyXopsHome := filepath.Join(t.TempDir(), "never-created-xops-home")
	env := mergeEnv(os.Environ(), map[string]string{
		"XOPS_HOME": emptyXopsHome,
		"XOPS_LANG": "en",
		"NO_COLOR":  "1",
	})

	t.Run("MultiFileHazardPayloadAndZeroByte", func(t *testing.T) {
		assertLocalStdioMultiFileHazard(t, binPath, env)
	})
	t.Run("NoClobber", func(t *testing.T) {
		assertLocalStdioNoClobber(t, binPath, env)
	})
	t.Run("Rename", func(t *testing.T) {
		assertLocalStdioRename(t, binPath, env)
	})
	t.Run("Overwrite", func(t *testing.T) {
		assertLocalStdioOverwrite(t, binPath, env)
	})
	t.Run("ResumeAndCorruptPrefixFailClosed", func(t *testing.T) {
		assertLocalStdioResume(t, binPath, env)
	})
	t.Run("RejectJSONOnRawStdio", func(t *testing.T) {
		assertLocalStdioRejectJSON(t, binPath, env)
	})
	t.Run("ForgedHostileZFileRejectedWithZeroWrites", func(t *testing.T) {
		assertLocalStdioForgedHostileZFile(t, binPath, env)
	})

	assertFileNotExist(t, emptyXopsHome)
}

func assertLocalStdioMultiFileHazard(t *testing.T, binPath string, env []string) {
	t.Helper()
	srcDir := t.TempDir()
	dstDir := t.TempDir()

	hazardPayload := buildZModemHazardPayload(180)
	notesPayload := []byte("zmodem-e2e-utf8-notes: 你好世界\nline2\n")
	fHazard := writeE2EFile(t, srcDir, "hazard.bin", hazardPayload)
	fEmpty := writeE2EFile(t, srcDir, "empty.bin", nil)
	fNotes := writeE2EFile(t, srcDir, "notes.txt", notesPayload)

	res := runStdioZModemPipePair(t, binPath, env,
		[]string{"sz", "--no-raw-tty", "-e", fHazard, fEmpty, fNotes},
		[]string{"rz", "--no-raw-tty", "-e", "-d", dstDir},
	)
	if res.szErr != nil || res.rzErr != nil || res.szCode != 0 || res.rzCode != 0 {
		t.Fatalf("stdio sz/rz multi-file failed: sz=(%d,%v,%q) rz=(%d,%v,%q)",
			res.szCode, res.szErr, res.szStderr, res.rzCode, res.rzErr, res.rzStderr)
	}
	assertFileSHA256(t, filepath.Join(dstDir, "hazard.bin"), hazardPayload)
	assertFileSHA256(t, filepath.Join(dstDir, "empty.bin"), nil)
	assertFileSHA256(t, filepath.Join(dstDir, "notes.txt"), notesPayload)
	if !strings.Contains(res.szStderr, "zmodem sent 3 file(s)") || !strings.Contains(res.rzStderr, "zmodem received 3 file(s)") {
		t.Fatalf("unexpected stderr summaries: sz=%q rz=%q", res.szStderr, res.rzStderr)
	}

	// Verify 'xops zmodem sz' / 'xops zmodem rz' subcommand aliases work init-free
	// with an existing empty XOPS_HOME directory (no config.yaml).
	existingEmptyHome := t.TempDir()
	existingEmptyEnv := mergeEnv(env, map[string]string{"XOPS_HOME": existingEmptyHome})
	aliasDst := t.TempDir()
	resAlias := runStdioZModemPipePair(t, binPath, existingEmptyEnv,
		[]string{"zmodem", "sz", "--no-raw-tty", "-q", fNotes},
		[]string{"zmodem", "rz", "--no-raw-tty", "-q", "-d", aliasDst},
	)
	if resAlias.szErr != nil || resAlias.rzErr != nil || resAlias.szCode != 0 || resAlias.rzCode != 0 {
		t.Fatalf("zmodem sz/rz alias failed: sz=(%d,%v,%q) rz=(%d,%v,%q)",
			resAlias.szCode, resAlias.szErr, resAlias.szStderr, resAlias.rzCode, resAlias.rzErr, resAlias.rzStderr)
	}
	assertFileSHA256(t, filepath.Join(aliasDst, "notes.txt"), notesPayload)
	assertDirEmpty(t, existingEmptyHome)
}

func assertLocalStdioNoClobber(t *testing.T, binPath string, env []string) {
	t.Helper()
	srcDir := t.TempDir()
	dstDir := t.TempDir()

	oldData := []byte("keep-original-no-clobber")
	newData := []byte("should-be-skipped-payload")
	freshData := []byte("fresh-file-delivered")
	writeE2EFile(t, dstDir, "conflict.bin", oldData)
	fConflict := writeE2EFile(t, srcDir, "conflict.bin", newData)
	fFresh := writeE2EFile(t, srcDir, "fresh.bin", freshData)

	res := runStdioZModemPipePair(t, binPath, env,
		[]string{"sz", "--no-raw-tty", fConflict, fFresh},
		[]string{"rz", "--no-raw-tty", "--no-clobber", "-d", dstDir},
	)
	if res.szErr != nil || res.rzErr != nil || res.szCode != 0 || res.rzCode != 0 {
		t.Fatalf("no-clobber roundtrip failed: sz=(%d,%v,%q) rz=(%d,%v,%q)",
			res.szCode, res.szErr, res.szStderr, res.rzCode, res.rzErr, res.rzStderr)
	}
	assertFileSHA256(t, filepath.Join(dstDir, "conflict.bin"), oldData)
	assertFileSHA256(t, filepath.Join(dstDir, "fresh.bin"), freshData)
	if !strings.Contains(res.rzStderr, "skipped 1 file(s)") {
		t.Fatalf("expected skipped summary in rz stderr, got %q", res.rzStderr)
	}
}

func assertLocalStdioRename(t *testing.T, binPath string, env []string) {
	t.Helper()
	srcDir := t.TempDir()
	dstDir := t.TempDir()

	origData := []byte("original-before-rename")
	incomingData := []byte("renamed-incoming-content-v2")
	writeE2EFile(t, dstDir, "dup.bin", origData)
	fDup := writeE2EFile(t, srcDir, "dup.bin", incomingData)

	res := runStdioZModemPipePair(t, binPath, env,
		[]string{"sz", "--no-raw-tty", "-q", fDup},
		[]string{"rz", "--no-raw-tty", "--rename", "-d", dstDir},
	)
	if res.szErr != nil || res.rzErr != nil || res.szCode != 0 || res.rzCode != 0 {
		t.Fatalf("rename roundtrip failed: sz=(%d,%v,%q) rz=(%d,%v,%q)",
			res.szCode, res.szErr, res.szStderr, res.rzCode, res.rzErr, res.rzStderr)
	}
	assertFileSHA256(t, filepath.Join(dstDir, "dup.bin"), origData)
	assertFileSHA256(t, filepath.Join(dstDir, "dup (1).bin"), incomingData)
}

func assertLocalStdioOverwrite(t *testing.T, binPath string, env []string) {
	t.Helper()
	srcDir := t.TempDir()
	dstDir := t.TempDir()

	writeE2EFile(t, dstDir, "over.bin", []byte("stale-content"))
	wantData := buildZModemHazardPayload(40)
	fOver := writeE2EFile(t, srcDir, "over.bin", wantData)

	res := runStdioZModemPipePair(t, binPath, env,
		[]string{"sz", "--no-raw-tty", "-q", fOver},
		[]string{"rz", "--no-raw-tty", "--overwrite", "-d", dstDir},
	)
	if res.szErr != nil || res.rzErr != nil || res.szCode != 0 || res.rzCode != 0 {
		t.Fatalf("overwrite roundtrip failed: sz=(%d,%v,%q) rz=(%d,%v,%q)",
			res.szCode, res.szErr, res.szStderr, res.rzCode, res.rzErr, res.rzStderr)
	}
	assertFileSHA256(t, filepath.Join(dstDir, "over.bin"), wantData)
}

func assertLocalStdioResume(t *testing.T, binPath string, env []string) {
	t.Helper()
	srcDir := t.TempDir()
	dstDir := t.TempDir()

	fullData := buildZModemHazardPayload(160) // > 48 KiB
	prefixLen := 16 * 1024
	fResume := writeE2EFile(t, srcDir, "resume.bin", fullData)
	writeE2EFile(t, dstDir, "resume.bin", fullData[:prefixLen])

	res := runStdioZModemPipePair(t, binPath, env,
		[]string{"sz", "--no-raw-tty", "-q", fResume},
		[]string{"rz", "--no-raw-tty", "--resume", "-d", dstDir},
	)
	if res.szErr != nil || res.rzErr != nil || res.szCode != 0 || res.rzCode != 0 {
		t.Fatalf("resume roundtrip failed: sz=(%d,%v,%q) rz=(%d,%v,%q)",
			res.szCode, res.szErr, res.szStderr, res.rzCode, res.rzErr, res.rzStderr)
	}
	assertFileSHA256(t, filepath.Join(dstDir, "resume.bin"), fullData)

	// Corrupt prefix with same length must fail closed and leave existing file untouched.
	corruptDst := t.TempDir()
	corruptPrefix := append([]byte(nil), fullData[:prefixLen]...)
	corruptPrefix[0] ^= 0xff
	corruptPrefix[prefixLen-1] ^= 0xaa
	writeE2EFile(t, corruptDst, "resume.bin", corruptPrefix)

	resBad := runStdioZModemPipePair(t, binPath, env,
		[]string{"sz", "--no-raw-tty", "-q", fResume},
		[]string{"rz", "--no-raw-tty", "--resume", "-d", corruptDst},
	)
	if resBad.rzCode == 0 {
		t.Fatalf("corrupt prefix resume must fail closed, got rzCode=0 stderr=%q", resBad.rzStderr)
	}
	assertFileSHA256(t, filepath.Join(corruptDst, "resume.bin"), corruptPrefix)
}

func assertLocalStdioRejectJSON(t *testing.T, binPath string, env []string) {
	t.Helper()
	srcFile := writeE2EFile(t, t.TempDir(), "sample.bin", []byte("abc"))
	for _, args := range [][]string{
		{"rz", "--json"},
		{"sz", "--json", srcFile},
		{"zmodem", "rz", "--json"},
		{"zmodem", "sz", "--json", srcFile},
	} {
		stdout, stderr, code, err := runCompiledXops(binPath, env, nil, args...)
		if err != nil || code != 2 || stderr != "" {
			t.Fatalf("%v expected exit 2 & empty stderr: code=%d err=%v stdout=%q stderr=%q",
				args, code, err, stdout, stderr)
		}
		var envResp struct {
			OK        bool   `json:"ok"`
			ErrorCode string `json:"error_code"`
		}
		if uErr := jsonv2.Unmarshal([]byte(stdout), &envResp); uErr != nil || envResp.OK || envResp.ErrorCode != "usage_error" {
			t.Fatalf("%v invalid JSON usage error: err=%v stdout=%q", args, uErr, stdout)
		}
	}
}

func assertLocalStdioForgedHostileZFile(t *testing.T, binPath string, env []string) {
	t.Helper()
	outerDir := t.TempDir()
	dlDir := filepath.Join(outerDir, "sub1", "sub2", "downloads")
	if err := os.MkdirAll(dlDir, 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}

	var forged bytes.Buffer
	forged.Write(buildZModemZRQINITFrame())
	forged.Write(buildZModemZFilePacket("../../escape.txt", 12))

	_, stderr, code, err := runCompiledXops(binPath, env, bytes.NewReader(forged.Bytes()),
		"rz", "--no-raw-tty", "--overwrite", "-d", dlDir,
	)
	if err != nil || code == 0 {
		t.Fatalf("forged hostile ZFILE must fail closed: code=%d err=%v stderr=%q", code, err, stderr)
	}
	if !strings.Contains(stderr, "invalid remote filename") {
		t.Fatalf("expected invalid remote filename rejection in stderr, got %q", stderr)
	}
	assertDirEmpty(t, dlDir)
	assertFileNotExist(t, filepath.Join(outerDir, "sub1", "escape.txt"))
	assertFileNotExist(t, filepath.Join(outerDir, "escape.txt"))
}

func TestE2E_ZModemCLIHelpAndUsageBoundaries(t *testing.T) {
	defer goleak.VerifyNone(t)
	binPath := buildCompiledXops(t, "-X 'main.buildVersion=v2.5.0-zmodem-help'")

	emptyXopsHome := filepath.Join(t.TempDir(), "help-xops-home")
	env := mergeEnv(os.Environ(), map[string]string{
		"XOPS_HOME": emptyXopsHome,
		"XOPS_LANG": "en",
		"NO_COLOR":  "1",
	})

	helpCases := []struct {
		args        []string
		wantSubstrs []string
	}{
		{
			args:        []string{"zmodem", "--help"},
			wantSubstrs: []string{"zmodem", "send", "recv", "rz", "sz"},
		},
		{
			args:        []string{"zmodem", "send", "--help"},
			wantSubstrs: []string{"--remote-dir", "--remote-cmd", "--pty", "--escape-ctrl"},
		},
		{
			args:        []string{"zmodem", "recv", "--help"},
			wantSubstrs: []string{"--dir", "--remote-cmd", "--pty", "--resume", "--no-clobber"},
		},
		{
			args:        []string{"rz", "--help"},
			wantSubstrs: []string{"--dir", "--overwrite", "--no-clobber", "--rename", "--resume"},
		},
		{
			args:        []string{"sz", "--help"},
			wantSubstrs: []string{"--escape-ctrl", "--window", "--block-size"},
		},
		{
			args: []string{"ssh", "--help"},
			wantSubstrs: []string{
				"--zmodem",
				"--no-zmodem",
				"--zmodem-dir",
				"--zmodem-picker",
				"--zmodem-overwrite",
				"--zmodem-no-confirm",
			},
		},
	}
	for _, tc := range helpCases {
		stdout, stderr, code, err := runCompiledXops(binPath, env, nil, tc.args...)
		if err != nil || code != 0 || stderr != "" {
			t.Fatalf("%v help failed: code=%d err=%v stderr=%q", tc.args, code, err, stderr)
		}
		for _, want := range tc.wantSubstrs {
			if !strings.Contains(stdout, want) {
				t.Fatalf("%v help missing %q:\n%s", tc.args, want, stdout)
			}
		}
	}

	usageErrCases := [][]string{
		{"ssh", "--zmodem", "--no-zmodem", "127.0.0.1"},
		{"ssh", "--no-zmodem", "--zmodem", "127.0.0.1"},
		{"ssh", "--zmodem-picker", "bogus", "127.0.0.1"},
		{"ssh", "--zmodem-overwrite", "bogus", "127.0.0.1"},
		{"ssh", "--zmodem-dir", "", "127.0.0.1"},
		{"rz", "--overwrite", "--no-clobber"},
		{"zmodem", "send", "127.0.0.1"},
		{"zmodem", "recv", "127.0.0.1"},
	}
	for _, args := range usageErrCases {
		stdout, stderr, code, err := runCompiledXops(binPath, env, io.Reader(nil), args...)
		if err != nil || code != 2 || stdout != "" || stderr == "" {
			t.Fatalf("%v expected usage exit 2: code=%d err=%v stdout=%q stderr=%q",
				args, code, err, stdout, stderr)
		}
	}

	// Verify --zmodem + --no-zmodem conflict in --json mode returns usage_error.
	stdout, stderr, code, err := runCompiledXops(binPath, env, nil, "ssh", "--json", "--zmodem", "--no-zmodem", "127.0.0.1")
	if err != nil || code != 2 || stderr != "" {
		t.Fatalf("ssh --json conflict expected exit 2: code=%d err=%v stdout=%q stderr=%q", code, err, stdout, stderr)
	}
	var conflictResp struct {
		OK        bool   `json:"ok"`
		ErrorCode string `json:"error_code"`
	}
	if uErr := jsonv2.Unmarshal([]byte(stdout), &conflictResp); uErr != nil || conflictResp.OK || conflictResp.ErrorCode != "usage_error" {
		t.Fatalf("ssh --json conflict unexpected body: err=%v stdout=%q", uErr, stdout)
	}
	assertFileNotExist(t, emptyXopsHome)
}
