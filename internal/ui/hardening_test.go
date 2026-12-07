package ui

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/XYZ1024-alt/tern-agy/internal/acp"
	"github.com/stencil-hq/tern-sdk/go/tern"
	ternui "github.com/stencil-hq/tern-sdk/go/tern/ui"
)

func TestResolveAtMentionsBlocksTraversalAbsoluteAndSymlinkEscape(t *testing.T) {
	base := t.TempDir()
	ws := filepath.Join(base, "ws")
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	insideFile := filepath.Join(ws, "main.go")
	secretFile := filepath.Join(outside, "secret.env")
	if err := os.WriteFile(insideFile, []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secretFile, []byte("TOKEN=123\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Symlink(secretFile, filepath.Join(ws, "escape.env"))

	got := ResolveAtMentions(ws, "check @main.go and @../outside/secret.env and @escape.env and @"+secretFile)
	if len(got) != 1 || filepath.Base(got[0]) != "main.go" {
		t.Fatalf("ResolveAtMentions returned %v, want only main.go", got)
	}
}

func TestMacOSCmdKeybindingsAndAltGuard(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	app := NewApp(ctx, Options{
		Cwd:     t.TempDir(),
		HomeDir: t.TempDir(),
		StartBackend: func(context.Context, acp.Config) (*acp.Client, error) {
			return nil, context.Canceled
		},
	})
	defer app.Shutdown()

	// 1. Multi-line composer macOS Cmd shortcuts + Alt text guard.
	app.composer.Set("hello world")
	_ = app.HandleKey(tern.Key{Name: "left", Meta: true})
	if app.composer.cursor != 0 {
		t.Fatalf("composer meta+left cursor = %d, want 0", app.composer.cursor)
	}
	_ = app.HandleKey(tern.Key{Name: "right", Meta: true})
	if app.composer.cursor != len([]rune("hello world")) {
		t.Fatalf("composer meta+right cursor = %d, want end", app.composer.cursor)
	}
	_ = app.HandleKey(tern.Key{Name: "b", Alt: true})
	if app.composer.cursor != 6 {
		t.Fatalf("composer alt+b cursor = %d, want 6", app.composer.cursor)
	}
	_ = app.HandleKey(tern.Key{Name: "backspace", Meta: true})
	if got := app.composer.String(); got != "world" {
		t.Fatalf("composer meta+backspace text = %q, want %q", got, "world")
	}
	_ = app.HandleKey(tern.Key{Name: "z", Meta: true})
	if got := app.composer.String(); got != "hello world" {
		t.Fatalf("composer meta+z undo text = %q, want %q", got, "hello world")
	}
	_ = app.HandleKey(tern.Key{Name: "z", Meta: true, Shift: true})
	if got := app.composer.String(); got != "world" {
		t.Fatalf("composer shift+meta+z redo text = %q, want %q", got, "world")
	}
	_ = app.HandleKey(tern.Key{Text: "ß", Alt: true})
	if got := app.composer.String(); got != "world" {
		t.Fatalf("alt text leaked into composer: %q", got)
	}

	// 2. Single-line elicitation macOS Cmd shortcuts + Alt text guard.
	es := newElicitationSession(acp.ElicitationRequest{
		RequestID: "el-1",
		Message:   "Enter token",
	})
	es.DraftBuf.Set("alpha beta")
	es.HandleKey(tern.Key{Name: "left", Meta: true})
	if es.DraftBuf.cursor != 0 {
		t.Fatalf("elicitation meta+left cursor = %d, want 0", es.DraftBuf.cursor)
	}
	es.HandleKey(tern.Key{Name: "right", Meta: true})
	if es.DraftBuf.cursor != len([]rune("alpha beta")) {
		t.Fatalf("elicitation meta+right cursor = %d, want end", es.DraftBuf.cursor)
	}
	es.HandleKey(tern.Key{Name: "b", Alt: true})
	if es.DraftBuf.cursor != 6 {
		t.Fatalf("elicitation alt+b cursor = %d, want 6", es.DraftBuf.cursor)
	}
	es.HandleKey(tern.Key{Name: "backspace", Meta: true})
	if got := es.DraftBuf.String(); got != "beta" {
		t.Fatalf("elicitation meta+backspace text = %q, want %q", got, "beta")
	}
	es.HandleKey(tern.Key{Name: "z", Meta: true})
	if got := es.DraftBuf.String(); got != "alpha beta" {
		t.Fatalf("elicitation meta+z undo text = %q, want %q", got, "alpha beta")
	}
	es.HandleKey(tern.Key{Name: "z", Meta: true, Shift: true})
	if got := es.DraftBuf.String(); got != "beta" {
		t.Fatalf("elicitation shift+meta+z redo text = %q, want %q", got, "beta")
	}
	es.HandleKey(tern.Key{Text: "ß", Alt: true})
	if got := es.DraftBuf.String(); got != "beta" {
		t.Fatalf("alt text leaked into elicitation input: %q", got)
	}
}

func TestPermissionAndElicitationCloseOpenPicker(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	app := NewApp(ctx, Options{
		Cwd:     t.TempDir(),
		HomeDir: t.TempDir(),
		StartBackend: func(context.Context, acp.Config) (*acp.Client, error) {
			return nil, context.Canceled
		},
	})
	defer app.Shutdown()

	// 1. Permission request closes open picker and transient panels.
	app.mu.Lock()
	app.picker = &PickerMenu{Title: "Select Model"}
	app.showShortcuts = true
	app.mu.Unlock()

	permCtx, permCancel := context.WithCancel(ctx)
	permDone := make(chan struct{})
	go func() {
		defer close(permDone)
		_, _ = app.onPermissionRequest(permCtx, acp.PermissionRequest{
			RequestID: "req-1",
			ToolCall:  acp.ToolCallPayload{ToolCallID: "tc-1", Title: "Run bash"},
			Options:   []acp.PermissionOption{{OptionID: "allow", Kind: "allow_once"}},
		})
	}()

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		app.mu.Lock()
		hasPerm := len(app.permQueue) > 0
		pickerOpen := app.picker != nil
		shortcutsOpen := app.showShortcuts
		app.mu.Unlock()
		if hasPerm {
			if pickerOpen || shortcutsOpen {
				t.Fatalf("expected picker and shortcuts to close on permission request (picker=%v shortcuts=%v)", pickerOpen, shortcutsOpen)
			}
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	permCancel()
	<-permDone

	// 2. Elicitation request closes open picker.
	app.mu.Lock()
	app.picker = &PickerMenu{Title: "Select Mode"}
	app.mu.Unlock()

	elicCtx, elicCancel := context.WithCancel(ctx)
	elicDone := make(chan struct{})
	go func() {
		defer close(elicDone)
		_, _ = app.onElicitationRequest(elicCtx, acp.ElicitationRequest{
			RequestID: "el-1",
			Message:   "Confirm action",
		})
	}()

	deadline = time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		app.mu.Lock()
		hasElic := len(app.elicQueue) > 0
		pickerOpen := app.picker != nil
		app.mu.Unlock()
		if hasElic {
			if pickerOpen {
				t.Fatal("expected picker to close when elicitation request arrives")
			}
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	elicCancel()
	<-elicDone
}

func TestReplayedThoughtChunkConcatenatesAndNonLastTurnCaches(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	app := NewApp(ctx, Options{
		Cwd:     t.TempDir(),
		HomeDir: t.TempDir(),
		StartBackend: func(context.Context, acp.Config) (*acp.Client, error) {
			return nil, context.Canceled
		},
	})
	defer app.Shutdown()

	app.mu.Lock()
	app.turns = nil
	app.replaying = true
	app.mu.Unlock()

	app.onSessionUpdate(acp.SessionUpdate{Kind: acp.UpdateUserMessageChunk, Text: "first question"})
	app.onSessionUpdate(acp.SessionUpdate{Kind: acp.UpdateAgentThoughtChunk, Text: "step 1 "})
	app.onSessionUpdate(acp.SessionUpdate{Kind: acp.UpdateAgentThoughtChunk, Text: "step 2"})
	app.onSessionUpdate(acp.SessionUpdate{Kind: acp.UpdateUserMessageChunk, Text: "second question"})
	app.onSessionUpdate(acp.SessionUpdate{Kind: acp.UpdateAgentMessageChunk, Text: "second answer"})

	app.mu.Lock()
	app.replaying = false
	if len(app.turns) != 2 {
		t.Fatalf("turns len = %d, want 2", len(app.turns))
	}
	if len(app.turns[0].Items) != 1 || app.turns[0].Items[0].Kind != ItemThought || app.turns[0].Items[0].Text != "step 1 step 2" {
		t.Fatalf("expected concatenated replayed thought, got items=%+v", app.turns[0].Items)
	}
	_ = app.BuildViewLocked()
	cached := len(app.turns[0].cachedNodes)
	app.mu.Unlock()

	if cached == 0 {
		t.Fatal("expected non-last replayed turn without Footer to be cached")
	}
}

func TestBackendExitReconnectResetAndLoadTokenReset(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var rpcMu sync.Mutex
	var resumedIDs []string
	var loadedIDs []string
	failResume := false

	startFakeACP := func(bctx context.Context, cfg acp.Config) (*acp.Client, error) {
		clientInR, serverOutW := io.Pipe()
		serverInR, clientOutW := io.Pipe()
		go func() {
			defer serverOutW.Close()
			rd := bufio.NewReader(serverInR)
			send := func(v any) {
				b, _ := json.Marshal(v)
				_, _ = serverOutW.Write(append(b, '\n'))
			}
			for {
				line, err := rd.ReadBytes('\n')
				if err != nil {
					return
				}
				var msg map[string]any
				if json.Unmarshal(line, &msg) != nil {
					continue
				}
				method, _ := msg["method"].(string)
				id := msg["id"]
				params, _ := msg["params"].(map[string]any)
				switch method {
				case "initialize":
					send(map[string]any{
						"jsonrpc": "2.0",
						"id":      id,
						"result": map[string]any{
							"protocolVersion":   1,
							"agentInfo":         map[string]any{"name": "Antigravity", "version": "2.1.0"},
							"agentCapabilities": map[string]any{"loadSession": true},
						},
					})
				case "session/resume":
					sid, _ := params["sessionId"].(string)
					rpcMu.Lock()
					resumedIDs = append(resumedIDs, sid)
					shouldFail := failResume
					rpcMu.Unlock()
					if shouldFail {
						send(map[string]any{
							"jsonrpc": "2.0",
							"id":      id,
							"error":   map[string]any{"code": -32000, "message": "not resumable"},
						})
					} else {
						send(map[string]any{
							"jsonrpc": "2.0",
							"id":      id,
							"result":  map[string]any{"sessionId": sid},
						})
					}
				case "session/new":
					send(map[string]any{
						"jsonrpc": "2.0",
						"id":      id,
						"result":  map[string]any{"sessionId": "fresh-sess-1"},
					})
				case "session/load":
					sid, _ := params["sessionId"].(string)
					rpcMu.Lock()
					loadedIDs = append(loadedIDs, sid)
					rpcMu.Unlock()
					send(map[string]any{
						"jsonrpc": "2.0",
						"id":      id,
						"result":  map[string]any{"sessionId": sid},
					})
				}
			}
		}()
		return acp.NewClientOverIO(bctx, clientInR, clientOutW, cfg), nil
	}

	app := NewApp(ctx, Options{
		Cwd:          t.TempDir(),
		HomeDir:      t.TempDir(),
		StartBackend: startFakeACP,
	})
	defer app.Shutdown()

	// 1. onBackendExit retains lastSessionID for reconnect.
	app.mu.Lock()
	app.sessionID = "sess-live-9"
	app.mu.Unlock()
	app.onBackendExit(acp.ErrClosed)
	app.mu.Lock()
	if app.sessionID != "" || app.lastSessionID != "sess-live-9" {
		t.Fatalf("onBackendExit sessionID=%q lastSessionID=%q", app.sessionID, app.lastSessionID)
	}
	app.mu.Unlock()

	// 2. ensureSession reconnects via ResumeSession and clears lastSessionID.
	_, sid, err := app.ensureSession(ctx)
	if err != nil {
		t.Fatalf("ensureSession reconnect failed: %v", err)
	}
	if sid != "sess-live-9" {
		t.Fatalf("reconnected sessionID = %q, want sess-live-9", sid)
	}
	app.mu.Lock()
	if app.lastSessionID != "" {
		t.Fatalf("expected lastSessionID cleared after reconnect, got %q", app.lastSessionID)
	}
	app.mu.Unlock()
	rpcMu.Lock()
	if len(resumedIDs) != 1 || resumedIDs[0] != "sess-live-9" {
		t.Fatalf("resumedIDs = %v, want [sess-live-9]", resumedIDs)
	}
	rpcMu.Unlock()

	// 3. ensureSession falls back to NewSession if ResumeSession fails.
	rpcMu.Lock()
	failResume = true
	rpcMu.Unlock()
	app.onBackendExit(acp.ErrClosed)
	_, sid, err = app.ensureSession(ctx)
	if err != nil {
		t.Fatalf("ensureSession fallback failed: %v", err)
	}
	if sid != "fresh-sess-1" {
		t.Fatalf("fallback sessionID = %q, want fresh-sess-1", sid)
	}

	// 4. ensureConnectedAndLoad resets token usage and lastSessionID.
	app.mu.Lock()
	app.usedTokens = 12345
	app.contextWindow = 200000
	app.lastSessionID = "stale-sess"
	app.mu.Unlock()
	if err := app.ensureConnectedAndLoad(ctx, "loaded-sess-42"); err != nil {
		t.Fatalf("ensureConnectedAndLoad failed: %v", err)
	}
	app.mu.Lock()
	if app.usedTokens != 0 || app.contextWindow != 0 || app.lastSessionID != "" || app.sessionID != "loaded-sess-42" {
		t.Fatalf("post-load state usedTokens=%d contextWindow=%d lastSessionID=%q sessionID=%q",
			app.usedTokens, app.contextWindow, app.lastSessionID, app.sessionID)
	}
	app.mu.Unlock()
	rpcMu.Lock()
	if len(loadedIDs) != 1 || loadedIDs[0] != "loaded-sess-42" {
		t.Fatalf("loadedIDs = %v, want [loaded-sess-42]", loadedIDs)
	}
	rpcMu.Unlock()

	// 5. ResetToNewSession clears lastSessionID.
	app.mu.Lock()
	app.client = nil
	app.sessionID = ""
	app.lastSessionID = "sess-to-clear"
	app.mu.Unlock()
	app.ResetToNewSession()
	app.mu.Lock()
	if app.lastSessionID != "" {
		t.Fatalf("ResetToNewSession did not clear lastSessionID: %q", app.lastSessionID)
	}
	app.mu.Unlock()
}

func TestQueueEditPreservesComposerAndRetryPreservesImages(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	app := NewApp(ctx, Options{
		Cwd:     t.TempDir(),
		HomeDir: t.TempDir(),
		StartBackend: func(context.Context, acp.Config) (*acp.Client, error) {
			return nil, context.Canceled
		},
	})
	defer app.Shutdown()

	sampleImg := ImageAttachment{
		ID:       "img_1",
		Name:     "shot.png",
		Path:     filepath.Join(t.TempDir(), "shot.png"),
		MimeType: "image/png",
		Width:    16,
		Height:   16,
	}

	// 1. Queue Edit preserves existing composer text and appends queued text on a new line.
	app.mu.Lock()
	app.composer.Set("existing draft")
	app.queue = []queuedPrompt{{
		ID:     "q1",
		Text:   "queued followup",
		Images: []ImageAttachment{sampleImg},
	}}
	qEl := app.buildQueueNodeLocked()
	app.mu.Unlock()

	editRow := findElementByKey(qEl, "edit")
	if editRow == nil {
		t.Fatal("expected edit row in queue node")
	}
	row, ok := editRow.(ternui.Row)
	if !ok || row.OnClick == nil {
		t.Fatalf("expected queue edit row with OnClick, got %T", editRow)
	}
	row.OnClick(nil)

	app.mu.Lock()
	gotText := app.composer.String()
	gotImgs := len(app.pendingImages)
	gotQueue := len(app.queue)
	app.mu.Unlock()
	if gotText != "existing draft\nqueued followup" {
		t.Fatalf("queue edit composer text = %q, want %q", gotText, "existing draft\nqueued followup")
	}
	if gotImgs != 1 || gotQueue != 0 {
		t.Fatalf("queue edit pendingImages=%d queue=%d, want 1 and 0", gotImgs, gotQueue)
	}

	// Empty composer should receive queued text without a leading newline.
	app.mu.Lock()
	app.composer.Reset()
	app.pendingImages = nil
	app.queue = []queuedPrompt{{ID: "q2", Text: "only queued"}}
	qEl2 := app.buildQueueNodeLocked()
	app.mu.Unlock()
	editRow2 := findElementByKey(qEl2, "edit").(ternui.Row)
	editRow2.OnClick(nil)
	app.mu.Lock()
	if got := app.composer.String(); got != "only queued" {
		t.Fatalf("queue edit on empty composer = %q, want %q", got, "only queued")
	}
	app.mu.Unlock()

	// 2. Retry button appears for image-only failed turn and preserves user images.
	failedTurn := &ConversationTurn{
		ID: "t1",
		User: &TurnItem{
			ID:     "t1_u",
			Kind:   ItemUser,
			Text:   "",
			Images: []ImageAttachment{sampleImg},
		},
		Footer: &TurnFooter{ErrorText: "transient network error"},
	}
	app.mu.Lock()
	app.running = true // queue the retry submission deterministically without spawning a backend
	app.queue = nil
	app.pendingImages = nil
	footerEl := app.buildTurnFooterNodeLocked(failedTurn, failedTurn.Footer)
	app.mu.Unlock()

	retryEl := findElementByKey(footerEl, "retry")
	if retryEl == nil {
		t.Fatal("expected retry action for image-only failed turn")
	}
	retryRow, ok := retryEl.(ternui.Row)
	if !ok || retryRow.OnClick == nil {
		t.Fatalf("expected retry row with OnClick, got %T", retryEl)
	}
	retryRow.OnClick(nil)

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		app.mu.Lock()
		n := len(app.queue)
		var q queuedPrompt
		if n > 0 {
			q = app.queue[0]
		}
		app.mu.Unlock()
		if n > 0 {
			if len(q.Images) != 1 || q.Images[0].ID != sampleImg.ID {
				t.Fatalf("retry queued images = %+v, want [%s]", q.Images, sampleImg.ID)
			}
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("timed out waiting for Retry OnClick to enqueue prompt with preserved images")
}

func findElementByKey(el tern.Element, key string) tern.Element {
	if el == nil {
		return nil
	}
	switch n := el.(type) {
	case ternui.Col:
		if n.Key == key {
			return n
		}
		for _, c := range n.Children {
			if hit := findElementByKey(c, key); hit != nil {
				return hit
			}
		}
	case ternui.Row:
		if n.Key == key {
			return n
		}
		for _, c := range n.Children {
			if hit := findElementByKey(c, key); hit != nil {
				return hit
			}
		}
	case ternui.Card:
		if n.Key == key {
			return n
		}
		for _, c := range n.Children {
			if hit := findElementByKey(c, key); hit != nil {
				return hit
			}
		}
	}
	return nil
}
