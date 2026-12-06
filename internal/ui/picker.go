package ui

import (
	"fmt"
	"strings"
	"unicode"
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

// PickerMenu manages state and keyboard navigation for `/model`, `/effort`,
// `/mode`, and `/resume` pickers rendered in the `layer` region.
type PickerMenu struct {
	Title       string
	Subtitle    string
	Noun        string
	Icon        ui.IconName
	Placeholder string
	Loading     bool
	Error       string
	Items       []PickerChoice
	Filter      string
	Sel         int // index into VisibleIndices()
}

// VisibleIndices returns indices into m.Items matching the current Filter.
func (m *PickerMenu) VisibleIndices() []int {
	q := strings.ToLower(strings.TrimSpace(m.Filter))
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
// Returns (closed, chosenCallback).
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
	case k.Is("home"):
		m.Sel = 0
	case k.Is("end"):
		m.Sel = max(0, len(vis)-1)
	case k.Is("enter"):
		if m.Sel >= 0 && m.Sel < len(vis) {
			chosen := m.Items[vis[m.Sel]]
			return true, chosen.OnPick
		}
	case k.Is("backspace"):
		if r := []rune(m.Filter); len(r) > 0 {
			m.Filter = string(r[:len(r)-1])
			m.Sel = 0
		}
	case k.Is("ctrl+u"):
		m.Filter = ""
		m.Sel = 0
	case k.Name == "paste" || (k.Text != "" && !k.Ctrl && !k.Meta):
		clean := strings.ReplaceAll(strings.ReplaceAll(k.Text, "\r", " "), "\n", " ")
		m.Filter += clean
		m.Sel = 0
	}
	return false, nil
}

// BuildNode constructs the TSP `ui.Picker` element for the `layer` region.
func (m *PickerMenu) BuildNode(onSelect func(visIdx int), onActivate func(itemIdx int), onClose func(), onClear func()) tern.Element {
	vis := m.VisibleIndices()
	if len(vis) == 0 {
		m.Sel = 0
	} else {
		m.Sel = max(0, min(m.Sel, len(vis)-1))
	}

	var (
		catalog  []ui.PickerItem
		order    []ui.OrderEntry
		current  []string
		hits     = make(map[string][][2]int)
		hasPrev  bool
		qLower   = strings.ToLower(strings.TrimSpace(m.Filter))
		selected string
		preview  []tern.Element
	)

	for _, idx := range vis {
		ch := m.Items[idx]
		rowID := fmt.Sprintf("o%d", idx)
		item := ui.PickerItem{
			ID:    rowID,
			Label: ui.T(ch.Label),
		}
		if ch.Detail != "" {
			item.Detail = ui.Spans(ui.Span{T: ch.Detail, S: "muted"})
		}
		for _, b := range ch.Badges {
			item.Badges = append(item.Badges, ui.Chip{Text: b})
		}
		if qLower != "" {
			if from, to, ok := foldedUTF16Match(ch.Label, qLower); ok {
				hits[rowID] = [][2]int{{from, to}}
			}
		}
		if ch.Current {
			current = append(current, rowID)
		}
		if ch.Preview != "" {
			hasPrev = true
		}
		catalog = append(catalog, item)
		order = append(order, ui.OrderEntry{ID: rowID})
	}

	if len(vis) > 0 {
		chosenIdx := vis[m.Sel]
		selected = fmt.Sprintf("o%d", chosenIdx)
		if prev := m.Items[chosenIdx].Preview; prev != "" {
			preview = ui.Nodes(ui.Md{Common: ui.Common{Key: "preview"}, Text: prev})
		}
	}

	state := ui.StateReady
	var errRich ui.Rich
	if m.Loading {
		state = ui.StateLoading
	} else if m.Error != "" {
		state = ui.StateError
		errRich = ui.T(m.Error)
	}

	query := m.Filter
	cursor := len(utf16.Encode([]rune(query)))
	size := ui.SizeMD
	pane := ui.PaneNone
	if hasPrev {
		size = ui.SizeLG
		pane = ui.PaneSide
	}

	parseIdx := func(raw string) int {
		if dot := strings.LastIndexByte(raw, '.'); dot >= 0 {
			raw = raw[dot+1:]
		}
		var n int
		if _, err := fmt.Sscanf(raw, "o%d", &n); err != nil {
			return -1
		}
		return n
	}

	total := len(m.Items)
	return ui.Picker{
		PickerCommon: ui.PickerCommon{
			Key: "picker",
			OnSelect: func(ev *tern.Select) {
				target := parseIdx(ev.Item)
				for vi, idx := range m.VisibleIndices() {
					if idx == target {
						onSelect(vi)
						return
					}
				}
			},
			OnActivate: func(ev *tern.Activate) {
				if idx := parseIdx(ev.Item); idx >= 0 {
					onActivate(idx)
				}
			},
			OnAction: map[string]func(*tern.Action){
				"close": func(*tern.Action) { onClose() },
				"clear": func(*tern.Action) { onClear() },
				"choose": func(*tern.Action) {
					v := m.VisibleIndices()
					if m.Sel >= 0 && m.Sel < len(v) {
						onActivate(v[m.Sel])
					}
				},
			},
		},
		Size:        size,
		Preview:     pane,
		Title:       ui.T(m.Title),
		Subtitle:    ui.T(m.Subtitle),
		Icon:        m.Icon,
		Query:       &query,
		Cursor:      &cursor,
		Placeholder: m.Placeholder,
		Noun:        m.Noun,
		Focus:       ui.FocusList,
		State:       state,
		Message:     errRich,
		Empty:       ui.T("No matching options"),
		Total:       &total,
		Items:       catalog,
		Order:       order,
		Selected:    selected,
		Current:     current,
		Hits:        hits,
		Actions: []ui.PickerAction{
			{ID: "choose", Label: "Select", Keys: []string{"enter"}},
			{ID: "close", Label: "Close", Keys: []string{"escape"}},
		},
		Children: preview,
	}
}

func foldedUTF16Match(s, lowerNeedle string) (from16, to16 int, ok bool) {
	rs := []rune(s)
	want := []rune(lowerNeedle)
	if len(want) == 0 {
		return 0, 0, false
	}
	for i := 0; i+len(want) <= len(rs); i++ {
		matched := true
		for j, w := range want {
			if unicode.ToLower(rs[i+j]) != w {
				matched = false
				break
			}
		}
		if matched {
			from16 = len(utf16.Encode(rs[:i]))
			to16 = from16 + len(utf16.Encode(rs[i:i+len(want)]))
			return from16, to16, true
		}
	}
	return 0, 0, false
}
