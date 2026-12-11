package ui_test

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"sync"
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
