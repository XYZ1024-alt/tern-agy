package ui_test

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/XYZ1024-alt/tern-agy/internal/acp"
	"github.com/XYZ1024-alt/tern-agy/internal/ui"
	"github.com/stencil-hq/tern-sdk/go/tern"
)

func wirePlainText(nodes []tern.WireNode) string {
	var b strings.Builder
	var walk func(any)
	walk = func(v any) {
		switch x := v.(type) {
		case string:
			if x != "" {
				b.WriteString(x)
				b.WriteByte(' ')
			}
		case []any:
			for _, item := range x {
				walk(item)
			}
		case map[string]any:
			for k, val := range x {
				switch k {
				case "text", "t", "label", "detail", "value", "head", "title", "spans", "items", "k", "v":
					walk(val)
				}
			}
		}
	}
	var walkNodes func([]tern.WireNode)
	walkNodes = func(list []tern.WireNode) {
		for _, n := range list {
			walk(n.P)
			walkNodes(n.C)
		}
	}
	walkNodes(nodes)
	return b.String()
}

func isTurnIdle(t *testing.T, app *ui.App) bool {
	t.Helper()
	wv := inspectView(t, app.SnapshotView())
	return findWireNodeByID(wv.Dock, "dock.wrap.composer.bar.stop") == nil
}

func TestCompactAutocompleteSubmitsOnSingleEnterBeforeAndAfterLiveCommands(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	ws := t.TempDir()
	home := t.TempDir()

	var mu sync.Mutex
	var received []string

	app := ui.NewApp(ctx, ui.Options{
		Cwd:     ws,
		HomeDir: home,
		StartBackend: func(bctx context.Context, cfg acp.Config) (*acp.Client, error) {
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
							"result":  map[string]any{"protocolVersion": 1, "agentInfo": map[string]any{"name": "Antigravity", "version": "1.5.30"}},
						})
					case "session/new":
						send(map[string]any{
							"jsonrpc": "2.0",
							"id":      id,
							"result":  map[string]any{"sessionId": "sess-compact-auto"},
						})
						send(map[string]any{
							"jsonrpc": "2.0",
							"method":  "session/update",
							"params": map[string]any{
								"sessionId": "sess-compact-auto",
								"update": map[string]any{
									"sessionUpdate": "available_commands_update",
									"availableCommands": []map[string]any{
										{"name": "compact", "description": "Compact the conversation now (summarize history to free up the context window)."},
										{"name": "goal", "description": "Run until the specified goal is completely finished."},
									},
								},
							},
						})
					case "session/prompt":
						blocks, _ := params["prompt"].([]any)
						last, _ := blocks[len(blocks)-1].(map[string]any)
						txt, _ := last["text"].(string)
						mu.Lock()
						received = append(received, txt)
						mu.Unlock()
						send(map[string]any{
							"jsonrpc": "2.0",
							"id":      id,
							"result":  map[string]any{"stopReason": "end_turn"},
						})
					}
				}
			}()
			return acp.NewClientOverIO(bctx, clientInR, clientOutW, cfg), nil
		},
	})
	defer app.Shutdown()

	// 1. Before live commands arrive, MatchCommandCompletions returns immediate replacement `/compact`.
	matches := ui.MatchCommandCompletions("/comp", nil)
	if len(matches) == 0 || matches[0].Label != "/compact" || matches[0].Replacement != "/compact" {
		t.Fatalf("expected /comp to resolve to immediate /compact replacement, got %+v", matches)
	}

	// 2. Typing `/compact` and pressing Enter once submits immediately.
	for _, ch := range "/compact" {
		if err := app.HandleKey(tern.Key{Name: string(ch), Text: string(ch)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := app.HandleKey(tern.Key{Name: "enter"}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 3*time.Second, "single-Enter /compact submission before live commands", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(received) == 1 && received[0] == "/compact"
	})
	waitUntil(t, 2*time.Second, "turn idle after first /compact", func() bool {
		return isTurnIdle(t, app)
	})

	// 3. After live `available_commands_update`, `/comp` + Enter still submits `/compact` on one Enter.
	for _, ch := range "/comp" {
		if err := app.HandleKey(tern.Key{Name: string(ch), Text: string(ch)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := app.HandleKey(tern.Key{Name: "enter"}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 3*time.Second, "single-Enter /compact submission after live available_commands_update", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(received) == 2 && received[1] == "/compact"
	})
	waitUntil(t, 2*time.Second, "turn idle after second /compact", func() bool {
		return isTurnIdle(t, app)
	})

	// 4. Typing `/compact keep auth notes` + Enter submits the full prompt with note.
	for _, ch := range "/compact keep auth notes" {
		if err := app.HandleKey(tern.Key{Name: string(ch), Text: string(ch)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := app.HandleKey(tern.Key{Name: "enter"}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 3*time.Second, "/compact with note submission", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(received) == 3 && received[2] == "/compact keep auth notes"
	})
}

func TestCompactLifecycleFeedbackUsageResetAndReplay(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	ws := t.TempDir()
	home := t.TempDir()
	sid := "sess-compact-life"
	brainRoot := filepath.Join(home, ".gemini", "antigravity-cli", "brain")
	logDir := filepath.Join(brainRoot, sid, ".system_generated", "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatal(err)
	}
	transcriptPath := filepath.Join(logDir, "transcript.jsonl")

	compactStarted := make(chan struct{}, 1)
	releaseCompact := make(chan struct{}, 1)

	app := ui.NewApp(ctx, ui.Options{
		Cwd:        ws,
		HomeDir:    home,
		BrainRoots: []string{brainRoot},
		StartBackend: func(bctx context.Context, cfg acp.Config) (*acp.Client, error) {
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
								"protocolVersion": 1,
								"agentInfo":       map[string]any{"name": "Antigravity", "version": "1.5.30"},
								"agentCapabilities": map[string]any{
									"loadSession": true,
								},
							},
						})
					case "session/new":
						send(map[string]any{
							"jsonrpc": "2.0",
							"id":      id,
							"result":  map[string]any{"sessionId": sid},
						})
					case "session/load":
						send(map[string]any{
							"jsonrpc": "2.0",
							"method":  "session/update",
							"params": map[string]any{
								"sessionId": sid,
								"update": map[string]any{
									"sessionUpdate": "user_message_chunk",
									"content":       map[string]any{"type": "text", "text": "Remember PINEAPPLE"},
								},
							},
						})
						send(map[string]any{
							"jsonrpc": "2.0",
							"method":  "session/update",
							"params": map[string]any{
								"sessionId": sid,
								"update": map[string]any{
									"sessionUpdate": "agent_message_chunk",
									"content":       map[string]any{"type": "text", "text": "OK"},
								},
							},
						})
						send(map[string]any{
							"jsonrpc": "2.0",
							"method":  "session/update",
							"params": map[string]any{
								"sessionId": sid,
								"update": map[string]any{
									"sessionUpdate": "user_message_chunk",
									"content":       map[string]any{"type": "text", "text": "/compact"},
								},
							},
						})
						send(map[string]any{
							"jsonrpc": "2.0",
							"method":  "session/update",
							"params": map[string]any{
								"sessionId": sid,
								"update": map[string]any{
									"sessionUpdate": "user_message_chunk",
									"content":       map[string]any{"type": "text", "text": "What is the secret word?"},
								},
							},
						})
						send(map[string]any{
							"jsonrpc": "2.0",
							"method":  "session/update",
							"params": map[string]any{
								"sessionId": sid,
								"update": map[string]any{
									"sessionUpdate": "agent_message_chunk",
									"content":       map[string]any{"type": "text", "text": "PINEAPPLE"},
								},
							},
						})
						send(map[string]any{
							"jsonrpc": "2.0",
							"id":      id,
							"result":  map[string]any{"sessionId": sid},
						})
					case "session/prompt":
						blocks, _ := params["prompt"].([]any)
						last, _ := blocks[len(blocks)-1].(map[string]any)
						txt, _ := last["text"].(string)
						switch txt {
						case "Remember PINEAPPLE":
							send(map[string]any{
								"jsonrpc": "2.0",
								"method":  "session/update",
								"params": map[string]any{
									"sessionId": sid,
									"update": map[string]any{
										"sessionUpdate": "agent_message_chunk",
										"content":       map[string]any{"type": "text", "text": "OK"},
									},
								},
							})
							send(map[string]any{
								"jsonrpc": "2.0",
								"method":  "session/update",
								"params": map[string]any{
									"sessionId": sid,
									"update": map[string]any{
										"sessionUpdate": "usage_update",
										"used":          182400,
										"size":          1048576,
									},
								},
							})
							send(map[string]any{
								"jsonrpc": "2.0",
								"id":      id,
								"result":  map[string]any{"stopReason": "end_turn"},
							})

						case "/compact":
							select {
							case compactStarted <- struct{}{}:
							default:
							}
							<-releaseCompact
							cpLine := `{"step_index":42,"source":"SYSTEM","type":"CHECKPOINT","status":"DONE","input_tokens":12400,"cache_read_tokens":170000,"output_tokens":5100,"content":"# Resuming from a compaction"}` + "\n"
							_ = os.WriteFile(transcriptPath, []byte(cpLine), 0o644)
							send(map[string]any{
								"jsonrpc": "2.0",
								"method":  "session/update",
								"params": map[string]any{
									"sessionId": sid,
									"update": map[string]any{
										"sessionUpdate": "usage_update",
										"used":          187500,
										"size":          1048576,
									},
								},
							})
							send(map[string]any{
								"jsonrpc": "2.0",
								"id":      id,
								"result":  map[string]any{"stopReason": "end_turn"},
							})

						case "/compact keep findings":
							cpLine := `{"step_index":42,"source":"SYSTEM","type":"CHECKPOINT","status":"DONE","input_tokens":12400,"cache_read_tokens":170000,"output_tokens":5100}` + "\n" +
								`{"step_index":48,"source":"SYSTEM","type":"CHECKPOINT","status":"DONE","input_tokens":8000,"cache_read_tokens":92000,"output_tokens":2400}` + "\n"
							_ = os.WriteFile(transcriptPath, []byte(cpLine), 0o644)
							send(map[string]any{
								"jsonrpc": "2.0",
								"method":  "session/update",
								"params": map[string]any{
									"sessionId": sid,
									"update": map[string]any{
										"sessionUpdate": "usage_update",
										"used":          102400,
										"size":          1048576,
									},
								},
							})
							send(map[string]any{
								"jsonrpc": "2.0",
								"method":  "session/update",
								"params": map[string]any{
									"sessionId": sid,
									"update": map[string]any{
										"sessionUpdate": "agent_message_chunk",
										"content":       map[string]any{"type": "text", "text": "Compacted and ready."},
									},
								},
							})
							send(map[string]any{
								"jsonrpc": "2.0",
								"method":  "session/update",
								"params": map[string]any{
									"sessionId": sid,
									"update": map[string]any{
										"sessionUpdate": "usage_update",
										"used":          31200,
										"size":          1048576,
									},
								},
							})
							send(map[string]any{
								"jsonrpc": "2.0",
								"id":      id,
								"result":  map[string]any{"stopReason": "end_turn"},
							})

						case "/compact abort-me":
							send(map[string]any{
								"jsonrpc": "2.0",
								"method":  "session/update",
								"params": map[string]any{
									"sessionId": sid,
									"update": map[string]any{
										"sessionUpdate": "usage_update",
										"used":          99999,
										"size":          1048576,
									},
								},
							})
							send(map[string]any{
								"jsonrpc": "2.0",
								"id":      id,
								"result":  map[string]any{"stopReason": "cancelled"},
							})
						}
					}
				}
			}()
			return acp.NewClientOverIO(bctx, clientInR, clientOutW, cfg), nil
		},
	})
	defer app.Shutdown()

	// Turn 1 builds up 182.4k tokens of context.
	app.SubmitPrompt("Remember PINEAPPLE")
	waitUntil(t, 3*time.Second, "turn 1 finished with usage", func() bool {
		if !isTurnIdle(t, app) {
			return false
		}
		wv := inspectView(t, app.SnapshotView())
		return findWireNodeByID(wv.Dock, "dock.wrap.composer.context") != nil
	})

	// Turn 2: bare `/compact` shows "Compacting conversation…" while running.
	app.SubmitPrompt("/compact")
	select {
	case <-compactStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for /compact prompt to reach ACP backend")
	}
	wvBusy := inspectView(t, app.SnapshotView())
	dockText := wirePlainText(wvBusy.Dock)
	if !strings.Contains(dockText, "Compacting conversation") {
		t.Fatalf("expected 'Compacting conversation…' while /compact runs, got dock:\n%s", dockText)
	}

	releaseCompact <- struct{}{}
	waitUntil(t, 3*time.Second, "bare /compact completed with confirmation card", func() bool {
		if !isTurnIdle(t, app) {
			return false
		}
		wv := inspectView(t, app.SnapshotView())
		return strings.Contains(wirePlainText(wv.Main), "Conversation compacted")
	})

	wvAfter := inspectView(t, app.SnapshotView())
	mainText := wirePlainText(wvAfter.Main)
	if !strings.Contains(mainText, "42 steps summarized") || !strings.Contains(mainText, "182.4k") || !strings.Contains(mainText, "5.1k summary") {
		t.Fatalf("expected checkpoint details in Conversation compacted card, got:\n%s", mainText)
	}
	// Stale pre-compaction context meter must be cleared instead of showing inflated 187.5k.
	if findWireNodeByID(wvAfter.Dock, "dock.wrap.composer.context") != nil {
		t.Fatal("expected stale context meter to clear after bare /compact until next turn reports post-compaction usage")
	}

	// `/context` must report compacted status instead of stale pre-compaction tokens.
	app.ShowContextCard()
	wvCtx := inspectView(t, app.SnapshotView())
	if !strings.Contains(wirePlainText(wvCtx.Main), "Compacted · updates on next turn") {
		t.Fatalf("expected /context to show compacted pending-usage note, got:\n%s", wirePlainText(wvCtx.Main))
	}

	// Turn 3: `/compact <message>` prepends compacted notice with before→after tokens and keeps real 31.2k usage.
	app.SubmitPrompt("/compact keep findings")
	waitUntil(t, 3*time.Second, "/compact <message> completed", func() bool {
		if !isTurnIdle(t, app) {
			return false
		}
		wv := inspectView(t, app.SnapshotView())
		txt := wirePlainText(wv.Main)
		return strings.Contains(txt, "Compacted and ready.") && strings.Contains(txt, "48 steps summarized")
	})
	wvCont := inspectView(t, app.SnapshotView())
	contText := wirePlainText(wvCont.Main)
	if !strings.Contains(contText, "100.0k → 31.2k") {
		t.Fatalf("expected before→after token delta in /compact <message> notice, got:\n%s", contText)
	}
	if findWireNodeByID(wvCont.Dock, "dock.wrap.composer.context") == nil {
		t.Fatal("expected composer context meter to show post-compaction usage after /compact <message>")
	}

	// Turn 4: cancelled `/compact` restores pre-compaction usage (31.2k) and renders Compaction cancelled card.
	app.SubmitPrompt("/compact abort-me")
	waitUntil(t, 3*time.Second, "cancelled /compact completed", func() bool {
		if !isTurnIdle(t, app) {
			return false
		}
		wv := inspectView(t, app.SnapshotView())
		return strings.Contains(wirePlainText(wv.Main), "Compaction cancelled")
	})
	wvAbort := inspectView(t, app.SnapshotView())
	ctxNode := findWireNodeByID(wvAbort.Dock, "dock.wrap.composer.context")
	if ctxNode == nil {
		t.Fatal("expected composer context meter to remain restored after cancelled /compact")
	}
	if title, _ := ctxNode.P["title"].(string); !strings.Contains(title, "31,200") {
		t.Fatalf("expected pre-compaction 31,200 tokens restored after cancelled /compact, got title %q", title)
	}

	// Reloading the session via `/resume <id>` must NOT glue the next user message onto `/compact`.
	app.SubmitPrompt("/resume " + sid)
	waitUntil(t, 3*time.Second, "session replay completed", func() bool {
		wv := inspectView(t, app.SnapshotView())
		return strings.Contains(wirePlainText(wv.Main), "PINEAPPLE")
	})
	wvReload := inspectView(t, app.SnapshotView())
	reloadText := wirePlainText(wvReload.Main)
	if strings.Contains(reloadText, "/compactWhat is the secret word?") {
		t.Fatalf("replayed user message after /compact was merged onto /compact:\n%s", reloadText)
	}
	if !strings.Contains(reloadText, "Conversation compacted") {
		t.Fatalf("expected replayed /compact turn to render Conversation compacted marker, got:\n%s", reloadText)
	}
}
