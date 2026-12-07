package ui

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/XYZ1024-alt/tern-agy/internal/acp"
	"github.com/stencil-hq/tern-sdk/go/tern"
	"github.com/stencil-hq/tern-sdk/go/tern/ui"
)

// surfaceStylesheet supplements Tern's built-in `omp-*.css` chat skins with
// refined Antigravity ambient lighting, crisp typography spacing, subtle focus
// rings, and full-height modal layouts.
const surfaceStylesheet = `
.sf-deco.sf-brand { display: none !important; }

/* Replace omp's ASCII matrix & harsh horizon laser with a calm, multi-hue ambient glow. */
.sf-slot::after,
.sf-slot.open::after {
	content: none !important;
	display: none !important;
	background: none !important;
	background-image: none !important;
	animation: none !important;
	opacity: 0 !important;
}
.sf-slot::before,
.sf-slot.open::before {
	content: "" !important;
	color: transparent !important;
	font-size: 0 !important;
	border: none !important;
	box-shadow: none !important;
	mask-image: none !important;
	-webkit-mask-image: none !important;
	background:
		radial-gradient(46% 34% at 50% 42%, color-mix(in oklab, #3d89fb 11%, transparent) 0%, transparent 72%),
		radial-gradient(34% 26% at 38% 46%, color-mix(in oklab, light-dark(#e07a1f, #f2922e) 7%, transparent) 0%, transparent 70%),
		radial-gradient(36% 28% at 62% 45%, color-mix(in oklab, light-dark(#0f9fb5, #5ad8e6) 8%, transparent) 0%, transparent 72%) !important;
	animation: rd-fade-in 0.5s var(--out, ease-out) 0s both !important;
	pointer-events: none !important;
}
@media (prefers-reduced-motion: reduce) {
	.sf-slot::before,
	.sf-slot.open::before { animation: none !important; }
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
	filter: drop-shadow(0 4px 18px rgb(61 137 251 / 16%));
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
	align-items: center;
	max-width: 640px;
	margin-top: 2px;
}
[data-role='tagy.welcome.suggestions'] {
	display: flex;
	justify-content: center;
	margin-top: 6px;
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
	line-height: 1.1 !important;
	letter-spacing: -0.022em;
}
[data-role='omp.welcome.version'] {
	line-height: 1.35 !important;
	margin-top: 3px !important;
}

.sf-card[data-role='agent.local'] {
	font-family: var(--sans);
	border-radius: 12px;
}
.sf-card[data-role='agent.local'] > .sf-card-head {
	padding: 12px 16px 4px;
	font: 600 13.5px/1.3 var(--sans);
}
.sf-card[data-role='agent.local'] > .sf-card-body {
	padding: 6px 16px 14px;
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
.sf-row[data-role='agent.task'] > :is(.sf-icon, .sf-spinner, .sf-badge, .sf-btn, .sf-button, [data-role='tagy.swarm.title']) { flex: none; }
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

.sf-card[data-role='tagy.dock.panel'] {
	width: calc(100% - 24px);
	max-width: 736px;
	margin: 0 auto 10px !important;
	border-radius: 14px;
	box-sizing: border-box;
	font-family: var(--sans);
}
.sf-card[data-role='tagy.dock.panel'] > .sf-card-head {
	padding: 12px 18px 8px;
}
.sf-card[data-role='tagy.dock.panel'] > .sf-card-body {
	padding: 6px 18px 14px;
	gap: 12px;
}
.sf-card[data-role='tagy.dock.panel'] .sf-col[data-role='tagy.dock.panel.body'] {
	max-height: min(64vh, 520px);
	overflow-y: auto;
}

/* Ensure questionnaire choices wrap multi-line copy cleanly with zero truncation. */
[data-role='tagy.questions'],
[data-role='tagy.questions'] :is(.sf-choice, .sf-q-choice, .sf-item, [class*='choice']) {
	height: auto !important;
	min-height: 0 !important;
	white-space: normal !important;
}
[data-role='tagy.questions'] :is(.sf-choice-label, .sf-choice-detail, .sf-item-label, .sf-item-detail, [class*='label'], [class*='detail']) {
	white-space: normal !important;
	overflow: visible !important;
	text-overflow: clip !important;
	overflow-wrap: anywhere !important;
	word-break: break-word !important;
}

.sf-row[data-role='tagy.inline.working'] {
	padding: 4px 2px 2px;
	opacity: 0.92;
}

[data-role='tagy.overlay.panel'] > .sf-ov-card > .sf-ov-body {
	padding: 12px 18px 14px;
	gap: 12px;
	max-height: min(72vh, 580px);
	overflow-y: auto;
}

.sf-overlay[data-role='omp.autocomplete'] > .sf-ov-card {
	width: min(520px, calc(100vw - 32px)) !important;
	max-width: 520px !important;
	margin-bottom: 6px !important;
	border-radius: 12px !important;
}
.sf-overlay[data-role='omp.autocomplete'] .sf-ov-body {
	padding: 6px !important;
}
.sf-overlay[data-role='omp.autocomplete'] .sf-list {
	max-height: 264px !important;
	gap: 0 !important;
	overflow-y: auto;
}
.sf-overlay[data-role='omp.autocomplete'] .sf-item {
	height: 32px !important;
	min-height: 32px !important;
	box-sizing: border-box !important;
	padding: 0 10px !important;
	gap: 10px !important;
	border-radius: 8px;
}
.sf-overlay[data-role='omp.autocomplete'] .sf-item-label {
	min-width: 112px;
	flex: 0 1 auto;
}

[data-role='tagy.swarm.modal'] .sf-ov-body {
	gap: 12px;
	padding: 10px 16px 14px;
	display: flex;
	flex-direction: column;
	min-height: 0;
}
[data-role='tagy.swarm.modal'] .sf-ov-body > :is(.sf-split, .sf-scroll, .sf-card) {
	flex: 1 1 auto !important;
	min-height: 440px;
	height: calc(100vh - 168px) !important;
	max-height: none !important;
}
[data-role='tagy.swarm.modal'] .sf-split .sf-card {
	height: 100%;
	display: flex;
	flex-direction: column;
	min-height: 0;
	transition: box-shadow 0.16s var(--ease), border-color 0.16s var(--ease);
}
/* Soften selected pane ring inside Swarm Board instead of a harsh neon border. */
[data-role='tagy.swarm.modal'] .sf-split .sf-card.selected,
[data-role='tagy.swarm.modal'] .sf-split .sf-card[data-selected] {
	box-shadow:
		inset 0 0 0 1px color-mix(in oklab, var(--accent, #3d89fb) 45%, var(--l2)),
		0 4px 20px color-mix(in oklab, var(--accent, #3d89fb) 8%, transparent) !important;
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
	a.activeTimerPass = make(map[string]bool)
	v := tern.View{
		Main:  a.buildMainRegionLocked(),
		Dock:  a.buildDockRegionLocked(),
		Layer: a.buildLayerRegionLocked(),
	}
	for k := range a.liveTimers {
		if !a.activeTimerPass[k] {
			delete(a.liveTimers, k)
		}
	}
	a.activeTimerPass = nil
	return v
}

// liveAgeMsLocked returns a stable initial elapsed-ms anchor for a running node
// so Tern's native client-side live timer advances smoothly without `OpSet{"age"}`
// jitter on every streaming chunk.
func (a *App) liveAgeMsLocked(timerKey string, startedAt time.Time) *float64 {
	if startedAt.IsZero() {
		return nil
	}
	if a.activeTimerPass != nil {
		a.activeTimerPass[timerKey] = true
	}
	if a.liveTimers == nil {
		a.liveTimers = make(map[string]float64)
	}
	if ms, ok := a.liveTimers[timerKey]; ok {
		val := ms
		return &val
	}
	ms := float64(max(int64(0), time.Since(startedAt).Milliseconds()))
	a.liveTimers[timerKey] = ms
	return &ms
}

func (a *App) buildMainRegionLocked() tern.Nodes {
	var nodes tern.Nodes
	lastIdx := len(a.turns) - 1
	for idx, turn := range a.turns {
		isLast := idx == lastIdx
		canCache := !isLast && turn.Footer != nil && !a.turnHasPendingPermLocked(turn)
		if canCache && turn.cachedEpoch == a.viewCacheEpoch && len(turn.cachedNodes) > 0 {
			nodes = append(nodes, turn.cachedNodes...)
			continue
		}

		var turnNodes []tern.Element
		if turn.User != nil {
			turnNodes = append(turnNodes, a.buildUserPromptNodeLocked(turn.User))
		}
		replyChildren := a.buildTurnItemsLocked(turn)
		if isLast && a.shouldShowInlineFollowupLocked(turn) {
			replyChildren = append(replyChildren, a.buildInlineFollowupWorkingLocked(turn))
		}
		if turn.Footer != nil {
			if f := a.buildTurnFooterNodeLocked(turn, turn.Footer); f != nil {
				replyChildren = append(replyChildren, f)
			}
		}
		if len(replyChildren) > 0 {
			turnNodes = append(turnNodes, ui.Col{
				Common:   ui.Common{Key: turn.ID + "_r", Role: "omp.assistant"},
				Children: replyChildren,
			})
		}
		if canCache {
			turn.cachedNodes = turnNodes
			turn.cachedEpoch = a.viewCacheEpoch
		}
		nodes = append(nodes, turnNodes...)
	}

	if len(nodes) == 0 {
		nodes = append(nodes, a.buildWelcomeCardLocked())
	}
	return nodes
}

func (a *App) turnHasPendingPermLocked(turn *ConversationTurn) bool {
	if turn == nil || len(a.permQueue) == 0 {
		return false
	}
	frontID := a.permQueue[0].Req.ToolCall.ToolCallID
	if frontID == "" {
		return false
	}
	for _, it := range turn.Items {
		if it.Tool != nil && it.Tool.ID == frontID {
			return true
		}
	}
	return false
}

func (a *App) shouldShowInlineFollowupLocked(turn *ConversationTurn) bool {
	if turn == nil || !a.running || len(a.permQueue) > 0 || len(a.elicQueue) > 0 || len(turn.Items) == 0 {
		return false
	}
	for _, it := range turn.Items {
		if it.Streaming {
			return false
		}
		if it.Tool != nil {
			st, _ := a.effectiveToolRunStateLocked(it.Tool)
			if st == ui.Running || st == ui.Asking || st == ui.Pending {
				return false
			}
		}
	}
	return true
}

func (a *App) buildInlineFollowupWorkingLocked(turn *ConversationTurn) tern.Element {
	anchor := a.turnStart
	for i := len(turn.Items) - 1; i >= 0; i-- {
		it := turn.Items[i]
		if it.Tool != nil && !it.Tool.EndedAt.IsZero() {
			anchor = it.Tool.EndedAt
			break
		}
		if !it.EndedAt.IsZero() {
			anchor = it.EndedAt
			break
		}
	}
	var waitAge float64
	if ptr := a.liveAgeMsLocked("followup:"+turn.ID+fmt.Sprintf(":%d", len(turn.Items)), anchor); ptr != nil {
		waitAge = *ptr
	}
	return ui.Row{
		Common: ui.Common{Key: "inline_working", Role: "tagy.inline.working"},
		Align:  ui.AlignCenter,
		Gap:    ui.GapSM,
		Children: ui.Nodes(
			ui.Spinner{Common: ui.Common{Key: "sp", Tone: ui.ToneAccent}, Style: ui.SpinnerDots},
			ui.Shimmer{Common: ui.Common{Key: "lbl"}, Text: "Thinking…"},
			ui.Text{Common: ui.Common{Key: "sep"}, Spans: []ui.Span{{T: "·", S: "dim"}}},
			ui.Elapsed{Common: ui.Common{Key: "el"}, Age: waitAge, Format: ui.ElapsedShort},
		),
	}
}

// buildTurnItemsLocked groups consecutive reasoning & read-only exploration steps
// (`ItemThought`, `Read`, `Search`) into a clean `ui.Trace` summary rail while
// keeping file edits, shell commands, subagents, and prose messages prominent.
func (a *App) buildTurnItemsLocked(turn *ConversationTurn) []tern.Element {
	var out []tern.Element
	items := turn.Items
	supportsTrace := a.session == nil || a.session.Caps().HasKind("trace")

	for i := 0; i < len(items); {
		if supportsTrace && isExplorationStep(items[i]) {
			j := i + 1
			for j < len(items) && isExplorationStep(items[j]) {
				j++
			}
			group := items[i:j]
			if len(group) >= 2 {
				if tr := a.buildExplorationTraceLocked(group); tr != nil {
					out = append(out, tr)
				}
				i = j
				continue
			}
		}
		if el := a.buildTurnItemNodeLocked(items[i]); el != nil {
			out = append(out, el)
		}
		i++
	}
	return out
}

func isExplorationStep(it *TurnItem) bool {
	if it == nil {
		return false
	}
	if it.Kind == ItemThought {
		return strings.TrimSpace(it.Text) != ""
	}
	if it.Kind != ItemTool || it.Tool == nil {
		return false
	}
	t := it.Tool
	if t.IsQuestion || t.IsSubagent || len(t.Diffs) > 0 {
		return false
	}
	if t.Status == "ask" || t.Status == "failed" || t.Status == "error" {
		return false
	}
	if t.ExitCode != nil && *t.ExitCode != 0 {
		return false
	}
	icon, _ := classifyToolVerb(t)
	return icon == "read" || icon == "search"
}

func (a *App) buildExplorationTraceLocked(group []*TurnItem) tern.Element {
	if len(group) == 0 {
		return nil
	}
	traceKey := "tr_" + group[0].ID

	var (
		lines       []ui.TraceLine
		children    []tern.Element
		reads       int
		searches    int
		thoughts    int
		thoughtDur  time.Duration
		firstRead   string
		firstSearch string
		anyRunning  bool
		activeDesc  string
		startAt     time.Time
		endAt       time.Time
	)

	for _, it := range group {
		if !it.StartedAt.IsZero() && (startAt.IsZero() || it.StartedAt.Before(startAt)) {
			startAt = it.StartedAt
		}
		switch it.Kind {
		case ItemThought:
			thoughts++
			st := ui.Done
			if it.Streaming {
				st = ui.Running
				anyRunning = true
				activeDesc = "Thinking…"
			} else if !it.EndedAt.IsZero() && it.EndedAt.After(it.StartedAt) {
				d := it.EndedAt.Sub(it.StartedAt)
				thoughtDur += d
				if it.EndedAt.After(endAt) {
					endAt = it.EndedAt
				}
			}
			lineOpen := it.Streaming || a.expandAll
			if ov, ok := a.foldOverrides[it.ID]; ok {
				lineOpen = ov
			}
			lbl := "Reasoning"
			var tookMs *float64
			if !it.Streaming && !it.EndedAt.IsZero() && it.EndedAt.After(it.StartedAt) {
				ms := float64(it.EndedAt.Sub(it.StartedAt).Milliseconds())
				tookMs = &ms
			}
			lines = append(lines, ui.TraceLine{
				ID:     it.ID,
				Icon:   "sparkle",
				Title:  ui.T(lbl),
				Status: st,
				Took:   tookMs,
				Open:   lineOpen,
			})
			children = append(children, ui.Md{
				Common: ui.Common{Key: it.ID},
				Text:   it.Text,
				Stream: it.Streaming,
			})

		case ItemTool:
			t := it.Tool
			iconName, verb := classifyToolVerb(t)
			st, _ := a.effectiveToolRunStateLocked(t)
			target := firstNonEmptyStr(firstLineOnly(t.Target), t.Title)
			if iconName == "read" {
				reads++
				if firstRead == "" {
					firstRead = target
				}
			} else {
				searches++
				if firstSearch == "" {
					firstSearch = target
				}
			}
			if st == ui.Running || st == ui.Pending {
				anyRunning = true
				activeDesc = strings.TrimSpace(verb + " " + target)
			}
			var ageMs, tookMs *float64
			if st == ui.Running {
				ageMs = a.liveAgeMsLocked("traceline:"+it.ID, t.StartedAt)
			} else if !t.StartedAt.IsZero() && !t.EndedAt.IsZero() && t.EndedAt.After(t.StartedAt) {
				ms := float64(t.EndedAt.Sub(t.StartedAt).Milliseconds())
				tookMs = &ms
				if t.EndedAt.After(endAt) {
					endAt = t.EndedAt
				}
			}
			lineOpen := false
			if ov, ok := a.foldOverrides[it.ID]; ok {
				lineOpen = ov
			}
			lines = append(lines, ui.TraceLine{
				ID:     it.ID,
				Icon:   ui.IconName(iconName),
				Title:  ui.T(verb),
				Target: ui.T(target),
				Status: st,
				Age:    ageMs,
				Took:   tookMs,
				Open:   lineOpen,
			})
			if cleanOut := t.cleanOutputText(); cleanOut != "" {
				children = append(children, ui.Code{
					Common: ui.Common{Key: it.ID},
					Text:   limitLines(cleanOut, 40),
					Wrap:   true,
				})
			}
		}
	}

	var summary string
	traceStatus := ui.Done
	if anyRunning {
		traceStatus = ui.Running
		summary = firstNonEmptyStr(activeDesc, "Exploring workspace…")
	} else {
		var parts []string
		if reads == 1 && firstRead != "" {
			parts = append(parts, "Read "+firstRead)
		} else if reads > 1 {
			parts = append(parts, fmt.Sprintf("Read %d files", reads))
		}
		if searches == 1 && firstSearch != "" {
			parts = append(parts, "Searched "+truncateSingleLine(firstSearch, 28))
		} else if searches > 1 {
			parts = append(parts, fmt.Sprintf("%d searches", searches))
		}
		if thoughts > 0 {
			if thoughtDur >= 100*time.Millisecond {
				parts = append(parts, "Thought for "+formatDuration(thoughtDur))
			} else {
				parts = append(parts, "Thought")
			}
		}
		summary = strings.Join(parts, " · ")
	}

	open := anyRunning || !a.autoFold || a.expandAll
	if ov, ok := a.foldOverrides[traceKey]; ok {
		open = ov
	}

	var ageMs, tookMs *float64
	if anyRunning && !startAt.IsZero() {
		ageMs = a.liveAgeMsLocked("trace:"+traceKey, startAt)
	} else if !startAt.IsZero() && !endAt.IsZero() && endAt.After(startAt) {
		ms := float64(endAt.Sub(startAt).Milliseconds())
		tookMs = &ms
	}

	return ui.Trace{
		CommonWithoutTitle: ui.CommonWithoutTitle{
			Key: traceKey,
			OnToggle: func(ev *tern.Toggle) {
				a.mu.Lock()
				if ev.Item == "" {
					a.foldOverrides[traceKey] = ev.Open
				} else {
					a.foldOverrides[ev.Item] = ev.Open
				}
				a.bumpViewCacheLocked()
				a.mu.Unlock()
				a.requestRedraw()
			},
		},
		Variant:  ui.TraceSummary,
		Icon:     "sparkle",
		Title:    ui.T(summary),
		Summary:  ui.T(summary),
		Status:   traceStatus,
		Age:      ageMs,
		Took:     tookMs,
		Open:     &open,
		Lines:    lines,
		Children: children,
	}
}

// buildWelcomeCardLocked renders the centered Antigravity brand lockup, crisp
// native keycap hints, and lightweight quick-start suggestion chips.
func (a *App) buildWelcomeCardLocked() tern.Element {
	verParts := []string{"CLI"}
	if a.agentVer != "" {
		verParts[0] = "v" + strings.TrimPrefix(a.agentVer, "v")
	}
	if a.tierName != "" {
		verParts = append(verParts, a.tierName)
	}
	if a.gitBranch != "" {
		verParts = append(verParts, "⎇ "+a.gitBranch)
	}
	verLine := strings.Join(verParts, " · ")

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

	modeTone := ui.ToneSuccess
	switch a.modeValue {
	case "accept-edits":
		modeTone = ui.ToneInfo
	case "plan":
		modeTone = ui.ToneAccent
	case "default":
		modeTone = ui.ToneWarning
	}

	tipRow := ui.Row{
		Common: ui.Common{Key: "tip", Role: "omp.welcome.tip"},
		Align:  ui.AlignCenter,
		Gap:    ui.GapXS,
		Wrap:   true,
		Children: ui.Nodes(
			ui.Badge{
				Common: ui.Common{
					Key:     "mode_badge",
					Tone:    modeTone,
					Title:   modeConsequenceHint(a.modeValue),
					OnClick: func(*tern.Action) { go a.CycleMode() },
				},
				Text: firstNonEmptyStr(a.modeLabel, "Auto"),
			},
			ui.Text{Common: ui.Common{Key: "mode_desc"}, Spans: []ui.Span{{T: conciseModeSummary(a.modeValue), S: "muted"}}},
			ui.Text{Common: ui.Common{Key: "s1"}, Spans: []ui.Span{{T: "·", S: "dim"}}},
			ui.Kbd{Common: ui.Common{Key: "k_mode"}, Keys: []string{"shift", "tab"}},
			ui.Text{Common: ui.Common{Key: "l_mode"}, Spans: []ui.Span{{T: "mode", S: "muted"}}},
			ui.Text{Common: ui.Common{Key: "s2"}, Spans: []ui.Span{{T: "·", S: "dim"}}},
			ui.Kbd{Common: ui.Common{Key: "k_help"}, Keys: []string{"?"}},
			ui.Text{Common: ui.Common{Key: "l_help"}, Spans: []ui.Span{{T: "shortcuts", S: "muted"}}},
		),
	}

	suggestions := ui.Suggestions{
		Common: ui.Common{
			Key:  "starters",
			Role: "tagy.welcome.suggestions",
			OnActivate: func(ev *tern.Activate) {
				switch ev.Item {
				case "plan":
					a.insertSkillIntoComposer("/plan ")
				case "grill":
					a.insertSkillIntoComposer("/grill-me ")
				case "swarm":
					a.insertSkillIntoComposer("/swarm ")
				case "resume":
					go a.OpenResumePicker()
				}
			},
		},
		Variant: ui.SuggestChips,
		Items: []ui.Suggestion{
			{ID: "plan", Text: "/plan", Detail: "Draft plan", Icon: "layers"},
			{ID: "grill", Text: "/grill-me", Detail: "Design interview", Icon: "sparkle"},
			{ID: "swarm", Text: "/swarm", Detail: "Parallel agents", Icon: ui.IconBranch},
			{ID: "resume", Text: "/resume", Detail: "Saved chats", Icon: "history"},
		},
	}

	return ui.Card{
		Common: ui.Common{Key: "welcome", Role: "omp.welcome"},
		Children: ui.Nodes(
			ui.Row{
				Common:   ui.Common{Key: "lockup", Role: "omp.welcome.lockup"},
				Align:    ui.AlignCenter,
				Gap:      ui.GapMD,
				Children: ui.Nodes(logoNode, brandCol),
			},
			tipRow,
			suggestions,
		),
	}
}

func conciseModeSummary(mode string) string {
	switch mode {
	case "accept-edits":
		return "workspace edits auto-approved"
	case "plan":
		return "design before editing"
	case "default":
		return "asks before edits & commands"
	default:
		return "edits & safe commands auto-approved"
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
		itemID := it.ID
		role := "omp.thinking"
		var head ui.Rich
		collapsed := a.autoFold && !a.expandAll && !it.Streaming
		if ov, ok := a.foldOverrides[itemID]; ok {
			collapsed = !ov
		}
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
			Common: ui.Common{
				Key:  itemID,
				Role: role,
				OnToggle: func(ev *tern.Toggle) {
					a.mu.Lock()
					a.foldOverrides[itemID] = !ev.Collapsed
					a.bumpViewCacheLocked()
					a.mu.Unlock()
					a.requestRedraw()
				},
			},
			Head:        head,
			Collapsible: true,
			Collapsed:   collapsed,
			Children:    ui.Nodes(ui.Md{Common: ui.Common{Key: "body"}, Text: it.Text, Stream: it.Streaming}),
		}

	case ItemTool:
		if it.Tool == nil {
			return nil
		}
		if it.Tool.IsQuestion {
			return a.buildQuestionToolCardLocked(it.ID, it.Tool)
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
		var kids []tern.Element
		if len(it.Structured) > 0 {
			kids = it.Structured
		} else if strings.TrimSpace(it.Text) != "" {
			kids = ui.Nodes(ui.Md{Common: ui.Common{Key: "md"}, Text: it.Text})
		}
		var metaRich ui.Rich
		if it.Meta != "" {
			metaRich = ui.Spans(ui.Span{T: it.Meta, S: "dim mono"})
		}
		noticeID := it.ID
		collapsed := false
		if ov, ok := a.foldOverrides[noticeID]; ok {
			collapsed = !ov
		}
		return ui.Card{
			Common: ui.Common{
				Key:  noticeID,
				Tone: it.Tone,
				Role: "agent.local",
				OnToggle: func(ev *tern.Toggle) {
					a.mu.Lock()
					a.foldOverrides[noticeID] = !ev.Collapsed
					a.bumpViewCacheLocked()
					a.mu.Unlock()
					a.requestRedraw()
				},
			},
			Head:        ui.Spans(ui.Span{T: it.Title, S: "strong"}),
			Meta:        metaRich,
			Collapsible: true,
			Collapsed:   collapsed,
			Children:    kids,
		}
	}
	return nil
}

func (a *App) buildQuestionToolCardLocked(key string, t *ToolEntry) tern.Element {
	isActive := t.Status == "pending" || t.Status == "in_progress" || t.Status == "running" || t.Status == "ask"
	if isActive && len(t.QuestionSummary) == 0 {
		// Hide the redundant transcript card while the interactive Dock prompt card is active.
		return nil
	}
	if len(t.QuestionSummary) == 0 && strings.TrimSpace(t.Output) == "" && t.Status == "cancelled" {
		return nil
	}

	var body []tern.Element
	title := "Clarifying Question"
	if len(t.QuestionPrompts) > 1 || len(t.QuestionSummary) > 1 {
		title = "Clarifying Questions"
	}

	switch {
	case len(t.QuestionSummary) > 0:
		body = append(body, ui.KV{
			Common: ui.Common{Key: "qa"},
			Items:  t.QuestionSummary,
		})
	case len(t.QuestionPrompts) > 0:
		for i, p := range t.QuestionPrompts {
			body = append(body, ui.Text{
				Common: ui.Common{Key: fmt.Sprintf("q%d", i)},
				Spans:  []ui.Span{{T: p, S: "muted"}},
				Wrap:   ui.WrapWord,
			})
		}
		if out := strings.TrimSpace(t.Output); out != "" {
			body = append(body, ui.Md{Common: ui.Common{Key: "ans"}, Text: out})
		}
	case strings.TrimSpace(t.Output) != "":
		body = append(body, ui.Md{Common: ui.Common{Key: "ans"}, Text: strings.TrimSpace(t.Output)})
	}

	runState := mapToolRunState(t.Status)
	return ui.Card{
		Common:   ui.Common{Key: key, Tone: ui.ToneAccent, Role: "agent.local"},
		Icon:     "sparkle",
		Head:     ui.Spans(ui.Span{T: title, S: "strong"}),
		Status:   runState,
		Children: body,
	}
}

func (a *App) buildToolCardLocked(key string, t *ToolEntry) tern.Element {
	iconName, verb := classifyToolVerb(t)
	runState, isFrontPerm := a.effectiveToolRunStateLocked(t)
	userExpandOverride, hasExplicitOverride := a.foldOverrides[key]

	var meta []ui.Rich
	var body []tern.Element

	trimmedTitle := strings.TrimSpace(t.Title)
	trimmedTarget := strings.TrimSpace(t.Target)
	intentTip := ""
	if trimmedTitle != "" && !strings.EqualFold(trimmedTitle, trimmedTarget) && !strings.EqualFold(trimmedTitle, t.Name) {
		intentTip = trimmedTitle
		if len([]rune(trimmedTitle)) <= 42 {
			meta = append(meta, ui.Spans(ui.Span{T: trimmedTitle, S: "muted"}))
		}
	}

	totalAdd, totalDel := 0, 0
	for i, d := range t.Diffs {
		totalAdd += d.Added
		totalDel += d.Deleted
		diffEl := ui.Diff{
			Common: ui.Common{Key: fmt.Sprintf("diff%d", i)},
			Path:   d.Path,
			Mode:   ui.DiffAuto,
		}
		if len(d.Hunks) > 0 {
			diffEl.Hunks = d.Hunks
		} else {
			diffEl.Text = d.Unified
		}
		body = append(body, diffEl)
	}
	if totalAdd > 0 || totalDel > 0 {
		meta = append(meta, ui.Spans(
			ui.Span{T: fmt.Sprintf("+%d", totalAdd), S: "ins mono"},
			ui.Span{T: " "},
			ui.Span{T: fmt.Sprintf("−%d", totalDel), S: "del mono"},
		))
	}

	hasDiff := len(t.Diffs) > 0
	hasError := runState == ui.Errored || (t.ExitCode != nil && *t.ExitCode != 0)
	collapsed := !a.expandAll && !hasDiff && !hasError && runState == ui.Done
	if isFrontPerm {
		collapsed = false
	} else if hasExplicitOverride {
		collapsed = !userExpandOverride
	}

	showFullCmd := t.Command != "" && (strings.Contains(t.Command, "\n") || len([]rune(t.Command)) > 48 || isFrontPerm || (hasExplicitOverride && userExpandOverride))
	if showFullCmd {
		body = append(body, ui.Code{
			Common: ui.Common{Key: "cmd"},
			Lang:   "bash",
			Text:   t.Command,
			Wrap:   true,
		})
	}
	if out := strings.TrimRight(t.Output, "\r\n"); out != "" {
		ansiNode := ui.Ansi{
			Common: ui.Common{Key: "out", Role: "omp.tool.bash.output"},
			Text:   out,
			Follow: runState == ui.Running,
		}
		if runState == ui.Running && !(hasExplicitOverride && userExpandOverride) {
			ansiNode.Preview = ui.PreviewTail(6)
		}
		body = append(body, ansiNode)
	}

	isReadOrSearch := iconName == "read" || iconName == "search"
	var frame ui.ToolFrame
	if isReadOrSearch && !hasDiff && !isFrontPerm && !hasError {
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
	if cleanOut := t.cleanOutputText(); cleanOut != "" {
		copyParts = append(copyParts, cleanOut)
	}
	copyPayload := strings.Join(copyParts, "\n\n")

	toolActions := make(map[string]func(*tern.Action))
	if copyPayload != "" {
		toolActions["copy"] = func(*tern.Action) {
			if err := writeSystemClipboard(copyPayload); err != nil {
				a.pushToast("error", "Clipboard copy failed: "+err.Error())
			} else {
				a.pushToast("success", "Copied to clipboard")
			}
		}
	}

	var askSpec *ui.ToolAsk
	var confirmLook ui.ToolConfirm
	if isFrontPerm && len(a.permQueue) > 0 {
		req := a.permQueue[0].Req
		confirmLook = ui.ConfirmCard
		offersAlways := slices.ContainsFunc(req.Options, func(o acp.PermissionOption) bool {
			return strings.Contains(o.Kind, "allow_always")
		})
		var alwaysOpt ui.Always
		if !offersAlways {
			alwaysOpt = ui.NoAlways
		}
		askPrompt := "Allow " + firstNonEmptyStr(trimmedTitle, t.Name, "this action") + " to proceed?"
		if len(a.permQueue) > 1 {
			askPrompt += fmt.Sprintf(" (+%d queued)", len(a.permQueue)-1)
		}
		askSpec = &ui.ToolAsk{
			Text:   askPrompt,
			Allow:  "Allow",
			Deny:   "Deny",
			Always: alwaysOpt,
		}
		toolActions["allow"] = func(*tern.Action) {
			a.mu.Lock()
			a.resolvePermissionLocked(true, false, false)
			a.mu.Unlock()
			a.requestRedraw()
		}
		toolActions["always"] = func(*tern.Action) {
			a.mu.Lock()
			a.resolvePermissionLocked(true, true, false)
			a.mu.Unlock()
			a.requestRedraw()
		}
		toolActions["deny"] = func(*tern.Action) {
			a.mu.Lock()
			a.resolvePermissionLocked(false, false, false)
			a.mu.Unlock()
			a.requestRedraw()
		}
	}

	if len(toolActions) == 0 {
		toolActions = nil
	}

	node := ui.Tool{
		CommonWithoutTitle: ui.CommonWithoutTitle{
			Key:      key,
			OnAction: toolActions,
			OnToggle: func(ev *tern.Toggle) {
				a.mu.Lock()
				a.foldOverrides[key] = !ev.Collapsed
				a.bumpViewCacheLocked()
				a.mu.Unlock()
				a.requestRedraw()
			},
		},
		Name:        iconName,
		Title:       ui.T(verb),
		Target:      ui.T(firstNonEmptyStr(firstLineOnly(t.Target), t.Title)),
		TargetKind:  t.TargetKind,
		Intent:      intentTip,
		Meta:        meta,
		Status:      runState,
		Frame:       frame,
		Confirm:     confirmLook,
		Ask:         askSpec,
		Approved:    t.Approved,
		Collapsible: len(body) > 0 && !isFrontPerm,
		Collapsed:   &collapsed,
		Children:    body,
	}
	if t.ExitCode != nil && *t.ExitCode != 0 {
		node.Exit = *t.ExitCode
	}
	if runState == ui.Running {
		node.Age = a.liveAgeMsLocked("tool:"+key, t.StartedAt)
	} else if runState != ui.Asking && !t.StartedAt.IsZero() && !t.EndedAt.IsZero() && t.EndedAt.After(t.StartedAt) {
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
	if state == ui.AgentPending && !t.StartedAt.IsZero() {
		state = ui.AgentRunning
	}
	stats := &ui.AgentStats{}
	if state == ui.AgentRunning {
		stats.Age = a.liveAgeMsLocked("agent:"+key, t.StartedAt)
	} else if !t.StartedAt.IsZero() && !t.EndedAt.IsZero() && t.EndedAt.After(t.StartedAt) {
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
	if ov, ok := a.foldOverrides[key]; ok {
		collapsed = !ov
	}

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
		Common: ui.Common{
			Key:     key,
			OnClick: onClick,
			OnToggle: func(ev *tern.Toggle) {
				a.mu.Lock()
				a.foldOverrides[key] = !ev.Collapsed
				a.bumpViewCacheLocked()
				a.mu.Unlock()
				a.requestRedraw()
			},
		},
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
		var actions []tern.Element
		if promptText != "" {
			actions = append(actions, ui.Button{
				Common: ui.Common{
					Key:     "retry",
					OnClick: func(*tern.Action) { go a.SubmitPrompt(promptText) },
				},
				Text:    "Retry",
				Icon:    ui.IconRepeat,
				Variant: ui.ButtonPrimary,
				Size:    ui.SizeSM,
			})
		}
		actions = append(actions, ui.Button{
			Common: ui.Common{
				Key: "switch-model",
				OnClick: func(*tern.Action) {
					go a.OpenConfigPicker("model", "Select Model", ui.IconSparkle, "Search models…")
				},
			},
			Text:    "Switch Model",
			Icon:    ui.IconSparkle,
			Variant: ui.ButtonDefault,
			Size:    ui.SizeSM,
		})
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

	var spans []ui.Span
	var kvItems []ui.Pair
	if f.Duration > 0 {
		d := formatDuration(f.Duration)
		spans = append(spans, ui.Span{T: d, S: "dim mono"})
		kvItems = append(kvItems, ui.Pair{K: ui.Spans(ui.Span{T: "Duration", S: "muted"}), V: ui.Spans(ui.Span{T: d, S: "mono"})})
	}
	if f.Usage.TotalTokens > 0 {
		if len(spans) > 0 {
			spans = append(spans, ui.Span{T: " · ", S: "dim"})
		}
		spans = append(spans, ui.Span{T: compactCount(f.Usage.TotalTokens) + " tokens", S: "dim mono"})
		kvItems = append(kvItems,
			ui.Pair{K: ui.Spans(ui.Span{T: "Input", S: "muted"}), V: ui.Spans(ui.Span{T: formatWithCommas(f.Usage.InputTokens), S: "mono"})},
		)
		if f.Usage.CachedReadTokens > 0 {
			kvItems = append(kvItems, ui.Pair{K: ui.Spans(ui.Span{T: "Cached", S: "muted"}), V: ui.Spans(ui.Span{T: formatWithCommas(f.Usage.CachedReadTokens), S: "mono"})})
		}
		if f.Usage.ThoughtTokens > 0 {
			kvItems = append(kvItems, ui.Pair{K: ui.Spans(ui.Span{T: "Reasoning", S: "muted"}), V: ui.Spans(ui.Span{T: formatWithCommas(f.Usage.ThoughtTokens), S: "mono"})})
		}
		kvItems = append(kvItems,
			ui.Pair{K: ui.Spans(ui.Span{T: "Output", S: "muted"}), V: ui.Spans(ui.Span{T: formatWithCommas(f.Usage.OutputTokens), S: "mono"})},
			ui.Pair{K: ui.Spans(ui.Span{T: "Total", S: "muted"}), V: ui.Spans(ui.Span{T: formatWithCommas(f.Usage.TotalTokens), S: "mono strong"})},
		)
	}
	if len(spans) == 0 {
		return nil
	}
	if f.Stopped != "" && f.Stopped != "end_turn" {
		spans = append(spans, ui.Span{T: " · " + f.Stopped, S: "dim mono"})
	}

	var hover ui.Hovercard
	if len(kvItems) > 1 {
		hover = ui.Hovercard{
			Element: ui.Card{
				Head:     ui.Spans(ui.Span{T: "Turn Breakdown", S: "strong"}),
				Children: ui.Nodes(ui.KV{Items: kvItems}),
			},
		}
	}

	return ui.Row{
		Common: ui.Common{
			Key:       "turn-usage",
			Role:      "omp.turn.usage",
			Hovercard: hover,
		},
		Gap:      ui.GapXS,
		Align:    ui.AlignCenter,
		Children: ui.Nodes(ui.Text{Spans: spans}),
	}
}

func buildDockPanelCard(key string, tone ui.Tone, icon ui.IconName, head ui.Rich, meta ui.Rich, end tern.Element, foot tern.Element, body ...tern.Element) tern.Element {
	var kids []tern.Element
	if len(body) > 0 {
		kids = append(kids, ui.Col{
			Common:   ui.Common{Key: "body", Role: "tagy.dock.panel.body"},
			Gap:      ui.GapMD,
			Children: body,
		})
	}
	if foot != nil {
		kids = append(kids, ui.Rule{Common: ui.Common{Key: "foot_sep"}}, foot)
	}
	return ui.Card{
		Common:   ui.Common{Key: key, Role: "tagy.dock.panel", Tone: tone},
		Icon:     icon,
		Head:     head,
		Meta:     meta,
		End:      end,
		Children: kids,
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

	if qNode := a.buildQueueNodeLocked(); qNode != nil {
		dock = append(dock, qNode)
	}

	if permBar := a.buildPermissionHintBarLocked(); permBar != nil {
		dock = append(dock, permBar)
	}

	if wNode := a.buildWorkingLineLocked(); wNode != nil {
		dock = append(dock, wNode)
	}

	dock = append(dock, a.buildDockSlotLocked())
	return tern.Nodes{
		ui.Col{
			Common:   ui.Common{Key: "wrap"},
			Gap:      ui.GapNone,
			Children: dock,
		},
	}
}

func (a *App) buildDockSlotLocked() tern.Element {
	if len(a.elicQueue) > 0 {
		return a.buildElicitationDockPanelLocked(a.elicQueue[0])
	}
	return a.buildComposerNodeLocked()
}

func (a *App) buildPermissionHintBarLocked() tern.Element {
	if len(a.permQueue) == 0 {
		return nil
	}
	req := a.permQueue[0].Req
	offersAlways := slices.ContainsFunc(req.Options, func(o acp.PermissionOption) bool {
		return strings.Contains(o.Kind, "allow_always")
	})
	label := firstLineOnly(firstNonEmptyStr(req.ToolCall.Title, req.ToolCall.Name, "tool"))

	kids := []tern.Element{
		ui.Icon{Common: ui.Common{Key: "ic", Tone: ui.ToneWarning}, Name: ui.IconShieldAlert},
		ui.Text{
			Common:   ui.Common{Key: "lbl", Grow: 1},
			Wrap:     ui.WrapNone,
			Truncate: ui.TruncateEnd,
			Spans: []ui.Span{
				{T: "Approval needed · ", S: "warning strong"},
				{T: label, S: "muted"},
			},
		},
		ui.Kbd{Common: ui.Common{Key: "ky"}, Keys: []string{"y"}},
		ui.Text{Common: ui.Common{Key: "ly"}, Spans: []ui.Span{{T: "allow", S: "muted"}}},
	}
	if offersAlways {
		kids = append(kids,
			ui.Kbd{Common: ui.Common{Key: "ka"}, Keys: []string{"a"}},
			ui.Text{Common: ui.Common{Key: "la"}, Spans: []ui.Span{{T: "always", S: "muted"}}},
		)
	}
	kids = append(kids,
		ui.Kbd{Common: ui.Common{Key: "kn"}, Keys: []string{"n"}},
		ui.Text{Common: ui.Common{Key: "ln"}, Spans: []ui.Span{{T: "deny", S: "muted"}}},
	)
	return ui.Row{
		Common:   ui.Common{Key: "perm_hint", Role: "tagy.dock.row"},
		Align:    ui.AlignCenter,
		Gap:      ui.GapXS,
		Children: kids,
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
			ui.Button{
				Common: ui.Common{
					Key: "edit",
					OnClick: func(*tern.Action) {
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
					},
				},
				Text:    "Edit",
				Variant: ui.ButtonQuiet,
				Size:    ui.SizeSM,
			},
			ui.Button{
				Common: ui.Common{
					Key:   "drop",
					Title: "Remove queued prompt",
					OnClick: func(*tern.Action) {
						a.mu.Lock()
						a.removeQueuedByIDLocked(qid)
						a.mu.Unlock()
						a.requestRedraw()
					},
				},
				Icon:    "x",
				Variant: ui.ButtonQuiet,
				Size:    ui.SizeSM,
			},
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
	turnKey := "cur"
	if len(a.turns) > 0 {
		last := a.turns[len(a.turns)-1]
		turnKey = last.ID
		// Once the turn has rendered live trace/tool/message blocks in the transcript,
		// omit the duplicate Dock working strip to keep the bottom region clean.
		if len(last.Items) > 0 {
			return nil
		}
	}
	var workingAge float64
	if ptr := a.liveAgeMsLocked("working:"+turnKey, a.turnStart); ptr != nil {
		workingAge = *ptr
	}
	return ui.Row{
		Common: ui.Common{Key: "working", Role: "omp.working"},
		Align:  ui.AlignCenter,
		Gap:    ui.GapSM,
		Children: ui.Nodes(
			ui.Spinner{Common: ui.Common{Key: "spinner", Tone: ui.ToneAccent}, Style: ui.SpinnerStarburst},
			ui.Elapsed{Common: ui.Common{Key: "elapsed"}, Age: workingAge, Format: ui.ElapsedShort},
			ui.Text{Common: ui.Common{Key: "sep", Role: "omp.working.sep"}, Text: "·"},
			ui.Shimmer{Common: ui.Common{Key: "label", Role: "omp.working.label"}, Text: "Thinking…"},
			ui.Row{Common: ui.Common{Key: "fill", Grow: 1}},
		),
	}
}

// buildComposerNodeLocked builds the seated glass composer with top-edge context
// meter, attached image chips, live UTF-16 token decoration, and control bar.
func (a *App) buildComposerNodeLocked() tern.Element {
	cursor16 := a.composer.CursorUTF16()
	overlayBlocking := !a.isComposerActiveLocked()
	ghost := ""
	if !overlayBlocking && a.completion.Open() {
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
				if a.isComposerActiveLocked() && a.composer.ApplyNativeEdit(ev.From, ev.To, ev.Text, ev.Cursor, ev.Len) {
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
				if a.isComposerActiveLocked() {
					a.composer.Undo()
				}
				a.mu.Unlock()
				a.requestRedraw()
			},
			OnSend: func(ev *tern.Send) {
				a.mu.Lock()
				allowed := a.isComposerActiveLocked()
				if allowed {
					a.lastNativeSend = time.Now()
					a.composer.Reset()
					a.completion.Close()
				}
				a.mu.Unlock()
				if allowed {
					a.requestRedraw()
					go a.SubmitPrompt(ev.Text)
				}
			},
			OnFocus: func(ev *tern.Focus) {
				a.mu.Lock()
				allowed := a.isComposerActiveLocked()
				a.mu.Unlock()
				if allowed && a.surface != nil {
					_ = a.surface.Focus(ev.ID)
				}
			},
		},
		Field: ui.Field{
			Text:        a.composer.String(),
			Cursor:      &cursor16,
			Decor:       a.composer.Decor(),
			Ghost:       ghost,
			Placeholder: ui.T(placeholder),
			Readonly:    overlayBlocking,
			Sendable:    !a.completion.Open() && !overlayBlocking,
		},
		MaxLines: 12,
	}

	var kids []tern.Element
	if a.usedTokens > 0 && a.contextWindow > 0 && !a.completion.Open() {
		frac := min(1.0, float64(a.usedTokens)/float64(a.contextWindow))
		warn, bad := 0.75, 0.90
		kids = append(kids, ui.Meter{
			Common: ui.Common{
				Key:     "context",
				Role:    "omp.composer.context",
				Title:   fmt.Sprintf("%s / %s tokens (%.1f%%) · click to inspect", formatWithCommas(a.usedTokens), formatWithCommas(a.contextWindow), frac*100),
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
		Common: ui.Common{
			Key:   "composer",
			Role:  "omp.editor",
			Props: map[string]any{"composerPart": "composer"},
		},
		Gap:      ui.GapNone,
		Children: kids,
	}
}

func (a *App) buildComposerBarLocked() tern.Element {
	modelChip := ui.Row{
		Common: ui.Common{
			Key:     "model",
			Role:    "omp.composer.model",
			Title:   firstNonEmptyStr(a.welcomeModel, a.modelLabel) + " · /model",
			OnClick: func(*tern.Action) { go a.OpenConfigPicker("model", "Select Model", ui.IconSparkle, "Search models…") },
		},
		Gap:   ui.GapXS,
		Align: ui.AlignCenter,
		Children: ui.Nodes(
			ui.Icon{Name: ui.IconSparkle},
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
				Title: "Thinking level · /effort",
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
		bar = append(bar, ui.Button{
			Common: ui.Common{
				Key:     "stop",
				Role:    "omp.composer.stop",
				Title:   "Interrupt active turn",
				OnClick: func(*tern.Action) { go a.Interrupt() },
			},
			Text:    "Stop",
			Keys:    []string{"esc"},
			Variant: ui.ButtonDanger,
			Size:    ui.SizeSM,
		})
	} else {
		canSend := (strings.TrimSpace(a.composer.String()) != "" || len(a.pendingImages) > 0) && a.isComposerActiveLocked()
		sendVariant := ui.ButtonDefault
		if canSend {
			sendVariant = ui.ButtonPrimary
		}
		bar = append(bar, ui.Button{
			Common: ui.Common{
				Key:   "send",
				Role:  "omp.composer.send",
				Title: "Send prompt (Enter)",
				OnClick: func(*tern.Action) {
					a.mu.Lock()
					txt := a.composer.String()
					hasImgs := len(a.pendingImages) > 0
					allowed := a.isComposerActiveLocked()
					if allowed && (strings.TrimSpace(txt) != "" || hasImgs) {
						a.composer.Reset()
						a.completion.Close()
					}
					a.mu.Unlock()
					if allowed && (strings.TrimSpace(txt) != "" || hasImgs) {
						a.requestRedraw()
						go a.SubmitPrompt(txt)
					}
				},
			},
			Text:    "Send",
			Keys:    []string{"enter"},
			Variant: sendVariant,
			Size:    ui.SizeSM,
		})
	}

	return ui.Row{
		Common:   ui.Common{Key: "bar", Role: "omp.composer.bar"},
		Gap:      ui.GapSM,
		Align:    ui.AlignCenter,
		Children: bar,
	}
}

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

	activeMode := firstNonEmptyStr(a.modeValue, "auto")
	modeTone := ui.ToneSuccess
	modeIcon := ui.IconBolt
	switch activeMode {
	case "accept-edits":
		modeTone = ui.ToneInfo
		modeIcon = ui.IconPen
	case "plan":
		modeTone = ui.ToneAccent
		modeIcon = ui.IconLayers
	case "default":
		modeTone = ui.ToneWarning
		modeIcon = "shield"
	}
	segs = append(segs, ui.Seg{
		Common: ui.Common{
			Key:     "mode",
			Tone:    modeTone,
			Title:   modeConsequenceHint(activeMode) + " · Click or press Shift+Tab to cycle",
			OnClick: func(*tern.Action) { go a.CycleMode() },
		},
		Icon:     modeIcon,
		Text:     firstNonEmptyStr(a.modeLabel, prettyModeName(activeMode)),
		Priority: 7,
	})

	if a.gitBranch != "" {
		segs = append(segs, ui.Seg{
			Common:   ui.Common{Key: "branch", Title: "Active Git branch: " + a.gitBranch},
			Icon:     ui.IconBranch,
			Text:     a.gitBranch,
			Priority: 4,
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
				Title: "Restore Swarm bar (Alt+X) or open Board (Alt+S)",
				OnClick: func(*tern.Action) {
					a.mu.Lock()
					a.swarm.Hidden = false
					a.mu.Unlock()
					a.requestRedraw()
				},
			},
			Icon:     ui.IconBranch,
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

func (a *App) buildLayerRegionLocked() tern.Element {
	var layer tern.Nodes

	if a.completion.Open() && a.isComposerActiveLocked() {
		layer = append(layer, a.buildCompletionOverlayLocked())
	}

	if a.picker != nil {
		layer = append(layer, a.buildPickerNodeLocked(a.picker))
	}

	if a.prefsModal.Open {
		if pOv := a.buildPrefsOverlayLocked(); pOv != nil {
			layer = append(layer, pOv)
		}
	}

	if a.usageModal.Open {
		layer = append(layer, a.buildUsageOverlayLocked())
	}

	if a.contextModal.Open {
		if cOv := a.buildContextOverlayLocked(); cOv != nil {
			layer = append(layer, cOv)
		}
	}

	if a.showShortcuts {
		layer = append(layer, a.buildShortcutsOverlayLocked())
	}

	if a.swarm.BoardOpen {
		layer = append(layer, a.buildSwarmBoardOverlayLocked())
	}

	if a.artifactModal.Open {
		if artOv := a.buildArtifactOverlayLocked(); artOv != nil {
			layer = append(layer, artOv)
		}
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
	shortcutPairs := []ui.Pair{
		pair("Enter / Shift+Enter", "Send prompt / newline"),
		pair("Shift+Tab", "Cycle Agent Mode"),
		pair("Ctrl+V", "Paste text, @files, or image"),
		pair("Ctrl+R", "Open Artifacts & Plans"),
		pair("Alt+S / Alt+X", "Swarm Board / dock bar"),
		pair("Ctrl+O", "Toggle trace & tool folding"),
		pair("Esc / Ctrl+C", "Close panel or interrupt"),
	}
	commandPairs := []ui.Pair{
		pair("/model · /effort", "Switch model or thinking level"),
		pair("/config", "Configure execution & display"),
		pair("/usage · /context", "Account quota & token budget"),
		pair("/diff · !<cmd>", "Workspace diff & local shell"),
		pair("/plan · /grill-me", "Implementation plan & interview"),
		pair("/swarm · /boost", "Multi-agent swarm & deep work"),
		pair("@file · @worker", "Attach file or mention worker"),
	}
	foot := ui.Row{
		Common: ui.Common{Key: "foot", Role: "omp.actions"},
		Align:  ui.AlignCenter,
		Gap:    ui.GapSM,
		Children: ui.Nodes(
			ui.Spacer{Common: ui.Common{Key: "sp", Grow: 1}},
			ui.Button{
				Common: ui.Common{
					Key: "close",
					OnClick: func(*tern.Action) {
						a.mu.Lock()
						a.showShortcuts = false
						a.mu.Unlock()
						a.requestRedraw()
					},
				},
				Text:    "Close",
				Keys:    []string{"esc"},
				Variant: ui.ButtonPrimary,
				Size:    ui.SizeSM,
			},
		),
	}
	cols := ui.Row{
		Common: ui.Common{Key: "cols"},
		Align:  ui.AlignStart,
		Gap:    ui.GapLG,
		Children: ui.Nodes(
			ui.Col{
				Common: ui.Common{Key: "left", Grow: 1, Basis: ui.BasisFrac(0.5)},
				Gap:    ui.GapXS,
				Children: ui.Nodes(
					ui.Text{Common: ui.Common{Key: "lh"}, Spans: []ui.Span{{T: "Keyboard", S: "muted strong"}}},
					ui.KV{Common: ui.Common{Key: "lkv"}, Items: shortcutPairs},
				),
			},
			ui.Col{
				Common: ui.Common{Key: "right", Grow: 1, Basis: ui.BasisFrac(0.5)},
				Gap:    ui.GapXS,
				Children: ui.Nodes(
					ui.Text{Common: ui.Common{Key: "rh"}, Spans: []ui.Span{{T: "Slash & Mentions", S: "muted strong"}}},
					ui.KV{Common: ui.Common{Key: "rkv"}, Items: commandPairs},
				),
			},
		),
	}
	return ui.Overlay{
		Common:   ui.Common{Key: "shortcuts_modal", Role: "tagy.overlay.panel"},
		Anchor:   ui.AnchorCenter,
		Size:     ui.SizeLG,
		Modal:    true,
		Icon:     "keyboard",
		Head:     ui.Spans(ui.Span{T: "Shortcuts & Commands", S: "strong"}),
		Foot:     foot,
		Children: ui.Nodes(cols),
	}
}

func (a *App) buildUsageOverlayLocked() tern.Element {
	var (
		body     []tern.Element
		metaRich ui.Rich
	)
	if len(a.usageModal.Groups) == 1 && strings.TrimSpace(a.usageModal.Groups[0].Name) != "" {
		metaRich = ui.Spans(ui.Span{T: a.usageModal.Groups[0].Name, S: "muted"})
	}

	if a.usageModal.Loading && len(a.usageModal.Groups) == 0 {
		body = append(body, ui.Row{
			Common: ui.Common{Key: "loading"},
			Align:  ui.AlignCenter,
			Gap:    ui.GapSM,
			Children: ui.Nodes(
				ui.Spinner{Common: ui.Common{Key: "sp", Tone: ui.ToneAccent}, Style: ui.SpinnerDots},
				ui.Shimmer{Common: ui.Common{Key: "sh"}, Text: "Fetching account quota…"},
			),
		})
	} else if a.usageModal.Error != "" && len(a.usageModal.Groups) == 0 {
		body = append(body, ui.Empty{
			CommonWithoutTitle: ui.CommonWithoutTitle{Key: "err", Tone: ui.ToneError},
			Variant:            ui.EmptyInline,
			Frame:              true,
			Title:              ui.T("Quota unavailable"),
			Text:               ui.T(a.usageModal.Error),
		})
	} else {
		multiGroup := len(a.usageModal.Groups) > 1
		for gi, g := range a.usageModal.Groups {
			if gi > 0 {
				body = append(body, ui.Rule{Common: ui.Common{Key: fmt.Sprintf("gsep%d", gi)}})
			}
			if multiGroup && strings.TrimSpace(g.Name) != "" {
				body = append(body, ui.Text{
					Common: ui.Common{Key: fmt.Sprintf("gh%d", gi)},
					Spans:  []ui.Span{{T: g.Name, S: "muted strong"}},
				})
			}
			var groupRows []tern.Element
			for bi, b := range g.Buckets {
				rem := b.RemainingFraction
				tone := ui.ToneSuccess
				pctStyle := "mono strong"
				if rem < 0.15 {
					tone = ui.ToneError
					pctStyle = "error mono strong"
				} else if rem < 0.35 {
					tone = ui.ToneWarning
					pctStyle = "warning mono strong"
				}

				var rightKids []tern.Element
				if detail := strings.TrimSpace(b.Detail); detail != "" {
					rightKids = append(rightKids, ui.Text{
						Common: ui.Common{Key: "rst"},
						Wrap:   ui.WrapNone,
						Spans:  []ui.Span{{T: detail, S: "muted"}},
					})
				}
				rightKids = append(rightKids, ui.Text{
					Common: ui.Common{Key: "pct"},
					Wrap:   ui.WrapNone,
					Spans: []ui.Span{
						{T: fmt.Sprintf("%.0f%%", rem*100), S: pctStyle},
						{T: " remaining", S: "muted"},
					},
				})

				groupRows = append(groupRows, ui.Col{
					Common: ui.Common{Key: fmt.Sprintf("b%d", bi)},
					Gap:    ui.GapXS,
					Children: ui.Nodes(
						ui.Row{
							Common:  ui.Common{Key: "top"},
							Justify: ui.JustifyBetween,
							Align:   ui.AlignCenter,
							Gap:     ui.GapMD,
							Children: ui.Nodes(
								ui.Text{
									Common:   ui.Common{Key: "lbl", Grow: 1},
									Wrap:     ui.WrapNone,
									Truncate: ui.TruncateEnd,
									Spans:    []ui.Span{{T: b.Name, S: "strong"}},
								},
								ui.Row{
									Common:   ui.Common{Key: "meta"},
									Align:    ui.AlignCenter,
									Gap:      ui.GapMD,
									Children: rightKids,
								},
							),
						},
						ui.Meter{
							Common: ui.Common{Key: "bar", Tone: tone},
							Size:   ui.SizeMD,
							Value:  &rem,
						},
					),
				})
			}
			body = append(body, ui.Col{
				Common:   ui.Common{Key: fmt.Sprintf("g%d", gi)},
				Gap:      ui.GapMD,
				Children: groupRows,
			})
		}
	}

	foot := ui.Row{
		Common: ui.Common{Key: "foot", Role: "omp.actions"},
		Align:  ui.AlignCenter,
		Gap:    ui.GapSM,
		Children: ui.Nodes(
			ui.Button{
				Common: ui.Common{
					Key: "refresh",
					OnClick: func(*tern.Action) {
						go a.RefreshAccountUsage(true)
					},
				},
				Text:    "Refresh",
				Icon:    ui.IconRepeat,
				Keys:    []string{"r"},
				Busy:    a.usageModal.Loading,
				Variant: ui.ButtonDefault,
				Size:    ui.SizeSM,
			},
			ui.Spacer{Common: ui.Common{Key: "sp", Grow: 1}},
			ui.Button{
				Common: ui.Common{
					Key: "close",
					OnClick: func(*tern.Action) {
						a.mu.Lock()
						a.usageModal.Open = false
						a.mu.Unlock()
						a.requestRedraw()
					},
				},
				Text:    "Close",
				Keys:    []string{"esc"},
				Variant: ui.ButtonPrimary,
				Size:    ui.SizeSM,
			},
		),
	}

	return ui.Overlay{
		Common:   ui.Common{Key: "usage_modal", Role: "tagy.overlay.panel"},
		Anchor:   ui.AnchorCenter,
		Size:     ui.SizeMD,
		Modal:    true,
		Icon:     "gauge",
		Head:     ui.Spans(ui.Span{T: "Account Quota", S: "strong"}),
		Meta:     metaRich,
		Foot:     foot,
		Children: body,
	}
}

func (a *App) buildCompletionOverlayLocked() tern.Element {
	var rows []tern.Element
	for i, c := range a.completion.Items {
		icon := ui.IconSparkle
		if a.completion.Kind == "file" {
			if strings.HasPrefix(c.Label, "@") {
				icon = ui.IconUsers
			} else {
				icon = ui.IconFileCode
			}
		} else if strings.HasPrefix(c.Label, "/") {
			icon = ui.IconTerminal
		}
		var detRich, valRich ui.Rich
		if c.Detail != "" {
			detRich = ui.Spans(ui.Span{T: c.Detail, S: "muted"})
		}
		if c.Hint != "" {
			valRich = ui.Spans(ui.Span{T: c.Hint, S: "dim mono"})
		}
		rows = append(rows, ui.Item{
			Common: ui.Common{Key: fmt.Sprintf("c%d", i)},
			Icon:   icon,
			Label:  ui.Spans(ui.Span{T: c.Label, S: "mono strong"}),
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
		Anchor: ui.AtNode("dock.wrap.composer", "above"),
		Size:   ui.SizeMD,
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
				Selected: fmt.Sprintf("layer.complete.list.c%d", a.completion.Sel),
				Virtual:  len(rows) > 30,
				Children: rows,
			},
		),
	}
}

// compactModelDisplayName trims verbose vendor prefixes ("Claude ", "OpenAI ")
// so the model pill stays crisp alongside the thinking ring.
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

func (a *App) effectiveToolRunStateLocked(t *ToolEntry) (ui.RunState, bool) {
	if t == nil {
		return ui.Pending, false
	}
	isFrontPerm := len(a.permQueue) > 0 && t.ID != "" && a.permQueue[0].Req.ToolCall.ToolCallID == t.ID
	if isFrontPerm {
		return ui.Asking, true
	}
	st := mapToolRunState(t.Status)
	if st == ui.Pending && !t.StartedAt.IsZero() && t.EndedAt.IsZero() {
		return ui.Running, false
	}
	return st, false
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
