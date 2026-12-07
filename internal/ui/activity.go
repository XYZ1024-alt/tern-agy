// Package ui implements the native Tern Surface Protocol (TSP) chat frontend
// for Google Antigravity (`tagy`).
package ui

import (
	"encoding/base64"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"

	"golang.org/x/term"
)

const (
	oscStatusStart = "\x1b]7501;"
	oscStatusEnd   = "\x1b\\"
	oscStatusMax   = 2048
)

// Activity represents the session status reported to Tern's tab chrome,
// Attention Inbox, and desktop notification center via OSC 7501.
type Activity struct {
	State string // "idle", "working", "blocked", "done", "error"
	Kind  string // for "blocked": "permission" or "question"
	Msg   string // human-readable reason for "blocked" or "error"
	Bell  bool   // emit terminal BEL (\a) once when transitioning into attention state
}

// TTYWriter serializes TSP APC frames and OSC 7501 status sequences onto a
// single terminal file descriptor so frames never interleave.
type TTYWriter struct {
	mu   sync.Mutex
	f    *os.File
	last string
}

// NewTTYWriter wraps f for thread-safe TSP and OSC 7501 writes.
func NewTTYWriter(f *os.File) *TTYWriter {
	return &TTYWriter{f: f}
}

func (t *TTYWriter) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.f.Write(p)
}

// Report emits an OSC 7501 sequence when the activity state changes.
func (t *TTYWriter) Report(app string, act Activity) {
	if t == nil || t.f == nil {
		return
	}
	seq := EncodeStatusReport(app, act)
	t.mu.Lock()
	defer t.mu.Unlock()
	if seq == t.last {
		return
	}
	t.last = seq
	if act.Bell {
		_, _ = t.f.WriteString(seq + "\a")
		return
	}
	_, _ = t.f.WriteString(seq)
}

// Clear resets the pane's reported status on exit.
func (t *TTYWriter) Clear() {
	if t == nil || t.f == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.last == "" {
		return
	}
	t.last = ""
	_, _ = t.f.WriteString(oscStatusStart + "state=clear" + oscStatusEnd)
}

// SetTitle updates the terminal / tab title via OSC 2 without interleaving TSP frames.
func (t *TTYWriter) SetTitle(title string) {
	if t == nil || t.f == nil {
		return
	}
	clean := strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, title)
	if clean == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	_, _ = t.f.WriteString("\x1b]2;" + clean + "\x07")
}

// EncodeStatusReport formats an OSC 7501 status payload.
func EncodeStatusReport(app string, act Activity) string {
	state := act.State
	if state == "" {
		state = "idle"
	}
	b := "state=" + state
	if state == "blocked" && act.Kind != "" {
		b += ":kind=" + act.Kind
	}
	if app != "" {
		b += ":app=" + app
	}
	if state == "blocked" || state == "error" {
		if msg := strings.Join(strings.Fields(act.Msg), " "); msg != "" {
			if len(msg) > oscStatusMax {
				msg = strings.ToValidUTF8(msg[:oscStatusMax], "")
			}
			b += ":msg=" + base64.StdEncoding.EncodeToString([]byte(msg))
		}
	}
	return oscStatusStart + b + oscStatusEnd
}

// IsTerminal reports whether both stdin and stdout are interactive terminals.
func IsTerminal() bool {
	return term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd()))
}

// MakeRawTerminal switches stdin into raw mode and returns its restore closure.
func MakeRawTerminal() (func() error, error) {
	fd := int(os.Stdin.Fd())
	saved, err := term.GetState(fd)
	if err != nil {
		return nil, err
	}
	if _, err := term.MakeRaw(fd); err != nil {
		return nil, err
	}
	return func() error {
		return term.Restore(fd, saved)
	}, nil
}

// CloseOnSignal invokes cleanup when the process receives an interrupt, hangup, or termination signal.
func CloseOnSignal(cleanup func()) func() {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	done := make(chan struct{})
	go func() {
		select {
		case <-ch:
			cleanup()
		case <-done:
		}
	}()
	return func() {
		signal.Stop(ch)
		close(done)
	}
}
