//go:build e2e && unix

package main_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	jsonv2 "encoding/json/v2"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.uber.org/goleak"

	"github.com/wentf9/xops-cli/core/domain/pathalg"
	"github.com/wentf9/xops-cli/core/osfs"
)

type ptyExpectStep struct {
	Wait    string `json:"wait"`
	Send    string `json:"send,omitzero"`
	SendHex string `json:"send_hex,omitzero"`
}

type zmodemJSONResult struct {
	OK               bool   `json:"ok"`
	Direction        string `json:"direction"`
	FilesSucceeded   int    `json:"files_succeeded"`
	FilesSkipped     int    `json:"files_skipped"`
	BytesTransferred uint64 `json:"bytes_transferred"`
	ErrorCode        string `json:"error_code"`
	Files            []struct {
		FileName         string `json:"file_name"`
		BytesTransferred uint64 `json:"bytes_transferred"`
		TotalSize        uint64 `json:"total_size"`
		ResumedFrom      uint64 `json:"resumed_from"`
		Status           string `json:"status"`
		Digest           string `json:"digest"`
	} `json:"files"`
}

func TestRealSSHD_ZModem(t *testing.T) {
	defer goleak.VerifyNone(t)
	tools := requireRealOpenSSHTools(t)
	sb := startRealSSHDSandboxWithX11(t, tools, false)
	defer sb.Close()
	binPath := buildCompiledXops(t, "-X 'main.buildVersion=v2.5.0-zmodem-sshd-e2e'")

	cases := []struct {
		name string
		fn   func(*testing.T)
	}{
		{"Standalone_SendRecv_ExecAndPTY", func(t *testing.T) { testZModemStandaloneExecAndPTY(t, sb, binPath) }},
		{"InlinePTY_DownloadConfirmYNA", func(t *testing.T) { testZModemInlinePTYDownloadConfirm(t, sb, binPath) }},
		{"InlinePTY_UploadPromptAndEscapeSafety", func(t *testing.T) { testZModemInlinePTYUploadPrompt(t, sb, binPath) }},
		{"InlinePTY_CtrlCAbortAndNoZModem", func(t *testing.T) { testZModemInlinePTYCtrlCAndDisable(t, sb, binPath) }},
		{"InlinePTY_XOpsStreamMux", func(t *testing.T) { testZModemInlinePTYXOpsStreamMux(t, sb, binPath) }},
		{"DirectNativeOpenSSHControlMaster_FailClosed", func(t *testing.T) { testZModemNativeControlMasterFailClosed(t, sb, binPath) }},
		{"Security_ForgedHostileZFileRejected", func(t *testing.T) { testZModemForgedHostileZFilePTY(t, sb, binPath) }},
		{"Security_StrictAgentAndMCPDisallowInline", func(t *testing.T) { testZModemStrictAgentAndMCP(t, sb, binPath) }},
		{"Optional_GNULrzszInterop", func(t *testing.T) { testZModemOptionalGNULrzszInterop(t, sb, binPath) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, tc.fn)
	}
}

func zmodemHeadlessEnv(iso isolatedTestEnv) []string {
	return mergeEnv(iso.env, map[string]string{
		"DISPLAY":                  "",
		"WAYLAND_DISPLAY":          "",
		"DBUS_SESSION_BUS_ADDRESS": "",
		"SSH_CONNECTION":           "",
		"SSH_CLIENT":               "",
		"SSH_TTY":                  "",
		"NO_COLOR":                 "1",
		"XOPS_LANG":                "en",
	})
}

func zmodemSSHBaseArgs(sb *realSSHDSandbox, knownHosts string) []string {
	return []string{
		"-p", sb.port,
		"-l", sb.tools.username,
		"-i", sb.userKey,
		"-o", "IdentitiesOnly=yes",
		"-o", "StrictHostKeyChecking=yes",
		"-o", "UserKnownHostsFile=" + knownHosts,
	}
}

func zmodemInteractiveSSHArgv(binPath string, sb *realSSHDSandbox, knownHosts string, extraFlags []string, remoteCmd string) []string {
	argv := []string{binPath, "ssh", "-tt", "--no-remember"}
	argv = append(argv, extraFlags...)
	argv = append(argv, zmodemSSHBaseArgs(sb, knownHosts)...)
	return append(argv, "127.0.0.1", remoteCmd)
}

func runZModemPTYScript(
	t *testing.T,
	python3Bin string,
	env []string,
	steps []ptyExpectStep,
	timeoutSec int,
	argv []string,
) (output string, exitCode int) {
	t.Helper()
	if python3Bin == "" {
		t.Skip("python3 not available; skipping Unix PTY E2E subtest")
	}
	stepsJSON, err := jsonv2.Marshal(steps)
	if err != nil {
		t.Fatalf("Marshal steps: %v", err)
	}
	const pyScript = `
import fcntl, json, os, pty, select, struct, subprocess, sys, termios, time
steps, timeout_sec, cmd = json.loads(sys.argv[1]), float(sys.argv[2]), sys.argv[3:]
master, slave = pty.openpty()
fcntl.ioctl(slave, termios.TIOCSWINSZ, struct.pack("HHHH", 24, 100, 0, 0))
def preexec():
    os.setsid()
    fcntl.ioctl(slave, termios.TIOCSCTTY, 0)
proc = subprocess.Popen(cmd, stdin=slave, stdout=slave, stderr=slave, preexec_fn=preexec, close_fds=True)
os.close(slave)
buf, step_idx, cursor, deadline = bytearray(), 0, 0, time.monotonic() + timeout_sec
def try_advance():
    global step_idx, cursor
    text = buf.decode("utf-8", errors="replace")
    while step_idx < len(steps):
        st = steps[step_idx]
        wait = st.get("wait", "")
        if wait:
            pos = text.find(wait, cursor)
            if pos < 0:
                break
            cursor = pos + len(wait)
        send_hex, send_txt = st.get("send_hex", ""), st.get("send", "")
        payload = bytes.fromhex(send_hex) if send_hex else send_txt.encode("utf-8")
        if payload:
            os.write(master, payload)
        step_idx += 1
try_advance()
while True:
    rem = deadline - time.monotonic()
    if rem <= 0:
        proc.kill()
        break
    r, _, _ = select.select([master], [], [], min(0.05, rem))
    if master in r:
        try:
            chunk = os.read(master, 4096)
        except OSError:
            break
        if not chunk:
            break
        buf.extend(chunk)
        try_advance()
    elif proc.poll() is not None:
        for _ in range(10):
            r2, _, _ = select.select([master], [], [], 0.02)
            if master not in r2:
                break
            try:
                chunk = os.read(master, 4096)
            except OSError:
                break
            if not chunk:
                break
            buf.extend(chunk)
        break
os.close(master)
rc = proc.wait(timeout=5)
sys.stdout.buffer.write(buf)
sys.stdout.flush()
sys.exit(rc if rc >= 0 else 128 - rc)
`
	pyArgs := append([]string{"-c", pyScript, string(stepsJSON), strconv.Itoa(timeoutSec)}, argv...)
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeoutSec+8)*time.Second)
	defer cancel()
	out, errOut, code, runErr := runCmdWithEnv(ctx, env, nil, python3Bin, pyArgs...)
	if runErr != nil {
		t.Fatalf("python3 PTY script runner failed: err=%v out=%q stderr=%q", runErr, out, errOut)
	}
	return out, code
}

func assertAuditContainsAction(t *testing.T, xopsHome pathalg.LocalDir, wantAction string, wantDigest bool) {
	t.Helper()
	entries := readValidAuditEntries(t, xopsHome)
	for _, entry := range entries {
		b := entry.Binding()
		if b.Tool() == "zmodem" && b.Action() == wantAction {
			if !wantDigest || strings.HasPrefix(b.Parameters()["sha256"], "sha256:") {
				return
			}
		}
	}
	t.Fatalf("audit.jsonl missing zmodem action=%q (wantDigest=%v), entries=%d", wantAction, wantDigest, len(entries))
}

func runZModemJSONChecked(t *testing.T, binPath string, env, args []string) zmodemJSONResult {
	t.Helper()
	stdout, stderr, code, err := runCompiledXops(binPath, env, nil, args...)
	if err != nil || code != 0 || stderr != "" {
		t.Fatalf("%v failed: code=%d err=%v stdout=%q stderr=%q", args[:3], code, err, stdout, stderr)
	}
	var res zmodemJSONResult
	if uErr := jsonv2.Unmarshal([]byte(stdout), &res); uErr != nil || !res.OK {
		t.Fatalf("%v JSON mismatch: err=%v res=%+v raw=%q", args[:3], uErr, res, stdout)
	}
	return res
}

func testZModemStandaloneExecAndPTY(t *testing.T, sb *realSSHDSandbox, binPath string) {
	iso := newShortIsolatedEnv(t)
	knownHosts := sb.writeKnownHostLine(t, iso)
	env := zmodemHeadlessEnv(iso)
	baseArgs := zmodemSSHBaseArgs(sb, knownHosts)

	srcDir, remSendDir, locRecvDir, locResumeDir := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	alphaData := buildZModemHazardPayload(150) // ~48 KiB
	fAlpha := writeE2EFile(t, srcDir, "alpha.bin", alphaData)
	fEmpty := writeE2EFile(t, srcDir, "empty.bin", nil)

	// 1. Exec mode: xops zmodem send --json
	sendArgs := append([]string{"zmodem", "send", "--no-remember", "--json"}, baseArgs...)
	sendArgs = append(sendArgs, "--remote-dir", remSendDir, "--remote-cmd", binPath+" rz --no-raw-tty -q -y", "127.0.0.1", fAlpha, fEmpty)
	sendRes := runZModemJSONChecked(t, binPath, env, sendArgs)
	wantHex := fmt.Sprintf("sha256:%x", sha256.Sum256(alphaData))
	if sendRes.Direction != "send" || sendRes.FilesSucceeded != 2 || len(sendRes.Files) != 2 || sendRes.Files[0].Digest != wantHex {
		t.Fatalf("zmodem send exec JSON mismatch: %+v wantDigest=%s", sendRes, wantHex)
	}
	assertFileSHA256(t, filepath.Join(remSendDir, "alpha.bin"), alphaData)
	assertFileSHA256(t, filepath.Join(remSendDir, "empty.bin"), nil)
	assertAuditContainsAction(t, iso.xopsHome, "zmodem_send", false)
	assertAuditContainsAction(t, iso.xopsHome, "zmodem_send_file", true)

	// 2. Exec mode: xops zmodem recv --json
	remAlpha := filepath.Join(remSendDir, "alpha.bin")
	recvArgs := append([]string{"zmodem", "recv", "--no-remember", "--json"}, baseArgs...)
	recvArgs = append(recvArgs, "-d", locRecvDir, "--remote-cmd", binPath+" sz --no-raw-tty -q", "127.0.0.1", remAlpha)
	recvRes := runZModemJSONChecked(t, binPath, env, recvArgs)
	if recvRes.Direction != "receive" || recvRes.FilesSucceeded != 1 {
		t.Fatalf("zmodem recv exec JSON mismatch: %+v", recvRes)
	}
	assertFileSHA256(t, filepath.Join(locRecvDir, "alpha.bin"), alphaData)
	assertAuditContainsAction(t, iso.xopsHome, "zmodem_recv", false)
	assertAuditContainsAction(t, iso.xopsHome, "zmodem_recv_file", true)

	// 3. Exec mode: xops zmodem recv --json --resume
	const prefixLen = 16 * 1024
	writeE2EFile(t, locResumeDir, "alpha.bin", alphaData[:prefixLen])
	resumeArgs := append([]string{"zmodem", "recv", "--no-remember", "--json", "--resume"}, baseArgs...)
	resumeArgs = append(resumeArgs, "-d", locResumeDir, "--remote-cmd", binPath+" sz --no-raw-tty -q", "127.0.0.1", remAlpha)
	resRes := runZModemJSONChecked(t, binPath, env, resumeArgs)
	if len(resRes.Files) != 1 || resRes.Files[0].Status != "resumed" || resRes.Files[0].ResumedFrom != prefixLen {
		t.Fatalf("zmodem recv --resume JSON mismatch: %+v", resRes)
	}
	assertFileSHA256(t, filepath.Join(locResumeDir, "alpha.bin"), alphaData)

	// 4. PTY mode: xops zmodem send --pty --json & recv --pty --json
	remPTYDir, locPTYDir := t.TempDir(), t.TempDir()
	ptyData := buildZModemHazardPayload(60)
	fPTY := writeE2EFile(t, srcDir, "pty_payload.bin", ptyData)

	sendPTYArgs := append([]string{"zmodem", "send", "--no-remember", "--pty", "--json"}, baseArgs...)
	sendPTYArgs = append(sendPTYArgs, "--remote-dir", remPTYDir, "--remote-cmd", binPath+" rz -e -q -y", "127.0.0.1", fPTY)
	_ = runZModemJSONChecked(t, binPath, env, sendPTYArgs)
	assertFileSHA256(t, filepath.Join(remPTYDir, "pty_payload.bin"), ptyData)

	recvPTYArgs := append([]string{"zmodem", "recv", "--no-remember", "--pty", "--json"}, baseArgs...)
	recvPTYArgs = append(recvPTYArgs, "-d", locPTYDir, "--remote-cmd", binPath+" sz -e -q", "127.0.0.1", filepath.Join(remPTYDir, "pty_payload.bin"))
	ptyRecvRes := runZModemJSONChecked(t, binPath, env, recvPTYArgs)
	if ptyRecvRes.FilesSucceeded != 1 {
		t.Fatalf("zmodem recv --pty JSON mismatch: %+v", ptyRecvRes)
	}
	assertFileSHA256(t, filepath.Join(locPTYDir, "pty_payload.bin"), ptyData)
	assertNoRemainingLocks(t, iso.xopsHome)
}

func testZModemInlinePTYDownloadConfirm(t *testing.T, sb *realSSHDSandbox, binPath string) {
	iso := newShortIsolatedEnv(t)
	knownHosts := sb.writeKnownHostLine(t, iso)
	env := zmodemHeadlessEnv(iso)

	remDir, dlDir := t.TempDir(), t.TempDir()
	d1, d2, d3, d4 := buildZModemHazardPayload(35), []byte("file-2-skipped"), []byte("file-3-all"), []byte("file-4-auto-all")
	f1 := writeE2EFile(t, remDir, "f1.bin", d1)
	f2 := writeE2EFile(t, remDir, "f2.bin", d2)
	f3 := writeE2EFile(t, remDir, "f3.bin", d3)
	f4 := writeE2EFile(t, remDir, "f4.bin", d4)

	argv := zmodemInteractiveSSHArgv(binPath, sb, knownHosts,
		[]string{"--zmodem-dir", dlDir, "--zmodem-overwrite", "force"},
		`sh -c 'echo SHELL_READY_DL; exec /bin/sh'`,
	)
	szCmd := fmt.Sprintf("%s sz -q -e %s %s %s %s; echo \"SZ_RC_\"\"$?\"\n", binPath, f1, f2, f3, f4)
	steps := []ptyExpectStep{
		{Wait: "SHELL_READY_DL", Send: szCmd},
		{Wait: "[y]es / [n]o / [a]ll / [c]ancel", Send: "y\n"},
		{Wait: "[y]es / [n]o / [a]ll / [c]ancel", Send: "n\n"},
		{Wait: "[y]es / [n]o / [a]ll / [c]ancel", Send: "a\n"},
		{Wait: "SZ_RC_0", Send: "echo \"POST_DL_\"\"ALIVE\"\n"},
		{Wait: "POST_DL_ALIVE", Send: "exit\n"},
	}
	out, code := runZModemPTYScript(t, sb.tools.python3Bin, env, steps, 25, argv)
	if code != 0 || !strings.Contains(out, "POST_DL_ALIVE") {
		t.Fatalf("inline PTY download (y/n/a) failed: code=%d out=%q", code, out)
	}
	assertFileSHA256(t, filepath.Join(dlDir, "f1.bin"), d1)
	assertFileNotExist(t, filepath.Join(dlDir, "f2.bin"))
	assertFileSHA256(t, filepath.Join(dlDir, "f3.bin"), d3)
	assertFileSHA256(t, filepath.Join(dlDir, "f4.bin"), d4)
	assertAuditContainsAction(t, iso.xopsHome, "zmodem_inline_download", true)
	assertNoRemainingLocks(t, iso.xopsHome)
}

func testZModemInlinePTYUploadPrompt(t *testing.T, sb *realSSHDSandbox, binPath string) {
	iso := newShortIsolatedEnv(t)
	knownHosts := sb.writeKnownHostLine(t, iso)
	env := zmodemHeadlessEnv(iso)

	localDir, remUpDir := t.TempDir(), t.TempDir()
	// Includes "\r~.\r\n" to prove SSH escape filter is bypassed during ActiveTransfer.
	escPayload := append([]byte("\r~.\r\n~.\n"), buildZModemHazardPayload(45)...)
	extraPayload := []byte("second-uploaded-file-content\n")
	fEsc := writeE2EFile(t, localDir, "esc_hazard.bin", escPayload)
	fExtra := writeE2EFile(t, localDir, "extra.txt", extraPayload)

	argv := zmodemInteractiveSSHArgv(binPath, sb, knownHosts,
		[]string{"--zmodem-picker", "prompt"},
		`sh -c 'echo SHELL_READY_UL; exec /bin/sh'`,
	)
	rzCmd := fmt.Sprintf("cd %s && %s rz -q -e -y; echo \"RZ_RC_\"\"$?\"\n", remUpDir, binPath)
	steps := []ptyExpectStep{
		{Wait: "SHELL_READY_UL", Send: rzCmd},
		{Wait: "Enter local file path(s)", Send: fEsc + " " + fExtra + "\n"},
		{Wait: "RZ_RC_0", Send: "echo \"POST_UL_\"\"ALIVE\"\n"},
		{Wait: "POST_UL_ALIVE", Send: "exit\n"},
	}
	out, code := runZModemPTYScript(t, sb.tools.python3Bin, env, steps, 25, argv)
	if code != 0 || !strings.Contains(out, "POST_UL_ALIVE") {
		t.Fatalf("inline PTY upload via prompt picker failed: code=%d out=%q", code, out)
	}
	assertFileSHA256(t, filepath.Join(remUpDir, "esc_hazard.bin"), escPayload)
	assertFileSHA256(t, filepath.Join(remUpDir, "extra.txt"), extraPayload)
	assertAuditContainsAction(t, iso.xopsHome, "zmodem_inline_upload", true)
	assertNoRemainingLocks(t, iso.xopsHome)
}

func testZModemInlinePTYCtrlCAndDisable(t *testing.T, sb *realSSHDSandbox, binPath string) {
	iso := newShortIsolatedEnv(t)
	knownHosts := sb.writeKnownHostLine(t, iso)
	env := zmodemHeadlessEnv(iso)

	// 1. Mid-transfer Ctrl+C cleanly aborts and returns to interactive shell.
	remDir, dlDir := t.TempDir(), t.TempDir()
	fBig := writeE2EFile(t, remDir, "slow_abort.bin", buildZModemHazardPayload(1200))
	throttleScript := writeE2EFile(t, remDir, "throttle_sz.py", []byte(throttleSZPythonScript))

	argv := zmodemInteractiveSSHArgv(binPath, sb, knownHosts,
		[]string{"--zmodem-dir", dlDir, "--zmodem-no-confirm", "--zmodem-overwrite", "force"},
		`sh -c 'echo SHELL_READY_CC; exec /bin/sh'`,
	)
	runThrottle := fmt.Sprintf("%s %s %s %s; echo \"CC_DONE_\"\"OK\"\n", sb.tools.python3Bin, throttleScript, binPath, fBig)
	steps := []ptyExpectStep{
		{Wait: "SHELL_READY_CC", Send: runThrottle},
		{Wait: "[zmodem] receiving", SendHex: "03"},
		{Wait: "CC_DONE_OK", Send: "echo \"AFTER_CC_\"\"ALIVE\"\n"},
		{Wait: "AFTER_CC_ALIVE", Send: "exit\n"},
	}
	out, code := runZModemPTYScript(t, sb.tools.python3Bin, env, steps, 25, argv)
	if code != 0 || !strings.Contains(out, "AFTER_CC_ALIVE") || !strings.Contains(out, "download canceled") {
		t.Fatalf("mid-transfer Ctrl+C abort failed: code=%d out=%q", code, out)
	}
	assertDirEmpty(t, dlDir)

	// 2. --no-zmodem disables inline ZMODEM interception completely.
	noZMDir := t.TempDir()
	noZMArgv := zmodemInteractiveSSHArgv(binPath, sb, knownHosts,
		[]string{"--no-zmodem", "--zmodem-dir", noZMDir},
		`sh -c 'printf "**\030B00000000000000\r\n"; echo NOZMODEM_DONE'`,
	)
	out2, code2 := runZModemPTYScript(t, sb.tools.python3Bin, env, nil, 15, noZMArgv)
	if code2 != 0 || !strings.Contains(out2, "NOZMODEM_DONE") || strings.Contains(out2, "[zmodem]") {
		t.Fatalf("--no-zmodem must disable inline interception: code=%d out=%q", code2, out2)
	}
	assertDirEmpty(t, noZMDir)
	assertNoRemainingLocks(t, iso.xopsHome)
}

const throttleSZPythonScript = `
import os, select, subprocess, sys, termios, time, tty
bin_path, file_path = sys.argv[1], sys.argv[2]
fd_in, fd_out = sys.stdin.fileno(), sys.stdout.fileno()
old_attr = termios.tcgetattr(fd_in)
tty.setraw(fd_in)
try:
    proc = subprocess.Popen(
        [bin_path, "sz", "--no-raw-tty", "-e", "-q", "-w", "2048", "--block-size", "1024", file_path],
        stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
    )
    sent_total = 0
    while True:
        r, _, _ = select.select([fd_in, proc.stdout.fileno()], [], [], 0.05)
        if fd_in in r:
            data = os.read(fd_in, 4096)
            if not data:
                break
            try:
                proc.stdin.write(data)
                proc.stdin.flush()
            except BrokenPipeError:
                break
        if proc.stdout.fileno() in r:
            out = os.read(proc.stdout.fileno(), 4096 if sent_total < 3072 else 256)
            if not out:
                break
            os.write(fd_out, out)
            sent_total += len(out)
            if sent_total >= 3072:
                time.sleep(0.06)
        elif proc.poll() is not None:
            break
    proc.wait(timeout=5)
finally:
    termios.tcsetattr(fd_in, termios.TCSADRAIN, old_attr)
`

func testZModemInlinePTYXOpsStreamMux(t *testing.T, sb *realSSHDSandbox, binPath string) {
	iso := newShortIsolatedEnv(t)
	knownHosts := sb.writeKnownHostLine(t, iso)
	env := zmodemHeadlessEnv(iso)
	muxSock := shortE2EMuxSocketPath(t, "zmux.sock")

	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	daemonArgs := append([]string{"mux", "daemon"}, zmodemSSHBaseArgs(sb, knownHosts)...)
	daemonArgs = append(daemonArgs, "-o", "ControlPersist=30s", "-S", muxSock, "127.0.0.1")
	daemonCmd := exec.CommandContext(ctx, binPath, daemonArgs...)
	daemonCmd.Env = env
	outPipe, err := daemonCmd.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe: %v", err)
	}
	var daemonErr bytes.Buffer
	daemonCmd.Stderr = &daemonErr
	if err := daemonCmd.Start(); err != nil {
		t.Fatalf("Start xops mux daemon: %v", err)
	}
	t.Cleanup(func() {
		_, _, _, _ = runCompiledXops(binPath, env, nil,
			"mux", "exit", "-p", sb.port, "-l", sb.tools.username, "-S", muxSock, "127.0.0.1",
		)
		stopProcessCleanly(daemonCmd)
	})
	banner, err := bufio.NewReader(outPipe).ReadString('\n')
	if err != nil || !strings.Contains(banner, "mux daemon ready (master)") {
		t.Fatalf("xops mux daemon not ready: banner=%q err=%v stderr=%q", banner, err, daemonErr.String())
	}
	waitForUnixSocket(t, muxSock, 5*time.Second)

	remDir, dlDir := t.TempDir(), t.TempDir()
	muxPayload := buildZModemHazardPayload(30)
	fMux := writeE2EFile(t, remDir, "via_mux.bin", muxPayload)

	argv := []string{
		binPath, "ssh", "-tt", "--no-remember", "-S", muxSock,
		"--zmodem", "--zmodem-dir", dlDir, "--zmodem-no-confirm", "--zmodem-overwrite", "force",
		"-p", sb.port, "-l", sb.tools.username,
		"-o", "StrictHostKeyChecking=yes", "-o", "UserKnownHostsFile=" + knownHosts,
		"127.0.0.1", `sh -c 'echo MUX_SHELL_READY; exec /bin/sh'`,
	}
	szCmd := fmt.Sprintf("%s sz -q -e %s; echo \"MUX_SZ_RC_\"\"$?\"\n", binPath, fMux)
	steps := []ptyExpectStep{
		{Wait: "MUX_SHELL_READY", Send: szCmd},
		{Wait: "MUX_SZ_RC_0", Send: "echo \"MUX_POST_\"\"ALIVE\"\n"},
		{Wait: "MUX_POST_ALIVE", Send: "exit\n"},
	}
	out, code := runZModemPTYScript(t, sb.tools.python3Bin, env, steps, 25, argv)
	if code != 0 || !strings.Contains(out, "MUX_POST_ALIVE") {
		t.Fatalf("xops-stream-mux inline ZMODEM failed: code=%d out=%q", code, out)
	}
	assertFileSHA256(t, filepath.Join(dlDir, "via_mux.bin"), muxPayload)
}

func testZModemNativeControlMasterFailClosed(t *testing.T, sb *realSSHDSandbox, binPath string) {
	iso := newShortIsolatedEnv(t)
	knownHosts := sb.writeKnownHostLine(t, iso)
	env := zmodemHeadlessEnv(iso)
	nativeSock := shortE2EMuxSocketPath(t, "natm.sock")

	masterCmd := exec.Command(sb.tools.sshBin,
		"-M", "-N", "-S", nativeSock,
		"-p", sb.port, "-l", sb.tools.username, "-i", sb.userKey,
		"-o", "IdentitiesOnly=yes", "-o", "StrictHostKeyChecking=yes",
		"-o", "UserKnownHostsFile="+knownHosts, "127.0.0.1",
	)
	masterCmd.Env = env
	if err := masterCmd.Start(); err != nil {
		t.Fatalf("Start native OpenSSH ControlMaster: %v", err)
	}
	t.Cleanup(func() { stopProcessCleanly(masterCmd) })
	waitForUnixSocket(t, nativeSock, 10*time.Second)

	base := []string{
		"-p", sb.port, "-l", sb.tools.username,
		"-o", "StrictHostKeyChecking=yes", "-o", "UserKnownHostsFile=" + knownHosts,
	}

	// 1. Explicit --zmodem on native DirectNativeTTY fails closed with direct-TTY error + hint.
	failArgv := append([]string{binPath, "ssh", "-tt", "--no-remember", "--zmodem", "-S", nativeSock}, base...)
	failArgv = append(failArgv, "127.0.0.1", "echo SHOULD_NOT_EXECUTE")
	out, code := runZModemPTYScript(t, sb.tools.python3Bin, env, nil, 15, failArgv)
	if code == 0 || strings.Contains(out, "SHOULD_NOT_EXECUTE") {
		t.Fatalf("explicit --zmodem on native ControlMaster must fail closed: code=%d out=%q", code, out)
	}
	if !strings.Contains(out, "direct native OpenSSH ControlMaster") || !strings.Contains(out, "-S none") {
		t.Fatalf("expected direct-TTY unsupported error and hint, got out=%q", out)
	}

	// 2. Standalone zmodem send over native ControlMaster returns canonical error_code=zmodem_unsupported_direct_tty.
	fSample := writeE2EFile(t, t.TempDir(), "s.bin", []byte("native-mux-reject"))
	zmArgs := append([]string{"zmodem", "send", "--no-remember", "--json", "-o", "ControlMaster=auto", "-o", "ControlPath=" + nativeSock}, base...)
	zmArgs = append(zmArgs, "127.0.0.1", fSample)
	stdout, stderr, zCode, err := runCompiledXops(binPath, env, nil, zmArgs...)
	var zmErrView zmodemJSONResult
	if err != nil || zCode == 0 || stderr != "" ||
		jsonv2.Unmarshal([]byte(stdout), &zmErrView) != nil ||
		zmErrView.OK || zmErrView.ErrorCode != "zmodem_unsupported_direct_tty" {
		t.Fatalf("zmodem send over native ControlMaster expected error_code=zmodem_unsupported_direct_tty: code=%d err=%v stdout=%q stderr=%q",
			zCode, err, stdout, stderr)
	}

	// 3. Default ssh (without explicit --zmodem) skips inline ZMODEM without breaking native ControlMaster.
	okArgv := append([]string{binPath, "ssh", "-tt", "--no-remember", "-S", nativeSock}, base...)
	okArgv = append(okArgv, "127.0.0.1", "echo NATIVE_DEFAULT_OK")
	out2, code2 := runZModemPTYScript(t, sb.tools.python3Bin, env, nil, 15, okArgv)
	if code2 != 0 || !strings.Contains(out2, "NATIVE_DEFAULT_OK") {
		t.Fatalf("default ssh over native ControlMaster should succeed: code=%d out=%q", code2, out2)
	}
	assertNoRemainingLocks(t, iso.xopsHome)
}

func testZModemForgedHostileZFilePTY(t *testing.T, sb *realSSHDSandbox, binPath string) {
	iso := newShortIsolatedEnv(t)
	knownHosts := sb.writeKnownHostLine(t, iso)
	env := zmodemHeadlessEnv(iso)

	outerDir := t.TempDir()
	dlDir := filepath.Join(outerDir, "sub1", "sub2", "downloads")
	if err := os.MkdirAll(dlDir, 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	zrqHex := hex.EncodeToString(buildZModemZRQINITFrame())
	zfileHex := hex.EncodeToString(buildZModemZFilePacket("../../escape.txt", 16))
	forgeScript := writeE2EFile(t, outerDir, "forged_zfile.py", []byte(forgedZFilePythonScript))

	argv := zmodemInteractiveSSHArgv(binPath, sb, knownHosts,
		[]string{"--zmodem-dir", dlDir, "--zmodem-no-confirm", "--zmodem-overwrite", "force"},
		`sh -c 'echo FORGE_READY; exec /bin/sh'`,
	)
	cmd := fmt.Sprintf("%s %s %s %s; echo \"FORGE_DONE_\"\"OK\"\n", sb.tools.python3Bin, forgeScript, zrqHex, zfileHex)
	steps := []ptyExpectStep{
		{Wait: "FORGE_READY", Send: cmd},
		{Wait: "FORGE_DONE_OK", Send: "echo \"AFTER_FORGE_\"\"ALIVE\"\n"},
		{Wait: "AFTER_FORGE_ALIVE", Send: "exit\n"},
	}
	out, code := runZModemPTYScript(t, sb.tools.python3Bin, env, steps, 25, argv)
	if code != 0 || !strings.Contains(out, "AFTER_FORGE_ALIVE") {
		t.Fatalf("forged hostile ZFILE PTY test failed: code=%d out=%q", code, out)
	}
	if !strings.Contains(out, "invalid remote filename") && !strings.Contains(out, "download failed") {
		t.Fatalf("expected hostile ZFILE rejection notice, got out=%q", out)
	}
	assertDirEmpty(t, dlDir)
	assertFileNotExist(t, filepath.Join(outerDir, "sub1", "escape.txt"))
	assertFileNotExist(t, filepath.Join(outerDir, "escape.txt"))
	assertNoRemainingLocks(t, iso.xopsHome)
}

const forgedZFilePythonScript = `
import os, select, sys, termios, time, tty
zrq, zfile = bytes.fromhex(sys.argv[1]), bytes.fromhex(sys.argv[2])
fd_in, fd_out = sys.stdin.fileno(), sys.stdout.fileno()
old_attr = termios.tcgetattr(fd_in)
tty.setraw(fd_in)
try:
    os.write(fd_out, zrq)
    got, deadline = bytearray(), time.monotonic() + 5.0
    while time.monotonic() < deadline:
        r, _, _ = select.select([fd_in], [], [], 0.1)
        if fd_in in r:
            chunk = os.read(fd_in, 1024)
            if not chunk:
                break
            got.extend(chunk)
            if b"B01" in got:
                break
    os.write(fd_out, zfile)
    end_wait = time.monotonic() + 1.0
    while time.monotonic() < end_wait:
        r, _, _ = select.select([fd_in], [], [], 0.1)
        if fd_in in r:
            chunk = os.read(fd_in, 1024)
            if not chunk or b"\x18\x18\x18" in chunk:
                break
finally:
    termios.tcsetattr(fd_in, termios.TCSADRAIN, old_attr)
`

func testZModemStrictAgentAndMCP(t *testing.T, sb *realSSHDSandbox, binPath string) {
	t.Run("StrictAgentCLI_DisallowsInlineZModem", func(t *testing.T) {
		assertStrictAgentDisallowsInlineZModem(t, sb, binPath)
	})
	t.Run("MCPServe_DisallowsInlineZModem", func(t *testing.T) {
		assertMCPServeDisallowsInlineZModem(t, sb, binPath)
	})
}

func assertStrictAgentDisallowsInlineZModem(t *testing.T, sb *realSSHDSandbox, binPath string) {
	t.Helper()
	iso := newShortIsolatedEnv(t)
	knownHosts := sb.writeKnownHostLine(t, iso)
	env := zmodemHeadlessEnv(iso)
	dlDir := t.TempDir()

	argv := zmodemInteractiveSSHArgv(binPath, sb, knownHosts,
		[]string{"--policy", "strict_agent", "--zmodem-dir", dlDir, "--zmodem-no-confirm"},
		`sh -c 'printf "**\030B00000000000000\r\n"; echo STRICT_AGENT_DONE'`,
	)
	steps := []ptyExpectStep{
		{Wait: "[approve/N]:", Send: "approve\n"},
	}
	out, code := runZModemPTYScript(t, sb.tools.python3Bin, env, steps, 20, argv)
	if code != 0 || !strings.Contains(out, "STRICT_AGENT_DONE") || strings.Contains(out, "[zmodem]") {
		t.Fatalf("strict_agent must disallow inline ZMODEM: code=%d out=%q", code, out)
	}
	assertDirEmpty(t, dlDir)
	assertNoRemainingLocks(t, iso.xopsHome)
}

func assertMCPServeDisallowsInlineZModem(t *testing.T, sb *realSSHDSandbox, binPath string) {
	t.Helper()
	iso := newShortIsolatedEnv(t)
	knownHosts := sb.writeKnownHostLine(t, iso)
	env := zmodemHeadlessEnv(iso)

	dlDir := t.TempDir()
	transferRoot := filepath.Join(t.TempDir(), "mcp-xfer")
	artifactRoot := filepath.Join(t.TempDir(), "mcp-art")
	scopedFS := osfs.NewScopedRootFS()
	for _, d := range []string{transferRoot, artifactRoot} {
		ld, err := pathalg.ParseLocalDir(d)
		if err != nil {
			t.Fatalf("ParseLocalDir(%s): %v", d, err)
		}
		if err := scopedFS.EnsureRoot(ld, 0o700); err != nil {
			t.Fatalf("EnsureRoot(%s): %v", d, err)
		}
	}

	cfgYAML := fmt.Sprintf(`version: 2
policy:
  mcp_default: strict_agent
  guardrail:
    approval_threshold: dangerous
zmodem:
  enabled: true
  download_dir: %q
  confirm_download: false
  overwrite: force
options:
  strict_host_key_checking: "yes"
  user_known_hosts_files:
    state: set
    items:
      - %q
  identities_only: true
inventory:
  hosts:
    h_loop:
      address: 127.0.0.1
      port: %s
  identities:
    id_loop:
      user: %s
      auth:
        kind: private_key
        key_paths:
          - %q
  nodes:
    loop_sshd:
      host: h_loop
      identity: id_loop
`, filepath.ToSlash(dlDir), filepath.ToSlash(knownHosts), sb.port, sb.tools.username, filepath.ToSlash(sb.userKey))
	writeXopsConfigYAML(t, iso, cfgYAML)

	sess := startMCPStdioSession(t, binPath, env, "serve", "--transfer-root", transferRoot, "--artifact-root", artifactRoot)
	defer sess.Close()
	_ = sess.callRPC("initialize", map[string]any{
		"protocolVersion": "2025-03-26", "capabilities": map[string]any{},
		"clientInfo": map[string]any{"name": "zmodem-e2e", "version": "1.0"},
	})

	// 1. tools/list must never expose a zmodem tool.
	listResp := sess.callRPC("tools/list", map[string]any{})
	rawList, _ := jsonv2.Marshal(listResp)
	if strings.Contains(strings.ToLower(string(rawList)), "zmodem") {
		t.Fatalf("MCP tools/list unexpectedly exposed zmodem: %s", string(rawList))
	}

	// 2. terminal_exec emitting ZRQINIT must pass through without ZMODEM interception.
	execOut := sess.callTool("terminal_exec", map[string]any{
		"action": "exec", "target": "loop_sshd",
		"command": `printf '**\030B00000000000000\r\n'; echo MCP_EXEC_NO_ZM`,
	})
	if !strings.Contains(fmt.Sprint(execOut["stdout"]), "MCP_EXEC_NO_ZM") {
		t.Fatalf("MCP terminal_exec mismatch: %+v", execOut)
	}

	// 3. terminal_session (real remote PTY via MCP) emitting ZRQINIT must never trigger ZMODEM.
	openOut := sess.callTool("terminal_session", map[string]any{
		"action": "open", "target": "loop_sshd", "term": "xterm-256color", "cols": 80, "rows": 24,
	})
	tok, _ := openOut["handle_token"].(string)
	if tok == "" {
		t.Fatalf("MCP terminal_session open missing handle_token: %+v", openOut)
	}
	_ = sess.callTool("terminal_session", map[string]any{
		"action": "write", "handle_token": tok,
		"data": "printf '**\\030B00000000000000\\r\\n'; echo \"MCP_PTY_\"\"NO_ZM\"\n",
	})
	var ptyCombined strings.Builder
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		rOut := sess.callTool("terminal_session", map[string]any{
			"action": "read", "handle_token": tok, "max_bytes": 4096, "wait": true,
		})
		_, _ = fmt.Fprint(&ptyCombined, rOut["data"])
		if strings.Contains(ptyCombined.String(), "MCP_PTY_NO_ZM") {
			break
		}
	}
	_ = sess.callTool("terminal_session", map[string]any{"action": "close", "handle_token": tok})
	if !strings.Contains(ptyCombined.String(), "MCP_PTY_NO_ZM") {
		t.Fatalf("MCP terminal_session did not return expected marker: %q", ptyCombined.String())
	}
	assertDirEmpty(t, dlDir)
	sess.Close()
	assertNoRemainingLocks(t, iso.xopsHome)
}

func testZModemOptionalGNULrzszInterop(t *testing.T, sb *realSSHDSandbox, binPath string) {
	rzBin, rzErr := exec.LookPath("rz")
	szBin, szErr := exec.LookPath("sz")
	if rzErr != nil || szErr != nil {
		t.Skip("system lrzsz (rz/sz) not installed")
	}

	iso := newShortIsolatedEnv(t)
	knownHosts := sb.writeKnownHostLine(t, iso)
	env := zmodemHeadlessEnv(iso)
	baseArgs := zmodemSSHBaseArgs(sb, knownHosts)

	srcDir, remDir, dlDir := t.TempDir(), t.TempDir(), t.TempDir()
	payload := buildZModemHazardPayload(100)
	fSrc := writeE2EFile(t, srcDir, "lrzsz_interop.bin", payload)

	sendArgs := append([]string{"zmodem", "send", "--no-remember", "--json"}, baseArgs...)
	sendArgs = append(sendArgs, "--remote-dir", remDir, "--remote-cmd", rzBin+" -b -e -y", "127.0.0.1", fSrc)
	_ = runZModemJSONChecked(t, binPath, env, sendArgs)
	assertFileSHA256(t, filepath.Join(remDir, "lrzsz_interop.bin"), payload)

	recvArgs := append([]string{"zmodem", "recv", "--no-remember", "--json"}, baseArgs...)
	recvArgs = append(recvArgs, "-d", dlDir, "--remote-cmd", szBin+" -b -e", "127.0.0.1", filepath.Join(remDir, "lrzsz_interop.bin"))
	_ = runZModemJSONChecked(t, binPath, env, recvArgs)
	assertFileSHA256(t, filepath.Join(dlDir, "lrzsz_interop.bin"), payload)
	assertNoRemainingLocks(t, iso.xopsHome)
}
