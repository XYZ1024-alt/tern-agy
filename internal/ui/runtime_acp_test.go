package ui_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/XYZ1024-alt/tern-agy/internal/acp"
	"github.com/XYZ1024-alt/tern-agy/internal/ui"
	"github.com/stencil-hq/tern-sdk/go/tern"
)

func TestBangShellProcessTreeCancelKillsRunningShellAndGrandchildren(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	app := ui.NewApp(ctx, ui.Options{
		Cwd:     t.TempDir(),
		HomeDir: t.TempDir(),
		StartBackend: func(context.Context, acp.Config) (*acp.Client, error) {
			t.Fatalf("unexpected backend start for local !cmd")
			return nil, nil
		},
	})

	cmd := `!printf 'READY_%s\n' 'MARKER'; sleep 20 & wait`
	if runtime.GOOS == "windows" {
		cmd = `!Write-Output ('READY_' + 'MARKER'); Start-Process -NoNewWindow cmd.exe -ArgumentList '/c ping -n 20 127.0.0.1 >nul'; Start-Sleep -Seconds 20`
	}

	app.SubmitPrompt(cmd)

	waitUntil(t, 6*time.Second, "bang shell printed READY_MARKER", func() bool {
		return strings.Contains(tern.Plain(app.SnapshotView(), 120), "READY_MARKER")
	})

	escAt := time.Now()
	if err := app.HandleKey(tern.Key{Name: "escape"}); err != nil {
		t.Fatal(err)
	}

	waitUntil(t, 3*time.Second, "bang shell marked Interrupted after Escape", func() bool {
		return strings.Contains(tern.Plain(app.SnapshotView(), 120), "Interrupted")
	})
	if elapsed := time.Since(escAt); elapsed > 2*time.Second {
		t.Fatalf("process-tree cancellation took too long: %v", elapsed)
	}
}

func TestSessionLifecycleCloseAdditionalDirsAndConfigForwarding(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	ws := t.TempDir()
	extra1 := t.TempDir()
	extra2 := t.TempDir()
	home := t.TempDir()

	var (
		mu             sync.Mutex
		capturedCfg    acp.Config
		closedSessions []string
		newDirs        [][]string
		resumeDirs     [][]string
		nextSessNum    int
	)

	app := ui.NewApp(ctx, ui.Options{
		Cwd:             ws,
		HomeDir:         home,
		AddDirs:         []string{extra1},
		Agent:           "code-reviewer",
		SkipPermissions: true,
		Version:         "1.2.3-test",
		StartBackend: func(bctx context.Context, cfg acp.Config) (*acp.Client, error) {
			mu.Lock()
			capturedCfg = cfg
			mu.Unlock()

			clientInR, serverOutW := io.Pipe()
			serverInR, clientOutW := io.Pipe()

			go func() {
				defer serverOutW.Close()
				rd := bufio.NewReader(serverInR)
				send := func(v any) {
					b, _ := json.Marshal(v)
					_, _ = serverOutW.Write(append(b, '\n'))
				}
				extractDirs := func(params map[string]any) []string {
					raw, _ := params["additionalDirectories"].([]any)
					out := make([]string, 0, len(raw))
					for _, item := range raw {
						out = append(out, fmt.Sprint(item))
					}
					return out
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
								"agentInfo":       map[string]any{"name": "Antigravity ACP Server", "version": "1.5.25"},
								"agentCapabilities": map[string]any{
									"loadSession": true,
									"sessionCapabilities": map[string]any{
										"resume":                map[string]any{},
										"close":                 map[string]any{},
										"load":                  map[string]any{},
										"list":                  map[string]any{},
										"additionalDirectories": map[string]any{},
										"fork":                  map[string]any{},
									},
									"auth": map[string]any{"logout": map[string]any{}},
								},
							},
						})
					case "session/new":
						mu.Lock()
						nextSessNum++
						sid := fmt.Sprintf("sess-%d", nextSessNum)
						newDirs = append(newDirs, extractDirs(params))
						mu.Unlock()
						send(map[string]any{
							"jsonrpc": "2.0",
							"id":      id,
							"result":  map[string]any{"sessionId": sid},
						})
					case "session/load":
						sid, _ := params["sessionId"].(string)
						send(map[string]any{
							"jsonrpc": "2.0",
							"id":      id,
							"result":  map[string]any{"sessionId": sid},
						})
					case "session/resume":
						sid, _ := params["sessionId"].(string)
						mu.Lock()
						resumeDirs = append(resumeDirs, extractDirs(params))
						mu.Unlock()
						send(map[string]any{
							"jsonrpc": "2.0",
							"id":      id,
							"result":  map[string]any{"sessionId": sid},
						})
					case "session/close":
						sid, _ := params["sessionId"].(string)
						mu.Lock()
						closedSessions = append(closedSessions, sid)
						mu.Unlock()
						send(map[string]any{
							"jsonrpc": "2.0",
							"id":      id,
							"result":  map[string]any{},
						})
					}
				}
			}()
			return acp.NewClientOverIO(bctx, clientInR, clientOutW, cfg), nil
		},
	})

	harness := newTSPHarness(t, ctx)
	runDone := make(chan error, 1)
	go func() {
		runDone <- app.RunTSP(harness.session, nil)
	}()

	waitUntil(t, 2*time.Second, "initial sess-1 ready", func() bool {
		return app.SessionID() == "sess-1"
	})

	mu.Lock()
	if capturedCfg.Agent != "code-reviewer" || !capturedCfg.SkipPermissions || capturedCfg.ClientVersion != "1.2.3-test" {
		mu.Unlock()
		t.Fatalf("unexpected acp.Config forwarded: %+v", capturedCfg)
	}
	if len(newDirs) != 1 || !slices.Equal(newDirs[0], []string{extra1}) {
		mu.Unlock()
		t.Fatalf("session/new additionalDirectories = %v, want [[%s]]", newDirs, extra1)
	}
	mu.Unlock()

	// Dynamically add a second directory -> triggers session/resume with both extra1 & extra2.
	if err := app.AddSessionDirectory(ctx, extra2); err != nil {
		t.Fatalf("AddSessionDirectory: %v", err)
	}
	mu.Lock()
	if len(resumeDirs) != 1 || !slices.Contains(resumeDirs[0], extra1) || !slices.Contains(resumeDirs[0], extra2) {
		mu.Unlock()
		t.Fatalf("session/resume additionalDirectories = %v, want [%s %s]", resumeDirs, extra1, extra2)
	}
	mu.Unlock()

	// Switching sessions via /resume closes sess-1 before loading sess-target.
	app.SubmitPrompt("/resume sess-target")
	waitUntil(t, 2*time.Second, "switched to sess-target", func() bool {
		return app.SessionID() == "sess-target"
	})
	waitUntil(t, 2*time.Second, "sess-1 closed on switch", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return slices.Contains(closedSessions, "sess-1")
	})

	// /new closes sess-target and opens sess-2.
	app.SubmitPrompt("/new")
	waitUntil(t, 2*time.Second, "sess-2 created after /new", func() bool {
		return app.SessionID() == "sess-2"
	})
	waitUntil(t, 2*time.Second, "sess-target closed on /new", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return slices.Contains(closedSessions, "sess-target")
	})

	// /exit triggers Shutdown, which closes sess-2 while preserving SessionID() for exit hint.
	app.SubmitPrompt("/exit")
	select {
	case err := <-runDone:
		if err != nil {
			t.Fatalf("RunTSP exited with error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for RunTSP exit")
	}

	if app.SessionID() != "sess-2" {
		t.Fatalf("expected SessionID() preserved for exit resume hint, got %q", app.SessionID())
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Contains(closedSessions, "sess-2") {
		t.Fatalf("expected sess-2 closed on Shutdown, closedSessions=%v", closedSessions)
	}
}

func TestDisconnectedSegClickReconnectsAndAuthRecoveryFlow(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	ws := t.TempDir()
	home := t.TempDir()

	var (
		authed        atomic.Bool
		authMethodHit atomic.Value
		logoutCount   atomic.Int32
		loginCLICalls atomic.Int32
	)

	app := ui.NewApp(ctx, ui.Options{
		Cwd:     ws,
		HomeDir: home,
		RunAgyCLI: func(_ context.Context, _ string, args ...string) ([]byte, error) {
			if slices.Equal(args, []string{"acp", "--login"}) {
				loginCLICalls.Add(1)
				authed.Store(true)
				return []byte("Signed in"), nil
			}
			return nil, fmt.Errorf("unexpected cli args: %v", args)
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
								"agentInfo":       map[string]any{"name": "Antigravity ACP Server", "version": "1.5.25"},
								"agentCapabilities": map[string]any{
									"loadSession": true,
									"sessionCapabilities": map[string]any{
										"close":  map[string]any{},
										"resume": map[string]any{},
									},
									"auth": map[string]any{"logout": map[string]any{}},
								},
								"authMethods": []map[string]any{
									{"id": "oauth-personal", "name": "Log in with Google", "description": "Google account"},
									{"id": "gemini-api-key", "name": "Gemini API key", "description": "API key"},
								},
							},
						})
					case "session/new", "session/resume":
						if !authed.Load() {
							send(map[string]any{
								"jsonrpc": "2.0",
								"id":      id,
								"error":   map[string]any{"code": -32000, "message": "Authentication required"},
							})
							continue
						}
						send(map[string]any{
							"jsonrpc": "2.0",
							"id":      id,
							"result":  map[string]any{"sessionId": "auth-sess-1"},
						})
					case "session/close":
						send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{}})
					case "authenticate":
						mid, _ := params["methodId"].(string)
						authMethodHit.Store(mid)
						authed.Store(true)
						send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{}})
					case "logout":
						logoutCount.Add(1)
						authed.Store(false)
						send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{}})
					}
				}
			}()
			return acp.NewClientOverIO(bctx, clientInR, clientOutW, cfg), nil
		},
	})

	harness := newTSPHarness(t, ctx)
	runDone := make(chan error, 1)
	go func() {
		runDone <- app.RunTSP(harness.session, nil)
	}()
	defer func() {
		app.SubmitPrompt("/exit")
		<-runDone
	}()

	// 1. Unauthenticated startup surfaces both the auth recovery card and clickable `disconnected` Seg.
	waitUntil(t, 2*time.Second, "auth recovery card and disconnected seg rendered", func() bool {
		wv := inspectView(t, app.SnapshotView())
		authCard := findWireNodeByID(wv.Dock, "dock.wrap.auth_recovery")
		stateSeg := findWireNodeByID(wv.Dock, "dock.wrap.composer.bar.extras.state")
		return authCard != nil && stateSeg != nil && stateSeg.P["text"] == "disconnected" &&
			harness.hasRenderedNode("dock.wrap.auth_recovery.actions.authenticate")
	})

	// 2. Clicking the Authenticate button in the auth recovery card invokes ACP `authenticate`
	// and opens the session cleanly.
	harness.sendEvent(map[string]any{
		"ev":  "action",
		"id":  "dock.wrap.auth_recovery.actions.authenticate",
		"act": "click",
	})
	waitUntil(t, 2*time.Second, "authenticated and auth recovery card dismissed", func() bool {
		wv := inspectView(t, app.SnapshotView())
		return app.SessionID() == "auth-sess-1" && findWireNodeByID(wv.Dock, "dock.wrap.auth_recovery") == nil
	})
	if got, _ := authMethodHit.Load().(string); got != "oauth-personal" {
		t.Fatalf("authenticate methodId = %q, want oauth-personal", got)
	}

	// 3. Logout transitions back to authRequired + disconnected state.
	if err := app.LogoutAccount(); err != nil {
		t.Fatalf("LogoutAccount: %v", err)
	}
	if logoutCount.Load() != 1 {
		t.Fatalf("expected 1 logout RPC call, got %d", logoutCount.Load())
	}
	waitUntil(t, 2*time.Second, "auth recovery restored after logout", func() bool {
		wv := inspectView(t, app.SnapshotView())
		return findWireNodeByID(wv.Dock, "dock.wrap.auth_recovery") != nil &&
			findWireNodeByID(wv.Dock, "dock.wrap.composer.bar.extras.state") != nil &&
			harness.hasRenderedNode("dock.wrap.auth_recovery.actions.login")
	})

	// 4. Clicking `agy acp --login` runs terminal login via RunAgyCLI and auto-reconnects.
	harness.sendEvent(map[string]any{
		"ev":  "action",
		"id":  "dock.wrap.auth_recovery.actions.login",
		"act": "click",
	})
	waitUntil(t, 2*time.Second, "terminal login reconnected session", func() bool {
		wv := inspectView(t, app.SnapshotView())
		return loginCLICalls.Load() == 1 && app.SessionID() == "auth-sess-1" && findWireNodeByID(wv.Dock, "dock.wrap.auth_recovery") == nil
	})

	// 5. Logout again, flip authed externally, and click the `disconnected` Seg directly to reconnect!
	if err := app.LogoutAccount(); err != nil {
		t.Fatalf("second LogoutAccount: %v", err)
	}
	waitUntil(t, 2*time.Second, "disconnected seg rendered again", func() bool {
		wv := inspectView(t, app.SnapshotView())
		return findWireNodeByID(wv.Dock, "dock.wrap.composer.bar.extras.state") != nil &&
			harness.hasRenderedNode("dock.wrap.composer.bar.extras.state")
	})
	authed.Store(true)
	harness.sendEvent(map[string]any{
		"ev":  "action",
		"id":  "dock.wrap.composer.bar.extras.state",
		"act": "click",
	})
	waitUntil(t, 2*time.Second, "clicking disconnected seg reconnected immediately", func() bool {
		wv := inspectView(t, app.SnapshotView())
		return app.SessionID() == "auth-sess-1" && findWireNodeByID(wv.Dock, "dock.wrap.composer.bar.extras.state") == nil
	})
}

func TestPersistedCustomTitlesPromptHistoryAndOpenResume(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	ws := t.TempDir()
	home := t.TempDir()
	stateDir := t.TempDir()

	// Seed persisted custom title and per-cwd prompt history before App starts.
	if err := acp.SaveSessionTitle(stateDir, "sess-saved-1", "My Custom Sprint Title"); err != nil {
		t.Fatalf("SaveSessionTitle: %v", err)
	}
	if err := acp.AppendPromptHistory(stateDir, ws, "earlier prompt one"); err != nil {
		t.Fatalf("AppendPromptHistory(1): %v", err)
	}
	if err := acp.AppendPromptHistory(stateDir, ws, "earlier prompt two"); err != nil {
		t.Fatalf("AppendPromptHistory(2): %v", err)
	}

	app := ui.NewApp(ctx, ui.Options{
		Cwd:        ws,
		HomeDir:    home,
		StateDir:   stateDir,
		OpenResume: true,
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
								"agentInfo":       map[string]any{"name": "Antigravity ACP Server", "version": "1.5.25"},
								"agentCapabilities": map[string]any{
									"loadSession": true,
								},
							},
						})
					case "session/list":
						send(map[string]any{
							"jsonrpc": "2.0",
							"id":      id,
							"result": map[string]any{
								"sessions": []map[string]any{
									{
										"sessionId": "sess-saved-1",
										"cwd":       ws,
										"title":     "Original Server Title",
										"updatedAt": "2026-12-08T00:00:00Z",
									},
								},
							},
						})
					case "session/load":
						send(map[string]any{
							"jsonrpc": "2.0",
							"id":      id,
							"result":  map[string]any{"sessionId": params["sessionId"]},
						})
					}
				}
			}()
			return acp.NewClientOverIO(bctx, clientInR, clientOutW, cfg), nil
		},
	})

	harness := newTSPHarness(t, ctx)
	runDone := make(chan error, 1)
	go func() {
		runDone <- app.RunTSP(harness.session, nil)
	}()
	defer func() {
		app.SubmitPrompt("/exit")
		<-runDone
	}()

	// 1. OpenResume automatically opens the /resume picker on startup, displaying the
	// persisted custom title instead of the raw server title.
	waitUntil(t, 2*time.Second, "resume picker opened automatically with custom title", func() bool {
		wv := inspectView(t, app.SnapshotView())
		picker := findWireNodeByID(wv.Layer, "layer.picker")
		if picker == nil {
			return false
		}
		raw, _ := json.Marshal(picker)
		return strings.Contains(string(raw), "My Custom Sprint Title")
	})

	// 2. Press Enter to pick sess-saved-1 and close the picker.
	if err := app.HandleKey(tern.Key{Name: "enter"}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 2*time.Second, "picked session loaded", func() bool {
		return app.SessionID() == "sess-saved-1"
	})

	// 3. Pressing Up in the empty composer recalls the persisted per-cwd prompt history.
	if err := app.HandleKey(tern.Key{Name: "up"}); err != nil {
		t.Fatal(err)
	}
	wv1 := inspectView(t, app.SnapshotView())
	ed1 := findWireNodeByID(wv1.Dock, "dock.wrap.composer.body.input")
	if ed1 == nil || ed1.P["text"] != "earlier prompt two" {
		t.Fatalf("expected Up to recall 'earlier prompt two', got %+v", ed1)
	}
	if err := app.HandleKey(tern.Key{Name: "up"}); err != nil {
		t.Fatal(err)
	}
	wv2 := inspectView(t, app.SnapshotView())
	ed2 := findWireNodeByID(wv2.Dock, "dock.wrap.composer.body.input")
	if ed2 == nil || ed2.P["text"] != "earlier prompt one" {
		t.Fatalf("expected second Up to recall 'earlier prompt one', got %+v", ed2)
	}

	// 4. Verify SaveSessionCustomTitle & PersistPromptHistory write back to stateDir.
	app.SaveSessionCustomTitle("sess-saved-1", "Updated Sprint Title")
	app.PersistPromptHistory("brand new prompt")

	titles, err := acp.LoadSessionTitles(stateDir)
	if err != nil || titles["sess-saved-1"] != "Updated Sprint Title" {
		t.Fatalf("LoadSessionTitles after SaveSessionCustomTitle = %v, %v", titles, err)
	}
	hist, err := acp.LoadPromptHistory(stateDir, ws)
	if err != nil || len(hist) != 3 || hist[2] != "brand new prompt" {
		t.Fatalf("LoadPromptHistory after PersistPromptHistory = %v, %v", hist, err)
	}
}

func TestLogoutConcurrencyGuardAndTerminalLoginHint(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	ws := t.TempDir()
	home := t.TempDir()

	logoutEntered := make(chan struct{}, 2)
	releaseLogout := make(chan struct{})
	var logoutCalls atomic.Int32

	loginEntered := make(chan struct{}, 2)
	releaseLogin := make(chan struct{})

	app := ui.NewApp(ctx, ui.Options{
		Cwd:     ws,
		HomeDir: home,
		RunAgyCLI: func(_ context.Context, _ string, args ...string) ([]byte, error) {
			if slices.Equal(args, []string{"acp", "--login"}) {
				loginEntered <- struct{}{}
				<-releaseLogin
				return []byte("Signed in"), nil
			}
			return nil, fmt.Errorf("unexpected cli args: %v", args)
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
					if json.Unmarshal(line, &msg) != nil {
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
								"agentInfo":       map[string]any{"name": "Antigravity ACP Server", "version": "1.5.25"},
								"agentCapabilities": map[string]any{
									"sessionCapabilities": map[string]any{"close": map[string]any{}},
									"auth":                map[string]any{"logout": map[string]any{}},
								},
							},
						})
					case "session/new":
						send(map[string]any{
							"jsonrpc": "2.0",
							"id":      id,
							"result":  map[string]any{"sessionId": "logout-guard-sess"},
						})
					case "session/close":
						send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{}})
					case "logout":
						logoutCalls.Add(1)
						go func(reqID any) {
							logoutEntered <- struct{}{}
							<-releaseLogout
							send(map[string]any{"jsonrpc": "2.0", "id": reqID, "result": map[string]any{}})
						}(id)
					}
				}
			}()
			return acp.NewClientOverIO(bctx, clientInR, clientOutW, cfg), nil
		},
	})

	harness := newTSPHarness(t, ctx)
	runDone := make(chan error, 1)
	go func() {
		runDone <- app.RunTSP(harness.session, nil)
	}()
	defer func() {
		app.SubmitPrompt("/exit")
		<-runDone
	}()

	waitUntil(t, 2*time.Second, "session ready", func() bool {
		return app.SessionID() == "logout-guard-sess"
	})

	// 1. Start first LogoutAccount; while it is in flight, a second concurrent LogoutAccount
	// must return immediately without issuing a duplicate RPC.
	firstDone := make(chan error, 1)
	go func() {
		firstDone <- app.LogoutAccount()
	}()
	select {
	case <-logoutEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for first LogoutAccount RPC")
	}

	if err := app.LogoutAccount(); err != nil {
		t.Fatalf("concurrent LogoutAccount returned error: %v", err)
	}
	if logoutCalls.Load() != 1 {
		t.Fatalf("expected concurrent LogoutAccount to be ignored while authInFlight, got %d RPC calls", logoutCalls.Load())
	}
	close(releaseLogout)
	if err := <-firstDone; err != nil {
		t.Fatalf("first LogoutAccount failed: %v", err)
	}

	// 2. LaunchTerminalLogin surfaces an immediate in-flight toast hint while agy acp --login runs.
	loginDone := make(chan error, 1)
	go func() {
		loginDone <- app.LaunchTerminalLogin()
	}()
	select {
	case <-loginEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for LaunchTerminalLogin CLI call")
	}
	waitUntil(t, 2*time.Second, "terminal login in-flight toast visible", func() bool {
		wv := inspectView(t, app.SnapshotView())
		raw, _ := json.Marshal(wv.Layer)
		return strings.Contains(string(raw), "agy acp --login")
	})
	close(releaseLogin)
	if err := <-loginDone; err != nil {
		t.Fatalf("LaunchTerminalLogin failed: %v", err)
	}
}
