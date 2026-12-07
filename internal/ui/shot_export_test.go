package ui

import (
	"context"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/XYZ1024-alt/tern-agy/internal/acp"
	"github.com/stencil-hq/tern-sdk/go/tern"
	"github.com/stencil-hq/tern-sdk/go/tern/ui"
)

func seedRealisticChatTurns(app *App) {
	app.mu.Lock()
	defer app.mu.Unlock()

	now := time.Now()
	app.sessionID = "demo-ui-audit"
	app.usedTokens = 148_620
	app.contextWindow = 1_048_576
	app.gitBranch = "main"
	app.gitBranchChecked = now

	t1 := &ConversationTurn{
		ID: "turn1",
		User: &TurnItem{
			ID:    "u1",
			Kind:  ItemUser,
			Text:  "Polish the quota, model selector, settings, and inline prompt UX in tern-agy.",
			Files: []string{"internal/ui/view.go", "internal/ui/picker.go"},
		},
		Items: []*TurnItem{
			{
				ID:        "th1",
				Kind:      ItemThought,
				Text:      "Inspecting Tern's native design tokens, card rules, and composer-anchored picker layout.",
				StartedAt: now.Add(-6 * time.Second),
				EndedAt:   now.Add(-4 * time.Second),
			},
			{
				ID:        "tl1",
				Kind:      ItemTool,
				StartedAt: now.Add(-4 * time.Second),
				EndedAt:   now.Add(-3 * time.Second),
				Tool: &ToolEntry{
					ID:     "tc1",
					Name:   "read_file",
					Kind:   "read",
					Title:  "Read internal/ui/view.go",
					Target: "internal/ui/view.go",
					Status: "completed",
				},
			},
			{
				ID:   "msg1",
				Kind: ItemMessage,
				Text: "I audited the layout against Tern's `guides/design` rules:\n\n- **Zero nested `Inset` cards**: quota meters and stats sit cleanly inside a single calm surface.\n- **Composer-anchored sheets**: `/model`, `/skills`, and `/` completions rise directly above the composer with generous two-line spacing.",
			},
		},
		Footer: &TurnFooter{
			Duration: 3400 * time.Millisecond,
			Usage: acp.TurnUsage{
				InputTokens:      42_100,
				CachedReadTokens: 98_400,
				ThoughtTokens:    3_820,
				OutputTokens:     4_300,
				TotalTokens:      148_620,
			},
		},
	}
	app.turns = []*ConversationTurn{t1}
}

func applyGalleryScene(app *App, scene string) {
	app.mu.Lock()
	app.closeTransientPanelsLocked()
	app.permQueue = nil
	app.elicQueue = nil
	app.composer.Reset()
	app.completion.Close()
	app.mu.Unlock()

	switch scene {
	case "usage":
		app.mu.Lock()
		app.usageModal.Open = true
		app.usageModal.FetchedAt = time.Now()
		app.usageModal.Groups = []usageGroupView{
			{
				Name:        "Antigravity Pro Quota",
				Description: "Rolling model capacity across Gemini 4 and Claude 5.5 tiers",
				Buckets: []usageBucketView{
					{Name: "Gemini 4 Carbon & Neon", Detail: "reset in 3h 42m", RemainingFraction: 0.82},
					{Name: "Claude Sonnet 5.5 & Opus 5.5", Detail: "reset in 1h 15m", RemainingFraction: 0.28},
					{Name: "Gemini 4 Hydrogen (Fast)", Detail: "reset in 4h 58m", RemainingFraction: 0.96},
				},
			},
		}
		app.mu.Unlock()
		app.requestRedraw()

	case "context":
		app.OpenContextModal()

	case "help":
		app.mu.Lock()
		app.showShortcuts = true
		app.mu.Unlock()
		app.requestRedraw()

	case "model":
		app.OpenConfigPicker("model", "Select Model", "model", "Search models…")

	case "skills":
		app.mu.Lock()
		app.picker = &PickerMenu{
			Title:       "Agent Skills",
			Subtitle:    "3 loaded · Enter to insert into prompt",
			Icon:        ui.IconSparkle,
			Size:        ui.SizeLG,
			Layout:      ui.LayoutCards,
			Placeholder: "Search skills…",
			Noun:        "skills",
			Items: []PickerChoice{
				{
					ID:      "grill-me",
					Label:   "/grill-me",
					Detail:  "Align on a plan through a structured interactive design interview",
					Badges:  []string{"builtin"},
					Preview: "### `/grill-me`\n\n- **Source**: `builtin`\n\nConducts an interactive interview to resolve architectural trade-offs and UX decisions before implementation.",
				},
				{
					ID:      "boost",
					Label:   "/boost",
					Detail:  "Deep strategic planning, multi-angle analysis, and rigorous verification",
					Badges:  []string{"builtin"},
					Preview: "### `/boost`\n\n- **Source**: `builtin`\n\nActivates multi-perspective synthesis and exhaustive verification.",
				},
				{
					ID:      "modern-web-guidance",
					Label:   "/modern-web-guidance",
					Detail:  "208 guides on modern HTML, CSS layout, dialogs, popovers, and accessibility",
					Badges:  []string{"global"},
					Preview: "### `/modern-web-guidance`\n\n- **Source**: `~/.agents/skills`\n\nOffline Chrome guidance for modern CSS and web UI.",
				},
			},
		}
		app.mu.Unlock()
		app.requestRedraw()

	case "resume":
		app.mu.Lock()
		app.picker = sampleResumePickerMenu(false)
		app.mu.Unlock()
		app.requestRedraw()

	case "config":
		app.OpenSettingsMenu()

	case "completion":
		_ = app.HandleKey(tern.Key{Name: "/", Text: "/"})
		app.requestRedraw()

	case "questions":
		rawSchema, _ := json.Marshal(map[string]any{
			"type":     "object",
			"required": []string{"q0"},
			"properties": map[string]any{
				"q0": map[string]any{
					"title":       "How should transient command panels (/usage, /context, /config) be presented?",
					"description": "Select the layout style that keeps conversation flow natural without blocking the screen.",
					"anyOf": []map[string]any{
						{"const": "dock", "title": "(Recommended) Docked inline in the composer slot with generous spacing"},
						{"const": "sheet", "title": "Anchored drop-up sheet rising 8px above the composer"},
						{"const": "aside", "title": "Right-hand docked settings sheet alongside the transcript"},
						{"type": "string"},
					},
				},
				"q1": map[string]any{
					"title": "Which visual checks should gate every UI commit?",
					"type":  "array",
					"items": map[string]any{
						"enum": []string{"tern shot", "tern audit", "go test"},
					},
				},
			},
		})
		es := newElicitationSession(acp.ElicitationRequest{
			Title:           "UI/UX Architecture Alignment",
			Message:         "Resolving layout & focus behavior before refactoring views.",
			RequestedSchema: rawSchema,
		})
		app.mu.Lock()
		app.elicQueue = []*elicitationSession{es}
		app.mu.Unlock()
		app.requestRedraw()

	case "permission":
		app.mu.Lock()
		tc := acp.ToolCallPayload{
			ToolCallID: "perm-demo-1",
			Name:       "run_command",
			Kind:       "execute",
			Title:      "Install dependencies with pnpm",
			Status:     "ask",
			Args:       map[string]any{"CommandLine": "pnpm install --frozen-lockfile"},
		}
		app.upsertToolCallLocked(tc, time.Now())
		app.permQueue = []*pendingPermission{{
			Req: acp.PermissionRequest{
				ToolCall: tc,
				Options: []acp.PermissionOption{
					{OptionID: "allow_once", Name: "Allow", Kind: "allow_once"},
					{OptionID: "allow_always", Name: "Always", Kind: "allow_always"},
					{OptionID: "reject_once", Name: "Deny", Kind: "reject_once"},
				},
			},
			ReplyCh: make(chan acp.PermissionOutcome, 1),
		}}
		app.bumpViewCacheLocked()
		app.mu.Unlock()
		app.requestRedraw()
	}
}

func runShotScene(t *testing.T, scene string) {
	runFilter := ""
	if f := flag.Lookup("test.run"); f != nil {
		runFilter = f.Value.String()
	}
	if !strings.Contains(runFilter, "TestShotScene_") {
		t.Skip("run with -test.run=TestShotScene_<name> to render in tern shot")
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	tty := NewTTYWriter(os.Stdout)
	sess, err := tern.Connect(ctx, tern.Options{
		App:      "agy",
		Version:  "0.1.0",
		Features: []string{tern.FeatureEdit, tern.FeatureUndo, tern.FeatureSend},
		Out:      tty,
		MakeRaw:  MakeRawTerminal,
	})
	if err != nil {
		t.Fatalf("tern.Connect: %v", err)
	}
	defer sess.Close()

	fakeHome := t.TempDir()
	cfgDir := filepath.Join(fakeHome, ".gemini", "antigravity-cli")
	_ = os.MkdirAll(cfgDir, 0o755)
	_ = os.WriteFile(filepath.Join(cfgDir, "settings.json"), []byte(`{"model":"Gemini 4 Carbon (High)","agentMode":"auto"}`), 0o644)

	app := NewApp(ctx, Options{
		Cwd:           "D:/projects/tern-agy",
		HomeDir:       fakeHome,
		InitialModel:  "gemini-4-carbon",
		InitialEffort: "high",
		InitialMode:   "auto",
		StartBackend: func(bctx context.Context, cfg acp.Config) (*acp.Client, error) {
			return nil, os.ErrInvalid
		},
	})
	defer app.Shutdown()
	seedRealisticChatTurns(app)

	sf, err := sess.Open(tern.SurfaceOptions{
		Mode:  tern.Inline,
		Title: "Antigravity",
		Role:  "tagy.chat",
		Chat:  true,
		Font:  tern.FontSans,
	})
	if err != nil {
		t.Fatalf("sess.Open: %v", err)
	}
	app.surface = sf
	_ = sf.Stylesheet("tagy", surfaceStylesheet)
	go app.renderLoop()

	applyGalleryScene(app, scene)

	_ = sess.Run(ctx, func(in tern.Input) error {
		if k, ok := in.(tern.Key); ok {
			if k.Is("f10") {
				return tern.ErrStop
			}
			return app.HandleKey(k)
		}
		app.requestRedraw()
		return nil
	})
}

func TestShotScene_usage(t *testing.T)      { runShotScene(t, "usage") }
func TestShotScene_context(t *testing.T)    { runShotScene(t, "context") }
func TestShotScene_help(t *testing.T)       { runShotScene(t, "help") }
func TestShotScene_model(t *testing.T)      { runShotScene(t, "model") }
func TestShotScene_skills(t *testing.T)     { runShotScene(t, "skills") }
func TestShotScene_config(t *testing.T)     { runShotScene(t, "config") }
func TestShotScene_completion(t *testing.T) { runShotScene(t, "completion") }
func TestShotScene_questions(t *testing.T)  { runShotScene(t, "questions") }
func TestShotScene_permission(t *testing.T) { runShotScene(t, "permission") }

func sampleResumePickerMenu(loading bool) *PickerMenu {
	if loading {
		return &PickerMenu{
			Title:       "Resume Conversation",
			Subtitle:    "D:/projects/tern-agy",
			Icon:        ui.IconHistory,
			Size:        ui.SizeLG,
			Layout:      ui.LayoutCards,
			Placeholder: "Search saved conversations…",
			Noun:        "conversations",
			Loading:     true,
		}
	}
	return &PickerMenu{
		Title:       "Resume Conversation",
		Subtitle:    "D:/projects/tern-agy",
		Icon:        ui.IconHistory,
		Size:        ui.SizeLG,
		Layout:      ui.LayoutCards,
		Placeholder: "Search saved conversations…",
		Noun:        "conversations",
		Items: []PickerChoice{
			{
				ID:      "c171cb25-2909-47b7-9d1a-70eb2e07858d",
				Label:   "Fix UI/UX modals and Windows console flash",
				Detail:  "D:/projects/tern-agy · 2026-12-07 14:42",
				Badges:  []string{"this folder"},
				Current: true,
				Preview: "### Fix UI/UX modals and Windows console flash\n\n- **Session ID**: `c171cb25-2909-47b7-9d1a-70eb2e07858d`\n- **Directory**: `D:/projects/tern-agy`\n- **Updated**: `2026-12-07 14:42`",
			},
			{
				ID:      "a94f10e2-71c4-41d0-82ab-19c4b0e31f10",
				Label:   "Implement native Swarm Board and live elapsed timers",
				Detail:  "D:/projects/tern-agy · 2026-12-06 21:18",
				Badges:  []string{"this folder"},
				Preview: "### Implement native Swarm Board and live elapsed timers\n\n- **Session ID**: `a94f10e2-71c4-41d0-82ab-19c4b0e31f10`\n- **Directory**: `D:/projects/tern-agy`\n- **Updated**: `2026-12-06 21:18`",
			},
			{
				ID:      "f3021bc8-09aa-4e92-9910-55d81e0a4c77",
				Label:   "Audit Go ACP client notification flushing",
				Detail:  "D:/projects/other-repo · 2026-12-05 16:05",
				Preview: "### Audit Go ACP client notification flushing\n\n- **Session ID**: `f3021bc8-09aa-4e92-9910-55d81e0a4c77`\n- **Directory**: `D:/projects/other-repo`\n- **Updated**: `2026-12-05 16:05`",
			},
		},
	}
}

func runWelcomeShotScene(t *testing.T, testName string, loading bool) {
	runFilter := ""
	if f := flag.Lookup("test.run"); f != nil {
		runFilter = f.Value.String()
	}
	if !strings.Contains(runFilter, testName) {
		t.Skip("run with -test.run=" + testName)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tty := NewTTYWriter(os.Stdout)
	sess, err := tern.Connect(ctx, tern.Options{
		App:      "agy",
		Version:  "0.1.0",
		Features: []string{tern.FeatureEdit, tern.FeatureUndo, tern.FeatureSend},
		Out:      tty,
		MakeRaw:  MakeRawTerminal,
	})
	if err != nil {
		t.Fatalf("tern.Connect: %v", err)
	}
	defer sess.Close()

	app := NewApp(ctx, Options{
		Cwd:           "D:/projects/tern-agy",
		InitialModel:  "gemini-4-carbon",
		InitialEffort: "high",
		InitialMode:   "auto",
		StartBackend: func(bctx context.Context, cfg acp.Config) (*acp.Client, error) {
			return nil, os.ErrInvalid
		},
	})
	defer app.Shutdown()

	sf, err := sess.Open(tern.SurfaceOptions{
		Mode:  tern.Inline,
		Title: "Antigravity",
		Role:  "tagy.chat",
		Chat:  true,
		Font:  tern.FontSans,
	})
	if err != nil {
		t.Fatalf("sess.Open: %v", err)
	}
	app.surface = sf
	_ = sf.Stylesheet("tagy", surfaceStylesheet)
	go app.renderLoop()

	app.mu.Lock()
	app.closeTransientPanelsLocked()
	app.picker = sampleResumePickerMenu(loading)
	app.mu.Unlock()
	app.requestRedraw()

	_ = sess.Run(ctx, func(in tern.Input) error {
		if k, ok := in.(tern.Key); ok {
			if k.Is("f10") {
				return tern.ErrStop
			}
			return app.HandleKey(k)
		}
		app.requestRedraw()
		return nil
	})
}

func TestShotScene_resume(t *testing.T) { runShotScene(t, "resume") }
func TestShotScene_welcome_resume(t *testing.T) {
	runWelcomeShotScene(t, "TestShotScene_welcome_resume", false)
}
func TestShotScene_welcome_resume_loading(t *testing.T) {
	runWelcomeShotScene(t, "TestShotScene_welcome_resume_loading", true)
}
