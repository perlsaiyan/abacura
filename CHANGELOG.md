# Changelog

All notable changes to Abacura Go are documented in this file.

## [1.1.0] - 2026-12-29

### Added
- **Atlas Portal & Custom Exit Auto-Learning** (`f677598`): Automatically learns portal and custom traversal exits (e.g. `enter portal`) in the Kallisti adapter, exposes custom exits to Lua pathfinding, and automatically prunes stale seasonal portals when traversal fails.
- **Atlas Lever Verb Learning** (`4dd1445`): Recognizes `turn` and `press` lever verbs alongside `pull`/`push` and automatically prunes missing lever exits on `"You can't find this item!"`.
- **GMCP `Server 1` & `Account 1` Default Subscriptions** (`0bbc2a3`): Subscribes to `Server 1` (live uptime/boot epoch/server time) and `Account 1` packages by default while suppressing 2-second `Server` heartbeat packets from FTS5 log spam and unnecessary UI redraws.

### Fixed
- **TUI Map Tile Vertical Slicing Over Time** (`51d2ed2`): Expanded per-row anti-scroll signatures across both sidebars and `CommsBox` (14×14 = 196 globally unique single-cell Unicode space pairs keyed by absolute screen row) so `ultraviolet`'s scroll optimizer never emits hardware `DECSTBM`/`CSI S`/`CSI M` scrolls over graphical map tiles, with a regression test (`TestAntiScrollPaddingBlocksHardScroll`).

## [1.0.0] - 2026-12-28

### Added
- First standalone release of Abacura Go — single-binary pure-Go TUI MUD client (zero CGO/runtime dependencies, pure-Go SQLite storage).
- Rich TrueColor TUI with live sidebars, gradient HP/MP/SP/group bars, Meta costs panel (`Char.Meta`), Combat & Opponent status, Buffs/Affects, Task Queue, custom Lua `ui.panel(...)` widgets, graphical & text minimap with Wilderness/virtual-zone support, `Ctrl+F` scrollback search, and `F9` / `#setup` session manager.
- Full Telnet, MCCP2, MSDP, GMCP, MSP sound negotiation, idle keepalive (`#keepalive`), auto-relogin, and password masking.
- Sandboxed Lua 5.1 automation runtime with symlink-safe hot-reload, priority/exclusive `TaskQueue` with `WaitFor` barriers, `session.send_gmcp(...)`, and SQLite-backed KV state.
- Headless client-server daemon (`daemon` / `attach` / `status` / `stop`), optional local `127.0.0.1` Streamable HTTP MCP server (`--mcp`), and `#perf` / `get_perf` latency & Lua profiling.
