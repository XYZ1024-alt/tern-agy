//go:build !windows

package pathutil

import (
	"context"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// HideBackgroundWindow is a no-op on non-Windows platforms.
func HideBackgroundWindow(_ *exec.Cmd) {}

// ConfigureProcessGroup places cmd in its own Unix process group and updates
// cmd.Cancel to signal the entire process group so grandchildren holding
// stdout/stderr pipes cannot hang cancellation.
func ConfigureProcessGroup(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}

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
