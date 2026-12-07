//go:build windows

package pathutil

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	createNoWindow    = 0x08000000
	desktopGenericAll = 0x10000000
	hiddenDesktopName = "tagy_headless_bg"
)

var (
	user32DLL         = windows.NewLazySystemDLL("user32.dll")
	procCreateDesktop = user32DLL.NewProc("CreateDesktopW")

	bgDesktopOnce   sync.Once
	bgDesktopHandle uintptr
)

func ensureHiddenDesktop() bool {
	bgDesktopOnce.Do(func() {
		if err := procCreateDesktop.Find(); err != nil {
			return
		}
		namePtr, err := windows.UTF16PtrFromString(hiddenDesktopName)
		if err != nil {
			return
		}
		r1, _, _ := procCreateDesktop.Call(
			uintptr(unsafe.Pointer(namePtr)),
			0,
			0,
			0,
			desktopGenericAll,
			0,
		)
		bgDesktopHandle = r1
	})
	return bgDesktopHandle != 0
}

// HideBackgroundWindow configures a non-interactive Windows subprocess to run
// inside an isolated headless console (`CREATE_NO_WINDOW` + `SW_HIDE`).
func HideBackgroundWindow(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: createNoWindow,
	}
}

func runHiddenCapture(ctx context.Context, dir string, combined bool, name string, args ...string) ([]byte, error) {
	if !ensureHiddenDesktop() {
		return fallbackHiddenCapture(ctx, dir, combined, name, args...)
	}
	out, err := spawnOnHiddenDesktop(ctx, dir, combined, name, args...)
	if err != nil && out == nil {
		return fallbackHiddenCapture(ctx, dir, combined, name, args...)
	}
	return out, err
}

func fallbackHiddenCapture(ctx context.Context, dir string, combined bool, name string, args ...string) ([]byte, error) {
	cmd := BackgroundCommandContext(ctx, name, args...)
	cmd.Dir = dir
	if combined {
		return cmd.CombinedOutput()
	}
	return cmd.Output()
}

func spawnOnHiddenDesktop(ctx context.Context, dir string, combined bool, name string, args ...string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	exePath, err := exec.LookPath(name)
	if err != nil {
		return nil, err
	}

	devNull, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		return nil, err
	}
	defer devNull.Close()

	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer stdoutR.Close()

	var (
		stderrR *os.File
		stderrW *os.File
	)
	if !combined {
		stderrR, stderrW, err = os.Pipe()
		if err != nil {
			_ = stdoutW.Close()
			return nil, err
		}
		defer stderrR.Close()
	}

	inH := windows.Handle(devNull.Fd())
	outH := windows.Handle(stdoutW.Fd())
	errH := outH
	if stderrW != nil {
		errH = windows.Handle(stderrW.Fd())
	}

	inheritHandles := []windows.Handle{inH, outH}
	if errH != outH {
		inheritHandles = append(inheritHandles, errH)
	}
	for _, h := range inheritHandles {
		if err := windows.SetHandleInformation(h, windows.HANDLE_FLAG_INHERIT, windows.HANDLE_FLAG_INHERIT); err != nil {
			_ = stdoutW.Close()
			if stderrW != nil {
				_ = stderrW.Close()
			}
			return nil, err
		}
	}

	attrList, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		_ = stdoutW.Close()
		if stderrW != nil {
			_ = stderrW.Close()
		}
		return nil, err
	}
	defer attrList.Delete()

	if err := attrList.Update(
		windows.PROC_THREAD_ATTRIBUTE_HANDLE_LIST,
		unsafe.Pointer(&inheritHandles[0]),
		uintptr(len(inheritHandles))*unsafe.Sizeof(inheritHandles[0]),
	); err != nil {
		_ = stdoutW.Close()
		if stderrW != nil {
			_ = stderrW.Close()
		}
		return nil, err
	}

	argv := make([]string, 0, 1+len(args))
	argv = append(argv, exePath)
	argv = append(argv, args...)
	cmdLinePtr, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(argv))
	if err != nil {
		_ = stdoutW.Close()
		if stderrW != nil {
			_ = stderrW.Close()
		}
		return nil, err
	}
	appPtr, err := windows.UTF16PtrFromString(exePath)
	if err != nil {
		_ = stdoutW.Close()
		if stderrW != nil {
			_ = stderrW.Close()
		}
		return nil, err
	}
	var dirPtr *uint16
	if dir != "" {
		dirPtr, err = windows.UTF16PtrFromString(dir)
		if err != nil {
			_ = stdoutW.Close()
			if stderrW != nil {
				_ = stderrW.Close()
			}
			return nil, err
		}
	}
	desktopPtr, err := windows.UTF16PtrFromString(hiddenDesktopName)
	if err != nil {
		_ = stdoutW.Close()
		if stderrW != nil {
			_ = stderrW.Close()
		}
		return nil, err
	}

	siEx := windows.StartupInfoEx{
		StartupInfo: windows.StartupInfo{
			Cb:         uint32(unsafe.Sizeof(windows.StartupInfoEx{})),
			Desktop:    desktopPtr,
			Flags:      windows.STARTF_USESHOWWINDOW | windows.STARTF_USESTDHANDLES,
			ShowWindow: windows.SW_HIDE,
			StdInput:   inH,
			StdOutput:  outH,
			StdErr:     errH,
		},
		ProcThreadAttributeList: attrList.List(),
	}

	var pi windows.ProcessInformation
	flags := uint32(windows.CREATE_NO_WINDOW | windows.EXTENDED_STARTUPINFO_PRESENT)
	err = windows.CreateProcess(
		appPtr,
		cmdLinePtr,
		nil,
		nil,
		true,
		flags,
		nil,
		dirPtr,
		&siEx.StartupInfo,
		&pi,
	)
	_ = stdoutW.Close()
	if stderrW != nil {
		_ = stderrW.Close()
	}
	if err != nil {
		return nil, err
	}
	_ = windows.CloseHandle(pi.Thread)
	defer windows.CloseHandle(pi.Process)

	var stdoutBuf, stderrBuf bytes.Buffer
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(&stdoutBuf, stdoutR)
	}()
	if stderrR != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = io.Copy(&stderrBuf, stderrR)
		}()
	}

	waitDone := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = windows.TerminateProcess(pi.Process, 1)
		case <-waitDone:
		}
	}()

	_, waitErr := windows.WaitForSingleObject(pi.Process, windows.INFINITE)
	close(waitDone)
	wg.Wait()

	outBytes := stdoutBuf.Bytes()
	if waitErr != nil {
		return outBytes, waitErr
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return outBytes, ctxErr
	}

	var exitCode uint32
	if err := windows.GetExitCodeProcess(pi.Process, &exitCode); err != nil {
		return outBytes, err
	}
	if exitCode != 0 {
		if !combined && stderrBuf.Len() > 0 {
			return outBytes, fmt.Errorf("exit status %d: %s", exitCode, bytes.TrimSpace(stderrBuf.Bytes()))
		}
		return outBytes, fmt.Errorf("exit status %d", exitCode)
	}
	return outBytes, nil
}
