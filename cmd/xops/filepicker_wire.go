package main

import (
	"context"
	"errors"
	"io"
	"strings"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	"github.com/wentf9/xops-cli/core/domain/zmodem"
	"github.com/wentf9/xops-cli/core/ports"
	tuifilepicker "github.com/wentf9/xops-cli/internal/entry/tui/filepicker"
	"github.com/wentf9/xops-cli/internal/host/pathwire"
	"github.com/wentf9/xops-cli/internal/host/sys"
	sysfilepicker "github.com/wentf9/xops-cli/internal/host/sys/filepicker"
	"github.com/wentf9/xops-cli/internal/i18n"
	"github.com/wentf9/xops-cli/internal/termstyle"
)

var (
	_ ports.FilePickerPort       = (*compositeFilePicker)(nil)
	_ tuifilepicker.LocalBrowser = (*tuiLocalBrowserAdapter)(nil)
)

type nativeFilePickerRunner interface {
	HasLocalDesktop() bool
	PickFiles(ctx context.Context, opts sysfilepicker.PickOptions) (sysfilepicker.PickResult, error)
}

type tuiFilePickerRunner func(ctx context.Context, cfg tuifilepicker.Config) (tuifilepicker.Result, error)

type compositeFilePickerSpec struct {
	Env          ports.EnvPort
	Process      ports.ProcessPort
	Entropy      ports.Entropy
	ScopedFS     ports.ScopedRootFS
	Terminal     ports.TerminalPort
	Interaction  ports.InteractionPort
	Native       nativeFilePickerRunner
	RunTUI       tuiFilePickerRunner
	Stdin        io.Reader
	Stdout       io.Writer
	ColorProfile algebraic.Option[termstyle.Profile]
	Catalog      *i18n.Catalog
	Locale       domi18n.Locale
	DefaultDir   algebraic.Option[pathalg.LocalDir]
}

// compositeFilePicker implements ports.FilePickerPort by combining Tier 1 (OS native desktop dialog),
// Tier 2 (Bubble Tea terminal browser), and Tier 3 (minimal terminal path prompt).
//
//xops:opaque
//xops:failclosed
type compositeFilePicker struct {
	env          ports.EnvPort
	scopedFS     ports.ScopedRootFS
	terminal     ports.TerminalPort
	interaction  ports.InteractionPort
	native       nativeFilePickerRunner
	runTUI       tuiFilePickerRunner
	stdin        io.Reader
	stdout       io.Writer
	colorProfile algebraic.Option[termstyle.Profile]
	catalog      *i18n.Catalog
	locale       domi18n.Locale
	defaultDir   algebraic.Option[pathalg.LocalDir]
	valid        bool
}

func newCompositeFilePicker(spec compositeFilePickerSpec) *compositeFilePicker {
	native := spec.Native
	if native == nil && spec.Env != nil {
		native = sysfilepicker.NewNativePicker(sysfilepicker.Spec{
			Env:     spec.Env,
			Process: spec.Process,
			Entropy: spec.Entropy,
		})
	}
	runTUI := spec.RunTUI
	if runTUI == nil {
		runTUI = tuifilepicker.Run
	}
	return &compositeFilePicker{
		env:          spec.Env,
		scopedFS:     spec.ScopedFS,
		terminal:     spec.Terminal,
		interaction:  spec.Interaction,
		native:       native,
		runTUI:       runTUI,
		stdin:        spec.Stdin,
		stdout:       spec.Stdout,
		colorProfile: spec.ColorProfile,
		catalog:      spec.Catalog,
		locale:       spec.Locale,
		defaultDir:   spec.DefaultDir,
		valid:        true,
	}
}

func (p *compositeFilePicker) Capabilities() ports.FilePickerCaps {
	if p == nil || !p.valid {
		return ports.FilePickerCaps{}
	}
	return ports.FilePickerCaps{
		NativeDesktop: p.native != nil && p.native.HasLocalDesktop(),
		TUI:           p.canUseTUI(),
		Prompt:        p.interaction != nil && p.interaction.CanInteract(),
	}
}

func (p *compositeFilePicker) canUseTUI() bool {
	if p.scopedFS == nil || p.runTUI == nil || p.terminal == nil || !p.terminal.IsInteractive() {
		return false
	}
	return !sys.DetectColorEnv(p.env).IsTermDumb()
}

func (p *compositeFilePicker) PickFiles(ctx context.Context, req ports.FilePickerRequest) (ports.FilePickerResult, error) {
	if ctx == nil {
		return algebraic.Zero[ports.FilePickerResult](), ports.ErrNilContext
	}
	if err := ctx.Err(); err != nil {
		return algebraic.Zero[ports.FilePickerResult](), err
	}
	if p == nil || !p.valid {
		return algebraic.Zero[ports.FilePickerResult](), i18n.EF(
			ports.ErrInvalidArgument,
			i18n.KeyHostNotInitialized,
			i18n.Str("component", "compositeFilePicker"),
		)
	}
	if !req.IsValid() {
		return algebraic.Zero[ports.FilePickerResult](), i18n.EF(
			ports.ErrInvalidArgument,
			i18n.KeyHostInvalidField,
			i18n.Str("field", "FilePickerRequest"),
		)
	}

	switch req.PreferredMode() {
	case zmodem.FilePickerAuto:
		return p.pickAuto(ctx, req)
	case zmodem.FilePickerNative:
		return p.pickNativeExplicit(ctx, req)
	case zmodem.FilePickerTUI:
		return p.pickTUIExplicit(ctx, req)
	case zmodem.FilePickerPrompt:
		return p.pickPromptExplicit(ctx, req)
	default:
		return algebraic.Zero[ports.FilePickerResult](), i18n.EF(
			ports.ErrInvalidArgument,
			i18n.KeyHostInvalidField,
			i18n.Str("field", "preferred_mode"),
		)
	}
}

func (p *compositeFilePicker) pickAuto(ctx context.Context, req ports.FilePickerRequest) (ports.FilePickerResult, error) {
	caps := p.Capabilities()
	if caps.NativeDesktop {
		res, err := p.pickNative(ctx, req)
		if err == nil || ctx.Err() != nil || !isFallbackPickerErr(err) {
			return res, err
		}
	}
	if caps.TUI {
		res, err := p.pickTUI(ctx, req)
		if err == nil || ctx.Err() != nil || !isFallbackPickerErr(err) {
			return res, err
		}
	}
	if caps.Prompt {
		return p.pickPrompt(ctx, req)
	}
	return algebraic.Zero[ports.FilePickerResult](), i18n.EF(
		ports.ErrUnsupported,
		i18n.KeyCmdFilePickerTierUnavailable,
		i18n.Str("mode", req.PreferredMode().String()),
	)
}

func isFallbackPickerErr(err error) bool {
	if errors.Is(err, ports.ErrInteractionCanceled) || errors.Is(err, zmodem.ErrNoFilesSelected) {
		return false
	}
	return errors.Is(err, ports.ErrUnsupported)
}

func (p *compositeFilePicker) pickNativeExplicit(ctx context.Context, req ports.FilePickerRequest) (ports.FilePickerResult, error) {
	if p.native == nil {
		return algebraic.Zero[ports.FilePickerResult](), i18n.EF(
			ports.ErrUnsupported,
			i18n.KeyCmdFilePickerTierUnavailable,
			i18n.Str("mode", zmodem.FilePickerNative.String()),
		)
	}
	return p.pickNative(ctx, req)
}

func (p *compositeFilePicker) pickTUIExplicit(ctx context.Context, req ports.FilePickerRequest) (ports.FilePickerResult, error) {
	if !p.canUseTUI() {
		return algebraic.Zero[ports.FilePickerResult](), i18n.EF(
			ports.ErrUnsupported,
			i18n.KeyCmdFilePickerTierUnavailable,
			i18n.Str("mode", zmodem.FilePickerTUI.String()),
		)
	}
	return p.pickTUI(ctx, req)
}

func (p *compositeFilePicker) pickPromptExplicit(ctx context.Context, req ports.FilePickerRequest) (ports.FilePickerResult, error) {
	if p.interaction == nil || !p.interaction.CanInteract() {
		return algebraic.Zero[ports.FilePickerResult](), i18n.EF(
			ports.ErrUnsupported,
			i18n.KeyCmdFilePickerTierUnavailable,
			i18n.Str("mode", zmodem.FilePickerPrompt.String()),
		)
	}
	return p.pickPrompt(ctx, req)
}

func (p *compositeFilePicker) pickNative(ctx context.Context, req ports.FilePickerRequest) (ports.FilePickerResult, error) {
	initDir := req.InitialDir()
	if initDir.IsNone() {
		if dir, err := p.resolveInitialDir(); err == nil && dir.IsValid() {
			initDir = algebraic.Some(dir)
		}
	}
	rawRes, err := p.native.PickFiles(ctx, sysfilepicker.PickOptions{
		Title:       req.Title(),
		InitialDir:  initDir,
		MultiSelect: req.MultiSelect(),
	})
	if err != nil {
		return algebraic.Zero[ports.FilePickerResult](), err
	}
	if rawRes.Canceled {
		return algebraic.Zero[ports.FilePickerResult](), ports.ErrInteractionCanceled
	}
	if len(rawRes.Paths) == 0 {
		return algebraic.Zero[ports.FilePickerResult](), zmodem.ErrNoFilesSelected
	}
	paths, err := p.validateSelectedPaths(req, rawRes.Paths)
	if err != nil {
		return algebraic.Zero[ports.FilePickerResult](), err
	}
	return ports.NewFilePickerResult(ports.FilePickerResultSpec{
		Backend: ports.FilePickerBackendNative,
		Paths:   paths,
	})
}

func (p *compositeFilePicker) pickTUI(ctx context.Context, req ports.FilePickerRequest) (ports.FilePickerResult, error) {
	initDir, ok := req.InitialDir().Get()
	if !ok || !initDir.IsValid() {
		var dirErr error
		initDir, dirErr = p.resolveInitialDir()
		if dirErr != nil || !initDir.IsValid() {
			return algebraic.Zero[ports.FilePickerResult](), i18n.EF(
				ports.ErrUnsupported,
				i18n.KeyCmdFilePickerTierUnavailable,
				i18n.Str("mode", zmodem.FilePickerTUI.String()),
			)
		}
	}
	var homeOpt algebraic.Option[pathalg.LocalDir]
	if homeDir := pathwire.ResolveHomeDir(algebraic.Zero[pathalg.LocalDir](), p.env); homeDir.IsValid() {
		homeOpt = algebraic.Some(homeDir)
	}
	colorProfile := p.resolveTUIColorProfile()
	res, err := p.runTUI(ctx, tuifilepicker.Config{
		Browser:              newTUILocalBrowserAdapter(p.scopedFS),
		InitialDir:           initDir,
		HomeDir:              homeOpt,
		Title:                req.Title(),
		HostLabel:            req.HostLabel(),
		MultiSelect:          req.MultiSelect(),
		MaxFiles:             req.MaxFiles(),
		Input:                p.stdin,
		Output:               p.stdout,
		Environment:          envMapToSlice(p.env),
		ColorProfile:         algebraic.Some(colorProfile),
		DisableSignalHandler: true,
		Catalog:              p.catalog,
		Locale:               p.locale,
	})
	if err != nil {
		return algebraic.Zero[ports.FilePickerResult](), err
	}
	if res.Canceled {
		return algebraic.Zero[ports.FilePickerResult](), ports.ErrInteractionCanceled
	}
	if len(res.Paths) == 0 {
		return algebraic.Zero[ports.FilePickerResult](), zmodem.ErrNoFilesSelected
	}
	paths, err := p.validateLocalSourcePaths(req, res.Paths)
	if err != nil {
		return algebraic.Zero[ports.FilePickerResult](), err
	}
	return ports.NewFilePickerResult(ports.FilePickerResultSpec{
		Backend: ports.FilePickerBackendTUI,
		Paths:   paths,
	})
}

func (p *compositeFilePicker) pickPrompt(ctx context.Context, req ports.FilePickerRequest) (ports.FilePickerResult, error) {
	bodyKey := i18n.KeyCmdFilePickerPromptSingle
	if req.MultiSelect() {
		bodyKey = i18n.KeyCmdFilePickerPromptMulti
	}
	title := req.Title()
	var titleMsg algebraic.Option[domi18n.Message]
	if title == "" {
		titleMsg = algebraic.Some(i18n.NewMessage(i18n.KeyCmdFilePickerPromptTitle))
	}
	bodyMsg := i18n.NewMessage(bodyKey)
	promptReq, err := ports.NewTextPromptRequest(ports.TextPromptRequestSpec{
		Title:        title,
		Prompt:       bodyMsg.Fallback(),
		Subject:      req.HostLabel(),
		AllowEmpty:   true,
		TitleMessage: titleMsg,
		BodyMessage:  algebraic.Some(bodyMsg),
	})
	if err != nil {
		return algebraic.Zero[ports.FilePickerResult](), err
	}
	rawLine, err := p.interaction.PromptText(ctx, promptReq)
	if err != nil {
		return algebraic.Zero[ports.FilePickerResult](), err
	}
	if strings.TrimSpace(rawLine) == "" {
		return algebraic.Zero[ports.FilePickerResult](), zmodem.ErrNoFilesSelected
	}
	tokens, err := splitPromptFilePaths(rawLine)
	if err != nil {
		return algebraic.Zero[ports.FilePickerResult](), err
	}
	if len(tokens) == 0 {
		return algebraic.Zero[ports.FilePickerResult](), zmodem.ErrNoFilesSelected
	}
	paths, err := p.resolveAndValidatePromptPaths(req, tokens)
	if err != nil {
		return algebraic.Zero[ports.FilePickerResult](), err
	}
	return ports.NewFilePickerResult(ports.FilePickerResultSpec{
		Backend: ports.FilePickerBackendPrompt,
		Paths:   paths,
	})
}

func (p *compositeFilePicker) validateSelectedPaths(req ports.FilePickerRequest, rawPaths []string) ([]pathalg.LocalSourcePath, error) {
	flavor := p.pathFlavor()
	parsed := make([]pathalg.LocalSourcePath, 0, len(rawPaths))
	for _, raw := range rawPaths {
		src, err := pathalg.ParseLocalSourcePathFor(strings.TrimSpace(raw), flavor)
		if err != nil {
			return nil, i18n.WrapS(ports.ErrInvalidArgument, err, i18n.KeyCmdFilePickerInvalidPath, i18n.BoundStr("path", raw))
		}
		parsed = append(parsed, src)
	}
	return p.validateLocalSourcePaths(req, parsed)
}

func (p *compositeFilePicker) validateLocalSourcePaths(req ports.FilePickerRequest, rawPaths []pathalg.LocalSourcePath) ([]pathalg.LocalSourcePath, error) {
	maxFiles := effectiveMaxSelectedFiles(req)
	out := make([]pathalg.LocalSourcePath, 0, len(rawPaths))
	seen := make(map[string]bool, len(rawPaths))
	for _, src := range rawPaths {
		if !src.IsValid() {
			return nil, i18n.EF(ports.ErrInvalidArgument, i18n.KeyCmdFilePickerInvalidPath, i18n.BoundStr("path", src.String()))
		}
		if seen[src.String()] {
			continue
		}
		if err := p.verifyRegularFile(src); err != nil {
			return nil, err
		}
		seen[src.String()] = true
		out = append(out, src)
	}
	if len(out) == 0 {
		return nil, zmodem.ErrNoFilesSelected
	}
	if len(out) > maxFiles {
		return nil, i18n.EF(
			ports.ErrLimitExceeded,
			i18n.KeyCmdFilePickerTooManyFiles,
			i18n.Int("count", len(out)),
			i18n.Int("max", maxFiles),
		)
	}
	return out, nil
}

func (p *compositeFilePicker) resolveAndValidatePromptPaths(req ports.FilePickerRequest, tokens []string) ([]pathalg.LocalSourcePath, error) {
	maxFiles := effectiveMaxSelectedFiles(req)
	flavor := p.pathFlavor()
	baseDir, _ := req.InitialDir().Get()
	if !baseDir.IsValid() {
		if d, err := p.resolveInitialDir(); err == nil && d.IsValid() {
			baseDir = d
		}
	}
	homeDir := p.resolvePromptHomeDir()

	out := make([]pathalg.LocalSourcePath, 0, len(tokens))
	seen := make(map[string]bool, len(tokens))
	for _, tok := range tokens {
		src, err := resolvePromptSinglePath(tok, baseDir, homeDir, flavor)
		if err != nil {
			return nil, err
		}
		if seen[src.String()] {
			continue
		}
		if err := p.verifyRegularFile(src); err != nil {
			return nil, err
		}
		seen[src.String()] = true
		out = append(out, src)
	}
	if len(out) == 0 {
		return nil, zmodem.ErrNoFilesSelected
	}
	if len(out) > maxFiles {
		return nil, i18n.EF(
			ports.ErrLimitExceeded,
			i18n.KeyCmdFilePickerTooManyFiles,
			i18n.Int("count", len(out)),
			i18n.Int("max", maxFiles),
		)
	}
	return out, nil
}

func resolvePromptSinglePath(raw string, baseDir, homeDir pathalg.LocalDir, flavor pathalg.LocalPathFlavor) (pathalg.LocalSourcePath, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return algebraic.Zero[pathalg.LocalSourcePath](), i18n.EF(
			ports.ErrInvalidArgument,
			i18n.KeyCmdFilePickerInvalidPath,
			i18n.BoundStr("path", raw),
		)
	}
	if pathwire.IsTildePath(trimmed) {
		if !homeDir.IsValid() {
			return algebraic.Zero[pathalg.LocalSourcePath](), i18n.EF(
				ports.ErrInvalidArgument,
				i18n.KeyCmdFilePickerInvalidPath,
				i18n.BoundStr("path", raw),
			)
		}
		trimmed = pathwire.ExpandTildePrefix(trimmed, homeDir)
	}
	parent, base, err := pathwire.SplitScopedFilePathFor(trimmed, baseDir, homeDir, flavor)
	if err != nil {
		return algebraic.Zero[pathalg.LocalSourcePath](), i18n.WrapS(
			ports.ErrInvalidArgument,
			err,
			i18n.KeyCmdFilePickerInvalidPath,
			i18n.BoundStr("path", raw),
		)
	}
	full := pathwire.JoinLocalDirDestString(parent, base)
	src, err := pathalg.ParseLocalSourcePathFor(full, flavor)
	if err != nil {
		return algebraic.Zero[pathalg.LocalSourcePath](), i18n.WrapS(
			ports.ErrInvalidArgument,
			err,
			i18n.KeyCmdFilePickerInvalidPath,
			i18n.BoundStr("path", raw),
		)
	}
	return src, nil
}

func (p *compositeFilePicker) verifyRegularFile(src pathalg.LocalSourcePath) error {
	if p.scopedFS == nil {
		return nil
	}
	flavor := p.pathFlavor()
	parent, base, err := pathwire.SplitAbsoluteFilePathFor(src.String(), flavor)
	if err != nil {
		return i18n.WrapS(ports.ErrInvalidArgument, err, i18n.KeyCmdFilePickerInvalidPath, i18n.BoundStr("path", src.String()))
	}
	var info ports.LocalFileInfo
	err = p.scopedFS.WithRoot(parent, func(root ports.RootHandle) error {
		var lErr error
		info, lErr = root.Lstat(base)
		return lErr
	})
	if err != nil {
		if errors.Is(err, ports.ErrNotFound) || errors.Is(err, ports.ErrNotRegularFile) {
			return i18n.WrapS(ports.ErrNotRegularFile, err, i18n.KeyCmdFilePickerNotRegular, i18n.BoundStr("path", src.String()))
		}
		return err
	}
	if info.IsSymlink() {
		return i18n.EF(ports.ErrSymlinkRejected, i18n.KeyCmdFilePickerNotRegular, i18n.BoundStr("path", src.String()))
	}
	if !info.IsRegular() {
		return i18n.EF(ports.ErrNotRegularFile, i18n.KeyCmdFilePickerNotRegular, i18n.BoundStr("path", src.String()))
	}
	return nil
}

func (p *compositeFilePicker) resolvePromptHomeDir() pathalg.LocalDir {
	if p.env == nil {
		return algebraic.Zero[pathalg.LocalDir]()
	}
	id, err := p.env.LookupLocalIdentity()
	if err != nil || !id.IsValid() || strings.TrimSpace(id.HomeDir()) == "" {
		return algebraic.Zero[pathalg.LocalDir]()
	}
	dir, err := pathalg.ParseLocalDirFor(id.HomeDir(), p.pathFlavor())
	if err != nil || !dir.IsAbs() {
		return algebraic.Zero[pathalg.LocalDir]()
	}
	return dir
}

func (p *compositeFilePicker) resolveInitialDir() (pathalg.LocalDir, error) {
	if dir, ok := p.defaultDir.Get(); ok && dir.IsValid() {
		return dir, nil
	}
	if wd, err := resolveWorkDir(); err == nil && wd.IsValid() {
		return wd, nil
	}
	if home := p.resolvePromptHomeDir(); home.IsValid() {
		return home, nil
	}
	return algebraic.Zero[pathalg.LocalDir](), ports.ErrNotFound
}

func (p *compositeFilePicker) resolveTUIColorProfile() termstyle.Profile {
	if cp, ok := p.colorProfile.Get(); ok && cp.IsValid() {
		return cp
	}
	return termstyle.Policy{
		Mode: termstyle.ModeAuto,
		Host: termstyle.HostCaps{
			Env:    sys.DetectColorEnv(p.env),
			Stdout: sys.ProbeStreamColorCaps(p.stdout),
		},
	}.ResolveStdout()
}

func (p *compositeFilePicker) pathFlavor() pathalg.LocalPathFlavor {
	if p.scopedFS != nil {
		return ports.LocalPathFlavorOf(p.scopedFS)
	}
	return pathalg.LocalPathFlavorWindows
}

func effectiveMaxSelectedFiles(req ports.FilePickerRequest) int {
	if !req.MultiSelect() {
		return 1
	}
	if req.MaxFiles() > 0 {
		return int(req.MaxFiles())
	}
	return int(zmodem.MaxAllowedFiles)
}

type promptPathSplitter struct {
	out      []string
	cur      strings.Builder
	inToken  bool
	inSingle bool
	inDouble bool
}

func (s *promptPathSplitter) flush() {
	if s.inToken {
		s.out = append(s.out, s.cur.String())
		s.cur.Reset()
		s.inToken = false
	}
}

func (s *promptPathSplitter) step(raw string, idx int) int {
	ch := raw[idx]
	if s.inSingle {
		if ch == '\'' {
			s.inSingle = false
		} else {
			s.cur.WriteByte(ch)
		}
		return idx
	}
	if s.inDouble {
		if ch == '\\' && idx+1 < len(raw) && raw[idx+1] == '"' {
			s.cur.WriteByte('"')
			return idx + 1
		}
		if ch == '"' {
			s.inDouble = false
		} else {
			s.cur.WriteByte(ch)
		}
		return idx
	}
	return s.stepUnquoted(raw, idx)
}

func (s *promptPathSplitter) stepUnquoted(raw string, idx int) int {
	switch ch := raw[idx]; ch {
	case ' ', '\t', '\r', '\n':
		s.flush()
	case '\'':
		s.inSingle = true
		s.inToken = true
	case '"':
		s.inDouble = true
		s.inToken = true
	case '\\':
		s.inToken = true
		if idx+1 < len(raw) && (raw[idx+1] == ' ' || raw[idx+1] == '\t') {
			s.cur.WriteByte(raw[idx+1])
			return idx + 1
		}
		s.cur.WriteByte(ch)
	default:
		s.cur.WriteByte(ch)
		s.inToken = true
	}
	return idx
}

// splitPromptFilePaths splits whitespace-separated file paths supporting single quotes ('...'),
// double quotes ("..."), and backslash-escaped spaces (\ ) while keeping Windows backslashes intact.
func splitPromptFilePaths(raw string) ([]string, error) {
	var s promptPathSplitter
	for i := 0; i < len(raw); i++ {
		i = s.step(raw, i)
	}
	if s.inSingle || s.inDouble {
		return nil, i18n.EF(ports.ErrInvalidArgument, i18n.KeyCmdFilePickerUnclosedQuote)
	}
	s.flush()
	return s.out, nil
}

type tuiLocalBrowserAdapter struct {
	localFS *scopedLocalFSAdapter
	flavor  pathalg.LocalPathFlavor
}

func newTUILocalBrowserAdapter(fsPort ports.ScopedRootFS) *tuiLocalBrowserAdapter {
	return &tuiLocalBrowserAdapter{
		localFS: newScopedLocalFSAdapter(fsPort),
		flavor:  ports.LocalPathFlavorOf(fsPort),
	}
}

func (a *tuiLocalBrowserAdapter) BrowseDir(ctx context.Context, dir pathalg.LocalDir) ([]tuifilepicker.Entry, error) {
	items, err := a.localFS.ReadDir(ctx, dir)
	if err != nil {
		return nil, err
	}
	out := make([]tuifilepicker.Entry, 0, len(items))
	for _, it := range items {
		out = append(out, tuifilepicker.Entry{
			Name:    it.Name,
			Size:    it.Size,
			Mode:    it.Mode,
			ModTime: it.ModTime,
		})
	}
	return out, nil
}

func (a *tuiLocalBrowserAdapter) StatPath(ctx context.Context, target pathalg.LocalDir) (tuifilepicker.Entry, bool, error) {
	item, ok, err := a.localFS.Stat(ctx, target)
	if err != nil || !ok {
		return tuifilepicker.Entry{}, ok, err
	}
	return tuifilepicker.Entry{
		Name:    item.Name,
		Size:    item.Size,
		Mode:    item.Mode,
		ModTime: item.ModTime,
	}, true, nil
}

func (a *tuiLocalBrowserAdapter) PathFlavor() pathalg.LocalPathFlavor {
	return a.flavor
}
