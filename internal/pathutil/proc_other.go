//go:build !windows

package pathutil

import (
	"context"
	"os"
	"os/exec"
	"time"
)

// HideBackgroundWindow is a no-op on non-Windows platforms.
func HideBackgroundWindow(_ *exec.Cmd) {}

func bindKillOnClose(_ *os.Process) error {
	return nil
}

func runHiddenCapture(ctx context.Context, dir string, combined bool, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.WaitDelay = 500 * time.Millisecond
	if combined {
		return cmd.CombinedOutput()
	}
	return cmd.Output()
}
