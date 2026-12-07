package pathutil

import (
	"context"
	"os"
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

// BindKillOnClose attaches proc to an OS lifecycle group (a kill-on-close Job
// Object on Windows; a no-op elsewhere) so background helpers never outlive tagy
// as orphan processes.
func BindKillOnClose(proc *os.Process) error {
	return bindKillOnClose(proc)
}

// RunHiddenOutput executes a non-interactive CLI helper without flashing a
// console window on Windows and returns its standard output.
func RunHiddenOutput(ctx context.Context, dir string, name string, args ...string) ([]byte, error) {
	return runHiddenCapture(ctx, dir, false, name, args...)
}

// RunHiddenCombinedOutput executes a non-interactive CLI helper without flashing
// a console window on Windows and returns its combined standard output and error.
func RunHiddenCombinedOutput(ctx context.Context, dir string, name string, args ...string) ([]byte, error) {
	return runHiddenCapture(ctx, dir, true, name, args...)
}
