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
		preview := fmt.Sprintf("### `/%s`\n\n- **Source**: `agy acp`\n\n%s", c.Name, firstNonEmptyStr(c.Description, "_No description_"))
		choices = append(choices, PickerChoice{
			ID:      c.Name,
			Label:   "/" + c.Name,
			Detail:  truncateSingleLine(c.Description, 72),
			Badges:  []string{"acp"},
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
// `plugin`, `agents`, `changelog`) and appends a clean markdown card to the view.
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

	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = cwd
	out, err := cmd.CombinedOutput()
	cleaned := strings.TrimSpace(stripANSICodes(string(out)))

	var md string
	switch {
	case err != nil && cleaned != "":
		md = fmt.Sprintf("```text\n%s\n```\n\n_Command exited with: `%v`_", limitLines(cleaned, 120), err)
	case err != nil:
		md = fmt.Sprintf("_Failed to run `agy %s`: `%v`_", strings.Join(args, " "), err)
	case cleaned == "":
		md = "_No entries configured._"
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

// ShowWorkspaceDiff runs `git diff` in the active workspace and renders changes.
func (a *App) ShowWorkspaceDiff() {
	a.mu.Lock()
	cwd := a.cwd
	a.mu.Unlock()

	ctx, cancel := context.WithTimeout(a.ctx, 5*time.Second)
	defer cancel()

	diffOut, err := exec.CommandContext(ctx, "git", "-C", cwd, "diff", "HEAD").Output()
	if err != nil {
		diffOut, _ = exec.CommandContext(ctx, "git", "-C", cwd, "diff").Output()
	}
	statusOut, _ := exec.CommandContext(ctx, "git", "-C", cwd, "status", "--short").Output()

	patch := strings.TrimSpace(string(diffOut))
	shortStat := strings.TrimSpace(string(statusOut))
	if patch == "" && shortStat == "" {
		a.pushToast("info", "Working tree is clean (no uncommitted git changes)")
		return
	}

	var b strings.Builder
	if shortStat != "" {
		b.WriteString("**Modified / Untracked Files**\n```text\n")
		b.WriteString(limitLines(shortStat, 40))
		b.WriteString("\n```\n\n")
	}
	if patch != "" {
		b.WriteString("```diff\n")
		b.WriteString(limitLines(patch, 160))
		b.WriteString("\n```")
	}

	a.mu.Lock()
	a.appendLocalNoticeLocked("Workspace Git Diff", b.String())
	a.mu.Unlock()
	a.requestRedraw()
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
		cmd = exec.Command("clip.exe")
	case "darwin":
		cmd = exec.Command("pbcopy")
	default:
		if _, err := exec.LookPath("wl-copy"); err == nil {
			cmd = exec.Command("wl-copy")
		} else {
			cmd = exec.Command("xclip", "-selection", "clipboard")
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
