package ui

import (
	"encoding/json"
	"fmt"
	"maps"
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
	Editing        bool
	CommentSeq     int
	CommentsByPath map[string][]ui.DocComment
}

type parentSessionCrumb struct {
	SessionID string
	Label     string
}

type artifactScanSnapshot struct {
	sessionID string
	dir       string
	stamps    map[string]fileStamp
}

func cloneArtifactSnapshot(in artifactScanSnapshot) artifactScanSnapshot {
	return artifactScanSnapshot{
		sessionID: in.sessionID,
		dir:       in.dir,
		stamps:    maps.Clone(in.stamps),
	}
}

func probeArtifactsFromDisk(sessionID string, extraBrainRoots []string, prev artifactScanSnapshot) (next artifactScanSnapshot, found []SessionArtifact, newestNano int64, changed bool) {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return artifactScanSnapshot{}, nil, 0, len(prev.stamps) > 0
	}

	dir := ""
	if prev.sessionID == sid && prev.dir != "" {
		if info, err := os.Stat(prev.dir); err == nil && info.IsDir() {
			dir = prev.dir
		}
	}
	if dir == "" {
		dir = locateSessionBrainDir(sid, extraBrainRoots)
	}
	if dir == "" {
		return artifactScanSnapshot{sessionID: sid}, nil, 0, len(prev.stamps) > 0
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		return prev, nil, 0, false
	}

	type mdCandidate struct {
		name    string
		mdPath  string
		modTime time.Time
	}
	var candidates []mdCandidate
	stamps := make(map[string]fileStamp)

	for _, ent := range entries {
		if ent.IsDir() || strings.HasPrefix(ent.Name(), ".") {
			continue
		}
		if !strings.HasSuffix(strings.ToLower(ent.Name()), ".md") {
			continue
		}
		info, iErr := ent.Info()
		if iErr != nil {
			continue
		}
		mdPath := filepath.Join(dir, ent.Name())
		stamps[ent.Name()] = fileStamp{size: info.Size(), modNano: info.ModTime().UnixNano()}
		if metaSt, ok := statStamp(mdPath + ".metadata.json"); ok {
			stamps[ent.Name()+".metadata.json"] = metaSt
		}
		candidates = append(candidates, mdCandidate{
			name:    ent.Name(),
			mdPath:  mdPath,
			modTime: info.ModTime(),
		})
	}

	next = artifactScanSnapshot{
		sessionID: sid,
		dir:       dir,
		stamps:    stamps,
	}
	if prev.sessionID == sid && prev.dir == dir && maps.Equal(prev.stamps, stamps) {
		return next, nil, 0, false
	}

	for _, cand := range candidates {
		metaPath := cand.mdPath + ".metadata.json"
		summary := ""
		lowerName := strings.ToLower(cand.name)
		reqFeedback := strings.HasPrefix(lowerName, "teamwork_prompt_") || strings.Contains(lowerName, "plan")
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
		rawBody, bErr := os.ReadFile(cand.mdPath)
		if bErr != nil {
			continue
		}
		if cand.modTime.UnixNano() > newestNano {
			newestNano = cand.modTime.UnixNano()
		}
		found = append(found, SessionArtifact{
			Name:            cand.name,
			Path:            cand.mdPath,
			Summary:         summary,
			RequestFeedback: reqFeedback,
			UpdatedAt:       cand.modTime,
			Content:         string(rawBody),
		})
	}

	sort.Slice(found, func(i, j int) bool {
		return found[i].UpdatedAt.After(found[j].UpdatedAt)
	})
	return next, found, newestNano, true
}

// syncArtifactsUnlocked scans session Markdown artifacts outside `a.mu` and commits
// any detected changes under a brief lock.
func (a *App) syncArtifactsUnlocked() bool {
	a.mu.Lock()
	sid := a.sessionID
	roots := slices.Clone(a.opts.BrainRoots)
	prev := cloneArtifactSnapshot(a.artifactSnap)
	a.mu.Unlock()

	if strings.TrimSpace(sid) == "" {
		return false
	}
	next, found, newestNano, changed := probeArtifactsFromDisk(sid, roots, prev)

	a.mu.Lock()
	defer a.mu.Unlock()
	if a.sessionID != sid {
		return false
	}
	a.artifactSnap = next
	if !changed {
		return false
	}
	return a.applyScannedArtifactsLocked(found, newestNano)
}

// syncArtifactsLocked refreshes session artifacts when the caller already holds `a.mu`.
// Unchanged files incur zero `os.ReadFile` calls via `artifactSnap` stamp checks.
func (a *App) syncArtifactsLocked() bool {
	if strings.TrimSpace(a.sessionID) == "" {
		return false
	}
	next, found, newestNano, changed := probeArtifactsFromDisk(a.sessionID, a.opts.BrainRoots, a.artifactSnap)
	a.artifactSnap = next
	if !changed {
		return false
	}
	return a.applyScannedArtifactsLocked(found, newestNano)
}

func (a *App) applyScannedArtifactsLocked(found []SessionArtifact, newestNano int64) bool {
	prevStamp := a.artifactsStamp
	prevLen := len(a.artifacts)
	a.artifacts = found
	a.artifactsStamp = newestNano
	if a.artifactModal.SelectedIndex >= len(found) {
		a.artifactModal.SelectedIndex = 0
	}
	return newestNano != prevStamp || len(found) != prevLen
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
	a.syncArtifactsUnlocked()
	a.mu.Lock()
	if len(a.artifacts) == 0 {
		a.enqueueToastLocked(ui.ToneInfo, "No artifacts in this conversation yet")
		a.mu.Unlock()
		a.requestRedraw()
		return
	}
	a.closeTransientPanelsLocked()
	a.artifactModal.Open = true
	a.artifactModal.Editing = false
	a.artifactModal.SelectedIndex = max(0, min(a.artifactModal.SelectedIndex, len(a.artifacts)-1))
	a.mu.Unlock()
	a.requestRedraw()
}

// AddArtifactComment records or updates a margin comment on an artifact document.
func (a *App) AddArtifactComment(artifactPath, quote, note string, at *int) string {
	a.mu.Lock()
	id := a.upsertArtifactCommentLocked(artifactPath, "", quote, note, at)
	a.mu.Unlock()
	a.requestRedraw()
	return id
}

func (a *App) upsertArtifactCommentLocked(artifactPath, commentID, quote, note string, at *int) string {
	note = strings.TrimSpace(note)
	if artifactPath == "" || note == "" {
		return ""
	}
	if a.artifactModal.CommentsByPath == nil {
		a.artifactModal.CommentsByPath = make(map[string][]ui.DocComment)
	}
	list := a.artifactModal.CommentsByPath[artifactPath]
	if commentID != "" {
		for i := range list {
			if list[i].ID == commentID {
				list[i].Note = note
				a.artifactModal.CommentsByPath[artifactPath] = list
				return commentID
			}
		}
	}
	a.artifactModal.CommentSeq++
	id := fmt.Sprintf("c%d", a.artifactModal.CommentSeq)
	list = append(list, ui.DocComment{
		ID:    id,
		Quote: strings.TrimSpace(quote),
		At:    at,
		Note:  note,
	})
	a.artifactModal.CommentsByPath[artifactPath] = list
	return id
}

func (a *App) deleteArtifactCommentLocked(artifactPath, commentID string) {
	if artifactPath == "" || commentID == "" || a.artifactModal.CommentsByPath == nil {
		return
	}
	list := a.artifactModal.CommentsByPath[artifactPath]
	list = slices.DeleteFunc(list, func(c ui.DocComment) bool {
		return c.ID == commentID
	})
	if len(list) == 0 {
		delete(a.artifactModal.CommentsByPath, artifactPath)
	} else {
		a.artifactModal.CommentsByPath[artifactPath] = list
	}
}

func (a *App) applyArtifactEdit(artifactPath, newText string) {
	if artifactPath == "" {
		return
	}
	_ = os.WriteFile(artifactPath, []byte(newText), 0o644)
	var modTime time.Time
	if info, err := os.Stat(artifactPath); err == nil {
		modTime = info.ModTime()
	}
	a.mu.Lock()
	for i := range a.artifacts {
		if a.artifacts[i].Path == artifactPath {
			a.artifacts[i].Content = newText
			if !modTime.IsZero() {
				a.artifacts[i].UpdatedAt = modTime
				if modTime.UnixNano() > a.artifactsStamp {
					a.artifactsStamp = modTime.UnixNano()
				}
			}
			break
		}
	}
	a.mu.Unlock()
	a.requestRedraw()
}

func formatArtifactFeedbackPrompt(artName string, comments []ui.DocComment) string {
	var b strings.Builder
	b.WriteString("Feedback on `")
	b.WriteString(artName)
	b.WriteString("`:\n\n")
	for i, c := range comments {
		fmt.Fprintf(&b, "%d. ", i+1)
		if c.Quote != "" {
			quoted := strings.ReplaceAll(strings.TrimSpace(c.Quote), "\n", "\n   > ")
			fmt.Fprintf(&b, "> %s\n   ", quoted)
		}
		b.WriteString(strings.TrimSpace(c.Note))
		b.WriteByte('\n')
	}
	return strings.TrimSpace(b.String())
}

func (a *App) handleArtifactModalKeyLocked(k tern.Key) bool {
	if !a.artifactModal.Open {
		return false
	}
	if a.artifactModal.Editing {
		if k.Is("escape") {
			a.artifactModal.Editing = false
		}
		return true
	}
	if len(a.artifacts) == 0 {
		a.artifactModal.Open = false
		return true
	}
	idx := max(0, min(a.artifactModal.SelectedIndex, len(a.artifacts)-1))
	cur := a.artifacts[idx]

	switch {
	case k.Is("escape"), k.Is("q"):
		a.artifactModal.Open = false
		a.artifactModal.Editing = false
		return true

	case k.Is("[") && len(a.artifacts) > 1:
		a.artifactModal.SelectedIndex = (idx - 1 + len(a.artifacts)) % len(a.artifacts)
		return true

	case k.Is("]") && len(a.artifacts) > 1:
		a.artifactModal.SelectedIndex = (idx + 1) % len(a.artifacts)
		return true

	case k.Is("c"):
		contentCopy := cur.Content
		go func() {
			if err := writeSystemClipboard(contentCopy); err != nil {
				a.pushToast("error", "Clipboard error: "+err.Error())
			} else {
				a.pushToast("success", "Copied Markdown to clipboard")
			}
		}()
		return true

	case k.Is("enter") && !a.running:
		comments := slices.Clone(a.artifactModal.CommentsByPath[cur.Path])
		if len(comments) > 0 {
			prompt := formatArtifactFeedbackPrompt(cur.Name, comments)
			delete(a.artifactModal.CommentsByPath, cur.Path)
			a.artifactModal.Open = false
			go a.SubmitPrompt(prompt)
			return true
		}
		if cur.RequestFeedback {
			a.artifactModal.Open = false
			a.artifactModal.DismissedStamp = a.artifactsStamp
			go a.SubmitPrompt("Proceed with the plan.")
			return true
		}
	}
	return true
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
		badgeText = "Plan"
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
		ui.Button{
			Common: ui.Common{
				Key: "review",
				OnClick: func(*tern.Action) {
					a.OpenArtifactViewer()
				},
			},
			Text:    "Review",
			Keys:    []string{"ctrl", "r"},
			Size:    ui.SizeSM,
			Variant: ui.ButtonDefault,
		},
	)
	if top.RequestFeedback && !a.running {
		kids = append(kids, ui.Button{
			Common: ui.Common{
				Key: "proceed",
				OnClick: func(*tern.Action) {
					a.mu.Lock()
					a.artifactModal.DismissedStamp = a.artifactsStamp
					a.mu.Unlock()
					a.requestRedraw()
					go a.SubmitPrompt("Proceed with the plan.")
				},
			},
			Text:    "Proceed",
			Size:    ui.SizeSM,
			Variant: ui.ButtonPrimary,
		})
	}
	kids = append(kids, ui.Button{
		Common: ui.Common{
			Key:   "hide",
			Title: "Dismiss banner",
			OnClick: func(*tern.Action) {
				a.mu.Lock()
				a.artifactModal.DismissedStamp = a.artifactsStamp
				a.mu.Unlock()
				a.requestRedraw()
			},
		},
		Icon:    "x",
		Size:    ui.SizeSM,
		Variant: ui.ButtonQuiet,
	})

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
	curPath := cur.Path
	curName := cur.Name
	var comments []ui.DocComment
	if a.artifactModal.CommentsByPath != nil {
		comments = slices.Clone(a.artifactModal.CommentsByPath[curPath])
	}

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
							a.artifactModal.Editing = false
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

	supportsDoc := a.session == nil || a.session.Caps().HasKind("doc")

	var footBtns []tern.Element
	hasPrimary := false
	if len(comments) > 0 && !a.running {
		hasPrimary = true
		fbLabel := "Send Feedback"
		if len(comments) > 1 {
			fbLabel = fmt.Sprintf("Send Feedback (%d)", len(comments))
		}
		footBtns = append(footBtns, ui.Button{
			Common: ui.Common{
				Key: "feedback",
				OnClick: func(*tern.Action) {
					a.mu.Lock()
					pending := slices.Clone(a.artifactModal.CommentsByPath[curPath])
					delete(a.artifactModal.CommentsByPath, curPath)
					a.artifactModal.Open = false
					a.artifactModal.Editing = false
					a.mu.Unlock()
					a.requestRedraw()
					if len(pending) > 0 {
						go a.SubmitPrompt(formatArtifactFeedbackPrompt(curName, pending))
					}
				},
			},
			Text:    fbLabel,
			Keys:    []string{"enter"},
			Size:    ui.SizeSM,
			Variant: ui.ButtonPrimary,
		})
	}
	if cur.RequestFeedback && !a.running {
		approveVariant := ui.ButtonPrimary
		var approveKeys []string
		if hasPrimary {
			approveVariant = ui.ButtonDefault
		} else {
			approveKeys = []string{"enter"}
		}
		footBtns = append(footBtns, ui.Button{
			Common: ui.Common{
				Key: "approve",
				OnClick: func(*tern.Action) {
					a.mu.Lock()
					a.artifactModal.Open = false
					a.artifactModal.Editing = false
					a.artifactModal.DismissedStamp = a.artifactsStamp
					a.mu.Unlock()
					a.requestRedraw()
					go a.SubmitPrompt("Proceed with the plan.")
				},
			},
			Text:    "Proceed",
			Keys:    approveKeys,
			Size:    ui.SizeSM,
			Variant: approveVariant,
		})
	}
	contentCopy := cur.Content
	footBtns = append(footBtns, ui.Button{
		Common: ui.Common{
			Key: "copy",
			OnClick: func(*tern.Action) {
				if err := writeSystemClipboard(contentCopy); err != nil {
					a.pushToast("error", "Clipboard error: "+err.Error())
				} else {
					a.pushToast("success", "Copied Markdown to clipboard")
				}
			},
		},
		Text:    "Copy",
		Keys:    []string{"c"},
		Size:    ui.SizeSM,
		Variant: ui.ButtonDefault,
	})
	footBtns = append(footBtns, ui.Spacer{Common: ui.Common{Key: "sp", Grow: 1}})
	if supportsDoc {
		footBtns = append(footBtns, ui.Text{
			Common: ui.Common{Key: "doc_hint"},
			Spans:  []ui.Span{{T: "Double-click to edit · Select text to comment", S: "muted"}},
		})
	}
	footBtns = append(footBtns, ui.Button{
		Common: ui.Common{
			Key: "close",
			OnClick: func(*tern.Action) {
				a.mu.Lock()
				a.artifactModal.Open = false
				a.artifactModal.Editing = false
				a.mu.Unlock()
				a.requestRedraw()
			},
		},
		Text:    "Close",
		Keys:    []string{"esc"},
		Size:    ui.SizeSM,
		Variant: ui.ButtonQuiet,
	})

	var docNode tern.Element
	if supportsDoc {
		docNode = ui.Doc{
			Common: ui.Common{
				Key: "doc",
				OnEditing: func(ev *tern.Editing) {
					a.mu.Lock()
					a.artifactModal.Editing = ev.On
					a.mu.Unlock()
				},
				OnChange: func(ev *tern.Change) {
					a.applyArtifactEdit(curPath, ev.Text)
				},
				OnComment: func(ev *tern.Comment) {
					a.mu.Lock()
					a.upsertArtifactCommentLocked(curPath, ev.Comment, ev.Quote, ev.Note, ev.At)
					a.mu.Unlock()
					a.requestRedraw()
				},
				OnUncomment: func(ev *tern.Uncomment) {
					a.mu.Lock()
					a.deleteArtifactCommentLocked(curPath, ev.Comment)
					a.mu.Unlock()
					a.requestRedraw()
				},
			},
			Text:     cur.Content,
			Edit:     true,
			Comment:  true,
			Comments: comments,
		}
	} else {
		docNode = ui.Md{
			Common: ui.Common{
				Key:     "md",
				Actions: &ui.Actions{Menu: []ui.MenuEntry{ui.MenuAct("copy")}},
			},
			Cwd:  a.cwd,
			Text: cur.Content,
		}
	}

	var body []tern.Element
	if cur.Summary != "" {
		body = append(body, ui.Text{
			Common: ui.Common{Key: "sum"},
			Spans:  []ui.Span{{T: cur.Summary, S: "muted"}},
			Wrap:   ui.WrapWord,
		}, ui.Rule{Common: ui.Common{Key: "r"}})
	}
	body = append(body, ui.Scroll{
		Common:   ui.Common{Key: "sc", Grow: 1},
		Children: ui.Nodes(docNode),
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
			ui.Icon{Common: ui.Common{Key: "ic", Tone: ui.ToneAccent}, Name: ui.IconBranch},
			ui.Text{
				Common: ui.Common{Key: "txt", Grow: 1},
				Wrap:   ui.WrapNone,
				Spans: []ui.Span{
					{T: "Viewing ", S: "muted"},
					{T: subLabel, S: "strong accent"},
				},
			},
			ui.Button{
				Common: ui.Common{
					Key: "back",
					OnClick: func(*tern.Action) {
						go a.ReturnToParentSession()
					},
				},
				Icon:    "arrow-left",
				Text:    parent.Label,
				Keys:    []string{"alt", "b"},
				Size:    ui.SizeSM,
				Variant: ui.ButtonDefault,
			},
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

	a.closeTransientPanelsLocked()
	a.picker = &PickerMenu{
		Title:       "Agent & Subagent Manager",
		Subtitle:    "Select a worker or subagent to open its conversation",
		Icon:        ui.IconBranch,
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
