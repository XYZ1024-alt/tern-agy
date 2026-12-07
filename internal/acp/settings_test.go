package acp_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/XYZ1024-alt/tern-agy/internal/acp"
)

func TestSplitAndFormatSettingsModel(t *testing.T) {
	cases := []struct {
		raw        string
		wantBase   string
		wantEffort string
		wantFormat string
	}{
		{
			raw:        "Gemini 4 Carbon (High)",
			wantBase:   "Gemini 4 Carbon",
			wantEffort: "high",
			wantFormat: "Gemini 4 Carbon (High)",
		},
		{
			raw:        "Gemini 4 Neon (XHigh)",
			wantBase:   "Gemini 4 Neon",
			wantEffort: "xhigh",
			wantFormat: "Gemini 4 Neon (XHigh)",
		},
		{
			raw:        "Gemini 4 Neon (Extra)",
			wantBase:   "Gemini 4 Neon",
			wantEffort: "xhigh",
			wantFormat: "Gemini 4 Neon (XHigh)",
		},
		{
			raw:        "Orchestrator (Neon)",
			wantBase:   "Orchestrator (Neon)",
			wantEffort: "",
			wantFormat: "Orchestrator (Neon)",
		},
		{
			raw:        "Claude Opus 5.5 (Medium)",
			wantBase:   "Claude Opus 5.5",
			wantEffort: "medium",
			wantFormat: "Claude Opus 5.5 (Medium)",
		},
	}

	for _, tc := range cases {
		base, eff := acp.SplitModelLabel(tc.raw)
		if base != tc.wantBase || eff != tc.wantEffort {
			t.Fatalf("SplitModelLabel(%q) = (%q, %q), want (%q, %q)", tc.raw, base, eff, tc.wantBase, tc.wantEffort)
		}
		formatted := acp.FormatSettingsModel(base, eff)
		if formatted != tc.wantFormat {
			t.Fatalf("FormatSettingsModel(%q, %q) = %q, want %q", base, eff, formatted, tc.wantFormat)
		}
	}

	if got := acp.FormatSettingsModel("Gemini 4 Hydrogen", "extra"); got != "Gemini 4 Hydrogen (XHigh)" {
		t.Fatalf("FormatSettingsModel with extra = %q, want Gemini 4 Hydrogen (XHigh)", got)
	}
}

func TestLoadUserPreferencesMissingAndUTF8BOM(t *testing.T) {
	home := t.TempDir()

	prefs, err := acp.LoadUserPreferences(home)
	if err != nil {
		t.Fatalf("LoadUserPreferences on missing file failed: %v", err)
	}
	if prefs.Exists || prefs.HasModel || prefs.HasMode {
		t.Fatalf("expected empty non-existent prefs, got %+v", prefs)
	}

	settingsPath, err := acp.SettingsPath(home)
	if err != nil {
		t.Fatalf("SettingsPath failed: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(settingsPath), 0o700); err != nil {
		t.Fatal(err)
	}

	// Write UTF-8 BOM + native settings.json with omitted agentMode.
	withBOM := append([]byte{0xEF, 0xBB, 0xBF}, []byte(`{"model":"Gemini 4 Carbon (High)","trustedWorkspaces":["C:\\Users\\xyz10"]}`)...)
	if err := os.WriteFile(settingsPath, withBOM, 0o600); err != nil {
		t.Fatal(err)
	}

	prefs, err = acp.LoadUserPreferences(home)
	if err != nil {
		t.Fatalf("LoadUserPreferences with UTF-8 BOM failed: %v", err)
	}
	if !prefs.Exists || !prefs.HasModel || prefs.HasMode {
		t.Fatalf("unexpected flags on loaded prefs: %+v", prefs)
	}
	if prefs.Model != "Gemini 4 Carbon (High)" || prefs.BaseModel != "Gemini 4 Carbon" || prefs.Effort != "high" || prefs.Mode != "" {
		t.Fatalf("unexpected loaded prefs values: %+v", prefs)
	}
}

func TestSaveUserPreferencesLosslessPreservationAndPatchSemantics(t *testing.T) {
	home := t.TempDir()
	settingsPath, err := acp.SettingsPath(home)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(settingsPath), 0o700); err != nil {
		t.Fatal(err)
	}

	// Seed rich unrelated user settings including 64-bit integer precision, nested objects,
	// shell commands with `&&` (must not escape to \u0026), and legacy `"mode"` key.
	initialJSON := `{
  "$schema": "https://antigravity.google/schemas/v1/settings.json",
  "model": "Gemini 4 Carbon (High)",
  "mode": "plan",
  "trustedWorkspaces": [
    "C:\\Users\\xyz10",
    "D:\\projects\\tern-agy"
  ],
  "permissions": {
    "allow": ["read_file", "run_command(go test && go vet)"]
  },
  "gcp": {
    "projectNumber": 9007199254740993,
    "region": "us-central1"
  }
}
`
	if err := os.WriteFile(settingsPath, []byte(initialJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Update effort only -> preserves existing base model ("Gemini 4 Carbon") and does not touch mode yet.
	if err := acp.SaveUserPreferences(home, acp.UserPreferences{Effort: "low"}); err != nil {
		t.Fatalf("SaveUserPreferences(Effort: low) failed: %v", err)
	}
	prefs, err := acp.LoadUserPreferences(home)
	if err != nil {
		t.Fatal(err)
	}
	if prefs.Model != "Gemini 4 Carbon (Low)" || prefs.BaseModel != "Gemini 4 Carbon" || prefs.Effort != "low" {
		t.Fatalf("expected Gemini 4 Carbon (Low), got %+v", prefs)
	}

	// 2. Switch mode to "default" -> writes `"agentMode": ""` per native `agy` convention and removes legacy `"mode"`.
	if err := acp.SaveUserPreferences(home, acp.UserPreferences{Mode: "default"}); err != nil {
		t.Fatalf("SaveUserPreferences(Mode: default) failed: %v", err)
	}
	prefs, err = acp.LoadUserPreferences(home)
	if err != nil {
		t.Fatal(err)
	}
	if !prefs.HasMode || prefs.Mode != "default" {
		t.Fatalf("expected HasMode=true Mode=default, got %+v", prefs)
	}

	// 3. Switch to a model without thinking levels (Orchestrator) with ClearEffort.
	if err := acp.SaveUserPreferences(home, acp.UserPreferences{
		BaseModel:   "Orchestrator (Neon)",
		ClearEffort: true,
		Mode:        "accept-edits",
	}); err != nil {
		t.Fatalf("SaveUserPreferences(Orchestrator + accept-edits) failed: %v", err)
	}
	prefs, err = acp.LoadUserPreferences(home)
	if err != nil {
		t.Fatal(err)
	}
	if prefs.Model != "Orchestrator (Neon)" || prefs.BaseModel != "Orchestrator (Neon)" || prefs.Effort != "" || prefs.Mode != "accept-edits" {
		t.Fatalf("unexpected prefs after Orchestrator switch: %+v", prefs)
	}

	// Verify 100% lossless preservation of unrelated keys, exact 64-bit integer, and unescaped `&&`,
	// plus zero leftover temp files.
	rawAfter, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	rawStr := string(rawAfter)
	if !strings.Contains(rawStr, "9007199254740993") {
		t.Fatalf("64-bit integer precision lost in settings.json:\n%s", rawStr)
	}
	if !strings.Contains(rawStr, "go test && go vet") {
		t.Fatalf("expected unescaped '&&' in permissions, got:\n%s", rawStr)
	}
	var rawMap map[string]json.RawMessage
	if err := json.Unmarshal(rawAfter, &rawMap); err != nil {
		t.Fatalf("saved settings.json is invalid JSON: %v", err)
	}
	if _, legacyPresent := rawMap["mode"]; legacyPresent {
		t.Fatalf("expected legacy 'mode' key removed once 'agentMode' is written, got keys: %v", rawStr)
	}
	for _, key := range []string{"$schema", "trustedWorkspaces", "permissions", "gcp", "model", "agentMode"} {
		if _, ok := rawMap[key]; !ok {
			t.Fatalf("missing expected key %q in saved settings.json:\n%s", key, rawStr)
		}
	}

	entries, err := os.ReadDir(filepath.Dir(settingsPath))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "settings.json" {
		t.Fatalf("expected only settings.json with zero leftover temp files, got %d entries", len(entries))
	}
}

func TestSaveUserPreferencesRefusesToClobberMalformedJSON(t *testing.T) {
	home := t.TempDir()
	settingsPath, err := acp.SettingsPath(home)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(settingsPath), 0o700); err != nil {
		t.Fatal(err)
	}
	broken := `{"model": "Gemini 4 Neon (High)", broken`
	if err := os.WriteFile(settingsPath, []byte(broken), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := acp.LoadUserPreferences(home); err == nil {
		t.Fatal("expected error loading malformed settings.json")
	}
	if err := acp.SaveUserPreferences(home, acp.UserPreferences{Mode: "auto"}); err == nil {
		t.Fatal("expected SaveUserPreferences to refuse overwriting malformed settings.json")
	}
	got, _ := os.ReadFile(settingsPath)
	if string(got) != broken {
		t.Fatalf("malformed user settings.json was altered: %q", string(got))
	}
}

func TestConcurrentSaveUserPreferencesRaceSafe(t *testing.T) {
	home := t.TempDir()
	modes := []string{"default", "accept-edits", "auto", "plan"}
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			err := acp.SaveUserPreferences(home, acp.UserPreferences{
				BaseModel: "Gemini 4 Neon",
				Effort:    "high",
				Mode:      modes[idx%len(modes)],
			})
			if err != nil {
				t.Errorf("concurrent SaveUserPreferences failed: %v", err)
			}
		}(i)
	}
	wg.Wait()

	prefs, err := acp.LoadUserPreferences(home)
	if err != nil {
		t.Fatalf("LoadUserPreferences after concurrent saves failed: %v", err)
	}
	if !prefs.Exists || prefs.BaseModel != "Gemini 4 Neon" || prefs.Effort != "high" || !prefs.HasMode {
		t.Fatalf("unexpected prefs after concurrent writes: %+v", prefs)
	}
}
