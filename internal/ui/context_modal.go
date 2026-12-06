package ui

import (
	"fmt"
	"slices"
	"strings"

	"github.com/stencil-hq/tern-sdk/go/tern"
	"github.com/stencil-hq/tern-sdk/go/tern/ui"
)

type contextModalState struct {
	Open bool
}

// OpenContextModal opens the interactive Context Window inspector (`/context`
// or clicking the context meter along the top of the composer).
func (a *App) OpenContextModal() {
	a.mu.Lock()
	a.contextModal.Open = true
	a.mu.Unlock()
	a.requestRedraw()
}

func (a *App) handleContextModalKeyLocked(k tern.Key) bool {
	if !a.contextModal.Open {
		return false
	}
	switch {
	case k.Is("escape"), k.Is("q"), k.Is("enter"):
		a.contextModal.Open = false
	case k.Is("c") && !a.running && len(a.turns) > 0:
		a.contextModal.Open = false
		go a.SubmitPrompt("/compact")
	case k.Is("u"):
		a.contextModal.Open = false
		a.usageModal.Open = true
		go a.RefreshAccountUsage(false)
	}
	return true
}

func (a *App) buildContextOverlayLocked() tern.Element {
	if !a.contextModal.Open {
		return nil
	}

	windowSize := a.contextWindow
	if windowSize <= 0 {
		windowSize = estimateModelContextLimit(a.modelValue)
	}
	used := a.usedTokens

	var (
		sumInput   int64
		sumCached  int64
		sumThought int64
		sumOutput  int64
		sumTotal   int64
		toolCalls  int
		files      []string
	)
	for _, t := range a.turns {
		if t.User != nil {
			for _, f := range t.User.Files {
				if !slices.Contains(files, f) {
					files = append(files, f)
				}
			}
		}
		for _, it := range t.Items {
			if it.Tool != nil {
				toolCalls++
			}
		}
		if t.Footer != nil {
			u := t.Footer.Usage
			sumInput += u.InputTokens
			sumCached += u.CachedReadTokens
			sumThought += u.ThoughtTokens
			sumOutput += u.OutputTokens
			sumTotal += u.TotalTokens
		}
	}

	frac := 0.0
	if windowSize > 0 && used > 0 {
		frac = min(1.0, float64(used)/float64(windowSize))
	}
	remaining := max(int64(0), windowSize-used)

	pctTone := ui.ToneAccent
	if frac >= 0.90 {
		pctTone = ui.ToneError
	} else if frac >= 0.75 {
		pctTone = ui.ToneWarning
	}

	headEnd := ui.Row{
		Common: ui.Common{Key: "head_end"},
		Align:  ui.AlignCenter,
		Gap:    ui.GapXS,
		Children: ui.Nodes(
			ui.Badge{Common: ui.Common{Key: "mdl"}, Text: firstNonEmptyStr(a.modelLabel, "Auto")},
			ui.Badge{Common: ui.Common{Key: "pct", Tone: pctTone}, Text: fmt.Sprintf("%.1f%% used", frac*100)},
		),
	}

	warn, bad := 0.75, 0.90
	meterNode := ui.Meter{
		Common:     ui.Common{Key: "bar"},
		Size:       ui.SizeMD,
		Value:      &frac,
		Thresholds: &ui.Thresholds{Warn: &warn, Bad: &bad},
		Marks: []ui.MeterMark{
			{At: 0.85, Icon: "scissors", Title: "Recommended /compact threshold (85%)"},
		},
		Label: ui.T(fmt.Sprintf("%s / %s tokens", formatWithCommas(used), formatWithCommas(windowSize))),
		Total: ui.T(fmt.Sprintf("%.1f%%", frac*100)),
	}

	statsNode := ui.Stats{
		Common: ui.Common{Key: "stats"},
		Items: []ui.Stat{
			{Label: ui.T("Active Context"), Value: ui.T(compactCount(used)), Tone: pctTone},
			{Label: ui.T("Remaining"), Value: ui.T(compactCount(remaining)), Tone: ui.ToneSuccess},
			{Label: ui.T("Model Limit"), Value: ui.T(compactCount(windowSize))},
			{Label: ui.T("Turns · Tools"), Value: ui.T(fmt.Sprintf("%d · %d", len(a.turns), toolCalls))},
		},
	}

	var body []tern.Element
	body = append(body, meterNode, statsNode)

	if used == 0 && len(a.turns) == 0 {
		body = append(body, ui.Text{
			Common: ui.Common{Key: "idle_hint"},
			Spans:  []ui.Span{{T: "Token usage appears after the first turn.", S: "muted"}},
			Wrap:   ui.WrapWord,
		})
	} else {
		var rows []tern.Element
		rows = append(rows,
			contextDetailItem("in", "Input", formatWithCommas(sumInput)),
			contextDetailItem("cache", "Cached Reads", formatWithCommas(sumCached)),
			contextDetailItem("think", "Reasoning", formatWithCommas(sumThought)),
			contextDetailItem("out", "Output", formatWithCommas(sumOutput)),
		)
		if sumTotal > 0 {
			rows = append(rows, contextDetailItem("tot", "Total", formatWithCommas(sumTotal)))
		}
		body = append(body, ui.Card{
			Common:   ui.Common{Key: "throughput"},
			Inset:    true,
			Head:     ui.Spans(ui.Span{T: "Session Tokens", S: "strong"}),
			Children: ui.Nodes(ui.List{CommonWithoutMax: ui.CommonWithoutMax{Key: "list"}, Children: rows}),
		})
	}

	if len(files) > 0 {
		var fileSpans []ui.Span
		for i, f := range files {
			if i > 0 {
				fileSpans = append(fileSpans, ui.Span{T: "  "})
			}
			fileSpans = append(fileSpans, ui.Span{T: "@" + f, S: "path accent"})
		}
		body = append(body, ui.Card{
			Common:   ui.Common{Key: "files"},
			Head:     ui.Spans(ui.Span{T: fmt.Sprintf("Referenced Files (%d)", len(files)), S: "strong"}),
			Children: ui.Nodes(ui.Text{Common: ui.Common{Key: "flist"}, Spans: fileSpans, Wrap: ui.WrapWord}),
		})
	}

	if a.swarm.Active {
		scopeNote := "Showing coordinator context. Each @worker uses an isolated window."
		if len(a.parentStack) > 0 && a.viewingSubagentLabel != "" {
			scopeNote = fmt.Sprintf("Showing %s context.", a.viewingSubagentLabel)
		}
		body = append(body, ui.Text{
			Common: ui.Common{Key: "swarm_note"},
			Spans:  []ui.Span{{T: scopeNote, S: "muted"}},
			Wrap:   ui.WrapWord,
		})
	}

	var footBtns []tern.Element
	if !a.running && len(a.turns) > 0 {
		footBtns = append(footBtns, ui.Button{
			Common: ui.Common{
				Key: "compact",
				OnClick: func(*tern.Action) {
					a.mu.Lock()
					a.contextModal.Open = false
					a.mu.Unlock()
					a.requestRedraw()
					go a.SubmitPrompt("/compact")
				},
			},
			Text:    "Compact",
			Keys:    []string{"c"},
			Size:    ui.SizeSM,
			Variant: ui.ButtonPrimary,
		})
	}
	footBtns = append(footBtns, ui.Button{
		Common: ui.Common{
			Key: "quota",
			OnClick: func(*tern.Action) {
				a.mu.Lock()
				a.contextModal.Open = false
				a.usageModal.Open = true
				a.mu.Unlock()
				a.requestRedraw()
				go a.RefreshAccountUsage(false)
			},
		},
		Text:    "Account Quota",
		Keys:    []string{"u"},
		Size:    ui.SizeSM,
		Variant: ui.ButtonDefault,
	})
	footBtns = append(footBtns, ui.Spacer{Common: ui.Common{Key: "sp", Grow: 1}})
	footBtns = append(footBtns, ui.Button{
		Common: ui.Common{
			Key: "close",
			OnClick: func(*tern.Action) {
				a.mu.Lock()
				a.contextModal.Open = false
				a.mu.Unlock()
				a.requestRedraw()
			},
		},
		Text:    "Close",
		Keys:    []string{"esc"},
		Size:    ui.SizeSM,
		Variant: ui.ButtonQuiet,
	})

	return ui.Overlay{
		Common:   ui.Common{Key: "context_modal", Role: "tagy.usage.modal"},
		Anchor:   ui.AnchorCenter,
		Size:     ui.SizeMD,
		Modal:    true,
		Icon:     "layers",
		Head:     ui.Spans(ui.Span{T: "Context Window", S: "strong"}),
		End:      headEnd,
		Foot:     ui.Row{Common: ui.Common{Key: "foot", Role: "omp.actions"}, Align: ui.AlignCenter, Gap: ui.GapSM, Wrap: true, Children: footBtns},
		Children: body,
	}
}

func contextDetailItem(key, label, value string) tern.Element {
	return ui.Item{
		Common: ui.Common{Key: key},
		Label:  ui.T(label),
		Value:  ui.T(value),
	}
}

func estimateModelContextLimit(modelID string) int64 {
	m := strings.ToLower(strings.TrimSpace(modelID))
	if strings.HasPrefix(m, "claude-") {
		return 1_000_000
	}
	return 1_048_576
}

func formatWithCommas(n int64) string {
	if n < 0 {
		return "-" + formatWithCommas(-n)
	}
	raw := fmt.Sprintf("%d", n)
	if len(raw) <= 3 {
		return raw
	}
	var b strings.Builder
	rem := len(raw) % 3
	if rem > 0 {
		b.WriteString(raw[:rem])
		if len(raw) > rem {
			b.WriteByte(',')
		}
	}
	for i := rem; i < len(raw); i += 3 {
		if i > rem {
			b.WriteByte(',')
		}
		b.WriteString(raw[i : i+3])
	}
	return b.String()
}
