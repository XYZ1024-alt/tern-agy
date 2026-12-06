//go:build windows

package pathutil

import (
	"os/exec"
	"syscall"
)

const createNoWindow = 0x08000000

// HideBackgroundWindow prevents Windows from flashing a transient console
// window when spawning non-interactive helper subprocesses inside Tern.
func HideBackgroundWindow(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: createNoWindow,
	}
}
