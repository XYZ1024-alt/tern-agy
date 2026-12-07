package acp_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/XYZ1024-alt/tern-agy/internal/acp"
)

func TestResolveStateDirPriority(t *testing.T) {
	home := t.TempDir()
	dataDir := t.TempDir()
	explicit := filepath.Join(t.TempDir(), "custom-state")

	t.Setenv("TAGY_DATA_DIR", dataDir)

	// 1. Explicit override wins over TAGY_DATA_DIR and homeDir.
	got, err := acp.ResolveStateDir(explicit, home)
	if err != nil {
		t.Fatalf("ResolveStateDir(explicit): %v", err)
	}
	if got != filepath.Clean(explicit) {
		t.Fatalf("ResolveStateDir(explicit) = %q, want %q", got, filepath.Clean(explicit))
	}

	// 2. TAGY_DATA_DIR -> <TAGY_DATA_DIR>/state.
	got, err = acp.ResolveStateDir("", home)
	if err != nil {
		t.Fatalf("ResolveStateDir(TAGY_DATA_DIR): %v", err)
	}
	wantData := filepath.Join(dataDir, "state")
	if got != wantData {
		t.Fatalf("ResolveStateDir(TAGY_DATA_DIR) = %q, want %q", got, wantData)
	}

	// 3. Fallback -> <home>/.gemini/antigravity-cli/tagy.
	t.Setenv("TAGY_DATA_DIR", "")
	got, err = acp.ResolveStateDir("", home)
	if err != nil {
		t.Fatalf("ResolveStateDir(home fallback): %v", err)
	}
	wantHome := filepath.Join(home, ".gemini", "antigravity-cli", "tagy")
	if got != wantHome {
		t.Fatalf("ResolveStateDir(home fallback) = %q, want %q", got, wantHome)
	}
}

func TestSessionTitlesPersistence(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "state")

	// Missing file returns empty non-nil map.
	titles, err := acp.LoadSessionTitles(stateDir)
	if err != nil {
		t.Fatalf("LoadSessionTitles(missing): %v", err)
	}
	if titles == nil || len(titles) != 0 {
		t.Fatalf("expected empty non-nil map, got %#v", titles)
	}

	if err := acp.SaveSessionTitle(stateDir, "sess-1", "Refactor ACP Client"); err != nil {
		t.Fatalf("SaveSessionTitle(sess-1): %v", err)
	}
	if err := acp.SaveSessionTitle(stateDir, "sess-2", "Fix Windows Job Object"); err != nil {
		t.Fatalf("SaveSessionTitle(sess-2): %v", err)
	}
	// Update existing title and clear another.
	if err := acp.SaveSessionTitle(stateDir, "sess-1", "ACP Protocol Closure"); err != nil {
		t.Fatalf("SaveSessionTitle(update): %v", err)
	}
	if err := acp.SaveSessionTitle(stateDir, "sess-2", ""); err != nil {
		t.Fatalf("SaveSessionTitle(delete): %v", err)
	}

	loaded, err := acp.LoadSessionTitles(stateDir)
	if err != nil {
		t.Fatalf("LoadSessionTitles: %v", err)
	}
	if len(loaded) != 1 || loaded["sess-1"] != "ACP Protocol Closure" {
		t.Fatalf("unexpected loaded titles: %#v", loaded)
	}

	// Malformed JSON must return an error and never silently clobber.
	if err := os.WriteFile(filepath.Join(stateDir, "session-titles.json"), []byte("{not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := acp.LoadSessionTitles(stateDir); err == nil {
		t.Fatal("expected error for malformed session-titles.json")
	}
}

func TestPromptHistoryPersistenceAndCap(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "state")
	cwdA := filepath.Join(t.TempDir(), "proj-a")
	cwdB := filepath.Join(t.TempDir(), "proj-b")

	// Missing file returns nil, nil.
	hist, err := acp.LoadPromptHistory(stateDir, cwdA)
	if err != nil || len(hist) != 0 {
		t.Fatalf("LoadPromptHistory(missing) = %v, %v", hist, err)
	}

	// Consecutive duplicates are ignored; non-consecutive repeats are preserved.
	for _, p := range []string{"first", "first", "second", "first"} {
		if err := acp.AppendPromptHistory(stateDir, cwdA, p); err != nil {
			t.Fatalf("AppendPromptHistory(%q): %v", p, err)
		}
	}
	if err := acp.AppendPromptHistory(stateDir, cwdB, "other-workspace"); err != nil {
		t.Fatalf("AppendPromptHistory(cwdB): %v", err)
	}

	gotA, err := acp.LoadPromptHistory(stateDir, cwdA)
	if err != nil {
		t.Fatalf("LoadPromptHistory(cwdA): %v", err)
	}
	wantA := []string{"first", "second", "first"}
	if !slices.Equal(gotA, wantA) {
		t.Fatalf("cwdA history = %v, want %v", gotA, wantA)
	}

	gotB, err := acp.LoadPromptHistory(stateDir, cwdB)
	if err != nil {
		t.Fatalf("LoadPromptHistory(cwdB): %v", err)
	}
	if !slices.Equal(gotB, []string{"other-workspace"}) {
		t.Fatalf("cwdB history = %v, want [other-workspace]", gotB)
	}

	// Verify strict 100-entry cap per cwd.
	cwdCap := filepath.Join(t.TempDir(), "proj-cap")
	for i := 1; i <= 125; i++ {
		if err := acp.AppendPromptHistory(stateDir, cwdCap, fmt.Sprintf("prompt-%03d", i)); err != nil {
			t.Fatalf("AppendPromptHistory(%d): %v", i, err)
		}
	}
	capped, err := acp.LoadPromptHistory(stateDir, cwdCap)
	if err != nil {
		t.Fatalf("LoadPromptHistory(cwdCap): %v", err)
	}
	if len(capped) != acp.MaxPromptHistoryEntries {
		t.Fatalf("len(capped) = %d, want %d", len(capped), acp.MaxPromptHistoryEntries)
	}
	if capped[0] != "prompt-026" || capped[len(capped)-1] != "prompt-125" {
		t.Fatalf("unexpected capped bounds: first=%q last=%q", capped[0], capped[len(capped)-1])
	}
}
