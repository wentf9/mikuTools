package filepicker

import (
	"runtime"
	"strings"

	"github.com/wentf9/xops-cli/core/ports"
)

// HasLocalDesktop reports whether the current OS and environment represent a local desktop session
// where opening a native GUI file dialog is safe. Remote SSH sessions always return false.
func HasLocalDesktop(env ports.EnvPort) bool {
	return HasLocalDesktopForOS(runtime.GOOS, env)
}

// HasLocalDesktopForOS evaluates desktop session eligibility for an explicit GOOS value.
func HasLocalDesktopForOS(goos string, env ports.EnvPort) bool {
	if env == nil || IsRemoteSSHSession(env) {
		return false
	}
	switch goos {
	case "linux", "freebsd":
		return envNonEmpty(env, "WAYLAND_DISPLAY") || envNonEmpty(env, "DISPLAY")
	case "darwin":
		return true
	case "windows":
		if sn, ok := env.LookupEnv("SESSIONNAME"); ok && strings.EqualFold(strings.TrimSpace(sn), "services") {
			return false
		}
		return true
	default:
		return false
	}
}

// IsRemoteSSHSession reports whether standard SSH remote session environment variables are present.
func IsRemoteSSHSession(env ports.EnvPort) bool {
	if env == nil {
		return false
	}
	return envNonEmpty(env, "SSH_CONNECTION") ||
		envNonEmpty(env, "SSH_CLIENT") ||
		envNonEmpty(env, "SSH_TTY")
}

func envNonEmpty(env ports.EnvPort, key string) bool {
	if env == nil {
		return false
	}
	val, ok := env.LookupEnv(key)
	return ok && strings.TrimSpace(val) != ""
}
