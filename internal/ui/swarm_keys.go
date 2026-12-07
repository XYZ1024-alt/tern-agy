package ui

import (
	"strings"
	"unicode/utf16"

	"github.com/stencil-hq/tern-sdk/go/tern"
)

// handleSwarmWorkspaceKeyLocked handles keyboard navigation and inline input
// editing while the full-screen Swarm Workspace overlay is open.
// Caller must hold `a.mu`. Returns true when the key was consumed.
func (a *App) handleSwarmWorkspaceKeyLocked(k tern.Key) (consumed bool, restoreComposerFocus bool, submitText string, openSessionID string, openSessionLabel string) {
	sw := &a.swarm
	if !sw.BoardOpen {
		return false, false, "", "", ""
	}

	// Alt+S always toggles the Swarm Workspace closed cleanly.
	if k.Is("alt+s") {
		a.closeSwarmWorkspaceLocked()
		return true, true, "", "", ""
	}

	// 1. Screenshot Lightbox navigation.
	if sw.LightboxIndex >= 0 {
		switch {
		case k.Is("escape"), k.Is("q"):
			sw.LightboxIndex = -1
		case k.Is("left"), k.Is("h"), k.Is("["):
			if sw.LightboxIndex > 0 {
				sw.LightboxIndex--
			}
		case k.Is("right"), k.Is("l"), k.Is("]"):
			if sw.LightboxIndex+1 < len(sw.Screenshots) {
				sw.LightboxIndex++
			}
		}
		return true, false, "", "", ""
	}

	// 2. Inline Board Search input focus mode.
	if sw.SearchFocused {
		switch {
		case k.Is("escape"):
			if sw.SearchQuery != "" {
				sw.SearchQuery = ""
			}
			sw.SearchFocused = false
			a.forceFocus = true
		case k.Is("enter"):
			sw.SearchFocused = false
			a.forceFocus = true
		case k.Is("ctrl+c"):
			sw.SearchQuery = ""
			sw.SearchFocused = false
			a.forceFocus = true
		case k.Is("backspace"):
			sw.SearchQuery = popLastRune(sw.SearchQuery)
		case k.Is("ctrl+u"), k.Is("meta+backspace"):
			sw.SearchQuery = ""
		case k.Name == "paste" && k.Text != "":
			sw.SearchQuery += filterSingleLineText(k.Text)
		case k.Text != "" && !k.Ctrl && !k.Alt && !k.Meta:
			sw.SearchQuery += filterSingleLineText(k.Text)
		}
		return true, false, "", "", ""
	}

	// 3. Inline Board Quick Reply input focus mode.
	if sw.ReplyFocused {
		switch {
		case k.Is("escape"):
			sw.ReplyFocused = false
			a.forceFocus = true
		case k.Is("ctrl+c"):
			if sw.ReplyDraft != "" {
				sw.ReplyDraft = ""
			} else {
				sw.ReplyFocused = false
				a.forceFocus = true
			}
		case k.Is("enter"):
			msg := strings.TrimSpace(sw.ReplyDraft)
			if msg != "" {
				sw.ReplyDraft = ""
				sw.ReplyFocused = false
				a.forceFocus = true
				return true, false, msg, "", ""
			}
		case k.Is("backspace"):
			sw.ReplyDraft = popLastRune(sw.ReplyDraft)
		case k.Is("ctrl+u"), k.Is("meta+backspace"):
			sw.ReplyDraft = ""
		case k.Name == "paste" && k.Text != "":
			sw.ReplyDraft += filterSingleLineText(k.Text)
		case k.Text != "" && !k.Ctrl && !k.Alt && !k.Meta:
			sw.ReplyDraft += filterSingleLineText(k.Text)
		}
		return true, false, "", "", ""
	}

	// 4. General Workspace Navigation Mode.
	switch {
	case k.Is("q"), k.Is("ctrl+c"):
		a.closeSwarmWorkspaceLocked()
		return true, true, "", "", ""

	case k.Is("escape"):
		switch {
		case sw.Tab == SwarmTabBoard && (sw.FilterMember != "" || sw.SearchQuery != "" || sw.FilterKind != SwarmFilterAll):
			sw.FilterMember = ""
			sw.SearchQuery = ""
			sw.FilterKind = SwarmFilterAll
			sw.HighlightSeq = 0
		default:
			a.closeSwarmWorkspaceLocked()
			return true, true, "", "", ""
		}

	case k.Is("1"):
		sw.Tab = SwarmTabOverview
		sw.TabChosenByUser = true

	case k.Is("2"):
		sw.Tab = SwarmTabBoard
		sw.TabChosenByUser = true

	case k.Is("3"):
		sw.Tab = SwarmTabAgents
		sw.TabChosenByUser = true
		sw.SyncWorkerTranscripts(a.opts.HomeDir, a.opts.BrainRoots, true)

	case k.Is("tab"):
		switch sw.Tab {
		case SwarmTabOverview:
			sw.Tab = SwarmTabBoard
		case SwarmTabBoard:
			sw.Tab = SwarmTabAgents
			sw.SyncWorkerTranscripts(a.opts.HomeDir, a.opts.BrainRoots, true)
		default:
			sw.Tab = SwarmTabOverview
		}
		sw.TabChosenByUser = true

	case k.Is("shift+tab"):
		switch sw.Tab {
		case SwarmTabOverview:
			sw.Tab = SwarmTabAgents
			sw.SyncWorkerTranscripts(a.opts.HomeDir, a.opts.BrainRoots, true)
		case SwarmTabAgents:
			sw.Tab = SwarmTabBoard
		default:
			sw.Tab = SwarmTabOverview
		}
		sw.TabChosenByUser = true

	case k.Is("["):
		if sw.Tab == SwarmTabBoard {
			sw.RosterCollapsed = !sw.RosterCollapsed
		}

	case k.Text == "/" && !k.Ctrl && !k.Alt && !k.Meta:
		if len(sw.Members) > 0 || len(sw.Posts) > 0 {
			sw.Tab = SwarmTabBoard
			sw.TabChosenByUser = true
			sw.SearchFocused = true
			sw.ReplyFocused = false
			a.forceFocus = true
		}

	case k.Is("r"):
		if (len(sw.Members) > 0 || len(sw.Posts) > 0) && (sw.InspectSessionID == "" || sw.InspectSessionID == a.sessionID) {
			sw.Tab = SwarmTabBoard
			sw.TabChosenByUser = true
			sw.ReplyFocused = true
			sw.SearchFocused = false
			if sw.ReplyDraft == "" && sw.FilterMember != "" {
				sw.ReplyDraft = "@" + sw.FilterMember + " "
			}
			a.forceFocus = true
		}

	case k.Is("f"):
		sw.Follow = !sw.Follow

	case k.Is("u"):
		if sw.Tab == SwarmTabBoard {
			if sw.FilterKind == SwarmFilterUpdates {
				sw.FilterKind = SwarmFilterAll
			} else {
				sw.FilterKind = SwarmFilterUpdates
			}
		}

	case k.Is("p"):
		if sw.Tab == SwarmTabBoard {
			if sw.FilterMember != "" {
				sw.FilterMember = ""
			} else if sw.SelectedAgent != "" {
				sw.FilterMember = sw.SelectedAgent
			}
		}

	case k.Is("down"), k.Is("j"):
		if len(sw.Members) > 0 {
			a.stepSelectedSwarmAgentLocked(1)
		}

	case k.Is("up"), k.Is("k"):
		if len(sw.Members) > 0 {
			a.stepSelectedSwarmAgentLocked(-1)
		}

	case k.Is("o"):
		if m, ok := sw.MemberByName(sw.SelectedAgent); ok && m.ConversationID != "" && m.ConversationID != a.sessionID {
			cid := m.ConversationID
			lbl := "@" + m.Name
			sw.InspectSessionID = ""
			a.closeSwarmWorkspaceLocked()
			return true, true, "", cid, lbl
		}
	}

	return true, false, "", "", ""
}

func (a *App) stepSelectedSwarmAgentLocked(delta int) {
	sw := &a.swarm
	if len(sw.Members) == 0 {
		return
	}
	cur := 0
	for i, m := range sw.Members {
		if strings.EqualFold(m.Name, sw.SelectedAgent) {
			cur = i
			break
		}
	}
	next := (cur + delta + len(sw.Members)) % len(sw.Members)
	sw.SelectedAgent = sw.Members[next].Name
	if sw.Tab == SwarmTabAgents {
		sw.SyncWorkerTranscripts(a.opts.HomeDir, a.opts.BrainRoots, false)
	}
}

func utf16Len(s string) int {
	return len(utf16.Encode([]rune(s)))
}

func applyUTF16StringEdit(cur string, from16, to16 int, insertText string, expectedLen int) (string, bool) {
	runes := []rune(cur)
	if expectedLen != len(utf16.Encode(runes)) {
		return cur, false
	}
	from := runeOffsetFromUTF16(runes, from16)
	to := runeOffsetFromUTF16(runes, to16)
	if to < from {
		from, to = to, from
	}
	clean := filterSingleLineText(insertText)
	next := make([]rune, 0, len(runes)-(to-from)+len([]rune(clean)))
	next = append(next, runes[:from]...)
	next = append(next, []rune(clean)...)
	next = append(next, runes[to:]...)
	return string(next), true
}

func runeOffsetFromUTF16(runes []rune, u16 int) int {
	if u16 <= 0 {
		return 0
	}
	acc := 0
	for i, r := range runes {
		w := 1
		if r > 0xFFFF {
			w = 2
		}
		if acc+w > u16 {
			return i
		}
		acc += w
	}
	return len(runes)
}

func popLastRune(s string) string {
	r := []rune(s)
	if len(r) == 0 {
		return ""
	}
	return string(r[:len(r)-1])
}

func filterSingleLineText(s string) string {
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	return filterIncomingText(s)
}
