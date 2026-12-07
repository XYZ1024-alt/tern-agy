package ui

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/XYZ1024-alt/tern-agy/internal/acp"
	"github.com/XYZ1024-alt/tern-agy/internal/pathutil"
	"github.com/stencil-hq/tern-sdk/go/tern/ui"
)

// handleLocalSlashLocked intercepts genuine client-side `agy` TUI slash commands
// (session pickers, quota `/usage`, inline `/context`, `/diff`, `/mcp`, `/plugin`,
// `/agents`, `/skills`, `/fork`, `/continue`, `/rename`, `/add-dir`, clipboard, and
// lifecycle controls) while letting every agent workflow and `SKILL.md` prompt
// (`/plan`, `/compact`, `/swarm`, `/teamwork`, `/grill-me`, `/boost`, `/goal`,
// `/learn`, `/browser`, `/schedule`, custom skills, etc.) return false so
// `SubmitPrompt` passes it 100% unmodified to `agy acp`.
func (a *App) handleLocalSlashLocked(text string) bool {
	fields := strings.Fields(text)
	if len(fields) == 0 || !strings.HasPrefix(fields[0], "/") {
		return false
	}
	cmd := strings.ToLower(strings.TrimPrefix(fields[0], "/"))
	arg := strings.TrimSpace(strings.TrimPrefix(text, fields[0]))

	switch cmd {
	case "model", "models":
		if arg != "" {
			go a.SetOptionByUser("model", arg)
		} else {
			go a.OpenConfigPicker("model", "Select Model", ui.IconSparkle, "Search models…")
		}
		return true

	case "effort", "thinking":
		if len(a.configOpts) > 0 {
			if _, ok := acp.FindConfig(a.configOpts, "thought_level"); !ok {
				a.enqueueToastLocked(ui.ToneInfo, firstNonEmptyStr(a.modelLabel, "Current model")+" does not use configurable thinking levels")
				return true
			}
		}
		if arg != "" {
			go a.SetOptionByUser("thought_level", arg)
		} else {
			go a.OpenConfigPicker("thought_level", "Thinking Level", ui.IconSparkle, "Search thinking levels…")
		}
		return true

	case "mode", "permissions":
		if arg != "" {
			go a.SetOptionByUser("mode", arg)
		} else {
			go a.OpenConfigPicker("mode", "Agent Mode", ui.IconSliders, "Search agent modes…")
		}
		return true

	case "resume", "conversations", "load":
		if arg != "" {
			go func() {
				if err := a.ensureConnectedAndLoad(a.ctx, arg); err != nil {
					a.pushToast("error", "Resume failed: "+err.Error())
				}
			}()
		} else {
			go a.OpenResumePicker()
		}
		return true

	case "continue":
		go a.ContinueLatestConversation()
		return true

	case "fork":
		go a.ForkCurrentConversation()
		return true

	case "rename", "title":
		go a.RenameConversation(arg)
		return true

	case "add-dir":
		go a.AddWorkspaceDirectory(arg)
		return true

	case "usage", "quota", "credits":
		a.StartAccountUsageLocked("")
		return true

	case "context":
		go a.ShowContextCard()
		return true

	case "skills":
		if strings.EqualFold(arg, "reload") {
			go a.ReloadLocalSkills()
		} else {
			go a.OpenSkillsPicker()
		}
		return true

	case "mcp":
		a.StartMCPCardLocked(arg)
		return true

	case "plugin", "plugins":
		a.StartPluginCardLocked(arg)
		return true

	case "agents", "agent":
		a.StartAgentsCardLocked(arg)
		return true

	case "swarm":
		switch strings.ToLower(arg) {
		case "board", "pane":
			a.openSwarmWorkspaceLocked(SwarmTabBoard)
			return true
		case "overview":
			a.openSwarmWorkspaceLocked(SwarmTabOverview)
			return true
		case "agents", "workers", "roster":
			a.openSwarmWorkspaceLocked(SwarmTabAgents)
			return true
		}
		return false

	case "diff":
		a.StartWorkspaceDiffLocked("")
		return true

	case "new", "clear":
		go a.ResetToNewSession()
		return true

	case "copy":
		go a.CopyAssistantResponse(arg)
		return true

	case "paste":
		go a.HandleClipboardPaste(true)
		return true

	case "exit", "quit":
		a.requestExitLocked()
		return true
	}

	return false
}

// ContinueLatestConversation loads the most recently updated saved conversation
// for the active workspace directory.
func (a *App) ContinueLatestConversation() {
	if err := a.continueLatestSession(a.ctx); err != nil {
		a.pushToast("warning", err.Error())
		return
	}
	a.pushToast("success", "Resumed latest conversation")
}

// ForkCurrentConversation branches the active ACP session into a new session ID
// while preserving the current transcript on screen.
func (a *App) ForkCurrentConversation() {
	cl, sid, err := a.ensureSession(a.ctx)
	if err != nil {
		a.pushToast("error", "Fork failed: "+err.Error())
		return
	}

	a.mu.Lock()
	cwd := a.cwd
	a.mu.Unlock()

	st, err := cl.ForkSession(a.ctx, sid, cwd)
	if err != nil {
		a.pushToast("error", "Fork failed: "+err.Error())
		return
	}

	a.mu.Lock()
	a.applySessionStateLocked(st)
	newID := a.sessionID
	a.mu.Unlock()
	a.requestRedraw()
	a.pushToast("success", "Forked conversation to "+firstNonEmptyStr(newID, "new session"))
}

// RenameConversation updates the local display title and terminal tab title for
// the active conversation.
func (a *App) RenameConversation(rawTitle string) {
	title := strings.TrimSpace(firstLineOnly(rawTitle))
	if title == "" {
		a.pushToast("warning", "Usage: /rename <title>")
		return
	}
	a.mu.Lock()
	a.sessionName = title
	tty := a.tty
	a.mu.Unlock()

	if tty != nil {
		tty.SetTitle("Antigravity · " + title)
	}
	a.requestRedraw()
	a.pushToast("success", "Renamed conversation to "+title)
}

// AddWorkspaceDirectory grants the active ACP session file-system access to an
// additional root directory (`cl.AllowRoot`).
func (a *App) AddWorkspaceDirectory(rawPath string) {
	trimmed := strings.Trim(strings.TrimSpace(rawPath), `"'`)
	if trimmed == "" {
		a.pushToast("warning", "Usage: /add-dir <directory>")
		return
	}

	a.mu.Lock()
	cwd := a.cwd
	homeDir := a.opts.HomeDir
	a.mu.Unlock()

	if strings.HasPrefix(trimmed, "~") {
		home := homeDir
		if home == "" {
			home, _ = os.UserHomeDir()
		}
		if home != "" {
			if trimmed == "~" {
				trimmed = home
			} else if strings.HasPrefix(trimmed, "~/") || strings.HasPrefix(trimmed, `~\`) {
				trimmed = filepath.Join(home, trimmed[2:])
			}
		}
	}
	if !filepath.IsAbs(trimmed) {
		trimmed = filepath.Join(cwd, trimmed)
	}
	absDir, err := filepath.Abs(trimmed)
	if err != nil {
		a.pushToast("error", "Invalid directory path: "+err.Error())
		return
	}
	info, err := os.Stat(absDir)
	if err != nil || !info.IsDir() {
		a.pushToast("error", "Directory not found: "+pathutil.DisplayPath(absDir, cwd))
		return
	}

	a.mu.Lock()
	already := slices.ContainsFunc(a.opts.AddDirs, func(existing string) bool {
		return pathutil.SameDir(existing, absDir)
	}) || pathutil.SameDir(a.cwd, absDir)
	if !already {
		a.opts.AddDirs = append(a.opts.AddDirs, absDir)
	}
	cl := a.client
	a.mu.Unlock()

	if cl != nil {
		cl.AllowRoot(absDir)
	}
	disp := pathutil.DisplayPath(absDir, cwd)
	if already {
		a.pushToast("info", "Workspace already includes "+disp)
		return
	}
	a.pushToast("success", "Added workspace directory "+disp)
}

// CopyAssistantResponse copies the nth most recent assistant response (1-based, default 1)
// to the system clipboard.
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
	if err := writeSystemClipboard(responses[nth-1]); err != nil {
		a.pushToast("error", "Clipboard copy failed: "+err.Error())
		return
	}
	a.pushToast("success", "Copied assistant response to clipboard")
}

func (a *App) insertTextIntoComposer(token string) {
	a.mu.Lock()
	a.composer.Set(token)
	a.completion.Close()
	a.forceFocus = true
	a.mu.Unlock()
	a.requestRedraw()
	a.focusComposer()
}
