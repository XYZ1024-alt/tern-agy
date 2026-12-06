//go:build windows

package pathutil

import (
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

const createNoWindow = 0x08000000

// HideBackgroundWindow prevents Windows from flashing a transient console
// window when spawning non-interactive helper subprocesses inside Tern.
//
// When `tagy` is already attached to Tern's headless ConPTY console, we pass
// `HideWindow: true` (`SW_HIDE`) WITHOUT `CREATE_NO_WINDOW`: detaching a child
// via `CREATE_NO_WINDOW` strips its console, causing any grandchild process it
// spawns (such as `agy`'s internal language-server sidecar during `agy usage`)
// to allocate and flash a new visible console window. When `tagy` has no
// console at all (e.g. non-TTY pipes), we include `CREATE_NO_WINDOW`.
func HideBackgroundWindow(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	var mode uint32
	if windows.GetConsoleMode(windows.Handle(os.Stdout.Fd()), &mode) == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{
			HideWindow: true,
		}
		return
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: createNoWindow,
	}
}
