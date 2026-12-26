//go:build darwin

package filepicker

import (
	"context"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/ports"
	"github.com/wentf9/xops-cli/internal/i18n"
)

const darwinOSAScriptPath = "/usr/bin/osascript"

type nativePlatformState struct{}

func (*nativePlatformState) pickFiles(ctx context.Context, p *NativePicker, opts PickOptions) (PickResult, error) {
	spec, err := ports.NewProcessSpec(ports.ProcessSpecInput{
		Command:        darwinOSAScriptPath,
		Args:           BuildAppleScriptArgs(opts),
		MaxOutputBytes: algebraic.Some(maxNativePickerOutputBytes),
	})
	if err != nil {
		return PickResult{}, i18n.WrapS(ports.ErrUnsupported, err, i18n.KeyHostFilePickerNativeFailed, i18n.Str("backend", "osascript"))
	}
	res, err := p.process.Run(ctx, spec, nil)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return PickResult{}, ctxErr
		}
		return PickResult{}, i18n.WrapS(ports.ErrUnsupported, err, i18n.KeyHostFilePickerNativeFailed, i18n.Str("backend", "osascript"))
	}
	return ClassifyAppleScriptOutcome(res)
}
