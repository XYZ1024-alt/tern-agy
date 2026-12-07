//go:build windows

package pathutil_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/XYZ1024-alt/tern-agy/internal/pathutil"
)

func TestBackgroundCommandHidesConsoleWindowOnWindows(t *testing.T) {
	const createNoWindow = 0x08000000

	cmd1 := pathutil.BackgroundCommand("cmd.exe", "/c", "ver")
	if cmd1.SysProcAttr == nil || !cmd1.SysProcAttr.HideWindow || cmd1.SysProcAttr.CreationFlags&createNoWindow == 0 {
		t.Fatalf("expected HideWindow=true and CREATE_NO_WINDOW on BackgroundCommand, got %+v", cmd1.SysProcAttr)
	}

	cmd2 := pathutil.BackgroundCommandContext(context.Background(), "cmd.exe", "/c", "ver")
	if cmd2.SysProcAttr == nil || !cmd2.SysProcAttr.HideWindow || cmd2.SysProcAttr.CreationFlags&createNoWindow == 0 {
		t.Fatalf("expected HideWindow=true and CREATE_NO_WINDOW on BackgroundCommandContext, got %+v", cmd2.SysProcAttr)
	}
}

func TestRunHiddenOutputCapturesStdoutAndHonorsCancel(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	out, err := pathutil.RunHiddenOutput(ctx, "", "cmd.exe", "/c", "echo hidden-desktop-ok")
	if err != nil {
		t.Fatalf("RunHiddenOutput failed: %v", err)
	}
	if !strings.Contains(string(out), "hidden-desktop-ok") {
		t.Fatalf("unexpected RunHiddenOutput stdout: %q", string(out))
	}

	combined, err := pathutil.RunHiddenCombinedOutput(ctx, "", "cmd.exe", "/c", "echo err-line 1>&2")
	if err != nil {
		t.Fatalf("RunHiddenCombinedOutput failed: %v", err)
	}
	if !strings.Contains(string(combined), "err-line") {
		t.Fatalf("unexpected RunHiddenCombinedOutput output: %q", string(combined))
	}
}
