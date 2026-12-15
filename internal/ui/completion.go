package ui

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/XYZ1024-alt/tern-agy/internal/pathutil"
	"github.com/stencil-hq/tern-sdk/go/tern"
	"github.com/stencil-hq/tern-sdk/go/tern/ui"
)

const (
	maxIndexedFiles        = 4000
	maxAddDirIndexedFiles  = 1500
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

// LocalUICommands lists the native client-side `agy` TUI slash commands handled
// locally by `tagy` (via root `ui.Picker`, `acp.Client` session controls, or
// lightweight inline transcript cards). Every other slash command and skill
// passes straight through to `agy acp` `session/prompt`.
var LocalUICommands = []BuiltinCommandSpec{
	{Name: "model", Hint: "[name]", Description: "Switch reasoning model for this session"},
	{Name: "effort", Hint: "[level]", Description: "Switch thinking effort level for the active model"},
	{Name: "mode", Hint: "[mode]", Description: "Switch execution mode (auto, accept-edits, plan, default)"},
	{Name: "usage", Description: "Show account quota usage and reset timers across model groups"},
	{Name: "context", Description: "Show inline session context window, model, and workspace card"},
	{Name: "resume", Hint: "[id]", Description: "Open the saved conversation picker"},
	{Name: "continue", Description: "Resume the most recent conversation in this workspace"},
	{Name: "fork", Description: "Branch the current conversation into a new session"},
	{Name: "rename", Hint: "<title>", Description: "Rename the current conversation title", TakesArg: true},
	{Name: "add-dir", Hint: "<path>", Description: "Allow the active session to access an additional directory", TakesArg: true},
	{Name: "diff", Hint: "[args]", Description: "Show workspace Git changes inline (--staged, --unstaged, or refs)"},
	{Name: "skills", Hint: "[reload]", Description: "Browse available SKILL.md skills or reload from disk"},
	{Name: "swarm board", Hint: "Alt+S", Description: "Open the live Swarm Workspace (Overview, Board, and Agents)"},
	{Name: "mcp", Hint: "[subcmd]", Description: "List or manage configured MCP servers via agy mcp"},
	{Name: "plugin", Hint: "[subcmd]", Description: "List or manage installed plugins via agy plugin"},
	{Name: "agents", Description: "List configured custom agents via agy agents"},
	{Name: "tasks", Description: "Open the Background Tasks panel to monitor background shell tasks and logs"},
	{Name: "new", Description: "Start a fresh conversation keeping your active model and mode"},
	{Name: "clear", Description: "Clear transcript and start a fresh conversation"},
	{Name: "copy", Hint: "[n]", Description: "Copy the latest assistant response to the clipboard"},
	{Name: "paste", Description: "Paste clipboard image, workspace file, or text into composer"},
	{Name: "export", Hint: "[file]", Description: "Export the conversation transcript to a Markdown file"},
	{Name: "login", Description: "Sign in or switch Antigravity authentication method"},
	{Name: "logout", Description: "Sign out of the active Antigravity account"},
	{Name: "exit", Description: "Close the chat session and return to the shell"},
}

// fallbackACPCommands provides baseline `agy` agent workflow completions during the
// brief window before `agy acp` delivers its live `available_commands_update`.
var fallbackACPCommands = []BuiltinCommandSpec{
	{Name: "plan", Hint: "[task]", Description: "Explore the codebase and draft an implementation plan", TakesArg: true},
	{Name: "compact", Hint: "[message]", Description: "Summarize conversation history to free context window space"},
	{Name: "goal", Hint: "<objective>", Description: "Run autonomously until the specified goal is verified complete", TakesArg: true},
	{Name: "boost", Hint: "<task>", Description: "Invoke the Boost multi-agent orchestrator for complex tasks", TakesArg: true},
	{Name: "swarm", Hint: "<task>", Description: "Run parallel agents collaborating on a shared message board", TakesArg: true},
	{Name: "teamwork", Hint: "<task>", Description: "Coordinate multi-milestone autonomous agent teams", TakesArg: true},
	{Name: "grill-me", Hint: "[task]", Description: "Interactive design interview to align on a plan", TakesArg: true},
	{Name: "learn", Hint: "[instruction]", Description: "Capture reusable lessons from recent corrections", TakesArg: true},
	{Name: "browser", Hint: "<task>", Description: "Delegate web browsing tasks to the browser subagent", TakesArg: true},
	{Name: "schedule", Hint: "<when> <task>", Description: "Schedule a timer or recurring cron prompt", TakesArg: true},
}

// acpCommandTakesArg reports whether a live ACP slash command expects a trailing
// space for a required argument when accepted from autocomplete.
func acpCommandTakesArg(name string) bool {
	trimmed := strings.TrimPrefix(strings.TrimSpace(name), "/")
	for _, spec := range fallbackACPCommands {
		if strings.EqualFold(spec.Name, trimmed) {
			return spec.TakesArg
		}
	}
	return true
}

// MatchCommandCompletions filters the local UI commands alongside live ACP
// commands (`available_commands_update`) and discovered skills without truncation.
func MatchCommandCompletions(prefix string, dynamic []BuiltinCommandSpec) []CompletionItem {
	q := strings.ToLower(strings.TrimPrefix(prefix, "/"))
	byName := make(map[string]int, len(LocalUICommands)+len(fallbackACPCommands)+len(dynamic))
	var all []BuiltinCommandSpec

	addSpec := func(cmd BuiltinCommandSpec) {
		name := strings.TrimPrefix(strings.TrimSpace(cmd.Name), "/")
		if name == "" {
			return
		}
		cmd.Name = name
		key := strings.ToLower(name)
		if idx, exists := byName[key]; exists {
			if cmd.Description != "" && all[idx].Description == "" {
				all[idx].Description = cmd.Description
			}
			if cmd.Hint != "" && all[idx].Hint == "" {
				all[idx].Hint = cmd.Hint
			}
			return
		}
		byName[key] = len(all)
		all = append(all, cmd)
	}

	for _, cmd := range LocalUICommands {
		addSpec(cmd)
	}
	for _, cmd := range dynamic {
		addSpec(cmd)
	}
	for _, cmd := range fallbackACPCommands {
		addSpec(cmd)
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

func (a *App) refreshCompletionLocked(force bool) {
	tok, start := a.composer.ActiveToken()
	fullBuf := a.composer.String()
	lowerBuf := strings.ToLower(fullBuf)
	switch {
	case strings.HasPrefix(lowerBuf, "/swarm ") && start == len("/swarm ") && !strings.ContainsAny(fullBuf[len("/swarm "):], " \t\n"):
		q := strings.ToLower(tok)
		subSpecs := []CompletionItem{
			{Label: "/swarm board", Detail: "Open the live Swarm Board message stream", Hint: "Alt+S", Replacement: "board"},
			{Label: "/swarm overview", Detail: "Open the Swarm Overview (Goal, Workstreams & Screenshots)", Hint: "Alt+S", Replacement: "overview"},
			{Label: "/swarm agents", Detail: "Inspect Swarm agents and live worker tool traces", Hint: "Alt+S", Replacement: "agents"},
		}
		var items []CompletionItem
		for _, it := range subSpecs {
			if q == "" || strings.HasPrefix(it.Replacement, q) {
				items = append(items, it)
			}
		}
		if len(items) == 0 {
			a.completion.Close()
			return
		}
		if a.completion.Query != fullBuf {
			a.completion.Sel = 0
		} else {
			a.completion.Sel = min(a.completion.Sel, len(items)-1)
		}
		a.completion.Kind = "command"
		a.completion.Query = fullBuf
		a.completion.Items = items

	case start == 0 && strings.HasPrefix(tok, "/") && !strings.ContainsAny(fullBuf, " \t\n"):
		dyn := make([]BuiltinCommandSpec, 0, len(a.commands)+len(a.localSkills))
		for _, c := range a.commands {
			hint := ""
			if c.Input != nil && c.Input.Hint != "" {
				hint = c.Input.Hint
			}
			dyn = append(dyn, BuiltinCommandSpec{
				Name:        c.Name,
				Description: c.Description,
				Hint:        hint,
				TakesArg:    acpCommandTakesArg(c.Name),
			})
		}
		for _, sk := range a.localSkills {
			dyn = append(dyn, BuiltinCommandSpec{
				Name:        sk.Name,
				Description: sk.Description,
				Hint:        sk.Source,
				TakesArg:    true,
			})
		}
		items := MatchCommandCompletions(tok, dyn)
		if len(items) == 0 {
			a.completion.Close()
			return
		}
		if a.completion.Query != tok {
			a.completion.Sel = 0
		} else {
			a.completion.Sel = min(a.completion.Sel, len(items)-1)
		}
		a.completion.Kind = "command"
		a.completion.Query = tok
		a.completion.Items = items

	case strings.HasPrefix(tok, "@") && (len(tok) >= 1 || force):
		q := strings.ToLower(stripAtQueryPrefix(tok))
		var memberItems []CompletionItem
		if a.swarm.Active && len(a.swarm.Members) > 0 {
			for _, m := range a.swarm.Members {
				if m.Killed {
					continue
				}
				if q != "" && !strings.Contains(strings.ToLower(m.Name), q) {
					continue
				}
				memberItems = append(memberItems, CompletionItem{
					Label:       "@" + m.Name,
					Detail:      firstNonEmptyStr(m.Task, "Message swarm "+m.Role),
					Hint:        "swarm · " + m.Status,
					Replacement: "@" + m.Name + " ",
				})
			}
		}
		addDirs := slices.Clone(a.opts.AddDirs)
		fileItems := a.files.MatchInRoots(a.cwd, addDirs, tok, func() {
			a.mu.Lock()
			a.refreshCompletionLocked(false)
			a.mu.Unlock()
			a.requestRedraw()
		})
		items := append(memberItems, fileItems...)
		if len(items) == 0 {
			a.completion.Close()
			return
		}
		if a.completion.Query != tok {
			a.completion.Sel = 0
		} else {
			a.completion.Sel = min(a.completion.Sel, len(items)-1)
		}
		a.completion.Kind = "file"
		a.completion.Query = tok
		a.completion.Items = items

	default:
		a.completion.Close()
	}
}

func (a *App) acceptCompletionLocked() {
	if !a.completion.Open() {
		return
	}
	chosen := a.completion.Items[a.completion.Sel]
	a.composer.ReplaceActiveToken(chosen.Replacement)
	a.completion.Close()
}

func (a *App) buildCompletionOverlayLocked() tern.Element {
	queryPrefix := a.completion.Query
	if a.completion.Kind == "file" {
		queryPrefix = stripAtQueryPrefix(queryPrefix)
	}
	lowerPrefix := strings.ToLower(queryPrefix)

	var rows []tern.Element
	for i, c := range a.completion.Items {
		icon := ui.IconSparkle
		if a.completion.Kind == "file" {
			if strings.HasPrefix(c.Label, "@") {
				icon = ui.IconBranch
			} else {
				icon = ui.IconFileCode
			}
		} else if strings.HasPrefix(c.Label, "/") {
			icon = ui.IconTerminal
		}
		var labelSpans []ui.Span
		if lowerPrefix != "" && strings.HasPrefix(strings.ToLower(c.Label), lowerPrefix) && len(queryPrefix) <= len(c.Label) {
			labelSpans = append(labelSpans, ui.Span{T: c.Label[:len(queryPrefix)], S: "mark"})
			if len(queryPrefix) < len(c.Label) {
				labelSpans = append(labelSpans, ui.Span{T: c.Label[len(queryPrefix):]})
			}
		} else {
			labelSpans = []ui.Span{{T: c.Label}}
		}
		var detRich, valRich ui.Rich
		if c.Detail != "" {
			detRich = ui.Spans(ui.Span{T: c.Detail})
		}
		if c.Hint != "" {
			valRich = ui.Spans(ui.Span{T: c.Hint})
		}
		rows = append(rows, ui.Item{
			Common: ui.Common{Key: fmt.Sprintf("c%d", i)},
			Icon:   icon,
			Label:  ui.Spans(labelSpans...),
			Detail: detRich,
			Value:  valRich,
		})
	}

	parseCompIdx := func(itemID string) (int, bool) {
		if dot := strings.LastIndexByte(itemID, '.'); dot >= 0 {
			itemID = itemID[dot+1:]
		}
		var idx int
		if _, err := fmt.Sscanf(itemID, "c%d", &idx); err != nil {
			return 0, false
		}
		return idx, true
	}

	activateIdx := func(itemID string) {
		idx, ok := parseCompIdx(itemID)
		if !ok {
			return
		}
		a.mu.Lock()
		var submitTxt string
		if idx >= 0 && idx < len(a.completion.Items) {
			a.completion.Sel = idx
			chosen := a.completion.Items[idx]
			kind := a.completion.Kind
			a.acceptCompletionLocked()
			a.forceFocus = true
			if kind == "command" && !strings.HasSuffix(chosen.Replacement, " ") {
				submitTxt = a.composer.String()
				a.composer.Reset()
			}
		}
		a.mu.Unlock()
		a.requestRedraw()
		if submitTxt != "" {
			go a.SubmitPrompt(submitTxt)
		}
	}

	return ui.Overlay{
		Common: ui.Common{Key: "complete", Role: "omp.autocomplete"},
		Anchor: ui.AtNode(composerNodeID, "above"),
		Children: ui.Nodes(
			ui.Col{
				Common: ui.Common{Key: "select", Role: "omp.select"},
				Children: ui.Nodes(
					ui.List{
						CommonWithoutMax: ui.CommonWithoutMax{
							Key: "list",
							OnSelect: func(ev *tern.Select) {
								idx, ok := parseCompIdx(ev.Item)
								if !ok {
									return
								}
								a.mu.Lock()
								if idx >= 0 && idx < len(a.completion.Items) {
									a.completion.Sel = idx
								}
								a.mu.Unlock()
								a.requestRedraw()
							},
							OnActivate: func(ev *tern.Activate) { activateIdx(ev.Item) },
						},
						Empty:    ui.T("No items"),
						Max:      ui.MaxLines(8),
						Selected: fmt.Sprintf("layer.complete.select.list.c%d", a.completion.Sel),
						Virtual:  len(rows) > 30,
						Children: rows,
					},
				),
			},
		),
	}
}

// DiscoverLocalSkills scans Antigravity's standard skill directories
// (workspace `.agents/skills`, global `~/.agents/skills` & `~/.gemini/config/skills`,
// enabled plugins `~/.gemini/config/plugins/*/skills`, and user-facing built-in skills)
// so `/skill` commands appear in `/` typeahead even before `agy acp` finishes warming up.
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

	for _, dir := range ancestorDirsUpToRepoRoot(cwd) {
		for _, folder := range []string{".agents", ".agent", "_agents", "_agent"} {
			addDirSkills(filepath.Join(dir, folder, "skills"), "workspace", false)
		}
	}

	if homeDir != "" {
		addDirSkills(filepath.Join(homeDir, ".agents", "skills"), "global", false)
		addDirSkills(filepath.Join(homeDir, ".gemini", "config", "skills"), "global", false)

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

type indexedWorkspaceFile struct {
	Display string
	Hint    string
}

type addDirAlias struct {
	Alias string
	Dir   string
}

// WorkspaceFiles caches relative file paths across the primary workspace and
// any configured AddDirs for fast `@` completion.
type WorkspaceFiles struct {
	mu           sync.Mutex
	root         string
	rootsKey     string
	files        []indexedWorkspaceFile
	updated      time.Time
	loading      bool
	gen          uint64
	wantCwd      string
	wantAddDirs  []string
	wantRootsKey string
	wantOnReady  func()
}

// Invalidate marks the file index stale so the next Match/MatchInRoots rescans
// even if a scan is currently in flight.
func (wf *WorkspaceFiles) Invalidate() {
	wf.mu.Lock()
	wf.gen++
	wf.rootsKey = ""
	wf.updated = time.Time{}
	wf.mu.Unlock()
}

// Match returns workspace files matching `@query`. If the cache is cold or stale,
// it refreshes asynchronously and triggers onReady once populated.
func (wf *WorkspaceFiles) Match(cwd, query string, onReady func()) []CompletionItem {
	return wf.MatchInRoots(cwd, nil, query, onReady)
}

// MatchInRoots returns matching workspace files across cwd and addDirs.
func (wf *WorkspaceFiles) MatchInRoots(cwd string, addDirs []string, query string, onReady func()) []CompletionItem {
	cleanExtras := normalizeUniqueAddDirs(cwd, addDirs)
	rootsKey := buildWorkspaceRootsKey(cwd, cleanExtras)

	wf.mu.Lock()
	stale := wf.rootsKey != rootsKey || time.Since(wf.updated) > fileIndexTTL
	if stale {
		if !wf.loading {
			wf.loading = true
			wf.wantRootsKey = ""
			startGen := wf.gen
			go wf.scanRoots(cwd, cleanExtras, rootsKey, startGen, onReady)
		} else {
			wf.wantCwd = cwd
			wf.wantAddDirs = cleanExtras
			wf.wantRootsKey = rootsKey
			wf.wantOnReady = onReady
		}
	}
	var snapshot []indexedWorkspaceFile
	if wf.root == cwd {
		snapshot = wf.files
	}
	wf.mu.Unlock()

	q := strings.ToLower(stripAtQueryPrefix(query))
	q = strings.ReplaceAll(q, "\\", "/")

	var prefixHits, baseHits, subHits []CompletionItem
	for _, entry := range snapshot {
		rel := entry.Display
		lower := strings.ToLower(rel)
		base := strings.ToLower(filepath.Base(rel))
		item := CompletionItem{
			Label:       rel,
			Hint:        entry.Hint,
			Replacement: formatAtMentionToken(rel) + " ",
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

func (wf *WorkspaceFiles) scanRoots(cwd string, addDirs []string, rootsKey string, startGen uint64, onReady func()) {
	primary := scanDirFiles(cwd, maxIndexedFiles)
	collected := make([]indexedWorkspaceFile, 0, len(primary))
	for _, rel := range primary {
		collected = append(collected, indexedWorkspaceFile{Display: rel})
	}

	for _, extra := range buildAddDirAliases(cwd, addDirs) {
		extraFiles := scanDirFiles(extra.Dir, maxAddDirIndexedFiles)
		for _, rel := range extraFiles {
			collected = append(collected, indexedWorkspaceFile{
				Display: extra.Alias + "/" + rel,
				Hint:    "add-dir",
			})
		}
	}

	wf.mu.Lock()
	stale := wf.gen != startGen || (wf.wantRootsKey != "" && wf.wantRootsKey != rootsKey)
	if !stale {
		wf.root = cwd
		wf.rootsKey = rootsKey
		wf.files = collected
		wf.updated = time.Now()
		wf.loading = false
		wf.wantRootsKey = ""
		wf.mu.Unlock()
		if onReady != nil {
			onReady()
		}
		return
	}

	// Discard stale rootsKey/updated; if a newer request arrived while scanning,
	// immediately chain a fresh scan for the latest requested roots.
	if wf.wantRootsKey != "" {
		nextCwd := wf.wantCwd
		nextAddDirs := wf.wantAddDirs
		nextKey := wf.wantRootsKey
		nextOnReady := wf.wantOnReady
		nextGen := wf.gen
		wf.wantRootsKey = ""
		wf.wantOnReady = nil
		wf.mu.Unlock()
		go wf.scanRoots(nextCwd, nextAddDirs, nextKey, nextGen, nextOnReady)
		return
	}
	wf.loading = false
	wf.mu.Unlock()
}

func scanDirFiles(root string, limit int) []string {
	if strings.TrimSpace(root) == "" || limit <= 0 {
		return nil
	}
	if files, ok := scanGitFiles(root, limit); ok {
		return files
	}
	return scanWalkDirFiles(root, limit)
}

func scanGitFiles(root string, limit int) ([]string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := pathutil.RunHiddenOutput(
		ctx,
		"",
		"git",
		"--no-optional-locks",
		"-C", root,
		"-c", "core.fsmonitor=false",
		"-c", "core.quotepath=false",
		"ls-files",
		"--cached",
		"--others",
		"--exclude-standard",
		"-z",
	)
	if err != nil {
		return nil, false
	}

	var collected []string
	seen := make(map[string]bool)
	for _, raw := range bytes.Split(out, []byte{0}) {
		if len(raw) == 0 {
			continue
		}
		rel := filepath.ToSlash(strings.TrimSpace(string(raw)))
		if rel == "" || strings.HasPrefix(rel, "../") || rel == ".." || filepath.IsAbs(rel) {
			continue
		}
		if seen[rel] {
			continue
		}
		seen[rel] = true
		collected = append(collected, rel)
		if len(collected) >= limit {
			break
		}
	}
	sort.Strings(collected)
	return collected, true
}

func scanWalkDirFiles(root string, limit int) []string {
	var collected []string
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if path != root && (ignoredDirs[name] || strings.HasPrefix(name, ".git")) {
				return filepath.SkipDir
			}
			return nil
		}
		if len(collected) >= limit {
			return fs.SkipAll
		}
		if rel, relErr := filepath.Rel(root, path); relErr == nil {
			collected = append(collected, filepath.ToSlash(rel))
		}
		return nil
	})
	sort.Strings(collected)
	return collected
}

func normalizeUniqueAddDirs(cwd string, addDirs []string) []string {
	if len(addDirs) == 0 {
		return nil
	}
	var out []string
	for _, raw := range addDirs {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		clean := filepath.Clean(trimmed)
		if cwd != "" && pathutil.SameDir(cwd, clean) {
			continue
		}
		if slices.ContainsFunc(out, func(existing string) bool {
			return pathutil.SameDir(existing, clean)
		}) {
			continue
		}
		out = append(out, clean)
	}
	return out
}

func buildWorkspaceRootsKey(cwd string, addDirs []string) string {
	if len(addDirs) == 0 {
		return filepath.Clean(cwd)
	}
	parts := make([]string, 0, 1+len(addDirs))
	parts = append(parts, filepath.Clean(cwd))
	parts = append(parts, addDirs...)
	return strings.Join(parts, "\x00")
}

func buildAddDirAliases(cwd string, addDirs []string) []addDirAlias {
	unique := normalizeUniqueAddDirs(cwd, addDirs)
	if len(unique) == 0 {
		return nil
	}
	baseCounts := make(map[string]int, len(unique))
	for _, dir := range unique {
		base := cleanDirBaseName(dir)
		baseCounts[strings.ToLower(base)]++
	}
	used := make(map[string]int, len(unique))
	out := make([]addDirAlias, 0, len(unique))
	for i, dir := range unique {
		base := cleanDirBaseName(dir)
		if base == "" {
			base = fmt.Sprintf("dir-%d", i+1)
		}
		alias := base
		if baseCounts[strings.ToLower(base)] > 1 {
			parent := cleanDirBaseName(filepath.Dir(dir))
			if parent != "" && !strings.EqualFold(parent, base) {
				alias = parent + "/" + base
			}
		}
		key := strings.ToLower(alias)
		used[key]++
		if used[key] > 1 {
			alias = fmt.Sprintf("%s#%d", alias, used[key])
		}
		out = append(out, addDirAlias{Alias: alias, Dir: dir})
	}
	return out
}

func cleanDirBaseName(dir string) string {
	base := filepath.Base(filepath.Clean(dir))
	if base == "" || base == "." || base == string(filepath.Separator) || base == "/" {
		return ""
	}
	return filepath.ToSlash(base)
}

func stripAtQueryPrefix(raw string) string {
	s := strings.TrimPrefix(raw, "@")
	if len(s) > 0 && (s[0] == '"' || s[0] == '\'') {
		quote := s[0]
		s = s[1:]
		if len(s) > 0 && s[len(s)-1] == quote {
			s = s[:len(s)-1]
		}
	}
	return s
}

func formatAtMentionToken(rel string) string {
	if strings.ContainsAny(rel, " \t") {
		if strings.ContainsRune(rel, '"') && !strings.ContainsRune(rel, '\'') {
			return "@'" + rel + "'"
		}
		return `@"` + rel + `"`
	}
	return "@" + rel
}

// ResolveAtMentions inspects prompt text for `@relative/path` (or quoted
// `@"path with spaces"`) tokens that exist strictly inside cwd (after resolving
// symlinks) and returns their canonical paths without allowing `../`, absolute,
// or symlink escapes outside the workspace.
func ResolveAtMentions(cwd, text string) []string {
	return ResolveAtMentionsInRoots(cwd, nil, text)
}

// ResolveAtMentionsInRoots resolves `@path`, `@"path with spaces"`, and
// `@'path with spaces'` tokens against cwd and any configured addDirs while
// strictly blocking traversal, absolute paths, and symlink escapes outside
// their respective root directories.
func ResolveAtMentionsInRoots(cwd string, addDirs []string, text string) []string {
	canonCwd := canonicalizeRootDir(cwd)

	type resolvedRoot struct {
		alias     string
		canonRoot string
	}
	aliases := buildAddDirAliases(cwd, addDirs)
	extraRoots := make([]resolvedRoot, 0, len(aliases))
	for _, a := range aliases {
		extraRoots = append(extraRoots, resolvedRoot{
			alias:     a.Alias,
			canonRoot: canonicalizeRootDir(a.Dir),
		})
	}

	var out []string
	seen := make(map[string]bool)
	record := func(resolved string) {
		key := resolved
		if runtime.GOOS == "windows" {
			key = strings.ToLower(key)
		}
		if !seen[key] {
			seen[key] = true
			out = append(out, resolved)
		}
	}

	for _, rel := range extractAtMentionCandidates(text) {
		if rel == "" || isAbsoluteOrDrivePath(rel) {
			continue
		}
		if resolved, ok := tryResolveFileInRoot(canonCwd, rel); ok {
			record(resolved)
			continue
		}

		slashRel := filepath.ToSlash(rel)
		matched := false
		for _, er := range extraRoots {
			if subRel, ok := trimAliasPrefix(slashRel, er.alias); ok {
				if resolved, ok := tryResolveFileInRoot(er.canonRoot, subRel); ok {
					record(resolved)
					matched = true
					break
				}
			}
		}
		if matched {
			continue
		}
		for _, er := range extraRoots {
			if resolved, ok := tryResolveFileInRoot(er.canonRoot, rel); ok {
				record(resolved)
				break
			}
		}
	}
	return out
}

func canonicalizeRootDir(dir string) string {
	cleaned := filepath.Clean(dir)
	if canon, err := filepath.EvalSymlinks(cleaned); err == nil {
		return filepath.Clean(canon)
	}
	return cleaned
}

func isAbsoluteOrDrivePath(rel string) bool {
	if filepath.IsAbs(rel) || filepath.VolumeName(rel) != "" {
		return true
	}
	if strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, "\\") {
		return true
	}
	return len(rel) >= 2 && ((rel[0] >= 'a' && rel[0] <= 'z') || (rel[0] >= 'A' && rel[0] <= 'Z')) && rel[1] == ':'
}

func trimAliasPrefix(slashRel, alias string) (string, bool) {
	prefix := alias + "/"
	if len(slashRel) <= len(prefix) {
		return "", false
	}
	if strings.HasPrefix(slashRel, prefix) {
		return slashRel[len(prefix):], true
	}
	if runtime.GOOS == "windows" && strings.EqualFold(slashRel[:len(prefix)], prefix) {
		return slashRel[len(prefix):], true
	}
	return "", false
}

func tryResolveFileInRoot(canonRoot, rel string) (string, bool) {
	if canonRoot == "" || rel == "" || isAbsoluteOrDrivePath(rel) {
		return "", false
	}
	cand := filepath.Join(canonRoot, filepath.FromSlash(rel))
	resolved, err := filepath.EvalSymlinks(cand)
	if err != nil {
		return "", false
	}
	resolved = filepath.Clean(resolved)
	if !isPathWithinRoot(resolved, canonRoot) {
		return "", false
	}
	st, err := os.Stat(resolved)
	if err != nil || st.IsDir() {
		return "", false
	}
	return resolved, true
}

func extractAtMentionCandidates(text string) []string {
	runes := []rune(text)
	n := len(runes)
	var out []string
	for i := 0; i < n; i++ {
		if runes[i] != '@' {
			continue
		}
		if i > 0 && !unicode.IsSpace(runes[i-1]) {
			continue
		}
		if i+1 >= n {
			continue
		}
		if runes[i+1] == '"' || runes[i+1] == '\'' {
			quote := runes[i+1]
			closeIdx := -1
			for j := i + 2; j < n && runes[j] != '\n' && runes[j] != '\r'; j++ {
				if runes[j] == quote {
					closeIdx = j
					break
				}
			}
			if closeIdx > i+2 {
				cand := string(runes[i+2 : closeIdx])
				if cand != "" {
					out = append(out, cand)
				}
				i = closeIdx
				continue
			}
		}
		end := i + 1
		for end < n && !unicode.IsSpace(runes[end]) {
			end++
		}
		rel := strings.TrimRight(string(runes[i+1:end]), ",.;:!?)'\"")
		if rel != "" {
			out = append(out, rel)
		}
		i = end - 1
	}
	return out
}

func isPathWithinRoot(target, root string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func truncateSingleLine(s string, limit int) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) <= limit {
		return s
	}
	return string(r[:limit-1]) + "…"
}
