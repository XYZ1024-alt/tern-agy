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

func seedDiskSwarmFixture(t *testing.T, brainRoot, sessionID string) (workerShotPath string) {
	t.Helper()

	swarmDir := filepath.Join(brainRoot, sessionID, ".system_generated", "swarm")
	if err := os.MkdirAll(swarmDir, 0o755); err != nil {
		t.Fatal(err)
	}

	workerConvID := "worker-backend-conv-001"
	workerDir := filepath.Join(brainRoot, workerConvID)
	workerLogsDir := filepath.Join(workerDir, ".system_generated", "logs")
	if err := os.MkdirAll(workerLogsDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Create a valid tiny PNG screenshot inside the worker's own brain directory.
	workerShotPath = filepath.Join(workerDir, "step_after.png")
	tinyPNG := []byte{
		0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A,
		0x00, 0x00, 0x00, 0x0D, 0x49, 0x48, 0x44, 0x52,
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x06, 0x00, 0x00, 0x00, 0x1F, 0x15, 0xC4,
		0x89, 0x00, 0x00, 0x00, 0x0A, 0x49, 0x44, 0x41,
		0x54, 0x78, 0x9C, 0x63, 0x00, 0x01, 0x00, 0x00,
		0x05, 0x00, 0x01, 0x0D, 0x0A, 0x2D, 0xB4, 0x00,
		0x00, 0x00, 0x00, 0x49, 0x45, 0x4E, 0x44, 0xAE,
		0x42, 0x60, 0x82,
	}
	if err := os.WriteFile(workerShotPath, tinyPNG, 0o644); err != nil {
		t.Fatal(err)
	}

	// Create an outside PNG to verify path confinement ignores screenshots outside brain dir.
	outsidePNG := filepath.Join(t.TempDir(), "escape.png")
	if err := os.WriteFile(outsidePNG, tinyPNG, 0o644); err != nil {
		t.Fatal(err)
	}

	writeFile := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(swarmDir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	writeFile("swarm.json", `{"version":1,"backend":"local","swarm_id":"`+sessionID+`","created_at":"2026-12-07T10:00:00Z"}`)
	writeFile("plan.json", `{
		"goal": {
			"title": "Deliver Agy-grade Swarm Workspace",
			"line": "Ship Overview, Board stream, and live worker inspector."
		},
		"tasks": {
			"be-worker": "Implement disk sync and worker transcript tailer",
			"fe-verifier": "Audit Overview, Board, and keyboard shortcuts"
		},
		"threads": [
			{
				"id": "t-core",
				"title": "Swarm Core & Verification",
				"goal": "Zero-jank state sync with verified UI interactions.",
				"tasks": ["be-worker", "fe-verifier"]
			}
		]
	}`)
	writeFile("members.json", `{
		"title": "Swarm Workspace Upgrade",
		"members": {
			"coordinator": {
				"conversation_id": "`+sessionID+`",
				"role": "coordinator",
				"phase": "RUNNING",
				"wake_mode": "mentions",
				"workspace_mode": "inherit",
				"model": "gemini-4-neon-xhigh",
				"last_read_seq": 3,
				"killed": false
			},
			"be-worker": {
				"conversation_id": "`+workerConvID+`",
				"role": "worker",
				"phase": "RUNNING",
				"wake_mode": "working",
				"workspace_mode": "share",
				"workspace": "/C:/worktrees/swarm-be-worker",
				"model": "gemini-4-neon-xhigh",
				"last_read_seq": 2,
				"killed": false
			},
			"fe-verifier": {
				"conversation_id": "worker-fe-conv-002",
				"role": "worker",
				"phase": "RUNNING",
				"wake_mode": "mentions",
				"workspace_mode": "inherit",
				"model": "gemini-4-carbon-high",
				"last_read_seq": 3,
				"killed": false
			},
			"old-profiler": {
				"conversation_id": "worker-old-conv-003",
				"role": "worker",
				"phase": "KILLED",
				"wake_mode": "working",
				"workspace_mode": "inherit",
				"model": "gemini-4-carbon-high",
				"killed": true
			}
		}
	}`)

	boardLines := []map[string]any{
		{
			"seq":   1,
			"agent": "coordinator",
			"kind":  "brief",
			"text":  "@be-worker @fe-verifier Implement the new Swarm Workspace.\nLine 2\nLine 3\nLine 4\nLine 5\nLine 6\nLine 7\nLine 8",
			"time":  "2026-12-07 19:01:00",
		},
		{
			"seq":   2,
			"agent": "be-worker",
			"kind":  "",
			"text":  "@fe-verifier [done] Disk sync and transcript tailer implemented.\nScreenshot: " + workerShotPath + " | New Overview hero and workstreams\nScreenshot: " + outsidePNG + " | Should be ignored",
			"time":  "2026-12-07 19:05:12",
		},
		{
			"seq":   3,
			"agent": "fe-verifier",
			"kind":  "",
			"text":  "@be-worker [bug] Please confirm Alt+S restores focus cleanly after Esc.",
			"time":  "2026-12-07 19:07:30",
		},
	}
	var sb strings.Builder
	for _, item := range boardLines {
		b, err := json.Marshal(item)
		if err != nil {
			t.Fatal(err)
		}
		sb.Write(b)
		sb.WriteByte('\n')
	}
	writeFile("board.jsonl", sb.String())

	// Seed worker live transcript tail.
	transcript := strings.Join([]string{
		`{"step_index":41,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-07T11:04:00Z","model":"gemini-4-neon-xhigh","input_tokens":4200,"cache_read_tokens":81000,"output_tokens":120,"tool_calls":[{"name":"edit_file","args":{"Path":"D:/projects/tern-agy/internal/ui/swarm_store.go"}}]}`,
		`{"step_index":42,"source":"MODEL","type":"PLANNER_RESPONSE","status":"RUNNING","created_at":"2026-12-07T11:06:15Z","model":"gemini-4-neon-xhigh","input_tokens":4500,"cache_read_tokens":84000,"output_tokens":60,"tool_calls":[{"name":"run_command","args":{"CommandLine":"go test -race ./internal/ui","toolSummary":"Run Swarm UI tests"}}]}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(workerLogsDir, "transcript.jsonl"), []byte(transcript), 0o644); err != nil {
		t.Fatal(err)
	}
	return workerShotPath
}

func startMockSwarmApp(t *testing.T, sessionID, brainRoot string) (*ui.App, *sync.Mutex, *[]string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)

	ws := t.TempDir()
	home := t.TempDir()
	var mu sync.Mutex
	var prompts []string

	app := ui.NewApp(ctx, ui.Options{
		Cwd:        ws,
		HomeDir:    home,
		BrainRoots: []string{brainRoot},
		ResumeID:   sessionID,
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
							"result":  map[string]any{"protocolVersion": 1, "agentInfo": map[string]any{"name": "Antigravity", "version": "2.1.0"}},
						})
					case "session/new", "session/load", "session/resume":
						sid := sessionID
						if pSid, _ := params["sessionId"].(string); pSid != "" {
							sid = pSid
						}
						send(map[string]any{
							"jsonrpc": "2.0",
							"id":      id,
							"result":  map[string]any{"sessionId": sid},
						})
					case "session/prompt":
						blocks, _ := params["prompt"].([]any)
						last, _ := blocks[len(blocks)-1].(map[string]any)
						txt, _ := last["text"].(string)
						mu.Lock()
						prompts = append(prompts, txt)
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
	t.Cleanup(app.Shutdown)
	return app, &mu, &prompts
}

func TestSwarmWorkspaceCommandsShortcutsAndViews(t *testing.T) {
	brainRoot := t.TempDir()
	const sid = "swarm-sess-100"
	shotPath := seedDiskSwarmFixture(t, brainRoot, sid)

	app, mu, prompts := startMockSwarmApp(t, sid, brainRoot)

	// Kick session creation / load so SessionID matches our seeded swarm directory.
	app.SubmitPrompt("ping")
	waitUntil(t, 2*time.Second, "session connected", func() bool {
		return app.SessionID() == sid
	})

	// 1. `/swarm board` is intercepted locally and opens the Board tab (never sent to ACP).
	app.SubmitPrompt("/swarm board")
	view := app.SnapshotView()
	if findNode(view.Layer, func(n tern.Node) bool { return n.Kind == tern.KindOverlay && n.Props["role"] == "tagy.swarm.workspace" }) == nil {
		t.Fatal("expected `/swarm board` to open Swarm Workspace overlay")
	}
	// Verify the rich Board message stream renders `ui.Message` cards and toolbar.
	if findNode(view.Layer, func(n tern.Node) bool { return n.Kind == tern.KindMessage && n.Props["role"] == "tagy.swarm.msg" }) == nil {
		t.Fatal("expected Board tab to render native ui.Message posts")
	}
	mu.Lock()
	gotPrompts := append([]string(nil), (*prompts)...)
	mu.Unlock()
	for _, p := range gotPrompts {
		if strings.Contains(p, "/swarm board") {
			t.Fatalf("expected `/swarm board` to stay local, but it was sent to ACP: %v", gotPrompts)
		}
	}

	// 2. Switch to Overview via `1`: verify Goal Hero, Workstream thread card, Needs Attention, and Screenshot Timeline.
	if err := app.HandleKey(tern.Key{Name: "1", Text: "1"}); err != nil {
		t.Fatal(err)
	}
	view = app.SnapshotView()
	if findNode(view.Layer, func(n tern.Node) bool { return n.Props["role"] == "tagy.swarm.hero" }) == nil {
		t.Fatal("expected Overview Goal Hero card")
	}
	if findNode(view.Layer, func(n tern.Node) bool { return n.Props["role"] == "tagy.swarm.attention" }) == nil {
		t.Fatal("expected Overview Needs Attention card for [bug] post")
	}
	if findNode(view.Layer, func(n tern.Node) bool { return n.Props["role"] == "tagy.swarm.shots" }) == nil {
		t.Fatal("expected Overview Screenshot Timeline section")
	}
	// Verify only the valid screenshot inside the worker brain dir is rendered (outside path rejected).
	shotCards := 0
	walkNodes(view.Layer, func(n tern.Node) {
		if n.Props["role"] == "tagy.swarm.shot.card" {
			shotCards++
		}
	})
	if shotCards != 1 {
		t.Fatalf("expected exactly 1 safe screenshot card (got %d) for %s", shotCards, shotPath)
	}

	// 3. Switch to Agents tab via `3`: verify Live Worker Inspector & transcript.jsonl trace rail.
	if err := app.HandleKey(tern.Key{Name: "3", Text: "3"}); err != nil {
		t.Fatal(err)
	}
	view = app.SnapshotView()
	if findNode(view.Layer, func(n tern.Node) bool { return n.Props["role"] == "tagy.swarm.inspector" }) == nil {
		t.Fatal("expected Agents Live Inspector panel")
	}
	traceNode := findNode(view.Layer, func(n tern.Node) bool { return n.Kind == tern.KindTrace })
	if traceNode == nil {
		t.Fatal("expected live ui.Trace rail parsed from worker transcript.jsonl")
	}

	// 4. Switch to Board via `2`, test inline `/` search input isolation (typing `q` must not close overlay!).
	if err := app.HandleKey(tern.Key{Name: "2", Text: "2"}); err != nil {
		t.Fatal(err)
	}
	if err := app.HandleKey(tern.Key{Name: "/", Text: "/"}); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(app.FocusSyncForTest(), ".search") {
		t.Fatalf("expected focus on board search input, got %q", app.FocusSyncForTest())
	}
	if err := app.HandleKey(tern.Key{Name: "q", Text: "q"}); err != nil {
		t.Fatal(err)
	}
	view = app.SnapshotView()
	if findNode(view.Layer, func(n tern.Node) bool { return n.Props["role"] == "tagy.swarm.workspace" }) == nil {
		t.Fatal("typing 'q' inside Search must not close Swarm Workspace")
	}
	// Escape exits Search mode cleanly without closing Workspace.
	if err := app.HandleKey(tern.Key{Name: "escape"}); err != nil {
		t.Fatal(err)
	}

	// 5. Test inline Quick Reply (`r` -> type -> `Enter`) sends message directly to ACP.
	if err := app.HandleKey(tern.Key{Name: "r", Text: "r"}); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(app.FocusSyncForTest(), ".reply") {
		t.Fatalf("expected focus on board quick reply input, got %q", app.FocusSyncForTest())
	}
	for _, ch := range "@be-worker status?" {
		if err := app.HandleKey(tern.Key{Name: string(ch), Text: string(ch)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := app.HandleKey(tern.Key{Name: "enter"}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 2*time.Second, "quick reply sent to ACP", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(*prompts) >= 2 && (*prompts)[len(*prompts)-1] == "@be-worker status?"
	})

	// 6. Alt+S closes Workspace and restores Composer focus.
	if err := app.HandleKey(tern.Key{Name: "s", Alt: true}); err != nil {
		t.Fatal(err)
	}
	view = app.SnapshotView()
	if findNode(view.Layer, func(n tern.Node) bool { return n.Props["role"] == "tagy.swarm.workspace" }) != nil {
		t.Fatal("expected Alt+S to close Swarm Workspace")
	}
	if app.FocusSyncForTest() != "dock.wrap.composer.body.input" {
		t.Fatalf("expected composer focus restored after closing Swarm Workspace, got %q", app.FocusSyncForTest())
	}

	// 7. Swarm Dock bar should be visible, and Alt+X should hide then restore it.
	if findNode(view.Dock, func(n tern.Node) bool { return n.Props["role"] == "tagy.swarm.dock" }) == nil {
		t.Fatal("expected Swarm Dock status bar above composer")
	}
	if err := app.HandleKey(tern.Key{Name: "x", Alt: true}); err != nil {
		t.Fatal(err)
	}
	view = app.SnapshotView()
	if findNode(view.Dock, func(n tern.Node) bool { return n.Props["role"] == "tagy.swarm.dock" }) != nil {
		t.Fatal("expected Alt+X to hide Swarm Dock status bar")
	}
	if err := app.HandleKey(tern.Key{Name: "x", Alt: true}); err != nil {
		t.Fatal(err)
	}
	view = app.SnapshotView()
	if findNode(view.Dock, func(n tern.Node) bool { return n.Props["role"] == "tagy.swarm.dock" }) == nil {
		t.Fatal("expected second Alt+X to restore Swarm Dock status bar")
	}
}

func TestSwarmCompletionsAndEmptyStateDiscovery(t *testing.T) {
	brainRoot := t.TempDir()
	seedDiskSwarmFixture(t, brainRoot, "historical-swarm-99")

	// Start in a fresh conversation that has NO swarm of its own.
	app, _, _ := startMockSwarmApp(t, "fresh-sess-01", brainRoot)

	// 1. Pressing Alt+S on an empty conversation still opens the Swarm Workspace
	// and lists recent local swarms for instant inspection!
	if err := app.HandleKey(tern.Key{Name: "s", Alt: true}); err != nil {
		t.Fatal(err)
	}
	view := app.SnapshotView()
	if findNode(view.Layer, func(n tern.Node) bool { return n.Props["role"] == "tagy.swarm.workspace" }) == nil {
		t.Fatal("expected Alt+S to open Swarm Workspace even when no swarm is active")
	}
	if findNode(view.Layer, func(n tern.Node) bool { return n.Props["role"] == "tagy.swarm.recent.card" }) == nil {
		t.Fatal("expected Recent Local Swarms discovery card in empty state")
	}
	// Esc closes empty workspace cleanly.
	if err := app.HandleKey(tern.Key{Name: "escape"}); err != nil {
		t.Fatal(err)
	}

	// 2. Typing `/swarm ` offers `/swarm board`, `/swarm overview`, `/swarm agents` completions.
	for _, ch := range "/swarm " {
		if err := app.HandleKey(tern.Key{Name: string(ch), Text: string(ch)}); err != nil {
			t.Fatal(err)
		}
	}
	view = app.SnapshotView()
	if findNode(view.Layer, func(n tern.Node) bool { return n.Props["role"] == "omp.autocomplete" }) == nil {
		t.Fatal("expected `/swarm ` to open subcommand autocomplete popup")
	}
	// Pressing Enter accepts `/swarm board` and immediately opens Swarm Workspace.
	if err := app.HandleKey(tern.Key{Name: "enter"}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 2*time.Second, "autocomplete `/swarm board` opens Swarm Workspace", func() bool {
		v := app.SnapshotView()
		return findNode(v.Layer, func(n tern.Node) bool { return n.Props["role"] == "tagy.swarm.workspace" }) != nil
	})
}

func TestSwarmWorkspaceTSPWiredEndToEndAndLightbox(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()

	brainRoot := t.TempDir()
	const sid = "swarm-wire-sess-01"
	seedDiskSwarmFixture(t, brainRoot, sid)

	h := newTSPHarness(t, ctx)
	app, _, _ := startMockSwarmApp(t, sid, brainRoot)

	runDone := make(chan error, 1)
	go func() {
		runDone <- app.RunTSP(h.session, nil)
	}()
	defer func() {
		app.Shutdown()
		<-runDone
	}()

	// Wait for initial session load and swarm dock rendering over TSP wire.
	waitUntil(t, 4*time.Second, "session connected & swarm dock rendered", func() bool {
		return app.SessionID() == sid && h.hasRenderedNode("dock.wrap.swarm_dock")
	})

	// Open Swarm Workspace via Alt+S -> Overview renders hero, threads & screenshot timeline.
	if err := app.HandleKey(tern.Key{Name: "s", Alt: true}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 3*time.Second, "swarm workspace rendered on TSP wire", func() bool {
		return h.hasRenderedNode("layer.swarm_board") && h.hasRenderedNode("layer.swarm_board.ov_scroll.ov_body.hero")
	})

	// Click screenshot card -> opens Lightbox with native ui.Media.
	v := app.SnapshotView()
	shotCard := findNode(v.Layer, func(n tern.Node) bool { return n.Props["role"] == "tagy.swarm.shot.card" })
	if shotCard == nil || shotCard.Handlers.OnClick == nil {
		t.Fatal("expected clickable screenshot card in Overview")
	}
	shotCard.Handlers.OnClick(&tern.Action{Act: "click"})
	waitUntil(t, 3*time.Second, "screenshot lightbox rendered", func() bool {
		return h.hasRenderedNode("layer.swarm_board.lightbox")
	})

	// Escape exits Lightbox back to Overview, then `2` enters Board, `3` enters Agents, `q` closes back to composer.
	if err := app.HandleKey(tern.Key{Name: "escape"}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 3*time.Second, "lightbox dismissed", func() bool {
		return !h.hasRenderedNode("layer.swarm_board.lightbox") && h.hasRenderedNode("layer.swarm_board")
	})

	if err := app.HandleKey(tern.Key{Name: "2", Text: "2"}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 3*time.Second, "board stream rendered", func() bool {
		return h.hasRenderedNode("layer.swarm_board.board_root.toolbar.search") &&
			h.hasRenderedNode("layer.swarm_board.board_root.reply_bar.reply")
	})

	if err := app.HandleKey(tern.Key{Name: "3", Text: "3"}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 3*time.Second, "agents live inspector rendered", func() bool {
		return h.hasRenderedNode("layer.swarm_board.agents_split.inspector_scroll")
	})

	focusBeforeClose := len(h.focusHistory())
	if err := app.HandleKey(tern.Key{Name: "q", Text: "q"}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 3*time.Second, "workspace closed cleanly and focus returned over TSP wire", func() bool {
		v := app.SnapshotView()
		return findNode(v.Layer, func(n tern.Node) bool { return n.Props["role"] == "tagy.swarm.workspace" }) == nil &&
			h.focusCountSince(focusBeforeClose, "dock.wrap.composer.body.input") > 0
	})
}

func findNode(el tern.Element, pred func(tern.Node) bool) *tern.Node {
	var found *tern.Node
	walkNodes(el, func(n tern.Node) {
		if found == nil && pred(n) {
			cp := n
			found = &cp
		}
	})
	return found
}

func walkNodes(el tern.Element, fn func(tern.Node)) {
	if el == nil {
		return
	}
	n := el.Node()
	fn(n)
	for _, slot := range n.Slots {
		walkNodes(slot, fn)
	}
	for _, child := range n.Children {
		walkNodes(child, fn)
	}
}
