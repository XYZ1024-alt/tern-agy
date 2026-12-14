package ui

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/stencil-hq/tern-sdk/go/tern"
	"github.com/stencil-hq/tern-sdk/go/tern/ui"
)

// SessionTask represents a background shell command, scheduled timer/cron, or
// background workflow associated with the active Antigravity session.
type SessionTask struct {
	ID         string // short ID, e.g. "task-16"
	FullID     string // full ID, e.g. "<sessionID>/task-16"
	Kind       string // "shell", "schedule", "workflow"
	Title      string
	Command    string
	Status     string // "running", "completed", "failed", "cancelled"
	LogPath    string
	LogSize    int64
	LogText    string
	ResultText string
	StartedAt  time.Time
	UpdatedAt  time.Time
	StepIndex  int
}

type cachedTaskMessage struct {
	stamp     fileStamp
	fileName  string
	sender    string
	kind      string
	title     string
	command   string
	stepIndex int
	timestamp time.Time
	content   string
	msgTitle  string
	status    string
	logPath   string
}

type cachedTranscriptTask struct {
	shortID   string
	fullID    string
	stepIndex int
	createdAt time.Time
	command   string
	title     string
	logPath   string
	cancelled bool
}

type cachedTaskLog struct {
	stamp fileStamp
	text  string
	size  int64
	mod   time.Time
}

type tasksModalState struct {
	Open             bool
	SelectedID       string
	Tasks            []SessionTask
	Signature        string
	LastRefreshed    time.Time
	watchedSessionID string
	watchedBrainDir  string
	msgCache         map[string]cachedTaskMessage
	transcriptStamp  fileStamp
	transcriptOffset int64
	transcriptTasks  map[string]*cachedTranscriptTask
	logCache         map[string]cachedTaskLog
}

type liveTaskToolSnapshot struct {
	ID        string
	Name      string
	Title     string
	Command   string
	Target    string
	Output    string
	Status    string
	StartedAt time.Time
	EndedAt   time.Time
}

const (
	maxTaskLogTailBytes   = 32 * 1024
	tasksModalLogScrollID = "layer.tasks_modal.split.right"
)

var (
	reBackgroundTaskID   = regexp.MustCompile(`(?i)background task with task id:\s*([^\s\r\n]+)`)
	reTaskLogPath        = regexp.MustCompile(`(?im)(?:Task logs are available at:\s*([^\r\n]+)|^Log:\s*((?:file:///|/|\\|[A-Za-z]:[/\\])[^\r\n]+))`)
	reTaskNumSuffix      = regexp.MustCompile(`task-(\d+)$`)
	reManageTaskID       = regexp.MustCompile(`Task:\s*([^\s\r\n]+)`)
	reManageTaskStatus   = regexp.MustCompile(`(?m)^Status:\s*([A-Z_]+)`)
	reManageTaskKilled   = regexp.MustCompile(`Task\s+"([^"]+)"\s+cancell?ed`)
	reTranscriptTaskDesc = regexp.MustCompile(`(?m)^Task Description:\s*(.+)$`)
	reTaskExitCode       = regexp.MustCompile(`(?i)command exited with code\s+(-?\d+)`)
)

func (a *App) resetTasksModalLocked() {
	a.tasksModal = tasksModalState{}
}

// OpenTasksModal opens the interactive Background Tasks inspector (`/tasks`)
// and refreshes task state off-lock.
func (a *App) OpenTasksModal() {
	a.mu.Lock()
	a.closeTransientPanelsLocked()
	a.tasksModal.Open = true
	a.mu.Unlock()
	a.pollTasksUnlocked(true)
	a.requestRedraw()
}

func (a *App) scrollTasksLog(by string) {
	a.mu.Lock()
	sf := a.surface
	open := a.tasksModal.Open
	a.mu.Unlock()
	if open && sf != nil && !sf.Closed() {
		_ = sf.Scroll(tasksModalLogScrollID, by)
	}
}

func locateSessionBrainDir(sessionID, homeDir string, extraBrainRoots []string) string {
	sid := strings.TrimSpace(sessionID)
	if sid == "" || sid == "." || sid == ".." || strings.ContainsAny(sid, `/\`) {
		return ""
	}
	for _, r := range resolveBrainRoots(homeDir, extraBrainRoots) {
		if r == "" {
			continue
		}
		cand := filepath.Join(r, sid)
		if info, err := os.Stat(cand); err == nil && info.IsDir() {
			return cand
		}
	}
	return ""
}

func isSafeTaskLogPath(path, tasksDir string) bool {
	if strings.TrimSpace(path) == "" || strings.TrimSpace(tasksDir) == "" {
		return false
	}
	if !isPathWithinAnyDir(path, []string{tasksDir}) {
		return false
	}
	resolvedPath, err := filepath.EvalSymlinks(filepath.Clean(path))
	if err != nil {
		return false
	}
	resolvedDir, err := filepath.EvalSymlinks(filepath.Clean(tasksDir))
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(resolvedDir, resolvedPath)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return false
	}
	info, err := os.Stat(resolvedPath)
	return err == nil && info.Mode().IsRegular()
}

type mergedSessionTask struct {
	task      *SessionTask
	candLog   string
	statusAt  time.Time
	resultAt  time.Time
	synthetic bool
}

// pollTasksUnlocked refreshes background task state using lock-free disk I/O
// with stat caching and incremental transcript reads, acquiring `a.mu` only to
// read snapshots and publish updated results.
func (a *App) pollTasksUnlocked(force bool) bool {
	a.mu.Lock()
	if !force && !a.tasksModal.Open {
		a.mu.Unlock()
		return false
	}
	sid := a.sessionID
	homeDir := a.opts.HomeDir
	brainRoots := slices.Clone(a.opts.BrainRoots)

	var liveTools []liveTaskToolSnapshot
	for _, turn := range a.turns {
		for _, it := range turn.Items {
			if it == nil || it.Tool == nil {
				continue
			}
			te := it.Tool
			liveTools = append(liveTools, liveTaskToolSnapshot{
				ID:        te.ID,
				Name:      te.Name,
				Title:     te.Title,
				Command:   te.Command,
				Target:    te.Target,
				Output:    te.Output,
				Status:    te.Status,
				StartedAt: te.StartedAt,
				EndedAt:   te.EndedAt,
			})
		}
	}

	prevWatchedSID := a.tasksModal.watchedSessionID
	prevBrainDir := a.tasksModal.watchedBrainDir
	msgCache := make(map[string]cachedTaskMessage, len(a.tasksModal.msgCache))
	transcriptTasks := make(map[string]*cachedTranscriptTask, len(a.tasksModal.transcriptTasks))
	logCache := make(map[string]cachedTaskLog, len(a.tasksModal.logCache))
	transcriptStamp := a.tasksModal.transcriptStamp
	transcriptOffset := a.tasksModal.transcriptOffset
	if prevWatchedSID == sid {
		for k, v := range a.tasksModal.msgCache {
			msgCache[k] = v
		}
		for k, v := range a.tasksModal.transcriptTasks {
			cp := *v
			transcriptTasks[k] = &cp
		}
		for k, v := range a.tasksModal.logCache {
			logCache[k] = v
		}
	} else {
		prevBrainDir = ""
		transcriptStamp = fileStamp{}
		transcriptOffset = 0
	}
	a.mu.Unlock()

	brainDir := ""
	if prevWatchedSID == sid && prevBrainDir != "" {
		if info, err := os.Stat(prevBrainDir); err == nil && info.IsDir() {
			brainDir = prevBrainDir
		}
	}
	if brainDir == "" {
		brainDir = locateSessionBrainDir(sid, homeDir, brainRoots)
	}

	byID := make(map[string]*mergedSessionTask)
	orderKey := func(id string) string {
		return strings.ToLower(strings.TrimSpace(id))
	}
	upsert := func(rawID string) *mergedSessionTask {
		shortID, fullID := splitTaskID(rawID, sid)
		if shortID == "" {
			return nil
		}
		k := orderKey(shortID)
		m, ok := byID[k]
		if !ok {
			m = &mergedSessionTask{
				task: &SessionTask{
					ID:        shortID,
					FullID:    fullID,
					Kind:      "shell",
					Status:    "running",
					StepIndex: parseTaskStepIndex(shortID),
				},
			}
			byID[k] = m
		} else if m.task.FullID == "" && fullID != "" {
			m.task.FullID = fullID
		}
		return m
	}

	setStatusAt := func(m *mergedSessionTask, status string, at time.Time) {
		if m == nil || status == "" {
			return
		}
		if !m.statusAt.IsZero() && !at.IsZero() && at.Before(m.statusAt) {
			return
		}
		m.task.Status = status
		if !at.IsZero() {
			m.statusAt = at
		}
	}
	setResultAt := func(m *mergedSessionTask, result string, at time.Time) {
		result = strings.TrimSpace(result)
		if m == nil || result == "" {
			return
		}
		if !m.resultAt.IsZero() && !at.IsZero() && at.Before(m.resultAt) {
			return
		}
		m.task.ResultText = result
		if !at.IsZero() {
			m.resultAt = at
		}
	}

	var deferredSyntheticSchedules []liveTaskToolSnapshot

	// 1. Live in-memory tool call snapshots.
	for _, te := range liveTools {
		nameLower := strings.ToLower(strings.TrimSpace(te.Name))
		switch {
		case nameLower == "manage_task" || strings.HasSuffix(nameLower, ":manage_task"):
			applyManageTaskSnapshot(te, upsert, setStatusAt)
			continue

		case nameLower == "schedule" || strings.HasSuffix(nameLower, ":schedule"):
			taskID := extractTaskIDFromText(te.Output)
			if taskID == "" {
				deferredSyntheticSchedules = append(deferredSyntheticSchedules, te)
				continue
			}
			m := upsert(taskID)
			if m == nil {
				continue
			}
			t := m.task
			t.Kind = "schedule"
			if t.Title == "" {
				t.Title = firstNonEmptyStr(te.Title, "Scheduled task")
			}
			if t.Command == "" {
				t.Command = firstNonEmptyStr(te.Command, te.Target)
			}
			if t.StartedAt.IsZero() {
				t.StartedAt = te.StartedAt
			}
			if te.EndedAt.After(t.UpdatedAt) {
				t.UpdatedAt = te.EndedAt
			}
			if te.Status == "failed" {
				setStatusAt(m, "failed", te.EndedAt)
			} else if te.Status == "cancelled" {
				setStatusAt(m, "cancelled", te.EndedAt)
			}
			setResultAt(m, te.Output, te.EndedAt)

		default:
			taskID := extractTaskIDFromText(te.Output)
			if taskID == "" {
				continue
			}
			m := upsert(taskID)
			if m == nil {
				continue
			}
			t := m.task
			if nameLower == "run_workflow" || strings.HasSuffix(nameLower, ":run_workflow") {
				t.Kind = "workflow"
			} else {
				t.Kind = "shell"
			}
			if t.Title == "" {
				t.Title = firstNonEmptyStr(te.Title, truncateSingleLine(te.Command, 72))
			}
			if t.Command == "" {
				t.Command = strings.TrimSpace(te.Command)
			}
			if lp := extractLogPathFromText(te.Output); lp != "" && m.candLog == "" {
				m.candLog = lp
			}
			if t.StartedAt.IsZero() {
				t.StartedAt = te.StartedAt
			}
			if te.StartedAt.After(t.UpdatedAt) {
				t.UpdatedAt = te.StartedAt
			}
		}
	}

	// 2. Disk sources inside `<brainRoot>/<sessionID>/.system_generated/`.
	tasksDir := ""
	if brainDir != "" {
		sysDir := filepath.Join(brainDir, ".system_generated")
		tasksDir = filepath.Join(sysDir, "tasks")

		// 2a. `.system_generated/tasks/*.log`
		if entries, err := os.ReadDir(tasksDir); err == nil {
			for _, ent := range entries {
				if ent.IsDir() {
					continue
				}
				name := ent.Name()
				if !strings.HasSuffix(strings.ToLower(name), ".log") {
					continue
				}
				fullPath := filepath.Join(tasksDir, name)
				if !isSafeTaskLogPath(fullPath, tasksDir) {
					continue
				}
				shortID := strings.TrimSuffix(name, filepath.Ext(name))
				m := upsert(shortID)
				if m == nil {
					continue
				}
				m.candLog = fullPath
				t := m.task
				if info, iErr := os.Stat(fullPath); iErr == nil {
					t.LogSize = info.Size()
					if info.ModTime().After(t.UpdatedAt) {
						t.UpdatedAt = info.ModTime()
					}
					if t.StartedAt.IsZero() {
						t.StartedAt = info.ModTime()
					}
				}
			}
		}

		// 2b. `.system_generated/messages/*.json` with stat caching and chronological ordering.
		msgDir := filepath.Join(sysDir, "messages")
		seenMsgFiles := make(map[string]bool)
		var parsedMsgs []cachedTaskMessage
		if entries, err := os.ReadDir(msgDir); err == nil {
			for _, ent := range entries {
				name := ent.Name()
				if ent.IsDir() || strings.EqualFold(name, "read.json") || !strings.HasSuffix(strings.ToLower(name), ".json") {
					continue
				}
				seenMsgFiles[name] = true
				fullPath := filepath.Join(msgDir, name)
				st, ok := statStamp(fullPath)
				if !ok {
					continue
				}
				if cached, hit := msgCache[name]; hit && cached.stamp == st {
					if cached.sender != "" {
						parsedMsgs = append(parsedMsgs, cached)
					}
					continue
				}
				parsed := parseTaskMessageFile(fullPath, name, st, sid)
				msgCache[name] = parsed
				if parsed.sender != "" {
					parsedMsgs = append(parsedMsgs, parsed)
				}
			}
		}
		for k := range msgCache {
			if !seenMsgFiles[k] {
				delete(msgCache, k)
			}
		}

		sort.Slice(parsedMsgs, func(i, j int) bool {
			if !parsedMsgs[i].timestamp.Equal(parsedMsgs[j].timestamp) {
				return parsedMsgs[i].timestamp.Before(parsedMsgs[j].timestamp)
			}
			return parsedMsgs[i].fileName < parsedMsgs[j].fileName
		})

		for _, pm := range parsedMsgs {
			m := upsert(pm.sender)
			if m == nil {
				continue
			}
			t := m.task
			if pm.kind != "" {
				t.Kind = pm.kind
			}
			if pm.stepIndex > 0 && t.StepIndex == 0 {
				t.StepIndex = pm.stepIndex
			}
			if pm.title != "" && t.Title == "" {
				t.Title = pm.title
			}
			if pm.command != "" && t.Command == "" {
				t.Command = pm.command
			}
			if pm.timestamp.After(t.UpdatedAt) {
				t.UpdatedAt = pm.timestamp
			}
			if pm.logPath != "" && m.candLog == "" {
				m.candLog = pm.logPath
			}
			setResultAt(m, pm.content, pm.timestamp)
			setStatusAt(m, pm.status, pm.timestamp)
		}

		// 2c. Incremental `.system_generated/logs/transcript.jsonl` scan (stat-cached, arbitrary line length).
		transcriptPath := filepath.Join(sysDir, "logs", "transcript.jsonl")
		transcriptStamp, transcriptOffset = syncTranscriptTasksCache(transcriptPath, sid, transcriptStamp, transcriptOffset, transcriptTasks)
		for _, ct := range transcriptTasks {
			m := upsert(firstNonEmptyStr(ct.fullID, ct.shortID))
			if m == nil {
				continue
			}
			t := m.task
			if ct.stepIndex > 0 && t.StepIndex == 0 {
				t.StepIndex = ct.stepIndex
			}
			if !ct.createdAt.IsZero() {
				if t.StartedAt.IsZero() {
					t.StartedAt = ct.createdAt
				}
				if ct.createdAt.After(t.UpdatedAt) {
					t.UpdatedAt = ct.createdAt
				}
			}
			if ct.command != "" && t.Command == "" {
				t.Command = ct.command
			}
			if ct.title != "" && t.Title == "" {
				t.Title = ct.title
			}
			if ct.logPath != "" && m.candLog == "" {
				m.candLog = ct.logPath
			}
			if ct.cancelled {
				setStatusAt(m, "cancelled", ct.createdAt)
			}
		}
	}

	// 2d. Add synthetic `schedule-<toolID>` entries only when no real `task-*`
	// schedule entry matches the same prompt/command.
	for _, te := range deferredSyntheticSchedules {
		cmd := strings.TrimSpace(firstNonEmptyStr(te.Command, te.Target))
		if hasMatchingRealScheduleTask(byID, cmd, te.Title) {
			continue
		}
		m := upsert("schedule-" + te.ID)
		if m == nil {
			continue
		}
		m.synthetic = true
		t := m.task
		t.Kind = "schedule"
		if t.Title == "" {
			t.Title = firstNonEmptyStr(te.Title, "Scheduled task")
		}
		if t.Command == "" {
			t.Command = cmd
		}
		if t.StartedAt.IsZero() {
			t.StartedAt = te.StartedAt
		}
		if te.EndedAt.After(t.UpdatedAt) {
			t.UpdatedAt = te.EndedAt
		}
		if te.Status == "failed" {
			setStatusAt(m, "failed", te.EndedAt)
		} else if te.Status == "cancelled" {
			setStatusAt(m, "cancelled", te.EndedAt)
		}
		setResultAt(m, te.Output, te.EndedAt)
	}

	// 3. Validate log paths strictly against `tasksDir`, read stat-cached bounded
	// log tails, finalize titles, and sort.
	seenLogPaths := make(map[string]bool)
	out := make([]SessionTask, 0, len(byID))
	for _, m := range byID {
		t := m.task
		if m.candLog != "" && isSafeTaskLogPath(m.candLog, tasksDir) {
			t.LogPath = m.candLog
			seenLogPaths[t.LogPath] = true
			if st, ok := statStamp(t.LogPath); ok {
				if cached, hit := logCache[t.LogPath]; hit && cached.stamp == st {
					t.LogText = cached.text
					t.LogSize = cached.size
					if cached.mod.After(t.UpdatedAt) {
						t.UpdatedAt = cached.mod
					}
				} else if txt, sz, mod, err := readTaskLogTail(t.LogPath, maxTaskLogTailBytes); err == nil {
					logCache[t.LogPath] = cachedTaskLog{
						stamp: st,
						text:  txt,
						size:  sz,
						mod:   mod,
					}
					t.LogText = txt
					t.LogSize = sz
					if mod.After(t.UpdatedAt) {
						t.UpdatedAt = mod
					}
				}
			}
		}
		if t.Title == "" {
			if t.Command != "" {
				t.Title = truncateSingleLine(t.Command, 72)
			} else {
				t.Title = t.ID
			}
		}
		out = append(out, *t)
	}
	for p := range logCache {
		if !seenLogPaths[p] {
			delete(logCache, p)
		}
	}

	sort.Slice(out, func(i, j int) bool {
		ri := out[i].Status == "running"
		rj := out[j].Status == "running"
		if ri != rj {
			return ri
		}
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.After(out[j].UpdatedAt)
		}
		if out[i].StepIndex != out[j].StepIndex {
			return out[i].StepIndex > out[j].StepIndex
		}
		return out[i].ID > out[j].ID
	})

	var sig strings.Builder
	for _, t := range out {
		fmt.Fprintf(&sig, "%s|%s|%d|%d|%d;", t.ID, t.Status, t.LogSize, len(t.LogText), t.UpdatedAt.UnixNano())
	}
	nextSig := sig.String()

	a.mu.Lock()
	if a.sessionID != sid {
		a.mu.Unlock()
		return false
	}
	changed := nextSig != a.tasksModal.Signature || len(out) != len(a.tasksModal.Tasks)
	a.tasksModal.Tasks = out
	a.tasksModal.Signature = nextSig
	a.tasksModal.LastRefreshed = time.Now()
	a.tasksModal.watchedSessionID = sid
	a.tasksModal.watchedBrainDir = brainDir
	a.tasksModal.msgCache = msgCache
	a.tasksModal.transcriptStamp = transcriptStamp
	a.tasksModal.transcriptOffset = transcriptOffset
	a.tasksModal.transcriptTasks = transcriptTasks
	a.tasksModal.logCache = logCache
	a.syncSelectedTaskIDLocked()
	a.mu.Unlock()
	return changed
}

func (a *App) syncSelectedTaskIDLocked() int {
	tasks := a.tasksModal.Tasks
	if len(tasks) == 0 {
		a.tasksModal.SelectedID = ""
		return -1
	}
	if a.tasksModal.SelectedID != "" {
		for i, t := range tasks {
			if strings.EqualFold(t.ID, a.tasksModal.SelectedID) {
				a.tasksModal.SelectedID = t.ID
				return i
			}
		}
	}
	a.tasksModal.SelectedID = tasks[0].ID
	return 0
}

func hasMatchingRealScheduleTask(byID map[string]*mergedSessionTask, cmd, title string) bool {
	normCmd := strings.ToLower(strings.TrimSpace(cmd))
	normTitle := strings.ToLower(strings.TrimSpace(title))
	for _, m := range byID {
		if m == nil || m.synthetic || m.task == nil || m.task.Kind != "schedule" {
			continue
		}
		if normCmd != "" && strings.EqualFold(strings.TrimSpace(m.task.Command), normCmd) {
			return true
		}
		if normTitle != "" && strings.EqualFold(strings.TrimSpace(m.task.Title), normTitle) {
			return true
		}
	}
	return false
}

func applyManageTaskSnapshot(te liveTaskToolSnapshot, upsert func(string) *mergedSessionTask, setStatusAt func(*mergedSessionTask, string, time.Time)) {
	out := strings.TrimSpace(te.Output)
	if out == "" {
		return
	}
	if km := reManageTaskKilled.FindStringSubmatch(out); len(km) > 1 {
		if m := upsert(km[1]); m != nil {
			setStatusAt(m, "cancelled", te.EndedAt)
			if te.EndedAt.After(m.task.UpdatedAt) {
				m.task.UpdatedAt = te.EndedAt
			}
		}
		return
	}
	if im := reManageTaskID.FindStringSubmatch(out); len(im) > 1 {
		if m := upsert(im[1]); m != nil {
			if sm := reManageTaskStatus.FindStringSubmatch(out); len(sm) > 1 {
				setStatusAt(m, normalizeTaskStatus(sm[1]), te.EndedAt)
			}
			if lp := extractLogPathFromText(out); lp != "" && m.candLog == "" {
				m.candLog = lp
			}
			if te.EndedAt.After(m.task.UpdatedAt) {
				m.task.UpdatedAt = te.EndedAt
			}
		}
	}
}

func parseTaskMessageFile(fullPath, fileName string, st fileStamp, sessionID string) cachedTaskMessage {
	res := cachedTaskMessage{
		stamp:     st,
		fileName:  fileName,
		timestamp: time.Unix(0, st.modNano),
	}
	raw, err := os.ReadFile(fullPath)
	if err != nil {
		return res
	}
	var msg struct {
		Sender        string `json:"sender"`
		Timestamp     string `json:"timestamp"`
		Content       string `json:"content"`
		RenderDetails struct {
			MessageTitle string `json:"messageTitle"`
		} `json:"renderDetails"`
		SourceMetadata struct {
			Tool struct {
				StepIndex int `json:"stepIndex"`
				ToolCall  struct {
					Name          string `json:"name"`
					ArgumentsJSON string `json:"argumentsJson"`
				} `json:"toolCall"`
			} `json:"tool"`
		} `json:"sourceMetadata"`
	}
	if json.Unmarshal(raw, &msg) != nil {
		return res
	}
	senderShort, _ := splitTaskID(msg.Sender, sessionID)
	if !isTaskLikeID(senderShort) {
		return res
	}
	res.sender = msg.Sender
	res.stepIndex = msg.SourceMetadata.Tool.StepIndex
	switch msg.SourceMetadata.Tool.ToolCall.Name {
	case "schedule":
		res.kind = "schedule"
	case "run_workflow":
		res.kind = "workflow"
	}
	if msg.SourceMetadata.Tool.ToolCall.ArgumentsJSON != "" {
		var args map[string]any
		if json.Unmarshal([]byte(msg.SourceMetadata.Tool.ToolCall.ArgumentsJSON), &args) == nil {
			if sum, _ := args["toolSummary"].(string); strings.TrimSpace(sum) != "" {
				res.title = strings.TrimSpace(sum)
			}
			if cmd, _ := args["CommandLine"].(string); strings.TrimSpace(cmd) != "" {
				res.command = strings.TrimSpace(cmd)
			}
			if desc, _ := args["Description"].(string); strings.TrimSpace(desc) != "" && res.title == "" {
				res.title = strings.TrimSpace(desc)
			}
			if prompt, _ := args["Prompt"].(string); strings.TrimSpace(prompt) != "" && res.command == "" {
				res.command = strings.TrimSpace(prompt)
			}
		}
	}
	if res.title == "" && strings.TrimSpace(msg.RenderDetails.MessageTitle) != "" {
		res.title = strings.TrimSpace(msg.RenderDetails.MessageTitle)
	}
	if ts, pErr := time.Parse(time.RFC3339Nano, msg.Timestamp); pErr == nil {
		res.timestamp = ts
	}
	res.msgTitle = strings.TrimSpace(msg.RenderDetails.MessageTitle)
	res.content = strings.TrimSpace(msg.Content)
	if res.content != "" {
		res.logPath = extractLogPathFromText(res.content)
		res.status = inferTaskStatusFromMessage(res.content, res.msgTitle)
	}
	return res
}

func syncTranscriptTasksCache(path, sessionID string, prevStamp fileStamp, prevOffset int64, cache map[string]*cachedTranscriptTask) (fileStamp, int64) {
	st, ok := statStamp(path)
	if !ok {
		clear(cache)
		return fileStamp{}, 0
	}
	if st == prevStamp && prevOffset > 0 {
		return prevStamp, prevOffset
	}
	offset := prevOffset
	if st.size < offset {
		offset = 0
		clear(cache)
	}
	f, err := os.Open(path)
	if err != nil {
		return prevStamp, prevOffset
	}
	defer f.Close()

	if offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			offset = 0
			clear(cache)
			_, _ = f.Seek(0, io.SeekStart)
		}
	}

	needleBg := []byte("background task with task id:")
	needleCancel1 := []byte("was canceled")
	needleCancel2 := []byte("cancelled")
	needleCancel3 := []byte("canceled")

	rd := bufio.NewReaderSize(f, 64*1024)
	for {
		line, readErr := rd.ReadBytes('\n')
		if len(line) > 0 {
			if readErr == nil || line[len(line)-1] == '\n' {
				offset += int64(len(line))
			} else {
				// Partial trailing line at EOF: retry on the next tick.
				break
			}
			if bytes.Contains(line, needleBg) || bytes.Contains(line, needleCancel1) || bytes.Contains(line, needleCancel2) || bytes.Contains(line, needleCancel3) {
				var row struct {
					StepIndex int    `json:"step_index"`
					CreatedAt string `json:"created_at"`
					Content   string `json:"content"`
				}
				if json.Unmarshal(bytes.TrimSpace(line), &row) == nil {
					if m := reBackgroundTaskID.FindStringSubmatch(row.Content); len(m) > 1 {
						shortID, fullID := splitTaskID(m[1], sessionID)
						if shortID != "" {
							k := strings.ToLower(shortID)
							ct, exists := cache[k]
							if !exists {
								ct = &cachedTranscriptTask{shortID: shortID, fullID: fullID}
								cache[k] = ct
							} else if ct.fullID == "" && fullID != "" {
								ct.fullID = fullID
							}
							if row.StepIndex > 0 && ct.stepIndex == 0 {
								ct.stepIndex = row.StepIndex
							}
							if ts, pErr := time.Parse(time.RFC3339Nano, row.CreatedAt); pErr == nil && ct.createdAt.IsZero() {
								ct.createdAt = ts
							}
							if dm := reTranscriptTaskDesc.FindStringSubmatch(row.Content); len(dm) > 1 {
								desc := strings.TrimSpace(dm[1])
								if ct.command == "" {
									ct.command = desc
								}
								if ct.title == "" {
									ct.title = truncateSingleLine(desc, 72)
								}
							}
							if lp := extractLogPathFromText(row.Content); lp != "" && ct.logPath == "" {
								ct.logPath = lp
							}
						}
					}
					if km := reManageTaskKilled.FindStringSubmatch(row.Content); len(km) > 1 {
						shortID, fullID := splitTaskID(km[1], sessionID)
						if shortID != "" {
							k := strings.ToLower(shortID)
							ct, exists := cache[k]
							if !exists {
								ct = &cachedTranscriptTask{shortID: shortID, fullID: fullID}
								cache[k] = ct
							}
							ct.cancelled = true
						}
					}
				}
			}
		}
		if readErr != nil {
			break
		}
	}
	return st, offset
}

func splitTaskID(raw, sessionID string) (shortID, fullID string) {
	s := strings.TrimSpace(strings.Trim(raw, `"'.,;)`))
	if s == "" {
		return "", ""
	}
	if idx := strings.LastIndexByte(s, '/'); idx >= 0 {
		shortID = strings.TrimSpace(s[idx+1:])
		fullID = s
	} else {
		shortID = s
		if sessionID != "" {
			fullID = sessionID + "/" + s
		} else {
			fullID = s
		}
	}
	return shortID, fullID
}

func isTaskLikeID(shortID string) bool {
	lower := strings.ToLower(strings.TrimSpace(shortID))
	return strings.HasPrefix(lower, "task-") || strings.HasPrefix(lower, "schedule-") || strings.HasPrefix(lower, "workflow-")
}

func parseTaskStepIndex(shortID string) int {
	if m := reTaskNumSuffix.FindStringSubmatch(shortID); len(m) > 1 {
		if n, err := strconv.Atoi(m[1]); err == nil {
			return n
		}
	}
	return 0
}

func extractTaskIDFromText(s string) string {
	if m := reBackgroundTaskID.FindStringSubmatch(s); len(m) > 1 {
		return strings.TrimSpace(m[1])
	}
	return ""
}

func extractLogPathFromText(s string) string {
	m := reTaskLogPath.FindStringSubmatch(s)
	if len(m) < 3 {
		return ""
	}
	p := strings.TrimSpace(firstNonEmptyStr(m[1], m[2]))
	if p == "" {
		return ""
	}
	if strings.HasPrefix(strings.ToLower(p), "file:///") {
		p = p[len("file:///"):]
		// On Unix, restore leading slash; on Windows `C:/...` is already rooted.
		if len(p) >= 2 && p[1] != ':' && !strings.HasPrefix(p, "/") {
			p = "/" + p
		}
		p = filepath.FromSlash(p)
	}
	return p
}

func normalizeTaskStatus(s string) string {
	switch strings.ToUpper(strings.TrimSpace(s)) {
	case "RUNNING", "PENDING", "IN_PROGRESS", "ACTIVE":
		return "running"
	case "DONE", "COMPLETED", "SUCCEEDED", "SUCCESS":
		return "completed"
	case "CANCELLED", "CANCELED", "KILLED", "STOPPED":
		return "cancelled"
	case "FAILED", "ERROR", "TIMED_OUT":
		return "failed"
	default:
		return "running"
	}
}

// inferTaskStatusFromMessage derives a task's status from notification headers
// and exit codes while ignoring arbitrary command stdout/stderr payloads.
func inferTaskStatusFromMessage(content, title string) string {
	header := content
	lowerContent := strings.ToLower(content)
	for _, marker := range []string{"\ncommand output:", "\nlog output:", "\r\ncommand output:", "\r\nlog output:"} {
		if idx := strings.Index(lowerContent, marker); idx >= 0 {
			header = content[:idx]
			break
		}
	}
	if header == content {
		lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
		if len(lines) > 4 {
			header = strings.Join(lines[:4], "\n")
		}
	}
	combined := strings.ToLower(strings.TrimSpace(title) + "\n" + strings.TrimSpace(header))

	// Check explicit exit codes first so output keywords never override them.
	if m := reTaskExitCode.FindStringSubmatch(combined); len(m) > 1 {
		if code, err := strconv.Atoi(m[1]); err == nil {
			if code == 0 {
				return "completed"
			}
			return "failed"
		}
	}

	switch {
	case strings.Contains(combined, "was canceled") ||
		strings.Contains(combined, "was cancelled") ||
		strings.Contains(combined, "execution was canceled") ||
		strings.Contains(combined, "execution was cancelled") ||
		strings.Contains(combined, "task canceled") ||
		strings.Contains(combined, "task cancelled"):
		return "cancelled"
	case strings.Contains(combined, "timed out") ||
		strings.Contains(combined, "timeout") ||
		strings.Contains(combined, "failed with") ||
		strings.Contains(combined, "task failed") ||
		strings.Contains(combined, "execution failed"):
		return "failed"
	case strings.Contains(combined, "finished with result") ||
		strings.Contains(combined, "completed") ||
		strings.Contains(combined, "succeeded") ||
		strings.Contains(combined, "finished"):
		return "completed"
	default:
		return ""
	}
}

func readTaskLogTail(path string, maxBytes int64) (string, int64, time.Time, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, time.Time{}, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return "", 0, time.Time{}, err
	}
	size := info.Size()
	prefix := ""
	seeked := false
	if size > maxBytes && maxBytes > 0 {
		if _, err := f.Seek(size-maxBytes, io.SeekStart); err == nil {
			seeked = true
			prefix = fmt.Sprintf("… (showing last %s of %s)\n", formatTaskByteSize(maxBytes), formatTaskByteSize(size))
		}
	}
	var r io.Reader = f
	if maxBytes > 0 {
		r = io.LimitReader(f, maxBytes)
	}
	data, err := io.ReadAll(r)
	if err != nil {
		return "", size, info.ModTime(), err
	}
	if seeked && len(data) > 0 {
		// Advance past the first partial line so we never start mid-UTF-8 rune or mid-ANSI escape.
		if idx := bytes.IndexByte(data, '\n'); idx >= 0 && idx+1 < len(data) {
			data = data[idx+1:]
		} else {
			for len(data) > 0 && !utf8.RuneStart(data[0]) {
				data = data[1:]
			}
		}
	}
	clean := stripANSICodes(strings.ReplaceAll(string(data), "\r\n", "\n"))
	return prefix + clean, size, info.ModTime(), nil
}

func sanitizeTaskTarget(raw string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(raw) {
		if r == '`' || r < 0x20 || r == 0x7f {
			continue
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

func formatTaskByteSize(n int64) string {
	switch {
	case n >= 1024*1024:
		return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
	case n >= 1024:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	default:
		return fmt.Sprintf("%d B", n)
	}
}

func (a *App) handleTasksModalKeyLocked(k tern.Key) (consumed, restoreFocus bool) {
	if !a.tasksModal.Open {
		return false, false
	}
	n := len(a.tasksModal.Tasks)
	selIdx := a.syncSelectedTaskIDLocked()

	switch {
	case k.Is("escape"), k.Is("q"), k.Is("ctrl+c"):
		a.tasksModal.Open = false
		a.forceFocus = true
		return true, true

	case k.Is("up"), k.Is("k"), k.Is("ctrl+p"):
		if n > 0 && selIdx > 0 {
			a.tasksModal.SelectedID = a.tasksModal.Tasks[selIdx-1].ID
		}
		return true, false

	case k.Is("down"), k.Is("j"), k.Is("ctrl+n"):
		if n > 0 && selIdx+1 < n {
			a.tasksModal.SelectedID = a.tasksModal.Tasks[selIdx+1].ID
		}
		return true, false

	case k.Is("home"):
		if n > 0 {
			a.tasksModal.SelectedID = a.tasksModal.Tasks[0].ID
		}
		return true, false

	case k.Is("end"):
		if n > 0 {
			a.tasksModal.SelectedID = a.tasksModal.Tasks[n-1].ID
		}
		return true, false

	case k.Is("pgup"), k.Is("pageup"), k.Is("ctrl+u"):
		go a.scrollTasksLog("page-up")
		return true, false

	case k.Is("pgdown"), k.Is("pagedown"), k.Is("ctrl+d"):
		go a.scrollTasksLog("page-down")
		return true, false

	case k.Is("shift+up"):
		go a.scrollTasksLog("line-up")
		return true, false

	case k.Is("shift+down"):
		go a.scrollTasksLog("line-down")
		return true, false

	case k.Is("r"):
		go func() {
			if a.pollTasksUnlocked(true) {
				a.requestRedraw()
			}
		}()
		return true, false

	case k.Is("c") && n > 0 && selIdx >= 0:
		cur := a.tasksModal.Tasks[selIdx]
		payload := firstNonEmptyStr(strings.TrimSpace(cur.LogText), cur.ResultText, cur.Command)
		go func() {
			if payload == "" {
				a.pushToast("info", "No log output to copy yet")
				return
			}
			if err := writeSystemClipboard(payload); err != nil {
				a.pushToast("error", "Clipboard error: "+err.Error())
			} else {
				a.pushToast("success", "Copied "+cur.ID+" output to clipboard")
			}
		}()
		return true, false

	case k.Is("x") && n > 0 && selIdx >= 0 && !a.running:
		cur := a.tasksModal.Tasks[selIdx]
		if cur.Status == "running" {
			target := sanitizeTaskTarget(firstNonEmptyStr(cur.FullID, cur.ID))
			if target == "" {
				return true, false
			}
			a.tasksModal.Open = false
			a.forceFocus = true
			go a.SubmitPrompt(fmt.Sprintf("Stop background task `%s` using `manage_task`.", target))
			return true, true
		}
		return true, false
	}
	return true, false
}

func (a *App) buildTasksOverlayLocked() tern.Element {
	if !a.tasksModal.Open {
		return nil
	}

	tasks := a.tasksModal.Tasks
	runningCount := 0
	for _, t := range tasks {
		if t.Status == "running" {
			runningCount++
		}
	}

	var headBadges []tern.Element
	if runningCount > 0 {
		headBadges = append(headBadges, ui.Badge{
			Common: ui.Common{Key: "run_cnt", Tone: ui.ToneWarning},
			Text:   fmt.Sprintf("%d running", runningCount),
		})
	}
	headBadges = append(headBadges, ui.Badge{
		Common: ui.Common{Key: "tot_cnt"},
		Text:   fmt.Sprintf("%d total", len(tasks)),
	})
	headEnd := ui.Row{
		Common:   ui.Common{Key: "head_end"},
		Align:    ui.AlignCenter,
		Gap:      ui.GapXS,
		Children: headBadges,
	}

	var body []tern.Element
	var footBtns []tern.Element

	if len(tasks) == 0 {
		body = append(body, ui.Empty{
			CommonWithoutTitle: ui.CommonWithoutTitle{Key: "empty", Role: "tagy.tasks.empty"},
			Icon:               new(ui.IconTerminal),
			Title:              ui.T("No background tasks in this session"),
			Text:               ui.T("Long-running shell commands, `/schedule` timers, and background workflows appear here with live log output."),
		})
	} else {
		idx := a.syncSelectedTaskIDLocked()
		cur := tasks[idx]

		var listRows []tern.Element
		for i, t := range tasks {
			icon := ui.IconTerminal
			if t.Kind == "schedule" {
				icon = ui.IconClock
			} else if t.Kind == "workflow" {
				icon = ui.IconBranch
			}
			glyph := "● running"
			switch t.Status {
			case "completed":
				glyph = "✓ done"
			case "failed":
				glyph = "× failed"
			case "cancelled":
				glyph = "○ stopped"
			}
			detail := t.Title
			if t.LogSize > 0 {
				detail = joinNonEmptyStr(" · ", formatTaskByteSize(t.LogSize), detail)
			}
			listRows = append(listRows, ui.Item{
				Common: ui.Common{Key: fmt.Sprintf("t%d", i)},
				Icon:   icon,
				Label:  ui.T(t.ID),
				Detail: ui.T(truncateSingleLine(detail, 40)),
				Value:  ui.T(glyph),
			})
		}

		pickTask := func(itemID string) {
			if dot := strings.LastIndexByte(itemID, '.'); dot >= 0 {
				itemID = itemID[dot+1:]
			}
			var sel int
			if _, err := fmt.Sscanf(itemID, "t%d", &sel); err == nil {
				a.mu.Lock()
				if sel >= 0 && sel < len(a.tasksModal.Tasks) {
					a.tasksModal.SelectedID = a.tasksModal.Tasks[sel].ID
				}
				a.mu.Unlock()
				a.requestRedraw()
			}
		}

		leftPane := ui.Scroll{
			Common: ui.Common{Key: "left", Grow: 1},
			Children: ui.Nodes(
				ui.List{
					CommonWithoutMax: ui.CommonWithoutMax{
						Key:        "list",
						OnSelect:   func(ev *tern.Select) { pickTask(ev.Item) },
						OnActivate: func(ev *tern.Activate) { pickTask(ev.Item) },
					},
					Selected: fmt.Sprintf("layer.tasks_modal.split.left.list.t%d", idx),
					Children: listRows,
				},
			),
		}

		statusTone := ui.ToneWarning
		switch cur.Status {
		case "completed":
			statusTone = ui.ToneSuccess
		case "failed":
			statusTone = ui.ToneError
		case "cancelled":
			statusTone = ui.ToneMuted
		}

		var detailNodes []tern.Element
		detailNodes = append(detailNodes, ui.Row{
			Common: ui.Common{Key: "hdr"},
			Align:  ui.AlignCenter,
			Gap:    ui.GapXS,
			Wrap:   true,
			Children: ui.Nodes(
				ui.Badge{Common: ui.Common{Key: "st", Tone: statusTone}, Text: cur.Status},
				ui.Badge{Common: ui.Common{Key: "kd"}, Text: cur.Kind},
				ui.Text{
					Common: ui.Common{Key: "ttl", Grow: 1},
					Wrap:   ui.WrapWord,
					Spans:  []ui.Span{{T: cur.Title, S: "strong"}},
				},
			),
		})

		if cur.Command != "" && cur.Command != cur.Title {
			detailNodes = append(detailNodes, ui.Code{
				Common: ui.Common{Key: "cmd"},
				Lang:   "bash",
				Text:   truncateSingleLine(cur.Command, 400),
				Wrap:   true,
			})
		}

		if cur.LogPath != "" {
			metaLine := cur.LogPath
			if cur.LogSize > 0 {
				metaLine += " (" + formatTaskByteSize(cur.LogSize) + ")"
			}
			detailNodes = append(detailNodes, ui.Text{
				Common:   ui.Common{Key: "path"},
				Wrap:     ui.WrapNone,
				Truncate: ui.TruncateMiddle,
				Spans:    []ui.Span{{T: metaLine, S: "muted mono"}},
			})
		}

		detailNodes = append(detailNodes, ui.Rule{Common: ui.Common{Key: "r"}})

		logBody := strings.TrimSpace(cur.LogText)
		if logBody == "" {
			logBody = strings.TrimSpace(cur.ResultText)
		}
		if logBody == "" {
			detailNodes = append(detailNodes, ui.Empty{
				CommonWithoutTitle: ui.CommonWithoutTitle{Key: "no_log"},
				Variant:            ui.EmptyInline,
				Title:              ui.T("No output yet"),
				Text:               ui.T("Log lines will appear here automatically as the task writes output."),
			})
		} else {
			detailNodes = append(detailNodes, ui.Code{
				Common: ui.Common{Key: "log"},
				Lang:   "text",
				Text:   logBody,
				Wrap:   true,
			})
		}

		rightPane := ui.Scroll{
			Common: ui.Common{Key: "right", Grow: 1, Title: "PgUp / PgDn to scroll log"},
			Children: ui.Nodes(ui.Col{
				Common:   ui.Common{Key: "col", Role: "tagy.tasks.detail"},
				Gap:      ui.GapSM,
				Children: detailNodes,
			}),
		}

		body = append(body, ui.Split{
			Common:   ui.Common{Key: "split"},
			Variant:  ui.SplitGutter,
			Dir:      ui.SplitRow,
			Sizes:    []float64{0.34, 0.66},
			Min:      []ui.Extent{ui.Ch(26), ui.Ch(40)},
			H:        ui.Frac(1),
			Children: ui.Nodes(leftPane, rightPane),
		})

		if cur.Status == "running" && !a.running {
			target := sanitizeTaskTarget(firstNonEmptyStr(cur.FullID, cur.ID))
			if target != "" {
				footBtns = append(footBtns, ui.Button{
					Common: ui.Common{
						Key:   "stop",
						Title: "Ask the agent to stop this background task via manage_task (sends a chat turn)",
						OnClick: func(*tern.Action) {
							a.mu.Lock()
							if a.running {
								a.mu.Unlock()
								a.pushToast("info", "Wait for the active turn to finish before stopping a task via the agent")
								return
							}
							a.tasksModal.Open = false
							a.forceFocus = true
							a.mu.Unlock()
							a.requestRedraw()
							a.focusComposer()
							go a.SubmitPrompt(fmt.Sprintf("Stop background task `%s` using `manage_task`.", target))
						},
					},
					Text:    "Stop via Agent",
					Keys:    []string{"x"},
					Size:    ui.SizeSM,
					Variant: ui.ButtonDefault,
				})
			}
		}

		copyPayload := firstNonEmptyStr(strings.TrimSpace(cur.LogText), cur.ResultText, cur.Command)
		copyID := cur.ID
		footBtns = append(footBtns, ui.Button{
			Common: ui.Common{
				Key: "copy",
				OnClick: func(*tern.Action) {
					go func() {
						if copyPayload == "" {
							a.pushToast("info", "No log output to copy yet")
							return
						}
						if err := writeSystemClipboard(copyPayload); err != nil {
							a.pushToast("error", "Clipboard error: "+err.Error())
						} else {
							a.pushToast("success", "Copied "+copyID+" output to clipboard")
						}
					}()
				},
			},
			Icon:    ui.IconCopy,
			Text:    "Copy Log",
			Keys:    []string{"c"},
			Size:    ui.SizeSM,
			Variant: ui.ButtonDefault,
		})
	}

	footBtns = append(footBtns,
		ui.Button{
			Common: ui.Common{
				Key: "refresh",
				OnClick: func(*tern.Action) {
					go func() {
						if a.pollTasksUnlocked(true) {
							a.requestRedraw()
						}
					}()
				},
			},
			Text:    "Refresh",
			Keys:    []string{"r"},
			Size:    ui.SizeSM,
			Variant: ui.ButtonDefault,
		},
		ui.Spacer{Common: ui.Common{Key: "sp", Grow: 1}},
		ui.Button{
			Common: ui.Common{
				Key: "close",
				OnClick: func(*tern.Action) {
					a.mu.Lock()
					a.tasksModal.Open = false
					a.forceFocus = true
					a.mu.Unlock()
					a.requestRedraw()
					a.focusComposer()
				},
			},
			Icon:    ui.IconX,
			Text:    "Close",
			Keys:    []string{"esc"},
			Size:    ui.SizeSM,
			Variant: ui.ButtonQuiet,
		},
	)

	return ui.Overlay{
		Common:   ui.Common{Key: "tasks_modal", Role: "tagy.tasks.modal"},
		Anchor:   ui.AnchorCenter,
		Size:     ui.SizeLG,
		Modal:    true,
		Icon:     ui.IconTerminal,
		Head:     ui.Spans(ui.Span{T: "Background Tasks", S: "strong"}),
		End:      headEnd,
		Foot:     ui.Row{Common: ui.Common{Key: "foot", Role: "omp.actions"}, Align: ui.AlignCenter, Gap: ui.GapSM, Wrap: true, Children: footBtns},
		Children: body,
	}
}
