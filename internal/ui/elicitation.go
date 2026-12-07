package ui

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/XYZ1024-alt/tern-agy/internal/acp"
	"github.com/XYZ1024-alt/tern-agy/internal/pathutil"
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
	OtherBuf     Composer
	Skipped      bool
	EditingOther bool
	CursorIdx    int
}

type elicitationSession struct {
	Req            acp.ElicitationRequest
	Questions      []parsedQuestion
	Step           int
	TextKeys       []string // fallback non-choice string schema keys
	DraftBuf       Composer // fallback single-input draft
	LastNativeEdit time.Time
	ReplyCh        chan acp.ElicitationResponse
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

// ActiveFocusTarget returns the exact Dock input node ID that should hold
// native text editing focus while this elicitation is active, or "" when
// keyboard navigation is on the choice list.
func (es *elicitationSession) ActiveFocusTarget() string {
	if !es.HasQuestions() {
		if es.Req.Mode != "url" {
			return "dock.wrap.elic.body.ans"
		}
		return ""
	}
	idx := max(0, min(es.Step, len(es.Questions)-1))
	q := &es.Questions[idx]
	if q.AllowOther && q.EditingOther {
		return "dock.wrap.elic.body.other_in"
	}
	return ""
}

// SummaryPairs formats answered questions as concise prompt -> answer pairs
// so the transcript `ask_question` card reflects the user's choices clearly.
func (es *elicitationSession) SummaryPairs() []ui.Pair {
	var pairs []ui.Pair
	for i := range es.Questions {
		q := &es.Questions[i]
		otherText := strings.TrimSpace(q.OtherBuf.String())
		var ans string
		switch {
		case q.Skipped:
			ans = "Skipped"
		case otherText != "" && len(q.Selected) == 0:
			ans = otherText
		case len(q.Selected) > 0:
			labels := make([]string, 0, len(q.Selected))
			for _, sel := range q.Selected {
				lbl := sel
				for _, opt := range q.Options {
					if opt.Value == sel && opt.Label != "" {
						lbl = opt.Label
						break
					}
				}
				labels = append(labels, lbl)
			}
			ans = strings.Join(labels, ", ")
			if otherText != "" {
				ans += " · " + otherText
			}
		default:
			continue
		}
		pairs = append(pairs, ui.Pair{
			K: ui.Spans(ui.Span{T: truncateSingleLine(q.Prompt, 56), S: "muted"}),
			V: ui.Spans(ui.Span{T: ans, S: "strong"}),
		})
	}
	return pairs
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
	Type        string   `json:"type"`
	Const       string   `json:"const"`
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Enum        []string `json:"enum"`
	EnumNames   []string `json:"enumNames"`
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
		opts, isMulti, unionAllowsOther := extractSchemaChoices(prop)
		if len(opts) == 0 {
			plainTextKeys = append(plainTextKeys, k)
			continue
		}

		otherKey := ""
		allowOther := unionAllowsOther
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

func extractSchemaChoices(prop rawPropSchema) (choices []parsedQuestionOption, multi bool, hasFreeformBranch bool) {
	if prop.Type == "array" && prop.Items != nil {
		opts, free := buildChoicesFromLists(prop.Items.OneOf, prop.Items.AnyOf, prop.Items.Enum, prop.Items.EnumNames)
		return opts, true, free
	}
	opts, free := buildChoicesFromLists(prop.OneOf, prop.AnyOf, prop.Enum, prop.EnumNames)
	return opts, false, free
}

func buildChoicesFromLists(oneOf, anyOf []rawEnumChoice, enums, enumNames []string) ([]parsedQuestionOption, bool) {
	titled := oneOf
	if len(titled) == 0 {
		titled = anyOf
	}
	var out []parsedQuestionOption
	hasFreeform := false
	if len(titled) > 0 {
		for _, item := range titled {
			if len(item.Enum) > 0 {
				nested, _ := buildChoicesFromLists(nil, nil, item.Enum, item.EnumNames)
				out = append(out, nested...)
				continue
			}
			if item.Const == "" {
				// A plain `{"type": "string"}` branch inside `anyOf`/`oneOf` signifies an open "Other" input.
				if item.Type == "string" {
					hasFreeform = true
					continue
				}
				if item.Title == "" {
					continue
				}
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
		if len(out) > 0 {
			return out, hasFreeform
		}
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
	return out, hasFreeform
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
		ans := strings.TrimSpace(es.DraftBuf.String())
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
	for i := range es.Questions {
		q := &es.Questions[i]
		if q.Skipped {
			continue
		}
		other := strings.TrimSpace(q.OtherBuf.String())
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

func applySingleLineKeyEdit(buf *Composer, k tern.Key, recentNativeEdit time.Time) (edited bool, inserted bool) {
	switch {
	case k.Is("ctrl+z"):
		return buf.Undo(), false
	case k.Is("ctrl+y"), k.Is("ctrl+shift+z"):
		return buf.Redo(), false
	case k.Is("backspace"):
		if time.Since(recentNativeEdit) < 50*time.Millisecond {
			return false, false
		}
		buf.DeleteRange(buf.PrevChar(), buf.cursor)
		return true, false
	case k.Is("alt+backspace"), k.Is("ctrl+backspace"), k.Is("ctrl+w"):
		buf.DeleteRange(buf.PrevWord(), buf.cursor)
		return true, false
	case k.Is("delete"):
		if time.Since(recentNativeEdit) < 50*time.Millisecond {
			return false, false
		}
		buf.DeleteRange(buf.cursor, buf.NextChar())
		return true, false
	case k.Is("ctrl+u"):
		buf.Reset()
		return true, false
	case k.Is("left"), k.Is("ctrl+b"):
		buf.cursor = buf.PrevChar()
		return true, false
	case k.Is("right"), k.Is("ctrl+f"):
		buf.cursor = buf.NextChar()
		return true, false
	case k.Is("alt+left"), k.Is("ctrl+left"), k.Is("alt+b"):
		buf.cursor = buf.PrevWord()
		return true, false
	case k.Is("alt+right"), k.Is("ctrl+right"), k.Is("alt+f"):
		buf.cursor = buf.NextWord()
		return true, false
	case k.Is("home"), k.Is("ctrl+a"):
		buf.cursor = 0
		return true, false
	case k.Is("end"), k.Is("ctrl+e"):
		buf.cursor = len(buf.text)
		return true, false
	case k.Name == "paste" || (k.Text != "" && !k.Ctrl && !k.Meta):
		if time.Since(recentNativeEdit) < 60*time.Millisecond {
			return false, false
		}
		clean := strings.ReplaceAll(strings.ReplaceAll(k.Text, "\r", " "), "\n", " ")
		if clean != "" {
			buf.Insert(clean)
			return true, true
		}
	}
	return false, false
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
		default:
			applySingleLineKeyEdit(&es.DraftBuf, k, es.LastNativeEdit)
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
			if len(q.Options) > 0 && q.CursorIdx >= len(q.Options) {
				q.CursorIdx = len(q.Options) - 1
			}
			return false, false
		case k.Is("up"):
			q.EditingOther = false
			if len(q.Options) > 0 {
				q.CursorIdx = len(q.Options) - 1
			}
			return false, false
		case k.Is("enter"):
			return es.confirmCurrentStep(q)
		default:
			if _, inserted := applySingleLineKeyEdit(&q.OtherBuf, k, es.LastNativeEdit); inserted {
				q.Skipped = false
				if !q.Multi {
					q.Selected = nil
				}
			}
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
		} else if k.Is("tab") && q.AllowOther {
			q.CursorIdx = len(q.Options)
			q.EditingOther = true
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
		return es.skipCurrentStep(q)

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

	case k.Name == "paste" && q.AllowOther && k.Text != "":
		q.CursorIdx = len(q.Options)
		q.EditingOther = true
		if time.Since(es.LastNativeEdit) >= 60*time.Millisecond {
			clean := strings.ReplaceAll(strings.ReplaceAll(k.Text, "\r", " "), "\n", " ")
			q.OtherBuf.Insert(clean)
		}
		q.Skipped = false
		if !q.Multi {
			q.Selected = nil
		}
		return false, false

	case k.Is("enter"):
		return es.confirmCurrentStep(q)
	}
	return false, false
}

func (es *elicitationSession) confirmCurrentStep(q *parsedQuestion) (done bool, accept bool) {
	otherText := strings.TrimSpace(q.OtherBuf.String())
	if !q.Multi && len(q.Selected) == 0 && otherText == "" && q.CursorIdx >= 0 && q.CursorIdx < len(q.Options) {
		q.Selected = []string{q.Options[q.CursorIdx].Value}
		q.Skipped = false
	}
	if q.Required && len(q.Selected) == 0 && otherText == "" {
		return false, false
	}
	q.EditingOther = false
	if es.Step+1 < len(es.Questions) {
		es.Step++
		return false, false
	}
	return true, true
}

func (es *elicitationSession) skipCurrentStep(q *parsedQuestion) (done bool, accept bool) {
	q.Skipped = true
	q.Selected = nil
	q.OtherBuf.Reset()
	q.EditingOther = false
	if es.Step+1 < len(es.Questions) {
		es.Step++
		return false, false
	}
	return true, true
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

// buildElicitationDockPanelLocked renders an inline interactive prompt card directly
// inside the bottom Dock slot (replacing the composer while active so typing never
// leaks into the underlying prompt buffer and the conversation remains unobstructed).
func (a *App) buildElicitationDockPanelLocked(es *elicitationSession) tern.Element {
	if es.HasQuestions() {
		return a.buildQuestionsDockPanelLocked(es)
	}

	title := firstNonEmptyStr(es.Req.Title, "Input Requested")
	msg := firstNonEmptyStr(es.Req.Message, es.Req.URL)
	cur := es.DraftBuf.CursorUTF16()
	draftText := es.DraftBuf.String()

	var body []tern.Element
	if msg != "" {
		body = append(body, ui.Md{Common: ui.Common{Key: "msg"}, Text: msg})
	}
	if es.Req.URL != "" {
		urlStr := es.Req.URL
		body = append(body, ui.Button{
			Common: ui.Common{
				Key:     "open-url",
				OnClick: func(*tern.Action) { openExternalBrowserURL(urlStr) },
			},
			Text:    "Open Authorization Link",
			Icon:    ui.IconOpen,
			Keys:    []string{"ctrl", "o"},
			Variant: ui.ButtonDefault,
			Size:    ui.SizeSM,
		})
	}
	if es.Req.Mode != "url" {
		body = append(body, ui.Input{
			Common: ui.Common{
				Key: "ans",
				OnFocus: func(ev *tern.Focus) {
					if a.surface != nil {
						_ = a.surface.Focus(ev.ID)
					}
				},
				OnEdit: func(ev *tern.Edit) {
					a.mu.Lock()
					if len(a.elicQueue) > 0 && a.elicQueue[0] == es {
						if es.DraftBuf.ApplyNativeEdit(ev.From, ev.To, ev.Text, ev.Cursor, ev.Len) {
							if ev.From != ev.To || ev.Text != "" {
								es.LastNativeEdit = time.Now()
							}
						}
					}
					a.mu.Unlock()
					a.requestRedraw()
				},
				OnUndo: func(*tern.Undo) {
					a.mu.Lock()
					if len(a.elicQueue) > 0 && a.elicQueue[0] == es {
						es.DraftBuf.Undo()
					}
					a.mu.Unlock()
					a.requestRedraw()
				},
				OnAction: map[string]func(*tern.Action){
					"clear": func(*tern.Action) {
						a.mu.Lock()
						if len(a.elicQueue) > 0 && a.elicQueue[0] == es {
							es.DraftBuf.Reset()
						}
						a.mu.Unlock()
						a.requestRedraw()
					},
				},
			},
			Field: ui.Field{
				Text:        draftText,
				Cursor:      &cur,
				Placeholder: ui.T("Type response…"),
				Variant:     ui.InputField,
			},
			Clear: draftText != "",
		})
	}

	cancelBtn := ui.Button{
		Common: ui.Common{
			Key: "decline",
			OnClick: func(*tern.Action) {
				a.mu.Lock()
				if len(a.elicQueue) > 0 && a.elicQueue[0] == es {
					a.resolveElicitationLocked(false)
				}
				a.mu.Unlock()
				a.requestRedraw()
			},
		},
		Text:    "Decline",
		Keys:    []string{"esc"},
		Variant: ui.ButtonQuiet,
		Size:    ui.SizeSM,
	}

	foot := ui.Row{
		Common: ui.Common{Key: "foot", Role: "omp.actions"},
		Align:  ui.AlignCenter,
		Gap:    ui.GapSM,
		Children: ui.Nodes(
			ui.Spacer{Common: ui.Common{Key: "sp", Grow: 1}},
			cancelBtn,
			ui.Button{
				Common: ui.Common{
					Key: "ok",
					OnClick: func(*tern.Action) {
						a.mu.Lock()
						if len(a.elicQueue) > 0 && a.elicQueue[0] == es {
							a.resolveElicitationLocked(true)
						}
						a.mu.Unlock()
						a.requestRedraw()
					},
				},
				Text:    "Submit",
				Keys:    []string{"enter"},
				Variant: ui.ButtonPrimary,
				Size:    ui.SizeSM,
			},
		),
	}

	return buildDockPanelCard("elic", ui.ToneInfo, ui.IconHelp, ui.Spans(ui.Span{T: title, S: "strong"}), ui.Rich{}, nil, foot, body...)
}

func (a *App) buildQuestionsDockPanelLocked(es *elicitationSession) tern.Element {
	title := firstNonEmptyStr(es.Req.Title, "Clarifying Question")
	if len(es.Questions) > 1 && es.Req.Title == "" {
		title = "Clarifying Questions"
	}

	stepIdx := max(0, min(es.Step, len(es.Questions)-1))
	q := &es.Questions[stepIdx]

	var metaRich ui.Rich
	if len(es.Questions) > 1 {
		metaRich = ui.Spans(ui.Span{
			T: fmt.Sprintf("%d / %d", stepIdx+1, len(es.Questions)),
			S: "dim mono",
		})
	} else if q.Multi {
		metaRich = ui.Spans(ui.Span{T: "multi-select", S: "dim mono"})
	}

	var body []tern.Element
	var headBlock []tern.Element
	if intro := strings.TrimSpace(es.Req.Message); intro != "" && len(es.Questions) > 1 && stepIdx == 0 {
		headBlock = append(headBlock, ui.Text{
			Common: ui.Common{Key: "intro"},
			Spans:  []ui.Span{{T: intro, S: "muted"}},
			Wrap:   ui.WrapWord,
		})
	}

	promptSpans := []ui.Span{{T: q.Prompt, S: "strong"}}
	if q.Multi && len(es.Questions) > 1 {
		promptSpans = append(promptSpans, ui.Span{T: "  · select all that apply", S: "muted"})
	}
	headBlock = append(headBlock, ui.Text{
		Common: ui.Common{Key: "prompt"},
		Spans:  promptSpans,
		Wrap:   ui.WrapWord,
	})
	if q.Description != "" {
		headBlock = append(headBlock, ui.Text{
			Common: ui.Common{Key: "desc"},
			Spans:  []ui.Span{{T: q.Description, S: "muted"}},
			Wrap:   ui.WrapWord,
		})
	}
	body = append(body, ui.Col{
		Common:   ui.Common{Key: "qhead"},
		Gap:      ui.GapXS,
		Children: headBlock,
	})

	otherText := strings.TrimSpace(q.OtherBuf.String())
	var optNodes []tern.Element
	for oi, opt := range q.Options {
		picked := slices.Contains(q.Selected, opt.Value)
		var icon ui.IconName
		if picked {
			icon = ui.IconCheck
		}
		var hintKeys []string
		if oi < 9 {
			hintKeys = []string{fmt.Sprintf("%d", oi+1)}
		}
		var valRich ui.Rich
		if opt.Detail == "Recommended" {
			valRich = ui.Spans(ui.Span{T: "Recommended", S: "accent strong"})
		} else if opt.Detail != "" {
			valRich = ui.Spans(ui.Span{T: opt.Detail, S: "muted"})
		}
		lblStyle := ""
		if picked {
			lblStyle = "strong"
		}
		optNodes = append(optNodes, ui.Item{
			Common: ui.Common{Key: fmt.Sprintf("opt%d", oi)},
			Icon:   icon,
			Label:  ui.Spans(ui.Span{T: opt.Label, S: lblStyle}),
			Value:  valRich,
			Hint:   hintKeys,
		})
	}

	parseOptIdx := func(itemID string) (int, bool) {
		if dot := strings.LastIndexByte(itemID, '.'); dot >= 0 {
			itemID = itemID[dot+1:]
		}
		var parsed int
		if _, err := fmt.Sscanf(itemID, "opt%d", &parsed); err != nil {
			return 0, false
		}
		return parsed, true
	}

	selectedRowID := ""
	if !q.EditingOther && q.CursorIdx >= 0 && q.CursorIdx < len(q.Options) {
		selectedRowID = fmt.Sprintf("dock.wrap.elic.body.opts.opt%d", q.CursorIdx)
	}

	body = append(body, ui.List{
		CommonWithoutMax: ui.CommonWithoutMax{
			Key: "opts",
			OnSelect: func(ev *tern.Select) {
				oi, ok := parseOptIdx(ev.Item)
				if !ok {
					return
				}
				a.mu.Lock()
				if len(a.elicQueue) > 0 && a.elicQueue[0] == es && stepIdx < len(es.Questions) {
					curQ := &es.Questions[stepIdx]
					if oi >= 0 && oi < len(curQ.Options) {
						curQ.CursorIdx = oi
						curQ.EditingOther = false
						es.toggleChoice(curQ, curQ.Options[oi].Value)
					}
				}
				a.mu.Unlock()
				a.requestRedraw()
			},
			OnActivate: func(ev *tern.Activate) {
				oi, ok := parseOptIdx(ev.Item)
				if !ok {
					return
				}
				a.mu.Lock()
				if len(a.elicQueue) > 0 && a.elicQueue[0] == es && stepIdx < len(es.Questions) {
					curQ := &es.Questions[stepIdx]
					if oi >= 0 && oi < len(curQ.Options) {
						curQ.CursorIdx = oi
						curQ.EditingOther = false
						if !curQ.Multi {
							curQ.Selected = []string{curQ.Options[oi].Value}
							curQ.Skipped = false
							if done, accept := es.confirmCurrentStep(curQ); done {
								a.resolveElicitationLocked(accept)
							}
						} else {
							es.toggleChoice(curQ, curQ.Options[oi].Value)
						}
					}
				}
				a.mu.Unlock()
				a.requestRedraw()
			},
		},
		Selected: selectedRowID,
		Max:      ui.MaxLines(8),
		Children: optNodes,
	})

	if q.AllowOther {
		cur16 := q.OtherBuf.CursorUTF16()
		rawOther := q.OtherBuf.String()
		qKey := q.Key
		var idleKeys []string
		if !q.EditingOther && rawOther == "" {
			idleKeys = []string{"o"}
		}
		otherIcon := ui.IconPen
		if otherText != "" && (q.Multi || len(q.Selected) == 0) {
			otherIcon = ui.IconCheck
		}
		body = append(body, ui.Input{
			Common: ui.Common{
				Key: "other_in",
				OnFocus: func(ev *tern.Focus) {
					a.mu.Lock()
					for idx := range es.Questions {
						if es.Questions[idx].Key == qKey {
							es.Questions[idx].CursorIdx = len(es.Questions[idx].Options)
							es.Questions[idx].EditingOther = true
							break
						}
					}
					a.mu.Unlock()
					if a.surface != nil {
						_ = a.surface.Focus(ev.ID)
					}
					a.requestRedraw()
				},
				OnEdit: func(ev *tern.Edit) {
					a.mu.Lock()
					if len(a.elicQueue) > 0 && a.elicQueue[0] == es {
						for idx := range es.Questions {
							if es.Questions[idx].Key == qKey {
								cq := &es.Questions[idx]
								cq.EditingOther = true
								cq.CursorIdx = len(cq.Options)
								if cq.OtherBuf.ApplyNativeEdit(ev.From, ev.To, ev.Text, ev.Cursor, ev.Len) {
									if ev.From != ev.To || ev.Text != "" {
										es.LastNativeEdit = time.Now()
									}
									cq.Skipped = false
									if strings.TrimSpace(cq.OtherBuf.String()) != "" && !cq.Multi {
										cq.Selected = nil
									}
								}
								break
							}
						}
					}
					a.mu.Unlock()
					a.requestRedraw()
				},
				OnUndo: func(*tern.Undo) {
					a.mu.Lock()
					if len(a.elicQueue) > 0 && a.elicQueue[0] == es {
						for idx := range es.Questions {
							if es.Questions[idx].Key == qKey {
								es.Questions[idx].OtherBuf.Undo()
								break
							}
						}
					}
					a.mu.Unlock()
					a.requestRedraw()
				},
				OnAction: map[string]func(*tern.Action){
					"clear": func(*tern.Action) {
						a.mu.Lock()
						if len(a.elicQueue) > 0 && a.elicQueue[0] == es {
							for idx := range es.Questions {
								if es.Questions[idx].Key == qKey {
									es.Questions[idx].OtherBuf.Reset()
									break
								}
							}
						}
						a.mu.Unlock()
						a.requestRedraw()
					},
				},
			},
			Icon:  otherIcon,
			Keys:  idleKeys,
			Clear: rawOther != "",
			Field: ui.Field{
				Text:        rawOther,
				Cursor:      &cur16,
				Placeholder: ui.T("Type custom answer…"),
				Variant:     ui.InputField,
			},
		})
	}

	cancelBtn := ui.Button{
		Common: ui.Common{
			Key: "cancel",
			OnClick: func(*tern.Action) {
				a.mu.Lock()
				if len(a.elicQueue) > 0 && a.elicQueue[0] == es {
					a.resolveElicitationLocked(false)
				}
				a.mu.Unlock()
				a.requestRedraw()
			},
		},
		Text:    "Cancel",
		Keys:    []string{"esc"},
		Variant: ui.ButtonQuiet,
		Size:    ui.SizeSM,
	}

	var hintKids []tern.Element
	if q.EditingOther {
		hintKids = ui.Nodes(
			ui.Kbd{Common: ui.Common{Key: "k_up"}, Keys: []string{"↑"}},
			ui.Text{Common: ui.Common{Key: "l_up"}, Spans: []ui.Span{{T: "choices", S: "muted"}}},
		)
	} else {
		hintKids = ui.Nodes(
			ui.Kbd{Common: ui.Common{Key: "k_nav"}, Keys: []string{"↑↓"}},
			ui.Text{Common: ui.Common{Key: "l_nav"}, Spans: []ui.Span{{T: "navigate", S: "muted"}}},
		)
		if q.Multi {
			hintKids = append(hintKids,
				ui.Kbd{Common: ui.Common{Key: "k_sp"}, Keys: []string{"space"}},
				ui.Text{Common: ui.Common{Key: "l_sp"}, Spans: []ui.Span{{T: "toggle", S: "muted"}}},
			)
		}
	}

	submitLabel := "Submit"
	if stepIdx+1 < len(es.Questions) {
		submitLabel = "Next"
	}

	var footKids []tern.Element
	footKids = append(footKids, ui.Row{
		Common:   ui.Common{Key: "hints", Role: "omp.overlay.hints"},
		Gap:      ui.GapXS,
		Align:    ui.AlignCenter,
		Children: hintKids,
	})
	footKids = append(footKids, ui.Spacer{Common: ui.Common{Key: "sp", Grow: 1}})
	if stepIdx > 0 {
		footKids = append(footKids, ui.Button{
			Common: ui.Common{
				Key: "back",
				OnClick: func(*tern.Action) {
					a.mu.Lock()
					if len(a.elicQueue) > 0 && a.elicQueue[0] == es && es.Step > 0 {
						es.Questions[es.Step].EditingOther = false
						es.Step--
					}
					a.mu.Unlock()
					a.requestRedraw()
				},
			},
			Text:    "Back",
			Variant: ui.ButtonDefault,
			Size:    ui.SizeSM,
		})
	}
	if !q.Required {
		footKids = append(footKids, ui.Button{
			Common: ui.Common{
				Key: "skip",
				OnClick: func(*tern.Action) {
					a.mu.Lock()
					if len(a.elicQueue) > 0 && a.elicQueue[0] == es && stepIdx < len(es.Questions) {
						if done, accept := es.skipCurrentStep(&es.Questions[stepIdx]); done {
							a.resolveElicitationLocked(accept)
						}
					}
					a.mu.Unlock()
					a.requestRedraw()
				},
			},
			Text:    "Skip",
			Keys:    []string{"s"},
			Variant: ui.ButtonQuiet,
			Size:    ui.SizeSM,
		})
	}
	footKids = append(footKids, ui.Button{
		Common: ui.Common{
			Key: "confirm",
			OnClick: func(*tern.Action) {
				a.mu.Lock()
				if len(a.elicQueue) > 0 && a.elicQueue[0] == es && stepIdx < len(es.Questions) {
					if done, accept := es.confirmCurrentStep(&es.Questions[stepIdx]); done {
						a.resolveElicitationLocked(accept)
					}
				}
				a.mu.Unlock()
				a.requestRedraw()
			},
		},
		Text:    submitLabel,
		Keys:    []string{"enter"},
		Variant: ui.ButtonPrimary,
		Size:    ui.SizeSM,
	})

	foot := ui.Row{
		Common:   ui.Common{Key: "foot", Role: "omp.actions"},
		Align:    ui.AlignCenter,
		Gap:      ui.GapSM,
		Wrap:     true,
		Children: footKids,
	}

	return buildDockPanelCard("elic", ui.ToneAccent, "sparkle", ui.Spans(ui.Span{T: title, S: "strong"}), metaRich, cancelBtn, foot, body...)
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
	pathutil.HideBackgroundWindow(cmd)
	_ = cmd.Start()
}
