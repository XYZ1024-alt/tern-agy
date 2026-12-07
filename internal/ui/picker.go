package ui

import (
	"fmt"
	"strings"
	"time"

	"github.com/stencil-hq/tern-sdk/go/tern"
	"github.com/stencil-hq/tern-sdk/go/tern/ui"
)

// PickerChoice is one selectable row inside a keyboard-navigable Dock picker.
type PickerChoice struct {
	ID      string
	Label   string
	Detail  string
	Badges  []string
	Current bool
	Preview string
	OnPick  func()
}

// PickerMenu manages state, native IME search editing, and keyboard navigation
// for `/model`, `/effort`, `/mode`, `/skills`, `/agents`, and `/resume` pickers
// rendered inline inside the Dock slot.
type PickerMenu struct {
	Title          string
	Subtitle       string
	Noun           string
	Icon           ui.IconName
	Placeholder    string
	Loading        bool
	Error          string
	Items          []PickerChoice
	FilterBuf      Composer
	LastNativeEdit time.Time
	Sel            int // index into VisibleIndices()
}

// VisibleIndices returns indices into m.Items matching the current FilterBuf query.
func (m *PickerMenu) VisibleIndices() []int {
	q := strings.ToLower(strings.TrimSpace(m.FilterBuf.String()))
	var out []int
	for i, it := range m.Items {
		if q == "" || strings.Contains(strings.ToLower(it.Label+" "+it.Detail+" "+it.ID), q) {
			out = append(out, i)
		}
	}
	return out
}

// SelectCurrent positions the highlight on the first Current item.
func (m *PickerMenu) SelectCurrent() {
	for vi, idx := range m.VisibleIndices() {
		if m.Items[idx].Current {
			m.Sel = vi
			return
		}
	}
	m.Sel = 0
}

// HandleKey processes a keyboard event while the picker is open.
func (m *PickerMenu) HandleKey(k tern.Key) (closeMenu bool, onPick func()) {
	vis := m.VisibleIndices()
	switch {
	case k.Is("escape"), k.Is("ctrl+c"):
		return true, nil
	case k.Is("up"), k.Is("ctrl+p"):
		m.Sel = max(0, m.Sel-1)
	case k.Is("down"), k.Is("ctrl+n"):
		m.Sel = min(max(0, len(vis)-1), m.Sel+1)
	case k.Is("page_up"):
		m.Sel = max(0, m.Sel-8)
	case k.Is("page_down"):
		m.Sel = min(max(0, len(vis)-1), m.Sel+8)
	case k.Is("enter"):
		if m.Sel >= 0 && m.Sel < len(vis) {
			chosen := m.Items[vis[m.Sel]]
			return true, chosen.OnPick
		}
	default:
		prev := m.FilterBuf.String()
		if edited, _ := applySingleLineKeyEdit(&m.FilterBuf, k, m.LastNativeEdit); edited && m.FilterBuf.String() != prev {
			m.Sel = 0
		}
	}
	return false, nil
}

// buildPickerDockPanelLocked renders the searchable picker inline inside the Dock
// slot, replacing the composer with a native IME-ready search `ui.Input`, a well-spaced
// option list, and an optional clean side-by-side Markdown preview pane.
func (a *App) buildPickerDockPanelLocked(m *PickerMenu) tern.Element {
	vis := m.VisibleIndices()
	if len(vis) == 0 {
		m.Sel = 0
	} else {
		m.Sel = max(0, min(m.Sel, len(vis)-1))
	}

	hasPreview := false
	for _, idx := range vis {
		if m.Items[idx].Preview != "" {
			hasPreview = true
			break
		}
	}

	query := m.FilterBuf.String()
	cur16 := m.FilterBuf.CursorUTF16()

	searchInput := ui.Input{
		Common: ui.Common{
			Key: "search",
			OnFocus: func(ev *tern.Focus) {
				if a.surface != nil {
					_ = a.surface.Focus(ev.ID)
				}
			},
			OnEdit: func(ev *tern.Edit) {
				a.mu.Lock()
				if a.picker == m {
					prev := m.FilterBuf.String()
					if m.FilterBuf.ApplyNativeEdit(ev.From, ev.To, ev.Text, ev.Cursor, ev.Len) {
						if ev.From != ev.To || ev.Text != "" {
							m.LastNativeEdit = time.Now()
						}
						if m.FilterBuf.String() != prev {
							m.Sel = 0
						}
					}
				}
				a.mu.Unlock()
				a.requestRedraw()
			},
			OnUndo: func(*tern.Undo) {
				a.mu.Lock()
				if a.picker == m {
					m.FilterBuf.Undo()
					m.Sel = 0
				}
				a.mu.Unlock()
				a.requestRedraw()
			},
			OnAction: map[string]func(*tern.Action){
				"clear": func(*tern.Action) {
					a.mu.Lock()
					if a.picker == m {
						m.FilterBuf.Reset()
						m.Sel = 0
					}
					a.mu.Unlock()
					a.requestRedraw()
				},
			},
		},
		Icon:  ui.IconSearch,
		Clear: query != "",
		Field: ui.Field{
			Text:        query,
			Cursor:      &cur16,
			Placeholder: ui.T(firstNonEmptyStr(m.Placeholder, "Search…")),
			Variant:     ui.InputField,
		},
	}

	var body []tern.Element
	body = append(body, searchInput)

	parseIdx := func(raw string) (int, bool) {
		if dot := strings.LastIndexByte(raw, '.'); dot >= 0 {
			raw = raw[dot+1:]
		}
		var n int
		if _, err := fmt.Sscanf(raw, "o%d", &n); err != nil {
			return 0, false
		}
		return n, true
	}

	activateItem := func(itemIdx int) {
		var cb func()
		a.mu.Lock()
		if a.picker == m && itemIdx >= 0 && itemIdx < len(m.Items) {
			cb = m.Items[itemIdx].OnPick
			a.picker = nil
		}
		a.mu.Unlock()
		a.requestRedraw()
		if cb != nil {
			go cb()
		}
	}

	switch {
	case m.Loading:
		body = append(body, ui.Row{
			Common: ui.Common{Key: "loading"},
			Align:  ui.AlignCenter,
			Gap:    ui.GapSM,
			Children: ui.Nodes(
				ui.Spinner{Common: ui.Common{Key: "sp", Tone: ui.ToneAccent}, Style: ui.SpinnerDots},
				ui.Shimmer{Common: ui.Common{Key: "sh"}, Text: "Loading " + firstNonEmptyStr(m.Noun, "options") + "…"},
			),
		})

	case m.Error != "":
		body = append(body, ui.Empty{
			CommonWithoutTitle: ui.CommonWithoutTitle{Key: "err", Tone: ui.ToneError},
			Variant:            ui.EmptyInline,
			Frame:              true,
			Title:              ui.T("Unavailable"),
			Text:               ui.T(m.Error),
		})

	default:
		var rows []tern.Element
		for _, idx := range vis {
			ch := m.Items[idx]
			var icon ui.IconName
			if ch.Current {
				icon = ui.IconCheck
			}
			var valParts []ui.Span
			if ch.Current {
				valParts = append(valParts, ui.Span{T: "Current", S: "accent strong"})
			}
			for _, b := range ch.Badges {
				if len(valParts) > 0 {
					valParts = append(valParts, ui.Span{T: " · ", S: "dim"})
				}
				valParts = append(valParts, ui.Span{T: b, S: "dim mono"})
			}
			var valRich ui.Rich
			if len(valParts) > 0 {
				valRich = ui.Spans(valParts...)
			}
			// When a side-by-side preview pane is open, keep the left list column crisp
			// (label + right badge only) so descriptions never cram or truncate mid-word.
			var detRich ui.Rich
			if !hasPreview && ch.Detail != "" {
				detRich = ui.Spans(ui.Span{T: ch.Detail, S: "muted"})
			}
			lblStyle := ""
			if ch.Current {
				lblStyle = "strong"
			}
			rows = append(rows, ui.Item{
				Common: ui.Common{Key: fmt.Sprintf("o%d", idx)},
				Icon:   icon,
				Label:  ui.Spans(ui.Span{T: ch.Label, S: lblStyle}),
				Detail: detRich,
				Value:  valRich,
			})
		}

		selectedID := ""
		listPrefix := "dock.wrap.picker.body.list."
		if hasPreview {
			listPrefix = "dock.wrap.picker.body.split.list."
		}
		if len(vis) > 0 {
			selectedID = fmt.Sprintf("%so%d", listPrefix, vis[m.Sel])
		}

		listNode := ui.List{
			CommonWithoutMax: ui.CommonWithoutMax{
				Key:  "list",
				Role: "tagy.picker.list",
				Grow: 1,
				OnSelect: func(ev *tern.Select) {
					target, ok := parseIdx(ev.Item)
					if !ok {
						return
					}
					if !hasPreview {
						activateItem(target)
						return
					}
					a.mu.Lock()
					if a.picker == m {
						for vi, idx := range m.VisibleIndices() {
							if idx == target {
								m.Sel = vi
								break
							}
						}
					}
					a.mu.Unlock()
					a.requestRedraw()
				},
				OnActivate: func(ev *tern.Activate) {
					if target, ok := parseIdx(ev.Item); ok {
						activateItem(target)
					}
				},
			},
			Filter:   strings.TrimSpace(query),
			Selected: selectedID,
			Empty:    ui.T("No matching " + firstNonEmptyStr(m.Noun, "options")),
			Virtual:  len(rows) > 30,
			Children: rows,
		}

		if hasPreview && len(vis) > 0 {
			prevText := m.Items[vis[m.Sel]].Preview
			previewPane := ui.Scroll{
				Common: ui.Common{
					Key:   "prev",
					Role:  "tagy.picker.preview",
					Grow:  1,
					Basis: ui.BasisFrac(0.54),
					Max:   &ui.Bounds{H: ui.Lines(10)},
				},
				Children: ui.Nodes(ui.Md{Common: ui.Common{Key: "md"}, Text: prevText}),
			}
			listNode.Basis = ui.BasisFrac(0.46)
			body = append(body, ui.Row{
				Common:   ui.Common{Key: "split"},
				Align:    ui.AlignStretch,
				Gap:      ui.GapMD,
				Children: ui.Nodes(listNode, previewPane),
			})
		} else {
			body = append(body, listNode)
		}
	}

	var metaStr string
	if !m.Loading && m.Error == "" {
		if strings.TrimSpace(query) != "" {
			metaStr = fmt.Sprintf("%d of %d", len(vis), len(m.Items))
		} else if m.Subtitle != "" {
			metaStr = m.Subtitle
		}
	}
	var metaRich ui.Rich
	if metaStr != "" {
		metaRich = ui.Spans(ui.Span{T: metaStr, S: "muted"})
	}

	closeBtn := ui.Button{
		Common: ui.Common{
			Key: "close",
			OnClick: func(*tern.Action) {
				a.mu.Lock()
				if a.picker == m {
					a.picker = nil
				}
				a.mu.Unlock()
				a.requestRedraw()
			},
		},
		Text:    "Close",
		Keys:    []string{"esc"},
		Variant: ui.ButtonQuiet,
		Size:    ui.SizeSM,
	}

	foot := ui.Row{
		Common: ui.Common{Key: "foot", Role: "omp.actions"},
		Align:  ui.AlignCenter,
		Gap:    ui.GapSM,
		Children: ui.Nodes(
			ui.Row{
				Common: ui.Common{Key: "hints", Role: "omp.overlay.hints"},
				Gap:    ui.GapXS,
				Align:  ui.AlignCenter,
				Children: ui.Nodes(
					ui.Kbd{Common: ui.Common{Key: "k1"}, Keys: []string{"↑↓"}},
					ui.Text{Common: ui.Common{Key: "l1"}, Spans: []ui.Span{{T: "navigate", S: "muted"}}},
				),
			},
			ui.Spacer{Common: ui.Common{Key: "sp", Grow: 1}},
			ui.Button{
				Common: ui.Common{
					Key: "choose",
					OnClick: func(*tern.Action) {
						v := m.VisibleIndices()
						if m.Sel >= 0 && m.Sel < len(v) {
							activateItem(v[m.Sel])
						}
					},
				},
				Text:     "Select",
				Keys:     []string{"enter"},
				Disabled: disabledWhen(len(vis) == 0),
				Variant:  ui.ButtonPrimary,
				Size:     ui.SizeSM,
			},
		),
	}

	headIcon := normalizeKnownIcon(m.Icon, ui.IconSearch)
	return buildDockPanelCard("picker", ui.ToneNeutral, headIcon, ui.Spans(ui.Span{T: m.Title, S: "strong"}), metaRich, closeBtn, foot, body...)
}

func normalizeKnownIcon(ic, fallback ui.IconName) ui.IconName {
	switch ic {
	case "", "model":
		if ic == "model" {
			return ui.IconSparkle
		}
		return fallback
	default:
		return ic
	}
}

func disabledWhen(cond bool) ui.Disabled {
	if cond {
		return ui.Off
	}
	return ui.Disabled{}
}
