package ui

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf16"

	"github.com/XYZ1024-alt/tern-agy/internal/acp"
	"github.com/stencil-hq/tern-sdk/go/tern/ui"
)

const (
	composerUndoLimit    = 200
	composerHistoryLimit = acp.MaxPromptHistoryEntries
)

// Composer manages the multi-line prompt buffer, UTF-16 caret synchronization
// with Tern's native `ui.Editor`, undo/redo stack, and sent-message history.
type Composer struct {
	text          []rune
	cursor        int
	undo          []editorSnapshot
	redo          []editorSnapshot
	history       []string
	histIdx       int
	stash         string
	historyBrowse bool
}

type editorSnapshot struct {
	text   string
	cursor int
}

func (c *Composer) String() string {
	return string(c.text)
}

func (c *Composer) Empty() bool {
	return len(c.text) == 0
}

// BrowsingHistory reports whether `Up`/`Down` are actively cycling through
// recalled history entries rather than moving line-by-line inside the buffer.
func (c *Composer) BrowsingHistory() bool {
	return c.historyBrowse
}

// ExitHistoryBrowse commits the current buffer for normal line-by-line editing.
func (c *Composer) ExitHistoryBrowse() {
	c.historyBrowse = false
}

func (c *Composer) setBuffer(s string) {
	s = filterIncomingText(s)
	c.text = []rune(s)
	c.cursor = len(c.text)
}

func (c *Composer) Set(s string) {
	c.setBuffer(s)
	c.histIdx = len(c.history)
	c.stash = ""
	c.historyBrowse = false
}

func (c *Composer) Reset() {
	if len(c.text) > 0 {
		c.pushUndo()
	}
	c.text = nil
	c.cursor = 0
	c.histIdx = len(c.history)
	c.stash = ""
	c.historyBrowse = false
}

func (c *Composer) Insert(s string) {
	s = filterIncomingText(s)
	if s == "" {
		return
	}
	c.historyBrowse = false
	r := []rune(s)
	c.pushUndo()
	c.text = append(c.text[:c.cursor], append(r, c.text[c.cursor:]...)...)
	c.cursor += len(r)
}

func (c *Composer) DeleteRange(from, to int) {
	c.historyBrowse = false
	from = max(0, min(from, len(c.text)))
	to = max(0, min(to, len(c.text)))
	if from >= to {
		return
	}
	c.pushUndo()
	c.text = append(c.text[:from], c.text[to:]...)
	c.cursor = from
}

// UTF16Len returns the current buffer length in UTF-16 code units.
func (c *Composer) UTF16Len() int {
	return len(utf16.Encode(c.text))
}

// CursorUTF16 returns the caret position in UTF-16 code units as required by `ui.Editor`.
func (c *Composer) CursorUTF16() int {
	clamped := max(0, min(c.cursor, len(c.text)))
	return len(utf16.Encode(c.text[:clamped]))
}

// Decor returns semantic UTF-16 highlight spans for leading `/commands`,
// `!shell` invocations, and inline `@file` / `@mention` tokens inside `ui.Editor`.
func (c *Composer) Decor() []ui.Decor {
	n := len(c.text)
	if n == 0 {
		return nil
	}

	offsets := make([]int, n+1)
	for i, r := range c.text {
		w := 1
		if r > 0xFFFF {
			w = 2
		}
		offsets[i+1] = offsets[i] + w
	}

	var out []ui.Decor

	firstNonSpace := 0
	for firstNonSpace < n && (c.text[firstNonSpace] == ' ' || c.text[firstNonSpace] == '\t') {
		firstNonSpace++
	}

	if firstNonSpace < n {
		switch c.text[firstNonSpace] {
		case '!':
			lineEnd := firstNonSpace + 1
			for lineEnd < n && c.text[lineEnd] != '\n' {
				lineEnd++
			}
			out = append(out, ui.Decor{
				From: offsets[firstNonSpace],
				To:   offsets[firstNonSpace+1],
				S:    "warning strong",
			})
			if lineEnd > firstNonSpace+1 {
				out = append(out, ui.Decor{
					From: offsets[firstNonSpace+1],
					To:   offsets[lineEnd],
					S:    "code",
				})
			}
			return out

		case '/':
			cmdEnd := firstNonSpace + 1
			for cmdEnd < n && !unicode.IsSpace(c.text[cmdEnd]) {
				cmdEnd++
			}
			if cmdEnd > firstNonSpace+1 && !strings.ContainsRune(string(c.text[firstNonSpace+1:cmdEnd]), '/') {
				hlEnd := cmdEnd
				if strings.EqualFold(string(c.text[firstNonSpace:cmdEnd]), "/swarm") {
					rest := string(c.text[cmdEnd:])
					for _, sub := range []string{" board", " overview", " agents", " workers"} {
						if len(rest) >= len(sub) && strings.EqualFold(rest[:len(sub)], sub) && (len(rest) == len(sub) || unicode.IsSpace(c.text[cmdEnd+len(sub)])) {
							hlEnd = cmdEnd + len(sub)
							break
						}
					}
				}
				out = append(out, ui.Decor{
					From: offsets[firstNonSpace],
					To:   offsets[hlEnd],
					S:    "accent strong",
				})
			}
		}
	}

	for i := 0; i < n; i++ {
		if c.text[i] != '@' {
			continue
		}
		if i > 0 && !unicode.IsSpace(c.text[i-1]) {
			continue
		}
		if i+1 < n && (c.text[i+1] == '"' || c.text[i+1] == '\'') {
			quote := c.text[i+1]
			closeIdx := -1
			for j := i + 2; j < n && c.text[j] != '\n'; j++ {
				if c.text[j] == quote {
					closeIdx = j
					break
				}
			}
			if closeIdx > i+2 {
				tokenBody := string(c.text[i+2 : closeIdx])
				style := "info strong"
				if strings.ContainsAny(tokenBody, "/\\. \t") {
					style = "path accent"
				}
				out = append(out, ui.Decor{
					From: offsets[i],
					To:   offsets[closeIdx+1],
					S:    style,
				})
				i = closeIdx
				continue
			}
		}
		end := i + 1
		for end < n && !unicode.IsSpace(c.text[end]) {
			end++
		}
		for end > i+1 && strings.ContainsRune(",.;:!?)'\"", c.text[end-1]) {
			end--
		}
		if end > i+1 {
			tokenBody := string(c.text[i+1 : end])
			style := "info strong"
			if strings.ContainsAny(tokenBody, "/\\.") {
				style = "path accent"
			}
			out = append(out, ui.Decor{
				From: offsets[i],
				To:   offsets[end],
				S:    style,
			})
			i = end - 1
		}
	}
	return out
}

// ApplyNativeEdit applies a `tern.Edit` event whose offsets are in UTF-16 units.
// Returns false if expectedLen does not match the current UTF-16 length (stale edit).
func (c *Composer) ApplyNativeEdit(from16, to16 int, insertText string, cursor16 int, expectedLen int) bool {
	if expectedLen != c.UTF16Len() {
		return false
	}
	from := c.runeIndexFromUTF16(from16)
	to := c.runeIndexFromUTF16(to16)
	if to < from {
		from, to = to, from
	}
	prevCursor := c.cursor
	cleanInsert := filterIncomingText(insertText)
	if from != to || cleanInsert != "" {
		c.pushUndo()
		ins := []rune(cleanInsert)
		c.text = append(c.text[:from], append(ins, c.text[to:]...)...)
	}
	if cleanInsert == insertText {
		c.cursor = min(len(c.text), c.runeIndexFromUTF16(cursor16))
	} else {
		c.cursor = min(len(c.text), from+len([]rune(cleanInsert)))
	}
	if from != to || cleanInsert != "" || c.cursor != prevCursor {
		c.historyBrowse = false
	}
	return true
}

func (c *Composer) Undo() bool {
	if len(c.undo) == 0 {
		return false
	}
	c.historyBrowse = false
	c.redo = append(c.redo, editorSnapshot{text: string(c.text), cursor: c.cursor})
	last := c.undo[len(c.undo)-1]
	c.undo = c.undo[:len(c.undo)-1]
	c.text = []rune(last.text)
	c.cursor = min(last.cursor, len(c.text))
	return true
}

func (c *Composer) Redo() bool {
	if len(c.redo) == 0 {
		return false
	}
	c.historyBrowse = false
	c.undo = append(c.undo, editorSnapshot{text: string(c.text), cursor: c.cursor})
	last := c.redo[len(c.redo)-1]
	c.redo = c.redo[:len(c.redo)-1]
	c.text = []rune(last.text)
	c.cursor = min(last.cursor, len(c.text))
	return true
}

func (c *Composer) PrevChar() int { return max(0, c.cursor-1) }
func (c *Composer) NextChar() int { return min(len(c.text), c.cursor+1) }

func (c *Composer) PrevWord() int {
	i := c.cursor
	for i > 0 && unicode.IsSpace(c.text[i-1]) {
		i--
	}
	for i > 0 && !unicode.IsSpace(c.text[i-1]) {
		i--
	}
	return i
}

func (c *Composer) NextWord() int {
	i := c.cursor
	for i < len(c.text) && unicode.IsSpace(c.text[i]) {
		i++
	}
	for i < len(c.text) && !unicode.IsSpace(c.text[i]) {
		i++
	}
	return i
}

func (c *Composer) LineStart() int {
	i := c.cursor
	for i > 0 && c.text[i-1] != '\n' {
		i--
	}
	return i
}

func (c *Composer) LineEnd() int {
	i := c.cursor
	for i < len(c.text) && c.text[i] != '\n' {
		i++
	}
	return i
}

// MoveLine moves the caret up (-1) or down (+1) one logical line. Returns false
// when already at the top or bottom line so Up/Down can browse history instead.
func (c *Composer) MoveLine(dir int) bool {
	ls := c.LineStart()
	col := c.cursor - ls
	if dir < 0 {
		if ls == 0 {
			return false
		}
		prevEnd := ls - 1
		ps := prevEnd
		for ps > 0 && c.text[ps-1] != '\n' {
			ps--
		}
		c.cursor = min(ps+col, prevEnd)
		c.historyBrowse = false
		return true
	}
	le := c.LineEnd()
	if le >= len(c.text) {
		return false
	}
	ns := le + 1
	ne := ns
	for ne < len(c.text) && c.text[ne] != '\n' {
		ne++
	}
	c.cursor = min(ns+col, ne)
	c.historyBrowse = false
	return true
}

func normalizeComposerHistoryEntry(s string) string {
	return strings.TrimSpace(filterIncomingText(s))
}

// SetHistory replaces the prompt history with cleanly deduplicated entries
// capped at composerHistoryLimit (keeping the most recent occurrence order).
func (c *Composer) SetHistory(entries []string) {
	if len(entries) == 0 {
		c.history = nil
		c.histIdx = 0
		c.stash = ""
		c.historyBrowse = false
		return
	}
	c.history = acp.PromptHistoryPrependPrefix(nil, entries, composerHistoryLimit, normalizeComposerHistoryEntry)
	c.histIdx = len(c.history)
	c.stash = ""
	c.historyBrowse = false
}

// PrependHistory adds older prompt entries ahead of the current history without
// duplicating existing entries, exceeding `composerHistoryLimit`, or disrupting
// an active history-browsing position and stashed draft.
func (c *Composer) PrependHistory(entries []string) {
	prefix := acp.PromptHistoryPrependPrefix(c.history, entries, composerHistoryLimit, normalizeComposerHistoryEntry)
	if len(prefix) == 0 {
		return
	}
	wasBrowsing := c.histIdx >= 0 && c.histIdx < len(c.history)
	c.history = append(prefix, c.history...)
	if wasBrowsing {
		c.histIdx += len(prefix)
	} else {
		c.histIdx = len(c.history)
		c.historyBrowse = false
	}
}

// History returns a copy of the recorded sent-prompt history (oldest first).
func (c *Composer) History() []string {
	return slices.Clone(c.history)
}

// Remember records a submitted prompt into history.
func (c *Composer) Remember(text string) {
	text = normalizeComposerHistoryEntry(text)
	if text == "" {
		return
	}
	if n := len(c.history); n == 0 || c.history[n-1] != text {
		c.history = append(c.history, text)
		if len(c.history) > composerHistoryLimit {
			excess := len(c.history) - composerHistoryLimit
			copy(c.history, c.history[excess:])
			clear(c.history[composerHistoryLimit:])
			c.history = c.history[:composerHistoryLimit]
		}
	}
	c.histIdx = len(c.history)
	c.stash = ""
	c.historyBrowse = false
}

// BrowseHistory walks backward (-1) or forward (+1) through sent prompts.
// While recalling history entries, `c.historyBrowse` stays active so subsequent
// `Up`/`Down` presses step across full multi-line prompts until the user edits
// or moves the caret horizontally.
func (c *Composer) BrowseHistory(dir int) bool {
	n := len(c.history)
	if n == 0 {
		return false
	}
	if c.histIdx >= n {
		c.stash = string(c.text)
	}
	next := max(0, min(n, c.histIdx+dir))
	if next == c.histIdx {
		return false
	}
	c.histIdx = next
	if next == n {
		c.setBuffer(c.stash)
		c.historyBrowse = false
	} else {
		c.setBuffer(c.history[next])
		c.historyBrowse = true
	}
	return true
}

// ActiveToken returns the active `/` command or `@` mention token preceding the
// caret and its starting rune offset, including unclosed quoted `@"..."` or
// `@'...'` path tokens containing spaces.
func (c *Composer) ActiveToken() (token string, startRune int) {
	clamped := max(0, min(c.cursor, len(c.text)))
	if qStart, _ := activeQuotedAtToken(c.text, clamped); qStart >= 0 {
		return string(c.text[qStart:clamped]), qStart
	}
	start := clamped
	for start > 0 && !unicode.IsSpace(c.text[start-1]) {
		start--
	}
	return string(c.text[start:clamped]), start
}

// ReplaceActiveToken substitutes the token around the caret with replacement.
func (c *Composer) ReplaceActiveToken(replacement string) {
	clamped := max(0, min(c.cursor, len(c.text)))
	qStart, quote := activeQuotedAtToken(c.text, clamped)
	var start, end int
	if qStart >= 0 {
		start = qStart
		end = clamped
		closeIdx := -1
		for scan := clamped; scan < len(c.text) && c.text[scan] != '\n'; scan++ {
			if c.text[scan] == quote {
				closeIdx = scan
				break
			}
		}
		if closeIdx >= 0 {
			end = closeIdx + 1
		} else {
			for end < len(c.text) && !unicode.IsSpace(c.text[end]) {
				end++
			}
		}
	} else {
		_, start = c.ActiveToken()
		end = clamped
		for end < len(c.text) && !unicode.IsSpace(c.text[end]) {
			end++
		}
	}
	c.historyBrowse = false
	c.pushUndo()
	rep := []rune(filterIncomingText(replacement))
	c.text = append(c.text[:start], append(rep, c.text[end:]...)...)
	c.cursor = start + len(rep)
}

// activeQuotedAtToken reports the starting rune index and quote delimiter if
// cursor sits inside an unclosed `@"..."` or `@'...'` token on the current line.
func activeQuotedAtToken(text []rune, cursor int) (start int, quote rune) {
	lineStart := cursor
	for lineStart > 0 && text[lineStart-1] != '\n' {
		lineStart--
	}
	i := lineStart
	for i < cursor {
		if text[i] == '@' && (i == lineStart || unicode.IsSpace(text[i-1])) && i+1 < cursor && (text[i+1] == '"' || text[i+1] == '\'') {
			q := text[i+1]
			j := i + 2
			closed := false
			for j < cursor {
				if text[j] == q {
					closed = true
					j++
					break
				}
				j++
			}
			if !closed {
				return i, q
			}
			i = j
			continue
		}
		i++
	}
	return -1, 0
}

func (c *Composer) pushUndo() {
	c.undo = append(c.undo, editorSnapshot{text: string(c.text), cursor: c.cursor})
	if len(c.undo) > composerUndoLimit {
		c.undo = c.undo[len(c.undo)-composerUndoLimit:]
	}
	c.redo = nil
}

func (c *Composer) runeIndexFromUTF16(u int) int {
	if u <= 0 {
		return 0
	}
	units := 0
	for i, r := range c.text {
		w := 1
		if r > 0xFFFF {
			w = 2
		}
		if units+w > u {
			return i
		}
		units += w
	}
	return len(c.text)
}

func normalizeNewlines(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
}

func filterIncomingText(s string) string {
	s = normalizeNewlines(s)
	if s == "" {
		return ""
	}
	var out strings.Builder
	out.Grow(len(s))
	for _, r := range s {
		if (r < 0x20 && r != '\n' && r != '\t') || r == 0x7f {
			continue
		}
		out.WriteRune(r)
	}
	return out.String()
}
