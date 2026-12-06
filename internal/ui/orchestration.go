package ui

import (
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

// SessionArtifact represents a user-facing Markdown artifact (such as a `/plan`
// implementation plan or `/teamwork` Phase 1 prompt draft) stored in the
// session's brain directory.
type SessionArtifact struct {
	Name            string
	Path            string
	Summary         string
	RequestFeedback bool
	UpdatedAt       time.Time
	Content         string
}

type artifactModalState struct {
	Open           bool
	SelectedIndex  int
	DismissedStamp int64
}

type parentSessionCrumb struct {
	SessionID string
	Label     string
}

// SyncArtifactsFromDisk scans `<brainRoot>/<sessionID>/` for user-facing `.md`
// artifacts (such as `teamwork_prompt_*.md` or `implementation_plan.md`).
func (a *App) syncArtifactsLocked() bool {
	if strings.TrimSpace(a.sessionID) == "" {
		return false
	}
	dir := locateSessionBrainDir(a.sessionID, a.opts.BrainRoots)
	if dir == "" {
		return false
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}

	var found []SessionArtifact
	var newestNano int64
	for _, ent := range entries {
		if ent.IsDir() || strings.HasPrefix(ent.Name(), ".") {
			continue
		}
		if !strings.HasSuffix(strings.ToLower(ent.Name()), ".md") {
			continue
		}
		mdPath := filepath.Join(dir, ent.Name())
		info, err := ent.Info()
		if err != nil {
			continue
		}
		metaPath := mdPath + ".metadata.json"
		summary := ""
		reqFeedback := strings.HasPrefix(strings.ToLower(ent.Name()), "teamwork_prompt_") ||
			strings.Contains(strings.ToLower(ent.Name()), "plan")
		userFacing := true

		if rawMeta, mErr := os.ReadFile(metaPath); mErr == nil {
			var meta struct {
				Summary         string `json:"summary"`
				UserFacing      *bool  `json:"userFacing"`
				RequestFeedback *bool  `json:"requestFeedback"`
			}
			if json.Unmarshal(rawMeta, &meta) == nil {
				summary = strings.TrimSpace(meta.Summary)
				if meta.UserFacing != nil {
					userFacing = *meta.UserFacing
				}
				if meta.RequestFeedback != nil {
					reqFeedback = *meta.RequestFeedback
				}
			}
		}
		if !userFacing {
			continue
		}
		rawBody, bErr := os.ReadFile(mdPath)
		if bErr != nil {
			continue
		}
		modTime := info.ModTime()
		if modTime.UnixNano() > newestNano {
			newestNano = modTime.UnixNano()
		}
		found = append(found, SessionArtifact{
			Name:            ent.Name(),
			Path:            mdPath,
			Summary:         summary,
			RequestFeedback: reqFeedback,
			UpdatedAt:       modTime,
			Content:         string(rawBody),
		})
	}

	sort.Slice(found, func(i, j int) bool {
		return found[i].UpdatedAt.After(found[j].UpdatedAt)
	})

	prevStamp := a.artifactsStamp
	if newestNano == prevStamp && len(found) == len(a.artifacts) {
		return false
	}
	a.artifacts = found
	a.artifactsStamp = newestNano
	if a.artifactModal.SelectedIndex >= len(found) {
		a.artifactModal.SelectedIndex = 0
	}
	return true
}

func locateSessionBrainDir(sessionID string, extraBrainRoots []string) string {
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
		cand := filepath.Join(r, sessionID)
		if info, err := os.Stat(cand); err == nil && info.IsDir() {
			return cand
		}
	}
	return ""
}

// OpenArtifactViewer opens the interactive Artifact Review sheet (`/artifact`, `Ctrl+R`).
func (a *App) OpenArtifactViewer() {
	a.mu.Lock()
	a.syncArtifactsLocked()
	if len(a.artifacts) == 0 {
		a.enqueueToastLocked(ui.ToneInfo, "No artifacts in this conversation yet (run /plan or /teamwork)")
		a.mu.Unlock()
		a.requestRedraw()
		return
	}
	a.artifactModal.Open = true
	a.artifactModal.SelectedIndex = max(0, min(a.artifactModal.SelectedIndex, len(a.artifacts)-1))
	a.mu.Unlock()
	a.requestRedraw()
}

func (a *App) buildArtifactBannerLocked() tern.Element {
	if len(a.artifacts) == 0 {
		return nil
	}
	top := a.artifacts[0]
	if a.artifactModal.DismissedStamp >= a.artifactsStamp && a.artifactsStamp > 0 {
		return nil
	}
	isTeamwork := strings.HasPrefix(strings.ToLower(top.Name), "teamwork_prompt_")
	badgeText := "Artifact"
	tone := ui.ToneInfo
	if isTeamwork {
		badgeText = "Teamwork Draft"
		tone = ui.ToneAccent
	} else if top.RequestFeedback {
		badgeText = "Plan Review"
		tone = ui.ToneWarning
	}

	summary := firstNonEmptyStr(top.Summary, top.Name)
	var kids []tern.Element
	kids = append(kids,
		ui.Icon{Common: ui.Common{Key: "ic", Tone: tone}, Name: "file"},
		ui.Badge{Common: ui.Common{Key: "bd", Tone: tone}, Text: badgeText},
		ui.Text{
			Common:   ui.Common{Key: "sum", Grow: 1},
			Wrap:     ui.WrapNone,
			Truncate: ui.TruncateEnd,
			Spans:    []ui.Span{{T: summary, S: "muted"}},
		},
		ompButton("review", "Review", "ctrl+r", "accent", func() {
			a.OpenArtifactViewer()
		}),
	)
	if top.RequestFeedback && !a.running {
		kids = append(kids, ompButton("proceed", "Proceed", "", "success", func() {
			a.mu.Lock()
			a.artifactModal.DismissedStamp = a.artifactsStamp
			a.mu.Unlock()
			a.requestRedraw()
			go a.SubmitPrompt("Proceed with the plan.")
		}))
	}
	kids = append(kids, ompButton("hide", "×", "", "", func() {
		a.mu.Lock()
		a.artifactModal.DismissedStamp = a.artifactsStamp
		a.mu.Unlock()
		a.requestRedraw()
	}))

	return ui.Row{
		Common:   ui.Common{Key: "artifact_bar", Role: "agent.task"},
		Align:    ui.AlignCenter,
		Gap:      ui.GapSM,
		Children: kids,
	}
}

func (a *App) buildArtifactOverlayLocked() tern.Element {
	if len(a.artifacts) == 0 {
		return nil
	}
	idx := max(0, min(a.artifactModal.SelectedIndex, len(a.artifacts)-1))
	cur := a.artifacts[idx]

	var headEnd tern.Element
	if len(a.artifacts) > 1 {
		var tabs []ui.Tab
		for i, art := range a.artifacts {
			tabs = append(tabs, ui.Tab{
				ID:    fmt.Sprintf("%d", i),
				Label: ui.T(art.Name),
			})
		}
		headEnd = ui.Tabs{
			Common: ui.Common{
				Key: "tabs",
				OnSelect: func(ev *tern.Select) {
					var sel int
					if _, err := fmt.Sscanf(ev.Item, "%d", &sel); err == nil {
						a.mu.Lock()
						if sel >= 0 && sel < len(a.artifacts) {
							a.artifactModal.SelectedIndex = sel
						}
						a.mu.Unlock()
						a.requestRedraw()
					}
				},
			},
			Variant: ui.TabsSegmented,
			Active:  fmt.Sprintf("%d", idx),
			Items:   tabs,
		}
	}

	var footBtns []tern.Element
	if cur.RequestFeedback && !a.running {
		footBtns = append(footBtns, ompButton("approve", "Approve & Proceed", "enter", "accent", func() {
			a.mu.Lock()
			a.artifactModal.Open = false
			a.artifactModal.DismissedStamp = a.artifactsStamp
			a.mu.Unlock()
			a.requestRedraw()
			go a.SubmitPrompt("Proceed with the plan.")
		}))
	}
	contentCopy := cur.Content
	footBtns = append(footBtns, ompButton("copy", "Copy Markdown", "c", "", func() {
		if err := writeSystemClipboard(contentCopy); err != nil {
			a.pushToast("error", "Clipboard error: "+err.Error())
		} else {
			a.pushToast("success", "Copied artifact Markdown to clipboard")
		}
	}))
	footBtns = append(footBtns, ui.Spacer{Common: ui.Common{Key: "sp", Grow: 1}})
	footBtns = append(footBtns, ompButton("close", "Close", "esc", "", func() {
		a.mu.Lock()
		a.artifactModal.Open = false
		a.mu.Unlock()
		a.requestRedraw()
	}))

	var body []tern.Element
	if cur.Summary != "" {
		body = append(body, ui.Text{
			Common: ui.Common{Key: "sum"},
			Spans:  []ui.Span{{T: cur.Summary, S: "muted"}},
			Wrap:   ui.WrapWord,
		}, ui.Rule{Common: ui.Common{Key: "r"}})
	}
	body = append(body, ui.Scroll{
		Common: ui.Common{Key: "sc", Max: &ui.Bounds{H: ui.Lines(26)}},
		Children: ui.Nodes(
			ui.Md{
				Common: ui.Common{
					Key:     "md",
					Actions: &ui.Actions{Menu: []ui.MenuEntry{ui.MenuAct("copy")}},
				},
				Cwd:  a.cwd,
				Text: cur.Content,
			},
		),
	})

	return ui.Overlay{
		Common:   ui.Common{Key: "artifact_modal", Role: "tagy.swarm.modal"},
		Anchor:   ui.AnchorCenter,
		Size:     ui.SizeLG,
		Modal:    true,
		Icon:     "file",
		Head:     ui.Spans(ui.Span{T: cur.Name, S: "strong"}),
		End:      headEnd,
		Foot:     ui.Row{Common: ui.Common{Key: "foot", Role: "omp.actions"}, Align: ui.AlignCenter, Gap: ui.GapSM, Wrap: true, Children: footBtns},
		Children: body,
	}
}

// JumpToSubagentSession loads a worker or subagent conversation while keeping
// the coordinator session on a breadcrumb stack so `Alt+B` returns cleanly.
func (a *App) JumpToSubagentSession(targetSessionID, label string) {
	if strings.TrimSpace(targetSessionID) == "" {
		return
	}
	a.mu.Lock()
	curID := a.sessionID
	curLabel := firstNonEmptyStr(a.sessionName, "Coordinator")
	if curID != "" && curID != targetSessionID {
		a.parentStack = append(a.parentStack, parentSessionCrumb{
			SessionID: curID,
			Label:     curLabel,
		})
	}
	a.viewingSubagentLabel = label
	a.mu.Unlock()

	if err := a.ensureConnectedAndLoad(a.ctx, targetSessionID); err != nil {
		// Pop breadcrumb on failure.
		a.mu.Lock()
		if n := len(a.parentStack); n > 0 && a.parentStack[n-1].SessionID == curID {
			a.parentStack = a.parentStack[:n-1]
		}
		a.viewingSubagentLabel = ""
		a.mu.Unlock()
		a.pushToast("error", "Could not open subagent conversation: "+err.Error())
	}
}

// ReturnToParentSession pops the parent session breadcrumb (`Alt+B`) and reloads the coordinator thread.
func (a *App) ReturnToParentSession() {
	a.mu.Lock()
	if len(a.parentStack) == 0 {
		a.mu.Unlock()
		return
	}
	parent := a.parentStack[len(a.parentStack)-1]
	a.parentStack = a.parentStack[:len(a.parentStack)-1]
	if len(a.parentStack) == 0 {
		a.viewingSubagentLabel = ""
	}
	a.mu.Unlock()

	if err := a.ensureConnectedAndLoad(a.ctx, parent.SessionID); err != nil {
		a.pushToast("error", "Failed to return to parent session: "+err.Error())
	}
}

func (a *App) buildSubagentBreadcrumbBarLocked() tern.Element {
	if len(a.parentStack) == 0 {
		return nil
	}
	parent := a.parentStack[len(a.parentStack)-1]
	subLabel := firstNonEmptyStr(a.viewingSubagentLabel, "subagent")
	return ui.Row{
		Common: ui.Common{Key: "subagent_crumb", Role: "agent.task"},
		Align:  ui.AlignCenter,
		Gap:    ui.GapSM,
		Children: ui.Nodes(
			ui.Icon{Common: ui.Common{Key: "ic", Tone: ui.ToneAccent}, Name: "git-branch"},
			ui.Text{
				Common: ui.Common{Key: "txt", Grow: 1},
				Wrap:   ui.WrapNone,
				Spans: []ui.Span{
					{T: "Viewing ", S: "muted"},
					{T: subLabel, S: "strong accent"},
					{T: " · messages here go directly to this worker", S: "muted"},
				},
			},
			ompButton("back", "← Back to "+parent.Label, "alt+b", "accent", func() {
				go a.ReturnToParentSession()
			}),
		),
	}
}

// OpenAgentsManager opens an interactive Agent & Subagent Manager picker when
// the current session has Swarm workers or delegated subagents; otherwise it
// displays configured custom agents from `agy agents`.
func (a *App) OpenAgentsManager(arg string) {
	if strings.TrimSpace(arg) != "" {
		a.RunAgyCLICard("Antigravity Agents", append([]string{"agents"}, strings.Fields(arg)...)...)
		return
	}

	a.mu.Lock()
	a.swarm.SyncFromDisk(a.sessionID, a.opts.BrainRoots)
	var choices []PickerChoice

	for _, m := range a.swarm.Members {
		nm := "@" + m.Name
		cid := m.ConversationID
		badges := []string{"swarm " + m.Role, m.Status}
		if mdl := compactSwarmModelBadge(m.Model); mdl != "" {
			badges = append(badges, mdl)
		}
		preview := fmt.Sprintf("### `%s`\n\n- **Status**: `%s`\n- **Model**: `%s`\n- **Workspace**: `%s`\n- **Task**: %s",
			nm, m.Status, firstNonEmptyStr(m.Model, "inherit"), m.WorkspaceMode, firstNonEmptyStr(m.Task, m.LastPostLine, "—"))
		choices = append(choices, PickerChoice{
			ID:      "swarm_" + m.Name,
			Label:   nm,
			Detail:  firstNonEmptyStr(m.Task, m.LastPostLine, m.Role),
			Badges:  badges,
			Current: cid != "" && cid == a.sessionID,
			Preview: preview,
			OnPick: func() {
				if cid != "" && cid != a.sessionID {
					a.JumpToSubagentSession(cid, nm)
				} else {
					a.mu.Lock()
					a.swarm.BoardOpen = true
					a.swarm.FilterMember = m.Name
					a.swarm.clampSelections()
					a.mu.Unlock()
					a.requestRedraw()
				}
			},
		})
	}

	for _, turn := range a.turns {
		for _, it := range turn.Items {
			if it.Kind != ItemSubagent || it.Tool == nil {
				continue
			}
			te := it.Tool
			if strings.EqualFold(te.Name, "swarm") {
				continue
			}
			roleName := firstNonEmptyStr(te.SubagentRole, te.Title, "Subagent")
			cid := te.SubagentSessionID
			badges := classifyOrchestrationBadges(roleName, te.SubagentType, te.SubagentWorkspace)
			preview := fmt.Sprintf("### %s\n\n- **Agent Type**: `%s`\n- **Status**: `%s`\n- **Conversation ID**: `%s`\n\n%s",
				roleName, firstNonEmptyStr(te.SubagentType, te.Name), te.Status, firstNonEmptyStr(cid, "pending"),
				firstNonEmptyStr(te.Output, te.SubagentTask))
			choices = append(choices, PickerChoice{
				ID:      "sub_" + te.ID,
				Label:   roleName,
				Detail:  firstNonEmptyStr(te.SubagentTask, te.Status),
				Badges:  badges,
				Preview: preview,
				OnPick: func() {
					if cid != "" {
						a.JumpToSubagentSession(cid, roleName)
					} else {
						a.pushToast("info", roleName+" has not reported a separate conversation ID yet")
					}
				},
			})
		}
	}

	if len(choices) == 0 {
		a.mu.Unlock()
		a.RunAgyCLICard("Antigravity Agents", "agents")
		return
	}

	choices = append(choices, PickerChoice{
		ID:     "custom_agents_cli",
		Label:  "View Custom Agent Definitions (`agy agents`)",
		Detail: "Inspect global and workspace custom agent profiles",
		Badges: []string{"cli"},
		OnPick: func() {
			a.RunAgyCLICard("Antigravity Agents", "agents")
		},
	})

	a.picker = &PickerMenu{
		Title:       "Agent & Subagent Manager",
		Subtitle:    "Select a worker or subagent to open its conversation",
		Icon:        "git-branch",
		Placeholder: "Search active workers & subagents…",
		Noun:        "agents",
		Items:       choices,
	}
	a.mu.Unlock()
	a.requestRedraw()
}

// classifyOrchestrationBadges tags Teamwork, Boost, and Swarm roles (`Sentinel`,
// `Project Orchestrator`, `Critic`, `Challenger`, `Auditor`, `Verifier`, isolated workspaces)
// with clear semantic chips on `ui.Agent` cards.
func classifyOrchestrationBadges(role, agentType, workspaceMode string) []string {
	var out []string
	lower := strings.ToLower(role + " " + agentType)
	switch {
	case strings.Contains(lower, "sentinel"):
		out = append(out, "teamwork sentinel")
	case strings.Contains(lower, "project orchestrator") || strings.Contains(lower, "orchestrator"):
		out = append(out, "orchestrator")
	case strings.Contains(lower, "challenger") || strings.Contains(lower, "critic"):
		out = append(out, "adversarial gate")
	case strings.Contains(lower, "auditor") || strings.Contains(lower, "verifier"):
		out = append(out, "verification gate")
	case strings.EqualFold(agentType, "run_workflow"):
		out = append(out, "workflow")
	}
	if workspaceMode != "" && workspaceMode != "inherit" {
		out = append(out, "ws:"+workspaceMode)
	}
	return out
}

func extractSubagentConversationID(rawOutput json.RawMessage) string {
	if len(rawOutput) == 0 {
		return ""
	}
	var envelope struct {
		ConversationID string `json:"conversationId"`
		Result         struct {
			ConversationID string `json:"conversationId"`
		} `json:"result"`
	}
	if json.Unmarshal(rawOutput, &envelope) == nil {
		if envelope.Result.ConversationID != "" {
			return envelope.Result.ConversationID
		}
		if envelope.ConversationID != "" {
			return envelope.ConversationID
		}
	}
	return ""
}
