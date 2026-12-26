package main

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/domain/security"
	domzmodem "github.com/wentf9/xops-cli/core/domain/zmodem"
	"github.com/wentf9/xops-cli/core/engine"
	"github.com/wentf9/xops-cli/core/osfs"
	"github.com/wentf9/xops-cli/core/ports"
	"github.com/wentf9/xops-cli/internal/entry/cli"
	"github.com/wentf9/xops-cli/internal/entry/cli/clikit"
	"github.com/wentf9/xops-cli/internal/host/sys"
	"github.com/wentf9/xops-cli/internal/i18n"
	"github.com/wentf9/xops-cli/internal/termstyle"
)

const (
	localZModemProgressInterval = 80 * time.Millisecond
	localZModemClearLineSeq     = "\r\x1b[K"
)

func runLocalZModemSubEntry(
	ctx context.Context,
	req cli.LocalZModemRequest,
	hostColor termstyle.HostCaps,
) (engine.ZModemTransferSummary, error) {
	term, err := buildTerminalAdapter(req.Stdin, req.Stdout)
	if err != nil {
		return engine.ZModemTransferSummary{Direction: req.Direction}, i18n.Wrap(
			err,
			i18n.KeyCmdInitComponentFailed,
			i18n.Msg("component", i18n.NewMessage(i18n.KeyCmdCompTerminalAdapter)),
		)
	}
	deps := engine.ZModemLocalStdioDeps{
		ScopedFS:       osfs.NewScopedRootFS(),
		OperatorReadFS: osfs.NewOperatorReadFS(),
		Terminal:       term,
		Clock:          sys.NewSystemClock(),
		Entropy:        sys.NewCryptoEntropy(),
	}
	stderrTTY := sys.IsStreamTTY(req.Stderr)
	effHost := hostColor
	if effHost == (termstyle.HostCaps{}) {
		effHost = termstyle.HostCaps{
			Env:    sys.DetectColorEnv(sys.NewSystemEnv()),
			Stderr: termstyle.StreamCaps{IsTTY: stderrTTY},
		}
	}
	return runLocalZModemWithDeps(ctx, req, deps, stderrTTY, effHost)
}

func runLocalZModemWithDeps(
	ctx context.Context,
	req cli.LocalZModemRequest,
	deps engine.ZModemLocalStdioDeps,
	stderrIsTTY bool,
	hostColor termstyle.HostCaps,
) (engine.ZModemTransferSummary, error) {
	if ctx == nil {
		return engine.ZModemTransferSummary{Direction: req.Direction}, ports.ErrNilContext
	}
	if err := ctx.Err(); err != nil {
		return engine.ZModemTransferSummary{Direction: req.Direction}, err
	}
	if !req.Direction.IsValid() {
		return engine.ZModemTransferSummary{}, i18n.EF(
			clikit.ErrUsage,
			i18n.KeyCLIZModemInvalidDirection,
			i18n.BoundStr("direction", req.Direction.String()),
		)
	}
	if !req.Config.IsValid() {
		return engine.ZModemTransferSummary{Direction: req.Direction}, domzmodem.ErrInvalidConfig
	}

	var prog *localZModemProgressWriter
	if req.Stderr != nil && stderrIsTTY && !req.Quiet && !req.NoProgress && !hostColor.Env.IsTermDumb() {
		st := termstyle.Policy{
			Mode:    req.ColorMode,
			JSONOut: false,
			Host:    hostColor,
		}.StderrStyler()
		prog = newLocalZModemProgressWriter(req.Stderr, deps.Clock, st)
		defer prog.Clear()
	}

	onProgress := composeLocalZModemProgress(prog, req.OnProgress)
	switch req.Direction {
	case domzmodem.DirectionReceive:
		dlDir, ok := req.DownloadDir.Get()
		if !ok || !dlDir.IsValid() {
			return engine.ZModemTransferSummary{Direction: req.Direction}, i18n.EF(
				clikit.ErrUsage,
				i18n.KeyCLIInvalidField,
				i18n.Msg("field", i18n.NewMessage(i18n.KeyCLIZModemFieldLocalDir)),
				i18n.Str("value", ""),
			)
		}
		return engine.RunLocalRZ(ctx, deps, engine.ZModemLocalRZRequest{
			Stdin:         req.Stdin,
			Stdout:        req.Stdout,
			DownloadDir:   dlDir,
			Config:        algebraic.Some(req.Config),
			OnProgress:    onProgress,
			DisableRawTTY: req.DisableRawTTY,
		})
	case domzmodem.DirectionSend:
		return engine.RunLocalSZ(ctx, deps, engine.ZModemLocalSZRequest{
			Stdin:         req.Stdin,
			Stdout:        req.Stdout,
			LocalFiles:    req.LocalFiles,
			SymlinkPolicy: req.SymlinkPolicy,
			Config:        algebraic.Some(req.Config),
			SendRZPrefix:  req.SendRZPrefix,
			OnProgress:    onProgress,
			DisableRawTTY: req.DisableRawTTY,
		})
	default:
		return engine.ZModemTransferSummary{}, i18n.EF(
			clikit.ErrUsage,
			i18n.KeyCLIZModemInvalidDirection,
			i18n.BoundStr("direction", req.Direction.String()),
		)
	}
}

func composeLocalZModemProgress(prog *localZModemProgressWriter, extra engine.ZModemProgressFunc) engine.ZModemProgressFunc {
	if prog == nil && extra == nil {
		return nil
	}
	return func(snap engine.ZModemProgressSnapshot) {
		if prog != nil {
			prog.Update(snap)
		}
		if extra != nil {
			extra(snap)
		}
	}
}

type localZModemProgressWriter struct {
	out   io.Writer
	clk   ports.Clock
	style termstyle.Styler

	mu           sync.Mutex
	lastRenderAt time.Time
	hasRendered  bool
}

func newLocalZModemProgressWriter(out io.Writer, clk ports.Clock, st termstyle.Styler) *localZModemProgressWriter {
	return &localZModemProgressWriter{
		out:   out,
		clk:   clk,
		style: st,
	}
}

func (w *localZModemProgressWriter) now() time.Time {
	if w.clk != nil {
		return w.clk.Now()
	}
	return time.Now()
}

func (w *localZModemProgressWriter) Update(snap engine.ZModemProgressSnapshot) {
	if w == nil || w.out == nil {
		return
	}
	now := w.now()
	isDone := snap.Stage == "done" || snap.Stage == "completed" ||
		(snap.FileTotalBytes > 0 && snap.FileBytes >= uint64(snap.FileTotalBytes))

	w.mu.Lock()
	defer w.mu.Unlock()
	if w.hasRendered && !isDone && now.Sub(w.lastRenderAt) < localZModemProgressInterval {
		return
	}
	line := formatLocalZModemProgressLine(snap, w.style)
	_, _ = io.WriteString(w.out, localZModemClearLineSeq+line)
	w.lastRenderAt = now
	w.hasRendered = true
}

func (w *localZModemProgressWriter) Clear() {
	if w == nil || w.out == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.hasRendered {
		return
	}
	_, _ = io.WriteString(w.out, localZModemClearLineSeq)
	w.hasRendered = false
}

func formatLocalZModemProgressLine(snap engine.ZModemProgressSnapshot, st termstyle.Styler) string {
	name := strings.TrimSpace(security.StripTerminalEscapes(snap.FileName, security.TerminalStripOptions{}))
	if name == "" {
		name = "zmodem"
	}
	dirTag := "rz"
	if snap.Direction == domzmodem.DirectionSend {
		dirTag = "sz"
	}
	cur := formatLocalIEC(snap.FileBytes)
	var progressPart string
	if snap.FileTotalBytes > 0 {
		total := uint64(snap.FileTotalBytes)
		pct := min((snap.FileBytes*100)/total, 100)
		progressPart = fmt.Sprintf("%3d%% %s/%s", pct, cur, formatLocalIEC(total))
	} else {
		progressPart = cur
	}
	ratePart := ""
	if snap.RateBytesPerSec > 0 {
		ratePart = " " + formatLocalIEC(snap.RateBytesPerSec) + "/s"
	}
	prefix := st.Paint(termstyle.RoleAccent, "["+dirTag+"]")
	return fmt.Sprintf("%s %s %s%s", prefix, name, progressPart, ratePart)
}

func formatLocalIEC(n uint64) string {
	if n < 1024 {
		return fmt.Sprintf("%dB", n)
	}
	units := [...]string{"KiB", "MiB", "GiB", "TiB", "PiB", "EiB"}
	val := float64(n) / 1024.0
	idx := 0
	for val >= 1023.95 && idx < len(units)-1 {
		val /= 1024.0
		idx++
	}
	return fmt.Sprintf("%.1f%s", val, units[idx])
}
