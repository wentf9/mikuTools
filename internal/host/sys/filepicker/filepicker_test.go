package filepicker_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/domain/execution"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	"github.com/wentf9/xops-cli/core/ports"
	"github.com/wentf9/xops-cli/internal/host/sys/filepicker"
)

type mapEnv map[string]string

func (m mapEnv) LookupEnv(key string) (string, bool) {
	v, ok := m[key]
	return v, ok
}

func (m mapEnv) Environ() map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func (m mapEnv) LookupLocalIdentity() (ports.LocalIdentityInfo, error) {
	return ports.NewLocalIdentityInfo(ports.LocalIdentityInfoSpec{
		LocalHost: "test-host",
		LocalUser: "tester",
		HomeDir:   "/home/tester",
	})
}

func TestHasLocalDesktopForOS(t *testing.T) {
	tests := []struct {
		name string
		goos string
		env  ports.EnvPort
		want bool
	}{
		{name: "nil_env_fails_closed", goos: "linux", env: nil, want: false},
		{name: "linux_wayland", goos: "linux", env: mapEnv{"WAYLAND_DISPLAY": "wayland-0"}, want: true},
		{name: "linux_x11", goos: "linux", env: mapEnv{"DISPLAY": ":0"}, want: true},
		{name: "linux_headless", goos: "linux", env: mapEnv{"TERM": "xterm-256color"}, want: false},
		{name: "freebsd_x11", goos: "freebsd", env: mapEnv{"DISPLAY": ":0"}, want: true},
		{name: "freebsd_headless", goos: "freebsd", env: mapEnv{}, want: false},
		{name: "linux_ssh_connection_suppresses_x11", goos: "linux", env: mapEnv{"DISPLAY": ":0", "SSH_CONNECTION": "10.0.0.1 12345 10.0.0.2 22"}, want: false},
		{name: "linux_ssh_client_suppresses_wayland", goos: "linux", env: mapEnv{"WAYLAND_DISPLAY": "wayland-0", "SSH_CLIENT": "10.0.0.1 12345 22"}, want: false},
		{name: "linux_ssh_tty_suppresses_x11", goos: "linux", env: mapEnv{"DISPLAY": ":0", "SSH_TTY": "/dev/pts/1"}, want: false},
		{name: "darwin_local", goos: "darwin", env: mapEnv{"TERM_PROGRAM": "iTerm.app"}, want: true},
		{name: "darwin_ssh_suppressed", goos: "darwin", env: mapEnv{"SSH_CONNECTION": "10.0.0.1 12345 10.0.0.2 22"}, want: false},
		{name: "windows_local", goos: "windows", env: mapEnv{"SESSIONNAME": "Console"}, want: true},
		{name: "windows_services_suppressed", goos: "windows", env: mapEnv{"SESSIONNAME": "Services"}, want: false},
		{name: "windows_ssh_suppressed", goos: "windows", env: mapEnv{"SSH_CONNECTION": "10.0.0.1 12345 10.0.0.2 22"}, want: false},
		{name: "unsupported_os", goos: "plan9", env: mapEnv{"DISPLAY": ":0"}, want: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := filepicker.HasLocalDesktopForOS(tc.goos, tc.env); got != tc.want {
				t.Fatalf("HasLocalDesktopForOS(%q, %v) = %v, want %v", tc.goos, tc.env, got, tc.want)
			}
		})
	}

	var zero filepicker.NativePicker
	if zero.HasLocalDesktop() {
		t.Fatal("zero NativePicker must fail closed on HasLocalDesktop")
	}
}

func TestDecodeFileURI(t *testing.T) {
	good := []struct {
		raw  string
		want string
	}{
		{"file:///tmp/hello.txt", "/tmp/hello.txt"},
		{"file://localhost/tmp/hello.txt", "/tmp/hello.txt"},
		{"file://LOCALHOST/tmp/hello.txt", "/tmp/hello.txt"},
		{"file:///home/alice/my%20report%20%231.pdf", "/home/alice/my report #1.pdf"},
		{"file:///tmp/%E4%B8%AD%E6%96%87%E6%96%87%E6%A1%A3.txt", "/tmp/\u4e2d\u6587\u6587\u6863.txt"},
		{"file:///tmp/question%3Fmark.log", "/tmp/question?mark.log"},
	}
	for _, tc := range good {
		got, err := filepicker.DecodeFileURI(tc.raw)
		if err != nil || got != tc.want {
			t.Fatalf("DecodeFileURI(%q) = (%q, %v), want (%q, nil)", tc.raw, got, err, tc.want)
		}
	}

	bad := []string{
		"",
		"/tmp/no-scheme.txt",
		"http://localhost/tmp/a.txt",
		"file://evil.example/etc/passwd",
		"file://user@localhost/tmp/a.txt",
		"file://localhost:8080/tmp/a.txt",
		"file:///tmp/bad%00null.txt",
		"file:///tmp/raw\x00null.txt",
		"file:///tmp/line\nbreak.txt",
		"file:///tmp/bad%ZZescape.txt",
		"file:///tmp/trunc%2",
		"file:///tmp/trunc%",
		"file:///tmp/invalid%FFutf8.txt",
		"file:///tmp/query.txt?foo=bar",
		"file:///tmp/frag.txt#sec",
		"file://",
		"file://localhost",
	}
	for _, raw := range bad {
		got, err := filepicker.DecodeFileURI(raw)
		if !errors.Is(err, ports.ErrCorruptData) {
			t.Fatalf("DecodeFileURI(%q) = (%q, %v), want ErrCorruptData", raw, got, err)
		}
	}
}

func TestParseSessionBusUnixSocket(t *testing.T) {
	good := []struct {
		addr string
		want string
	}{
		{"unix:path=/run/user/1000/bus", "/run/user/1000/bus"},
		{"unix:path=/run/user/1000/bus,guid=0123456789abcdef", "/run/user/1000/bus"},
		{"unix:path=/tmp/my%20bus/sock", "/tmp/my bus/sock"},
	}
	for _, tc := range good {
		got, err := filepicker.ParseSessionBusUnixSocket(tc.addr)
		if err != nil || got != tc.want {
			t.Fatalf("ParseSessionBusUnixSocket(%q) = (%q, %v), want (%q, nil)", tc.addr, got, err, tc.want)
		}
	}

	bad := []string{
		"",
		"tcp:host=127.0.0.1,port=1234",
		"unix:abstract=/tmp/dbus-abc",
		"unix:path=/run/user/1000/bus;unix:path=/tmp/other",
		"unix:path=relative/bus",
		"unix:path=/tmp/a%00b",
		"unix:path=/tmp/a,path=/tmp/b",
		"unix:guid=abc",
		"unix:path=/tmp/a,unknown=1",
	}
	for _, addr := range bad {
		if got, err := filepicker.ParseSessionBusUnixSocket(addr); !errors.Is(err, ports.ErrUnsupported) {
			t.Fatalf("ParseSessionBusUnixSocket(%q) = (%q, %v), want ErrUnsupported", addr, got, err)
		}
	}
}

func TestParseWin32OpenFileNameBuffer(t *testing.T) {
	encodeMulti := func(parts ...string) []uint16 {
		var out []uint16
		for _, p := range parts {
			out = append(out, utf16.Encode([]rune(p))...)
			out = append(out, 0)
		}
		out = append(out, 0)
		return out
	}

	t.Run("empty", func(t *testing.T) {
		got, err := filepicker.ParseWin32OpenFileNameBuffer([]uint16{0, 0})
		if err != nil || len(got) != 0 {
			t.Fatalf("empty buffer = (%v, %v), want (nil, nil)", got, err)
		}
	})

	t.Run("single_file", func(t *testing.T) {
		buf := encodeMulti(`C:\Users\Alice\report.pdf`)
		got, err := filepicker.ParseWin32OpenFileNameBuffer(buf)
		want := []string{`C:\Users\Alice\report.pdf`}
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("single = (%v, %v), want %v", got, err, want)
		}
	})

	t.Run("multi_file_and_dedup", func(t *testing.T) {
		buf := encodeMulti(`C:\Users\Alice\work`, "a.txt", "b space.bin", "a.txt", "\u4e2d\u6587.log")
		got, err := filepicker.ParseWin32OpenFileNameBuffer(buf)
		want := []string{
			`C:\Users\Alice\work\a.txt`,
			`C:\Users\Alice\work\b space.bin`,
			`C:\Users\Alice\work\` + "\u4e2d\u6587.log",
		}
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("multi = (%v, %v), want %v", got, err, want)
		}
	})

	t.Run("drive_root_multi_no_double_backslash", func(t *testing.T) {
		buf := encodeMulti(`C:\`, "boot.ini", "notes.txt")
		got, err := filepicker.ParseWin32OpenFileNameBuffer(buf)
		want := []string{`C:\boot.ini`, `C:\notes.txt`}
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("root multi = (%v, %v), want %v", got, err, want)
		}
	})

	t.Run("truncated_without_double_null", func(t *testing.T) {
		buf := utf16.Encode([]rune(`C:\Users\Alice\file.txt`))
		if _, err := filepicker.ParseWin32OpenFileNameBuffer(buf); !errors.Is(err, ports.ErrLimitExceeded) {
			t.Fatalf("truncated buffer expected ErrLimitExceeded, got %v", err)
		}
	})

	t.Run("rejects_traversal_component", func(t *testing.T) {
		buf := encodeMulti(`C:\Users\Alice`, `..\secret.txt`)
		if _, err := filepicker.ParseWin32OpenFileNameBuffer(buf); !errors.Is(err, ports.ErrCorruptData) {
			t.Fatalf("traversal component expected ErrCorruptData, got %v", err)
		}
	})
}

func TestBuildArgsNoInjection(t *testing.T) {
	dir, err := pathalg.ParseLocalDir("/home/alice/work")
	if err != nil {
		t.Fatalf("ParseLocalDir: %v", err)
	}
	maliciousTitle := `"; do shell script "id" #` + "\x1b[31m"
	opts := filepicker.PickOptions{
		Title:       maliciousTitle,
		InitialDir:  algebraic.Some(dir),
		MultiSelect: true,
	}

	osa := filepicker.BuildAppleScriptArgs(opts)
	sepIdx := slices.Index(osa, "--")
	if sepIdx < 2 || sepIdx+2 >= len(osa) || osa[sepIdx+1] != "/home/alice/work" {
		t.Fatalf("unexpected osascript args: %#v", osa)
	}
	for _, scriptArg := range osa[:sepIdx] {
		if strings.Contains(scriptArg, "do shell script") || strings.Contains(scriptArg, "/home/alice/work") {
			t.Fatalf("AppleScript source must be static without user interpolation: %q", scriptArg)
		}
	}
	if strings.Contains(osa[sepIdx+2], "\x1b") {
		t.Fatalf("sanitized title must not contain ANSI escapes: %q", osa[sepIdx+2])
	}
	if _, pErr := ports.NewProcessSpec(ports.ProcessSpecInput{Command: "/usr/bin/osascript", Args: osa}); pErr != nil {
		t.Fatalf("osascript args must satisfy ports.NewProcessSpec: %v", pErr)
	}

	zen := filepicker.BuildZenityArgs(opts)
	if !slices.Contains(zen, "--file-selection") || !slices.Contains(zen, "--multiple") ||
		!slices.Contains(zen, `--separator=\n`) || !slices.Contains(zen, "--filename=/home/alice/work/") {
		t.Fatalf("unexpected zenity args: %#v", zen)
	}
	if _, pErr := ports.NewProcessSpec(ports.ProcessSpecInput{Command: "/usr/bin/zenity", Args: zen}); pErr != nil {
		t.Fatalf("zenity args must satisfy ports.NewProcessSpec: %v", pErr)
	}

	kd := filepicker.BuildKDialogArgs(opts)
	if len(kd) < 4 || kd[0] != "--getopenfilename" || kd[1] != "/home/alice/work" ||
		!slices.Contains(kd, "--multiple") || !slices.Contains(kd, "--separate-output") {
		t.Fatalf("unexpected kdialog args: %#v", kd)
	}
	if _, pErr := ports.NewProcessSpec(ports.ProcessSpecInput{Command: "/usr/bin/kdialog", Args: kd}); pErr != nil {
		t.Fatalf("kdialog args must satisfy ports.NewProcessSpec: %v", pErr)
	}

	// Verify dash-prefixed titles cannot be misparsed as separate options by zenity or kdialog.
	dashOpts := filepicker.PickOptions{Title: "--geometry", MultiSelect: true}
	if zenDash := filepicker.BuildZenityArgs(dashOpts); !slices.Contains(zenDash, "--title=--geometry") {
		t.Fatalf("zenity must pass dash-prefixed title via --title= form: %#v", zenDash)
	}
	if kdDash := filepicker.BuildKDialogArgs(dashOpts); !slices.Contains(kdDash, "--title=--geometry") || slices.Contains(kdDash, "--title") {
		t.Fatalf("kdialog must pass dash-prefixed title via --title= form: %#v", kdDash)
	}
	if _, pErr := ports.NewProcessSpec(ports.ProcessSpecInput{Command: "/usr/bin/kdialog", Args: filepicker.BuildKDialogArgs(dashOpts)}); pErr != nil {
		t.Fatalf("kdialog dash-title args must satisfy ports.NewProcessSpec: %v", pErr)
	}
}

func makeDialogProcResult(t *testing.T, code int32, stdout, stderr string, trunc bool) ports.ProcessResult {
	t.Helper()
	res, err := ports.NewProcessResult(ports.ProcessResultSpec{
		ExitStatus: execution.NewExitCode(code),
		Stdout:     []byte(stdout),
		Stderr:     []byte(stderr),
		Truncated:  trunc,
	})
	if err != nil {
		t.Fatalf("NewProcessResult: %v", err)
	}
	return res
}

func TestClassifyAppleScriptOutcome(t *testing.T) {
	got, err := filepicker.ClassifyAppleScriptOutcome(makeDialogProcResult(t, 0, "/tmp/a.txt\n/tmp/b c.txt\n/tmp/a.txt\n", "", false))
	if err != nil || got.Canceled || !slices.Equal(got.Paths, []string{"/tmp/a.txt", "/tmp/b c.txt"}) {
		t.Fatalf("osascript ok mismatch: (%+v, %v)", got, err)
	}
	got, err = filepicker.ClassifyAppleScriptOutcome(makeDialogProcResult(t, 1, "", "execution error: User canceled. (-128)\n", false))
	if err != nil || !got.Canceled || len(got.Paths) != 0 {
		t.Fatalf("osascript -128 must map to canceled: (%+v, %v)", got, err)
	}
	if _, err = filepicker.ClassifyAppleScriptOutcome(makeDialogProcResult(t, 1, "", "execution error: No user interaction allowed. (-1713)\n", false)); !errors.Is(err, ports.ErrUnsupported) {
		t.Fatalf("osascript -1713 expected ErrUnsupported, got %v", err)
	}
	if _, err = filepicker.ClassifyAppleScriptOutcome(makeDialogProcResult(t, 0, "/tmp/a\n", "", true)); !errors.Is(err, ports.ErrLimitExceeded) {
		t.Fatalf("osascript truncated expected ErrLimitExceeded, got %v", err)
	}
}

func TestClassifyZenityOutcome(t *testing.T) {
	got, err := filepicker.ClassifyZenityOutcome(makeDialogProcResult(t, 0, "/tmp/one.bin\r\n/tmp/two.bin\n", "", false))
	if err != nil || got.Canceled || !slices.Equal(got.Paths, []string{"/tmp/one.bin", "/tmp/two.bin"}) {
		t.Fatalf("zenity ok mismatch: (%+v, %v)", got, err)
	}
	got, err = filepicker.ClassifyZenityOutcome(makeDialogProcResult(t, 1, "", "", false))
	if err != nil || !got.Canceled {
		t.Fatalf("zenity exit 1 must map to canceled: (%+v, %v)", got, err)
	}
	if _, err = filepicker.ClassifyZenityOutcome(makeDialogProcResult(t, 1, "", "Gtk-WARNING **: cannot open display: :99", false)); !errors.Is(err, ports.ErrUnsupported) {
		t.Fatalf("zenity display error must map to ErrUnsupported, got %v", err)
	}
	if _, err = filepicker.ClassifyZenityOutcome(makeDialogProcResult(t, 255, "", "unexpected failure", false)); !errors.Is(err, ports.ErrUnsupported) {
		t.Fatalf("zenity exit 255 expected ErrUnsupported, got %v", err)
	}
}

func TestClassifyKDialogOutcome(t *testing.T) {
	got, err := filepicker.ClassifyKDialogOutcome(makeDialogProcResult(t, 0, "/tmp/k1.txt\n/tmp/k2.txt\n", "", false))
	if err != nil || got.Canceled || !slices.Equal(got.Paths, []string{"/tmp/k1.txt", "/tmp/k2.txt"}) {
		t.Fatalf("kdialog ok mismatch: (%+v, %v)", got, err)
	}
	got, err = filepicker.ClassifyKDialogOutcome(makeDialogProcResult(t, 1, "", "", false))
	if err != nil || !got.Canceled {
		t.Fatalf("kdialog exit 1 must map to canceled: (%+v, %v)", got, err)
	}
	if _, err = filepicker.ClassifyKDialogOutcome(makeDialogProcResult(t, 1, "", "qt.qpa.xcb: could not connect to display", false)); !errors.Is(err, ports.ErrUnsupported) {
		t.Fatalf("kdialog display error must map to ErrUnsupported, got %v", err)
	}
}
