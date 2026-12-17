package acp_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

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

	// Missing file returns nil, nil.
	hist, err := acp.LoadPromptHistory(stateDir)
	if err != nil || len(hist) != 0 {
		t.Fatalf("LoadPromptHistory(missing) = %v, %v", hist, err)
	}

	// Consecutive duplicates are ignored; non-consecutive repeats are preserved.
	for _, p := range []string{"first", "first", "second", "first"} {
		if err := acp.AppendPromptHistory(stateDir, p); err != nil {
			t.Fatalf("AppendPromptHistory(%q): %v", p, err)
		}
	}

	got, err := acp.LoadPromptHistory(stateDir)
	if err != nil {
		t.Fatalf("LoadPromptHistory(): %v", err)
	}
	want := []string{"first", "second", "first"}
	if !slices.Equal(got, want) {
		t.Fatalf("global history = %v, want %v", got, want)
	}

	// Verify strict 100-entry cap.
	for i := 1; i <= 125; i++ {
		if err := acp.AppendPromptHistory(stateDir, fmt.Sprintf("prompt-%03d", i)); err != nil {
			t.Fatalf("AppendPromptHistory(%d): %v", i, err)
		}
	}
	capped, err := acp.LoadPromptHistory(stateDir)
	if err != nil {
		t.Fatalf("LoadPromptHistory(cap): %v", err)
	}
	if len(capped) != acp.MaxPromptHistoryEntries {
		t.Fatalf("len(capped) = %d, want %d", len(capped), acp.MaxPromptHistoryEntries)
	}
	if capped[0] != "prompt-026" || capped[len(capped)-1] != "prompt-125" {
		t.Fatalf("unexpected capped bounds: first=%q last=%q", capped[0], capped[len(capped)-1])
	}

	// Legacy v1 per-cwd history is flattened into global history.
	legacyDir := filepath.Join(t.TempDir(), "legacy-state")
	if err := os.MkdirAll(legacyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	legacy := `{"version":1,"byCwd":{"c:/a":["a1","a2"],"c:/b":["b1"]}}`
	if err := os.WriteFile(filepath.Join(legacyDir, "prompt-history.json"), []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	gotLegacy, err := acp.LoadPromptHistory(legacyDir)
	if err != nil {
		t.Fatalf("LoadPromptHistory(legacy): %v", err)
	}
	if !slices.Equal(gotLegacy, []string{"a1", "a2", "b1"}) {
		t.Fatalf("legacy history = %v, want [a1 a2 b1]", gotLegacy)
	}
}

func TestPrependPromptHistoryMergeDedupAndCap(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "state")

	if err := acp.AppendPromptHistory(stateDir, "live-1"); err != nil {
		t.Fatalf("AppendPromptHistory(live-1): %v", err)
	}
	if err := acp.AppendPromptHistory(stateDir, "line1\nline2"); err != nil {
		t.Fatalf("AppendPromptHistory(multiline): %v", err)
	}

	// Prepend merges older entries ahead of disk entries, normalizes CRLF,
	// drops duplicates already on disk, and deduplicates within prepended entries.
	if err := acp.PrependPromptHistory(stateDir, []string{
		"   ",
		"old-1",
		"old-2",
		"old-1",
		"line1\r\nline2",
	}); err != nil {
		t.Fatalf("PrependPromptHistory: %v", err)
	}
	got, err := acp.LoadPromptHistory(stateDir)
	if err != nil {
		t.Fatalf("LoadPromptHistory: %v", err)
	}
	want := []string{"old-2", "old-1", "live-1", "line1\nline2"}
	if !slices.Equal(got, want) {
		t.Fatalf("history after prepend = %q, want %q", got, want)
	}

	// Repeating the same prepend must be a no-op without rewriting the file.
	histPath := filepath.Join(stateDir, "prompt-history.json")
	past := time.Now().Add(-2 * time.Minute).Truncate(time.Second)
	if err := os.Chtimes(histPath, past, past); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}
	if err := acp.PrependPromptHistory(stateDir, []string{"old-2", "old-1"}); err != nil {
		t.Fatalf("PrependPromptHistory(noop): %v", err)
	}
	info, err := os.Stat(histPath)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if !info.ModTime().Equal(past) {
		t.Fatalf("expected no-op PrependPromptHistory to skip disk write: modtime=%v want=%v", info.ModTime(), past)
	}

	// Filling to cap makes PrependPromptHistory a pure no-op and preserves newest entries.
	for i := 1; i <= acp.MaxPromptHistoryEntries; i++ {
		if err := acp.AppendPromptHistory(stateDir, fmt.Sprintf("full-%03d", i)); err != nil {
			t.Fatalf("AppendPromptHistory(%d): %v", i, err)
		}
	}
	if err := os.Chtimes(histPath, past, past); err != nil {
		t.Fatalf("Chtimes(full): %v", err)
	}
	if err := acp.PrependPromptHistory(stateDir, []string{"too-old"}); err != nil {
		t.Fatalf("PrependPromptHistory(at cap): %v", err)
	}
	infoFull, err := os.Stat(histPath)
	if err != nil {
		t.Fatalf("Stat(full): %v", err)
	}
	if !infoFull.ModTime().Equal(past) {
		t.Fatalf("expected at-cap PrependPromptHistory to skip disk write: modtime=%v want=%v", infoFull.ModTime(), past)
	}
	atCap, err := acp.LoadPromptHistory(stateDir)
	if err != nil {
		t.Fatalf("LoadPromptHistory(full): %v", err)
	}
	if len(atCap) != acp.MaxPromptHistoryEntries || atCap[0] != "full-001" || atCap[len(atCap)-1] != "full-100" {
		t.Fatalf("unexpected at-cap history bounds: len=%d first=%q last=%q", len(atCap), atCap[0], atCap[len(atCap)-1])
	}
}

func TestLegacyPromptHistoryMigrationPreservesAllWorkspacesAndRespectsV2(t *testing.T) {
	// Two workspaces with 80 prompts each exceed MaxPromptHistoryEntries (100).
	// Migration must keep each workspace's most recent 50 prompts rather than
	// dropping the alphabetically earlier workspace.
	wsA := make([]string, 80)
	wsZ := make([]string, 80)
	for i := range 80 {
		wsA[i] = fmt.Sprintf("a-%02d", i+1)
		wsZ[i] = fmt.Sprintf("z-%02d", i+1)
	}
	raw, err := json.Marshal(map[string]any{
		"version": 1,
		"byCwd": map[string][]string{
			"c:/alpha": wsA,
			"c:/zeta":  wsZ,
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	legacyDir := filepath.Join(t.TempDir(), "legacy-large")
	if err := os.MkdirAll(legacyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacyDir, "prompt-history.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := acp.LoadPromptHistory(legacyDir)
	if err != nil {
		t.Fatalf("LoadPromptHistory(legacy-large): %v", err)
	}
	if len(got) != acp.MaxPromptHistoryEntries {
		t.Fatalf("len(got) = %d, want %d", len(got), acp.MaxPromptHistoryEntries)
	}
	if got[0] != "a-31" || got[49] != "a-80" || got[50] != "z-31" || got[99] != "z-80" {
		t.Fatalf("unexpected balanced legacy slices: [0]=%q [49]=%q [50]=%q [99]=%q", got[0], got[49], got[50], got[99])
	}

	// Explicit empty v2 file must not fall back to legacy byCwd.
	v2Dir := filepath.Join(t.TempDir(), "v2-empty")
	if err := os.MkdirAll(v2Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	v2Raw := `{"version":2,"prompts":[],"byCwd":{"c:/stale":["ignored"]}}`
	if err := os.WriteFile(filepath.Join(v2Dir, "prompt-history.json"), []byte(v2Raw), 0o600); err != nil {
		t.Fatal(err)
	}
	gotV2, err := acp.LoadPromptHistory(v2Dir)
	if err != nil || len(gotV2) != 0 {
		t.Fatalf("LoadPromptHistory(v2-empty) = %v, %v, want nil, nil", gotV2, err)
	}
}

func TestPromptHistoryPrependPrefix(t *testing.T) {
	prefix := acp.PromptHistoryPrependPrefix(
		[]string{"existing-1", "existing-2"},
		[]string{"  ", "a", "b", "a", "existing-1", "c"},
		4,
		strings.TrimSpace,
	)
	// Room is 4 - 2 = 2; deduplicated unique incoming order is [b, a, c] -> keeps latest 2: [a, c].
	if !slices.Equal(prefix, []string{"a", "c"}) {
		t.Fatalf("PromptHistoryPrependPrefix = %q, want [a c]", prefix)
	}
	if got := acp.PromptHistoryPrependPrefix([]string{"1", "2"}, []string{"x"}, 2, nil); got != nil {
		t.Fatalf("PromptHistoryPrependPrefix at limit = %q, want nil", got)
	}
}

func TestPromptHistoryCrossProcessHelper(t *testing.T) {
	stateDir := os.Getenv("TAGY_TEST_CROSS_PROC_STATE_DIR")
	if stateDir == "" {
		return
	}
	op := os.Getenv("TAGY_TEST_CROSS_PROC_OP")
	prompt := os.Getenv("TAGY_TEST_CROSS_PROC_PROMPT")
	readMarker := os.Getenv("TAGY_TEST_CROSS_PROC_READ_MARKER")
	releaseMarker := os.Getenv("TAGY_TEST_CROSS_PROC_RELEASE_MARKER")

	if readMarker != "" && releaseMarker != "" {
		restore := acp.SetAfterPromptHistoryReadHookForTest(func() {
			if err := os.WriteFile(readMarker, []byte("read"), 0o600); err != nil {
				t.Errorf("write read marker: %v", err)
				return
			}
			deadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(deadline) {
				if _, err := os.Stat(releaseMarker); err == nil {
					return
				}
				time.Sleep(5 * time.Millisecond)
			}
		})
		defer restore()
	}

	switch op {
	case "prepend":
		if err := acp.PrependPromptHistory(stateDir, []string{prompt}); err != nil {
			t.Fatalf("child PrependPromptHistory: %v", err)
		}
	default:
		if err := acp.AppendPromptHistory(stateDir, prompt); err != nil {
			t.Fatalf("child AppendPromptHistory: %v", err)
		}
	}
}

func TestPromptHistoryCrossProcessOverlappingWrites(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}

	cases := []struct {
		name       string
		childOp    string
		childEntry string
		parentFn   func(stateDir string) error
	}{
		{
			name:       "replay_reads_before_other_pane_appends",
			childOp:    "prepend",
			childEntry: "replayed-from-first-pane",
			parentFn: func(stateDir string) error {
				return acp.AppendPromptHistory(stateDir, "sent-from-other-pane")
			},
		},
		{
			name:       "append_reads_before_other_pane_prepends",
			childOp:    "append",
			childEntry: "sent-from-other-pane",
			parentFn: func(stateDir string) error {
				return acp.PrependPromptHistory(stateDir, []string{"replayed-from-first-pane"})
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()

			tmp := t.TempDir()
			stateDir := filepath.Join(tmp, "shared-state")
			readMarker := filepath.Join(tmp, "child.read")
			releaseMarker := filepath.Join(tmp, "child.release")

			if err := acp.AppendPromptHistory(stateDir, "seed"); err != nil {
				t.Fatalf("seed AppendPromptHistory: %v", err)
			}

			cmd := exec.CommandContext(ctx, exe, "-test.run=^TestPromptHistoryCrossProcessHelper$")
			cmd.Env = append(os.Environ(),
				"TAGY_TEST_CROSS_PROC_STATE_DIR="+stateDir,
				"TAGY_TEST_CROSS_PROC_OP="+tc.childOp,
				"TAGY_TEST_CROSS_PROC_PROMPT="+tc.childEntry,
				"TAGY_TEST_CROSS_PROC_READ_MARKER="+readMarker,
				"TAGY_TEST_CROSS_PROC_RELEASE_MARKER="+releaseMarker,
			)
			var childOut strings.Builder
			cmd.Stdout = &childOut
			cmd.Stderr = &childOut
			if err := cmd.Start(); err != nil {
				t.Fatalf("start child: %v", err)
			}

			// Wait until the child process has read ["seed"] inside its locked critical section.
			for {
				if _, statErr := os.Stat(readMarker); statErr == nil {
					break
				}
				if ctx.Err() != nil {
					_ = cmd.Wait()
					t.Fatalf("timed out waiting for child read marker; output:\n%s", childOut.String())
				}
				time.Sleep(5 * time.Millisecond)
			}

			parentErrCh := make(chan error, 1)
			parentEntered := make(chan struct{})
			go func() {
				close(parentEntered)
				parentErrCh <- tc.parentFn(stateDir)
			}()
			<-parentEntered
			// Give parentFn time to enter withStateFileLock (or race ahead if the OS lock were missing)
			// before releasing the child writer.
			time.Sleep(35 * time.Millisecond)

			if err := os.WriteFile(releaseMarker, []byte("go"), 0o600); err != nil {
				t.Fatalf("write release marker: %v", err)
			}

			if err := cmd.Wait(); err != nil {
				t.Fatalf("child failed: %v\noutput:\n%s", err, childOut.String())
			}
			if parentErr := <-parentErrCh; parentErr != nil {
				t.Fatalf("parent write failed: %v", parentErr)
			}

			got, err := acp.LoadPromptHistory(stateDir)
			if err != nil {
				t.Fatalf("LoadPromptHistory: %v", err)
			}
			want := []string{"replayed-from-first-pane", "seed", "sent-from-other-pane"}
			if !slices.Equal(got, want) {
				t.Fatalf("cross-process merged history = %q, want %q", got, want)
			}
		})
	}
}
