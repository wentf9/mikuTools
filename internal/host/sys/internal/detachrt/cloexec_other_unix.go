//go:build unix && !linux && !freebsd

package detachrt

import "github.com/wentf9/xops-cli/core/ports"

func tryMarkExtraFDsCloexecFast() error {
	return ports.ErrUnsupported
}
