package ui

import (
	"strings"
	"time"
	"unicode/utf16"

	"github.com/stencil-hq/tern-sdk/go/tern"
	"github.com/stencil-hq/tern-sdk/go/tern/ui"
)

// PickerChoice is one selectable row inside a keyboard-navigable `ui.Picker`.
type PickerChoice struct {
	ID      string
	Label   string
	Detail  string
	Badges  []string
	Current bool
	Preview string
	OnPick  func()
}

// PickerMenu manages state, search query editing, UTF-16 match highlights,
// and keyboard navigation for `/model`, `/effort`, `/mode`, and `/resume`
// pickers rendered directly at the `Layer` root via native `ui.Picker`.
type PickerMenu struct {
	Title          string
	Subtitle       string
	Noun           string
	Icon           ui.IconName
	Size           ui.Size
	Layout         ui.PickerLayout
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
		if !m.Loading && m.Sel >= 0 && m.Sel < len(vis) {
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

// buildPickerNodeLocked renders Tern's native `ui.Picker` directly at the `Layer`
// root (never wrapped inside `ui.Overlay`), returning focus to the main composer
// editor immediately when closed or confirmed.
func (a *App) buildPickerNodeLocked(m *PickerMenu) tern.Element {
	vis := m.VisibleIndices()
	if len(vis) == 0 {
		m.Sel = 0
	} else {
		m.Sel = max(0, min(m.Sel, len(vis)-1))
	}

	hasPreview := false
	for _, it := range m.Items {
		if it.Preview != "" {
			hasPreview = true
			break
		}
	}

	pickerSize := m.Size
	if pickerSize == "" {
		pickerSize = ui.SizeMD
		if hasPreview {
			pickerSize = ui.SizeLG
		}
	}
	showRowDetail := m.Layout == ui.LayoutCards || !hasPreview

	query := m.FilterBuf.String()
	trimmedQuery := strings.TrimSpace(query)
	cur16 := m.FilterBuf.CursorUTF16()

	state := ui.StateReady
	switch {
	case m.Loading:
		state = ui.StateLoading
	case m.Error != "":
		state = ui.StateError
	}

	catalogItems := make([]ui.PickerItem, 0, len(m.Items))
	var currentIDs []string
	for _, ch := range m.Items {
		var chips []ui.Chip
		for _, b := range ch.Badges {
			if strings.TrimSpace(b) != "" {
				chips = append(chips, ui.Chip{Text: b})
			}
		}
		var detailRich ui.Rich
		if showRowDetail && ch.Detail != "" {
			detailRich = ui.Spans(ui.Span{T: ch.Detail, S: "muted"})
		}
		hits := computeUTF16MatchRanges(ch.Label, trimmedQuery)
		catalogItems = append(catalogItems, ui.PickerItem{
			ID:     ch.ID,
			Label:  ui.T(ch.Label),
			Detail: detailRich,
			Badges: chips,
			Hits:   hits,
		})
		if ch.Current {
			currentIDs = append(currentIDs, ch.ID)
		}
	}

	order := make([]ui.OrderEntry, 0, len(vis))
	hitsMap := make(map[string][][2]int)
	for _, idx := range vis {
		ch := m.Items[idx]
		order = append(order, ui.OrderEntry{ID: ch.ID})
		if h := computeUTF16MatchRanges(ch.Label, trimmedQuery); len(h) > 0 {
			hitsMap[ch.ID] = h
		}
	}
	if len(hitsMap) == 0 {
		hitsMap = nil
	}

	selectedID := ""
	var previewNodes []tern.Element
	previewSide := ui.PaneNone
	if len(vis) > 0 {
		selItem := m.Items[vis[m.Sel]]
		selectedID = selItem.ID
		if !m.Loading && m.Error == "" && hasPreview && selItem.Preview != "" {
			previewSide = ui.PaneSide
			previewNodes = ui.Nodes(ui.Md{
				Common: ui.Common{
					Key:     "preview_md",
					Actions: &ui.Actions{Menu: []ui.MenuEntry{ui.MenuAct("copy")}},
				},
				Cwd:  a.cwd,
				Text: selItem.Preview,
			})
		}
	}

	closeAndFocusEditor := func(cb func()) {
		a.requestRedraw()
		a.focusComposer()
		if cb != nil {
			go cb()
		}
	}

	activateByID := func(itemID string) {
		var cb func()
		closed := false
		a.mu.Lock()
		if a.picker == m && !m.Loading {
			for _, it := range m.Items {
				if it.ID == itemID {
					cb = it.OnPick
					a.picker = nil
					a.forceFocus = true
					closed = true
					break
				}
			}
		}
		a.mu.Unlock()
		if closed {
			closeAndFocusEditor(cb)
		}
	}

	totalCount := len(m.Items)
	headIcon := normalizeKnownIcon(m.Icon, ui.IconSearch)
	return ui.Picker{
		PickerCommon: ui.PickerCommon{
			Key:  "picker",
			Role: "tagy.picker",
			OnFocus: func(ev *tern.Focus) {
				a.mu.Lock()
				sf := a.surface
				a.mu.Unlock()
				if sf != nil && !sf.Closed() {
					_ = sf.Focus(ev.ID)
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
			OnSelect: func(ev *tern.Select) {
				a.mu.Lock()
				if a.picker == m {
					for vi, idx := range m.VisibleIndices() {
						if m.Items[idx].ID == ev.Item {
							m.Sel = vi
							break
						}
					}
				}
				a.mu.Unlock()
				a.requestRedraw()
			},
			OnActivate: func(ev *tern.Activate) {
				a.mu.Lock()
				var targetID string
				if a.picker == m && !m.Loading {
					targetID = ev.Item
					if targetID == "" {
						v := m.VisibleIndices()
						if m.Sel >= 0 && m.Sel < len(v) {
							targetID = m.Items[v[m.Sel]].ID
						}
					}
				}
				a.mu.Unlock()
				if targetID != "" {
					activateByID(targetID)
				}
			},
			OnAction: map[string]func(*tern.Action){
				"select": func(*tern.Action) {
					a.mu.Lock()
					var targetID string
					if a.picker == m && !m.Loading {
						v := m.VisibleIndices()
						if m.Sel >= 0 && m.Sel < len(v) {
							targetID = m.Items[v[m.Sel]].ID
						}
					}
					a.mu.Unlock()
					if targetID != "" {
						activateByID(targetID)
					}
				},
				"close": func(*tern.Action) {
					closed := false
					a.mu.Lock()
					if a.picker == m {
						a.picker = nil
						a.forceFocus = true
						closed = true
					}
					a.mu.Unlock()
					if closed {
						closeAndFocusEditor(nil)
					}
				},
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
		Size:        pickerSize,
		Layout:      m.Layout,
		Preview:     previewSide,
		Title:       ui.T(m.Title),
		Subtitle:    ui.T(m.Subtitle),
		Icon:        headIcon,
		Query:       &query,
		Cursor:      &cur16,
		Placeholder: firstNonEmptyStr(m.Placeholder, "Search…"),
		Noun:        firstNonEmptyStr(m.Noun, "options"),
		Focus:       ui.FocusList,
		State:       state,
		Message:     ui.T(m.Error),
		Empty:       ui.T("No " + firstNonEmptyStr(m.Noun, "options") + " found"),
		Total:       &totalCount,
		Items:       catalogItems,
		Order:       order,
		Selected:    selectedID,
		Current:     currentIDs,
		Hits:        hitsMap,
		Actions: []ui.PickerAction{
			{ID: "select", Label: "Select", Keys: []string{"enter"}, Primary: true, Disabled: m.Loading || len(vis) == 0},
			{ID: "close", Label: "Close", Keys: []string{"esc"}, End: true},
		},
		Children: previewNodes,
	}
}

func computeUTF16MatchRanges(label, query string) [][2]int {
	if label == "" || query == "" {
		return nil
	}
	lowerLabel := strings.ToLower(label)
	lowerQuery := strings.ToLower(query)
	byteIdx := strings.Index(lowerLabel, lowerQuery)
	if byteIdx < 0 {
		return nil
	}
	prefixRunes := []rune(lowerLabel[:byteIdx])
	matchRunes := []rune(lowerQuery)
	from16 := len(utf16.Encode(prefixRunes))
	to16 := from16 + len(utf16.Encode(matchRunes))
	return [][2]int{{from16, to16}}
}

func normalizeKnownIcon(ic, fallback ui.IconName) ui.IconName {
	switch ic {
	case "":
		return fallback
	case "model":
		return ui.IconSparkle
	default:
		return ic
	}
}
