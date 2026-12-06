//go:build windows

package ui

import (
	"bytes"
	"io"
	"os"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	kernel32DLL           = windows.NewLazySystemDLL("kernel32.dll")
	procReadConsoleInputW = kernel32DLL.NewProc("ReadConsoleInputW")
	procGetNumberOfEvents = kernel32DLL.NewProc("GetNumberOfConsoleInputEvents")
)

// consoleInputRecord mirrors Win32 INPUT_RECORD's KEY_EVENT_RECORD union (20 bytes).
type consoleInputRecord struct {
	EventType  uint16
	Padding    uint16
	Down       int32
	Repeat     uint16
	VirtualKey uint16
	Scan       uint16
	Char       uint16
	Control    uint32
}

// batchConsoleReader reads batches of up to 256 Win32 console INPUT_RECORDs at
// once instead of 1 record per channel send. This prevents TSP OSC 877 frames
// (`\x1b]877;tsp;...`) from being split across `tern.FlushDelay` (30ms) under
// heavy UI load, where a lone `\x1b` would otherwise flush as Escape and leak
// the trailing `]877;tsp;e;{"ev":"ack",...}` text into the composer.
type batchConsoleReader struct {
	console   windows.Handle
	stopEvent windows.Handle
	closeOnce sync.Once

	mu      sync.Mutex
	pending bytes.Buffer
	highSur uint16
	closed  bool
}

// CustomStdinReader returns a batching io.ReadCloser on Windows consoles so
// multi-byte TSP OSC/APC frames are delivered atomically to `tern.Session`.
func CustomStdinReader() io.ReadCloser {
	h := windows.Handle(os.Stdin.Fd())
	var mode uint32
	if windows.GetConsoleMode(h, &mode) != nil {
		return nil
	}
	ev, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return nil
	}
	return &batchConsoleReader{
		console:   h,
		stopEvent: ev,
	}
}

func (r *batchConsoleReader) Close() error {
	r.closeOnce.Do(func() {
		r.mu.Lock()
		r.closed = true
		r.mu.Unlock()
		_ = windows.SetEvent(r.stopEvent)
	})
	return nil
}

func (r *batchConsoleReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for {
		r.mu.Lock()
		if r.pending.Len() > 0 {
			n, _ := r.pending.Read(p)
			r.mu.Unlock()
			return n, nil
		}
		if r.closed {
			r.mu.Unlock()
			return 0, io.EOF
		}
		r.mu.Unlock()

		handles := [2]windows.Handle{r.console, r.stopEvent}
		waitRes, err := windows.WaitForMultipleObjects(handles[:], false, windows.INFINITE)
		if err != nil {
			return 0, err
		}
		if waitRes == windows.WAIT_OBJECT_0+1 {
			_ = windows.CloseHandle(r.stopEvent)
			return 0, io.EOF
		}

		if err := r.drainAvailableRecords(); err != nil {
			return 0, err
		}
	}
}

func (r *batchConsoleReader) drainAvailableRecords() error {
	var recs [256]consoleInputRecord
	firstPass := true

	for {
		if !firstPass {
			var avail uint32
			ret, _, _ := procGetNumberOfEvents.Call(uintptr(r.console), uintptr(unsafe.Pointer(&avail)))
			if ret == 0 || avail == 0 {
				break
			}
		}
		firstPass = false

		var count uint32
		ret, _, callErr := procReadConsoleInputW.Call(
			uintptr(r.console),
			uintptr(unsafe.Pointer(&recs[0])),
			uintptr(len(recs)),
			uintptr(unsafe.Pointer(&count)),
		)
		if ret == 0 {
			return callErr
		}
		if count == 0 {
			break
		}

		r.mu.Lock()
		for i := uint32(0); i < count; i++ {
			rec := recs[i]
			if rec.EventType != 1 || rec.Down == 0 {
				continue
			}
			var text string
			if rec.Char >= 0xd800 && rec.Char <= 0xdbff {
				r.highSur = rec.Char
				continue
			}
			if rec.Char >= 0xdc00 && rec.Char <= 0xdfff && r.highSur != 0 {
				text = string(utf16.DecodeRune(rune(r.highSur), rune(rec.Char)))
			} else if rec.Char != 0 {
				text = string(rune(rec.Char))
			} else {
				text = winConsoleKeySeq(rec.VirtualKey, rec.Control)
			}
			r.highSur = 0
			if text == "" {
				continue
			}
			if rec.Repeat > 1 {
				text = strings.Repeat(text, int(rec.Repeat))
			}
			r.pending.WriteString(text)
		}
		loneESC := r.pending.Len() == 1 && r.pending.Bytes()[0] == 0x1b
		unterminatedOSC := bytes.HasPrefix(r.pending.Bytes(), []byte("\x1b]877;tsp;")) &&
			!bytes.ContainsRune(r.pending.Bytes(), '\x07')
		r.mu.Unlock()

		// If ConPTY split a host OSC 877 frame right after `\x1b` or mid-frame,
		// coalesce for 2ms so the entire TSP message arrives in one atomic Read.
		if loneESC || unterminatedOSC {
			var avail uint32
			ret2, _, _ := procGetNumberOfEvents.Call(uintptr(r.console), uintptr(unsafe.Pointer(&avail)))
			if ret2 != 0 && avail == 0 {
				time.Sleep(2 * time.Millisecond)
			}
		}
	}
	return nil
}

func winConsoleKeySeq(key uint16, control uint32) string {
	switch key {
	case 0x25:
		return "\x1b[D"
	case 0x26:
		return "\x1b[A"
	case 0x27:
		return "\x1b[C"
	case 0x28:
		return "\x1b[B"
	case 0x21:
		return "\x1b[5~"
	case 0x22:
		return "\x1b[6~"
	case 0x23:
		return "\x1b[F"
	case 0x24:
		return "\x1b[H"
	case 0x2d:
		return "\x1b[2~"
	case 0x2e:
		return "\x1b[3~"
	case 0x20:
		if control&0xc != 0 {
			return "\x00"
		}
	}
	return ""
}
