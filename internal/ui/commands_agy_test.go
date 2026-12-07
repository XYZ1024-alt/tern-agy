package ui_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/XYZ1024-alt/tern-agy/internal/acp"
	"github.com/XYZ1024-alt/tern-agy/internal/pathutil"
	"github.com/XYZ1024-alt/tern-agy/internal/ui"
	"github.com/stencil-hq/tern-sdk/go/tern"
)

func initTempGitRepo(t *testing.T, ctx context.Context, dir string) func(args ...string) {
	t.Helper()
	runGit := func(args ...string) {
		t.Helper()
		gctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		full := append([]string{
			"--no-optional-locks",
			"-C", dir,
			"-c", "commit.gpgsign=false",
			"-c", "tag.gpgsign=false",
			"-c", "core.fsmonitor=false",
		}, args...)
		out, err := pathutil.RunHiddenCombinedOutput(gctx, "", "git", full...)
		if err != nil {
			t.Fatalf("git %s failed: %v\n%s", strings.Join(args, " "), err, string(out))
		}
	}
	runGit("init")
	runGit("config", "user.email", "test@example.com")
	runGit("config", "user.name", "Test User")
	return runGit
}

func findNoticeCardsByRole(view tern.View, role string) []tern.Node {
	var cards []tern.Node
	walkNodes(view.Main, func(n tern.Node) {
		if n.Kind == tern.KindCard && n.Props["role"] == role {
			cards = append(cards, n)
		}
	})
	return cards
}

func findNodeInMain(view tern.View, pred func(tern.Node) bool) *tern.Node {
	return findNode(view.Main, pred)
}

func TestDiffArgsParsingAndSafety(t *testing.T) {
	t.Run("default empty is all mode", func(t *testing.T) {
		spec, err := ui.ParseWorkspaceDiffArgs("")
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if spec.Mode != "all" || spec.Custom || !spec.ShowUntrack {
			t.Fatalf("unexpected spec: %+v", spec)
		}
	})

	t.Run("staged and cached normalize to staged mode", func(t *testing.T) {
		for _, raw := range []string{"--staged", "--cached", "  --staged  "} {
			spec, err := ui.ParseWorkspaceDiffArgs(raw)
			if err != nil {
				t.Fatalf("ParseWorkspaceDiffArgs(%q) err: %v", raw, err)
			}
			if spec.Mode != "staged" || spec.Custom || spec.ShowUntrack || !slices.Equal(spec.GitArgs, []string{"--cached"}) {
				t.Fatalf("ParseWorkspaceDiffArgs(%q) = %+v", raw, spec)
			}
		}
	})

	t.Run("unstaged mode", func(t *testing.T) {
		spec, err := ui.ParseWorkspaceDiffArgs("--unstaged")
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if spec.Mode != "unstaged" || spec.Custom || !spec.ShowUntrack || len(spec.GitArgs) != 0 {
			t.Fatalf("unexpected spec: %+v", spec)
		}
	})

	t.Run("custom refs, ranges, quoted paths, and Windows backslashes", func(t *testing.T) {
		spec, err := ui.ParseWorkspaceDiffArgs(`HEAD~1..HEAD -- "My Docs/file one.md" internal\ui\app.go`)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		want := []string{"HEAD~1..HEAD", "--", "My Docs/file one.md", `internal\ui\app.go`}
		if spec.Mode != "custom" || !spec.Custom || !slices.Equal(spec.GitArgs, want) {
			t.Fatalf("got spec %+v, want GitArgs %v", spec, want)
		}

		for _, valid := range []string{"main...feature/polish", "HEAD:internal/ui/app.go", ":(top)internal/ui/app.go"} {
			if _, err := ui.ParseWorkspaceDiffArgs(valid); err != nil {
				t.Fatalf("expected valid git diff arg %q to succeed, got %v", valid, err)
			}
		}
	})

	t.Run("rejects unsafe flags, external paths, traversal, and malformed quotes", func(t *testing.T) {
		blocked := []string{
			"--output=evil.txt",
			"--output evil.txt",
			"--ext-diff",
			"--textconv",
			"--no-index /etc/passwd a.txt",
			"-O/tmp/order",
			"--exec=calc.exe",
			"--staged --unstaged",
			`main "unclosed quote`,
			`C:\outside\a.txt C:\outside\b.txt`,
			`C:/outside/a.txt`,
			`C:relative-drive.txt`,
			`/etc/passwd /etc/hosts`,
			`\\server\share\secret.txt`,
			`..`,
			`../secret.txt`,
			`..\secret.txt`,
			`internal/../outside.txt`,
			`internal/..`,
			`-- ../secret.txt`,
			`HEAD:../secret.txt`,
			`HEAD:/etc/passwd`,
			`:(top)../secret.txt`,
		}
		for _, raw := range blocked {
			if spec, err := ui.ParseWorkspaceDiffArgs(raw); err == nil {
				t.Fatalf("expected ParseWorkspaceDiffArgs(%q) to fail, got %+v", raw, spec)
			}
		}
	})

	t.Run("shell metacharacters remain plain argv tokens", func(t *testing.T) {
		spec, err := ui.ParseWorkspaceDiffArgs("HEAD;echo_pwn")
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if !slices.Equal(spec.GitArgs, []string{"HEAD;echo_pwn"}) {
			t.Fatalf("expected single literal argv token, got %v", spec.GitArgs)
		}
	})
}

func TestDiffCardWithArgsAndModeSwitcherInPlace(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	ws := t.TempDir()
	home := t.TempDir()
	runGit := initTempGitRepo(t, ctx, ws)

	fileA := filepath.Join(ws, "alpha.txt")
	fileB := filepath.Join(ws, "beta.txt")
	if err := os.WriteFile(fileA, []byte("a-v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "alpha.txt")
	runGit("commit", "--no-gpg-sign", "-m", "initial")

	if err := os.WriteFile(fileA, []byte("a-v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fileB, []byte("b-v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "alpha.txt", "beta.txt")
	runGit("commit", "--no-gpg-sign", "-m", "second")

	// Staged edit on alpha.txt, unstaged edit on beta.txt, and one untracked file.
	if err := os.WriteFile(fileA, []byte("a-v3-staged\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "alpha.txt")
	if err := os.WriteFile(fileB, []byte("b-v2-unstaged\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "untracked.txt"), []byte("new\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	app := ui.NewApp(ctx, ui.Options{
		Cwd:     ws,
		HomeDir: home,
		StartBackend: func(context.Context, acp.Config) (*acp.Client, error) {
			return nil, context.Canceled
		},
	})
	t.Cleanup(app.Shutdown)

	// 1. Default ShowWorkspaceDiff renders All mode (staged + unstaged + untracked).
	app.ShowWorkspaceDiff()
	waitUntil(t, 4*time.Second, "all diff card rendered", func() bool {
		plain := tern.Plain(app.SnapshotView(), 140)
		return strings.Contains(plain, "Workspace Changes") &&
			strings.Contains(plain, "alpha.txt") &&
			strings.Contains(plain, "beta.txt") &&
			strings.Contains(plain, "untracked.txt")
	})

	cards := findNoticeCardsByRole(app.SnapshotView(), "tagy.notice.diff")
	if len(cards) != 1 {
		t.Fatalf("expected 1 diff card, got %d", len(cards))
	}
	cardKey := nodeKey(cards[0])

	// 2. Switch inline mode tab to `staged` -> updates the EXACT same card in place!
	modeTabs := findNodeInMain(app.SnapshotView(), func(n tern.Node) bool { return n.Kind == tern.KindTabs && nodeKey(n) == "diff_mode" })
	if modeTabs == nil || modeTabs.Handlers.OnSelect == nil {
		t.Fatal("expected inline diff_mode Tabs switcher inside diff card header")
	}
	if modeTabs.Props["active"] != "all" {
		t.Fatalf("expected active mode 'all', got %#v", modeTabs.Props["active"])
	}
	modeTabs.Handlers.OnSelect(&tern.Select{Item: "staged"})
	waitUntil(t, 4*time.Second, "staged mode updated in place", func() bool {
		v := app.SnapshotView()
		cs := findNoticeCardsByRole(v, "tagy.notice.diff")
		if len(cs) != 1 || nodeKey(cs[0]) != cardKey {
			return false
		}
		plain := tern.Plain(v, 140)
		return strings.Contains(plain, "Staged") &&
			strings.Contains(plain, "alpha.txt") &&
			!strings.Contains(plain, "beta.txt") &&
			!strings.Contains(plain, "untracked.txt")
	})

	// 3. Switch inline mode tab to `unstaged` -> updates the same card in place!
	modeTabs = findNodeInMain(app.SnapshotView(), func(n tern.Node) bool { return n.Kind == tern.KindTabs && nodeKey(n) == "diff_mode" })
	modeTabs.Handlers.OnSelect(&tern.Select{Item: "unstaged"})
	waitUntil(t, 4*time.Second, "unstaged mode updated in place", func() bool {
		v := app.SnapshotView()
		cs := findNoticeCardsByRole(v, "tagy.notice.diff")
		if len(cs) != 1 || nodeKey(cs[0]) != cardKey {
			return false
		}
		plain := tern.Plain(v, 140)
		return strings.Contains(plain, "Unstaged") &&
			strings.Contains(plain, "beta.txt") &&
			strings.Contains(plain, "untracked.txt") &&
			!strings.Contains(plain, "alpha.txt")
	})

	// 4. Refresh button picks up new unstaged file edit in place on the same card.
	if err := os.WriteFile(fileB, []byte("b-v3-refreshed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	refreshBtn := findNodeInMain(app.SnapshotView(), func(n tern.Node) bool { return n.Kind == tern.KindButton && nodeKey(n) == "refresh" })
	if refreshBtn == nil || refreshBtn.Handlers.OnClick == nil {
		t.Fatal("expected Refresh button on diff card")
	}
	refreshBtn.Handlers.OnClick(&tern.Action{Act: "click"})
	waitUntil(t, 4*time.Second, "refresh picks up updated unstaged content", func() bool {
		v := app.SnapshotView()
		cs := findNoticeCardsByRole(v, "tagy.notice.diff")
		return len(cs) == 1 && nodeKey(cs[0]) == cardKey && strings.Contains(tern.Plain(v, 140), "b-v3-refreshed")
	})

	// 5. ShowWorkspaceDiffWithArgs("HEAD~1") displays custom ref diff and allows resetting via mode switcher.
	app.ShowWorkspaceDiffWithArgs("HEAD~1")
	waitUntil(t, 4*time.Second, "custom ref HEAD~1 diff rendered", func() bool {
		v := app.SnapshotView()
		cs := findNoticeCardsByRole(v, "tagy.notice.diff")
		return len(cs) == 2 && strings.Contains(tern.Plain(v, 140), "HEAD~1") && strings.Contains(tern.Plain(v, 140), "a-v1")
	})
	customCard := findNoticeCardsByRole(app.SnapshotView(), "tagy.notice.diff")[1]
	customCardKey := nodeKey(customCard)
	customTabs := findNode(customCard, func(n tern.Node) bool { return n.Kind == tern.KindTabs && nodeKey(n) == "diff_mode" })
	if customTabs == nil || customTabs.Handlers.OnSelect == nil {
		t.Fatal("expected mode switcher on custom ref diff card")
	}
	if active, _ := customTabs.Props["active"].(string); active != "" {
		t.Fatalf("expected custom ref diff card to have empty active tab, got %q", active)
	}
	// Clicking Staged on custom card resets cleanly to Staged mode in place.
	customTabs.Handlers.OnSelect(&tern.Select{Item: "staged"})
	waitUntil(t, 4*time.Second, "custom ref card reset cleanly to staged mode", func() bool {
		cs := findNoticeCardsByRole(app.SnapshotView(), "tagy.notice.diff")
		if len(cs) != 2 || nodeKey(cs[1]) != customCardKey {
			return false
		}
		tabs := findNode(cs[1], func(n tern.Node) bool { return n.Kind == tern.KindTabs && nodeKey(n) == "diff_mode" })
		return tabs != nil && tabs.Props["active"] == "staged"
	})

	// 6. Invalid ref surfaces error notice rather than falsely reporting clean.
	app.ShowWorkspaceDiffWithArgs("nonexistent-branch-ref-404")
	waitUntil(t, 4*time.Second, "invalid ref shows error card", func() bool {
		cs := findNoticeCardsByRole(app.SnapshotView(), "tagy.notice.diff")
		if len(cs) != 3 {
			return false
		}
		return cs[2].Props["tone"] == "error"
	})

	// 7. External absolute paths are blocked so implicit `git diff --no-index` can never leak files.
	outsideDir := t.TempDir()
	extA := filepath.Join(outsideDir, "extA.txt")
	extB := filepath.Join(outsideDir, "extB.txt")
	if err := os.WriteFile(extA, []byte("SECRET_OUTSIDE_ALPHA\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(extB, []byte("SECRET_OUTSIDE_BETA\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	app.ShowWorkspaceDiffWithArgs(fmt.Sprintf("%q %q", extA, extB))
	waitUntil(t, 3*time.Second, "external paths rejected with error card", func() bool {
		cs := findNoticeCardsByRole(app.SnapshotView(), "tagy.notice.diff")
		return len(cs) == 4 && cs[3].Props["tone"] == "error"
	})
	plainAfterExt := tern.Plain(app.SnapshotView(), 140)
	if strings.Contains(plainAfterExt, "SECRET_OUTSIDE_ALPHA") || strings.Contains(plainAfterExt, "SECRET_OUTSIDE_BETA") {
		t.Fatalf("external file contents must never leak through /diff:\n%s", plainAfterExt)
	}
}

func TestDiffCardRejectsNonGitDirectory(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	nonGitDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(nonGitDir, "one.txt"), []byte("NON_GIT_SECRET_ONE\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nonGitDir, "two.txt"), []byte("NON_GIT_SECRET_TWO\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	app := ui.NewApp(ctx, ui.Options{
		Cwd:     nonGitDir,
		HomeDir: t.TempDir(),
		StartBackend: func(context.Context, acp.Config) (*acp.Client, error) {
			return nil, context.Canceled
		},
	})
	t.Cleanup(app.Shutdown)

	app.ShowWorkspaceDiffWithArgs("one.txt two.txt")
	waitUntil(t, 4*time.Second, "non-git directory shows clean error card", func() bool {
		cs := findNoticeCardsByRole(app.SnapshotView(), "tagy.notice.diff")
		return len(cs) == 1 && cs[0].Props["tone"] == "error" && strings.Contains(tern.Plain(app.SnapshotView(), 140), "Not a Git repository.")
	})
	plain := tern.Plain(app.SnapshotView(), 140)
	if strings.Contains(plain, "NON_GIT_SECRET_ONE") || strings.Contains(plain, "NON_GIT_SECRET_TWO") {
		t.Fatalf("non-git /diff must never invoke implicit --no-index and leak file contents:\n%s", plain)
	}
}

func TestPluginCardRefreshToggleAndSkillReload(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()

	ws := t.TempDir()
	home := t.TempDir()

	// Seed a real plugin directory with a skill so we can verify ReloadLocalSkills after toggle.
	alphaRoot := filepath.Join(home, ".gemini", "config", "plugins", "alpha")
	alphaSkillDir := filepath.Join(alphaRoot, "skills", "alpha-skill")
	if err := os.MkdirAll(alphaSkillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writePluginJSON := func(enabled bool) {
		t.Helper()
		b, _ := json.Marshal(map[string]any{"name": "alpha", "enabled": enabled})
		if err := os.WriteFile(filepath.Join(alphaRoot, "plugin.json"), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writePluginJSON(true)
	if err := os.WriteFile(filepath.Join(alphaSkillDir, "SKILL.md"), []byte("---\nname: alpha-skill\ndescription: Alpha plugin skill\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	type mockPlugin struct {
		Name    string   `json:"name"`
		Enabled bool     `json:"enabled"`
		Version string   `json:"version"`
		Source  string   `json:"source"`
		Path    string   `json:"path"`
		Skills  []string `json:"skills"`
	}

	var mu sync.Mutex
	plugins := []mockPlugin{
		{Name: "alpha", Enabled: true, Version: "1.0.0", Source: "official", Path: alphaRoot, Skills: []string{"alpha-skill"}},
		{Name: "beta", Enabled: false, Version: "0.2.0", Source: "partners"},
	}
	var calls []string

	app := ui.NewApp(ctx, ui.Options{
		Cwd:     ws,
		HomeDir: home,
		RunAgyCLI: func(_ context.Context, _ string, args ...string) ([]byte, error) {
			joined := strings.Join(args, " ")
			mu.Lock()
			defer mu.Unlock()
			calls = append(calls, joined)

			switch {
			case joined == "plugin list --json":
				return json.Marshal(plugins)
			case len(args) == 3 && args[0] == "plugin" && (args[1] == "enable" || args[1] == "disable"):
				enable := args[1] == "enable"
				for i := range plugins {
					if plugins[i].Name == args[2] {
						plugins[i].Enabled = enable
						if plugins[i].Name == "alpha" {
							writePluginJSON(enable)
						}
						return []byte("ok"), nil
					}
				}
				return []byte("not found"), errors.New("exit status 1")
			default:
				return []byte("ok"), nil
			}
		},
		StartBackend: func(context.Context, acp.Config) (*acp.Client, error) {
			return nil, context.Canceled
		},
	})
	t.Cleanup(app.Shutdown)

	// 1. ShowPluginCard renders interactive list with Refresh and per-plugin Enable/Disable toggles.
	app.ShowPluginCard("")
	waitUntil(t, 3*time.Second, "plugin list card rendered", func() bool {
		plain := tern.Plain(app.SnapshotView(), 140)
		return strings.Contains(plain, "Installed Plugins") &&
			strings.Contains(plain, "alpha") &&
			strings.Contains(plain, "beta")
	})

	cards := findNoticeCardsByRole(app.SnapshotView(), "tagy.notice.plugins")
	if len(cards) != 1 {
		t.Fatalf("expected 1 plugin card, got %d", len(cards))
	}
	cardKey := nodeKey(cards[0])

	findRowToggle := func(card tern.Node, rowPrefix string) *tern.Node {
		row := findNode(card, func(n tern.Node) bool { return strings.HasPrefix(nodeKey(n), rowPrefix) })
		if row == nil {
			return nil
		}
		return findNode(*row, func(n tern.Node) bool { return n.Kind == tern.KindButton && nodeKey(n) == "toggle" })
	}

	alphaBtn := findRowToggle(cards[0], "plugin_0_alpha")
	betaBtn := findRowToggle(cards[0], "plugin_1_beta")
	if alphaBtn == nil || alphaBtn.Props["text"] != "Disable" || alphaBtn.Handlers.OnClick == nil {
		t.Fatalf("expected Disable button for enabled plugin alpha, got %+v", alphaBtn)
	}
	if betaBtn == nil || betaBtn.Props["text"] != "Enable" || betaBtn.Handlers.OnClick == nil {
		t.Fatalf("expected Enable button for disabled plugin beta, got %+v", betaBtn)
	}

	// 2. Click Disable on `alpha`: runs `agy plugin disable alpha`, updates card in place, and reloads local skills!
	alphaBtn.Handlers.OnClick(&tern.Action{Act: "click"})
	waitUntil(t, 3*time.Second, "alpha disabled in place", func() bool {
		cs := findNoticeCardsByRole(app.SnapshotView(), "tagy.notice.plugins")
		if len(cs) != 1 || nodeKey(cs[0]) != cardKey {
			return false
		}
		btn := findRowToggle(cs[0], "plugin_0_alpha")
		return btn != nil && btn.Props["text"] == "Enable" && btn.Props["busy"] != true
	})

	// Verify local skills were reloaded so disabled plugin's skill is no longer listed in OpenSkillsPicker.
	app.OpenSkillsPicker()
	waitUntil(t, 2*time.Second, "skills picker opened without disabled alpha-skill", func() bool {
		v := app.SnapshotView()
		p := findNode(v.Layer, func(n tern.Node) bool { return n.Kind == tern.KindPicker })
		if p == nil {
			return false
		}
		return !strings.Contains(tern.Plain(v, 140), "/alpha-skill")
	})
	_ = app.HandleKey(tern.Key{Name: "escape"})

	// 3. Click Enable on `beta`: runs `agy plugin enable beta` and refreshes card in place.
	cards = findNoticeCardsByRole(app.SnapshotView(), "tagy.notice.plugins")
	betaBtn = findRowToggle(cards[0], "plugin_1_beta")
	betaBtn.Handlers.OnClick(&tern.Action{Act: "click"})
	waitUntil(t, 3*time.Second, "beta enabled in place", func() bool {
		cs := findNoticeCardsByRole(app.SnapshotView(), "tagy.notice.plugins")
		if len(cs) != 1 || nodeKey(cs[0]) != cardKey {
			return false
		}
		btn := findRowToggle(cs[0], "plugin_1_beta")
		return btn != nil && btn.Props["text"] == "Disable"
	})

	// 4. Add a third plugin externally and click Refresh: card updates in place with `gamma`.
	mu.Lock()
	plugins = append(plugins, mockPlugin{Name: "gamma", Enabled: true, Version: "2.1.0", Source: "local"})
	mu.Unlock()

	cards = findNoticeCardsByRole(app.SnapshotView(), "tagy.notice.plugins")
	refreshBtn := findNode(cards[0], func(n tern.Node) bool { return n.Kind == tern.KindButton && nodeKey(n) == "refresh" })
	if refreshBtn == nil || refreshBtn.Handlers.OnClick == nil {
		t.Fatal("expected Refresh button on plugin card")
	}
	refreshBtn.Handlers.OnClick(&tern.Action{Act: "click"})
	waitUntil(t, 3*time.Second, "plugin refresh adds gamma in place", func() bool {
		cs := findNoticeCardsByRole(app.SnapshotView(), "tagy.notice.plugins")
		return len(cs) == 1 && nodeKey(cs[0]) == cardKey && strings.Contains(tern.Plain(app.SnapshotView(), 140), "gamma")
	})

	mu.Lock()
	recorded := slices.Clone(calls)
	mu.Unlock()
	if !slices.Contains(recorded, "plugin disable alpha") || !slices.Contains(recorded, "plugin enable beta") {
		t.Fatalf("expected plugin toggle CLI calls, got %v", recorded)
	}
}

func TestMCPListParsingAndInteractiveCard(t *testing.T) {
	t.Run("parses real 4-column agy mcp list output", func(t *testing.T) {
		raw := "NAME              TYPE   STATUS    COMMAND/URL\n" +
			"my-long_server.1  stdio  enabled   docker run -i --rm ghcr.io/github/mcp-server\n" +
			"short_http        http   disabled  https://api.example.com/v1/mcp\n"

		entries, ok := ui.ParseMCPListOutput(raw)
		if !ok || len(entries) != 2 {
			t.Fatalf("ParseMCPListOutput = (%+v, %v), want 2 entries", entries, ok)
		}
		if entries[0].Name != "my-long_server.1" || entries[0].Type != "stdio" || entries[0].Status != "enabled" || !entries[0].Enabled || entries[0].Target != "docker run -i --rm ghcr.io/github/mcp-server" {
			t.Fatalf("unexpected entry[0]: %+v", entries[0])
		}
		if entries[1].Name != "short_http" || entries[1].Type != "http" || entries[1].Status != "disabled" || entries[1].Enabled || entries[1].Target != "https://api.example.com/v1/mcp" {
			t.Fatalf("unexpected entry[1]: %+v", entries[1])
		}
	})

	t.Run("parses 3-column fallback and empty/non-list outputs", func(t *testing.T) {
		entries, ok := ui.ParseMCPListOutput("NAME  STATUS  COMMAND\ncontext7  connected  npx -y @upstash/context7-mcp\n")
		if !ok || len(entries) != 1 || entries[0].Name != "context7" || !entries[0].Enabled || entries[0].Target != "npx -y @upstash/context7-mcp" {
			t.Fatalf("3-column parse failed: (%+v, %v)", entries, ok)
		}

		empty, ok := ui.ParseMCPListOutput("No MCP servers configured.\n")
		if !ok || len(empty) != 0 {
			t.Fatalf("empty mcp list parse failed: (%+v, %v)", empty, ok)
		}

		if _, ok := ui.ParseMCPListOutput(`Added MCP server "fs" (stdio)`); ok {
			t.Fatal("mutation confirmation message must not parse as MCP server list")
		}
	})

	t.Run("interactive MCP card toggles servers and refreshes in place", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()

		type mockSrv struct {
			name    string
			typ     string
			enabled bool
			target  string
		}

		var mu sync.Mutex
		servers := []mockSrv{
			{name: "fs", typ: "stdio", enabled: true, target: "npx -y @modelcontextprotocol/server-filesystem /work"},
			{name: "api", typ: "http", enabled: false, target: "https://example.com/mcp"},
		}
		var calls []string

		formatList := func() []byte {
			var sb strings.Builder
			sb.WriteString("NAME  TYPE   STATUS    COMMAND/URL\n")
			for _, s := range servers {
				st := "disabled"
				if s.enabled {
					st = "enabled"
				}
				fmt.Fprintf(&sb, "%-4s  %-5s  %-8s  %s\n", s.name, s.typ, st, s.target)
			}
			return []byte(sb.String())
		}

		app := ui.NewApp(ctx, ui.Options{
			Cwd:     t.TempDir(),
			HomeDir: t.TempDir(),
			RunAgyCLI: func(_ context.Context, _ string, args ...string) ([]byte, error) {
				joined := strings.Join(args, " ")
				mu.Lock()
				defer mu.Unlock()
				calls = append(calls, joined)

				switch {
				case joined == "mcp list":
					return formatList(), nil
				case len(args) == 3 && args[0] == "mcp" && (args[1] == "enable" || args[1] == "disable"):
					enable := args[1] == "enable"
					for i := range servers {
						if servers[i].name == args[2] {
							servers[i].enabled = enable
							return []byte("ok"), nil
						}
					}
					return []byte("unknown server"), errors.New("exit status 1")
				default:
					return []byte("ok"), nil
				}
			},
			StartBackend: func(context.Context, acp.Config) (*acp.Client, error) {
				return nil, context.Canceled
			},
		})
		t.Cleanup(app.Shutdown)

		app.ShowMCPCard("")
		waitUntil(t, 3*time.Second, "mcp list card rendered", func() bool {
			plain := tern.Plain(app.SnapshotView(), 140)
			return strings.Contains(plain, "MCP Servers") &&
				strings.Contains(plain, "fs") &&
				strings.Contains(plain, "api") &&
				strings.Contains(plain, "https://example.com/mcp")
		})

		cards := findNoticeCardsByRole(app.SnapshotView(), "tagy.notice.cli")
		if len(cards) != 1 {
			t.Fatalf("expected 1 MCP card, got %d", len(cards))
		}
		cardKey := nodeKey(cards[0])

		findRowToggle := func(card tern.Node, rowPrefix string) *tern.Node {
			row := findNode(card, func(n tern.Node) bool { return strings.HasPrefix(nodeKey(n), rowPrefix) })
			if row == nil {
				return nil
			}
			return findNode(*row, func(n tern.Node) bool { return n.Kind == tern.KindButton && nodeKey(n) == "toggle" })
		}

		// Enable `api` in place.
		apiBtn := findRowToggle(cards[0], "mcp_1_api")
		if apiBtn == nil || apiBtn.Props["text"] != "Enable" || apiBtn.Handlers.OnClick == nil {
			t.Fatalf("expected Enable button for disabled MCP server api, got %+v", apiBtn)
		}
		apiBtn.Handlers.OnClick(&tern.Action{Act: "click"})
		waitUntil(t, 3*time.Second, "api enabled in place", func() bool {
			cs := findNoticeCardsByRole(app.SnapshotView(), "tagy.notice.cli")
			if len(cs) != 1 || nodeKey(cs[0]) != cardKey {
				return false
			}
			btn := findRowToggle(cs[0], "mcp_1_api")
			return btn != nil && btn.Props["text"] == "Disable"
		})

		// Disable `fs` in place.
		cards = findNoticeCardsByRole(app.SnapshotView(), "tagy.notice.cli")
		fsBtn := findRowToggle(cards[0], "mcp_0_fs")
		if fsBtn == nil || fsBtn.Props["text"] != "Disable" {
			t.Fatalf("expected Disable button for enabled MCP server fs, got %+v", fsBtn)
		}
		fsBtn.Handlers.OnClick(&tern.Action{Act: "click"})
		waitUntil(t, 3*time.Second, "fs disabled in place", func() bool {
			cs := findNoticeCardsByRole(app.SnapshotView(), "tagy.notice.cli")
			if len(cs) != 1 || nodeKey(cs[0]) != cardKey {
				return false
			}
			btn := findRowToggle(cs[0], "mcp_0_fs")
			return btn != nil && btn.Props["text"] == "Enable"
		})

		// External addition + Refresh updates the exact same card in place.
		mu.Lock()
		servers = append(servers, mockSrv{name: "docs", typ: "http", enabled: true, target: "https://docs.example.com/mcp"})
		mu.Unlock()

		cards = findNoticeCardsByRole(app.SnapshotView(), "tagy.notice.cli")
		refreshBtn := findNode(cards[0], func(n tern.Node) bool { return n.Kind == tern.KindButton && nodeKey(n) == "refresh" })
		if refreshBtn == nil || refreshBtn.Handlers.OnClick == nil {
			t.Fatal("expected Refresh button on MCP card")
		}
		refreshBtn.Handlers.OnClick(&tern.Action{Act: "click"})
		waitUntil(t, 3*time.Second, "mcp refresh adds docs in place", func() bool {
			cs := findNoticeCardsByRole(app.SnapshotView(), "tagy.notice.cli")
			return len(cs) == 1 && nodeKey(cs[0]) == cardKey && strings.Contains(tern.Plain(app.SnapshotView(), 140), "docs")
		})

		mu.Lock()
		recorded := slices.Clone(calls)
		mu.Unlock()
		if !slices.Contains(recorded, "mcp enable api") || !slices.Contains(recorded, "mcp disable fs") {
			t.Fatalf("expected mcp toggle CLI calls, got %v", recorded)
		}

		// Non-list subcommand card also includes a Refresh button to reload the list view.
		app.ShowMCPCard("add custom https://custom.example.com/mcp")
		waitUntil(t, 3*time.Second, "non-list mcp card rendered with refresh", func() bool {
			cs := findNoticeCardsByRole(app.SnapshotView(), "tagy.notice.cli")
			if len(cs) != 2 {
				return false
			}
			rb := findNode(cs[1], func(n tern.Node) bool { return n.Kind == tern.KindButton && nodeKey(n) == "refresh" })
			return rb != nil && rb.Handlers.OnClick != nil
		})
	})
}
