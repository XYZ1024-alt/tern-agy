package acp_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/XYZ1024-alt/tern-agy/internal/acp"
)

func TestBuildACPArgsGuardrail1(t *testing.T) {
	args := acp.BuildACPArgs(acp.Config{
		Cwd:     "/workspace",
		AddDirs: []string{"/extra1", " /extra2 "},
		Sandbox: true,
	})
	want := []string{"acp", "--add-dir", "/extra1", "--add-dir", "/extra2", "--sandbox"}
	if !slices.Equal(args, want) {
		t.Fatalf("BuildACPArgs = %v, want %v", args, want)
	}
	for _, a := range args {
		if strings.Contains(a, "bridge") || strings.Contains(a, "--agent") || strings.Contains(a, "override_user_agent") {
			t.Fatalf("Guardrail 1 violation: unexpected argument %q", a)
		}
	}
}

func TestUnifiedDiff(t *testing.T) {
	oldText := "line 1\nold line 2\nline 3\n"
	newText := "line 1\nnew line 2\nadded line\nline 3\n"
	patch, add, del := acp.UnifiedDiff("/C:/repo/hello.go", oldText, newText)
	if add != 2 || del != 1 {
		t.Fatalf("got +%d -%d, want +2 -1", add, del)
	}
	if !strings.Contains(patch, "--- a/C:/repo/hello.go") || !strings.Contains(patch, "-old line 2") || !strings.Contains(patch, "+new line 2") {
		t.Fatalf("unexpected unified diff:\n%s", patch)
	}
}

func TestClientStreamingPermissionAndConfigRoundtrip(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	wsDir := t.TempDir()
	clientInR, serverOutW := io.Pipe()
	serverInR, clientOutW := io.Pipe()

	var (
		mu          sync.Mutex
		updates     []acp.SessionUpdate
		permReqs    []acp.PermissionRequest
		elicReqs    []acp.ElicitationRequest
		rawInitCaps map[string]any
		rawNewParam map[string]any
	)

	client := acp.NewClientOverIO(ctx, clientInR, clientOutW, acp.Config{
		Cwd: wsDir,
		Callbacks: acp.Callbacks{
			OnUpdate: func(u acp.SessionUpdate) {
				mu.Lock()
				updates = append(updates, u)
				mu.Unlock()
			},
			OnPermission: func(_ context.Context, req acp.PermissionRequest) (acp.PermissionOutcome, error) {
				mu.Lock()
				permReqs = append(permReqs, req)
				mu.Unlock()
				return acp.PermissionOutcome{
					Outcome:  "selected",
					OptionID: req.SelectOptionID(true, false),
				}, nil
			},
			OnElicitation: func(_ context.Context, req acp.ElicitationRequest) (acp.ElicitationResponse, error) {
				mu.Lock()
				elicReqs = append(elicReqs, req)
				mu.Unlock()
				return acp.ElicitationResponse{
					Action:  "accept",
					Content: map[string]any{"answer": "42"},
				}, nil
			},
		},
	})
	defer client.Close()

	// Simulated `agy acp` stdio server goroutine.
	serverErrCh := make(chan error, 1)
	go func() {
		defer close(serverErrCh)
		defer serverOutW.Close()

		var wMu sync.Mutex
		send := func(v any) {
			wMu.Lock()
			defer wMu.Unlock()
			b, _ := json.Marshal(v)
			_, _ = serverOutW.Write(append(b, '\n'))
		}

		rd := bufio.NewReader(serverInR)
		var serverReplyCh sync.Map // string id -> chan map[string]any

		for {
			line, err := rd.ReadBytes('\n')
			if err != nil {
				return
			}
			var msg map[string]any
			if err := json.Unmarshal(line, &msg); err != nil {
				serverErrCh <- err
				return
			}
			method, _ := msg["method"].(string)
			id := msg["id"]

			if method == "" && id != nil {
				// Client response to server's reverse request!
				key := fmt.Sprint(id)
				if v, ok := serverReplyCh.Load(key); ok {
					v.(chan map[string]any) <- msg
				}
				continue
			}

			switch method {
			case "initialize":
				initParams, _ := msg["params"].(map[string]any)
				capsMap, _ := initParams["clientCapabilities"].(map[string]any)
				mu.Lock()
				rawInitCaps = capsMap
				mu.Unlock()
				send(map[string]any{
					"jsonrpc": "2.0",
					"id":      id,
					"result": map[string]any{
						"protocolVersion": 1,
						"agentInfo":       map[string]any{"name": "Antigravity ACP Server", "version": "1.5.21"},
						"agentCapabilities": map[string]any{
							"loadSession":        true,
							"promptCapabilities": map[string]any{"image": true, "embeddedContext": true},
						},
					},
				})

			case "session/new":
				paramsMap, _ := msg["params"].(map[string]any)
				mu.Lock()
				rawNewParam = paramsMap
				mu.Unlock()
				send(map[string]any{
					"jsonrpc": "2.0",
					"id":      id,
					"result": map[string]any{
						"sessionId": "sess-123",
						"configOptions": []map[string]any{
							{
								"id":           "model",
								"name":         "Model",
								"category":     "model",
								"type":         "select",
								"currentValue": "gemini-4-neon",
								"options": []map[string]any{
									{"value": "gemini-4-neon", "name": "Gemini 4 Neon"},
									{"value": "claude-sonnet-5-5", "name": "Claude Sonnet 5.5"},
								},
							},
							{
								"id":           "thought_level",
								"name":         "Thinking Level",
								"category":     "thought_level",
								"type":         "select",
								"currentValue": "high",
								"options": []map[string]any{
									{"value": "low", "name": "Low"},
									{"value": "high", "name": "High"},
								},
							},
							{
								"id":           "mode",
								"name":         "Mode",
								"category":     "mode",
								"type":         "select",
								"currentValue": "default",
								"options": []map[string]any{
									{"value": "default", "name": "Default"},
									{"value": "auto", "name": "Auto"},
								},
							},
						},
					},
				})

			case "session/set_config_option":
				p, _ := msg["params"].(map[string]any)
				send(map[string]any{
					"jsonrpc": "2.0",
					"id":      id,
					"result": map[string]any{
						"configOptions": []map[string]any{
							{
								"id":           p["configId"],
								"name":         "Thinking Level",
								"category":     p["configId"],
								"type":         "select",
								"currentValue": p["value"],
								"options": []map[string]any{
									{"value": "low", "name": "Low"},
									{"value": "high", "name": "High"},
								},
							},
						},
					},
				})

			case "session/prompt":
				// Handle prompt in a goroutine so rd can read reverse-request replies!
				go func(reqID any) {
					send(map[string]any{
						"jsonrpc": "2.0",
						"method":  "session/update",
						"params": map[string]any{
							"sessionId": "sess-123",
							"update": map[string]any{
								"sessionUpdate": "agent_thought_chunk",
								"content":       map[string]any{"type": "text", "text": "Analyzing workspace..."},
							},
						},
					})
					send(map[string]any{
						"jsonrpc": "2.0",
						"method":  "session/update",
						"params": map[string]any{
							"sessionId": "sess-123",
							"update": map[string]any{
								"sessionUpdate": "tool_call",
								"toolCallId":    "call_1",
								"name":          "run_command",
								"kind":          "execute",
								"status":        "pending",
								"title":         "go test ./...",
							},
						},
					})

					// Reverse request 1: string ID "perm-1" (matching agy acp's string IDs!)
					permCh := make(chan map[string]any, 1)
					serverReplyCh.Store("perm-1", permCh)
					send(map[string]any{
						"jsonrpc": "2.0",
						"id":      "perm-1",
						"method":  "session/request_permission",
						"params": map[string]any{
							"sessionId": "sess-123",
							"toolCall": map[string]any{
								"sessionUpdate": "tool_call",
								"toolCallId":    "call_1",
								"name":          "run_command",
								"kind":          "execute",
								"status":        "pending",
								"title":         "go test ./...",
							},
							"options": []map[string]any{
								{"optionId": "allow", "name": "Allow", "kind": "allow_once"},
								{"optionId": "deny", "name": "Deny", "kind": "reject_once"},
							},
						},
					})
					permReply := <-permCh
					resMap, _ := permReply["result"].(map[string]any)
					outcome, _ := resMap["outcome"].(map[string]any)
					if outcome["optionId"] != "allow" {
						serverErrCh <- fmt.Errorf("unexpected permission optionId: %v", outcome)
						return
					}

					// Reverse request 2: fs/write_text_file & fs/read_text_file inside workspace
					targetFile := filepath.Join(wsDir, "note.txt")
					writeCh := make(chan map[string]any, 1)
					serverReplyCh.Store("fs-w", writeCh)
					send(map[string]any{
						"jsonrpc": "2.0",
						"id":      "fs-w",
						"method":  "fs/write_text_file",
						"params":  map[string]any{"path": targetFile, "content": "alpha\nbeta\ngamma"},
					})
					<-writeCh

					readCh := make(chan map[string]any, 1)
					serverReplyCh.Store("fs-r", readCh)
					send(map[string]any{
						"jsonrpc": "2.0",
						"id":      "fs-r",
						"method":  "fs/read_text_file",
						"params":  map[string]any{"path": targetFile, "line": 2, "limit": 1},
					})
					readReply := <-readCh
					readRes, _ := readReply["result"].(map[string]any)
					if readRes["content"] != "beta" {
						serverErrCh <- fmt.Errorf("fs/read_text_file got %q, want beta", readRes["content"])
						return
					}

					// Reverse request 3: elicitation/create
					elicCh := make(chan map[string]any, 1)
					serverReplyCh.Store("elic-1", elicCh)
					send(map[string]any{
						"jsonrpc": "2.0",
						"id":      "elic-1",
						"method":  "elicitation/create",
						"params":  map[string]any{"sessionId": "sess-123", "title": "Confirm port", "message": "Which port?"},
					})
					<-elicCh

					// Stream answer chunks and finish turn
					for _, tok := range []string{"All ", "tests ", "passed!"} {
						send(map[string]any{
							"jsonrpc": "2.0",
							"method":  "session/update",
							"params": map[string]any{
								"sessionId": "sess-123",
								"update": map[string]any{
									"sessionUpdate": "agent_message_chunk",
									"content":       map[string]any{"type": "text", "text": tok},
								},
							},
						})
					}
					send(map[string]any{
						"jsonrpc": "2.0",
						"id":      reqID,
						"result": map[string]any{
							"stopReason": "end_turn",
							"usage":      map[string]any{"inputTokens": 120, "outputTokens": 30, "totalTokens": 150},
						},
					})
				}(id)
			}
		}
	}()

	initRes, err := client.Initialize(ctx)
	if err != nil {
		t.Fatalf("Initialize failed: %v", err)
	}
	if initRes.AgentInfo.Version != "1.5.21" {
		t.Fatalf("unexpected agent version: %s", initRes.AgentInfo.Version)
	}
	mu.Lock()
	topElic, _ := rawInitCaps["elicitation"].(map[string]any)
	metaCaps, _ := rawInitCaps["_meta"].(map[string]any)
	metaElic, _ := metaCaps["elicitation"].(map[string]any)
	mu.Unlock()
	if topElic == nil || topElic["form"] == nil {
		t.Fatalf("expected top-level clientCapabilities.elicitation.form, got %#v", rawInitCaps)
	}
	if metaElic == nil || metaElic["form"] == nil {
		t.Fatalf("expected clientCapabilities._meta.elicitation.form for agy acp ask_question, got %#v", rawInitCaps)
	}

	sess, err := client.NewSession(ctx, wsDir)
	if err != nil {
		t.Fatalf("NewSession failed: %v", err)
	}
	mu.Lock()
	if _, tampered := rawNewParam["_meta"]; tampered {
		mu.Unlock()
		t.Fatalf("Guardrail 1 violation: _meta injected in session/new: %v", rawNewParam)
	}
	mu.Unlock()

	if opt, ok := acp.FindConfig(sess.ConfigOptions, "thought_level"); !ok || opt.CurrentValue != "high" {
		t.Fatalf("expected thought_level=high, got %+v (ok=%v)", opt, ok)
	}

	updatedCfg, err := client.SetConfigOption(ctx, sess.SessionID, "thought_level", "low")
	if err != nil {
		t.Fatalf("SetConfigOption failed: %v", err)
	}
	if opt, ok := acp.FindConfig(updatedCfg, "thought_level"); !ok || opt.CurrentValue != "low" {
		t.Fatalf("expected updated thought_level=low, got %+v", opt)
	}

	promptRes, err := client.Prompt(ctx, sess.SessionID, []acp.PromptBlock{acp.TextBlock("Run tests")})
	if err != nil {
		t.Fatalf("Prompt failed: %v", err)
	}
	if promptRes.StopReason != "end_turn" || promptRes.Usage.TotalTokens != 150 {
		t.Fatalf("unexpected PromptResult: %+v", promptRes)
	}

	// Verify file written inside workspace and path-traversal rejection outside workspace.
	if data, err := os.ReadFile(filepath.Join(wsDir, "note.txt")); err != nil || string(data) != "alpha\nbeta\ngamma" {
		t.Fatalf("unexpected workspace file content: %q, err=%v", string(data), err)
	}

	_ = client.Close()
	select {
	case srvErr := <-serverErrCh:
		if srvErr != nil {
			t.Fatalf("server reported error: %v", srvErr)
		}
	case <-time.After(2 * time.Second):
	}

	mu.Lock()
	defer mu.Unlock()
	if len(permReqs) != 1 || permReqs[0].RequestID != "perm-1" {
		t.Fatalf("expected 1 permission request with id perm-1, got %+v", permReqs)
	}
	if len(elicReqs) != 1 || elicReqs[0].Title != "Confirm port" {
		t.Fatalf("expected 1 elicitation request, got %+v", elicReqs)
	}
	var assembled strings.Builder
	var thought string
	for _, u := range updates {
		switch u.Kind {
		case acp.UpdateAgentMessageChunk:
			assembled.WriteString(u.Text)
		case acp.UpdateAgentThoughtChunk:
			thought += u.Text
		}
	}
	if assembled.String() != "All tests passed!" {
		t.Fatalf("assembled text = %q, want %q", assembled.String(), "All tests passed!")
	}
	if thought != "Analyzing workspace..." {
		t.Fatalf("thought = %q, want Analyzing workspace...", thought)
	}
}

func TestClientUnexpectedEOFUnblocksPendingCall(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	clientInR, serverOutW := io.Pipe()
	serverInR, clientOutW := io.Pipe()

	exitedCh := make(chan error, 1)
	client := acp.NewClientOverIO(ctx, clientInR, clientOutW, acp.Config{
		Callbacks: acp.Callbacks{
			OnExit: func(err error) {
				exitedCh <- err
			},
		},
	})

	go func() {
		buf := make([]byte, 512)
		_, _ = serverInR.Read(buf)
		// Simulate sudden `agy acp` process crash mid-call!
		_ = serverOutW.CloseWithError(io.ErrUnexpectedEOF)
	}()

	_, err := client.Initialize(ctx)
	if err == nil {
		t.Fatal("expected error when server crashes mid-request, got nil")
	}
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("expected wrapped ErrUnexpectedEOF, got %v", err)
	}

	select {
	case exitErr := <-exitedCh:
		if exitErr == nil {
			t.Fatal("expected non-nil OnExit error")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for OnExit callback")
	}
}

func TestParseSessionUpdateToolCallWithArrayContent(t *testing.T) {
	raw := json.RawMessage(`{
		"sessionId": "sess-1",
		"update": {
			"sessionUpdate": "tool_call",
			"toolCallId": "tc-edit-1",
			"name": "edit_file",
			"title": "Edit logo.go",
			"kind": "edit",
			"status": "completed",
			"content": [
				{
					"type": "diff",
					"path": "/repo/logo.go",
					"oldText": "a\n",
					"newText": "b\n"
				}
			]
		}
	}`)
	upd, err := acp.ParseSessionUpdate(raw)
	if err != nil {
		t.Fatalf("ParseSessionUpdate failed on array content: %v", err)
	}
	if upd.Kind != acp.UpdateToolCall || upd.ToolCall == nil {
		t.Fatalf("unexpected update: %+v", upd)
	}
	if len(upd.ToolCall.Content) != 1 || upd.ToolCall.Content[0].Type != "diff" {
		t.Fatalf("expected diff ToolContent preserved, got %+v", upd.ToolCall.Content)
	}
}

func TestComputeDiffAndSnippetBaseLineRebasing(t *testing.T) {
	var src strings.Builder
	for i := 1; i <= 160; i++ {
		if i == 146 {
			src.WriteString("func targetHelper() string {\n")
			src.WriteString("\treturn \"new-value\"\n")
			src.WriteString("}\n")
			i += 2
			continue
		}
		fmt.Fprintf(&src, "// filler line %d\n", i)
	}
	fullDiskAfterEdit := src.String()
	oldSnippet := "func targetHelper() string {\n\treturn \"old-value\"\n}\n"
	newSnippet := "func targetHelper() string {\n\treturn \"new-value\"\n}\n"

	base := acp.ResolveSnippetBaseLine(fullDiskAfterEdit, oldSnippet, newSnippet, 145)
	if base != 146 {
		t.Fatalf("ResolveSnippetBaseLine = %d, want 146", base)
	}

	res := acp.ComputeDiff("/repo/helper.go", oldSnippet, newSnippet, base)
	if res.Added != 1 || res.Deleted != 1 {
		t.Fatalf("ComputeDiff counts = +%d -%d, want +1 -1", res.Added, res.Deleted)
	}
	if len(res.Hunks) != 1 {
		t.Fatalf("expected 1 hunk, got %d", len(res.Hunks))
	}
	if res.Hunks[0].OldStart != 146 || res.Hunks[0].NewStart != 146 {
		t.Fatalf("expected hunk rebased onto line 146, got old=%d new=%d", res.Hunks[0].OldStart, res.Hunks[0].NewStart)
	}
}

func buildFakeAgyBinary(t *testing.T) string {
	t.Helper()
	srcDir := t.TempDir()
	srcFile := filepath.Join(srcDir, "main.go")
	exeName := "fake-agy"
	if runtime.GOOS == "windows" {
		exeName += ".exe"
	}
	exePath := filepath.Join(srcDir, exeName)

	const prog = `package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"time"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "grandchild-sleep" {
		time.Sleep(15 * time.Second)
		return
	}
	modeFile := os.Getenv("FAKE_AGY_MODE_FILE")
	modeBytes, _ := os.ReadFile(modeFile)
	mode := string(modeBytes)

	switch mode {
	case "crash-stderr":
		fmt.Fprintln(os.Stderr, "fatal: expired oauth refresh token")
		os.Exit(2)

	case "grandchild-hold-pipes":
		exe, _ := os.Executable()
		grand := exec.Command(exe, "grandchild-sleep")
		grand.Stdout = os.Stdout
		grand.Stderr = os.Stderr
		if err := grand.Start(); err != nil {
			fmt.Fprintln(os.Stderr, "grandchild start failed:", err)
			os.Exit(1)
		}
		if pidPath := os.Getenv("FAKE_AGY_GRANDCHILD_PID"); pidPath != "" {
			_ = os.WriteFile(pidPath, []byte(strconv.Itoa(grand.Process.Pid)), 0o600)
		}
		sc := bufio.NewScanner(os.Stdin)
		if sc.Scan() {
			var req map[string]any
			if json.Unmarshal(sc.Bytes(), &req) == nil {
				resp, _ := json.Marshal(map[string]any{
					"jsonrpc": "2.0",
					"id":      req["id"],
					"result": map[string]any{
						"protocolVersion": 1,
						"agentInfo":       map[string]any{"name": "fake-agy", "version": "1.5.25"},
					},
				})
				_, _ = os.Stdout.Write(append(resp, '\n'))
			}
		}
		time.Sleep(15 * time.Second)
	}
}
`
	if err := os.WriteFile(srcFile, []byte(prog), 0o600); err != nil {
		t.Fatal(err)
	}
	buildCmd := exec.Command("go", "build", "-o", exePath, srcFile)
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build fake-agy failed: %v\n%s", err, string(out))
	}
	return exePath
}

func TestStartProcessCloseNeverDeadlocksOnGrandchildInheritedPipes(t *testing.T) {
	fakeExe := buildFakeAgyBinary(t)
	tmp := t.TempDir()
	modeFile := filepath.Join(tmp, "mode.txt")
	pidFile := filepath.Join(tmp, "grandchild.pid")
	if err := os.WriteFile(modeFile, []byte("grandchild-hold-pipes"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_AGY_MODE_FILE", modeFile)
	t.Setenv("FAKE_AGY_GRANDCHILD_PID", pidFile)

	t.Cleanup(func() {
		if raw, err := os.ReadFile(pidFile); err == nil {
			if pid, convErr := strconv.Atoi(strings.TrimSpace(string(raw))); convErr == nil && pid > 0 {
				if p, findErr := os.FindProcess(pid); findErr == nil {
					_ = p.Kill()
				}
			}
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	exitCh := make(chan error, 1)
	client, err := acp.StartProcess(ctx, acp.Config{
		Binary: fakeExe,
		Cwd:    tmp,
		Callbacks: acp.Callbacks{
			OnExit: func(err error) {
				exitCh <- err
			},
		},
	})
	if err != nil {
		t.Fatalf("StartProcess failed: %v", err)
	}

	initRes, err := client.Initialize(ctx)
	if err != nil {
		_ = client.Close()
		t.Fatalf("Initialize failed: %v", err)
	}
	if initRes.AgentInfo.Version != "1.5.25" {
		t.Fatalf("unexpected version: %s", initRes.AgentInfo.Version)
	}

	// Close() must complete promptly even though grandchild-sleep still holds stdout/stderr open for 15s.
	closeDone := make(chan error, 1)
	startClose := time.Now()
	go func() {
		closeDone <- client.Close()
	}()

	select {
	case closeErr := <-closeDone:
		if closeErr != nil {
			t.Fatalf("Close returned error: %v", closeErr)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("Client.Close() deadlocked after %v waiting on inherited grandchild stdio handles", time.Since(startClose))
	}

	select {
	case <-client.Done():
	case <-time.After(1 * time.Second):
		t.Fatal("client.Done() did not close after Client.Close()")
	}

	select {
	case exitErr := <-exitCh:
		if !errors.Is(exitErr, acp.ErrClosed) {
			t.Fatalf("expected clean ErrClosed on explicit Close(), got %v", exitErr)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("OnExit callback was not invoked")
	}
}

func TestStartProcessCrashSurfacesStderrWithoutEOFRace(t *testing.T) {
	fakeExe := buildFakeAgyBinary(t)
	tmp := t.TempDir()
	modeFile := filepath.Join(tmp, "mode.txt")
	if err := os.WriteFile(modeFile, []byte("crash-stderr"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_AGY_MODE_FILE", modeFile)

	for attempt := range 5 {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		client, err := acp.StartProcess(ctx, acp.Config{
			Binary: fakeExe,
			Cwd:    tmp,
		})
		if err != nil {
			cancel()
			t.Fatalf("attempt %d: StartProcess failed: %v", attempt, err)
		}
		_, initErr := client.Initialize(ctx)
		_ = client.Close()
		cancel()

		if initErr == nil {
			t.Fatalf("attempt %d: expected error from crashing subprocess, got nil", attempt)
		}
		if !strings.Contains(initErr.Error(), "expired oauth refresh token") {
			t.Fatalf("attempt %d: expected stderr diagnostic in error, got: %v", attempt, initErr)
		}
	}
}

func TestCausalNotificationFlushAndPayloadNormalization(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	clientInR, serverOutW := io.Pipe()
	serverInR, clientOutW := io.Pipe()

	const replayCount = 300 // intentionally > notifCh buffer size (256)
	var (
		mu       sync.Mutex
		received []string
		gotPerm  acp.PermissionRequest
		gotElic  acp.ElicitationRequest
	)

	elicCancelCtx, cancelElic := context.WithCancel(ctx)
	defer cancelElic()

	client := acp.NewClientOverIO(ctx, clientInR, clientOutW, acp.Config{
		Cwd: t.TempDir(),
		Callbacks: acp.Callbacks{
			OnUpdate: func(u acp.SessionUpdate) {
				if u.Kind == acp.UpdateAgentMessageChunk {
					mu.Lock()
					received = append(received, u.Text)
					mu.Unlock()
				}
			},
			OnPermission: func(_ context.Context, req acp.PermissionRequest) (acp.PermissionOutcome, error) {
				mu.Lock()
				gotPerm = req
				mu.Unlock()
				return acp.PermissionOutcome{
					Outcome:  "selected",
					OptionID: req.SelectOptionID(false, true),
				}, nil
			},
			OnElicitation: func(_ context.Context, req acp.ElicitationRequest) (acp.ElicitationResponse, error) {
				mu.Lock()
				gotElic = req
				mu.Unlock()
				return acp.ElicitationResponse{}, context.Canceled
			},
		},
	})
	defer client.Close()

	var elicWireReply map[string]any
	serverDone := make(chan error, 1)
	go func() {
		defer close(serverDone)
		defer serverOutW.Close()

		var wMu sync.Mutex
		send := func(v any) {
			wMu.Lock()
			defer wMu.Unlock()
			b, _ := json.Marshal(v)
			_, _ = serverOutW.Write(append(b, '\n'))
		}

		rd := bufio.NewReader(serverInR)
		replies := make(map[string]chan map[string]any)
		var repMu sync.Mutex

		for {
			line, err := rd.ReadBytes('\n')
			if err != nil {
				return
			}
			var msg map[string]any
			if err := json.Unmarshal(line, &msg); err != nil {
				serverDone <- err
				return
			}
			method, _ := msg["method"].(string)
			id := msg["id"]
			if method == "" && id != nil {
				repMu.Lock()
				ch := replies[fmt.Sprint(id)]
				repMu.Unlock()
				if ch != nil {
					ch <- msg
				}
				continue
			}

			switch method {
			case "session/load":
				go func(reqID any) {
					for i := range replayCount {
						send(map[string]any{
							"jsonrpc": "2.0",
							"method":  "session/update",
							"params": map[string]any{
								"sessionId": "sess-replay",
								"update": map[string]any{
									"sessionUpdate": "agent_message_chunk",
									// Exercise array content blocks on replay!
									"content": []map[string]any{
										{"type": "text", "text": fmt.Sprintf("chunk-%d", i)},
									},
								},
							},
						})
					}

					// Exercise reverse permission request with standard ACP `rawInput` + `_meta.toolName`
					permCh := make(chan map[string]any, 1)
					repMu.Lock()
					replies["p-raw"] = permCh
					repMu.Unlock()
					send(map[string]any{
						"jsonrpc": "2.0",
						"id":      "p-raw",
						"method":  "session/request_permission",
						"params": map[string]any{
							"sessionId": "sess-replay",
							"toolCall": map[string]any{
								"toolCallId": "tc-99",
								"title":      "Run deploy script",
								"kind":       "execute",
								"rawInput":   map[string]any{"CommandLine": "./deploy.sh"},
								"_meta":      map[string]any{"toolName": "run_command"},
								"content":    "preparing execution",
							},
							"options": []map[string]any{
								{"optionId": "allow_1", "name": "Allow", "kind": "allow_once"},
								{"optionId": "deny_once", "name": "Deny", "kind": "reject_once"},
								{"optionId": "deny_always", "name": "Always Deny", "kind": "reject_always"},
							},
						},
					})
					<-permCh

					// Exercise elicitation with `schema` alias + `_meta.toolCallId` + context.Canceled fallback
					elicCh := make(chan map[string]any, 1)
					repMu.Lock()
					replies["e-raw"] = elicCh
					repMu.Unlock()
					send(map[string]any{
						"jsonrpc": "2.0",
						"id":      "e-raw",
						"method":  "elicitation/create",
						"params": map[string]any{
							"sessionId": "sess-replay",
							"title":     "Interview",
							"schema":    map[string]any{"type": "object"},
							"_meta":     map[string]any{"toolCallId": "tc-ask-1"},
						},
					})
					elicReply := <-elicCh
					mu.Lock()
					elicWireReply = elicReply
					mu.Unlock()

					send(map[string]any{
						"jsonrpc": "2.0",
						"id":      reqID,
						"result":  map[string]any{"sessionId": "sess-replay"},
					})
				}(id)
			}
		}
	}()

	_ = elicCancelCtx
	st, err := client.LoadSession(ctx, "sess-replay", t.TempDir())
	if err != nil {
		t.Fatalf("LoadSession failed: %v", err)
	}
	if st.SessionID != "sess-replay" {
		t.Fatalf("unexpected sessionId: %s", st.SessionID)
	}

	// Crucial assertion: at the exact instant LoadSession returns (before Close()),
	// all 300 replayed notifications MUST already be delivered in strict order.
	mu.Lock()
	gotCount := len(received)
	firstAndLast := ""
	if gotCount > 0 {
		firstAndLast = received[0] + ".." + received[gotCount-1]
	}
	permSnap := gotPerm
	elicSnap := gotElic
	elicReplySnap := elicWireReply
	mu.Unlock()

	if gotCount != replayCount {
		t.Fatalf("LoadSession returned before draining notifications: got %d/%d", gotCount, replayCount)
	}
	if firstAndLast != "chunk-0..chunk-299" {
		t.Fatalf("unexpected notification ordering: %s", firstAndLast)
	}
	if permSnap.ToolCall.Name != "run_command" || permSnap.ToolCall.Args["CommandLine"] != "./deploy.sh" {
		t.Fatalf("expected rawInput & _meta.toolName normalized on PermissionRequest, got %+v", permSnap.ToolCall)
	}
	if permSnap.SelectOptionID(false, true) != "deny_always" {
		t.Fatalf("expected reject_always selected, got %q", permSnap.SelectOptionID(false, true))
	}
	if elicSnap.ToolCallID != "tc-ask-1" || len(elicSnap.RequestedSchema) == 0 {
		t.Fatalf("expected _meta.toolCallId and schema normalized on ElicitationRequest, got %+v", elicSnap)
	}
	elicRes, _ := elicReplySnap["result"].(map[string]any)
	if elicRes["action"] != "cancel" {
		t.Fatalf("expected graceful cancel action on context.Canceled elicitation, got %+v", elicReplySnap)
	}

	// Verify camelCase exitCode + stdout/stderr fallback on ToolCallPayload.
	upd, err := acp.ParseSessionUpdate(json.RawMessage(`{
		"sessionId": "sess-1",
		"update": {
			"sessionUpdate": "tool_call_update",
			"toolCallId": "tc-1",
			"status": "completed",
			"rawInput": {"Path": "README.md"},
			"_meta": {"antigravity": {"toolName": "read_file"}},
			"content": {"type": "text", "text": "inline block"},
			"rawOutput": {"exitCode": 7, "stdout": "out", "stderr": "err"}
		}
	}`))
	if err != nil {
		t.Fatalf("ParseSessionUpdate failed: %v", err)
	}
	if upd.ToolCall.Name != "read_file" || upd.ToolCall.Args["Path"] != "README.md" {
		t.Fatalf("expected tool_call_update normalization, got %+v", upd.ToolCall)
	}
	if code, ok := upd.ToolCall.ExtractExitCode(); !ok || code != 7 {
		t.Fatalf("ExtractExitCode = (%d, %v), want (7, true)", code, ok)
	}
	if txt := upd.ToolCall.ExtractOutputText(); txt != "inline block" {
		t.Fatalf("ExtractOutputText = %q, want inline block", txt)
	}
	upd.ToolCall.Content = nil
	if txt := upd.ToolCall.ExtractOutputText(); txt != "out\nerr" {
		t.Fatalf("ExtractOutputText stdout+stderr fallback = %q, want out\\nerr", txt)
	}
}

func TestLiveAgyACPNonBillingHandshake(t *testing.T) {
	if os.Getenv("TAGY_LIVE_ACP_PROBE") != "1" {
		t.Skip("set TAGY_LIVE_ACP_PROBE=1 to run non-billing live agy acp handshake")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var (
		mu      sync.Mutex
		updates []acp.SessionUpdate
	)
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}

	client, err := acp.StartProcess(ctx, acp.Config{
		Cwd: cwd,
		Callbacks: acp.Callbacks{
			OnUpdate: func(u acp.SessionUpdate) {
				mu.Lock()
				updates = append(updates, u)
				mu.Unlock()
			},
		},
	})
	if err != nil {
		t.Fatalf("StartProcess(live agy) failed: %v", err)
	}

	initRes, err := client.Initialize(ctx)
	if err != nil {
		_ = client.Close()
		t.Fatalf("Initialize(live agy) failed: %v", err)
	}
	if initRes.AgentInfo.Name == "" || initRes.AgentInfo.Version == "" {
		_ = client.Close()
		t.Fatalf("unexpected AgentInfo: %+v", initRes.AgentInfo)
	}

	st, err := client.NewSession(ctx, cwd)
	if err != nil {
		_ = client.Close()
		t.Fatalf("NewSession(live agy) failed: %v", err)
	}
	if st.SessionID == "" || len(st.Models.AvailableModels) == 0 || len(st.ConfigOptions) == 0 {
		_ = client.Close()
		t.Fatalf("incomplete SessionState from live agy: %+v", st)
	}

	if _, err := client.ListSessions(ctx, cwd); err != nil {
		_ = client.Close()
		t.Fatalf("ListSessions(live agy) failed: %v", err)
	}

	closeStart := time.Now()
	if err := client.Close(); err != nil {
		t.Fatalf("Close(live agy) failed: %v", err)
	}
	if elapsed := time.Since(closeStart); elapsed > 2*time.Second {
		t.Fatalf("Close(live agy) took too long: %v", elapsed)
	}

	if _, err := acp.LoadUserPreferences(""); err != nil {
		t.Fatalf("LoadUserPreferences(real home) failed: %v", err)
	}
	_ = updates
}

func TestClientFSBlocksSymlinkEscapeAndAllowsCanonicalAlias(t *testing.T) {
	base := t.TempDir()
	wsDir := filepath.Join(base, "workspace")
	outsideDir := filepath.Join(base, "outside")
	if err := os.MkdirAll(wsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outsideDir, 0o755); err != nil {
		t.Fatal(err)
	}
	secretFile := filepath.Join(outsideDir, "secret.txt")
	if err := os.WriteFile(secretFile, []byte("TOP-SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}
	insideFile := filepath.Join(wsDir, "ok.txt")
	if err := os.WriteFile(insideFile, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	escapeLink := filepath.Join(wsDir, "escape.txt")
	if err := os.Symlink(secretFile, escapeLink); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	aliasWs := filepath.Join(base, "ws-alias")
	if err := os.Symlink(wsDir, aliasWs); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	defer c2sR.Close()
	defer s2cW.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	client := acp.NewClientOverIO(ctx, s2cR, c2sW, acp.Config{Cwd: aliasWs})
	defer client.Close()

	// Drive reverse fs/read_text_file requests from the server side.
	enc := json.NewEncoder(s2cW)
	dec := json.NewDecoder(c2sR)

	callFS := func(id int, path string) map[string]any {
		if err := enc.Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      id,
			"method":  "fs/read_text_file",
			"params":  map[string]any{"path": path},
		}); err != nil {
			t.Fatal(err)
		}
		var resp map[string]any
		if err := dec.Decode(&resp); err != nil {
			t.Fatal(err)
		}
		return resp
	}

	// 1. Symlink escape outside workspace must be rejected with -32001.
	respEscape := callFS(1, escapeLink)
	errObj, ok := respEscape["error"].(map[string]any)
	if !ok || errObj["code"] != float64(-32001) {
		t.Fatalf("expected symlink escape to be rejected with -32001, got %+v", respEscape)
	}

	// 2. Canonical path matching a symlinked workspace root (like macOS /tmp -> /private/tmp) must succeed.
	respInside := callFS(2, insideFile)
	resObj, ok := respInside["result"].(map[string]any)
	if !ok || resObj["content"] != "hello" {
		t.Fatalf("expected canonical workspace path to succeed, got %+v", respInside)
	}
}

func TestClientFSReadTextFileRejectsOversizedAndNonRegular(t *testing.T) {
	wsDir := t.TempDir()
	subDir := filepath.Join(wsDir, "subdir")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	oversized := filepath.Join(wsDir, "huge.bin")
	f, err := os.Create(oversized)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(16*1024*1024 + 1); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	defer c2sR.Close()
	defer s2cW.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	client := acp.NewClientOverIO(ctx, s2cR, c2sW, acp.Config{Cwd: wsDir})
	defer client.Close()

	enc := json.NewEncoder(s2cW)
	dec := json.NewDecoder(c2sR)

	callFS := func(id int, path string) map[string]any {
		if err := enc.Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      id,
			"method":  "fs/read_text_file",
			"params":  map[string]any{"path": path},
		}); err != nil {
			t.Fatal(err)
		}
		var resp map[string]any
		if err := dec.Decode(&resp); err != nil {
			t.Fatal(err)
		}
		return resp
	}

	respBig := callFS(1, oversized)
	errBig, ok := respBig["error"].(map[string]any)
	if !ok || errBig["code"] != float64(-32000) || !strings.Contains(fmt.Sprint(errBig["message"]), "exceeds maximum read size") {
		t.Fatalf("expected oversized file rejection (-32000), got %+v", respBig)
	}

	respDir := callFS(2, subDir)
	errDir, ok := respDir["error"].(map[string]any)
	if !ok || errDir["code"] != float64(-32000) || !strings.Contains(fmt.Sprint(errDir["message"]), "non-regular file") {
		t.Fatalf("expected non-regular file rejection (-32000), got %+v", respDir)
	}
}

func TestBuildACPArgsSkipPermissionsAndExplicitAgent(t *testing.T) {
	args := acp.BuildACPArgs(acp.Config{
		AddDirs:         []string{"/extra"},
		Sandbox:         true,
		SkipPermissions: true,
		Agent:           "reviewer",
	})
	want := []string{"acp", "--agent", "reviewer", "--add-dir", "/extra", "--sandbox", "--dangerously-skip-permissions"}
	if !slices.Equal(args, want) {
		t.Fatalf("BuildACPArgs = %v, want %v", args, want)
	}

	// Whitespace-only Agent must never inject --agent.
	noAgent := acp.BuildACPArgs(acp.Config{
		Agent:           "   ",
		SkipPermissions: true,
	})
	wantNoAgent := []string{"acp", "--dangerously-skip-permissions"}
	if !slices.Equal(noAgent, wantNoAgent) {
		t.Fatalf("BuildACPArgs(blank agent) = %v, want %v", noAgent, wantNoAgent)
	}
}

func TestClientCapabilitiesCloseAddDirAuthAndLogout(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	wsDir := t.TempDir()
	extra1 := t.TempDir()
	extra2 := t.TempDir()

	clientInR, serverOutW := io.Pipe()
	serverInR, clientOutW := io.Pipe()

	type recordedCall struct {
		Method string
		Params map[string]any
	}
	var (
		mu    sync.Mutex
		calls []recordedCall
	)

	client := acp.NewClientOverIO(ctx, clientInR, clientOutW, acp.Config{
		Cwd:     wsDir,
		AddDirs: []string{extra1},
	})
	defer client.Close()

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
			mu.Lock()
			calls = append(calls, recordedCall{Method: method, Params: params})
			mu.Unlock()

			switch method {
			case "initialize":
				send(map[string]any{
					"jsonrpc": "2.0",
					"id":      id,
					"result": map[string]any{
						"protocolVersion": 1,
						"agentInfo":       map[string]any{"name": "Antigravity ACP Server", "version": "1.5.25"},
						"agentCapabilities": map[string]any{
							"loadSession": true,
							"promptCapabilities": map[string]any{
								"image":           true,
								"embeddedContext": true,
							},
							"sessionCapabilities": map[string]any{
								"resume":                map[string]any{},
								"close":                 map[string]any{},
								"load":                  map[string]any{},
								"list":                  map[string]any{},
								"additionalDirectories": map[string]any{},
								"fork":                  map[string]any{},
							},
							"auth": map[string]any{
								"logout": map[string]any{},
							},
						},
						"authMethods": []map[string]any{
							{"id": "oauth-personal", "name": "Log in with Google", "description": "Google account"},
						},
					},
				})
			case "session/new":
				send(map[string]any{
					"jsonrpc": "2.0",
					"id":      id,
					"result":  map[string]any{"sessionId": "sess-cap-1"},
				})
			case "session/resume":
				send(map[string]any{
					"jsonrpc": "2.0",
					"id":      id,
					"result":  map[string]any{"sessionId": params["sessionId"]},
				})
			case "session/close", "authenticate", "logout":
				send(map[string]any{
					"jsonrpc": "2.0",
					"id":      id,
					"result":  map[string]any{},
				})
			}
		}
	}()

	initRes, err := client.Initialize(ctx)
	if err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	caps := initRes.AgentCapabilities
	if !caps.SupportsClose() || !caps.SupportsResume() || !caps.SupportsAdditionalDirectories() || !caps.SupportsLogout() {
		t.Fatalf("expected all capabilities true, got %+v", caps)
	}
	if len(client.AuthMethods()) != 1 || client.AuthMethods()[0].ID != "oauth-personal" {
		t.Fatalf("unexpected authMethods: %+v", client.AuthMethods())
	}

	sess, err := client.NewSession(ctx, wsDir)
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	if sess.SessionID != "sess-cap-1" {
		t.Fatalf("unexpected sessionId: %q", sess.SessionID)
	}

	// Dynamic directory addition re-attaches via session/resume with both extra1 & extra2.
	if _, err := client.AddSessionDirectory(ctx, sess.SessionID, wsDir, extra2); err != nil {
		t.Fatalf("AddSessionDirectory: %v", err)
	}
	if err := client.CloseSession(ctx, sess.SessionID); err != nil {
		t.Fatalf("CloseSession: %v", err)
	}
	if err := client.Authenticate(ctx, "oauth-personal"); err != nil {
		t.Fatalf("Authenticate: %v", err)
	}
	if err := client.Logout(ctx); err != nil {
		t.Fatalf("Logout: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()

	var foundNewDirs, foundResumeDirs []string
	var sawClose, sawAuth, sawLogout bool
	for _, c := range calls {
		switch c.Method {
		case "session/new":
			if raw, ok := c.Params["additionalDirectories"].([]any); ok {
				for _, item := range raw {
					foundNewDirs = append(foundNewDirs, fmt.Sprint(item))
				}
			}
		case "session/resume":
			if raw, ok := c.Params["additionalDirectories"].([]any); ok {
				for _, item := range raw {
					foundResumeDirs = append(foundResumeDirs, fmt.Sprint(item))
				}
			}
		case "session/close":
			if c.Params["sessionId"] == "sess-cap-1" {
				sawClose = true
			}
		case "authenticate":
			if c.Params["methodId"] == "oauth-personal" {
				sawAuth = true
			}
		case "logout":
			sawLogout = true
		}
	}
	if len(foundNewDirs) != 1 || foundNewDirs[0] != extra1 {
		t.Fatalf("session/new additionalDirectories = %v, want [%s]", foundNewDirs, extra1)
	}
	if len(foundResumeDirs) != 2 || !slices.Contains(foundResumeDirs, extra1) || !slices.Contains(foundResumeDirs, extra2) {
		t.Fatalf("session/resume additionalDirectories = %v, want [%s %s]", foundResumeDirs, extra1, extra2)
	}
	if !sawClose || !sawAuth || !sawLogout {
		t.Fatalf("expected close=%v auth=%v logout=%v all true", sawClose, sawAuth, sawLogout)
	}
}

func TestIsAuthRequiredError(t *testing.T) {
	if !acp.IsAuthRequiredError(&acp.RPCError{Code: -32000, Message: "Authentication required"}) {
		t.Fatal("expected true for -32000 Authentication required")
	}
	if !acp.IsAuthRequiredError(fmt.Errorf("session/new: %w", &acp.RPCError{Code: -32000, Message: "Authentication required"})) {
		t.Fatal("expected true for wrapped RPCError")
	}
	if acp.IsAuthRequiredError(&acp.RPCError{Code: -32601, Message: "Method not found"}) {
		t.Fatal("expected false for -32601 Method not found")
	}
}

func TestParseMultiImageMessageChunkAndToolCallUpdate(t *testing.T) {
	chunkRaw := json.RawMessage(`{
		"sessionId": "sess-img",
		"update": {
			"sessionUpdate": "agent_message_chunk",
			"content": [
				{"type": "text", "text": "Here are two charts: "},
				{"type": "image", "data": "QUJD", "mimeType": "image/png"},
				{"type": "text", "text": "done."},
				{"type": "image", "data": "REVG", "mimeType": "image/jpeg"}
			]
		}
	}`)
	upd, err := acp.ParseSessionUpdate(chunkRaw)
	if err != nil {
		t.Fatalf("ParseSessionUpdate(multi-image chunk): %v", err)
	}
	if upd.Text != "Here are two charts: done." {
		t.Fatalf("Text = %q, want %q", upd.Text, "Here are two charts: done.")
	}
	if upd.ImageData != "QUJD" || upd.ImageMime != "image/png" {
		t.Fatalf("backward-compat ImageData/ImageMime = %q/%q, want QUJD/image/png", upd.ImageData, upd.ImageMime)
	}
	if len(upd.Images) != 2 || upd.Images[0].Data != "QUJD" || upd.Images[1].Data != "REVG" || upd.Images[1].MimeType != "image/jpeg" {
		t.Fatalf("unexpected Images slice: %+v", upd.Images)
	}

	toolRaw := json.RawMessage(`{
		"sessionId": "sess-img",
		"update": {
			"sessionUpdate": "tool_call_update",
			"toolCallId": "tc-img-1",
			"status": "completed",
			"content": [
				{"type": "content", "content": {"type": "text", "text": "rendered"}},
				{"type": "content", "content": {"type": "image", "data": "SU1HMQ==", "mimeType": "image/png"}},
				{"type": "image", "data": "SU1HMg==", "mimeType": "image/webp"}
			]
		}
	}`)
	toolUpd, err := acp.ParseSessionUpdate(toolRaw)
	if err != nil {
		t.Fatalf("ParseSessionUpdate(multi-image tool): %v", err)
	}
	if toolUpd.ToolCall == nil {
		t.Fatal("expected non-nil ToolCall")
	}
	imgs := toolUpd.ToolCall.ExtractImages()
	if len(imgs) != 2 || imgs[0].Data != "SU1HMQ==" || imgs[0].MimeType != "image/png" || imgs[1].Data != "SU1HMg==" || imgs[1].MimeType != "image/webp" {
		t.Fatalf("ExtractImages() = %+v, want 2 images", imgs)
	}
}

func TestRelativeAddDirsResolvedAgainstCwd(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	parent := t.TempDir()
	wsDir := filepath.Join(parent, "ws")
	sharedA := filepath.Join(parent, "shared-a")
	sharedB := filepath.Join(parent, "shared-b")
	for _, d := range []string{wsDir, sharedA, sharedB} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	noteFile := filepath.Join(sharedA, "readme.txt")
	if err := os.WriteFile(noteFile, []byte("from-shared-a"), 0o644); err != nil {
		t.Fatal(err)
	}

	clientInR, serverOutW := io.Pipe()
	serverInR, clientOutW := io.Pipe()

	var (
		mu          sync.Mutex
		newDirs     []string
		resumeDirs  []string
		fsReadReply string
	)

	client := acp.NewClientOverIO(ctx, clientInR, clientOutW, acp.Config{
		Cwd:     wsDir,
		AddDirs: []string{filepath.Join("..", "shared-a")},
	})
	defer client.Close()

	go func() {
		defer serverOutW.Close()
		rd := bufio.NewReader(serverInR)
		send := func(v any) {
			b, _ := json.Marshal(v)
			_, _ = serverOutW.Write(append(b, '\n'))
		}
		extractDirs := func(p map[string]any) []string {
			raw, _ := p["additionalDirectories"].([]any)
			out := make([]string, 0, len(raw))
			for _, item := range raw {
				out = append(out, fmt.Sprint(item))
			}
			return out
		}
		var replyCh sync.Map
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
				if v, ok := replyCh.Load(fmt.Sprint(id)); ok {
					v.(chan map[string]any) <- msg
				}
				continue
			}
			params, _ := msg["params"].(map[string]any)
			switch method {
			case "initialize":
				send(map[string]any{
					"jsonrpc": "2.0",
					"id":      id,
					"result": map[string]any{
						"protocolVersion": 1,
						"agentInfo":       map[string]any{"name": "Antigravity ACP Server", "version": "1.5.25"},
						"agentCapabilities": map[string]any{
							"sessionCapabilities": map[string]any{
								"resume":                map[string]any{},
								"additionalDirectories": map[string]any{},
							},
						},
					},
				})
			case "session/new":
				mu.Lock()
				newDirs = extractDirs(params)
				mu.Unlock()
				go func(reqID any) {
					ch := make(chan map[string]any, 1)
					replyCh.Store("fs-rel", ch)
					send(map[string]any{
						"jsonrpc": "2.0",
						"id":      "fs-rel",
						"method":  "fs/read_text_file",
						"params":  map[string]any{"path": noteFile},
					})
					rep := <-ch
					if res, ok := rep["result"].(map[string]any); ok {
						mu.Lock()
						fsReadReply, _ = res["content"].(string)
						mu.Unlock()
					}
					send(map[string]any{
						"jsonrpc": "2.0",
						"id":      reqID,
						"result":  map[string]any{"sessionId": "sess-rel"},
					})
				}(id)
			case "session/resume":
				mu.Lock()
				resumeDirs = extractDirs(params)
				mu.Unlock()
				send(map[string]any{
					"jsonrpc": "2.0",
					"id":      id,
					"result":  map[string]any{"sessionId": params["sessionId"]},
				})
			}
		}
	}()

	if _, err := client.Initialize(ctx); err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	if _, err := client.NewSession(ctx, wsDir); err != nil {
		t.Fatalf("NewSession: %v", err)
	}

	// AddDirectory and SetAdditionalDirectories also resolve relative paths against cfg.Cwd.
	client.AddDirectory(filepath.Join("..", "shared-b"))
	if _, err := client.ResumeSession(ctx, "sess-rel", wsDir); err != nil {
		t.Fatalf("ResumeSession: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(newDirs, []string{sharedA}) {
		t.Fatalf("session/new additionalDirectories = %v, want [%s]", newDirs, sharedA)
	}
	if fsReadReply != "from-shared-a" {
		t.Fatalf("fs/read_text_file inside relative --add-dir got %q, want from-shared-a", fsReadReply)
	}
	if len(resumeDirs) != 2 || !slices.Contains(resumeDirs, sharedA) || !slices.Contains(resumeDirs, sharedB) {
		t.Fatalf("session/resume additionalDirectories = %v, want [%s %s]", resumeDirs, sharedA, sharedB)
	}
}
