# `tern-agy` (`tagy`)

Native [Google Antigravity (`agy`)](https://antigravity.google) chat plugin and Tern Surface Protocol (TSP) frontend for [Stencil Tern](https://stencil.so).

`tern-agy` brings Tern's native `omp` chat experience to your installed `agy` CLI — seated glass composer, pixel-art rainbow `A` welcome lockup, top-edge context window meter, inline image thumbnails with zoom & annotation, Agy-grade live Swarm Workspace (`Overview`, `Board`, `Agents`), native `ui.Questions` design interviews, streaming Markdown, folding reasoning traces, in-place tool approvals, subagent cards, and unified file diffs — while keeping 100% of your native `agy` OAuth credentials, `~/.gemini/antigravity-cli/settings.json` defaults, MCP servers, plugins, and custom `SKILL.md` skills untouched.

![tern-agy native chat surface with inline diff and command cards in Tern](docs/preview.png)

<details>
<summary>Welcome Screen</summary>

![Antigravity welcome view with floating glass composer](docs/welcome.png)

</details>

---

## Highlights

- **1:1 Native `omp` Surface in Tern**:
  - Single scoped `styles.css` (`data-surface='tagy.chat'`) with zero runtime CSS injection or `!important` layout overrides.
  - Seated glass composer (`omp.editor`), rainbow pixel-art `A` welcome lockup, top-edge context meter (`omp.composer.context`), native `ui.Trace` reasoning & exploration folds, `ui.Tool` cards with unified `ui.Diff` hunks and in-place `ToolAsk` approvals, `ui.Agent` subagent cards, `ui.Checklist` live plan HUD, unwrapped Dock `ui.Questions` interviews, and `OSC 7501` tab status / attention badges.
- **Immediate Async Warmup & `agy acp` as Single Source of Truth**:
  - Connects and warms up `agy acp` (`initialize` + `session/new`, `session/load`, or `session/resume`, closing superseded sessions cleanly via `session/close`) asynchronously on startup while keeping the composer immediately focused and editable.
  - Derives available models, per-model `thought_level` options, execution modes (`Shift+Tab`), and slash command completions directly from live ACP `SessionState`, losslessly syncs user preferences with `~/.gemini/antigravity-cli/settings.json`, and persists global prompt history and custom `/rename` titles locally.
  - Clickable `disconnected` status pill reconnects in place, and authentication-required errors surface inline sign-in / `agy acp --login` recovery controls alongside `/login` and `/logout`.
- **Native `Ctrl+V` Image, File & `!shell` Productivity**:
  - Paste screenshots (`Win+Shift+S`, Snipaste, browser *Copy image*), copied image files from Explorer/Finder/chat apps, workspace files (`@path`), or plain text directly with `Ctrl+V` (`Alt+V` forces image paste); images exceeding 5 MiB are automatically compressed.
  - Renders 68×68 rounded thumbnails inside the composer (`omp.composer.chips`) with full-screen Tern `zoom` on click, right-click `Annotate` canvas support, hover `×` or `Backspace` removal, multi-image previews across user, assistant, and tool transcript blocks, and one-click `Edit` refill on sent user turns.
  - Anchored `/` command & `@file` autocomplete overlay above the composer (powered by `git ls-files` across `cwd` + `--add-dir` roots with quoted space-path support) plus `!<command>` local workspace shell execution (with dedicated per-command process-tree cleanup, queued execution while running, `Send to AI` output handoff, and `Esc` / `Ctrl+C` cancellation).
- **Agy-Grade Live Swarm Workspace (`/swarm board`, `Alt+S`, `Alt+X`)**:
  - Compact collapsible Swarm Dock strip (`Alt+X` hides/restores) with live active worker count, stacked avatars, and latest board update preview.
  - Full-screen Swarm Workspace (`Alt+S` or `/swarm board` / `/swarm overview` / `/swarm agents`) with three views: **Overview** (Goal Hero, completion ring, Workstream Thread cards, Needs Attention alerts, Screenshot Timeline & Lightbox for both brain and workspace screenshots), **Board** (collapsible agent sidebar, rich `ui.Message` live stream, category & keyword search with full composer editing/undo, smart folding for verbose briefs, and inline Quick Reply with `@worker` autocomplete), and **Agents** (real-time worker `transcript.jsonl` tool trace inspector and one-click session switching).
- **Zero-Interference Native `agy` Fidelity**:
  - Handles native `agy` client-side commands (`/usage`, `/context`, `/diff [args]`, `/skills`, `/mcp`, `/plugin`, `/agents`, `/model`, `/effort`, `/mode`, `/resume`, `/continue`, `/fork`, `/rename`, `/add-dir`, `/new`, `/clear`, `/copy`, `/paste`, `/export`, `/login`, `/logout`, `/exit`) using lightweight inline interactive transcript cards and root `ui.Picker` menus (zero modal bloat, zero hidden console window flashes on Windows), while passing every agent workflow (`/plan`, `/compact`, `/goal`, `/boost`, `/swarm`, `/teamwork`, `/grill-me`, `/learn`, etc.) and `SKILL.md` skill 100% unmodified to `agy acp`.
  - Non-chat subcommands (`agy --version`, `agy usage`, `agy mcp`, `agy plugin`, `agy update`, `agy -p "..."`) and external terminals pass straight through to the real `agy` binary.

---

## Requirements

- **Tern** `>= 0.9.40`
- **Google Antigravity CLI (`agy`)** installed and signed in (`agy --version`)
- **Go** `>= 1.26` (used by `host.luau` to automatically compile `tagy` into Tern's plugin data directory on install or update)

---

## Installation

### Install from GitHub

```sh
tern plugin install github.com/XYZ1024-alt/tern-agy
```

To update an existing installation to the latest commit:

```sh
tern plugin install github.com/XYZ1024-alt/tern-agy --force
tern plugin reload agy
```

### Local Development (`link`)

```sh
git clone https://github.com/XYZ1024-alt/tern-agy.git
cd tern-agy
tern plugin link .
tern plugin reload
```

On load, `host.luau` asynchronously compiles `bin/tagy` and a Tern-scoped `shims/agy` binary inside `<tern-plugin-data>/agy/` without modifying system `PATH`, shell profiles, or your original `agy` installation.

---

## Usage

Open any **Tern terminal pane** and run:

```sh
agy
```

- Running `agy` (or `agy -c`, `agy --resume <id>`, `agy --model <name>`) inside Tern launches the native TSP chat surface in place.
- Pass `agy --plain` inside Tern (or run `agy` in any external terminal) to use the standard `agy` TUI.
- Command Palette actions are registered under **Antigravity**:
  - `Antigravity: New Chat`
  - `Antigravity: Split Chat`
  - `Antigravity: Resume Last Chat`
  - `Antigravity: Resume Chat…`
  - `Antigravity: Rebuild Binary`

### Keyboard Shortcuts

| Shortcut | Action |
| --- | --- |
| `Enter` | Send message (queues while a turn is running) |
| `Alt+M` | Interrupt active turn and send immediately (or promote first queued prompt) |
| `Up` / `Down` (`Ctrl+P` / `Ctrl+N`) | Cycle global sent prompt history across workspaces and resumed conversations (`Left`/`Right` or edit to move lines within a recalled multi-line prompt) |
| `Shift+Enter` / `Alt+Enter` | Insert newline |
| `Ctrl+V` / `Alt+V` | Paste text, workspace `@file` paths, copied image files, or clipboard screenshots |
| `Backspace` (when empty) | Remove the last attached image in composer |
| `Shift+Tab` | Cycle live ACP Agent Modes (`Auto` → `Accept edits` → `Plan` → `Default`) |
| `Tab` / `Up` / `Down` | Navigate and accept `/` command or `@file` autocomplete candidates |
| `Ctrl+O` | Expand or collapse all reasoning traces, plans, and tool outputs |
| `Alt+S` | Toggle the full-screen Swarm Workspace (`Overview` · `Board` · `Agents`) |
| `Alt+X` | Hide or restore the Swarm status bar above the composer |
| `!<command>` | Run a local shell command in the active workspace without an LLM turn |
| `?` (when empty) | Toggle concise non-modal shortcuts & local commands hint |
| `y` / `a` / `n` | Allow once, Always allow, or Deny an active in-place `ToolAsk` approval |
| `Esc` / `Ctrl+C` | Interrupt active turn/command, dismiss picker/elicitation, or `Ctrl+C` twice to exit |

### Slash Commands

#### Client Slash Commands (handled natively by `tagy`)

| Command | Description |
| --- | --- |
| `/model [name]` | Open the root `ui.Picker` (or switch directly) to select a live ACP model |
| `/effort [level]` | Open the root `ui.Picker` (or switch directly) for the active model's thinking level |
| `/mode [mode]` | Open the root `ui.Picker` (or switch directly) for the active session's execution mode |
| `/usage` (`/quota`) | Fetch real-time account quota buckets (`agy usage --json`) as an inline `ui.Meter` card |
| `/context` | Render an inline session context window, model, mode, and workspace summary card |
| `/resume [id]` | Browse and load saved `agy` conversations via root `ui.Picker` |
| `/continue` | Load the most recently updated conversation for the active workspace |
| `/fork` | Branch the active conversation into a new session ID |
| `/rename <title>` | Rename the active conversation (persisted across restarts & shown in `/resume`) and terminal tab title |
| `/add-dir <path>` | Grant the active session access to an additional workspace root (syncs live ACP `additionalDirectories` & `@file` indexing) |
| `/diff [args]` | Render workspace `git diff` hunks inline (`--staged`, `--unstaged`, refs/paths) with `All` / `Staged` / `Unstaged` tabs & `Refresh` |
| `/swarm board` · `overview` · `agents` | Open the live Swarm Workspace (`Alt+S`) directly to Board, Overview, or Agents |
| `/skills [reload]` | Browse loaded `SKILL.md` & session skills in root `ui.Picker` (or rescan disk on `reload`) |
| `/mcp [subcmd]` | List or manage configured MCP servers (`agy mcp`) inline with per-server `Enable`/`Disable` & `Refresh` |
| `/plugin [subcmd]` | List or manage installed plugins (`agy plugin`) inline with per-plugin `Enable`/`Disable` & `Refresh` |
| `/agents` | List configured custom agents (`agy agents`) inline |
| `/tasks` | Open the Background Tasks inspector to monitor background shell tasks, timers, workflows, and live logs |
| `/new` · `/clear` | Start a fresh session while preserving active model, effort, and mode preferences |
| `/copy [n]` · `/paste` | Copy the latest (or *n*-th) assistant reply, or paste clipboard media/files/text |
| `/export [file]` | Export the current conversation transcript to a Markdown file |
| `/login` · `/logout` | Open the ACP authentication picker (`agy acp --login` / auth methods) or sign out via ACP `logout` |
| `/exit` (`/quit`) | Close the chat surface cleanly (`session/close`) and return to the shell |

#### Native `agy acp` Commands & Skills (100% passthrough)

Every other `/...` command passes unmodified to `agy acp`, including `/plan`, `/compact`, `/goal`, `/boost`, `/swarm`, `/teamwork`, `/grill-me`, `/learn`, `/browser`, `/schedule`, and all workspace, global, plugin, and built-in `SKILL.md` skills.

---

## Architecture

```text
tern-agy/
├── plugin.toml              # Tern plugin manifest (schema = 1, id = "agy")
├── host.luau                # Async background Go builder & Tern-only PATH shim manager
├── window.luau              # Command Palette actions & non-intrusive build status indicator
├── styles.css               # Scoped surface styles (`data-surface='tagy.chat'`)
├── cmd/tagy/                # CLI entrypoint, TSP detection, and transparent `agy` passthrough
└── internal/
    ├── acp/                 # Concurrent JSON-RPC 2.0 stdio client, local state persistence, lossless settings.json sync & diff engine
    ├── pathutil/            # Cross-platform binary discovery, path normalization & per-command ProcessTree isolation
    └── ui/                  # Modular native TSP frontend:
        ├── app.go           #   App lifecycle, RunTSP loop, immediate async warmup & focus restoration
        ├── session_sync.go  #   Live ACP SessionState catalog, auth recovery, additionalDirectories & settings persistence
        ├── turn.go          #   Prompt execution, queue, multi-image ACP stream updates & in-place ToolAsk permissions
        ├── input_router.go  #   Keyboard routing across ToolAsk, Questions, Picker, autocomplete & Composer
        ├── commands.go      #   Client slash command router, /fork, /continue, /rename, /add-dir, /copy & /export
        ├── commands_agy.go  #   Interactive inline cards (/usage meters, /context, /diff [args], /mcp, /plugin, /skills)
        ├── shell_bang.go    #   Local `!<cmd>` workspace shell runner with process-tree cleanup
        ├── attachments.go   #   Clipboard paste, Session.Blob thumbnails, zoom/annotate & multimodal blocks
        ├── view_transcript.go # Main region renderer (ui.Trace, ui.Tool, ui.Diff, ui.Agent, welcome lockup)
        ├── view_dock.go     #   Dock & Layer renderer (ui.Checklist, queue, working strip, omp.editor)
        ├── picker.go        #   Root Layer ui.Picker for /model, /effort, /mode & /resume
        ├── swarm_store.go   #   Incremental Swarm disk sync (swarm/members/board/plan) & worker transcript tailing
        ├── swarm_view.go    #   Agy-grade Swarm Dock strip & full-screen Overview / Board / Agents workspace
        ├── swarm_keys.go    #   Swarm Workspace keyboard navigation, inline search & Quick Reply controller
        ├── elicitation.go   #   Unwrapped Dock ui.Questions & prompt row for ACP elicitations
        ├── completion.go    #   Anchored `/` command, SKILL.md & `@file` autocomplete
        ├── composer.go      #   UTF-16 multi-line buffer, undo/redo, history & token decorations
        ├── activity.go      #   OSC 7501 tab activity & attention reporting
        └── logo.go          #   Crisp vector rainbow pixel-art `A` SVG
```

### Verification

```sh
gofmt -w .
go vet ./...
go test -count=1 -race ./...
```

---

## License

[MIT](LICENSE)
