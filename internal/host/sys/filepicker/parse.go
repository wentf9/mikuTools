package filepicker

import (
	"bytes"
	"net/url"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/wentf9/xops-cli/core/domain/execution"
	"github.com/wentf9/xops-cli/core/ports"
	"github.com/wentf9/xops-cli/internal/i18n"
)

func appleScriptLines(multiSelect bool) []string {
	if multiSelect {
		return []string{
			`on run argv`,
			`set initDir to item 1 of argv`,
			`set dlgTitle to item 2 of argv`,
			`if initDir is not "" and dlgTitle is not "" then`,
			`set chosen to choose file with prompt dlgTitle default location (POSIX file initDir) with multiple selections allowed`,
			`else if initDir is not "" then`,
			`set chosen to choose file default location (POSIX file initDir) with multiple selections allowed`,
			`else if dlgTitle is not "" then`,
			`set chosen to choose file with prompt dlgTitle with multiple selections allowed`,
			`else`,
			`set chosen to choose file with multiple selections allowed`,
			`end if`,
			`set out to ""`,
			`repeat with f in chosen`,
			`set out to out & POSIX path of f & linefeed`,
			`end repeat`,
			`return out`,
			`end run`,
		}
	}
	return []string{
		`on run argv`,
		`set initDir to item 1 of argv`,
		`set dlgTitle to item 2 of argv`,
		`if initDir is not "" and dlgTitle is not "" then`,
		`set chosen to choose file with prompt dlgTitle default location (POSIX file initDir)`,
		`else if initDir is not "" then`,
		`set chosen to choose file default location (POSIX file initDir)`,
		`else if dlgTitle is not "" then`,
		`set chosen to choose file with prompt dlgTitle`,
		`else`,
		`set chosen to choose file`,
		`end if`,
		`return (POSIX path of chosen) & linefeed`,
		`end run`,
	}
}

// DecodeFileURI strictly validates and decodes a local file:// URI returned by XDG Desktop Portal.
// Rejects non-file schemes, non-local hosts, query/fragment components, malformed percent-escapes,
// NUL bytes, non-absolute paths, and invalid UTF-8 sequences.
func DecodeFileURI(raw string) (string, error) {
	if !strings.HasPrefix(raw, "file://") || strings.ContainsAny(raw, "\x00\r\n?#") {
		return "", i18n.EF(ports.ErrCorruptData, i18n.KeyHostFilePickerInvalidURI, i18n.BoundStr("uri", raw))
	}
	rest := strings.TrimPrefix(raw, "file://")
	slashIdx := strings.IndexByte(rest, '/')
	if slashIdx < 0 {
		return "", i18n.EF(ports.ErrCorruptData, i18n.KeyHostFilePickerInvalidURI, i18n.BoundStr("uri", raw))
	}
	authority := rest[:slashIdx]
	rawPath := rest[slashIdx:]
	if authority != "" && !strings.EqualFold(authority, "localhost") {
		return "", i18n.EF(ports.ErrCorruptData, i18n.KeyHostFilePickerInvalidURI, i18n.BoundStr("uri", raw))
	}
	decoded, err := url.PathUnescape(rawPath)
	if err != nil || decoded == "" || !strings.HasPrefix(decoded, "/") ||
		strings.ContainsRune(decoded, 0) || !utf8.ValidString(decoded) {
		return "", i18n.EF(ports.ErrCorruptData, i18n.KeyHostFilePickerInvalidURI, i18n.BoundStr("uri", raw))
	}
	return decoded, nil
}

// ParseSessionBusUnixSocket extracts a single local filesystem unix:path= socket from DBUS_SESSION_BUS_ADDRESS.
func ParseSessionBusUnixSocket(address string) (string, error) {
	if !strings.HasPrefix(address, "unix:") || strings.Contains(address, ";") {
		return "", i18n.EF(ports.ErrUnsupported, i18n.KeyHostFilePickerDBusInvalidAddr)
	}
	var sock string
	for field := range strings.SplitSeq(strings.TrimPrefix(address, "unix:"), ",") {
		key, raw, ok := strings.Cut(field, "=")
		if !ok {
			return "", i18n.EF(ports.ErrUnsupported, i18n.KeyHostFilePickerDBusInvalidAddr)
		}
		val, err := url.PathUnescape(raw)
		if err != nil || val == "" || strings.ContainsRune(val, 0) {
			return "", i18n.EF(ports.ErrUnsupported, i18n.KeyHostFilePickerDBusInvalidAddr)
		}
		switch key {
		case "path":
			if sock != "" || !strings.HasPrefix(val, "/") {
				return "", i18n.EF(ports.ErrUnsupported, i18n.KeyHostFilePickerDBusInvalidAddr)
			}
			sock = val
		case "guid":
			continue
		default:
			return "", i18n.EF(ports.ErrUnsupported, i18n.KeyHostFilePickerDBusInvalidAddr)
		}
	}
	if sock == "" {
		return "", i18n.EF(ports.ErrUnsupported, i18n.KeyHostFilePickerDBusInvalidAddr)
	}
	return sock, nil
}

// ParseWin32OpenFileNameBuffer parses the NUL-delimited UTF-16 buffer produced by Win32 GetOpenFileNameW
// with OFN_EXPLORER | OFN_ALLOWMULTISELECT.
// Single selection format:  "C:\dir\file.txt\0\0"
// Multi selection format:   "C:\dir\0file1.txt\0file2.txt\0\0"
func ParseWin32OpenFileNameBuffer(buf []uint16) ([]string, error) {
	if len(buf) == 0 || buf[0] == 0 {
		return nil, nil
	}
	parts, terminated := splitUTF16NullStrings(buf)
	if !terminated {
		return nil, i18n.EF(ports.ErrLimitExceeded, i18n.KeyHostFilePickerBufferTooSmall)
	}
	if len(parts) == 0 {
		return nil, nil
	}
	if len(parts) == 1 {
		return []string{parts[0]}, nil
	}
	dir := parts[0]
	needSep := !strings.HasSuffix(dir, `\`) && !strings.HasSuffix(dir, "/")
	out := make([]string, 0, len(parts)-1)
	seen := make(map[string]bool, len(parts)-1)
	for _, name := range parts[1:] {
		if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
			return nil, i18n.EF(ports.ErrCorruptData, i18n.KeyHostFilePickerNativeFailed, i18n.Str("backend", "win32"))
		}
		full := dir + name
		if needSep {
			full = dir + `\` + name
		}
		if !seen[full] {
			seen[full] = true
			out = append(out, full)
		}
	}
	return out, nil
}

func splitUTF16NullStrings(buf []uint16) ([]string, bool) {
	var parts []string
	start := 0
	for i := 0; i < len(buf); i++ {
		if buf[i] != 0 {
			continue
		}
		if i == start {
			return parts, true
		}
		parts = append(parts, string(utf16.Decode(buf[start:i])))
		start = i + 1
	}
	return parts, false
}

// ParseLineSeparatedPaths parses newline-delimited absolute file paths from dialog tool stdout,
// deduplicating entries while preserving order.
func ParseLineSeparatedPaths(stdout []byte) []string {
	if len(stdout) == 0 {
		return nil
	}
	var out []string
	seen := make(map[string]bool)
	for line := range bytes.SplitSeq(stdout, []byte{'\n'}) {
		s := string(bytes.TrimSuffix(line, []byte{'\r'}))
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

// BuildAppleScriptArgs constructs static-script argv for /usr/bin/osascript without interpolating user strings.
// Each script line is passed via its own -e flag so every argument contains only printable characters accepted by ProcessSpec.
func BuildAppleScriptArgs(opts PickOptions) []string {
	lines := appleScriptLines(opts.MultiSelect)
	initDir := ""
	if dir, ok := opts.InitialDir.Get(); ok && dir.IsValid() && dir.IsAbs() {
		initDir = dir.String()
	}
	args := make([]string, 0, len(lines)*2+3)
	for _, line := range lines {
		args = append(args, "-e", line)
	}
	args = append(args, "--", initDir, sanitizeDialogTitle(opts.Title))
	return args
}

// BuildZenityArgs constructs static argv for zenity without invoking any shell.
// Uses printable `\n` which zenity expands via g_strcompress to a newline separator.
func BuildZenityArgs(opts PickOptions) []string {
	args := []string{"--file-selection", `--separator=\n`}
	if opts.MultiSelect {
		args = append(args, "--multiple")
	}
	if title := sanitizeDialogTitle(opts.Title); title != "" {
		args = append(args, "--title="+title)
	}
	if dir, ok := opts.InitialDir.Get(); ok && dir.IsValid() && dir.IsAbs() {
		args = append(args, "--filename="+strings.TrimRight(dir.String(), "/")+"/")
	}
	return args
}

// BuildKDialogArgs constructs static argv for kdialog without invoking any shell.
func BuildKDialogArgs(opts PickOptions) []string {
	dirArg := "."
	if dir, ok := opts.InitialDir.Get(); ok && dir.IsValid() && dir.IsAbs() {
		dirArg = dir.String()
	}
	args := []string{"--getopenfilename", dirArg}
	if opts.MultiSelect {
		args = append(args, "--multiple", "--separate-output")
	}
	if title := sanitizeDialogTitle(opts.Title); title != "" {
		args = append(args, "--title="+title)
	}
	return args
}

// ClassifyAppleScriptOutcome interprets osascript ProcessResult, mapping error -128 to user cancel.
func ClassifyAppleScriptOutcome(res ports.ProcessResult) (PickResult, error) {
	if !res.IsValid() {
		return PickResult{}, i18n.EF(ports.ErrUnsupported, i18n.KeyHostFilePickerNativeFailed, i18n.Str("backend", "osascript"))
	}
	if res.Succeeded() {
		if res.Truncated() {
			return PickResult{}, i18n.EF(ports.ErrLimitExceeded, i18n.KeyHostFilePickerBufferTooSmall)
		}
		paths := ParseLineSeparatedPaths(res.Stdout())
		if len(paths) == 0 {
			return PickResult{Canceled: true}, nil
		}
		return PickResult{Paths: paths}, nil
	}
	if strings.Contains(string(res.Stderr()), "(-128)") {
		return PickResult{Canceled: true}, nil
	}
	return PickResult{}, i18n.EF(ports.ErrUnsupported, i18n.KeyHostFilePickerNativeFailed, i18n.Str("backend", "osascript"))
}

// ClassifyZenityOutcome interprets zenity ProcessResult (exit 0 = selection, exit 1 = cancel unless display error).
func ClassifyZenityOutcome(res ports.ProcessResult) (PickResult, error) {
	if !res.IsValid() {
		return PickResult{}, i18n.EF(ports.ErrUnsupported, i18n.KeyHostFilePickerNativeFailed, i18n.Str("backend", "zenity"))
	}
	if res.Succeeded() {
		if res.Truncated() {
			return PickResult{}, i18n.EF(ports.ErrLimitExceeded, i18n.KeyHostFilePickerBufferTooSmall)
		}
		paths := ParseLineSeparatedPaths(res.Stdout())
		if len(paths) == 0 {
			return PickResult{Canceled: true}, nil
		}
		return PickResult{Paths: paths}, nil
	}
	if code, ok := exitCodeOf(res.ExitStatus()); ok && code == 1 && !hasDisplayFailureStderr(res.Stderr()) {
		return PickResult{Canceled: true}, nil
	}
	return PickResult{}, i18n.EF(ports.ErrUnsupported, i18n.KeyHostFilePickerNativeFailed, i18n.Str("backend", "zenity"))
}

// ClassifyKDialogOutcome interprets kdialog ProcessResult (exit 0 = selection, exit 1 = cancel unless display error).
func ClassifyKDialogOutcome(res ports.ProcessResult) (PickResult, error) {
	if !res.IsValid() {
		return PickResult{}, i18n.EF(ports.ErrUnsupported, i18n.KeyHostFilePickerNativeFailed, i18n.Str("backend", "kdialog"))
	}
	if res.Succeeded() {
		if res.Truncated() {
			return PickResult{}, i18n.EF(ports.ErrLimitExceeded, i18n.KeyHostFilePickerBufferTooSmall)
		}
		paths := ParseLineSeparatedPaths(res.Stdout())
		if len(paths) == 0 {
			return PickResult{Canceled: true}, nil
		}
		return PickResult{Paths: paths}, nil
	}
	if code, ok := exitCodeOf(res.ExitStatus()); ok && code == 1 && !hasDisplayFailureStderr(res.Stderr()) {
		return PickResult{Canceled: true}, nil
	}
	return PickResult{}, i18n.EF(ports.ErrUnsupported, i18n.KeyHostFilePickerNativeFailed, i18n.Str("backend", "kdialog"))
}

func exitCodeOf(st execution.ExitStatus) (int32, bool) {
	if ec, ok := st.(*execution.ExitCode); ok && ec != nil && ec.IsValid() {
		return ec.Code()
	}
	return 0, false
}

func hasDisplayFailureStderr(stderr []byte) bool {
	low := strings.ToLower(string(stderr))
	return strings.Contains(low, "cannot open display") ||
		strings.Contains(low, "could not connect to display") ||
		strings.Contains(low, "could not connect to any x display") ||
		strings.Contains(low, "cannot connect to x server") ||
		strings.Contains(low, "qt.qpa.xcb") ||
		strings.Contains(low, "qt.qpa.plugin") ||
		strings.Contains(low, "no protocol specified")
}
