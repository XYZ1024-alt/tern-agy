//go:build windows

package pathutil

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	killJobOnce   sync.Once
	killJobHandle windows.Handle
	killJobErr    error
)

func createKillOnCloseJob() (windows.Handle, error) {
	h, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, err
	}
	// Never allow child processes to inherit the job handle; otherwise an
	// inherited handle would keep the job alive after tagy exits.
	_ = windows.SetHandleInformation(h, windows.HANDLE_FLAG_INHERIT, 0)

	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	_, err = windows.SetInformationJobObject(
		h,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
	)
	if err != nil {
		_ = windows.CloseHandle(h)
		return 0, err
	}
	return h, nil
}

func ensureKillOnCloseJob() (windows.Handle, error) {
	killJobOnce.Do(func() {
		h, err := createKillOnCloseJob()
		if err != nil {
			killJobErr = err
			return
		}
		killJobHandle = h
	})
	return killJobHandle, killJobErr
}

type processTreeState struct {
	mu     sync.Mutex
	job    windows.Handle
	proc   *os.Process
	killed bool
	closed bool
}

func (t *ProcessTree) init() {
	if h, err := createKillOnCloseJob(); err == nil {
		t.job = h
	}
	if t.cmd != nil {
		t.cmd.Cancel = func() error {
			return t.kill(t.cmd.Process)
		}
	}
}

func (t *ProcessTree) attach(proc *os.Process) error {
	if proc == nil || proc.Pid <= 0 {
		return nil
	}
	t.mu.Lock()
	t.proc = proc
	var assignErr error
	hasJob := t.job != 0
	if hasJob {
		assignErr = assignProcessToJob(t.job, proc)
	}
	mustKill := t.killed || t.closed
	t.mu.Unlock()

	if !hasJob || assignErr != nil {
		_ = BindKillOnClose(proc)
	}
	if mustKill {
		_ = t.kill(proc)
	}
	return assignErr
}

func (t *ProcessTree) kill(fallback *os.Process) error {
	t.mu.Lock()
	t.killed = true
	proc := t.proc
	if proc == nil {
		proc = fallback
	}
	hasJob := t.job != 0
	var firstErr error
	if hasJob {
		if err := windows.TerminateJobObject(t.job, 1); err != nil && !isBenignJobError(err) && !errors.Is(err, windows.ERROR_INVALID_HANDLE) {
			firstErr = err
		}
	}
	t.mu.Unlock()

	if proc != nil {
		if err := proc.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) && firstErr == nil {
			// Ignore ERROR_ACCESS_DENIED when TerminateJobObject already ended the process.
			if !hasJob || !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
				firstErr = err
			}
		}
	}
	return firstErr
}

func (t *ProcessTree) closeHandle() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return nil
	}
	t.closed = true
	job := t.job
	t.job = 0
	if job != 0 {
		return windows.CloseHandle(job)
	}
	return nil
}

func assignProcessToJob(job windows.Handle, proc *os.Process) error {
	hProc, err := windows.OpenProcess(
		windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE,
		false,
		uint32(proc.Pid),
	)
	if err != nil {
		// Process already exited or restricted environment rejected open.
		if errors.Is(err, windows.ERROR_INVALID_PARAMETER) || isBenignJobError(err) {
			return nil
		}
		return err
	}
	defer windows.CloseHandle(hProc)

	if err := windows.AssignProcessToJobObject(job, hProc); err != nil {
		// Gracefully ignore nested-job rejection or race with fast process exit.
		if isBenignJobError(err) || errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
			return nil
		}
		return err
	}
	return nil
}

// HideBackgroundWindow configures a non-interactive Windows subprocess to run
// without allocating or flashing a visible console window (`CREATE_NO_WINDOW`).
func HideBackgroundWindow(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_NO_WINDOW
}

// ConfigureProcessGroup is a no-op on Windows (process tree cancellation is handled separately).
func ConfigureProcessGroup(_ *exec.Cmd) {}

func bindKillOnClose(proc *os.Process) error {
	if proc == nil || proc.Pid <= 0 {
		return nil
	}
	job, err := ensureKillOnCloseJob()
	if err != nil {
		if isBenignJobError(err) {
			return nil
		}
		return err
	}
	return assignProcessToJob(job, proc)
}

func isBenignJobError(err error) bool {
	return errors.Is(err, windows.ERROR_ACCESS_DENIED) ||
		errors.Is(err, windows.ERROR_NOT_SUPPORTED)
}

func runHiddenCapture(ctx context.Context, dir string, combined bool, name string, args ...string) ([]byte, error) {
	cmd := BackgroundCommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.WaitDelay = 500 * time.Millisecond
	tree := NewProcessTree(cmd)
	defer tree.Close()

	var stdout bytes.Buffer
	var stderr bytes.Buffer
	cmd.Stdout = &stdout
	if combined {
		cmd.Stderr = &stdout
	} else {
		cmd.Stderr = &stderr
	}

	if err := cmd.Start(); err != nil {
		return nil, err
	}
	_ = tree.Attach(cmd.Process)

	err := cmd.Wait()
	_ = tree.Close()
	out := stdout.Bytes()
	if err != nil && !combined {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			exitErr.Stderr = stderr.Bytes()
		}
	}
	return out, err
}
