package ui_test

import (
	"bufio"
	"context"
	"encoding/json"
	"image/color"
	"io"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/XYZ1024-alt/tern-agy/internal/acp"
	"github.com/XYZ1024-alt/tern-agy/internal/ui"
	"github.com/stencil-hq/tern-sdk/go/tern"
)

func TestAppAltMInterruptsAndSendsImmediately(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	promptCh := make(chan string, 4)
	cancelCh := make(chan struct{}, 4)

	app := ui.NewApp(ctx, ui.Options{
		Cwd: t.TempDir(),
		StartBackend: func(bctx context.Context, cfg acp.Config) (*acp.Client, error) {
			clientInR, serverOutW := io.Pipe()
			serverInR, clientOutW := io.Pipe()

			go func() {
				defer serverOutW.Close()
				enc := json.NewEncoder(serverOutW)
				var sendMu sync.Mutex
				send := func(v any) {
					sendMu.Lock()
					defer sendMu.Unlock()
					_ = enc.Encode(v)
				}

				scanner := bufio.NewScanner(serverInR)
				scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
				var activeCancel chan struct{}
				var activeMu sync.Mutex

				for scanner.Scan() {
					var msg map[string]any
					if err := json.Unmarshal(scanner.Bytes(), &msg); err != nil {
						continue
					}
					method, _ := msg["method"].(string)
					id := msg["id"]
					switch method {
					case "initialize":
						send(map[string]any{
							"jsonrpc": "2.0",
							"id":      id,
							"result": map[string]any{
								"protocolVersion": 1,
								"agentInfo":       map[string]any{"name": "agy", "version": "1.5.25"},
							},
						})
					case "session/new":
						send(map[string]any{
							"jsonrpc": "2.0",
							"id":      id,
							"result":  map[string]any{"sessionId": "altm-sess-1"},
						})
					case "session/cancel":
						cancelCh <- struct{}{}
						activeMu.Lock()
						if activeCancel != nil {
							close(activeCancel)
							activeCancel = nil
						}
						activeMu.Unlock()
					case "session/prompt":
						p, _ := msg["params"].(map[string]any)
						blocks, _ := p["prompt"].([]any)
						lastBlock, _ := blocks[len(blocks)-1].(map[string]any)
						txt, _ := lastBlock["text"].(string)
						promptCh <- txt

						stopCh := make(chan struct{})
						activeMu.Lock()
						activeCancel = stopCh
						activeMu.Unlock()

						go func(reqID any, promptText string, ch chan struct{}) {
							if promptText == "slow first turn" || promptText == "urgent steer" {
								<-ch
								send(map[string]any{
									"jsonrpc": "2.0",
									"id":      reqID,
									"result":  map[string]any{"stopReason": "cancelled"},
								})
								return
							}
							send(map[string]any{
								"jsonrpc": "2.0",
								"id":      reqID,
								"result":  map[string]any{"stopReason": "end_turn"},
							})
						}(id, txt, stopCh)
					}
				}
			}()

			return acp.NewClientOverIO(bctx, clientInR, clientOutW, cfg), nil
		},
	})
	defer app.Shutdown()

	// 1. Start a long-running first turn.
	app.SubmitPrompt("slow first turn")
	select {
	case got := <-promptCh:
		if got != "slow first turn" {
			t.Fatalf("first prompt = %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for first prompt")
	}

	// 2. Type into composer and press Alt+M to interrupt and send immediately.
	if err := app.HandleKey(tern.Key{Name: "paste", Text: "urgent steer"}); err != nil {
		t.Fatalf("paste failed: %v", err)
	}
	if err := app.HandleKey(tern.Key{Name: "m", Alt: true}); err != nil {
		t.Fatalf("HandleKey(alt+m) failed: %v", err)
	}

	select {
	case <-cancelCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for session/cancel from Alt+M")
	}
	select {
	case got := <-promptCh:
		if got != "urgent steer" {
			t.Fatalf("second prompt = %q, want urgent steer", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for urgent steer prompt")
	}

	// 3. Queue a prompt with Enter, then press Alt+M with an empty composer to promote & interrupt.
	app.SubmitPrompt("queued then promoted")
	if err := app.HandleKey(tern.Key{Name: "m", Alt: true}); err != nil {
		t.Fatalf("HandleKey(alt+m) on empty composer failed: %v", err)
	}
	select {
	case <-cancelCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for second session/cancel from Alt+M")
	}
	select {
	case got := <-promptCh:
		if got != "queued then promoted" {
			t.Fatalf("third prompt = %q, want queued then promoted", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for promoted queued prompt")
	}
}

func TestAppAltMEscClearsUrgentAndRepeatedAltMNoOps(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	promptCh := make(chan string, 4)
	releaseFirst := make(chan struct{})
	var cancelCount atomic.Int32

	app := ui.NewApp(ctx, ui.Options{
		Cwd: t.TempDir(),
		StartBackend: func(bctx context.Context, cfg acp.Config) (*acp.Client, error) {
			clientInR, serverOutW := io.Pipe()
			serverInR, clientOutW := io.Pipe()

			go func() {
				defer serverOutW.Close()
				enc := json.NewEncoder(serverOutW)
				var sendMu sync.Mutex
				send := func(v any) {
					sendMu.Lock()
					defer sendMu.Unlock()
					_ = enc.Encode(v)
				}
				scanner := bufio.NewScanner(serverInR)
				scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
				for scanner.Scan() {
					var msg map[string]any
					if err := json.Unmarshal(scanner.Bytes(), &msg); err != nil {
						continue
					}
					method, _ := msg["method"].(string)
					id := msg["id"]
					switch method {
					case "initialize":
						send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"protocolVersion": 1, "agentInfo": map[string]any{"name": "agy", "version": "1.5.25"}}})
					case "session/new":
						send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"sessionId": "altm-esc-sess"}})
					case "session/cancel":
						cancelCount.Add(1)
					case "session/prompt":
						p, _ := msg["params"].(map[string]any)
						blocks, _ := p["prompt"].([]any)
						lastBlock, _ := blocks[len(blocks)-1].(map[string]any)
						txt, _ := lastBlock["text"].(string)
						promptCh <- txt
						go func(reqID any, promptText string) {
							if promptText == "blocked turn" {
								<-releaseFirst
								send(map[string]any{"jsonrpc": "2.0", "id": reqID, "result": map[string]any{"stopReason": "cancelled"}})
								return
							}
							send(map[string]any{"jsonrpc": "2.0", "id": reqID, "result": map[string]any{"stopReason": "end_turn"}})
						}(id, txt)
					}
				}
			}()
			return acp.NewClientOverIO(bctx, clientInR, clientOutW, cfg), nil
		},
	})
	defer app.Shutdown()

	app.SubmitPrompt("blocked turn")
	select {
	case <-promptCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for blocked turn")
	}

	// Queue two prompts while running, then promote the first with Alt+M.
	app.SubmitPrompt("first queued")
	app.SubmitPrompt("second queued")
	if err := app.HandleKey(tern.Key{Name: "m", Alt: true}); err != nil {
		t.Fatalf("first Alt+M failed: %v", err)
	}
	waitUntil(t, 2*time.Second, "first cancel sent", func() bool {
		return cancelCount.Load() == 1
	})

	// Urgent prompt must be visible in dock queue and composer extras while waiting for cancel.
	wv := inspectView(t, app.SnapshotView())
	qNode := findWireNodeByID(wv.Dock, "dock.wrap.queue")
	if qNode == nil {
		t.Fatal("expected dock.wrap.queue to remain visible while urgentPrompt is staged")
	}
	extrasQ := findWireNodeByID(wv.Dock, "dock.wrap.composer.bar.extras.queued")
	if extrasQ == nil || !strings.Contains(extrasQ.P["text"].(string), "sending next") {
		t.Fatalf("expected composer extras queued segment to show 'sending next', got %+v", extrasQ)
	}

	// Pressing Alt+M a second time with empty composer must not swap queued prompts or send a duplicate cancel.
	if err := app.HandleKey(tern.Key{Name: "m", Alt: true}); err != nil {
		t.Fatalf("second Alt+M failed: %v", err)
	}
	time.Sleep(80 * time.Millisecond)
	if got := cancelCount.Load(); got != 1 {
		t.Fatalf("repeated Alt+M on empty composer sent %d cancels, want 1", got)
	}

	// Pressing Esc (Interrupt) clears the staged urgent prompt so it does not run after cancellation.
	if err := app.HandleKey(tern.Key{Name: "escape"}); err != nil {
		t.Fatalf("HandleKey(escape) failed: %v", err)
	}
	waitUntil(t, 2*time.Second, "second cancel from Esc", func() bool {
		return cancelCount.Load() == 2
	})
	close(releaseFirst)

	select {
	case unexpected := <-promptCh:
		t.Fatalf("urgentPrompt should have been cleared by Esc/Interrupt, but sent %q", unexpected)
	case <-time.After(200 * time.Millisecond):
	}
}

func TestAppAltMWithPendingImagesAndAsyncBlobID(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var mu sync.Mutex
	var gotBlocks [][]map[string]any
	releaseFirst := make(chan struct{})
	firstStarted := make(chan struct{}, 1)

	pngBytes := samplePNGBytes(t, 12, 12, color.RGBA{R: 20, G: 140, B: 220, A: 255})

	app := ui.NewApp(ctx, ui.Options{
		Cwd:     t.TempDir(),
		HomeDir: t.TempDir(),
		ReadClipboard: func(context.Context, bool) (ui.ClipboardPayload, error) {
			return ui.ClipboardPayload{ImagePNG: pngBytes}, nil
		},
		StartBackend: func(bctx context.Context, cfg acp.Config) (*acp.Client, error) {
			clientInR, serverOutW := io.Pipe()
			serverInR, clientOutW := io.Pipe()
			go func() {
				defer serverOutW.Close()
				enc := json.NewEncoder(serverOutW)
				var sendMu sync.Mutex
				send := func(v any) {
					sendMu.Lock()
					defer sendMu.Unlock()
					_ = enc.Encode(v)
				}
				scanner := bufio.NewScanner(serverInR)
				scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
				for scanner.Scan() {
					var msg map[string]any
					if err := json.Unmarshal(scanner.Bytes(), &msg); err != nil {
						continue
					}
					method, _ := msg["method"].(string)
					id := msg["id"]
					switch method {
					case "initialize":
						send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"protocolVersion": 1, "agentInfo": map[string]any{"name": "agy", "version": "1.5.25"}}})
					case "session/new":
						send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"sessionId": "altm-img-sess"}})
					case "session/prompt":
						p, _ := msg["params"].(map[string]any)
						rawBlocks, _ := p["prompt"].([]any)
						var blks []map[string]any
						for _, b := range rawBlocks {
							if m, ok := b.(map[string]any); ok {
								blks = append(blks, m)
							}
						}
						mu.Lock()
						gotBlocks = append(gotBlocks, blks)
						n := len(gotBlocks)
						mu.Unlock()
						go func(reqID any, turnNum int) {
							if turnNum == 1 {
								firstStarted <- struct{}{}
								<-releaseFirst
								send(map[string]any{"jsonrpc": "2.0", "id": reqID, "result": map[string]any{"stopReason": "cancelled"}})
								return
							}
							send(map[string]any{"jsonrpc": "2.0", "id": reqID, "result": map[string]any{"stopReason": "end_turn"}})
						}(id, n)
					}
				}
			}()
			return acp.NewClientOverIO(bctx, clientInR, clientOutW, cfg), nil
		},
	})
	defer app.Shutdown()

	h := newTSPHarness(t, ctx)
	runDone := make(chan error, 1)
	go func() { runDone <- app.RunTSP(h.session, nil) }()

	app.SubmitPrompt("hold turn")
	select {
	case <-firstStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for first turn")
	}

	// Paste an image into pendingImages and press Alt+M with text.
	app.HandleClipboardPaste(true)
	if err := app.HandleKey(tern.Key{Name: "paste", Text: "check this screenshot"}); err != nil {
		t.Fatalf("paste text failed: %v", err)
	}
	if err := app.HandleKey(tern.Key{Name: "m", Alt: true}); err != nil {
		t.Fatalf("Alt+M with image failed: %v", err)
	}

	// Allow async blob upload to settle while staged in urgentPrompt, then release turn 1.
	waitUntil(t, 3*time.Second, "clipboard image blob uploaded", func() bool {
		return len(h.blobIDs()) > 0
	})
	close(releaseFirst)

	waitUntil(t, 3*time.Second, "urgent prompt with image delivered to ACP", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(gotBlocks) == 2
	})

	mu.Lock()
	second := gotBlocks[1]
	mu.Unlock()
	hasImage := false
	hasText := false
	for _, b := range second {
		if b["type"] == "image" && b["data"] != "" {
			hasImage = true
		}
		if b["type"] == "text" && b["text"] == "check this screenshot" {
			hasText = true
		}
	}
	if !hasImage || !hasText {
		t.Fatalf("expected urgent prompt to carry both image and text blocks, got %+v", second)
	}

	// Verify rendered transcript image node received a non-empty blob ID (not stuck empty).
	waitUntil(t, 2*time.Second, "user turn image has uploaded blob ID", func() bool {
		wv := inspectView(t, app.SnapshotView())
		imgs := findWireNodesByKind(wv.Main, tern.KindImage)
		for _, img := range imgs {
			if blob, _ := img.P["blob"].(string); blob != "" {
				return true
			}
		}
		return false
	})

	app.SubmitPrompt("/exit")
	select {
	case <-runDone:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for RunTSP exit")
	}
}

func TestAppAltMInterruptsBangShellWithoutACPCancel(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()

	promptCh := make(chan string, 4)
	var cancelCount atomic.Int32

	app := ui.NewApp(ctx, ui.Options{
		Cwd: t.TempDir(),
		StartBackend: func(bctx context.Context, cfg acp.Config) (*acp.Client, error) {
			clientInR, serverOutW := io.Pipe()
			serverInR, clientOutW := io.Pipe()
			go func() {
				defer serverOutW.Close()
				enc := json.NewEncoder(serverOutW)
				var sendMu sync.Mutex
				send := func(v any) {
					sendMu.Lock()
					defer sendMu.Unlock()
					_ = enc.Encode(v)
				}
				scanner := bufio.NewScanner(serverInR)
				scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
				for scanner.Scan() {
					var msg map[string]any
					if err := json.Unmarshal(scanner.Bytes(), &msg); err != nil {
						continue
					}
					method, _ := msg["method"].(string)
					id := msg["id"]
					switch method {
					case "initialize":
						send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"protocolVersion": 1, "agentInfo": map[string]any{"name": "agy", "version": "1.5.25"}}})
					case "session/new":
						send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"sessionId": "altm-bang-sess"}})
					case "session/cancel":
						cancelCount.Add(1)
					case "session/prompt":
						p, _ := msg["params"].(map[string]any)
						blocks, _ := p["prompt"].([]any)
						lastBlock, _ := blocks[len(blocks)-1].(map[string]any)
						txt, _ := lastBlock["text"].(string)
						promptCh <- txt
						send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"stopReason": "end_turn"}})
					}
				}
			}()
			return acp.NewClientOverIO(bctx, clientInR, clientOutW, cfg), nil
		},
	})
	defer app.Shutdown()

	// Establish active ACP session first so cl != nil && sid != "".
	app.SubmitPrompt("warmup")
	select {
	case <-promptCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for warmup prompt")
	}
	waitUntil(t, 2*time.Second, "warmup idle", func() bool {
		wv := inspectView(t, app.SnapshotView())
		return findWireNodeByID(wv.Dock, "dock.wrap.composer.bar.stop") == nil
	})

	// Launch a long-running local `!` shell command.
	bangCmd := "!sleep 10"
	if runtime.GOOS == "windows" {
		bangCmd = "!ping -n 15 127.0.0.1"
	}
	app.SubmitPrompt(bangCmd)
	waitUntil(t, 2*time.Second, "bang shell running", func() bool {
		wv := inspectView(t, app.SnapshotView())
		return findWireNodeByID(wv.Dock, "dock.wrap.composer.bar.stop") != nil
	})

	// Press Alt+M to interrupt the `!` shell command and immediately send a prompt.
	if err := app.HandleKey(tern.Key{Name: "paste", Text: "after bang"}); err != nil {
		t.Fatalf("paste failed: %v", err)
	}
	if err := app.HandleKey(tern.Key{Name: "m", Alt: true}); err != nil {
		t.Fatalf("Alt+M during bang shell failed: %v", err)
	}

	select {
	case got := <-promptCh:
		if got != "after bang" {
			t.Fatalf("got prompt %q, want 'after bang'", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for 'after bang' prompt after interrupting bang shell")
	}
	if got := cancelCount.Load(); got != 0 {
		t.Fatalf("interrupting local bang shell sent %d spurious session/cancel notifications, want 0", got)
	}
}

func TestAppAltMHeldOnTurnErrorAndClearedOnSessionLoad(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	promptCh := make(chan string, 4)
	releaseErrTurn := make(chan struct{})
	releaseThirdTurn := make(chan struct{})

	app := ui.NewApp(ctx, ui.Options{
		Cwd: t.TempDir(),
		StartBackend: func(bctx context.Context, cfg acp.Config) (*acp.Client, error) {
			clientInR, serverOutW := io.Pipe()
			serverInR, clientOutW := io.Pipe()
			go func() {
				defer serverOutW.Close()
				enc := json.NewEncoder(serverOutW)
				var sendMu sync.Mutex
				send := func(v any) {
					sendMu.Lock()
					defer sendMu.Unlock()
					_ = enc.Encode(v)
				}
				scanner := bufio.NewScanner(serverInR)
				scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
				for scanner.Scan() {
					var msg map[string]any
					if err := json.Unmarshal(scanner.Bytes(), &msg); err != nil {
						continue
					}
					method, _ := msg["method"].(string)
					id := msg["id"]
					switch method {
					case "initialize":
						send(map[string]any{
							"jsonrpc": "2.0",
							"id":      id,
							"result": map[string]any{
								"protocolVersion":   1,
								"agentInfo":         map[string]any{"name": "agy", "version": "1.5.25"},
								"agentCapabilities": map[string]any{"loadSession": true},
							},
						})
					case "session/new":
						send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"sessionId": "altm-err-1"}})
					case "session/load":
						send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"sessionId": "altm-err-2"}})
					case "session/prompt":
						p, _ := msg["params"].(map[string]any)
						blocks, _ := p["prompt"].([]any)
						lastBlock, _ := blocks[len(blocks)-1].(map[string]any)
						txt, _ := lastBlock["text"].(string)
						promptCh <- txt
						go func(reqID any, promptText string) {
							if promptText == "failing turn" {
								<-releaseErrTurn
								send(map[string]any{
									"jsonrpc": "2.0",
									"id":      reqID,
									"error":   map[string]any{"code": -32000, "message": "backend disconnected"},
								})
								return
							}
							if promptText == "resume blocked turn" {
								<-releaseThirdTurn
								send(map[string]any{"jsonrpc": "2.0", "id": reqID, "result": map[string]any{"stopReason": "cancelled"}})
								return
							}
							send(map[string]any{"jsonrpc": "2.0", "id": reqID, "result": map[string]any{"stopReason": "end_turn"}})
						}(id, txt)
					}
				}
			}()
			return acp.NewClientOverIO(bctx, clientInR, clientOutW, cfg), nil
		},
	})
	defer app.Shutdown()

	app.SubmitPrompt("failing turn")
	select {
	case <-promptCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for failing turn")
	}

	if err := app.HandleKey(tern.Key{Name: "paste", Text: "hold on error"}); err != nil {
		t.Fatalf("paste failed: %v", err)
	}
	if err := app.HandleKey(tern.Key{Name: "m", Alt: true}); err != nil {
		t.Fatalf("Alt+M failed: %v", err)
	}
	close(releaseErrTurn)

	// On backend error, urgentPrompt must NOT be auto-sent; it is held in the queue instead.
	waitUntil(t, 2*time.Second, "failing turn finishes and holds urgent prompt in queue", func() bool {
		wv := inspectView(t, app.SnapshotView())
		return findWireNodeByID(wv.Dock, "dock.wrap.composer.bar.stop") == nil &&
			findWireNodeByID(wv.Dock, "dock.wrap.queue") != nil
	})
	select {
	case unexpected := <-promptCh:
		t.Fatalf("urgentPrompt must not auto-send on error, got %q", unexpected)
	case <-time.After(150 * time.Millisecond):
	}

	// Staging urgentPrompt then switching sessions via `/resume` (ensureConnectedAndLoad) must clear it.
	app.SubmitPrompt("resume blocked turn")
	select {
	case <-promptCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for resume blocked turn")
	}
	if err := app.HandleKey(tern.Key{Name: "paste", Text: "drop on resume"}); err != nil {
		t.Fatalf("paste failed: %v", err)
	}
	if err := app.HandleKey(tern.Key{Name: "m", Alt: true}); err != nil {
		t.Fatalf("Alt+M failed: %v", err)
	}
	waitUntil(t, 2*time.Second, "urgent prompt staged before resume", func() bool {
		wv := inspectView(t, app.SnapshotView())
		seg := findWireNodeByID(wv.Dock, "dock.wrap.composer.bar.extras.queued")
		return seg != nil && strings.Contains(seg.P["text"].(string), "sending next")
	})
	app.SubmitPrompt("/resume altm-err-2")
	waitUntil(t, 2*time.Second, "session/load clears urgentPrompt", func() bool {
		wv := inspectView(t, app.SnapshotView())
		seg := findWireNodeByID(wv.Dock, "dock.wrap.composer.bar.extras.queued")
		return seg == nil || !strings.Contains(seg.P["text"].(string), "sending next")
	})
	close(releaseThirdTurn)
	select {
	case unexpected := <-promptCh:
		t.Fatalf("urgentPrompt must not fire after /resume, got %q", unexpected)
	case <-time.After(150 * time.Millisecond):
	}
}
