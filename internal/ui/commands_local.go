package ui

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/XYZ1024-alt/tern-agy/internal/pathutil"
	"github.com/stencil-hq/tern-sdk/go/tern"
	"github.com/stencil-hq/tern-sdk/go/tern/ui"
)

// OpenSkillsPicker opens an interactive searchable `ui.Picker` displaying all
// loaded workspace, global, plugin, and built-in Agent Skills. Selecting a skill
// inserts `/<skill-name> ` directly into the composer.
func (a *App) OpenSkillsPicker() {
	skills := DiscoverLocalSkills(a.cwd, "")

	a.mu.Lock()
	a.localSkills = skills
	seen := make(map[string]bool, len(skills))
	var choices []PickerChoice

	for _, sk := range skills {
		key := strings.ToLower(sk.Name)
		seen[key] = true
		cmdToken := "/" + sk.Name + " "
		preview := fmt.Sprintf("### `/%s`\n\n- **Source**: `%s`\n- **File**: `%s`\n\n%s",
			sk.Name, sk.Source, filepath.ToSlash(sk.Path), firstNonEmptyStr(sk.Description, "_No description_"))
		choices = append(choices, PickerChoice{
			ID:      sk.Name,
			Label:   "/" + sk.Name,
			Detail:  truncateSingleLine(sk.Description, 72),
			Badges:  []string{sk.Source},
			Preview: preview,
			OnPick: func() {
				a.insertSkillIntoComposer(cmdToken)
			},
		})
	}

	// Include any extra ACP-reported skills not on local disk.
	builtinSet := make(map[string]bool, len(BuiltinCommands))
	for _, b := range BuiltinCommands {
		builtinSet[strings.ToLower(b.Name)] = true
	}
	for _, c := range a.commands {
		key := strings.ToLower(c.Name)
		if key == "" || seen[key] || builtinSet[key] {
			continue
		}
		seen[key] = true
		cmdToken := "/" + c.Name + " "
		preview := fmt.Sprintf("### `/%s`\n\n%s", c.Name, firstNonEmptyStr(c.Description, "_No description_"))
		choices = append(choices, PickerChoice{
			ID:      c.Name,
			Label:   "/" + c.Name,
			Detail:  truncateSingleLine(c.Description, 72),
			Badges:  []string{"session"},
			Preview: preview,
			OnPick: func() {
				a.insertSkillIntoComposer(cmdToken)
			},
		})
	}

	menu := &PickerMenu{
		Title:       "Agent Skills",
		Subtitle:    fmt.Sprintf("%d loaded · Enter to insert into prompt", len(choices)),
		Icon:        "sparkle",
		Placeholder: "Search skills…",
		Noun:        "skills",
		Items:       choices,
	}
	a.picker = menu
	a.mu.Unlock()
	a.requestRedraw()
}

func (a *App) insertSkillIntoComposer(token string) {
	a.mu.Lock()
	a.composer.Set(token)
	a.completion.Close()
	a.mu.Unlock()
	a.requestRedraw()
	if a.surface != nil {
		_ = a.surface.Focus("dock.wrap.composer.body.input")
	}
}

// ReloadLocalSkills rescans workspace, global, plugin, and built-in `SKILL.md` files.
func (a *App) ReloadLocalSkills() {
	skills := DiscoverLocalSkills(a.cwd, "")
	a.mu.Lock()
	a.localSkills = skills
	a.mu.Unlock()
	a.pushToast("success", fmt.Sprintf("Reloaded %d Agent Skills", len(skills)))
}

// RunAgyCLICard executes a non-interactive `agy` management subcommand (`mcp`,
// `plugin`, `agents`, `changelog`) and appends a structured table or markdown card.
func (a *App) RunAgyCLICard(title string, args ...string) {
	a.mu.Lock()
	bin := a.opts.AgyBinary
	cwd := a.cwd
	a.mu.Unlock()

	if bin == "" {
		found, err := pathutil.FindAgy()
		if err != nil {
			a.pushToast("error", "Cannot locate agy executable: "+err.Error())
			return
		}
		bin = found
	}

	a.pushToast("info", "Running agy "+strings.Join(args, " ")+"…")
	ctx, cancel := context.WithTimeout(a.ctx, 20*time.Second)
	defer cancel()

	cmd := pathutil.BackgroundCommandContext(ctx, bin, args...)
	cmd.Dir = cwd
	out, err := cmd.CombinedOutput()
	cleaned := strings.TrimSpace(stripANSICodes(string(out)))

	subcmd := ""
	if len(args) > 0 {
		subcmd = strings.ToLower(strings.TrimSpace(args[0]))
	}
	if err == nil && cleaned != "" && (subcmd == "mcp" || subcmd == "plugin" || subcmd == "plugins" || subcmd == "agents") {
		if tbl, rowCount, ok := buildCLITableElement(cleaned); ok {
			meta := fmt.Sprintf("%d entries", rowCount)
			if rowCount == 1 {
				meta = "1 entry"
			}
			a.mu.Lock()
			a.appendStructuredNoticeLocked(title, meta, ui.ToneInfo, tbl)
			a.mu.Unlock()
			a.requestRedraw()
			return
		}
	}

	var md string
	switch {
	case err != nil && cleaned != "":
		md = fmt.Sprintf("```text\n%s\n```\n\n_Exited with `%v`_", limitLines(cleaned, 120), err)
	case err != nil:
		md = fmt.Sprintf("_Failed to run `agy %s`: `%v`_", strings.Join(args, " "), err)
	case cleaned == "":
		md = "_No entries configured._"
	case !strings.Contains(cleaned, "\n") && len(cleaned) < 120:
		md = "_" + cleaned + "_"
	default:
		md = fmt.Sprintf("```text\n%s\n```", limitLines(cleaned, 120))
	}

	a.mu.Lock()
	a.appendLocalNoticeLocked(title, md)
	a.mu.Unlock()
	a.requestRedraw()
}

// ShowContextSummary opens the interactive Context Window inspector modal (`/context`).
func (a *App) ShowContextSummary() {
	a.OpenContextModal()
}

// ShowWorkspaceDiff runs `git diff` in the active workspace and renders per-file `ui.Diff` cards.
func (a *App) ShowWorkspaceDiff() {
	a.mu.Lock()
	cwd := a.cwd
	a.mu.Unlock()

	ctx, cancel := context.WithTimeout(a.ctx, 5*time.Second)
	defer cancel()

	diffOut, err := pathutil.BackgroundCommandContext(ctx, "git", "-C", cwd, "diff", "HEAD").Output()
	if err != nil {
		diffOut, _ = pathutil.BackgroundCommandContext(ctx, "git", "-C", cwd, "diff").Output()
	}
	statusOut, _ := pathutil.BackgroundCommandContext(ctx, "git", "-C", cwd, "status", "--short").Output()

	patch := strings.TrimSpace(string(diffOut))
	shortStat := strings.TrimSpace(string(statusOut))
	if patch == "" && shortStat == "" {
		a.pushToast("info", "Working tree is clean")
		return
	}

	fileDiffs := splitGitDiffByFile(patch)
	untracked := extractUntrackedStatusPaths(shortStat)

	var children []tern.Element
	totalAdded, totalRemoved := 0, 0
	for i, fd := range fileDiffs {
		totalAdded += fd.Added
		totalRemoved += fd.Removed
		children = append(children, ui.Card{
			Common:      ui.Common{Key: fmt.Sprintf("f%d", i)},
			Inset:       true,
			Collapsible: true,
			Collapsed:   i >= 5,
			Head:        ui.Spans(ui.Span{T: fd.Path, S: "path strong"}),
			Meta: ui.Spans(
				ui.Span{T: fmt.Sprintf("+%d", fd.Added), S: "ins mono"},
				ui.Span{T: " "},
				ui.Span{T: fmt.Sprintf("−%d", fd.Removed), S: "del mono"},
			),
			Children: ui.Nodes(
				ui.Diff{
					Common: ui.Common{Key: "diff"},
					Path:   fd.Path,
					Text:   fd.Patch,
					Mode:   ui.DiffAuto,
				},
			),
		})
	}

	if len(untracked) > 0 {
		var spans []ui.Span
		spans = append(spans, ui.Span{T: "Untracked: ", S: "muted"})
		for i, p := range untracked {
			if i > 0 {
				spans = append(spans, ui.Span{T: "  "})
			}
			spans = append(spans, ui.Span{T: p, S: "path"})
		}
		children = append(children, ui.Text{
			Common: ui.Common{Key: "untracked"},
			Spans:  spans,
			Wrap:   ui.WrapWord,
		})
	}

	if len(children) == 0 && shortStat != "" {
		children = append(children, ui.Code{
			Common: ui.Common{Key: "status"},
			Lang:   "text",
			Text:   limitLines(shortStat, 40),
		})
	}

	var metaParts []string
	if len(fileDiffs) > 0 {
		noun := "files"
		if len(fileDiffs) == 1 {
			noun = "file"
		}
		metaParts = append(metaParts, fmt.Sprintf("%d %s", len(fileDiffs), noun))
		metaParts = append(metaParts, fmt.Sprintf("+%d −%d", totalAdded, totalRemoved))
	}
	if len(untracked) > 0 {
		metaParts = append(metaParts, fmt.Sprintf("%d untracked", len(untracked)))
	}

	a.mu.Lock()
	a.appendStructuredNoticeLocked("Workspace Changes", strings.Join(metaParts, " · "), ui.ToneInfo, children...)
	a.mu.Unlock()
	a.requestRedraw()
}

type gitFileDiff struct {
	Path    string
	Patch   string
	Added   int
	Removed int
}

func splitGitDiffByFile(patch string) []gitFileDiff {
	trimmed := strings.TrimSpace(patch)
	if trimmed == "" {
		return nil
	}
	var chunks []string
	const marker = "\ndiff --git "
	rest := trimmed
	for {
		idx := strings.Index(rest, marker)
		if idx < 0 {
			chunks = append(chunks, rest)
			break
		}
		chunks = append(chunks, rest[:idx])
		rest = rest[idx+1:]
	}

	out := make([]gitFileDiff, 0, len(chunks))
	for _, ch := range chunks {
		ch = strings.TrimSpace(ch)
		if ch == "" {
			continue
		}
		var filePath string
		added, removed := 0, 0
		for _, line := range strings.Split(ch, "\n") {
			switch {
			case strings.HasPrefix(line, "diff --git ") && filePath == "":
				fields := strings.Fields(line)
				if len(fields) >= 4 {
					filePath = strings.TrimPrefix(fields[len(fields)-1], "b/")
				}
			case strings.HasPrefix(line, "+++ b/"):
				filePath = strings.TrimPrefix(line, "+++ b/")
			case strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++"):
				added++
			case strings.HasPrefix(line, "-") && !strings.HasPrefix(line, "---"):
				removed++
			}
		}
		if filePath == "" {
			filePath = "changes.diff"
		}
		out = append(out, gitFileDiff{
			Path:    filePath,
			Patch:   ch,
			Added:   added,
			Removed: removed,
		})
	}
	return out
}

func extractUntrackedStatusPaths(shortStat string) []string {
	var out []string
	for _, line := range strings.Split(shortStat, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "?? ") {
			p := strings.TrimSpace(strings.TrimPrefix(line, "?? "))
			if p != "" {
				out = append(out, p)
			}
		}
	}
	return out
}

func buildCLITableElement(cleaned string) (tern.Element, int, bool) {
	var rawRows [][]string
	for _, rawLine := range strings.Split(cleaned, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || isTableDividerLine(line) {
			continue
		}
		cols := splitCLIColumns(line)
		if len(cols) < 2 {
			continue
		}
		rawRows = append(rawRows, cols)
	}
	if len(rawRows) == 0 {
		return nil, 0, false
	}

	headers := []string{"Name", "Status", "Details"}
	dataRows := rawRows
	if looksLikeCLIHeaderRow(rawRows[0]) {
		if len(rawRows) < 2 {
			return nil, 0, false
		}
		headers = rawRows[0]
		dataRows = rawRows[1:]
	} else {
		maxCols := 0
		for _, r := range dataRows {
			maxCols = max(maxCols, len(r))
		}
		if maxCols == 2 {
			headers = []string{"Name", "Details"}
		}
	}

	numCols := min(4, len(headers))
	cols := make([]ui.Column, numCols)
	for i := range numCols {
		cid := fmt.Sprintf("c%d", i)
		head := headers[i]
		cols[i] = ui.Column{
			ID:   cid,
			Head: ui.T(head),
			Mono: i == 0,
		}
		if i == numCols-1 {
			cols[i].Grow = 1
		}
	}

	trows := make([]ui.TableRow, 0, len(dataRows))
	for ri, r := range dataRows {
		cells := make(map[string]ui.Cell, numCols)
		for ci := range numCols {
			cid := fmt.Sprintf("c%d", ci)
			val := ""
			if ci < len(r) {
				if ci == numCols-1 && len(r) > numCols {
					val = strings.Join(r[ci:], " · ")
				} else {
					val = r[ci]
				}
			}
			if tone, isBadge := cliStatusBadgeTone(val); isBadge && ci > 0 {
				cells[cid] = ui.BadgeCell{Text: val, Tone: tone}
			} else {
				cells[cid] = ui.T(val)
			}
		}
		trows = append(trows, ui.TableRow{
			ID:    fmt.Sprintf("r%d", ri),
			Cells: cells,
		})
	}

	return ui.Table{
		Common: ui.Common{Key: "tbl"},
		Cols:   cols,
		Rows:   trows,
	}, len(trows), true
}

func isTableDividerLine(line string) bool {
	for _, r := range line {
		switch r {
		case '-', '─', '═', '=', '+', '┼', '┴', '┬', '|', '│', ' ':
		default:
			return false
		}
	}
	return true
}

func splitCLIColumns(line string) []string {
	trimmed := strings.TrimLeft(line, "•-*› ")
	if strings.Contains(trimmed, "│") {
		parts := strings.Split(trimmed, "│")
		var cols []string
		for _, p := range parts {
			if c := strings.TrimSpace(p); c != "" {
				cols = append(cols, c)
			}
		}
		if len(cols) >= 2 {
			return cols
		}
	}
	// Split on runs of >= 2 spaces or tabs.
	var cols []string
	var cur strings.Builder
	spaces := 0
	for _, r := range trimmed {
		if r == '\t' {
			if cur.Len() > 0 {
				cols = append(cols, strings.TrimSpace(cur.String()))
				cur.Reset()
			}
			spaces = 0
			continue
		}
		if r == ' ' {
			spaces++
			if spaces >= 2 {
				if cur.Len() > 0 {
					cols = append(cols, strings.TrimSpace(cur.String()))
					cur.Reset()
				}
				continue
			}
			cur.WriteRune(r)
			continue
		}
		spaces = 0
		cur.WriteRune(r)
	}
	if cur.Len() > 0 {
		cols = append(cols, strings.TrimSpace(cur.String()))
	}
	if len(cols) >= 2 {
		return cols
	}
	for _, sep := range []string{" — ", " - ", ": "} {
		if left, right, ok := strings.Cut(trimmed, sep); ok {
			l, r := strings.TrimSpace(left), strings.TrimSpace(right)
			if l != "" && r != "" && !strings.Contains(l, " ") {
				return []string{l, r}
			}
		}
	}
	return nil
}

func looksLikeCLIHeaderRow(cols []string) bool {
	if len(cols) == 0 {
		return false
	}
	switch strings.ToLower(cols[0]) {
	case "name", "server", "plugin", "id", "agent", "skill", "package":
		return true
	}
	return false
}

func cliStatusBadgeTone(val string) (ui.Tone, bool) {
	switch strings.ToLower(strings.TrimSpace(val)) {
	case "connected", "online", "ready", "enabled", "active", "installed", "running", "ok":
		return ui.ToneSuccess, true
	case "disabled", "inactive", "stopped", "paused":
		return ui.ToneMuted, true
	case "pending", "starting", "connecting":
		return ui.ToneWarning, true
	case "error", "failed", "disconnected", "offline":
		return ui.ToneError, true
	default:
		return "", false
	}
}

// CopyAssistantResponse copies the nth most recent assistant response (1-based, default 1) to the system clipboard.
func (a *App) CopyAssistantResponse(arg string) {
	nth := 1
	if trimmed := strings.TrimSpace(arg); trimmed != "" {
		if v, err := strconv.Atoi(trimmed); err == nil && v > 0 {
			nth = v
		}
	}

	a.mu.Lock()
	var responses []string
	for i := len(a.turns) - 1; i >= 0; i-- {
		var parts []string
		for _, it := range a.turns[i].Items {
			if it.Kind == ItemMessage && strings.TrimSpace(it.Text) != "" {
				parts = append(parts, strings.TrimSpace(it.Text))
			}
		}
		if len(parts) > 0 {
			responses = append(responses, strings.Join(parts, "\n\n"))
		}
	}
	a.mu.Unlock()

	if len(responses) == 0 {
		a.pushToast("warning", "No assistant response available to copy yet")
		return
	}
	if nth > len(responses) {
		nth = len(responses)
	}
	target := responses[nth-1]
	if err := writeSystemClipboard(target); err != nil {
		a.pushToast("error", "Clipboard copy failed: "+err.Error())
		return
	}
	a.pushToast("success", "Copied assistant response to clipboard")
}

// AddWorkspaceDirectory validates and adds a directory to the active workspace (`/add-dir <path>`).
func (a *App) AddWorkspaceDirectory(rawPath string) {
	p := strings.TrimSpace(rawPath)
	if p == "" {
		a.pushToast("warning", "Usage: /add-dir <path>")
		return
	}
	if strings.HasPrefix(p, "~") {
		if home, err := os.UserHomeDir(); err == nil {
			p = filepath.Join(home, strings.TrimPrefix(strings.TrimPrefix(p, "~"), string(filepath.Separator)))
		}
	}
	if !filepath.IsAbs(p) {
		a.mu.Lock()
		base := a.cwd
		a.mu.Unlock()
		p = filepath.Join(base, p)
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		a.pushToast("error", "Invalid path: "+err.Error())
		return
	}
	st, err := os.Stat(abs)
	if err != nil || !st.IsDir() {
		a.pushToast("error", "Directory does not exist: "+abs)
		return
	}

	a.mu.Lock()
	if !slices.ContainsFunc(a.opts.AddDirs, func(existing string) bool { return pathutil.SameDir(existing, abs) }) {
		a.opts.AddDirs = append(a.opts.AddDirs, abs)
	}
	cl := a.client
	a.mu.Unlock()

	if cl != nil {
		cl.AllowRoot(abs)
	}
	a.pushToast("success", "Added directory: "+pathutil.DisplayPath(abs, ""))
}

// RenameConversation sets the current session title (`/rename <name>`).
func (a *App) RenameConversation(name string) {
	title := strings.TrimSpace(name)
	if title == "" {
		a.pushToast("warning", "Usage: /rename <name>")
		return
	}
	a.mu.Lock()
	a.sessionName = title
	tty := a.tty
	a.mu.Unlock()

	if tty != nil {
		tty.SetTitle("Antigravity · " + title)
	}
	a.pushToast("success", "Renamed conversation to "+title)
}

// ForkCurrentConversation clones the active ACP session into a parallel branch (`/fork`).
func (a *App) ForkCurrentConversation() {
	a.mu.Lock()
	cl := a.client
	sid := a.sessionID
	cwd := a.cwd
	wantMode := a.modeValue
	if cl != nil && sid != "" {
		a.creatingSession = true
	}
	a.mu.Unlock()

	if cl == nil || sid == "" {
		a.pushToast("info", "Start a conversation first before forking")
		return
	}
	st, err := cl.ForkSession(a.ctx, sid, cwd)
	if err != nil {
		a.mu.Lock()
		a.creatingSession = false
		a.mu.Unlock()
		a.pushToast("error", "Fork failed: "+err.Error())
		return
	}
	a.syncSessionModeOnState(a.ctx, cl, st, wantMode)
	cl.FlushNotifications(a.ctx)
	a.mu.Lock()
	a.creatingSession = false
	a.applySessionStateLocked(st)
	newID := a.sessionID
	a.mu.Unlock()
	a.pushToast("success", "Forked into parallel session "+newID)
}

func writeSystemClipboard(text string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = pathutil.BackgroundCommand("clip.exe")
	case "darwin":
		cmd = pathutil.BackgroundCommand("pbcopy")
	default:
		if _, err := exec.LookPath("wl-copy"); err == nil {
			cmd = pathutil.BackgroundCommand("wl-copy")
		} else {
			cmd = pathutil.BackgroundCommand("xclip", "-selection", "clipboard")
		}
	}
	cmd.Stdin = strings.NewReader(text)
	return cmd.Run()
}

func stripANSICodes(s string) string {
	var b bytes.Buffer
	inEsc := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if ch == 0x1b {
			inEsc = true
			continue
		}
		if inEsc {
			if (ch >= 'A' && ch <= 'Z') || (ch >= 'a' && ch <= 'z') {
				inEsc = false
			}
			continue
		}
		b.WriteByte(ch)
	}
	return b.String()
}

func limitLines(s string, maxLines int) string {
	lines := strings.Split(s, "\n")
	if len(lines) <= maxLines {
		return s
	}
	return strings.Join(lines[:maxLines], "\n") + fmt.Sprintf("\n… (%d more lines)", len(lines)-maxLines)
}
