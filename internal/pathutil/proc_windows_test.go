//go:build windows

package pathutil_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/XYZ1024-alt/tern-agy/internal/pathutil"
	"golang.org/x/sys/windows"
)

var (
	testKernel32         = windows.NewLazySystemDLL("kernel32.dll")
	testUser32           = windows.NewLazySystemDLL("user32.dll")
	procGetConsoleWindow = testKernel32.NewProc("GetConsoleWindow")
	procEnumWindows      = testUser32.NewProc("EnumWindows")
	procGetClassNameW    = testUser32.NewProc("GetClassNameW")
	procGetWindowLongW   = testUser32.NewProc("GetWindowLongW")
	procGetWinThreadPID  = testUser32.NewProc("GetWindowThreadProcessId")

	enumMu       sync.Mutex
	enumSnapshot map[uintptr]string
	enumOnce     sync.Once
	enumCB       uintptr
)

func getEnumCallback() uintptr {
	enumOnce.Do(func() {
		enumCB = syscall.NewCallback(func(hwnd uintptr, _ uintptr) uintptr {
			var classBuf [64]uint16
			procGetClassNameW.Call(hwnd, uintptr(unsafe.Pointer(&classBuf[0])), uintptr(len(classBuf)))
			cls := windows.UTF16ToString(classBuf[:])
			if cls != "ConsoleWindowClass" && cls != "CASCADIA_HOSTING_WINDOW_CLASS" {
				return 1
			}
			// GWL_STYLE = -16, WS_VISIBLE = 0x10000000
			gwlStyle := ^uintptr(15)
			style, _, _ := procGetWindowLongW.Call(hwnd, gwlStyle)
			if uint32(style)&0x10000000 == 0 {
				return 1
			}
			var pid uint32
			procGetWinThreadPID.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
			enumSnapshot[hwnd] = fmt.Sprintf("hwnd=0x%x pid=%d class=%q style=0x%x", hwnd, pid, cls, uint32(style))
			return 1
		})
	})
	return enumCB
}

func captureVisibleConsoleWindows() map[uintptr]string {
	cb := getEnumCallback()
	enumMu.Lock()
	defer enumMu.Unlock()
	enumSnapshot = make(map[uintptr]string)
	procEnumWindows.Call(cb, 0)
	out := enumSnapshot
	enumSnapshot = nil
	return out
}

func TestBackgroundCommandHidesConsoleWindowOnWindows(t *testing.T) {
	cmd1 := pathutil.BackgroundCommand("cmd.exe", "/c", "ver")
	if cmd1.SysProcAttr == nil || !cmd1.SysProcAttr.HideWindow || cmd1.SysProcAttr.CreationFlags&windows.CREATE_NO_WINDOW == 0 {
		t.Fatalf("expected HideWindow=true and CREATE_NO_WINDOW on BackgroundCommand, got %+v", cmd1.SysProcAttr)
	}

	cmd2 := pathutil.BackgroundCommandContext(context.Background(), "cmd.exe", "/c", "ver")
	if cmd2.SysProcAttr == nil || !cmd2.SysProcAttr.HideWindow || cmd2.SysProcAttr.CreationFlags&windows.CREATE_NO_WINDOW == 0 {
		t.Fatalf("expected HideWindow=true and CREATE_NO_WINDOW on BackgroundCommandContext, got %+v", cmd2.SysProcAttr)
	}
}

func TestRunHiddenOutputCapturesStdoutAndHonorsCancel(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	out, err := pathutil.RunHiddenOutput(ctx, "", "cmd.exe", "/c", "echo create-no-window-ok")
	if err != nil {
		t.Fatalf("RunHiddenOutput failed: %v", err)
	}
	if !strings.Contains(string(out), "create-no-window-ok") {
		t.Fatalf("unexpected RunHiddenOutput stdout: %q", string(out))
	}

	combined, err := pathutil.RunHiddenCombinedOutput(ctx, "", "cmd.exe", "/c", "echo err-line 1>&2")
	if err != nil {
		t.Fatalf("RunHiddenCombinedOutput failed: %v", err)
	}
	if !strings.Contains(string(combined), "err-line") {
		t.Fatalf("unexpected RunHiddenCombinedOutput output: %q", string(combined))
	}

	_, err = pathutil.RunHiddenOutput(ctx, "", "cmd.exe", "/c", "echo bad-stderr 1>&2 && exit /b 7")
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || !strings.Contains(string(exitErr.Stderr), "bad-stderr") {
		t.Fatalf("expected ExitError with Stderr containing bad-stderr, got err=%v", err)
	}
}

func TestBindKillOnCloseHandlesNilAndTerminatesChildWhenParentExits(t *testing.T) {
	if err := pathutil.BindKillOnClose(nil); err != nil {
		t.Fatalf("BindKillOnClose(nil) = %v, want nil", err)
	}

	if os.Getenv("TAGY_TEST_JOB_ROLE") == "parent" {
		self, err := os.Executable()
		if err != nil {
			os.Exit(2)
		}
		child := pathutil.BackgroundCommand(self, "-test.run=^TestBindKillOnCloseHandlesNilAndTerminatesChildWhenParentExits$")
		child.Env = append(os.Environ(), "TAGY_TEST_JOB_ROLE=sleeper")
		if err := child.Start(); err != nil {
			os.Exit(3)
		}
		if err := pathutil.BindKillOnClose(child.Process); err != nil {
			_ = child.Process.Kill()
			os.Exit(4)
		}
		fmt.Println(child.Process.Pid)
		time.Sleep(30 * time.Second)
		os.Exit(0)
	}
	if os.Getenv("TAGY_TEST_JOB_ROLE") == "sleeper" {
		time.Sleep(30 * time.Second)
		os.Exit(0)
	}

	self, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	parent := pathutil.BackgroundCommand(self, "-test.run=^TestBindKillOnCloseHandlesNilAndTerminatesChildWhenParentExits$")
	var filteredEnv []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "TAGY_TEST_JOB_ROLE=") {
			filteredEnv = append(filteredEnv, kv)
		}
	}
	parent.Env = append(filteredEnv, "TAGY_TEST_JOB_ROLE=parent")
	stdout, err := parent.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe: %v", err)
	}
	if err := parent.Start(); err != nil {
		t.Fatalf("start parent helper: %v", err)
	}
	defer func() {
		_ = parent.Process.Kill()
		_ = parent.Wait()
	}()

	buf := make([]byte, 64)
	n, err := stdout.Read(buf)
	if err != nil {
		t.Fatalf("read child pid from parent helper: %v", err)
	}
	childPid, err := strconv.Atoi(strings.TrimSpace(string(buf[:n])))
	if err != nil || childPid <= 0 {
		t.Fatalf("invalid child pid %q: %v", string(buf[:n]), err)
	}

	hChild, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_TERMINATE, false, uint32(childPid))
	if err != nil {
		t.Fatalf("OpenProcess(child %d): %v", childPid, err)
	}
	defer func() {
		_ = windows.TerminateProcess(hChild, 1)
		_ = windows.CloseHandle(hChild)
	}()

	if err := parent.Process.Kill(); err != nil {
		t.Fatalf("kill parent helper: %v", err)
	}
	_ = parent.Wait()

	waitRes, err := windows.WaitForSingleObject(hChild, 3000)
	if err != nil || waitRes != windows.WAIT_OBJECT_0 {
		t.Fatalf("expected bound child pid %d to terminate on parent exit; waitRes=%d err=%v", childPid, waitRes, err)
	}
}

func TestProcessTreeTerminatesGrandchildrenOnCancel(t *testing.T) {
	role := os.Getenv("TAGY_TEST_TREE_ROLE")
	if role == "grandchild" {
		time.Sleep(30 * time.Second)
		os.Exit(0)
	}
	if role == "parent" {
		self, err := os.Executable()
		if err != nil {
			os.Exit(2)
		}
		grand := pathutil.BackgroundCommand(self, "-test.run=^TestProcessTreeTerminatesGrandchildrenOnCancel$")
		var env []string
		for _, kv := range os.Environ() {
			if !strings.HasPrefix(kv, "TAGY_TEST_TREE_ROLE=") {
				env = append(env, kv)
			}
		}
		grand.Env = append(env, "TAGY_TEST_TREE_ROLE=grandchild")
		grand.Stdout = os.Stdout
		grand.Stderr = os.Stderr
		if err := grand.Start(); err != nil {
			os.Exit(3)
		}
		fmt.Println(grand.Process.Pid)
		time.Sleep(30 * time.Second)
		os.Exit(0)
	}

	self, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	cmd := pathutil.BackgroundCommandContext(ctx, self, "-test.run=^TestProcessTreeTerminatesGrandchildrenOnCancel$")
	cmd.WaitDelay = 500 * time.Millisecond
	var cleanEnv []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "TAGY_TEST_TREE_ROLE=") {
			cleanEnv = append(cleanEnv, kv)
		}
	}
	cmd.Env = append(cleanEnv, "TAGY_TEST_TREE_ROLE=parent")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe: %v", err)
	}

	tree := pathutil.NewProcessTree(cmd)
	defer tree.Close()

	if err := cmd.Start(); err != nil {
		t.Fatalf("cmd.Start: %v", err)
	}
	if err := tree.Attach(cmd.Process); err != nil {
		t.Fatalf("tree.Attach: %v", err)
	}

	buf := make([]byte, 64)
	n, err := stdout.Read(buf)
	if err != nil {
		t.Fatalf("read grandchild pid: %v", err)
	}
	grandPid, err := strconv.Atoi(strings.TrimSpace(string(buf[:n])))
	if err != nil || grandPid <= 0 {
		t.Fatalf("invalid grandchild pid %q: %v", string(buf[:n]), err)
	}

	hGrand, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_TERMINATE, false, uint32(grandPid))
	if err != nil {
		t.Fatalf("OpenProcess(grandchild %d): %v", grandPid, err)
	}
	defer func() {
		_ = windows.TerminateProcess(hGrand, 1)
		_ = windows.CloseHandle(hGrand)
	}()

	cancelAt := time.Now()
	cancel()

	_ = cmd.Wait()
	if elapsed := time.Since(cancelAt); elapsed > 2*time.Second {
		t.Fatalf("cmd.Wait() took too long after cancel: %v", elapsed)
	}
	waitRes, err := windows.WaitForSingleObject(hGrand, 2000)
	if err != nil || waitRes != windows.WAIT_OBJECT_0 {
		t.Fatalf("expected grandchild pid %d to terminate via Job Object; waitRes=%d err=%v", grandPid, waitRes, err)
	}
}

func TestZeroConsoleWindowFlashAcrossGrandchildrenAndLiveAgy(t *testing.T) {
	role := os.Getenv("TAGY_TEST_FLASH_ROLE")
	if role == "grandchild" {
		hwnd, _, _ := procGetConsoleWindow.Call()
		fmt.Printf("grandchild_hwnd=0x%x", hwnd)
		os.Exit(0)
	}
	if role == "child" {
		hwnd, _, _ := procGetConsoleWindow.Call()
		self, err := os.Executable()
		if err != nil {
			os.Exit(2)
		}
		// Deliberately spawn a bare grandchild WITHOUT HideWindow or CREATE_NO_WINDOW
		// (simulating third-party CLIs / MCP sidecars spawned inside `agy` or `git`)
		// and prove it inherits the windowless console (`GetConsoleWindow() == 0`).
		bareGrand := exec.Command(self, "-test.run=^TestZeroConsoleWindowFlashAcrossGrandchildrenAndLiveAgy$")
		var env []string
		for _, kv := range os.Environ() {
			if !strings.HasPrefix(kv, "TAGY_TEST_FLASH_ROLE=") {
				env = append(env, kv)
			}
		}
		bareGrand.Env = append(env, "TAGY_TEST_FLASH_ROLE=grandchild")
		grandOut, err := bareGrand.CombinedOutput()
		if err != nil {
			os.Exit(3)
		}
		fmt.Printf("child_hwnd=0x%x %s", hwnd, strings.TrimSpace(string(grandOut)))
		os.Exit(0)
	}

	self, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}

	baseline := captureVisibleConsoleWindows()
	var (
		newWinMu sync.Mutex
		newWins  = make(map[uintptr]string)
		stopPoll = make(chan struct{})
		pollDone = make(chan struct{})
	)
	go func() {
		defer close(pollDone)
		for {
			select {
			case <-stopPoll:
				return
			default:
			}
			for h, desc := range captureVisibleConsoleWindows() {
				if _, existed := baseline[h]; !existed {
					newWinMu.Lock()
					newWins[h] = desc
					newWinMu.Unlock()
				}
			}
			time.Sleep(2 * time.Millisecond)
		}
	}()

	defer func() {
		select {
		case <-stopPoll:
		default:
			close(stopPoll)
		}
		<-pollDone
	}()

	// 1. Verify child + unguarded bare grandchild both report GetConsoleWindow() == 0x0.
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()

	childCmd := pathutil.BackgroundCommandContext(ctx, self, "-test.run=^TestZeroConsoleWindowFlashAcrossGrandchildrenAndLiveAgy$")
	var cleanEnv []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "TAGY_TEST_FLASH_ROLE=") {
			cleanEnv = append(cleanEnv, kv)
		}
	}
	childCmd.Env = append(cleanEnv, "TAGY_TEST_FLASH_ROLE=child")
	treeOut, err := childCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("hidden child->bare grandchild probe failed: %v (%s)", err, string(treeOut))
	}
	gotTree := strings.TrimSpace(string(treeOut))
	if !strings.Contains(gotTree, "child_hwnd=0x0") || !strings.Contains(gotTree, "grandchild_hwnd=0x0") {
		t.Fatalf("expected 0x0 console HWND across child and bare grandchild, got %q", gotTree)
	}

	// 2. Empirically test real `git status`, `agy mcp list`, and `agy usage --json` if installed.
	if _, gitErr := exec.LookPath("git"); gitErr == nil {
		if _, err := pathutil.RunHiddenOutput(ctx, "", "git", "status", "--short"); err != nil {
			t.Fatalf("RunHiddenOutput(git status) failed: %v", err)
		}
	}

	if agyBin, findErr := pathutil.FindAgy(); findErr == nil && agyBin != "" {
		if _, err := pathutil.RunHiddenCombinedOutput(ctx, "", agyBin, "mcp", "list"); err != nil {
			t.Fatalf("RunHiddenCombinedOutput(agy mcp list) failed: %v", err)
		}
		usageOut, err := pathutil.RunHiddenOutput(ctx, "", agyBin, "usage", "--json")
		if err != nil {
			t.Fatalf("RunHiddenOutput(agy usage --json) failed: %v", err)
		}
		trimmed := strings.TrimSpace(string(usageOut))
		if trimmed == "" || !json.Valid([]byte(trimmed)) {
			t.Fatalf("expected valid JSON from `agy usage --json`, got %d bytes", len(usageOut))
		}
	}

	close(stopPoll)
	<-pollDone

	newWinMu.Lock()
	defer newWinMu.Unlock()
	if len(newWins) > 0 {
		var list []string
		for _, desc := range newWins {
			list = append(list, desc)
		}
		t.Fatalf("detected visible console/terminal window flash during hidden command execution: %v", list)
	}
}
