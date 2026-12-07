package ui

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/XYZ1024-alt/tern-agy/internal/pathutil"
)

const (
	swarmTranscriptTailBytes   = 96 * 1024
	swarmMaxRecentSteps        = 14
	swarmMaxRecentSwarms       = 8
	swarmMaxMentionSuggestions = 6
)

// SwarmTab identifies the top-level view inside the Swarm workspace overlay.
const (
	SwarmTabOverview = "overview"
	SwarmTabBoard    = "board"
	SwarmTabAgents   = "agents"
)

// SwarmPostFilter filters the live Board stream by message category.
const (
	SwarmFilterAll     = "all"
	SwarmFilterUpdates = "updates"
	SwarmFilterBriefs  = "briefs"
	SwarmFilterDone    = "done"
)

// SwarmMember represents one agent in `.system_generated/swarm/members.json`.
type SwarmMember struct {
	Name           string
	ConversationID string
	Role           string // "coordinator" or "worker"
	Status         string // "working", "waiting", "stopped", "killed"
	Phase          string
	WakeMode       string
	Model          string
	WorkspaceMode  string // "inherit", "share", "branch"
	WorkspacePath  string
	Task           string
	WaitSince      int
	LastReadSeq    int
	LastNudgedSeq  int
	LastPostSeq    int
	LastPostTime   string
	LastPostLine   string
	PostCount      int
	UnreadCount    int
	HasDonePost    bool
	HasBlocker     bool
	Killed         bool
}

// SwarmScreenshot represents a screenshot flagged on the board via
// `Screenshot: <absolute path> | <caption>`.
type SwarmScreenshot struct {
	ID       string
	Seq      int
	Agent    string
	Time     string
	Path     string
	Caption  string
	BlobID   string
	Width    int
	Height   int
	MimeType string
}

// SwarmPost represents one message in `.system_generated/swarm/board.jsonl`.
type SwarmPost struct {
	Seq         int
	Agent       string
	Kind        string // "brief" or ""
	Text        string
	DisplayText string
	Time        string
	FullTime    string
	Mentions    []string
	Screenshots []SwarmScreenshot
	Done        bool
	Blocked     bool
	LineCount   int
}

// SwarmThread represents one outcome-oriented group in `.system_generated/swarm/plan.json`.
type SwarmThread struct {
	ID    string   `json:"id"`
	Title string   `json:"title"`
	Goal  string   `json:"goal"`
	Tasks []string `json:"tasks"`
}

// SwarmPlan represents `.system_generated/swarm/plan.json`.
type SwarmPlan struct {
	Goal struct {
		Title string `json:"title"`
		Line  string `json:"line"`
	} `json:"goal"`
	Tasks   map[string]string `json:"tasks"`
	Threads []SwarmThread     `json:"threads"`
}

// SwarmThreadSummary captures computed live progress for a workstream thread.
type SwarmThreadSummary struct {
	Thread       SwarmThread
	Members      []SwarmMember
	WorkingCount int
	WaitingCount int
	DoneCount    int
	TotalCount   int
	Progress     float64
	HasBlocker   bool
	LatestTime   string
}

// WorkerTraceStep is one recent tool call or model step parsed from a worker's
// `.system_generated/logs/transcript.jsonl` tail.
type WorkerTraceStep struct {
	ID      string
	StepIdx int
	Tool    string
	Target  string
	Detail  string
	Status  string // "running", "done", "error"
	Time    string
}

// WorkerActivity holds live telemetry tailed from a worker's `transcript.jsonl`.
type WorkerActivity struct {
	ConversationID string
	Steps          int
	ContextTokens  int64
	OutputTokens   int64
	CurrentTool    string
	CurrentTarget  string
	CurrentRunning bool
	LastModel      string
	LastActiveAt   string
	LastReply      string
	RecentSteps    []WorkerTraceStep
}

// RecentSwarmSummary describes a discovered local swarm on disk for quick preview
// or switching when the current conversation has no active swarm.
type RecentSwarmSummary struct {
	SessionID    string
	Title        string
	GoalTitle    string
	WorkingCount int
	ActiveCount  int
	TotalMembers int
	PostCount    int
	UpdatedAt    time.Time
}

type fileStamp struct {
	size    int64
	modNano int64
}

// SwarmState holds the live state, disk sync caches, and workspace UI cursors
// for the Swarm Dock strip and the full-screen Swarm Workspace overlay.
type SwarmState struct {
	Active    bool
	SwarmID   string
	Title     string
	CreatedAt time.Time
	Members   []SwarmMember
	Posts     []SwarmPost
	Plan      SwarmPlan
	LatestSeq int

	// Derived views computed on sync:
	Screenshots []SwarmScreenshot
	Attention   []SwarmPost

	// Dock state (`Alt+X` hides/restores):
	Hidden          bool
	WorkersExpanded bool

	// Full-screen workspace (`Alt+S` / `/swarm board`) UI state:
	BoardOpen             bool
	Tab                   string // SwarmTabOverview | SwarmTabBoard | SwarmTabAgents
	TabChosenByUser       bool
	RosterCollapsed       bool
	ShowRetiredRoster     bool
	Follow                bool
	FilterMember          string
	FilterKind            string // SwarmFilterAll | SwarmFilterUpdates | SwarmFilterBriefs | SwarmFilterDone
	SearchBuf             Composer
	SearchLastNativeEdit  time.Time
	SearchFocused         bool
	ReplyBuf              Composer
	ReplyLastNativeEdit   time.Time
	ReplyFocused          bool
	ReplyMentionItems     []SwarmMember
	ReplyMentionSel       int
	ReplyMentionDismissed bool
	SelectedAgent         string
	HighlightSeq          int
	ExpandedPosts         map[int]bool
	LightboxIndex         int // -1 when closed
	SplitSizes            []float64
	AgentSplitSizes       []float64

	// Active workspace directory allowed alongside brainRoots for board screenshots:
	WorkspaceDir string

	// Optional external swarm preview when inspecting a swarm from another session:
	InspectSessionID string
	RecentSwarms     []RecentSwarmSummary

	// Worker live transcript tail cache keyed by conversation ID:
	WorkerActivities  map[string]*WorkerActivity
	transcriptStamps  map[string]fileStamp
	screenshotBlobs   map[string]string
	watchedSessionID  string
	watchedDir        string
	metaStamp         fileStamp
	membersStamp      fileStamp
	boardStamp        fileStamp
	planStamp         fileStamp
	recentScannedAt   time.Time
	lastObservedTitle string
}

func newSwarmState() SwarmState {
	return SwarmState{
		Tab:              SwarmTabOverview,
		Follow:           true,
		FilterKind:       SwarmFilterAll,
		LightboxIndex:    -1,
		SplitSizes:       []float64{0.25, 0.75},
		AgentSplitSizes:  []float64{0.34, 0.66},
		ExpandedPosts:    make(map[int]bool),
		WorkerActivities: make(map[string]*WorkerActivity),
		transcriptStamps: make(map[string]fileStamp),
		screenshotBlobs:  make(map[string]string),
	}
}

// Reset clears active swarm data while keeping a clean initialized state.
func (s *SwarmState) Reset() {
	ws := s.WorkspaceDir
	*s = newSwarmState()
	s.WorkspaceDir = ws
}

// SearchQuery returns the current board search text.
func (s *SwarmState) SearchQuery() string {
	return s.SearchBuf.String()
}

// SetSearchQuery replaces the board search buffer with single-line text.
func (s *SwarmState) SetSearchQuery(q string) {
	s.SearchBuf.Set(singleLineSanitize(q))
}

// ClearSearchQuery clears the board search buffer.
func (s *SwarmState) ClearSearchQuery() {
	s.SearchBuf.Reset()
}

// ReplyDraft returns the current Quick Reply draft text.
func (s *SwarmState) ReplyDraft() string {
	return s.ReplyBuf.String()
}

// SetReplyDraft replaces the Quick Reply draft with single-line text.
func (s *SwarmState) SetReplyDraft(draft string) {
	s.ReplyBuf.Set(singleLineSanitize(draft))
	s.ReplyMentionDismissed = false
	s.CloseReplyMentions()
}

// ClearReplyDraft clears the Quick Reply draft and closes any active mention popup.
func (s *SwarmState) ClearReplyDraft() {
	s.ReplyBuf.Reset()
	s.ReplyMentionDismissed = false
	s.CloseReplyMentions()
}

// ReplyMentionsOpen reports whether the Quick Reply @worker completion list is visible.
func (s *SwarmState) ReplyMentionsOpen() bool {
	return len(s.ReplyMentionItems) > 0
}

// CloseReplyMentions clears the active Quick Reply @worker completion list.
func (s *SwarmState) CloseReplyMentions() {
	s.ReplyMentionItems = nil
	s.ReplyMentionSel = 0
}

// RefreshReplyMentions updates active swarm member completions for the `@...`
// token immediately preceding the Quick Reply caret.
func (s *SwarmState) RefreshReplyMentions() {
	if !s.ReplyFocused || s.ReplyMentionDismissed {
		s.CloseReplyMentions()
		return
	}
	tok, _ := s.ReplyBuf.ActiveToken()
	if !strings.HasPrefix(tok, "@") || strings.ContainsAny(tok, "/\\.") {
		s.CloseReplyMentions()
		return
	}
	prefix := strings.ToLower(strings.TrimPrefix(tok, "@"))

	var prevSelected string
	if s.ReplyMentionSel >= 0 && s.ReplyMentionSel < len(s.ReplyMentionItems) {
		prevSelected = s.ReplyMentionItems[s.ReplyMentionSel].Name
	}

	var prefixHits, subHits []SwarmMember
	for _, m := range s.Members {
		if m.Killed || strings.TrimSpace(m.Name) == "" {
			continue
		}
		lower := strings.ToLower(m.Name)
		switch {
		case prefix == "" || strings.HasPrefix(lower, prefix):
			prefixHits = append(prefixHits, m)
		case strings.Contains(lower, prefix):
			subHits = append(subHits, m)
		}
	}

	matches := append(prefixHits, subHits...)
	if len(matches) > swarmMaxMentionSuggestions {
		matches = matches[:swarmMaxMentionSuggestions]
	}
	if len(matches) == 0 {
		s.CloseReplyMentions()
		return
	}

	s.ReplyMentionItems = matches
	s.ReplyMentionSel = 0
	if prevSelected != "" {
		for i, m := range matches {
			if strings.EqualFold(m.Name, prevSelected) {
				s.ReplyMentionSel = i
				break
			}
		}
	}
}

// AcceptReplyMentionName replaces the active `@...` token in ReplyBuf with `@<name> `.
func (s *SwarmState) AcceptReplyMentionName(name string) bool {
	name = strings.TrimSpace(name)
	if name == "" {
		return false
	}
	s.ReplyBuf.ReplaceActiveToken("@" + name + " ")
	s.CloseReplyMentions()
	s.ReplyMentionDismissed = false
	return true
}

// AcceptReplyMention inserts `@<name> ` for the selected mention candidate into ReplyBuf.
func (s *SwarmState) AcceptReplyMention() bool {
	if len(s.ReplyMentionItems) == 0 {
		return false
	}
	idx := max(0, min(s.ReplyMentionSel, len(s.ReplyMentionItems)-1))
	return s.AcceptReplyMentionName(s.ReplyMentionItems[idx].Name)
}

// SetWorkspaceDir sets the active workspace directory permitted alongside
// brainRoots when resolving `Screenshot:` entries from the board.
func (s *SwarmState) SetWorkspaceDir(dir string) {
	clean := strings.TrimSpace(dir)
	if clean != "" {
		clean = filepath.Clean(clean)
	}
	if s.WorkspaceDir != clean {
		s.WorkspaceDir = clean
		s.boardStamp = fileStamp{}
	}
}

// SyncFromDiskWithWorkspace updates WorkspaceDir and syncs swarm files from disk.
func (s *SwarmState) SyncFromDiskWithWorkspace(sessionID, homeDir string, extraBrainRoots []string, workspaceDir string) bool {
	s.SetWorkspaceDir(workspaceDir)
	return s.SyncFromDisk(sessionID, homeDir, extraBrainRoots)
}

// EffectiveSessionID returns the swarm session currently being tracked (either
// an explicitly inspected external swarm or the active conversation ID).
func (s *SwarmState) EffectiveSessionID(currentSessionID string) string {
	if s.InspectSessionID != "" {
		return s.InspectSessionID
	}
	return strings.TrimSpace(currentSessionID)
}

// StatusRowVisible reports whether the compact Swarm Dock bar should render.
func (s *SwarmState) StatusRowVisible() bool {
	return s.Active && !s.Hidden
}

// WorkingCount returns the number of active non-coordinator workers currently running.
func (s *SwarmState) WorkingCount() int {
	n := 0
	for _, m := range s.Members {
		if m.Role != "coordinator" && m.Status == "working" {
			n++
		}
	}
	return n
}

// WaitingCount returns the number of active non-coordinator workers waiting on mentions.
func (s *SwarmState) WaitingCount() int {
	n := 0
	for _, m := range s.Members {
		if m.Role != "coordinator" && m.Status == "waiting" {
			n++
		}
	}
	return n
}

// ActiveWorkerCount returns the total non-killed non-coordinator worker count.
func (s *SwarmState) ActiveWorkerCount() int {
	n := 0
	for _, m := range s.Members {
		if m.Role != "coordinator" && !m.Killed {
			n++
		}
	}
	return n
}

// RetiredCount returns the number of retired/killed workers.
func (s *SwarmState) RetiredCount() int {
	n := 0
	for _, m := range s.Members {
		if m.Killed {
			n++
		}
	}
	return n
}

// DoneWorkerCount returns how many non-coordinator workers have completed their work.
func (s *SwarmState) DoneWorkerCount() int {
	n := 0
	for _, m := range s.Members {
		if m.Role != "coordinator" && (m.Killed || m.HasDonePost) {
			n++
		}
	}
	return n
}

// EffectiveTitle resolves the best display title for the active swarm.
func (s *SwarmState) EffectiveTitle() string {
	return firstNonEmptyStr(s.Title, s.Plan.Goal.Title, "Swarm Workspace")
}

// MemberByName finds a member case-insensitively.
func (s *SwarmState) MemberByName(name string) (SwarmMember, bool) {
	for _, m := range s.Members {
		if strings.EqualFold(m.Name, name) {
			return m, true
		}
	}
	return SwarmMember{}, false
}

// FilteredPosts returns board posts matching the active member, kind, and search filters.
func (s *SwarmState) FilteredPosts() []SwarmPost {
	memberFilter := strings.ToLower(strings.TrimSpace(s.FilterMember))
	query := strings.ToLower(strings.TrimSpace(s.SearchBuf.String()))
	kindFilter := s.FilterKind
	if kindFilter == "" {
		kindFilter = SwarmFilterAll
	}

	out := make([]SwarmPost, 0, len(s.Posts))
	for _, p := range s.Posts {
		switch kindFilter {
		case SwarmFilterUpdates:
			if strings.EqualFold(p.Kind, "brief") {
				continue
			}
		case SwarmFilterBriefs:
			if !strings.EqualFold(p.Kind, "brief") {
				continue
			}
		case SwarmFilterDone:
			if !p.Done {
				continue
			}
		}

		if memberFilter != "" {
			matched := strings.EqualFold(p.Agent, memberFilter)
			if !matched {
				for _, m := range p.Mentions {
					if strings.EqualFold(m, memberFilter) || strings.EqualFold(m, "all") {
						matched = true
						break
					}
				}
			}
			if !matched {
				continue
			}
		}

		if query != "" {
			if !strings.Contains(strings.ToLower(p.Agent), query) &&
				!strings.Contains(strings.ToLower(p.Text), query) &&
				!strings.Contains(fmt.Sprintf("#%d", p.Seq), query) {
				continue
			}
		}

		out = append(out, p)
	}
	return out
}

// LatestUpdatePost returns the most recent non-brief post (falling back to the latest post).
func (s *SwarmState) LatestUpdatePost() (SwarmPost, bool) {
	for i := len(s.Posts) - 1; i >= 0; i-- {
		if !strings.EqualFold(s.Posts[i].Kind, "brief") {
			return s.Posts[i], true
		}
	}
	if len(s.Posts) > 0 {
		return s.Posts[len(s.Posts)-1], true
	}
	return SwarmPost{}, false
}

// ThreadSummaries computes live progress metrics for each configured workstream thread.
func (s *SwarmState) ThreadSummaries() ([]SwarmThreadSummary, []SwarmMember) {
	byName := make(map[string]SwarmMember, len(s.Members))
	for _, m := range s.Members {
		byName[strings.ToLower(m.Name)] = m
	}

	assigned := make(map[string]bool, len(s.Members))
	summaries := make([]SwarmThreadSummary, 0, len(s.Plan.Threads))

	for _, th := range s.Plan.Threads {
		sum := SwarmThreadSummary{Thread: th}
		for _, taskMember := range th.Tasks {
			key := strings.ToLower(strings.TrimSpace(taskMember))
			if key == "" {
				continue
			}
			assigned[key] = true
			m, ok := byName[key]
			if !ok {
				m = SwarmMember{
					Name:   taskMember,
					Role:   "worker",
					Status: "waiting",
					Task:   s.Plan.Tasks[taskMember],
				}
			}
			sum.Members = append(sum.Members, m)
			sum.TotalCount++
			switch m.Status {
			case "working":
				sum.WorkingCount++
			case "waiting":
				sum.WaitingCount++
			}
			if m.Killed || m.HasDonePost {
				sum.DoneCount++
			}
			if m.HasBlocker {
				sum.HasBlocker = true
			}
			if m.LastPostTime > sum.LatestTime {
				sum.LatestTime = m.LastPostTime
			}
		}
		if sum.TotalCount > 0 {
			sum.Progress = float64(sum.DoneCount) / float64(sum.TotalCount)
		}
		summaries = append(summaries, sum)
	}

	var unassigned []SwarmMember
	for _, m := range s.Members {
		if !assigned[strings.ToLower(m.Name)] {
			unassigned = append(unassigned, m)
		}
	}
	return summaries, unassigned
}

// ObserveToolCall captures live `swarm` tool invocations from ACP immediately,
// before disk files settle or in pure in-memory sessions.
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
		if s.CreatedAt.IsZero() {
			s.CreatedAt = time.Now()
		}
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
			s.upsertLiveMember(nm, "worker", "working", model, wsMode, truncateSingleLine(brief, 110))
		}
		if len(s.Members) > 0 && !s.hasMember("coordinator") {
			s.upsertLiveMember("coordinator", "coordinator", "working", model, "inherit", "Coordinates the swarm")
		}
		if s.watchedDir == "" && brief != "" {
			s.LatestSeq++
			mentions := make([]string, len(names))
			copy(mentions, names)
			txt := fmt.Sprintf("@%s %s", strings.Join(names, " @"), brief)
			s.Posts = append(s.Posts, buildSwarmPost(s.LatestSeq, "coordinator", "brief", txt, time.Now().Format("15:04:05"), nil, ""))
		}
		s.reconcileDerivedFields()

	case "kill":
		if nm, ok := stringArg(args, "name"); ok {
			for i := range s.Members {
				if strings.EqualFold(s.Members[i].Name, nm) {
					s.Members[i].Status = "killed"
					s.Members[i].Killed = true
				}
			}
			s.reconcileDerivedFields()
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
// whenever any of `swarm.json`, `members.json`, `board.jsonl`, or `plan.json` has changed.
func (s *SwarmState) SyncFromDisk(sessionID, homeDir string, extraBrainRoots []string) bool {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return false
	}
	roots := resolveBrainRoots(homeDir, extraBrainRoots)
	dir := ""
	if s.watchedSessionID == sid && s.watchedDir != "" {
		if info, err := os.Stat(s.watchedDir); err == nil && info.IsDir() {
			dir = s.watchedDir
		}
	}
	if dir == "" {
		dir = locateSwarmDir(sid, roots)
	}
	if dir == "" {
		return false
	}

	changed := false
	if s.watchedDir != dir || s.watchedSessionID != sid {
		s.watchedSessionID = sid
		s.watchedDir = dir
		s.metaStamp = fileStamp{}
		s.membersStamp = fileStamp{}
		s.boardStamp = fileStamp{}
		s.planStamp = fileStamp{}
		s.Members = nil
		s.Posts = nil
		s.Plan = SwarmPlan{}
		s.Title = ""
		s.SwarmID = ""
		s.CreatedAt = time.Time{}
		s.LatestSeq = 0
		s.Screenshots = nil
		s.Attention = nil
		clear(s.WorkerActivities)
		clear(s.transcriptStamps)
		changed = true
	}

	metaPath := filepath.Join(dir, "swarm.json")
	if st, ok := statStamp(metaPath); ok && st != s.metaStamp {
		if swarmID, createdAt, err := readSwarmMetaJSON(metaPath); err == nil {
			if swarmID != "" {
				s.SwarmID = swarmID
			}
			if !createdAt.IsZero() {
				s.CreatedAt = createdAt
			}
			s.metaStamp = st
			changed = true
		}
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

	boardPath := filepath.Join(dir, "board.jsonl")
	if st, ok := statStamp(boardPath); ok && st != s.boardStamp {
		if posts, err := readBoardJSONL(boardPath, roots, s.WorkspaceDir); err == nil {
			s.Posts = posts
			s.boardStamp = st
			if len(posts) > 0 {
				s.LatestSeq = posts[len(posts)-1].Seq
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

// SyncWorkerTranscripts refreshes tail telemetry from `.system_generated/logs/transcript.jsonl`
// for active workers and the currently selected worker. Returns true if any activity changed.
func (s *SwarmState) SyncWorkerTranscripts(homeDir string, extraBrainRoots []string, includeAllActive bool) bool {
	if len(s.Members) == 0 {
		return false
	}
	if s.WorkerActivities == nil {
		s.WorkerActivities = make(map[string]*WorkerActivity)
	}
	if s.transcriptStamps == nil {
		s.transcriptStamps = make(map[string]fileStamp)
	}
	roots := resolveBrainRoots(homeDir, extraBrainRoots)
	changed := false

	for _, m := range s.Members {
		cid := strings.TrimSpace(m.ConversationID)
		if cid == "" {
			continue
		}
		isSelected := strings.EqualFold(m.Name, s.SelectedAgent)
		if !isSelected && (!includeAllActive || m.Killed) {
			continue
		}
		transcriptPath := locateTranscriptFile(cid, roots)
		if transcriptPath == "" {
			continue
		}
		st, ok := statStamp(transcriptPath)
		if !ok || st == s.transcriptStamps[cid] {
			continue
		}
		act, err := readWorkerTranscriptTail(transcriptPath, cid)
		if err != nil {
			continue
		}
		s.WorkerActivities[cid] = act
		s.transcriptStamps[cid] = st
		changed = true
	}
	return changed
}

// reconcileDerivedFields enriches members, screenshots, attention items, and smart defaults.
func (s *SwarmState) reconcileDerivedFields() {
	if s.Title == "" && s.Plan.Goal.Title != "" {
		s.Title = s.Plan.Goal.Title
	}
	if s.ExpandedPosts == nil {
		s.ExpandedPosts = make(map[int]bool)
	}
	if s.screenshotBlobs == nil {
		s.screenshotBlobs = make(map[string]string)
	}

	lastPostByAgent := make(map[string]SwarmPost, len(s.Members))
	lastNonBriefByAgent := make(map[string]SwarmPost, len(s.Members))
	postCountByAgent := make(map[string]int, len(s.Members))
	lastMentionSeq := make(map[string]int, len(s.Members))
	unreadByAgent := make(map[string]int, len(s.Members))
	memberReadSeq := make(map[string]int, len(s.Members))
	for _, m := range s.Members {
		memberReadSeq[strings.ToLower(m.Name)] = m.LastReadSeq
	}

	var allShots []SwarmScreenshot
	var attention []SwarmPost

	for pi := range s.Posts {
		p := &s.Posts[pi]
		key := strings.ToLower(p.Agent)
		lastPostByAgent[key] = *p
		postCountByAgent[key]++
		if !strings.EqualFold(p.Kind, "brief") {
			lastNonBriefByAgent[key] = *p
		}

		for si := range p.Screenshots {
			sh := &p.Screenshots[si]
			if blob := s.screenshotBlobs[sh.Path]; blob != "" {
				sh.BlobID = blob
			}
			allShots = append(allShots, *sh)
		}

		for _, m := range p.Mentions {
			mk := strings.ToLower(m)
			if mk == "all" {
				for _, mem := range s.Members {
					memKey := strings.ToLower(mem.Name)
					if memKey != key {
						lastMentionSeq[memKey] = p.Seq
						if p.Seq > memberReadSeq[memKey] && memberReadSeq[memKey] > 0 {
							unreadByAgent[memKey]++
						}
					}
				}
			} else {
				lastMentionSeq[mk] = p.Seq
				if p.Seq > memberReadSeq[mk] && memberReadSeq[mk] > 0 {
					unreadByAgent[mk]++
				}
			}
		}

		if p.Blocked && !strings.EqualFold(p.Kind, "brief") {
			attention = append(attention, *p)
		}
	}

	// Keep at most the latest 3 attention alerts in reverse chronological order.
	if len(attention) > 3 {
		attention = attention[len(attention)-3:]
	}
	slices.Reverse(attention)
	s.Attention = attention
	s.Screenshots = allShots
	if s.LightboxIndex >= len(s.Screenshots) {
		s.LightboxIndex = -1
	}

	for i := range s.Members {
		m := &s.Members[i]
		key := strings.ToLower(m.Name)
		m.PostCount = postCountByAgent[key]
		m.UnreadCount = unreadByAgent[key]
		if task, ok := s.Plan.Tasks[m.Name]; ok && task != "" {
			m.Task = task
		}
		if lp, ok := lastPostByAgent[key]; ok {
			m.LastPostSeq = lp.Seq
			m.LastPostTime = lp.Time
			m.LastPostLine = firstLineSummary(lp.DisplayText, 92)
			if m.Task == "" {
				m.Task = m.LastPostLine
			}
		}
		if nb, ok := lastNonBriefByAgent[key]; ok {
			m.HasDonePost = nb.Done
			m.HasBlocker = nb.Blocked && !nb.Done
		} else {
			m.HasDonePost = false
			m.HasBlocker = false
		}
		// If a waiting member has unread mentions newer than `LastReadSeq`, treat as waking/working.
		if !m.Killed && m.Status == "waiting" {
			if mentSeq := lastMentionSeq[key]; mentSeq > m.LastReadSeq && m.LastReadSeq > 0 {
				m.Status = "working"
			}
		}
	}

	s.sortMembers()
	s.ensureValidSelection()

	// Smart default tab: if the user hasn't picked a tab yet, open Overview when
	// a structured plan or screenshots exist, else Board when posts exist.
	if !s.TabChosenByUser {
		if len(s.Plan.Threads) > 0 || s.Plan.Goal.Title != "" || len(s.Screenshots) > 0 {
			s.Tab = SwarmTabOverview
		} else if len(s.Posts) > 0 {
			s.Tab = SwarmTabBoard
		} else {
			s.Tab = SwarmTabOverview
		}
	}
}

func (s *SwarmState) sortMembers() {
	rank := func(m SwarmMember) int {
		if m.Role == "coordinator" || strings.EqualFold(m.Name, "coordinator") {
			return 0
		}
		switch m.Status {
		case "working":
			return 1
		case "waiting":
			return 2
		case "stopped":
			return 3
		default:
			return 4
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

func (s *SwarmState) ensureValidSelection() {
	if len(s.Members) == 0 {
		s.SelectedAgent = ""
		return
	}
	if s.SelectedAgent != "" {
		if _, ok := s.MemberByName(s.SelectedAgent); ok {
			return
		}
	}
	// Prefer first active non-coordinator worker, else first member.
	for _, m := range s.Members {
		if m.Role != "coordinator" && !m.Killed {
			s.SelectedAgent = m.Name
			return
		}
	}
	s.SelectedAgent = s.Members[0].Name
}

// pollSwarmUnlocked runs a fast lock-free stat check against swarm files (and
// worker transcripts when the Swarm workspace is open) and only acquires `a.mu`
// when changes are detected.
func (a *App) pollSwarmUnlocked() bool {
	a.mu.Lock()
	effSID := a.swarm.EffectiveSessionID(a.sessionID)
	homeDir := a.opts.HomeDir
	roots := slices.Clone(a.opts.BrainRoots)
	boardOpen := a.swarm.BoardOpen
	prevSession := a.swarm.watchedSessionID
	prevDir := a.swarm.watchedDir
	metaSt := a.swarm.metaStamp
	planSt := a.swarm.planStamp
	boardSt := a.swarm.boardStamp
	memSt := a.swarm.membersStamp
	a.mu.Unlock()

	if effSID == "" {
		return false
	}

	brainRoots := resolveBrainRoots(homeDir, roots)
	dir := ""
	if prevSession == effSID && prevDir != "" {
		if info, err := os.Stat(prevDir); err == nil && info.IsDir() {
			dir = prevDir
		}
	}
	if dir == "" {
		dir = locateSwarmDir(effSID, brainRoots)
	}
	if dir == "" {
		return false
	}

	swarmDiskChanged := dir != prevDir || prevSession != effSID
	if !swarmDiskChanged {
		ms0, _ := statStamp(filepath.Join(dir, "swarm.json"))
		ps, _ := statStamp(filepath.Join(dir, "plan.json"))
		bs, _ := statStamp(filepath.Join(dir, "board.jsonl"))
		ms, _ := statStamp(filepath.Join(dir, "members.json"))
		swarmDiskChanged = ms0 != metaSt || ps != planSt || bs != boardSt || ms != memSt
	}

	changed := false
	if swarmDiskChanged {
		a.mu.Lock()
		if a.swarm.EffectiveSessionID(a.sessionID) == effSID {
			if a.swarm.SyncFromDiskWithWorkspace(effSID, a.opts.HomeDir, a.opts.BrainRoots, a.cwd) {
				changed = true
			}
		}
		a.mu.Unlock()
	}

	// Refresh live worker transcript telemetry when the Swarm workspace is open
	// or when the dock worker drawer is expanded.
	if boardOpen || changed {
		a.mu.Lock()
		includeAll := a.swarm.BoardOpen || a.swarm.WorkersExpanded
		if a.swarm.SyncWorkerTranscripts(a.opts.HomeDir, a.opts.BrainRoots, includeAll) {
			changed = true
		}
		shots := slices.Clone(a.swarm.Screenshots)
		a.mu.Unlock()
		if len(shots) > 0 {
			a.ensureSwarmScreenshotBlobsAsync(shots)
		}
	}

	return changed
}

// ensureSwarmScreenshotBlobsAsync uploads any uncached Swarm screenshot files
// to Tern's blob store so they render crisp inline thumbnails in Overview & Board.
func (a *App) ensureSwarmScreenshotBlobsAsync(shots []SwarmScreenshot) {
	a.mu.Lock()
	sess := a.session
	if sess == nil {
		a.mu.Unlock()
		return
	}
	var missing []SwarmScreenshot
	for _, sh := range shots {
		if sh.Path == "" || sh.BlobID != "" {
			continue
		}
		if a.swarm.screenshotBlobs != nil && a.swarm.screenshotBlobs[sh.Path] != "" {
			continue
		}
		missing = append(missing, sh)
	}
	a.mu.Unlock()
	if len(missing) == 0 {
		return
	}

	go func() {
		updated := false
		for _, sh := range missing {
			data, err := os.ReadFile(sh.Path)
			if err != nil || len(data) == 0 || len(data) > maxImageAttachBytes {
				continue
			}
			mime := firstNonEmptyStr(sh.MimeType, imageMimeTypeForExt(filepath.Ext(sh.Path)), "image/png")
			w, h := sniffImageDimensions(data)
			blobID, err := sess.Blob(data, mime)
			if err != nil || blobID == "" {
				continue
			}
			a.mu.Lock()
			if a.swarm.screenshotBlobs == nil {
				a.swarm.screenshotBlobs = make(map[string]string)
			}
			a.swarm.screenshotBlobs[sh.Path] = blobID
			for i := range a.swarm.Screenshots {
				if a.swarm.Screenshots[i].Path == sh.Path {
					a.swarm.Screenshots[i].BlobID = blobID
					if w > 0 && h > 0 {
						a.swarm.Screenshots[i].Width = w
						a.swarm.Screenshots[i].Height = h
					}
				}
			}
			for pi := range a.swarm.Posts {
				for si := range a.swarm.Posts[pi].Screenshots {
					if a.swarm.Posts[pi].Screenshots[si].Path == sh.Path {
						a.swarm.Posts[pi].Screenshots[si].BlobID = blobID
						if w > 0 && h > 0 {
							a.swarm.Posts[pi].Screenshots[si].Width = w
							a.swarm.Posts[pi].Screenshots[si].Height = h
						}
					}
				}
			}
			a.mu.Unlock()
			updated = true
		}
		if updated {
			a.requestRedraw()
		}
	}()
}

// DiscoverRecentSwarms scans local Antigravity brain roots for recent swarms so
// users can inspect active or historical swarms even from a fresh conversation.
func DiscoverRecentSwarms(homeDir string, extraBrainRoots []string, limit int) []RecentSwarmSummary {
	if limit <= 0 {
		limit = swarmMaxRecentSwarms
	}
	roots := resolveBrainRoots(homeDir, extraBrainRoots)
	seen := make(map[string]bool)
	var out []RecentSwarmSummary

	for _, root := range roots {
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, ent := range entries {
			if !ent.IsDir() {
				continue
			}
			sid := ent.Name()
			if seen[sid] {
				continue
			}
			swarmDir := filepath.Join(root, sid, ".system_generated", "swarm")
			memPath := filepath.Join(swarmDir, "members.json")
			memStat, err := os.Stat(memPath)
			if err != nil || memStat.IsDir() {
				continue
			}
			seen[sid] = true

			title, members, err := readMembersJSON(memPath)
			if err != nil || len(members) == 0 {
				continue
			}

			updatedAt := memStat.ModTime()
			boardPath := filepath.Join(swarmDir, "board.jsonl")
			postCount := 0
			if bStat, bErr := os.Stat(boardPath); bErr == nil && !bStat.IsDir() {
				if bStat.ModTime().After(updatedAt) {
					updatedAt = bStat.ModTime()
				}
				if raw, rErr := os.ReadFile(boardPath); rErr == nil {
					postCount = countNonEmptyLines(raw)
				}
			}

			var goalTitle string
			if rawPlan, pErr := os.ReadFile(filepath.Join(swarmDir, "plan.json")); pErr == nil {
				var p SwarmPlan
				if json.Unmarshal(rawPlan, &p) == nil {
					goalTitle = strings.TrimSpace(p.Goal.Title)
				}
			}

			working, active := 0, 0
			for _, m := range members {
				if m.Role == "coordinator" {
					continue
				}
				if !m.Killed {
					active++
					if m.Status == "working" {
						working++
					}
				}
			}
			out = append(out, RecentSwarmSummary{
				SessionID:    sid,
				Title:        firstNonEmptyStr(title, goalTitle, "Swarm "+shortSessionPrefix(sid)),
				GoalTitle:    goalTitle,
				WorkingCount: working,
				ActiveCount:  active,
				TotalMembers: len(members),
				PostCount:    postCount,
				UpdatedAt:    updatedAt,
			})
		}
	}

	sort.Slice(out, func(i, j int) bool {
		if (out[i].WorkingCount > 0) != (out[j].WorkingCount > 0) {
			return out[i].WorkingCount > 0
		}
		return out[i].UpdatedAt.After(out[j].UpdatedAt)
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

func resolveBrainRoots(homeDir string, extraBrainRoots []string) []string {
	var roots []string
	seen := make(map[string]bool)
	addRoot := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		clean := filepath.Clean(p)
		key := strings.ToLower(clean)
		if seen[key] {
			return
		}
		seen[key] = true
		roots = append(roots, clean)
	}

	for _, r := range extraBrainRoots {
		addRoot(r)
	}

	home := strings.TrimSpace(homeDir)
	if home == "" && len(extraBrainRoots) == 0 {
		if h, err := os.UserHomeDir(); err == nil {
			home = h
		}
	}
	if home != "" {
		addRoot(filepath.Join(home, ".gemini", "antigravity", "brain"))
		addRoot(filepath.Join(home, ".gemini", "antigravity-cli", "brain"))
	}
	return roots
}

func locateSwarmDir(sessionID string, brainRoots []string) string {
	for _, r := range brainRoots {
		cand := filepath.Join(r, sessionID, ".system_generated", "swarm")
		if info, err := os.Stat(cand); err == nil && info.IsDir() {
			return cand
		}
	}
	return ""
}

func locateTranscriptFile(conversationID string, brainRoots []string) string {
	for _, r := range brainRoots {
		cand := filepath.Join(r, conversationID, ".system_generated", "logs", "transcript.jsonl")
		if info, err := os.Stat(cand); err == nil && !info.IsDir() {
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

func readSwarmMetaJSON(path string) (string, time.Time, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", time.Time{}, err
	}
	var doc struct {
		SwarmID   string `json:"swarm_id"`
		CreatedAt string `json:"created_at"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return "", time.Time{}, err
	}
	var ts time.Time
	if strings.TrimSpace(doc.CreatedAt) != "" {
		if parsed, pErr := time.Parse(time.RFC3339, doc.CreatedAt); pErr == nil {
			ts = parsed
		}
	}
	return strings.TrimSpace(doc.SwarmID), ts, nil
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
			Workspace      string `json:"workspace"`
			WaitSince      int    `json:"wait_since"`
			LastReadSeq    int    `json:"last_read_seq"`
			LastNudgedSeq  int    `json:"last_nudged_seq"`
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
		case strings.EqualFold(entry.Phase, "STOPPED") || strings.EqualFold(entry.DesiredState, "STOPPED"):
			status = "stopped"
		case strings.EqualFold(entry.WakeMode, "working"):
			status = "working"
		}
		model := firstNonEmptyStr(entry.AppliedModel, entry.Model, entry.DesiredModel)
		role := firstNonEmptyStr(entry.Role, "worker")
		if strings.EqualFold(name, "coordinator") {
			role = "coordinator"
		}
		wsPath := pathutil.NormalizeACPPath(entry.Workspace)
		out = append(out, SwarmMember{
			Name:           name,
			ConversationID: strings.TrimSpace(entry.ConversationID),
			Role:           role,
			Status:         status,
			Phase:          entry.Phase,
			WakeMode:       entry.WakeMode,
			Model:          model,
			WorkspaceMode:  firstNonEmptyStr(entry.WorkspaceMode, "inherit"),
			WorkspacePath:  wsPath,
			WaitSince:      entry.WaitSince,
			LastReadSeq:    entry.LastReadSeq,
			LastNudgedSeq:  entry.LastNudgedSeq,
			Killed:         killed,
		})
	}
	return strings.TrimSpace(doc.Title), out, nil
}

func readBoardJSONL(path string, brainRoots []string, workspaceDir string) ([]SwarmPost, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	allowedDirs := make([]string, 0, len(brainRoots)+1)
	allowedDirs = append(allowedDirs, brainRoots...)
	if ws := strings.TrimSpace(workspaceDir); ws != "" {
		allowedDirs = append(allowedDirs, ws)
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
			Kind  string `json:"kind"`
			Text  string `json:"text"`
			Time  string `json:"time"`
		}
		if json.Unmarshal(line, &item) != nil {
			continue
		}
		agent := firstNonEmptyStr(item.Agent, "agent")
		posts = append(posts, buildSwarmPost(item.Seq, agent, item.Kind, item.Text, item.Time, allowedDirs, workspaceDir))
	}
	return posts, nil
}

func buildSwarmPost(seq int, agent, kind, text, rawTime string, allowedShotDirs []string, workspaceDir string) SwarmPost {
	mentions := extractBoardMentions(text)
	clockTime := shortClockOrStamp(rawTime)
	shots, displayText := extractPostScreenshots(seq, agent, clockTime, text, allowedShotDirs, workspaceDir)
	lower := strings.ToLower(text)
	done := strings.Contains(lower, "[done]")
	blocked := !done && !strings.EqualFold(kind, "brief") && isBlockedPostText(lower)

	lineCount := 0
	if trimmed := strings.TrimSpace(displayText); trimmed != "" {
		lineCount = strings.Count(trimmed, "\n") + 1
	}
	return SwarmPost{
		Seq:         seq,
		Agent:       agent,
		Kind:        strings.ToLower(strings.TrimSpace(kind)),
		Text:        text,
		DisplayText: displayText,
		Time:        clockTime,
		FullTime:    strings.TrimSpace(rawTime),
		Mentions:    mentions,
		Screenshots: shots,
		Done:        done,
		Blocked:     blocked,
		LineCount:   lineCount,
	}
}

func isBlockedPostText(lowerText string) bool {
	for _, needle := range []string{
		"[blocked]",
		"[blocker]",
		"[bug]",
		"[needs-input]",
		"need decision",
		"needs decision",
		"需要确认",
		"阻塞",
	} {
		if strings.Contains(lowerText, needle) {
			return true
		}
	}
	return false
}

// extractPostScreenshots parses `Screenshot: <path> | <caption>` lines
// emitted per Antigravity's `swarm_pane` specification, confining targets
// strictly within `allowedDirs` after resolving symlinks.
func extractPostScreenshots(seq int, agent, clockTime, text string, allowedDirs []string, workspaceDir string) ([]SwarmScreenshot, string) {
	lines := strings.Split(text, "\n")
	var shots []SwarmScreenshot
	kept := make([]string, 0, len(lines))

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(strings.ToLower(trimmed), "screenshot:") {
			kept = append(kept, line)
			continue
		}
		rest := strings.TrimSpace(trimmed[len("screenshot:"):])
		rawPath := rest
		caption := ""
		if sep := strings.Index(rest, "|"); sep >= 0 {
			rawPath = strings.TrimSpace(rest[:sep])
			caption = strings.TrimSpace(rest[sep+1:])
		}
		rawPath = strings.Trim(rawPath, "`\"'")
		normPath := pathutil.NormalizeACPPath(rawPath)
		if normPath == "" || !isSupportedImagePath(normPath) {
			kept = append(kept, line)
			continue
		}
		if !filepath.IsAbs(normPath) {
			if strings.TrimSpace(workspaceDir) == "" {
				kept = append(kept, line)
				continue
			}
			normPath = filepath.Join(workspaceDir, filepath.FromSlash(normPath))
		}
		absPath, err := filepath.Abs(normPath)
		if err != nil {
			kept = append(kept, line)
			continue
		}
		resolvedPath, err := filepath.EvalSymlinks(filepath.Clean(absPath))
		if err != nil || !isSupportedImagePath(resolvedPath) {
			kept = append(kept, line)
			continue
		}
		info, err := os.Stat(resolvedPath)
		if err != nil || info.IsDir() {
			kept = append(kept, line)
			continue
		}
		if !isPathWithinAnyDir(resolvedPath, allowedDirs) {
			kept = append(kept, line)
			continue
		}
		shots = append(shots, SwarmScreenshot{
			ID:       fmt.Sprintf("shot_%d_%d", seq, len(shots)),
			Seq:      seq,
			Agent:    agent,
			Time:     clockTime,
			Path:     resolvedPath,
			Caption:  firstNonEmptyStr(caption, filepath.Base(resolvedPath)),
			MimeType: imageMimeTypeForExt(filepath.Ext(resolvedPath)),
		})
	}
	return shots, strings.TrimSpace(strings.Join(kept, "\n"))
}

func isPathWithinAnyDir(path string, dirs []string) bool {
	if len(dirs) == 0 {
		return false
	}
	cleanPath, err := filepath.EvalSymlinks(filepath.Clean(path))
	if err != nil {
		return false
	}
	for _, dir := range dirs {
		if strings.TrimSpace(dir) == "" {
			continue
		}
		absDir, err := filepath.Abs(dir)
		if err != nil {
			continue
		}
		resolvedDir, err := filepath.EvalSymlinks(absDir)
		if err != nil {
			continue
		}
		rel, err := filepath.Rel(resolvedDir, cleanPath)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel) {
			return true
		}
	}
	return false
}

// readWorkerTranscriptTail reads only the final chunk of a worker's
// `transcript.jsonl` to extract live tool activity and token usage in O(1).
func readWorkerTranscriptTail(path, convID string) (*WorkerActivity, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	size := st.Size()
	start := max(int64(0), size-swarmTranscriptTailBytes)
	if start > 0 {
		if _, err := f.Seek(start, io.SeekStart); err != nil {
			return nil, err
		}
	}
	raw, err := io.ReadAll(f)
	if err != nil {
		return nil, err
	}
	// If we sought into the middle of a line, discard the partial leading line.
	if start > 0 {
		if nl := bytes.IndexByte(raw, '\n'); nl >= 0 {
			raw = raw[nl+1:]
		}
	}

	act := &WorkerActivity{ConversationID: convID}
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 32*1024), 512*1024)

	var steps []WorkerTraceStep
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var rec struct {
			StepIndex       int    `json:"step_index"`
			Source          string `json:"source"`
			Type            string `json:"type"`
			Status          string `json:"status"`
			CreatedAt       string `json:"created_at"`
			Model           string `json:"model"`
			InputTokens     int64  `json:"input_tokens"`
			CacheReadTokens int64  `json:"cache_read_tokens"`
			OutputTokens    int64  `json:"output_tokens"`
			Content         string `json:"content"`
			Response        string `json:"response"`
			ToolCalls       []struct {
				Name string         `json:"name"`
				Args map[string]any `json:"args"`
			} `json:"tool_calls"`
		}
		if json.Unmarshal(line, &rec) != nil {
			continue
		}
		if rec.StepIndex > act.Steps {
			act.Steps = rec.StepIndex
		}
		if rec.Model != "" {
			act.LastModel = rec.Model
		}
		if rec.InputTokens+rec.CacheReadTokens > 0 {
			act.ContextTokens = rec.InputTokens + rec.CacheReadTokens
		}
		if rec.OutputTokens > 0 {
			act.OutputTokens += rec.OutputTokens
		}
		clock := shortClockOrStamp(rec.CreatedAt)
		if clock != "" {
			act.LastActiveAt = clock
		}

		stepStatus := "done"
		switch strings.ToUpper(rec.Status) {
		case "RUNNING", "PENDING", "IN_PROGRESS":
			stepStatus = "running"
		case "ERROR", "FAILED":
			stepStatus = "error"
		}

		if len(rec.ToolCalls) > 0 {
			for idx, tc := range rec.ToolCalls {
				toolName := strings.TrimPrefix(tc.Name, "default_api:")
				target := summarizeWorkerToolTarget(toolName, tc.Args)
				steps = append(steps, WorkerTraceStep{
					ID:      fmt.Sprintf("s%d_%d", rec.StepIndex, idx),
					StepIdx: rec.StepIndex,
					Tool:    toolName,
					Target:  target,
					Status:  stepStatus,
					Time:    clock,
				})
				act.CurrentTool = toolName
				act.CurrentTarget = target
				act.CurrentRunning = stepStatus == "running"
			}
			continue
		}

		if reply := strings.TrimSpace(firstNonEmptyStr(rec.Response, rec.Content)); reply != "" && strings.EqualFold(rec.Type, "PLANNER_RESPONSE") {
			act.LastReply = firstLineSummary(reply, 140)
			steps = append(steps, WorkerTraceStep{
				ID:      fmt.Sprintf("r%d", rec.StepIndex),
				StepIdx: rec.StepIndex,
				Tool:    "message",
				Target:  firstLineSummary(reply, 96),
				Status:  stepStatus,
				Time:    clock,
			})
		}
	}

	if len(steps) > swarmMaxRecentSteps {
		steps = steps[len(steps)-swarmMaxRecentSteps:]
	}
	act.RecentSteps = steps
	return act, nil
}

func summarizeWorkerToolTarget(toolName string, args map[string]any) string {
	if len(args) == 0 {
		return ""
	}
	switch strings.ToLower(toolName) {
	case "run_command":
		if summary, ok := stringArg(args, "toolSummary"); ok {
			return truncateSingleLine(summary, 64)
		}
		if cmd, ok := stringArg(args, "CommandLine", "command"); ok {
			return truncateSingleLine(cmd, 64)
		}
	case "read_file", "edit_file", "write_file", "view_file":
		if p, ok := stringArg(args, "Path", "AbsolutePath", "TargetFile", "file_path", "path"); ok {
			return filepath.Base(pathutil.NormalizeACPPath(p))
		}
	case "post_board":
		if txt, ok := stringArg(args, "text", "message"); ok {
			return firstLineSummary(txt, 64)
		}
	case "read_board":
		if since, ok := stringArg(args, "since"); ok {
			return "since #" + since
		}
	case "swarm":
		if act, ok := stringArg(args, "action"); ok {
			if nm, ok2 := stringArg(args, "name", "title"); ok2 {
				return act + " " + nm
			}
			return act
		}
	}
	for _, key := range []string{"query", "Query", "pattern", "path", "Path", "name", "url", "CommandLine"} {
		if v, ok := stringArg(args, key); ok {
			return truncateSingleLine(v, 64)
		}
	}
	return ""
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
	for _, pfx := range []string{"gemini-4-", "gemini-3-", "gemini-pro-", "claude-"} {
		m = strings.TrimPrefix(m, pfx)
	}
	return compactSubagentModelBadge(m)
}

func countNonEmptyLines(data []byte) int {
	n := 0
	for _, line := range bytes.Split(data, []byte{'\n'}) {
		if len(bytes.TrimSpace(line)) > 0 {
			n++
		}
	}
	return n
}

func shortSessionPrefix(sid string) string {
	if len(sid) > 8 {
		return sid[:8]
	}
	return sid
}

func formatRelativeSwarmTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	default:
		return t.Local().Format("Jan 2 15:04")
	}
}
