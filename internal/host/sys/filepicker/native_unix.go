//go:build linux || freebsd

package filepicker

import (
	"context"
	"encoding/hex"
	"errors"
	"io"
	"path"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/osfs"
	"github.com/wentf9/xops-cli/core/ports"
	"github.com/wentf9/xops-cli/internal/i18n"
)

const (
	portalBusName       = "org.freedesktop.portal.Desktop"
	portalObjectPath    = dbus.ObjectPath("/org/freedesktop/portal/desktop")
	portalFileChooserIf = "org.freedesktop.portal.FileChooser"
	portalRequestIf     = "org.freedesktop.portal.Request"
	portalSignalMember  = "Response"
	portalCloseTimeout  = 2 * time.Second

	portalResponseOK       uint32 = 0
	portalResponseCanceled uint32 = 1
	portalResponseEnded    uint32 = 2
)

type nativePlatformState struct{}

func (*nativePlatformState) pickFiles(ctx context.Context, p *NativePicker, opts PickOptions) (PickResult, error) {
	res, portalErr := p.pickViaXDGPortal(ctx, opts)
	if portalErr == nil || ctx.Err() != nil || !errors.Is(portalErr, ports.ErrUnsupported) {
		return res, portalErr
	}
	res, zenErr := p.pickViaZenity(ctx, opts)
	if zenErr == nil || ctx.Err() != nil || !errors.Is(zenErr, ports.ErrUnsupported) {
		return res, zenErr
	}
	return p.pickViaKDialog(ctx, opts)
}

func (p *NativePicker) pickViaXDGPortal(ctx context.Context, opts PickOptions) (PickResult, error) {
	conn, err := p.openSessionBus(ctx)
	if err != nil {
		return PickResult{}, err
	}
	defer func() { _ = conn.Close() }()

	token, err := p.nextPortalHandleToken()
	if err != nil {
		return PickResult{}, err
	}
	// Subscribe to org.freedesktop.portal.Request.Response from the portal owner BEFORE calling OpenFile
	// to avoid signal races and prevent other session-bus peers from spoofing file:// URIs.
	if err := conn.AddMatchSignalContext(
		ctx,
		dbus.WithMatchSender(portalBusName),
		dbus.WithMatchInterface(portalRequestIf),
		dbus.WithMatchMember(portalSignalMember),
	); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return PickResult{}, ctxErr
		}
		return PickResult{}, i18n.WrapS(ports.ErrUnsupported, err, i18n.KeyHostFilePickerDBusFailed)
	}
	sigCh := make(chan *dbus.Signal, 4)
	conn.Signal(sigCh)
	defer conn.RemoveSignal(sigCh)

	reqPath, err := callPortalOpenFile(ctx, conn, token, opts)
	if err != nil {
		return PickResult{}, err
	}
	return waitPortalResponse(ctx, conn, reqPath, sigCh)
}

func (p *NativePicker) openSessionBus(ctx context.Context) (*dbus.Conn, error) {
	sock, err := resolveSessionBusSocket(p.busAddress, p.env)
	if err != nil {
		return nil, err
	}
	ctrlPath, err := osfs.ValidateControlSocketPath(sock)
	if err != nil {
		return nil, i18n.WrapS(ports.ErrUnsupported, err, i18n.KeyHostFilePickerDBusInvalidAddr)
	}
	rawConn, _, err := osfs.DialUnixVerified(ctx, ctrlPath)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, i18n.WrapS(ports.ErrUnsupported, err, i18n.KeyHostFilePickerDBusFailed)
	}
	conn, err := dbus.NewConn(rawConn)
	if err != nil {
		_ = rawConn.Close()
		return nil, i18n.WrapS(ports.ErrUnsupported, err, i18n.KeyHostFilePickerDBusFailed)
	}
	stopHandshake := context.AfterFunc(ctx, func() { _ = conn.Close() })
	authErr := conn.Auth(nil)
	var helloErr error
	if authErr == nil {
		helloErr = conn.Hello()
	}
	stopHandshake()
	if ctxErr := ctx.Err(); ctxErr != nil {
		_ = conn.Close()
		return nil, ctxErr
	}
	if authErr != nil || helloErr != nil {
		_ = conn.Close()
		return nil, i18n.WrapS(ports.ErrUnsupported, errors.Join(authErr, helloErr), i18n.KeyHostFilePickerDBusFailed)
	}
	return conn, nil
}

func resolveSessionBusSocket(explicit string, env ports.EnvPort) (string, error) {
	if explicit != "" {
		return ParseSessionBusUnixSocket(explicit)
	}
	if env != nil {
		if addr, ok := env.LookupEnv("DBUS_SESSION_BUS_ADDRESS"); ok && strings.TrimSpace(addr) != "" {
			return ParseSessionBusUnixSocket(strings.TrimSpace(addr))
		}
		if runtimeDir, ok := env.LookupEnv("XDG_RUNTIME_DIR"); ok {
			trimmed := strings.TrimSpace(runtimeDir)
			if strings.HasPrefix(trimmed, "/") && !strings.ContainsRune(trimmed, 0) {
				return path.Clean(trimmed + "/bus"), nil
			}
		}
	}
	return "", i18n.EF(ports.ErrUnsupported, i18n.KeyHostFilePickerDBusInvalidAddr)
}

func (p *NativePicker) nextPortalHandleToken() (string, error) {
	var raw [16]byte
	if _, err := io.ReadFull(p.entropy, raw[:]); err != nil {
		return "", i18n.WrapS(ports.ErrEntropyShortRead, err, i18n.KeyHostFilePickerDBusFailed)
	}
	return "xops_" + hex.EncodeToString(raw[:]), nil
}

func callPortalOpenFile(ctx context.Context, conn *dbus.Conn, token string, opts PickOptions) (dbus.ObjectPath, error) {
	dbusOpts := map[string]dbus.Variant{
		"handle_token": dbus.MakeVariant(token),
		"multiple":     dbus.MakeVariant(opts.MultiSelect),
	}
	if dir, ok := opts.InitialDir.Get(); ok && dir.IsValid() && dir.IsAbs() {
		folder := append([]byte(dir.String()), 0)
		dbusOpts["current_folder"] = dbus.MakeVariant(folder)
	}
	title := sanitizeDialogTitle(opts.Title)
	if title == "" {
		title = defaultDialogTitleFallback
	}
	var reqPath dbus.ObjectPath
	err := conn.Object(portalBusName, portalObjectPath).
		CallWithContext(ctx, portalFileChooserIf+".OpenFile", 0, "", title, dbusOpts).
		Store(&reqPath)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", ctxErr
		}
		return "", i18n.WrapS(ports.ErrUnsupported, err, i18n.KeyHostFilePickerDBusFailed)
	}
	if reqPath == "" || reqPath == "/" {
		return "", i18n.EF(ports.ErrUnsupported, i18n.KeyHostFilePickerDBusFailed)
	}
	return reqPath, nil
}

func waitPortalResponse(
	ctx context.Context,
	conn *dbus.Conn,
	reqPath dbus.ObjectPath,
	sigCh <-chan *dbus.Signal,
) (PickResult, error) {
	for {
		select {
		case <-ctx.Done():
			closePortalRequest(ctx, conn, reqPath)
			return PickResult{}, ctx.Err()
		case sig, ok := <-sigCh:
			if !ok {
				if ctxErr := ctx.Err(); ctxErr != nil {
					return PickResult{}, ctxErr
				}
				return PickResult{}, i18n.EF(ports.ErrUnsupported, i18n.KeyHostFilePickerDBusFailed)
			}
			if sig == nil || sig.Path != reqPath || sig.Name != portalRequestIf+"."+portalSignalMember {
				continue
			}
			return decodePortalResponseBody(sig.Body)
		}
	}
}

func closePortalRequest(parentCtx context.Context, conn *dbus.Conn, reqPath dbus.ObjectPath) {
	if conn == nil || reqPath == "" || reqPath == "/" {
		return
	}
	closeCtx, cancel := context.WithTimeout(context.WithoutCancel(parentCtx), portalCloseTimeout)
	defer cancel()
	_ = conn.Object(portalBusName, reqPath).CallWithContext(closeCtx, portalRequestIf+".Close", 0).Err
}

func decodePortalResponseBody(body []any) (PickResult, error) {
	if len(body) < 2 {
		return PickResult{}, i18n.EF(ports.ErrCorruptData, i18n.KeyHostFilePickerDBusFailed)
	}
	code, ok := body[0].(uint32)
	if !ok {
		return PickResult{}, i18n.EF(ports.ErrCorruptData, i18n.KeyHostFilePickerDBusFailed)
	}
	switch code {
	case portalResponseCanceled, portalResponseEnded:
		return PickResult{Canceled: true}, nil
	case portalResponseOK:
		return decodePortalResultsMap(body[1])
	default:
		return PickResult{}, i18n.EF(ports.ErrUnsupported, i18n.KeyHostFilePickerDBusFailed)
	}
}

func decodePortalResultsMap(raw any) (PickResult, error) {
	results, ok := raw.(map[string]dbus.Variant)
	if !ok {
		return PickResult{}, i18n.EF(ports.ErrCorruptData, i18n.KeyHostFilePickerDBusFailed)
	}
	urisVar, exists := results["uris"]
	if !exists {
		return PickResult{Canceled: true}, nil
	}
	rawURIs, ok := urisVar.Value().([]string)
	if !ok {
		return PickResult{}, i18n.EF(ports.ErrCorruptData, i18n.KeyHostFilePickerDBusFailed)
	}
	if len(rawURIs) == 0 {
		return PickResult{Canceled: true}, nil
	}
	paths := make([]string, 0, len(rawURIs))
	seen := make(map[string]bool, len(rawURIs))
	for _, rawURI := range rawURIs {
		decoded, err := DecodeFileURI(rawURI)
		if err != nil {
			return PickResult{}, err
		}
		if !seen[decoded] {
			seen[decoded] = true
			paths = append(paths, decoded)
		}
	}
	return PickResult{Paths: paths}, nil
}

func (p *NativePicker) pickViaZenity(ctx context.Context, opts PickOptions) (PickResult, error) {
	bin, err := p.resolveBinary("zenity", "/usr/bin/zenity", "/usr/local/bin/zenity")
	if err != nil {
		return PickResult{}, err
	}
	res, err := p.runDialogTool(ctx, bin, BuildZenityArgs(opts), "zenity")
	if err != nil {
		return PickResult{}, err
	}
	return ClassifyZenityOutcome(res)
}

func (p *NativePicker) pickViaKDialog(ctx context.Context, opts PickOptions) (PickResult, error) {
	bin, err := p.resolveBinary("kdialog", "/usr/bin/kdialog", "/usr/local/bin/kdialog")
	if err != nil {
		return PickResult{}, err
	}
	res, err := p.runDialogTool(ctx, bin, BuildKDialogArgs(opts), "kdialog")
	if err != nil {
		return PickResult{}, err
	}
	return ClassifyKDialogOutcome(res)
}

func (p *NativePicker) resolveBinary(candidates ...string) (string, error) {
	for _, cand := range candidates {
		resolved, err := p.lookPath(cand)
		if err == nil && strings.TrimSpace(resolved) != "" {
			return strings.TrimSpace(resolved), nil
		}
	}
	return "", i18n.EF(ports.ErrUnsupported, i18n.KeyHostFilePickerUnsupported)
}

func (p *NativePicker) runDialogTool(ctx context.Context, bin string, args []string, backend string) (ports.ProcessResult, error) {
	spec, err := ports.NewProcessSpec(ports.ProcessSpecInput{
		Command:        bin,
		Args:           args,
		MaxOutputBytes: algebraic.Some(maxNativePickerOutputBytes),
	})
	if err != nil {
		return algebraic.Zero[ports.ProcessResult](), i18n.WrapS(ports.ErrUnsupported, err, i18n.KeyHostFilePickerNativeFailed, i18n.Str("backend", backend))
	}
	res, err := p.process.Run(ctx, spec, nil)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return algebraic.Zero[ports.ProcessResult](), ctxErr
		}
		return algebraic.Zero[ports.ProcessResult](), i18n.WrapS(ports.ErrUnsupported, err, i18n.KeyHostFilePickerNativeFailed, i18n.Str("backend", backend))
	}
	return res, nil
}
