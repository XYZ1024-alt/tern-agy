//go:build !windows

package pathutil

import (
	"context"
	"os/exec"
)

// HideBackgroundWindow is a no-op on non-Windows platforms.
func HideBackgroundWindow(_ *exec.Cmd) {}

func runHiddenCapture(ctx context.Context, dir string, combined bool, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	if combined {
		return cmd.CombinedOutput()
	}
	return cmd.Output()
}
