package ui

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/stencil-hq/tern-sdk/go/tern"
	"github.com/stencil-hq/tern-sdk/go/tern/ui"
)

// SwarmMember represents one roster member in `.system_generated/swarm/members.json`.
type SwarmMember struct {
	Name           string
	ConversationID string
	Role           string // "coordinator" or "worker"
	Status         string // "working", "waiting", "killed"
	Model          string
	WorkspaceMode  string // "inherit", "share", "branch"
	Task           string
	WaitSince      int
	LastReadSeq    int
	LastPostSeq    int
	LastPostTime   string
	LastPostLine   string
	Killed         bool
}

// SwarmPost represents one board message in `.system_generated/swarm/board.jsonl`.
type SwarmPost struct {
	Seq      int
	Agent    string
	Text     string
	Time     string
	Mentions []string
	Done     bool
}

// SwarmThread represents a logical group of work in `.system_generated/swarm/plan.json`.
type SwarmThread struct {
	ID    string   `json:"id"`
	Title string   `json:"title"`
	Goal  string   `json:"goal"`
	Tasks []string `json:"tasks"`
}

// SwarmPlan represents the structured overview written in `.system_generated/swarm/plan.json`.
type SwarmPlan struct {
	Goal struct {
		Title string `json:"title"`
		Line  string `json:"line"`
	} `json:"goal"`
	Tasks   map[string]string `json:"tasks"`
	Threads []SwarmThread     `json:"threads"`
}

type fileStamp struct {
	size    int64
	modNano int64
}

// SwarmState holds the live state and UI view cursor for `/swarm` and `/swarm board`.
type SwarmState struct {
	Active          bool
	Title           string
	Members         []SwarmMember
	Posts           []SwarmPost
	Plan            SwarmPlan
	LatestSeq       int
	Hidden          bool // set by × or Alt+X; hides the Dock bar immediately even while workers are running
	WorkersExpanded bool // collapsed by default so 10+ active workers never flood half the viewport

	// Interactive `/swarm board` (Alt+S) UI state:
	BoardOpen    bool
	Tab          string // "board" (default) or "overview"
	FocusPane    int    // 0: Roster, 1: Posts, 2: Message
	Zoomed       bool
	Follow       bool
	FilterMember string
	RosterSel    int
	PostSel      int // index into filtered posts
	SplitSizes   []float64

	// Incremental disk-poll stamps so unchanged files incur zero allocations:
	watchedSessionID string
	watchedDir       string
	membersStamp     fileStamp
	boardStamp       fileStamp
	planStamp        fileStamp
}

func newSwarmState() SwarmState {
	return SwarmState{
		Tab:        "board",
		FocusPane:  1,
		Follow:     true,
		SplitSizes: []float64{0.24, 0.36, 0.40},
	}
}

func (s *SwarmState) Reset() {
	*s = newSwarmState()
}

func (s *SwarmState) StatusRowVisible() bool {
	return s.Active && !s.Hidden
}

func (s *SwarmState) WorkingCount() int {
	n := 0
	for _, m := range s.Members {
		if m.Role != "coordinator" && m.Status == "working" {
			n++
		}
	}
	return n
}

func (s *SwarmState) WaitingCount() int {
	n := 0
	for _, m := range s.Members {
		if m.Role != "coordinator" && m.Status == "waiting" {
			n++
		}
	}
	return n
}

func (s *SwarmState) FilteredPosts() []SwarmPost {
	if s.FilterMember == "" {
		return s.Posts
	}
	target := strings.ToLower(s.FilterMember)
	var out []SwarmPost
	for _, p := range s.Posts {
		if strings.EqualFold(p.Agent, target) {
			out = append(out, p)
			continue
		}
		for _, m := range p.Mentions {
			if strings.EqualFold(m, target) || strings.EqualFold(m, "all") {
				out = append(out, p)
				break
			}
		}
	}
	return out
}

// ObserveToolCall captures live `swarm` tool invocations from ACP immediately,
// even before disk files settle or in pure in-memory test sessions.
func (s *SwarmState) ObserveToolCall(args map[string]any) {
	if len(args) == 0 {
		return
	}
	action, _ := stringArg(args, "action")
	switch strings.ToLower(action) {
	case "title":
		if t, ok := stringArg(args, "title"); ok {
			s.Title = t
			s.Active = true
		}
	case "add":
		s.Active = true
		baseName, _ := stringArg(args, "name")
		if baseName == "" {
			return
		}
		model, _ := stringArg(args, "model")
		wsMode, _ := stringArg(args, "workspace")
		if wsMode == "" {
			wsMode = "inherit"
		}
		brief, _ := stringArg(args, "brief")

		names := expandSwarmTargetNames(baseName, args)
		for _, nm := range names {
			s.upsertLiveMember(nm, "worker", "working", model, wsMode, truncateSingleLine(brief, 80))
		}
		if len(s.Members) > 0 && !s.hasMember("coordinator") {
			s.upsertLiveMember("coordinator", "coordinator", "working", model, "inherit", "Coordinates the swarm")
		}
		// Only synthesize an in-memory post when not backed by `board.jsonl` yet.
		if s.watchedDir == "" && brief != "" {
			s.LatestSeq++
			mentions := make([]string, len(names))
			copy(mentions, names)
			s.Posts = append(s.Posts, SwarmPost{
				Seq:      s.LatestSeq,
				Agent:    "coordinator",
				Text:     fmt.Sprintf("@%s %s", strings.Join(names, " @"), brief),
				Time:     time.Now().Format("15:04:05"),
				Mentions: mentions,
			})
			if s.Follow {
				s.PostSel = max(0, len(s.FilteredPosts())-1)
			}
		}
		s.sortMembers()

	case "kill":
		if nm, ok := stringArg(args, "name"); ok {
			for i := range s.Members {
				if strings.EqualFold(s.Members[i].Name, nm) {
					s.Members[i].Status = "killed"
					s.Members[i].Killed = true
				}
			}
			s.sortMembers()
		}

	case "model":
		nm, _ := stringArg(args, "name")
		mdl, _ := stringArg(args, "model")
		if nm != "" && mdl != "" {
			for i := range s.Members {
				if strings.EqualFold(s.Members[i].Name, nm) {
					s.Members[i].Model = mdl
				}
			}
		}
	}
}

func expandSwarmTargetNames(base string, args map[string]any) []string {
	if rawTasks, ok := args["tasks"].([]any); ok && len(rawTasks) > 1 {
		out := make([]string, len(rawTasks))
		for i := range rawTasks {
			out[i] = fmt.Sprintf("%s-%d", base, i+1)
		}
		return out
	}
	if nFloat, ok := args["n"].(float64); ok && int(nFloat) > 1 {
		cnt := int(nFloat)
		out := make([]string, cnt)
		for i := range cnt {
			out[i] = fmt.Sprintf("%s-%d", base, i+1)
		}
		return out
	}
	return []string{base}
}

func (s *SwarmState) hasMember(name string) bool {
	for _, m := range s.Members {
		if strings.EqualFold(m.Name, name) {
			return true
		}
	}
	return false
}

func (s *SwarmState) upsertLiveMember(name, role, status, model, wsMode, task string) {
	for i := range s.Members {
		if strings.EqualFold(s.Members[i].Name, name) {
			if status != "" {
				s.Members[i].Status = status
			}
			if model != "" {
				s.Members[i].Model = model
			}
			if wsMode != "" {
				s.Members[i].WorkspaceMode = wsMode
			}
			if task != "" && s.Members[i].Task == "" {
				s.Members[i].Task = task
			}
			return
		}
	}
	s.Members = append(s.Members, SwarmMember{
		Name:          name,
		Role:          role,
		Status:        status,
		Model:         model,
		WorkspaceMode: wsMode,
		Task:          task,
	})
}

// SyncFromDisk refreshes SwarmState from `<brainRoot>/<sessionID>/.system_generated/swarm/`
// when any of `members.json`, `board.jsonl`, or `plan.json` has changed. Returns true if updated.
func (s *SwarmState) SyncFromDisk(sessionID string, extraBrainRoots []string) bool {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return false
	}
	dir := ""
	if s.watchedSessionID == sid && s.watchedDir != "" {
		if info, err := os.Stat(s.watchedDir); err == nil && info.IsDir() {
			dir = s.watchedDir
		}
	}
	if dir == "" {
		dir = locateSwarmDir(sid, extraBrainRoots)
	}
	if dir == "" {
		return false
	}

	changed := false
	if s.watchedDir != dir || s.watchedSessionID != sid {
		s.watchedSessionID = sid
		s.watchedDir = dir
		s.membersStamp = fileStamp{}
		s.boardStamp = fileStamp{}
		s.planStamp = fileStamp{}
	}

	planPath := filepath.Join(dir, "plan.json")
	if st, ok := statStamp(planPath); ok && st != s.planStamp {
		if raw, err := os.ReadFile(planPath); err == nil {
			var p SwarmPlan
			if json.Unmarshal(raw, &p) == nil {
				s.Plan = p
				s.planStamp = st
				changed = true
			}
		}
	}

	boardPath := filepath.Join(dir, "board.jsonl")
	if st, ok := statStamp(boardPath); ok && st != s.boardStamp {
		if posts, err := readBoardJSONL(boardPath); err == nil {
			prevCount := len(s.Posts)
			s.Posts = posts
			s.boardStamp = st
			if len(posts) > 0 {
				s.LatestSeq = posts[len(posts)-1].Seq
				s.Active = true
			}
			if s.Follow && len(posts) != prevCount {
				s.PostSel = max(0, len(s.FilteredPosts())-1)
			}
			changed = true
		}
	}

	membersPath := filepath.Join(dir, "members.json")
	if st, ok := statStamp(membersPath); ok && st != s.membersStamp {
		if title, members, err := readMembersJSON(membersPath); err == nil {
			if title != "" {
				s.Title = title
			}
			s.Members = members
			s.membersStamp = st
			if len(members) > 0 {
				s.Active = true
			}
			changed = true
		}
	}

	if changed {
		s.reconcileDerivedFields()
	}
	return changed
}

// HasPendingDiskChanges performs a lock-free stat check against the last observed
// swarm directory stamps so steady-state background ticks do not contend on `a.mu`
// or read files when nothing on disk changed.
func (a *App) pollSwarmUnlocked() bool {
	a.mu.Lock()
	sid := strings.TrimSpace(a.sessionID)
	roots := slices.Clone(a.opts.BrainRoots)
	prevSession := a.swarm.watchedSessionID
	prevDir := a.swarm.watchedDir
	pStamp := a.swarm.planStamp
	bStamp := a.swarm.boardStamp
	mStamp := a.swarm.membersStamp
	a.mu.Unlock()

	if sid == "" {
		return false
	}
	dir := ""
	if prevSession == sid && prevDir != "" {
		if info, err := os.Stat(prevDir); err == nil && info.IsDir() {
			dir = prevDir
		}
	}
	if dir == "" {
		dir = locateSwarmDir(sid, roots)
	}
	if dir == "" {
		return false
	}
	if dir == prevDir && prevSession == sid {
		ps, _ := statStamp(filepath.Join(dir, "plan.json"))
		bs, _ := statStamp(filepath.Join(dir, "board.jsonl"))
		ms, _ := statStamp(filepath.Join(dir, "members.json"))
		if ps == pStamp && bs == bStamp && ms == mStamp {
			return false
		}
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	if strings.TrimSpace(a.sessionID) != sid {
		return false
	}
	return a.swarm.SyncFromDisk(sid, a.opts.BrainRoots)
}

func (s *SwarmState) reconcileDerivedFields() {
	if s.Title == "" && s.Plan.Goal.Title != "" {
		s.Title = s.Plan.Goal.Title
	}
	// Enrich member tasks from `plan.json` and latest post metadata from `board.jsonl`.
	lastPostByAgent := make(map[string]SwarmPost, len(s.Members))
	lastMentionSeq := make(map[string]int, len(s.Members))
	for _, p := range s.Posts {
		lastPostByAgent[strings.ToLower(p.Agent)] = p
		for _, m := range p.Mentions {
			key := strings.ToLower(m)
			if key == "all" {
				for _, mem := range s.Members {
					if !strings.EqualFold(mem.Name, p.Agent) {
						lastMentionSeq[strings.ToLower(mem.Name)] = p.Seq
					}
				}
			} else {
				lastMentionSeq[key] = p.Seq
			}
		}
	}

	for i := range s.Members {
		m := &s.Members[i]
		if task, ok := s.Plan.Tasks[m.Name]; ok && task != "" {
			m.Task = task
		}
		if lp, ok := lastPostByAgent[strings.ToLower(m.Name)]; ok {
			m.LastPostSeq = lp.Seq
			m.LastPostTime = lp.Time
			m.LastPostLine = firstLineSummary(lp.Text, 76)
			if m.Task == "" {
				m.Task = m.LastPostLine
			}
		}
		// If a waiting member has unread mentions newer than `LastReadSeq`, mark it working (waking).
		if !m.Killed && m.Status == "waiting" {
			if mentSeq := lastMentionSeq[strings.ToLower(m.Name)]; mentSeq > m.LastReadSeq && m.LastReadSeq > 0 {
				m.Status = "working"
			}
		}
	}
	s.sortMembers()
	s.clampSelections()
}

func (s *SwarmState) sortMembers() {
	rank := func(m SwarmMember) int {
		if m.Role == "coordinator" || m.Name == "coordinator" {
			return 0
		}
		switch m.Status {
		case "working":
			return 1
		case "waiting":
			return 2
		default:
			return 3
		}
	}
	sort.SliceStable(s.Members, func(i, j int) bool {
		ri, rj := rank(s.Members[i]), rank(s.Members[j])
		if ri != rj {
			return ri < rj
		}
		return s.Members[i].Name < s.Members[j].Name
	})
}

func (s *SwarmState) clampSelections() {
	if len(s.Members) == 0 {
		s.RosterSel = 0
	} else {
		s.RosterSel = max(0, min(s.RosterSel, len(s.Members)-1))
	}
	vis := s.FilteredPosts()
	if len(vis) == 0 {
		s.PostSel = 0
	} else if s.Follow {
		s.PostSel = len(vis) - 1
	} else {
		s.PostSel = max(0, min(s.PostSel, len(vis)-1))
	}
}

func locateSwarmDir(sessionID string, extraBrainRoots []string) string {
	roots := slices.Clone(extraBrainRoots)
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		roots = append(roots,
			filepath.Join(home, ".gemini", "antigravity-cli", "brain"),
			filepath.Join(home, ".gemini", "antigravity", "brain"),
		)
	}
	for _, r := range roots {
		if r == "" {
			continue
		}
		cand := filepath.Join(r, sessionID, ".system_generated", "swarm")
		if info, err := os.Stat(cand); err == nil && info.IsDir() {
			return cand
		}
	}
	return ""
}

func statStamp(path string) (fileStamp, bool) {
	st, err := os.Stat(path)
	if err != nil || st.IsDir() {
		return fileStamp{}, false
	}
	return fileStamp{size: st.Size(), modNano: st.ModTime().UnixNano()}, true
}

func readMembersJSON(path string) (title string, members []SwarmMember, err error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", nil, err
	}
	var doc struct {
		Title   string `json:"title"`
		Members map[string]struct {
			ConversationID string `json:"conversation_id"`
			Role           string `json:"role"`
			DesiredState   string `json:"desired_state"`
			Phase          string `json:"phase"`
			WakeMode       string `json:"wake_mode"`
			WorkspaceMode  string `json:"workspace_mode"`
			WaitSince      int    `json:"wait_since"`
			LastReadSeq    int    `json:"last_read_seq"`
			Killed         bool   `json:"killed"`
			Model          string `json:"model"`
			AppliedModel   string `json:"applied_model"`
			DesiredModel   string `json:"desired_model"`
		} `json:"members"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return "", nil, err
	}
	out := make([]SwarmMember, 0, len(doc.Members))
	for name, entry := range doc.Members {
		killed := entry.Killed || strings.EqualFold(entry.Phase, "KILLED") || strings.EqualFold(entry.DesiredState, "KILLED")
		status := "waiting"
		switch {
		case killed:
			status = "killed"
		case strings.EqualFold(entry.WakeMode, "working"):
			status = "working"
		}
		model := firstNonEmptyStr(entry.AppliedModel, entry.Model, entry.DesiredModel)
		role := firstNonEmptyStr(entry.Role, "worker")
		if name == "coordinator" {
			role = "coordinator"
		}
		out = append(out, SwarmMember{
			Name:           name,
			ConversationID: entry.ConversationID,
			Role:           role,
			Status:         status,
			Model:          model,
			WorkspaceMode:  firstNonEmptyStr(entry.WorkspaceMode, "inherit"),
			WaitSince:      entry.WaitSince,
			LastReadSeq:    entry.LastReadSeq,
			Killed:         killed,
		})
	}
	return strings.TrimSpace(doc.Title), out, nil
}

func readBoardJSONL(path string) ([]SwarmPost, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var posts []SwarmPost
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var item struct {
			Seq   int    `json:"seq"`
			Agent string `json:"agent"`
			Text  string `json:"text"`
			Time  string `json:"time"`
		}
		if json.Unmarshal(line, &item) != nil {
			continue
		}
		mentions := extractBoardMentions(item.Text)
		lower := strings.ToLower(item.Text)
		done := strings.Contains(lower, "[done]")
		posts = append(posts, SwarmPost{
			Seq:      item.Seq,
			Agent:    firstNonEmptyStr(item.Agent, "agent"),
			Text:     item.Text,
			Time:     shortClockOrStamp(item.Time),
			Mentions: mentions,
			Done:     done,
		})
	}
	return posts, nil
}

func extractBoardMentions(text string) []string {
	var out []string
	for _, tok := range strings.Fields(text) {
		if !strings.HasPrefix(tok, "@") || len(tok) < 2 {
			continue
		}
		clean := strings.TrimRight(tok[1:], ",.:;!?)]}\"'`")
		if clean == "" || strings.Contains(clean, "/") || strings.Contains(clean, ".") {
			continue
		}
		valid := true
		for _, r := range clean {
			if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_') {
				valid = false
				break
			}
		}
		if valid && !slices.ContainsFunc(out, func(existing string) bool { return strings.EqualFold(existing, clean) }) {
			out = append(out, clean)
		}
	}
	return out
}

func shortClockOrStamp(raw string) string {
	raw = strings.TrimSpace(raw)
	if len(raw) >= 19 && raw[10] == ' ' {
		return raw[11:19]
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t.Local().Format("15:04:05")
	}
	return raw
}

func firstLineSummary(s string, maxRunes int) string {
	for _, line := range strings.Split(s, "\n") {
		t := strings.TrimSpace(line)
		if t != "" {
			return truncateSingleLine(t, maxRunes)
		}
	}
	return ""
}

func compactSwarmModelBadge(modelID string) string {
	m := strings.TrimSpace(modelID)
	if m == "" {
		return ""
	}
	for _, pfx := range []string{"gemini-4-", "gemini-pro-", "claude-"} {
		m = strings.TrimPrefix(m, pfx)
	}
	return m
}

// HandleBoardKey implements the full keyboard navigation contract of native `agy` `/swarm board`.
func (a *App) handleSwarmBoardKeyLocked(k tern.Key) bool {
	sw := &a.swarm
	if !sw.BoardOpen {
		return false
	}

	switch {
	case k.Is("q"), k.Is("alt+s"):
		sw.BoardOpen = false
		return true

	case k.Is("escape"):
		switch {
		case sw.Zoomed:
			sw.Zoomed = false
		case sw.FilterMember != "":
			sw.FilterMember = ""
			sw.clampSelections()
		default:
			sw.BoardOpen = false
		}
		return true

	case k.Is("1"):
		sw.Tab = "board"
		return true

	case k.Is("2"):
		sw.Tab = "overview"
		return true

	case k.Is("tab"):
		if sw.Tab == "overview" {
			sw.Tab = "board"
		} else {
			sw.FocusPane = (sw.FocusPane + 1) % 3
		}
		return true

	case k.Is("shift+tab"):
		if sw.Tab == "board" {
			sw.FocusPane = (sw.FocusPane + 2) % 3
		} else {
			sw.Tab = "board"
		}
		return true

	case k.Is("f"):
		sw.Follow = !sw.Follow
		if sw.Follow {
			sw.PostSel = max(0, len(sw.FilteredPosts())-1)
		}
		return true

	case k.Is("z"):
		sw.Zoomed = !sw.Zoomed
		return true

	case k.Is("p"):
		if sw.FilterMember != "" {
			sw.FilterMember = ""
			sw.clampSelections()
			return true
		}
		if sw.FocusPane == 0 && sw.RosterSel >= 0 && sw.RosterSel < len(sw.Members) {
			sw.FilterMember = sw.Members[sw.RosterSel].Name
		} else if vis := sw.FilteredPosts(); sw.PostSel >= 0 && sw.PostSel < len(vis) {
			sw.FilterMember = vis[sw.PostSel].Agent
		}
		sw.clampSelections()
		return true

	case k.Is("["):
		vis := sw.FilteredPosts()
		if len(vis) > 0 && sw.PostSel > 0 {
			sw.Follow = false
			sw.PostSel--
		}
		return true

	case k.Is("]"):
		vis := sw.FilteredPosts()
		if len(vis) > 0 && sw.PostSel+1 < len(vis) {
			sw.PostSel++
			if sw.PostSel == len(vis)-1 {
				sw.Follow = true
			}
		}
		return true

	case k.Is("down"), k.Is("j"):
		if sw.FocusPane == 0 {
			if len(sw.Members) > 0 {
				sw.RosterSel = min(len(sw.Members)-1, sw.RosterSel+1)
			}
		} else {
			vis := sw.FilteredPosts()
			if len(vis) > 0 && sw.PostSel+1 < len(vis) {
				sw.PostSel++
				if sw.PostSel == len(vis)-1 {
					sw.Follow = true
				}
			}
		}
		return true

	case k.Is("up"), k.Is("k"):
		if sw.FocusPane == 0 {
			if len(sw.Members) > 0 {
				sw.RosterSel = max(0, sw.RosterSel-1)
			}
		} else {
			vis := sw.FilteredPosts()
			if len(vis) > 0 && sw.PostSel > 0 {
				sw.Follow = false
				sw.PostSel--
			}
		}
		return true

	case k.Text == "g" && !k.Ctrl && !k.Alt && !k.Meta:
		if sw.FocusPane == 0 {
			sw.RosterSel = 0
		} else {
			sw.Follow = false
			sw.PostSel = 0
		}
		return true

	case k.Text == "G" && !k.Ctrl && !k.Alt && !k.Meta:
		if sw.FocusPane == 0 && len(sw.Members) > 0 {
			sw.RosterSel = len(sw.Members) - 1
		} else if vis := sw.FilteredPosts(); len(vis) > 0 {
			sw.Follow = true
			sw.PostSel = len(vis) - 1
		}
		return true

	case k.Is("o"):
		var target SwarmMember
		if sw.FocusPane == 0 && sw.RosterSel >= 0 && sw.RosterSel < len(sw.Members) {
			target = sw.Members[sw.RosterSel]
		} else if vis := sw.FilteredPosts(); sw.PostSel >= 0 && sw.PostSel < len(vis) {
			author := vis[sw.PostSel].Agent
			for _, m := range sw.Members {
				if strings.EqualFold(m.Name, author) {
					target = m
					break
				}
			}
		}
		if target.ConversationID != "" && target.ConversationID != a.sessionID {
			sw.BoardOpen = false
			go a.JumpToSubagentSession(target.ConversationID, "@"+target.Name)
		} else if target.Name != "" {
			a.enqueueToastLocked(ui.ToneInfo, "@"+target.Name+" is the current session or has no separate transcript yet")
		}
		return true
	}
	return true
}

// buildSwarmStatusBarLocked builds the native `agy` live Swarm status row above
// the composer (`Swarm title · latest post · #N posts · Alt+S board · Alt+X dismiss`)
// plus compact `ui.Agent` rows for currently active swarm workers.
func (a *App) buildSwarmStatusBarLocked() []tern.Element {
	sw := &a.swarm
	if !sw.StatusRowVisible() {
		return nil
	}

	title := truncateSingleLine(firstNonEmptyStr(sw.Title, "Swarm"), 38)
	working := sw.WorkingCount()
	waiting := sw.WaitingCount()

	statusBadge := fmt.Sprintf("%d working · %d waiting", working, waiting)
	badgeTone := ui.ToneAccent
	if working == 0 && len(sw.Posts) > 0 {
		statusBadge = "settled · " + formatPostCount(len(sw.Posts))
		badgeTone = ui.ToneSuccess
	}

	latestSummary := "Waiting for coordinator brief…"
	if n := len(sw.Posts); n > 0 {
		last := sw.Posts[n-1]
		latestSummary = fmt.Sprintf("#%d @%s: %s", last.Seq, last.Agent, firstLineSummary(last.Text, 64))
	}

	var leadIcon tern.Element
	if working > 0 {
		leadIcon = ui.Spinner{Common: ui.Common{Key: "sp", Tone: ui.ToneAccent}, Style: ui.SpinnerDots}
	} else {
		leadIcon = ui.Icon{Common: ui.Common{Key: "ic", Tone: ui.ToneSuccess}, Name: ui.IconCheck}
	}

	var rowKids []tern.Element
	rowKids = append(rowKids,
		leadIcon,
		ui.Text{
			Common: ui.Common{
				Key:   "title",
				Role:  "tagy.swarm.title",
				Title: "Click to open the live Swarm Board (Alt+S)",
				OnClick: func(*tern.Action) {
					a.mu.Lock()
					a.swarm.BoardOpen = true
					a.mu.Unlock()
					a.requestRedraw()
				},
			},
			Wrap:  ui.WrapNone,
			Spans: []ui.Span{{T: title, S: "strong"}},
		},
		ui.Badge{Common: ui.Common{Key: "st", Tone: badgeTone}, Text: statusBadge},
		ui.Text{
			Common:   ui.Common{Key: "last", Grow: 1},
			Wrap:     ui.WrapNone,
			Truncate: ui.TruncateEnd,
			Spans:    []ui.Span{{T: latestSummary, S: "muted"}},
		},
	)

	if working > 0 {
		toggleLabel := fmt.Sprintf("%d workers", working)
		if working == 1 {
			toggleLabel = "1 worker"
		}
		toggleIcon := ui.IconName("chevron-right")
		if sw.WorkersExpanded {
			toggleIcon = "chevron-down"
		}
		rowKids = append(rowKids, ui.Button{
			Common: ui.Common{
				Key: "toggle_workers",
				OnClick: func(*tern.Action) {
					a.mu.Lock()
					a.swarm.WorkersExpanded = !a.swarm.WorkersExpanded
					a.mu.Unlock()
					a.requestRedraw()
				},
			},
			Icon:    toggleIcon,
			Text:    toggleLabel,
			Size:    ui.SizeSM,
			Variant: ui.ButtonQuiet,
			On:      sw.WorkersExpanded,
		})
	}

	rowKids = append(rowKids,
		ui.Button{
			Common: ui.Common{
				Key: "board",
				OnClick: func(*tern.Action) {
					a.mu.Lock()
					a.swarm.BoardOpen = true
					a.mu.Unlock()
					a.requestRedraw()
				},
			},
			Text:    "Board",
			Keys:    []string{"alt", "s"},
			Size:    ui.SizeSM,
			Variant: ui.ButtonDefault,
		},
		ui.Button{
			Common: ui.Common{
				Key:   "dismiss",
				Title: "Hide swarm status (Alt+X)",
				OnClick: func(*tern.Action) {
					a.mu.Lock()
					a.swarm.Hidden = true
					a.swarm.WorkersExpanded = false
					a.mu.Unlock()
					a.requestRedraw()
				},
			},
			Icon:    "x",
			Size:    ui.SizeSM,
			Variant: ui.ButtonQuiet,
		},
	)

	headerRow := ui.Row{
		Common:   ui.Common{Key: "swarm_status", Role: "agent.task"},
		Align:    ui.AlignCenter,
		Gap:      ui.GapSM,
		Children: rowKids,
	}

	nodes := []tern.Element{headerRow}
	if sw.WorkersExpanded && working > 0 {
		var workerRows []tern.Element
		for _, m := range sw.Members {
			if m.Role == "coordinator" || m.Status != "working" {
				continue
			}
			memberName := m.Name
			row := ui.Agent{
				Common: ui.Common{
					Key:  "ag_" + sanitizeKey(m.Name),
					Grow: 1,
					OnClick: func(*tern.Action) {
						a.mu.Lock()
						a.swarm.BoardOpen = true
						a.swarm.FilterMember = memberName
						a.swarm.clampSelections()
						a.mu.Unlock()
						a.requestRedraw()
					},
				},
				Name:   "@" + m.Name,
				Agent:  firstNonEmptyStr(m.WorkspaceMode, "worker"),
				Model:  compactSwarmModelBadge(m.Model),
				Task:   ui.T(firstNonEmptyStr(m.Task, m.LastPostLine, "Running on the board…")),
				Status: ui.AgentRunning,
			}
			workerRows = append(workerRows, row)
		}
		if len(workerRows) > 4 {
			nodes = append(nodes, ui.Row{
				Common: ui.Common{Key: "swm_scroll_wrap", Role: "tagy.dock.row"},
				Children: ui.Nodes(
					ui.Scroll{
						Common:   ui.Common{Key: "swm_scroll", Grow: 1, Max: &ui.Bounds{H: ui.Lines(8)}},
						Gap:      ui.GapXS,
						Children: workerRows,
					},
				),
			})
		} else {
			for wi, wr := range workerRows {
				nodes = append(nodes, ui.Row{
					Common:   ui.Common{Key: fmt.Sprintf("swm_%d", wi), Role: "agent.task"},
					Align:    ui.AlignCenter,
					Gap:      ui.GapSM,
					Children: ui.Nodes(wr),
				})
			}
		}
	}
	return nodes
}

// buildSwarmBoardOverlayLocked renders the full-screen native `/swarm board`
// (`Alt+S`) with 3-pane Roster / Posts / Message split and Overview threads tab.
func (a *App) buildSwarmBoardOverlayLocked() tern.Element {
	sw := &a.swarm
	title := firstNonEmptyStr(sw.Title, "Swarm Board")
	working := sw.WorkingCount()

	liveTone := ui.ToneSuccess
	liveText := "SETTLED"
	if working > 0 {
		liveTone = ui.ToneAccent
		liveText = fmt.Sprintf("LIVE · %d WORKING", working)
	} else if len(sw.Posts) == 0 && len(sw.Members) == 0 {
		liveTone = ui.ToneInfo
		liveText = "IDLE"
	}

	postCount := len(sw.Posts)
	var headEndKids []tern.Element
	if len(sw.Members) > 0 {
		faces := make([]ui.Face, 0, len(sw.Members))
		for _, m := range sw.Members {
			if m.Killed {
				continue
			}
			faces = append(faces, ui.Face{
				Text:    strings.ToUpper(m.Name),
				Seed:    m.Name,
				Variant: ui.AvatarSquare,
				Title:   fmt.Sprintf("@%s (%s)", m.Name, m.Status),
			})
		}
		if len(faces) > 0 {
			headEndKids = append(headEndKids, ui.Avatars{
				Common: ui.Common{Key: "faces"},
				Items:  faces,
				Max:    5,
				Size:   ui.SizeXS,
			})
		}
	}
	headEndKids = append(headEndKids,
		ui.Badge{Common: ui.Common{Key: "live", Tone: liveTone}, Text: liveText},
		ui.Badge{Common: ui.Common{Key: "cnt"}, Text: formatPostCount(postCount)},
		ui.Tabs{
			Common: ui.Common{
				Key: "tabs",
				OnSelect: func(ev *tern.Select) {
					a.mu.Lock()
					a.swarm.Tab = ev.Item
					a.mu.Unlock()
					a.requestRedraw()
				},
			},
			Variant: ui.TabsSegmented,
			Active:  firstNonEmptyStr(sw.Tab, "board"),
			Items: []ui.Tab{
				{ID: "board", Label: ui.T("Board")},
				{ID: "overview", Label: ui.T("Overview")},
			},
		},
	)
	headEnd := ui.Row{
		Common:   ui.Common{Key: "head_end"},
		Align:    ui.AlignCenter,
		Gap:      ui.GapSM,
		Children: headEndKids,
	}

	var body []tern.Element
	if len(sw.Members) == 0 && len(sw.Posts) == 0 {
		body = append(body, ui.Empty{
			CommonWithoutTitle: ui.CommonWithoutTitle{Key: "empty"},
			Title:              ui.T("No active swarm"),
			Text:               ui.T("Run `/swarm <task>` to coordinate parallel workers on a shared board."),
		})
	} else if sw.Tab == "overview" {
		body = append(body, a.buildSwarmOverviewTabLocked())
	} else {
		body = append(body, a.buildSwarmThreePaneBoardLocked())
	}

	var footKids []tern.Element
	footKids = append(footKids, ui.Button{
		Common: ui.Common{
			Key: "follow",
			OnClick: func(*tern.Action) {
				a.mu.Lock()
				a.swarm.Follow = !a.swarm.Follow
				if a.swarm.Follow {
					a.swarm.PostSel = max(0, len(a.swarm.FilteredPosts())-1)
				}
				a.mu.Unlock()
				a.requestRedraw()
			},
		},
		Text:    "Follow",
		Keys:    []string{"f"},
		Size:    ui.SizeSM,
		Variant: ui.ButtonDefault,
		On:      sw.Follow,
	})

	filterLabel := "Filter"
	if sw.FilterMember != "" {
		filterLabel = "@" + sw.FilterMember + " ×"
	}
	footKids = append(footKids, ui.Button{
		Common: ui.Common{
			Key: "filter",
			OnClick: func(*tern.Action) {
				a.mu.Lock()
				if a.swarm.FilterMember != "" {
					a.swarm.FilterMember = ""
				} else if a.swarm.RosterSel >= 0 && a.swarm.RosterSel < len(a.swarm.Members) {
					a.swarm.FilterMember = a.swarm.Members[a.swarm.RosterSel].Name
				}
				a.swarm.clampSelections()
				a.mu.Unlock()
				a.requestRedraw()
			},
		},
		Text:    filterLabel,
		Keys:    []string{"p"},
		Size:    ui.SizeSM,
		Variant: ui.ButtonDefault,
		On:      sw.FilterMember != "",
	})

	zoomLabel := "Zoom"
	if sw.Zoomed {
		zoomLabel = "Split"
	}
	footKids = append(footKids, ui.Button{
		Common: ui.Common{
			Key: "zoom",
			OnClick: func(*tern.Action) {
				a.mu.Lock()
				a.swarm.Zoomed = !a.swarm.Zoomed
				a.mu.Unlock()
				a.requestRedraw()
			},
		},
		Text:    zoomLabel,
		Keys:    []string{"z"},
		Size:    ui.SizeSM,
		Variant: ui.ButtonQuiet,
		On:      sw.Zoomed,
	})

	if nPerm := len(a.permQueue) + len(a.elicQueue); nPerm > 0 {
		footKids = append(footKids, ui.Badge{
			Common: ui.Common{Key: "ask_wait", Tone: ui.ToneWarning},
			Text:   fmt.Sprintf("%d waiting approval", nPerm),
		})
	}

	footKids = append(footKids, ui.Spacer{Common: ui.Common{Key: "sp", Grow: 1}})
	footKids = append(footKids, ui.Row{
		Common: ui.Common{Key: "hints", Role: "omp.overlay.hints"},
		Gap:    ui.GapSM,
		Align:  ui.AlignCenter,
		Children: ui.Nodes(
			ui.Row{Common: ui.Common{Key: "hv"}, Gap: ui.GapXS, Align: ui.AlignCenter, Children: ui.Nodes(
				ui.Kbd{Common: ui.Common{Key: "kv"}, Keys: []string{"1/2"}},
				ui.Text{Common: ui.Common{Key: "lv"}, Spans: []ui.Span{{T: "view", S: "muted"}}},
			)},
			ui.Row{Common: ui.Common{Key: "hp"}, Gap: ui.GapXS, Align: ui.AlignCenter, Children: ui.Nodes(
				ui.Kbd{Common: ui.Common{Key: "kt"}, Keys: []string{"tab"}},
				ui.Text{Common: ui.Common{Key: "lt"}, Spans: []ui.Span{{T: "pane", S: "muted"}}},
			)},
			ui.Row{Common: ui.Common{Key: "hm"}, Gap: ui.GapXS, Align: ui.AlignCenter, Children: ui.Nodes(
				ui.Kbd{Common: ui.Common{Key: "kj"}, Keys: []string{"j/k"}},
				ui.Text{Common: ui.Common{Key: "lj"}, Spans: []ui.Span{{T: "move", S: "muted"}}},
			)},
			ui.Row{Common: ui.Common{Key: "ho"}, Gap: ui.GapXS, Align: ui.AlignCenter, Children: ui.Nodes(
				ui.Kbd{Common: ui.Common{Key: "ko"}, Keys: []string{"o"}},
				ui.Text{Common: ui.Common{Key: "lo"}, Spans: []ui.Span{{T: "chat", S: "muted"}}},
			)},
		),
	})
	footKids = append(footKids, ui.Button{
		Common: ui.Common{
			Key: "close",
			OnClick: func(*tern.Action) {
				a.mu.Lock()
				a.swarm.BoardOpen = false
				a.mu.Unlock()
				a.requestRedraw()
			},
		},
		Text:    "Close",
		Keys:    []string{"q"},
		Size:    ui.SizeSM,
		Variant: ui.ButtonQuiet,
	})

	return ui.Overlay{
		Common:   ui.Common{Key: "swarm_board", Role: "tagy.swarm.modal"},
		Anchor:   ui.AnchorCenter,
		Size:     ui.SizeFull,
		Modal:    true,
		Icon:     ui.IconBranch,
		Head:     ui.Spans(ui.Span{T: title, S: "strong"}),
		End:      headEnd,
		Foot:     ui.Row{Common: ui.Common{Key: "foot", Role: "omp.actions"}, Align: ui.AlignCenter, Gap: ui.GapSM, Wrap: true, Children: footKids},
		Children: body,
	}
}

func (a *App) buildSwarmThreePaneBoardLocked() tern.Element {
	sw := &a.swarm
	rosterPane := a.buildSwarmRosterPaneLocked()
	postsPane := a.buildSwarmPostsPaneLocked()
	msgPane := a.buildSwarmMessagePaneLocked()

	if sw.Zoomed {
		switch sw.FocusPane {
		case 0:
			return rosterPane
		case 1:
			return postsPane
		default:
			return msgPane
		}
	}

	sizes := sw.SplitSizes
	if len(sizes) != 3 {
		sizes = []float64{0.26, 0.34, 0.40}
	}
	return ui.Split{
		Common: ui.Common{
			Key: "split",
			OnChange: func(ev *tern.Change) {
				if raw, ok := ev.Value.([]any); ok && len(raw) == 3 {
					var next []float64
					for _, x := range raw {
						if f, ok := x.(float64); ok {
							next = append(next, f)
						}
					}
					if len(next) == 3 {
						a.mu.Lock()
						a.swarm.SplitSizes = next
						a.mu.Unlock()
					}
				}
			},
		},
		Variant:  ui.SplitGutter,
		Dir:      ui.SplitRow,
		Sizes:    sizes,
		Min:      []ui.Extent{ui.Ch(24), ui.Ch(30), ui.Ch(36)},
		H:        ui.Frac(1),
		Children: ui.Nodes(rosterPane, postsPane, msgPane),
	}
}

func (a *App) buildSwarmRosterPaneLocked() tern.Element {
	sw := &a.swarm
	var rows []tern.Element
	for i, m := range sw.Members {
		stateGlyph := "○ waiting"
		icon := ui.IconName("clock")
		switch m.Status {
		case "working":
			stateGlyph = "● working"
			icon = ui.IconBolt
		case "killed":
			stateGlyph = "× retired"
			icon = "x-circle"
		}
		if m.Role == "coordinator" {
			icon = "sparkle"
		}
		detail := firstNonEmptyStr(m.Task, m.LastPostLine)
		if m.LastPostSeq > 0 && detail != "" {
			detail = fmt.Sprintf("#%d %s", m.LastPostSeq, detail)
		}
		if mdl := compactSwarmModelBadge(m.Model); mdl != "" {
			detail = joinNonEmptyStr(" · ", mdl, detail)
		}
		rows = append(rows, ui.Item{
			Common: ui.Common{Key: fmt.Sprintf("m%d", i)},
			Icon:   icon,
			Label:  ui.T("@" + m.Name),
			Detail: ui.T(truncateSingleLine(detail, 36)),
			Value:  ui.T(stateGlyph),
		})
	}

	pickMember := func(itemID string, toggleFilter bool) {
		if dot := strings.LastIndexByte(itemID, '.'); dot >= 0 {
			itemID = itemID[dot+1:]
		}
		var idx int
		if _, err := fmt.Sscanf(itemID, "m%d", &idx); err != nil {
			return
		}
		a.mu.Lock()
		if idx >= 0 && idx < len(a.swarm.Members) {
			a.swarm.FocusPane = 0
			a.swarm.RosterSel = idx
			if toggleFilter {
				nm := a.swarm.Members[idx].Name
				if strings.EqualFold(a.swarm.FilterMember, nm) {
					a.swarm.FilterMember = ""
				} else {
					a.swarm.FilterMember = nm
				}
				a.swarm.clampSelections()
			}
		}
		a.mu.Unlock()
		a.requestRedraw()
	}

	selectedID := ""
	if len(rows) > 0 {
		selectedID = fmt.Sprintf("layer.swarm_board.split.roster.list.m%d", sw.RosterSel)
		if sw.Zoomed {
			selectedID = fmt.Sprintf("layer.swarm_board.roster.list.m%d", sw.RosterSel)
		}
	}

	return ui.Card{
		Common:   ui.Common{Key: "roster"},
		Selected: sw.FocusPane == 0,
		Inset:    true,
		Head:     ui.Spans(ui.Span{T: fmt.Sprintf("Roster (%d)", len(sw.Members)), S: "strong"}),
		Children: ui.Nodes(
			ui.List{
				CommonWithoutMax: ui.CommonWithoutMax{
					Key:        "list",
					OnSelect:   func(ev *tern.Select) { pickMember(ev.Item, false) },
					OnActivate: func(ev *tern.Activate) { pickMember(ev.Item, true) },
				},
				Selected: selectedID,
				Empty:    ui.T("No members registered yet"),
				Children: rows,
			},
		),
	}
}

func (a *App) buildSwarmPostsPaneLocked() tern.Element {
	sw := &a.swarm
	vis := sw.FilteredPosts()
	var rows []tern.Element
	for i, p := range vis {
		targetStr := ""
		if len(p.Mentions) > 0 {
			targetStr = "→ @" + strings.Join(p.Mentions, ", @")
		}
		stamp := strings.TrimSpace(joinNonEmptyStr(" · ", targetStr, p.Time))
		summary := firstLineSummary(p.Text, 56)
		label := fmt.Sprintf("#%d @%s", p.Seq, p.Agent)
		icon := ui.IconName("message")
		if p.Done {
			icon = ui.IconCheck
		}
		rows = append(rows, ui.Item{
			Common: ui.Common{Key: fmt.Sprintf("p%d", i)},
			Icon:   icon,
			Label:  ui.T(label),
			Detail: ui.T(summary),
			Value:  ui.T(stamp),
		})
	}

	pickPost := func(itemID string) {
		if dot := strings.LastIndexByte(itemID, '.'); dot >= 0 {
			itemID = itemID[dot+1:]
		}
		var idx int
		if _, err := fmt.Sscanf(itemID, "p%d", &idx); err != nil {
			return
		}
		a.mu.Lock()
		visNow := a.swarm.FilteredPosts()
		if idx >= 0 && idx < len(visNow) {
			a.swarm.FocusPane = 1
			a.swarm.PostSel = idx
			a.swarm.Follow = idx == len(visNow)-1
		}
		a.mu.Unlock()
		a.requestRedraw()
	}

	headText := fmt.Sprintf("Board Feed (%d)", len(vis))
	if sw.FilterMember != "" {
		headText = fmt.Sprintf("Feed · @%s (%d/%d)", sw.FilterMember, len(vis), len(sw.Posts))
	}

	selectedID := ""
	if len(rows) > 0 {
		idx := max(0, min(sw.PostSel, len(rows)-1))
		selectedID = fmt.Sprintf("layer.swarm_board.split.posts.list.p%d", idx)
		if sw.Zoomed {
			selectedID = fmt.Sprintf("layer.swarm_board.posts.list.p%d", idx)
		}
	}

	return ui.Card{
		Common:   ui.Common{Key: "posts"},
		Selected: sw.FocusPane == 1,
		Inset:    true,
		Head:     ui.Spans(ui.Span{T: headText, S: "strong"}),
		Children: ui.Nodes(
			ui.List{
				CommonWithoutMax: ui.CommonWithoutMax{
					Key:        "list",
					OnSelect:   func(ev *tern.Select) { pickPost(ev.Item) },
					OnActivate: func(ev *tern.Activate) { pickPost(ev.Item) },
				},
				Selected: selectedID,
				Virtual:  len(rows) > 40,
				Empty:    ui.T("No posts match the current filter"),
				Children: rows,
			},
		),
	}
}

func (a *App) buildSwarmMessagePaneLocked() tern.Element {
	sw := &a.swarm
	vis := sw.FilteredPosts()
	if len(vis) == 0 {
		return ui.Card{
			Common:   ui.Common{Key: "message"},
			Selected: sw.FocusPane == 2,
			Head:     ui.Spans(ui.Span{T: "Message", S: "strong"}),
			Children: ui.Nodes(ui.Empty{
				CommonWithoutTitle: ui.CommonWithoutTitle{Key: "empty"},
				Variant:            ui.EmptyInline,
				Title:              ui.T("Select a post to read"),
				Text:               ui.T("Posts appear here with full Markdown and syntax highlighting."),
			}),
		}
	}

	idx := max(0, min(sw.PostSel, len(vis)-1))
	post := vis[idx]

	// Look up sender's conversation ID so user can jump into that worker's transcript.
	senderConvID := ""
	for _, m := range sw.Members {
		if strings.EqualFold(m.Name, post.Agent) {
			senderConvID = m.ConversationID
			break
		}
	}

	var msgChildren []tern.Element
	if len(post.Mentions) > 0 || post.Done {
		var chips []tern.Element
		for mi, ment := range post.Mentions {
			chips = append(chips, ui.Badge{
				Common: ui.Common{Key: fmt.Sprintf("m%d", mi), Tone: ui.ToneAccent},
				Text:   "@" + ment,
			})
		}
		if post.Done {
			chips = append(chips, ui.Badge{
				Common: ui.Common{Key: "done", Tone: ui.ToneSuccess},
				Text:   "done",
			})
		}
		msgChildren = append(msgChildren, ui.Row{
			Common:   ui.Common{Key: "chips"},
			Align:    ui.AlignCenter,
			Gap:      ui.GapXS,
			Wrap:     true,
			Children: chips,
		})
	}
	msgChildren = append(msgChildren, ui.Md{
		Common: ui.Common{
			Key:     "md",
			Actions: &ui.Actions{Menu: []ui.MenuEntry{ui.MenuAct("copy")}},
		},
		Cwd:  a.cwd,
		Text: post.Text,
	})

	var navBtns []tern.Element
	if senderConvID != "" && senderConvID != a.sessionID {
		cid := senderConvID
		agentLabel := "@" + post.Agent
		navBtns = append(navBtns, ui.Button{
			Common: ui.Common{
				Key: "open_chat",
				OnClick: func(*tern.Action) {
					a.mu.Lock()
					a.swarm.BoardOpen = false
					a.mu.Unlock()
					a.requestRedraw()
					go a.JumpToSubagentSession(cid, agentLabel)
				},
			},
			Text:    "Open " + agentLabel,
			Keys:    []string{"o"},
			Size:    ui.SizeSM,
			Variant: ui.ButtonQuiet,
		})
	}

	var prevDis, nextDis ui.Disabled
	if idx <= 0 {
		prevDis = ui.Off
	}
	if idx >= len(vis)-1 {
		nextDis = ui.Off
	}
	navBtns = append(navBtns, ui.Buttons{
		Common:  ui.Common{Key: "step"},
		Variant: ui.ButtonsJoined,
		Size:    ui.SizeSM,
		Label:   "Navigate posts",
		Children: ui.Nodes(
			ui.Button{
				Common: ui.Common{
					Key:   "prev",
					Title: "Previous post ([)",
					OnClick: func(*tern.Action) {
						a.mu.Lock()
						if a.swarm.PostSel > 0 {
							a.swarm.Follow = false
							a.swarm.PostSel--
						}
						a.mu.Unlock()
						a.requestRedraw()
					},
				},
				Text:     "‹",
				Keys:     []string{"["},
				Disabled: prevDis,
			},
			ui.Button{
				Common: ui.Common{
					Key:   "next",
					Title: "Next post (])",
					OnClick: func(*tern.Action) {
						a.mu.Lock()
						v := a.swarm.FilteredPosts()
						if a.swarm.PostSel+1 < len(v) {
							a.swarm.PostSel++
							a.swarm.Follow = a.swarm.PostSel == len(v)-1
						}
						a.mu.Unlock()
						a.requestRedraw()
					},
				},
				Text:     "›",
				Keys:     []string{"]"},
				Disabled: nextDis,
			},
		),
	})

	return ui.Card{
		Common:   ui.Common{Key: "message"},
		Selected: sw.FocusPane == 2,
		Head:     ui.Spans(ui.Span{T: fmt.Sprintf("Post #%d", post.Seq), S: "strong"}),
		End:      ui.Row{Common: ui.Common{Key: "nav"}, Gap: ui.GapXS, Align: ui.AlignCenter, Children: navBtns},
		Children: ui.Nodes(
			ui.Scroll{
				Common: ui.Common{Key: "body", Grow: 1},
				Children: ui.Nodes(
					ui.Message{
						CommonWithoutActions: ui.CommonWithoutActions{Key: "msg"},
						Variant:              ui.MessageFlat,
						Author:               "@" + post.Agent,
						Time:                 post.Time,
						Avatar: ui.Avatar{
							Common:  ui.Common{Key: "av"},
							Variant: ui.AvatarSquare,
							Text:    strings.ToUpper(post.Agent),
							Seed:    post.Agent,
							Size:    ui.SizeSM,
						},
						Children: msgChildren,
					},
				),
			},
		),
	}
}

func (a *App) buildSwarmOverviewTabLocked() tern.Element {
	sw := &a.swarm
	working := sw.WorkingCount()
	waiting := sw.WaitingCount()

	statsNode := ui.Stats{
		Common: ui.Common{Key: "stats"},
		Items: []ui.Stat{
			{Label: ui.T("Members"), Value: ui.T(fmt.Sprintf("%d", len(sw.Members)))},
			{Label: ui.T("Working"), Value: ui.T(fmt.Sprintf("%d", working)), Tone: ui.ToneAccent},
			{Label: ui.T("Standing By"), Value: ui.T(fmt.Sprintf("%d", waiting)), Tone: ui.ToneInfo},
			{Label: ui.T("Board Posts"), Value: ui.T(fmt.Sprintf("%d", len(sw.Posts))), Tone: ui.ToneSuccess},
		},
	}

	var sections []tern.Element
	sections = append(sections, statsNode)

	if sw.Plan.Goal.Title != "" || sw.Plan.Goal.Line != "" {
		sections = append(sections, ui.Card{
			Common: ui.Common{Key: "goal", Tone: ui.ToneAccent},
			Icon:   "sparkle",
			Head:   ui.Spans(ui.Span{T: firstNonEmptyStr(sw.Plan.Goal.Title, "Swarm Goal"), S: "strong"}),
			Children: ui.Nodes(
				ui.Text{Common: ui.Common{Key: "line"}, Text: sw.Plan.Goal.Line, Wrap: ui.WrapWord},
			),
		})
	}

	memberByName := make(map[string]SwarmMember, len(sw.Members))
	for _, m := range sw.Members {
		memberByName[m.Name] = m
	}

	if len(sw.Plan.Threads) > 0 {
		for ti, th := range sw.Plan.Threads {
			var workerNodes []tern.Element
			if th.Goal != "" {
				workerNodes = append(workerNodes, ui.Text{
					Common: ui.Common{Key: "g"},
					Spans:  []ui.Span{{T: th.Goal, S: "muted"}},
					Wrap:   ui.WrapWord,
				})
			}
			for wi, wName := range th.Tasks {
				mem, ok := memberByName[wName]
				st := ui.AgentPending
				mdl := ""
				taskDesc := sw.Plan.Tasks[wName]
				if ok {
					st = mapSwarmMemberAgentState(mem.Status)
					mdl = compactSwarmModelBadge(mem.Model)
					if taskDesc == "" {
						taskDesc = mem.Task
					}
				}
				workerNodes = append(workerNodes, ui.Agent{
					Common: ui.Common{Key: fmt.Sprintf("w%d", wi)},
					Name:   "@" + wName,
					Agent:  firstNonEmptyStr(mem.WorkspaceMode, "worker"),
					Model:  mdl,
					Task:   ui.T(firstNonEmptyStr(taskDesc, mem.LastPostLine)),
					Status: st,
				})
			}
			sections = append(sections, ui.Card{
				Common:   ui.Common{Key: fmt.Sprintf("th%d", ti)},
				Icon:     ui.IconBranch,
				Head:     ui.Spans(ui.Span{T: th.Title, S: "strong"}),
				Meta:     ui.Spans(ui.Span{T: fmt.Sprintf("%d workers", len(th.Tasks)), S: "dim mono"}),
				Children: workerNodes,
			})
		}
	} else {
		var rows []tern.Element
		for i, m := range sw.Members {
			rows = append(rows, ui.Agent{
				Common: ui.Common{Key: fmt.Sprintf("m%d", i)},
				Name:   "@" + m.Name,
				Agent:  m.Role,
				Model:  compactSwarmModelBadge(m.Model),
				Task:   ui.T(firstNonEmptyStr(m.Task, m.LastPostLine, "On the board")),
				Status: mapSwarmMemberAgentState(m.Status),
			})
		}
		sections = append(sections, ui.Card{
			Common:   ui.Common{Key: "all_members"},
			Head:     ui.Spans(ui.Span{T: "Swarm Roster", S: "strong"}),
			Children: rows,
		})
	}

	return ui.Scroll{
		Common:   ui.Common{Key: "ov_scroll"},
		Gap:      ui.GapMD,
		Children: sections,
	}
}

func mapSwarmMemberAgentState(status string) ui.AgentState {
	switch status {
	case "working":
		return ui.AgentRunning
	case "killed":
		return ui.AgentDone
	default:
		return ui.AgentParked
	}
}

func formatPostCount(n int) string {
	if n == 1 {
		return "1 post"
	}
	return fmt.Sprintf("%d posts", n)
}
