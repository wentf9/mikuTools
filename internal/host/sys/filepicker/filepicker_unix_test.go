//go:build linux || freebsd

package filepicker

import (
	"context"
	"errors"
	"io"
	"net"
	"slices"
	"testing"

	"github.com/godbus/dbus/v5"
	"github.com/wentf9/xops-cli/core/domain/execution"
	"github.com/wentf9/xops-cli/core/ports"
)

type stubEnv map[string]string

func (m stubEnv) LookupEnv(key string) (string, bool) {
	v, ok := m[key]
	return v, ok
}

func (m stubEnv) Environ() map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func (m stubEnv) LookupLocalIdentity() (ports.LocalIdentityInfo, error) {
	return ports.NewLocalIdentityInfo(ports.LocalIdentityInfoSpec{
		LocalHost: "test-host",
		LocalUser: "tester",
		HomeDir:   "/home/tester",
	})
}

type stubProcess struct {
	calls []ports.ProcessSpec
	fn    func(ctx context.Context, spec ports.ProcessSpec) (ports.ProcessResult, error)
}

func (s *stubProcess) Run(ctx context.Context, spec ports.ProcessSpec, _ io.Reader) (ports.ProcessResult, error) {
	s.calls = append(s.calls, spec)
	return s.fn(ctx, spec)
}

func (s *stubProcess) RunInteractive(context.Context, ports.ProcessSpec, ports.InteractiveProcessIO) (execution.ExitStatus, error) {
	return nil, ports.ErrUnsupported
}

func (s *stubProcess) DialStdio(context.Context, ports.ProcessSpec) (net.Conn, error) {
	return nil, ports.ErrUnsupported
}

func TestDecodePortalResponseBody(t *testing.T) {
	t.Run("success_and_dedup", func(t *testing.T) {
		body := []any{
			uint32(0),
			map[string]dbus.Variant{
				"uris": dbus.MakeVariant([]string{
					"file:///tmp/my%20file.txt",
					"file://localhost/tmp/%E4%B8%AD%E6%96%87.bin",
					"file:///tmp/my%20file.txt",
				}),
			},
		}
		got, err := decodePortalResponseBody(body)
		want := []string{"/tmp/my file.txt", "/tmp/\u4e2d\u6587.bin"}
		if err != nil || got.Canceled || !slices.Equal(got.Paths, want) {
			t.Fatalf("decodePortalResponseBody = (%+v, %v), want %v", got, err, want)
		}
	})

	t.Run("cancel_codes_1_and_2", func(t *testing.T) {
		for _, code := range []uint32{1, 2} {
			got, err := decodePortalResponseBody([]any{code, map[string]dbus.Variant{}})
			if err != nil || !got.Canceled || len(got.Paths) != 0 {
				t.Fatalf("code %d must map to canceled: (%+v, %v)", code, got, err)
			}
		}
	})

	t.Run("rejects_remote_host_or_nul_uri", func(t *testing.T) {
		for _, badURI := range []string{"file://remote.host/share/a.txt", "file:///tmp/bad%00.txt", "file:///tmp/%ZZ"} {
			body := []any{
				uint32(0),
				map[string]dbus.Variant{"uris": dbus.MakeVariant([]string{badURI})},
			}
			if _, err := decodePortalResponseBody(body); !errors.Is(err, ports.ErrCorruptData) {
				t.Fatalf("bad URI %q expected ErrCorruptData, got %v", badURI, err)
			}
		}
	})

	t.Run("malformed_body_rejected", func(t *testing.T) {
		if _, err := decodePortalResponseBody([]any{uint32(0)}); !errors.Is(err, ports.ErrCorruptData) {
			t.Fatalf("short body expected ErrCorruptData, got %v", err)
		}
		if _, err := decodePortalResponseBody([]any{"not-uint32", map[string]dbus.Variant{}}); !errors.Is(err, ports.ErrCorruptData) {
			t.Fatalf("bad code type expected ErrCorruptData, got %v", err)
		}
	})
}

func makeUnixProcRes(t *testing.T, code int32, stdout, stderr string) ports.ProcessResult {
	t.Helper()
	res, err := ports.NewProcessResult(ports.ProcessResultSpec{
		ExitStatus: execution.NewExitCode(code),
		Stdout:     []byte(stdout),
		Stderr:     []byte(stderr),
	})
	if err != nil {
		t.Fatalf("NewProcessResult: %v", err)
	}
	return res
}

func TestUnixNativePicker_PortalFallbackToZenity(t *testing.T) {
	proc := &stubProcess{
		fn: func(_ context.Context, _ ports.ProcessSpec) (ports.ProcessResult, error) {
			return makeUnixProcRes(t, 0, "/tmp/alpha.txt\n/tmp/beta.txt\n", ""), nil
		},
	}
	picker := NewNativePicker(Spec{
		Env:        stubEnv{"DISPLAY": ":0"},
		Process:    proc,
		BusAddress: "tcp:host=127.0.0.1,port=1",
		LookPath: func(name string) (string, error) {
			if name == "zenity" {
				return "/usr/bin/zenity", nil
			}
			return "", errors.New("not found")
		},
	})
	got, err := picker.PickFiles(context.Background(), PickOptions{MultiSelect: true, Title: "Pick"})
	if err != nil || got.Canceled || !slices.Equal(got.Paths, []string{"/tmp/alpha.txt", "/tmp/beta.txt"}) {
		t.Fatalf("zenity fallback failed: (%+v, %v)", got, err)
	}
	if len(proc.calls) != 1 || proc.calls[0].Command() != "/usr/bin/zenity" {
		t.Fatalf("expected single zenity call, got %+v", proc.calls)
	}
}

func TestUnixNativePicker_ZenityCancelDoesNotFallbackToKDialog(t *testing.T) {
	proc := &stubProcess{
		fn: func(_ context.Context, _ ports.ProcessSpec) (ports.ProcessResult, error) {
			return makeUnixProcRes(t, 1, "", ""), nil
		},
	}
	picker := NewNativePicker(Spec{
		Env:        stubEnv{"DISPLAY": ":0"},
		Process:    proc,
		BusAddress: "tcp:host=127.0.0.1,port=1",
		LookPath: func(name string) (string, error) {
			if name == "zenity" || name == "kdialog" {
				return "/usr/bin/" + name, nil
			}
			return "", errors.New("not found")
		},
	})
	got, err := picker.PickFiles(context.Background(), PickOptions{MultiSelect: true})
	if err != nil || !got.Canceled {
		t.Fatalf("expected canceled without error, got (%+v, %v)", got, err)
	}
	if len(proc.calls) != 1 || proc.calls[0].Command() != "/usr/bin/zenity" {
		t.Fatalf("cancel must not invoke kdialog fallback: %+v", proc.calls)
	}
}

func TestUnixNativePicker_ZenityDisplayErrorFallsBackToKDialog(t *testing.T) {
	proc := &stubProcess{
		fn: func(_ context.Context, spec ports.ProcessSpec) (ports.ProcessResult, error) {
			if spec.Command() == "/usr/bin/zenity" {
				return makeUnixProcRes(t, 1, "", "Gtk-WARNING **: cannot open display"), nil
			}
			return makeUnixProcRes(t, 0, "/tmp/from-kdialog.bin\n", ""), nil
		},
	}
	picker := NewNativePicker(Spec{
		Env:        stubEnv{"DISPLAY": ":0"},
		Process:    proc,
		BusAddress: "tcp:host=127.0.0.1,port=1",
		LookPath: func(name string) (string, error) {
			if name == "zenity" || name == "kdialog" {
				return "/usr/bin/" + name, nil
			}
			return "", errors.New("not found")
		},
	})
	got, err := picker.PickFiles(context.Background(), PickOptions{MultiSelect: true})
	if err != nil || got.Canceled || !slices.Equal(got.Paths, []string{"/tmp/from-kdialog.bin"}) {
		t.Fatalf("kdialog fallback failed: (%+v, %v)", got, err)
	}
	if len(proc.calls) != 2 {
		t.Fatalf("expected zenity then kdialog calls, got %d", len(proc.calls))
	}
}

func TestUnixNativePicker_UnavailableAndFailClosedGuards(t *testing.T) {
	picker := NewNativePicker(Spec{
		Env:        stubEnv{},
		BusAddress: "tcp:host=127.0.0.1,port=1",
		LookPath:   func(string) (string, error) { return "", errors.New("not found") },
	})
	if _, err := picker.PickFiles(context.Background(), PickOptions{}); !errors.Is(err, ports.ErrUnsupported) {
		t.Fatalf("expected ErrUnsupported, got %v", err)
	}

	var zero NativePicker
	if _, err := zero.PickFiles(context.Background(), PickOptions{}); !errors.Is(err, ports.ErrInvalidArgument) {
		t.Fatalf("zero picker expected ErrInvalidArgument, got %v", err)
	}
	var nilCtx context.Context
	if _, err := picker.PickFiles(nilCtx, PickOptions{}); !errors.Is(err, ports.ErrNilContext) {
		t.Fatalf("nil context expected ErrNilContext, got %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := picker.PickFiles(ctx, PickOptions{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled context expected context.Canceled, got %v", err)
	}
}

func TestWaitPortalResponse_FilteringAndCancel(t *testing.T) {
	reqPath := dbus.ObjectPath("/org/freedesktop/portal/desktop/request/1_42/xops_tok")
	sigCh := make(chan *dbus.Signal, 3)
	// Mismatched path must be ignored.
	sigCh <- &dbus.Signal{
		Path: dbus.ObjectPath("/org/freedesktop/portal/desktop/request/1_42/other"),
		Name: portalRequestIf + "." + portalSignalMember,
		Body: []any{uint32(1), map[string]dbus.Variant{}},
	}
	sigCh <- &dbus.Signal{
		Path: reqPath,
		Name: portalRequestIf + "." + portalSignalMember,
		Body: []any{uint32(0), map[string]dbus.Variant{"uris": dbus.MakeVariant([]string{"file:///tmp/ok.txt"})}},
	}
	got, err := waitPortalResponse(context.Background(), nil, reqPath, sigCh)
	if err != nil || got.Canceled || !slices.Equal(got.Paths, []string{"/tmp/ok.txt"}) {
		t.Fatalf("waitPortalResponse filtered mismatch: (%+v, %v)", got, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := waitPortalResponse(ctx, nil, reqPath, make(chan *dbus.Signal)); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled waitPortalResponse expected context.Canceled, got %v", err)
	}
}
