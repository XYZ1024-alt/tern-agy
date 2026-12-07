package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/XYZ1024-alt/tern-agy/internal/pathutil"
	"github.com/XYZ1024-alt/tern-agy/internal/ui"
	"github.com/stencil-hq/tern-sdk/go/tern"
)

// version is overridable at build time via `-ldflags "-X main.version=..."`.
var version = "0.1.0"

// nativeAgySubcommands lists all non-chat subcommands of native `agy` so that
// invoking `agy usage`, `agy mcp`, `agy acp`, `agy update`, etc. inside Tern
// passes straight through to the real `agy` CLI untouched.
var nativeAgySubcommands = map[string]bool{
	"acp":            true,
	"agent":          true,
	"agents":         true,
	"changelog":      true,
	"conversations":  true,
	"help":           true,
	"install":        true,
	"mcp":            true,
	"mic-serve":      true,
	"models":         true,
	"plugin":         true,
	"plugins":        true,
	"remote-control": true,
	"update":         true,
	"usage":          true,
}

// CLIOptions holds parsed `tagy` / `agy` session flags alongside passthrough
// arguments for native `agy` fallback outside Tern.
type CLIOptions struct {
	ShowHelp     bool
	ShowVersion  bool
	AgentBlock   bool
	Plain        bool
	ContinueLast bool
	OpenResume   bool
	Sandbox      bool
	SkipPerms    bool
	ResumeID     string
	Agent        string
	Model        string
	Effort       string
	Mode         string
	Cwd          string
	LogFile      string
	Prompt       string
	AddDirs      []string
	ExtraArgs    []string
}

func main() {
	rawArgs := os.Args[1:]
	invokedAsAgy := IsInvokedAsAgy(os.Args[0])

	// Subcommands (`agy usage`, `agy mcp`, `agy acp`, …), print mode (`-p`),
	// and `agy --version` / `agy --help` pass straight through to real `agy`.
	if ShouldPassthroughRawArgs(invokedAsAgy, rawArgs) {
		passthroughRawAgy(rawArgs)
		return
	}

	cli, err := ParseCLIArgs(rawArgs)
	if err != nil {
		if invokedAsAgy {
			passthroughRawAgy(rawArgs)
			return
		}
		fmt.Fprintf(os.Stderr, "tagy: %v\n", err)
		os.Exit(2)
	}
	if cli.ShowHelp {
		printUsage(os.Stdout)
		return
	}
	if cli.ShowVersion {
		fmt.Printf("tagy %s\n", version)
		return
	}

	cwd, err := resolveWorkingDir(cli.Cwd)
	if err != nil {
		fmt.Fprintf(os.Stderr, "tagy: %v\n", err)
		os.Exit(1)
	}

	// Guardrail 2: Outside Tern (non-TTY pipes, regular terminals, screen/zellij,
	// or --plain / TAGY_NATIVE=0), fall back cleanly to native `agy` TUI without
	// emitting raw TSP frames.
	if cli.Plain || !ui.IsTerminal() || !ShouldAttemptTSP(cli.AgentBlock, os.Getenv) {
		fallbackToNativeAgy(cli, cwd)
		return
	}

	logger, closeLog, err := openLogger(cli.LogFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "tagy: %v\n", err)
		os.Exit(1)
	}
	defer closeLog()

	tty := ui.NewTTYWriter(os.Stdout)
	var customIn io.Reader
	var customCancel func() error
	if batchIn := ui.CustomStdinReader(); batchIn != nil {
		customIn = batchIn
		customCancel = batchIn.Close
	}
	ctx := context.Background()
	sess, err := tern.Connect(ctx, tern.Options{
		App:        "agy",
		Version:    version,
		Features:   []string{tern.FeatureEdit, tern.FeatureUndo, tern.FeatureSend},
		In:         customIn,
		Out:        tty,
		MakeRaw:    ui.MakeRawTerminal,
		CancelRead: customCancel,
	})
	if errors.Is(err, tern.ErrUnsupported) {
		fallbackToNativeAgy(cli, cwd)
		return
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "tagy: TSP handshake failed: %v\n", err)
		os.Exit(1)
	}

	stopSignals := ui.CloseOnSignal(func() {
		tty.Clear()
		_ = sess.Close()
	})
	defer stopSignals()
	defer func() {
		tty.Clear()
		_ = sess.Close()
	}()

	app := ui.NewApp(ctx, ui.Options{
		Cwd:             cwd,
		AddDirs:         cli.AddDirs,
		Agent:           cli.Agent,
		Sandbox:         cli.Sandbox,
		SkipPermissions: cli.SkipPerms,
		InitialModel:    cli.Model,
		InitialEffort:   cli.Effort,
		InitialMode:     cli.Mode,
		ResumeID:        cli.ResumeID,
		ContinueLast:    cli.ContinueLast,
		OpenResume:      cli.OpenResume,
		InitialPrompt:   cli.Prompt,
		Version:         version,
		Logger:          logger,
	})

	if err := app.RunTSP(sess, tty); err != nil {
		tty.Clear()
		_ = sess.Close()
		fmt.Fprintf(os.Stderr, "tagy: %v\n", err)
		os.Exit(1)
	}

	sid := app.SessionID()
	tty.Clear()
	_ = sess.Close()
	if sid != "" {
		cmdName := "tagy"
		if invokedAsAgy {
			cmdName = "agy"
		}
		fmt.Printf("Resume this conversation with: %s --resume %s\n", cmdName, sid)
	}
}

// IsInvokedAsAgy reports whether argv[0] is named `agy` / `agy.exe` (via Tern's shim).
func IsInvokedAsAgy(arg0 string) bool {
	base := strings.ToLower(filepath.Base(arg0))
	return base == "agy" || base == "agy.exe"
}

// ShouldPassthroughRawArgs checks whether rawArgs invoke a native `agy` subcommand
// or non-interactive print/output flag that should run directly on native `agy`.
func ShouldPassthroughRawArgs(invokedAsAgy bool, args []string) bool {
	takesValue := map[string]bool{
		"r": true, "resume": true, "conversation": true,
		"model": true, "effort": true, "mode": true,
		"cwd": true, "add-dir": true, "log": true, "log-file": true,
		"i": true, "prompt-interactive": true,
		"agent": true, "project": true, "settings": true, "print-timeout": true,
	}

	seenPositional := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			break
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			if !seenPositional {
				seenPositional = true
				if nativeAgySubcommands[arg] {
					return true
				}
			}
			continue
		}

		name := strings.TrimLeft(arg, "-")
		hasEq := false
		if eq := strings.IndexByte(name, '='); eq >= 0 {
			name = name[:eq]
			hasEq = true
		}

		switch name {
		case "p", "print", "prompt", "input-format", "output-format", "json-schema", "remote-agent", "remote-control", "settings", "project", "new-project":
			return true
		case "h", "help", "v", "version":
			if invokedAsAgy {
				return true
			}
		}

		if !hasEq && takesValue[name] && i+1 < len(args) {
			i++
		}
	}
	return false
}

// ParseCLIArgs parses `tagy`/`agy` interactive flags and preserves unknown flags
// for native `agy` fallback.
func ParseCLIArgs(args []string) (CLIOptions, error) {
	var out CLIOptions
	nextValue := func(i *int, flagName string, inline string, hasInline bool) (string, error) {
		if hasInline {
			return inline, nil
		}
		if *i+1 >= len(args) {
			return "", fmt.Errorf("flag %s requires a value", flagName)
		}
		*i++
		return args[*i], nil
	}

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			out.ExtraArgs = append(out.ExtraArgs, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			if out.Prompt == "" {
				out.Prompt = arg
			} else {
				out.ExtraArgs = append(out.ExtraArgs, arg)
			}
			continue
		}

		name := strings.TrimLeft(arg, "-")
		val, hasEq := "", false
		if eq := strings.IndexByte(name, '='); eq >= 0 {
			val = name[eq+1:]
			name = name[:eq]
			hasEq = true
		}

		switch name {
		case "h", "help":
			out.ShowHelp = true
		case "v", "version":
			out.ShowVersion = true
		case "agent-block":
			out.AgentBlock = !hasEq || val != "false"
		case "plain":
			out.Plain = !hasEq || val != "false"
		case "c", "continue":
			out.ContinueLast = !hasEq || val != "false"
		case "open-resume":
			out.OpenResume = !hasEq || val != "false"
		case "sandbox":
			out.Sandbox = !hasEq || val != "false"
		case "dangerously-skip-permissions":
			out.SkipPerms = !hasEq || val != "false"
		case "agent":
			v, err := nextValue(&i, arg, val, hasEq)
			if err != nil {
				return out, err
			}
			out.Agent = v
		case "r", "resume", "conversation":
			v, err := nextValue(&i, arg, val, hasEq)
			if err != nil {
				return out, err
			}
			out.ResumeID = v
		case "model":
			v, err := nextValue(&i, arg, val, hasEq)
			if err != nil {
				return out, err
			}
			out.Model = v
		case "effort":
			v, err := nextValue(&i, arg, val, hasEq)
			if err != nil {
				return out, err
			}
			out.Effort = v
		case "mode":
			v, err := nextValue(&i, arg, val, hasEq)
			if err != nil {
				return out, err
			}
			out.Mode = v
		case "cwd":
			v, err := nextValue(&i, arg, val, hasEq)
			if err != nil {
				return out, err
			}
			out.Cwd = v
		case "add-dir":
			v, err := nextValue(&i, arg, val, hasEq)
			if err != nil {
				return out, err
			}
			out.AddDirs = append(out.AddDirs, v)
		case "log", "log-file":
			v, err := nextValue(&i, arg, val, hasEq)
			if err != nil {
				return out, err
			}
			out.LogFile = v
		case "i", "prompt-interactive":
			v, err := nextValue(&i, arg, val, hasEq)
			if err != nil {
				return out, err
			}
			out.Prompt = v
		case "project", "settings", "print-timeout":
			// Preserve native agy value-taking flags as pairs so their values are
			// never misparsed as positional initial prompts.
			if hasEq {
				out.ExtraArgs = append(out.ExtraArgs, arg)
			} else {
				v, err := nextValue(&i, arg, val, hasEq)
				if err != nil {
					return out, err
				}
				out.ExtraArgs = append(out.ExtraArgs, arg, v)
			}
		default:
			out.ExtraArgs = append(out.ExtraArgs, arg)
		}
	}
	return out, nil
}

// BuildNativeAgyArgs translates `CLIOptions` into equivalent native `agy` TUI arguments,
// stripping `tagy`-internal flags such as `--agent-block` or `--plain`.
func BuildNativeAgyArgs(cli CLIOptions) []string {
	var args []string
	if cli.ContinueLast {
		args = append(args, "--continue")
	}
	if cli.ResumeID != "" {
		args = append(args, "--resume", cli.ResumeID)
	}
	if cli.Agent != "" {
		args = append(args, "--agent", cli.Agent)
	}
	if cli.Model != "" {
		args = append(args, "--model", cli.Model)
	}
	if cli.Effort != "" {
		args = append(args, "--effort", cli.Effort)
	}
	if cli.Mode != "" {
		args = append(args, "--mode", cli.Mode)
	}
	if cli.Sandbox {
		args = append(args, "--sandbox")
	}
	if cli.SkipPerms {
		args = append(args, "--dangerously-skip-permissions")
	}
	for _, d := range cli.AddDirs {
		args = append(args, "--add-dir", d)
	}
	if cli.LogFile != "" {
		args = append(args, "--log-file", cli.LogFile)
	}
	if cli.Prompt != "" {
		args = append(args, "-i", cli.Prompt)
	}
	args = append(args, cli.ExtraArgs...)
	return args
}

// ShouldAttemptTSP checks environment gates before probing Tern via `tern.Connect`,
// covering both daemon-hosted panes (`TERN_PANE`) and standalone window panes (`TERN_WINDOW_PANE`).
func ShouldAttemptTSP(agentBlockFlag bool, getenv func(string) string) bool {
	if getenv("TAGY_NATIVE") == "0" || getenv("TERN_TSP") == "0" {
		return false
	}
	if getenv("STY") != "" || getenv("ZELLIJ") != "" {
		return false
	}
	if agentBlockFlag || getenv("TAGY_AGENT_BLOCK") == "1" {
		return true
	}
	return getenv("TERM_PROGRAM") == "tern" ||
		getenv("TERN_PANE") != "" ||
		getenv("TERN_WINDOW_PANE") != "" ||
		getenv("TERN_WINDOW_SOCKET") != "" ||
		getenv("TERN_EXE") != "" ||
		getenv("TMUX") != ""
}

// StripTagyOnlyArgs removes tagy-internal flags (`--agent-block`, `--plain`,
// `--open-resume`) before forwarding raw arguments to native `agy`, preserving
// value-taking flag arguments and all arguments verbatim after `--`.
func StripTagyOnlyArgs(args []string) []string {
	takesValue := map[string]bool{
		"r": true, "resume": true, "conversation": true,
		"model": true, "effort": true, "mode": true,
		"cwd": true, "add-dir": true, "log": true, "log-file": true,
		"i": true, "prompt-interactive": true,
		"agent": true, "project": true, "settings": true, "print-timeout": true,
		"input-format": true, "output-format": true, "json-schema": true,
		"p": true, "print": true, "prompt": true,
	}
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			out = append(out, args[i:]...)
			break
		}
		if strings.HasPrefix(arg, "-") && arg != "-" {
			name := strings.TrimLeft(arg, "-")
			hasEq := false
			if eq := strings.IndexByte(name, '='); eq >= 0 {
				name = name[:eq]
				hasEq = true
			}
			switch name {
			case "agent-block", "plain", "open-resume":
				continue
			}
			out = append(out, arg)
			if !hasEq && takesValue[name] && i+1 < len(args) {
				i++
				out = append(out, args[i])
			}
			continue
		}
		out = append(out, arg)
	}
	return out
}

func passthroughRawAgy(rawArgs []string) {
	agyBin, err := pathutil.FindAgy()
	if err != nil {
		fmt.Fprintf(os.Stderr, "agy: cannot locate real `agy` executable: %v\n", err)
		os.Exit(127)
	}
	if err := execNativeAgy(agyBin, StripTagyOnlyArgs(rawArgs)); err != nil {
		var exitErr interface{ ExitCode() int }
		if errors.As(err, &exitErr) {
			os.Exit(exitErr.ExitCode())
		}
		fmt.Fprintf(os.Stderr, "agy: %v\n", err)
		os.Exit(1)
	}
}

func fallbackToNativeAgy(cli CLIOptions, cwd string) {
	agyBin, err := pathutil.FindAgy()
	if err != nil {
		fmt.Fprintf(os.Stderr, "tagy: cannot locate `agy` executable in PATH or standard install locations: %v\n", err)
		os.Exit(127)
	}
	if cwd != "" {
		_ = os.Chdir(cwd)
	}
	agyArgs := BuildNativeAgyArgs(cli)
	if err := execNativeAgy(agyBin, agyArgs); err != nil {
		var exitErr interface{ ExitCode() int }
		if errors.As(err, &exitErr) {
			os.Exit(exitErr.ExitCode())
		}
		fmt.Fprintf(os.Stderr, "tagy: failed to launch native agy: %v\n", err)
		os.Exit(1)
	}
}

func resolveWorkingDir(raw string) (string, error) {
	dir := strings.TrimSpace(raw)
	if dir == "" {
		wd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		dir = wd
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	st, err := os.Stat(abs)
	if err != nil {
		return "", err
	}
	if !st.IsDir() {
		return "", fmt.Errorf("%s is not a directory", abs)
	}
	return abs, nil
}

func openLogger(logPath string) (*slog.Logger, func(), error) {
	if strings.TrimSpace(logPath) == "" {
		return slog.New(slog.NewTextHandler(io.Discard, nil)), func() {}, nil
	}
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, nil, err
	}
	return slog.New(slog.NewTextHandler(f, &slog.HandlerOptions{Level: slog.LevelDebug})), func() { _ = f.Close() }, nil
}

func printUsage(w io.Writer) {
	fmt.Fprintf(w, `tagy %s — Native Google Antigravity (agy) chat frontend for Tern

Usage:
  agy  [flags] [initial-prompt]   (inside Tern)
  tagy [flags] [initial-prompt]

Flags:
  -c, --continue                      Continue the most recent conversation
  -r, --resume, --conversation ID     Resume a previous conversation by ID
  --open-resume                       Open the saved conversations picker on startup
  --agent AGENT                       Agent for the current CLI session
  --model MODEL                       Model for the current CLI session
  --effort LEVEL                      Reasoning effort (low|medium|high|xhigh|max)
  --mode MODE                         Agent execution mode (auto|accept-edits|plan|default)
  --dangerously-skip-permissions      Auto-approve all tool permission requests
  --add-dir DIR                       Add a directory to the workspace (repeatable)
  --sandbox                           Run in a sandbox with terminal restrictions
  --cwd DIR                           Working directory for the session
  --plain                             Open the original terminal TUI instead of Tern's surface
  --log-file PATH                     Override CLI log file path
  -v, --version                       Print version and exit
  -h, --help                          Show this help message and exit
`, version)
}
