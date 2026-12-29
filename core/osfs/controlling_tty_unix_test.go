//go:build unix

package osfs

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"go.uber.org/goleak"

	"github.com/wentf9/xops-cli/core/ports"
)

func TestOpenControllingTTYPath_UnixFailClosedGuards(t *testing.T) {
	defer goleak.VerifyNone(t)

	dir := t.TempDir()
	regPath := filepath.Join(dir, "regular")
	if err := os.WriteFile(regPath, []byte("not-a-tty"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	symlinkPath := filepath.Join(dir, "symlink-to-null")
	if err := os.Symlink("/dev/null", symlinkPath); err != nil {
		t.Fatalf("Symlink: %v", err)
	}

	cases := []struct {
		name string
		path string
	}{
		{name: "missing_path", path: filepath.Join(dir, "does-not-exist")},
		{name: "regular_file_not_char_dev", path: regPath},
		{name: "symlink_rejected_by_nofollow", path: symlinkPath},
		{name: "dev_null_char_dev_without_tiocgwinsz", path: "/dev/null"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			inFile, outFile, cleanup, err := openControllingTTYPath(tc.path)
			if !errors.Is(err, ports.ErrInteractionUnavailable) {
				t.Fatalf("openControllingTTYPath(%q) err = %v, want ErrInteractionUnavailable", tc.path, err)
			}
			if inFile != nil || outFile != nil || cleanup != nil {
				t.Fatalf("error path must return nil handles/cleanup, got in=%v out=%v cleanup=%v", inFile, outFile, cleanup != nil)
			}
		})
	}
}
