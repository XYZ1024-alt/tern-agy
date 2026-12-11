package ui

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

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

type tasksModalState struct {
	Open          bool
	SelectedIndex int
	Tasks         []SessionTask
	Signature     string
	LastRefreshed time.Time
}

const maxTaskLogTailBytes = 32 * 1024

var (
	reBackgroundTaskID   = regexp.MustCompile(`(?i)background task with task id:\s*([^\s\r\n]+)`)
	reTaskLogPath        = regexp.MustCompile(`(?i)(?:Task logs are available at|Log):\s*([^\r\n]+)`)
	reTaskNumSuffix      = regexp.MustCompile(`task-(\d+)$`)
	reManageTaskID       = regexp.MustCompile(`Task:\s*([^\s\r\n]+)`)
	reManageTaskStatus   = regexp.MustCompile(`(?m)^Status:\s*([A-Z_]+)`)
	reManageTaskKilled   = regexp.MustCompile(`Task\s+"([^"]+)"\s+cancell?ed`)
	reTranscriptTaskDesc = regexp.MustCompile(`(?m)^Task Description:\s*(.+)$`)
)

// OpenTasksModal opens the interactive Background Tasks inspector (`/tasks`).
func (a *App) OpenTasksModal() {
	a.mu.Lock()
	a.closeTransientPanelsLocked()
	a.syncTasksLocked()
	a.tasksModal.Open = true
	if a.tasksModal.SelectedIndex >= len(a.tasksModal.Tasks) {
		a.tasksModal.SelectedIndex = 0
	}
	a.mu.Unlock()
	a.requestRedraw()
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

func isPathWithinDir(path, dir string) bool {
	if path == "" || dir == "" {
		return false
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return false
	}
	absPath, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	if evalDir, eErr := filepath.EvalSymlinks(absDir); eErr == nil {
		absDir = evalDir
	}
	if evalPath, eErr := filepath.EvalSymlinks(absPath); eErr == nil {
		absPath = evalPath
	}
	rel, err := filepath.Rel(absDir, absPath)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// syncTasksLocked refreshes the session's background tasks from live tool calls
// and the session brain directory (`.system_generated/tasks/`, `messages/`, and
// `logs/transcript.jsonl`). Returns true when the visible task list or logs changed.
func (a *App) syncTasksLocked() bool {
	byID := make(map[string]*SessionTask)
	orderKey := func(id string) string {
		return strings.ToLower(strings.TrimSpace(id))
	}
	upsert := func(rawID string) *SessionTask {
		shortID, fullID := splitTaskID(rawID, a.sessionID)
		if shortID == "" {
			return nil
		}
		k := orderKey(shortID)
		t, ok := byID[k]
		if !ok {
			t = &SessionTask{
				ID:        shortID,
				FullID:    fullID,
				Kind:      "shell",
				Status:    "running",
				StepIndex: parseTaskStepIndex(shortID),
			}
			byID[k] = t
		} else if t.FullID == "" && fullID != "" {
			t.FullID = fullID
		}
		return t
	}

	// 1. Live in-memory tool calls in `a.turns`.
	for _, turn := range a.turns {
		for _, it := range turn.Items {
			if it == nil || it.Tool == nil {
				continue
			}
			te := it.Tool
			nameLower := strings.ToLower(strings.TrimSpace(te.Name))

			switch {
			case nameLower == "manage_task" || strings.HasSuffix(nameLower, ":manage_task"):
				a.applyManageTaskToolOutput(te, upsert)
				continue

			case nameLower == "schedule" || strings.HasSuffix(nameLower, ":schedule"):
				taskID := extractTaskIDFromText(te.Output)
				if taskID == "" {
					taskID = "schedule-" + te.ID
				}
				t := upsert(taskID)
				if t == nil {
					continue
				}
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
					t.Status = "failed"
				} else if te.Status == "cancelled" {
					t.Status = "cancelled"
				}
				if t.ResultText == "" && strings.TrimSpace(te.Output) != "" {
					t.ResultText = strings.TrimSpace(te.Output)
				}

			default:
				taskID := extractTaskIDFromText(te.Output)
				if taskID == "" {
					continue
				}
				t := upsert(taskID)
				if t == nil {
					continue
				}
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
				if logPath := extractLogPathFromText(te.Output); logPath != "" && t.LogPath == "" {
					t.LogPath = logPath
				}
				if t.StartedAt.IsZero() {
					t.StartedAt = te.StartedAt
				}
				if te.StartedAt.After(t.UpdatedAt) {
					t.UpdatedAt = te.StartedAt
				}
			}
		}
	}

	// 2. Disk sources inside `<brainRoot>/<sessionID>/.system_generated/`.
	brainDir := locateSessionBrainDir(a.sessionID, a.opts.HomeDir, a.opts.BrainRoots)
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
				shortID := strings.TrimSuffix(name, filepath.Ext(name))
				t := upsert(shortID)
				if t == nil {
					continue
				}
				fullPath := filepath.Join(tasksDir, name)
				t.LogPath = fullPath
				if info, iErr := ent.Info(); iErr == nil {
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

		// 2b. `.system_generated/messages/*.json` (completion / cancel notifications)
		msgDir := filepath.Join(sysDir, "messages")
		if entries, err := os.ReadDir(msgDir); err == nil {
			for _, ent := range entries {
				if ent.IsDir() || strings.EqualFold(ent.Name(), "read.json") {
					continue
				}
				if !strings.HasSuffix(strings.ToLower(ent.Name()), ".json") {
					continue
				}
				raw, rErr := os.ReadFile(filepath.Join(msgDir, ent.Name()))
				if rErr != nil {
					continue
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
					continue
				}
				senderShort, _ := splitTaskID(msg.Sender, a.sessionID)
				if !isTaskLikeID(senderShort) {
					continue
				}
				t := upsert(msg.Sender)
				if t == nil {
					continue
				}
				if msg.SourceMetadata.Tool.ToolCall.Name == "schedule" {
					t.Kind = "schedule"
				} else if msg.SourceMetadata.Tool.ToolCall.Name == "run_workflow" {
					t.Kind = "workflow"
				}
				if msg.SourceMetadata.Tool.StepIndex > 0 && t.StepIndex == 0 {
					t.StepIndex = msg.SourceMetadata.Tool.StepIndex
				}
				if msg.SourceMetadata.Tool.ToolCall.ArgumentsJSON != "" {
					var args map[string]any
					if json.Unmarshal([]byte(msg.SourceMetadata.Tool.ToolCall.ArgumentsJSON), &args) == nil {
						if sum, _ := args["toolSummary"].(string); sum != "" && t.Title == "" {
							t.Title = strings.TrimSpace(sum)
						}
						if cmd, _ := args["CommandLine"].(string); cmd != "" && t.Command == "" {
							t.Command = strings.TrimSpace(cmd)
						}
						if desc, _ := args["Description"].(string); desc != "" && t.Title == "" {
							t.Title = strings.TrimSpace(desc)
						}
						if prompt, _ := args["Prompt"].(string); prompt != "" && t.Command == "" {
							t.Command = strings.TrimSpace(prompt)
						}
					}
				}
				if t.Title == "" && strings.TrimSpace(msg.RenderDetails.MessageTitle) != "" {
					t.Title = strings.TrimSpace(msg.RenderDetails.MessageTitle)
				}
				if ts, pErr := time.Parse(time.RFC3339Nano, msg.Timestamp); pErr == nil && ts.After(t.UpdatedAt) {
					t.UpdatedAt = ts
				}
				if msg.Content != "" {
					t.ResultText = strings.TrimSpace(msg.Content)
					if logPath := extractLogPathFromText(msg.Content); logPath != "" && t.LogPath == "" {
						t.LogPath = logPath
					}
					if st := inferTaskStatusFromMessage(msg.Content, msg.RenderDetails.MessageTitle); st != "" {
						t.Status = st
					}
				}
			}
		}

		// 2c. `.system_generated/logs/transcript.jsonl` fallback for tasks whose
		// title/command/status wasn't populated by live turns or completion messages.
		needTranscript := false
		for _, t := range byID {
			if t.Title == "" || t.Command == "" {
				needTranscript = true
				break
			}
		}
		if needTranscript || len(byID) == 0 {
			enrichTasksFromTranscript(filepath.Join(sysDir, "logs", "transcript.jsonl"), upsert)
		}
	}

	// 3. Finalize titles, read bounded log tails (restricted to session tasksDir),
	// and build sorted slice.
	out := make([]SessionTask, 0, len(byID))
	for _, t := range byID {
		if t.LogPath != "" && tasksDir != "" && isPathWithinDir(t.LogPath, tasksDir) {
			if txt, sz, mod, err := readTaskLogTail(t.LogPath, maxTaskLogTailBytes); err == nil {
				t.LogText = txt
				t.LogSize = sz
				if mod.After(t.UpdatedAt) {
					t.UpdatedAt = mod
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
	changed := nextSig != a.tasksModal.Signature || len(out) != len(a.tasksModal.Tasks)

	a.tasksModal.Tasks = out
	a.tasksModal.Signature = nextSig
	a.tasksModal.LastRefreshed = time.Now()
	if a.tasksModal.SelectedIndex >= len(out) {
		a.tasksModal.SelectedIndex = max(0, len(out)-1)
	}
	return changed
}

func (a *App) applyManageTaskToolOutput(te *ToolEntry, upsert func(string) *SessionTask) {
	out := strings.TrimSpace(te.Output)
	if out == "" {
		return
	}
	if m := reManageTaskKilled.FindStringSubmatch(out); len(m) > 1 {
		if t := upsert(m[1]); t != nil {
			t.Status = "cancelled"
			if te.EndedAt.After(t.UpdatedAt) {
				t.UpdatedAt = te.EndedAt
			}
		}
		return
	}
	if m := reManageTaskID.FindStringSubmatch(out); len(m) > 1 {
		if t := upsert(m[1]); t != nil {
			if sm := reManageTaskStatus.FindStringSubmatch(out); len(sm) > 1 {
				t.Status = normalizeTaskStatus(sm[1])
			}
			if lp := extractLogPathFromText(out); lp != "" && t.LogPath == "" {
				t.LogPath = lp
			}
			if te.EndedAt.After(t.UpdatedAt) {
				t.UpdatedAt = te.EndedAt
			}
		}
	}
}

func enrichTasksFromTranscript(path string, upsert func(string) *SessionTask) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.Contains(line, "background task with task id:") && !strings.Contains(line, "was canceled") && !strings.Contains(line, "cancelled.") {
			continue
		}
		var row struct {
			StepIndex int    `json:"step_index"`
			Status    string `json:"status"`
			CreatedAt string `json:"created_at"`
			Content   string `json:"content"`
		}
		if json.Unmarshal([]byte(line), &row) != nil {
			continue
		}
		if m := reBackgroundTaskID.FindStringSubmatch(row.Content); len(m) > 1 {
			t := upsert(m[1])
			if t == nil {
				continue
			}
			if row.StepIndex > 0 && t.StepIndex == 0 {
				t.StepIndex = row.StepIndex
			}
			if ts, pErr := time.Parse(time.RFC3339, row.CreatedAt); pErr == nil {
				if t.StartedAt.IsZero() {
					t.StartedAt = ts
				}
				if ts.After(t.UpdatedAt) {
					t.UpdatedAt = ts
				}
			}
			if dm := reTranscriptTaskDesc.FindStringSubmatch(row.Content); len(dm) > 1 {
				desc := strings.TrimSpace(dm[1])
				if t.Command == "" {
					t.Command = desc
				}
				if t.Title == "" {
					t.Title = truncateSingleLine(desc, 72)
				}
			}
			if lp := extractLogPathFromText(row.Content); lp != "" && t.LogPath == "" {
				t.LogPath = lp
			}
			if strings.EqualFold(row.Status, "DONE") && t.Status == "running" {
				t.Status = "completed"
			}
		}
		if km := reManageTaskKilled.FindStringSubmatch(row.Content); len(km) > 1 {
			if t := upsert(km[1]); t != nil {
				t.Status = "cancelled"
			}
		}
	}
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
	if len(m) < 2 {
		return ""
	}
	p := strings.TrimSpace(m[1])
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

func inferTaskStatusFromMessage(content, title string) string {
	combined := strings.ToLower(title + "\n" + content)
	switch {
	case strings.Contains(combined, "was canceled") || strings.Contains(combined, "was cancelled") || strings.Contains(combined, "cancelled") || strings.Contains(combined, "killed"):
		return "cancelled"
	case strings.Contains(combined, "failed") || strings.Contains(combined, "error:") || (strings.Contains(combined, "exited with code") && !strings.Contains(combined, "exited with code 0")):
		return "failed"
	case strings.Contains(combined, "completed") || strings.Contains(combined, "finished") || strings.Contains(combined, "exited with code 0"):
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
	if size > maxBytes && maxBytes > 0 {
		if _, err := f.Seek(size-maxBytes, io.SeekStart); err == nil {
			prefix = fmt.Sprintf("… (showing last %s of %s)\n", formatTaskByteSize(maxBytes), formatTaskByteSize(size))
		}
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return "", size, info.ModTime(), err
	}
	clean := stripANSICodes(strings.ReplaceAll(string(data), "\r\n", "\n"))
	return prefix + clean, size, info.ModTime(), nil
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
	switch {
	case k.Is("escape"), k.Is("q"):
		a.tasksModal.Open = false
		a.forceFocus = true
		return true, true

	case k.Is("up"), k.Is("k"), k.Is("ctrl+p"):
		if n > 0 && a.tasksModal.SelectedIndex > 0 {
			a.tasksModal.SelectedIndex--
		}
		return true, false

	case k.Is("down"), k.Is("j"), k.Is("ctrl+n"):
		if n > 0 && a.tasksModal.SelectedIndex+1 < n {
			a.tasksModal.SelectedIndex++
		}
		return true, false

	case k.Is("home"):
		a.tasksModal.SelectedIndex = 0
		return true, false

	case k.Is("end"):
		if n > 0 {
			a.tasksModal.SelectedIndex = n - 1
		}
		return true, false

	case k.Is("r"):
		a.syncTasksLocked()
		return true, false

	case k.Is("c") && n > 0:
		idx := max(0, min(a.tasksModal.SelectedIndex, n-1))
		cur := a.tasksModal.Tasks[idx]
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

	case k.Is("x") && n > 0 && !a.running:
		idx := max(0, min(a.tasksModal.SelectedIndex, n-1))
		cur := a.tasksModal.Tasks[idx]
		if cur.Status == "running" {
			target := firstNonEmptyStr(cur.FullID, cur.ID)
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
			CommonWithoutTitle: ui.CommonWithoutTitle{Key: "empty"},
			Icon:               new(ui.IconTerminal),
			Title:              ui.T("No background tasks in this session"),
			Text:               ui.T("Long-running shell commands, `/schedule` timers, and background workflows appear here with live log output."),
		})
	} else {
		idx := max(0, min(a.tasksModal.SelectedIndex, len(tasks)-1))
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
					a.tasksModal.SelectedIndex = sel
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
			Common: ui.Common{Key: "right", Grow: 1},
			Children: ui.Nodes(ui.Col{
				Common:   ui.Common{Key: "col"},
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
			target := firstNonEmptyStr(cur.FullID, cur.ID)
			footBtns = append(footBtns, ui.Button{
				Common: ui.Common{
					Key: "stop",
					OnClick: func(*tern.Action) {
						a.mu.Lock()
						a.tasksModal.Open = false
						a.forceFocus = true
						a.mu.Unlock()
						a.requestRedraw()
						a.focusComposer()
						go a.SubmitPrompt(fmt.Sprintf("Stop background task `%s` using `manage_task`.", target))
					},
				},
				Text:    "Stop Task",
				Keys:    []string{"x"},
				Size:    ui.SizeSM,
				Variant: ui.ButtonDefault,
			})
		}

		copyPayload := firstNonEmptyStr(strings.TrimSpace(cur.LogText), cur.ResultText, cur.Command)
		copyID := cur.ID
		footBtns = append(footBtns, ui.Button{
			Common: ui.Common{
				Key: "copy",
				OnClick: func(*tern.Action) {
					if copyPayload == "" {
						a.pushToast("info", "No log output to copy yet")
						return
					}
					if err := writeSystemClipboard(copyPayload); err != nil {
						a.pushToast("error", "Clipboard error: "+err.Error())
					} else {
						a.pushToast("success", "Copied "+copyID+" output to clipboard")
					}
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
					a.mu.Lock()
					a.syncTasksLocked()
					a.mu.Unlock()
					a.requestRedraw()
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
		Common:   ui.Common{Key: "tasks_modal", Role: "tagy.swarm.workspace"},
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
