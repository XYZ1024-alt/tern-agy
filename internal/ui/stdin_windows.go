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
	"unicode/utf8"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	incompletePollSliceMs = 2
	incompleteMaxIdleWait = 20 * time.Millisecond
	maxCoalescePending    = 4 << 20 // 4 MiB safety ceiling for a single coalesced frame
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
// once and holds any trailing incomplete VT/TSP escape sequence across Read
// boundaries. This prevents TSP OSC 877 (`\x1b]877;tsp;...`) and APC
// (`\x1b_tsp;...\x1b\\`) frames from splitting across `tern.FlushDelay` (30ms)
// under heavy UI load, while flushing genuine bare `Esc` presses cleanly.
type batchConsoleReader struct {
	console        windows.Handle
	stopEvent      windows.Handle
	coalesceWindow time.Duration
	pollSliceMs    uint32

	// Hooks default to Win32 console syscalls and allow deterministic unit tests.
	waitFn  func(timeoutMs uint32) (signaled bool, stopped bool, err error)
	drainFn func() error

	closeOnce sync.Once
	mu        sync.Mutex
	pending   bytes.Buffer
	highSur   uint16
	reading   bool
	closed    bool
}

// CustomStdinReader returns a batching io.ReadCloser on Windows consoles so
// multi-byte TSP OSC/APC frames and CSI/SS3 key sequences are delivered without
// mid-sequence splits to `tern.Session`.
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
	r := &batchConsoleReader{
		console:        h,
		stopEvent:      ev,
		coalesceWindow: incompleteMaxIdleWait,
		pollSliceMs:    incompletePollSliceMs,
	}
	r.waitFn = r.waitConsole
	r.drainFn = r.drainAvailableRecords
	return r
}

func (r *batchConsoleReader) Close() error {
	r.closeOnce.Do(func() {
		r.mu.Lock()
		r.closed = true
		stopEv := r.stopEvent
		idle := !r.reading
		r.mu.Unlock()

		if stopEv != 0 {
			_ = windows.SetEvent(stopEv)
		}
		if idle {
			r.mu.Lock()
			r.closeStopHandleLocked()
			r.mu.Unlock()
		}
	})
	return nil
}

func (r *batchConsoleReader) closeStopHandleLocked() {
	if r.stopEvent != 0 && !r.reading {
		_ = windows.CloseHandle(r.stopEvent)
		r.stopEvent = 0
	}
}

func (r *batchConsoleReader) wait(timeoutMs uint32) (signaled bool, stopped bool, err error) {
	if r.waitFn != nil {
		return r.waitFn(timeoutMs)
	}
	return r.waitConsole(timeoutMs)
}

func (r *batchConsoleReader) drain() error {
	if r.drainFn != nil {
		return r.drainFn()
	}
	return r.drainAvailableRecords()
}

func (r *batchConsoleReader) waitConsole(timeoutMs uint32) (signaled bool, stopped bool, err error) {
	r.mu.Lock()
	stopEv := r.stopEvent
	closed := r.closed
	r.mu.Unlock()
	if closed || stopEv == 0 {
		return false, true, nil
	}

	handles := [2]windows.Handle{r.console, stopEv}
	waitRes, waitErr := windows.WaitForMultipleObjects(handles[:], false, timeoutMs)
	if waitErr != nil {
		return false, false, waitErr
	}
	switch waitRes {
	case windows.WAIT_OBJECT_0:
		return true, false, nil
	case windows.WAIT_OBJECT_0 + 1:
		return false, true, nil
	case uint32(windows.WAIT_TIMEOUT):
		return false, false, nil
	default:
		return false, false, nil
	}
}

func (r *batchConsoleReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}

	r.mu.Lock()
	if r.closed && r.pending.Len() == 0 {
		r.closeStopHandleLocked()
		r.mu.Unlock()
		return 0, io.EOF
	}
	r.reading = true
	r.mu.Unlock()

	defer func() {
		r.mu.Lock()
		r.reading = false
		if r.closed {
			r.closeStopHandleLocked()
		}
		r.mu.Unlock()
	}()

	for {
		if err := r.drain(); err != nil {
			return 0, err
		}

		r.mu.Lock()
		if r.pending.Len() > 0 {
			completeLen := completeInputPrefix(r.pending.Bytes())
			if completeLen > 0 || r.closed || r.pending.Len() >= maxCoalescePending {
				emit := completeLen
				if emit <= 0 {
					emit = r.pending.Len()
				}
				if emit > len(p) {
					emit = len(p)
				}
				n, _ := r.pending.Read(p[:emit])
				r.mu.Unlock()
				return n, nil
			}

			// r.pending begins with an incomplete ESC sequence (completeLen == 0).
			// Poll in ~2ms slices up to ~20ms of idle time until closed, or flush
			// cleanly if no follow-up bytes arrive (e.g. a bare Esc key press).
			lastLen := r.pending.Len()
			r.mu.Unlock()

			n, err, ok := r.coalesceIncompleteHead(p, lastLen)
			if ok {
				return n, err
			}
			continue
		}

		if r.closed {
			r.mu.Unlock()
			return 0, io.EOF
		}
		r.mu.Unlock()

		_, stopped, err := r.wait(windows.INFINITE)
		if err != nil {
			return 0, err
		}
		if stopped {
			return 0, io.EOF
		}
	}
}

func (r *batchConsoleReader) coalesceIncompleteHead(p []byte, lastLen int) (int, error, bool) {
	window := r.coalesceWindow
	if window <= 0 {
		window = incompleteMaxIdleWait
	}
	sliceMs := r.pollSliceMs
	if sliceMs == 0 {
		sliceMs = incompletePollSliceMs
	}
	deadline := time.Now().Add(window)

	for {
		rem := time.Until(deadline)
		if rem <= 0 {
			break
		}
		waitMs := sliceMs
		if remMs := uint32((rem + time.Millisecond - 1) / time.Millisecond); remMs < waitMs {
			waitMs = remMs
		}
		if waitMs == 0 {
			waitMs = 1
		}

		_, stopped, err := r.wait(waitMs)
		if err != nil {
			return 0, err, true
		}
		if !stopped {
			if err := r.drain(); err != nil {
				return 0, err, true
			}
		}

		r.mu.Lock()
		curLen := r.pending.Len()
		if curLen == 0 {
			closed := r.closed || stopped
			r.mu.Unlock()
			if closed {
				return 0, io.EOF, true
			}
			return 0, nil, false
		}
		completeLen := completeInputPrefix(r.pending.Bytes())
		if completeLen > 0 || r.closed || stopped || curLen >= maxCoalescePending {
			emit := completeLen
			if emit <= 0 {
				emit = curLen
			}
			if emit > len(p) {
				emit = len(p)
			}
			n, _ := r.pending.Read(p[:emit])
			r.mu.Unlock()
			return n, nil, true
		}
		if curLen > lastLen {
			lastLen = curLen
			deadline = time.Now().Add(window)
		}
		r.mu.Unlock()
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.pending.Len() == 0 {
		if r.closed {
			return 0, io.EOF, true
		}
		return 0, nil, false
	}
	emit := r.pending.Len()
	if emit > len(p) {
		emit = len(p)
	}
	n, _ := r.pending.Read(p[:emit])
	return n, nil, true
}

func (r *batchConsoleReader) drainAvailableRecords() error {
	var recs [256]consoleInputRecord

	for {
		var avail uint32
		ret, _, evErr := procGetNumberOfEvents.Call(uintptr(r.console), uintptr(unsafe.Pointer(&avail)))
		if ret == 0 {
			return evErr
		}
		if avail == 0 {
			break
		}

		req := uint32(len(recs))
		if avail < req {
			req = avail
		}
		var count uint32
		ret, _, callErr := procReadConsoleInputW.Call(
			uintptr(r.console),
			uintptr(unsafe.Pointer(&recs[0])),
			uintptr(req),
			uintptr(unsafe.Pointer(&count)),
		)
		if ret == 0 {
			return callErr
		}
		if count == 0 {
			break
		}

		r.mu.Lock()
		r.appendRecordsLocked(recs[:count])
		r.mu.Unlock()
	}
	return nil
}

func (r *batchConsoleReader) appendRecordsLocked(recs []consoleInputRecord) {
	for _, rec := range recs {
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
}

// completeInputPrefix scans buf left-to-right and returns the byte offset of
// any trailing incomplete escape sequence (or trailing partial UTF-8 rune).
//
//   - Returns len(buf) when every sequence in buf is complete.
//   - Returns 0 < k < len(buf) when buf[:k] is complete and buf[k:] is an
//     unterminated trailing ESC sequence (lone `\x1b`, OSC `\x1b]...`,
//     APC/DCS/PM/SOS `\x1b_...`, CSI `\x1b[...`, SS3 `\x1bO...`, or Alt+UTF8).
//   - Returns 0 when buf starts with an incomplete sequence.
func completeInputPrefix(buf []byte) int {
	i := 0
	for i < len(buf) {
		rel := bytes.IndexByte(buf[i:], 0x1b)
		if rel < 0 {
			return trimIncompleteUTF8Tail(buf)
		}
		esc := i + rel
		if esc+1 >= len(buf) {
			return esc
		}

		intro := buf[esc+1]
		switch intro {
		case ']':
			// OSC (\x1b]...): terminated by BEL (\x07) or ST (\x1b\\).
			end, ok := scanControlStringEnd(buf, esc+2, true)
			if !ok {
				return esc
			}
			i = end
		case '_', 'P', '^', 'X':
			// APC (\x1b_tsp;...\x1b\\), DCS, PM, SOS: terminated by ST (\x1b\\).
			end, ok := scanControlStringEnd(buf, esc+2, false)
			if !ok {
				return esc
			}
			i = end
		case '[', 'O':
			// CSI (\x1b[...) or SS3 (\x1bO...): parameter/intermediate bytes + final byte 0x40..0x7e.
			end, ok := scanCSIOrSS3End(buf, esc+2)
			if !ok {
				return esc
			}
			i = end
		case 0x1b:
			// Consecutive ESC: emit the first ESC and evaluate the second ESC
			// on the next iteration in case it opens a TSP OSC/APC/CSI frame.
			i = esc + 1
		default:
			if intro >= 0x80 && !utf8.FullRune(buf[esc+1:]) {
				return esc
			}
			_, rLen := utf8.DecodeRune(buf[esc+1:])
			if rLen <= 0 {
				rLen = 1
			}
			i = esc + 1 + rLen
		}
	}
	return len(buf)
}

func scanControlStringEnd(buf []byte, pos int, allowBEL bool) (int, bool) {
	for j := pos; j < len(buf); j++ {
		b := buf[j]
		if allowBEL && b == 0x07 {
			return j + 1, true
		}
		if b == 0x18 || b == 0x1a {
			// ECMA-48 CAN / SUB aborts an in-flight control string.
			return j + 1, true
		}
		if b == 0x1b {
			if j+1 >= len(buf) {
				// Trailing ESC may be the first byte of ST (\x1b\\).
				return 0, false
			}
			if buf[j+1] == '\\' {
				return j + 2, true
			}
		}
	}
	return 0, false
}

func scanCSIOrSS3End(buf []byte, pos int) (int, bool) {
	j := pos
	for j < len(buf) && buf[j] >= 0x30 && buf[j] <= 0x3f {
		j++
	}
	for j < len(buf) && buf[j] >= 0x20 && buf[j] <= 0x2f {
		j++
	}
	if j >= len(buf) {
		return 0, false
	}
	if buf[j] >= 0x40 && buf[j] <= 0x7e {
		return j + 1, true
	}
	// Unexpected control byte (e.g. a fresh ESC): end before buf[j] so buf[j]
	// is inspected on the next outer iteration.
	return j, true
}

func trimIncompleteUTF8Tail(buf []byte) int {
	n := len(buf)
	for back := 1; back < utf8.UTFMax && back <= n; back++ {
		b := buf[n-back]
		if b < 0x80 {
			return n
		}
		if b&0xc0 != 0x80 {
			if !utf8.FullRune(buf[n-back:]) {
				return n - back
			}
			return n
		}
	}
	return n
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
