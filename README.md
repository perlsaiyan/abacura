<p align="center">
  <img src="assets/abacura-banner.png" alt="Abacura — Modern Terminal MUD Client" width="100%">
</p>

# Abacura

**Abacura** (named after *Farancia abacura*, the mud snake) is a modern, high-performance terminal MUD client built in **Go** ([`abacura-go/`](abacura-go/)).

> **Note on Legacy Python Version:** The original Python / Textual implementation (`abacura-core` and `abacura-kallisti`) has been retired and removed from `main`. If you need the older Python version for any reason, check out the [`legacy-python`](../../tree/legacy-python) tag (`git checkout legacy-python`, commit `66f93e5`). All active development lives in **`abacura-go/`**.

---

## Highlights (`abacura-go`)

- **Fast Bubble Tea v2 TUI & Client-Server Daemon Mode:**
  - Run standalone or split into a persistent headless background daemon (`abacura daemon`) with an attachable native TUI (`abacura attach`) over a local Unix domain socket (`~/.local/share/abacura/abacura.sock`) — no `herdr`/tmux required, multiple simultaneous TUI clients supported, native Kitty/Sixel map graphics, and clean `Ctrl+Q` detach without dropping MUD sessions.
  - Multi-session tabs (`Ctrl+PgUp`/`Ctrl+PgDn`, `Shift+Tab`, `Ctrl+1..9`, clickable tabs), resizable sidebars & F4 Comms panel, in-TUI Settings modal (`F9` / `#setup`), and 8 built-in color themes (`#theme`, Catppuccin Mocha default with native OSC 10/11 background).
- **Atlas Mapping & Graphical Minimap:**
  - Shared SQLite-backed world graph (`~/.local/share/abacura/abacura.db`) with instant A*/Dijkstra pathfinding (`#travel`, `#goto`, `#wildloc`, `#wildgoto <E> <N>`, `atlas.find_path`).
  - Crisp pixel-art Kitty Graphics / Sixel / Unicode halfblock tiles in both the sidebar and full-screen Big Map (`F8`) with zoom (`+`/`-`), seamless Wilderness biome blending, persistent async Wilderness radar terrain cache, and click-to-pathfind.
  - **Virtual-VNUM & ASCII Minimap-Fingerprinted Mapper** for special no-VNUM (`?`) zones (e.g., Catalaunia), with `scan` neighbor pre-mapping and automatic re-localization after restarts.
- **Built-in Latency & Performance Profiler (`#perf` + `get_perf` MCP tool):**
  - Separates MUD server/network latency (Idle RTT vs Queued RTT & server `QUEUE` depth) from client-side task queue wait times, Lua trigger/ticker/lock-wait timings, and TUI/map render timings.
- **Sandboxed Lua Automation (`~/.config/abacura/scripts/`):**
  - Auto-loaded & hot-reloaded via `fsnotify` on save — keep personal player automation cleanly outside the core repo.
  - Triggers, aliases, commands, timers (`every`/`after`), priority task queues (`priority`/`heal`/`combat`/`move`/`nco`/`any`), character-scoped SQLite KV (`state.char_get`/`char_set`), and MUD telemetry (`char.*`, `room.*`, `atlas.*`, `session.gmcp`/`msdp`/`items`).
- **MUD-Agnostic Core + Legends of Kallisti Adapter:**
  - Full Telnet (GMCP, MSDP, MCCP2, NAWS, SGA/EOR/GA, TLS), secret-safe auto-login (`password_env` / `password_cmd`), in-session `#switch` character switcher, dual-queue tracking, and merged `Char.Items` durability telemetry.
- **Native AI Copilot & Local MCP Server for Agents:**
  - Built-in Streamable HTTP MCP server (`http://127.0.0.1:7331/mcp`) plus stdio bridge (`abacura mcp-bridge`) so external AI coding agents (Antigravity, Claude Code, Cursor, etc.) can inspect live MUD state, search FTS5 logs, compute Atlas paths, and optionally drive sessions under strict per-session autonomy & rate-limit guardrails.

---

## Building & Running (`abacura-go`)

### Requirements
- **Go 1.24+** (pure Go SQLite via `modernc.org/sqlite` — no CGo required)
- A modern terminal with truecolor (Kitty, Ghostty, WezTerm, Alacritty, iTerm2, Foot, etc.; Kitty/Ghostty/WezTerm enable crisp pixel-art map tiles automatically)

### Build from Source

```bash
cd abacura-go
go build -o bin/abacura ./cmd/abacura
```

Install Linux app icons & `.desktop` launcher (icons for Linux PNG, Windows `.ico`, macOS `.icns`, and Discord/web avatar live in [`assets/icons/`](assets/icons/)):

```bash
./abacura-go/scripts/install-desktop.sh
```

Run the test suite (with race detector):

```bash
cd abacura-go
go test -race ./...
```

### Quick Start

```bash
# Launch Abacura and open the F9 Setup modal to add sessions interactively:
./abacura-go/bin/abacura

# Auto-connect a configured session with the local MCP server enabled:
./abacura-go/bin/abacura --mcp --start mychar

# Auto-connect all sessions marked auto_connect = true:
./abacura-go/bin/abacura --start-all

# Client-server daemon mode (keeps MUD sessions + Lua + MCP alive in the background):
./abacura-go/bin/abacura daemon --start-all --mcp
./abacura-go/bin/abacura attach        # Attach native TUI (Ctrl+Q detaches cleanly!)
./abacura-go/bin/abacura status        # Inspect running daemon & sessions
./abacura-go/bin/abacura stop          # Gracefully shut down daemon
```

#### CLI Flags & Subcommands

| Flag / Subcommand | Description |
|---|---|
| `abacura daemon [flags]` | Run persistent headless daemon (MUD sessions, Lua, Atlas, MCP) on Unix socket |
| `abacura attach [--socket]` | Attach native Bubble Tea v2 TUI to the running daemon (`Ctrl+Q` detaches) |
| `abacura status [--socket]` | Print running daemon PID, uptime, MCP URL, attached clients & session summary |
| `abacura stop [--socket]` | Gracefully shut down the running daemon |
| `--config <path>` | Path to `config.toml` (default: `~/.config/abacura/config.toml`) |
| `--start <s1,s2>` | Comma-separated session names to connect on startup |
| `--start-all` | Connect all sessions with `auto_connect = true` |
| `--mcp` | Enable the local Streamable HTTP MCP server |
| `--mcp-addr <host:port>` | Override MCP bind address (default `127.0.0.1:7331`) |
| `--version` | Print version and exit |
| `abacura update [--check]` | Check for or self-update Abacura to the latest GitHub Release (SHA-256 verified, Windows/Linux/macOS) |
| `abacura import ...` | Import legacy Python Abacura SQLite maps/data into Go Atlas |
| `abacura mcp-bridge` | Stdio-to-HTTP MCP bridge for stdio-only MCP clients |

### Configuration

Copy [`abacura-go/config.example.toml`](abacura-go/config.example.toml) to `~/.config/abacura/config.toml`, or press **`F9`** (or type `#setup`) inside Abacura to create and edit sessions, themes, and AI/MCP settings without hand-editing TOML.

Secrets (MUD passwords, LLM API keys) can be stored in `~/.config/abacura/.env` (automatically loaded on startup) and referenced via `password_env = "MUD_PASSWORD"` — passwords are sent via `SendSecret` and are never echoed or logged.

---

## Keybindings & Core Commands

| Key / Command | Action |
|---|---|
| `F2` / `F3` | Toggle left / right sidebar |
| `F5` | Toggle AI Copilot panel |
| `F6` | Toggle split-pane view |
| `F8` | Toggle full-screen Big Map (`+`/`-` zoom, click room to pathfind) |
| `F9` / `#setup` | Open interactive Settings & Session Manager |
| `Ctrl+PgUp` / `Ctrl+PgDn`, `Shift+Tab`, `Ctrl+1..9` | Switch active session tab |
| `Ctrl+X` | Emergency AI Kill Switch (immediately forces session to `read-only`) |
| `#theme [name]` | Live-switch color theme (`mocha`, `macchiato`, `frappe`, `tokyo`, `gruvbox`, `nord`, `rose-pine`, `terminal`) |
| `#connect <name>` | Connect a configured session |
| `#switch [<char>\|list\|menu]` | In-session Kallisti account character switcher |
| `#perf [lua\|queues\|tui\|mud\|reset]` | Show client vs MUD latency, queue wait, Lua & TUI render timings |
| `#update [check\|install]` | Check for or install the latest Abacura release in-place (SHA-256 verified) |
| `#wildloc` / `#wildgoto <E> <N>\|outpost\|cr\|stop` | Share Wilderness coordinates & A* route avoiding impassable terrain |
| `#ai mode <read-only\|confirm\|autonomous>` | Change live AI / MCP autonomy policy for the current session |
| `#help` | List all built-in and Lua-registered commands |

---

## MCP Server Documentation (For AI Agents)

Abacura includes a built-in **Streamable HTTP MCP server** bound to loopback (`http://127.0.0.1:7331/mcp`) so external AI agents can read live telemetry, inspect logs, query Atlas pathfinding, and (when explicitly permitted) send or queue MUD commands.

**Self-Discoverable Agent Onboarding:** You can simply point any AI agent at `http://127.0.0.1:7331/mcp` (or `GET http://127.0.0.1:7331/docs`) — Abacura embeds its complete MCP interaction & Lua 5.1 scripting reference directly in the binary via:
- MCP `initialize` `instructions`
- MCP Resources: `abacura://docs/guide`, `abacura://docs/mcp`, `abacura://docs/lua`
- MCP Tool: `get_guide({"topic": "all" | "mcp" | "lua"})`
- Plain HTTP Markdown endpoints: `GET /`, `GET /docs`, `GET /docs/mcp`, `GET /docs/lua`

### 1. Enable MCP in Abacura

Either start with `--mcp`, or enable permanently in `~/.config/abacura/config.toml`:

```toml
[mcp]
enabled = true
bind_addr = "127.0.0.1:7331"
auth_token = "" # optional bearer token for Authorization: Bearer <token>
```

### 2. Configure Your AI Agent

#### Antigravity (`~/.gemini/config/mcp_config.json`) — Streamable HTTP

```json
{
  "mcpServers": {
    "abacura": {
      "url": "http://127.0.0.1:7331/mcp"
    }
  }
}
```

#### Claude Code / Streamable HTTP Clients

```bash
claude mcp add --transport http abacura http://127.0.0.1:7331/mcp
```

#### Stdio-Only MCP Clients (via `mcp-bridge`)

```json
{
  "mcpServers": {
    "abacura": {
      "command": "/path/to/abacura-go/bin/abacura",
      "args": ["mcp-bridge", "--url", "http://127.0.0.1:7331/mcp"]
    }
  }
}
```

### 3. Autonomy Modes & Safety Guardrails

Command execution through MCP (`send_command`, `queue_command`) is governed by the **same per-session autonomy policy** as the built-in AI Copilot:

| Mode | Read Tools (`list_sessions`, `get_*`, `search_logs`, `find_path`) | Write Tools (`send_command`, `queue_command`) |
|---|---|---|
| `read-only` *(default)* | Allowed | **Blocked** |
| `confirm` | Allowed | Queued for explicit `#ai approve` / `#ai deny` in the TUI |
| `autonomous` | Allowed | Allowed (subject to `rate_limit_per_sec` & `blocked_commands`) |

- Change mode live anytime with `#ai mode <read-only|confirm|autonomous>` or press **`Ctrl+X`** to instantly kill-switch back to `read-only`.
- Set `autonomy = "autonomous"` and `rate_limit_per_sec = 5.0` under `[sessions.<name>]` in `config.toml` to persist permissions for a session.
- Destructive commands in `blocked_commands` (e.g., `["delete", "quit"]`) are always denied.

### 4. Available MCP Tools

| Tool | Arguments | Description |
|---|---|---|
| `list_sessions` | `{}` | List all active MUD sessions with connection status, room, HP, combat flag, and autonomy mode |
| `get_session_state` | `{"session": "<name>"}` | Full live vitals (HP/MP/SP, XP/TNL, Gold, Room, Area, Combat target/%, Wilderness flag) |
| `get_recent_logs` | `{"session": "<name>", "limit": 40}` | Most recent output lines from a session (up to 80) |
| `search_logs` | `{"session": "<name>", "query": "<fts5>", "limit": 25}` | Full-text SQLite FTS5 search over historical session logs |
| `get_gmcp` | `{"session": "<name>", "package": "Char.Group"}` | Live GMCP package payload (omit `package` to list all received packages) |
| `get_items` | `{"session": "<name>", "location": "worn"}` | Merged GMCP `Char.Items` for a location (default `"worn"`), including item condition/durability |
| `find_path` | `{"session": "<name>", "destination": "<vnum\|bookmark>"}` | Shortest Atlas path from the session's current room to a vnum or named location bookmark |
| `send_command` | `{"session": "<name>", "command": "<cmd>"}` | Execute a MUD or `#client` command (enforces autonomy policy, rate limit, and denylist) |
| `queue_command` | `{"session": "<name>", "command": "<cmd>", "queue": "nco"}` | Enqueue a prioritized task (`priority`, `heal`, `combat`, `move`, `nco`, `any`) |

---

## Personal Lua Scripts

Drop `.lua` files into `~/.config/abacura/scripts/` (outside this repository) to build personal automation. Files load alphabetically and hot-reload automatically when saved; prefix a filename with `_` (e.g., `_mychar.lua`) to keep it opt-in via `scripts = [...]` in a specific `[sessions.<name>]` block.

- **Full Lua Scripting & AI Agent Guide:** See [`docs/LUA_SCRIPTING.md`](docs/LUA_SCRIPTING.md) for the complete API reference (`on_action`, `on_event`, `on_command`, `queue.*`, `state.*`, `atlas.*`, `ui.panel`, Kallisti `char.*`/`room.*`/`wilderness.*`, hot-reload patterns, and examples).
- For additional configuration examples, see [`abacura-go/config.example.toml`](abacura-go/config.example.toml).

---

## Legacy Python Client

The original Python / Textual client (`abacura-core` and `abacura-kallisti`) has been retired and removed from `main`. If you need it for historical reference or legacy tooling, check out the preserved tag:

```bash
git checkout legacy-python   # last commit containing the Python code (66f93e5)
```

Existing legacy SQLite maps can still be migrated directly into Go Atlas using `abacura import`. New users should build and run **`abacura-go/`**.

## License

[MIT](https://choosealicense.com/licenses/mit/)
