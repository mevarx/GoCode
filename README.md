<div align="center">

# Perrin

**An AI agent harness built around Go.**

[![CI](https://github.com/mevarx/Perrin/actions/workflows/ci.yml/badge.svg)](https://github.com/mevarx/Perrin/actions/workflows/ci.yml)
[![Go Report Card](https://goreportcard.com/badge/github.com/mevarx/Perrin)](https://goreportcard.com/report/github.com/mevarx/Perrin)
[![Release](https://img.shields.io/github/v/release/mevarx/Perrin)](https://github.com/mevarx/Perrin/releases)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](https://opensource.org/licenses/MIT)

[Install](#install) · [Quickstart](#quickstart) · [Capabilities](#capabilities) · [Commands & Keys](#commands--keys) · [Configuration](#configuration) · [Docs](#docs)

</div>

<p align="center">
  <img src="assets/tui-showcase.png" alt="Perrin TUI — OLED Mono theme, Pixel Cat companion, live telemetry sidebar, and framed composer" width="880">
</p>

Perrin is a single-binary Go AI agent harness for orchestrating tools, multi-provider subagents, MCP servers, lifecycle hooks, and local or cloud models from one terminal runtime.

---

## Install

```bash
npm install -g perrin-cli
```

<details>
<summary>npx, Go toolchain, and source builds</summary>

```bash
# One-shot without global install
npx perrin-cli
bunx perrin-cli

# Go toolchain (Go 1.26.11+)
go install github.com/mevarx/Perrin/cmd/perrin@latest

# From source
git clone https://github.com/mevarx/Perrin.git
cd Perrin
go build -o perrin ./cmd/perrin/
```

Pre-built binaries for Linux, macOS, and Windows (`amd64` / `arm64`) are attached to [GitHub Releases](https://github.com/mevarx/Perrin/releases).

</details>

---

## Quickstart

```bash
perrin
```

Perrin starts immediately without blocking on network probes. Inside the TUI:

1. Run `/provider` to pick a provider, enter an API key or env var, run a live ping test, and choose a model (`Tab` locks default provider, `Ctrl+D` saves default model).
2. Or launch directly with flags or environment variables:

```bash
export GEMINI_API_KEY="your-key"
perrin --provider gemini

# Local model via Ollama
ollama serve
perrin --provider ollama
```

---

## Capabilities

- **23 built-in providers + custom endpoints**: Ollama, OpenAI, Anthropic, Gemini, GitHub Copilot, xAI, Mistral, Mistral Vibe, MiniMax, DeepSeek, Groq, OpenRouter, Together, Fireworks, Cerebras, Zhipu, NVIDIA NIM, OpenCode Go, Command Code, Qwen, Kimi, Hermes Agent, and OmniRoute, plus `perrin provider add` for any OpenAI-compatible or `llama.cpp` server.
- **Multi-provider orchestration (`/orchestrate`)**: run planning on one provider/model and dispatch single or parallel worker subagents (`delegate_subagent`, `delegate_parallel`) onto another, with a live `Ctrl+A` read-only subagent inspector.
- **Built-in tools + MCP**: `file_read`, `code_search`, `plan`, `scratchpad`, `file_write`, `file_patch`, `shell_exec`, plus any `stdio` MCP server via `perrin mcp add`.
- **Go semantic tools**: with `gopls` on PATH, `go_symbol` finds definitions and references, and `go_rename` can rename a symbol across files with a reviewable diff. [Setup and workspace requirements](docs/architecture.md#go-semantic-tools).
- **Approval-gated & workspace-confined**: `normal` prompts before writes/shell execution; `yolo` (`--yolo`) auto-approves safe calls and refuses dangerous ones. Path traversal/symlink/hardlink checks, `.perrinignore`, unconditional deny-list, secret redaction, and child env scrubbing stay active in every mode.
- **Self-managing context & SQLite sessions**: anchored automatic compaction, mid-turn steering (`Enter` while streaming), queued turns, and per-workspace SQLite session resume (`perrin session export` to Markdown/JSON).
- **Terminal UI, plain REPL, and headless JSONL**: Bubble Tea v2 TUI with `oled-mono` pure-black default + 7 built-in/custom themes (`/theme`), live `/` command completion, `@file` mentions, telemetry sidebar (`tok/s`, RAM, battery, git, quota), `--tui=false`, and `--headless`.
- **Lifecycle hooks**: 13 Claude Code-compatible hook events (`PreToolUse`, `PostToolUse`, `TurnEnd`, `PreCompact`, etc.) over stdin/stdout JSON.

---

## Commands & Keys

### CLI

| Command | Purpose |
| :-- | :-- |
| `perrin` | Launch TUI and resume last workspace session |
| `perrin --new` | Start a fresh session |
| `perrin --provider <p> --model <m>` | Override provider and model for this run |
| `perrin --yolo` | Auto-approve safe calls; refuse dangerous calls |
| `perrin --tui=false` | Plain terminal REPL |
| `perrin --headless [--policy file] [--headless-turn-timeout d] [--headless-edit]` | JSONL protocol on stdin/stdout with optional policy, turn budget, and edit focus |
| `perrin doctor` | Check provider reachability and config permissions |
| `perrin provider add\|list\|remove` | Manage custom OpenAI-compatible endpoints |
| `perrin mcp add\|list\|remove` | Manage stdio MCP servers |
| `perrin session export [id]` | Export transcript to Markdown or JSON |
| `perrin auth copilot --client-id <id>` | GitHub Copilot OAuth device flow |
| `perrin logs [-n 50] [-f]` | View or tail application logs |

### In-Session Slash Commands

| Command | Purpose |
| :-- | :-- |
| `/provider`, `/providers` | Interactive provider setup, ping test, and mid-session switch |
| `/model [id]` | Show or switch active model (after provider setup) |
| `/orchestrate` (`/orch`) | Configure multi-provider orchestrator & subagent workers |
| `/worker [list\|show ID\|history ID\|steer ID GUIDANCE\|cancel ID\|resume ID\|accept ID\|reject ID]` | Inspect worker history, steer or cancel attempts, resume tasks, and review patches |
| `/recover [retry ID]` | Review interrupted operations and authorize a new attempt |
| `/theme [name]` | Open live theme picker or apply a theme |
| `/sessions [id]`, `/new` | Browse/resume saved sessions or start fresh |
| `/fork [message_id]`, `/fork points` | Create a saved branch at a reply or list available fork points |
| `/compact`, `/stats` | Summarize earlier turns or inspect token usage |
| `/clear`, `/cls`, `/reset` | Clear screen + history, screen only, or history only |
| `/commit [msg]` | Commit modified files with an `Assisted-by:` trailer |
| `/help`, `/exit` | Open inline command popup or quit |

### Keybindings

| Key | Action |
| :-- | :-- |
| `/` / `@` | Live slash-command completion / fuzzy workspace `@file` attach |
| `Ctrl+P` (`Ctrl+K`) | Command palette |
| `Ctrl+L` / `Ctrl+T` | Model picker / Theme picker (`Ctrl+E` palette editor) |
| `Ctrl+A` | Toggle / inspect multi-provider subagents |
| `Ctrl+/` (`F1`) | Open keyboard shortcuts modal |
| `Tab` / `h` `l` | Complete command or cycle focus (`composer` ↔ `chat` ↔ `sidebar`) |
| `Shift+↑` `Shift+↓`, `Space`, `c`/`y` | Select transcript item, expand/collapse, copy |
| `Enter` / `Esc` / `Ctrl+C` | Send or queue steering / stop turn / cancel (press twice to quit) |

---

## Configuration

Config lives at `~/.config/perrin/config.toml` (Linux/macOS) or `%APPDATA%\perrin\config.toml` (Windows). Only changed keys are needed:

```toml
[provider]
default = "gemini"
# default_locked = true

[provider.gemini]
api_key_env = "GEMINI_API_KEY"
default_model = "gemini-3.5-flash"

[permissions]
mode = "normal"                             # normal | yolo
auto_approve = ["file_read", "code_search"]
deny = []

[context]
auto_compact = true
keep_recent_tokens = 20000

[tui]
active_theme = "oled-mono"
motion = "auto"                             # auto | reduced | off
```

Project context is loaded from `AGENTS.md`, `.perrin/AGENTS.md`, or `docs/AGENTS.md` (and global rules from `~/.config/perrin/CONTEXT.md`), with `.perrinignore` (falling back to `.gitignore`) hiding sensitive paths from file tools.

---

## Docs

- [Providers & Setup](docs/providers.md) — all 23 built-in providers, Copilot OAuth, custom endpoints, Ollama, llama.cpp
- [Configuration](docs/configuration.md) — complete TOML schema, CLI flags, env vars, platform paths
- [Architecture](docs/architecture.md) — engine loop, orchestration, pubsub bus, compaction, TUI internals
- [Hooks](docs/hooks.md) — 13 lifecycle events, stdin/stdout JSON wire, exit codes, security invariants
- [Themes](docs/themes.md) — 8 built-in themes, 56-token palette, user JSON themes, `Ctrl+E` editor
- [Security](docs/SECURITY.md) — threat model, path confinement, secret redaction, dependency posture
- [Harness Benchmarks](docs/harness-benchmarks.md) — offline eval suite (`make eval`) and [live benchmarks](benchmarks/live/README.md)

---

## Development & License

```bash
go build ./...
go vet ./...
go test ./...
make eval
```

Contributions welcome — see [CONTRIBUTING.md](CONTRIBUTING.md) and [CHANGES.md](CHANGES.md). MIT licensed ([LICENSE](LICENSE)).
