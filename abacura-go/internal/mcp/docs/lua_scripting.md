# Abacura Lua Scripting & Agent Guide

This guide is the authoritative reference for **players** and **AI coding agents** authoring personal Lua automation scripts for **Abacura Go** (`abacura-go`).

---

## 1. Quick Start & Lifecycle

### Where Scripts Live
- Default directory: **`~/.config/abacura/scripts/`** (configurable via `global.script_dirs` in `~/.config/abacura/config.toml`).
- **Keep personal scripts outside the core Abacura repository.** Symlinking `~/.config/abacura/scripts -> ~/my-abacura-scripts` is fully supported (paths are canonicalized via `EvalSymlinks`).

### Load Order & Opt-In (`_` Prefix)
- Every `*.lua` file in `script_dirs` loads automatically in **alphabetical order** on session startup.
- Files prefixed with **`_`** (e.g. `_mychar.lua`) are **opt-in per session** and are only loaded when listed in that session's `scripts = ["_mychar.lua"]` array in `config.toml`.
- All scripts within a session share one Lua 5.1 VM (`gopher-lua`), so scripts can expose shared modules via global tables (e.g. `Missions = Missions or {}`).

### Hot-Reload Semantics (`fsnotify`)
- Saving any loaded `.lua` file triggers an automatic hot-reload after a **150 ms trailing-edge debounce** (handling editor truncate+write/rename bursts safely).
- Before re-executing the file, Abacura automatically cleans up all **triggers, aliases, commands, timers/tickers, event subscriptions, and `ui.panel` widgets** previously registered by that file.
- **Global Lua tables survive hot-reload!** Persist live runtime state across reloads with:
  ```lua
  _my_mod_live = _my_mod_live or { active = false, count = 0 }
  local st = _my_mod_live
  ```
- Always validate syntax before saving (especially for agents):
  ```bash
  luac -p ~/.config/abacura/scripts/myscript.lua
  ```

### Sandbox & Runtime Rules
- **Lua 5.1** (`gopher-lua`). Standard `string`, `table`, `math`, `pcall`, `xpcall`, `pairs`, `ipairs`, `tonumber`, `tostring` are available.
- **Blocked for safety:** `os`, `io`, `package`, `debug`, `dofile`, `loadfile`, `load`, `loadstring`.
  - Use **`clock()`** instead of `os.clock()` (monotonic seconds since process start).
  - Use **`unix_time()`** instead of `os.time()` (Unix epoch seconds).
  - Use **`state.*`** + **`json.*`** for persistence instead of file I/O.
- **Live REPL:** Run `## <lua expr or stmt>` directly in Abacura to inspect live state (e.g. `## char.hp()`, `## atlas.find_path("3001")`, `## queue.size("active")`).
- **Profiling:** Run `#perf lua` (or MCP `get_perf`) to check trigger/ticker/event execution latency and VM lock contention.

---

## 2. Core Lua API Reference (MUD-Agnostic)

### Output & Command Dispatch
| Function | Behavior |
|---|---|
| `send(cmd)` | Send a raw command line directly to the MUD server immediately (bypasses task queue). |
| `input(line)` | Dispatch a line as if typed by the user (supports `#commands`, aliases, speedwalks). Runs asynchronously on a FIFO channel so calling `input("#cmd")` inside a Lua callback never deadlocks. |
| `output(text)` | Print a client-local message to the active session window (not sent to MUD). |
| `print(...)` | Tab-joins formatted arguments and prints to the active session window. |

### Triggers (`on_action`)
```lua
local id = on_action(pattern, function(m, ctx)
  -- m[0] = full regex match, m[1..N] = capture groups
  -- ctx.raw      = raw ANSI line
  -- ctx.stripped = ANSI-stripped plain text line
  -- ctx.gag()    = hide this line from TUI output
end, { name = "my_trigger", priority = 0, color = false })
```
- **`pattern` uses Go `regexp` (RE2) syntax** — NOT Lua patterns! Escape literal regex chars with double backslashes in Lua strings (`\\.`, `\\d+`, `\\S+`, `(?:...)`). Note: RE2 does not support lookahead/lookbehind (`(?=...)`).
- **`color = true`** matches against `ctx.raw` (with ANSI escape sequences) instead of `ctx.stripped`.
- Lower `priority` runs earlier. Naming triggers (`name = "..."`) makes them show up clearly in `#perf lua`.

### Aliases & Client Commands
```lua
-- String expansion or Lua callback:
on_alias("kk", "kill")
on_alias("greet", function(args) send("say Hello, " .. args) end)

-- Registers #<name> (e.g. #mybot start):
on_command("mybot", function(args)
  output("# [mybot] args: " .. args)
end, "Short description shown in #help")
```

### Timers (`every` / `after`)
```lua
every(2.0, function() ... end, "my_2s_ticker")   -- repeating interval in seconds
after(0.5, function() ... end, "my_oneshot")     -- one-shot delay in seconds
```
> **Tip:** Passing the same `name` to `after()` replaces/identifies the timer clearly in `#perf lua`.

### Events (`on_event`)
```lua
on_event("gmcp.Room.Info", function(data)
  -- data is automatically converted from Go maps/slices to Lua tables
end)
```

| Event Name | Payload |
|---|---|
| `connected` | `{ host, port }` |
| `disconnected` | `{ error }` |
| `prompt` | Stripped prompt string |
| `char.changed` | Fired when the logged-in character changes (e.g. `#switch`) |
| `gmcp` | `{ package, value }` (all GMCP packets) |
| `gmcp.<Package>` | Decoded payload for `<Package>` (e.g. `gmcp.Room.Info`, `gmcp.Char.Vitals`, `gmcp.Char.Affects`, `gmcp.Char.Group`, `gmcp.Char.Meta`, `gmcp.Char.Mount`) |
| `gmcp.items` | `{ location, items }` |
| `gmcp.items.<loc>` | Merged items array for `<loc>` (`worn`, `inv`, etc.) |
| `msdp` | `{ variable, value, old }` |
| `msdp.<Variable>` | Value of `<Variable>` |
| `travel.start` | `{ dest_vnum, dest_name, steps, commands }` |
| `travel.progress` | Step progress payload |
| `travel.done` | Completion status payload |
| `kallisti.sell` | Kallisti shop sell event payload |

### Priority Task Queue (`queue.*`)
Abacura includes a multi-lane priority task queue that paces commands cleanly without flooding the MUD server.

```lua
queue.add(cmd, {
  q         = "nco",     -- lane: "priority" | "heal" | "combat" | "move" | "nco" | "any"
  priority  = 5,         -- lower number = higher priority inside lane
  dur       = 0.5,       -- estimated server lag/wait duration in seconds
  delay     = 0.0,       -- optional initial delay before dispatch
  timeout   = 15.0,      -- auto-expire task after N seconds if still waiting
  exclusive = true,      -- deduplicate identical cmd already queued in this lane
  max_queue = 1,         -- wait until MUD server queue <= max_queue before sending
  wait_for  = "^You ",   -- Go RE2 regex: hold subsequent tasks until MUD outputs a match
})

queue.add_chain({
  { cmd = "open door east", q = "move", dur = 0.2, exclusive = true },
  { cmd = "e",              q = "move", dur = 0.15, exclusive = true },
})

queue.flush("combat")   -- flush one lane, or queue.flush("") to flush all lanes
queue.remove("cast heal") -- remove matching queued command(s); returns count removed
queue.size()            -- total queued tasks across all lanes
queue.size("move")      -- queued tasks in a specific lane
queue.size("active")    -- queued tasks EXCLUDING paused "nco" and "move" lanes
```

**Built-in lane semantics:**
- `priority` / `heal`: Highest urgency (emergency heals, `stand`, `recite recall`).
- `combat`: Dispatches only while `in_combat == true`.
- `nco`: Dispatches only while `in_combat == false` (buffs, crafting, looting, banking).
- `move`: Movement commands (paused during combat).
- `any`: Dispatches regardless of combat state.

> **Important Pattern:** When gating combat spells on client queue emptiness, use **`queue.size("active") == 0`** rather than `queue.size() == 0` — otherwise a paused `move` or `nco` task sitting in the queue when you get ambushed will starve your combat spells!

### Persistent Key-Value Storage (`state.*`) & `json.*`
Backed by SQLite (`kv_state`) and survives client/daemon restarts:
```lua
-- Session-scoped:
state.set("mykey", json.encode({ enabled = true }))
local raw = state.get("mykey")
local cfg = raw and json.decode(raw) or {}

-- Character-scoped (switches automatically on in-session #switch!):
state.char_set("autobuff:config", json.encode(cfg))
local craw = state.char_get("autobuff:config")

-- Global across all sessions & characters:
state.global_set("shared:cfg", json.encode(data))
local graw = state.global_get("shared:cfg")
```

### Session & Cross-Session Control (`session.*`, `sessions.*`)
```lua
session.name                  -- string: session name
session.connected()           -- bool
session.gmcp("Char.Vitals")   -- decoded table or nil
session.send_gmcp("Char.Meta", {}) -- send GMCP packet -> ok, [err]
session.items("worn")         -- merged GMCP Char.Items array for location
session.msdp("QUEUE")         -- MSDP variable value or nil

sessions.list()               -- array of active session names
sessions.send("alt", "#follow pif") -- dispatch input to another session
```

### Shared Atlas World Graph (`atlas.*`)
```lua
atlas.room_count()            -- total mapped rooms
local r = atlas.room()        -- current room (or atlas.room("3001"))
-- r = { vnum, name, area, terrain, bank, peaceful, deathtrap,
--       exits = { north = "3002", ... },
--       doors = { west = "gate", ... } }

local p = atlas.find_path("3001")          -- from current room to vnum/bookmark
local p2 = atlas.find_path("3001", "60230") -- explicit start vnum
-- p = { to, steps, cost, simplified, commands = { "s", "open gate w", "w", ... } }

atlas.search("Midgaard", 20)               -- array of { vnum, name, area }
atlas.set_exit(fromVnum, dir, toVnum, door, cmds) -- persist/update exit (door auto-normalized)
atlas.delete_exit(fromVnum, dir)           -- prune stale/blocked exit
```

### Shared Mob Registry / Bestiary (`mob.*`)
MUD-scoped, SQLite-backed (`mobs` + `mob_rooms`) with minimal universal columns and an open recursively-merged `meta` table so any MUD's Lua scripts can persist MUD-specific mob traits:
```lua
mob.count()                        -- total registered mobs for this MUD
local m = mob.get("a wall of flames")
-- m = { key, name, mud, keyword, keywords = {...}, tags = {...},
--       kills, deaths_to, notes, first_seen, last_seen,
--       meta = { ... }, rooms = { ["13042"] = { vnum, area, seen, last_seen, meta = {...} } } }

local kw = mob.keyword("a wall of flames") -- primary targeting keyword (e.g. "elemental") or nil
mob.set_keyword("a wall of flames", "elemental") -- promote primary targeting keyword
mob.tag("a wall of flames", "blocker")     -- add tag
mob.untag("a wall of flames", "aggro")     -- remove tag

mob.observe("a wall of flames", {
  room = true,                             -- true = current room vnum, or pass explicit vnum string
  area = room.area(),                      -- optional (auto-filled when room is set)
  keyword = "elemental",                   -- optional primary targeting keyword
  keywords = { "fire", "elemental" },      -- optional additional keywords
  tags = { "blocker" },                    -- optional tags (string or array)
  remove_tags = { "aggro" },               -- optional tags to remove
  kill = true,                             -- true (+1) or numeric delta
  death = false,                           -- true (+1) or numeric delta
  notes = "Fire elemental blocking exit",  -- optional notes
  meta = { align = "neutral", harvest = { mat = "bone", best_qual = "divine" } },
  room_meta = { blocks_dir = "e" },        -- merged into that room's sighting metadata
})

mob.in_room()                              -- mobs seen in current room (or pass vnum)
mob.in_area("Evermore Castle", 50)         -- mobs seen in area (default: current area)
mob.search("paladin", { tag = "blocker", limit = 20 }) -- search name/kw/tags/area/notes
mob.delete("a wall of flames")             -- remove mob entry
```

### Custom TUI Sidebar Panels (`ui.*`)
Renders in both standalone TUI and remote `daemon`/`attach` clients (supports ANSI 24-bit color codes):
```lua
ui.panel("mybot", "My Bot", {
  "Status: ACTIVE",
  "Kills : 42",
}, { side = "right", order = 20 }) -- side: "left" | "right", lower order = higher up

ui.clear_panel("mybot")
```

### Time Utilities
- `clock()` — monotonic `number` (seconds since process start, sub-millisecond precision). Ideal for cooldowns, timeouts, and rates.
- `unix_time()` — Unix epoch seconds (`number`). Ideal for persisted timestamps.

---

## 3. Legends of Kallisti Adapter Globals

When a session uses `mud = "kallisti"`, the Kallisti adapter extends the Lua VM with `char`, `room`, `wilderness`, and `odometer`. Always guard scripts that rely on them:
```lua
if char == nil or room == nil then return end
```

### `char.*`
- **Identity & Status:** `char.name()`, `char.class()`, `char.race()`, `char.level()`, `char.position()`, `char.stance()`, `char.alignment()`, `char.gold()`, `char.bank_gold()`, `char.skill_points()`, `char.prof_points()`, `char.mount()`, `char.mud_queue()`
- **Vitals:** `char.hp()`, `char.hp_max()`, `char.mp()`, `char.mp_max()`, `char.sp()`, `char.sp_max()`
- **Equipment & Forms:** `char.wield()`, `char.hold()`, `char.quickdraw()`, `char.shapechange_form()`, `char.breathweapon()`
- **Combat:** `char.in_combat()`, `char.opponent()`, `char.opponent_number()`, `char.opponent_level()`, `char.opponent_pct()`
- **Affects:** `char.affects()` (map of lowercased affect name → hours), `char.affect_hours("sanctuary")` (`number`, `0` if absent)
- **Group:** `char.group_with_me()` (count in room), `char.group()` (array of `{ name, class, level, hp, mp, sp, flags, is_leader, with_leader }`)
- **Account Menu (`#switch`):** `char.at_menu()` (`bool`), `char.account_chars()` (array of `{ number, name, level, vitals, race_class, group }`)

### `room.*`
- `room.vnum()`, `room.name()`, `room.area()`
- `room.mobs()`, `room.players()`, `room.items()`, `room.corpses()` — arrays of `{ name, description, quantity, has_quest, fighting }`
- `room.tracks()`, `room.blood()`
- `room.no_magic()` (`bool`), `room.flags()` (table of flag name → `true`, e.g. `Bank`, `Peaceful`, `NoMagic`, `Deathtrap`, `Crawlway`)

### `wilderness.*` & `odometer.*`
- `wilderness.loc([vnum])` → `{ east, north, vnum }` (or `nil` outside Wilderness)
- `wilderness.vnum(east, north)` → vnum string
- `wilderness.distance(vnumA, vnumB)` → Manhattan/grid distance
- `odometer.xp_per_hour()`, `odometer.gold_per_hour()`, `odometer.kills_per_hour()`, `odometer.start(mission)`, `odometer.reset()`

---

## 4. Best Practices for AI Agents & Scripters

1. **Always make scripts hot-reload safe:**
   - Keep active runtime state in a global table (`_foo_live = _foo_live or { ... }`).
   - Do not leave stale closures holding old config tables across reloads — read from the shared live table inside callbacks.
   - Always run `luac -p <file>` after editing so a syntax error never wipes a live script's triggers.
2. **Scope per-character settings properly:**
   - If the player uses `#switch` between characters in one session, store character-specific config via `state.char_get/char_set` and reload on `on_event("char.changed", ...)`.
3. **Never flood the MUD server queue:**
   - Gate combat/spam tickers on `(char.mud_queue() or 0) == 0` and `queue.size("active") == 0`.
   - Use `exclusive = true` and `max_queue = 1` on repeated commands (heals, buffs, movement steps) so lag spikes never stack duplicates.
4. **Never store passwords or API keys in Lua scripts:**
   - Credentials belong in `~/.config/abacura/.env` and `config.toml` (`password_env` / `password_cmd`).
5. **Working with the MCP Server:**
   - Agents connected via MCP (`http://127.0.0.1:7331/mcp`) can inspect live state (`get_session_state`, `get_gmcp`, `get_items`, `get_recent_logs`, `search_logs`, `get_perf`), verify script edits live after hot-reload, and test expressions via `send_command` with `## ...`.

---

## 5. Minimal Example Script

Save as `~/.config/abacura/scripts/example_watchdog.lua` (hot-reloads automatically):

```lua
if char == nil or room == nil then return end

_watchdog_live = _watchdog_live or { enabled = true, last_heal = 0 }
local st = _watchdog_live

every(1.0, function()
  if not st.enabled or not session.connected() or room.no_magic() then return end
  local hp_max = char.hp_max() or 0
  if hp_max <= 0 then return end
  local hp_pct = (char.hp() or 0) * 100 / hp_max
  if hp_pct < 60 and (clock() - st.last_heal) >= 2.0 then
    st.last_heal = clock()
    queue.add("cast heal", { q = "heal", priority = 1, dur = 1.0, exclusive = true, max_queue = 1 })
  end
end, "watchdog_heal")

on_command("watchdog", function(args)
  local a = (args or ""):match("^%s*(.-)%s*$"):lower()
  if a == "on" then st.enabled = true
  elseif a == "off" then st.enabled = false end
  output("# [watchdog] " .. (st.enabled and "ON" or "OFF"))
end, "Toggle auto-heal watchdog: #watchdog [on|off]")
```
