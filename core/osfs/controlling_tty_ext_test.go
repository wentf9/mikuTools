package osfs_test

import (
	"errors"
	"testing"

	"go.uber.org/goleak"

	"github.com/wentf9/xops-cli/core/osfs"
	"github.com/wentf9/xops-cli/core/ports"
)

func TestOpenControllingTTY_ContractAndIdempotentCleanup(t *testing.T) {
	defer goleak.VerifyNone(t)

	inFile, outFile, cleanup, err := osfs.OpenControllingTTY()
	if err != nil {
		if !errors.Is(err, ports.ErrInteractionUnavailable) {
			t.Fatalf("OpenControllingTTY error = %v, want ErrInteractionUnavailable", err)
		}
		if inFile != nil || outFile != nil || cleanup != nil {
			t.Fatalf("OpenControllingTTY error path must return nil handles/cleanup, got in=%v out=%v cleanup=%v", inFile, outFile, cleanup != nil)
		}
		return
	}
	if inFile == nil || outFile == nil || cleanup == nil {
		t.Fatalf("OpenControllingTTY success must return non-nil handles and cleanup, got in=%v out=%v cleanup=%v", inFile, outFile, cleanup != nil)
	}
	if err := cleanup(); err != nil {
		t.Fatalf("first cleanup failed: %v", err)
	}
	if err := cleanup(); err != nil {
		t.Fatalf("second cleanup must be idempotent, got: %v", err)
	}
}
