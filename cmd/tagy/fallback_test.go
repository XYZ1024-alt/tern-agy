package main

import (
	"slices"
	"testing"
)

func TestParseCLIArgsAndNativeMapping(t *testing.T) {
	cli, err := ParseCLIArgs([]string{
		"--agent-block",
		"--open-resume",
		"--cwd", "/tmp/proj",
		"-r", "sess-abc",
		"--agent", "reviewer",
		"--model=gemini-4-carbon",
		"--effort", "high",
		"--mode", "auto",
		"--dangerously-skip-permissions",
		"--add-dir", "/tmp/shared",
		"--sandbox",
		"--unknown-flag",
		"Explain main.go",
	})
	if err != nil {
		t.Fatalf("ParseCLIArgs error: %v", err)
	}
	if !cli.AgentBlock || !cli.OpenResume || !cli.SkipPerms || cli.ResumeID != "sess-abc" || cli.Agent != "reviewer" || cli.Model != "gemini-4-carbon" || cli.Prompt != "Explain main.go" {
		t.Fatalf("unexpected parsed CLIOptions: %+v", cli)
	}

	native := BuildNativeAgyArgs(cli)
	want := []string{
		"--resume", "sess-abc",
		"--agent", "reviewer",
		"--model", "gemini-4-carbon",
		"--effort", "high",
		"--mode", "auto",
		"--sandbox",
		"--dangerously-skip-permissions",
		"--add-dir", "/tmp/shared",
		"-i", "Explain main.go",
		"--unknown-flag",
	}
	if !slices.Equal(native, want) {
		t.Fatalf("BuildNativeAgyArgs = %v, want %v", native, want)
	}
}

func TestShouldPassthroughRawArgs(t *testing.T) {
	if !ShouldPassthroughRawArgs(true, []string{"usage", "--json"}) {
		t.Fatal("expected `agy usage --json` to passthrough to native agy")
	}
	if !ShouldPassthroughRawArgs(true, []string{"mcp", "list"}) {
		t.Fatal("expected `agy mcp list` to passthrough to native agy")
	}
	if !ShouldPassthroughRawArgs(true, []string{"--version"}) {
		t.Fatal("expected `agy --version` to passthrough to native agy")
	}
	if ShouldPassthroughRawArgs(false, []string{"--version"}) {
		t.Fatal("expected `tagy --version` to be handled by tagy itself")
	}
	if !ShouldPassthroughRawArgs(true, []string{"-p", "1+1"}) {
		t.Fatal("expected `agy -p` print mode to passthrough")
	}
	if !ShouldPassthroughRawArgs(false, []string{"--settings", "/tmp/s.json"}) {
		t.Fatal("expected `--settings` to passthrough to native agy instead of being dropped")
	}
	if !ShouldPassthroughRawArgs(true, []string{"--project", "demo"}) {
		t.Fatal("expected `--project` to passthrough to native agy")
	}
	if !ShouldPassthroughRawArgs(true, []string{"--new-project"}) {
		t.Fatal("expected `--new-project` to passthrough to native agy")
	}
	if ShouldPassthroughRawArgs(true, nil) {
		t.Fatal("expected bare `agy` to open Tern TSP UI, not passthrough")
	}
	if ShouldPassthroughRawArgs(true, []string{"--continue"}) {
		t.Fatal("expected `agy --continue` to open Tern TSP UI")
	}
	if ShouldPassthroughRawArgs(true, []string{"--agent", "reviewer"}) {
		t.Fatal("expected `agy --agent reviewer` to open Tern TSP UI with ACP --agent forwarding")
	}
}

func TestShouldAttemptTSPGuardrail2(t *testing.T) {
	envMap := func(m map[string]string) func(string) string {
		return func(k string) string { return m[k] }
	}

	if ShouldAttemptTSP(false, envMap(map[string]string{})) {
		t.Fatal("expected false outside Tern")
	}
	if !ShouldAttemptTSP(false, envMap(map[string]string{"TERM_PROGRAM": "tern"})) {
		t.Fatal("expected true inside Tern")
	}
	if !ShouldAttemptTSP(false, envMap(map[string]string{"TERN_WINDOW_PANE": "1"})) {
		t.Fatal("expected true inside standalone non-daemon Tern pane")
	}
	if !ShouldAttemptTSP(false, envMap(map[string]string{"TERN_EXE": "D:/Tern/tern.exe"})) {
		t.Fatal("expected true when TERN_EXE is present")
	}
	if !ShouldAttemptTSP(true, envMap(map[string]string{})) {
		t.Fatal("expected true when --agent-block is passed")
	}
	if ShouldAttemptTSP(true, envMap(map[string]string{"TAGY_NATIVE": "0"})) {
		t.Fatal("expected false when TAGY_NATIVE=0")
	}
	if ShouldAttemptTSP(true, envMap(map[string]string{"ZELLIJ": "0"})) {
		t.Fatal("expected false inside zellij")
	}
}

func TestParseCLIArgsPreservesNativeValueFlags(t *testing.T) {
	cli, err := ParseCLIArgs([]string{"--agent", "reviewer", "--project", "demo", "--settings", "/tmp/s.json", "--print-timeout=30s"})
	if err != nil {
		t.Fatalf("ParseCLIArgs error: %v", err)
	}
	if cli.Prompt != "" {
		t.Fatalf("expected empty Prompt, got %q (value flag was misparsed as prompt)", cli.Prompt)
	}
	if cli.Agent != "reviewer" {
		t.Fatalf("Agent = %q, want reviewer", cli.Agent)
	}
	wantExtra := []string{"--project", "demo", "--settings", "/tmp/s.json", "--print-timeout=30s"}
	if !slices.Equal(cli.ExtraArgs, wantExtra) {
		t.Fatalf("ExtraArgs = %v, want %v", cli.ExtraArgs, wantExtra)
	}
}

func TestStripTagyOnlyArgs(t *testing.T) {
	raw := []string{
		"--agent-block",
		"--settings", "/tmp/s.json",
		"--plain",
		"--open-resume=true",
		"--project", "demo",
		"--new-project",
		"--",
		"--agent-block",
		"--plain",
	}
	got := StripTagyOnlyArgs(raw)
	want := []string{
		"--settings", "/tmp/s.json",
		"--project", "demo",
		"--new-project",
		"--",
		"--agent-block",
		"--plain",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("StripTagyOnlyArgs = %v, want %v", got, want)
	}
}
