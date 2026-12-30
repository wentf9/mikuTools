//go:build unix && e2e

package main_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.uber.org/goleak"
	"golang.org/x/crypto/ssh"
)

const compatLargePayloadBytes = 5*1024*1024 + 131073 // >5 MiB, exceeds 4 MiB DefaultMaxOutputBytes

type compatNodeCfgSpec struct {
	nodeID            string
	keyPath           string
	globalIdentityKey bool
	shellExecAndTTY   bool
	ctlSock           string
	enableAutoMaster  bool
	vaultStore        string
	vaultDir          string
	vaultPassItem     string
	keyFingerprint    string
}

func TestE2E_OpenSSHCompat(t *testing.T) {
	defer goleak.VerifyNone(t)
	tools := requireRealOpenSSHTools(t)
	sb := startRealSSHDSandbox(t, tools)
	defer sb.Close()
	binPath := buildCompiledXops(t, "")

	t.Run("Rsync_LargeBinaryAndExecutionRawOverride", func(t *testing.T) { testSSHCompatRsync(t, sb, binPath) })
	t.Run("Git_AutoProbeAndCloneLargePack", func(t *testing.T) { testSSHCompatGit(t, sb, binPath) })
	t.Run("Wrapper_SFTP_SCP_AndLegacySCPO", func(t *testing.T) { testSSHCompatWrappers(t, sb, binPath) })
	t.Run("ControlMaster_XOpsMuxAndNativeOpenSSH", func(t *testing.T) { testSSHCompatControlMasterReuse(t, sb, binPath) })
	t.Run("Vault_TTYUnlock_AgentReuse_BatchModeAndBoundaries", func(t *testing.T) { testSSHCompatVaultAndBoundaries(t, sb, binPath) })
}

func testSSHCompatRsync(t *testing.T, sb *realSSHDSandbox, binPath string) {
	if sb.tools.rsyncBin == "" {
		t.Skip("本机缺少 rsync，跳过 rsync -e xops ssh-compat E2E")
	}
	iso := newShortIsolatedEnv(t)
	knownHosts := sb.writeKnownHostLine(t, iso)
	writeCompatNodeConfig(t, sb, iso, knownHosts, compatNodeCfgSpec{
		nodeID: "compat_bash", keyPath: sb.userKey, shellExecAndTTY: true,
	})

	// Negative control: `xops ssh` inherits bash -l execution profile while `xops ssh-compat` forces DialectRaw.
	if sb.tools.bashBin != "" {
		const probe = `if [ -n "${BASH_VERSION:-}" ] && shopt -q login_shell; then echo LOGIN_BASH; else echo RAW_OK; fi`
		outSSH, errSSH, codeSSH, err := runCompiledXops(binPath, iso.env, nil, "ssh", "-T", "compat_bash", probe)
		if err != nil || codeSSH != 0 || strings.TrimSpace(outSSH) != "LOGIN_BASH" {
			t.Fatalf("基线校验失败: xops ssh 应启用 bash -l: code=%d err=%v out=%q stderr=%q", codeSSH, err, outSSH, errSSH)
		}
		outCompat, errCompat, codeCompat, err := runCompiledXops(binPath, iso.env, nil, "ssh-compat", "compat_bash", probe)
		if err != nil || codeCompat != 0 || strings.TrimSpace(outCompat) != "RAW_OK" {
			t.Fatalf("xops ssh-compat 必须以 DialectRaw 绕过 bash -l: code=%d err=%v out=%q stderr=%q", codeCompat, err, outCompat, errCompat)
		}
	}

	// StopAtFirstPositional must leave remote flags like --json untouched.
	outArg, errArg, codeArg, err := runCompiledXops(binPath, iso.env, nil, "ssh-compat", "compat_bash", "printf", "%s", "--json")
	if err != nil || codeArg != 0 || outArg != "--json" || errArg != "" {
		t.Fatalf("远端 --json 透传失败: code=%d err=%v out=%q stderr=%q", codeArg, err, outArg, errArg)
	}

	workDir := t.TempDir()
	srcDir, remoteDir, dstDir := filepath.Join(workDir, "src"), filepath.Join(workDir, "remote"), filepath.Join(workDir, "dst")
	mustMkdirAll(t, filepath.Join(srcDir, "nested"), remoteDir, dstDir)
	largeHash := writeDeterministicIncompressibleFile(t, filepath.Join(srcDir, "payload.bin"), compatLargePayloadBytes, 0x51)
	nestedHash := writeAllBytesPatternFile(t, filepath.Join(srcDir, "nested", "allbytes.bin"), 4096)

	rshCmd := compatRsyncSSHCommand(binPath)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	if _, stderr, code, err := runCmdWithEnv(ctx, iso.env, nil, sb.tools.rsyncBin,
		"-avz", "-e", rshCmd, srcDir+"/", "compat_bash:"+filepath.ToSlash(remoteDir)+"/",
	); err != nil || code != 0 {
		t.Fatalf("rsync 上传失败: code=%d err=%v stderr=%q", code, err, stderr)
	}
	assertCompatFileSHA256(t, filepath.Join(remoteDir, "payload.bin"), largeHash, compatLargePayloadBytes)
	assertCompatFileSHA256(t, filepath.Join(remoteDir, "nested", "allbytes.bin"), nestedHash, 4096)

	if _, stderr, code, err := runCmdWithEnv(ctx, iso.env, nil, sb.tools.rsyncBin,
		"-avz", "-e", rshCmd, "compat_bash:"+filepath.ToSlash(remoteDir)+"/", dstDir+"/",
	); err != nil || code != 0 {
		t.Fatalf("rsync 下载失败: code=%d err=%v stderr=%q", code, err, stderr)
	}
	assertCompatFileSHA256(t, filepath.Join(dstDir, "payload.bin"), largeHash, compatLargePayloadBytes)
	assertCompatFileSHA256(t, filepath.Join(dstDir, "nested", "allbytes.bin"), nestedHash, 4096)
}

func testSSHCompatGit(t *testing.T, sb *realSSHDSandbox, binPath string) {
	if sb.tools.gitBin == "" {
		t.Skip("本机缺少 git，跳过 GIT_SSH_COMMAND=xops ssh-compat E2E")
	}
	iso := newShortIsolatedEnv(t)
	knownHosts := sb.writeKnownHostLine(t, iso)
	writeCompatNodeConfig(t, sb, iso, knownHosts, compatNodeCfgSpec{
		nodeID: "git_alias", keyPath: sb.userKey, globalIdentityKey: true,
	})

	workDir := t.TempDir()
	bareRepo, wantHead, wantBlobHash := seedCompatBareGitRepo(t, sb.tools.gitBin, iso.env, workDir)

	// Offline -G probe must succeed with AllowDNSResolve=false on unresolvable hostnames.
	gOut, gErr, gCode, err := runCompiledXopsNoTTY(context.Background(), binPath, iso.env, nil,
		"ssh-compat", "-G", "-o", "SendEnv=GIT_PROTOCOL", "-p", "2222", "alice@unresolvable.xops.invalid",
	)
	if err != nil || gCode != 0 || gErr != "" {
		t.Fatalf("ssh-compat -G 离线探测失败: code=%d err=%v out=%q stderr=%q", gCode, err, gOut, gErr)
	}
	gMap := parseSSHConfigDump(gOut)
	if gMap["hostname"] != "unresolvable.xops.invalid" || gMap["port"] != "2222" || gMap["user"] != "alice" ||
		gMap["requesttty"] != "no" || gMap["controlmaster"] != "no" || gMap["forwardagent"] != "no" {
		t.Fatalf("ssh-compat -G 关键字段失配: %+v", gMap)
	}

	gitEnv := mergeEnv(iso.env, map[string]string{
		"GIT_SSH_COMMAND":     fmt.Sprintf("%s ssh-compat", shellSingleQuote(binPath)),
		"GIT_CONFIG_NOSYSTEM": "1",
		"GIT_CONFIG_GLOBAL":   "/dev/null",
		"GIT_TRACE":           "1",
		"GIT_TRACE_PACKET":    "1",
		"GIT_TERMINAL_PROMPT": "0",
	})

	directURL := fmt.Sprintf("ssh://%s@127.0.0.1:%s%s", sb.tools.username, sb.port, filepath.ToSlash(bareRepo))
	assertGitLsRemoteAndClone(t, sb.tools.gitBin, gitEnv, directURL, filepath.Join(workDir, "clone-direct"), wantHead, wantBlobHash, sb.port)

	aliasURL := fmt.Sprintf("ssh://git_alias%s", filepath.ToSlash(bareRepo))
	assertGitLsRemoteAndClone(t, sb.tools.gitBin, gitEnv, aliasURL, filepath.Join(workDir, "clone-alias"), wantHead, wantBlobHash, "")
}

func assertGitLsRemoteAndClone(
	t *testing.T,
	gitBin string,
	gitEnv []string,
	repoURL, cloneDir, wantHead, wantBlobHash, wantPortFlag string,
) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	lsOut, lsErr, lsCode, err := runCmdWithEnv(ctx, gitEnv, nil, gitBin, "ls-remote", repoURL)
	if err != nil || lsCode != 0 {
		t.Fatalf("git ls-remote %s 失败: code=%d err=%v out=%q stderr=%q", repoURL, lsCode, err, lsOut, lsErr)
	}
	if !strings.Contains(lsOut, wantHead+"\trefs/heads/main") {
		t.Fatalf("git ls-remote %s 缺少 main 提交 %s: out=%q", repoURL, wantHead, lsOut)
	}
	if !strings.Contains(lsErr, "-G") || !strings.Contains(lsErr, "SendEnv=GIT_PROTOCOL") || !strings.Contains(lsErr, "version 2") {
		t.Fatalf("GIT_TRACE 期望观察到 -G 探测、SendEnv=GIT_PROTOCOL 及 protocol version 2: stderr=%q", lsErr)
	}
	if wantPortFlag != "" && (!strings.Contains(lsErr, "-p") || !strings.Contains(lsErr, wantPortFlag)) {
		t.Fatalf("GIT_TRACE 期望观察到 -p %s (未退化为 simple 变体): stderr=%q", wantPortFlag, lsErr)
	}

	if cloneOut, cloneErr, cloneCode, err := runCmdWithEnv(ctx, gitEnv, nil, gitBin, "clone", repoURL, cloneDir); err != nil || cloneCode != 0 {
		t.Fatalf("git clone %s 失败: code=%d err=%v out=%q stderr=%q", repoURL, cloneCode, err, cloneOut, cloneErr)
	}
	revOut, revErr, revCode, err := runCmdWithEnv(ctx, gitEnv, nil, gitBin, "-C", cloneDir, "rev-parse", "HEAD")
	if err != nil || revCode != 0 || strings.TrimSpace(revOut) != wantHead {
		t.Fatalf("git clone %s HEAD 失配: code=%d err=%v got=%q want=%q stderr=%q",
			repoURL, revCode, err, strings.TrimSpace(revOut), wantHead, revErr)
	}
	assertCompatFileSHA256(t, filepath.Join(cloneDir, "blob.bin"), wantBlobHash, compatLargePayloadBytes)
}

func testSSHCompatWrappers(t *testing.T, sb *realSSHDSandbox, binPath string) {
	if sb.tools.sftpBin == "" || sb.tools.scpBin == "" {
		t.Skipf("本机缺少 sftp/scp 工具 (sftp=%q scp=%q)，跳过 2 行 wrapper E2E", sb.tools.sftpBin, sb.tools.scpBin)
	}
	iso := newShortIsolatedEnv(t)
	knownHosts := sb.writeKnownHostLine(t, iso)
	writeCompatNodeConfig(t, sb, iso, knownHosts, compatNodeCfgSpec{
		nodeID: "compat_wrap", keyPath: sb.userKey, shellExecAndTTY: true,
	})

	workDir := t.TempDir()
	wrapper := writeCompatSSHWrapper(t, workDir, binPath)
	localSrc := filepath.Join(workDir, "large-src.bin")
	wantHash := writeDeterministicIncompressibleFile(t, localSrc, compatLargePayloadBytes, 0x73)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// 1. sftp -S <wrapper> -b <batchfile> (no trailing `bye` -> stdin EOF half-close).
	remoteSFTP, localSFTPBack := filepath.Join(workDir, "remote-sftp.bin"), filepath.Join(workDir, "back-sftp.bin")
	runCompatSFTPBatch(t, ctx, iso.env, false, sb.tools.sftpBin, wrapper, workDir, "compat_wrap",
		fmt.Sprintf("put %s %s\nget %s %s\n", filepath.ToSlash(localSrc), filepath.ToSlash(remoteSFTP), filepath.ToSlash(remoteSFTP), filepath.ToSlash(localSFTPBack)))
	assertCompatFileSHA256(t, remoteSFTP, wantHash, compatLargePayloadBytes)
	assertCompatFileSHA256(t, localSFTPBack, wantHash, compatLargePayloadBytes)

	// 2. scp -S <wrapper> (OpenSSH 9+ SFTP mode) & 3. scp -O -S <wrapper> (legacy exec mode against bash -l node).
	assertSCPRoundTrip(t, ctx, iso.env, sb.tools.scpBin, wrapper, false, "compat_wrap", localSrc,
		filepath.Join(workDir, "remote-scp-sftp.bin"), filepath.Join(workDir, "back-scp-sftp.bin"), wantHash)
	assertSCPRoundTrip(t, ctx, iso.env, sb.tools.scpBin, wrapper, true, "compat_wrap", localSrc,
		filepath.Join(workDir, "remote-scp-legacy.bin"), filepath.Join(workDir, "back-scp-legacy.bin"), wantHash)
}

func assertSCPRoundTrip(
	t *testing.T,
	ctx context.Context,
	env []string,
	scpBin, wrapper string,
	legacyMode bool,
	node, localSrc, remoteDst, localBack, wantHash string,
) {
	t.Helper()
	label, base := "scp -S", []string{"-S", wrapper}
	if legacyMode {
		label, base = "scp -O -S", []string{"-O", "-S", wrapper}
	}
	upArgs := append(append([]string(nil), base...), localSrc, node+":"+filepath.ToSlash(remoteDst))
	if out, errOut, code, err := runCmdWithEnv(ctx, env, nil, scpBin, upArgs...); err != nil || code != 0 {
		t.Fatalf("%s 上传失败: code=%d err=%v out=%q stderr=%q", label, code, err, out, errOut)
	}
	assertCompatFileSHA256(t, remoteDst, wantHash, compatLargePayloadBytes)

	downArgs := append(append([]string(nil), base...), node+":"+filepath.ToSlash(remoteDst), localBack)
	if out, errOut, code, err := runCmdWithEnv(ctx, env, nil, scpBin, downArgs...); err != nil || code != 0 {
		t.Fatalf("%s 下载失败: code=%d err=%v out=%q stderr=%q", label, code, err, out, errOut)
	}
	assertCompatFileSHA256(t, localBack, wantHash, compatLargePayloadBytes)
}

func testSSHCompatControlMasterReuse(t *testing.T, sb *realSSHDSandbox, binPath string) {
	t.Run("XOpsMuxStream_NoAutoSpawnAndPassiveReuse", func(t *testing.T) { assertCompatXOpsMuxReuse(t, sb, binPath) })
	t.Run("NativeOpenSSHMaster_PassiveReuse", func(t *testing.T) { assertCompatNativeMuxReuse(t, sb, binPath) })
}

func assertCompatXOpsMuxReuse(t *testing.T, sb *realSSHDSandbox, binPath string) {
	if sb.tools.rsyncBin == "" || sb.tools.sftpBin == "" {
		t.Skip("本机缺少 rsync/sftp，跳过 XOps ControlMaster 复用 E2E")
	}
	iso := newShortIsolatedEnv(t)
	knownHosts := sb.writeKnownHostLine(t, iso)
	ctlSock := shortE2EMuxSocketPath(t, "cm-xops.sock")
	writeCompatNodeConfig(t, sb, iso, knownHosts, compatNodeCfgSpec{
		nodeID: "mux_node", keyPath: sb.userKey, ctlSock: ctlSock, enableAutoMaster: true,
	})

	// Before master exists, ssh-compat locks ControlMaster=no and must NEVER auto-spawn ctlSock.
	if out, errOut, code, err := runCompiledXops(binPath, iso.env, nil, "ssh-compat", "mux_node", "echo", "pre-master-ok"); err != nil || code != 0 || strings.TrimSpace(out) != "pre-master-ok" {
		t.Fatalf("无 Master 时直连 ssh-compat 失败: code=%d err=%v out=%q stderr=%q", code, err, out, errOut)
	}
	if _, statErr := os.Stat(ctlSock); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("ssh-compat 严禁自动拉起 ControlMaster，但发现套接字 %s (err=%v)", ctlSock, statErr)
	}

	if out, errOut, code, err := runCompiledXops(binPath, iso.env, nil, "mux", "start", "-f", "-S", ctlSock, "mux_node"); err != nil || code != 0 {
		t.Fatalf("xops mux start -f 失败: code=%d err=%v out=%q stderr=%q", code, err, out, errOut)
	}
	exited := false
	t.Cleanup(func() {
		if !exited {
			_, _, _, _ = runCompiledXops(binPath, iso.env, nil, "mux", "exit", "-S", ctlSock, "mux_node")
		}
	})
	waitForUnixSocket(t, ctlSock, 10*time.Second)
	ensureNoHandshakeSocketsLeft(t, iso)

	beforeAccepted := strings.Count(sb.readLogs(), "Accepted publickey")
	assertCompatMuxLargeTransfers(t, sb, binPath, iso.env, "mux_node")
	if afterAccepted := strings.Count(sb.readLogs(), "Accepted publickey"); afterAccepted != beforeAccepted {
		t.Fatalf("XOps ControlMaster 复用期间不应新增 sshd 认证连接: before=%d after=%d", beforeAccepted, afterAccepted)
	}

	if out, errOut, code, err := runCompiledXops(binPath, iso.env, nil, "mux", "check", "-S", ctlSock, "mux_node"); err != nil || code != 0 {
		t.Fatalf("复用后 xops mux check 失败: code=%d err=%v out=%q stderr=%q", code, err, out, errOut)
	}
	if out, errOut, code, err := runCompiledXops(binPath, iso.env, nil, "mux", "exit", "-S", ctlSock, "mux_node"); err != nil || code != 0 {
		t.Fatalf("xops mux exit 失败: code=%d err=%v out=%q stderr=%q", code, err, out, errOut)
	}
	waitForPathRemoved(t, ctlSock, 10*time.Second)
	exited = true
	ensureNoHandshakeSocketsLeft(t, iso)
}

func assertCompatNativeMuxReuse(t *testing.T, sb *realSSHDSandbox, binPath string) {
	if sb.tools.rsyncBin == "" || sb.tools.sftpBin == "" {
		t.Skip("本机缺少 rsync/sftp，跳过原生 OpenSSH ControlMaster 复用 E2E")
	}
	iso := newShortIsolatedEnv(t)
	knownHosts := sb.writeKnownHostLine(t, iso)
	nativeSock := shortE2EMuxSocketPath(t, "cm-nat.sock")

	masterCmd := exec.Command(sb.tools.sshBin,
		"-M", "-N", "-S", nativeSock, "-p", sb.port, "-l", sb.tools.username, "-i", sb.userKey,
		"-o", "IdentitiesOnly=yes", "-o", "StrictHostKeyChecking=yes", "-o", "UserKnownHostsFile="+knownHosts,
		"127.0.0.1",
	)
	masterCmd.Env = iso.env
	masterLogs := &lockedBytesBuffer{}
	masterCmd.Stdout, masterCmd.Stderr = masterLogs, masterLogs
	if err := masterCmd.Start(); err != nil {
		t.Fatalf("启动原生 OpenSSH ControlMaster 失败: %v", err)
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("native masterLogs:\n%s", masterLogs.String())
		}
		stopProcessCleanly(masterCmd)
	})
	waitForUnixSocket(t, nativeSock, 10*time.Second)

	// Unauthorized local key ensures any fallback direct dial would be rejected by sshd.
	unauthKey := filepath.Join(t.TempDir(), "id_unauth_ed25519")
	runToolChecked(t, sb.tools.keygenBin, "-q", "-t", "ed25519", "-N", "", "-f", unauthKey)
	writeCompatNodeConfig(t, sb, iso, knownHosts, compatNodeCfgSpec{
		nodeID: "native_mux", keyPath: unauthKey, ctlSock: nativeSock,
	})

	beforeAccepted := strings.Count(sb.readLogs(), "Accepted publickey")
	assertCompatMuxLargeTransfers(t, sb, binPath, iso.env, "native_mux")

	// Also verify explicit CLI -S passive reuse with unauthorized key.
	if out, errOut, code, err := runCompiledXops(binPath, iso.env, nil,
		"ssh-compat", "-S", nativeSock, "-p", sb.port, "-l", sb.tools.username, "-i", unauthKey,
		"-o", "IdentitiesOnly=yes", "-o", "StrictHostKeyChecking=yes", "-o", "UserKnownHostsFile="+knownHosts,
		"127.0.0.1", "echo", "cli-s-native-ok",
	); err != nil || code != 0 || strings.TrimSpace(out) != "cli-s-native-ok" {
		t.Fatalf("CLI -S 被动复用原生 OpenSSH Master 失败: code=%d err=%v out=%q stderr=%q", code, err, out, errOut)
	}
	if afterAccepted := strings.Count(sb.readLogs(), "Accepted publickey"); afterAccepted != beforeAccepted {
		t.Fatalf("原生 OpenSSH ControlMaster 复用期间不应新增 sshd 认证连接: before=%d after=%d", beforeAccepted, afterAccepted)
	}
}

func assertCompatMuxLargeTransfers(t *testing.T, sb *realSSHDSandbox, binPath string, env []string, node string) {
	t.Helper()
	workDir := t.TempDir()
	wrapper := writeCompatSSHWrapper(t, workDir, binPath)
	srcDir, remoteDir, dstDir := filepath.Join(workDir, "src"), filepath.Join(workDir, "remote"), filepath.Join(workDir, "dst")
	mustMkdirAll(t, srcDir, remoteDir, dstDir)
	srcFile := filepath.Join(srcDir, "mux-large.bin")
	wantHash := writeDeterministicIncompressibleFile(t, srcFile, compatLargePayloadBytes, 0x99)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	rshCmd := compatRsyncSSHCommand(binPath)
	if _, errOut, code, err := runCmdWithEnv(ctx, env, nil, sb.tools.rsyncBin,
		"-avz", "-e", rshCmd, srcDir+"/", node+":"+filepath.ToSlash(remoteDir)+"/",
	); err != nil || code != 0 {
		t.Fatalf("mux rsync 上传(%s)失败: code=%d err=%v stderr=%q", node, code, err, errOut)
	}
	if _, errOut, code, err := runCmdWithEnv(ctx, env, nil, sb.tools.rsyncBin,
		"-avz", "-e", rshCmd, node+":"+filepath.ToSlash(remoteDir)+"/", dstDir+"/",
	); err != nil || code != 0 {
		t.Fatalf("mux rsync 下载(%s)失败: code=%d err=%v stderr=%q", node, code, err, errOut)
	}
	assertCompatFileSHA256(t, filepath.Join(dstDir, "mux-large.bin"), wantHash, compatLargePayloadBytes)

	remoteSFTP, backSFTP := filepath.Join(workDir, "mux-sftp-remote.bin"), filepath.Join(workDir, "mux-sftp-back.bin")
	runCompatSFTPBatch(t, ctx, env, false, sb.tools.sftpBin, wrapper, workDir, node,
		fmt.Sprintf("put %s %s\nget %s %s\n", filepath.ToSlash(srcFile), filepath.ToSlash(remoteSFTP), filepath.ToSlash(remoteSFTP), filepath.ToSlash(backSFTP)))
	assertCompatFileSHA256(t, backSFTP, wantHash, compatLargePayloadBytes)
}

func testSSHCompatVaultAndBoundaries(t *testing.T, sb *realSSHDSandbox, binPath string) {
	t.Run("OfflineVault_TTYUnlock_AgentNoTTYReuse_BatchMode", func(t *testing.T) { assertCompatVaultLifecycle(t, sb, binPath) })
	t.Run("MissingConfig_FailClosed255", func(t *testing.T) { assertCompatMissingConfig(t, sb, binPath) })
	t.Run("FlagsOptions_RejectAndAllowedConfigFile", func(t *testing.T) { assertCompatFlagAndOptionBoundaries(t, sb, binPath) })
	t.Run("ExitCodes_RemotePropagationAndTransport255", func(t *testing.T) { assertCompatExitCodeBoundaries(t, sb, binPath) })
}

func assertCompatVaultLifecycle(t *testing.T, sb *realSSHDSandbox, binPath string) {
	if sb.tools.python3Bin == "" || sb.tools.rsyncBin == "" || sb.tools.sftpBin == "" {
		t.Skip("本机缺少 python3/rsync/sftp，跳过离线 Vault TTY 解锁与 vault-agent 复用 E2E")
	}
	const (
		masterPass   = "CompatVault!Master#2026"
		unlockPrompt = "Enter master passphrase for vault offline:"
		payloadSize  = 256*1024 + 777
	)
	iso := newShortIsolatedEnv(t)
	env := mergeEnv(iso.env, map[string]string{"NO_COLOR": "1"})
	knownHosts := sb.writeKnownHostLine(t, iso)
	runDirPath := filepath.Join(filepath.FromSlash(iso.xopsHome.String()), "run")
	vaSockPath := filepath.Join(runDirPath, "va.sock")

	seedPassphraseOfflineVault(t, iso, "vault", "offline", masterPass, "enc_key_pass", sb.encPass)
	encPub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(mustReadTrimmedFile(t, sb.encKey+".pub")))
	if err != nil {
		t.Fatalf("解析加密私钥公钥失败: %v", err)
	}
	writeCompatNodeConfig(t, sb, iso, knownHosts, compatNodeCfgSpec{
		nodeID: "vault_node", keyPath: sb.encKey, vaultStore: "offline", vaultDir: "vault",
		vaultPassItem: "enc_key_pass", keyFingerprint: ssh.FingerprintSHA256(encPub),
	})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_, _, _, _ = runCompiledXopsNoTTY(ctx, binPath, env, nil, "creds", "lock", "--store", "offline")
		assertCompatVaultCleanupClean(t, binPath, runDirPath, vaSockPath)
	})

	workDir := t.TempDir()
	wrapper := writeCompatSSHWrapper(t, workDir, binPath)
	srcDir, remoteDir, dstDir := filepath.Join(workDir, "src"), filepath.Join(workDir, "remote"), filepath.Join(workDir, "dst")
	mustMkdirAll(t, srcDir, remoteDir, dstDir)
	wantHash := writeDeterministicIncompressibleFile(t, filepath.Join(srcDir, "vault-payload.bin"), payloadSize, 0x3A)

	// 1. Locked vault unlocked via controlling /dev/tty while rsync runs over binary stdio pipes.
	rshCmd := compatRsyncSSHCommand(binPath)
	ptyOut, ptyCode := runScriptedPTY(t, sb.tools.python3Bin, env, [][2]string{{unlockPrompt, masterPass + "\n"}},
		[]string{sb.tools.rsyncBin, "-avz", "-e", rshCmd, srcDir + "/", "vault_node:" + filepath.ToSlash(remoteDir) + "/"})
	if ptyCode != 0 || !strings.Contains(ptyOut, unlockPrompt) {
		t.Fatalf("锁定离线 Vault 经 /dev/tty 解锁驱动 rsync 失败: code=%d output=%q", ptyCode, ptyOut)
	}
	assertCompatFileSHA256(t, filepath.Join(remoteDir, "vault-payload.bin"), wantHash, payloadSize)
	waitAutoUnlockPath(t, vaSockPath, true, 5*time.Second)

	// 2. Cached vault-agent auto-unlock with NO TTY (Setsid: true) for both rsync and sftp -S.
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	if _, rsErr, rsCode, err := runCmdWithEnvNoTTY(ctx, env, nil, sb.tools.rsyncBin,
		"-avz", "-e", rshCmd, "vault_node:"+filepath.ToSlash(remoteDir)+"/", dstDir+"/",
	); err != nil || rsCode != 0 || strings.Contains(rsErr, "passphrase") {
		t.Fatalf("无 TTY 复用 vault-agent rsync 失败: code=%d err=%v stderr=%q", rsCode, err, rsErr)
	}
	assertCompatFileSHA256(t, filepath.Join(dstDir, "vault-payload.bin"), wantHash, payloadSize)

	sftpBack := filepath.Join(workDir, "sftp-vault-back.bin")
	runCompatSFTPBatch(t, ctx, env, true, sb.tools.sftpBin, wrapper, workDir, "vault_node",
		fmt.Sprintf("get %s %s\n", filepath.ToSlash(filepath.Join(remoteDir, "vault-payload.bin")), filepath.ToSlash(sftpBack)))
	assertCompatFileSHA256(t, sftpBack, wantHash, payloadSize)

	// 3. Lock vault -> -o BatchMode=yes fails closed with exit 255 & zero stdout (no-TTY and PTY).
	if lOut, lErr, lCode, err := runCompiledXopsNoTTY(ctx, binPath, env, nil, "creds", "lock", "--store", "offline"); err != nil || lCode != 0 {
		t.Fatalf("creds lock 失败: code=%d err=%v out=%q stderr=%q", lCode, err, lOut, lErr)
	}
	waitAutoUnlockPath(t, vaSockPath, false, 5*time.Second)

	if bOut, bErr, bCode, err := runCompiledXopsNoTTY(ctx, binPath, env, nil,
		"ssh-compat", "-o", "BatchMode=yes", "vault_node", "echo", "nope",
	); err != nil || bCode != 255 || bOut != "" || bErr == "" {
		t.Fatalf("锁定库 BatchMode=yes (no-TTY) 必须退出 255 且零 stdout: code=%d err=%v out=%q stderr=%q", bCode, err, bOut, bErr)
	}
	if bPTYOut, bPTYCode := runScriptedPTY(t, sb.tools.python3Bin, env, nil,
		[]string{binPath, "ssh-compat", "-o", "BatchMode=yes", "vault_node", "echo", "nope"},
	); bPTYCode != 255 || strings.Contains(bPTYOut, "Enter master passphrase") {
		t.Fatalf("锁定库 BatchMode=yes (PTY) 必须静默失败退出 255: code=%d out=%q", bPTYCode, bPTYOut)
	}
}

func assertCompatMissingConfig(t *testing.T, sb *realSSHDSandbox, binPath string) {
	iso := newBlankShortIsolatedEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	for _, args := range [][]string{
		{"ssh-compat", "-p", sb.port, "-l", sb.tools.username, "127.0.0.1", "echo", "nope"},
		{"ssh-compat", "-G", "127.0.0.1"},
	} {
		if out, errOut, code, err := runCompiledXopsNoTTY(ctx, binPath, iso.env, nil, args...); err != nil || code != 255 || out != "" || errOut == "" {
			t.Fatalf("缺失 config.yaml 执行 %v 必须退出 255 且零 stdout: code=%d err=%v out=%q stderr=%q", args, code, err, out, errOut)
		}
	}
}

func assertCompatFlagAndOptionBoundaries(t *testing.T, sb *realSSHDSandbox, binPath string) {
	iso := newShortIsolatedEnv(t)
	knownHosts := sb.writeKnownHostLine(t, iso)
	writeCompatNodeConfig(t, sb, iso, knownHosts, compatNodeCfgSpec{nodeID: "compat_node", keyPath: sb.userKey, shellExecAndTTY: true})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	for _, args := range [][]string{
		{"ssh-compat", "-F", "/etc/ssh/ssh_config", "compat_node", "echo", "hi"},
		{"ssh-compat", "-A", "compat_node", "echo", "hi"},
		{"ssh-compat", "-o", "ProxyCommand=echo", "compat_node", "echo", "hi"},
		{"ssh-compat", "--json", "compat_node", "echo", "hi"},
		{"--json", "ssh-compat", "compat_node", "echo", "hi"},
		{"ssh-compat", "-o", "UnknownCompatOpt=yes", "compat_node", "echo", "hi"},
		{"ssh-compat", "-t", "compat_node", "echo", "hi"},
		{"ssh-compat", "compat_node"},
	} {
		if out, errOut, code, err := runCompiledXopsNoTTY(ctx, binPath, iso.env, nil, args...); err != nil || code != 255 || out != "" || errOut == "" {
			t.Fatalf("非法参数 %v 必须退出 255 且零 stdout: code=%d err=%v out=%q stderr=%q", args, code, err, out, errOut)
		}
	}
	for _, fVal := range []string{"/dev/null", "none", "NONE"} {
		if out, errOut, code, err := runCompiledXopsNoTTY(ctx, binPath, iso.env, nil,
			"ssh-compat", "-F", fVal, "compat_node", "printf", "%s", "ok-"+fVal,
		); err != nil || code != 0 || out != "ok-"+fVal || errOut != "" {
			t.Fatalf("-F %s 应作为无害 no-op 成功: code=%d err=%v out=%q stderr=%q", fVal, code, err, out, errOut)
		}
	}
}

func assertCompatExitCodeBoundaries(t *testing.T, sb *realSSHDSandbox, binPath string) {
	iso := newShortIsolatedEnv(t)
	knownHosts := sb.writeKnownHostLine(t, iso)
	writeCompatNodeConfig(t, sb, iso, knownHosts, compatNodeCfgSpec{nodeID: "compat_node", keyPath: sb.userKey})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	if out, errOut, code, err := runCompiledXopsNoTTY(ctx, binPath, iso.env, nil, "ssh-compat", "compat_node", "exit 42"); err != nil || code != 42 || out != "" {
		t.Fatalf("远端 exit 42 必须原样透传 42: code=%d err=%v out=%q stderr=%q", code, err, out, errOut)
	}
	if out, errOut, code, err := runCompiledXopsNoTTY(ctx, binPath, iso.env, nil, "ssh-compat", "compat_node", "printf 'partial-ok\\n'; exit 7"); err != nil || code != 7 || out != "partial-ok\n" {
		t.Fatalf("远端 exit 7 输出与退出码失配: code=%d err=%v out=%q stderr=%q", code, err, out, errOut)
	}
	if out, errOut, code, err := runCompiledXopsNoTTY(ctx, binPath, iso.env, nil,
		"ssh-compat", "-v", "compat_node", "printf 'clean-stdout'",
	); err != nil || code != 0 || out != "clean-stdout" || !strings.Contains(errOut, "debug1:") {
		t.Fatalf("-v 诊断不得污染 stdout: code=%d err=%v out=%q stderr=%q", code, err, out, errOut)
	}
	if out, errOut, code, err := runCompiledXopsNoTTY(ctx, binPath, iso.env, nil,
		"ssh-compat", "-o", "PubkeyAuthentication=no", "-o", "PasswordAuthentication=no", "-o", "BatchMode=yes",
		"-p", sb.port, "-l", sb.tools.username, "127.0.0.1", "echo", "nope",
	); err != nil || code != 255 || out != "" || errOut == "" {
		t.Fatalf("认证失败必须返回 255 且零 stdout: code=%d err=%v out=%q stderr=%q", code, err, out, errOut)
	}
	_, closedPort, splitErr := net.SplitHostPort(reserveFreeLoopbackAddr(t))
	if splitErr != nil {
		t.Fatalf("SplitHostPort: %v", splitErr)
	}
	if out, errOut, code, err := runCompiledXopsNoTTY(ctx, binPath, iso.env, nil,
		"ssh-compat", "-o", "BatchMode=yes", "-o", "ConnectTimeout=3", "-p", closedPort, "-l", sb.tools.username, "127.0.0.1", "echo", "nope",
	); err != nil || code != 255 || out != "" || errOut == "" {
		t.Fatalf("拨号失败必须返回 255 且零 stdout: code=%d err=%v out=%q stderr=%q", code, err, out, errOut)
	}
}

func writeCompatNodeConfig(t *testing.T, sb *realSSHDSandbox, iso isolatedTestEnv, knownHosts string, spec compatNodeCfgSpec) {
	t.Helper()
	var b strings.Builder
	b.WriteString("version: 2\n")
	if spec.vaultStore != "" {
		fmt.Fprintf(&b, "vault:\n  default_store: %s\n  stores:\n    %s:\n      kind: offline_aead\n"+
			"      path: %s\n      unlock: passphrase\n      unlock_idle_ttl: 5m\n"+
			"      prompt_timeout: 15s\n      unlock_timeout: 15s\n",
			spec.vaultStore, spec.vaultStore, spec.vaultDir)
	}
	fmt.Fprintf(&b, "policy:\n  cli_default: direct_operator\noptions:\n"+
		"  strict_host_key_checking: \"yes\"\n  user_known_hosts_files:\n    state: set\n"+
		"    items:\n      - %q\n  identities_only: true\n",
		filepath.ToSlash(knownHosts))
	if spec.globalIdentityKey {
		fmt.Fprintf(&b, "  identity_files:\n    state: set\n    items:\n      - %q\n", filepath.ToSlash(spec.keyPath))
	}
	b.WriteString("inventory:\n")
	if spec.vaultStore != "" {
		fmt.Fprintf(&b, "  known_stores:\n    - %s\n", spec.vaultStore)
	}
	fmt.Fprintf(&b, "  hosts:\n    h_loop:\n      address: 127.0.0.1\n      port: %s\n"+
		"  identities:\n    id_compat:\n      user: %s\n      auth:\n        kind: private_key\n"+
		"        key_paths:\n          - %q\n",
		sb.port, sb.tools.username, filepath.ToSlash(spec.keyPath))
	if spec.vaultStore != "" {
		fmt.Fprintf(&b, "        passphrase_ref:\n          store: %s\n          item: %s\n        key_fingerprint: %q\n",
			spec.vaultStore, spec.vaultPassItem, spec.keyFingerprint)
	}
	fmt.Fprintf(&b, "  nodes:\n    %s:\n      host: h_loop\n      identity: id_compat\n", spec.nodeID)
	if spec.shellExecAndTTY {
		b.WriteString("      execution:\n        launch_dialect: posix\n        interpreter: bash\n        login: login\n      options:\n        request_tty: force\n")
	}
	if spec.ctlSock != "" {
		fmt.Fprintf(&b, "      options:\n        control:\n          path: %q\n", spec.ctlSock)
		if spec.enableAutoMaster {
			b.WriteString("          master: auto\n          persist: 30s\n")
		}
	}
	writeXopsConfigYAML(t, iso, b.String())
}

func runCompatSFTPBatch(t *testing.T, ctx context.Context, env []string, noTTY bool, sftpBin, wrapper, workDir, node, batchBody string) {
	t.Helper()
	batchFile := filepath.Join(workDir, node+".batch")
	if err := os.WriteFile(batchFile, []byte(batchBody), 0o600); err != nil {
		t.Fatalf("写入 sftp batch %s 失败: %v", batchFile, err)
	}
	runFn := runCmdWithEnv
	if noTTY {
		runFn = runCmdWithEnvNoTTY
	}
	out, errOut, code, err := runFn(ctx, env, nil, sftpBin, "-S", wrapper, "-b", batchFile, node)
	if err != nil || code != 0 || (noTTY && strings.Contains(errOut, "passphrase")) {
		t.Fatalf("sftp -S wrapper -b (%s) 失败: code=%d err=%v out=%q stderr=%q", node, code, err, out, errOut)
	}
}

func seedCompatBareGitRepo(t *testing.T, gitBin string, env []string, workDir string) (bareRepo, headHash, blobHash string) {
	t.Helper()
	bareRepo, srcRepo := filepath.Join(workDir, "remote.git"), filepath.Join(workDir, "src-repo")
	gitEnv := mergeEnv(env, map[string]string{"GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": "/dev/null"})
	runGit := func(args ...string) string {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		out, errOut, code, err := runCmdWithEnv(ctx, gitEnv, nil, gitBin, args...)
		if err != nil || code != 0 {
			t.Fatalf("git %v 失败: code=%d err=%v out=%q stderr=%q", args, code, err, out, errOut)
		}
		return strings.TrimSpace(out)
	}
	runGit("init", "--bare", bareRepo)
	runGit("init", "-b", "main", srcRepo)
	if err := os.WriteFile(filepath.Join(srcRepo, "README.md"), []byte("xops ssh-compat git e2e\n"), 0o600); err != nil {
		t.Fatalf("写入 README.md 失败: %v", err)
	}
	blobHash = writeDeterministicIncompressibleFile(t, filepath.Join(srcRepo, "blob.bin"), compatLargePayloadBytes, 0xA7)
	runGit("-C", srcRepo, "add", ".")
	runGit("-C", srcRepo, "-c", "user.name=XOpsE2E", "-c", "user.email=e2e@example.invalid", "commit", "-m", "init")
	runGit("-C", srcRepo, "push", bareRepo, "main")
	runGit("-C", bareRepo, "symbolic-ref", "HEAD", "refs/heads/main")
	return bareRepo, runGit("-C", srcRepo, "rev-parse", "HEAD"), blobHash
}

func writeCompatSSHWrapper(t *testing.T, dir, binPath string) string {
	t.Helper()
	wrapper := filepath.Join(dir, "xops-ssh")
	script := fmt.Sprintf("#!/bin/sh\nexec %s ssh-compat \"$@\"\n", shellSingleQuote(binPath))
	if err := os.WriteFile(wrapper, []byte(script), 0o700); err != nil {
		t.Fatalf("写入 2 行 wrapper %s 失败: %v", wrapper, err)
	}
	return wrapper
}

func compatRsyncSSHCommand(binPath string) string {
	if strings.ContainsAny(binPath, " \t'\"") {
		return shellSingleQuote(binPath) + " ssh-compat"
	}
	return binPath + " ssh-compat"
}

func mustMkdirAll(t *testing.T, dirs ...string) {
	t.Helper()
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatalf("MkdirAll(%s): %v", d, err)
		}
	}
}

func writeDeterministicIncompressibleFile(t *testing.T, path string, size int, seed byte) string {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		t.Fatalf("创建测试负载文件 %s 失败: %v", path, err)
	}
	fileHash := sha256.New()
	w := io.MultiWriter(f, fileHash)
	var block [32]byte
	block[0] = seed
	buf := make([]byte, 0, 32*1024)
	for rem := size; rem > 0; {
		buf = buf[:0]
		for len(buf) < cap(buf) && len(buf) < rem {
			block = sha256.Sum256(block[:])
			buf = append(buf, block[:min(len(block), rem-len(buf))]...)
		}
		if _, err := w.Write(buf); err != nil {
			_ = f.Close()
			t.Fatalf("写入测试负载文件 %s 失败: %v", path, err)
		}
		rem -= len(buf)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("关闭测试负载文件 %s 失败: %v", path, err)
	}
	return hex.EncodeToString(fileHash.Sum(nil))
}

func writeAllBytesPatternFile(t *testing.T, path string, size int) string {
	t.Helper()
	data := make([]byte, size)
	for i := range data {
		data[i] = byte(i)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("写入字节模式文件 %s 失败: %v", path, err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func assertCompatFileSHA256(t *testing.T, path, wantHex string, wantSize int64) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("打开校验文件 %s 失败: %v", path, err)
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		t.Fatalf("计算 %s SHA-256 失败: %v", path, err)
	}
	if n != wantSize {
		t.Fatalf("文件 %s 字节长度失配: got=%d want=%d", path, n, wantSize)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != wantHex {
		t.Fatalf("文件 %s SHA-256 失配: got=%s want=%s", path, got, wantHex)
	}
}

func assertCompatVaultCleanupClean(t *testing.T, binPath, runDirPath, vaSockPath string) {
	t.Helper()
	waitAutoUnlockPath(t, vaSockPath, false, 5*time.Second)
	if entries, err := os.ReadDir(runDirPath); err == nil {
		for _, ent := range entries {
			if name := ent.Name(); strings.HasSuffix(name, ".lock") || strings.HasSuffix(name, ".sock") {
				t.Errorf("清理后仍残留锁或套接字文件: %s", filepath.Join(runDirPath, name))
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Errorf("ReadDir(%s): %v", runDirPath, err)
	}
	psBin := lookupBinary("ps", "/bin/ps", "/usr/bin/ps")
	if psBin == "" {
		return
	}
	deadline := time.Now().Add(5 * time.Second)
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		stray := findStrayVaultAgentLines(psBin, binPath)
		if len(stray) == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Errorf("清理后仍检测到残留 vault-agent-handshake 进程: %v", stray)
			return
		}
		<-ticker.C
	}
}
