package main

import (
	"context"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"math"
	"os"
	"strings"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	"github.com/wentf9/xops-cli/core/engine"
	"github.com/wentf9/xops-cli/core/osfs"
	"github.com/wentf9/xops-cli/core/ports"
	"github.com/wentf9/xops-cli/internal/entry/cli"
	"github.com/wentf9/xops-cli/internal/entry/execrepl"
	"github.com/wentf9/xops-cli/internal/entry/sftpshell"
	"github.com/wentf9/xops-cli/internal/host/pathwire"
	"github.com/wentf9/xops-cli/internal/host/sys"
	"github.com/wentf9/xops-cli/internal/i18n"
)

const (
	defaultExecEditMaxBytes          int64       = 1 << 20
	execEditTemplateHeadroomBytes    int64       = 4096
	execEditMaxTemplateHeadroomBytes int64       = 64 << 10
	execEditMaxCRLFHeadroomBytes     int64       = 1 << 20
	execEditStageDirName                         = "edit-tmp"
	execEditScriptFileName                       = "script.sh"
	execEditDirPerm                  fs.FileMode = 0o700
	execEditFilePerm                 fs.FileMode = 0o600
	execEditRandBytes                            = 8
	execHomeHistoryFileName                      = ".xops_exec_history"
	execStateHistoryFileName                     = "exec_history"
	execHistoryMaxLines                          = 500
)

var (
	_ execrepl.RawTerminal  = (*execREPLRawTerminalAdapter)(nil)
	_ execrepl.HistoryStore = (*sftpHistoryStoreAdapter)(nil)
)

type execEditorRunFunc func(
	ctx context.Context,
	proc *sys.SystemProcess,
	env ports.EnvPort,
	stdin io.Reader,
	stdout, stderr io.Writer,
	filePath string,
) error

func editExecScriptHook(ctx context.Context, sigRouter *sigIntRouter, env ports.EnvPort, req cli.ExecEditRequest) ([]byte, error) {
	return editExecScriptWithRunner(ctx, sigRouter, env, osfs.NewScopedRootFS(), sys.NewCryptoEntropy(), req, sys.RunEditorInteractive)
}

func editExecScriptWithRunner(
	ctx context.Context,
	sigRouter *sigIntRouter,
	env ports.EnvPort,
	scopedFS ports.ScopedRootFS,
	entropy ports.Entropy,
	req cli.ExecEditRequest,
	runEditor execEditorRunFunc,
) ([]byte, error) {
	if ctx == nil {
		return nil, ports.ErrNilContext
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if env == nil || scopedFS == nil || entropy == nil || runEditor == nil {
		return nil, ports.ErrInvalidArgument
	}
	maxBytes := req.MaxBytes
	if maxBytes <= 0 {
		maxBytes = defaultExecEditMaxBytes
	}
	limits, err := ports.NewReadLimits(execEditReadLimit(maxBytes, req.Template))
	if err != nil {
		return nil, mapExecPortsErr(err)
	}
	stageDir, err := resolveExecEditStageDir(env)
	if err != nil {
		return nil, err
	}
	if err := scopedFS.EnsureRoot(stageDir, execEditDirPerm); err != nil {
		return nil, mapExecEditStageErr(err, stageDir)
	}
	if err := tightenExecEditStageDir(scopedFS, stageDir); err != nil {
		return nil, mapExecEditStageErr(err, stageDir)
	}
	flavor := ports.LocalPathFlavorOf(scopedFS)
	sessionDir, scriptDest, err := nextExecEditSessionPaths(entropy, flavor)
	if err != nil {
		return nil, mapExecPortsErr(err)
	}
	fullPath := pathwire.JoinLocalDirDestString(stageDir, scriptDest)

	var edited []byte
	var editorErr bool
	runErr := scopedFS.WithRoot(stageDir, func(root ports.RootHandle) error {
		raw, isEdErr, err := runExecEditSession(
			ctx, sigRouter, env, root, flavor, stageDir, sessionDir, scriptDest, fullPath, limits, req, runEditor,
		)
		editorErr = isEdErr
		if err != nil {
			return err
		}
		edited = raw
		return nil
	})
	if runErr != nil {
		if editorErr {
			return nil, mapExecPortsErr(runErr)
		}
		return nil, mapExecEditStageErr(runErr, stageDir)
	}
	return edited, nil
}

func runExecEditSession(
	ctx context.Context,
	sigRouter *sigIntRouter,
	env ports.EnvPort,
	//xops:borrowed
	root ports.RootHandle,
	flavor pathalg.LocalPathFlavor,
	stageDir pathalg.LocalDir,
	sessionDir, scriptDest pathalg.LocalRootedDest,
	fullPath string,
	limits ports.ReadLimits,
	req cli.ExecEditRequest,
	runEditor execEditorRunFunc,
) ([]byte, bool, error) {
	if err := root.MkdirAll(sessionDir, execEditDirPerm); err != nil {
		return nil, false, mapExecEditStageErr(err, stageDir)
	}
	defer cleanupExecEditSessionDir(root, flavor, sessionDir)
	if err := createExecEditTempFile(root, scriptDest, req.Template); err != nil {
		return nil, false, mapExecEditStageErr(err, stageDir)
	}
	if err := runEditorWithSignalPause(ctx, sigRouter, env, req, fullPath, runEditor); err != nil {
		return nil, true, err
	}
	if err := ctx.Err(); err != nil {
		return nil, true, err
	}
	raw, rErr := root.ReadAllBounded(scriptDest, limits)
	if rErr != nil {
		if errors.Is(rErr, ports.ErrNotFound) {
			return nil, false, engine.ErrInteractionCanceled
		}
		return nil, false, rErr
	}
	return raw, false, nil
}

func execEditReadLimit(maxBytes int64, tmpl string) int64 {
	footerHeadroom := execEditTemplateHeadroomBytes
	if footerLen := execEditTemplateFooterBytes(tmpl); footerLen > footerHeadroom {
		footerHeadroom = min(footerLen, execEditMaxTemplateHeadroomBytes)
	}
	// Reserve bounded CRLF expansion headroom for the script body as well as the
	// scissors footer; invokeExecEditor enforces maxBytes after CRLF normalization.
	bodyCRLFHeadroom := min(max(maxBytes, 0), execEditMaxCRLFHeadroomBytes)
	headroom := bodyCRLFHeadroom + footerHeadroom
	if maxBytes > math.MaxInt64-headroom {
		return math.MaxInt64
	}
	return maxBytes + headroom
}

func execEditTemplateFooterBytes(tmpl string) int64 {
	if tmpl == "" {
		return 0
	}
	idx := strings.Index(tmpl, execrepl.ScissorsLine)
	if idx < 0 {
		return 0
	}
	footer := tmpl[idx:]
	// Account for CRLF expansion (+1 per LF) and optional UTF-8 BOM (3 bytes) on editor save.
	return int64(len(footer)) + int64(strings.Count(footer, "\n")) + 3
}

func tightenExecEditStageDir(scopedFS ports.ScopedRootFS, stageDir pathalg.LocalDir) error {
	tightener, ok := scopedFS.(ports.PermissionTightener)
	if !ok || tightener == nil {
		return nil
	}
	return tightener.TightenOwnerOnly(stageDir, algebraic.None[pathalg.LocalRootedDest]())
}

func runEditorWithSignalPause(
	ctx context.Context,
	sigRouter *sigIntRouter,
	env ports.EnvPort,
	req cli.ExecEditRequest,
	fullPath string,
	runEditor execEditorRunFunc,
) error {
	resume := sigRouter.PauseInterrupts()
	defer resume()
	return runEditor(ctx, sys.NewSystemProcess(), env, req.Stdin, req.Stdout, req.Stderr, fullPath)
}

func resolveExecEditStageDir(env ports.EnvPort) (pathalg.LocalDir, error) {
	homeDir, stateDir, _, err := resolveHostDirs(env)
	if err != nil {
		return algebraic.Zero[pathalg.LocalDir](), err
	}
	if stateDir.IsValid() {
		return stateDir.JoinComponent(execEditStageDirName)
	}
	if homeDir.IsValid() {
		fallback, jErr := homeDir.JoinComponent(defaultStateDirName)
		if jErr != nil {
			return algebraic.Zero[pathalg.LocalDir](), jErr
		}
		return fallback.JoinComponent(execEditStageDirName)
	}
	return algebraic.Zero[pathalg.LocalDir](), ports.ErrInvalidArgument
}

func nextExecEditSessionPaths(entropy ports.Entropy, flavor pathalg.LocalPathFlavor) (sessionDir, scriptDest pathalg.LocalRootedDest, err error) {
	var raw [execEditRandBytes]byte
	if _, err := io.ReadFull(entropy, raw[:]); err != nil {
		return algebraic.Zero[pathalg.LocalRootedDest](), algebraic.Zero[pathalg.LocalRootedDest](), err
	}
	if raw == ([execEditRandBytes]byte{}) {
		return algebraic.Zero[pathalg.LocalRootedDest](), algebraic.Zero[pathalg.LocalRootedDest](), domi18n.EF(ports.ErrInvalidArgument, domi18n.KeyCommonZeroEntropy)
	}
	dirName := "s-" + hex.EncodeToString(raw[:])
	sessionDir, err = pathalg.ParseLocalRootedDestFor(dirName, flavor)
	if err != nil {
		return algebraic.Zero[pathalg.LocalRootedDest](), algebraic.Zero[pathalg.LocalRootedDest](), err
	}
	scriptDest, err = pathalg.ParseLocalRootedDestFor(dirName+"/"+execEditScriptFileName, flavor)
	if err != nil {
		return algebraic.Zero[pathalg.LocalRootedDest](), algebraic.Zero[pathalg.LocalRootedDest](), err
	}
	return sessionDir, scriptDest, nil
}

func cleanupExecEditSessionDir(
	//xops:borrowed
	root ports.RootHandle,
	flavor pathalg.LocalPathFlavor,
	sessionDir pathalg.LocalRootedDest,
) {
	entries, err := root.ReadDir(algebraic.Some(sessionDir))
	if err == nil {
		for _, entry := range entries {
			// Unlink both regular files and symlinks (e.g. Emacs .#script.sh interlock
			// symlinks); os.Root.Remove unlinks symlinks directly without following them.
			if !entry.IsRegular() && !entry.IsSymlink() {
				continue
			}
			childDest, pErr := pathalg.ParseLocalRootedDestFor(sessionDir.String()+"/"+entry.Name(), flavor)
			if pErr != nil {
				continue
			}
			_ = root.Remove(childDest)
		}
	}
	_ = root.Remove(sessionDir)
}

func createExecEditTempFile(
	//xops:borrowed
	root ports.RootHandle,
	dest pathalg.LocalRootedDest,
	tmpl string,
) error {
	return root.CreateExclusive(dest, execEditFilePerm, func(w io.Writer) error {
		n, err := io.WriteString(w, tmpl)
		if err == nil && n != len(tmpl) {
			return io.ErrShortWrite
		}
		return err
	})
}

func mapExecEditStageErr(err error, stageDir pathalg.LocalDir) error {
	if err == nil {
		return nil
	}
	if isExecEditNotFoundErr(err) {
		// Break any NotFound sentinel/MessageID chain from stage-dir setup so CLI
		// error mapping does not misreport filesystem errors as "no editor found".
		return i18n.E(
			i18n.KeyCmdInvalidDirPath,
			i18n.Str("target", execEditStageDirName),
			i18n.BoundStr("path", stageDir.String()),
		)
	}
	return mapExecPortsErr(err)
}

func isExecEditNotFoundErr(err error) bool {
	return errors.Is(err, ports.ErrNotFound) ||
		errors.Is(err, engine.ErrNotFound) ||
		domi18n.HasErrorID(err, domi18n.KeyPortsNotFound) ||
		domi18n.HasErrorID(err, domi18n.KeyCommonNotFound)
}

func mapExecPortsErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, ports.ErrLimitExceeded) && !errors.Is(err, engine.ErrLimitExceeded) {
		return domi18n.WrapSentinel(engine.ErrLimitExceeded, err)
	}
	if errors.Is(err, ports.ErrInteractionUnavailable) && !errors.Is(err, engine.ErrInteractionUnavailable) {
		return domi18n.WrapSentinel(engine.ErrInteractionUnavailable, err)
	}
	if errors.Is(err, ports.ErrInteractionCanceled) && !errors.Is(err, engine.ErrInteractionCanceled) {
		return domi18n.WrapSentinel(engine.ErrInteractionCanceled, err)
	}
	return mapPortsErr(err)
}

func readExecPromptHook(
	ctx context.Context,
	sigRouter *sigIntRouter,
	req cli.ExecPromptRequest,
) (script string, canceled bool, err error) {
	if ctx == nil {
		return "", false, ports.ErrNilContext
	}
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	promptOutTTY := sys.IsStreamTTY(req.PromptOut)
	term, err := buildExecModeTerminal(req.Stdin, req.PromptOut)
	if err != nil {
		return "", false, err
	}
	uiOut, suppressOut := resolveExecPromptUIOut(req.PromptOut, promptOutTTY, isInputTTYPort(term))
	rawTerm := newExecREPLRawTerminalAdapter(term, req.Stdin, uiOut)
	var interruptCh <-chan struct{}
	if rawTerm.IsTTY() && sigRouter != nil {
		var release func()
		interruptCh, release = sigRouter.AcquireInterruptChannel()
		defer release()
	}
	cfg := execrepl.PromptConfig{
		Stdin:          req.Stdin,
		PromptOut:      uiOut,
		RawTerminal:    rawTerm,
		Style:          req.Style,
		Localizer:      req.Localizer,
		Banner:         req.Banner,
		LinePrompt:     req.LinePrompt,
		MaxBytes:       clampExecReplMaxBytes(req.MaxBytes),
		SuppressOutput: suppressOut,
		InterruptCh:    interruptCh,
	}
	return execrepl.ReadPromptScript(ctx, cfg)
}

func resolveExecPromptUIOut(promptOut io.Writer, promptOutTTY, inputTTY bool) (io.Writer, bool) {
	if promptOut == nil {
		return io.Discard, true
	}
	if !promptOutTTY && inputTTY {
		return io.Discard, true
	}
	return promptOut, false
}

func runExecREPLHook(
	ctx context.Context,
	sigRouter *sigIntRouter,
	env ports.EnvPort,
	req cli.ExecREPLRequest,
) error {
	if ctx == nil {
		return ports.ErrNilContext
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	stdoutTTY := sys.IsStreamTTY(req.Stdout)
	stderrTTY := sys.IsStreamTTY(req.Stderr)
	rawOut, suppressEditOut := resolveSFTPRawTermOut(req.Stdout, req.Stderr, stdoutTTY, stderrTTY)
	term, err := buildExecModeTerminal(req.Stdin, rawOut)
	if err != nil {
		return err
	}
	rawTerm := newExecREPLRawTerminalAdapter(term, req.Stdin, rawOut)
	return runExecREPLWithAdapters(ctx, sigRouter, osfs.NewScopedRootFS(), env, req, rawTerm, stdoutTTY, stderrTTY, suppressEditOut)
}

func runExecREPLWithAdapters(
	ctx context.Context,
	sigRouter *sigIntRouter,
	scopedFS ports.ScopedRootFS,
	env ports.EnvPort,
	req cli.ExecREPLRequest,
	rawTerm execrepl.RawTerminal,
	stdoutTTY, stderrTTY, suppressEditOut bool,
) error {
	var interruptCh <-chan struct{}
	if rawTerm != nil && rawTerm.IsTTY() && sigRouter != nil {
		var release func()
		interruptCh, release = sigRouter.AcquireInterruptChannel()
		defer release()
	}
	maxBytes := clampExecReplMaxBytes(req.MaxBytes)
	return execrepl.Run(ctx, execrepl.Config{
		TargetLabel:        req.TargetLabel,
		TargetsSummary:     req.TargetsSummary,
		Privileged:         req.Privileged,
		IsBatch:            req.IsBatch,
		InitialStream:      req.StreamEnabled,
		InitialMode:        execrepl.SubmitAuto,
		Stdin:              req.Stdin,
		Stdout:             req.Stdout,
		Stderr:             req.Stderr,
		RawTerminal:        rawTerm,
		StdoutIsTTY:        stdoutTTY,
		StderrIsTTY:        stderrTTY,
		StdoutStyle:        req.StdoutStyle,
		StderrStyle:        req.StderrStyle,
		SuppressEditOutput: suppressEditOut,
		HistoryStore:       newExecREPLHistoryStore(scopedFS, env, req.NoHistory),
		NoHistory:          req.NoHistory,
		BatchStopOnError:   req.BatchStopOnError || rawTerm == nil || !rawTerm.IsTTY(),
		MaxLineBytes:       maxBytes,
		MaxScriptBytes:     maxBytes,
		EditScript:         req.EditScript,
		Execute:            req.Execute,
		InterruptCh:        interruptCh,
		Localizer:          req.Localizer,
		Text:               req.Messages,
	})
}

func buildExecModeTerminal(stdin io.Reader, out io.Writer) (ports.TerminalPort, error) {
	inFile, inOK := stdin.(*os.File)
	outFile, outOK := sys.UnwrapFileWriter(out)
	if inOK && inFile != nil {
		if outOK && outFile != nil && sys.IsStreamTTY(outFile) {
			if inFile == os.Stdin && outFile == os.Stdout {
				return sys.NewSystemTerminal(), nil
			}
			return sys.NewFileTerminal(inFile, outFile)
		}
		if sys.IsStreamTTY(inFile) {
			return sys.NewInputOnlyFileTerminal(inFile), nil
		}
		if outOK && outFile != nil {
			if inFile == os.Stdin && outFile == os.Stdout {
				return sys.NewSystemTerminal(), nil
			}
			return sys.NewFileTerminal(inFile, outFile)
		}
	}
	if out == nil {
		out = io.Discard
	}
	return sys.NewStreamTerminal(sys.StreamTerminalSpec{
		In:          stdin,
		Out:         out,
		Interactive: false,
	})
}

func isInputTTYPort(term ports.TerminalPort) bool {
	if term == nil {
		return false
	}
	if p, ok := term.(inputTTYProber); ok {
		return p.IsInputTTY()
	}
	return term.IsInteractive()
}

func newExecREPLHistoryStore(scopedFS ports.ScopedRootFS, env ports.EnvPort, noHistory bool) execrepl.HistoryStore {
	if noHistory || scopedFS == nil || env == nil {
		return nil
	}
	homeDir, stateDir, _, err := resolveHostDirs(env)
	if err != nil {
		return nil
	}
	rootDir := homeDir
	fileName := execHomeHistoryFileName
	if !rootDir.IsValid() {
		rootDir = stateDir
		fileName = execStateHistoryFileName
	}
	if !rootDir.IsValid() {
		return nil
	}
	dest, err := pathalg.ParseLocalRootedDest(fileName)
	if err != nil {
		return nil
	}
	store, err := newSFTPHistoryStoreAdapter(scopedFS, rootDir, dest, execHistoryMaxLines)
	if err != nil {
		return nil
	}
	return store
}

func clampExecReplMaxBytes(maxBytes int64) int {
	if maxBytes <= 0 {
		return execrepl.DefaultMaxScriptBytes
	}
	if maxBytes > int64(math.MaxInt) {
		return math.MaxInt
	}
	return int(maxBytes)
}

//xops:opaque
//xops:failclosed
type execREPLRawTerminalAdapter struct {
	inner *sftpRawTerminalAdapter
	valid bool
}

func newExecREPLRawTerminalAdapter(term ports.TerminalPort, in io.Reader, out io.Writer) *execREPLRawTerminalAdapter {
	inner := newSFTPRawTerminalAdapter(term, in, out)
	if inner == nil || !inner.valid {
		return &execREPLRawTerminalAdapter{}
	}
	return &execREPLRawTerminalAdapter{inner: inner, valid: true}
}

func (a *execREPLRawTerminalAdapter) IsTTY() bool {
	return a != nil && a.valid && a.inner != nil && a.inner.IsTTY()
}

func (a *execREPLRawTerminalAdapter) Size() (cols, rows int, ok bool) {
	if a == nil || !a.valid || a.inner == nil {
		return 0, 0, false
	}
	return a.inner.Size()
}

//xops:syncclosure
//xops:borrowed
func (a *execREPLRawTerminalAdapter) WithRaw(ctx context.Context, fn func(term execrepl.RawTermHandle) error) error {
	if ctx == nil {
		return ports.ErrNilContext
	}
	if fn == nil {
		return ports.ErrNilCallback
	}
	if a == nil || !a.valid || a.inner == nil {
		return ports.ErrInvalidArgument
	}
	return a.inner.WithRaw(ctx, func(term sftpshell.RawTermHandle) error {
		return fn(term)
	})
}
