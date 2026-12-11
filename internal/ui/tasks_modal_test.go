package ui_test

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/XYZ1024-alt/tern-agy/internal/acp"
	"github.com/XYZ1024-alt/tern-agy/internal/ui"
	"github.com/stencil-hq/tern-sdk/go/tern"
)

func TestTasksCommandCompletionAndModal(t *testing.T) {
	// 1. `/tasks` is registered in slash-command autocomplete.
	items := ui.MatchCommandCompletions("tas", nil)
	found := false
	for _, it := range items {
		if it.Label == "/tasks" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected /tasks in MatchCommandCompletions(\"tas\"), got %+v", items)
	}

	// 2. Seed a fake session brain directory with one running task and one cancelled task.
	brainRoot := t.TempDir()
	sessionID := "tasks-sess-1"
	sysDir := filepath.Join(brainRoot, sessionID, ".system_generated")
	tasksDir := filepath.Join(sysDir, "tasks")
	msgDir := filepath.Join(sysDir, "messages")
	logsDir := filepath.Join(sysDir, "logs")
	for _, d := range []string{tasksDir, msgDir, logsDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	if err := os.WriteFile(filepath.Join(tasksDir, "task-12.log"), []byte("line1: compiling shader\nline2: 50% done\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tasksDir, "task-9.log"), []byte("old build output\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	transcriptLines := strings.Join([]string{
		`{"step_index":12,"source":"MODEL","type":"GENERIC","status":"RUNNING","created_at":"2026-12-11T18:52:27Z","content":"Tool is running as a background task with task id: tasks-sess-1/task-12\nTask Description: cargo build --release"}`,
		`{"step_index":9,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"2026-12-11T18:50:00Z","content":"Tool is running as a background task with task id: tasks-sess-1/task-9\nTask Description: old job"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(logsDir, "transcript.jsonl"), []byte(transcriptLines), 0o644); err != nil {
		t.Fatal(err)
	}

	cancelMsg := `{
		"id": "m1",
		"sender": "tasks-sess-1/task-9",
		"timestamp": "2026-12-11T18:51:00Z",
		"renderDetails": {"messageTitle": "old job was canceled"},
		"content": "Task id \"tasks-sess-1/task-9\" was canceled with result:\nTool execution was canceled",
		"sourceMetadata": {
			"tool": {
				"stepIndex": 9,
				"toolCall": {
					"name": "run_command",
					"argumentsJson": "{\"CommandLine\":\"echo old\",\"toolSummary\":\"Old background job\"}"
				}
			}
		}
	}`
	if err := os.WriteFile(filepath.Join(msgDir, "m1.json"), []byte(cancelMsg), 0o644); err != nil {
		t.Fatal(err)
	}

	// 3. Spin up an App backed by an in-memory ACP stub so sessionID is set to `tasks-sess-1`.
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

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
			switch method {
			case "initialize":
				send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"protocolVersion": 1, "agentInfo": map[string]any{"name": "agy", "version": "2.1.0"}}})
			case "session/new":
				send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"sessionId": sessionID}})
			case "session/prompt":
				send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"stopReason": "end_turn"}})
			}
		}
	}()

	app := ui.NewApp(ctx, ui.Options{
		Cwd:        t.TempDir(),
		HomeDir:    t.TempDir(),
		BrainRoots: []string{brainRoot},
		StartBackend: func(bctx context.Context, cfg acp.Config) (*acp.Client, error) {
			return acp.NewClientOverIO(bctx, clientInR, clientOutW, cfg), nil
		},
	})
	defer app.Shutdown()

	app.SubmitPrompt("ping")
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(tern.Plain(app.SnapshotView(), 120), "ping") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	// 4. Open `/tasks` and verify the running task (task-12) is listed first with its live log.
	app.OpenTasksModal()
	s1 := tern.Plain(tern.View{Layer: app.SnapshotView().Layer}, 140)
	if !strings.Contains(s1, "Background Tasks") {
		t.Fatalf("expected tasks_modal overlay to be open, got:\n%s", s1)
	}
	if !strings.Contains(s1, "task-12") || !strings.Contains(s1, "compiling shader") {
		t.Fatalf("expected running task-12 and its log tail in tasks_modal, got:\n%s", s1)
	}
	if !strings.Contains(s1, "1 running") || !strings.Contains(s1, "2 total") {
		t.Fatalf("expected 1 running / 2 total badges in tasks_modal, got:\n%s", s1)
	}

	// 5. Move selection down to task-9 and verify its log & status render.
	if err := app.HandleKey(tern.Key{Name: "down"}); err != nil {
		t.Fatalf("HandleKey(down): %v", err)
	}
	s2 := tern.Plain(tern.View{Layer: app.SnapshotView().Layer}, 140)
	if !strings.Contains(s2, "old build output") {
		t.Fatalf("expected task-9 log output after pressing down, got:\n%s", s2)
	}

	// 6. Press Escape to close the modal.
	if err := app.HandleKey(tern.Key{Name: "escape"}); err != nil {
		t.Fatalf("HandleKey(escape): %v", err)
	}
	s3 := tern.Plain(tern.View{Layer: app.SnapshotView().Layer}, 140)
	if strings.Contains(s3, "Background Tasks") {
		t.Fatalf("expected tasks_modal to close on Escape, got:\n%s", s3)
	}
}
