# Changelog

All notable changes to Abacura Go are documented in this file.

## [1.2.4] - 2027-01-01

### Added
- **Automatic Split-Scrollback with Live Tail** (`bddb13d`):
  - Scrolling up (`PgUp`, mouse wheel, or `Ctrl+F` search) automatically splits the output pane into ~70% frozen scrollback history on top, a clickable divider bar (`↑ SCROLLBACK (N%) · ↓ LIVE · Esc / End / Click to return`), and a ~30% live tail (4–10 rows) at the bottom streaming incoming combat, prompts, and tells in real time with zero duplicate rows.
  - Native pane-aware mouse text selection works independently in both the top scrollback half and the bottom live tail.
  - Collapses seamlessly back into a full-height live pane as soon as you return to bottom.
- **Jump-to-Live Keystrokes & Click** (`bddb13d`):
  - Jump immediately back to live output with `Esc` (when scrolled up), `Ctrl+End`, `Alt+End`, `Shift+End`, bare `End` (when the input box is empty, preserving cursor editing while typing), or by clicking the split-scrollback divider bar.
  - Jump to top of scrollback with `Ctrl+Home`, `Alt+Home`, or `Shift+Home`.
  - Status bar displays a `↑ SCROLLBACK N% (Esc/End: Live)` indicator while scrolled up.

## [1.2.3] - 2026-12-31

### Added
- **Pane-Aware Mouse Text Selection & Clipboard Copy** (`ceda833`):
  - Left-click and drag inside the center output pane, split pane (`F6`), or Comms bar (`F4`) to highlight and select text strictly within that pane — never bleeding into sidebars, AI drawer, or box borders (no Shift/Alt needed).
  - Auto-copies on mouse release to both the local OS clipboard (Windows / macOS / Linux) and terminal clipboard via OSC 52 (SSH / tmux / modern terminals), with a status-bar confirmation (`✓ Copied N lines (M chars)`).
  - Double-click selects & copies a word; triple-click selects & copies the full unwrapped logical line.
  - Seamlessly unwraps soft-wrapped lines back into logical lines, keeps selections anchored when new MUD output arrives, auto-scrolls when dragging past the top/bottom pane edge, and makes `Ctrl+C` copy & clear active selections instead of quitting (`Esc` also clears selection).

## [1.2.2] - 2026-12-31

### Added
- **Self-Discoverable Built-in MCP & Lua Agent Guides** (`c48bf6b`, `e88a348`): Compiled the full **MCP Agent Guide** and **Lua 5.1 Scripting API Reference** (`docs/LUA_SCRIPTING.md`) directly into the Abacura binary via `//go:embed`, exposed on the MCP server port (`127.0.0.1:7331`) through:
  - MCP `initialize` `instructions`
  - MCP Resources (`abacura://docs/guide`, `abacura://docs/mcp`, `abacura://docs/lua`)
  - MCP Tool `get_guide({"topic": "all" | "mcp" | "lua"})`
  - Plain HTTP Markdown endpoints (`GET /`, `GET /docs`, `GET /docs/mcp`, `GET /docs/lua`, honoring `Bearer` auth when configured).

## [1.2.1] - 2026-12-31

### Added
- **Built-in Self-Updater & On-Screen Update Badge** (`de32063`): Added automatic startup GitHub Releases checking (`check_updates = true` by default; opt out via `config.toml` or `ABACURA_NO_UPDATE_CHECK=1`), an on-screen `⬆ vX.Y.Z (#update)` badge in the top tab bar, `#update [check|install]` inside the client, and `abacura update [--check]` from the CLI — with cryptographic SHA-256 verification against `SHA256SUMS.txt` and Windows-safe `.exe.old` atomic binary replacement.
- **Centralized Release Version** (`6d984d2`): Unified CLI, daemon, GMCP `Core.Hello`, and MCP `serverInfo` version reporting under `internal/version`.

## [1.2.0] - 2026-12-31

### Added
- **Official Abacura Iconography, Banner & Linux Desktop Integration** (`66f93e5`, `e32c448`): Added the *Farancia abacura* mud snake app icon bundle in `assets/icons/` (transparent PNGs `16×16` through `1024×1024`, Windows multi-res `.ico`, macOS Retina `.icns`, and `512×512` Discord/web avatar), a `1280×640` README/social preview banner (`assets/abacura-banner.png`), and a Linux `.desktop` entry + installer (`abacura-go/scripts/install-desktop.sh`).
- **Single-Line Dual Mount (`MT`) Gauge** (`6e28fee`): Renders both Mount HP (left, HP severity gradient) and Mount SP (right, SP amber gradient) on a single flush-aligned sidebar line.
- **Atlas Door Keyword Auto-Learning & Normalization** (`2eaa970`, `e18dea3`, `36d2f40`): Automatically learns door keywords from closed-door messages (including `above`/`below` → `up`/`down`), normalizes multi-word phrases (e.g. `wooden door` → `door`), mirrors them to reverse exits in SQLite Atlas, and exposes `atlas.room(vnum).doors` to Lua.
- **Lua `queue.size([lane])` Filter** (`281e678`): Added optional lane filtering (including `"active"` for non-`nco`/non-`move` queues) so combat casters aren't blocked by paused travel/out-of-combat tasks.
- **Meta Widget Permanent Pool Scoring** (`8f85cd7`): Includes permanent CON/WIS/INT/DEX pool bonuses when scoring Meta widget stat XP/Hero efficiency.

### Changed
- **Retired Legacy Python Client** (`a67f87f`): Preserved the final Python/Textual implementation at tag `legacy-python` (`66f93e5`) and removed `abacura-core/` and `abacura-kallisti/` from `main`.

### Fixed
- **Lua Hot-Reload Empty-File Race** (`12441cf`): Switched `WatchDirs` to a 150ms trailing-edge debounce so editor truncate+write bursts never hot-reload a transient 0-byte file and wipe script commands/triggers.
- **Virtual-Map Exits & Boss Anchors** (`bc18d48`, `f2f3e65`, `93036b3`): Marked duplicate minimap fingerprints ambiguous, prevented warping anchored coordinates, anchored all 10 Catalaunia boss rooms, reconciled virtual exits on `look`/revisit, and back-filled closed door links.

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
