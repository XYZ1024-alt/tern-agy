//go:build windows

package pathutil_test

import (
	"context"
	"testing"

	"github.com/XYZ1024-alt/tern-agy/internal/pathutil"
)

func TestBackgroundCommandHidesConsoleWindowOnWindows(t *testing.T) {
	cmd1 := pathutil.BackgroundCommand("cmd.exe", "/c", "ver")
	if cmd1.SysProcAttr == nil || !cmd1.SysProcAttr.HideWindow {
		t.Fatalf("expected HideWindow=true on BackgroundCommand, got %+v", cmd1.SysProcAttr)
	}

	cmd2 := pathutil.BackgroundCommandContext(context.Background(), "cmd.exe", "/c", "ver")
	if cmd2.SysProcAttr == nil || !cmd2.SysProcAttr.HideWindow {
		t.Fatalf("expected HideWindow=true on BackgroundCommandContext, got %+v", cmd2.SysProcAttr)
	}
}
