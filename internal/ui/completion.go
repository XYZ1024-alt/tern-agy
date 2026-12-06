package ui

import (
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	maxIndexedFiles        = 4000
	maxFileCompletionItems = 24
	fileIndexTTL           = 10 * time.Second
	maxSkillFrontmatterLen = 8192
)

var ignoredDirs = map[string]bool{
	".git":         true,
	"node_modules": true,
	"vendor":       true,
	"dist":         true,
	"build":        true,
	"target":       true,
	".next":        true,
	".venv":        true,
	"__pycache__":  true,
}

// CompletionItem represents one candidate in the `/` or `@` popup list.
type CompletionItem struct {
	Label       string // shown in list, e.g. "/goal" or "internal/acp/client.go"
	Detail      string // description
	Hint        string // right-aligned argument signature or source badge
	Replacement string // inserted token, e.g. "/goal " or "@internal/acp/client.go "
}

// CompletionState tracks the active caret completion popup.
type CompletionState struct {
	Kind  string // "" (closed), "command", or "file"
	Query string
	Items []CompletionItem
	Sel   int
}

func (cs *CompletionState) Open() bool {
	return cs.Kind != "" && len(cs.Items) > 0
}

func (cs *CompletionState) Close() {
	cs.Kind = ""
	cs.Query = ""
	cs.Items = nil
	cs.Sel = 0
}

// BuiltinCommandSpec defines a slash command or skill offered in `/` typeahead.
type BuiltinCommandSpec struct {
	Name        string
	Description string
	Hint        string
	TakesArg    bool
}

// LocalSkillSpec describes an Agent Skill discovered on disk (`SKILL.md`).
type LocalSkillSpec struct {
	Name        string
	Description string
	Source      string // "workspace", "global", "plugin:<name>", "built-in"
	Path        string
}

// BuiltinCommands lists native `agy` CLI slash commands (both local TUI panels
// and built-in agent reasoning/workflow commands) so every `agy` command is
// immediately available in 0ms before `agy acp` spawns.
var BuiltinCommands = []BuiltinCommandSpec{
	// Core Antigravity Agent reasoning, planning & orchestration workflows (forwarded to `session/prompt`)
	{Name: "compact", Hint: "[message]", Description: "Summarize the conversation into a compaction checkpoint to free context", TakesArg: true},
	{Name: "plan", Hint: "[task]", Description: "Explore the codebase and draft a reviewable Implementation Plan", TakesArg: true},
	{Name: "goal", Hint: "<objective>", Description: "Run autonomously until the specified goal is completely finished", TakesArg: true},
	{Name: "boost", Hint: "<task>", Description: "Invoke the Boost multi-agent orchestrator for complex tasks", TakesArg: true},
	{Name: "swarm", Hint: "<task>", Description: "Run parallel agents collaborating through a shared message board", TakesArg: true},
	{Name: "swarm board", Hint: "Alt+S", Description: "Open the live 3-pane Swarm Board (Roster, Posts, and Overview)"},
	{Name: "grill-me", Hint: "[task]", Description: "Interview me one question at a time to align on a plan", TakesArg: true},
	{Name: "teamwork", Hint: "<task>", Description: "Launch collaborative multi-agent teams for large projects", TakesArg: true},
	{Name: "learn", Hint: "[instruction]", Description: "Reflect on recent corrections to capture reusable rules or skills", TakesArg: true},
	{Name: "browser", Hint: "<task>", Description: "Delegate web browsing and UI tasks to the browser subagent", TakesArg: true},
	{Name: "schedule", Hint: "<when> <task>", Description: "Set a one-shot timer or recurring cron schedule", TakesArg: true},
	{Name: "btw", Hint: "<query>", Description: "Ask a side question without derailing the main task", TakesArg: true},

	// Native `agy` configuration, conversation & inspection commands
	{Name: "config", Description: "Configure Agent Mode, Model, or Thinking Level"},
	{Name: "model", Hint: "[model]", Description: "Choose reasoning model for this session"},
	{Name: "effort", Hint: "[level]", Description: "Set reasoning effort level for the active model"},
	{Name: "mode", Hint: "[mode]", Description: "Switch execution mode (auto, accept-edits, plan, default)"},
	{Name: "permissions", Description: "Open Agent Mode and tool permission controls"},
	{Name: "artifact", Hint: "Ctrl+R", Description: "Open the Artifact Review panel (plans & teamwork drafts)"},
	{Name: "resume", Description: "Open the conversation picker to load previous threads"},
	{Name: "continue", Description: "Continue the most recent conversation in this directory"},
	{Name: "fork", Description: "Clone the current conversation thread into a parallel session"},
	{Name: "rename", Hint: "<name>", Description: "Rename the current conversation thread", TakesArg: true},
	{Name: "usage", Description: "Display account model quota usage"},
	{Name: "skills", Hint: "[reload]", Description: "Browse loaded local, global, plugin, and built-in Agent Skills"},
	{Name: "mcp", Hint: "[subcommand]", Description: "Inspect or manage configured MCP servers"},
	{Name: "plugin", Hint: "[command]", Description: "Browse or manage installed Antigravity plugins"},
	{Name: "agents", Description: "List available custom agents and active subagents"},
	{Name: "context", Description: "Show token context window usage for this conversation"},
	{Name: "diff", Description: "View uncommitted git diff in the current workspace"},
	{Name: "copy", Hint: "[n]", Description: "Copy the latest assistant response to the clipboard"},
	{Name: "paste", Hint: "Ctrl+V", Description: "Attach screenshot or image from the system clipboard"},
	{Name: "add-dir", Hint: "<path>", Description: "Add a directory path to the active workspace", TakesArg: true},
	{Name: "changelog", Description: "View recent Antigravity CLI release notes"},
	{Name: "new", Description: "Start a fresh conversation while keeping your active model"},
	{Name: "clear", Description: "Clear transcript and start a new conversation"},
	{Name: "help", Description: "Open the help panel showing shortcuts and slash commands"},
	{Name: "exit", Description: "Close the session and return to shell"},
}

// MatchCommandCompletions filters built-in `agy` commands, locally discovered
// `SKILL.md` skills, and dynamic ACP slash commands without truncating the list.
func MatchCommandCompletions(prefix string, dynamic []BuiltinCommandSpec) []CompletionItem {
	q := strings.ToLower(strings.TrimPrefix(prefix, "/"))
	byName := make(map[string]int, len(BuiltinCommands)+len(dynamic))
	var all []BuiltinCommandSpec

	for _, cmd := range BuiltinCommands {
		key := strings.ToLower(cmd.Name)
		byName[key] = len(all)
		all = append(all, cmd)
	}
	for _, cmd := range dynamic {
		if strings.TrimSpace(cmd.Name) == "" {
			continue
		}
		key := strings.ToLower(cmd.Name)
		if idx, exists := byName[key]; exists {
			// Enrich description from live ACP if ours was empty, while preserving Hint/TakesArg.
			if all[idx].Description == "" && cmd.Description != "" {
				all[idx].Description = cmd.Description
			}
			continue
		}
		byName[key] = len(all)
		all = append(all, cmd)
	}

	var exactPrefix, substring, descMatch []CompletionItem
	for _, cmd := range all {
		nameLower := strings.ToLower(cmd.Name)
		descLower := strings.ToLower(cmd.Description)
		rep := "/" + cmd.Name
		if cmd.TakesArg {
			rep += " "
		}
		item := CompletionItem{
			Label:       "/" + cmd.Name,
			Detail:      truncateSingleLine(cmd.Description, 78),
			Hint:        cmd.Hint,
			Replacement: rep,
		}
		switch {
		case q == "" || strings.HasPrefix(nameLower, q):
			exactPrefix = append(exactPrefix, item)
		case strings.Contains(nameLower, q):
			substring = append(substring, item)
		case strings.Contains(descLower, q):
			descMatch = append(descMatch, item)
		}
	}

	out := make([]CompletionItem, 0, len(exactPrefix)+len(substring))
	out = append(out, exactPrefix...)
	out = append(out, substring...)
	if len(out) == 0 {
		out = append(out, descMatch...)
	}
	return out
}

// DiscoverLocalSkills scans Antigravity's standard customization hierarchy
// (workspace `.agents/skills`, global `~/.agents/skills` & `~/.gemini/config/skills`,
// enabled plugins `~/.gemini/config/plugins/*/skills`, and user-facing built-in skills)
// so all custom `/skill` commands appear in `/` autocomplete in 0ms.
func DiscoverLocalSkills(cwd, homeDir string) []LocalSkillSpec {
	if strings.TrimSpace(homeDir) == "" {
		if h, err := os.UserHomeDir(); err == nil {
			homeDir = h
		}
	}

	seen := make(map[string]bool)
	var out []LocalSkillSpec
	addDirSkills := func(skillsRoot, source string, filterInternal bool) {
		entries, err := os.ReadDir(skillsRoot)
		if err != nil {
			return
		}
		for _, ent := range entries {
			if !ent.IsDir() && ent.Type()&fs.ModeSymlink == 0 {
				continue
			}
			skillMD := filepath.Join(skillsRoot, ent.Name(), "SKILL.md")
			name, desc, ok := parseSkillFrontmatterFile(skillMD, ent.Name())
			if !ok || name == "" {
				continue
			}
			// Skip internal worker-only skills (e.g. swarm_monitor, swarm_pane) just like `agy acp`.
			if filterInternal && strings.HasPrefix(strings.TrimSpace(desc), "ONLY for ") {
				continue
			}
			key := strings.ToLower(name)
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, LocalSkillSpec{
				Name:        name,
				Description: desc,
				Source:      source,
				Path:        skillMD,
			})
		}
	}

	// 1. Workspace hierarchy (walking from cwd up to repo/filesystem root).
	for _, dir := range ancestorDirsUpToRepoRoot(cwd) {
		for _, folder := range []string{".agents", ".agent", "_agents", "_agent"} {
			addDirSkills(filepath.Join(dir, folder, "skills"), "workspace", false)
		}
	}

	if homeDir != "" {
		// 2. Global user skills (`~/.agents/skills` and `~/.gemini/config/skills`).
		addDirSkills(filepath.Join(homeDir, ".agents", "skills"), "global", false)
		addDirSkills(filepath.Join(homeDir, ".gemini", "config", "skills"), "global", false)

		// 3. Installed & enabled Antigravity plugins (`~/.gemini/config/plugins/*/skills`).
		pluginsDir := filepath.Join(homeDir, ".gemini", "config", "plugins")
		if pEntries, err := os.ReadDir(pluginsDir); err == nil {
			for _, pe := range pEntries {
				if !pe.IsDir() && pe.Type()&fs.ModeSymlink == 0 {
					continue
				}
				pRoot := filepath.Join(pluginsDir, pe.Name())
				if !isPluginEnabled(pRoot) {
					continue
				}
				addDirSkills(filepath.Join(pRoot, "skills"), "plugin:"+pe.Name(), false)
			}
		}

		// 4. User-invocable built-in Antigravity skills (`~/.gemini/antigravity/builtin/skills`).
		addDirSkills(filepath.Join(homeDir, ".gemini", "antigravity", "builtin", "skills"), "built-in", true)
	}

	return out
}

func ancestorDirsUpToRepoRoot(cwd string) []string {
	if strings.TrimSpace(cwd) == "" {
		return nil
	}
	abs, err := filepath.Abs(cwd)
	if err != nil {
		return nil
	}
	var dirs []string
	cur := abs
	for range 24 {
		dirs = append(dirs, cur)
		if st, err := os.Stat(filepath.Join(cur, ".git")); err == nil && st != nil {
			break
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return dirs
}

func isPluginEnabled(pluginRoot string) bool {
	raw, err := os.ReadFile(filepath.Join(pluginRoot, "plugin.json"))
	if err != nil {
		return true
	}
	var doc struct {
		Enabled *bool `json:"enabled"`
	}
	if json.Unmarshal(raw, &doc) == nil && doc.Enabled != nil {
		return *doc.Enabled
	}
	return true
}

func parseSkillFrontmatterFile(path, fallbackName string) (name, description string, ok bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", "", false
	}
	defer f.Close()

	buf := make([]byte, maxSkillFrontmatterLen)
	n, err := f.Read(buf)
	if err != nil && err != io.EOF {
		return "", "", false
	}
	name, description = parseSkillFrontmatter(string(buf[:n]), fallbackName)
	return name, description, true
}

func parseSkillFrontmatter(content, fallbackName string) (name, description string) {
	name = strings.TrimSpace(fallbackName)
	trimmed := strings.TrimLeft(content, "\ufeff \t\r\n")
	if !strings.HasPrefix(trimmed, "---") {
		return name, firstParagraphSummary(trimmed)
	}

	lines := strings.Split(trimmed, "\n")
	if len(lines) < 3 {
		return name, ""
	}

	inBlockKey := ""
	var descParts []string
	endIdx := -1

	for i := 1; i < len(lines); i++ {
		rawLine := strings.TrimRight(lines[i], "\r")
		if strings.TrimSpace(rawLine) == "---" {
			endIdx = i
			break
		}
		if inBlockKey != "" {
			if strings.HasPrefix(rawLine, " ") || strings.HasPrefix(rawLine, "\t") {
				if part := strings.TrimSpace(rawLine); part != "" {
					descParts = append(descParts, part)
				}
				continue
			}
			inBlockKey = ""
		}

		colon := strings.IndexByte(rawLine, ':')
		if colon <= 0 {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(rawLine[:colon]))
		val := strings.TrimSpace(rawLine[colon+1:])

		switch key {
		case "name":
			if unq := unquoteYAMLString(val); unq != "" {
				name = unq
			}
		case "description":
			if val == ">" || val == ">-" || val == "|" || val == "|-" || val == "" {
				inBlockKey = "description"
			} else {
				descParts = append(descParts, unquoteYAMLString(val))
				inBlockKey = "description"
			}
		}
	}

	description = strings.Join(descParts, " ")
	if description == "" && endIdx > 0 && endIdx+1 < len(lines) {
		description = firstParagraphSummary(strings.Join(lines[endIdx+1:], "\n"))
	}
	return name, description
}

func unquoteYAMLString(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 {
		if (s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'') {
			return s[1 : len(s)-1]
		}
	}
	return s
}

func firstParagraphSummary(md string) string {
	var parts []string
	for _, line := range strings.Split(md, "\n") {
		t := strings.TrimSpace(line)
		if t == "" {
			if len(parts) > 0 {
				break
			}
			continue
		}
		if strings.HasPrefix(t, "#") {
			continue
		}
		parts = append(parts, t)
		if len(parts) >= 2 {
			break
		}
	}
	return strings.Join(parts, " ")
}

// WorkspaceFiles caches relative file paths in a workspace directory for fast `@` completion.
type WorkspaceFiles struct {
	mu      sync.Mutex
	root    string
	files   []string
	updated time.Time
	loading bool
}

// Match returns workspace files matching `@query`. If the cache is cold or stale,
// it refreshes asynchronously and triggers onReady once populated.
func (wf *WorkspaceFiles) Match(cwd, query string, onReady func()) []CompletionItem {
	wf.mu.Lock()
	needScan := (wf.root != cwd || time.Since(wf.updated) > fileIndexTTL) && !wf.loading
	if needScan {
		wf.loading = true
		go wf.scan(cwd, onReady)
	}
	snapshot := wf.files
	wf.mu.Unlock()

	q := strings.ToLower(strings.TrimPrefix(query, "@"))
	q = strings.ReplaceAll(q, "\\", "/")

	var prefixHits, baseHits, subHits []CompletionItem
	for _, rel := range snapshot {
		lower := strings.ToLower(rel)
		base := strings.ToLower(filepath.Base(rel))
		item := CompletionItem{
			Label:       rel,
			Replacement: "@" + rel + " ",
		}
		switch {
		case q == "":
			prefixHits = append(prefixHits, item)
		case strings.HasPrefix(lower, q):
			prefixHits = append(prefixHits, item)
		case strings.HasPrefix(base, q):
			baseHits = append(baseHits, item)
		case strings.Contains(lower, q):
			subHits = append(subHits, item)
		}
		if len(prefixHits) >= maxFileCompletionItems {
			break
		}
	}
	out := append(prefixHits, append(baseHits, subHits...)...)
	if len(out) > maxFileCompletionItems {
		out = out[:maxFileCompletionItems]
	}
	return out
}

func (wf *WorkspaceFiles) scan(cwd string, onReady func()) {
	var collected []string
	_ = filepath.WalkDir(cwd, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if path != cwd && (ignoredDirs[name] || strings.HasPrefix(name, ".git")) {
				return filepath.SkipDir
			}
			return nil
		}
		if len(collected) >= maxIndexedFiles {
			return fs.SkipAll
		}
		if rel, relErr := filepath.Rel(cwd, path); relErr == nil {
			collected = append(collected, filepath.ToSlash(rel))
		}
		return nil
	})
	sort.Strings(collected)

	wf.mu.Lock()
	wf.root = cwd
	wf.files = collected
	wf.updated = time.Now()
	wf.loading = false
	wf.mu.Unlock()

	if onReady != nil {
		onReady()
	}
}

// ResolveAtMentions inspects prompt text for `@relative/path` tokens that exist
// inside cwd and returns their absolute paths so small text files or images can
// be attached cleanly if needed.
func ResolveAtMentions(cwd, text string) []string {
	var out []string
	seen := make(map[string]bool)
	for _, word := range strings.Fields(text) {
		if !strings.HasPrefix(word, "@") || len(word) < 2 {
			continue
		}
		rel := strings.TrimRight(word[1:], ",.;:!?)'\"")
		if rel == "" {
			continue
		}
		cand := filepath.Join(cwd, filepath.FromSlash(rel))
		st, err := os.Stat(cand)
		if err == nil && !st.IsDir() && !seen[cand] {
			seen[cand] = true
			out = append(out, cand)
		}
	}
	return out
}

func truncateSingleLine(s string, limit int) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) <= limit {
		return s
	}
	return string(r[:limit-1]) + "…"
}
