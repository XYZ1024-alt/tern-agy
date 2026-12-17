package ui

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/stencil-hq/tern-sdk/go/tern"
	"github.com/stencil-hq/tern-sdk/go/tern/ui"
)

func (a *App) buildDockRegionLocked() tern.Nodes {
	var dock tern.Nodes

	planHUD, planFull := a.buildPlanNodesLocked()
	if planFull != nil {
		dock = append(dock, planFull)
	}

	if swDock := a.buildSwarmDockLocked(); swDock != nil {
		dock = append(dock, swDock)
	}

	if qNode := a.buildQueueNodeLocked(); qNode != nil {
		dock = append(dock, qNode)
	}

	wNode := a.buildWorkingLineLocked()
	switch {
	case wNode != nil && planHUD != nil:
		dock = append(dock, ui.Row{
			Common:   ui.Common{Key: "activity", Role: "omp.hud.activity"},
			Align:    ui.AlignCenter,
			Children: ui.Nodes(wNode, planHUD),
		})
	case planHUD != nil:
		dock = append(dock, ui.Row{
			Common:   ui.Common{Key: "activity", Role: "omp.hud.activity"},
			Align:    ui.AlignCenter,
			Children: ui.Nodes(planHUD),
		})
	case wNode != nil:
		dock = append(dock, ui.Row{
			Common:   ui.Common{Key: "activity", Role: "omp.hud.activity"},
			Align:    ui.AlignCenter,
			Children: ui.Nodes(wNode),
		})
	}

	if hintNode := a.buildShortcutsHintLocked(); hintNode != nil {
		dock = append(dock, hintNode)
	}

	if len(a.elicQueue) > 0 {
		dock = append(dock, a.buildElicitationDockNodeLocked(a.elicQueue[0]))
	}

	if authNode := a.buildAuthRecoveryNodeLocked(); authNode != nil {
		dock = append(dock, authNode)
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

func (a *App) buildPlanNodesLocked() (hud tern.Element, full tern.Element) {
	if len(a.plan) == 0 {
		return nil, nil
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
		case "dropped", "skipped", "cancelled":
			st = ui.TodoDropped
		default:
			hasOpen = true
		}
		todos = append(todos, ui.Todo{
			ID:     strconv.Itoa(i),
			Text:   ui.T(p.Content),
			Status: st,
		})
	}
	if !hasOpen && !a.showPlan && !a.expandAll {
		return nil, nil
	}
	togglePlan := func(*tern.Activate) {
		a.mu.Lock()
		a.showPlan = !a.showPlan
		a.mu.Unlock()
		a.requestRedraw()
	}
	if a.showPlan || a.expandAll {
		return nil, ui.Row{
			Common: ui.Common{Key: "plan_row", Role: "tagy.dock.row"},
			Align:  ui.AlignCenter,
			Children: ui.Nodes(
				ui.Checklist{
					Common: ui.Common{
						Key:        "plan",
						Grow:       1,
						OnActivate: togglePlan,
					},
					Mode:   ui.ChecklistFull,
					Phases: []ui.Phase{{ID: "plan", Title: ui.T("Plan"), Items: todos}},
				},
			),
		}
	}
	return ui.Checklist{
		Common: ui.Common{
			Key:        "todo",
			Role:       "omp.hud.todo",
			OnActivate: togglePlan,
		},
		Mode:   ui.ChecklistHUD,
		Phases: []ui.Phase{{ID: "plan", Title: ui.T("Plan"), Items: todos}},
	}, nil
}

func (a *App) buildShortcutsHintLocked() tern.Element {
	if !a.showShortcuts || len(a.elicQueue) > 0 {
		return nil
	}
	pair := func(k, v string) ui.Pair {
		return ui.Pair{
			K: ui.Spans(ui.Span{T: k, S: "code"}),
			V: ui.Spans(ui.Span{T: v, S: "muted"}),
		}
	}
	return ui.Card{
		Common: ui.Common{Key: "shortcuts_hint", Role: "tagy.shortcuts.hint"},
		Head:   ui.Spans(ui.Span{T: "Shortcuts & Local Commands", S: "strong"}),
		End: ui.Button{
			Common: ui.Common{
				Key:   "close",
				Title: "Dismiss shortcuts (? or Esc)",
				OnClick: func(*tern.Action) {
					a.mu.Lock()
					a.showShortcuts = false
					a.forceFocus = true
					a.mu.Unlock()
					a.requestRedraw()
					a.focusComposer()
				},
			},
			Icon:    "x",
			Variant: ui.ButtonQuiet,
			Size:    ui.SizeSM,
		},
		Children: ui.Nodes(
			ui.KV{
				Common: ui.Common{Key: "kv"},
				Layout: ui.KVInline,
				Items: []ui.Pair{
					pair("Enter / Shift+Enter", "send / newline"),
					pair("Alt+M", "interrupt & send immediately"),
					pair("Up / Down · Ctrl+P/N", "prompt history"),
					pair("Shift+Tab", "cycle mode"),
					pair("Ctrl+V / Alt+V", "paste / image"),
					pair("Ctrl+O", "expand traces & tools"),
					pair("Alt+S / Alt+X", "Swarm Workspace / toggle bar"),
					pair("!<cmd>", "local shell"),
					pair("@file / @agent", "attach file or mention worker"),
					pair("/swarm board", "open live Swarm Workspace"),
					pair("/model · /effort · /mode", "session config"),
					pair("/usage · /context · /diff", "quota, context & git diff"),
					pair("/skills · /mcp · /plugin · /agents · /tasks", "skills, tasks & integrations"),
					pair("/resume · /continue · /fork · /new · /exit", "session control"),
				},
			},
		),
	}
}

func (a *App) buildQueueNodeLocked() tern.Element {
	total := len(a.queue)
	if a.urgentPrompt != nil {
		total++
	}
	if total == 0 {
		return nil
	}
	type displayEntry struct {
		item   queuedPrompt
		urgent bool
	}
	entries := make([]displayEntry, 0, total)
	if a.urgentPrompt != nil {
		entries = append(entries, displayEntry{item: *a.urgentPrompt, urgent: true})
	}
	for _, q := range a.queue {
		entries = append(entries, displayEntry{item: q})
	}
	var rows []tern.Element
	for i, entry := range entries {
		q := entry.item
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
		rowIcon := ui.IconClock
		rowTitle := "Queued follow-up"
		if entry.urgent {
			rowIcon = ui.IconBolt
			rowTitle = "Interrupting active run to send immediately"
		}
		rowKids := []tern.Element{
			ui.Icon{Common: ui.Common{Key: "icon"}, Name: rowIcon},
			ui.Text{
				Common:   ui.Common{Key: "text", Grow: 1},
				Text:     truncateSingleLine(summary, 90),
				Wrap:     ui.WrapNone,
				Truncate: ui.TruncateEnd,
			},
		}
		if entry.urgent {
			rowKids = append(rowKids, ui.Badge{
				Common: ui.Common{
					Key:   "urgent",
					Role:  "omp.queue.count",
					Tone:  ui.ToneAccent,
					Title: "Interrupting active turn to send next",
				},
				Text: "sending next",
			})
		}
		if i == 0 && total > 1 {
			rowKids = append(rowKids, ui.Badge{
				Common: ui.Common{
					Key:   "count",
					Role:  "omp.queue.count",
					Title: fmt.Sprintf("%d messages queued", total),
				},
				Text: fmt.Sprintf("%d queued", total),
			})
		}
		rowKids = append(rowKids,
			ui.Row{
				Common: ui.Common{
					Key:   "edit",
					Role:  "omp.queue.edit",
					Title: "Edit queued prompt",
					OnClick: func(*tern.Action) {
						a.mu.Lock()
						removed, ok := a.popQueuedByIDLocked(qid)
						editText := qtext
						editImgs := qimgs
						if ok {
							editText = removed.Text
							editImgs = slices.Clone(removed.Images)
						}
						if editText != "" {
							if a.composer.Empty() {
								a.composer.Set(editText)
							} else {
								a.composer.Insert("\n" + editText)
							}
						}
						if len(editImgs) > 0 {
							a.pendingImages = append(a.pendingImages, editImgs...)
						}
						a.forceFocus = true
						a.mu.Unlock()
						a.requestRedraw()
						a.focusComposer()
					},
				},
				Gap:      ui.GapXS,
				Align:    ui.AlignCenter,
				Children: ui.Nodes(ui.Text{Common: ui.Common{Key: "lbl"}, Text: "Edit"}),
			},
			ui.Row{
				Common: ui.Common{
					Key:   "drop",
					Role:  "omp.queue.edit",
					Title: "Remove queued prompt",
					OnClick: func(*tern.Action) {
						a.mu.Lock()
						a.removeQueuedByIDLocked(qid)
						a.mu.Unlock()
						a.requestRedraw()
					},
				},
				Align:    ui.AlignCenter,
				Children: ui.Nodes(ui.Text{Common: ui.Common{Key: "x"}, Text: "×"}),
			},
		)
		rows = append(rows, ui.Row{
			Common:   ui.Common{Key: qid, Role: "omp.queue.item", Title: rowTitle},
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

func (a *App) popQueuedByIDLocked(id string) (queuedPrompt, bool) {
	if a.urgentPrompt != nil && a.urgentPrompt.ID == id {
		item := *a.urgentPrompt
		a.urgentPrompt = nil
		a.urgentCancelDone = nil
		return item, true
	}
	for i, item := range a.queue {
		if item.ID == id {
			a.queue = slices.Delete(a.queue, i, i+1)
			return item, true
		}
	}
	return queuedPrompt{}, false
}

func (a *App) removeQueuedByIDLocked(id string) {
	_, _ = a.popQueuedByIDLocked(id)
}

func (a *App) buildWorkingLineLocked() tern.Element {
	if !a.running || len(a.permQueue) > 0 || len(a.elicQueue) > 0 {
		return nil
	}
	turnKey := "cur"
	workingLabel := "Thinking…"
	if len(a.turns) > 0 {
		last := a.turns[len(a.turns)-1]
		turnKey = last.ID
		if len(last.Items) > 0 {
			return nil
		}
		if last.IsCompact {
			workingLabel = "Compacting conversation…"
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
			ui.Shimmer{Common: ui.Common{Key: "label", Role: "omp.working.label"}, Text: workingLabel},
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
		placeholder = "Queue a follow-up (Alt+M to interrupt & send)…"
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
						a.showShortcuts = false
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
					a.refreshCompletionLocked(false)
				}
				a.mu.Unlock()
				a.requestRedraw()
			},
			OnSend: func(ev *tern.Send) {
				a.mu.Lock()
				allowed := a.isComposerActiveLocked()
				var textToSend string
				if allowed {
					a.lastNativeSend = time.Now()
					textToSend = firstNonEmptyStr(ev.Text, a.composer.String())
					a.composer.Reset()
					a.completion.Close()
					a.showShortcuts = false
				}
				a.mu.Unlock()
				if allowed {
					a.requestRedraw()
					go a.SubmitPrompt(textToSend)
				}
			},
			OnFocus: func(ev *tern.Focus) {
				a.mu.Lock()
				allowed := a.isComposerActiveLocked()
				sf := a.surface
				a.mu.Unlock()
				if allowed && sf != nil && !sf.Closed() {
					_ = sf.Focus(ev.ID)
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
				Key:   "context",
				Role:  "omp.composer.context",
				Title: fmt.Sprintf("%s / %s tokens (%.1f%%) · /compact to free context", formatWithCommas(a.usedTokens), formatWithCommas(a.contextWindow), frac*100),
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

	var composerTone ui.Tone
	if a.running {
		composerTone = ui.TonePending
	}

	return ui.Col{
		Common: ui.Common{
			Key:   "composer",
			Role:  "omp.editor",
			Tone:  composerTone,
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
			Props:   map[string]any{"composerPart": "model"},
			OnClick: func(*tern.Action) { go a.OpenConfigPicker("model", "Select Model", ui.IconSparkle, "Search models…") },
		},
		Gap:   ui.GapXS,
		Align: ui.AlignCenter,
		Children: ui.Nodes(
			ui.Icon{Common: ui.Common{Key: "icon"}, Name: "model"},
			ui.Text{
				Common: ui.Common{Key: "name"},
				Wrap:   ui.WrapNone,
				Text:   compactModelDisplayName(a.modelLabel),
			},
			ui.Icon{Common: ui.Common{Key: "chev"}, Name: "chev"},
		),
	}

	bar := []tern.Element{modelChip}
	if a.effortLabel != "" {
		bar = append(bar, ui.Row{
			Common: ui.Common{
				Key:   "effort",
				Role:  "omp.composer.effort",
				Title: "Thinking effort · /effort",
				OnClick: func(*tern.Action) {
					go a.OpenConfigPicker("thought_level", "Thinking Level", ui.IconSparkle, "Search thinking levels…")
				},
			},
			Gap:   ui.GapXS,
			Align: ui.AlignCenter,
			Children: ui.Nodes(
				ui.Effort{Common: ui.Common{Key: "glyph"}, Level: mapEffortLevel(a.effortLabel)},
				ui.Text{Common: ui.Common{Key: "level"}, Wrap: ui.WrapNone, Text: a.effortLabel},
			),
		})
	}

	bar = append(bar, a.buildComposerExtrasLocked())

	if a.running {
		bar = append(bar, ui.Text{
			Common: ui.Common{
				Key:     "stop",
				Role:    "omp.composer.stop",
				Title:   "Stop  esc",
				Tone:    ui.ToneError,
				OnClick: func(*tern.Action) { go a.Interrupt() },
			},
			Text: "Stop",
		})
	} else {
		canSend := (strings.TrimSpace(a.composer.String()) != "" || len(a.pendingImages) > 0) && a.isComposerActiveLocked()
		var sendTone ui.Tone
		var onSendClick func(*tern.Action)
		if canSend {
			onSendClick = func(*tern.Action) {
				a.mu.Lock()
				txt := a.composer.String()
				hasImgs := len(a.pendingImages) > 0
				allowed := a.isComposerActiveLocked()
				if allowed && (strings.TrimSpace(txt) != "" || hasImgs) {
					a.composer.Reset()
					a.completion.Close()
					a.showShortcuts = false
				}
				a.mu.Unlock()
				if allowed && (strings.TrimSpace(txt) != "" || hasImgs) {
					a.requestRedraw()
					go a.SubmitPrompt(txt)
				}
			}
		} else {
			sendTone = ui.ToneMuted
		}
		bar = append(bar, ui.Kbd{
			Common: ui.Common{
				Key:     "send",
				Role:    "omp.composer.send",
				Title:   "Send  ↵",
				Tone:    sendTone,
				OnClick: onSendClick,
			},
			Keys: []string{"enter"},
		})
	}

	return ui.Row{
		Common: ui.Common{
			Key:   "bar",
			Role:  "omp.composer.bar",
			Props: map[string]any{"composerPart": "bar"},
		},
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
		if a.connErr != "" || a.authRequired {
			tip := firstNonEmptyStr(a.connErr, a.authErr, "Disconnected") + " · Click to reconnect"
			segs = append(segs, ui.Seg{
				Common: ui.Common{
					Key:     "state",
					Tone:    ui.ToneError,
					Title:   tip,
					OnClick: func(*tern.Action) { go a.Reconnect() },
				},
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

	if a.swarm.Active {
		swWorking := a.swarm.WorkingCount()
		swTone := ui.ToneSuccess
		swText := "swarm"
		if swWorking > 0 {
			swTone = ui.ToneAccent
			swText = fmt.Sprintf("swarm · %d working", swWorking)
		} else if n := a.swarm.ActiveWorkerCount(); n > 0 {
			swText = fmt.Sprintf("swarm · %d active", n)
		}
		segs = append(segs, ui.Seg{
			Common: ui.Common{
				Key:   "swarm",
				Tone:  swTone,
				Title: "Open Swarm Workspace (Alt+S) · Alt+X toggles Swarm bar",
				OnClick: func(*tern.Action) {
					a.mu.Lock()
					a.openSwarmWorkspaceLocked("")
					a.mu.Unlock()
					a.requestRedraw()
				},
			},
			Icon:     ui.IconBranch,
			Text:     swText,
			Priority: 8,
		})
	}

	if a.urgentPrompt != nil {
		text := "sending next"
		if n := len(a.queue); n > 0 {
			text = fmt.Sprintf("sending next · +%d", n)
		}
		segs = append(segs, ui.Seg{
			Common:   ui.Common{Key: "queued", Tone: ui.ToneAccent},
			Icon:     ui.IconBolt,
			Text:     text,
			Priority: 6,
		})
	} else if n := len(a.queue); n > 0 {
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

	if a.swarm.BoardOpen {
		layer = append(layer, a.buildSwarmWorkspaceOverlayLocked())
	}

	if a.tasksModal.Open {
		if tOv := a.buildTasksOverlayLocked(); tOv != nil {
			layer = append(layer, tOv)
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

func (a *App) buildAuthRecoveryNodeLocked() tern.Element {
	if !a.authRequired {
		return nil
	}

	var defaultMethodID string
	var defaultMethodName string
	for _, m := range a.authMethods {
		if m.ID == "oauth-personal" {
			defaultMethodID = m.ID
			defaultMethodName = firstNonEmptyStr(m.Name, "Sign in")
			break
		}
	}
	if defaultMethodID == "" && len(a.authMethods) > 0 {
		defaultMethodID = a.authMethods[0].ID
		defaultMethodName = firstNonEmptyStr(a.authMethods[0].Name, "Sign in")
	}

	var authDisabled ui.Disabled
	if a.authInFlight {
		authDisabled = ui.Off
	}

	var actions []tern.Element
	if defaultMethodID != "" {
		mid := defaultMethodID
		actions = append(actions, ui.Button{
			Common: ui.Common{
				Key:   "authenticate",
				Title: "Authenticate via ACP (" + mid + ")",
				OnClick: func(*tern.Action) {
					go func() { _ = a.AuthenticateWithMethod(mid) }()
				},
			},
			Text:     defaultMethodName,
			Variant:  ui.ButtonPrimary,
			Size:     ui.SizeSM,
			Busy:     a.authInFlight,
			Disabled: authDisabled,
		})
	}
	actions = append(actions, ui.Button{
		Common: ui.Common{
			Key:   "login",
			Title: "Run `agy acp --login` to sign in interactively",
			OnClick: func(*tern.Action) {
				go func() { _ = a.LaunchTerminalLogin() }()
			},
		},
		Text:     "agy acp --login",
		Variant:  ui.ButtonQuiet,
		Size:     ui.SizeSM,
		Busy:     a.authInFlight && defaultMethodID == "",
		Disabled: authDisabled,
	})
	if len(a.authMethods) > 1 || a.canLogout {
		actions = append(actions, ui.Button{
			Common: ui.Common{
				Key:   "methods",
				Title: "Choose authentication method",
				OnClick: func(*tern.Action) {
					go a.OpenAuthPicker()
				},
			},
			Text:    "Methods…",
			Variant: ui.ButtonQuiet,
			Size:    ui.SizeSM,
		})
	}
	actions = append(actions, ui.Button{
		Common: ui.Common{
			Key:   "reconnect",
			Title: "Retry connecting to Antigravity",
			OnClick: func(*tern.Action) {
				go func() { _ = a.Reconnect() }()
			},
		},
		Text:    "Reconnect",
		Variant: ui.ButtonQuiet,
		Size:    ui.SizeSM,
	})

	detail := "Sign in to continue, or run `agy acp --login` and click Reconnect."
	if msg := firstLineOnly(strings.TrimSpace(a.authErr)); msg != "" {
		detail = msg + " — run `agy acp --login` or select a sign-in method below."
	}

	return ui.Card{
		Common: ui.Common{Key: "auth_recovery", Role: "tagy.auth.recovery", Tone: ui.ToneWarning},
		Head:   ui.Spans(ui.Span{T: "Authentication Required", S: "strong"}),
		Children: ui.Nodes(
			ui.Text{
				Common: ui.Common{Key: "msg"},
				Spans:  []ui.Span{{T: detail, S: "muted"}},
				Wrap:   ui.WrapWord,
			},
			ui.Row{
				Common:   ui.Common{Key: "actions"},
				Gap:      ui.GapXS,
				Wrap:     true,
				Align:    ui.AlignCenter,
				Children: actions,
			},
		),
	}
}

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
