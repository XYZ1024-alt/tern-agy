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

// ProcessTree manages a per-command OS process-tree lifecycle (a kill-on-close
// Win32 Job Object on Windows; an isolated process group on Unix) so cancelling
// or closing kills the command together with all child and grandchild processes.
type ProcessTree struct {
	cmd *exec.Cmd
	processTreeState
}

// NewProcessTree prepares cmd for per-command process-tree termination and
// installs cmd.Cancel. Callers should invoke Attach(cmd.Process) right after
// cmd.Start succeeds and defer Close() to release OS handles.
func NewProcessTree(cmd *exec.Cmd) *ProcessTree {
	t := &ProcessTree{cmd: cmd}
	t.init()
	return t
}

// Attach registers a started process with the ProcessTree. If Kill or Close was
// already requested concurrently, the process is terminated immediately.
func (t *ProcessTree) Attach(proc *os.Process) error {
	if t == nil {
		return nil
	}
	return t.attach(proc)
}

// Kill terminates the process and all descendants belonging to this ProcessTree.
func (t *ProcessTree) Kill() error {
	if t == nil {
		return nil
	}
	return t.kill(nil)
}

// Close releases OS resources held by this ProcessTree (on Windows, closing the
// kill-on-close Job Object also ensures no orphaned descendants remain).
func (t *ProcessTree) Close() error {
	if t == nil {
		return nil
	}
	return t.closeHandle()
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
