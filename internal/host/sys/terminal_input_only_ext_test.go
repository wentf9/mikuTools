package sys_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"testing"

	"go.uber.org/goleak"

	"github.com/wentf9/xops-cli/core/ports"
	"github.com/wentf9/xops-cli/internal/host/sys"
)

type unwrapTestWriter struct {
	inner io.Writer
}

func (w *unwrapTestWriter) Write(p []byte) (int, error) {
	if w.inner == nil {
		return len(p), nil
	}
	return w.inner.Write(p)
}

func (w *unwrapTestWriter) Unwrap() io.Writer {
	return w.inner
}

func wrapWriterHops(base io.Writer, hops int) io.Writer {
	cur := base
	for range hops {
		cur = &unwrapTestWriter{inner: cur}
	}
	return cur
}

func TestNewInputOnlyFileTerminal_NilAndNonTTYFailClosed(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx := context.Background()

	nilTerm := sys.NewInputOnlyFileTerminal(nil)
	if nilTerm.IsInteractive() || nilTerm.IsInputTTY() {
		t.Fatal("NewInputOnlyFileTerminal(nil) must report non-interactive and non-TTY")
	}
	if _, err := nilTerm.Size(); !errors.Is(err, ports.ErrInvalidArgument) {
		t.Fatalf("nilTerm.Size() = %v, want ErrInvalidArgument", err)
	}
	if _, err := nilTerm.InputSize(); !errors.Is(err, ports.ErrInvalidArgument) {
		t.Fatalf("nilTerm.InputSize() = %v, want ErrInvalidArgument", err)
	}
	if err := nilTerm.WithRawTerminal(ctx, func(ports.TerminalHandle) error { return nil }); !errors.Is(err, ports.ErrInvalidArgument) {
		t.Fatalf("nilTerm.WithRawTerminal() = %v, want ErrInvalidArgument", err)
	}
	if err := nilTerm.WithInputRawTerminal(ctx, func(ports.TerminalHandle) error { return nil }); !errors.Is(err, ports.ErrInvalidArgument) {
		t.Fatalf("nilTerm.WithInputRawTerminal() = %v, want ErrInvalidArgument", err)
	}
	if err := nilTerm.WithNativeTTYFiles(ctx, func(_, _, _ *ports.NativeTTYFile) error { return nil }); !errors.Is(err, ports.ErrUnsupported) {
		t.Fatalf("nilTerm.WithNativeTTYFiles() = %v, want ErrUnsupported", err)
	}
	if err := nilTerm.WrapCancelableStdin(ctx, bytes.NewReader(nil), func(io.Reader) error { return nil }); !errors.Is(err, ports.ErrInvalidArgument) {
		t.Fatalf("nilTerm.WrapCancelableStdin() = %v, want ErrInvalidArgument", err)
	}

	rPipe, wPipe, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	defer func() {
		_ = rPipe.Close()
		_ = wPipe.Close()
	}()
	pipeTerm := sys.NewInputOnlyFileTerminal(rPipe)
	if pipeTerm.IsInteractive() || pipeTerm.IsInputTTY() {
		t.Fatal("pipe NewInputOnlyFileTerminal must report non-interactive and non-TTY")
	}
	if _, err := pipeTerm.Size(); !errors.Is(err, ports.ErrUnsupported) {
		t.Fatalf("pipeTerm.Size() = %v, want ErrUnsupported", err)
	}
	if _, err := pipeTerm.InputSize(); !errors.Is(err, ports.ErrUnsupported) {
		t.Fatalf("pipeTerm.InputSize() = %v, want ErrUnsupported", err)
	}
	if err := pipeTerm.WithRawTerminal(ctx, func(ports.TerminalHandle) error { return nil }); !errors.Is(err, ports.ErrUnsupported) {
		t.Fatalf("pipeTerm.WithRawTerminal() = %v, want ErrUnsupported", err)
	}
	if err := pipeTerm.WithInputRawTerminal(ctx, func(ports.TerminalHandle) error { return nil }); !errors.Is(err, ports.ErrUnsupported) {
		t.Fatalf("pipeTerm.WithInputRawTerminal() = %v, want ErrUnsupported", err)
	}
	if err := pipeTerm.WithNativeTTYFiles(ctx, func(_, _, _ *ports.NativeTTYFile) error { return nil }); !errors.Is(err, ports.ErrUnsupported) {
		t.Fatalf("pipeTerm.WithNativeTTYFiles() = %v, want ErrUnsupported", err)
	}
	if err := pipeTerm.WrapCancelableStdin(ctx, rPipe, func(stdin io.Reader) error {
		if _, ok := stdin.(ports.ContextReader); !ok {
			t.Fatalf("pipe WrapCancelableStdin expected ContextReader, got %T", stdin)
		}
		return nil
	}); err != nil {
		t.Fatalf("pipeTerm.WrapCancelableStdin() failed: %v", err)
	}
}

func TestUnwrapFileWriter_DirectWrappedCycleAndDepthLimits(t *testing.T) {
	defer goleak.VerifyNone(t)

	if f, ok := sys.UnwrapFileWriter(nil); ok || f != nil {
		t.Fatalf("UnwrapFileWriter(nil) = (%v, %v), want (nil, false)", f, ok)
	}
	var nilFile *os.File
	if f, ok := sys.UnwrapFileWriter(nilFile); ok || f != nil {
		t.Fatalf("UnwrapFileWriter((*os.File)(nil)) = (%v, %v), want (nil, false)", f, ok)
	}
	if f, ok := sys.UnwrapFileWriter(&bytes.Buffer{}); ok || f != nil {
		t.Fatalf("UnwrapFileWriter(buffer) = (%v, %v), want (nil, false)", f, ok)
	}

	tmp, err := os.CreateTemp(t.TempDir(), "unwrap-writer-*")
	if err != nil {
		t.Fatalf("os.CreateTemp: %v", err)
	}
	defer func() { _ = tmp.Close() }()

	if f, ok := sys.UnwrapFileWriter(tmp); !ok || f != tmp {
		t.Fatalf("UnwrapFileWriter(direct) = (%v, %v), want (%p, true)", f, ok, tmp)
	}
	for _, hops := range []int{1, 8} {
		wrapped := wrapWriterHops(tmp, hops)
		if f, ok := sys.UnwrapFileWriter(wrapped); !ok || f != tmp {
			t.Fatalf("UnwrapFileWriter(%d hops) = (%v, %v), want (%p, true)", hops, f, ok, tmp)
		}
	}
	if f, ok := sys.UnwrapFileWriter(wrapWriterHops(tmp, 9)); ok || f != nil {
		t.Fatalf("UnwrapFileWriter(9 hops) = (%v, %v), want (nil, false)", f, ok)
	}

	cyc := &unwrapTestWriter{}
	cyc.inner = cyc
	if f, ok := sys.UnwrapFileWriter(cyc); ok || f != nil {
		t.Fatalf("UnwrapFileWriter(cycle) = (%v, %v), want (nil, false)", f, ok)
	}
	if f, ok := sys.UnwrapFileWriter(&unwrapTestWriter{inner: nil}); ok || f != nil {
		t.Fatalf("UnwrapFileWriter(nil inner) = (%v, %v), want (nil, false)", f, ok)
	}
}
