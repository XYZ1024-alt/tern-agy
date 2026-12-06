package pathutil

import (
	"context"
	"os/exec"
)

// BackgroundCommand builds an exec.Cmd configured not to flash a console window on Windows.
func BackgroundCommand(name string, args ...string) *exec.Cmd {
	cmd := exec.Command(name, args...)
	HideBackgroundWindow(cmd)
	return cmd
}

// BackgroundCommandContext builds a context-aware exec.Cmd configured not to flash
// a console window on Windows.
func BackgroundCommandContext(ctx context.Context, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	HideBackgroundWindow(cmd)
	return cmd
}
