//go:build !windows && !darwin && !linux && !freebsd

package filepicker

import (
	"context"

	"github.com/wentf9/xops-cli/core/ports"
	"github.com/wentf9/xops-cli/internal/i18n"
)

type nativePlatformState struct{}

func (*nativePlatformState) pickFiles(_ context.Context, _ *NativePicker, _ PickOptions) (PickResult, error) {
	return PickResult{}, i18n.EF(ports.ErrUnsupported, i18n.KeyHostFilePickerUnsupported)
}
