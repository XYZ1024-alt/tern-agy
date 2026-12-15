package ui

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/stencil-hq/tern-sdk/go/tern"
	"github.com/stencil-hq/tern-sdk/go/tern/ui"
)

// parseCompactPrompt reports whether text starts with the `/compact` slash
// command and returns any optional continuation message after `/compact`.
func parseCompactPrompt(text string) (isCompact bool, note string) {
	trimmed := strings.TrimSpace(text)
	if len(trimmed) < len("/compact") || !strings.EqualFold(trimmed[:len("/compact")], "/compact") {
		return false, ""
	}
	rest := trimmed[len("/compact"):]
	if rest != "" && rest[0] != ' ' && rest[0] != '\t' && rest[0] != '\n' && rest[0] != '\r' {
		return false, ""
	}
	return true, strings.TrimSpace(rest)
}

type transcriptCheckpoint struct {
	StepIndex       int
	InputTokens     int64
	CacheReadTokens int64
	OutputTokens    int64
}

type compactPreSnapshot struct {
	PreUsedTokens   int64
	HasPreCheck     bool
	PreCheckStepIdx int
}

type compactOutcome struct {
	Cancelled       bool
	Replayed        bool
	StepsSummarized int
	BeforeTokens    int64
	AfterTokens     int64
	SummaryTokens   int64
	Duration        time.Duration
}

// latestTranscriptCheckpoint scans the active session `transcript.jsonl` for
// the latest completed `CHECKPOINT` record written by `agy acp`.
func latestTranscriptCheckpoint(sessionID, homeDir string, extraBrainRoots []string) (transcriptCheckpoint, bool) {
	sid := strings.TrimSpace(sessionID)
	if sid == "" || sid == "." || sid == ".." || strings.ContainsAny(sid, `/\`) {
		return transcriptCheckpoint{}, false
	}
	roots := resolveBrainRoots(homeDir, extraBrainRoots)
	logPath := locateTranscriptFile(sid, roots)
	if logPath == "" || !isPathWithinAnyDir(logPath, roots) {
		return transcriptCheckpoint{}, false
	}
	f, err := os.Open(logPath)
	if err != nil {
		return transcriptCheckpoint{}, false
	}
	defer f.Close()

	var latest transcriptCheckpoint
	found := false
	needle := []byte(`"CHECKPOINT"`)
	rd := bufio.NewReaderSize(f, 64*1024)
	for {
		line, readErr := rd.ReadBytes('\n')
		if len(line) > 0 && bytes.Contains(line, needle) {
			var row struct {
				StepIndex       int    `json:"step_index"`
				Type            string `json:"type"`
				Status          string `json:"status"`
				InputTokens     int64  `json:"input_tokens"`
				CacheReadTokens int64  `json:"cache_read_tokens"`
				OutputTokens    int64  `json:"output_tokens"`
			}
			if json.Unmarshal(bytes.TrimSpace(line), &row) == nil &&
				strings.EqualFold(row.Type, "CHECKPOINT") &&
				(row.Status == "" || strings.EqualFold(row.Status, "DONE")) {
				if !found || row.StepIndex >= latest.StepIndex {
					latest = transcriptCheckpoint{
						StepIndex:       row.StepIndex,
						InputTokens:     row.InputTokens,
						CacheReadTokens: row.CacheReadTokens,
						OutputTokens:    row.OutputTokens,
					}
					found = true
				}
			}
		}
		if readErr != nil {
			if readErr == io.EOF {
				break
			}
			break
		}
	}
	return latest, found
}

// buildCompactedNoticeElement builds an inline transcript card summarizing a
// completed, cancelled, or replayed `/compact` checkpoint.
func buildCompactedNoticeElement(key string, res compactOutcome) tern.Element {
	if res.Cancelled {
		return ui.Card{
			Common: ui.Common{Key: key, Role: "tagy.notice.compact", Tone: ui.ToneMuted},
			Icon:   ui.IconLayers,
			Head:   ui.Spans(ui.Span{T: "Compaction cancelled", S: "muted strong"}),
			Children: ui.Nodes(
				ui.Text{
					Common: ui.Common{Key: "detail"},
					Spans:  []ui.Span{{T: "Conversation was not compacted; existing context is unchanged.", S: "muted"}},
					Wrap:   ui.WrapWord,
				},
			),
		}
	}

	var parts []string
	if res.Replayed {
		parts = append(parts, "Conversation history was summarized into a compaction checkpoint.")
	} else {
		if res.StepsSummarized > 0 {
			label := "steps"
			if res.StepsSummarized == 1 {
				label = "step"
			}
			parts = append(parts, fmt.Sprintf("%d %s summarized", res.StepsSummarized, label))
		}
		switch {
		case res.BeforeTokens > 0 && res.AfterTokens > 0:
			seg := fmt.Sprintf("context %s → %s", compactCount(res.BeforeTokens), compactCount(res.AfterTokens))
			if res.SummaryTokens > 0 {
				seg += fmt.Sprintf(" (%s summary)", compactCount(res.SummaryTokens))
			}
			parts = append(parts, seg)
		case res.BeforeTokens > 0:
			seg := fmt.Sprintf("was %s tokens", compactCount(res.BeforeTokens))
			if res.SummaryTokens > 0 {
				seg += fmt.Sprintf(" (%s summary)", compactCount(res.SummaryTokens))
			}
			parts = append(parts, seg)
		case res.SummaryTokens > 0:
			parts = append(parts, fmt.Sprintf("%s token summary", compactCount(res.SummaryTokens)))
		}
		if res.Duration > 0 {
			parts = append(parts, "took "+formatDuration(res.Duration))
		}
		if len(parts) == 0 {
			parts = append(parts, "Conversation history summarized into a compaction checkpoint")
		}
		if res.AfterTokens == 0 {
			parts = append(parts, "context usage refreshes on next turn")
		}
	}

	var endEl tern.Element
	if res.StepsSummarized > 0 {
		endEl = ui.Badge{
			Common: ui.Common{Key: "badge", Tone: ui.ToneSuccess},
			Text:   fmt.Sprintf("%d steps", res.StepsSummarized),
		}
	} else if !res.Replayed {
		endEl = ui.Badge{
			Common: ui.Common{Key: "badge", Tone: ui.ToneSuccess},
			Text:   "Checkpoint",
		}
	}

	return ui.Card{
		Common: ui.Common{Key: key, Role: "tagy.notice.compact", Tone: ui.ToneSuccess},
		Icon:   ui.IconLayers,
		Head:   ui.Spans(ui.Span{T: "Conversation compacted", S: "strong"}),
		End:    endEl,
		Children: ui.Nodes(
			ui.Text{
				Common: ui.Common{Key: "detail"},
				Spans:  []ui.Span{{T: strings.Join(parts, " · "), S: "muted"}},
				Wrap:   ui.WrapWord,
			},
		),
	}
}
