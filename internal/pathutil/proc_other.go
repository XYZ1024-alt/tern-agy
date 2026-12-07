//go:build !windows

package pathutil

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

// HideBackgroundWindow is a no-op on non-Windows platforms.
func HideBackgroundWindow(_ *exec.Cmd) {}

type processTreeState struct {
	mu     sync.Mutex
	proc   *os.Process
	killed bool
	closed bool
}

func (t *ProcessTree) init() {
	if t.cmd == nil {
		return
	}
	if t.cmd.SysProcAttr == nil {
		t.cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	t.cmd.SysProcAttr.Setpgid = true
	t.cmd.Cancel = func() error {
		return t.kill(t.cmd.Process)
	}
}

func (t *ProcessTree) attach(proc *os.Process) error {
	if proc == nil || proc.Pid <= 0 {
		return nil
	}
	t.mu.Lock()
	t.proc = proc
	mustKill := t.killed || t.closed
	t.mu.Unlock()
	if mustKill {
		_ = t.kill(proc)
	}
	return nil
}

func (t *ProcessTree) kill(fallback *os.Process) error {
	t.mu.Lock()
	t.killed = true
	proc := t.proc
	if proc == nil {
		proc = fallback
	}
	t.mu.Unlock()
	if proc == nil || proc.Pid <= 0 {
		return nil
	}
	err := syscall.Kill(-proc.Pid, syscall.SIGKILL)
	if errors.Is(err, syscall.ESRCH) {
		return nil
	}
	return err
}

func (t *ProcessTree) closeHandle() error {
	t.mu.Lock()
	t.closed = true
	t.mu.Unlock()
	return nil
}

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
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return nil
		}
		return err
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
