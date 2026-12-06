package ui

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/XYZ1024-alt/tern-agy/internal/acp"
	"github.com/XYZ1024-alt/tern-agy/internal/pathutil"
	"github.com/stencil-hq/tern-sdk/go/tern"
	"github.com/stencil-hq/tern-sdk/go/tern/ui"
)

// surfaceStylesheet supplements Tern's built-in `omp-*.css` chat skins.
// We hide omp's own mark (`div.sf-deco.sf-brand`), strip the default image
// frame around our crisp 12x10 rainbow pixel-art `A` logo inside `omp.welcome`,
// and keep dock status rows aligned with the centered 736px composer column.
const surfaceStylesheet = `
.sf-deco.sf-brand { display: none !important; }

/* Eliminate omp's large pi burst mark (.sf-slot::after) while keeping the drifting horizon band (.sf-slot::before). */
.sf-slot::after,
.sf-slot.open::after {
	content: none !important;
	display: none !important;
	background: none !important;
	background-image: none !important;
	animation: none !important;
	opacity: 0 !important;
}
.sf-slot.open::before {
	--rd-omp:
		light-dark(#e07a1f, #f2922e), light-dark(#4ea854, #7cc251), light-dark(#0f9fb5, #5ad8e6),
		#3d89fb;
	animation:
		rd-fade-in 0.45s var(--out) 0s both,
		rd-intro-clock 3600s steps(36000) infinite !important;
}
.sf-col:not([data-role]):has(> [data-role^='omp.editor']) {
	--rd-aurora:
		light-dark(#e07a1f, #f2922e), light-dark(#4ea854, #7cc251), light-dark(#0f9fb5, #5ad8e6),
		#3d89fb, light-dark(#e07a1f, #f2922e);
}

.sf-image[data-role='tagy.logo'] {
	width: 54px !important;
	height: 45px !important;
	background: transparent !important;
	box-shadow: none !important;
	border: none !important;
	border-radius: 0 !important;
	pointer-events: none !important;
	flex: none !important;
}
.sf-image[data-role='tagy.logo'] .sf-img-svg {
	width: 54px !important;
	height: 45px !important;
	display: block !important;
	background: transparent !important;
	box-shadow: none !important;
	border: none !important;
	shape-rendering: crispEdges;
}
.sf-row[data-role='omp.welcome.tip'] {
	justify-content: center;
	max-width: 640px;
}
[data-role='omp.welcome'],
[data-role='omp.welcome'] > .sf-card-body,
[data-role='omp.welcome.lockup'],
[data-role='omp.welcome.lockup'] > .sf-col,
[data-role='omp.welcome.wordmark'],
[data-role='omp.welcome.version'] {
	overflow: visible !important;
	clip-path: none !important;
}
[data-role='omp.welcome.lockup'] {
	height: auto !important;
	min-height: 56px !important;
}
[data-role='omp.welcome.wordmark'] {
	line-height: 1.12 !important;
}
[data-role='omp.welcome.version'] {
	line-height: 1.35 !important;
	margin-top: 2px !important;
}

.sf-card[data-role='agent.local'] {
	font-family: var(--sans);
	border-radius: 12px;
}
.sf-card[data-role='agent.local'] > .sf-card-head {
	padding: 12px 16px 2px;
	font: 600 13.5px/1.3 var(--sans);
}
.sf-card[data-role='agent.local'] > .sf-card-body {
	padding: 4px 16px 14px;
	gap: 10px;
}

.sf-row:is([data-role='omp.working'], [data-role='agent.task'], [data-role='tagy.dock.row']),
.sf-col[data-role='omp.queue'] {
	width: calc(100% - 24px);
	max-width: 736px;
	margin: 0 auto !important;
	padding: 0 4px !important;
	box-sizing: border-box;
}
.sf-row[data-role='omp.working'] { margin-bottom: 10px !important; }
.sf-row:is([data-role='agent.task'], [data-role='tagy.dock.row']) { margin-bottom: 6px !important; }
.sf-col[data-role='omp.queue'] { margin-bottom: 8px !important; }
.sf-row[data-role='agent.task'] > * { min-width: 0; }
.sf-row[data-role='agent.task'] > .sf-agent { overflow: hidden; }
.sf-row[data-role='agent.task'] > :is(.sf-icon, .sf-spinner, .sf-badge, .sf-btn, [data-role='tagy.swarm.title']) { flex: none; }
.sf-agent-row { min-width: 0; }
.sf-agent-row > .sf-agent-name { min-width: 0; flex: 0 1 auto; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.sf-agent-row > :is(.sf-agent-g, .sf-badge, .sf-agent-stats) { flex: none; }

.sf-col[data-role='omp.editor']:has(> [data-role='omp.composer.context']) {
	margin-top: 16px !important;
}

.sf-col[data-role='omp.editor'] > [data-role='omp.composer.chips'] {
	overflow: visible !important;
	padding: 2px 4px 2px 0;
	gap: 10px !important;
}
.sf-image[data-role='tagy.composer.thumb'] {
	position: relative;
	flex: none !important;
	width: 68px !important;
	height: 68px !important;
	border-radius: 10px !important;
	overflow: visible !important;
	background: var(--well, var(--l1));
	box-shadow: inset 0 0 0 1px var(--l2) !important;
	transition: box-shadow 0.16s var(--ease), transform 0.16s var(--ease);
}
.sf-image[data-role='tagy.composer.thumb'] > .sf-img-frame,
.sf-image[data-role='tagy.composer.thumb'] > .sf-img-card {
	width: 68px !important;
	height: 68px !important;
	max-width: 68px !important;
	max-height: 68px !important;
	border-radius: 10px !important;
	object-fit: cover !important;
	box-shadow: none !important;
	box-sizing: border-box;
	display: block;
}
.sf-image[data-role='tagy.composer.thumb']:hover {
	box-shadow: inset 0 0 0 1px var(--l4, var(--l3)) !important;
}
.sf-image[data-role='tagy.composer.thumb'] > .sf-img-over {
	overflow: visible !important;
	padding: 0 !important;
	pointer-events: none !important;
}
.sf-row[data-role='tagy.thumb.rm'] {
	position: absolute;
	top: -6px;
	right: -6px;
	display: flex !important;
	align-items: center !important;
	justify-content: center !important;
	width: 20px !important;
	height: 20px !important;
	padding: 0 !important;
	border-radius: 999px !important;
	background: var(--pop-bg, var(--card)) !important;
	color: var(--t2) !important;
	box-shadow: 0 0 0 0.5px var(--pop-edge, var(--l3)), 0 1px 3px rgb(0 0 0 / 24%) !important;
	pointer-events: auto !important;
	cursor: pointer !important;
	opacity: 0;
	transform: scale(0.85);
	transition: opacity 0.14s var(--ease), transform 0.18s var(--out), color 0.12s var(--ease), background-color 0.12s var(--ease);
}
.sf-row[data-role='tagy.thumb.rm'] .sf-icon,
.sf-row[data-role='tagy.thumb.rm'] .ico {
	width: 11px !important;
	height: 11px !important;
}
.sf-image[data-role='tagy.composer.thumb']:hover .sf-row[data-role='tagy.thumb.rm'] {
	opacity: 1;
	transform: scale(1);
}
.sf-row[data-role='tagy.thumb.rm']:hover {
	color: var(--t1) !important;
	background: var(--l2) !important;
}

[data-role='tagy.perm.modal'] .sf-ov-body,
[data-role='tagy.shortcuts.modal'] .sf-ov-body,
[data-role='tagy.usage.modal'] .sf-ov-body,
[data-role='tagy.questions.modal'] .sf-ov-body,
[data-role='tagy.swarm.modal'] .sf-ov-body {
	gap: 12px;
	padding: 8px 16px 14px;
}
[data-role='tagy.swarm.modal'] .sf-ov-body {
	display: flex;
	flex-direction: column;
	min-height: 0;
}
[data-role='tagy.swarm.modal'] .sf-ov-body > .sf-split,
[data-role='tagy.swarm.modal'] .sf-ov-body > .sf-scroll {
	flex: 1 1 auto !important;
	min-height: 440px;
	height: calc(100vh - 170px) !important;
	max-height: none !important;
}
[data-role='tagy.swarm.modal'] .sf-split .sf-card {
	height: 100%;
	display: flex;
	flex-direction: column;
	min-height: 0;
}
[data-role='tagy.swarm.modal'] .sf-split .sf-card > .sf-card-body {
	flex: 1 1 auto;
	min-height: 0;
	display: flex;
	flex-direction: column;
}
[data-role='tagy.swarm.modal'] .sf-split :is(.sf-list, .sf-scroll) {
	flex: 1 1 auto;
	max-height: none !important;
	min-height: 0;
}
.sf-md ol, .sf-md ul { padding-left: 24px; }
.sf-md .sf-t-path { font-family: var(--mono); font-size: 0.92em; }
`

// BuildViewLocked constructs the complete 3-region TSP `tern.View` (`Main`,
// `Dock`, `Layer`). Caller must hold `a.mu`.
func (a *App) BuildViewLocked() tern.View {
	return tern.View{
		Main:  a.buildMainRegionLocked(),
		Dock:  a.buildDockRegionLocked(),
		Layer: a.buildLayerRegionLocked(),
	}
}

func (a *App) buildMainRegionLocked() tern.Nodes {
	var nodes tern.Nodes
	for _, turn := range a.turns {
		if turn.User != nil {
			nodes = append(nodes, a.buildUserPromptNodeLocked(turn.User))
		}
		var replyChildren []tern.Element
		for _, it := range turn.Items {
			if el := a.buildTurnItemNodeLocked(it); el != nil {
				replyChildren = append(replyChildren, el)
			}
		}
		if turn.Footer != nil {
			if f := a.buildTurnFooterNodeLocked(turn, turn.Footer); f != nil {
				replyChildren = append(replyChildren, f)
			}
		}
		if len(replyChildren) > 0 {
			nodes = append(nodes, ui.Col{
				Common:   ui.Common{Key: turn.ID + "_r", Role: "omp.assistant"},
				Children: replyChildren,
			})
		}
	}

	if len(nodes) == 0 {
		nodes = append(nodes, a.buildWelcomeCardLocked())
	}
	return nodes
}

// buildWelcomeCardLocked mirrors Tern's native `omp` welcome layout 1:1:
//  1. `omp.welcome.lockup` row: `agy` rainbow pixel-art `A` mark on the left,
//     large bold `omp.welcome.wordmark` ("Antigravity") + `omp.welcome.version` on the right.
//  2. `omp.welcome.tip` row: amber lightbulb icon + concise `agy` mode/shortcut hint.
//
// With no starter button clutter, Tern seats the floating composer right below this
// lockup in the center of the viewport over the shockwave horizon.
func (a *App) buildWelcomeCardLocked() tern.Element {
	verLine := "CLI"
	if a.agentVer != "" {
		verLine = "v" + strings.TrimPrefix(a.agentVer, "v")
	}
	if a.tierName != "" {
		verLine += " · " + a.tierName
	}

	var logoNode tern.Element
	if a.logoBlobID != "" {
		logoNode = ui.Image{
			Common: ui.Common{Key: "logo", Role: "tagy.logo"},
			Blob:   a.logoBlobID,
			Alt:    "Antigravity",
			W:      54,
			H:      45,
		}
	} else {
		logoNode = ui.Icon{
			Common: ui.Common{Key: "logo", Tone: ui.ToneAccent},
			Name:   "sparkle",
		}
	}

	brandCol := ui.Col{
		Common: ui.Common{Key: "brand"},
		Gap:    ui.GapNone,
		Children: ui.Nodes(
			ui.Text{
				Common: ui.Common{Key: "wordmark", Role: "omp.welcome.wordmark"},
				Spans:  []ui.Span{{T: "Antigravity", S: "strong"}},
			},
			ui.Text{
				Common: ui.Common{Key: "version", Role: "omp.welcome.version"},
				Spans:  []ui.Span{{T: verLine, S: "dim mono"}},
			},
		),
	}

	tipSpans := buildModeTipSpans(a.modeValue)

	return ui.Card{
		Common: ui.Common{Key: "welcome", Role: "omp.welcome"},
		Children: ui.Nodes(
			ui.Row{
				Common:   ui.Common{Key: "lockup", Role: "omp.welcome.lockup"},
				Align:    ui.AlignCenter,
				Gap:      ui.GapMD,
				Children: ui.Nodes(logoNode, brandCol),
			},
			ui.Row{
				Common: ui.Common{Key: "tip", Role: "omp.welcome.tip"},
				Align:  ui.AlignStart,
				Gap:    ui.GapSM,
				Children: ui.Nodes(
					ui.Icon{Common: ui.Common{Key: "ic", Tone: ui.ToneWarning}, Name: "lightbulb"},
					ui.Text{Common: ui.Common{Key: "txt"}, Spans: tipSpans},
				),
			},
		),
	}
}

func buildModeTipSpans(mode string) []ui.Span {
	var desc string
	switch mode {
	case "accept-edits":
		desc = "Accept edits mode: file edits auto-approved, shell commands ask"
	case "plan":
		desc = "Plan mode: explore and design before making changes"
	case "default":
		desc = "Ask mode: edits and commands ask for confirmation"
	default:
		desc = "Auto mode: edits & safe commands auto-approved"
	}
	return []ui.Span{
		{T: desc + " · ", S: "muted"},
		{T: "Shift+Tab", S: "code"},
		{T: " mode · ", S: "muted"},
		{T: "?", S: "code"},
		{T: " shortcuts", S: "muted"},
	}
}

func (a *App) buildUserPromptNodeLocked(u *TurnItem) tern.Element {
	var kids []tern.Element
	if !u.StartedAt.IsZero() {
		kids = append(kids, ui.Row{
			Common: ui.Common{Key: "tools", Role: "omp.user.tools"},
			Gap:    ui.GapXS,
			Align:  ui.AlignCenter,
			Children: ui.Nodes(
				ui.Text{
					Common: ui.Common{Key: "time", Role: "omp.user.time", Title: u.StartedAt.Local().Format("Jan 2 15:04:05")},
					Spans:  []ui.Span{{T: u.StartedAt.Local().Format("15:04"), S: "dim mono"}},
				},
			),
		})
	}
	if len(u.Images) > 0 {
		var imgNodes []tern.Element
		for i, img := range u.Images {
			blobID := img.BlobID
			if blobID == "" && a.blobCache != nil {
				blobID = a.blobCache[img.Path]
			}
			alt := img.Name
			if alt == "" {
				alt = fmt.Sprintf("Image #%d", i+1)
			}
			imgNodes = append(imgNodes, ui.Image{
				Common: ui.Common{
					Key:   firstNonEmptyStr(img.ID, fmt.Sprintf("img_%d", i)),
					Role:  "omp.user.image",
					Title: alt,
				},
				Blob: blobID,
				Alt:  alt,
				Path: img.Path,
				W:    float64(img.Width),
				H:    float64(img.Height),
			})
		}
		kids = append(kids, ui.Row{
			Common:   ui.Common{Key: "images", Role: "omp.user.images"},
			Wrap:     true,
			Children: imgNodes,
		})
	}
	if len(u.Files) > 0 {
		var spans []ui.Span
		for i, f := range u.Files {
			if i > 0 {
				spans = append(spans, ui.Span{T: "  "})
			}
			spans = append(spans, ui.Span{T: "@" + f, S: "path accent"})
		}
		kids = append(kids, ui.Text{Common: ui.Common{Key: "files"}, Spans: spans})
	}
	if strings.TrimSpace(u.Text) != "" {
		kids = append(kids, ui.Md{
			Common: ui.Common{
				Key:     "text",
				Actions: &ui.Actions{Menu: []ui.MenuEntry{ui.MenuAct("copy")}},
			},
			Cwd:  a.cwd,
			Text: u.Text,
		})
	}
	return ui.Card{
		Common:   ui.Common{Key: u.ID, Role: "omp.user"},
		Children: kids,
	}
}

func (a *App) buildTurnItemNodeLocked(it *TurnItem) tern.Element {
	switch it.Kind {
	case ItemThought:
		if strings.TrimSpace(it.Text) == "" {
			return nil
		}
		role := "omp.thinking"
		var head ui.Rich
		collapsed := a.autoFold && !a.expandAll && !it.Streaming
		if it.Streaming {
			role = "omp.thinking.live"
			head = ui.Spans(ui.Span{T: "Thinking…", S: "muted", Fx: ui.FxShimmer})
		} else if !it.EndedAt.IsZero() && it.EndedAt.After(it.StartedAt) {
			d := it.EndedAt.Sub(it.StartedAt).Round(time.Second)
			if d < time.Second {
				d = it.EndedAt.Sub(it.StartedAt)
			}
			head = ui.Spans(ui.Span{T: "Thought for " + formatDuration(d), S: "muted"})
		} else {
			head = ui.Spans(ui.Span{T: "Thought", S: "muted"})
		}
		return ui.Section{
			Common:      ui.Common{Key: it.ID, Role: role},
			Head:        head,
			Collapsible: true,
			Collapsed:   collapsed,
			Children:    ui.Nodes(ui.Md{Common: ui.Common{Key: "body"}, Text: it.Text, Stream: it.Streaming}),
		}

	case ItemTool:
		if it.Tool == nil {
			return nil
		}
		return a.buildToolCardLocked(it.ID, it.Tool)

	case ItemSubagent:
		if it.Tool == nil {
			return nil
		}
		return a.buildSubagentNodeLocked(it.ID, it.Tool)

	case ItemMessage:
		if strings.TrimSpace(it.Text) == "" {
			return nil
		}
		return ui.Md{
			Common: ui.Common{
				Key:     it.ID,
				Actions: &ui.Actions{Menu: []ui.MenuEntry{ui.MenuAct("copy")}},
			},
			Text:   it.Text,
			Stream: it.Streaming,
			Cwd:    a.cwd,
		}

	case ItemNotice:
		return ui.Card{
			Common:      ui.Common{Key: it.ID, Tone: it.Tone, Role: "agent.local"},
			Head:        ui.Spans(ui.Span{T: it.Title, S: "strong"}),
			Collapsible: true,
			Children:    ui.Nodes(ui.Md{Common: ui.Common{Key: "md"}, Text: it.Text}),
		}
	}
	return nil
}

func (a *App) buildToolCardLocked(key string, t *ToolEntry) tern.Element {
	iconName, verb := classifyToolVerb(t)
	runState := mapToolRunState(t.Status)

	var meta []ui.Rich
	var body []tern.Element

	totalAdd, totalDel := 0, 0
	for i, d := range t.Diffs {
		totalAdd += d.Added
		totalDel += d.Deleted
		body = append(body, ui.Diff{
			Common: ui.Common{Key: fmt.Sprintf("diff%d", i)},
			Path:   d.Path,
			Text:   d.Unified,
			Mode:   ui.DiffAuto,
		})
	}
	if totalAdd > 0 || totalDel > 0 {
		meta = append(meta, ui.T(fmt.Sprintf("+%d −%d", totalAdd, totalDel)))
	}

	if t.Command != "" && strings.Contains(t.Command, "\n") {
		body = append(body, ui.Code{
			Common: ui.Common{Key: "cmd"},
			Lang:   "bash",
			Text:   t.Command,
			Wrap:   true,
		})
	}
	if out := strings.TrimRight(t.Output, "\r\n"); out != "" {
		body = append(body, ui.Ansi{
			Common:  ui.Common{Key: "out", Role: "omp.tool.bash.output"},
			Text:    out,
			Preview: ui.PreviewTail(8),
			Follow:  runState == ui.Running,
		})
	}

	hasDiff := len(t.Diffs) > 0
	isReadOrSearch := iconName == "read" || iconName == "search"
	collapsed := !a.expandAll && !hasDiff && runState == ui.Done
	var frame ui.ToolFrame
	if isReadOrSearch && !hasDiff {
		frame = ui.FrameInline
	}

	var copyParts []string
	if t.Command != "" {
		copyParts = append(copyParts, "$ "+t.Command)
	}
	for _, d := range t.Diffs {
		if d.Unified != "" {
			copyParts = append(copyParts, d.Unified)
		}
	}
	if out := strings.TrimRight(t.Output, "\r\n"); out != "" {
		copyParts = append(copyParts, stripANSICodes(out))
	}
	copyPayload := strings.Join(copyParts, "\n\n")

	var toolActions map[string]func(*tern.Action)
	if copyPayload != "" {
		toolActions = map[string]func(*tern.Action){
			"copy": func(*tern.Action) {
				if err := writeSystemClipboard(copyPayload); err != nil {
					a.pushToast("error", "Clipboard copy failed: "+err.Error())
				} else {
					a.pushToast("success", "Copied tool output to clipboard")
				}
			},
		}
	}

	node := ui.Tool{
		CommonWithoutTitle: ui.CommonWithoutTitle{Key: key, OnAction: toolActions},
		Name:               iconName,
		Title:              ui.T(verb),
		Target:             ui.T(firstNonEmptyStr(firstLineOnly(t.Target), t.Title)),
		TargetKind:         t.TargetKind,
		Meta:               meta,
		Status:             runState,
		Frame:              frame,
		Approved:           t.Approved,
		Collapsible:        len(body) > 0,
		Collapsed:          &collapsed,
		Children:           body,
	}
	if !hasDiff && len(body) > 0 {
		node.Preview = ui.PreviewTail(5)
	}
	if t.ExitCode != nil && *t.ExitCode != 0 {
		node.Exit = *t.ExitCode
	}
	if runState == ui.Running || runState == ui.Asking {
		age := float64(time.Since(t.StartedAt).Milliseconds())
		node.Age = &age
	} else if !t.EndedAt.IsZero() && t.EndedAt.After(t.StartedAt) {
		took := float64(t.EndedAt.Sub(t.StartedAt).Milliseconds())
		node.Took = &took
	}
	if copyPayload != "" {
		node.Tools = []ui.PickerAction{{ID: "copy", Label: "Copy"}}
	}
	return node
}

func (a *App) buildSubagentNodeLocked(key string, t *ToolEntry) tern.Element {
	state := mapAgentState(t.Status)
	stats := &ui.AgentStats{}
	if state == ui.AgentRunning {
		age := float64(time.Since(t.StartedAt).Milliseconds())
		stats.Age = &age
	} else if !t.EndedAt.IsZero() && t.EndedAt.After(t.StartedAt) {
		took := float64(t.EndedAt.Sub(t.StartedAt).Milliseconds())
		stats.Took = &took
	}

	roleName := firstNonEmptyStr(t.SubagentRole, t.Title, "Subagent")
	var badges []ui.Chip
	for _, b := range classifyOrchestrationBadges(roleName, t.SubagentType, t.SubagentWorkspace) {
		badges = append(badges, ui.Chip{Text: b})
	}
	if strings.EqualFold(t.Name, "swarm") {
		badges = append(badges, ui.Chip{Text: "Alt+S board", Tone: ui.ToneAccent})
	} else if t.SubagentSessionID != "" {
		badges = append(badges, ui.Chip{Text: "open chat", Tone: ui.ToneAccent})
	}

	var kids []tern.Element
	if out := strings.TrimSpace(t.Output); out != "" {
		kids = append(kids, ui.Md{Common: ui.Common{Key: "out"}, Text: out})
	}
	collapsed := !a.expandAll

	var onClick func(*tern.Action)
	if strings.EqualFold(t.Name, "swarm") {
		onClick = func(*tern.Action) {
			a.mu.Lock()
			a.swarm.SyncFromDisk(a.sessionID, a.opts.BrainRoots)
			a.swarm.BoardOpen = true
			a.mu.Unlock()
			a.requestRedraw()
		}
	} else if t.SubagentSessionID != "" && len(kids) == 0 {
		cid := t.SubagentSessionID
		onClick = func(*tern.Action) {
			go a.JumpToSubagentSession(cid, roleName)
		}
	}

	return ui.Agent{
		Common:      ui.Common{Key: key, OnClick: onClick},
		Name:        roleName,
		Agent:       firstNonEmptyStr(t.SubagentType, t.Name),
		Badges:      badges,
		Model:       compactSwarmModelBadge(t.SubagentModel),
		Task:        ui.T(firstNonEmptyStr(t.SubagentTask, t.Target)),
		Status:      state,
		Stats:       stats,
		Collapsible: len(kids) > 0,
		Collapsed:   &collapsed,
		Children:    kids,
	}
}

func (a *App) buildTurnFooterNodeLocked(turn *ConversationTurn, f *TurnFooter) tern.Element {
	if f.Aborted {
		return ui.Text{
			Common: ui.Common{Key: "error", Role: "omp.assistant.abort"},
			Spans:  []ui.Span{{T: "Interrupted", S: "error"}},
		}
	}
	if f.ErrorText != "" {
		promptText := ""
		if turn.User != nil {
			promptText = turn.User.Text
		}
		errAction := func(key, label, title string, fn func()) tern.Element {
			return ui.Row{
				Common:   ui.Common{Key: key, Role: "omp.error.action", Title: title, OnClick: func(*tern.Action) { fn() }},
				Gap:      ui.GapXS,
				Children: ui.Nodes(ui.Text{Text: label}),
			}
		}
		var actions []tern.Element
		if promptText != "" {
			actions = append(actions, errAction("retry", "Retry", "Send the message again", func() {
				go a.SubmitPrompt(promptText)
			}))
		}
		actions = append(actions, errAction("switch-model", "Switch model", "Pick another model", func() {
			go a.OpenConfigPicker("model", "Select Model", "model", "Search models…")
		}))
		return ui.Card{
			Common: ui.Common{Key: "error", Role: "omp.error", Tone: ui.ToneError},
			Children: ui.Nodes(
				ui.Row{
					Common:   ui.Common{Key: "head"},
					Gap:      ui.GapSM,
					Children: ui.Nodes(ui.Text{Spans: []ui.Span{{T: "Request failed", S: "error strong"}}}),
				},
				ui.Text{
					Common: ui.Common{Key: "message", Role: "omp.error.message", Actions: &ui.Actions{Menu: []ui.MenuEntry{ui.MenuAct("copy")}}},
					Spans:  []ui.Span{{T: f.ErrorText, S: "mono"}},
					Wrap:   ui.WrapWord,
				},
				ui.Row{Common: ui.Common{Key: "actions", Role: "omp.error.actions"}, Gap: ui.GapSM, Children: actions},
			),
		}
	}

	var parts, longParts []string
	if f.Duration > 0 {
		d := formatDuration(f.Duration)
		parts = append(parts, d)
		longParts = append(longParts, d)
	}
	if f.Usage.TotalTokens > 0 {
		parts = append(parts, compactCount(f.Usage.TotalTokens)+" tok")
		longParts = append(longParts, fmt.Sprintf("%d tokens (%d in · %d out)",
			f.Usage.TotalTokens, f.Usage.InputTokens, f.Usage.OutputTokens))
	}
	if len(parts) == 0 {
		return nil
	}
	text := strings.Join(parts, " · ") + " this turn"
	if f.Stopped != "" && f.Stopped != "end_turn" {
		text += " · " + f.Stopped
	}
	return ui.Row{
		Common: ui.Common{
			Key:   "turn-usage",
			Role:  "omp.turn.usage",
			Title: "This turn: " + strings.Join(longParts, " · "),
		},
		Gap:      ui.GapXS,
		Align:    ui.AlignCenter,
		Children: ui.Nodes(ui.Text{Text: text}),
	}
}

func (a *App) buildDockRegionLocked() tern.Nodes {
	var dock tern.Nodes

	if crumbEl := a.buildSubagentBreadcrumbBarLocked(); crumbEl != nil {
		dock = append(dock, crumbEl)
	}

	if artEl := a.buildArtifactBannerLocked(); artEl != nil {
		dock = append(dock, artEl)
	}

	if planEl := a.buildPlanNodeLocked(); planEl != nil {
		dock = append(dock, planEl)
	}

	for _, swNode := range a.buildSwarmStatusBarLocked() {
		dock = append(dock, swNode)
	}

	for _, sa := range a.activeSubagentsLocked() {
		if strings.EqualFold(sa.Name, "swarm") {
			continue
		}
		age := float64(time.Since(sa.StartedAt).Milliseconds())
		roleName := firstNonEmptyStr(sa.SubagentRole, sa.Title, "Subagent")
		var chips []ui.Chip
		for _, b := range classifyOrchestrationBadges(roleName, sa.SubagentType, sa.SubagentWorkspace) {
			chips = append(chips, ui.Chip{Text: b})
		}
		row := ui.Agent{
			Common: ui.Common{Grow: 1},
			Name:   roleName,
			Agent:  firstNonEmptyStr(sa.SubagentType, sa.Name),
			Badges: chips,
			Model:  compactSwarmModelBadge(sa.SubagentModel),
			Task:   ui.T(firstNonEmptyStr(sa.SubagentTask, sa.Target)),
			Status: ui.AgentRunning,
			Stats:  &ui.AgentStats{Age: &age},
		}
		dock = append(dock, ui.Row{
			Common:   ui.Common{Key: "task_" + sanitizeKey(sa.ID), Role: "agent.task"},
			Align:    ui.AlignCenter,
			Gap:      ui.GapSM,
			Children: ui.Nodes(row),
		})
	}

	if qNode := a.buildQueueNodeLocked(); qNode != nil {
		dock = append(dock, qNode)
	}

	if wNode := a.buildWorkingLineLocked(); wNode != nil {
		dock = append(dock, wNode)
	}

	dock = append(dock, a.buildComposerNodeLocked())
	return tern.Nodes{
		ui.Col{
			Common:   ui.Common{Key: "wrap"},
			Gap:      ui.GapNone,
			Children: dock,
		},
	}
}

func (a *App) buildPlanNodeLocked() tern.Element {
	if len(a.plan) == 0 {
		return nil
	}
	hasOpen := false
	var todos []ui.Todo
	for i, p := range a.plan {
		st := ui.TodoPending
		switch p.Status {
		case "completed", "done":
			st = ui.TodoDone
		case "in_progress", "active":
			st = ui.TodoActive
			hasOpen = true
		default:
			hasOpen = true
		}
		todos = append(todos, ui.Todo{
			ID:     strconv.Itoa(i),
			Text:   ui.T(p.Content),
			Status: st,
		})
	}
	if !hasOpen && !a.showPlan {
		return nil
	}
	mode := ui.ChecklistHUD
	grow := 0.0
	if a.showPlan {
		mode = ui.ChecklistFull
		grow = 1.0
	}
	return ui.Row{
		Common: ui.Common{Key: "plan_row", Role: "tagy.dock.row"},
		Align:  ui.AlignCenter,
		Children: ui.Nodes(
			ui.Checklist{
				Common: ui.Common{
					Key:  "plan",
					Grow: grow,
					OnActivate: func(*tern.Activate) {
						a.mu.Lock()
						a.showPlan = !a.showPlan
						a.mu.Unlock()
						a.requestRedraw()
					},
				},
				Mode:   mode,
				Phases: []ui.Phase{{ID: "plan", Title: ui.T("Plan"), Items: todos}},
			},
		),
	}
}

func (a *App) activeSubagentsLocked() []*ToolEntry {
	if len(a.turns) == 0 {
		return nil
	}
	var active []*ToolEntry
	last := a.turns[len(a.turns)-1]
	for _, it := range last.Items {
		if it.Kind == ItemSubagent && it.Tool != nil && (it.Tool.Status == "in_progress" || it.Tool.Status == "pending") {
			active = append(active, it.Tool)
		}
	}
	return active
}

func (a *App) buildQueueNodeLocked() tern.Element {
	if len(a.queue) == 0 {
		return nil
	}
	var rows []tern.Element
	for i, q := range a.queue {
		qid := q.ID
		qtext := q.Text
		qimgs := slices.Clone(q.Images)
		summary := qtext
		if strings.TrimSpace(summary) == "" && len(qimgs) > 0 {
			if len(qimgs) == 1 {
				summary = "1 attached image"
			} else {
				summary = fmt.Sprintf("%d attached images", len(qimgs))
			}
		} else if len(qimgs) > 0 {
			summary = fmt.Sprintf("[%d img] %s", len(qimgs), summary)
		}
		rowKids := []tern.Element{
			ui.Icon{Common: ui.Common{Key: "ic", Tone: ui.ToneAccent}, Name: "corner-down-right"},
			ui.Text{
				Common:   ui.Common{Key: "txt", Grow: 1},
				Text:     truncateSingleLine(summary, 90),
				Wrap:     ui.WrapNone,
				Truncate: ui.TruncateEnd,
			},
		}
		if i == 0 && len(a.queue) > 1 {
			rowKids = append(rowKids, ui.Badge{Common: ui.Common{Key: "cnt"}, Text: fmt.Sprintf("%d queued", len(a.queue))})
		}
		rowKids = append(rowKids,
			ompButton("edit", "Edit", "", "", func() {
				a.mu.Lock()
				a.removeQueuedByIDLocked(qid)
				if a.composer.Empty() && qtext != "" {
					a.composer.Set(qtext)
				}
				if len(qimgs) > 0 {
					a.pendingImages = append(a.pendingImages, qimgs...)
				}
				a.mu.Unlock()
				a.requestRedraw()
			}),
			ompButton("drop", "×", "", "", func() {
				a.mu.Lock()
				a.removeQueuedByIDLocked(qid)
				a.mu.Unlock()
				a.requestRedraw()
			}),
		)
		rows = append(rows, ui.Row{
			Common:   ui.Common{Key: qid},
			Align:    ui.AlignCenter,
			Gap:      ui.GapSM,
			Children: rowKids,
		})
	}
	return ui.Col{
		Common:   ui.Common{Key: "queue", Role: "omp.queue"},
		Gap:      ui.GapXS,
		Children: rows,
	}
}

func (a *App) removeQueuedByIDLocked(id string) {
	a.queue = slices.DeleteFunc(a.queue, func(item queuedPrompt) bool {
		return item.ID == id
	})
}

func (a *App) buildWorkingLineLocked() tern.Element {
	if !a.running || len(a.permQueue) > 0 || len(a.elicQueue) > 0 {
		return nil
	}
	label := "Thinking…"
	if len(a.turns) > 0 {
		last := a.turns[len(a.turns)-1]
		for i := len(last.Items) - 1; i >= 0; i-- {
			it := last.Items[i]
			if it.Tool != nil && (it.Tool.Status == "in_progress" || it.Tool.Status == "pending") {
				_, verb := classifyToolVerb(it.Tool)
				label = strings.TrimSpace(verb + " " + firstLineOnly(it.Tool.Target))
				break
			}
			if it.Kind == ItemMessage && it.Streaming {
				label = "Writing…"
				break
			}
		}
	}
	return ui.Row{
		Common: ui.Common{Key: "working", Role: "omp.working"},
		Align:  ui.AlignCenter,
		Gap:    ui.GapSM,
		Children: ui.Nodes(
			ui.Spinner{Common: ui.Common{Key: "spinner", Tone: ui.ToneAccent}, Style: ui.SpinnerStarburst},
			ui.Elapsed{Common: ui.Common{Key: "elapsed"}, Age: float64(time.Since(a.turnStart).Milliseconds()), Format: ui.ElapsedShort},
			ui.Text{Common: ui.Common{Key: "sep", Role: "omp.working.sep"}, Text: "·"},
			ui.Shimmer{Common: ui.Common{Key: "label", Role: "omp.working.label"}, Text: truncateSingleLine(label, 64)},
			ui.Row{Common: ui.Common{Key: "fill", Grow: 1}},
		),
	}
}

// buildComposerNodeLocked mirrors Tern's native `omp` composer DOM 1:1:
// `Gap: ui.GapNone`, optional context meter along top edge, editor row, and
// bottom bar (`model` pill, `ui.Effort` ring pill, native `sf-place` folder,
// transparent `extras`, and round 32x32 `ui.Kbd` Return button).
func (a *App) buildComposerNodeLocked() tern.Element {
	cursor16 := a.composer.CursorUTF16()
	ghost := ""
	if a.completion.Open() {
		cand := a.completion.Items[a.completion.Sel].Replacement
		if tok, _ := a.composer.ActiveToken(); strings.HasPrefix(cand, tok) && a.composer.cursor == len(a.composer.text) {
			ghost = strings.TrimSuffix(cand[len(tok):], " ")
		}
	}

	placeholder := "Ask Antigravity anything…"
	if a.running {
		placeholder = "Queue a follow-up…"
	}

	editor := ui.Editor{
		Common: ui.Common{
			Key:  "input",
			Grow: 1,
			OnEdit: func(ev *tern.Edit) {
				a.mu.Lock()
				if a.composer.ApplyNativeEdit(ev.From, ev.To, ev.Text, ev.Cursor, ev.Len) {
					if ev.From != ev.To || ev.Text != "" {
						a.lastNativeEdit = time.Now()
					}
					a.refreshCompletionLocked(false)
				}
				a.mu.Unlock()
				a.requestRedraw()
			},
			OnUndo: func(*tern.Undo) {
				a.mu.Lock()
				a.composer.Undo()
				a.mu.Unlock()
				a.requestRedraw()
			},
			OnSend: func(ev *tern.Send) {
				go a.SubmitPrompt(ev.Text)
			},
			OnFocus: func(ev *tern.Focus) {
				if a.surface != nil {
					_ = a.surface.Focus(ev.ID)
				}
			},
		},
		Field: ui.Field{
			Text:        a.composer.String(),
			Cursor:      &cursor16,
			Ghost:       ghost,
			Placeholder: ui.T(placeholder),
			Sendable:    !a.completion.Open(),
		},
		MaxLines: 12,
	}

	var kids []tern.Element
	if a.usedTokens > 0 && a.contextWindow > 0 {
		frac := min(1.0, float64(a.usedTokens)/float64(a.contextWindow))
		warn, bad := 0.75, 0.90
		kids = append(kids, ui.Meter{
			Common: ui.Common{
				Key:     "context",
				Role:    "omp.composer.context",
				Title:   fmt.Sprintf("%s / %s context tokens (%.1f%%) · click or /context", formatWithCommas(a.usedTokens), formatWithCommas(a.contextWindow), frac*100),
				OnClick: func(*tern.Action) { a.OpenContextModal() },
			},
			Value:      &frac,
			Thresholds: &ui.Thresholds{Warn: &warn, Bad: &bad},
			Label:      ui.T(fmt.Sprintf("%.0f%%", frac*100)),
			Total:      ui.T(compactContextLimit(a.contextWindow)),
		})
	}

	if chipsRow := a.buildComposerImageChipsLocked(); chipsRow != nil {
		kids = append(kids, chipsRow)
	}

	editorRow := ui.Row{
		Common:   ui.Common{Key: "body", Role: "omp.composer.line"},
		Gap:      ui.GapSM,
		Align:    ui.AlignStart,
		Children: ui.Nodes(editor),
	}
	kids = append(kids, editorRow, a.buildComposerBarLocked())

	return ui.Col{
		Common:   ui.Common{Key: "composer", Role: "omp.editor"},
		Gap:      ui.GapNone,
		Children: kids,
	}
}

func (a *App) buildComposerBarLocked() tern.Element {
	modelChip := ui.Row{
		Common: ui.Common{
			Key:     "model",
			Role:    "omp.composer.model",
			Title:   firstNonEmptyStr(a.welcomeModel, a.modelLabel) + " · click or /model to change",
			OnClick: func(*tern.Action) { go a.OpenConfigPicker("model", "Select Model", "model", "Search models…") },
		},
		Gap:   ui.GapXS,
		Align: ui.AlignCenter,
		Children: ui.Nodes(
			ui.Icon{Name: "model"},
			ui.Text{
				Wrap:  ui.WrapNone,
				Spans: []ui.Span{{T: compactModelDisplayName(a.modelLabel), S: "accent"}},
			},
			ui.Icon{Name: "chev"},
		),
	}

	bar := []tern.Element{modelChip}
	if a.effortLabel != "" {
		bar = append(bar, ui.Row{
			Common: ui.Common{
				Key:   "effort",
				Role:  "omp.composer.effort",
				Title: "Thinking level · click or /effort",
				OnClick: func(*tern.Action) {
					go a.OpenConfigPicker("thought_level", "Thinking Level", "sparkle", "Search thinking levels…")
				},
			},
			Gap:   ui.GapXS,
			Align: ui.AlignCenter,
			Children: ui.Nodes(
				ui.Effort{Level: mapEffortLevel(a.effortLabel)},
				ui.Text{Wrap: ui.WrapNone, Text: a.effortLabel},
			),
		})
	}

	bar = append(bar, a.buildComposerExtrasLocked())

	if a.running {
		bar = append(bar, ui.Row{
			Common: ui.Common{
				Key:     "stop",
				Role:    "omp.composer.stop",
				Title:   "Interrupt (Esc)",
				OnClick: func(*tern.Action) { go a.Interrupt() },
			},
			Gap:      ui.GapXS,
			Align:    ui.AlignCenter,
			Children: ui.Nodes(ui.Text{Text: "Stop"}),
		})
	} else {
		bar = append(bar, ui.Kbd{
			Common: ui.Common{
				Key:   "send",
				Role:  "omp.composer.send",
				Title: "Send",
				OnClick: func(*tern.Action) {
					a.mu.Lock()
					txt := a.composer.String()
					hasImgs := len(a.pendingImages) > 0
					if strings.TrimSpace(txt) != "" || hasImgs {
						a.composer.Reset()
						a.completion.Close()
					}
					a.mu.Unlock()
					if strings.TrimSpace(txt) != "" || hasImgs {
						a.requestRedraw()
						go a.SubmitPrompt(txt)
					}
				},
			},
			Keys: []string{"enter"},
		})
	}

	return ui.Row{
		Common:   ui.Common{Key: "bar", Role: "omp.composer.bar"},
		Gap:      ui.GapSM,
		Align:    ui.AlignCenter,
		Children: bar,
	}
}

// buildComposerExtrasLocked keeps the bar clean like native `omp` (Tern already
// renders `div.sf-deco.sf-place` with the folder icon and path when `Chat: true`).
// Non-default agent modes, connection transitions, or queued messages show concisely.
func (a *App) buildComposerExtrasLocked() tern.Element {
	var segs []tern.Element
	switch a.connState {
	case "starting":
		segs = append(segs, ui.Seg{
			Common:   ui.Common{Key: "state", Tone: ui.TonePending},
			Text:     "starting",
			Priority: 10,
			Children: ui.Nodes(ui.Spinner{Style: ui.SpinnerDots}),
		})
	case "error":
		if a.connErr != "" {
			segs = append(segs, ui.Seg{
				Common:   ui.Common{Key: "state", Tone: ui.ToneError, Title: a.connErr},
				Icon:     "x-circle",
				Text:     "disconnected",
				Priority: 10,
			})
		}
	}

	// Only surface the mode pill when switched away from native default `auto` mode,
	// keeping the resting bar identical to `omp` while letting Shift+Tab visibly reflect changes!
	if a.modeValue != "" && a.modeValue != "auto" {
		segs = append(segs, ui.Seg{
			Common: ui.Common{
				Key:     "mode",
				Tone:    ui.ToneWarning,
				Title:   "Agent Mode · Shift+Tab or click to switch",
				OnClick: func(*tern.Action) { go a.CycleMode() },
			},
			Text:     a.modeLabel,
			Priority: 7,
		})
	}

	if a.swarm.Active && a.swarm.Hidden {
		swText := "swarm"
		if w := a.swarm.WorkingCount(); w > 0 {
			swText = fmt.Sprintf("swarm · %d working", w)
		}
		segs = append(segs, ui.Seg{
			Common: ui.Common{
				Key:   "swarm_pill",
				Tone:  ui.ToneAccent,
				Title: "Show Swarm status bar (Alt+X) or press Alt+S for Board",
				OnClick: func(*tern.Action) {
					a.mu.Lock()
					a.swarm.Hidden = false
					a.mu.Unlock()
					a.requestRedraw()
				},
			},
			Icon:     "git-branch",
			Text:     swText,
			Priority: 8,
		})
	}

	if n := len(a.queue); n > 0 {
		segs = append(segs, ui.Seg{
			Common:   ui.Common{Key: "queued"},
			Icon:     "inbox",
			Text:     fmt.Sprintf("%d queued", n),
			Priority: 6,
		})
	}

	return ui.Status{
		Common:      ui.Common{Key: "extras", Role: "omp.composer.extras", Grow: 1},
		Transparent: true,
		Children:    segs,
	}
}

func (a *App) buildLayerRegionLocked() tern.Nodes {
	var layer tern.Nodes

	if a.completion.Open() && a.picker == nil && !a.showShortcuts && !a.usageModal.Open && !a.contextModal.Open && !a.swarm.BoardOpen && !a.artifactModal.Open && len(a.permQueue) == 0 && len(a.elicQueue) == 0 {
		layer = append(layer, a.buildCompletionOverlayLocked())
	}

	if a.showShortcuts {
		layer = append(layer, a.buildShortcutsOverlayLocked())
	}

	if a.usageModal.Open {
		layer = append(layer, a.buildUsageOverlayLocked())
	}

	if a.contextModal.Open {
		if ctxOv := a.buildContextOverlayLocked(); ctxOv != nil {
			layer = append(layer, ctxOv)
		}
	}

	if a.swarm.BoardOpen {
		layer = append(layer, a.buildSwarmBoardOverlayLocked())
	}

	if a.artifactModal.Open {
		if artOv := a.buildArtifactOverlayLocked(); artOv != nil {
			layer = append(layer, artOv)
		}
	}

	if a.picker != nil {
		p := a.picker
		layer = append(layer, p.BuildNode(
			func(visIdx int) {
				a.mu.Lock()
				if a.picker == p {
					p.Sel = visIdx
				}
				a.mu.Unlock()
				a.requestRedraw()
			},
			func(itemIdx int) {
				var cb func()
				a.mu.Lock()
				if a.picker == p && itemIdx >= 0 && itemIdx < len(p.Items) {
					cb = p.Items[itemIdx].OnPick
					a.picker = nil
				}
				a.mu.Unlock()
				a.requestRedraw()
				if cb != nil {
					go cb()
				}
			},
			func() {
				a.mu.Lock()
				if a.picker == p {
					a.picker = nil
				}
				a.mu.Unlock()
				a.requestRedraw()
			},
			func() {
				a.mu.Lock()
				if a.picker == p {
					p.Filter = ""
					p.Sel = 0
				}
				a.mu.Unlock()
				a.requestRedraw()
			},
		))
	}

	if len(a.permQueue) > 0 {
		layer = append(layer, a.buildPermissionOverlayLocked(a.permQueue[0].Req))
	} else if len(a.elicQueue) > 0 {
		layer = append(layer, a.buildElicitationOverlayLocked(a.elicQueue[0]))
	}

	for _, t := range a.toasts {
		layer = append(layer, ui.Toast{
			Common: ui.Common{Key: fmt.Sprintf("toast%d", t.ID), Tone: t.Tone},
			Text:   t.Message,
		})
	}

	if len(layer) == 0 {
		return nil
	}
	return layer
}

func (a *App) buildShortcutsOverlayLocked() tern.Element {
	pair := func(k, v string) ui.Pair {
		return ui.Pair{
			K: ui.Spans(ui.Span{T: k, S: "code"}),
			V: ui.T(v),
		}
	}
	items := []ui.Pair{
		pair("Enter", "Send message (queues while working)"),
		pair("Shift+Enter", "Insert newline"),
		pair("Shift+Tab", "Switch Agent Mode (Auto · Accept edits · Plan · Default)"),
		pair("Alt+S · /swarm board", "Open the live 3-pane Swarm Board (Alt+X hides/restores bar)"),
		pair("Ctrl+V · /paste", "Paste text, copied files, or screenshot image from clipboard"),
		pair("Ctrl+R · /artifact", "Review session plans & Teamwork prompt drafts"),
		pair("Ctrl+O", "Expand or collapse all reasoning & tool outputs"),
		pair("!<command>", "Run a local shell command in workspace without an LLM turn"),
		pair("Esc · Ctrl+C", "Interrupt active turn/command, dismiss dialog, or Ctrl+C twice to exit"),
		pair("/context · /usage", "Inspect live Context Window tokens or account model quota"),
		pair("/compact · /plan · /goal", "Compact history, draft implementation plan, or run until complete"),
		pair("/boost · /swarm · /teamwork", "Deep reasoning, parallel swarm board, or multi-milestone team"),
		pair("/agents · /skills · /mcp", "Manage subagents/workers, Agent Skills, and MCP servers"),
		pair("/config · /model · /effort", "Configure Agent Mode, Model, or Thinking Level"),
		pair("@worker · @file", "Message a Swarm worker directly or attach workspace files"),
	}
	foot := ui.Row{
		Common: ui.Common{Key: "foot", Role: "omp.actions"},
		Align:  ui.AlignCenter,
		Gap:    ui.GapSM,
		Children: ui.Nodes(
			ompButton("close", "Close", "esc", "", func() {
				a.mu.Lock()
				a.showShortcuts = false
				a.mu.Unlock()
				a.requestRedraw()
			}),
		),
	}
	return ui.Overlay{
		Common:   ui.Common{Key: "shortcuts", Role: "tagy.shortcuts.modal"},
		Anchor:   ui.AnchorCenter,
		Size:     ui.SizeMD,
		Modal:    true,
		Icon:     "keyboard",
		Head:     ui.Spans(ui.Span{T: "Antigravity Shortcuts & Commands", S: "strong"}),
		Foot:     foot,
		Children: ui.Nodes(ui.KV{Common: ui.Common{Key: "kv"}, Items: items}),
	}
}

func (a *App) buildUsageOverlayLocked() tern.Element {
	var body []tern.Element
	if a.usageModal.Loading && len(a.usageModal.Groups) == 0 {
		body = append(body, ui.Row{
			Common: ui.Common{Key: "loading"},
			Align:  ui.AlignCenter,
			Gap:    ui.GapSM,
			Children: ui.Nodes(
				ui.Spinner{Common: ui.Common{Key: "sp", Tone: ui.ToneAccent}, Style: ui.SpinnerDots},
				ui.Shimmer{Common: ui.Common{Key: "sh"}, Text: "Fetching account quota from Antigravity…"},
			),
		})
	} else if a.usageModal.Error != "" && len(a.usageModal.Groups) == 0 {
		body = append(body, ui.Text{
			Common: ui.Common{Key: "err"},
			Spans:  []ui.Span{{T: a.usageModal.Error, S: "error"}},
			Wrap:   ui.WrapWord,
		})
	} else {
		for gi, g := range a.usageModal.Groups {
			var groupKids []tern.Element
			groupKids = append(groupKids, ui.Text{
				Common: ui.Common{Key: "title"},
				Spans:  []ui.Span{{T: g.Name, S: "strong"}},
			})
			for bi, b := range g.Buckets {
				rem := b.RemainingFraction
				tone := ui.ToneSuccess
				if rem < 0.15 {
					tone = ui.ToneError
				} else if rem < 0.35 {
					tone = ui.ToneWarning
				}
				label := b.Name
				if b.Detail != "" {
					label += " · " + b.Detail
				}
				groupKids = append(groupKids, ui.Col{
					Common: ui.Common{Key: fmt.Sprintf("b%d", bi)},
					Gap:    ui.GapXS,
					Children: ui.Nodes(
						ui.Row{
							Common: ui.Common{Key: "row"},
							Align:  ui.AlignCenter,
							Gap:    ui.GapSM,
							Children: ui.Nodes(
								ui.Text{Common: ui.Common{Key: "lbl", Grow: 1}, Spans: []ui.Span{{T: label, S: "muted"}}},
								ui.Text{Common: ui.Common{Key: "pct"}, Spans: []ui.Span{{T: fmt.Sprintf("%.0f%%", rem*100), S: "mono strong"}}},
							),
						},
						ui.Meter{
							Common: ui.Common{Key: "bar", Tone: tone},
							Value:  &rem,
						},
					),
				})
			}
			body = append(body, ui.Col{
				Common:   ui.Common{Key: fmt.Sprintf("g%d", gi)},
				Gap:      ui.GapSM,
				Children: groupKids,
			})
		}
		if a.usageModal.Loading {
			body = append(body, ui.Row{
				Common: ui.Common{Key: "refreshing"},
				Align:  ui.AlignCenter,
				Gap:    ui.GapXS,
				Children: ui.Nodes(
					ui.Spinner{Common: ui.Common{Key: "sp", Tone: ui.ToneAccent}, Style: ui.SpinnerDots},
					ui.Text{Common: ui.Common{Key: "txt"}, Spans: []ui.Span{{T: "Refreshing…", S: "muted"}}},
				),
			})
		}
	}

	var footBtns []tern.Element
	if !a.usageModal.Loading {
		footBtns = append(footBtns, ompButton("refresh", "Refresh", "r", "", func() {
			go a.RefreshAccountUsage(true)
		}))
	}
	footBtns = append(footBtns, ui.Spacer{Common: ui.Common{Key: "sp", Grow: 1}})
	footBtns = append(footBtns, ompButton("close", "Close", "esc", "", func() {
		a.mu.Lock()
		a.usageModal.Open = false
		a.mu.Unlock()
		a.requestRedraw()
	}))

	return ui.Overlay{
		Common:   ui.Common{Key: "usage", Role: "tagy.usage.modal"},
		Anchor:   ui.AnchorCenter,
		Size:     ui.SizeMD,
		Modal:    true,
		Icon:     "gauge",
		Head:     ui.Spans(ui.Span{T: "Account Quota Usage", S: "strong"}),
		Foot:     ui.Row{Common: ui.Common{Key: "foot", Role: "omp.actions"}, Align: ui.AlignCenter, Gap: ui.GapSM, Children: footBtns},
		Children: body,
	}
}

func (a *App) buildCompletionOverlayLocked() tern.Element {
	icon := ui.IconName("")
	if a.completion.Kind == "file" {
		icon = "file"
	}
	var rows []tern.Element
	for i, c := range a.completion.Items {
		rows = append(rows, ui.Item{
			Common: ui.Common{Key: fmt.Sprintf("c%d", i)},
			Icon:   icon,
			Label:  ui.T(c.Label),
			Detail: ui.T(c.Detail),
			Value:  ui.T(c.Hint),
		})
	}
	pickIdx := func(itemID string) {
		if dot := strings.LastIndexByte(itemID, '.'); dot >= 0 {
			itemID = itemID[dot+1:]
		}
		var idx int
		if _, err := fmt.Sscanf(itemID, "c%d", &idx); err != nil {
			return
		}
		a.mu.Lock()
		if idx >= 0 && idx < len(a.completion.Items) {
			a.completion.Sel = idx
			chosen := a.completion.Items[idx]
			kind := a.completion.Kind
			a.acceptCompletionLocked()
			if kind == "command" && !strings.HasSuffix(chosen.Replacement, " ") {
				txt := a.composer.String()
				a.composer.Reset()
				a.mu.Unlock()
				a.requestRedraw()
				go a.SubmitPrompt(txt)
				return
			}
		}
		a.mu.Unlock()
		a.requestRedraw()
	}

	return ui.Overlay{
		Common: ui.Common{Key: "complete", Role: "omp.autocomplete"},
		Anchor: ui.AtCaret("dock.wrap.composer.body.input"),
		Size:   ui.SizeMD,
		Children: ui.Nodes(
			ui.List{
				CommonWithoutMax: ui.CommonWithoutMax{
					Key:        "list",
					OnSelect:   func(ev *tern.Select) { pickIdx(ev.Item) },
					OnActivate: func(ev *tern.Activate) { pickIdx(ev.Item) },
				},
				Selected: fmt.Sprintf("layer.complete.list.c%d", a.completion.Sel),
				Max:      ui.MaxLines(10),
				Virtual:  len(rows) > 30,
				Children: rows,
			},
		),
	}
}

func (a *App) buildPermissionOverlayLocked(req acp.PermissionRequest) tern.Element {
	tc := req.ToolCall
	title := firstNonEmptyStr(tc.Title, tc.Name, "Tool Execution")

	var body []tern.Element
	body = append(body, ui.Text{
		Common: ui.Common{Key: "prompt"},
		Spans: []ui.Span{
			{T: "Allow Antigravity to run ", S: "muted"},
			{T: tc.Name, S: "mono strong"},
		},
	})

	if cmd, ok := stringArg(tc.Args, "CommandLine", "command"); ok && cmd != "" {
		body = append(body, ui.Code{
			Common: ui.Common{Key: "cmd"},
			Lang:   "bash",
			Text:   cmd,
			Wrap:   true,
		})
	} else {
		for i, c := range tc.Content {
			if c.Type == "diff" {
				disp := pathutil.DisplayPath(c.Path, a.cwd)
				if patch, _, _ := acp.UnifiedDiff(disp, c.OldText, c.NewText); patch != "" {
					body = append(body, ui.Diff{
						Common: ui.Common{Key: fmt.Sprintf("d%d", i)},
						Path:   disp,
						Text:   patch,
						Mode:   ui.DiffUnified,
					})
				}
			}
		}
	}

	if n := len(a.permQueue); n > 1 {
		body = append(body, ui.Text{
			Common: ui.Common{Key: "queue"},
			Spans:  []ui.Span{{T: fmt.Sprintf("+%d more pending requests", n-1), S: "muted"}},
		})
	}

	offersAlways := slices.ContainsFunc(req.Options, func(o acp.PermissionOption) bool {
		return strings.Contains(o.Kind, "allow_always")
	})

	var footBtns []tern.Element
	footBtns = append(footBtns, ompButton("allow", "Allow", "y", "accent", func() {
		a.mu.Lock()
		a.resolvePermissionLocked(true, false, false)
		a.mu.Unlock()
		a.requestRedraw()
	}))
	if offersAlways {
		footBtns = append(footBtns, ompButton("always", "Always", "a", "", func() {
			a.mu.Lock()
			a.resolvePermissionLocked(true, true, false)
			a.mu.Unlock()
			a.requestRedraw()
		}))
	}
	footBtns = append(footBtns, ompButton("deny", "Deny", "n", "error", func() {
		a.mu.Lock()
		a.resolvePermissionLocked(false, false, false)
		a.mu.Unlock()
		a.requestRedraw()
	}))
	footBtns = append(footBtns, ui.Spacer{Common: ui.Common{Key: "sp", Grow: 1}})
	footBtns = append(footBtns, ui.Row{
		Common: ui.Common{Key: "hints", Role: "omp.overlay.hints"},
		Gap:    ui.GapXS,
		Align:  ui.AlignCenter,
		Children: ui.Nodes(
			ui.Kbd{Common: ui.Common{Key: "k0"}, Keys: []string{"esc"}},
			ui.Text{Common: ui.Common{Key: "l0"}, Spans: []ui.Span{{T: "cancel", S: "muted"}}},
		),
	})

	return ui.Overlay{
		Common: ui.Common{
			Key:  "perm",
			Role: "tagy.perm.modal",
			Tone: ui.ToneWarning,
		},
		Anchor:   ui.AnchorCenter,
		Size:     ui.SizeMD,
		Modal:    true,
		Icon:     "shield",
		Head:     ui.Spans(ui.Span{T: "Confirmation · " + firstLineOnly(title), S: "strong"}),
		Foot:     ui.Row{Common: ui.Common{Key: "foot", Role: "omp.actions"}, Align: ui.AlignCenter, Gap: ui.GapSM, Wrap: true, Children: footBtns},
		Children: body,
	}
}

// ompButton builds a native omp-styled button (`Role: "omp.btn"`) with optional keycap.
func ompButton(key, label, keys, tone string, fn func()) tern.Element {
	kids := []tern.Element{ui.Text{Common: ui.Common{Key: "l"}, Text: label}}
	title := label
	if keys != "" {
		kids = append(kids, ui.Kbd{Common: ui.Common{Key: "k"}, Keys: strings.Split(keys, "+")})
		title += "  " + keys
	}
	return ui.Row{
		Common: ui.Common{
			Key:     key,
			Role:    "omp.btn",
			Tone:    ui.Tone(tone),
			Title:   title,
			OnClick: func(*tern.Action) { fn() },
		},
		Align:    ui.AlignCenter,
		Gap:      ui.GapXS,
		Children: kids,
	}
}

// compactModelDisplayName trims verbose vendor prefixes ("Claude ", "Gemini 4 ")
// the same way omp's model chip displays "Opus 5.5" or "Hydrogen".
func compactModelDisplayName(label string) string {
	s := strings.TrimSpace(label)
	for _, pfx := range []string{"Claude ", "OpenAI "} {
		if strings.HasPrefix(s, pfx) && len(s) > len(pfx) {
			return strings.TrimSpace(s[len(pfx):])
		}
	}
	return firstNonEmptyStr(s, "Auto")
}

func mapEffortLevel(level string) ui.EffortLevel {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "off", "none":
		return ui.EffortOff
	case "minimal":
		return ui.EffortMinimal
	case "low":
		return ui.EffortLow
	case "medium":
		return ui.EffortMedium
	case "high":
		return ui.EffortHigh
	case "xhigh", "extra":
		return ui.EffortXHigh
	case "max":
		return ui.EffortMax
	default:
		return ui.EffortMedium
	}
}

func classifyToolVerb(t *ToolEntry) (icon string, verb string) {
	lower := strings.ToLower(t.Name)
	switch {
	case lower == "run_command" || t.Kind == "execute":
		return "bash", "Run"
	case lower == "read_file" || t.Kind == "read":
		return "read", "Read"
	case lower == "edit_file" || lower == "write_file" || t.Kind == "edit":
		return "edit", "Edit"
	case lower == "search_web" || lower == "web_search":
		return "search", "Web Search"
	case strings.Contains(lower, "search") || strings.Contains(lower, "find") || strings.Contains(lower, "grep") || t.Kind == "search":
		return "search", "Search"
	case strings.HasPrefix(lower, "mcp__"):
		parts := strings.SplitN(strings.TrimPrefix(t.Name, "mcp__"), "__", 2)
		if len(parts) == 2 && parts[0] != "" && parts[1] != "" {
			return "tool", "MCP · " + parts[0] + "/" + parts[1]
		}
		return "tool", strings.TrimPrefix(t.Name, "mcp__")
	default:
		if t.Name != "" {
			return "tool", t.Name
		}
		return "tool", "Tool"
	}
}

func mapToolRunState(status string) ui.RunState {
	switch status {
	case "ask":
		return ui.Asking
	case "in_progress", "running":
		return ui.Running
	case "completed", "done":
		return ui.Done
	case "failed", "error":
		return ui.Errored
	case "cancelled":
		return ui.Cancelled
	default:
		return ui.Pending
	}
}

func mapAgentState(status string) ui.AgentState {
	switch status {
	case "in_progress", "running":
		return ui.AgentRunning
	case "completed", "done":
		return ui.AgentDone
	case "failed", "error":
		return ui.AgentFailed
	case "cancelled":
		return ui.AgentAborted
	default:
		return ui.AgentPending
	}
}

func firstLineOnly(s string) string {
	if idx := strings.IndexAny(s, "\r\n"); idx >= 0 {
		return s[:idx]
	}
	return s
}

func formatDuration(d time.Duration) string {
	switch {
	case d < time.Second:
		return fmt.Sprintf("%dms", d.Milliseconds())
	case d < time.Minute:
		return fmt.Sprintf("%.1fs", d.Seconds())
	default:
		return fmt.Sprintf("%dm %ds", int(d.Minutes()), int(d.Seconds())%60)
	}
}

func compactCount(n int64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case n >= 1_000:
		return fmt.Sprintf("%.1fk", float64(n)/1_000)
	default:
		return strconv.FormatInt(n, 10)
	}
}

func compactContextLimit(n int64) string {
	switch {
	case n >= 1_000_000:
		m := float64(n) / 1_048_576
		if m >= 0.95 && m <= 1.05 {
			return "1M"
		}
		if n%1_000_000 == 0 {
			return fmt.Sprintf("%dM", n/1_000_000)
		}
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case n >= 1_000:
		if n%1_000 == 0 {
			return fmt.Sprintf("%dk", n/1_000)
		}
		return fmt.Sprintf("%.1fk", float64(n)/1_000)
	default:
		return strconv.FormatInt(n, 10)
	}
}
