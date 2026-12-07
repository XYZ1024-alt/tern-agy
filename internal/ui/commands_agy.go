package ui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/XYZ1024-alt/tern-agy/internal/acp"
	"github.com/XYZ1024-alt/tern-agy/internal/pathutil"
	"github.com/stencil-hq/tern-sdk/go/tern"
	"github.com/stencil-hq/tern-sdk/go/tern/ui"
)

// UsageReport holds parsed account quota groups and buckets returned by `agy usage --json`.
type UsageReport struct {
	Status      string
	Description string
	Groups      []UsageGroup
	Fallback    string
}

// UsageGroup represents one shared quota family (e.g. "Gemini Models", "Claude and GPT models").
type UsageGroup struct {
	Name        string        `json:"name"`
	Description string        `json:"description"`
	Buckets     []UsageBucket `json:"buckets"`
}

// UsageBucket represents one rate-limit window (e.g. "weekly", "5h") within a UsageGroup.
type UsageBucket struct {
	ID                string  `json:"id"`
	Name              string  `json:"name"`
	Description       string  `json:"description"`
	Window            string  `json:"window"`
	RemainingFraction float64 `json:"remaining_fraction"`
	ResetTime         string  `json:"reset_time"`
}

type rawUsageEnvelope struct {
	Status   string `json:"status"`
	Response string `json:"response"`
	Error    string `json:"error"`
	Command  struct {
		Name string `json:"name"`
		Data struct {
			Description string       `json:"description"`
			Groups      []UsageGroup `json:"groups"`
		} `json:"data"`
	} `json:"command"`
	// Direct data fallback if future versions flatten the envelope.
	Description string       `json:"description"`
	Groups      []UsageGroup `json:"groups"`
}

// ParseUsageJSON decodes the JSON output of `agy usage --json`, extracting all
// quota groups, buckets, and graceful text fallbacks.
func ParseUsageJSON(raw []byte) (*UsageReport, error) {
	cleaned := bytes.TrimSpace(raw)
	if len(cleaned) == 0 {
		return nil, errors.New("empty quota response")
	}

	jsonSlice := cleaned
	if start, end := bytes.IndexByte(cleaned, '{'), bytes.LastIndexByte(cleaned, '}'); start >= 0 && end > start {
		jsonSlice = cleaned[start : end+1]
	}

	var env rawUsageEnvelope
	if err := json.Unmarshal(jsonSlice, &env); err != nil {
		text := strings.TrimSpace(stripANSICodes(string(cleaned)))
		if text == "" {
			return nil, err
		}
		return &UsageReport{Fallback: text}, nil
	}

	groups := env.Command.Data.Groups
	desc := strings.TrimSpace(env.Command.Data.Description)
	if len(groups) == 0 && len(env.Groups) > 0 {
		groups = env.Groups
	}
	if desc == "" {
		desc = strings.TrimSpace(env.Description)
	}

	fallback := strings.TrimSpace(stripANSICodes(firstNonEmptyStr(env.Error, env.Response)))
	return &UsageReport{
		Status:      strings.TrimSpace(env.Status),
		Description: desc,
		Groups:      groups,
		Fallback:    fallback,
	}, nil
}

// FormatQuotaResetWindow formats a bucket's `window` and `reset_time` into a concise
// status label and tooltip, suppressing Unix-epoch placeholder timestamps (`<= 1971`)
// emitted by `agy usage --json` for unused 5-hour quota buckets.
func FormatQuotaResetWindow(window, resetISO string, now time.Time) (shortLabel string, detailTip string) {
	win := strings.TrimSpace(window)
	iso := strings.TrimSpace(resetISO)
	if iso == "" {
		return win, ""
	}

	parsed, err := time.Parse(time.RFC3339Nano, iso)
	if err != nil {
		parsed, err = time.Parse(time.RFC3339, iso)
	}
	if err != nil || parsed.Year() <= 1971 {
		if win != "" {
			return win + " · unused", "Quota window has not been consumed yet"
		}
		return "unused", "Quota window has not been consumed yet"
	}

	localStamp := parsed.Local().Format("2006-01-02 15:04 MST")
	if !parsed.After(now) {
		return "refreshing soon", "Scheduled reset: " + localStamp
	}

	rem := parsed.Sub(now)
	totalMinutes := int(rem.Minutes())
	days := totalMinutes / (60 * 24)
	hours := (totalMinutes % (60 * 24)) / 60
	mins := totalMinutes % 60

	var countdown string
	switch {
	case days > 0:
		countdown = fmt.Sprintf("resets in %dd %dh", days, hours)
	case hours > 0:
		countdown = fmt.Sprintf("resets in %dh %dm", hours, mins)
	case mins > 0:
		countdown = fmt.Sprintf("resets in %dm", mins)
	default:
		countdown = "resets <1m"
	}
	return countdown, "Resets at " + localStamp
}

func quotaRemainingTone(remaining float64) ui.Tone {
	switch {
	case remaining < 0.10:
		return ui.ToneError
	case remaining < 0.25:
		return ui.ToneWarning
	default:
		return ui.ToneSuccess
	}
}

func cleanBucketTitle(name, window string) string {
	trimmed := strings.TrimSpace(name)
	for _, sfx := range []string{" Remaining", " remaining"} {
		if strings.HasSuffix(trimmed, sfx) {
			trimmed = strings.TrimSpace(trimmed[:len(trimmed)-len(sfx)])
			break
		}
	}
	if trimmed != "" {
		return trimmed
	}
	switch strings.ToLower(strings.TrimSpace(window)) {
	case "5h":
		return "Five Hour Limit"
	case "weekly":
		return "Weekly Limit"
	default:
		return firstNonEmptyStr(window, "Quota")
	}
}

// BuildUsageCard constructs a native `tern-sdk` `ui.Card` with explicit-tone
// `ui.Meter` bars for each quota group and bucket.
func BuildUsageCard(cardKey string, report *UsageReport, tierName string, now time.Time, onRefresh func()) tern.Element {
	return buildUsageCardWithState(cardKey, report, tierName, now, false, onRefresh)
}

func buildUsageCardWithState(cardKey string, report *UsageReport, tierName string, now time.Time, refreshing bool, onRefresh func()) tern.Element {
	var body []tern.Element

	if report != nil && len(report.Groups) > 0 {
		for gi, grp := range report.Groups {
			if gi > 0 {
				body = append(body, ui.Rule{Common: ui.Common{Key: fmt.Sprintf("rule_%d", gi)}})
			}
			var grpKids []tern.Element
			grpKids = append(grpKids, ui.Text{
				Common: ui.Common{Key: "title"},
				Spans:  []ui.Span{{T: firstNonEmptyStr(strings.TrimSpace(grp.Name), fmt.Sprintf("Group %d", gi+1)), S: "strong"}},
			})
			if desc := strings.TrimSpace(grp.Description); desc != "" {
				grpKids = append(grpKids, ui.Text{
					Common: ui.Common{Key: "models"},
					Spans:  []ui.Span{{T: desc, S: "dim"}},
					Wrap:   ui.WrapWord,
				})
			}

			for bi, b := range grp.Buckets {
				bKey := firstNonEmptyStr(sanitizeKey(b.ID), fmt.Sprintf("b%d", bi))
				rem := max(0.0, min(1.0, b.RemainingFraction))
				pctText := fmt.Sprintf("%.0f%% left", rem*100)
				resetShort, resetTip := FormatQuotaResetWindow(b.Window, b.ResetTime, now)
				tip := joinNonEmptyStr(" · ", strings.TrimSpace(b.Description), resetTip)

				grpKids = append(grpKids, ui.Col{
					Common: ui.Common{Key: "bucket_" + bKey},
					Gap:    ui.GapXS,
					Children: ui.Nodes(
						ui.Row{
							Common: ui.Common{Key: "head"},
							Align:  ui.AlignCenter,
							Gap:    ui.GapSM,
							Children: ui.Nodes(
								ui.Text{
									Common: ui.Common{Key: "name", Grow: 1},
									Spans:  []ui.Span{{T: cleanBucketTitle(b.Name, b.Window)}},
								},
								ui.Text{
									Common: ui.Common{Key: "reset", Title: resetTip},
									Spans:  []ui.Span{{T: resetShort, S: "muted mono"}},
									Wrap:   ui.WrapNone,
								},
							),
						},
						ui.Meter{
							Common: ui.Common{
								Key:   "meter",
								Tone:  quotaRemainingTone(rem),
								Title: tip,
							},
							Value: &rem,
							Size:  ui.SizeMD,
							Label: ui.Spans(ui.Span{T: pctText, S: "mono strong"}),
						},
					),
				})
			}

			body = append(body, ui.Col{
				Common:   ui.Common{Key: fmt.Sprintf("grp_%d", gi)},
				Gap:      ui.GapSM,
				Children: grpKids,
			})
		}
		if note := strings.TrimSpace(report.Description); note != "" {
			body = append(body,
				ui.Rule{Common: ui.Common{Key: "foot_rule"}},
				ui.Text{
					Common: ui.Common{Key: "foot_note"},
					Spans:  []ui.Span{{T: note, S: "dim"}},
					Wrap:   ui.WrapWord,
				},
			)
		}
	} else {
		msg := "No account quota information available (API-key sessions do not use account quota buckets)."
		if report != nil && report.Fallback != "" {
			msg = report.Fallback
		}
		if strings.Contains(msg, "\t") || strings.Count(msg, "\n") >= 2 {
			body = append(body, ui.Code{
				Common: ui.Common{Key: "fallback_code"},
				Lang:   "text",
				Text:   limitLines(msg, 60),
				Wrap:   true,
			})
		} else {
			body = append(body, ui.Text{
				Common: ui.Common{Key: "fallback_txt"},
				Spans:  []ui.Span{{T: msg, S: "muted"}},
				Wrap:   ui.WrapWord,
			})
		}
	}

	var metaRich ui.Rich
	if strings.TrimSpace(tierName) != "" {
		metaRich = ui.Spans(ui.Span{T: strings.TrimSpace(tierName), S: "muted"})
	}
	var endEl tern.Element
	if onRefresh != nil || refreshing {
		btnLabel := "Refresh"
		var disabled ui.Disabled
		var clickHandler func(*tern.Action)
		if refreshing {
			btnLabel = "Refreshing"
			disabled = ui.Off
		} else if onRefresh != nil {
			clickHandler = func(*tern.Action) {
				onRefresh()
			}
		}
		endEl = ui.Button{
			Common: ui.Common{
				Key:     "refresh",
				Title:   "Refresh account quota",
				OnClick: clickHandler,
			},
			Text:     btnLabel,
			Icon:     ui.IconRepeat,
			Variant:  ui.ButtonQuiet,
			Size:     ui.SizeSM,
			Busy:     refreshing,
			Disabled: disabled,
		}
	}

	return ui.Card{
		Common:   ui.Common{Key: cardKey, Role: "tagy.notice.usage"},
		Icon:     ui.IconGauge,
		Head:     ui.Spans(ui.Span{T: "Account Quota Usage", S: "strong"}),
		Meta:     metaRich,
		End:      endEl,
		Children: body,
	}
}

func buildLoadingNoticeCard(cardKey, role string, icon ui.IconName, title, meta, loadingMsg string) tern.Element {
	var metaRich ui.Rich
	if strings.TrimSpace(meta) != "" {
		metaRich = ui.Spans(ui.Span{T: strings.TrimSpace(meta), S: "muted"})
	}
	return ui.Card{
		Common: ui.Common{Key: cardKey, Role: role},
		Icon:   icon,
		Head:   ui.Spans(ui.Span{T: title, S: "strong"}),
		Meta:   metaRich,
		End: ui.Button{
			Common:   ui.Common{Key: "busy"},
			Text:     "Loading",
			Variant:  ui.ButtonQuiet,
			Size:     ui.SizeSM,
			Busy:     true,
			Disabled: ui.Off,
		},
		Children: ui.Nodes(
			ui.Row{
				Common: ui.Common{Key: "loading_row"},
				Align:  ui.AlignCenter,
				Gap:    ui.GapSM,
				Children: ui.Nodes(
					ui.Spinner{Common: ui.Common{Key: "sp", Tone: ui.ToneAccent}, Style: ui.SpinnerDots},
					ui.Shimmer{Common: ui.Common{Key: "msg"}, Text: loadingMsg},
				),
			},
		),
	}
}

func buildErrorNoticeCard(cardKey, role string, icon ui.IconName, title, errMsg string, onRetry func()) tern.Element {
	var endEl tern.Element
	if onRetry != nil {
		endEl = ui.Button{
			Common: ui.Common{
				Key:   "retry",
				Title: "Retry command",
				OnClick: func(*tern.Action) {
					onRetry()
				},
			},
			Text:    "Retry",
			Icon:    ui.IconRepeat,
			Variant: ui.ButtonQuiet,
			Size:    ui.SizeSM,
		}
	}
	return ui.Card{
		Common: ui.Common{Key: cardKey, Role: role, Tone: ui.ToneError},
		Icon:   icon,
		Head:   ui.Spans(ui.Span{T: title, S: "strong"}),
		End:    endEl,
		Children: ui.Nodes(
			ui.Text{
				Common: ui.Common{Key: "err_txt"},
				Spans:  []ui.Span{{T: errMsg, S: "error"}},
				Wrap:   ui.WrapWord,
			},
		),
	}
}

func (a *App) beginNoticeRefreshLocked(replaceItemID string, build func(itemID string) tern.Element) (string, bool) {
	if a.refreshingNotices == nil {
		a.refreshingNotices = make(map[string]bool)
	}
	if replaceItemID != "" && a.refreshingNotices[replaceItemID] {
		return "", false
	}
	itemID := a.appendOrReplaceNoticeLocked(replaceItemID, build)
	a.refreshingNotices[itemID] = true
	return itemID, true
}

func (a *App) finishNoticeRefreshLocked(itemID string, build func(itemID string) tern.Element) {
	if a.refreshingNotices != nil {
		delete(a.refreshingNotices, itemID)
	}
	for _, turn := range a.turns {
		for _, it := range turn.Items {
			if it.Kind == ItemNotice && it.ID == itemID {
				it.Notice = build(itemID)
				a.bumpViewCacheLocked()
				return
			}
		}
	}
}

// appendOrReplaceNoticeLocked inserts a rich native `tern-sdk` card directly into
// the transcript stream (zero modal bloat) or updates `replaceItemID` in place.
func (a *App) appendOrReplaceNoticeLocked(replaceItemID string, build func(itemID string) tern.Element) string {
	if replaceItemID != "" {
		for _, turn := range a.turns {
			for _, it := range turn.Items {
				if it.Kind == ItemNotice && it.ID == replaceItemID {
					it.Notice = build(replaceItemID)
					a.bumpViewCacheLocked()
					return replaceItemID
				}
			}
		}
	}

	a.seqCounter++
	itemID := fmt.Sprintf("notice_%d", a.seqCounter)
	item := &TurnItem{
		ID:        itemID,
		Kind:      ItemNotice,
		StartedAt: time.Now(),
		EndedAt:   time.Now(),
		Notice:    build(itemID),
	}

	if a.running && len(a.turns) > 0 {
		cur := a.turns[len(a.turns)-1]
		a.closeStreamingItemsLocked(cur, time.Now())
		cur.Items = append(cur.Items, item)
		a.pendingRevealID = "main." + cur.ID + "_r." + itemID
	} else {
		a.seqCounter++
		tid := fmt.Sprintf("t%d", a.seqCounter)
		a.turns = append(a.turns, &ConversationTurn{
			ID:    tid,
			Items: []*TurnItem{item},
		})
		a.pendingRevealID = "main." + tid + "_r." + itemID
	}
	a.bumpViewCacheLocked()
	return itemID
}

// execAgyCLI invokes a non-interactive `agy` subcommand through `Options.RunAgyCLI`
// (when provided by tests) or `pathutil`'s zero-window-flash hidden runner.
func (a *App) execAgyCLI(ctx context.Context, stdoutOnly bool, args ...string) ([]byte, error) {
	a.mu.Lock()
	runner := a.opts.RunAgyCLI
	bin := a.opts.AgyBinary
	cwd := a.cwd
	a.mu.Unlock()

	if runner != nil {
		return runner(ctx, cwd, args...)
	}
	if bin == "" {
		found, err := pathutil.FindAgy()
		if err != nil {
			return nil, err
		}
		bin = found
	}
	if stdoutOnly {
		out, err := pathutil.RunHiddenOutput(ctx, cwd, bin, args...)
		if err != nil && len(bytes.TrimSpace(out)) == 0 {
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) && len(exitErr.Stderr) > 0 {
				return exitErr.Stderr, err
			}
		}
		return out, err
	}
	return pathutil.RunHiddenCombinedOutput(ctx, cwd, bin, args...)
}

// StartAccountUsageLocked immediately mounts an inline loading (or busy-refreshing)
// `Account Quota Usage` card in 0ms under `a.mu` and fetches `agy usage --json`
// asynchronously, replacing the exact same notice item in place when complete.
func (a *App) StartAccountUsageLocked(replaceItemID string) string {
	tier := a.tierName
	var existing *UsageReport
	if replaceItemID != "" && a.usageReports != nil {
		existing = a.usageReports[replaceItemID]
	}
	now := time.Now()
	itemID, ok := a.beginNoticeRefreshLocked(replaceItemID, func(id string) tern.Element {
		if existing != nil {
			return buildUsageCardWithState(id, existing, tier, now, true, nil)
		}
		return buildLoadingNoticeCard(id, "tagy.notice.usage", ui.IconGauge, "Account Quota Usage", tier, "Fetching account quota…")
	})
	if !ok {
		return ""
	}
	go a.fetchAndReplaceAccountUsage(itemID)
	return itemID
}

// ShowAccountUsage triggers an immediate inline loading state and asynchronously
// fetches `agy usage --json` without flashing any console window.
func (a *App) ShowAccountUsage(replaceItemID string) {
	a.mu.Lock()
	_, started := a.StartAccountUsageLocked(replaceItemID), true
	_ = started
	a.mu.Unlock()
	a.requestRedraw()
}

func (a *App) fetchAndReplaceAccountUsage(itemID string) {
	ctx, cancel := context.WithTimeout(a.ctx, 15*time.Second)
	defer cancel()

	out, err := a.execAgyCLI(ctx, true, "usage", "--json")
	report, parseErr := ParseUsageJSON(out)

	a.mu.Lock()
	tier := a.tierName
	switch {
	case err != nil && (report == nil || (len(report.Groups) == 0 && report.Fallback == "")):
		msg := err.Error()
		if parseErr != nil && len(bytes.TrimSpace(out)) > 0 {
			msg = strings.TrimSpace(stripANSICodes(string(out)))
		}
		errLine := "Failed to fetch quota usage: " + truncateSingleLine(msg, 140)
		a.finishNoticeRefreshLocked(itemID, func(id string) tern.Element {
			return buildErrorNoticeCard(id, "tagy.notice.usage", ui.IconGauge, "Account Quota Usage", errLine, func() {
				go a.ShowAccountUsage(id)
			})
		})
	case report == nil && parseErr != nil:
		errLine := "Failed to parse quota usage: " + parseErr.Error()
		a.finishNoticeRefreshLocked(itemID, func(id string) tern.Element {
			return buildErrorNoticeCard(id, "tagy.notice.usage", ui.IconGauge, "Account Quota Usage", errLine, func() {
				go a.ShowAccountUsage(id)
			})
		})
	default:
		if a.usageReports == nil {
			a.usageReports = make(map[string]*UsageReport)
		}
		a.usageReports[itemID] = report
		now := time.Now()
		a.finishNoticeRefreshLocked(itemID, func(id string) tern.Element {
			return buildUsageCardWithState(id, report, tier, now, false, func() {
				go a.ShowAccountUsage(id)
			})
		})
	}
	a.mu.Unlock()
	a.requestRedraw()
}

// ShowContextCard renders a clean inline transcript `ui.Card` (`ui.Meter` + `ui.KV`)
// summarizing active session tokens, model, thinking level, mode, workspace, and skills
// without any modal overlay.
func (a *App) ShowContextCard() {
	a.mu.Lock()
	sid := firstNonEmptyStr(a.sessionID, "warming up…")
	sname := strings.TrimSpace(a.sessionName)
	modelText := firstNonEmptyStr(a.welcomeModel, a.modelLabel, "Auto")
	effortText := firstNonEmptyStr(a.effortLabel, "default")
	if _, hasTL := acp.FindConfig(a.configOpts, "thought_level"); len(a.configOpts) > 0 && !hasTL {
		effortText = "n/a"
	}
	modeText := firstNonEmptyStr(a.modeLabel, prettyModeName(a.modeValue), "Auto")
	wsDisp := pathutil.DisplayPath(a.cwd, "")
	addDirs := slices.Clone(a.opts.AddDirs)
	used := a.usedTokens
	win := a.contextWindow
	skillCount := len(a.localSkills)
	cmdCount := len(a.commands)
	userTurns := 0
	for _, t := range a.turns {
		if t.User != nil {
			userTurns++
		}
	}

	var kids []tern.Element
	if used > 0 && win > 0 {
		frac := min(1.0, float64(used)/float64(win))
		warn, bad := 0.75, 0.90
		kids = append(kids, ui.Meter{
			Common: ui.Common{
				Key:   "meter",
				Title: fmt.Sprintf("%s / %s tokens (%.1f%%)", formatWithCommas(used), formatWithCommas(win), frac*100),
			},
			Value:      &frac,
			Size:       ui.SizeMD,
			Thresholds: &ui.Thresholds{Warn: &warn, Bad: &bad},
			Label:      ui.Spans(ui.Span{T: fmt.Sprintf("%.1f%%", frac*100), S: "mono strong"}),
			Total:      ui.Spans(ui.Span{T: fmt.Sprintf("%s / %s tokens", formatWithCommas(used), compactContextLimit(win)), S: "muted mono"}),
		})
	}

	sessionVal := sid
	if sname != "" && sname != sid {
		sessionVal = truncateSingleLine(sname, 64) + " (" + sid + ")"
	}
	wsVal := wsDisp
	if len(addDirs) > 0 {
		var extra []string
		for _, d := range addDirs {
			extra = append(extra, pathutil.DisplayPath(d, a.cwd))
		}
		wsVal = fmt.Sprintf("%s (+%s)", wsDisp, strings.Join(extra, ", "))
	}
	tokenSummary := "Updated after first turn"
	if used > 0 && win > 0 {
		tokenSummary = fmt.Sprintf("%s / %s tokens", formatWithCommas(used), formatWithCommas(win))
	} else if used > 0 {
		tokenSummary = fmt.Sprintf("%s tokens", formatWithCommas(used))
	}

	pair := func(k, v, style string) ui.Pair {
		return ui.Pair{
			K: ui.Spans(ui.Span{T: k, S: "muted"}),
			V: ui.Spans(ui.Span{T: v, S: style}),
		}
	}
	kids = append(kids, ui.KV{
		Common: ui.Common{Key: "kv"},
		Layout: ui.KVGrid,
		Items: []ui.Pair{
			pair("Session", sessionVal, "mono"),
			pair("Model", modelText, "strong"),
			pair("Thinking Level", effortText, "mono"),
			pair("Agent Mode", modeText, ""),
			pair("Workspace", wsVal, "path"),
			pair("Context Usage", tokenSummary, "mono"),
			pair("Turns", fmt.Sprintf("%d", userTurns), "mono"),
			pair("Skills & Commands", fmt.Sprintf("%d local skills · %d session commands", skillCount, cmdCount), "muted"),
		},
	})

	a.appendOrReplaceNoticeLocked("", func(id string) tern.Element {
		return ui.Card{
			Common: ui.Common{Key: id, Role: "tagy.notice.context"},
			Icon:   ui.IconLayers,
			Head:   ui.Spans(ui.Span{T: "Session Context", S: "strong"}),
			End: ui.Button{
				Common: ui.Common{
					Key:   "compact",
					Title: "Run /compact in agy acp to summarize history",
					OnClick: func(*tern.Action) {
						go a.SubmitPrompt("/compact")
					},
				},
				Text:    "Compact",
				Icon:    ui.IconSparkle,
				Variant: ui.ButtonQuiet,
				Size:    ui.SizeSM,
			},
			Children: kids,
		}
	})
	a.mu.Unlock()
	a.requestRedraw()
}

// OpenSkillsPicker mounts a native `ui.Picker` at the `Layer` root listing all
// discovered workspace, global, plugin, built-in, and ACP session skills.
// Selecting an item inserts `/<skill> ` into the composer and restores focus.
func (a *App) OpenSkillsPicker() {
	a.mu.Lock()
	cwd := a.cwd
	homeDir := a.opts.HomeDir
	a.mu.Unlock()

	skills := DiscoverLocalSkills(cwd, homeDir)

	a.mu.Lock()
	a.localSkills = skills
	localSet := make(map[string]bool, len(LocalUICommands))
	for _, c := range LocalUICommands {
		localSet[strings.ToLower(c.Name)] = true
	}

	seen := make(map[string]bool, len(skills)+len(a.commands))
	var choices []PickerChoice
	for _, sk := range skills {
		key := strings.ToLower(sk.Name)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		token := "/" + sk.Name + " "
		preview := fmt.Sprintf("### `/%s`\n\n- **Source**: `%s`\n- **Path**: `%s`\n\n%s",
			sk.Name, sk.Source, filepath.ToSlash(sk.Path), firstNonEmptyStr(sk.Description, "_No description_"))
		choices = append(choices, PickerChoice{
			ID:      sk.Name,
			Label:   "/" + sk.Name,
			Detail:  truncateSingleLine(sk.Description, 72),
			Badges:  []string{sk.Source},
			Preview: preview,
			OnPick: func() {
				a.insertTextIntoComposer(token)
			},
		})
	}

	for _, c := range a.commands {
		key := strings.ToLower(strings.TrimSpace(c.Name))
		if key == "" || seen[key] || localSet[key] {
			continue
		}
		seen[key] = true
		token := "/" + c.Name + " "
		preview := fmt.Sprintf("### `/%s`\n\n%s", c.Name, firstNonEmptyStr(c.Description, "_No description_"))
		choices = append(choices, PickerChoice{
			ID:      c.Name,
			Label:   "/" + c.Name,
			Detail:  truncateSingleLine(c.Description, 72),
			Badges:  []string{"session"},
			Preview: preview,
			OnPick: func() {
				a.insertTextIntoComposer(token)
			},
		})
	}

	menu := &PickerMenu{
		Title:       "Agent Skills",
		Subtitle:    fmt.Sprintf("%d available · Enter inserts into composer", len(choices)),
		Icon:        ui.IconSparkle,
		Size:        ui.SizeLG,
		Layout:      ui.LayoutCards,
		Placeholder: "Search skills…",
		Noun:        "skills",
		Items:       choices,
	}
	a.closeTransientPanelsLocked()
	a.picker = menu
	a.mu.Unlock()
	a.requestRedraw()
}

// ReloadLocalSkills rescans workspace, global, plugin, and built-in `SKILL.md` files.
func (a *App) ReloadLocalSkills() {
	a.mu.Lock()
	cwd := a.cwd
	homeDir := a.opts.HomeDir
	a.mu.Unlock()

	skills := DiscoverLocalSkills(cwd, homeDir)
	a.mu.Lock()
	a.localSkills = skills
	a.mu.Unlock()
	a.pushToast("success", fmt.Sprintf("Reloaded %d Agent Skills", len(skills)))
}

// StartMCPCardLocked immediately mounts an inline loading card in 0ms and runs
// `agy mcp <args>` (defaulting to `agy mcp list`) in the background.
func (a *App) StartMCPCardLocked(rawArgs string) string {
	fields := strings.Fields(rawArgs)
	if len(fields) == 0 {
		fields = []string{"list"}
	}
	cliArgs := append([]string{"mcp"}, fields...)
	itemID, ok := a.beginNoticeRefreshLocked("", func(id string) tern.Element {
		return buildLoadingNoticeCard(id, "tagy.notice.cli", ui.IconPlug, "MCP Servers", "", "Querying configured MCP servers…")
	})
	if !ok {
		return ""
	}
	go a.runAgyInfoCardInto(itemID, "MCP Servers", ui.IconPlug, "No MCP servers configured.", cliArgs...)
	return itemID
}

// ShowMCPCard executes `agy mcp <args>` (defaulting to `agy mcp list`) and renders
// an inline transcript card with immediate loading feedback.
func (a *App) ShowMCPCard(rawArgs string) {
	a.mu.Lock()
	a.StartMCPCardLocked(rawArgs)
	a.mu.Unlock()
	a.requestRedraw()
}

type agyPluginListEntry struct {
	Name    string   `json:"name"`
	Enabled bool     `json:"enabled"`
	Version string   `json:"version"`
	Source  string   `json:"source"`
	Path    string   `json:"path"`
	Skills  []string `json:"skills"`
}

// StartPluginCardLocked immediately mounts an inline loading card in 0ms and runs
// `agy plugin` in the background, swapping the card in place on completion.
func (a *App) StartPluginCardLocked(rawArgs string) string {
	itemID, ok := a.beginNoticeRefreshLocked("", func(id string) tern.Element {
		return buildLoadingNoticeCard(id, "tagy.notice.plugins", ui.IconPuzzle, "Installed Plugins", "", "Loading installed plugins…")
	})
	if !ok {
		return ""
	}
	go a.fetchAndReplacePluginCard(itemID, rawArgs)
	return itemID
}

// ShowPluginCard executes `agy plugin list --json` (or forwards management subcommands
// like `enable` / `disable` / `install`) and renders a native `ui.Table` or output card.
func (a *App) ShowPluginCard(rawArgs string) {
	a.mu.Lock()
	a.StartPluginCardLocked(rawArgs)
	a.mu.Unlock()
	a.requestRedraw()
}

func (a *App) fetchAndReplacePluginCard(itemID, rawArgs string) {
	fields := strings.Fields(rawArgs)
	isList := len(fields) == 0 || (len(fields) == 1 && strings.EqualFold(fields[0], "list"))

	ctx, cancel := context.WithTimeout(a.ctx, 20*time.Second)
	defer cancel()

	if isList {
		out, err := a.execAgyCLI(ctx, true, "plugin", "list", "--json")
		if err == nil {
			var entries []agyPluginListEntry
			if json.Unmarshal(bytes.TrimSpace(out), &entries) == nil {
				a.renderPluginTableCardInto(itemID, entries)
				return
			}
		}
	}

	if len(fields) == 0 {
		fields = []string{"list"}
	}
	cliArgs := append([]string{"plugin"}, fields...)
	a.runAgyInfoCardInto(itemID, "Installed Plugins", ui.IconPuzzle, "No plugins installed.", cliArgs...)

	switch strings.ToLower(fields[0]) {
	case "enable", "disable", "install", "uninstall", "import":
		a.mu.Lock()
		cwd, homeDir := a.cwd, a.opts.HomeDir
		a.mu.Unlock()
		skills := DiscoverLocalSkills(cwd, homeDir)
		a.mu.Lock()
		a.localSkills = skills
		a.mu.Unlock()
		a.requestRedraw()
	}
}

func (a *App) renderPluginTableCardInto(itemID string, entries []agyPluginListEntry) {
	var body tern.Element
	meta := fmt.Sprintf("%d installed", len(entries))
	if len(entries) == 0 {
		body = ui.Text{
			Common: ui.Common{Key: "empty"},
			Spans:  []ui.Span{{T: "No plugins installed.", S: "muted"}},
		}
	} else {
		cols := []ui.Column{
			{ID: "name", Head: ui.T("Plugin"), Mono: true},
			{ID: "status", Head: ui.T("Status")},
			{ID: "version", Head: ui.T("Version"), Mono: true},
			{ID: "source", Head: ui.T("Source"), Grow: 1},
		}
		rows := make([]ui.TableRow, 0, len(entries))
		for i, p := range entries {
			statusText := "disabled"
			statusTone := ui.ToneMuted
			if p.Enabled {
				statusText = "enabled"
				statusTone = ui.ToneSuccess
			}
			src := p.Source
			if len(p.Skills) > 0 {
				src = joinNonEmptyStr(" · ", src, "skills: "+strings.Join(p.Skills, ", "))
			}
			rows = append(rows, ui.TableRow{
				ID:    firstNonEmptyStr(p.Name, fmt.Sprintf("p%d", i)),
				Title: p.Path,
				Cells: map[string]ui.Cell{
					"name":    ui.T(p.Name),
					"status":  ui.BadgeCell{Text: statusText, Tone: statusTone},
					"version": ui.T(firstNonEmptyStr(p.Version, "—")),
					"source":  ui.T(firstNonEmptyStr(src, "local")),
				},
			})
		}
		body = ui.Table{
			Common: ui.Common{Key: "tbl"},
			Cols:   cols,
			Rows:   rows,
		}
	}

	a.mu.Lock()
	a.finishNoticeRefreshLocked(itemID, func(id string) tern.Element {
		return ui.Card{
			Common:   ui.Common{Key: id, Role: "tagy.notice.plugins"},
			Icon:     ui.IconPuzzle,
			Head:     ui.Spans(ui.Span{T: "Installed Plugins", S: "strong"}),
			Meta:     ui.Spans(ui.Span{T: meta, S: "muted"}),
			Children: ui.Nodes(body),
		}
	})
	a.mu.Unlock()
	a.requestRedraw()
}

// StartAgentsCardLocked immediately mounts an inline loading card in 0ms and runs
// `agy agents` via `pathutil` (strictly zero disk polling) in the background.
func (a *App) StartAgentsCardLocked(rawArgs string) string {
	cliArgs := append([]string{"agents"}, strings.Fields(rawArgs)...)
	itemID, ok := a.beginNoticeRefreshLocked("", func(id string) tern.Element {
		return buildLoadingNoticeCard(id, "tagy.notice.cli", ui.IconUsers, "Available Agents", "", "Loading configured agents…")
	})
	if !ok {
		return ""
	}
	go a.runAgyInfoCardInto(itemID, "Available Agents", ui.IconUsers, "No custom agents configured.", cliArgs...)
	return itemID
}

// ShowAgentsCard runs `agy agents` via `pathutil` (strictly zero disk polling)
// and renders an inline transcript card with immediate loading feedback.
func (a *App) ShowAgentsCard(rawArgs string) {
	a.mu.Lock()
	a.StartAgentsCardLocked(rawArgs)
	a.mu.Unlock()
	a.requestRedraw()
}

func (a *App) runAgyInfoCardInto(itemID, title string, icon ui.IconName, emptyMsg string, cliArgs ...string) {
	ctx, cancel := context.WithTimeout(a.ctx, 20*time.Second)
	defer cancel()

	out, err := a.execAgyCLI(ctx, false, cliArgs...)
	cleaned := strings.TrimSpace(stripANSICodes(string(out)))

	var body tern.Element
	var metaRich ui.Rich
	tone := ui.Tone("")

	switch {
	case err != nil && cleaned == "":
		errText := fmt.Sprintf("Failed to run agy %s: %v", strings.Join(cliArgs, " "), err)
		argsCopy := slices.Clone(cliArgs)
		a.mu.Lock()
		a.finishNoticeRefreshLocked(itemID, func(id string) tern.Element {
			return buildErrorNoticeCard(id, "tagy.notice.cli", icon, title, errText, func() {
				a.mu.Lock()
				rid, ok := a.beginNoticeRefreshLocked(id, func(cid string) tern.Element {
					return buildLoadingNoticeCard(cid, "tagy.notice.cli", icon, title, "", "Retrying…")
				})
				a.mu.Unlock()
				if ok {
					a.requestRedraw()
					go a.runAgyInfoCardInto(rid, title, icon, emptyMsg, argsCopy...)
				}
			})
		})
		a.mu.Unlock()
		a.requestRedraw()
		return
	case err != nil:
		tone = ui.ToneWarning
		body = ui.Code{
			Common: ui.Common{Key: "err_out"},
			Lang:   "text",
			Text:   limitLines(cleaned, 80),
			Wrap:   true,
		}
	case cleaned == "" || strings.HasPrefix(strings.ToLower(cleaned), "no "):
		msg := firstNonEmptyStr(cleaned, emptyMsg)
		body = ui.Text{
			Common: ui.Common{Key: "empty"},
			Spans:  []ui.Span{{T: msg, S: "muted"}},
			Wrap:   ui.WrapWord,
		}
	default:
		if tbl, count, ok := buildCLITableElement(cleaned); ok {
			noun := "entries"
			if count == 1 {
				noun = "entry"
			}
			metaRich = ui.Spans(ui.Span{T: fmt.Sprintf("%d %s", count, noun), S: "muted"})
			body = tbl
		} else if !strings.Contains(cleaned, "\n") && len(cleaned) <= 140 {
			body = ui.Text{
				Common: ui.Common{Key: "txt"},
				Spans:  []ui.Span{{T: cleaned}},
				Wrap:   ui.WrapWord,
			}
		} else {
			body = ui.Code{
				Common: ui.Common{Key: "out"},
				Lang:   "text",
				Text:   limitLines(cleaned, 100),
				Wrap:   true,
			}
		}
	}

	a.mu.Lock()
	a.finishNoticeRefreshLocked(itemID, func(id string) tern.Element {
		return ui.Card{
			Common:   ui.Common{Key: id, Role: "tagy.notice.cli", Tone: tone},
			Icon:     icon,
			Head:     ui.Spans(ui.Span{T: title, S: "strong"}),
			Meta:     metaRich,
			Children: ui.Nodes(body),
		}
	})
	a.mu.Unlock()
	a.requestRedraw()
}

// StartWorkspaceDiffLocked immediately mounts an inline loading card in 0ms and runs
// `git diff` via `pathutil.RunHiddenOutput` in the background, swapping the card in place.
func (a *App) StartWorkspaceDiffLocked(replaceItemID string) string {
	itemID, ok := a.beginNoticeRefreshLocked(replaceItemID, func(id string) tern.Element {
		return buildLoadingNoticeCard(id, "tagy.notice.diff", ui.IconDiff, "Workspace Changes", "", "Inspecting workspace Git changes…")
	})
	if !ok {
		return ""
	}
	go a.fetchAndReplaceWorkspaceDiff(itemID)
	return itemID
}

// ShowWorkspaceDiff runs `git diff` in the active workspace via `pathutil.RunHiddenOutput`
// and renders per-file collapsible `ui.Diff` cards inline in the transcript.
func (a *App) ShowWorkspaceDiff() {
	a.mu.Lock()
	a.StartWorkspaceDiffLocked("")
	a.mu.Unlock()
	a.requestRedraw()
}

func (a *App) fetchAndReplaceWorkspaceDiff(itemID string) {
	a.mu.Lock()
	cwd := a.cwd
	a.mu.Unlock()

	ctx, cancel := context.WithTimeout(a.ctx, 5*time.Second)
	defer cancel()

	diffOut, err := pathutil.RunHiddenOutput(ctx, "", "git", "--no-optional-locks", "-C", cwd, "-c", "core.fsmonitor=false", "diff", "HEAD")
	if err != nil {
		diffOut, _ = pathutil.RunHiddenOutput(ctx, "", "git", "--no-optional-locks", "-C", cwd, "-c", "core.fsmonitor=false", "diff")
	}
	statusOut, _ := pathutil.RunHiddenOutput(ctx, "", "git", "--no-optional-locks", "-C", cwd, "-c", "core.fsmonitor=false", "status", "--short")

	patch := strings.TrimSpace(string(diffOut))
	shortStat := strings.TrimSpace(string(statusOut))
	if patch == "" && shortStat == "" {
		a.mu.Lock()
		a.finishNoticeRefreshLocked(itemID, func(id string) tern.Element {
			return ui.Card{
				Common: ui.Common{Key: id, Role: "tagy.notice.diff"},
				Icon:   ui.IconDiff,
				Head:   ui.Spans(ui.Span{T: "Workspace Changes", S: "strong"}),
				Meta:   ui.Spans(ui.Span{T: "clean", S: "muted"}),
				End: ui.Button{
					Common: ui.Common{
						Key:   "refresh",
						Title: "Refresh workspace diff",
						OnClick: func(*tern.Action) {
							a.mu.Lock()
							a.StartWorkspaceDiffLocked(id)
							a.mu.Unlock()
							a.requestRedraw()
						},
					},
					Text:    "Refresh",
					Icon:    ui.IconRepeat,
					Variant: ui.ButtonQuiet,
					Size:    ui.SizeSM,
				},
				Children: ui.Nodes(
					ui.Text{
						Common: ui.Common{Key: "clean"},
						Spans:  []ui.Span{{T: "Working tree is clean.", S: "muted"}},
					},
				),
			}
		})
		a.mu.Unlock()
		a.requestRedraw()
		return
	}

	fileDiffs := splitGitDiffByFile(patch)
	untracked := extractUntrackedStatusPaths(shortStat)

	var children []tern.Element
	totalAdded, totalRemoved := 0, 0
	for i, fd := range fileDiffs {
		totalAdded += fd.Added
		totalRemoved += fd.Removed
		children = append(children, ui.Card{
			Common:      ui.Common{Key: fmt.Sprintf("f%d", i)},
			Inset:       true,
			Collapsible: true,
			Collapsed:   i >= 5,
			Head:        ui.Spans(ui.Span{T: fd.Path, S: "path strong"}),
			Meta: ui.Spans(
				ui.Span{T: fmt.Sprintf("+%d", fd.Added), S: "ins mono"},
				ui.Span{T: " "},
				ui.Span{T: fmt.Sprintf("−%d", fd.Removed), S: "del mono"},
			),
			Children: ui.Nodes(
				ui.Diff{
					Common: ui.Common{Key: "diff"},
					Path:   fd.Path,
					Text:   fd.Patch,
					Mode:   ui.DiffAuto,
				},
			),
		})
	}

	if len(untracked) > 0 {
		spans := []ui.Span{{T: "Untracked: ", S: "muted"}}
		for i, p := range untracked {
			if i > 0 {
				spans = append(spans, ui.Span{T: "  "})
			}
			spans = append(spans, ui.Span{T: p, S: "path"})
		}
		children = append(children, ui.Text{
			Common: ui.Common{Key: "untracked"},
			Spans:  spans,
			Wrap:   ui.WrapWord,
		})
	}

	if len(children) == 0 && shortStat != "" {
		children = append(children, ui.Code{
			Common: ui.Common{Key: "status"},
			Lang:   "text",
			Text:   limitLines(shortStat, 40),
		})
	}

	var metaParts []string
	if len(fileDiffs) > 0 {
		noun := "files"
		if len(fileDiffs) == 1 {
			noun = "file"
		}
		metaParts = append(metaParts, fmt.Sprintf("%d %s", len(fileDiffs), noun))
		metaParts = append(metaParts, fmt.Sprintf("+%d −%d", totalAdded, totalRemoved))
	}
	if len(untracked) > 0 {
		metaParts = append(metaParts, fmt.Sprintf("%d untracked", len(untracked)))
	}

	metaStr := strings.Join(metaParts, " · ")
	a.mu.Lock()
	a.finishNoticeRefreshLocked(itemID, func(id string) tern.Element {
		return ui.Card{
			Common: ui.Common{Key: id, Role: "tagy.notice.diff"},
			Icon:   ui.IconDiff,
			Head:   ui.Spans(ui.Span{T: "Workspace Changes", S: "strong"}),
			Meta:   ui.Spans(ui.Span{T: metaStr, S: "muted"}),
			End: ui.Button{
				Common: ui.Common{
					Key:   "refresh",
					Title: "Refresh workspace diff",
					OnClick: func(*tern.Action) {
						a.mu.Lock()
						a.StartWorkspaceDiffLocked(id)
						a.mu.Unlock()
						a.requestRedraw()
					},
				},
				Text:    "Refresh",
				Icon:    ui.IconRepeat,
				Variant: ui.ButtonQuiet,
				Size:    ui.SizeSM,
			},
			Children: children,
		}
	})
	a.mu.Unlock()
	a.requestRedraw()
}

type gitFileDiff struct {
	Path    string
	Patch   string
	Added   int
	Removed int
}

func splitGitDiffByFile(patch string) []gitFileDiff {
	trimmed := strings.TrimSpace(patch)
	if trimmed == "" {
		return nil
	}
	var chunks []string
	const marker = "\ndiff --git "
	rest := trimmed
	for {
		idx := strings.Index(rest, marker)
		if idx < 0 {
			chunks = append(chunks, rest)
			break
		}
		chunks = append(chunks, rest[:idx])
		rest = rest[idx+1:]
	}

	out := make([]gitFileDiff, 0, len(chunks))
	for _, ch := range chunks {
		ch = strings.TrimSpace(ch)
		if ch == "" {
			continue
		}
		var filePath string
		added, removed := 0, 0
		for _, line := range strings.Split(ch, "\n") {
			switch {
			case strings.HasPrefix(line, "diff --git ") && filePath == "":
				fields := strings.Fields(line)
				if len(fields) >= 4 {
					filePath = strings.TrimPrefix(fields[len(fields)-1], "b/")
				}
			case strings.HasPrefix(line, "+++ b/"):
				filePath = strings.TrimPrefix(line, "+++ b/")
			case strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++"):
				added++
			case strings.HasPrefix(line, "-") && !strings.HasPrefix(line, "---"):
				removed++
			}
		}
		if filePath == "" {
			filePath = "changes.diff"
		}
		out = append(out, gitFileDiff{
			Path:    filePath,
			Patch:   ch,
			Added:   added,
			Removed: removed,
		})
	}
	return out
}

func extractUntrackedStatusPaths(shortStat string) []string {
	var out []string
	for _, line := range strings.Split(shortStat, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "?? ") {
			if p := strings.TrimSpace(strings.TrimPrefix(line, "?? ")); p != "" {
				out = append(out, p)
			}
		}
	}
	return out
}

func buildCLITableElement(cleaned string) (tern.Element, int, bool) {
	var rawRows [][]string
	for _, rawLine := range strings.Split(cleaned, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || isTableDividerLine(line) {
			continue
		}
		cols := splitCLIColumns(line)
		if len(cols) < 2 {
			continue
		}
		rawRows = append(rawRows, cols)
	}
	if len(rawRows) == 0 {
		return nil, 0, false
	}

	headers := []string{"Name", "Status", "Details"}
	dataRows := rawRows
	if looksLikeCLIHeaderRow(rawRows[0]) {
		if len(rawRows) < 2 {
			return nil, 0, false
		}
		headers = rawRows[0]
		dataRows = rawRows[1:]
	} else {
		maxCols := 0
		for _, r := range dataRows {
			maxCols = max(maxCols, len(r))
		}
		if maxCols == 2 {
			headers = []string{"Name", "Details"}
		}
	}

	numCols := min(4, len(headers))
	cols := make([]ui.Column, numCols)
	for i := range numCols {
		cid := fmt.Sprintf("c%d", i)
		cols[i] = ui.Column{
			ID:   cid,
			Head: ui.T(headers[i]),
			Mono: i == 0,
		}
		if i == numCols-1 {
			cols[i].Grow = 1
		}
	}

	trows := make([]ui.TableRow, 0, len(dataRows))
	for ri, r := range dataRows {
		cells := make(map[string]ui.Cell, numCols)
		for ci := range numCols {
			cid := fmt.Sprintf("c%d", ci)
			val := ""
			if ci < len(r) {
				if ci == numCols-1 && len(r) > numCols {
					val = strings.Join(r[ci:], " · ")
				} else {
					val = r[ci]
				}
			}
			if tone, isBadge := cliStatusBadgeTone(val); isBadge && ci > 0 {
				cells[cid] = ui.BadgeCell{Text: val, Tone: tone}
			} else {
				cells[cid] = ui.T(val)
			}
		}
		trows = append(trows, ui.TableRow{
			ID:    fmt.Sprintf("r%d", ri),
			Cells: cells,
		})
	}

	return ui.Table{
		Common: ui.Common{Key: "tbl"},
		Cols:   cols,
		Rows:   trows,
	}, len(trows), true
}

func isTableDividerLine(line string) bool {
	for _, r := range line {
		switch r {
		case '-', '─', '═', '+', '┼', '|', '│', ' ':
		default:
			return false
		}
	}
	return len(strings.TrimSpace(line)) >= 3
}

func splitCLIColumns(line string) []string {
	if strings.Contains(line, "\t") {
		var cols []string
		for _, p := range strings.Split(line, "\t") {
			if t := strings.TrimSpace(p); t != "" {
				cols = append(cols, t)
			}
		}
		if len(cols) >= 2 {
			return cols
		}
	}
	if strings.Contains(line, "│") || strings.Contains(line, "|") {
		sep := "|"
		if strings.Contains(line, "│") {
			sep = "│"
		}
		var cols []string
		for _, p := range strings.Split(line, sep) {
			if t := strings.TrimSpace(p); t != "" {
				cols = append(cols, t)
			}
		}
		if len(cols) >= 2 {
			return cols
		}
	}
	var cols []string
	start := -1
	spaces := 0
	for i := 0; i < len(line); i++ {
		if line[i] == ' ' {
			spaces++
			if spaces >= 2 && start >= 0 {
				cols = append(cols, strings.TrimSpace(line[start:i-spaces+1]))
				start = -1
			}
		} else {
			if start < 0 {
				start = i
			}
			spaces = 0
		}
	}
	if start >= 0 {
		cols = append(cols, strings.TrimSpace(line[start:]))
	}
	return cols
}

func looksLikeCLIHeaderRow(cols []string) bool {
	if len(cols) == 0 {
		return false
	}
	first := strings.ToLower(strings.TrimSpace(cols[0]))
	switch first {
	case "name", "server", "plugin", "agent", "id", "command", "skill":
		return true
	}
	return false
}

func cliStatusBadgeTone(val string) (ui.Tone, bool) {
	switch strings.ToLower(strings.TrimSpace(val)) {
	case "enabled", "connected", "active", "ready", "running", "ok":
		return ui.ToneSuccess, true
	case "disabled", "inactive", "stopped", "off":
		return ui.ToneMuted, true
	case "error", "failed", "disconnected":
		return ui.ToneError, true
	case "pending", "starting", "auth required":
		return ui.ToneWarning, true
	}
	return "", false
}
