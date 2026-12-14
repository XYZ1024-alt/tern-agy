package ui_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/XYZ1024-alt/tern-agy/internal/acp"
	"github.com/XYZ1024-alt/tern-agy/internal/ui"
	"github.com/stencil-hq/tern-sdk/go/tern"
)

func startTasksTestApp(t *testing.T, ctx context.Context, brainRoot, sessionID string) *ui.App {
	t.Helper()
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
	t.Cleanup(app.Shutdown)

	app.SubmitPrompt("ping")
	waitUntil(t, 3*time.Second, "session initialized", func() bool {
		return strings.Contains(tern.Plain(app.SnapshotView(), 120), "ping")
	})
	return app
}

func makeTasksSessionDirs(t *testing.T, brainRoot, sessionID string) (tasksDir, msgDir, logsDir string) {
	t.Helper()
	sysDir := filepath.Join(brainRoot, sessionID, ".system_generated")
	tasksDir = filepath.Join(sysDir, "tasks")
	msgDir = filepath.Join(sysDir, "messages")
	logsDir = filepath.Join(sysDir, "logs")
	for _, d := range []string{tasksDir, msgDir, logsDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	return tasksDir, msgDir, logsDir
}

func TestTasksCommandCompletionAndModal(t *testing.T) {
	// 1. `/tasks` is registered in slash-command autocomplete with consistent wording.
	items := ui.MatchCommandCompletions("tas", nil)
	found := false
	for _, it := range items {
		if it.Label == "/tasks" {
			if !strings.Contains(it.Detail, "Background Tasks") {
				t.Fatalf("expected /tasks completion detail to mention Background Tasks, got %q", it.Detail)
			}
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
	tasksDir, msgDir, logsDir := makeTasksSessionDirs(t, brainRoot, sessionID)

	if err := os.WriteFile(filepath.Join(tasksDir, "task-12.log"), []byte("line1: compiling shader\nline2: 50% done\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tasksDir, "task-9.log"), []byte("old build output\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	transcriptLines := strings.Join([]string{
		`{"step_index":12,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"2026-12-11T18:52:27Z","content":"Tool is running as a background task with task id: tasks-sess-1/task-12\nTask Description: cargo build --release"}`,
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

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	app := startTasksTestApp(t, ctx, brainRoot, sessionID)

	// 3. Open `/tasks` and verify the running task (task-12) stays running despite transcript step DONE,
	// renders under the dedicated `tagy.tasks.modal` role, and uses "Stop via Agent".
	app.OpenTasksModal()
	wv := inspectView(t, app.SnapshotView())
	ov := findWireNodeByID(wv.Layer, "layer.tasks_modal")
	if ov == nil {
		t.Fatal("expected layer.tasks_modal overlay in Layer")
	}
	if role, _ := ov.P["role"].(string); role != "tagy.tasks.modal" {
		t.Fatalf("expected dedicated role 'tagy.tasks.modal', got %q", role)
	}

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
	if !strings.Contains(s1, "Stop via Agent") {
		t.Fatalf("expected 'Stop via Agent' button label, got:\n%s", s1)
	}

	// 4. PageUp/PageDown keys are handled cleanly while modal is open.
	if err := app.HandleKey(tern.Key{Name: "pgdown"}); err != nil {
		t.Fatalf("HandleKey(pgdown): %v", err)
	}
	if err := app.HandleKey(tern.Key{Name: "pgup"}); err != nil {
		t.Fatalf("HandleKey(pgup): %v", err)
	}

	// 5. Move selection down to task-9 and verify its log & status render.
	if err := app.HandleKey(tern.Key{Name: "down"}); err != nil {
		t.Fatalf("HandleKey(down): %v", err)
	}
	s2 := tern.Plain(tern.View{Layer: app.SnapshotView().Layer}, 140)
	if !strings.Contains(s2, "old build output") {
		t.Fatalf("expected task-9 log output after pressing down, got:\n%s", s2)
	}

	// 6. Ctrl+C closes the modal cleanly and restores focus.
	if err := app.HandleKey(tern.Key{Name: "c", Ctrl: true}); err != nil {
		t.Fatalf("HandleKey(ctrl+c): %v", err)
	}
	s3 := tern.Plain(tern.View{Layer: app.SnapshotView().Layer}, 140)
	if strings.Contains(s3, "Background Tasks") {
		t.Fatalf("expected tasks_modal to close on Ctrl+C, got:\n%s", s3)
	}
}

func TestTasksModalRejectsSymlinkAndEscapedLogPaths(t *testing.T) {
	brainRoot := t.TempDir()
	sessionID := "tasks-sec-1"
	tasksDir, msgDir, _ := makeTasksSessionDirs(t, brainRoot, sessionID)

	secretDir := t.TempDir()
	secretPath := filepath.Join(secretDir, "secret.txt")
	if err := os.WriteFile(secretPath, []byte("TOP_SECRET_CREDENTIAL_DATA\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Message referencing an outside path via `Task logs are available at:`.
	escapedMsg := fmt.Sprintf(`{
		"sender": "%s/task-30",
		"timestamp": "2026-12-11T19:00:00Z",
		"content": "Task id \"%s/task-30\" finished with result:\nCommand exited with code 0.\nTask logs are available at: %s"
	}`, sessionID, sessionID, strings.ReplaceAll(secretPath, `\`, `\\`))
	if err := os.WriteFile(filepath.Join(msgDir, "m30.json"), []byte(escapedMsg), 0o644); err != nil {
		t.Fatal(err)
	}

	// Also attempt a symlink inside tasksDir pointing outside (skipped silently if OS denies symlink privilege).
	symlinkCreated := os.Symlink(secretPath, filepath.Join(tasksDir, "task-77.log")) == nil

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	app := startTasksTestApp(t, ctx, brainRoot, sessionID)

	app.OpenTasksModal()
	wv := inspectView(t, app.SnapshotView())
	if findWireNodeByID(wv.Layer, "layer.tasks_modal.split.right.col.path") != nil {
		t.Fatal("unvalidated outside log path must never populate LogPath node")
	}
	plain := tern.Plain(tern.View{Layer: app.SnapshotView().Layer}, 160)
	if strings.Contains(plain, "TOP_SECRET_CREDENTIAL_DATA") {
		t.Fatalf("secret file outside tasksDir must never be read or displayed:\n%s", plain)
	}
	if symlinkCreated && strings.Contains(plain, "task-77") {
		t.Fatalf("symlink pointing outside tasksDir must be rejected, got:\n%s", plain)
	}
}

func TestTasksModalMessageTimestampOrderingAndFalsePositiveKeywords(t *testing.T) {
	brainRoot := t.TempDir()
	sessionID := "tasks-order-1"
	_, msgDir, _ := makeTasksSessionDirs(t, brainRoot, sessionID)

	// Filename `a_newer.json` sorts BEFORE `z_older.json` alphabetically, but has a NEWER timestamp.
	// Its command output also contains "0 failed" and "error: none" after `Command output:`.
	newerMsg := `{
		"sender": "tasks-order-1/task-5",
		"timestamp": "2026-12-11T20:05:00Z",
		"renderDetails": {"messageTitle": "Unit tests finished"},
		"content": "Task id \"tasks-order-1/task-5\" finished with result:\nDuration: 4s\nCommand exited with code 0.\n\nCommand output:\n12 passed, 0 failed\nerror: none\ncancelled: 0"
	}`
	olderMsg := `{
		"sender": "tasks-order-1/task-5",
		"timestamp": "2026-12-11T20:01:00Z",
		"renderDetails": {"messageTitle": "Task failed earlier"},
		"content": "Task id \"tasks-order-1/task-5\" finished with result:\nCommand exited with code 1.\n\nCommand output:\nbuild failed"
	}`
	if err := os.WriteFile(filepath.Join(msgDir, "a_newer.json"), []byte(newerMsg), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(msgDir, "z_older.json"), []byte(olderMsg), 0o644); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	app := startTasksTestApp(t, ctx, brainRoot, sessionID)

	app.OpenTasksModal()
	plain := tern.Plain(tern.View{Layer: app.SnapshotView().Layer}, 160)
	if !strings.Contains(plain, "completed") || !strings.Contains(plain, "✓ done") {
		t.Fatalf("expected newer exit-code-0 message to classify task-5 as completed despite output keywords and older z_older.json, got:\n%s", plain)
	}
	if strings.Contains(plain, "× failed") {
		t.Fatalf("older message or output keywords must not misclassify task-5 as failed:\n%s", plain)
	}
}

func TestTasksModalSelectionStabilityAcrossRefreshes(t *testing.T) {
	brainRoot := t.TempDir()
	sessionID := "tasks-sel-1"
	tasksDir, msgDir, _ := makeTasksSessionDirs(t, brainRoot, sessionID)

	if err := os.WriteFile(filepath.Join(tasksDir, "task-12.log"), []byte("task twelve log\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tasksDir, "task-9.log"), []byte("task nine unique marker\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	doneMsg := `{
		"sender": "tasks-sel-1/task-9",
		"timestamp": "2026-12-11T18:51:00Z",
		"content": "Task id \"tasks-sel-1/task-9\" finished with result:\nCommand exited with code 0."
	}`
	if err := os.WriteFile(filepath.Join(msgDir, "m9.json"), []byte(doneMsg), 0o644); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	app := startTasksTestApp(t, ctx, brainRoot, sessionID)

	app.OpenTasksModal()
	// Select task-9 (index 1).
	if err := app.HandleKey(tern.Key{Name: "down"}); err != nil {
		t.Fatalf("HandleKey(down): %v", err)
	}
	before := tern.Plain(tern.View{Layer: app.SnapshotView().Layer}, 160)
	if !strings.Contains(before, "task nine unique marker") {
		t.Fatalf("expected task-9 selected before refresh, got:\n%s", before)
	}

	// Add a brand-new running task-20 that sorts to index 0, then trigger `r` refresh.
	if err := os.WriteFile(filepath.Join(tasksDir, "task-20.log"), []byte("brand new task twenty\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := app.HandleKey(tern.Key{Name: "r"}); err != nil {
		t.Fatalf("HandleKey(r): %v", err)
	}
	waitUntil(t, 3*time.Second, "task-20 discovered on refresh", func() bool {
		return strings.Contains(tern.Plain(tern.View{Layer: app.SnapshotView().Layer}, 160), "task-20")
	})

	// Selection must remain anchored on task-9 despite task-20 shifting indices!
	after := tern.Plain(tern.View{Layer: app.SnapshotView().Layer}, 160)
	if !strings.Contains(after, "task nine unique marker") {
		t.Fatalf("expected selection to remain anchored on task-9 after refresh, got:\n%s", after)
	}
}

func TestTasksModalBoundedLogTailAndLongTranscriptLine(t *testing.T) {
	brainRoot := t.TempDir()
	sessionID := "tasks-big-1"
	tasksDir, _, logsDir := makeTasksSessionDirs(t, brainRoot, sessionID)

	// 1. Write a >40 KB log file with multi-byte UTF-8 lines.
	var logBuf strings.Builder
	for i := 0; i < 900; i++ {
		fmt.Fprintf(&logBuf, "✓ line-%04d: building module αβγδεζ\n", i)
	}
	if err := os.WriteFile(filepath.Join(tasksDir, "task-88.log"), []byte(logBuf.String()), 0o644); err != nil {
		t.Fatal(err)
	}

	// 2. Write a transcript.jsonl with a >4.2 MB single line BEFORE the task-88 line
	// so any fixed 4 MB bufio.Scanner would have aborted before reaching task-88.
	hugePadding := strings.Repeat("x", 4*1024*1024+256*1024)
	hugeLine := fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"GENERIC","status":"DONE","content":"%s"}`, hugePadding)
	taskLine := `{"step_index":88,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"2026-12-11T21:00:00Z","content":"Tool is running as a background task with task id: tasks-big-1/task-88\nTask Description: huge transcript survival check"}`
	if err := os.WriteFile(filepath.Join(logsDir, "transcript.jsonl"), []byte(hugeLine+"\n"+taskLine+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	app := startTasksTestApp(t, ctx, brainRoot, sessionID)

	app.OpenTasksModal()
	plain := tern.Plain(tern.View{Layer: app.SnapshotView().Layer}, 160)
	if !utf8.ValidString(plain) {
		t.Fatal("rendered bounded log tail contains invalid UTF-8")
	}
	if !strings.Contains(plain, "huge transcript survival check") {
		t.Fatalf("expected transcript parser to survive >4 MB line and enrich task-88, got:\n%s", plain)
	}
	if !strings.Contains(plain, "showing last 32.0 KB") || !strings.Contains(plain, "line-0899") {
		t.Fatalf("expected bounded 32 KB log tail with final line, got:\n%s", plain)
	}
}
