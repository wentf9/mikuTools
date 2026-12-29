package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.uber.org/goleak"
	"golang.org/x/crypto/ssh"

	"github.com/wentf9/xops-cli/core/conc"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	"github.com/wentf9/xops-cli/core/engine"
	"github.com/wentf9/xops-cli/core/osfs"
	"github.com/wentf9/xops-cli/core/ports"
	"github.com/wentf9/xops-cli/internal/entry/cli"
	"github.com/wentf9/xops-cli/internal/entry/execrepl"
	"github.com/wentf9/xops-cli/internal/host/sys"
	"github.com/wentf9/xops-cli/internal/i18n"
	"github.com/wentf9/xops-cli/internal/termstyle"
)

const execModesEditorHelperEnv = "XOPS_CMD_EXEC_EDITOR_HELPER_MODE"

func TestExecModesHelperEditor(t *testing.T) {
	mode := os.Getenv(execModesEditorHelperEnv)
	if mode == "" {
		return
	}
	sep := slices.Index(os.Args, "--")
	if sep < 0 || sep+1 >= len(os.Args) {
		os.Exit(21)
	}
	targetFile := os.Args[len(os.Args)-1]
	orig, err := os.ReadFile(targetFile)
	if err != nil {
		os.Exit(22)
	}
	text := string(orig)
	if !strings.Contains(text, execrepl.ScissorsLine) {
		os.Exit(23)
	}
	switch mode {
	case "shebang-scissors":
		if !strings.HasPrefix(text, "\n") {
			os.Exit(24)
		}
		edited := "#!/usr/bin/env bash\n# user comment\necho from-editor\n" + text
		if wErr := os.WriteFile(targetFile, []byte(edited), 0o600); wErr != nil {
			os.Exit(25)
		}
		os.Exit(0)
	case "plain-script":
		edited := "echo edited-in-repl\n" + text
		if wErr := os.WriteFile(targetFile, []byte(edited), 0o600); wErr != nil {
			os.Exit(26)
		}
		os.Exit(0)
	case "empty-scissors":
		os.Exit(0)
	case "nonzero":
		_ = os.WriteFile(targetFile, []byte("echo should-not-run\n"+text), 0o600)
		os.Exit(1)
	case "oversize":
		_ = os.WriteFile(targetFile, bytes.Repeat([]byte("A"), int(execEditTemplateHeadroomBytes)+2048), 0o600)
		os.Exit(0)
	default:
		os.Exit(29)
	}
}

type notifyFirstReadReader struct {
	r      io.Reader
	onRead func()
}

func (n *notifyFirstReadReader) Read(p []byte) (int, error) {
	if n.onRead != nil {
		n.onRead()
	}
	return n.r.Read(p)
}

type execModesCapture struct {
	mu    sync.Mutex
	calls []execModesCall
}

type execModesCall struct {
	Command string
	Stdin   string
}

func (c *execModesCapture) add(cmd, stdin string) {
	c.mu.Lock()
	c.calls = append(c.calls, execModesCall{Command: cmd, Stdin: stdin})
	c.mu.Unlock()
}

func (c *execModesCapture) snapshot() []execModesCall {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.calls)
}

func startExecModesStubSSH(t *testing.T, pub ssh.PublicKey, label string) (*spSSHServer, *execModesCapture) {
	t.Helper()
	capLog := &execModesCapture{}
	srv := startSPSSHServer(t, pub, func(_ context.Context, ch ssh.Channel, rec spExecRecord) {
		stdinBytes, _ := io.ReadAll(ch)
		capLog.add(rec.Command, string(stdinBytes))
		if strings.Contains(rec.Command, "XOPS_PROBE") || strings.Contains(rec.Command, "xops_dialect") {
			_, _ = io.WriteString(ch, "posix\n")
			spSendExitStatus(ch, 0)
			return
		}
		_, _ = io.WriteString(ch, label+":"+rec.Command+"\n")
		if len(stdinBytes) > 0 {
			_, _ = io.WriteString(ch, "STDIN:"+string(stdinBytes))
		}
		spSendExitStatus(ch, 0)
	})
	return srv, capLog
}

func setupTwoNodeExecModesFixture(t *testing.T) (
	homeDir, xopsHome pathalg.LocalDir,
	srvA, srvB *spSSHServer,
	capA, capB *execModesCapture,
	closeServers func(),
) {
	t.Helper()
	homeDir, xopsHome = setupIsolatedRootEnv(t)
	signer, keyPEM := generateGracefulEd25519Key(t)
	keyPath := spWriteTestKey(t, homeDir, "id_exec_modes", keyPEM)
	srvA, capA = startExecModesStubSSH(t, signer.PublicKey(), "A")
	srvB, capB = startExecModesStubSSH(t, signer.PublicKey(), "B")

	cfgYAML := fmt.Sprintf(`version: 2
options:
  strict_host_key_checking: accept-new
inventory:
  identities:
    id-exec:
      user: deploy
      auth:
        kind: private_key
        key_paths: [%q]
  hosts:
    h-a:
      address: 127.0.0.1
      port: %s
    h-b:
      address: 127.0.0.1
      port: %s
  nodes:
    node-a:
      host: h-a
      identity: id-exec
    node-b:
      host: h-b
      identity: id-exec
`, filepath.ToSlash(keyPath), srvA.port, srvB.port)
	writeConfigYAML(t, xopsHome, cfgYAML)
	return homeDir, xopsHome, srvA, srvB, capA, capB, func() {
		srvA.Close()
		srvB.Close()
	}
}

func makeFakeEditorCommand(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	if runtime.GOOS == "windows" {
		return `"` + exe + `" -test.run=^TestExecModesHelperEditor$ --`
	}
	return `'` + exe + `' -test.run=^TestExecModesHelperEditor$ --`
}

func buildExecModesTestApp(
	t *testing.T,
	env ports.EnvPort,
	stdin io.Reader,
	stdout, stderr io.Writer,
	stdinTTY bool,
	editRunner execEditorRunFunc,
) *cli.App {
	t.Helper()
	catalog, err := i18n.LoadCatalog()
	if err != nil {
		t.Fatalf("LoadCatalog: %v", err)
	}
	defaultLocale := sys.DetectLocale(env)
	hostColor := termstyle.HostCaps{}
	editHook := func(callCtx context.Context, req cli.ExecEditRequest) ([]byte, error) {
		if editRunner != nil {
			return editExecScriptWithRunner(callCtx, nil, env, osfs.NewScopedRootFS(), sys.NewCryptoEntropy(), req, editRunner)
		}
		return editExecScriptHook(callCtx, nil, env, req)
	}
	app, err := cli.NewApp(cli.AppConfig{
		BuildInfo:     currentBuildInfo(),
		Catalog:       catalog,
		DefaultLocale: defaultLocale,
		EngineFactory: func(callCtx context.Context, opts cli.EngineInitOptions) (cli.EngineHandle, error) {
			return wireEngineWithColor(callCtx, opts, stdin, stdout, stderr, catalog, defaultLocale, hostColor)
		},
		EditExecScript: editHook,
		ReadExecPrompt: func(callCtx context.Context, req cli.ExecPromptRequest) (string, bool, error) {
			return readExecPromptHook(callCtx, nil, req)
		},
		RunExecREPL: func(callCtx context.Context, req cli.ExecREPLRequest) error {
			return runExecREPLHook(callCtx, nil, env, req)
		},
		ResolveWorkDir: resolveWorkDir,
		ResolveHomeDir: newHomeDirResolver(env),
		StdinIsTTY:     func() bool { return stdinTTY },
		StdoutIsTTY:    func() bool { return false },
		StderrIsTTY:    func() bool { return false },
		HostColor:      hostColor,
		Stdin:          stdin,
		Stdout:         stdout,
		Stderr:         stderr,
	})
	if err != nil {
		t.Fatalf("cli.NewApp: %v", err)
	}
	return app
}

func runFakeSubprocessEditor(
	ctx context.Context,
	proc *sys.SystemProcess,
	env ports.EnvPort,
	_ io.Reader,
	_, _ io.Writer,
	filePath string,
) error {
	exe, args, err := sys.ResolveEditorCommand(env, proc)
	if err != nil {
		return err
	}
	spec, err := ports.NewProcessSpec(ports.ProcessSpecInput{
		Command: exe,
		Args:    append(args, filePath),
	})
	if err != nil {
		return err
	}
	st, err := proc.RunInteractive(ctx, spec, ports.InteractiveProcessIO{
		Stdout: io.Discard,
		Stderr: io.Discard,
	})
	if err != nil {
		return err
	}
	if st == nil || !st.IsSuccess() {
		return ports.ErrInteractionCanceled
	}
	return nil
}

func assertEditStageDirEmpty(t *testing.T, xopsHome pathalg.LocalDir) {
	t.Helper()
	stagePath := filepath.Join(filepath.FromSlash(xopsHome.String()), execEditStageDirName)
	entries, err := os.ReadDir(stagePath)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		t.Fatalf("ReadDir(%s): %v", stagePath, err)
	}
	if len(entries) != 0 {
		t.Fatalf("edit-tmp must be empty after edit finishes, leftover=%d", len(entries))
	}
}

func TestExecModesE2E_ArgvQuotingAndMetacharacters(t *testing.T) {
	defer goleak.VerifyNone(t)
	_, _, _, _, capA, _, closeSrvs := setupTwoNodeExecModesFixture(t)
	defer closeSrvs()

	var outBuf, errBuf bytes.Buffer
	code := runProcessWithContext(
		context.Background(),
		[]string{"exec", "--argv", "--dialect", "posix", "node-a", "--", "grep", "-E", "overlay|br_netfilter", "a b", "it's ok"},
		strings.NewReader(""),
		&outBuf,
		&errBuf,
	)
	if code != 0 {
		t.Fatalf("exec --argv failed: code=%d stdout=%q stderr=%q", code, outBuf.String(), errBuf.String())
	}
	calls := capA.snapshot()
	if len(calls) != 1 {
		t.Fatalf("expected 1 remote exec call, got %d (%+v)", len(calls), calls)
	}
	wantCmd := `sh -c ''\''grep'\'' '\''-E'\'' '\''overlay|br_netfilter'\'' '\''a b'\'' '\''it'\''\'\'''\''s ok'\'''`
	if calls[0].Command != wantCmd {
		t.Fatalf("quoted command mismatch:\n got: %s\nwant: %s", calls[0].Command, wantCmd)
	}
}

func TestExecModesE2E_BatchStdinBroadcastAndDefaultSafeNoConsume(t *testing.T) {
	defer goleak.VerifyNone(t)
	_, _, _, _, capA, capB, closeSrvs := setupTwoNodeExecModesFixture(t)
	defer closeSrvs()

	const broadcastPayload = "broadcast-line-1\nbroadcast-line-2\n"
	var outBuf, errBuf bytes.Buffer
	code := runProcessWithContext(
		context.Background(),
		[]string{"exec", "--stdin", "--nodes", "node-a,node-b", "--", "cat"},
		strings.NewReader(broadcastPayload),
		&outBuf,
		&errBuf,
	)
	if code != 0 {
		t.Fatalf("batch --stdin failed: code=%d stdout=%q stderr=%q", code, outBuf.String(), errBuf.String())
	}
	callsA, callsB := capA.snapshot(), capB.snapshot()
	if len(callsA) != 1 || len(callsB) != 1 {
		t.Fatalf("expected 1 call per node, got A=%d B=%d", len(callsA), len(callsB))
	}
	if callsA[0].Stdin != broadcastPayload || callsB[0].Stdin != broadcastPayload {
		t.Fatalf("stdin broadcast mismatch: A=%q B=%q want=%q", callsA[0].Stdin, callsB[0].Stdin, broadcastPayload)
	}

	// Without --stdin, batch positional execution must NOT consume host stdin.
	hostInput := bytes.NewReader([]byte("must-not-be-consumed\n"))
	outBuf.Reset()
	errBuf.Reset()
	code = runProcessWithContext(
		context.Background(),
		[]string{"exec", "--nodes", "node-a,node-b", "--", "echo", "hi"},
		hostInput,
		&outBuf,
		&errBuf,
	)
	if code != 0 {
		t.Fatalf("batch positional without --stdin failed: code=%d stderr=%q", code, errBuf.String())
	}
	if hostInput.Len() != len("must-not-be-consumed\n") {
		t.Fatalf("batch positional without --stdin consumed host stdin: remaining=%d", hostInput.Len())
	}
	callsA, callsB = capA.snapshot(), capB.snapshot()
	if callsA[len(callsA)-1].Stdin != "" || callsB[len(callsB)-1].Stdin != "" {
		t.Fatalf("expected empty remote stdin without --stdin, got A=%q B=%q", callsA[len(callsA)-1].Stdin, callsB[len(callsB)-1].Stdin)
	}
}

func TestExecModesE2E_EditTempFileScissorsCancelAndCleanup(t *testing.T) {
	defer goleak.VerifyNone(t)
	_, xopsHome, srvA, _, capA, _, closeSrvs := setupTwoNodeExecModesFixture(t)
	defer closeSrvs()
	env := sys.NewHomeAwareEnv(sys.NewSystemEnv())
	t.Setenv("VISUAL", makeFakeEditorCommand(t))

	// Case 1: shebang + scissors stripping succeeds and cleans temp file.
	t.Setenv(execModesEditorHelperEnv, "shebang-scissors")
	var outBuf, errBuf bytes.Buffer
	app := buildExecModesTestApp(t, env, strings.NewReader(""), &outBuf, &errBuf, true, runFakeSubprocessEditor)
	if code := app.Run(context.Background(), []string{"exec", "--edit", "node-a"}); code != 0 {
		t.Fatalf("exec --edit (shebang) failed: code=%d stdout=%q stderr=%q", code, outBuf.String(), errBuf.String())
	}
	assertEditStageDirEmpty(t, xopsHome)
	calls := capA.snapshot()
	if len(calls) != 1 || !strings.Contains(calls[0].Command, "bash -s") {
		t.Fatalf("expected bash shebang invocation, got %+v", calls)
	}
	if !strings.Contains(calls[0].Stdin, "# user comment\necho from-editor") || strings.Contains(calls[0].Stdin, execrepl.ScissorsLine) {
		t.Fatalf("edited script body mismatch: %q", calls[0].Stdin)
	}

	// Case 2: empty after scissors cancels without dialing.
	dialsBefore := srvA.dialsCount()
	t.Setenv(execModesEditorHelperEnv, "empty-scissors")
	outBuf.Reset()
	errBuf.Reset()
	appEmpty := buildExecModesTestApp(t, env, strings.NewReader(""), &outBuf, &errBuf, true, runFakeSubprocessEditor)
	if code := appEmpty.Run(context.Background(), []string{"exec", "--edit", "node-a"}); code != 130 {
		t.Fatalf("empty --edit expected exit 130, got %d stderr=%q", code, errBuf.String())
	}
	if srvA.dialsCount() != dialsBefore {
		t.Fatalf("empty --edit must not dial remote host: before=%d after=%d", dialsBefore, srvA.dialsCount())
	}
	assertEditStageDirEmpty(t, xopsHome)

	// Case 3: non-zero editor exit cancels without dialing.
	t.Setenv(execModesEditorHelperEnv, "nonzero")
	outBuf.Reset()
	errBuf.Reset()
	appNonZero := buildExecModesTestApp(t, env, strings.NewReader(""), &outBuf, &errBuf, true, runFakeSubprocessEditor)
	if code := appNonZero.Run(context.Background(), []string{"exec", "--edit", "node-a"}); code != 130 {
		t.Fatalf("nonzero --edit expected exit 130, got %d stderr=%q", code, errBuf.String())
	}
	if srvA.dialsCount() != dialsBefore {
		t.Fatalf("nonzero --edit must not dial remote host")
	}
	assertEditStageDirEmpty(t, xopsHome)

	// Case 4: oversize edited file fails closed with ErrLimitExceeded and cleans temp file.
	t.Setenv(execModesEditorHelperEnv, "oversize")
	_, limitErr := editExecScriptWithRunner(
		context.Background(), nil, env, osfs.NewScopedRootFS(), sys.NewCryptoEntropy(),
		cli.ExecEditRequest{Template: "\n" + execrepl.ScissorsLine + "\n", MaxBytes: 64},
		runFakeSubprocessEditor,
	)
	if !errors.Is(limitErr, engine.ErrLimitExceeded) {
		t.Fatalf("oversize edit expected ErrLimitExceeded, got %v", limitErr)
	}
	assertEditStageDirEmpty(t, xopsHome)
}

func TestExecModesE2E_PromptMultilineHeredocAndInterrupt(t *testing.T) {
	defer goleak.VerifyNone(t)
	_, _, srvA, _, capA, _, closeSrvs := setupTwoNodeExecModesFixture(t)
	defer closeSrvs()
	env := sys.NewHomeAwareEnv(sys.NewSystemEnv())

	// Non-TTY --prompt fails closed without dialing.
	var outBuf, errBuf bytes.Buffer
	appNoTTY := buildExecModesTestApp(t, env, strings.NewReader("echo hi\n"), &outBuf, &errBuf, false, nil)
	if code := appNoTTY.Run(context.Background(), []string{"exec", "--prompt", "node-a"}); code == 0 {
		t.Fatalf("non-TTY --prompt must fail closed")
	}
	if srvA.dialsCount() != 0 {
		t.Fatalf("non-TTY --prompt must not dial, dials=%d", srvA.dialsCount())
	}

	// Multiline heredoc script via --prompt.
	heredoc := "cat <<'EOF' >> /etc/hosts\n10.10.1.101 web-01\nEOF\n"
	outBuf.Reset()
	errBuf.Reset()
	appTTY := buildExecModesTestApp(t, env, strings.NewReader(heredoc), &outBuf, &errBuf, true, nil)
	if code := appTTY.Run(context.Background(), []string{"exec", "--prompt", "--dialect", "posix", "node-a"}); code != 0 {
		t.Fatalf("exec --prompt failed: code=%d stdout=%q stderr=%q", code, outBuf.String(), errBuf.String())
	}
	calls := capA.snapshot()
	if len(calls) != 1 || !strings.Contains(calls[0].Stdin, "10.10.1.101 web-01") {
		t.Fatalf("prompt heredoc script mismatch: %+v", calls)
	}

	// Verify InterruptCh cancellation cleanly cancels execrepl.ReadPromptScript.
	intCh := make(chan struct{}, 1)
	pr, pw := io.Pipe()
	t.Cleanup(func() {
		_ = pr.Close()
		_ = pw.Close()
	})
	readStarted := make(chan struct{})
	var notifyOnce sync.Once
	inReader := &notifyFirstReadReader{
		r: pr,
		onRead: func() {
			notifyOnce.Do(func() { close(readStarted) })
		},
	}
	term, err := sys.NewStreamTerminal(sys.StreamTerminalSpec{
		In:           inReader,
		Out:          io.Discard,
		Interactive:  true,
		SizeFn:       func() (ports.TerminalSize, error) { return ports.NewTerminalSize(80, 24) },
		UnblockInput: func() { _ = pw.Close() },
	})
	if err != nil {
		t.Fatalf("NewStreamTerminal: %v", err)
	}
	rawTerm := newExecREPLRawTerminalAdapter(term, inReader, io.Discard)
	type promptRes struct {
		canceled bool
		err      error
	}
	resCh := make(chan promptRes, 1)
	testCtx, cancelTest := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelTest()
	var got promptRes
	if nErr := conc.RunScoped(testCtx, func(scopeCtx context.Context, n *conc.Nursery) error {
		if gErr := n.Go(func(wCtx context.Context) error {
			_, c, rErr := execrepl.ReadPromptScript(wCtx, execrepl.PromptConfig{
				Stdin:       inReader,
				PromptOut:   io.Discard,
				RawTerminal: rawTerm,
				MaxBytes:    1024,
				InterruptCh: intCh,
			})
			resCh <- promptRes{canceled: c, err: rErr}
			return nil
		}); gErr != nil {
			return gErr
		}
		select {
		case <-readStarted:
		case <-scopeCtx.Done():
			return scopeCtx.Err()
		case <-time.After(3 * time.Second):
			return errors.New("timed out waiting for ReadPromptScript to start reading")
		}
		intCh <- struct{}{}
		select {
		case got = <-resCh:
			return nil
		case <-scopeCtx.Done():
			return scopeCtx.Err()
		case <-time.After(3 * time.Second):
			return errors.New("timed out waiting for ReadPromptScript InterruptCh cancel")
		}
	}); nErr != nil {
		t.Fatalf("conc.RunScoped: %v", nErr)
	}
	if got.err != nil || !got.canceled {
		t.Fatalf("expected clean interrupt cancel, got canceled=%v err=%v", got.canceled, got.err)
	}
}

func TestExecModesE2E_REPLSingleAndBatchWarmReuseAndMetaCommands(t *testing.T) {
	defer goleak.VerifyNone(t)
	_, xopsHome, srvA, srvB, capA, capB, closeSrvs := setupTwoNodeExecModesFixture(t)
	defer closeSrvs()
	env := sys.NewHomeAwareEnv(sys.NewSystemEnv())
	t.Setenv("VISUAL", makeFakeEditorCommand(t))
	t.Setenv(execModesEditorHelperEnv, "plain-script")

	replScript := strings.Join([]string{
		"echo first",
		"cat <<'EOF' >> /tmp/hosts",
		"10.0.0.1 node1",
		"EOF",
		`:argv grep -E "overlay|br_netfilter" file`,
		":mode script",
		"echo as-script",
		":mode auto",
		":quit",
	}, "\n") + "\n"

	var outBuf, errBuf bytes.Buffer
	appSingle := buildExecModesTestApp(t, env, strings.NewReader(replScript), &outBuf, &errBuf, false, runFakeSubprocessEditor)
	if code := appSingle.Run(context.Background(), []string{"exec", "--repl", "--dialect", "posix", "node-a"}); code != 0 {
		t.Fatalf("single --repl failed: code=%d stdout=%q stderr=%q", code, outBuf.String(), errBuf.String())
	}
	if srvA.dialsCount() != 1 {
		t.Fatalf("single --repl must reuse warm SSH connection, dials=%d", srvA.dialsCount())
	}
	callsA := capA.snapshot()
	if len(callsA) != 4 {
		t.Fatalf("single --repl expected 4 remote executions, got %d (%+v)", len(callsA), callsA)
	}
	if !strings.Contains(callsA[1].Stdin, "10.0.0.1 node1") {
		t.Fatalf("REPL heredoc stdin mismatch: %+v", callsA[1])
	}
	if !strings.Contains(callsA[2].Command, "overlay|br_netfilter") || !strings.Contains(callsA[2].Command, "sh -c") {
		t.Fatalf("REPL :argv quoting mismatch: %+v", callsA[2])
	}
	if !strings.Contains(callsA[3].Stdin, "echo as-script") {
		t.Fatalf("REPL :mode script mismatch: %+v", callsA[3])
	}

	// Non-TTY piped :edit must fail closed with non-zero exit without invoking the editor.
	outBuf.Reset()
	errBuf.Reset()
	appPipedEdit := buildExecModesTestApp(t, env, strings.NewReader(":edit\n:quit\n"), &outBuf, &errBuf, false, runFakeSubprocessEditor)
	if code := appPipedEdit.Run(context.Background(), []string{"exec", "--repl", "--dialect", "posix", "node-a"}); code == 0 {
		t.Fatalf("piped non-TTY :edit must fail closed with non-zero exit, stdout=%q stderr=%q", outBuf.String(), errBuf.String())
	}
	assertEditStageDirEmpty(t, xopsHome)

	// Interactive TTY REPL :edit launches the editor, runs the saved script, and cleans up edit-tmp.
	var editedExecuted []string
	editInBuf := bytes.NewBufferString(":edit\r:quit\r")
	var editOutBuf, editErrBuf bytes.Buffer
	editTerm, tErr := sys.NewStreamTerminal(sys.StreamTerminalSpec{
		In:          editInBuf,
		Out:         &editOutBuf,
		Interactive: true,
		SizeFn:      func() (ports.TerminalSize, error) { return ports.NewTerminalSize(100, 30) },
	})
	if tErr != nil {
		t.Fatalf("NewStreamTerminal: %v", tErr)
	}
	editRawTerm := newExecREPLRawTerminalAdapter(editTerm, editInBuf, &editOutBuf)
	editReq := cli.ExecREPLRequest{
		TargetLabel: "node-a",
		NoHistory:   true,
		MaxBytes:    4096,
		EditScript: func(editCtx context.Context, initialDraft string) (string, bool, error) {
			tmpl := execrepl.BuildEditTemplate(initialDraft, []string{"test hint"})
			raw, eErr := editExecScriptWithRunner(editCtx, nil, env, osfs.NewScopedRootFS(), sys.NewCryptoEntropy(), cli.ExecEditRequest{
				Template: tmpl,
				MaxBytes: 4096,
			}, runFakeSubprocessEditor)
			if eErr != nil {
				return "", false, eErr
			}
			script, ok := execrepl.ExtractEditedScript(string(raw))
			return script, ok, nil
		},
		Execute: func(_ context.Context, sub execrepl.Submission) error {
			editedExecuted = append(editedExecuted, sub.Text)
			return nil
		},
		Stdin:  editInBuf,
		Stdout: &editOutBuf,
		Stderr: &editErrBuf,
	}
	if rErr := runExecREPLWithAdapters(context.Background(), nil, osfs.NewScopedRootFS(), env, editReq, editRawTerm, true, true, false); rErr != nil {
		t.Fatalf("interactive REPL :edit failed: %v stderr=%q", rErr, editErrBuf.String())
	}
	assertEditStageDirEmpty(t, xopsHome)
	if len(editedExecuted) != 1 || !strings.Contains(editedExecuted[0], "echo edited-in-repl") {
		t.Fatalf("interactive REPL :edit executed = %#v, want [echo edited-in-repl...]", editedExecuted)
	}

	// Batch --repl with :targets, :stream on, and warm reuse on both nodes.
	dialsABefore := srvA.dialsCount()
	batchScript := ":targets\n:stream on\necho batch-one\necho batch-two\n:quit\n"
	outBuf.Reset()
	errBuf.Reset()
	appBatch := buildExecModesTestApp(t, env, strings.NewReader(batchScript), &outBuf, &errBuf, false, runFakeSubprocessEditor)
	if code := appBatch.Run(context.Background(), []string{"exec", "--repl", "--dialect", "posix", "--nodes", "node-a,node-b"}); code != 0 {
		t.Fatalf("batch --repl failed: code=%d stdout=%q stderr=%q", code, outBuf.String(), errBuf.String())
	}
	if srvA.dialsCount() != dialsABefore+1 || srvB.dialsCount() != 1 {
		t.Fatalf("batch --repl must reuse 1 warm connection per node: A=%d(before %d) B=%d", srvA.dialsCount(), dialsABefore, srvB.dialsCount())
	}
	if len(capB.snapshot()) != 2 {
		t.Fatalf("node-b expected 2 batch REPL executions, got %d", len(capB.snapshot()))
	}
}

func TestExecModesE2E_REPLHistoryPersistenceNoHistoryAndInterrupt(t *testing.T) {
	defer goleak.VerifyNone(t)
	homeDir, _ := setupIsolatedRootEnv(t)
	env := sys.NewHomeAwareEnv(sys.NewSystemEnv())
	scopedFS := osfs.NewScopedRootFS()

	runInteractiveSession := func(input string, noHistory bool) []string {
		t.Helper()
		var executed []string
		inBuf := bytes.NewBufferString(input)
		var outBuf, errBuf bytes.Buffer
		term, err := sys.NewStreamTerminal(sys.StreamTerminalSpec{
			In:          inBuf,
			Out:         &outBuf,
			Interactive: true,
			SizeFn:      func() (ports.TerminalSize, error) { return ports.NewTerminalSize(100, 30) },
		})
		if err != nil {
			t.Fatalf("NewStreamTerminal: %v", err)
		}
		rawTerm := newExecREPLRawTerminalAdapter(term, inBuf, &outBuf)
		req := cli.ExecREPLRequest{
			TargetLabel: "node-a",
			NoHistory:   noHistory,
			MaxBytes:    4096,
			Execute: func(_ context.Context, sub execrepl.Submission) error {
				executed = append(executed, sub.Text)
				return nil
			},
			Stdin:  inBuf,
			Stdout: &outBuf,
			Stderr: &errBuf,
		}
		if err := runExecREPLWithAdapters(context.Background(), nil, scopedFS, env, req, rawTerm, true, true, false); err != nil {
			t.Fatalf("runExecREPLWithAdapters failed: %v", err)
		}
		return executed
	}

	got1 := runInteractiveSession("echo persisted-one\r:quit\r", false)
	if !slices.Equal(got1, []string{"echo persisted-one"}) {
		t.Fatalf("session 1 executed = %#v", got1)
	}
	histPath := filepath.Join(filepath.FromSlash(homeDir.String()), execHomeHistoryFileName)
	rawHist, err := os.ReadFile(histPath)
	if err != nil || !strings.Contains(string(rawHist), "echo persisted-one") {
		t.Fatalf("expected persisted history at %s, err=%v content=%q", histPath, err, string(rawHist))
	}

	// Session 2 recalls persisted history via Up-arrow.
	got2 := runInteractiveSession("\x1b[A\r:quit\r", false)
	if !slices.Equal(got2, []string{"echo persisted-one"}) {
		t.Fatalf("session 2 Up-arrow recall executed = %#v, want [echo persisted-one]", got2)
	}

	// Session 3 with --no-history does not persist new lines.
	got3 := runInteractiveSession("echo secret-no-save\r:quit\r", true)
	if !slices.Equal(got3, []string{"echo secret-no-save"}) {
		t.Fatalf("session 3 executed = %#v", got3)
	}
	rawHistAfter, err := os.ReadFile(histPath)
	if err != nil || strings.Contains(string(rawHistAfter), "secret-no-save") {
		t.Fatalf("--no-history must not write to %s: err=%v content=%q", histPath, err, string(rawHistAfter))
	}

	// Verify live sigIntRouter cancels an active REPL command via execrepl.executeSubmission without killing the REPL.
	assertREPLLiveRouterInterruptKeepsSessionAlive(t, scopedFS, env)
}

func assertREPLLiveRouterInterruptKeepsSessionAlive(t *testing.T, scopedFS ports.ScopedRootFS, env ports.EnvPort) {
	t.Helper()
	intSigCh := make(chan os.Signal, 4)
	started := make(chan struct{})
	var ran []string
	var replErr error
	code := runWithInterruptChannel(context.Background(), intSigCh, func(rootCtx context.Context, router *sigIntRouter) int {
		inBuf := bytes.NewBufferString("sleep 60\recho survived-interrupt\r:quit\r")
		var outBuf, errBuf bytes.Buffer
		term, tErr := sys.NewStreamTerminal(sys.StreamTerminalSpec{
			In:          inBuf,
			Out:         &outBuf,
			Interactive: true,
			SizeFn:      func() (ports.TerminalSize, error) { return ports.NewTerminalSize(100, 30) },
		})
		if tErr != nil {
			t.Errorf("NewStreamTerminal: %v", tErr)
			return 1
		}
		rawTerm := newExecREPLRawTerminalAdapter(term, inBuf, &outBuf)
		testCtx, cancelTest := context.WithTimeout(rootCtx, 10*time.Second)
		defer cancelTest()
		if nErr := conc.RunScoped(testCtx, func(scopeCtx context.Context, n *conc.Nursery) error {
			if gErr := n.Go(func(wCtx context.Context) error {
				select {
				case <-started:
				case <-wCtx.Done():
					return wCtx.Err()
				}
				intSigCh <- os.Interrupt
				return nil
			}); gErr != nil {
				return gErr
			}
			replErr = runExecREPLWithAdapters(scopeCtx, router, scopedFS, env, cli.ExecREPLRequest{
				TargetLabel: "node-a",
				NoHistory:   true,
				MaxBytes:    4096,
				Execute: func(cmdCtx context.Context, sub execrepl.Submission) error {
					ran = append(ran, sub.Text)
					if sub.Text == "sleep 60" {
						close(started)
						<-cmdCtx.Done()
						return cmdCtx.Err()
					}
					return nil
				},
				Stdin:  inBuf,
				Stdout: &outBuf,
				Stderr: &errBuf,
			}, rawTerm, true, true, false)
			return nil
		}); nErr != nil {
			t.Errorf("conc.RunScoped: %v", nErr)
			return 1
		}
		return 0
	})
	if code != 0 || replErr != nil {
		t.Fatalf("interrupted command must keep REPL alive, got code=%d err=%v", code, replErr)
	}
	if !slices.Equal(ran, []string{"sleep 60", "echo survived-interrupt"}) {
		t.Fatalf("ran = %#v, want [sleep 60, echo survived-interrupt]", ran)
	}
}

func TestExecModesE2E_LiveSigIntRouterThroughRunProcessWithSignals(t *testing.T) {
	defer goleak.VerifyNone(t)
	homeDir, xopsHome := setupIsolatedRootEnv(t)
	signer, keyPEM := generateGracefulEd25519Key(t)
	keyPath := spWriteTestKey(t, homeDir, "id_live_router", keyPEM)

	cmdStarted := make(chan struct{})
	var startOnce sync.Once
	capLog := &execModesCapture{}
	srv := startSPSSHServer(t, signer.PublicKey(), func(ctx context.Context, ch ssh.Channel, rec spExecRecord) {
		stdinBytes, _ := io.ReadAll(ch)
		capLog.add(rec.Command, string(stdinBytes))
		if strings.Contains(rec.Command, "block-until-sigint") {
			startOnce.Do(func() { close(cmdStarted) })
			<-ctx.Done()
			spSendExitStatus(ch, 130)
			return
		}
		_, _ = io.WriteString(ch, "OK:"+rec.Command+"\n")
		spSendExitStatus(ch, 0)
	})
	defer srv.Close()

	cfgYAML := fmt.Sprintf(`version: 2
options:
  strict_host_key_checking: accept-new
inventory:
  identities:
    id-exec:
      user: deploy
      auth:
        kind: private_key
        key_paths: [%q]
  hosts:
    h-a:
      address: 127.0.0.1
      port: %s
  nodes:
    node-a:
      host: h-a
      identity: id-exec
`, filepath.ToSlash(keyPath), srv.port)
	writeConfigYAML(t, xopsHome, cfgYAML)

	// 1. Clean run through runWithInterruptChannel -> runProcessWithSignals -> App.Run -> runExecREPLHook.
	intSigCh := make(chan os.Signal, 2)
	var outBuf, errBuf bytes.Buffer
	code := runWithInterruptChannel(context.Background(), intSigCh, func(rootCtx context.Context, router *sigIntRouter) int {
		return runProcessWithSignals(
			rootCtx,
			router,
			[]string{"exec", "--repl", "--dialect", "posix", "node-a"},
			strings.NewReader("echo via-live-router\n:quit\n"),
			&outBuf,
			&errBuf,
		)
	})
	if code != 0 {
		t.Fatalf("live router REPL clean run failed: code=%d stdout=%q stderr=%q", code, outBuf.String(), errBuf.String())
	}
	if !strings.Contains(outBuf.String(), "echo via-live-router") {
		t.Fatalf("live router REPL output mismatch: %q", outBuf.String())
	}

	// 2. Live SIGINT delivered via runWithInterruptChannel cancels in-flight remote command and maps exit to 130.
	intSigCh2 := make(chan os.Signal, 2)
	outBuf.Reset()
	errBuf.Reset()
	var sigCode int
	testCtx, cancelTest := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelTest()
	if nErr := conc.RunScoped(testCtx, func(scopeCtx context.Context, n *conc.Nursery) error {
		if gErr := n.Go(func(wCtx context.Context) error {
			select {
			case <-cmdStarted:
			case <-wCtx.Done():
				return wCtx.Err()
			}
			intSigCh2 <- os.Interrupt
			return nil
		}); gErr != nil {
			return gErr
		}
		sigCode = runWithInterruptChannel(scopeCtx, intSigCh2, func(rootCtx context.Context, router *sigIntRouter) int {
			return runProcessWithSignals(
				rootCtx,
				router,
				[]string{"exec", "--repl", "--dialect", "posix", "node-a"},
				strings.NewReader("block-until-sigint\necho never\n"),
				&outBuf,
				&errBuf,
			)
		})
		return nil
	}); nErr != nil {
		t.Fatalf("conc.RunScoped: %v", nErr)
	}
	if sigCode != exitCodeSIGINT {
		t.Fatalf("live SIGINT through runProcessWithSignals exit=%d, want %d (stderr=%q)", sigCode, exitCodeSIGINT, errBuf.String())
	}
}
