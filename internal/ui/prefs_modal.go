package ui

import (
	"github.com/XYZ1024-alt/tern-agy/internal/acp"
	"github.com/stencil-hq/tern-sdk/go/tern"
	"github.com/stencil-hq/tern-sdk/go/tern/ui"
)

type prefsModalState struct {
	Open bool
}

// OpenSettingsMenu opens the inline configuration panel in the Dock (`/config`).
func (a *App) OpenSettingsMenu() {
	a.mu.Lock()
	a.closeTransientPanelsLocked()
	a.prefsModal.Open = true
	a.mu.Unlock()
	a.requestRedraw()
}

func (a *App) handlePrefsModalKeyLocked(k tern.Key) bool {
	if !a.prefsModal.Open {
		return false
	}
	switch {
	case k.Is("escape"), k.Is("q"):
		a.prefsModal.Open = false
	case k.Is("m"):
		a.prefsModal.Open = false
		go a.OpenConfigPicker("model", "Select Model", ui.IconSparkle, "Search models…")
	case k.Is("shift+tab"):
		go a.CycleMode()
	}
	return true
}

func (a *App) buildPrefsDockPanelLocked() tern.Element {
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

	var execRows []tern.Element
	execRows = append(execRows, ui.FormField{
		Common:  ui.Common{Key: "f_model"},
		Variant: ui.FieldRow,
		Label:   ui.T("Model"),
		Hint:    ui.T("Synced with ~/.gemini/antigravity-cli/settings.json"),
		Children: ui.Nodes(
			ui.Select{
				Common: ui.Common{
					Key: "sel_model",
					OnChange: func(ev *tern.Change) {
						if s, ok := ev.Value.(string); ok && s != "" {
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
			Common:  ui.Common{Key: "f_effort"},
			Variant: ui.FieldRow,
			Label:   ui.T("Thinking Level"),
			Children: ui.Nodes(
				ui.Tabs{
					Common: ui.Common{
						Key: "tabs_effort",
						OnSelect: func(ev *tern.Select) {
							if ev.Item != "" {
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
		Common:  ui.Common{Key: "f_mode"},
		Variant: ui.FieldRow,
		Label:   ui.T("Agent Mode"),
		Hint:    ui.T(modeConsequenceHint(a.modeValue)),
		Children: ui.Nodes(
			ui.Tabs{
				Common: ui.Common{
					Key: "tabs_mode",
					OnSelect: func(ev *tern.Select) {
						if ev.Item != "" {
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
				Key: "sw_fold",
				OnChange: func(ev *tern.Change) {
					if b, ok := ev.Value.(bool); ok {
						a.mu.Lock()
						a.autoFold = b
						a.mu.Unlock()
						a.requestRedraw()
					}
				},
			},
			Variant: ui.SwitchDefault,
			Label:   "Collapse completed reasoning & exploration traces",
			On:      a.autoFold,
		},
		ui.Switch{
			Common: ui.Common{
				Key: "sw_expand",
				OnChange: func(ev *tern.Change) {
					if b, ok := ev.Value.(bool); ok {
						a.mu.Lock()
						a.expandAll = b
						a.mu.Unlock()
						a.requestRedraw()
					}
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

	return buildDockPanelCard("prefs_panel", ui.ToneNeutral, ui.IconSliders, ui.Spans(ui.Span{T: "Antigravity Settings", S: "strong"}), ui.Rich{}, nil, foot, body...)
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
