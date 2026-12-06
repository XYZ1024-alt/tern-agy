//go:build !windows

package pathutil

import "os/exec"

// HideBackgroundWindow is a no-op on non-Windows platforms.
func HideBackgroundWindow(_ *exec.Cmd) {}
