package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"go.uber.org/goleak"

	"github.com/wentf9/xops-cli/core/conc"
	"github.com/wentf9/xops-cli/core/domain/algebraic"
	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	domzmodem "github.com/wentf9/xops-cli/core/domain/zmodem"
	"github.com/wentf9/xops-cli/core/engine"
	"github.com/wentf9/xops-cli/core/osfs"
	"github.com/wentf9/xops-cli/core/ports"
	"github.com/wentf9/xops-cli/internal/entry/cli"
	"github.com/wentf9/xops-cli/internal/host/sys"
	"github.com/wentf9/xops-cli/internal/i18n"
	"github.com/wentf9/xops-cli/internal/termstyle"
)

type zmodemWirePipe struct {
	mu     sync.Mutex
	cond   *sync.Cond
	buf    bytes.Buffer
	closed bool
}

func newZModemWirePipe() *zmodemWirePipe {
	p := &zmodemWirePipe{}
	p.cond = sync.NewCond(&p.mu)
	return p
}

func (p *zmodemWirePipe) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return 0, io.ErrClosedPipe
	}
	n, _ := p.buf.Write(b)
	p.cond.Broadcast()
	return n, nil
}

func (p *zmodemWirePipe) Read(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for p.buf.Len() == 0 && !p.closed {
		p.cond.Wait()
	}
	if p.buf.Len() == 0 {
		return 0, io.EOF
	}
	return p.buf.Read(b)
}

func (p *zmodemWirePipe) Close() error {
	p.mu.Lock()
	p.closed = true
	p.cond.Broadcast()
	p.mu.Unlock()
	return nil
}

func TestAdaptersWire_ZModemConfigAndFilePickerCLIVsMCP(t *testing.T) {
	defer goleak.VerifyNone(t)
	homeDir, xopsHome := setupInitializedRootEnv(t)

	cfgPath := filepath.Join(filepath.FromSlash(xopsHome.String()), "config.yaml")
	customYAML := strings.TrimSpace(`
version: 2
zmodem:
  enabled: true
  download_dir: ~/Downloads
  confirm_download: false
  overwrite: rename
  file_picker: tui
  escape_ctrl_chars: true
  max_files: 64
`) + "\n"
	if err := os.WriteFile(cfgPath, []byte(customYAML), 0o600); err != nil {
		t.Fatalf("WriteFile(config.yaml): %v", err)
	}

	catalog, err := i18n.LoadCatalog()
	if err != nil {
		t.Fatalf("LoadCatalog: %v", err)
	}
	ctx := context.Background()

	// 1. CLI mode wires ZModem config (with ~ expanded) and composite FilePickerPort.
	cliRT, err := wireRuntimeWith(ctx, cli.EngineInitOptions{
		Locale: domi18n.LocaleEn,
	}, runtimeModeCLI, strings.NewReader(""), io.Discard, runtimeWireExtra{loc: catalog.For(domi18n.LocaleEn)})
	if err != nil {
		t.Fatalf("wireRuntimeWith(CLI): %v", err)
	}
	defer func() {
		if cErr := cliRT.Close(ctx); cErr != nil {
			t.Errorf("cliRT.Close: %v", cErr)
		}
	}()

	if cliRT.engineCfg.Runtime.FilePicker == nil {
		t.Fatal("CLI mode must wire cfg.Runtime.FilePicker")
	}
	if _, ok := cliRT.engineCfg.Runtime.FilePicker.(*compositeFilePicker); !ok {
		t.Fatalf("CLI FilePicker must be *compositeFilePicker, got %T", cliRT.engineCfg.Runtime.FilePicker)
	}
	zmCfg, ok := cliRT.engineCfg.Storage.ZModem.Get()
	if !ok || !zmCfg.IsValid() || !zmCfg.Enabled() {
		t.Fatalf("CLI cfg.Storage.ZModem must be valid & enabled, got (%+v, %v)", zmCfg, ok)
	}
	wantDir, err := homeDir.JoinComponent("Downloads")
	if err != nil {
		t.Fatalf("homeDir.JoinComponent: %v", err)
	}
	if dl, hasDir := zmCfg.DownloadDir().Get(); !hasDir || !dl.Equal(wantDir) {
		t.Fatalf("CLI ZModem DownloadDir mismatch: got=(%v,%v) want=%v", dl, hasDir, wantDir)
	}
	if zmCfg.ConfirmDownload() || zmCfg.Overwrite() != domzmodem.OverwriteRename ||
		zmCfg.FilePicker() != domzmodem.FilePickerTUI || !zmCfg.EscapeCtrlChars() || zmCfg.MaxFiles() != 64 {
		t.Fatalf("CLI ZModem config fields mismatch: %+v", zmCfg)
	}
	effCfg, err := cliRT.engine.ZModem().EffectiveZModemConfig(algebraic.None[domzmodem.SessionOverride]())
	if err != nil || !effCfg.Equal(zmCfg) {
		t.Fatalf("engine EffectiveZModemConfig mismatch: (%+v, %v)", effCfg, err)
	}

	// 2. MCP mode physically isolates FilePicker (nil) and disables ZModem config.
	mcpRT, err := wireRuntimeWith(ctx, cli.EngineInitOptions{
		Locale: domi18n.LocaleEn,
	}, runtimeModeMCP, strings.NewReader(""), io.Discard, runtimeWireExtra{loc: catalog.For(domi18n.LocaleEn)})
	if err != nil {
		t.Fatalf("wireRuntimeWith(MCP): %v", err)
	}
	defer func() {
		if cErr := mcpRT.Close(ctx); cErr != nil {
			t.Errorf("mcpRT.Close: %v", cErr)
		}
	}()

	if mcpRT.engineCfg.Runtime.FilePicker != nil {
		t.Fatalf("MCP mode must keep cfg.Runtime.FilePicker == nil, got %T", mcpRT.engineCfg.Runtime.FilePicker)
	}
	mcpZCfg, ok := mcpRT.engineCfg.Storage.ZModem.Get()
	if !ok || !mcpZCfg.IsValid() || mcpZCfg.Enabled() {
		t.Fatalf("MCP mode must force Storage.ZModem to DisabledConfig, got (%+v, %v)", mcpZCfg, ok)
	}
	mcpEff, err := mcpRT.engine.ZModem().EffectiveZModemConfig(algebraic.None[domzmodem.SessionOverride]())
	if err != nil || mcpEff.Enabled() {
		t.Fatalf("MCP engine ZModem must be disabled, got (%+v, %v)", mcpEff, err)
	}
}

func TestRunProcess_InitFreeRZAndSZRoundTripWithoutConfigYaml(t *testing.T) {
	defer goleak.VerifyNone(t)
	_, xopsPath := setupUnwritableNoTouchHome(t)
	setProcessLocaleEnv(t, "en", "", "", "en_US.UTF-8")

	srcDir := t.TempDir()
	dstDir := t.TempDir()
	payload := bytes.Repeat([]byte("init-free-rz-sz-roundtrip-0123456789\x00\x18\x11\x13\xff"), 256)
	srcFile := filepath.Join(srcDir, "artifact.bin")
	if err := os.WriteFile(srcFile, payload, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	// 1. Verify --json is rejected cleanly without touching XOPS_HOME.
	for _, args := range [][]string{{"rz", "--json"}, {"sz", "--json", srcFile}} {
		code, out, errOut := runCLIInProc(args...)
		if code != 2 || errOut != "" {
			t.Fatalf("%v expected exit 2 & empty stderr: code=%d out=%q err=%q", args, code, out, errOut)
		}
		var env struct {
			OK        bool   `json:"ok"`
			ErrorCode string `json:"error_code"`
		}
		if err := jsonv2.Unmarshal([]byte(out), &env); err != nil || env.OK || env.ErrorCode != "usage_error" {
			t.Fatalf("%v invalid JSON error envelope: err=%v raw=%q", args, err, out)
		}
	}

	// 2. Full-duplex xops sz <-> xops rz round-trip via runProcessWithContext with zero config.yaml.
	sToR := newZModemWirePipe()
	rToS := newZModemWirePipe()
	var szErrBuf, rzErrBuf bytes.Buffer
	var szCode, rzCode int

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	_ = conc.RunWait(ctx, func(runCtx context.Context, n *conc.Nursery) error {
		_ = n.Go(func(gCtx context.Context) error {
			defer func() {
				_ = sToR.Close()
				_ = rToS.Close()
			}()
			szCode = runProcessWithContext(gCtx, []string{"sz", "--no-raw-tty", "-e", srcFile}, rToS, sToR, &szErrBuf)
			return nil
		})
		_ = n.Go(func(gCtx context.Context) error {
			defer func() {
				_ = rToS.Close()
				_ = sToR.Close()
			}()
			rzCode = runProcessWithContext(gCtx, []string{"rz", "--no-raw-tty", "-e", "-d", dstDir}, sToR, rToS, &rzErrBuf)
			return nil
		})
		return nil
	})

	if szCode != 0 || rzCode != 0 {
		t.Fatalf("init-free sz/rz roundtrip failed: szCode=%d (%q) rzCode=%d (%q)",
			szCode, szErrBuf.String(), rzCode, rzErrBuf.String())
	}
	gotBytes, err := os.ReadFile(filepath.Join(dstDir, "artifact.bin"))
	if err != nil {
		t.Fatalf("ReadFile(received): %v", err)
	}
	if sha256.Sum256(gotBytes) != sha256.Sum256(payload) {
		t.Fatalf("received payload mismatch: got %d bytes, want %d bytes", len(gotBytes), len(payload))
	}
	if !strings.Contains(szErrBuf.String(), "zmodem sent 1 file(s)") || !strings.Contains(rzErrBuf.String(), "zmodem received 1 file(s)") {
		t.Fatalf("expected stderr summaries: sz=%q rz=%q", szErrBuf.String(), rzErrBuf.String())
	}
	if _, statErr := os.Stat(xopsPath); statErr == nil {
		t.Fatalf("init-free rz/sz must never touch or create XOPS_HOME: %s", xopsPath)
	}
}

func TestRunLocalZModemWithDeps_StderrProgressAndGuards(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx := context.Background()

	clk := sys.NewSystemClock()
	rng := sys.NewCryptoEntropy()
	scopedFS := osfs.NewScopedRootFS()
	readFS := osfs.NewOperatorReadFS()
	srcDir := t.TempDir()
	dstDir := t.TempDir()

	payload := bytes.Repeat([]byte("progress-check-payload\n"), 2048)
	srcFull := filepath.Join(srcDir, "progress.bin")
	if err := os.WriteFile(srcFull, payload, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	flavor := ports.LocalPathFlavorOf(scopedFS)
	srcPath, err := pathalg.ParseLocalSourcePathFor(srcFull, flavor)
	if err != nil {
		t.Fatalf("ParseLocalSourcePathFor: %v", err)
	}
	dlDir, err := pathalg.ParseLocalDirFor(dstDir, flavor)
	if err != nil {
		t.Fatalf("ParseLocalDirFor: %v", err)
	}
	cfgSpec := domzmodem.DefaultConfigSpec()
	cfgSpec.ConfirmDownload = false
	cfgSpec.Overwrite = domzmodem.OverwriteForce
	cfg, err := domzmodem.NewConfig(cfgSpec)
	if err != nil {
		t.Fatalf("NewConfig: %v", err)
	}

	sToR := newZModemWirePipe()
	rToS := newZModemWirePipe()
	var szStderr, rzStderr bytes.Buffer
	var szErr, rzErr error

	deps := engine.ZModemLocalStdioDeps{
		ScopedFS:       scopedFS,
		OperatorReadFS: readFS,
		Clock:          clk,
		Entropy:        rng,
	}
	hostTTY := termstyle.HostCaps{Stderr: termstyle.StreamCaps{IsTTY: true}}

	_ = conc.RunWait(ctx, func(runCtx context.Context, n *conc.Nursery) error {
		_ = n.Go(func(gCtx context.Context) error {
			defer func() {
				_ = sToR.Close()
				_ = rToS.Close()
			}()
			_, szErr = runLocalZModemWithDeps(gCtx, cli.LocalZModemRequest{
				Direction:     domzmodem.DirectionSend,
				LocalFiles:    []pathalg.LocalSourcePath{srcPath},
				SymlinkPolicy: pathalg.SymlinkReject,
				Config:        cfg,
				DisableRawTTY: true,
				Stdin:         rToS,
				Stdout:        sToR,
				Stderr:        &szStderr,
			}, deps, true, hostTTY)
			return nil
		})
		_ = n.Go(func(gCtx context.Context) error {
			defer func() {
				_ = rToS.Close()
				_ = sToR.Close()
			}()
			_, rzErr = runLocalZModemWithDeps(gCtx, cli.LocalZModemRequest{
				Direction:     domzmodem.DirectionReceive,
				DownloadDir:   algebraic.Some(dlDir),
				Config:        cfg,
				DisableRawTTY: true,
				Stdin:         sToR,
				Stdout:        rToS,
				Stderr:        &rzStderr,
			}, deps, true, hostTTY)
			return nil
		})
		return nil
	})
	if szErr != nil || rzErr != nil {
		t.Fatalf("runLocalZModemWithDeps roundtrip failed: sz=%v rz=%v", szErr, rzErr)
	}
	if !strings.Contains(szStderr.String(), "[sz]") || !strings.HasSuffix(szStderr.String(), localZModemClearLineSeq) {
		t.Fatalf("expected [sz] stderr progress ending with clear line, got %q", szStderr.String())
	}
	if !strings.Contains(rzStderr.String(), "[rz]") || !strings.HasSuffix(rzStderr.String(), localZModemClearLineSeq) {
		t.Fatalf("expected [rz] stderr progress ending with clear line, got %q", rzStderr.String())
	}

	// Verify Quiet, NoProgress, and TERM=dumb suppress stderr progress completely.
	for _, tc := range []struct {
		name  string
		quiet bool
		noPrg bool
		host  termstyle.HostCaps
	}{
		{"quiet", true, false, hostTTY},
		{"no_progress", false, true, hostTTY},
		{"term_dumb", false, false, termstyle.HostCaps{Env: termstyle.EnvSnapshot{Term: "dumb"}, Stderr: termstyle.StreamCaps{IsTTY: true}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p1 := newZModemWirePipe()
			p2 := newZModemWirePipe()
			var errBuf bytes.Buffer
			var e1, e2 error
			_ = conc.RunWait(ctx, func(runCtx context.Context, n *conc.Nursery) error {
				_ = n.Go(func(gCtx context.Context) error {
					defer func() { _ = p1.Close(); _ = p2.Close() }()
					_, e1 = runLocalZModemWithDeps(gCtx, cli.LocalZModemRequest{
						Direction:     domzmodem.DirectionSend,
						LocalFiles:    []pathalg.LocalSourcePath{srcPath},
						SymlinkPolicy: pathalg.SymlinkReject,
						Config:        cfg,
						DisableRawTTY: true,
						Quiet:         tc.quiet,
						NoProgress:    tc.noPrg,
						Stdin:         p2,
						Stdout:        p1,
						Stderr:        &errBuf,
					}, deps, true, tc.host)
					return nil
				})
				_ = n.Go(func(gCtx context.Context) error {
					defer func() { _ = p2.Close(); _ = p1.Close() }()
					_, e2 = runLocalZModemWithDeps(gCtx, cli.LocalZModemRequest{
						Direction:     domzmodem.DirectionReceive,
						DownloadDir:   algebraic.Some(dlDir),
						Config:        cfg,
						DisableRawTTY: true,
						Quiet:         true,
						NoProgress:    true,
						Stdin:         p1,
						Stdout:        p2,
						Stderr:        io.Discard,
					}, deps, false, termstyle.HostCaps{})
					return nil
				})
				return nil
			})
			if e1 != nil || e2 != nil || errBuf.Len() != 0 {
				t.Fatalf("%s expected clean run with 0 stderr progress: e1=%v e2=%v stderr=%q", tc.name, e1, e2, errBuf.String())
			}
		})
	}

	// Fail-closed guards: nil ctx, invalid direction, invalid config.
	var nilCtx context.Context
	if _, err := runLocalZModemWithDeps(nilCtx, cli.LocalZModemRequest{Direction: domzmodem.DirectionReceive, Config: cfg}, deps, false, termstyle.HostCaps{}); !errors.Is(err, ports.ErrNilContext) {
		t.Fatalf("nil ctx expected ErrNilContext, got %v", err)
	}
	if _, err := runLocalZModemWithDeps(ctx, cli.LocalZModemRequest{Config: cfg}, deps, false, termstyle.HostCaps{}); err == nil {
		t.Fatal("invalid direction must fail closed")
	}
	if _, err := runLocalZModemWithDeps(ctx, cli.LocalZModemRequest{Direction: domzmodem.DirectionReceive}, deps, false, termstyle.HostCaps{}); !errors.Is(err, domzmodem.ErrInvalidConfig) {
		t.Fatalf("invalid config expected ErrInvalidConfig, got %v", err)
	}
}
