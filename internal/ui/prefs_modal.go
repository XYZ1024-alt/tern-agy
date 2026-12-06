package ui

import (
	"strings"

	"github.com/XYZ1024-alt/tern-agy/internal/acp"
	"github.com/stencil-hq/tern-sdk/go/tern"
	"github.com/stencil-hq/tern-sdk/go/tern/ui"
)

type prefsModalState struct {
	Open bool
}

// OpenSettingsMenu opens the native `ui.Prefs` configuration sheet (`/config`).
func (a *App) OpenSettingsMenu() {
	a.mu.Lock()
	a.prefsModal.Open = true
	a.mu.Unlock()
	a.requestRedraw()
}

func (a *App) handlePrefsModalKeyLocked(k tern.Key) bool {
	if !a.prefsModal.Open {
		return false
	}
	switch {
	case k.Is("escape"), k.Is("q"), k.Is("enter"):
		a.prefsModal.Open = false
	case k.Is("m"):
		a.prefsModal.Open = false
		go a.OpenConfigPicker("model", "Select Model", "model", "Search models…")
	}
	return true
}

func (a *App) buildPrefsOverlayLocked() tern.Element {
	if !a.prefsModal.Open {
		return nil
	}

	var modelOptions []ui.PrefOption
	if mOpt, ok := acp.FindConfig(a.configOpts, "model"); ok {
		for _, ch := range mOpt.Options {
			modelOptions = append(modelOptions, ui.PrefOption{
				Value: ch.Value,
				Label: firstNonEmptyStr(ch.Name, ch.Value),
			})
		}
	}
	if len(modelOptions) == 0 {
		modelOptions = append(modelOptions, ui.PrefOption{
			Value: a.modelValue,
			Label: firstNonEmptyStr(a.modelLabel, "Auto"),
		})
	}

	sessionRows := []ui.PrefsRow{
		{
			ID:      "model",
			Label:   "Model",
			Hint:    "Synced with ~/.gemini/antigravity-cli/settings.json",
			Control: ui.PrefChoice{Value: a.modelValue, Options: modelOptions, Style: ui.ChoiceMenu},
		},
	}

	if tlOpt, ok := acp.FindConfig(a.configOpts, "thought_level"); ok && len(tlOpt.Options) > 0 {
		var effortOpts []ui.PrefOption
		for _, ch := range tlOpt.Options {
			effortOpts = append(effortOpts, ui.PrefOption{
				Value: ch.Value,
				Label: firstNonEmptyStr(ch.Name, thoughtDisplayName(ch.Value)),
			})
		}
		sessionRows = append(sessionRows, ui.PrefsRow{
			ID:      "thought_level",
			Label:   "Thinking Level",
			Control: ui.PrefChoice{Value: a.effortValue, Options: effortOpts, Style: ui.ChoiceSegmented},
		})
	}

	var modeOpts []ui.PrefOption
	if mdOpt, ok := acp.FindConfig(a.configOpts, "mode"); ok && len(mdOpt.Options) > 0 {
		for _, ch := range mdOpt.Options {
			modeOpts = append(modeOpts, ui.PrefOption{
				Value:  ch.Value,
				Label:  firstNonEmptyStr(ch.Name, prettyModeName(ch.Value)),
				Detail: ch.Description,
			})
		}
	} else {
		for _, m := range defaultModeCycle {
			modeOpts = append(modeOpts, ui.PrefOption{Value: m, Label: prettyModeName(m)})
		}
	}
	sessionRows = append(sessionRows, ui.PrefsRow{
		ID:      "mode",
		Label:   "Agent Mode",
		Hint:    modeConsequenceHint(a.modeValue),
		Control: ui.PrefChoice{Value: a.modeValue, Options: modeOpts, Style: ui.ChoiceSegmented},
	})

	displayRows := []ui.PrefsRow{
		{
			ID:      "auto_fold",
			Label:   "Collapse completed reasoning & exploration traces",
			Control: ui.PrefSwitch{On: a.autoFold},
		},
		{
			ID:      "expand_all",
			Label:   "Expand all tool outputs by default",
			Hint:    "Toggle anytime with Ctrl+O",
			Control: ui.PrefSwitch{On: a.expandAll},
		},
	}

	prefsNode := ui.Prefs{
		CommonWithoutTitle: ui.CommonWithoutTitle{
			Key: "prefs",
			OnChange: func(ev *tern.Change) {
				rowID := ev.Item
				if dot := strings.LastIndexByte(rowID, '.'); dot >= 0 {
					rowID = rowID[dot+1:]
				}
				switch rowID {
				case "model", "thought_level", "mode":
					if s, ok := ev.Value.(string); ok && s != "" {
						go a.SetOptionByUser(rowID, s)
					}
				case "auto_fold":
					if b, ok := ev.Value.(bool); ok {
						a.mu.Lock()
						a.autoFold = b
						a.mu.Unlock()
						a.requestRedraw()
					}
				case "expand_all":
					if b, ok := ev.Value.(bool); ok {
						a.mu.Lock()
						a.expandAll = b
						a.mu.Unlock()
						a.requestRedraw()
					}
				}
			},
		},
		Title: "Configuration",
		Sections: []ui.PrefsSection{
			{ID: "session", Title: "Reasoning & Execution", Rows: sessionRows},
			{ID: "display", Title: "Transcript Display", Rows: displayRows},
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
						go a.OpenConfigPicker("model", "Select Model", "model", "Search models…")
					},
				},
				Text:    "Search Models",
				Icon:    "search",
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
		Common:   ui.Common{Key: "prefs_modal", Role: "tagy.prefs.modal"},
		Anchor:   ui.AnchorCenter,
		Size:     ui.SizeLG,
		Modal:    true,
		Icon:     "sliders",
		Head:     ui.Spans(ui.Span{T: "Antigravity Settings", S: "strong"}),
		Foot:     foot,
		Children: ui.Nodes(prefsNode),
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
