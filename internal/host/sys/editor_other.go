//go:build !unix && !windows

package sys

import "github.com/wentf9/xops-cli/core/ports"

func editorPlatformDefaultsOS() (bool, []string) {
	return false, nil
}

func openEditorControllingTTYOS() (ports.InteractiveProcessIO, func() error, error) {
	return ports.InteractiveProcessIO{}, nil, ports.ErrInteractionUnavailable
}

func saveEditorTerminalStateOS(ports.InteractiveProcessIO) func() {
	return nil
}
