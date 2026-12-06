package ui

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"runtime"
	"slices"
	"sort"
	"strings"
	"unicode/utf16"

	"github.com/XYZ1024-alt/tern-agy/internal/acp"
	"github.com/stencil-hq/tern-sdk/go/tern"
	"github.com/stencil-hq/tern-sdk/go/tern/ui"
)

type parsedQuestionOption struct {
	Value  string
	Label  string
	Detail string
}

type parsedQuestion struct {
	Key          string // JSON schema property key, e.g. "q0"
	OtherKey     string // companion write-in key, e.g. "q0_other" (if present in schema)
	Prompt       string
	Description  string
	Multi        bool
	Required     bool
	AllowOther   bool
	Options      []parsedQuestionOption
	Selected     []string
	OtherText    string
	Skipped      bool
	EditingOther bool
	CursorIdx    int
}

type elicitationSession struct {
	Req       acp.ElicitationRequest
	Questions []parsedQuestion
	Step      int
	TextKeys  []string // fallback non-choice string schema keys
	Draft     string   // fallback single-input draft
	ReplyCh   chan acp.ElicitationResponse
}

func newElicitationSession(req acp.ElicitationRequest) *elicitationSession {
	qs, textKeys := parseElicitationSchema(req.RequestedSchema)
	// Pre-select the first `(Recommended)` choice on single-select questions so Enter confirms swiftly.
	for i := range qs {
		if !qs[i].Multi && len(qs[i].Options) > 0 {
			for idx, opt := range qs[i].Options {
				if opt.Detail == "Recommended" {
					qs[i].Selected = []string{opt.Value}
					qs[i].CursorIdx = idx
					break
				}
			}
		}
	}
	return &elicitationSession{
		Req:       req,
		Questions: qs,
		TextKeys:  textKeys,
		ReplyCh:   make(chan acp.ElicitationResponse, 1),
	}
}

func (es *elicitationSession) HasQuestions() bool {
	return len(es.Questions) > 0
}

type rawJSONSchema struct {
	Type        string                   `json:"type"`
	Title       string                   `json:"title"`
	Description string                   `json:"description"`
	Required    []string                 `json:"required"`
	Properties  map[string]rawPropSchema `json:"properties"`
}

type rawPropSchema struct {
	Type        string          `json:"type"`
	Title       string          `json:"title"`
	Description string          `json:"description"`
	Enum        []string        `json:"enum"`
	EnumNames   []string        `json:"enumNames"`
	OneOf       []rawEnumChoice `json:"oneOf"`
	AnyOf       []rawEnumChoice `json:"anyOf"`
	Items       *rawItemsSchema `json:"items"`
}

type rawItemsSchema struct {
	Type      string          `json:"type"`
	Enum      []string        `json:"enum"`
	EnumNames []string        `json:"enumNames"`
	OneOf     []rawEnumChoice `json:"oneOf"`
	AnyOf     []rawEnumChoice `json:"anyOf"`
}

type rawEnumChoice struct {
	Const       string `json:"const"`
	Title       string `json:"title"`
	Description string `json:"description"`
}

func parseElicitationSchema(raw json.RawMessage) (questions []parsedQuestion, plainTextKeys []string) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var schema rawJSONSchema
	if json.Unmarshal(raw, &schema) != nil || len(schema.Properties) == 0 {
		return nil, nil
	}

	reqSet := make(map[string]bool, len(schema.Required))
	for _, r := range schema.Required {
		reqSet[r] = true
	}

	keys := make([]string, 0, len(schema.Properties))
	for k := range schema.Properties {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		return naturalSchemaKeyLess(keys[i], keys[j])
	})

	consumedOther := make(map[string]bool)
	for _, k := range keys {
		if strings.HasSuffix(k, "_other") || strings.HasSuffix(k, "_write_in") {
			base := strings.TrimSuffix(strings.TrimSuffix(k, "_other"), "_write_in")
			if _, hasBase := schema.Properties[base]; hasBase {
				consumedOther[k] = true
			}
		}
	}

	for _, k := range keys {
		if consumedOther[k] {
			continue
		}
		prop := schema.Properties[k]
		opts, isMulti := extractSchemaChoices(prop)
		if len(opts) == 0 {
			plainTextKeys = append(plainTextKeys, k)
			continue
		}

		otherKey := ""
		allowOther := false
		for _, suffix := range []string{"_other", "_write_in"} {
			if _, ok := schema.Properties[k+suffix]; ok {
				otherKey = k + suffix
				allowOther = true
				break
			}
		}

		prompt := strings.TrimSpace(firstNonEmptyStr(prop.Title, prop.Description, k))
		desc := ""
		if prop.Title != "" && prop.Description != "" && prop.Description != prop.Title {
			desc = strings.TrimSpace(prop.Description)
		}

		questions = append(questions, parsedQuestion{
			Key:         k,
			OtherKey:    otherKey,
			Prompt:      prompt,
			Description: desc,
			Multi:       isMulti,
			Required:    reqSet[k],
			AllowOther:  allowOther,
			Options:     opts,
		})
	}
	return questions, plainTextKeys
}

func extractSchemaChoices(prop rawPropSchema) (choices []parsedQuestionOption, multi bool) {
	if prop.Type == "array" && prop.Items != nil {
		return buildChoicesFromLists(prop.Items.OneOf, prop.Items.AnyOf, prop.Items.Enum, prop.Items.EnumNames), true
	}
	return buildChoicesFromLists(prop.OneOf, prop.AnyOf, prop.Enum, prop.EnumNames), false
}

func buildChoicesFromLists(oneOf, anyOf []rawEnumChoice, enums, enumNames []string) []parsedQuestionOption {
	titled := oneOf
	if len(titled) == 0 {
		titled = anyOf
	}
	var out []parsedQuestionOption
	if len(titled) > 0 {
		for _, item := range titled {
			if item.Const == "" && item.Title == "" {
				continue
			}
			val := firstNonEmptyStr(item.Const, item.Title)
			lbl, rec := splitRecommendedPrefix(firstNonEmptyStr(item.Title, item.Const))
			detail := strings.TrimSpace(item.Description)
			if rec && detail == "" {
				detail = "Recommended"
			}
			out = append(out, parsedQuestionOption{
				Value:  val,
				Label:  lbl,
				Detail: detail,
			})
		}
		return out
	}

	for i, val := range enums {
		rawLabel := val
		if i < len(enumNames) && enumNames[i] != "" {
			rawLabel = enumNames[i]
		}
		lbl, rec := splitRecommendedPrefix(rawLabel)
		detail := ""
		if rec {
			detail = "Recommended"
		}
		out = append(out, parsedQuestionOption{
			Value:  val,
			Label:  lbl,
			Detail: detail,
		})
	}
	return out
}

func splitRecommendedPrefix(s string) (clean string, recommended bool) {
	trimmed := strings.TrimSpace(s)
	for _, pfx := range []string{"(Recommended)", "(recommended)", "（推荐）"} {
		if strings.HasPrefix(trimmed, pfx) {
			rest := strings.TrimSpace(trimmed[len(pfx):])
			if rest != "" {
				return rest, true
			}
		}
	}
	return trimmed, false
}

func naturalSchemaKeyLess(a, b string) bool {
	var ai, bi int
	_, errA := fmt.Sscanf(a, "q%d", &ai)
	_, errB := fmt.Sscanf(b, "q%d", &bi)
	if errA == nil && errB == nil && ai != bi {
		return ai < bi
	}
	return a < b
}

func (es *elicitationSession) BuildAcceptContent() map[string]any {
	if !es.HasQuestions() {
		ans := strings.TrimSpace(es.Draft)
		if len(es.TextKeys) > 0 {
			out := make(map[string]any, len(es.TextKeys))
			for _, k := range es.TextKeys {
				out[k] = ans
			}
			return out
		}
		return map[string]any{"value": ans}
	}

	content := make(map[string]any, len(es.Questions)*2)
	for _, q := range es.Questions {
		if q.Skipped {
			continue
		}
		other := strings.TrimSpace(q.OtherText)
		if q.OtherKey != "" && other != "" {
			content[q.OtherKey] = other
		}
		if q.Multi {
			vals := slices.Clone(q.Selected)
			if len(vals) == 0 && other != "" && q.OtherKey == "" {
				vals = []string{other}
			}
			if vals == nil {
				vals = []string{}
			}
			content[q.Key] = vals
		} else {
			chosen := ""
			if len(q.Selected) > 0 {
				chosen = q.Selected[0]
			} else if other != "" && q.OtherKey == "" {
				chosen = other
			}
			if chosen != "" {
				content[q.Key] = chosen
			}
		}
	}
	return content
}

func (es *elicitationSession) ApplyPointerAnswer(qKey string, rawVal any) {
	for i := range es.Questions {
		q := &es.Questions[i]
		if q.Key != qKey {
			continue
		}
		q.Skipped = false
		switch v := rawVal.(type) {
		case string:
			// Check if v matches one of the known option values; otherwise treat as write-in.
			matched := false
			for idx, opt := range q.Options {
				if opt.Value == v {
					matched = true
					q.CursorIdx = idx
					break
				}
			}
			if matched {
				q.Selected = []string{v}
				q.EditingOther = false
			} else {
				q.OtherText = v
				q.EditingOther = true
			}
		case []any:
			var sel []string
			for _, elem := range v {
				if s, ok := elem.(string); ok && s != "" {
					sel = append(sel, s)
				}
			}
			q.Selected = sel
		case []string:
			q.Selected = slices.Clone(v)
		}
		return
	}
}

func (es *elicitationSession) HandleKey(k tern.Key) (done bool, accept bool) {
	if !es.HasQuestions() {
		switch {
		case k.Is("enter"):
			return true, true
		case k.Is("escape"):
			return true, false
		case k.Is("o") && k.Ctrl && es.Req.URL != "":
			openExternalBrowserURL(es.Req.URL)
			return false, false
		case k.Is("backspace"):
			if r := []rune(es.Draft); len(r) > 0 {
				es.Draft = string(r[:len(r)-1])
			}
		case k.Name == "paste" || (k.Text != "" && !k.Ctrl && !k.Meta):
			es.Draft += strings.ReplaceAll(k.Text, "\n", " ")
		}
		return false, false
	}

	es.Step = max(0, min(es.Step, len(es.Questions)-1))
	q := &es.Questions[es.Step]
	totalSlots := len(q.Options)
	if q.AllowOther {
		totalSlots++
	}

	if q.EditingOther {
		switch {
		case k.Is("escape"):
			q.EditingOther = false
			return false, false
		case k.Is("up"):
			q.EditingOther = false
			if len(q.Options) > 0 {
				q.CursorIdx = len(q.Options) - 1
			}
			return false, false
		case k.Is("enter"):
			q.EditingOther = false
			if es.Step+1 < len(es.Questions) {
				es.Step++
				return false, false
			}
			return true, true
		case k.Is("backspace"):
			if r := []rune(q.OtherText); len(r) > 0 {
				q.OtherText = string(r[:len(r)-1])
			}
			return false, false
		case k.Name == "paste" || (k.Text != "" && !k.Ctrl && !k.Meta):
			q.OtherText += strings.ReplaceAll(k.Text, "\n", " ")
			q.Skipped = false
			if !q.Multi {
				q.Selected = nil
			}
			return false, false
		}
		return false, false
	}

	switch {
	case k.Is("escape"):
		return true, false

	case k.Is("left"), k.Is("shift+tab"):
		if es.Step > 0 {
			es.Step--
		}
		return false, false

	case k.Is("right"), k.Is("tab"):
		if es.Step+1 < len(es.Questions) {
			es.Step++
		}
		return false, false

	case k.Is("up"), k.Is("k"):
		if totalSlots > 0 {
			q.CursorIdx = (q.CursorIdx - 1 + totalSlots) % totalSlots
			if q.AllowOther && q.CursorIdx == len(q.Options) {
				q.EditingOther = true
			} else if !q.Multi && q.CursorIdx < len(q.Options) {
				q.Selected = []string{q.Options[q.CursorIdx].Value}
				q.Skipped = false
			}
		}
		return false, false

	case k.Is("down"), k.Is("j"):
		if totalSlots > 0 {
			q.CursorIdx = (q.CursorIdx + 1) % totalSlots
			if q.AllowOther && q.CursorIdx == len(q.Options) {
				q.EditingOther = true
			} else if !q.Multi && q.CursorIdx < len(q.Options) {
				q.Selected = []string{q.Options[q.CursorIdx].Value}
				q.Skipped = false
			}
		}
		return false, false

	case k.Text == " " && !k.Ctrl && !k.Alt && !k.Meta:
		if q.CursorIdx >= 0 && q.CursorIdx < len(q.Options) {
			es.toggleChoice(q, q.Options[q.CursorIdx].Value)
		}
		return false, false

	case k.Is("o") && q.AllowOther:
		q.CursorIdx = len(q.Options)
		q.EditingOther = true
		return false, false

	case k.Is("s") && !q.Required:
		q.Skipped = true
		q.Selected = nil
		q.OtherText = ""
		if es.Step+1 < len(es.Questions) {
			es.Step++
			return false, false
		}
		return true, true

	case len(k.Text) == 1 && k.Text[0] >= '1' && k.Text[0] <= '9' && !k.Ctrl && !k.Alt && !k.Meta:
		idx := int(k.Text[0] - '1')
		if idx < len(q.Options) {
			q.CursorIdx = idx
			val := q.Options[idx].Value
			if q.Multi {
				es.toggleChoice(q, val)
			} else {
				q.Selected = []string{val}
				q.Skipped = false
			}
		} else if q.AllowOther && idx == len(q.Options) {
			q.CursorIdx = len(q.Options)
			q.EditingOther = true
		}
		return false, false

	case k.Is("enter"):
		if !q.Multi && len(q.Selected) == 0 && strings.TrimSpace(q.OtherText) == "" && q.CursorIdx >= 0 && q.CursorIdx < len(q.Options) {
			q.Selected = []string{q.Options[q.CursorIdx].Value}
			q.Skipped = false
		}
		if q.Required && len(q.Selected) == 0 && strings.TrimSpace(q.OtherText) == "" {
			return false, false
		}
		if es.Step+1 < len(es.Questions) {
			es.Step++
			return false, false
		}
		return true, true
	}
	return false, false
}

func (es *elicitationSession) toggleChoice(q *parsedQuestion, val string) {
	q.Skipped = false
	if !q.Multi {
		q.Selected = []string{val}
		return
	}
	if idx := slices.Index(q.Selected, val); idx >= 0 {
		q.Selected = slices.Delete(q.Selected, idx, idx+1)
	} else {
		q.Selected = append(q.Selected, val)
	}
}

func (a *App) buildElicitationOverlayLocked(es *elicitationSession) tern.Element {
	if es.HasQuestions() {
		return a.buildQuestionsOverlayLocked(es)
	}

	title := firstNonEmptyStr(es.Req.Title, "Input Requested")
	msg := firstNonEmptyStr(es.Req.Message, es.Req.URL, "Please provide a response:")
	cur := len(utf16.Encode([]rune(es.Draft)))

	var body []tern.Element
	body = append(body, ui.Md{Common: ui.Common{Key: "msg"}, Text: msg})
	if es.Req.URL != "" {
		urlStr := es.Req.URL
		body = append(body, ompButton("open-url", "Open Authorization Link", "ctrl+o", "accent", func() {
			openExternalBrowserURL(urlStr)
		}))
	}
	if es.Req.Mode != "url" {
		body = append(body, ui.Input{
			Common: ui.Common{
				Key: "ans",
				OnEdit: func(ev *tern.Edit) {
					a.mu.Lock()
					var tmp Composer
					tmp.Set(es.Draft)
					if tmp.ApplyNativeEdit(ev.From, ev.To, ev.Text, ev.Cursor, ev.Len) {
						es.Draft = tmp.String()
					}
					a.mu.Unlock()
					a.requestRedraw()
				},
			},
			Field: ui.Field{Text: es.Draft, Cursor: &cur, Placeholder: ui.T("Type answer and press Enter…")},
		})
	}

	foot := ui.Row{
		Common: ui.Common{Key: "foot", Role: "omp.actions"},
		Align:  ui.AlignCenter,
		Gap:    ui.GapSM,
		Children: ui.Nodes(
			ompButton("ok", "Submit", "enter", "accent", func() {
				a.mu.Lock()
				a.resolveElicitationLocked(true)
				a.mu.Unlock()
				a.requestRedraw()
			}),
			ompButton("cancel", "Decline", "esc", "", func() {
				a.mu.Lock()
				a.resolveElicitationLocked(false)
				a.mu.Unlock()
				a.requestRedraw()
			}),
		),
	}
	return ui.Overlay{
		Common:   ui.Common{Key: "elic", Role: "tagy.questions.modal", Tone: ui.ToneInfo},
		Anchor:   ui.AnchorCenter,
		Size:     ui.SizeMD,
		Modal:    true,
		Icon:     "help-circle",
		Head:     ui.Spans(ui.Span{T: title, S: "strong"}),
		Foot:     foot,
		Children: body,
	}
}

func (a *App) buildQuestionsOverlayLocked(es *elicitationSession) tern.Element {
	title := firstNonEmptyStr(es.Req.Title, "Clarifying Questions")
	stepLabel := fmt.Sprintf("Question %d of %d", min(es.Step+1, len(es.Questions)), len(es.Questions))

	var items []ui.Question
	answers := make(map[string]any, len(es.Questions))
	var otherChildren []tern.Element

	for _, q := range es.Questions {
		var choices []ui.Choice
		for _, opt := range q.Options {
			choices = append(choices, ui.Choice{
				Value:  opt.Value,
				Label:  opt.Label,
				Detail: opt.Detail,
			})
		}
		uq := ui.Question{
			ID:          q.Key,
			Prompt:      q.Prompt,
			Description: q.Description,
			Choices:     choices,
			Multi:       q.Multi,
			Required:    q.Required,
		}
		if q.AllowOther {
			uq.Other = &ui.Other{Placeholder: "Other (press o or click to type custom answer)…"}
			cur16 := len(utf16.Encode([]rune(q.OtherText)))
			qKey := q.Key
			otherChildren = append(otherChildren, ui.Input{
				Common: ui.Common{
					Key: q.Key + ".other",
					OnEdit: func(ev *tern.Edit) {
						a.mu.Lock()
						for idx := range es.Questions {
							if es.Questions[idx].Key == qKey {
								var tmp Composer
								tmp.Set(es.Questions[idx].OtherText)
								if tmp.ApplyNativeEdit(ev.From, ev.To, ev.Text, ev.Cursor, ev.Len) {
									es.Questions[idx].OtherText = tmp.String()
									es.Questions[idx].Skipped = false
								}
								break
							}
						}
						a.mu.Unlock()
						a.requestRedraw()
					},
				},
				Field: ui.Field{
					Text:        q.OtherText,
					Cursor:      &cur16,
					Placeholder: ui.T("Specify custom answer…"),
				},
			})
		}
		items = append(items, uq)

		switch {
		case q.Multi && len(q.Selected) > 0:
			answers[q.Key] = slices.Clone(q.Selected)
		case !q.Multi && len(q.Selected) > 0:
			answers[q.Key] = q.Selected[0]
		case strings.TrimSpace(q.OtherText) != "":
			answers[q.Key] = q.OtherText
		}
	}

	qNode := ui.Questions{
		Common: ui.Common{
			Key: "qform",
			OnChange: func(ev *tern.Change) {
				a.mu.Lock()
				if len(a.elicQueue) > 0 && a.elicQueue[0] == es {
					es.ApplyPointerAnswer(ev.Item, ev.Value)
				}
				a.mu.Unlock()
				a.requestRedraw()
			},
			OnSelect: func(ev *tern.Select) {
				a.mu.Lock()
				if len(a.elicQueue) > 0 && a.elicQueue[0] == es {
					for idx, q := range es.Questions {
						if q.Key == ev.Item {
							es.Step = idx
							break
						}
					}
				}
				a.mu.Unlock()
				a.requestRedraw()
			},
			OnAction: map[string]func(*tern.Action){
				"back": func(*tern.Action) {
					a.mu.Lock()
					if len(a.elicQueue) > 0 && a.elicQueue[0] == es && es.Step > 0 {
						es.Step--
					}
					a.mu.Unlock()
					a.requestRedraw()
				},
				"next": func(*tern.Action) {
					a.mu.Lock()
					if len(a.elicQueue) > 0 && a.elicQueue[0] == es {
						if es.Step+1 < len(es.Questions) {
							es.Step++
						} else {
							a.resolveElicitationLocked(true)
						}
					}
					a.mu.Unlock()
					a.requestRedraw()
				},
				"skip": func(*tern.Action) {
					a.mu.Lock()
					if len(a.elicQueue) > 0 && a.elicQueue[0] == es {
						if es.Step >= 0 && es.Step < len(es.Questions) {
							es.Questions[es.Step].Skipped = true
							es.Questions[es.Step].Selected = nil
						}
						if es.Step+1 < len(es.Questions) {
							es.Step++
						} else {
							a.resolveElicitationLocked(true)
						}
					}
					a.mu.Unlock()
					a.requestRedraw()
				},
				"submit": func(ev *tern.Action) {
					a.mu.Lock()
					if len(a.elicQueue) > 0 && a.elicQueue[0] == es {
						if m, ok := ev.Value.(map[string]any); ok {
							for k, v := range m {
								es.ApplyPointerAnswer(k, v)
							}
						}
						a.resolveElicitationLocked(true)
					}
					a.mu.Unlock()
					a.requestRedraw()
				},
			},
		},
		Variant:  ui.QuestionsSteps,
		Items:    items,
		Step:     es.Step,
		Answers:  answers,
		Submit:   "Submit Answers",
		Children: otherChildren,
	}

	var body []tern.Element
	if intro := strings.TrimSpace(es.Req.Message); intro != "" && len(es.Questions) > 1 {
		body = append(body, ui.Text{
			Common: ui.Common{Key: "intro"},
			Spans:  []ui.Span{{T: intro, S: "muted"}},
			Wrap:   ui.WrapWord,
		})
	}
	body = append(body, qNode)

	foot := ui.Row{
		Common: ui.Common{Key: "foot", Role: "omp.actions"},
		Align:  ui.AlignCenter,
		Gap:    ui.GapSM,
		Wrap:   true,
		Children: ui.Nodes(
			ui.Row{
				Common: ui.Common{Key: "hints", Role: "omp.overlay.hints"},
				Gap:    ui.GapXS,
				Align:  ui.AlignCenter,
				Children: ui.Nodes(
					ui.Kbd{Common: ui.Common{Key: "k1"}, Keys: []string{"1-9"}},
					ui.Text{Common: ui.Common{Key: "l1"}, Spans: []ui.Span{{T: "pick · ", S: "muted"}}},
					ui.Kbd{Common: ui.Common{Key: "k2"}, Keys: []string{"space"}},
					ui.Text{Common: ui.Common{Key: "l2"}, Spans: []ui.Span{{T: "toggle · ", S: "muted"}}},
					ui.Kbd{Common: ui.Common{Key: "k3"}, Keys: []string{"o"}},
					ui.Text{Common: ui.Common{Key: "l3"}, Spans: []ui.Span{{T: "other · ", S: "muted"}}},
					ui.Kbd{Common: ui.Common{Key: "k4"}, Keys: []string{"enter"}},
					ui.Text{Common: ui.Common{Key: "l4"}, Spans: []ui.Span{{T: "next/submit", S: "muted"}}},
				),
			},
			ui.Spacer{Common: ui.Common{Key: "sp", Grow: 1}},
			ompButton("cancel", "Cancel", "esc", "", func() {
				a.mu.Lock()
				a.resolveElicitationLocked(false)
				a.mu.Unlock()
				a.requestRedraw()
			}),
		),
	}

	return ui.Overlay{
		Common:   ui.Common{Key: "elic", Role: "tagy.questions.modal", Tone: ui.ToneAccent},
		Anchor:   ui.AnchorCenter,
		Size:     ui.SizeLG,
		Modal:    true,
		Icon:     "help-circle",
		Head:     ui.Spans(ui.Span{T: title, S: "strong"}),
		Meta:     ui.Spans(ui.Span{T: stepLabel, S: "dim mono"}),
		Foot:     foot,
		Children: body,
	}
}

func openExternalBrowserURL(rawURL string) {
	u := strings.TrimSpace(rawURL)
	if !strings.HasPrefix(u, "https://") && !strings.HasPrefix(u, "http://") {
		return
	}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", u)
	case "darwin":
		cmd = exec.Command("open", u)
	default:
		cmd = exec.Command("xdg-open", u)
	}
	_ = cmd.Start()
}
