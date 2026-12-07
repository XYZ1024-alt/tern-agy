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

func TestComposerUTF16AndHistory(t *testing.T) {
	var c ui.Composer
	// Emoji 🚀 takes 2 UTF-16 code units (surrogate pair) + "hi" (2 units) = 4 units.
	c.Insert("🚀hi")
	if got := c.UTF16Len(); got != 4 {
		t.Fatalf("UTF16Len = %d, want 4", got)
	}
	if got := c.CursorUTF16(); got != 4 {
		t.Fatalf("CursorUTF16 = %d, want 4", got)
	}

	// Replace "hi" (UTF-16 range 2..4) with "go"
	if !c.ApplyNativeEdit(2, 4, "go", 4, 4) {
		t.Fatal("expected ApplyNativeEdit to succeed")
	}
	if c.String() != "🚀go" {
		t.Fatalf("buffer = %q, want 🚀go", c.String())
	}
	// Stale edit length must be rejected safely.
	if c.ApplyNativeEdit(0, 1, "x", 1, 99) {
		t.Fatal("expected stale ApplyNativeEdit to return false")
	}
	if !c.Undo() || c.String() != "🚀hi" {
		t.Fatalf("after Undo got %q, want 🚀hi", c.String())
	}
	if !c.Redo() || c.String() != "🚀go" {
		t.Fatalf("after Redo got %q, want 🚀go", c.String())
	}

	c.Remember("first prompt")
	c.Remember("second prompt")
	c.Reset()
	if !c.BrowseHistory(-1) || c.String() != "second prompt" {
		t.Fatalf("BrowseHistory(-1) = %q", c.String())
	}
	if !c.BrowseHistory(-1) || c.String() != "first prompt" {
		t.Fatalf("BrowseHistory(-1) #2 = %q", c.String())
	}
}

func TestCompletionMatching(t *testing.T) {
	ws := t.TempDir()
	_ = os.MkdirAll(filepath.Join(ws, "internal", "acp"), 0o755)
	_ = os.WriteFile(filepath.Join(ws, "internal", "acp", "client.go"), []byte("package acp\n"), 0o644)

	cmds := ui.MatchCommandCompletions("/sw", []ui.BuiltinCommandSpec{
		{Name: "swarm", Description: "Run parallel swarm", TakesArg: true},
	})
	if len(cmds) < 2 || cmds[0].Label != "/swarm" || cmds[1].Label != "/swarm board" {
		t.Fatalf("unexpected command completions: %+v", cmds)
	}

	var wf ui.WorkspaceFiles
	ready := make(chan struct{}, 1)
	_ = wf.Match(ws, "@client", func() { ready <- struct{}{} })
	select {
	case <-ready:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out scanning workspace files")
	}
	files := wf.Match(ws, "@client", nil)
	if len(files) != 1 || files[0].Label != "internal/acp/client.go" {
		t.Fatalf("unexpected file completions: %+v", files)
	}
}

func TestAppQueuePermissionAndViewBuild(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	ws := t.TempDir()
	promptCount := make(chan string, 4)
	releaseFirstTurn := make(chan struct{})

	app := ui.NewApp(ctx, ui.Options{
		Cwd: ws,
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
				turnNum := 0
				permReply := make(chan map[string]any, 1)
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
					if method == "" && id != nil {
						permReply <- msg
						continue
					}
					switch method {
					case "initialize":
						send(map[string]any{
							"jsonrpc": "2.0",
							"id":      id,
							"result": map[string]any{
								"protocolVersion": 1,
								"agentInfo":       map[string]any{"name": "Antigravity ACP Server", "version": "1.5.21"},
							},
						})
					case "session/new":
						send(map[string]any{
							"jsonrpc": "2.0",
							"id":      id,
							"result": map[string]any{
								"sessionId": "ui-sess-1",
								"configOptions": []map[string]any{
									{
										"id":           "model",
										"name":         "Model",
										"category":     "model",
										"type":         "select",
										"currentValue": "gemini-4-neon",
										"options":      []map[string]any{{"value": "gemini-4-neon", "name": "Gemini 4 Neon"}},
									},
									{
										"id":           "thought_level",
										"name":         "Thinking Level",
										"category":     "thought_level",
										"type":         "select",
										"currentValue": "high",
										"options":      []map[string]any{{"value": "high", "name": "High"}},
									},
								},
							},
						})
					case "session/prompt":
						turnNum++
						n := turnNum
						p, _ := msg["params"].(map[string]any)
						blocks, _ := p["prompt"].([]any)
						lastBlock, _ := blocks[len(blocks)-1].(map[string]any)
						txt, _ := lastBlock["text"].(string)
						promptCount <- txt

						go func(reqID any, currentTurn int) {
							if currentTurn == 1 {
								send(map[string]any{
									"jsonrpc": "2.0",
									"id":      "p-1",
									"method":  "session/request_permission",
									"params": map[string]any{
										"sessionId": "ui-sess-1",
										"toolCall": map[string]any{
											"sessionUpdate": "tool_call",
											"toolCallId":    "tc-1",
											"name":          "run_command",
											"kind":          "execute",
											"status":        "pending",
											"title":         "echo hi",
										},
										"options": []map[string]any{
											{"optionId": "allow", "name": "Allow", "kind": "allow_once"},
											{"optionId": "deny", "name": "Deny", "kind": "reject_once"},
										},
									},
								})
								<-permReply
								<-releaseFirstTurn
							}
							send(map[string]any{
								"jsonrpc": "2.0",
								"method":  "session/update",
								"params": map[string]any{
									"sessionId": "ui-sess-1",
									"update": map[string]any{
										"sessionUpdate": "agent_message_chunk",
										"content":       map[string]any{"type": "text", "text": "Reply " + txt},
									},
								},
							})
							send(map[string]any{
								"jsonrpc": "2.0",
								"id":      reqID,
								"result":  map[string]any{"stopReason": "end_turn"},
							})
						}(id, n)
					}
				}
			}()

			return acp.NewClientOverIO(bctx, clientInR, clientOutW, cfg), nil
		},
	})
	defer app.Shutdown()

	// Submit first prompt, then immediately submit a second prompt so it queues!
	app.SubmitPrompt("first task")
	select {
	case got := <-promptCount:
		if got != "first task" {
			t.Fatalf("first prompt = %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for first prompt")
	}

	// Queue second prompt while first is still running and waiting for permission.
	app.SubmitPrompt("queued follow-up")

	// Wait for in-place tool approval (`[ask]`) and Dock hint strip while composer stays seated, then press 'y'!
	deadline := time.Now().Add(2 * time.Second)
	sawPermAsk := false
	for time.Now().Before(deadline) {
		v := app.SnapshotView()
		rendered := tern.Plain(v, 100)
		if strings.Contains(rendered, "[ask]") && strings.Contains(rendered, "Approval needed") {
			if v.Layer != nil {
				t.Fatalf("expected in-place tool approval without blocking Layer modal, got Layer: %v", v.Layer)
			}
			sawPermAsk = true
			if err := app.HandleKey(tern.Key{Name: "y", Text: "y"}); err != nil {
				t.Fatalf("HandleKey('y') failed: %v", err)
			}
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !sawPermAsk {
		t.Fatal("expected in-place tool approval card before approving")
	}
	close(releaseFirstTurn)

	// Second queued prompt should automatically dequeue and execute!
	select {
	case got := <-promptCount:
		if got != "queued follow-up" {
			t.Fatalf("second dequeued prompt = %q, want queued follow-up", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for queued prompt to auto-run")
	}
}

func TestAgyRainbowLogoAndLocalDefaults(t *testing.T) {
	svg := string(ui.AgyRainbowLogoSVG())
	if !strings.HasPrefix(svg, "<svg ") || !strings.Contains(svg, `viewBox="0 0 60 50"`) || !strings.Contains(svg, "#f2922e") {
		t.Fatalf("unexpected rainbow logo SVG: %s", svg)
	}

	fakeHome := t.TempDir()
	cfgDir := filepath.Join(fakeHome, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "settings.json"), []byte(`{"model":"Gemini 4 Hydrogen (Medium)"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	defs := ui.ReadLocalAgyDefaults(fakeHome)
	if defs.FullModel != "Gemini 4 Hydrogen (Medium)" {
		t.Fatalf("FullModel = %q", defs.FullModel)
	}
	if defs.ShortModel != "Gemini 4 Hydrogen" {
		t.Fatalf("ShortModel = %q, want Gemini 4 Hydrogen", defs.ShortModel)
	}
	if defs.Effort != "medium" {
		t.Fatalf("Effort = %q, want medium", defs.Effort)
	}
	if defs.Mode != "auto" {
		t.Fatalf("Mode = %q, want auto (native agy default)", defs.Mode)
	}

	app := ui.NewApp(context.Background(), ui.Options{
		Cwd:     fakeHome,
		HomeDir: fakeHome,
		StartBackend: func(ctx context.Context, cfg acp.Config) (*acp.Client, error) {
			return nil, os.ErrInvalid
		},
	})
	defer app.Shutdown()
	v := app.SnapshotView()
	mainKids := v.Main.Node().Children
	if len(mainKids) != 1 || mainKids[0].Node().Props["role"] != "omp.welcome" {
		t.Fatalf("expected omp.welcome card, got %+v", mainKids)
	}
	dockKids := v.Dock.Node().Children
	if len(dockKids) != 1 {
		t.Fatalf("expected outer dock wrap col, got %+v", dockKids)
	}
	wrapKids := dockKids[0].Node().Children
	if len(wrapKids) != 1 || wrapKids[0].Node().Props["role"] != "omp.editor" {
		t.Fatalf("expected omp.editor composer inside dock wrap, got %+v", wrapKids)
	}
}

func TestZeroLatencyModelPickerWithoutBackendSpawn(t *testing.T) {
	backendCalls := 0
	app := ui.NewApp(context.Background(), ui.Options{
		Cwd: t.TempDir(),
		StartBackend: func(ctx context.Context, cfg acp.Config) (*acp.Client, error) {
			backendCalls++
			return nil, os.ErrInvalid
		},
	})
	defer app.Shutdown()

	start := time.Now()
	app.OpenConfigPicker("model", "Select Model", "model", "Search models…")
	v := app.SnapshotView()
	if v.Layer == nil {
		t.Fatal("expected model picker to open in centered Layer overlay")
	}
	if !strings.Contains(tern.Plain(tern.View{Layer: v.Layer}, 120), "Select Model") {
		t.Fatal("expected native ui.Picker in Layer overlay")
	}
	if !strings.Contains(tern.Plain(tern.View{Dock: v.Dock}, 120), "Ask Antigravity anything…") {
		t.Fatal("expected bottom Dock composer to stay anchored without layout shift while picker overlay is open")
	}
	if backendCalls != 0 {
		t.Fatalf("expected 0 backend spawns when opening model picker, got %d", backendCalls)
	}

	app.SetOptionByUser("model", "claude-sonnet-5-5")
	_ = app.HandleKey(tern.Key{Name: "escape"})
	if backendCalls != 0 {
		t.Fatalf("expected 0 backend spawns when switching model before first prompt, got %d", backendCalls)
	}
	if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
		t.Fatalf("picker open + switch took %v, expected instant (<100ms)", elapsed)
	}
	plain := tern.Plain(app.SnapshotView(), 120)
	if !strings.Contains(plain, "Sonnet 5.5") {
		t.Fatalf("expected composer bar to immediately show Sonnet 5.5, got:\n%s", plain)
	}
}

func TestPerModelThinkingLevelsCarbonClampingAndOrchestrator(t *testing.T) {
	app := ui.NewApp(context.Background(), ui.Options{
		Cwd:           t.TempDir(),
		InitialModel:  "gemini-4-neon",
		InitialEffort: "xhigh",
		StartBackend: func(ctx context.Context, cfg acp.Config) (*acp.Client, error) {
			return nil, os.ErrInvalid
		},
	})
	defer app.Shutdown()

	// 1. Neon supports xhigh ("Extra") inside the centered Layer `ui.Picker`.
	app.OpenConfigPicker("thought_level", "Thinking Level", "sparkle", "Search thinking levels…")
	neonLayer := app.SnapshotView().Layer
	neonPicker := tern.Plain(tern.View{Layer: neonLayer}, 120)
	if !strings.Contains(neonPicker, "Extra") {
		t.Fatalf("expected Neon thinking level picker to include Extra, got:\n%s", neonPicker)
	}
	pickerProps := neonLayer.Node().Children[0].Node().Props
	rawLayerJSON, err := json.Marshal(pickerProps)
	if err != nil || !strings.Contains(string(rawLayerJSON), `"xhigh"`) {
		t.Fatalf("expected Neon thinking level picker items/badges to carry xhigh value (err=%v), got: %s", err, string(rawLayerJSON))
	}
	_ = app.HandleKey(tern.Key{Name: "escape"})

	// 2. Switching from Neon (xhigh) -> Gemini 4 Carbon must clamp effort to "high"
	// and remove "Extra"/"xhigh" from Carbon's Thinking Level picker.
	app.SetOptionByUser("model", "gemini-4-carbon")
	carbonBar := tern.Plain(tern.View{Dock: app.SnapshotView().Dock}, 120)
	if strings.Contains(carbonBar, "xhigh") || !strings.Contains(carbonBar, "high") {
		t.Fatalf("expected Carbon composer bar to clamp xhigh -> high, got:\n%s", carbonBar)
	}

	app.OpenConfigPicker("thought_level", "Thinking Level", "sparkle", "Search thinking levels…")
	carbonPicker := tern.Plain(tern.View{Layer: app.SnapshotView().Layer}, 120)
	if strings.Contains(carbonPicker, "xhigh") || strings.Contains(carbonPicker, "Extra") {
		t.Fatalf("Carbon thinking level picker must NOT contain Extra/xhigh, got:\n%s", carbonPicker)
	}
	for _, want := range []string{"Low", "Medium", "High"} {
		if !strings.Contains(carbonPicker, want) {
			t.Fatalf("expected Carbon thinking level picker to contain %s, got:\n%s", want, carbonPicker)
		}
	}
	_ = app.HandleKey(tern.Key{Name: "escape"})

	// Attempting to force `/effort xhigh` on Carbon must be rejected cleanly.
	app.SetOptionByUser("thought_level", "xhigh")
	carbonBarAfter := tern.Plain(tern.View{Dock: app.SnapshotView().Dock}, 120)
	if strings.Contains(carbonBarAfter, "xhigh") {
		t.Fatalf("expected invalid xhigh on Carbon to be rejected, got:\n%s", carbonBarAfter)
	}

	// 3. Switching to Orchestrator (no thought_level) hides effort pill; switching
	// back to Carbon restores Carbon's default ("medium").
	app.SetOptionByUser("model", "gemini-pro-orchestrator-neon")
	orchBar := tern.Plain(tern.View{Dock: app.SnapshotView().Dock}, 120)
	for _, lvl := range []string{"low", "medium", "high", "xhigh"} {
		if strings.Contains(orchBar, " "+lvl+" ") {
			t.Fatalf("expected Orchestrator composer bar to hide effort pill, got:\n%s", orchBar)
		}
	}

	app.SetOptionByUser("model", "gemini-4-carbon")
	restoredBar := tern.Plain(tern.View{Dock: app.SnapshotView().Dock}, 120)
	if !strings.Contains(restoredBar, "medium") {
		t.Fatalf("expected switching Orchestrator -> Carbon to default to medium, got:\n%s", restoredBar)
	}

	// 4. Verify ObserveSessionModels derives exact per-model specs without prefix collision.
	cat := ui.SeedConfigCatalog()
	cat.ObserveSessionModels([]acp.ModelDescriptor{
		{ModelID: "gemini-4-carbon-medium", Name: "Gemini 4 Carbon (Medium)"},
		{ModelID: "gemini-4-carbon-high", Name: "Gemini 4 Carbon (High)"},
		{ModelID: "gemini-4-carbon-low", Name: "Gemini 4 Carbon (Low)"},
		{ModelID: "gemini-pro-orchestrator-neon", Name: "Orchestrator (Neon)"},
		{ModelID: "gemini-pro-orchestrator", Name: "Orchestrator (Carbon)"},
	})
	if spec := cat.ModelThoughts["gemini-pro-orchestrator"]; spec.Supported {
		t.Fatalf("expected gemini-pro-orchestrator Supported=false, got %+v", spec)
	}
	if spec := cat.ModelThoughts["gemini-4-carbon"]; !spec.Supported || spec.DefaultValue != "medium" || len(spec.Options) != 3 {
		t.Fatalf("unexpected derived spec for gemini-4-carbon: %+v", spec)
	}
}

func TestDiscoverLocalSkillsAndFullCommandCompletions(t *testing.T) {
	fakeHome := t.TempDir()
	ws := t.TempDir()

	// 1. Global skill whose folder name differs from YAML `name:` (like `ref-to-pptx-skill` -> `ref-to-pptx`).
	pptxDir := filepath.Join(fakeHome, ".agents", "skills", "ref-to-pptx-skill")
	if err := os.MkdirAll(pptxDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pptxDir, "SKILL.md"), []byte("---\nname: ref-to-pptx\ndescription: >-\n  Create or revise editable\n  PowerPoint presentations.\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 2. Plugin skill (`~/.gemini/config/plugins/gdrive/skills/gdrive/SKILL.md`).
	pluginSkillDir := filepath.Join(fakeHome, ".gemini", "config", "plugins", "gdrive", "skills", "gdrive")
	if err := os.MkdirAll(pluginSkillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pluginSkillDir, "SKILL.md"), []byte("---\nname: gdrive\ndescription: Browse Google Drive files.\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 3. Internal worker-only built-in skill must be filtered out.
	internalBuiltin := filepath.Join(fakeHome, ".gemini", "antigravity", "builtin", "skills", "swarm_monitor")
	if err := os.MkdirAll(internalBuiltin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(internalBuiltin, "SKILL.md"), []byte("---\nname: swarm_monitor\ndescription: ONLY for the native-swarm worker whose brief says it is the monitor.\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	skills := ui.DiscoverLocalSkills(ws, fakeHome)
	names := make(map[string]ui.LocalSkillSpec)
	for _, sk := range skills {
		names[sk.Name] = sk
	}
	if sk, ok := names["ref-to-pptx"]; !ok || !strings.Contains(sk.Description, "Create or revise editable PowerPoint") {
		t.Fatalf("expected ref-to-pptx with folded YAML description, got %+v", names)
	}
	if sk, ok := names["gdrive"]; !ok || sk.Source != "plugin:gdrive" {
		t.Fatalf("expected plugin:gdrive skill, got %+v", names)
	}
	if _, leaked := names["swarm_monitor"]; leaked {
		t.Fatalf("expected internal worker skill swarm_monitor to be filtered out")
	}

	var dyn []ui.BuiltinCommandSpec
	for _, sk := range skills {
		dyn = append(dyn, ui.BuiltinCommandSpec{Name: sk.Name, Description: sk.Description, Hint: sk.Source, TakesArg: true})
	}
	allItems := ui.MatchCommandCompletions("/", dyn)
	if len(allItems) < 25 {
		t.Fatalf("expected full command list (>25 items, not truncated at 12), got %d", len(allItems))
	}
	foundPptx, foundGoal := false, false
	for _, it := range allItems {
		if it.Label == "/ref-to-pptx" {
			foundPptx = true
		}
		if it.Label == "/goal" {
			foundGoal = true
		}
	}
	if !foundPptx || !foundGoal {
		t.Fatalf("expected both /goal and /ref-to-pptx in '/' completions, got %d items", len(allItems))
	}
}

func TestStructuredQuestionsElicitationRoundtrip(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	gotElicReply := make(chan map[string]any, 1)
	app := ui.NewApp(ctx, ui.Options{
		Cwd: t.TempDir(),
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
				elicReplyCh := make(chan map[string]any, 1)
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
					if method == "" && id != nil {
						elicReplyCh <- msg
						continue
					}
					switch method {
					case "initialize":
						// Verify client advertises form elicitation capability!
						params, _ := msg["params"].(map[string]any)
						caps, _ := params["clientCapabilities"].(map[string]any)
						if _, hasElic := caps["elicitation"]; !hasElic {
							t.Errorf("expected clientCapabilities.elicitation to be advertised, got %v", caps)
						}
						send(map[string]any{
							"jsonrpc": "2.0",
							"id":      id,
							"result": map[string]any{
								"protocolVersion": 1,
								"agentInfo":       map[string]any{"name": "Antigravity ACP Server", "version": "1.5.25"},
							},
						})
					case "session/new":
						send(map[string]any{
							"jsonrpc": "2.0",
							"id":      id,
							"result":  map[string]any{"sessionId": "elic-sess-1"},
						})
					case "session/prompt":
						go func(reqID any) {
							send(map[string]any{
								"jsonrpc": "2.0",
								"id":      "q-req-1",
								"method":  "elicitation/create",
								"params": map[string]any{
									"sessionId": "elic-sess-1",
									"title":     "Teamwork Scoping Interview",
									"message":   "Align on project architecture before execution.",
									"requestedSchema": map[string]any{
										"type":     "object",
										"required": []string{"q0", "q1"},
										"properties": map[string]any{
											"q0": map[string]any{
												"type":  "string",
												"title": "Which HTTP framework should we target?",
												"oneOf": []map[string]any{
													{"const": "fastify", "title": "(Recommended) Fastify v5"},
													{"const": "hono", "title": "Hono"},
												},
											},
											"q0_other": map[string]any{
												"type":  "string",
												"title": "Other framework",
											},
											"q1": map[string]any{
												"type":  "array",
												"title": "Which verification gates should run?",
												"items": map[string]any{
													"type": "string",
													"anyOf": []map[string]any{
														{"const": "unit", "title": "Unit tests"},
														{"const": "bench", "title": "Benchmarks"},
														{"const": "e2e", "title": "Playwright E2E"},
													},
												},
											},
										},
									},
								},
							})
							reply := <-elicReplyCh
							gotElicReply <- reply
							send(map[string]any{
								"jsonrpc": "2.0",
								"id":      reqID,
								"result":  map[string]any{"stopReason": "end_turn"},
							})
						}(id)
					}
				}
			}()
			return acp.NewClientOverIO(bctx, clientInR, clientOutW, cfg), nil
		},
	})
	defer app.Shutdown()

	app.SubmitPrompt("/teamwork Migrate service")

	// Wait for inline Dock questionnaire panel to replace composer without any Layer modal.
	deadline := time.Now().Add(2 * time.Second)
	sawQuestions := false
	for time.Now().Before(deadline) {
		v := app.SnapshotView()
		if v.Layer == nil {
			plain := tern.Plain(tern.View{Dock: v.Dock}, 120)
			if strings.Contains(plain, "Teamwork Scoping Interview") && strings.Contains(plain, "Fastify v5") {
				sawQuestions = true
				break
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !sawQuestions {
		t.Fatal("expected inline Dock questionnaire panel for Teamwork interview")
	}

	// Step 1 (`q0`): Recommended option "fastify" is pre-selected; press Enter to advance to `q1`.
	_ = app.HandleKey(tern.Key{Name: "enter"})
	// Step 2 (`q1`, multi-select): toggle option 1 ("unit") and option 3 ("e2e"), then press Enter to submit!
	_ = app.HandleKey(tern.Key{Name: "1", Text: "1"})
	_ = app.HandleKey(tern.Key{Name: "3", Text: "3"})
	_ = app.HandleKey(tern.Key{Name: "enter"})

	select {
	case reply := <-gotElicReply:
		res, _ := reply["result"].(map[string]any)
		if res["action"] != "accept" {
			t.Fatalf("expected action=accept, got %v", res)
		}
		content, _ := res["content"].(map[string]any)
		if content["q0"] != "fastify" {
			t.Fatalf("expected q0=fastify, got %v", content)
		}
		q1Raw, _ := content["q1"].([]any)
		if len(q1Raw) != 2 || q1Raw[0] != "unit" || q1Raw[1] != "e2e" {
			t.Fatalf("expected q1=[unit e2e], got %v", content["q1"])
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for structured elicitation response")
	}
}

func TestSwarmBoardOverviewArtifactsAndSubagentNavigation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	ws := t.TempDir()
	brainRoot := t.TempDir()
	coordSessionID := "coord-sess-1"
	workerSessionID := "worker-verifier-1"

	// Populate realistic `.system_generated/swarm/{members.json, board.jsonl, plan.json}`
	// and a Teamwork draft artifact in `<brainRoot>/<coordSessionID>/`.
	sessDir := filepath.Join(brainRoot, coordSessionID)
	swarmDir := filepath.Join(sessDir, ".system_generated", "swarm")
	if err := os.MkdirAll(swarmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	membersJSON := `{
		"title": "API Validation Swarm",
		"members": {
			"coordinator": {"conversation_id": "coord-sess-1", "role": "coordinator", "wake_mode": "mentions", "model": "gemini-4-carbon"},
			"users-api":   {"conversation_id": "worker-users-1", "role": "worker", "wake_mode": "working", "workspace_mode": "share", "model": "gemini-4-carbon"},
			"verifier":    {"conversation_id": "worker-verifier-1", "role": "worker", "wake_mode": "mentions", "wait_since": 2, "last_read_seq": 2, "model": "claude-sonnet-5-5"}
		}
	}`
	boardJSONL := strings.Join([]string{
		`{"seq":1,"agent":"coordinator","text":"@users-api Add Zod validation to /users endpoint.","time":"2026-12-06 14:00:01"}`,
		`{"seq":2,"agent":"users-api","text":"@verifier [done] Added validation and 6 unit tests.","time":"2026-12-06 14:02:15"}`,
	}, "\n") + "\n"
	planJSON := `{
		"goal": {"title": "Validate all REST endpoints", "line": "Zero regressions and 100% schema coverage."},
		"tasks": {"users-api": "Validate /users route", "verifier": "Run test suite and audit diffs"},
		"threads": [{"id": "t1", "title": "Route Validation & Audit", "goal": "Validate handlers and verify tests.", "tasks": ["users-api", "verifier"]}]
	}`
	_ = os.WriteFile(filepath.Join(swarmDir, "members.json"), []byte(membersJSON), 0o644)
	_ = os.WriteFile(filepath.Join(swarmDir, "board.jsonl"), []byte(boardJSONL), 0o644)
	_ = os.WriteFile(filepath.Join(swarmDir, "plan.json"), []byte(planJSON), 0o644)

	_ = os.WriteFile(filepath.Join(sessDir, "teamwork_prompt_draft.md"), []byte("# Milestone Plan\n\n1. Schema validation\n2. Integration audit\n"), 0o644)
	_ = os.WriteFile(filepath.Join(sessDir, "teamwork_prompt_draft.md.metadata.json"), []byte(`{"summary":"Teamwork Milestone Draft","userFacing":true,"requestFeedback":true}`), 0o644)

	app := ui.NewApp(ctx, ui.Options{
		Cwd:        ws,
		BrainRoots: []string{brainRoot},
		ResumeID:   coordSessionID,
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
							"result":  map[string]any{"protocolVersion": 1, "agentInfo": map[string]any{"name": "agy", "version": "1.5.25"}},
						})
					case "session/load":
						sid, _ := params["sessionId"].(string)
						send(map[string]any{
							"jsonrpc": "2.0",
							"method":  "session/update",
							"params": map[string]any{
								"sessionId": sid,
								"update": map[string]any{
									"sessionUpdate": "agent_message_chunk",
									"content":       map[string]any{"type": "text", "text": "Loaded session " + sid},
								},
							},
						})
						send(map[string]any{
							"jsonrpc": "2.0",
							"id":      id,
							"result":  map[string]any{"sessionId": sid},
						})
					}
				}
			}()
			return acp.NewClientOverIO(bctx, clientInR, clientOutW, cfg), nil
		},
	})
	defer app.Shutdown()

	// Load coordinator session explicitly so Swarm & Artifacts sync from BrainRoots.
	app.SubmitPrompt("/resume " + coordSessionID)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		dockPlain := tern.Plain(tern.View{Dock: app.SnapshotView().Dock}, 140)
		if strings.Contains(dockPlain, "API Validation Swarm") && strings.Contains(dockPlain, "Teamwork Draft") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	dockPlain := tern.Plain(tern.View{Dock: app.SnapshotView().Dock}, 140)
	if !strings.Contains(dockPlain, "API Validation Swarm") || !strings.Contains(dockPlain, "1 worker") {
		t.Fatalf("expected compact collapsed Swarm status row in Dock, got:\n%s", dockPlain)
	}
	if !strings.Contains(dockPlain, "Teamwork Draft") {
		t.Fatalf("expected Teamwork Draft artifact banner in Dock, got:\n%s", dockPlain)
	}

	// Verify Alt+X hides the Swarm status row immediately even while a worker is active,
	// and pressing Alt+X again restores it.
	_ = app.HandleKey(tern.Key{Name: "x", Alt: true})
	hiddenDock := tern.Plain(tern.View{Dock: app.SnapshotView().Dock}, 140)
	if strings.Contains(hiddenDock, "API Validation Swarm") {
		t.Fatalf("expected Alt+X to hide Swarm status row immediately, got:\n%s", hiddenDock)
	}
	_ = app.HandleKey(tern.Key{Name: "x", Alt: true})

	// Open `/swarm board` and verify 3-pane board + Overview tab + filter + zoom!
	app.SubmitPrompt("/swarm board")
	time.Sleep(25 * time.Millisecond)
	boardPlain := tern.Plain(tern.View{Layer: app.SnapshotView().Layer}, 160)
	for _, want := range []string{"API Validation Swarm", "Roster (3)", "Board Feed (2)", "Added validation and 6 unit tests"} {
		if !strings.Contains(boardPlain, want) {
			t.Fatalf("expected Swarm Board to contain %q, got:\n%s", want, boardPlain)
		}
	}

	// Press '2' to switch to Overview tab and verify `plan.json` threads & goal render!
	_ = app.HandleKey(tern.Key{Name: "2", Text: "2"})
	ovPlain := tern.Plain(tern.View{Layer: app.SnapshotView().Layer}, 160)
	for _, want := range []string{"Validate all REST endpoints", "Route Validation & Audit"} {
		if !strings.Contains(ovPlain, want) {
			t.Fatalf("expected Swarm Overview tab to contain %q, got:\n%s", want, ovPlain)
		}
	}
	// Close Swarm Board with 'q'.
	_ = app.HandleKey(tern.Key{Name: "q", Text: "q"})

	// Open `/artifact` viewer and verify Markdown plan content renders!
	app.OpenArtifactViewer()
	artPlain := tern.Plain(tern.View{Layer: app.SnapshotView().Layer}, 140)
	if !strings.Contains(artPlain, "teamwork_prompt_draft.md") || !strings.Contains(artPlain, "Schema validation") {
		t.Fatalf("expected Artifact Viewer to show draft Markdown, got:\n%s", artPlain)
	}
	_ = app.HandleKey(tern.Key{Name: "escape"})

	// Jump into `@verifier` subagent conversation and return via `Alt+B` breadcrumb!
	app.JumpToSubagentSession(workerSessionID, "@verifier")
	crumbPlain := tern.Plain(tern.View{Dock: app.SnapshotView().Dock}, 140)
	if !strings.Contains(crumbPlain, "Viewing @verifier") {
		t.Fatalf("expected subagent breadcrumb bar when viewing @verifier, got:\n%s", crumbPlain)
	}
	_ = app.HandleKey(tern.Key{Name: "b", Alt: true})
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if app.SessionID() == coordSessionID {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if app.SessionID() != coordSessionID {
		t.Fatalf("expected Alt+B to return to coordinator session %q, got %q", coordSessionID, app.SessionID())
	}
}

func TestVisualShowcaseInTernShot(t *testing.T) {
	mode := os.Getenv("TAGY_VISUAL_DEMO")
	if mode == "" {
		t.Skip("set TAGY_VISUAL_DEMO=welcome|chat|swarm|overview|questions to render live in tern shot")
	}

	ctx := context.Background()
	tty := ui.NewTTYWriter(os.Stdout)
	sess, err := tern.Connect(ctx, tern.Options{
		App:      "agy",
		Version:  "0.1.0",
		Features: []string{tern.FeatureEdit, tern.FeatureUndo, tern.FeatureSend},
		Out:      tty,
		MakeRaw:  ui.MakeRawTerminal,
	})
	if err != nil {
		t.Fatalf("tern.Connect: %v", err)
	}
	defer sess.Close()

	if mode == "welcome" {
		fakeHome := t.TempDir()
		cfgDir := filepath.Join(fakeHome, ".gemini", "antigravity-cli")
		_ = os.MkdirAll(cfgDir, 0o755)
		_ = os.WriteFile(filepath.Join(cfgDir, "settings.json"), []byte(`{"model":"Gemini 4 Neon (High)","agentMode":"auto"}`), 0o644)
		app := ui.NewApp(ctx, ui.Options{
			Cwd:           "D:/projects/tern-agy",
			HomeDir:       fakeHome,
			InitialModel:  "gemini-4-neon",
			InitialEffort: "high",
			InitialMode:   "auto",
			StartBackend: func(bctx context.Context, cfg acp.Config) (*acp.Client, error) {
				return nil, os.ErrInvalid
			},
		})
		_ = app.RunTSP(sess, tty)
		return
	}

	if mode == "chat" {
		fakeHome := t.TempDir()
		cfgDir := filepath.Join(fakeHome, ".gemini", "antigravity-cli")
		_ = os.MkdirAll(cfgDir, 0o755)
		_ = os.WriteFile(filepath.Join(cfgDir, "settings.json"), []byte(`{"model":"Gemini 4 Neon (High)","agentMode":"auto"}`), 0o644)
		sid := "demo-chat-1"
		app := ui.NewApp(ctx, ui.Options{
			Cwd:           "D:/projects/tern-agy",
			HomeDir:       fakeHome,
			InitialModel:  "gemini-4-neon",
			InitialEffort: "high",
			InitialMode:   "auto",
			ResumeID:      sid,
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
					opts := ui.SeedConfigCatalog()
					opts.ApplyModelSelection("gemini-4-neon", "high")
					for {
						line, err := rd.ReadBytes('\n')
						if err != nil {
							return
						}
						var msg map[string]any
						_ = json.Unmarshal(line, &msg)
						method, _ := msg["method"].(string)
						id := msg["id"]
						switch method {
						case "initialize":
							send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"protocolVersion": 1, "agentInfo": map[string]any{"name": "agy", "version": "1.5.25"}}})
						case "session/load":
							send(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{
								"sessionId": sid,
								"update": map[string]any{
									"sessionUpdate": "user_message_chunk",
									"content":       map[string]any{"type": "text", "text": "Fix mode persistence so switching agent mode survives restarts and /resume."},
								},
							}})
							send(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{
								"sessionId": sid,
								"update": map[string]any{
									"sessionUpdate": "agent_thought_chunk",
									"content":       map[string]any{"type": "text", "text": "Checking settings.json sync in internal/ui/logo.go and session/load mode synchronization in internal/ui/state.go."},
								},
							}})
							send(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{
								"sessionId": sid,
								"update": map[string]any{
									"sessionUpdate": "tool_call",
									"toolCallId":    "tc-read-1",
									"name":          "read_file",
									"title":         "Read internal/ui/logo.go",
									"kind":          "read",
									"status":        "completed",
									"locations":     []map[string]any{{"path": "D:/projects/tern-agy/internal/ui/logo.go", "line": 60}},
								},
							}})
							send(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{
								"sessionId": sid,
								"update": map[string]any{
									"sessionUpdate": "tool_call",
									"toolCallId":    "tc-edit-1",
									"name":          "edit_file",
									"title":         "Edit internal/ui/logo.go",
									"kind":          "edit",
									"status":        "completed",
									"locations":     []map[string]any{{"path": "D:/projects/tern-agy/internal/ui/logo.go", "line": 146}},
									"content": []map[string]any{{
										"type":    "diff",
										"path":    "D:/projects/tern-agy/internal/ui/logo.go",
										"oldText": "func WriteLocalAgyModelDefault(homeDir, modelLabel, effortValue string) error {\n\t// Only model was synced previously\n\treturn nil\n}",
										"newText": "func WriteLocalAgyModeDefault(homeDir, modeValue string) error {\n\tstored := strings.ToLower(strings.TrimSpace(modeValue))\n\tif stored == \"default\" {\n\t\tstored = \"\"\n\t}\n\treturn updateLocalAgySettings(homeDir, func(doc map[string]any) bool {\n\t\tdoc[\"agentMode\"] = stored\n\t\tdelete(doc, \"mode\")\n\t\treturn true\n\t})\n}",
									}},
								},
							}})
							send(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{
								"sessionId": sid,
								"update": map[string]any{
									"sessionUpdate": "tool_call",
									"toolCallId":    "tc-run-1",
									"name":          "run_command",
									"title":         "go test -count=1 ./...",
									"kind":          "execute",
									"status":        "completed",
									"args":          map[string]any{"CommandLine": "go test -count=1 ./..."},
									"content":       []map[string]any{{"type": "content", "content": map[string]any{"type": "text", "text": "ok  github.com/XYZ1024-alt/tern-agy/cmd/tagy\nok  github.com/XYZ1024-alt/tern-agy/internal/acp\nok  github.com/XYZ1024-alt/tern-agy/internal/ui"}}},
								},
							}})
							send(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{
								"sessionId": sid,
								"update": map[string]any{
									"sessionUpdate": "agent_message_chunk",
									"content":       map[string]any{"type": "text", "text": "Fixed agent mode persistence across restarts, new sessions, and `/resume`:\n\n- **Bi-directional `settings.json` sync**: `Shift+Tab` and `/mode` now write `agentMode` atomically (storing `\"\"` for `default` per native `agy` conventions).\n- **Session resume & fork sync**: Re-applies your active execution mode after `session/load` and `session/fork`, draining queued ACP updates via `FlushNotifications`.\n- **Regression suite**: Added `TestAgentModePersistsAcrossRestartsNewSessionAndResume` — all packages pass."},
								},
							}})
							send(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{
								"sessionId": sid,
								"update": map[string]any{
									"sessionUpdate": "usage_update",
									"used":          68420,
									"size":          1048576,
								},
							}})
							send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{
								"sessionId":     sid,
								"configOptions": opts.Options,
							}})
						}
					}
				}()
				return acp.NewClientOverIO(bctx, clientInR, clientOutW, cfg), nil
			},
		})
		_ = app.RunTSP(sess, tty)
		return
	}

	brainRoot := t.TempDir()
	sid := "demo-swarm-1"
	sDir := filepath.Join(brainRoot, sid, ".system_generated", "swarm")
	_ = os.MkdirAll(sDir, 0o755)
	_ = os.WriteFile(filepath.Join(sDir, "members.json"), []byte(`{
		"title": "Homepage Thumbnails & Canvas Perf",
		"members": {
			"coordinator":    {"conversation_id": "demo-swarm-1", "role": "coordinator", "wake_mode": "mentions", "model": "gemini-4-neon"},
			"thumb-backend":  {"conversation_id": "w-1", "role": "worker", "wake_mode": "working", "workspace_mode": "share", "model": "gemini-4-neon"},
			"thumb-frontend": {"conversation_id": "w-2", "role": "worker", "wake_mode": "working", "workspace_mode": "share", "model": "gemini-4-carbon"},
			"verifier":       {"conversation_id": "w-3", "role": "worker", "wake_mode": "mentions", "wait_since": 2, "last_read_seq": 2, "model": "claude-sonnet-5-5"},
			"monitor":        {"conversation_id": "w-4", "role": "worker", "wake_mode": "anything", "wait_since": 2, "last_read_seq": 2, "model": "gemini-4-carbon"}
		}
	}`), 0o644)
	post1, _ := json.Marshal(map[string]any{
		"seq":   1,
		"agent": "coordinator",
		"text":  "@thumb-backend @thumb-frontend Split backend projection endpoint and frontend HTML renderer.\n\n### Contract\n- Endpoint: `GET /api/v1/canvas-projects/:id/thumbnail`\n- Cache: Weak ETag `W/\"thumb-<id>-<rev>\"`",
		"time":  "2026-12-06 14:10:02",
	})
	post2, _ := json.Marshal(map[string]any{
		"seq":   2,
		"agent": "thumb-backend",
		"text":  "@verifier [done] Implemented lightweight thumbnail projection and 12 unit tests (`go test -race ./...` all green).\n\n### Verification\n- Projection DTO size reduced from **1.8 MB** to **4.2 KB**\n- Zero data races under 50 concurrent requests",
		"time":  "2026-12-06 14:12:44",
	})
	_ = os.WriteFile(filepath.Join(sDir, "board.jsonl"), append(append(post1, '\n'), append(post2, '\n')...), 0o644)
	_ = os.WriteFile(filepath.Join(sDir, "plan.json"), []byte(`{
		"goal": {"title": "Eliminate N+1 canvas fetches & foreignObject lag", "line": "Serve compact projections and verify zero regressions."},
		"tasks": {"thumb-backend": "Add thumbnail projection endpoint", "thumb-frontend": "Replace foreignObject cards", "verifier": "Audit diffs & run race suite", "monitor": "Watch board for stalls"},
		"threads": [
			{"id": "t1", "title": "Thumbnail Projection Pipeline", "goal": "Backend DTO + pure HTML card renderer.", "tasks": ["thumb-backend", "thumb-frontend"]},
			{"id": "t2", "title": "Verification & Stall Guard", "goal": "Full test suite & race checks.", "tasks": ["verifier", "monitor"]}
		]
	}`), 0o644)
	_ = os.WriteFile(filepath.Join(brainRoot, sid, "teamwork_prompt_draft.md"), []byte("# Teamwork Milestone Plan\n\n- **M1**: Thumbnail API\n- **M2**: Pure HTML Cards\n"), 0o644)
	_ = os.WriteFile(filepath.Join(brainRoot, sid, "teamwork_prompt_draft.md.metadata.json"), []byte(`{"summary":"Teamwork Milestone Plan (Ready for Review)","userFacing":true,"requestFeedback":true}`), 0o644)

	app := ui.NewApp(ctx, ui.Options{
		Cwd:        "D:/projects/tern-agy",
		BrainRoots: []string{brainRoot},
		ResumeID:   sid,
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
					_ = json.Unmarshal(line, &msg)
					method, _ := msg["method"].(string)
					id := msg["id"]
					switch method {
					case "initialize":
						send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"protocolVersion": 1, "agentInfo": map[string]any{"name": "agy", "version": "1.5.25"}}})
					case "session/load":
						send(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{
							"sessionId": sid,
							"update": map[string]any{
								"sessionUpdate": "plan",
								"entries": []map[string]any{
									{"content": "Design lightweight thumbnail DTO", "status": "completed"},
									{"content": "Implement parallel backend & frontend workers", "status": "in_progress"},
									{"content": "Run verifier race & E2E audit", "status": "pending"},
								},
							},
						}})
						send(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{
							"sessionId": sid,
							"update": map[string]any{
								"sessionUpdate": "usage_update",
								"used":          43400,
								"size":          1048576,
							},
						}})
						send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"sessionId": sid}})
						if mode == "questions" {
							go func() {
								time.Sleep(150 * time.Millisecond)
								send(map[string]any{
									"jsonrpc": "2.0",
									"id":      "q1",
									"method":  "elicitation/create",
									"params": map[string]any{
										"sessionId": sid,
										"title":     "Teamwork Scoping Interview",
										"message":   "Align on milestone verification before spawning the team.",
										"requestedSchema": map[string]any{
											"type":     "object",
											"required": []string{"q0"},
											"properties": map[string]any{
												"q0": map[string]any{
													"type":        "string",
													"title":       "How should workers isolate concurrent repository edits?",
													"description": "Choose workspace isolation strategy for parallel authors.",
													"oneOf": []map[string]any{
														{"const": "share", "title": "(Recommended) Shared storage worktrees (`workspace: share`)"},
														{"const": "branch", "title": "Full isolated git clones (`workspace: branch`)"},
														{"const": "inherit", "title": "Single shared working tree (`workspace: inherit`)"},
													},
												},
												"q0_other": map[string]any{"type": "string", "title": "Custom strategy"},
											},
										},
									},
								})
							}()
						}
					}
				}
			}()
			return acp.NewClientOverIO(bctx, clientInR, clientOutW, cfg), nil
		},
	})
	if mode == "swarm" {
		go func() {
			time.Sleep(180 * time.Millisecond)
			app.SubmitPrompt("/swarm board")
		}()
	} else if mode == "overview" {
		go func() {
			time.Sleep(180 * time.Millisecond)
			app.SubmitPrompt("/swarm board")
			time.Sleep(60 * time.Millisecond)
			_ = app.HandleKey(tern.Key{Name: "2", Text: "2"})
		}()
	} else if mode == "artifact" {
		go func() {
			time.Sleep(180 * time.Millisecond)
			app.OpenArtifactViewer()
		}()
	}
	_ = app.RunTSP(sess, tty)
}

func TestDefaultModelPersistsAcrossRestartsAndResumes(t *testing.T) {
	fakeHome := t.TempDir()
	ws := t.TempDir()
	cfgDir := filepath.Join(fakeHome, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	settingsPath := filepath.Join(cfgDir, "settings.json")
	initialSettings := `{
  "model": "Gemini 4 Hydrogen (Medium)",
  "trustedWorkspaces": [
    "C:\\Users\\demo"
  ]
}`
	if err := os.WriteFile(settingsPath, []byte(initialSettings), 0o644); err != nil {
		t.Fatal(err)
	}

	noopBackend := func(ctx context.Context, cfg acp.Config) (*acp.Client, error) {
		return nil, os.ErrInvalid
	}

	// 1. Launch #1: reads Hydrogen (Medium) from settings.json, user switches to
	//    Gemini 4 Carbon + High WITHOUT sending any prompt, then exits immediately.
	app1 := ui.NewApp(context.Background(), ui.Options{
		Cwd:          ws,
		HomeDir:      fakeHome,
		StartBackend: noopBackend,
	})
	bar1 := tern.Plain(tern.View{Dock: app1.SnapshotView().Dock}, 120)
	if !strings.Contains(bar1, "Hydrogen") || !strings.Contains(bar1, "medium") {
		t.Fatalf("expected initial launch to reflect settings.json Hydrogen + medium, got:\n%s", bar1)
	}
	app1.SetOptionByUser("model", "gemini-4-carbon")
	app1.SetOptionByUser("thought_level", "high")
	app1.Shutdown()

	// Verify settings.json was updated to native `agy` format while preserving `trustedWorkspaces`.
	rawAfter1, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	var parsedSettings map[string]any
	if err := json.Unmarshal(rawAfter1, &parsedSettings); err != nil {
		t.Fatal(err)
	}
	if parsedSettings["model"] != "Gemini 4 Carbon (High)" {
		t.Fatalf("expected settings.json model = %q, got %v", "Gemini 4 Carbon (High)", parsedSettings["model"])
	}
	if tw, ok := parsedSettings["trustedWorkspaces"].([]any); !ok || len(tw) != 1 {
		t.Fatalf("expected trustedWorkspaces preserved in settings.json, got %v", parsedSettings["trustedWorkspaces"])
	}

	// 2. Launch #2: restart must immediately default to Gemini 4 Carbon + high!
	app2 := ui.NewApp(context.Background(), ui.Options{
		Cwd:          ws,
		HomeDir:      fakeHome,
		StartBackend: noopBackend,
	})
	bar2 := tern.Plain(tern.View{Dock: app2.SnapshotView().Dock}, 120)
	if !strings.Contains(bar2, "Carbon") || !strings.Contains(bar2, "high") {
		t.Fatalf("expected restarted app to keep Gemini 4 Carbon + high, got:\n%s", bar2)
	}
	// User switches to Gemini 4 Neon + xhigh ("Extra"), then exits.
	app2.SetOptionByUser("model", "gemini-4-neon")
	app2.SetOptionByUser("thought_level", "xhigh")
	app2.Shutdown()

	defsAfter2 := ui.ReadLocalAgyDefaults(fakeHome)
	if defsAfter2.FullModel != "Gemini 4 Neon (XHigh)" || defsAfter2.Effort != "xhigh" {
		t.Fatalf("expected Neon (XHigh) roundtrip in settings.json, got %+v", defsAfter2)
	}

	// 3. Launch #3: user resumes an older conversation whose backend defaults
	//    report Claude Sonnet 5.5 (`low`). `ensureConnectedAndLoad` must re-apply
	//    the user's configured Neon + xhigh preference onto the resumed session
	//    and keep `settings.json` intact!
	app3 := ui.NewApp(context.Background(), ui.Options{
		Cwd:     ws,
		HomeDir: fakeHome,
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
				cur := ui.SeedConfigCatalog()
				cur.ApplyModelSelection("claude-sonnet-5-5", "low")
				for {
					line, err := rd.ReadBytes('\n')
					if err != nil {
						return
					}
					var msg map[string]any
					_ = json.Unmarshal(line, &msg)
					method, _ := msg["method"].(string)
					id := msg["id"]
					params, _ := msg["params"].(map[string]any)
					switch method {
					case "initialize":
						send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"protocolVersion": 1, "agentInfo": map[string]any{"name": "agy", "version": "1.5.25"}}})
					case "session/load":
						send(map[string]any{
							"jsonrpc": "2.0",
							"id":      id,
							"result": map[string]any{
								"sessionId":     "old-sonnet-sess",
								"configOptions": cur.Options,
							},
						})
					case "session/set_config_option":
						cid, _ := params["configId"].(string)
						val, _ := params["value"].(string)
						switch cid {
						case "model":
							cur.ApplyModelSelection(val, cur.PreferredEffort)
						case "thought_level":
							for i := range cur.Options {
								if cur.Options[i].ID == "thought_level" {
									cur.Options[i].CurrentValue = val
								}
							}
						case "mode":
							for i := range cur.Options {
								if cur.Options[i].ID == "mode" {
									cur.Options[i].CurrentValue = val
								}
							}
						}
						send(map[string]any{
							"jsonrpc": "2.0",
							"id":      id,
							"result":  map[string]any{"configOptions": cur.Options},
						})
					}
				}
			}()
			return acp.NewClientOverIO(bctx, clientInR, clientOutW, cfg), nil
		},
	})
	app3.SubmitPrompt("/resume old-sonnet-sess")
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if app3.SessionID() == "old-sonnet-sess" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	bar3 := tern.Plain(tern.View{Dock: app3.SnapshotView().Dock}, 120)
	if !strings.Contains(bar3, "Neon") || !strings.Contains(bar3, "xhigh") {
		t.Fatalf("expected resumed session to keep user's configured Neon + xhigh, got:\n%s", bar3)
	}
	app3.Shutdown()

	// 4. Launch #4: fresh window must STILL default to Neon + xhigh (not Sonnet),
	//    and even if `session/new` initially reports a transient Hydrogen config push,
	//    `ensureSession` must keep Neon + xhigh without reverting!
	sawSetModel := make(chan string, 2)
	app4 := ui.NewApp(context.Background(), ui.Options{
		Cwd:     ws,
		HomeDir: fakeHome,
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
				curOpts := ui.SeedConfigCatalog()
				curOpts.ApplyModelSelection("gemini-4-hydrogen", "medium")
				for {
					line, err := rd.ReadBytes('\n')
					if err != nil {
						return
					}
					var msg map[string]any
					_ = json.Unmarshal(line, &msg)
					method, _ := msg["method"].(string)
					id := msg["id"]
					params, _ := msg["params"].(map[string]any)
					switch method {
					case "initialize":
						send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"protocolVersion": 1, "agentInfo": map[string]any{"name": "agy", "version": "1.5.25"}}})
					case "session/new":
						// Simulate transient `config_option_update` arriving BEFORE `session/new` response!
						send(map[string]any{
							"jsonrpc": "2.0",
							"method":  "session/update",
							"params": map[string]any{
								"sessionId": "fresh-sess-4",
								"update": map[string]any{
									"sessionUpdate": "config_option_update",
									"configOptions": curOpts.Options,
								},
							},
						})
						send(map[string]any{
							"jsonrpc": "2.0",
							"id":      id,
							"result": map[string]any{
								"sessionId":     "fresh-sess-4",
								"configOptions": curOpts.Options,
							},
						})
					case "session/set_config_option":
						cid, _ := params["configId"].(string)
						val, _ := params["value"].(string)
						if cid == "model" {
							curOpts.ApplyModelSelection(val, "xhigh")
							sawSetModel <- val
						} else if cid == "thought_level" {
							for i := range curOpts.Options {
								if curOpts.Options[i].ID == "thought_level" {
									curOpts.Options[i].CurrentValue = val
								}
							}
						}
						send(map[string]any{
							"jsonrpc": "2.0",
							"id":      id,
							"result":  map[string]any{"configOptions": curOpts.Options},
						})
					case "session/prompt":
						send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"stopReason": "end_turn"}})
					}
				}
			}()
			return acp.NewClientOverIO(bctx, clientInR, clientOutW, cfg), nil
		},
	})
	defer app4.Shutdown()

	bar4 := tern.Plain(tern.View{Dock: app4.SnapshotView().Dock}, 120)
	if !strings.Contains(bar4, "Neon") || !strings.Contains(bar4, "xhigh") {
		t.Fatalf("expected fresh launch #4 after resume to still default to Neon + xhigh, got:\n%s", bar4)
	}

	app4.SubmitPrompt("hello")
	select {
	case appliedModel := <-sawSetModel:
		if appliedModel != "gemini-4-neon" {
			t.Fatalf("expected ensureSession to apply gemini-4-neon, got %q", appliedModel)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for ensureSession to sync user's preferred model")
	}
	bar4After := tern.Plain(tern.View{Dock: app4.SnapshotView().Dock}, 120)
	if !strings.Contains(bar4After, "Neon") || !strings.Contains(bar4After, "xhigh") {
		t.Fatalf("expected composer bar to stay on Neon + xhigh after session creation, got:\n%s", bar4After)
	}
}

func TestLeakedTSPFrameScrubbedAndContextModal(t *testing.T) {
	// 1. Character-by-character arrival of a split TSP OSC 877 frame must be completely scrubbed.
	var comp ui.Composer
	comp.Insert("hello ")
	leaked := "]877;tsp;e;{\"ev\":\"ack\",\"sf\":\"s1\",\"s\":283}\x07"
	for _, r := range leaked {
		comp.Insert(string(r))
	}
	comp.Insert("world")
	if got := comp.String(); got != "hello world" {
		t.Fatalf("expected split TSP OSC 877 frame to be completely scrubbed, got %q", got)
	}

	// 2. Bulk paste/edit containing a headless TSP frame must also be scrubbed while keeping normal brackets/JSON.
	var comp2 ui.Composer
	comp2.Insert("arr[0] = {\"ok\": true}")
	if got := comp2.String(); got != "arr[0] = {\"ok\": true}" {
		t.Fatalf("normal code brackets/JSON must remain untouched, got %q", got)
	}
	comp2.Insert("]877;tsp;e;{\"ev\":\"ack\",\"sf\":\"s1\",\"s\":99}")
	if got := comp2.String(); got != "arr[0] = {\"ok\": true}" {
		t.Fatalf("expected bulk TSP fragment scrubbed, got %q", got)
	}

	// 3. `/context` opens the centered Context Window overlay in Layer while keeping Dock composer stationary.
	app := ui.NewApp(context.Background(), ui.Options{
		Cwd: t.TempDir(),
		StartBackend: func(ctx context.Context, cfg acp.Config) (*acp.Client, error) {
			return nil, os.ErrInvalid
		},
	})
	defer app.Shutdown()

	app.SubmitPrompt("/context")
	if app.SnapshotView().Layer == nil {
		t.Fatal("expected /context to render as a centered Layer overlay")
	}
	layerCtxPlain := tern.Plain(tern.View{Layer: app.SnapshotView().Layer}, 120)
	for _, want := range []string{"Context Window", "Active Context", "Remaining", "Model Limit"} {
		if !strings.Contains(layerCtxPlain, want) {
			t.Fatalf("expected /context Layer overlay to contain %q, got:\n%s", want, layerCtxPlain)
		}
	}

	// 4. `/clear` keeps the user's selected model & effort intact, and `!<cmd>` executes locally without spawning backend!
	_ = app.HandleKey(tern.Key{Name: "escape"})
	app.SetOptionByUser("model", "gemini-4-carbon")
	app.SetOptionByUser("thought_level", "high")
	app.SubmitPrompt("/clear")
	time.Sleep(30 * time.Millisecond)
	dockAfterClear := tern.Plain(tern.View{Dock: app.SnapshotView().Dock}, 120)
	if !strings.Contains(dockAfterClear, "Carbon") || !strings.Contains(dockAfterClear, "high") {
		t.Fatalf("expected /clear to preserve selected Carbon + high model, got:\n%s", dockAfterClear)
	}

	app.SubmitPrompt("!echo tagy-bang-ok")
	deadline := time.Now().Add(3 * time.Second)
	sawBangOut := false
	for time.Now().Before(deadline) {
		mainPlain := tern.Plain(tern.View{Main: app.SnapshotView().Main}, 140)
		if strings.Contains(mainPlain, "tagy-bang-ok") {
			sawBangOut = true
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !sawBangOut {
		t.Fatalf("expected !echo command output in transcript, got:\n%s", tern.Plain(tern.View{Main: app.SnapshotView().Main}, 140))
	}
}

func TestCtrlVPastesImagesFilesAndText(t *testing.T) {
	ws := t.TempDir()
	codeFile := filepath.Join(ws, "internal", "demo.go")
	if err := os.MkdirAll(filepath.Dir(codeFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(codeFile, []byte("package demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	jpgFile := filepath.Join(ws, "photo.jpg")
	fakeJPG := []byte{0xFF, 0xD8, 0xFF, 0xD9}
	if err := os.WriteFile(jpgFile, fakeJPG, 0o644); err != nil {
		t.Fatal(err)
	}

	var currentClip ui.ClipboardPayload
	var mu sync.Mutex
	setClip := func(p ui.ClipboardPayload) {
		mu.Lock()
		currentClip = p
		mu.Unlock()
	}

	promptBlocksCh := make(chan []any, 2)
	app := ui.NewApp(context.Background(), ui.Options{
		Cwd: ws,
		ReadClipboard: func(ctx context.Context, preferImage bool) (ui.ClipboardPayload, error) {
			mu.Lock()
			defer mu.Unlock()
			return currentClip, nil
		},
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
					_ = json.Unmarshal(line, &msg)
					method, _ := msg["method"].(string)
					id := msg["id"]
					params, _ := msg["params"].(map[string]any)
					switch method {
					case "initialize":
						send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"protocolVersion": 1, "agentInfo": map[string]any{"name": "agy", "version": "1.5.25"}}})
					case "session/new":
						send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"sessionId": "clip-sess"}})
					case "session/prompt":
						if arr, ok := params["prompt"].([]any); ok {
							promptBlocksCh <- arr
						}
						send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"stopReason": "end_turn"}})
					}
				}
			}()
			return acp.NewClientOverIO(bctx, clientInR, clientOutW, cfg), nil
		},
	})
	defer app.Shutdown()

	// 1. Ctrl+V with screenshot PNG in clipboard attaches an `omp.composer.chips` image thumbnail in Dock!
	fakePNG := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0x00}
	setClip(ui.ClipboardPayload{ImagePNG: fakePNG})
	_ = app.HandleKey(tern.Key{Name: "v", Ctrl: true})

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(tern.Plain(tern.View{Dock: app.SnapshotView().Dock}, 120), "Image #1") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !strings.Contains(tern.Plain(tern.View{Dock: app.SnapshotView().Dock}, 120), "Image #1") {
		t.Fatalf("expected Ctrl+V screenshot to render Image #1 thumbnail in composer, got:\n%s", tern.Plain(tern.View{Dock: app.SnapshotView().Dock}, 120))
	}

	// Backspace on an empty composer drops the last attached image, just like `omp`!
	_ = app.HandleKey(tern.Key{Name: "backspace"})
	if strings.Contains(tern.Plain(tern.View{Dock: app.SnapshotView().Dock}, 120), "Image #1") {
		t.Fatalf("expected Backspace on empty composer to remove Image #1 thumbnail")
	}
	// Paste screenshot back in.
	_ = app.HandleKey(tern.Key{Name: "v", Ctrl: true})
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(tern.Plain(tern.View{Dock: app.SnapshotView().Dock}, 120), "Image #1") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	// 2. Ctrl+V with plain text in clipboard inserts text directly into Composer!
	setClip(ui.ClipboardPayload{Text: "check this screenshot"})
	_ = app.HandleKey(tern.Key{Name: "v", Ctrl: true})
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(tern.Plain(tern.View{Dock: app.SnapshotView().Dock}, 120), "check this screenshot") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !strings.Contains(tern.Plain(tern.View{Dock: app.SnapshotView().Dock}, 120), "check this screenshot") {
		t.Fatalf("expected Ctrl+V text to insert into composer, got:\n%s", tern.Plain(tern.View{Dock: app.SnapshotView().Dock}, 120))
	}

	// 3. Ctrl+V with copied Explorer files (`photo.jpg` + `internal/demo.go`) attaches `photo.jpg` thumbnail and inserts `@internal/demo.go`!
	setClip(ui.ClipboardPayload{Files: []string{jpgFile, codeFile}})
	_ = app.HandleKey(tern.Key{Name: "v", Ctrl: true})
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		dockStr := tern.Plain(tern.View{Dock: app.SnapshotView().Dock}, 160)
		if strings.Contains(dockStr, "photo.jpg") && strings.Contains(dockStr, "@internal/demo.go") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	dockStr := tern.Plain(tern.View{Dock: app.SnapshotView().Dock}, 160)
	if !strings.Contains(dockStr, "photo.jpg") || !strings.Contains(dockStr, "@internal/demo.go") {
		t.Fatalf("expected Ctrl+V copied files to render photo.jpg thumbnail and insert @internal/demo.go, got:\n%s", dockStr)
	}

	// Press Enter to submit and verify both PNG (`image/png`) and JPG (`image/jpeg`) blocks reach ACP
	// AND render as `omp.user.images` thumbnails inside the sent user bubble!
	_ = app.HandleKey(tern.Key{Name: "enter"})
	select {
	case blocks := <-promptBlocksCh:
		raw, _ := json.Marshal(blocks)
		s := string(raw)
		if !strings.Contains(s, `"image/png"`) || !strings.Contains(s, `"image/jpeg"`) {
			t.Fatalf("expected both image/png and image/jpeg blocks in session/prompt, got: %s", s)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for session/prompt blocks")
	}
	mainPlain := tern.Plain(tern.View{Main: app.SnapshotView().Main}, 160)
	if !strings.Contains(mainPlain, "Image #1") || !strings.Contains(mainPlain, "photo.jpg") {
		t.Fatalf("expected sent user message card to render omp.user.images previews, got:\n%s", mainPlain)
	}
}

func TestAgentModePersistsAcrossRestartsNewSessionAndResume(t *testing.T) {
	fakeHome := t.TempDir()
	ws := t.TempDir()
	cfgDir := filepath.Join(fakeHome, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	settingsPath := filepath.Join(cfgDir, "settings.json")
	// Native `agy` stores `"agentMode": ""` for explicit `default` mode.
	initialSettings := `{
  "model": "Gemini 4 Neon (High)",
  "agentMode": "",
  "trustedWorkspaces": ["C:\\Users\\demo"]
}`
	if err := os.WriteFile(settingsPath, []byte(initialSettings), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. Reading explicit `"agentMode": ""` must report HasMode=true and Mode="default".
	defs0 := ui.ReadLocalAgyDefaults(fakeHome)
	if !defs0.HasMode || defs0.Mode != "default" {
		t.Fatalf("expected empty agentMode to parse as explicit default, got %+v", defs0)
	}

	noopBackend := func(ctx context.Context, cfg acp.Config) (*acp.Client, error) {
		return nil, os.ErrInvalid
	}

	// 2. Launch #1 starts in default mode; user switches via CycleMode -> accept-edits,
	//    then switches model (updating settings.json mtime). Mode must stay accept-edits
	//    in both settings.json and the restarted app!
	app1 := ui.NewApp(context.Background(), ui.Options{
		Cwd:          ws,
		HomeDir:      fakeHome,
		StartBackend: noopBackend,
	})
	if dock1 := tern.Plain(tern.View{Dock: app1.SnapshotView().Dock}, 120); !strings.Contains(dock1, "Default") {
		t.Fatalf("expected initial launch with agentMode=\"\" to show Default mode, got:\n%s", dock1)
	}
	app1.CycleMode() // default -> accept-edits
	app1.SetOptionByUser("model", "gemini-4-carbon")
	app1.Shutdown()

	defs1 := ui.ReadLocalAgyDefaults(fakeHome)
	if !defs1.HasMode || defs1.Mode != "accept-edits" {
		t.Fatalf("expected CycleMode to persist accept-edits into settings.json, got %+v", defs1)
	}

	// 3. Launch #2 restarts: must preserve accept-edits (not reset to default),
	//    and even when `agy acp` returns `mode: "default"` on `session/new` AND
	//    emits stale `current_mode_update("default")` notifications, `ensureSession`
	//    must synchronize and keep `accept-edits`.
	sawNewMode := make(chan string, 2)
	app2 := ui.NewApp(context.Background(), ui.Options{
		Cwd:     ws,
		HomeDir: fakeHome,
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
				curOpts := ui.SeedConfigCatalog()
				setModeVal := func(val string) {
					for i := range curOpts.Options {
						if curOpts.Options[i].ID == "mode" {
							curOpts.Options[i].CurrentValue = val
						}
					}
				}
				setModeVal("default")
				for {
					line, err := rd.ReadBytes('\n')
					if err != nil {
						return
					}
					var msg map[string]any
					_ = json.Unmarshal(line, &msg)
					method, _ := msg["method"].(string)
					id := msg["id"]
					params, _ := msg["params"].(map[string]any)
					switch method {
					case "initialize":
						send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"protocolVersion": 1, "agentInfo": map[string]any{"name": "agy", "version": "1.5.25"}}})
					case "session/new":
						setModeVal("default")
						send(map[string]any{
							"jsonrpc": "2.0",
							"method":  "session/update",
							"params": map[string]any{
								"sessionId": "sess-mode-new",
								"update": map[string]any{
									"sessionUpdate": "current_mode_update",
									"currentModeId": "default",
								},
							},
						})
						send(map[string]any{
							"jsonrpc": "2.0",
							"id":      id,
							"result": map[string]any{
								"sessionId":     "sess-mode-new",
								"modes":         map[string]any{"currentModeId": "default"},
								"configOptions": curOpts.Options,
							},
						})
					case "session/load":
						// Simulate real `agy acp` omitting `sessionId` in `session/load` result
						// and resetting loaded sessions to `"default"` mode.
						setModeVal("default")
						send(map[string]any{
							"jsonrpc": "2.0",
							"id":      id,
							"result": map[string]any{
								"modes":         map[string]any{"currentModeId": "default"},
								"configOptions": curOpts.Options,
							},
						})
					case "session/set_config_option":
						cid, _ := params["configId"].(string)
						val, _ := params["value"].(string)
						if cid == "mode" {
							setModeVal(val)
							sawNewMode <- val
						}
						send(map[string]any{
							"jsonrpc": "2.0",
							"id":      id,
							"result":  map[string]any{"configOptions": curOpts.Options},
						})
					case "session/prompt":
						send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"stopReason": "end_turn"}})
					}
				}
			}()
			return acp.NewClientOverIO(bctx, clientInR, clientOutW, cfg), nil
		},
	})
	defer app2.Shutdown()

	if dock2 := tern.Plain(tern.View{Dock: app2.SnapshotView().Dock}, 120); !strings.Contains(dock2, "Accept edits") {
		t.Fatalf("expected restarted app to keep Accept edits mode, got:\n%s", dock2)
	}

	app2.SubmitPrompt("ping")
	select {
	case applied := <-sawNewMode:
		if applied != "accept-edits" {
			t.Fatalf("expected ensureSession to sync accept-edits, got %q", applied)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for ensureSession to sync mode")
	}
	if dockAfterNew := tern.Plain(tern.View{Dock: app2.SnapshotView().Dock}, 120); !strings.Contains(dockAfterNew, "Accept edits") {
		t.Fatalf("expected mode to remain Accept edits after session/new, got:\n%s", dockAfterNew)
	}

	// 4. Resuming another conversation must ALSO re-apply `accept-edits` instead of reverting to `default`!
	app2.SubmitPrompt("/resume sess-mode-resumed")
	select {
	case applied := <-sawNewMode:
		if applied != "accept-edits" {
			t.Fatalf("expected ensureConnectedAndLoad to sync accept-edits, got %q", applied)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for ensureConnectedAndLoad to sync mode")
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if app2.SessionID() == "sess-mode-resumed" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if dockAfterResume := tern.Plain(tern.View{Dock: app2.SnapshotView().Dock}, 120); !strings.Contains(dockAfterResume, "Accept edits") {
		t.Fatalf("expected mode to stay Accept edits after /resume, got:\n%s", dockAfterResume)
	}

	// 5. Explicitly switching back to `default` writes `"agentMode": ""` to settings.json
	//    and persists across restarts.
	app2.SetOptionByUser("mode", "default")
	rawFinal, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	var finalDoc map[string]any
	if err := json.Unmarshal(rawFinal, &finalDoc); err != nil {
		t.Fatal(err)
	}
	if val, ok := finalDoc["agentMode"].(string); !ok || val != "" {
		t.Fatalf("expected explicit default mode to store agentMode=\"\", got %#v", finalDoc["agentMode"])
	}
	app3 := ui.NewApp(context.Background(), ui.Options{
		Cwd:          ws,
		HomeDir:      fakeHome,
		StartBackend: noopBackend,
	})
	defer app3.Shutdown()
	if dock3 := tern.Plain(tern.View{Dock: app3.SnapshotView().Dock}, 120); !strings.Contains(dock3, "Default") {
		t.Fatalf("expected explicit Default mode to persist across restart, got:\n%s", dock3)
	}
}

func TestComposerDecorUTF16Highlighting(t *testing.T) {
	var bang ui.Composer
	bang.Set("!go test ./...")
	bangDecor := bang.Decor()
	if len(bangDecor) != 2 || bangDecor[0].From != 0 || bangDecor[0].To != 1 || bangDecor[0].S != "warning strong" || bangDecor[1].From != 1 || bangDecor[1].To != 14 || bangDecor[1].S != "code" {
		t.Fatalf("unexpected !shell decor: %+v", bangDecor)
	}

	var prompt ui.Composer
	// "/swarm board"(12) + " 🚀 "(4 UTF-16 units: space + 2 surrogate units + space) = offset 16
	// "@internal/ui/view.go"(20 units: 16..36) + " "(1 unit: 36..37) + "@verifier"(9 units: 37..46)
	prompt.Set("/swarm board 🚀 @internal/ui/view.go @verifier")
	decor := prompt.Decor()
	if len(decor) != 3 {
		t.Fatalf("expected 3 decor spans (/swarm board, @file, @worker), got %+v", decor)
	}
	if decor[0].From != 0 || decor[0].To != 12 || decor[0].S != "accent strong" {
		t.Fatalf("unexpected slash command decor: %+v", decor[0])
	}
	if decor[1].From != 16 || decor[1].To != 36 || decor[1].S != "path accent" {
		t.Fatalf("unexpected @file UTF-16 decor after emoji surrogate pair: %+v", decor[1])
	}
	if decor[2].From != 37 || decor[2].To != 46 || decor[2].S != "info strong" {
		t.Fatalf("unexpected @worker decor: %+v", decor[2])
	}
}

func TestGrillMeElicitationSchemaAndTranscriptSummaryCard(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()

	elicReplyCh := make(chan map[string]any, 1)
	app := ui.NewApp(ctx, ui.Options{
		Cwd: t.TempDir(),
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
					if method == "" && id != nil {
						elicReplyCh <- msg
						continue
					}
					switch method {
					case "initialize":
						send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"protocolVersion": 1, "agentInfo": map[string]any{"name": "agy", "version": "2.1.0"}}})
					case "session/new":
						send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"sessionId": "grill-sess"}})
					case "session/prompt":
						go func(reqID any) {
							send(map[string]any{
								"jsonrpc": "2.0",
								"method":  "session/update",
								"params": map[string]any{
									"sessionId": "grill-sess",
									"update": map[string]any{
										"sessionUpdate": "tool_call",
										"toolCallId":    "tc-ask-1",
										"name":          "ask_question",
										"title":         "Ask clarifying question",
										"status":        "in_progress",
									},
								},
							})
							send(map[string]any{
								"jsonrpc": "2.0",
								"id":      "elic-grill-1",
								"method":  "elicitation/create",
								"params": map[string]any{
									"sessionId":  "grill-sess",
									"toolCallId": "tc-ask-1",
									"title":      "Design Alignment",
									"requestedSchema": map[string]any{
										"type":     "object",
										"required": []string{"q0"},
										"properties": map[string]any{
											"q0": map[string]any{
												"title": "Which layout density fits best?",
												"anyOf": []map[string]any{
													{"type": "string", "enum": []string{"(Recommended) Balanced spacing", "Compact rows"}},
													{"type": "string"},
												},
											},
										},
									},
								},
							})
							ans := <-elicReplyCh
							elicReplyCh <- ans // put back for outer assertion
							send(map[string]any{
								"jsonrpc": "2.0",
								"method":  "session/update",
								"params": map[string]any{
									"sessionId": "grill-sess",
									"update": map[string]any{
										"sessionUpdate": "tool_call_update",
										"toolCallId":    "tc-ask-1",
										"status":        "completed",
									},
								},
							})
							send(map[string]any{"jsonrpc": "2.0", "id": reqID, "result": map[string]any{"stopReason": "end_turn"}})
						}(id)
					}
				}
			}()
			return acp.NewClientOverIO(bctx, clientInR, clientOutW, cfg), nil
		},
	})
	defer app.Shutdown()

	app.SubmitPrompt("/grill-me refine UI")

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		v := app.SnapshotView()
		if strings.Contains(tern.Plain(tern.View{Dock: v.Dock}, 120), "Which layout density fits best?") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	snap := app.SnapshotView()
	if snap.Layer != nil {
		t.Fatalf("expected /grill-me questionnaire to replace bottom Dock composer without a Layer modal, got Layer: %v", snap.Layer)
	}
	// While question is active and unanswered, Main transcript must NOT duplicate the prompt card!
	if strings.Contains(tern.Plain(tern.View{Main: snap.Main}, 120), "Clarifying Question") {
		t.Fatalf("expected Main transcript not to duplicate active unanswered question card, got:\n%s", tern.Plain(tern.View{Main: snap.Main}, 120))
	}
	dockText := tern.Plain(tern.View{Dock: snap.Dock}, 120)
	if !strings.Contains(dockText, "Balanced spacing") || !strings.Contains(dockText, "Compact rows") {
		t.Fatalf("expected nested-enum options rendered in Dock questionnaire panel, got:\n%s", dockText)
	}
	if strings.Contains(dockText, "1 / 1") {
		t.Fatalf("expected single-question prompt to omit redundant 1 / 1 counter, got:\n%s", dockText)
	}

	// Pick option 2 ("Compact rows") and submit with Enter.
	_ = app.HandleKey(tern.Key{Name: "2", Text: "2"})
	_ = app.HandleKey(tern.Key{Name: "enter"})

	select {
	case reply := <-elicReplyCh:
		res, _ := reply["result"].(map[string]any)
		content, _ := res["content"].(map[string]any)
		if res["action"] != "accept" || content["q0"] != "Compact rows" {
			t.Fatalf("unexpected elicitation response: %#v", reply)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for elicitation response")
	}

	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mainText := tern.Plain(tern.View{Main: app.SnapshotView().Main}, 120)
		if strings.Contains(mainText, "Clarifying Question") && strings.Contains(mainText, "Compact rows") {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("expected resolved ask_question Q&A summary card in Main transcript, got:\n%s", tern.Plain(tern.View{Main: app.SnapshotView().Main}, 120))
}

func TestInlineToolPermissionApprovalAndTraceGrouping(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()

	ws := t.TempDir()
	permDone := make(chan string, 1)

	app := ui.NewApp(ctx, ui.Options{
		Cwd: ws,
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
				permCh := make(chan map[string]any, 1)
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
					if method == "" && id != nil {
						permCh <- msg
						continue
					}
					switch method {
					case "initialize":
						send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"protocolVersion": 1, "agentInfo": map[string]any{"name": "agy", "version": "2.1.0"}}})
					case "session/new":
						send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"sessionId": "trace-sess"}})
					case "session/prompt":
						go func(reqID any) {
							// 3 consecutive exploration items -> must group into 1 ui.Trace!
							send(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{
								"sessionId": "trace-sess",
								"update":    map[string]any{"sessionUpdate": "agent_thought_chunk", "content": map[string]any{"type": "text", "text": "Inspecting module"}},
							}})
							send(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{
								"sessionId": "trace-sess",
								"update":    map[string]any{"sessionUpdate": "tool_call", "toolCallId": "r1", "name": "read_file", "kind": "read", "status": "completed", "locations": []map[string]any{{"path": filepath.Join(ws, "a.go"), "line": 10}}},
							}})
							send(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{
								"sessionId": "trace-sess",
								"update":    map[string]any{"sessionUpdate": "tool_call", "toolCallId": "s1", "name": "grep_search", "kind": "search", "status": "completed", "args": map[string]any{"Query": "BuildView"}},
							}})
							// Mount tool_call BEFORE requesting permission -> must render inline Asking without Layer modal!
							send(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{
								"sessionId": "trace-sess",
								"update":    map[string]any{"sessionUpdate": "tool_call", "toolCallId": "exec-1", "name": "run_command", "kind": "execute", "status": "pending", "args": map[string]any{"CommandLine": "go vet ./..."}},
							}})
							send(map[string]any{
								"jsonrpc": "2.0",
								"id":      "perm-inline-1",
								"method":  "session/request_permission",
								"params": map[string]any{
									"sessionId": "trace-sess",
									"toolCall": map[string]any{
										"sessionUpdate": "tool_call",
										"toolCallId":    "exec-1",
										"name":          "run_command",
										"kind":          "execute",
										"status":        "pending",
									},
									"options": []map[string]any{
										{"optionId": "allow_once", "name": "Allow", "kind": "allow_once"},
										{"optionId": "reject_once", "name": "Deny", "kind": "reject_once"},
									},
								},
							})
							reply := <-permCh
							res, _ := reply["result"].(map[string]any)
							outc, _ := res["outcome"].(map[string]any)
							optID, _ := outc["optionId"].(string)
							permDone <- optID
							send(map[string]any{"jsonrpc": "2.0", "id": reqID, "result": map[string]any{"stopReason": "end_turn"}})
						}(id)
					}
				}
			}()
			return acp.NewClientOverIO(bctx, clientInR, clientOutW, cfg), nil
		},
	})
	defer app.Shutdown()

	app.SubmitPrompt("audit and vet")

	deadline := time.Now().Add(2 * time.Second)
	sawInlineAsk := false
	for time.Now().Before(deadline) {
		v := app.SnapshotView()
		mainStr := tern.Plain(tern.View{Main: v.Main}, 140)
		dockStr := tern.Plain(tern.View{Dock: v.Dock}, 140)
		if strings.Contains(mainStr, "[ask]") && strings.Contains(mainStr, "go vet ./...") && strings.Contains(dockStr, "Approval needed") {
			if v.Layer != nil {
				t.Fatalf("expected in-place tool approval NOT to block Layer with a modal, got Layer: %v", tern.Plain(tern.View{Layer: v.Layer}, 120))
			}
			// Bottom composer must stay seated in place without being replaced!
			if !strings.Contains(dockStr, "Queue a follow-up…") {
				t.Fatalf("expected bottom composer to remain seated during in-place ToolAsk approval, got Dock:\n%s", dockStr)
			}
			// Verify exploration steps grouped into a KindTrace node and tool carries native `ask` prop.
			mainKids := v.Main.Node().Children
			foundTrace := false
			foundToolAsk := false
			for _, mk := range mainKids {
				for _, rk := range mk.Node().Children {
					if rk.Node().Kind == tern.KindTrace {
						foundTrace = true
					}
					if rk.Node().Kind == tern.KindTool && rk.Node().Props["ask"] != nil {
						foundToolAsk = true
					}
				}
			}
			if !foundTrace {
				t.Fatalf("expected Thought + Read + Search grouped into ui.Trace, got:\n%s", mainStr)
			}
			if !foundToolAsk {
				t.Fatalf("expected in-place ui.ToolAsk prop on asking tool card, got:\n%s", mainStr)
			}
			sawInlineAsk = true
			_ = app.HandleKey(tern.Key{Name: "y", Text: "y"})
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !sawInlineAsk {
		t.Fatalf("expected inline [ask] tool card and Dock approval bar, got:\n%s", tern.Plain(app.SnapshotView(), 140))
	}

	select {
	case gotOpt := <-permDone:
		if gotOpt != "allow_once" {
			t.Fatalf("expected allow_once, got %q", gotOpt)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for inline permission confirmation")
	}
}

func TestNativePrefsModalAndArtifactDocComments(t *testing.T) {
	brainRoot := t.TempDir()
	sid := "doc-sess-1"
	sDir := filepath.Join(brainRoot, sid)
	if err := os.MkdirAll(sDir, 0o755); err != nil {
		t.Fatal(err)
	}
	planPath := filepath.Join(sDir, "implementation_plan.md")
	if err := os.WriteFile(planPath, []byte("# UI Polish Plan\n\nUse native `ui.Doc` for artifact review.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(planPath+".metadata.json", []byte(`{"summary":"UI Polish Plan","userFacing":true,"requestFeedback":true}`), 0o644); err != nil {
		t.Fatal(err)
	}

	submittedCh := make(chan string, 2)
	app := ui.NewApp(context.Background(), ui.Options{
		Cwd:        t.TempDir(),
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
					_ = json.Unmarshal(line, &msg)
					method, _ := msg["method"].(string)
					id := msg["id"]
					params, _ := msg["params"].(map[string]any)
					switch method {
					case "initialize":
						send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"protocolVersion": 1, "agentInfo": map[string]any{"name": "agy", "version": "2.1.0"}}})
					case "session/load":
						send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"sessionId": sid}})
					case "session/prompt":
						blocks, _ := params["prompt"].([]any)
						if len(blocks) > 0 {
							b0, _ := blocks[0].(map[string]any)
							txt, _ := b0["text"].(string)
							submittedCh <- txt
						}
						send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"stopReason": "end_turn"}})
					}
				}
			}()
			return acp.NewClientOverIO(bctx, clientInR, clientOutW, cfg), nil
		},
	})
	defer app.Shutdown()

	// 1. `/config` opens structured FormField/Select/Tabs/Switch controls inside a centered Layer overlay
	// (never nesting `inset: 0` sheet kinds like `ui.Prefs` or `ui.Picker` inside `ui.Overlay`).
	app.SubmitPrompt("/config")
	cfgLayer := app.SnapshotView().Layer
	if cfgLayer == nil {
		t.Fatal("expected /config to open in centered Layer overlay")
	}
	var assertNoSheetInsideOverlay func(el tern.Element, insideOverlay bool)
	assertNoSheetInsideOverlay = func(el tern.Element, insideOverlay bool) {
		n := el.Node()
		if insideOverlay && (n.Kind == tern.KindPrefs || n.Kind == tern.KindPicker) {
			t.Fatalf("sheet kind %q must never be nested inside ui.Overlay (collapses card height to 0px)", n.Kind)
		}
		nextOverlay := insideOverlay || n.Kind == tern.KindOverlay
		for _, ch := range n.Children {
			assertNoSheetInsideOverlay(ch, nextOverlay)
		}
	}
	assertNoSheetInsideOverlay(cfgLayer, false)
	prefsPlain := tern.Plain(tern.View{Layer: cfgLayer}, 120)
	for _, want := range []string{"Antigravity Settings", "Reasoning & Execution", "Agent Mode", "Transcript Display"} {
		if !strings.Contains(prefsPlain, want) {
			t.Fatalf("expected /config Layer overlay to contain %q, got:\n%s", want, prefsPlain)
		}
	}
	_ = app.HandleKey(tern.Key{Name: "escape"})
	if app.SnapshotView().Layer != nil {
		t.Fatal("expected Escape to close /config Layer overlay")
	}

	// 2. Load session with artifact, open `/artifact`, add margin comment, and press Enter to send feedback.
	app.SubmitPrompt("/resume " + sid)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if app.SessionID() == sid {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	app.OpenArtifactViewer()
	layerNode := app.SnapshotView().Layer.Node()
	if len(layerNode.Children) == 0 {
		t.Fatal("expected artifact overlay children")
	}
	artPlain := tern.Plain(tern.View{Layer: app.SnapshotView().Layer}, 120)
	if !strings.Contains(artPlain, "UI Polish Plan") || !strings.Contains(artPlain, "[Proceed]") {
		t.Fatalf("expected artifact viewer with [Proceed], got:\n%s", artPlain)
	}

	at := 18
	if cid := app.AddArtifactComment(planPath, "native `ui.Doc`", "Keep keyboard shortcuts active outside edit mode.", &at); cid == "" {
		t.Fatal("expected non-empty comment ID")
	}
	artWithComment := tern.Plain(tern.View{Layer: app.SnapshotView().Layer}, 120)
	if !strings.Contains(artWithComment, "[Send Feedback]") {
		t.Fatalf("expected [Send Feedback] primary action once a margin comment exists, got:\n%s", artWithComment)
	}

	_ = app.HandleKey(tern.Key{Name: "enter"})
	select {
	case fb := <-submittedCh:
		if !strings.Contains(fb, "implementation_plan.md") || !strings.Contains(fb, "Keep keyboard shortcuts active") {
			t.Fatalf("unexpected submitted artifact feedback prompt:\n%s", fb)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for artifact comment feedback submission")
	}
}

func TestToolTimingExcludesPendingQueueApprovalAndReplay(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	finishTool3 := make(chan struct{})
	turnDone := make(chan struct{})

	app := ui.NewApp(ctx, ui.Options{
		Cwd: t.TempDir(),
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
				permReply := make(chan map[string]any, 1)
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
					if method == "" && id != nil {
						permReply <- msg
						continue
					}
					switch method {
					case "initialize":
						send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"protocolVersion": 1, "agentInfo": map[string]any{"name": "agy", "version": "2.1.0"}}})
					case "session/new":
						send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"sessionId": "timer-sess"}})
					case "session/load":
						// Replay historical tool call + completion back-to-back -> must NOT record fake 1ms `took`.
						send(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{
							"sessionId": "replay-sess",
							"update":    map[string]any{"sessionUpdate": "tool_call", "toolCallId": "hist-1", "name": "run_command", "kind": "execute", "status": "pending", "title": "go build"},
						}})
						time.Sleep(5 * time.Millisecond)
						send(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{
							"sessionId": "replay-sess",
							"update":    map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "hist-1", "status": "completed"},
						}})
						send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{}})
					case "session/prompt":
						go func(reqID any) {
							// Batch two `pending` tools at T=0; t1 takes 130ms, then t2 runs for 25ms.
							send(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{
								"sessionId": "timer-sess",
								"update":    map[string]any{"sessionUpdate": "tool_call", "toolCallId": "t1", "name": "run_command", "kind": "execute", "status": "pending", "title": "cmd1"},
							}})
							send(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{
								"sessionId": "timer-sess",
								"update":    map[string]any{"sessionUpdate": "tool_call", "toolCallId": "t2", "name": "run_command", "kind": "execute", "status": "pending", "title": "cmd2"},
							}})
							time.Sleep(130 * time.Millisecond)
							send(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{
								"sessionId": "timer-sess",
								"update":    map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "t1", "status": "completed"},
							}})
							time.Sleep(25 * time.Millisecond)
							send(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{
								"sessionId": "timer-sess",
								"update":    map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "t2", "status": "completed"},
							}})

							// Tool 3 requires user approval: waits in `ask`, then runs until finishTool3 closes.
							send(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{
								"sessionId": "timer-sess",
								"update":    map[string]any{"sessionUpdate": "tool_call", "toolCallId": "t3", "name": "run_command", "kind": "execute", "status": "pending", "title": "cmd3"},
							}})
							send(map[string]any{
								"jsonrpc": "2.0",
								"id":      "perm-t3",
								"method":  "session/request_permission",
								"params": map[string]any{
									"sessionId": "timer-sess",
									"toolCall":  map[string]any{"sessionUpdate": "tool_call", "toolCallId": "t3", "name": "run_command", "kind": "execute", "status": "pending"},
									"options":   []map[string]any{{"optionId": "allow_once", "name": "Allow", "kind": "allow_once"}},
								},
							})
							<-permReply
							<-finishTool3
							send(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{
								"sessionId": "timer-sess",
								"update":    map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "t3", "status": "completed"},
							}})
							send(map[string]any{"jsonrpc": "2.0", "id": reqID, "result": map[string]any{"stopReason": "end_turn"}})
							close(turnDone)
						}(id)
					}
				}
			}()
			return acp.NewClientOverIO(bctx, clientInR, clientOutW, cfg), nil
		},
	})
	defer app.Shutdown()

	findToolProps := func(v tern.View, key string) map[string]any {
		if v.Main == nil {
			return nil
		}
		for _, turnNode := range v.Main.Node().Children {
			for _, child := range turnNode.Node().Children {
				n := child.Node()
				if n.Kind == tern.KindTool && n.Props["key"] == key {
					return n.Props
				}
			}
		}
		return nil
	}

	app.SubmitPrompt("run tools")

	// Wait until t3 is waiting on permission in the Dock panel.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		v := app.SnapshotView()
		if pr := findToolProps(v, "tc_t3"); pr != nil && strings.Contains(tern.Plain(tern.View{Dock: v.Dock}, 120), "Approval needed") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Hold approval for 140ms to prove approval wait is NOT counted and `ask` has no running `age`.
	time.Sleep(140 * time.Millisecond)
	askProps := findToolProps(app.SnapshotView(), "tc_t3")
	if askProps == nil || askProps["age"] != nil {
		t.Fatalf("expected Asking tool to have nil age while waiting for user approval, got %#v", askProps)
	}

	// Verify t2 excluded t1's 130ms runtime!
	t2Props := findToolProps(app.SnapshotView(), "tc_t2")
	t2TookNum, ok := t2Props["took"].(json.Number)
	if !ok {
		t.Fatalf("expected numeric took on t2, got %#v", t2Props)
	}
	t2TookMs, _ := t2TookNum.Float64()
	if t2TookMs >= 110 {
		t.Fatalf("t2 took = %.0fms; expected < 110ms (must exclude t1's 130ms queue wait)", t2TookMs)
	}

	// Approve t3, verify live timer sends zero jitter `set age` ops across redraws, then complete after 35ms.
	_ = app.HandleKey(tern.Key{Name: "y", Text: "y"})
	rec := tern.NewReconciler("s1")
	if _, err := rec.Diff(app.SnapshotView()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(35 * time.Millisecond)
	ops, err := rec.Diff(app.SnapshotView())
	if err != nil {
		t.Fatal(err)
	}
	if len(ops) != 0 {
		b, _ := tern.Marshal(ops)
		t.Fatalf("expected 0 redundant age-reset frame ops while tool runs, got: %s", string(b))
	}

	close(finishTool3)
	<-turnDone
	time.Sleep(20 * time.Millisecond)

	t3Props := findToolProps(app.SnapshotView(), "tc_t3")
	t3TookNum, ok := t3Props["took"].(json.Number)
	if !ok {
		t.Fatalf("expected numeric took on completed t3, got %#v", t3Props)
	}
	t3TookMs, _ := t3TookNum.Float64()
	if t3TookMs >= 120 {
		t.Fatalf("t3 took = %.0fms; expected < 120ms (must exclude 140ms approval wait)", t3TookMs)
	}

	// Finally verify `/resume` history replay does NOT stamp fake 1ms `took` onto replayed tools.
	app.SubmitPrompt("/resume replay-sess")
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if pr := findToolProps(app.SnapshotView(), "tc_hist-1"); pr != nil {
			if pr["took"] != nil {
				t.Fatalf("expected replayed historical tool to have nil took, got %#v", pr["took"])
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out waiting for replayed session tool")
}

func TestSettingsJsonBeatsNewerStaleCatalogAndSlashNewRestoresDefaults(t *testing.T) {
	fakeHome := t.TempDir()
	ws := t.TempDir()
	cfgDir := filepath.Join(fakeHome, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Native `agy` stores Carbon (High) and omits `"agentMode"` when set to Auto.
	settingsPath := filepath.Join(cfgDir, "settings.json")
	if err := os.WriteFile(settingsPath, []byte("{\n  \"model\": \"Gemini 4 Carbon (High)\"\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Set settings.json mtime in the past, then write a newer stale catalog cache
	// claiming Neon (High) + Default mode to simulate background catalog flushes.
	past := time.Now().Add(-10 * time.Minute)
	_ = os.Chtimes(settingsPath, past, past)

	staleCat := ui.SeedConfigCatalog()
	staleCat.PreferredModel = "gemini-4-neon"
	staleCat.PreferredEffort = "high"
	staleCat.PreferredMode = "default"
	staleCat.ApplyModelSelection("gemini-4-neon", "high")
	ui.SaveCachedCatalogForHome(fakeHome, staleCat)

	setCalls := make(chan [2]string, 8)
	app := ui.NewApp(context.Background(), ui.Options{
		Cwd:     ws,
		HomeDir: fakeHome,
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
				curOpts := ui.SeedConfigCatalog()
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
						send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"protocolVersion": 1, "agentInfo": map[string]any{"name": "agy", "version": "2.1.0"}}})
					case "session/load":
						curOpts = ui.SeedConfigCatalog()
						curOpts.ApplyModelSelection("gemini-4-neon", "high")
						for i := range curOpts.Options {
							if curOpts.Options[i].ID == "mode" {
								curOpts.Options[i].CurrentValue = "default"
							}
						}
						send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{
							"configOptions": curOpts.Options,
						}})
					case "session/new":
						curOpts = ui.SeedConfigCatalog()
						curOpts.ApplyModelSelection("gemini-4-neon", "high")
						for i := range curOpts.Options {
							if curOpts.Options[i].ID == "mode" {
								curOpts.Options[i].CurrentValue = "default"
							}
						}
						send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{
							"sessionId":     "fresh-carbon-sess",
							"configOptions": curOpts.Options,
						}})
					case "session/set_config_option":
						cid, _ := params["configId"].(string)
						val, _ := params["value"].(string)
						setCalls <- [2]string{cid, val}
						switch cid {
						case "model":
							curOpts.ApplyModelSelection(val, "high")
						default:
							for i := range curOpts.Options {
								if curOpts.Options[i].ID == cid {
									curOpts.Options[i].CurrentValue = val
								}
							}
						}
						send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{
							"configOptions": curOpts.Options,
						}})
					case "session/prompt":
						send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"stopReason": "end_turn"}})
					}
				}
			}()
			return acp.NewClientOverIO(bctx, clientInR, clientOutW, cfg), nil
		},
	})
	defer app.Shutdown()

	// 1. Fresh launch MUST show Carbon + high + Auto (never Neon or Default).
	full0 := tern.Plain(app.SnapshotView(), 120)
	if !strings.Contains(full0, "Carbon") || !strings.Contains(full0, "high") || !strings.Contains(full0, "Auto") || strings.Contains(full0, "Default") || strings.Contains(full0, "Neon") {
		t.Fatalf("expected Carbon + high + Auto from settings.json despite newer catalog cache, got:\n%s", full0)
	}

	// 2. Resuming an old Neon session MUST also synchronize Carbon + high + Auto
	//    onto the resumed session (never reverting back to Neon), and `/new` keeps it too!
	app.SubmitPrompt("/resume old-neon-sess")
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if app.SessionID() == "old-neon-sess" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	dockResumed := tern.Plain(tern.View{Dock: app.SnapshotView().Dock}, 120)
	if !strings.Contains(dockResumed, "Carbon") || !strings.Contains(dockResumed, "high") || strings.Contains(dockResumed, "Neon") {
		t.Fatalf("expected resumed session to stay on Carbon + high instead of reverting to Neon, got:\n%s", dockResumed)
	}
	for len(setCalls) > 0 {
		<-setCalls
	}

	app.SubmitPrompt("/new")
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if app.SessionID() == "" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	fullAfterNew := tern.Plain(app.SnapshotView(), 120)
	if !strings.Contains(fullAfterNew, "Carbon") || !strings.Contains(fullAfterNew, "high") || !strings.Contains(fullAfterNew, "Auto") || strings.Contains(fullAfterNew, "Default") || strings.Contains(fullAfterNew, "Neon") {
		t.Fatalf("expected /new after /resume to restore Carbon + high + Auto defaults, got:\n%s", fullAfterNew)
	}

	app.SubmitPrompt("hello fresh session")
	deadline = time.Now().Add(2 * time.Second)
	sawCarbon := false
	sawAuto := false
	for time.Now().Before(deadline) && (!sawCarbon || !sawAuto) {
		select {
		case kv := <-setCalls:
			if kv[0] == "model" && kv[1] == "gemini-4-carbon" {
				sawCarbon = true
			}
			if kv[0] == "mode" && kv[1] == "auto" {
				sawAuto = true
			}
		default:
			time.Sleep(15 * time.Millisecond)
		}
	}
	if !sawCarbon || !sawAuto {
		t.Fatalf("expected new session to sync model=gemini-4-carbon (%v) and mode=auto (%v)", sawCarbon, sawAuto)
	}
}

func TestDockElicitationCustomInputFocusAndZeroComposerLeak(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()

	elicReplyCh := make(chan map[string]any, 1)
	app := ui.NewApp(ctx, ui.Options{
		Cwd: t.TempDir(),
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
					if method == "" && id != nil {
						elicReplyCh <- msg
						continue
					}
					switch method {
					case "initialize":
						send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"protocolVersion": 1, "agentInfo": map[string]any{"name": "agy", "version": "2.1.0"}}})
					case "session/new":
						send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"sessionId": "focus-sess"}})
					case "session/prompt":
						go func(reqID any) {
							send(map[string]any{
								"jsonrpc": "2.0",
								"id":      "elic-custom-1",
								"method":  "elicitation/create",
								"params": map[string]any{
									"sessionId": "focus-sess",
									"title":     "Grill-Me Interview",
									"requestedSchema": map[string]any{
										"type":     "object",
										"required": []string{"q0"},
										"properties": map[string]any{
											"q0": map[string]any{
												"title": "Where should panels render?",
												"anyOf": []map[string]any{
													{"const": "dock", "title": "(Recommended) Bottom Dock"},
													{"type": "string"},
												},
											},
										},
									},
								},
							})
							ans := <-elicReplyCh
							elicReplyCh <- ans
							send(map[string]any{"jsonrpc": "2.0", "id": reqID, "result": map[string]any{"stopReason": "end_turn"}})
						}(id)
					}
				}
			}()
			return acp.NewClientOverIO(bctx, clientInR, clientOutW, cfg), nil
		},
	})
	defer app.Shutdown()

	if got := app.FocusSyncForTest(); got != "dock.wrap.composer.body.input" {
		t.Fatalf("initial focus = %q, want dock.wrap.composer.body.input", got)
	}

	app.SubmitPrompt("/grill-me")
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(tern.Plain(tern.View{Dock: app.SnapshotView().Dock}, 120), "Where should panels render?") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Default question focus releases the composer (`""`) and removes `omp.editor` from Dock.
	if got := app.FocusSyncForTest(); got != "" {
		t.Fatalf("question choice focus = %q, want empty focus (composer released)", got)
	}
	if strings.Contains(tern.Plain(tern.View{Dock: app.SnapshotView().Dock}, 120), "Ask Antigravity anything") {
		t.Fatal("expected composer to be replaced while question panel is active")
	}

	// Press 'o' (or Down past choices) to enter custom answer input -> focus moves to `dock.wrap.elic.body.questions.q0.other`.
	_ = app.HandleKey(tern.Key{Name: "o", Text: "o"})
	if got := app.FocusSyncForTest(); got != "dock.wrap.elic.body.questions.q0.other" {
		t.Fatalf("custom input focus = %q, want dock.wrap.elic.body.questions.q0.other", got)
	}

	// Type custom Chinese + English text and edit with Left + insert; verify Up returns to choices, Down re-enters.
	for _, r := range "替换输入框!" {
		_ = app.HandleKey(tern.Key{Name: string(r), Text: string(r)})
	}
	_ = app.HandleKey(tern.Key{Name: "left"})
	_ = app.HandleKey(tern.Key{Name: "G", Text: "G"})
	_ = app.HandleKey(tern.Key{Name: "up"})
	if got := app.FocusSyncForTest(); got != "" {
		t.Fatalf("after Up from custom input, focus = %q, want empty focus", got)
	}
	_ = app.HandleKey(tern.Key{Name: "down"})
	if got := app.FocusSyncForTest(); got != "dock.wrap.elic.body.questions.q0.other" {
		t.Fatalf("after Down back into custom input, focus = %q, want dock.wrap.elic.body.questions.q0.other", got)
	}
	_ = app.HandleKey(tern.Key{Name: "enter"})

	select {
	case reply := <-elicReplyCh:
		res, _ := reply["result"].(map[string]any)
		content, _ := res["content"].(map[string]any)
		if res["action"] != "accept" || content["q0"] != "替换输入框G!" {
			t.Fatalf("unexpected custom elicitation answer: %#v", reply)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for custom elicitation answer")
	}

	// Composer must be restored cleanly with zero leaked text and focus back on `dock.wrap.composer.body.input`!
	if got := app.FocusSyncForTest(); got != "dock.wrap.composer.body.input" {
		t.Fatalf("restored focus = %q, want dock.wrap.composer.body.input", got)
	}
	restoredDock := tern.Plain(tern.View{Dock: app.SnapshotView().Dock}, 120)
	if strings.Contains(restoredDock, "替换输入框") {
		t.Fatalf("custom answer text leaked into restored composer:\n%s", restoredDock)
	}
}

func TestInlineDockUsagePickerNoLeakAndAutocompleteAnchor(t *testing.T) {
	app := ui.NewApp(context.Background(), ui.Options{
		Cwd:       t.TempDir(),
		AgyBinary: "nonexistent-agy-for-fast-test",
		StartBackend: func(ctx context.Context, cfg acp.Config) (*acp.Client, error) {
			return nil, os.ErrInvalid
		},
	})
	defer app.Shutdown()

	// 1. `/usage` opens as a centered Layer overlay while keeping Dock composer stationary, and closes cleanly on Esc.
	app.SubmitPrompt("/usage")
	vUsage := app.SnapshotView()
	if vUsage.Layer == nil {
		t.Fatal("expected /usage to render as a centered Layer overlay")
	}
	if !strings.Contains(tern.Plain(tern.View{Layer: vUsage.Layer}, 120), "Account Quota") {
		t.Fatalf("expected Account Quota Layer overlay, got:\n%s", tern.Plain(tern.View{Layer: vUsage.Layer}, 120))
	}
	if got := app.FocusSyncForTest(); got != "" {
		t.Fatalf("focus while /usage open = %q, want empty", got)
	}
	_ = app.HandleKey(tern.Key{Name: "escape"})

	// 2. `/model` picker focuses `layer.picker`, filters items, and never leaks into Composer.
	app.OpenConfigPicker("model", "Select Model", "model", "Search models…")
	if got := app.FocusSyncForTest(); got != "layer.picker" {
		t.Fatalf("picker focus = %q, want layer.picker", got)
	}
	for _, r := range "sonnet" {
		_ = app.HandleKey(tern.Key{Name: string(r), Text: string(r)})
	}
	pickerLayer := tern.Plain(tern.View{Layer: app.SnapshotView().Layer}, 120)
	if !strings.Contains(pickerLayer, "Sonnet") || strings.Contains(pickerLayer, "Hydrogen") {
		t.Fatalf("expected picker filter 'sonnet' to narrow model rows, got:\n%s", pickerLayer)
	}
	_ = app.HandleKey(tern.Key{Name: "escape"})
	if got := app.FocusSyncForTest(); got != "dock.wrap.composer.body.input" {
		t.Fatalf("focus after closing picker = %q, want dock.wrap.composer.body.input", got)
	}
	if strings.Contains(tern.Plain(tern.View{Dock: app.SnapshotView().Dock}, 120), "sonnet") {
		t.Fatal("picker search query leaked into bottom composer")
	}

	// 3. Typing `/gr` anchors autocomplete directly above `dock.wrap.composer` (not jumping `AtCaret`).
	for _, r := range "/gr" {
		_ = app.HandleKey(tern.Key{Name: string(r), Text: string(r)})
	}
	compLayer := app.SnapshotView().Layer
	if compLayer == nil || len(compLayer.Node().Children) == 0 {
		t.Fatal("expected '/' autocomplete overlay in Layer")
	}
	ovProps := compLayer.Node().Children[0].Node().Props
	anchorMap, _ := ovProps["anchor"].(map[string]any)
	if anchorMap["node"] != "dock.wrap.composer" || anchorMap["side"] != "above" {
		t.Fatalf("expected autocomplete anchored above dock.wrap.composer, got %#v", ovProps["anchor"])
	}
}

func TestGrillMeLongOptionSplitAndNoPromptTruncation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()

	elicReplyCh := make(chan map[string]any, 1)
	longPrompt := "当命令或文件修改完成后的推理空窗期（通常需要等待两到八秒让大模型消化长输出并生成下一跳动作），你更希望过渡态反馈以哪种方式呈现以消除卡死感？"
	longRecommended := "(Recommended) 对话流末尾内联跟进：当工具刚结束、模型尚未吐出下一跳内容时，紧接在该工具卡片正下方展示轻量呼吸态指示，彻底消除底部输入框高度跳动"
	longSecondary := "底部状态条全程常驻 —— 整轮运行期间固定保留输入框上方的状态行与累计总耗时"

	app := ui.NewApp(ctx, ui.Options{
		Cwd: t.TempDir(),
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
					if method == "" && id != nil {
						elicReplyCh <- msg
						continue
					}
					switch method {
					case "initialize":
						send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"protocolVersion": 1, "agentInfo": map[string]any{"name": "agy", "version": "2.1.0"}}})
					case "session/new":
						send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"sessionId": "grill-long-sess"}})
					case "session/prompt":
						go func(reqID any) {
							send(map[string]any{
								"jsonrpc": "2.0",
								"method":  "session/update",
								"params": map[string]any{
									"sessionId": "grill-long-sess",
									"update": map[string]any{
										"sessionUpdate": "tool_call",
										"toolCallId":    "tc-ask-long",
										"name":          "ask_question",
										"status":        "in_progress",
									},
								},
							})
							send(map[string]any{
								"jsonrpc": "2.0",
								"id":      "elic-long-1",
								"method":  "elicitation/create",
								"params": map[string]any{
									"sessionId":  "grill-long-sess",
									"toolCallId": "tc-ask-long",
									"title":      "Grill-Me Alignment",
									"requestedSchema": map[string]any{
										"type":     "object",
										"required": []string{"q0"},
										"properties": map[string]any{
											"q0": map[string]any{
												"title": longPrompt,
												"oneOf": []map[string]any{
													{"const": longRecommended, "title": longRecommended},
													{"const": longSecondary, "title": longSecondary},
												},
											},
										},
									},
								},
							})
							ans := <-elicReplyCh
							elicReplyCh <- ans
							send(map[string]any{
								"jsonrpc": "2.0",
								"method":  "session/update",
								"params": map[string]any{
									"sessionId": "grill-long-sess",
									"update": map[string]any{
										"sessionUpdate": "tool_call_update",
										"toolCallId":    "tc-ask-long",
										"status":        "completed",
									},
								},
							})
							send(map[string]any{"jsonrpc": "2.0", "id": reqID, "result": map[string]any{"stopReason": "end_turn"}})
						}(id)
					}
				}
			}()
			return acp.NewClientOverIO(bctx, clientInR, clientOutW, cfg), nil
		},
	})
	defer app.Shutdown()

	app.SubmitPrompt("/grill-me")
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(tern.Plain(tern.View{Dock: app.SnapshotView().Dock}, 200), "对话流末尾内联跟进") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Verify native `ui.Questions` splits headline ("对话流末尾内联跟进") + full detail ("Recommended · 当工具刚结束...") without truncation!
	var qProps map[string]any
	var walkFindQuestions func(n tern.Node)
	walkFindQuestions = func(n tern.Node) {
		if n.Kind == tern.KindQuestions {
			qProps = n.Props
			return
		}
		for _, ch := range n.Children {
			walkFindQuestions(ch.Node())
		}
	}
	walkFindQuestions(app.SnapshotView().Dock.Node())
	if qProps == nil {
		t.Fatal("expected native KindQuestions node in Dock")
	}
	qPropsJSON, err := json.Marshal(qProps)
	if err != nil {
		t.Fatalf("marshal questions props: %v", err)
	}
	dockJSONStr := string(qPropsJSON)
	for _, want := range []string{
		`"label":"对话流末尾内联跟进"`,
		`彻底消除底部输入框高度跳动`,
		`"label":"底部状态条全程常驻"`,
		`整轮运行期间固定保留输入框上方的状态行与累计总耗时`,
	} {
		if !strings.Contains(dockJSONStr, want) {
			t.Fatalf("expected native ui.Questions props JSON to contain %s without truncation, got:\n%s", want, dockJSONStr)
		}
	}

	// Recommended option is pre-selected even when split with detail; press Enter to confirm!
	_ = app.HandleKey(tern.Key{Name: "enter"})
	select {
	case reply := <-elicReplyCh:
		res, _ := reply["result"].(map[string]any)
		content, _ := res["content"].(map[string]any)
		if res["action"] != "accept" || content["q0"] != longRecommended {
			t.Fatalf("expected full un-truncated recommended const value returned, got %#v", reply)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for long-option elicitation reply")
	}

	// Verify archived transcript summary card preserves the full >70-rune prompt without 56-char ellipsis!
	deadline = time.Now().Add(2 * time.Second)
	sawFullArchived := false
	for time.Now().Before(deadline) {
		mainPlain := tern.Plain(tern.View{Main: app.SnapshotView().Main}, 240)
		if strings.Contains(mainPlain, "以消除卡死感？") && strings.Contains(mainPlain, "对话流末尾内联跟进") {
			sawFullArchived = true
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !sawFullArchived {
		t.Fatalf("expected archived question summary to preserve full prompt without truncation, got:\n%s", tern.Plain(tern.View{Main: app.SnapshotView().Main}, 240))
	}
}

func TestPostToolInlineFollowupWorkingAndCollapsedToggle(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()

	toolDoneGate := make(chan struct{})
	resumeTurnGate := make(chan struct{})

	app := ui.NewApp(ctx, ui.Options{
		Cwd: t.TempDir(),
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
					_ = json.Unmarshal(line, &msg)
					method, _ := msg["method"].(string)
					id := msg["id"]
					switch method {
					case "initialize":
						send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"protocolVersion": 1, "agentInfo": map[string]any{"name": "agy", "version": "2.1.0"}}})
					case "session/new":
						send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"sessionId": "gap-sess"}})
					case "session/prompt":
						go func(reqID any) {
							var lines []string
							for i := 1; i <= 12; i++ {
								lines = append(lines, "line-"+string(rune('A'+i-1)))
							}
							send(map[string]any{
								"jsonrpc": "2.0",
								"method":  "session/update",
								"params": map[string]any{
									"sessionId": "gap-sess",
									"update": map[string]any{
										"sessionUpdate": "tool_call",
										"toolCallId":    "cmd-1",
										"name":          "run_command",
										"kind":          "execute",
										"title":         "Run suite",
										"status":        "completed",
										"args":          map[string]any{"CommandLine": "go test ./internal/acp/... -count=1 -race -v -run TestUnifiedDiff"},
										"rawOutput":     map[string]any{"output": strings.Join(lines, "\n"), "exit_code": 0},
									},
								},
							})
							close(toolDoneGate)
							<-resumeTurnGate
							send(map[string]any{
								"jsonrpc": "2.0",
								"method":  "session/update",
								"params": map[string]any{
									"sessionId": "gap-sess",
									"update": map[string]any{
										"sessionUpdate": "agent_message_chunk",
										"content":       map[string]any{"type": "text", "text": "All tests passed cleanly."},
									},
								},
							})
							send(map[string]any{"jsonrpc": "2.0", "id": reqID, "result": map[string]any{"stopReason": "end_turn"}})
						}(id)
					}
				}
			}()
			return acp.NewClientOverIO(bctx, clientInR, clientOutW, cfg), nil
		},
	})
	defer app.Shutdown()

	app.SubmitPrompt("run tests")
	<-toolDoneGate

	// 1. During the post-command LLM TTFT gap, Main renders `tagy.inline.working` ("Thinking…")
	// directly below the completed single-line collapsed tool card!
	deadline := time.Now().Add(2 * time.Second)
	var toolNode tern.Node
	foundInlineWorking := false
	for time.Now().Before(deadline) {
		v := app.SnapshotView()
		for _, mk := range v.Main.Node().Children {
			for _, rk := range mk.Node().Children {
				n := rk.Node()
				if n.Kind == tern.KindTool {
					toolNode = n
				}
				if n.Props["role"] == "tagy.inline.working" {
					foundInlineWorking = true
				}
			}
		}
		if foundInlineWorking && toolNode.Kind == tern.KindTool {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !foundInlineWorking {
		t.Fatalf("expected inline post-tool Thinking indicator during LLM gap, got:\n%s", tern.Plain(app.SnapshotView(), 140))
	}
	if collapsed, _ := toolNode.Props["collapsed"].(bool); !collapsed {
		t.Fatalf("expected completed command card to collapse cleanly to single line, got props: %#v", toolNode.Props)
	}
	if toolNode.Props["preview"] != nil {
		t.Fatalf("expected completed collapsed command card to have nil outer preview tail, got %#v", toolNode.Props["preview"])
	}

	// 2. Simulate user clicking to expand (`Collapsed: false`) and then collapse (`Collapsed: true`) via `OnToggle`!
	if toolNode.Handlers.OnToggle == nil {
		t.Fatal("expected OnToggle handler on tool card")
	}
	toolNode.Handlers.OnToggle(&tern.Toggle{Collapsed: false})
	expandedView := app.SnapshotView()
	expandedPlain := tern.Plain(tern.View{Main: expandedView.Main}, 140)
	if !strings.Contains(expandedPlain, "line-A") || !strings.Contains(expandedPlain, "line-L") {
		t.Fatalf("expected expanded command card to show full unclamped 12-line output (no 8-line cap), got:\n%s", expandedPlain)
	}
	toolNode.Handlers.OnToggle(&tern.Toggle{Collapsed: true})
	var recollapsed bool
	for _, mk := range app.SnapshotView().Main.Node().Children {
		for _, rk := range mk.Node().Children {
			if rk.Node().Kind == tern.KindTool {
				recollapsed, _ = rk.Node().Props["collapsed"].(bool)
			}
		}
	}
	if !recollapsed {
		t.Fatal("expected Toggle{Collapsed: true} to cleanly re-collapse tool card")
	}

	// 3. Once the next chunk arrives and turn finishes, inline working indicator disappears seamlessly.
	close(resumeTurnGate)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(tern.Plain(tern.View{Main: app.SnapshotView().Main}, 140), "All tests passed cleanly.") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	for _, mk := range app.SnapshotView().Main.Node().Children {
		for _, rk := range mk.Node().Children {
			if rk.Node().Props["role"] == "tagy.inline.working" {
				t.Fatal("expected inline working indicator to be removed once message arrives")
			}
		}
	}
}

func TestBangCommandAutoContinuesQueuedPrompt(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()

	dequeuedPromptCh := make(chan string, 1)
	app := ui.NewApp(ctx, ui.Options{
		Cwd: t.TempDir(),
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
					_ = json.Unmarshal(line, &msg)
					method, _ := msg["method"].(string)
					id := msg["id"]
					params, _ := msg["params"].(map[string]any)
					switch method {
					case "initialize":
						send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"protocolVersion": 1, "agentInfo": map[string]any{"name": "agy", "version": "2.1.0"}}})
					case "session/new":
						send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"sessionId": "bang-q-sess"}})
					case "session/prompt":
						blocks, _ := params["prompt"].([]any)
						if len(blocks) > 0 {
							b0, _ := blocks[0].(map[string]any)
							txt, _ := b0["text"].(string)
							dequeuedPromptCh <- txt
						}
						send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"stopReason": "end_turn"}})
					}
				}
			}()
			return acp.NewClientOverIO(bctx, clientInR, clientOutW, cfg), nil
		},
	})
	defer app.Shutdown()

	// Start a local `!` shell command and immediately queue a follow-up LLM prompt while running.
	app.SubmitPrompt("!echo bang-stream-check")
	app.SubmitPrompt("follow-up after bang")

	select {
	case got := <-dequeuedPromptCh:
		if got != "follow-up after bang" {
			t.Fatalf("dequeued prompt = %q, want follow-up after bang", got)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for queued prompt to auto-run after !<cmd> finished")
	}
}

func TestResumePickerMountsDirectlyInLayerFromWelcome(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()

	workspace := t.TempDir()
	listGate := make(chan struct{})
	loadedSessionCh := make(chan string, 1)

	app := ui.NewApp(ctx, ui.Options{
		Cwd: workspace,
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
					_ = json.Unmarshal(line, &msg)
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
								"agentInfo":       map[string]any{"name": "agy", "version": "2.1.0"},
							},
						})
					case "session/list":
						<-listGate
						send(map[string]any{
							"jsonrpc": "2.0",
							"id":      id,
							"result": map[string]any{
								"sessions": []map[string]any{
									{
										"sessionId": "prev-conv-1",
										"title":     "Fix UI/UX modals and Windows spawn isolation",
										"cwd":       workspace,
										"updatedAt": "2026-12-07T06:40:00Z",
									},
								},
							},
						})
					case "session/load":
						sid, _ := params["sessionId"].(string)
						loadedSessionCh <- sid
						send(map[string]any{
							"jsonrpc": "2.0",
							"id":      id,
							"result":  map[string]any{"sessionId": sid},
						})
					}
				}
			}()
			return acp.NewClientOverIO(bctx, clientInR, clientOutW, cfg), nil
		},
	})
	defer app.Shutdown()

	// 1. Trigger `/resume` from a fresh Welcome screen (`len(turns) == 0`).
	app.SubmitPrompt("/resume")

	deadline := time.Now().Add(2 * time.Second)
	var loadingNode tern.Node
	for time.Now().Before(deadline) {
		v := app.SnapshotView()
		if v.Layer != nil && len(v.Layer.Node().Children) > 0 {
			loadingNode = v.Layer.Node().Children[0].Node()
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if loadingNode.Kind != tern.KindPicker {
		t.Fatalf("expected ui.Picker mounted directly at Layer root (not wrapped in ui.Overlay), got kind=%q", loadingNode.Kind)
	}
	if loadingNode.Props["state"] != "loading" || loadingNode.Props["size"] != "lg" || loadingNode.Props["preview"] != "none" {
		t.Fatalf("unexpected loading picker props: state=%v size=%v preview=%v", loadingNode.Props["state"], loadingNode.Props["size"], loadingNode.Props["preview"])
	}
	// Pressing Enter while still loading must not prematurely dismiss the picker.
	_ = app.HandleKey(tern.Key{Name: "enter"})
	if app.SnapshotView().Layer == nil {
		t.Fatal("Enter during loading should not close the resume picker")
	}

	// 2. Unblock `session/list` and verify ready picker state + preview + card details.
	close(listGate)
	deadline = time.Now().Add(2 * time.Second)
	var readyNode tern.Node
	for time.Now().Before(deadline) {
		v := app.SnapshotView()
		if v.Layer != nil && len(v.Layer.Node().Children) > 0 {
			n := v.Layer.Node().Children[0].Node()
			if n.Props["state"] == "ready" {
				readyNode = n
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if readyNode.Kind != tern.KindPicker {
		t.Fatalf("expected ready root kind=%q, got %q", tern.KindPicker, readyNode.Kind)
	}
	if readyNode.Props["layout"] != "cards" || readyNode.Props["preview"] != "side" {
		t.Fatalf("expected cards layout with side preview, got layout=%v preview=%v", readyNode.Props["layout"], readyNode.Props["preview"])
	}
	layerPlain := tern.Plain(tern.View{Layer: app.SnapshotView().Layer}, 140)
	if !strings.Contains(layerPlain, "Fix UI/UX modals and Windows spawn isolation") {
		t.Fatalf("expected session title in resume picker, got:\n%s", layerPlain)
	}

	// 3. Pressing Enter loads the selected previous session cleanly.
	_ = app.HandleKey(tern.Key{Name: "enter"})
	select {
	case sid := <-loadedSessionCh:
		if sid != "prev-conv-1" {
			t.Fatalf("loaded session = %q, want prev-conv-1", sid)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Enter to load selected session")
	}
}
