package sshfmt_test

import (
	"bytes"
	jsonv2 "encoding/json/v2"
	"errors"
	"slices"
	"strings"
	"testing"

	"go.uber.org/goleak"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/domain/execution"
	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	domzmodem "github.com/wentf9/xops-cli/core/domain/zmodem"
	"github.com/wentf9/xops-cli/core/engine"
	"github.com/wentf9/xops-cli/internal/entry/cli/clikit"
	"github.com/wentf9/xops-cli/internal/entry/cli/cmdssh/internal/sshfmt"
	rooti18n "github.com/wentf9/xops-cli/internal/i18n"
	"github.com/wentf9/xops-cli/internal/termstyle"
)

func TestParseSSHArgs_ZModemFlagsAndBoundaries(t *testing.T) {
	defer goleak.VerifyNone(t)

	// Pre-target full ZMODEM flags.
	p1, err := sshfmt.ParseSSHArgs([]string{
		"--zmodem",
		"--zmodem-dir", "~/Downloads",
		"--zmodem-picker", "tui",
		"--zmodem-overwrite", "no-clobber",
		"--zmodem-no-confirm",
		"node1",
	})
	if err != nil {
		t.Fatalf("ParseSSHArgs(pre-target zmodem) failed: %v", err)
	}
	if !p1.ZModem.EnabledSet || !p1.ZModem.Enabled || p1.ZModem.DisabledSet ||
		!p1.ZModem.DownloadDirSet || p1.ZModem.DownloadDirRaw != "~/Downloads" ||
		p1.ZModem.Picker.OrElse(domzmodem.FilePickerInvalid) != domzmodem.FilePickerTUI ||
		p1.ZModem.Overwrite.OrElse(domzmodem.OverwriteInvalid) != domzmodem.OverwriteNoClobber ||
		!p1.ZModem.NoConfirmSet || !p1.ZModem.NoConfirm {
		t.Fatalf("pre-target ZModem flags mismatch: %+v", p1.ZModem)
	}

	// Post-target ZMODEM flags before remote command.
	p2, err := sshfmt.ParseSSHArgs([]string{
		"node1",
		"--zmodem-dir", "./dl",
		"--zmodem-picker", "prompt",
		"--zmodem-overwrite", "overwrite",
		"uname", "-a",
	})
	if err != nil {
		t.Fatalf("ParseSSHArgs(post-target zmodem) failed: %v", err)
	}
	if p2.ZModem.EnabledSet || p2.ZModem.DisabledSet ||
		p2.ZModem.DownloadDirRaw != "./dl" ||
		p2.ZModem.Picker.OrElse(domzmodem.FilePickerInvalid) != domzmodem.FilePickerPrompt ||
		p2.ZModem.Overwrite.OrElse(domzmodem.OverwriteInvalid) != domzmodem.OverwriteForce ||
		!slices.Equal(p2.CommandArgs, []string{"uname", "-a"}) {
		t.Fatalf("post-target ZModem flags mismatch: zmodem=%+v cmd=%v", p2.ZModem, p2.CommandArgs)
	}

	// Remote command passthrough and '--' isolation must not parse remote --zmodem flags.
	pPass, err := sshfmt.ParseSSHArgs([]string{"node1", "echo", "--zmodem", "--no-zmodem"})
	if err != nil {
		t.Fatalf("ParseSSHArgs(remote passthrough) failed: %v", err)
	}
	if pPass.ZModem.HasAny() || !slices.Equal(pPass.CommandArgs, []string{"echo", "--zmodem", "--no-zmodem"}) {
		t.Fatalf("remote command --zmodem flags must pass through untouched: zm=%+v cmd=%v", pPass.ZModem, pPass.CommandArgs)
	}
	pDash, err := sshfmt.ParseSSHArgs([]string{"node1", "--", "--zmodem"})
	if err != nil {
		t.Fatalf("ParseSSHArgs(-- isolation) failed: %v", err)
	}
	if pDash.ZModem.HasAny() || !slices.Equal(pDash.CommandArgs, []string{"--zmodem"}) {
		t.Fatalf("post-'--' --zmodem must pass through untouched: zm=%+v cmd=%v", pDash.ZModem, pDash.CommandArgs)
	}

	// Mutual exclusion: --zmodem + --no-zmodem.
	for _, bad := range [][]string{
		{"--zmodem", "--no-zmodem", "node1"},
		{"--no-zmodem", "--zmodem", "node1"},
		{"node1", "--zmodem", "--no-zmodem"},
	} {
		_, mErr := sshfmt.ParseSSHArgs(bad)
		assertUsageErrID(t, "ssh "+strings.Join(bad, " "), mErr, rooti18n.KeyCLIMutuallyExclusiveFlags)
	}

	// Invalid enum / dir values must fail closed at parse time.
	for _, tc := range []struct {
		args   []string
		wantID domi18n.MessageID
	}{
		{[]string{"--zmodem-picker", "gui", "node1"}, rooti18n.KeyCLIInvalidFlagValueEnum},
		{[]string{"--zmodem-overwrite", "bogus", "node1"}, rooti18n.KeyCLIInvalidFlagValueEnum},
		{[]string{"--zmodem-dir", "", "node1"}, rooti18n.KeyCLIInvalidField},
		{[]string{"--zmodem-dir", "   ", "node1"}, rooti18n.KeyCLIInvalidField},
		{[]string{"--zmodem-dir", "//unc/share", "node1"}, rooti18n.KeyCLIInvalidField},
		{[]string{"--zmodem-dir", "/tmp/../etc", "node1"}, rooti18n.KeyCLIInvalidField},
		{[]string{"--zmodem-dir", "~//etc", "node1"}, rooti18n.KeyCLIInvalidField},
	} {
		_, vErr := sshfmt.ParseSSHArgs(tc.args)
		assertUsageErrID(t, "ssh "+strings.Join(tc.args, " "), vErr, tc.wantID)
	}

	// -h still short-circuits even when conflicting ZMODEM flags are present.
	pHelp, err := sshfmt.ParseSSHArgs([]string{"--zmodem", "--no-zmodem", "-h"})
	if err != nil || !pHelp.ShowHelp {
		t.Fatalf("help short-circuit failed: %+v err=%v", pHelp, err)
	}
}

func TestFinishExecOutcome_ZModemDirectTTYHintBilingualColorAndJSON(t *testing.T) {
	defer goleak.VerifyNone(t)

	cat, err := rooti18n.LoadCatalog()
	if err != nil {
		t.Fatalf("LoadCatalog: %v", err)
	}
	enHint := cat.For(domi18n.LocaleEn).T(rooti18n.KeyCLIHintZModemDirectTTY)
	zhHint := cat.For(domi18n.LocaleZh).T(rooti18n.KeyCLIHintZModemDirectTTY)
	outcome, err := execution.NewOutcomeNotStarted(execution.StartPhaseDial, "unsupported_direct_tty", "direct tty")
	if err != nil {
		t.Fatalf("NewOutcomeNotStarted: %v", err)
	}
	wrappedErr := errors.Join(engine.ErrUnsupported, domzmodem.ErrUnsupportedDirectTTY)

	// EN plain human stderr.
	var outEN, errEN bytes.Buffer
	rtEN := &clikit.Runtime{Stdout: &outEN, Stderr: &errEN, Catalog: cat, Localizer: cat.For(domi18n.LocaleEn)}
	if code := sshfmt.FinishExecOutcome(rtEN, outcome, wrappedErr, "", "", false); code != clikit.ExitSSHError {
		t.Fatalf("EN code=%d want %d", code, clikit.ExitSSHError)
	}
	if outEN.Len() != 0 || !strings.Contains(errEN.String(), enHint) ||
		!strings.Contains(errEN.String(), "-S none") ||
		!strings.Contains(errEN.String(), "-o ControlMaster=no") ||
		!strings.Contains(errEN.String(), "xops mux start") {
		t.Fatalf("EN direct-TTY hint mismatch: stdout=%q stderr=%q", outEN.String(), errEN.String())
	}

	// ZH plain human stderr.
	var outZH, errZH bytes.Buffer
	rtZH := &clikit.Runtime{Stdout: &outZH, Stderr: &errZH, Catalog: cat, Localizer: cat.For(domi18n.LocaleZh)}
	if code := sshfmt.FinishExecOutcome(rtZH, outcome, domzmodem.ErrUnsupportedDirectTTY, "", "", false); code != clikit.ExitSSHError {
		t.Fatalf("ZH code=%d want %d", code, clikit.ExitSSHError)
	}
	if outZH.Len() != 0 || !strings.Contains(errZH.String(), zhHint) {
		t.Fatalf("ZH direct-TTY hint mismatch: stdout=%q stderr=%q", outZH.String(), errZH.String())
	}

	// Colored stderr paints hint with cyan role.
	var errColor bytes.Buffer
	rtColor := &clikit.Runtime{
		Stderr:          &errColor,
		Catalog:         cat,
		Localizer:       cat.For(domi18n.LocaleEn),
		PreScannedColor: algebraic.Some(termstyle.ModeAlways),
	}
	_ = sshfmt.FinishExecOutcome(rtColor, outcome, wrappedErr, "", "", false)
	if !strings.Contains(errColor.String(), "\x1b[36m"+enHint+"\x1b[0m") {
		t.Fatalf("colored direct-TTY hint missing cyan ANSI: %q", errColor.String())
	}

	// JSON mode stays clean with canonical error_code and empty stderr.
	var outJSON, errJSON bytes.Buffer
	rtJSON := &clikit.Runtime{Stdout: &outJSON, Stderr: &errJSON, Catalog: cat, Localizer: cat.For(domi18n.LocaleEn)}
	if code := sshfmt.FinishExecOutcome(rtJSON, outcome, wrappedErr, "", "", true); code != clikit.ExitSSHError {
		t.Fatalf("JSON code=%d want %d", code, clikit.ExitSSHError)
	}
	if errJSON.Len() != 0 || strings.Contains(outJSON.String(), enHint) {
		t.Fatalf("JSON output polluted: stdout=%q stderr=%q", outJSON.String(), errJSON.String())
	}
	var view clikit.ExecOutcomeView
	if err := jsonv2.Unmarshal(outJSON.Bytes(), &view); err != nil || view.OK || view.ErrorCode != "zmodem_unsupported_direct_tty" {
		t.Fatalf("JSON ExecOutcomeView mismatch: err=%v view=%+v raw=%q", err, view, outJSON.String())
	}
}
