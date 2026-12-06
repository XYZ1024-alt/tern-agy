# `tern-agy` (`tagy`)

Native [Google Antigravity (`agy`)](https://antigravity.google) chat plugin and Tern Surface Protocol (TSP) frontend for [Stencil Tern](https://stencil.so).

`tern-agy` brings Tern's native `omp` chat experience to your installed `agy` CLI — seated glass composer, pixel-art rainbow `A` welcome lockup, top-edge context window meter, inline image thumbnails with zoom & annotation, live `/swarm` board, structured interview modals, streaming Markdown, folding reasoning traces, and unified file diffs — while keeping 100% of your native `agy` OAuth credentials, `~/.gemini/antigravity-cli/settings.json` defaults, MCP servers, plugins, and custom `SKILL.md` skills untouched.

![tern-agy native chat surface with inline diff and command cards in Tern](docs/preview.png)

<details>
<summary>More screenshots (Welcome Screen &amp; /swarm board)</summary>

![Antigravity welcome view with floating glass composer](docs/welcome.png)

![Live 3-pane /swarm board inside Tern](docs/swarm-board.png)

</details>

---

## Highlights

- **1:1 `omp` Look & Feel in Tern**: Centered floating glass composer (`omp.editor`), rainbow pixel-art `A` welcome card, top-edge context meter (`omp.composer.context`) with clickable `/context` token breakdown, collapsible tool cards with `Copy` actions and unified diffs, and native `OSC 7501` tab status / attention badges.
- **Native `Ctrl+V` Image & Clipboard Workflow**:
  - Paste screenshots (`Win+Shift+S`, Snipaste, browser *Copy image*), copied image files from Explorer/Finder/chat apps, workspace files (`@path`), or plain text directly with `Ctrl+V`.
  - Renders 68×68 rounded thumbnails inside the composer (`omp.composer.chips`) with full-screen Tern `zoom` on click, right-click `Annotate` canvas support (draw, highlight, crop, redact in place), hover `×` or `Backspace` removal, and `omp.user.images` previews in sent and resumed turns.
- **Multi-Agent Orchestration (`/swarm`, `/teamwork`, `/boost`, `/grill-me`)**:
  - Compact collapsible Swarm dock bar (`Alt+X` hides/restores) plus a full-height 3-pane `/swarm board` (`Alt+S`) featuring live Roster, Board Feed, and `Overview` thread plan views.
  - `@worker` autocomplete, subagent transcript jumping via `/agents` (`Alt+B` returns to parent), `/artifact` (`Ctrl+R`) Markdown plan reviewer, and native `ui.Questions` forms for ACP `elicitation` interviews.
- **Zero-Interference Native `agy` Fidelity**:
  - Talks to `agy acp` over stdio without injecting custom system prompts or altering built-in tools and permissions.
  - Bi-directionally syncs your chosen default model, thinking level (`low` / `medium` / `high` / `xhigh`), and agent mode (`auto` / `accept-edits` / `plan` / `default`) with `~/.gemini/antigravity-cli/settings.json`.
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
- Command Palette actions are also registered under **Antigravity**:
  - `Antigravity: New Chat`
  - `Antigravity: Split Chat`
  - `Antigravity: Resume Last Chat`
  - `Antigravity: Rebuild Binary`

### Keyboard Shortcuts

| Shortcut | Action |
| --- | --- |
| `Enter` | Send message (queues while a turn is running) |
| `Shift+Enter` / `Alt+Enter` | Insert newline |
| `Ctrl+V` | Paste text, workspace `@file` paths, copied image files, or clipboard screenshots |
| `Backspace` (when empty) | Remove the last attached image in composer |
| `Shift+Tab` | Cycle Agent Mode (`Auto` → `Accept edits` → `Plan` → `Default`) |
| `Alt+S` | Toggle the live 3-pane `/swarm board` |
| `Alt+X` | Hide or restore the Swarm status bar above the composer |
| `Alt+B` | Return to parent session when inspecting a subagent transcript |
| `Ctrl+R` | Open the `/artifact` plan & draft reviewer |
| `Ctrl+O` | Expand or collapse all reasoning traces & tool outputs |
| `!<command>` | Run a local shell command in the active workspace without an LLM turn |
| `?` (when empty) | Open shortcuts & slash commands reference |
| `Esc` / `Ctrl+C` | Interrupt active turn/command, dismiss modal, or `Ctrl+C` twice to exit |

### Slash Commands

| Command | Description |
| --- | --- |
| `/model [name]` | Switch reasoning model (persisted across restarts) |
| `/effort [level]` | Switch thinking effort (`low`, `medium`, `high`, `xhigh`) |
| `/mode [mode]` | Switch execution mode (`auto`, `accept-edits`, `plan`, `default`) |
| `/config` | Open unified configuration menu |
| `/context` | Inspect live Context Window token usage and trigger `/compact` |
| `/usage` | View account model quota buckets |
| `/compact [note]` | Compact conversation history to free context window space |
| `/plan [task]` | Explore codebase and draft a reviewable implementation plan |
| `/goal <objective>` | Run autonomously until the objective is verified complete |
| `/boost <task>` | Launch the Boost deep-reasoning orchestrator |
| `/swarm <task>` | Run parallel agents collaborating on a shared message board |
| `/swarm board` | Open the live 3-pane Swarm Board (`Board` & `Overview` tabs) |
| `/teamwork <task>` | Coordinate multi-milestone autonomous agent teams |
| `/grill-me [task]` | Interactive scoping interview via native question cards |
| `/artifact` | Review session implementation plans and Teamwork drafts |
| `/agents` | List custom agents and jump into active subagent transcripts |
| `/skills [reload]` | Browse or reload local, global, plugin, and built-in `SKILL.md` skills |
| `/mcp` · `/plugin` | Inspect configured MCP servers and Antigravity plugins |
| `/resume` · `/continue` · `/fork` | Load a saved session, continue the latest session, or fork the current thread |
| `/rename <title>` | Rename the active conversation |
| `/diff` · `/copy` · `/paste` | View git diff, copy the last assistant reply, or force-paste clipboard image |
| `/new` · `/clear` · `/exit` | Start a fresh session (preserving active model) or close chat |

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
    ├── acp/                 # Concurrent JSON-RPC 2.0 stdio client for `agy acp` & unified diff engine
    ├── pathutil/            # Cross-platform binary discovery & workspace path normalization
    └── ui/                  # TSP state machine, `omp`-styled view renderer, Win32 clipboard, Swarm & modals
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
