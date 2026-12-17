package ui

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/XYZ1024-alt/tern-agy/internal/acp"
	"github.com/XYZ1024-alt/tern-agy/internal/pathutil"
	"github.com/stencil-hq/tern-sdk/go/tern"
	"github.com/stencil-hq/tern-sdk/go/tern/ui"
)

// ItemKind identifies an element inside a conversation turn.
type ItemKind int

const (
	ItemUser ItemKind = iota
	ItemThought
	ItemTool
	ItemSubagent
	ItemMessage
	ItemNotice
)

// DiffBlock holds structured diff hunks, unified diff fallback, and line counts for a tool call.
type DiffBlock struct {
	Path    string
	Unified string
	Hunks   []ui.Hunk
	Added   int
	Deleted int
}

// QuestionAnswer stores one answered prompt and user selection for vertical Q&A rendering.
type QuestionAnswer struct {
	Prompt  string
	Answer  string
	Skipped bool
}

// ToolEntry stores state for a rendered tool call or subagent invocation.
type ToolEntry struct {
	ID               string
	Name             string
	Title            string
	Kind             string
	Status           string // "pending", "in_progress", "completed", "failed", "cancelled", "ask"
	Target           string
	TargetKind       ui.TargetKind
	Command          string
	Output           string
	cleanOutputCache string
	cleanOutputFor   string
	diffSig          string
	ExitCode         *int
	Diffs            []DiffBlock
	Images           []ImageAttachment
	seenImageKeys    map[string]bool
	QueuedAt         time.Time
	StartedAt        time.Time
	EndedAt          time.Time
	Approved         ui.Approval

	// Structured question summary captured for `ask_question` tool steps.
	IsQuestion      bool
	QuestionPrompts []string
	QuestionSummary []QuestionAnswer

	// Subagent / Swarm / Workflow metadata extracted from live ACP tool calls.
	IsSubagent        bool
	SubagentRole      string
	SubagentType      string
	SubagentTask      string
	SubagentModel     string
	SubagentWorkspace string
}

// TurnItem is one chronological block in the transcript.
type TurnItem struct {
	ID        string
	Kind      ItemKind
	Text      string
	Streaming bool
	StartedAt time.Time
	EndedAt   time.Time
	Files     []string
	Images    []ImageAttachment
	Tool      *ToolEntry
	Notice    tern.Element
}

// TurnFooter summarizes token usage or errors at the end of an assistant turn.
type TurnFooter struct {
	Duration  time.Duration
	Usage     acp.TurnUsage
	Stopped   string
	Aborted   bool
	ErrorText string
}

// ConversationTurn groups a user prompt with everything the assistant produced for it.
type ConversationTurn struct {
	ID          string
	User        *TurnItem
	Items       []*TurnItem
	Footer      *TurnFooter
	IsCompact   bool
	CompactNote string
	compactPre  *compactPreSnapshot
	compactPost *transcriptCheckpoint
	cachedNodes []tern.Element
	cachedEpoch uint64
}

func (e *ToolEntry) setOutput(raw string) {
	if raw == e.Output && e.cleanOutputFor == raw {
		return
	}
	e.Output = raw
	trimmed := strings.TrimRight(raw, "\r\n")
	if trimmed == "" {
		e.cleanOutputCache = ""
	} else {
		e.cleanOutputCache = stripANSICodes(trimmed)
	}
	e.cleanOutputFor = raw
}

func (e *ToolEntry) cleanOutputText() string {
	trimmed := strings.TrimRight(e.Output, "\r\n")
	if trimmed == "" {
		return ""
	}
	if e.cleanOutputFor == e.Output {
		return e.cleanOutputCache
	}
	e.cleanOutputCache = stripANSICodes(trimmed)
	e.cleanOutputFor = e.Output
	return e.cleanOutputCache
}

type queuedPrompt struct {
	ID     string
	Text   string
	Images []ImageAttachment
	IsBang bool
}

type incomingImagePayload struct {
	Data     string
	MimeType string
}

func isBangCommandText(text string) bool {
	return strings.HasPrefix(text, "!") && len(strings.TrimSpace(text[1:])) > 0
}

func (a *App) markBangStartingLocked() {
	a.running = true
	a.turnStart = time.Now()
	a.lastAct = Activity{State: "working"}
}

type pendingPermission struct {
	Req     acp.PermissionRequest
	ReplyCh chan acp.PermissionOutcome
}

// SubmitPromptWithImages submits a prompt alongside explicit image attachments
// (used by Retry so attached images from a failed turn are preserved).
func (a *App) SubmitPromptWithImages(raw string, extraImages []ImageAttachment) {
	if len(extraImages) > 0 {
		a.mu.Lock()
		a.pendingImages = append(a.pendingImages, extraImages...)
		a.mu.Unlock()
	}
	a.SubmitPrompt(raw)
}

// SubmitPrompt handles user submission: the 8 pure-UI local slash commands run
// immediately, `!<cmd>` executes locally when idle, prompts submitted during an
// active turn enter the queue, and all other prompts (including `/plan`, `/compact`,
// `/swarm`, `/teamwork`, `/grill-me`, `/boost`, `/goal`, and skills) pass straight
// through to `agy acp`.
func shouldPersistSubmittedPrompt(text string) bool {
	if text == "" {
		return false
	}
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return false
	}
	switch strings.ToLower(fields[0]) {
	case "/exit", "/quit":
		return false
	}
	return true
}

func (a *App) SubmitPrompt(raw string) {
	a.submitPrompt(raw, false)
}

// SubmitPromptImmediate sends a prompt immediately: when a turn or local `!`
// shell command is running, it cancels the active run and dispatches this
// prompt as soon as cancellation completes.
func (a *App) SubmitPromptImmediate(raw string) {
	a.submitPrompt(raw, true)
}

func (a *App) submitPrompt(raw string, immediate bool) {
	text := strings.TrimSpace(raw)
	shouldPersistHistory := false
	defer func() {
		if shouldPersistHistory {
			a.PersistPromptHistory(text)
		}
	}()

	a.mu.Lock()
	if text == "" && len(a.pendingImages) == 0 {
		a.mu.Unlock()
		return
	}
	a.showShortcuts = false
	if shouldPersistSubmittedPrompt(text) {
		a.composer.Remember(text)
		shouldPersistHistory = true
	}
	if strings.HasPrefix(text, "/") && a.handleLocalSlashLocked(text) {
		a.mu.Unlock()
		a.requestRedraw()
		return
	}
	if isBangCommandText(text) {
		if a.running {
			a.seqCounter++
			item := queuedPrompt{
				ID:     fmt.Sprintf("q%d", a.seqCounter),
				Text:   text,
				IsBang: true,
			}
			cl, sid, bangCancel, cancelDone, interrupt := a.enqueueWhileRunningLocked(item, immediate)
			a.mu.Unlock()
			a.requestRedraw()
			if interrupt {
				a.dispatchInterrupt(cl, sid, bangCancel, cancelDone)
			}
			return
		}
		a.markBangStartingLocked()
		a.mu.Unlock()
		a.requestRedraw()
		go a.RunBangShellCommand(text)
		return
	}
	attachedImgs := slices.Clone(a.pendingImages)
	a.pendingImages = nil
	if a.running {
		a.seqCounter++
		item := queuedPrompt{
			ID:     fmt.Sprintf("q%d", a.seqCounter),
			Text:   text,
			Images: attachedImgs,
		}
		cl, sid, bangCancel, cancelDone, interrupt := a.enqueueWhileRunningLocked(item, immediate)
		a.mu.Unlock()
		a.requestRedraw()
		if interrupt {
			a.dispatchInterrupt(cl, sid, bangCancel, cancelDone)
		}
		return
	}
	turn := a.beginUserTurnLocked(text, attachedImgs)
	a.mu.Unlock()
	a.requestRedraw()

	go a.executeTurn(turn, text, attachedImgs)
}

func (a *App) enqueueWhileRunningLocked(item queuedPrompt, immediate bool) (cl *acp.Client, sid string, bangCancel context.CancelFunc, cancelDone chan struct{}, interrupt bool) {
	if !immediate {
		a.queue = append(a.queue, item)
		return nil, "", nil, nil, false
	}
	cl, sid, bangCancel, cancelDone = a.stageUrgentPromptLocked(item)
	return cl, sid, bangCancel, cancelDone, true
}

func (a *App) stageUrgentPromptLocked(item queuedPrompt) (cl *acp.Client, sid string, bangCancel context.CancelFunc, cancelDone chan struct{}) {
	if a.urgentPrompt != nil {
		a.queue = append([]queuedPrompt{*a.urgentPrompt}, a.queue...)
	}
	a.urgentPrompt = &item
	cancelDone = make(chan struct{})
	a.urgentCancelDone = cancelDone
	cl, sid, bangCancel = a.prepareInterruptLocked()
	return cl, sid, bangCancel, cancelDone
}

func (a *App) promoteQueuedImmediateLocked() (cl *acp.Client, sid string, bangCancel context.CancelFunc, cancelDone chan struct{}, ok bool) {
	if !a.running || a.urgentPrompt != nil || len(a.queue) == 0 {
		return nil, "", nil, nil, false
	}
	item := a.queue[0]
	a.queue = a.queue[1:]
	cl, sid, bangCancel, cancelDone = a.stageUrgentPromptLocked(item)
	return cl, sid, bangCancel, cancelDone, true
}

func (a *App) prepareInterruptLocked() (*acp.Client, string, context.CancelFunc) {
	cl := a.client
	sid := a.sessionID
	bangCancel := a.localCmdCancel
	a.drainBlockedRequestsLocked(true)
	return cl, sid, bangCancel
}

func (a *App) dispatchInterrupt(cl *acp.Client, sid string, bangCancel context.CancelFunc, cancelDone chan struct{}) {
	if cancelDone != nil {
		defer close(cancelDone)
	}
	if bangCancel != nil {
		bangCancel()
		return
	}
	if cl != nil && sid != "" {
		_ = cl.Cancel(sid)
	}
}

func (a *App) beginUserTurnLocked(text string, extraImages []ImageAttachment) *ConversationTurn {
	a.seqCounter++
	id := fmt.Sprintf("t%d", a.seqCounter)
	mentions := ResolveAtMentionsInRoots(a.cwd, a.opts.AddDirs, text)
	var relFiles []string
	userImgs := slices.Clone(extraImages)
	seenImgPaths := make(map[string]bool, len(extraImages))
	for i := range userImgs {
		if userImgs[i].BlobID == "" && a.blobCache != nil && userImgs[i].Path != "" {
			userImgs[i].BlobID = a.blobCache[userImgs[i].Path]
		}
		if key := normalizeImageDedupePath(userImgs[i].Path); key != "" {
			seenImgPaths[key] = true
		}
	}
	var asyncBlobs []ImageAttachment

	for _, abs := range mentions {
		if mime := imageMimeTypeForExt(filepath.Ext(abs)); mime != "" {
			key := normalizeImageDedupePath(abs)
			if key != "" && seenImgPaths[key] {
				continue
			}
			if st, err := os.Stat(abs); err == nil && !st.IsDir() && st.Size() > 0 {
				if key != "" {
					seenImgPaths[key] = true
				}
				a.seqCounter++
				att := ImageAttachment{
					ID:       fmt.Sprintf("uimg_%d", a.seqCounter),
					Path:     abs,
					Name:     pathutil.DisplayPath(abs, a.cwd),
					MimeType: mime,
					Size:     st.Size(),
				}
				// Never decode/compress >5 MiB images under a.mu; executeTurn compresses
				// oversized @mention images once off-lock and syncs back the staged result.
				if st.Size() <= maxImageAttachBytes {
					att.Width, att.Height = sniffImageFileDimensions(abs)
					if a.blobCache != nil {
						att.BlobID = a.blobCache[abs]
					}
					if att.BlobID == "" {
						asyncBlobs = append(asyncBlobs, att)
					}
				}
				userImgs = append(userImgs, att)
				continue
			}
		}
		relFiles = append(relFiles, pathutil.DisplayPath(abs, a.cwd))
	}

	isCompact, compactNote := parseCompactPrompt(text)
	turn := &ConversationTurn{
		ID:          id,
		IsCompact:   isCompact,
		CompactNote: compactNote,
		User: &TurnItem{
			ID:        id + "_u",
			Kind:      ItemUser,
			Text:      text,
			Files:     relFiles,
			Images:    userImgs,
			StartedAt: time.Now(),
		},
	}
	a.turns = append(a.turns, turn)
	a.running = true
	a.turnStart = time.Now()
	a.lastAct = Activity{State: "working"}

	for _, img := range asyncBlobs {
		p, m := img.Path, img.MimeType
		go a.ensureImageBlobAsync(p, m, nil)
	}
	return turn
}

func (a *App) executeTurn(turn *ConversationTurn, text string, extraImages []ImageAttachment) {
	startTime := time.Now()
	cl, sid, err := a.ensureSession(a.ctx)
	if err != nil {
		a.finishTurnLocked(turn, nil, err, time.Since(startTime))
		return
	}

	a.mu.Lock()
	cwd := a.cwd
	addDirs := slices.Clone(a.opts.AddDirs)
	homeDir := a.opts.HomeDir
	brainRoots := slices.Clone(a.opts.BrainRoots)
	if turn.IsCompact {
		turn.compactPre = &compactPreSnapshot{PreUsedTokens: a.usedTokens}
	}
	a.mu.Unlock()

	if turn.IsCompact {
		if cp, ok := latestTranscriptCheckpoint(sid, homeDir, brainRoots); ok {
			a.mu.Lock()
			if turn.compactPre != nil {
				turn.compactPre.HasPreCheck = true
				turn.compactPre.PreCheckStepIdx = cp.StepIndex
			}
			a.mu.Unlock()
		}
	}

	blocks, skippedLarge, preparedImgs := buildPromptBlocksWithRoots(cwd, addDirs, text, extraImages)
	if len(preparedImgs) > 0 {
		a.applyPreparedMentionImages(turn, preparedImgs)
	}
	if len(skippedLarge) > 0 {
		a.pushToast("info", formatSkippedLargeFilesToast(skippedLarge))
	}
	res, err := cl.Prompt(a.ctx, sid, blocks)
	cl.FlushNotifications(a.ctx)
	if turn.IsCompact {
		if cp, ok := latestTranscriptCheckpoint(sid, homeDir, brainRoots); ok {
			a.mu.Lock()
			cpCopy := cp
			turn.compactPost = &cpCopy
			a.mu.Unlock()
		}
	}
	a.finishTurnLocked(turn, res, err, time.Since(startTime))
	go a.probeGitBranchAsync()
}

func (a *App) applyPreparedMentionImages(turn *ConversationTurn, prepared []preparedMentionImage) {
	if turn == nil || len(prepared) == 0 {
		return
	}
	var toUpload []preparedMentionImage
	var compressedNote string
	compressedCount := 0

	a.mu.Lock()
	updated := false
	if turn.User != nil {
		for _, p := range prepared {
			if p.Compressed {
				compressedCount++
				if compressedCount == 1 {
					compressedNote = fmt.Sprintf("Compressed %s to %d×%d (%s)", filepath.Base(p.OrigPath), p.Width, p.Height, formatByteSize(int(p.Size)))
				}
			}
			origKey := normalizeImageDedupePath(p.OrigPath)
			for i := range turn.User.Images {
				if normalizeImageDedupePath(turn.User.Images[i].Path) != origKey {
					continue
				}
				if p.Compressed {
					turn.User.Images[i].Path = p.StagedPath
					turn.User.Images[i].MimeType = p.MimeType
					turn.User.Images[i].Width = p.Width
					turn.User.Images[i].Height = p.Height
					turn.User.Images[i].Size = p.Size
					turn.User.Images[i].BlobID = ""
					if a.blobCache != nil {
						turn.User.Images[i].BlobID = a.blobCache[p.StagedPath]
					}
					if turn.User.Images[i].BlobID == "" {
						toUpload = append(toUpload, p)
					}
					updated = true
				}
				break
			}
		}
	}
	if updated {
		a.bumpViewCacheLocked()
	}
	a.mu.Unlock()

	if updated {
		a.requestRedraw()
	}
	for _, p := range toUpload {
		a.ensureImageBlobAsync(p.StagedPath, p.MimeType, p.Data)
	}
	if compressedCount == 1 && compressedNote != "" {
		a.pushToast("info", compressedNote)
	} else if compressedCount > 1 {
		a.pushToast("info", fmt.Sprintf("Compressed %d @mention images to fit 5 MB limit", compressedCount))
	}
}

func formatSkippedLargeFilesToast(paths []string) string {
	if len(paths) == 1 {
		return fmt.Sprintf("Referenced %s by path (>128 KB, skipped inline embed)", paths[0])
	}
	preview := paths
	suffix := ""
	if len(preview) > 2 {
		preview = preview[:2]
		suffix = ", …"
	}
	return fmt.Sprintf("Referenced %d large files by path (>128 KB, skipped inline embed): %s%s", len(paths), strings.Join(preview, ", "), suffix)
}

func (a *App) finishTurnLocked(turn *ConversationTurn, res *acp.PromptResult, err error, took time.Duration) {
	a.mu.Lock()
	now := time.Now()
	for _, it := range turn.Items {
		if it.Streaming {
			it.Streaming = false
			if it.EndedAt.IsZero() {
				it.EndedAt = now
			}
		}
		if it.Tool != nil && (it.Tool.Status == "in_progress" || it.Tool.Status == "running" || it.Tool.Status == "pending") {
			if err != nil {
				it.Tool.Status = "cancelled"
			} else {
				it.Tool.Status = "completed"
			}
			if !it.Tool.StartedAt.IsZero() && it.Tool.EndedAt.IsZero() {
				it.Tool.EndedAt = now
			}
		}
	}

	footer := &TurnFooter{Duration: took}
	if res != nil {
		footer.Usage = res.Usage
		if res.StopReason == "cancelled" {
			footer.Aborted = true
		} else if res.StopReason != "" && res.StopReason != "end_turn" {
			footer.Stopped = res.StopReason
		}
	}
	if err != nil {
		if errors.Is(err, context.Canceled) {
			footer.Aborted = true
		} else {
			footer.ErrorText = err.Error()
		}
	}
	turn.Footer = footer
	var compactToast string
	if turn.IsCompact {
		compactToast = a.finalizeCompactTurnLocked(turn, footer, took)
	}
	a.running = false

	if footer.ErrorText != "" {
		a.lastAct = Activity{State: "error", Msg: footer.ErrorText, Bell: true}
	} else if footer.Aborted {
		a.lastAct = Activity{State: "idle"}
	} else {
		a.lastAct = Activity{State: "done"}
	}

	// Dequeue any urgent interrupt-and-send prompt first (even when aborted),
	// but hold it back in the queue on backend errors just like normal prompts.
	nextTurn, nextItem, cancelDone := a.dequeueNextTurnLocked(footer.ErrorText == "", !footer.Aborted && footer.ErrorText == "")
	a.mu.Unlock()
	a.requestRedraw()
	if compactToast != "" {
		a.pushToast("success", compactToast)
	}

	a.launchDequeuedTurn(nextTurn, nextItem, cancelDone)
}

func (a *App) activateQueuedEntryLocked(item queuedPrompt) (*ConversationTurn, *queuedPrompt, bool) {
	if item.IsBang || (len(item.Images) == 0 && isBangCommandText(item.Text)) {
		if isBangCommandText(item.Text) {
			item.IsBang = true
			a.markBangStartingLocked()
			return nil, &item, true
		}
		return nil, nil, false
	}
	if item.Text != "" || len(item.Images) > 0 {
		turn := a.beginUserTurnLocked(item.Text, item.Images)
		return turn, &item, true
	}
	return nil, nil, false
}

func (a *App) dequeueNextTurnLocked(allowUrgent, allowNormalQueue bool) (*ConversationTurn, *queuedPrompt, chan struct{}) {
	if a.urgentPrompt != nil {
		item := *a.urgentPrompt
		a.urgentPrompt = nil
		cancelDone := a.urgentCancelDone
		a.urgentCancelDone = nil
		if !allowUrgent {
			a.queue = append([]queuedPrompt{item}, a.queue...)
			return nil, nil, nil
		}
		if turn, started, ok := a.activateQueuedEntryLocked(item); ok {
			return turn, started, cancelDone
		}
		if !allowNormalQueue {
			return nil, nil, cancelDone
		}
		nextTurn, nextItem := a.dequeueNextEntryLocked()
		return nextTurn, nextItem, cancelDone
	}
	if !allowNormalQueue {
		return nil, nil, nil
	}
	nextTurn, nextItem := a.dequeueNextEntryLocked()
	return nextTurn, nextItem, nil
}

func (a *App) launchDequeuedTurn(nextTurn *ConversationTurn, nextItem *queuedPrompt, cancelDone chan struct{}) {
	if nextItem == nil {
		return
	}
	go func() {
		if cancelDone != nil {
			<-cancelDone
		}
		if nextItem.IsBang {
			a.RunBangShellCommand(nextItem.Text)
		} else if nextTurn != nil {
			a.executeTurn(nextTurn, nextItem.Text, nextItem.Images)
		}
	}()
}

func (a *App) dequeueNextEntryLocked() (*ConversationTurn, *queuedPrompt) {
	for len(a.queue) > 0 {
		item := a.queue[0]
		a.queue = a.queue[1:]
		if turn, started, ok := a.activateQueuedEntryLocked(item); ok {
			return turn, started
		}
	}
	return nil, nil
}

// Interrupt cancels the currently running turn or `!<cmd>` shell command.
func (a *App) Interrupt() {
	a.mu.Lock()
	cl := a.client
	sid := a.sessionID
	running := a.running
	bangCancel := a.localCmdCancel
	a.urgentPrompt = nil
	a.urgentCancelDone = nil
	hadBlocked := len(a.permQueue) > 0 || len(a.elicQueue) > 0
	a.drainBlockedRequestsLocked(true)
	if hadBlocked {
		a.forceFocus = true
	}
	a.mu.Unlock()

	if bangCancel != nil {
		bangCancel()
	} else if running && cl != nil && sid != "" {
		_ = cl.Cancel(sid)
	}
	a.requestRedraw()
	if hadBlocked {
		a.focusComposer()
	}
}

func (a *App) drainBlockedRequestsLocked(cancelled bool) {
	for _, p := range a.permQueue {
		select {
		case p.ReplyCh <- acp.PermissionOutcome{Outcome: "cancelled"}:
		default:
		}
	}
	a.permQueue = nil
	for _, el := range a.elicQueue {
		act := "decline"
		if cancelled {
			act = "cancel"
		}
		select {
		case el.ReplyCh <- acp.ElicitationResponse{Action: act}:
		default:
		}
	}
	a.elicQueue = nil
}

func (a *App) onSessionUpdate(upd acp.SessionUpdate) {
	a.mu.Lock()
	defer func() {
		a.mu.Unlock()
		a.requestRedraw()
	}()

	if a.sessionID != "" && upd.SessionID != "" && upd.SessionID != a.sessionID {
		return
	}

	now := time.Now()
	switch upd.Kind {
	case acp.UpdateAvailableCommands:
		a.commands = slices.Clone(upd.AvailableCommands)
		if a.completion.Open() && a.completion.Kind == "command" {
			a.refreshCompletionLocked(false)
		}

	case acp.UpdateConfigOptions:
		if a.creatingSession {
			return
		}
		a.updateConfigOptionsLocked(upd.ConfigOptions)

	case acp.UpdateCurrentMode:
		if a.creatingSession {
			return
		}
		if upd.CurrentModeID != "" {
			a.modeValue = upd.CurrentModeID
			a.modeLabel = a.lookupModeDisplayNameLocked(upd.CurrentModeID)
			for i := range a.configOpts {
				if strings.EqualFold(a.configOpts[i].ID, "mode") {
					a.configOpts[i].CurrentValue = upd.CurrentModeID
					break
				}
			}
		}

	case acp.UpdateSessionInfo:
		if upd.Title != "" {
			a.sessionName = upd.Title
			if tty := a.tty; tty != nil {
				title := upd.Title
				go tty.SetTitle("Antigravity · " + title)
			}
		}

	case acp.UpdateUsage:
		if upd.UsedTokens > 0 {
			a.usedTokens = upd.UsedTokens
			a.compactedPendingUsage = false
		}
		if upd.ContextSize > 0 {
			a.contextWindow = upd.ContextSize
		}

	case acp.UpdatePlan:
		a.plan = slices.Clone(upd.Plan)

	case acp.UpdateUserMessageChunk:
		imgs := incomingImagesFromUpdate(upd)
		if upd.Text == "" && len(imgs) == 0 {
			return
		}
		var targetUser *TurnItem
		if a.replaying && len(a.turns) > 0 {
			last := a.turns[len(a.turns)-1]
			if len(last.Items) == 0 && last.User != nil {
				isCompact, compactNote := parseCompactPrompt(last.User.Text)
				if isCompact && compactNote == "" && upd.Text != "" && !strings.HasPrefix(upd.Text, " ") && !strings.HasPrefix(upd.Text, "\t") {
					last.IsCompact = true
					a.appendReplayCompactNoticeLocked(last)
				} else {
					targetUser = last.User
				}
			}
		}
		if targetUser == nil {
			a.seqCounter++
			tid := fmt.Sprintf("t%d", a.seqCounter)
			var started time.Time
			if !a.replaying {
				started = now
			}
			targetUser = &TurnItem{
				ID:        tid + "_u",
				Kind:      ItemUser,
				StartedAt: started,
			}
			a.turns = append(a.turns, &ConversationTurn{
				ID:   tid,
				User: targetUser,
			})
		}
		if upd.Text != "" {
			targetUser.Text += upd.Text
		}
		if len(imgs) > 0 {
			a.attachIncomingImagesLocked(&targetUser.Images, "himg", imgs, nil)
		}

	case acp.UpdateAgentThoughtChunk:
		if upd.Text == "" {
			return
		}
		turn := a.currentTurnLocked()
		if n := len(turn.Items); n > 0 && turn.Items[n-1].Kind == ItemThought && (turn.Items[n-1].Streaming || a.replaying) {
			turn.Items[n-1].Text += upd.Text
			return
		}
		a.closeStreamingItemsLocked(turn, now)
		a.seqCounter++
		var started time.Time
		if !a.replaying {
			started = now
		}
		turn.Items = append(turn.Items, &TurnItem{
			ID:        fmt.Sprintf("th%d", a.seqCounter),
			Kind:      ItemThought,
			Text:      upd.Text,
			Streaming: !a.replaying,
			StartedAt: started,
		})

	case acp.UpdateAgentMessageChunk:
		imgs := incomingImagesFromUpdate(upd)
		if upd.Text == "" && len(imgs) == 0 {
			return
		}
		turn := a.currentTurnLocked()
		var msgItem *TurnItem
		if n := len(turn.Items); n > 0 && turn.Items[n-1].Kind == ItemMessage && (turn.Items[n-1].Streaming || a.replaying) {
			msgItem = turn.Items[n-1]
		} else {
			a.closeStreamingItemsLocked(turn, now)
			a.seqCounter++
			var started time.Time
			if !a.replaying {
				started = now
			}
			msgItem = &TurnItem{
				ID:        fmt.Sprintf("msg%d", a.seqCounter),
				Kind:      ItemMessage,
				Streaming: !a.replaying,
				StartedAt: started,
			}
			turn.Items = append(turn.Items, msgItem)
		}
		if upd.Text != "" {
			msgItem.Text += upd.Text
		}
		if len(imgs) > 0 {
			a.attachIncomingImagesLocked(&msgItem.Images, "aimg", imgs, nil)
		}

	case acp.UpdateToolCall, acp.UpdateToolCallUpdate:
		if upd.ToolCall == nil {
			return
		}
		a.upsertToolCallLocked(*upd.ToolCall, now)
	}
}

func (a *App) currentTurnLocked() *ConversationTurn {
	if len(a.turns) == 0 {
		a.seqCounter++
		tid := fmt.Sprintf("t%d", a.seqCounter)
		t := &ConversationTurn{ID: tid}
		a.turns = append(a.turns, t)
	}
	return a.turns[len(a.turns)-1]
}

func (a *App) closeStreamingItemsLocked(turn *ConversationTurn, now time.Time) {
	for _, it := range turn.Items {
		if it.Streaming {
			it.Streaming = false
			if !a.replaying && !it.StartedAt.IsZero() && it.EndedAt.IsZero() {
				it.EndedAt = now
			}
		}
	}
}

func (a *App) finalizeReplayedTurnsLocked() []string {
	now := time.Now()
	replayedPrompts := make([]string, 0, len(a.turns))
	for _, t := range a.turns {
		a.closeStreamingItemsLocked(t, now)
		if t.User != nil {
			isCompact, compactNote := parseCompactPrompt(t.User.Text)
			bareCompact := isCompact && compactNote == ""
			if len(t.Items) == 0 && bareCompact {
				t.IsCompact = true
				a.appendReplayCompactNoticeLocked(t)
			}
			if !t.IsCompact && !bareCompact {
				if text := strings.TrimSpace(t.User.Text); text != "" && shouldPersistSubmittedPrompt(text) {
					replayedPrompts = append(replayedPrompts, text)
				}
			}
		}
	}
	if len(replayedPrompts) == 0 {
		return nil
	}
	a.composer.PrependHistory(replayedPrompts)
	return replayedPrompts
}

func (a *App) appendReplayCompactNoticeLocked(turn *ConversationTurn) {
	if turn == nil {
		return
	}
	a.seqCounter++
	id := fmt.Sprintf("notice%d", a.seqCounter)
	turn.Items = append(turn.Items, &TurnItem{
		ID:     id,
		Kind:   ItemNotice,
		Notice: buildCompactedNoticeElement(id, compactOutcome{Replayed: true}),
	})
}

func (a *App) finalizeCompactTurnLocked(turn *ConversationTurn, footer *TurnFooter, took time.Duration) string {
	if turn == nil || footer == nil {
		return ""
	}
	pre := turn.compactPre
	post := turn.compactPost
	newCheckpoint := post != nil && (pre == nil || !pre.HasPreCheck || post.StepIndex > pre.PreCheckStepIdx)

	if footer.ErrorText != "" {
		if pre != nil {
			a.usedTokens = pre.PreUsedTokens
		}
		return ""
	}
	if footer.Aborted {
		if pre != nil {
			a.usedTokens = pre.PreUsedTokens
		}
		a.seqCounter++
		id := fmt.Sprintf("notice%d", a.seqCounter)
		turn.Items = append(turn.Items, &TurnItem{
			ID:     id,
			Kind:   ItemNotice,
			Notice: buildCompactedNoticeElement(id, compactOutcome{Cancelled: true}),
		})
		return ""
	}

	hasAssistantOutput := false
	for _, it := range turn.Items {
		if it != nil && it.Kind != ItemNotice {
			hasAssistantOutput = true
			break
		}
	}

	outcome := compactOutcome{Duration: took}
	if pre != nil && pre.PreUsedTokens > 0 {
		outcome.BeforeTokens = pre.PreUsedTokens
	}
	if newCheckpoint {
		outcome.StepsSummarized = post.StepIndex
		outcome.SummaryTokens = post.OutputTokens
		if outcome.BeforeTokens == 0 {
			outcome.BeforeTokens = post.InputTokens + post.CacheReadTokens
		}
	}

	// Bare `/compact` normally finishes with zero assistant message chunks and a
	// `usage_update` for the compaction LLM call itself. Clear the stale
	// pre-compaction context meter and render an inline checkpoint confirmation.
	if turn.CompactNote == "" {
		if !hasAssistantOutput || newCheckpoint {
			a.usedTokens = 0
			a.compactedPendingUsage = true
			a.seqCounter++
			id := fmt.Sprintf("notice%d", a.seqCounter)
			turn.Items = append(turn.Items, &TurnItem{
				ID:     id,
				Kind:   ItemNotice,
				Notice: buildCompactedNoticeElement(id, outcome),
			})
			return "Conversation compacted"
		}
		return ""
	}

	// `/compact <message>` compacts first and then streams a follow-up answer
	// whose final `usage_update` carries the post-compaction token count.
	if newCheckpoint && hasAssistantOutput {
		outcome.AfterTokens = a.usedTokens
		a.seqCounter++
		id := fmt.Sprintf("notice%d", a.seqCounter)
		noticeItem := &TurnItem{
			ID:     id,
			Kind:   ItemNotice,
			Notice: buildCompactedNoticeElement(id, outcome),
		}
		turn.Items = append([]*TurnItem{noticeItem}, turn.Items...)
		return "Conversation compacted"
	}
	if !hasAssistantOutput {
		a.usedTokens = 0
		a.compactedPendingUsage = true
		a.seqCounter++
		id := fmt.Sprintf("notice%d", a.seqCounter)
		turn.Items = append(turn.Items, &TurnItem{
			ID:     id,
			Kind:   ItemNotice,
			Notice: buildCompactedNoticeElement(id, outcome),
		})
		return "Conversation compacted"
	}
	return ""
}

func incomingImagesFromUpdate(upd acp.SessionUpdate) []incomingImagePayload {
	if len(upd.Images) > 0 {
		out := make([]incomingImagePayload, 0, len(upd.Images))
		for _, img := range upd.Images {
			if strings.TrimSpace(img.Data) == "" {
				continue
			}
			out = append(out, incomingImagePayload{
				Data:     img.Data,
				MimeType: img.MimeType,
			})
		}
		if len(out) > 0 {
			return out
		}
	}
	if strings.TrimSpace(upd.ImageData) == "" {
		return nil
	}
	return []incomingImagePayload{{
		Data:     upd.ImageData,
		MimeType: upd.ImageMime,
	}}
}

func incomingImagesFromToolCall(tc acp.ToolCallPayload) []incomingImagePayload {
	imgs := tc.ExtractImages()
	if len(imgs) == 0 {
		return nil
	}
	out := make([]incomingImagePayload, 0, len(imgs))
	for _, img := range imgs {
		if strings.TrimSpace(img.Data) == "" {
			continue
		}
		out = append(out, incomingImagePayload{
			Data:     img.Data,
			MimeType: img.MimeType,
		})
	}
	return out
}

// attachIncomingImagesLocked decodes, stages, deduplicates (when dedupe != nil),
// and queues Tern blob uploads for incoming base64 image payloads. Caller must hold a.mu.
func (a *App) attachIncomingImagesLocked(dst *[]ImageAttachment, prefix string, payloads []incomingImagePayload, dedupe map[string]bool) int {
	if dst == nil || len(payloads) == 0 {
		return 0
	}
	added := 0
	for _, p := range payloads {
		rawB64 := strings.TrimSpace(p.Data)
		if rawB64 == "" {
			continue
		}
		origMime := firstNonEmptyStr(strings.TrimSpace(p.MimeType), "image/png")
		var key string
		if dedupe != nil {
			sum := sha256.Sum256([]byte(origMime + "\x00" + rawB64))
			key = hex.EncodeToString(sum[:])
			if dedupe[key] {
				continue
			}
		}
		decoded, err := base64.StdEncoding.DecodeString(rawB64)
		if err != nil {
			decoded, err = base64.RawStdEncoding.DecodeString(rawB64)
		}
		if err != nil || len(decoded) == 0 {
			continue
		}
		imgData, finalMime, _, _, _, compErr := compressImageToLimit(decoded, origMime, maxImageAttachBytes)
		if compErr != nil {
			continue
		}
		staged, _, sErr := stageClipboardFile(prefix, extForImageMime(finalMime), imgData)
		if sErr != nil {
			continue
		}
		a.seqCounter++
		att := newImageAttachment(
			fmt.Sprintf("%s_%d", prefix, a.seqCounter),
			staged,
			fmt.Sprintf("Image #%d", len(*dst)+1),
			finalMime,
			imgData,
		)
		if a.blobCache != nil {
			att.BlobID = a.blobCache[staged]
		}
		*dst = append(*dst, att)
		if dedupe != nil && key != "" {
			dedupe[key] = true
		}
		go a.ensureImageBlobAsync(staged, finalMime, imgData)
		added++
	}
	if added > 0 {
		a.bumpViewCacheLocked()
	}
	return added
}

func (a *App) upsertToolCallLocked(tc acp.ToolCallPayload, now time.Time) {
	turn := a.currentTurnLocked()
	a.closeStreamingItemsLocked(turn, now)

	id := tc.ToolCallID
	if id == "" {
		a.seqCounter++
		id = fmt.Sprintf("call_%d", a.seqCounter)
	}

	item, exists := a.toolIndex[id]
	if !exists {
		var queuedAt time.Time
		if !a.replaying {
			queuedAt = now
		}
		entry := &ToolEntry{
			ID:       id,
			QueuedAt: queuedAt,
		}
		item = &TurnItem{
			ID:        "tc_" + sanitizeKey(id),
			Kind:      ItemTool,
			Tool:      entry,
			StartedAt: queuedAt,
		}
		a.toolIndex[id] = item
		turn.Items = append(turn.Items, item)
	}

	e := item.Tool
	if tc.Name != "" {
		e.Name = tc.Name
	}
	if tc.Kind != "" {
		e.Kind = tc.Kind
	}
	if tc.Title != "" {
		e.Title = tc.Title
	}
	if tc.Status != "" {
		e.Status = tc.Status
		if !a.replaying {
			switch tc.Status {
			case "in_progress", "running":
				if e.StartedAt.IsZero() {
					e.StartedAt = now
					item.StartedAt = now
				}
			case "ask":
				e.StartedAt = time.Time{}
			case "completed", "done", "failed", "error", "cancelled":
				if e.EndedAt.IsZero() {
					if e.StartedAt.IsZero() && exists && !e.QueuedAt.IsZero() && tc.Status != "cancelled" {
						start := e.QueuedAt
						for _, prev := range turn.Items {
							if prev == item {
								break
							}
							if prev.Tool != nil && !prev.Tool.EndedAt.IsZero() && prev.Tool.EndedAt.After(start) && !prev.Tool.EndedAt.After(now) {
								start = prev.Tool.EndedAt
							}
						}
						e.StartedAt = start
						item.StartedAt = start
					}
					if !e.StartedAt.IsZero() {
						e.EndedAt = now
						item.EndedAt = now
					}
				}
			}
		}
	}

	populateToolPresentation(e, tc, a.cwd)
	if toolImgs := incomingImagesFromToolCall(tc); len(toolImgs) > 0 {
		if e.seenImageKeys == nil {
			e.seenImageKeys = make(map[string]bool)
		}
		a.attachIncomingImagesLocked(&e.Images, "timg", toolImgs, e.seenImageKeys)
	}
	if strings.EqualFold(e.Name, "swarm") {
		a.swarm.ObserveToolCall(tc.Args)
		if effSID := a.swarm.EffectiveSessionID(a.sessionID); effSID != "" {
			a.swarm.SyncFromDiskWithWorkspace(effSID, a.opts.HomeDir, a.opts.BrainRoots, a.cwd)
		}
	}
	if e.IsSubagent {
		item.Kind = ItemSubagent
	}
	if !a.replaying {
		a.promoteLeadingPendingToolLocked(turn, now)
	}
}

// promoteLeadingPendingToolLocked starts the execution clock on the first active
// `"pending"` tool in `turn` when no earlier tool is running or waiting on user approval.
func (a *App) promoteLeadingPendingToolLocked(turn *ConversationTurn, now time.Time) {
	if turn == nil || len(a.permQueue) > 0 || len(a.elicQueue) > 0 {
		return
	}
	for _, it := range turn.Items {
		if it.Tool == nil {
			continue
		}
		switch it.Tool.Status {
		case "in_progress", "running", "ask":
			return
		case "pending", "":
			if it.Tool.StartedAt.IsZero() {
				it.Tool.StartedAt = now
				it.StartedAt = now
			}
			return
		}
	}
}

func populateToolPresentation(e *ToolEntry, tc acp.ToolCallPayload, cwd string) {
	lowerName := strings.ToLower(e.Name)
	switch lowerName {
	case "swarm":
		e.IsSubagent = true
		act, _ := stringArg(tc.Args, "action")
		nm, _ := stringArg(tc.Args, "name")
		ttl, _ := stringArg(tc.Args, "title")
		brief, _ := stringArg(tc.Args, "brief")
		if mdl, ok := stringArg(tc.Args, "model"); ok {
			e.SubagentModel = mdl
		}
		if ws, ok := stringArg(tc.Args, "workspace"); ok {
			e.SubagentWorkspace = ws
		}
		e.SubagentType = firstNonEmptyStr(act, "swarm")
		switch strings.ToLower(act) {
		case "title":
			e.SubagentRole = "Swarm"
			e.SubagentTask = "Named swarm: " + ttl
		case "add":
			targets := expandSwarmTargetNames(firstNonEmptyStr(nm, "worker"), tc.Args)
			e.SubagentRole = "@" + strings.Join(targets, ", @")
			e.SubagentTask = truncateSingleLine(brief, 100)
		case "kill":
			e.SubagentRole = "@" + firstNonEmptyStr(nm, "worker")
			e.SubagentTask = "Retired worker from swarm"
		case "model":
			e.SubagentRole = "@" + firstNonEmptyStr(nm, "worker")
			e.SubagentTask = "Switched model to " + e.SubagentModel
		default:
			e.SubagentRole = "Swarm"
			e.SubagentTask = firstNonEmptyStr(act, e.Title)
		}

	case "ask_question", "default_api:ask_question":
		e.IsQuestion = true
		e.QuestionPrompts = extractQuestionPromptsFromArgs(tc.Args)
		if len(e.QuestionPrompts) > 0 {
			e.Target = e.QuestionPrompts[0]
			e.TargetKind = ui.TargetText
		}

	case "invoke_subagent", "run_workflow":
		e.IsSubagent = true
		if role, ok := stringArg(tc.Args, "Role", "name", "Description"); ok {
			e.SubagentRole = role
		}
		if typ, ok := stringArg(tc.Args, "TypeName", "action"); ok {
			e.SubagentType = typ
		}
		if prompt, ok := stringArg(tc.Args, "Prompt", "brief", "title"); ok {
			e.SubagentTask = truncateSingleLine(prompt, 100)
		}
		if mdl, ok := stringArg(tc.Args, "Model", "model"); ok && !strings.EqualFold(mdl, "inherit") {
			e.SubagentModel = mdl
		}
		if ws, ok := stringArg(tc.Args, "Workspace", "workspace"); ok {
			e.SubagentWorkspace = ws
		}
	}

	if cmdStr, ok := stringArg(tc.Args, "CommandLine", "command"); ok && cmdStr != "" {
		e.Command = cmdStr
		e.Target = cmdStr
		e.TargetKind = ui.TargetCommand
	} else if len(tc.Locations) > 0 && tc.Locations[0].Path != "" {
		disp := pathutil.DisplayPath(tc.Locations[0].Path, cwd)
		if tc.Locations[0].Line > 0 {
			disp = fmt.Sprintf("%s:%d", disp, tc.Locations[0].Line)
		}
		e.Target = disp
		e.TargetKind = ui.TargetPath
	} else if pathArg, ok := stringArg(tc.Args, "Path", "TargetFile", "SearchPath", "DirectoryPath"); ok && pathArg != "" {
		e.Target = pathutil.DisplayPath(pathArg, cwd)
		e.TargetKind = ui.TargetPath
	} else if qArg, ok := stringArg(tc.Args, "Query", "query", "Pattern"); ok && qArg != "" {
		e.Target = qArg
		e.TargetKind = ui.TargetQuery
	} else if e.Title != "" && e.Target == "" {
		e.Target = e.Title
		e.TargetKind = ui.TargetText
	}

	if code, ok := tc.ExtractExitCode(); ok {
		e.ExitCode = &code
	}
	if out := tc.ExtractOutputText(); out != "" {
		e.setOutput(out)
	}

	hintLine := 0
	if len(tc.Locations) > 0 && tc.Locations[0].Line > 0 {
		hintLine = tc.Locations[0].Line
	}

	var sigBuilder strings.Builder
	hasDiffContent := false
	for _, c := range tc.Content {
		if c.Type == "diff" {
			hasDiffContent = true
			fmt.Fprintf(&sigBuilder, "%s:%d:%d:%d;", c.Path, hintLine, len(c.OldText), len(c.NewText))
			if len(c.NewText) > 0 {
				sigBuilder.WriteString(c.NewText[:min(64, len(c.NewText))])
			}
		}
	}
	if hasDiffContent {
		sig := sigBuilder.String()
		if sig != e.diffSig || len(e.Diffs) == 0 {
			var diffs []DiffBlock
			for _, c := range tc.Content {
				if c.Type == "diff" {
					disp := pathutil.DisplayPath(c.Path, cwd)
					diskText := readDiskSnippetSource(c.Path, cwd)
					baseLine := acp.ResolveSnippetBaseLine(diskText, c.OldText, c.NewText, hintLine)
					res := acp.ComputeDiff(disp, c.OldText, c.NewText, baseLine)
					if res.Unified != "" || len(res.Hunks) > 0 {
						uiHunks := make([]ui.Hunk, 0, len(res.Hunks))
						for _, hk := range res.Hunks {
							osLine := hk.OldStart
							nsLine := hk.NewStart
							uiHunks = append(uiHunks, ui.Hunk{
								OldStart: &osLine,
								NewStart: &nsLine,
								Lines:    hk.Lines,
							})
						}
						diffs = append(diffs, DiffBlock{
							Path:    disp,
							Unified: res.Unified,
							Hunks:   uiHunks,
							Added:   res.Added,
							Deleted: res.Deleted,
						})
					}
				}
			}
			if len(diffs) > 0 {
				e.Diffs = diffs
				e.diffSig = sig
			}
		}
	}
}

func (a *App) onPermissionRequest(ctx context.Context, req acp.PermissionRequest) (acp.PermissionOutcome, error) {
	if a.opts.SkipPermissions {
		return acp.PermissionOutcome{
			Outcome:  "selected",
			OptionID: req.SelectOptionID(true, false),
		}, nil
	}

	a.mu.Lock()
	a.closeTransientPanelsLocked()
	if req.ToolCall.ToolCallID == "" {
		if req.RequestID != "" {
			req.ToolCall.ToolCallID = "perm_" + sanitizeKey(req.RequestID)
		} else {
			a.seqCounter++
			req.ToolCall.ToolCallID = fmt.Sprintf("perm_%d", a.seqCounter)
		}
	}
	p := &pendingPermission{
		Req:     req,
		ReplyCh: make(chan acp.PermissionOutcome, 1),
	}
	a.permQueue = append(a.permQueue, p)
	a.upsertToolCallLocked(req.ToolCall, time.Now())
	if it, ok := a.toolIndex[req.ToolCall.ToolCallID]; ok && it.Tool != nil {
		// Ensure even a subagent/tool requesting approval renders as a `ui.Tool`
		// with native `ToolAsk` while pending approval.
		it.Tool.Status = "ask"
		it.Tool.StartedAt = time.Time{}
		if len(a.turns) > 0 {
			lastTurn := a.turns[len(a.turns)-1]
			a.pendingRevealID = fmt.Sprintf("main.%s_r.%s", lastTurn.ID, it.ID)
		}
	}
	a.bumpViewCacheLocked()
	a.mu.Unlock()
	a.requestRedraw()

	select {
	case out := <-p.ReplyCh:
		return out, nil
	case <-ctx.Done():
		a.removePendingPermission(p)
		return acp.PermissionOutcome{Outcome: "cancelled"}, ctx.Err()
	}
}

func (a *App) removePendingPermission(target *pendingPermission) {
	a.mu.Lock()
	wasEmpty := len(a.permQueue) == 0
	if idx := slices.Index(a.permQueue, target); idx >= 0 {
		a.permQueue = slices.Delete(a.permQueue, idx, idx+1)
	}
	nowEmpty := !wasEmpty && len(a.permQueue) == 0
	if nowEmpty {
		a.forceFocus = true
	}
	a.mu.Unlock()
	if nowEmpty {
		a.requestRedraw()
		a.focusComposer()
	}
}

func (a *App) resolvePermissionLocked(allow bool, always bool, cancelTurn bool) {
	if len(a.permQueue) == 0 {
		return
	}
	front := a.permQueue[0]
	a.permQueue = a.permQueue[1:]

	var outcome acp.PermissionOutcome
	var badge ui.Approval
	if cancelTurn {
		outcome = acp.PermissionOutcome{Outcome: "cancelled"}
		badge = ui.Denied
	} else {
		outcome = acp.PermissionOutcome{
			Outcome:  "selected",
			OptionID: front.Req.SelectOptionID(allow, always),
		}
		switch {
		case !allow:
			badge = ui.Denied
		case always:
			badge = ui.ApprovedAlways
		default:
			badge = ui.ApprovedOnce
		}
	}

	if tcID := front.Req.ToolCall.ToolCallID; tcID != "" {
		if it, ok := a.toolIndex[tcID]; ok && it.Tool != nil {
			it.Tool.Approved = badge
			if allow && !cancelTurn {
				now := time.Now()
				it.Tool.Status = "in_progress"
				it.Tool.StartedAt = now
				it.StartedAt = now
			} else {
				it.Tool.Status = "cancelled"
				it.Tool.StartedAt = time.Time{}
				it.Tool.EndedAt = time.Time{}
			}
		}
	}

	select {
	case front.ReplyCh <- outcome:
	default:
	}
	if len(a.permQueue) == 0 {
		a.forceFocus = true
	}
	a.bumpViewCacheLocked()
}

func expandSwarmTargetNames(base string, args map[string]any) []string {
	if rawTasks, ok := args["tasks"].([]any); ok && len(rawTasks) > 1 {
		out := make([]string, len(rawTasks))
		for i := range rawTasks {
			out[i] = fmt.Sprintf("%s-%d", base, i+1)
		}
		return out
	}
	if nFloat, ok := args["n"].(float64); ok && int(nFloat) > 1 {
		cnt := int(nFloat)
		out := make([]string, cnt)
		for i := range cnt {
			out[i] = fmt.Sprintf("%s-%d", base, i+1)
		}
		return out
	}
	return []string{base}
}

func classifyOrchestrationBadges(role, agentType, workspaceMode string) []string {
	var out []string
	lower := strings.ToLower(role + " " + agentType)
	switch {
	case strings.Contains(lower, "sentinel"):
		out = append(out, "sentinel")
	case strings.Contains(lower, "orchestrator"):
		out = append(out, "orchestrator")
	case strings.Contains(lower, "challenger") || strings.Contains(lower, "critic"):
		out = append(out, "critic")
	case strings.Contains(lower, "auditor") || strings.Contains(lower, "verifier"):
		out = append(out, "verifier")
	case strings.EqualFold(agentType, "run_workflow"):
		out = append(out, "workflow")
	}
	if workspaceMode != "" && workspaceMode != "inherit" {
		out = append(out, "ws:"+workspaceMode)
	}
	return out
}

func compactSubagentModelBadge(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	base, _ := acp.SplitModelLabel(s)
	s = firstNonEmptyStr(base, s)
	for _, pfx := range []string{"Claude ", "Gemini ", "OpenAI "} {
		if strings.HasPrefix(s, pfx) && len(s) > len(pfx) {
			return strings.TrimSpace(s[len(pfx):])
		}
	}
	return s
}

func readDiskSnippetSource(rawPath, cwd string) string {
	norm := pathutil.NormalizeACPPath(rawPath)
	if norm == "" {
		return ""
	}
	if !filepath.IsAbs(norm) && cwd != "" {
		norm = filepath.Join(cwd, norm)
	}
	info, err := os.Stat(norm)
	if err != nil || info.IsDir() || info.Size() > 2*1024*1024 {
		return ""
	}
	data, err := os.ReadFile(norm)
	if err != nil {
		return ""
	}
	return string(data)
}

func extractQuestionPromptsFromArgs(args map[string]any) []string {
	rawQs, ok := args["questions"]
	if !ok {
		return nil
	}
	list, ok := rawQs.([]any)
	if !ok {
		return nil
	}
	var prompts []string
	for _, elem := range list {
		if m, ok := elem.(map[string]any); ok {
			if q, ok := m["question"].(string); ok && strings.TrimSpace(q) != "" {
				prompts = append(prompts, strings.TrimSpace(q))
			}
		}
	}
	return prompts
}

func stringArg(args map[string]any, keys ...string) (string, bool) {
	for _, k := range keys {
		if v, ok := args[k]; ok {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				return s, true
			}
		}
	}
	return "", false
}
