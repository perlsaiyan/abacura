# Abacura MCP Agent Guide

You are connected to **Abacura Go**'s local loopback MCP server (default `http://127.0.0.1:7331`).
This server exposes live multi-session MUD telemetry, SQLite FTS5 log search, Atlas world-graph pathfinding, performance profiling, guardrail-protected command dispatch, and built-in Lua scripting documentation.

---

## 1. Endpoints on This Port

| Endpoint | Method | Description |
|---|---|---|
| `/mcp` | `POST` | Streamable HTTP MCP JSON-RPC (`2025-03-26`) |
| `/` or `/docs` | `GET` | Full combined Agent Guide (MCP + Lua Scripting, Markdown) |
| `/docs/mcp` | `GET` | This MCP Interaction & Guardrails Guide (Markdown) |
| `/docs/lua` | `GET` | Complete Abacura Lua 5.1 Scripting API Reference (Markdown) |
| `/health` | `GET` | Health check (`ok`) |

If `mcp.auth_token` is configured in `~/.config/abacura/config.toml`, include `Authorization: Bearer <token>` on `/mcp` and `/docs*`.

---

## 2. MCP Resources & Built-in Docs

Agents can read the built-in guides via **either** MCP Resources or the `get_guide` tool:
- **Resources (`resources/list`, `resources/read`):**
  - `abacura://docs/guide` — Complete combined MCP + Lua scripting guide
  - `abacura://docs/mcp` — MCP tools, autonomy guardrails, and workflow
  - `abacura://docs/lua` — Full Lua 5.1 scripting API reference
  - `abacura://sessions/<name>` — Live JSON state snapshot for session `<name>`
- **Tool (`tools/call`):**
  - `get_guide` with `{"topic": "all" | "mcp" | "lua"}`

---

## 3. Available MCP Tools

| Tool | Arguments | Purpose |
|---|---|---|
| `get_guide` | `{"topic": "all"\|"mcp"\|"lua"}` | Read Abacura's built-in MCP + Lua scripting documentation |
| `list_sessions` | `{}` | List active sessions, connection status, room, HP, combat state, and autonomy mode |
| `get_session_state` | `{"session": "<name>"}` | Full live vitals (HP/MP/SP, XP/TNL, Gold, Room, Area, Combat target/%, Wilderness) |
| `get_recent_logs` | `{"session": "<name>", "limit": 40}` | Recent output lines from a session (up to 80) |
| `search_logs` | `{"session": "<name>", "query": "<fts5>", "limit": 25}` | Full-text SQLite FTS5 search over session history |
| `get_gmcp` | `{"session": "<name>", "package": "Char.Group"}` | Live GMCP payload (omit `package` to list all received packages) |
| `get_items` | `{"session": "<name>", "location": "worn"}` | Merged GMCP `Char.Items` for a location (`worn`, `inv`, etc.), including condition/durability |
| `get_perf` | `{"session": "<name>", "reset": false}` | Client vs MUD latency (Idle/Queued RTT, MUD queue depth, Lua trigger/ticker/lock timings) |
| `find_path` | `{"session": "<name>", "destination": "<vnum\|bookmark>"}` | Shortest Atlas path & command list from current room to destination |
| `search_mobs` | `{"session": "<name>", "query": "<q>", "tag": "blocker", "area": "<area>", "room": "<vnum>"}` | Search the persistent MUD-scoped mob registry (bestiary) |
| `get_mob` | `{"session": "<name>", "name": "<mob name>"}` | Full bestiary record (keywords, tags, kills/deaths, sighted rooms, custom MUD metadata) |
| `send_command` | `{"session": "<name>", "command": "<cmd>"}` | Send a MUD or `#client` command (subject to autonomy policy, rate limit, and denylist) |
| `queue_command` | `{"session": "<name>", "command": "<cmd>", "queue": "nco"}` | Enqueue a prioritized task (`priority`, `heal`, `combat`, `move`, `nco`, `any`) |

---

## 4. Safety & Autonomy Guardrails

Every session has an explicit autonomy mode controlled by the user inside Abacura (`#ai mode <read-only|confirm|autonomous>`):
- **`read-only` (default):** All inspection tools (`list_sessions`, `get_session_state`, `get_recent_logs`, `search_logs`, `get_gmcp`, `get_items`, `get_perf`, `find_path`, `get_guide`) work freely; `send_command` and `queue_command` are **denied**.
- **`confirm`:** Mutating commands require explicit in-TUI approval.
- **`autonomous`:** Commands execute immediately under rate limits and command denylist protection (the user can press **`Ctrl+X`** at any time for an instant kill switch back to `read-only`).

---

## 5. Recommended Agent Workflow for Writing & Debugging Lua Scripts

1. **Discover live state first:** Call `list_sessions` → `get_session_state` → `get_gmcp` (omit `package` to see every available GMCP package on the player's MUD).
2. **Read the Lua API reference:** Read `abacura://docs/lua` or call `get_guide({"topic": "lua"})` before writing Lua code so you use exact Abacura globals (`on_action`, `on_event`, `queue.*`, `state.*`, `atlas.*`, `ui.panel`, `clock()`, etc.).
3. **Author scripts in the user's script directory** (`~/.config/abacura/scripts/` by default, outside the core Abacura repo):
   - Auto-loaded alphabetically on startup and **hot-reloaded automatically on save** (150ms trailing-edge debounce).
   - Prefix per-character opt-in scripts with `_` (e.g. `_mychar.lua`) and list them in `scripts = ["_mychar.lua"]` in `config.toml`.
   - Always validate syntax with `luac -p <file>` before saving.
4. **Debug live without restarting Abacura:**
   - Run Lua REPL expressions via `send_command` with `## <expr>` (e.g., `## char.hp()`, `## queue.size("active")`, `## atlas.room()`).
   - Check `get_recent_logs` for `[lua] hot-reloaded ...` or `[lua ... error]` messages.
   - Check `get_perf` (`#perf lua`) to verify triggers/tickers stay sub-millisecond.
5. **Never hardcode secrets:** Credentials belong in `~/.config/abacura/.env` and `config.toml` (`password_env` / `password_cmd`), never in Lua scripts.
