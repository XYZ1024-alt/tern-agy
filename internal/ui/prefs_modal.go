package ui

import (
	"slices"

	"github.com/XYZ1024-alt/tern-agy/internal/acp"
	"github.com/stencil-hq/tern-sdk/go/tern"
	"github.com/stencil-hq/tern-sdk/go/tern/ui"
)

type prefsModalState struct {
	Open  bool
	Focus string
}

// OpenSettingsMenu opens the centered Antigravity Settings overlay (`/config`).
func (a *App) OpenSettingsMenu() {
	a.mu.Lock()
	a.closeTransientPanelsLocked()
	a.prefsModal.Open = true
	if a.prefsModal.Focus == "" {
		a.prefsModal.Focus = "model"
	}
	a.mu.Unlock()
	a.requestRedraw()
}

func (a *App) prefsRowOrderLocked() []string {
	rows := []string{"model"}
	if tlOpt, ok := acp.FindConfig(a.configOpts, "thought_level"); ok && len(tlOpt.Options) > 0 {
		rows = append(rows, "thought_level")
	}
	rows = append(rows, "mode", "auto_fold", "expand_all")
	return rows
}

func (a *App) handlePrefsModalKeyLocked(k tern.Key) bool {
	if !a.prefsModal.Open {
		return false
	}
	rows := a.prefsRowOrderLocked()
	curIdx := slices.Index(rows, a.prefsModal.Focus)
	if curIdx < 0 {
		curIdx = 0
		a.prefsModal.Focus = rows[0]
	}

	switch {
	case k.Is("escape"), k.Is("q"):
		a.prefsModal.Open = false
	case k.Is("m"):
		a.prefsModal.Open = false
		go a.OpenConfigPicker("model", "Select Model", ui.IconSparkle, "Search models…")
	case k.Is("shift+tab"):
		go a.CycleMode()
	case k.Is("down"), k.Is("j"), k.Is("tab"):
		a.prefsModal.Focus = rows[(curIdx+1)%len(rows)]
	case k.Is("up"), k.Is("k"):
		a.prefsModal.Focus = rows[(curIdx-1+len(rows))%len(rows)]
	case k.Is("left"), k.Is("right"):
		dir := 1
		if k.Is("left") {
			dir = -1
		}
		a.stepFocusedPrefLocked(a.prefsModal.Focus, dir)
	case k.Is("enter"), k.Text == " " && !k.Ctrl && !k.Alt && !k.Meta:
		switch a.prefsModal.Focus {
		case "model":
			a.prefsModal.Open = false
			go a.OpenConfigPicker("model", "Select Model", ui.IconSparkle, "Search models…")
		case "auto_fold":
			a.autoFold = !a.autoFold
			a.bumpViewCacheLocked()
		case "expand_all":
			a.expandAll = !a.expandAll
			a.bumpViewCacheLocked()
		default:
			a.stepFocusedPrefLocked(a.prefsModal.Focus, 1)
		}
	}
	return true
}

func (a *App) stepFocusedPrefLocked(rowID string, dir int) {
	switch rowID {
	case "model", "thought_level", "mode":
		opt, ok := acp.FindConfig(a.configOpts, rowID)
		if !ok || len(opt.Options) == 0 {
			if rowID == "mode" {
				go a.CycleMode()
			}
			return
		}
		cur := 0
		for i, ch := range opt.Options {
			if ch.Value == opt.CurrentValue {
				cur = i
				break
			}
		}
		next := opt.Options[(cur+dir+len(opt.Options))%len(opt.Options)].Value
		go a.SetOptionByUser(rowID, next)
	case "auto_fold":
		a.autoFold = !a.autoFold
		a.bumpViewCacheLocked()
	case "expand_all":
		a.expandAll = !a.expandAll
		a.bumpViewCacheLocked()
	}
}

func (a *App) buildPrefsOverlayLocked() tern.Element {
	if !a.prefsModal.Open {
		return nil
	}

	var modelOptions []ui.SelectOption
	if mOpt, ok := acp.FindConfig(a.configOpts, "model"); ok {
		for _, ch := range mOpt.Options {
			modelOptions = append(modelOptions, ui.SelectOption{
				Value: ch.Value,
				Label: firstNonEmptyStr(ch.Name, ch.Value),
			})
		}
	}
	if len(modelOptions) == 0 {
		modelOptions = append(modelOptions, ui.SelectOption{
			Value: a.modelValue,
			Label: firstNonEmptyStr(a.modelLabel, "Auto"),
		})
	}

	focusRow := a.prefsModal.Focus
	if !slices.Contains(a.prefsRowOrderLocked(), focusRow) {
		focusRow = "model"
	}

	rowTone := func(id string) ui.Tone {
		if focusRow == id {
			return ui.ToneAccent
		}
		return ui.ToneNeutral
	}

	var execRows []tern.Element
	execRows = append(execRows, ui.FormField{
		Common:  ui.Common{Key: "f_model", Tone: rowTone("model")},
		Variant: ui.FieldRow,
		Label:   ui.T("Model"),
		Hint:    ui.T("Synced with ~/.gemini/antigravity-cli/settings.json"),
		Children: ui.Nodes(
			ui.Select{
				Common: ui.Common{
					Key: "sel_model",
					OnChange: func(ev *tern.Change) {
						if s, ok := ev.Value.(string); ok && s != "" {
							a.mu.Lock()
							a.prefsModal.Focus = "model"
							a.mu.Unlock()
							go a.SetOptionByUser("model", s)
						}
					},
				},
				Value:   a.modelValue,
				Options: modelOptions,
				Size:    ui.SizeSM,
			},
		),
	})

	if tlOpt, ok := acp.FindConfig(a.configOpts, "thought_level"); ok && len(tlOpt.Options) > 0 {
		var effortTabs []ui.Tab
		for _, ch := range tlOpt.Options {
			effortTabs = append(effortTabs, ui.Tab{
				ID:    ch.Value,
				Label: ui.T(firstNonEmptyStr(ch.Name, thoughtDisplayName(ch.Value))),
			})
		}
		execRows = append(execRows, ui.FormField{
			Common:  ui.Common{Key: "f_effort", Tone: rowTone("thought_level")},
			Variant: ui.FieldRow,
			Label:   ui.T("Thinking Level"),
			Hint:    ui.T("Reasoning budget for the active model"),
			Children: ui.Nodes(
				ui.Tabs{
					Common: ui.Common{
						Key: "tabs_effort",
						OnSelect: func(ev *tern.Select) {
							if ev.Item != "" {
								a.mu.Lock()
								a.prefsModal.Focus = "thought_level"
								a.mu.Unlock()
								go a.SetOptionByUser("thought_level", ev.Item)
							}
						},
					},
					Variant: ui.TabsSegmented,
					Active:  a.effortValue,
					Items:   effortTabs,
				},
			),
		})
	}

	var modeTabs []ui.Tab
	if mdOpt, ok := acp.FindConfig(a.configOpts, "mode"); ok && len(mdOpt.Options) > 0 {
		for _, ch := range mdOpt.Options {
			modeTabs = append(modeTabs, ui.Tab{
				ID:    ch.Value,
				Label: ui.T(firstNonEmptyStr(ch.Name, prettyModeName(ch.Value))),
			})
		}
	} else {
		for _, m := range defaultModeCycle {
			modeTabs = append(modeTabs, ui.Tab{ID: m, Label: ui.T(prettyModeName(m))})
		}
	}
	execRows = append(execRows, ui.FormField{
		Common:  ui.Common{Key: "f_mode", Tone: rowTone("mode")},
		Variant: ui.FieldRow,
		Label:   ui.T("Agent Mode"),
		Hint:    ui.T(modeConsequenceHint(a.modeValue)),
		Children: ui.Nodes(
			ui.Tabs{
				Common: ui.Common{
					Key: "tabs_mode",
					OnSelect: func(ev *tern.Select) {
						if ev.Item != "" {
							a.mu.Lock()
							a.prefsModal.Focus = "mode"
							a.mu.Unlock()
							go a.SetOptionByUser("mode", ev.Item)
						}
					},
				},
				Variant: ui.TabsSegmented,
				Active:  a.modeValue,
				Items:   modeTabs,
			},
		),
	})

	displayRows := []tern.Element{
		ui.Switch{
			Common: ui.Common{
				Key:  "sw_fold",
				Tone: rowTone("auto_fold"),
				OnChange: func(ev *tern.Change) {
					b, ok := ev.Value.(bool)
					if !ok {
						b = ev.Checked || ev.On
					}
					a.mu.Lock()
					a.prefsModal.Focus = "auto_fold"
					a.autoFold = b
					a.bumpViewCacheLocked()
					a.mu.Unlock()
					a.requestRedraw()
				},
			},
			Variant: ui.SwitchDefault,
			Label:   "Collapse completed reasoning & exploration traces",
			Hint:    "Groups consecutive Read, Search, and Thinking steps into a compact summary",
			On:      a.autoFold,
		},
		ui.Switch{
			Common: ui.Common{
				Key:  "sw_expand",
				Tone: rowTone("expand_all"),
				OnChange: func(ev *tern.Change) {
					b, ok := ev.Value.(bool)
					if !ok {
						b = ev.Checked || ev.On
					}
					a.mu.Lock()
					a.prefsModal.Focus = "expand_all"
					a.expandAll = b
					a.bumpViewCacheLocked()
					a.mu.Unlock()
					a.requestRedraw()
				},
			},
			Variant: ui.SwitchDefault,
			Label:   "Expand all tool outputs by default",
			Hint:    "Toggle anytime with Ctrl+O",
			On:      a.expandAll,
		},
	}

	body := []tern.Element{
		ui.Col{
			Common: ui.Common{Key: "sec_exec"},
			Gap:    ui.GapSM,
			Children: append(
				[]tern.Element{ui.Text{Common: ui.Common{Key: "h_exec"}, Spans: []ui.Span{{T: "Reasoning & Execution", S: "muted strong"}}}},
				execRows...,
			),
		},
		ui.Rule{Common: ui.Common{Key: "sep"}},
		ui.Col{
			Common: ui.Common{Key: "sec_disp"},
			Gap:    ui.GapSM,
			Children: append(
				[]tern.Element{ui.Text{Common: ui.Common{Key: "h_disp"}, Spans: []ui.Span{{T: "Transcript Display", S: "muted strong"}}}},
				displayRows...,
			),
		},
	}

	foot := ui.Row{
		Common: ui.Common{Key: "foot", Role: "omp.actions"},
		Align:  ui.AlignCenter,
		Gap:    ui.GapSM,
		Children: ui.Nodes(
			ui.Button{
				Common: ui.Common{
					Key: "search_models",
					OnClick: func(*tern.Action) {
						a.mu.Lock()
						a.prefsModal.Open = false
						a.mu.Unlock()
						a.requestRedraw()
						go a.OpenConfigPicker("model", "Select Model", ui.IconSparkle, "Search models…")
					},
				},
				Text:    "Search Models",
				Icon:    ui.IconSearch,
				Keys:    []string{"m"},
				Variant: ui.ButtonDefault,
				Size:    ui.SizeSM,
			},
			ui.Spacer{Common: ui.Common{Key: "sp", Grow: 1}},
			ui.Button{
				Common: ui.Common{
					Key: "close",
					OnClick: func(*tern.Action) {
						a.mu.Lock()
						a.prefsModal.Open = false
						a.mu.Unlock()
						a.requestRedraw()
					},
				},
				Text:    "Done",
				Keys:    []string{"esc"},
				Variant: ui.ButtonPrimary,
				Size:    ui.SizeSM,
			},
		),
	}

	return ui.Overlay{
		Common:   ui.Common{Key: "prefs_modal", Role: "tagy.overlay.panel"},
		Anchor:   ui.AnchorCenter,
		Size:     ui.SizeLG,
		Modal:    true,
		Icon:     ui.IconSliders,
		Head:     ui.Spans(ui.Span{T: "Antigravity Settings", S: "strong"}),
		Foot:     foot,
		Children: body,
	}
}

func modeConsequenceHint(mode string) string {
	switch mode {
	case "accept-edits":
		return "Workspace file edits run automatically; shell commands ask first."
	case "plan":
		return "Explores and drafts an implementation plan before making changes."
	case "default":
		return "Asks before file edits and shell commands."
	default:
		return "Workspace edits and safe sandboxed commands run automatically."
	}
}
