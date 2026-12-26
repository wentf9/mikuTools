package cmdtransfer_test

import (
	"bytes"
	"context"
	jsonv2 "encoding/json/v2"
	"errors"
	"strings"
	"testing"
	"time"

	"go.uber.org/goleak"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/domain/fsm"
	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	"github.com/wentf9/xops-cli/core/domain/security"
	domzmodem "github.com/wentf9/xops-cli/core/domain/zmodem"
	"github.com/wentf9/xops-cli/core/engine"
	"github.com/wentf9/xops-cli/core/events"
	"github.com/wentf9/xops-cli/internal/entry/cli/clikit"
	"github.com/wentf9/xops-cli/internal/entry/cli/cmdtransfer"
	"github.com/wentf9/xops-cli/internal/i18n"
)

type fakeZModemClient struct {
	baseCfg     domzmodem.Config
	sendCalls   int
	recvCalls   int
	lastSendReq engine.ZModemSendRemoteRequest
	lastRecvReq engine.ZModemRecvRemoteRequest
	sendSum     engine.ZModemTransferSummary
	recvSum     engine.ZModemTransferSummary
	sendErr     error
	recvErr     error
}

func (c *fakeZModemClient) EffectiveZModemConfig(ov algebraic.Option[domzmodem.SessionOverride]) (domzmodem.Config, error) {
	cfg := c.baseCfg
	if !cfg.IsValid() {
		cfg = domzmodem.DefaultConfig()
	}
	if o, ok := ov.Get(); ok {
		return cfg.ApplyOverride(o)
	}
	return cfg, nil
}

func (c *fakeZModemClient) SendRemote(_ context.Context, req engine.ZModemSendRemoteRequest) (engine.ZModemTransferSummary, error) {
	c.sendCalls++
	c.lastSendReq = req
	if cfg, ok := req.Config.Get(); ok && !cfg.Enabled() {
		return engine.ZModemTransferSummary{Direction: domzmodem.DirectionSend}, domzmodem.ErrDisabled
	}
	if req.OperationStream != nil {
		tr := req.OperationStream.TraceID()
		op := req.OperationStream.OperationID()
		meta, _ := events.NewEventMeta(events.EventMetaSpec{
			TraceID:     tr,
			OperationID: algebraic.Some(op),
			OccurredAt:  time.Unix(1700000000, 0).UTC(),
			Seq:         1,
		})
		ev, evErr := events.NewTransferProgressEvent(events.TransferProgressSpec{
			Meta:             meta,
			TransferID:       op,
			Direction:        fsm.TransferDirectionUpload,
			BytesTransferred: 1024,
			TotalBytes:       1024,
			Stage:            "done",
			FilesCompleted:   1,
			FilesTotal:       1,
		})
		if evErr == nil {
			_ = req.OperationStream.Emit(context.Background(), ev)
		}
	}
	if c.sendErr != nil {
		return engine.ZModemTransferSummary{Direction: domzmodem.DirectionSend}, c.sendErr
	}
	if c.sendSum.Direction.IsValid() {
		return c.sendSum, nil
	}
	return engine.ZModemTransferSummary{
		Direction:        domzmodem.DirectionSend,
		FilesSucceeded:   len(req.LocalFiles),
		BytesTransferred: 2048,
		Duration:         algebraic.FromStdDuration(250 * time.Millisecond),
		Files: []engine.ZModemFileTransferResult{{
			FileName:         "pkg.tgz",
			LocalPath:        req.LocalFiles[0].String(),
			BytesTransferred: 2048,
			TotalSize:        2048,
			Status:           engine.ZModemFileStatusCompleted,
		}},
	}, nil
}

func (c *fakeZModemClient) RecvRemote(_ context.Context, req engine.ZModemRecvRemoteRequest) (engine.ZModemTransferSummary, error) {
	c.recvCalls++
	c.lastRecvReq = req
	if cfg, ok := req.Config.Get(); ok && !cfg.Enabled() {
		return engine.ZModemTransferSummary{Direction: domzmodem.DirectionReceive}, domzmodem.ErrDisabled
	}
	if c.recvErr != nil {
		return engine.ZModemTransferSummary{Direction: domzmodem.DirectionReceive}, c.recvErr
	}
	if c.recvSum.Direction.IsValid() {
		return c.recvSum, nil
	}
	return engine.ZModemTransferSummary{
		Direction:        domzmodem.DirectionReceive,
		FilesSucceeded:   max(len(req.RemoteFiles), 1),
		BytesTransferred: 4096,
		Duration:         algebraic.FromStdDuration(150 * time.Millisecond),
		Files: []engine.ZModemFileTransferResult{{
			FileName:         "app.log",
			BytesTransferred: 4096,
			TotalSize:        4096,
			Status:           engine.ZModemFileStatusCompleted,
		}},
	}, nil
}

func (c *fakeZModemClient) NewOperationStream(_ context.Context, buf int) (*events.OperationStream, error) {
	tr, _ := security.ParseTraceID("0123456789abcdef0123456789abcdef")
	op, _ := security.ParseOperationID("fedcba9876543210")
	return events.NewOperationStream(events.OperationStreamConfig{
		TraceID:         tr,
		OperationID:     op,
		OperationBuffer: buf,
	})
}

type zmodemTestHarness struct {
	rt           *clikit.Runtime
	client       *fakeZModemClient
	stdout       *bytes.Buffer
	stderr       *bytes.Buffer
	factoryCalls int
	localCalls   int
	lastLocalReq clikit.LocalZModemRequest
	localSum     engine.ZModemTransferSummary
	localErr     error
}

func newZModemHarness(t *testing.T, locale domi18n.Locale, stdinTTY bool) *zmodemTestHarness {
	t.Helper()
	cat, err := i18n.LoadCatalog()
	if err != nil {
		t.Fatalf("LoadCatalog: %v", err)
	}
	if !locale.IsValid() {
		locale = domi18n.LocaleEn
	}
	workDir, err := pathalg.ParseLocalDir("/work/demo")
	if err != nil {
		t.Fatalf("ParseLocalDir: %v", err)
	}
	client := &fakeZModemClient{}
	h := &zmodemTestHarness{
		client: client,
		stdout: &bytes.Buffer{},
		stderr: &bytes.Buffer{},
	}
	h.rt = &clikit.Runtime{
		Stdin:           strings.NewReader(""),
		Stdout:          h.stdout,
		Stderr:          h.stderr,
		Catalog:         cat,
		Localizer:       cat.For(locale),
		ShutdownTimeout: time.Second,
		EngineFactory: func(_ context.Context, _ clikit.EngineInitOptions) (clikit.EngineHandle, error) {
			h.factoryCalls++
			var eh clikit.EngineHandle
			clikit.BindAll(&eh, client)
			return eh, nil
		},
		Hooks: clikit.SubEntryHooks{
			ResolveWorkDir: func() (pathalg.LocalDir, error) { return workDir, nil },
			StdinIsTTY:     func() bool { return stdinTTY },
			StdoutIsTTY:    func() bool { return false },
			StderrIsTTY:    func() bool { return false },
			RunLocalZModem: func(_ context.Context, req clikit.LocalZModemRequest) (engine.ZModemTransferSummary, error) {
				h.localCalls++
				h.lastLocalReq = req
				if h.localErr != nil {
					return engine.ZModemTransferSummary{Direction: req.Direction}, h.localErr
				}
				if h.localSum.Direction.IsValid() {
					return h.localSum, nil
				}
				return engine.ZModemTransferSummary{
					Direction:        req.Direction,
					FilesSucceeded:   1,
					BytesTransferred: 512,
				}, nil
			},
		},
	}
	return h
}

func TestRunZModem_SendFlagsJSONAndConfigPreservation(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx := context.Background()

	h := newZModemHarness(t, domi18n.LocaleEn, false)
	code := cmdtransfer.RunZModem(ctx, h.rt, []string{
		"upload",
		"-P", "2222", "-l", "ops", "--sudo", "--remember", "--alias", "prod-web",
		"--remote-dir", "/opt/drop", "--remote-cmd", "rz -be", "--pty", "--term", "vt100",
		"-e", "-y", "-w", "64KiB", "--block-size", "4096",
		"--symlink-policy", "follow_operator_source", "--timeout", "45s", "--no-progress", "--json",
		"web-01", "a.bin", "/abs/b.bin",
	})
	if code != clikit.ExitOK {
		t.Fatalf("zmodem upload failed: code=%d stderr=%q stdout=%q", code, h.stderr.String(), h.stdout.String())
	}
	if h.client.sendCalls != 1 {
		t.Fatalf("expected 1 SendRemote call, got %d", h.client.sendCalls)
	}
	req := h.client.lastSendReq
	if req.TargetSpec != "web-01" || len(req.LocalFiles) != 2 ||
		req.LocalFiles[0].String() != "/work/demo/a.bin" || req.LocalFiles[1].String() != "/abs/b.bin" {
		t.Fatalf("send target/files mismatch: target=%q files=%v", req.TargetSpec, req.LocalFiles)
	}
	if port, ok := req.CLIOptions.Port().Get(); !ok || port != 2222 {
		t.Fatalf("port mismatch: (%d, %v)", port, ok)
	}
	if rdir, ok := req.RemoteDir.Get(); !ok || rdir.String() != "/opt/drop" {
		t.Fatalf("remote-dir mismatch: (%v, %v)", rdir, ok)
	}
	if req.RemoteCmd != "rz -be" || !req.UsePTY || req.Term != "vt100" || !req.RemoteOverwrite {
		t.Fatalf("remote flags mismatch: cmd=%q pty=%v term=%q ov=%v", req.RemoteCmd, req.UsePTY, req.Term, req.RemoteOverwrite)
	}
	if req.SymlinkPolicy != pathalg.SymlinkFollowOperatorSource || !req.Privilege.IsActive() || req.RememberAlias != "prod-web" {
		t.Fatalf("symlink/priv/remember mismatch: sym=%v priv=%+v alias=%q", req.SymlinkPolicy, req.Privilege, req.RememberAlias)
	}
	cfg, ok := req.Config.Get()
	if !ok || !cfg.EscapeCtrlChars() || cfg.WindowSize() != 65536 || cfg.BlockSize() != 4096 {
		t.Fatalf("effective config mismatch: (%+v, %v)", cfg, ok)
	}

	var view struct {
		OK               bool   `json:"ok"`
		Direction        string `json:"direction"`
		Target           string `json:"target"`
		RemoteDir        string `json:"remote_dir"`
		FilesSucceeded   int    `json:"files_succeeded"`
		BytesTransferred uint64 `json:"bytes_transferred"`
		OperationID      string `json:"operation_id"`
		TraceID          string `json:"trace_id"`
	}
	if err := jsonv2.Unmarshal(h.stdout.Bytes(), &view); err != nil {
		t.Fatalf("JSON unmarshal failed: %v raw=%q", err, h.stdout.String())
	}
	if !view.OK || view.Direction != "send" || view.Target != "web-01" || view.RemoteDir != "/opt/drop" ||
		view.FilesSucceeded != 2 || view.BytesTransferred != 2048 || view.OperationID == "" || view.TraceID == "" {
		t.Fatalf("JSON view mismatch: %+v", view)
	}
	if strings.Contains(h.stdout.String(), "\x1b[") {
		t.Fatalf("JSON output must contain zero ANSI sequences: %q", h.stdout.String())
	}

	// Disabled base config from config.yaml must stay disabled and fail closed.
	hDis := newZModemHarness(t, domi18n.LocaleEn, false)
	hDis.client.baseCfg = domzmodem.DisabledConfig()
	if c := cmdtransfer.RunZModem(ctx, hDis.rt, []string{"send", "web-01", "a.bin"}); c != clikit.ExitSSHError {
		t.Fatalf("disabled config expected ExitSSHError, got %d stderr=%q", c, hDis.stderr.String())
	}
}

func TestRunZModem_RecvConfirmOverwritePoliciesAndHints(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx := context.Background()

	// 1. Default non-interactive (--json): ConfirmDownload=false, OverwriteAsk downgrades to OverwriteNoClobber.
	hNonInt := newZModemHarness(t, domi18n.LocaleEn, false)
	code := cmdtransfer.RunZModem(ctx, hNonInt.rt, []string{
		"recv", "--json", "-d", "incoming", "--max-bytes", "64MiB", "--max-files", "32",
		"web-01", "/var/log/app.log",
	})
	if code != clikit.ExitOK {
		t.Fatalf("zmodem recv failed: code=%d stderr=%q", code, hNonInt.stderr.String())
	}
	req := hNonInt.client.lastRecvReq
	if dl, ok := req.LocalDir.Get(); !ok || dl.String() != "/work/demo/incoming" {
		t.Fatalf("LocalDir mismatch: (%v, %v)", dl, ok)
	}
	cfg, _ := req.Config.Get()
	if cfg.ConfirmDownload() || cfg.Overwrite() != domzmodem.OverwriteNoClobber ||
		cfg.MaxFileSize() != 64<<20 || cfg.MaxFiles() != 32 {
		t.Fatalf("non-interactive recv config mismatch: confirm=%v ov=%v maxB=%d maxF=%d",
			cfg.ConfirmDownload(), cfg.Overwrite(), cfg.MaxFileSize(), cfg.MaxFiles())
	}

	// 2. Interactive TTY without overwrite flag keeps OverwriteAsk; --confirm enables ConfirmDownload.
	hInt := newZModemHarness(t, domi18n.LocaleZh, true)
	code = cmdtransfer.RunZModem(ctx, hInt.rt, []string{
		"download", "--confirm", "web-01", "/tmp/a.txt",
	})
	if code != clikit.ExitOK {
		t.Fatalf("interactive download failed: code=%d stderr=%q", code, hInt.stderr.String())
	}
	cfgInt, _ := hInt.client.lastRecvReq.Config.Get()
	if !cfgInt.ConfirmDownload() || cfgInt.Overwrite() != domzmodem.OverwriteAsk {
		t.Fatalf("interactive recv config mismatch: confirm=%v ov=%v", cfgInt.ConfirmDownload(), cfgInt.Overwrite())
	}
	if !strings.Contains(hInt.stdout.String(), "ZMODEM 已下载") {
		t.Fatalf("expected ZH download summary, got %q", hInt.stdout.String())
	}

	// 3. Explicit --resume and custom --remote-cmd with zero remote file positionals.
	hRes := newZModemHarness(t, domi18n.LocaleEn, false)
	code = cmdtransfer.RunZModem(ctx, hRes.rt, []string{
		"recv", "--resume", "--remote-cmd", "sz /etc/hostname", "web-01",
	})
	if code != clikit.ExitOK {
		t.Fatalf("custom remote-cmd recv failed: code=%d stderr=%q", code, hRes.stderr.String())
	}
	if cfgRes, _ := hRes.client.lastRecvReq.Config.Get(); cfgRes.Overwrite() != domzmodem.OverwriteResume {
		t.Fatalf("expected OverwriteResume, got %v", cfgRes.Overwrite())
	}

	// 4. Config default download_dir is used when -d is omitted.
	hCfgDir := newZModemHarness(t, domi18n.LocaleEn, false)
	cfgDir, _ := pathalg.ParseLocalDir("/cfg/downloads")
	spec := domzmodem.DefaultConfigSpec()
	spec.DownloadDir = algebraic.Some(cfgDir)
	spec.Overwrite = domzmodem.OverwriteRename
	hCfgDir.client.baseCfg, _ = domzmodem.NewConfig(spec)
	if c := cmdtransfer.RunZModem(ctx, hCfgDir.rt, []string{"recv", "web-01", "/tmp/x"}); c != clikit.ExitOK {
		t.Fatalf("config download_dir recv failed: code=%d stderr=%q", c, hCfgDir.stderr.String())
	}
	if dl, ok := hCfgDir.client.lastRecvReq.LocalDir.Get(); !ok || dl.String() != "/cfg/downloads" {
		t.Fatalf("expected config download_dir /cfg/downloads, got (%v, %v)", dl, ok)
	}
	if cfgGot, _ := hCfgDir.client.lastRecvReq.Config.Get(); cfgGot.Overwrite() != domzmodem.OverwriteRename {
		t.Fatalf("expected config OverwriteRename preserved in non-interactive mode, got %v", cfgGot.Overwrite())
	}

	// 5. Hints on ErrAlreadyExists and ErrUnsupportedDirectTTY.
	hErr := newZModemHarness(t, domi18n.LocaleEn, false)
	hErr.client.recvErr = engine.ErrAlreadyExists
	if c := cmdtransfer.RunZModem(ctx, hErr.rt, []string{"recv", "web-01", "/tmp/x"}); c != clikit.ExitSSHError || !strings.Contains(hErr.stderr.String(), "--resume") {
		t.Fatalf("expected overwrite hint on ErrAlreadyExists: code=%d stderr=%q", c, hErr.stderr.String())
	}
	hTTY := newZModemHarness(t, domi18n.LocaleEn, false)
	hTTY.client.sendErr = domzmodem.ErrUnsupportedDirectTTY
	if c := cmdtransfer.RunZModem(ctx, hTTY.rt, []string{"send", "web-01", "a.bin"}); c != clikit.ExitSSHError || !strings.Contains(hTTY.stderr.String(), "ControlMaster") {
		t.Fatalf("expected ControlMaster hint on ErrUnsupportedDirectTTY: code=%d stderr=%q", c, hTTY.stderr.String())
	}
}

func TestRunZModem_ValidationConflictsAndRanges(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx := context.Background()

	cases := []struct {
		name string
		fn   func(*clikit.Runtime) int
		want string
	}{
		{
			name: "recv_force_and_noclobber_conflict",
			fn: func(rt *clikit.Runtime) int {
				return cmdtransfer.RunZModem(ctx, rt, []string{"recv", "-y", "-n", "web", "/a"})
			},
			want: "--no-clobber",
		},
		{
			name: "recv_rename_and_resume_conflict",
			fn: func(rt *clikit.Runtime) int {
				return cmdtransfer.RunZModem(ctx, rt, []string{"recv", "--rename", "--resume", "web", "/a"})
			},
			want: "--resume",
		},
		{
			name: "recv_confirm_and_noconfirm_conflict",
			fn: func(rt *clikit.Runtime) int {
				return cmdtransfer.RunZModem(ctx, rt, []string{"recv", "--confirm", "--no-confirm", "web", "/a"})
			},
			want: "--no-confirm",
		},
		{
			name: "send_window_too_small",
			fn: func(rt *clikit.Runtime) int {
				return cmdtransfer.RunZModem(ctx, rt, []string{"send", "-w", "512", "web", "a.bin"})
			},
			want: "--window",
		},
		{
			name: "send_block_size_too_large",
			fn: func(rt *clikit.Runtime) int {
				return cmdtransfer.RunZModem(ctx, rt, []string{"send", "--block-size", "16384", "web", "a.bin"})
			},
			want: "--block-size",
		},
		{
			name: "send_symlink_policy_skip_rejected",
			fn: func(rt *clikit.Runtime) int {
				return cmdtransfer.RunZModem(ctx, rt, []string{"send", "--symlink-policy", "skip", "web", "a.bin"})
			},
			want: "--symlink-policy",
		},
		{
			name: "send_missing_file",
			fn:   func(rt *clikit.Runtime) int { return cmdtransfer.RunZModem(ctx, rt, []string{"send", "web"}) },
			want: "zmodem send",
		},
		{
			name: "recv_missing_file_without_remote_cmd",
			fn:   func(rt *clikit.Runtime) int { return cmdtransfer.RunZModem(ctx, rt, []string{"recv", "web"}) },
			want: "zmodem recv",
		},
		{
			name: "rz_overwrite_conflict",
			fn:   func(rt *clikit.Runtime) int { return cmdtransfer.RunRZ(ctx, rt, []string{"-y", "--rename"}) },
			want: "--rename",
		},
		{
			name: "rz_unexpected_positional",
			fn:   func(rt *clikit.Runtime) int { return cmdtransfer.RunRZ(ctx, rt, []string{"extra.bin"}) },
			want: "extra.bin",
		},
		{
			name: "sz_missing_file",
			fn:   func(rt *clikit.Runtime) int { return cmdtransfer.RunSZ(ctx, rt, []string{"-e"}) },
			want: "sz",
		},
		{
			name: "rz_max_files_overflow",
			fn:   func(rt *clikit.Runtime) int { return cmdtransfer.RunRZ(ctx, rt, []string{"--max-files", "70000"}) },
			want: "--max-files",
		},
		{
			name: "rz_max_bytes_overflow",
			fn:   func(rt *clikit.Runtime) int { return cmdtransfer.RunRZ(ctx, rt, []string{"--max-bytes", "20GiB"}) },
			want: "--max-bytes",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newZModemHarness(t, domi18n.LocaleEn, false)
			code := tc.fn(h.rt)
			if code != clikit.ExitUsage || h.factoryCalls != 0 || h.localCalls != 0 {
				t.Fatalf("%s expected ExitUsage & 0 calls: code=%d factory=%d local=%d err=%q",
					tc.name, code, h.factoryCalls, h.localCalls, h.stderr.String())
			}
			if !strings.Contains(h.stderr.String(), tc.want) {
				t.Fatalf("%s stderr missing %q: %q", tc.name, tc.want, h.stderr.String())
			}
		})
	}
}

func TestRunRZAndSZ_InitFreeJSONRejectionAndZeroStdoutPollution(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx := context.Background()

	assertStdioZModemRejectsJSON(t, ctx)
	assertStdioRZInitFreeAndZeroStdout(t, ctx)
	assertStdioSZQuietAndFailureBehavior(t, ctx)
}

func assertStdioZModemRejectsJSON(t *testing.T, ctx context.Context) {
	t.Helper()
	for _, tc := range []struct {
		name string
		run  func(*clikit.Runtime) int
	}{
		{"rz_json", func(rt *clikit.Runtime) int { return cmdtransfer.RunRZ(ctx, rt, []string{"--json"}) }},
		{"sz_json", func(rt *clikit.Runtime) int { return cmdtransfer.RunSZ(ctx, rt, []string{"--json", "a.bin"}) }},
		{"zmodem_rz_json", func(rt *clikit.Runtime) int { return cmdtransfer.RunZModem(ctx, rt, []string{"rz", "--json"}) }},
		{"zmodem_sz_json", func(rt *clikit.Runtime) int { return cmdtransfer.RunZModem(ctx, rt, []string{"sz", "--json", "a.bin"}) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newZModemHarness(t, domi18n.LocaleEn, false)
			code := tc.run(h.rt)
			if code != clikit.ExitUsage || h.factoryCalls != 0 || h.localCalls != 0 {
				t.Fatalf("%s expected ExitUsage & 0 calls: code=%d factory=%d local=%d", tc.name, code, h.factoryCalls, h.localCalls)
			}
			if h.stderr.Len() != 0 {
				t.Fatalf("%s JSON error mode stderr should be empty: %q", tc.name, h.stderr.String())
			}
			var env clikit.ErrorEnvelope
			if err := jsonv2.Unmarshal(h.stdout.Bytes(), &env); err != nil || env.OK || env.ErrorCode != "usage_error" || !strings.Contains(env.Error, "--json") {
				t.Fatalf("%s JSON error envelope mismatch: err=%v env=%+v raw=%q", tc.name, err, env, h.stdout.String())
			}
		})
	}
}

func assertStdioRZInitFreeAndZeroStdout(t *testing.T, ctx context.Context) {
	t.Helper()
	hRZ := newZModemHarness(t, domi18n.LocaleEn, false)
	if code := cmdtransfer.RunRZ(ctx, hRZ.rt, []string{"-b", "-e", "-w", "32768", "--block-size", "1024", "-d", "drop", "--no-raw-tty"}); code != clikit.ExitOK {
		t.Fatalf("rz failed: code=%d stderr=%q", code, hRZ.stderr.String())
	}
	if hRZ.factoryCalls != 0 || hRZ.localCalls != 1 {
		t.Fatalf("rz must be init-free (factory=0, local=1), got factory=%d local=%d", hRZ.factoryCalls, hRZ.localCalls)
	}
	if hRZ.stdout.Len() != 0 {
		t.Fatalf("rz must NEVER write UI/summary text to wire stdout: %q", hRZ.stdout.String())
	}
	if !strings.Contains(hRZ.stderr.String(), "zmodem received 1 file(s)") {
		t.Fatalf("expected rz summary on stderr, got %q", hRZ.stderr.String())
	}
	reqRZ := hRZ.lastLocalReq
	if reqRZ.Direction != domzmodem.DirectionReceive || reqRZ.Config.ConfirmDownload() ||
		reqRZ.Config.Overwrite() != domzmodem.OverwriteNoClobber || !reqRZ.Config.EscapeCtrlChars() ||
		reqRZ.Config.WindowSize() != 32768 || reqRZ.Config.BlockSize() != 1024 || !reqRZ.DisableRawTTY {
		t.Fatalf("rz LocalZModemRequest mismatch: %+v", reqRZ)
	}
	if dl, ok := reqRZ.DownloadDir.Get(); !ok || dl.String() != "/work/demo/drop" {
		t.Fatalf("rz DownloadDir mismatch: (%v, %v)", dl, ok)
	}
}

func assertStdioSZQuietAndFailureBehavior(t *testing.T, ctx context.Context) {
	t.Helper()
	hSZ := newZModemHarness(t, domi18n.LocaleEn, false)
	if code := cmdtransfer.RunSZ(ctx, hSZ.rt, []string{"-b", "-q", "-e", "doc.txt", "/tmp/img.bin"}); code != clikit.ExitOK {
		t.Fatalf("sz failed: code=%d stderr=%q", code, hSZ.stderr.String())
	}
	if hSZ.factoryCalls != 0 || hSZ.localCalls != 1 || hSZ.stdout.Len() != 0 || hSZ.stderr.Len() != 0 {
		t.Fatalf("sz -q expected 0 factory, 1 local, empty stdout/stderr: factory=%d local=%d out=%q err=%q",
			hSZ.factoryCalls, hSZ.localCalls, hSZ.stdout.String(), hSZ.stderr.String())
	}
	if !hSZ.lastLocalReq.SendRZPrefix || !hSZ.lastLocalReq.Quiet || !hSZ.lastLocalReq.NoProgress || len(hSZ.lastLocalReq.LocalFiles) != 2 {
		t.Fatalf("sz LocalZModemRequest mismatch: %+v", hSZ.lastLocalReq)
	}

	hFail := newZModemHarness(t, domi18n.LocaleEn, false)
	hFail.localErr = errors.Join(domzmodem.ErrAborted)
	if code := cmdtransfer.RunRZ(ctx, hFail.rt, nil); code != clikit.ExitGeneral || hFail.stdout.Len() != 0 || hFail.stderr.Len() == 0 {
		t.Fatalf("rz runtime err expected ExitGeneral & stderr only: code=%d out=%q err=%q", code, hFail.stdout.String(), hFail.stderr.String())
	}
}

func TestRunZModem_SubcommandHelpBilingual(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx := context.Background()

	cases := []struct {
		args    []string
		wantSub string
	}{
		{[]string{"--help"}, "xops zmodem"},
		{[]string{"help", "send"}, "xops zmodem send"},
		{[]string{"help", "upload"}, "xops zmodem send"},
		{[]string{"help", "recv"}, "xops zmodem recv"},
		{[]string{"help", "download"}, "xops zmodem recv"},
		{[]string{"help", "rz"}, "xops rz"},
		{[]string{"help", "sz"}, "xops sz"},
		{[]string{"help", "--lang", "zh", "send"}, "用法："},
		{[]string{"send", "--lang", "zh", "-h"}, "用法："},
		{[]string{"recv", "--lang", "zh", "-h"}, "用法："},
	}
	for _, tc := range cases {
		h := newZModemHarness(t, domi18n.LocaleEn, false)
		if code := cmdtransfer.RunZModem(ctx, h.rt, tc.args); code != clikit.ExitOK || h.factoryCalls != 0 || !strings.Contains(h.stdout.String(), tc.wantSub) {
			t.Fatalf("zmodem %v help failed: code=%d calls=%d out=%q err=%q",
				tc.args, code, h.factoryCalls, h.stdout.String(), h.stderr.String())
		}
	}
}
