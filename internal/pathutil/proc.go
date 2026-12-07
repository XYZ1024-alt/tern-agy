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

// RunHiddenOutput executes a non-interactive CLI helper and returns its standard
// output. On Windows, the entire process tree is isolated onto a hidden WinSta0
// desktop whenever permitted so detached grandchild helpers never flash a console window.
func RunHiddenOutput(ctx context.Context, dir string, name string, args ...string) ([]byte, error) {
	return runHiddenCapture(ctx, dir, false, name, args...)
}

// RunHiddenCombinedOutput executes a non-interactive CLI helper and returns its
// combined standard output and standard error.
func RunHiddenCombinedOutput(ctx context.Context, dir string, name string, args ...string) ([]byte, error) {
	return runHiddenCapture(ctx, dir, true, name, args...)
}
