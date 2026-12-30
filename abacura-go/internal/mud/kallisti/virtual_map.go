package kallisti

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/perlsaiyan/abacura/abacura-go/internal/atlas"
)

const virtualVnumPrefix = "v:"

var (
	reMoveDir     = regexp.MustCompile(`^You (?:ride|fly|walk|move|swim|climb|crawl|stumble|flee)(?: your group)? (north|south|east|west|up|down)\.$`)
	reScanDir     = regexp.MustCompile(`^(North|South|East|West|Up|Down)\s+-\s+(.+)$`)
	reRoomHeader  = regexp.MustCompile(`^([A-Z][^|]+?)\s+\d+(?:am|pm)\s*\|`)
	reMinimapLine = regexp.MustCompile(`^[\s\.o@\+\-\=\*\(\)~#%:\^/\\]+$`)
)

type coord3 struct {
	x, y, z int
}

var dirDelta = map[string]coord3{
	"north": {0, 1, 0},
	"south": {0, -1, 0},
	"east":  {1, 0, 0},
	"west":  {-1, 0, 0},
	"up":    {0, 0, 1},
	"down":  {0, 0, -1},
}

var reverseDir = map[string]string{
	"north": "south",
	"south": "north",
	"east":  "west",
	"west":  "east",
	"up":    "down",
	"down":  "up",
}

type pendingUnknownRoom struct {
	name    string
	area    string
	terrain string
	exits   map[string]string
}

// VirtualMapper maps no-vnum ("?") special zones (such as Catalaunia or Strange Glade)
// into atlas.World using synthetic virtual vnums (`v:<zone>:<x>,<y>`), dead-reckoning
// movement tracking, `scan` neighbor pre-mapping, and ASCII minimap fingerprinting for
// automatic re-localization across reconnects and restarts.
type VirtualMapper struct {
	inUnknown      bool
	anchored       bool
	justAnchored   bool
	anchorFromVnum string
	zone           string
	pos            coord3
	curVnum        string
	lastRealVnum   string
	enteredReal    string
	pending        pendingUnknownRoom
	hasPending     bool
	minimapBuf     []string
	minimapHasAt   bool
	fpIndex        map[string]string // fingerprint -> persisted anchored virtual vnum
	indexLoaded    bool
}

func newVirtualMapper() *VirtualMapper {
	return &VirtualMapper{
		fpIndex: make(map[string]string),
	}
}

// Reset clears active session traversal state while preserving the persisted fingerprint index.
func (vm *VirtualMapper) Reset() {
	vm.inUnknown = false
	vm.anchored = false
	vm.justAnchored = false
	vm.anchorFromVnum = ""
	vm.zone = ""
	vm.pos = coord3{}
	vm.curVnum = ""
	vm.enteredReal = ""
	vm.pending = pendingUnknownRoom{}
	vm.hasPending = false
	vm.minimapBuf = nil
	vm.minimapHasAt = false
}

// recordFingerprint registers a minimap fingerprint for vnum. If a different virtual
// room already claimed the same fingerprint (e.g. identical all-dots interior rooms on
// the Catalaunian Fields), the fingerprint is marked ambiguous ("") so it is never used
// to localize or warp coordinates.
func (vm *VirtualMapper) recordFingerprint(fp, vnum string) {
	if fp == "" || vnum == "" {
		return
	}
	if existing, exists := vm.fpIndex[fp]; exists {
		if existing != vnum {
			vm.fpIndex[fp] = ""
		}
		return
	}
	vm.fpIndex[fp] = vnum
}

// LoadFromWorld indexes all persisted virtual rooms (`v:*`) and their saved ASCII minimap
// fingerprints from SQLite-backed atlas.World.
func (vm *VirtualMapper) LoadFromWorld(w *atlas.World) {
	if w == nil {
		return
	}
	rooms := w.RoomsWithPrefix(virtualVnumPrefix)
	for _, r := range rooms {
		if r.Metadata == nil {
			continue
		}
		if fp, ok := r.Metadata["minimap_fp"].(string); ok && fp != "" {
			vm.recordFingerprint(fp, r.Vnum)
		}
		if fps, ok := r.Metadata["minimap_fps"].([]any); ok {
			for _, item := range fps {
				if fp, ok := item.(string); ok && fp != "" {
					vm.recordFingerprint(fp, r.Vnum)
				}
			}
		} else if fps, ok := r.Metadata["minimap_fps"].([]string); ok {
			for _, fp := range fps {
				if fp != "" {
					vm.recordFingerprint(fp, r.Vnum)
				}
			}
		}
	}
	vm.indexLoaded = true
}

// OnRealRoom records a normal numeric GMCP room and cleanly exits virtual-mapping mode.
func (vm *VirtualMapper) OnRealRoom(vnum string) {
	vm.Reset()
	vm.lastRealVnum = vnum
}

// OnUnknownRoom handles GMCP Room.Info when num is "?" or empty.
// Returns (resolvedVnum, resolvedArea, ok) if the room is immediately resolved (e.g., fixed anchor
// or same-room refresh); otherwise returns ok=false and waits for the movement line / minimap.
func (vm *VirtualMapper) OnUnknownRoom(w *atlas.World, name, area, terrain string, exits map[string]string) (string, string, bool) {
	if !vm.indexLoaded && w != nil {
		vm.LoadFromWorld(w)
	}

	wasUnknown := vm.inUnknown
	vm.inUnknown = true
	vm.justAnchored = false
	vm.anchorFromVnum = ""
	vm.hasPending = true
	vm.pending = pendingUnknownRoom{
		name:    strings.TrimSpace(name),
		area:    strings.TrimSpace(area),
		terrain: strings.TrimSpace(terrain),
		exits:   copyStrMap(exits),
	}
	vm.minimapBuf = nil
	vm.minimapHasAt = false

	if !wasUnknown && vm.lastRealVnum != "" {
		vm.enteredReal = vm.lastRealVnum
	}

	// Fixed well-known anchors immediately establish the exact persistent coordinate frame.
	if zone, anchorPos, anchorArea, ok := fixedVirtualAnchor(vm.pending.name); ok {
		prevVnum := vm.curVnum
		targetVnum := formatVirtualVnum(zone, anchorPos)
		if prevVnum != targetVnum {
			vm.justAnchored = true
			if prevVnum != "" {
				vm.anchorFromVnum = prevVnum
			} else {
				vm.anchorFromVnum = vm.enteredReal
			}
		}
		vm.zone = zone
		vm.pos = anchorPos
		vm.anchored = true
		vm.curVnum = targetVnum
		if anchorArea != "" {
			vm.pending.area = anchorArea
		}
		if w != nil {
			vm.upsertCurrent(w, prevVnum, "")
		}
		return vm.curVnum, vm.effectiveArea(), true
	}

	// If we already have a virtual vnum and just received Room.Info for the same room (e.g., `look`
	// or initial reconnect wait), keep current vnum while waiting for move/minimap.
	if vm.curVnum != "" {
		return vm.curVnum, vm.effectiveArea(), true
	}
	return "", vm.effectiveArea(), false
}

// OnLine inspects MUD text lines while inside a "?"-vnum zone to track directional movement,
// capture ASCII minimap fingerprints for auto-localization, and pre-map `scan` neighbors.
// Returns (vnum, area, changed) whenever the active virtual room changes or localizes.
func (vm *VirtualMapper) OnLine(w *atlas.World, stripped string) (string, string, bool) {
	if !vm.inUnknown {
		return "", "", false
	}
	if !vm.indexLoaded && w != nil {
		vm.LoadFromWorld(w)
	}

	trimmed := strings.TrimSpace(stripped)

	// 1. Directional movement confirmation ("You ride east.", "You fly north.", etc.)
	if m := reMoveDir.FindStringSubmatch(trimmed); m != nil {
		dir := strings.ToLower(m[1])
		vm.minimapBuf = nil
		vm.minimapHasAt = false
		vnum, area := vm.advanceMove(w, dir)
		return vnum, area, vnum != ""
	}

	// 2. `scan` adjacent room pre-mapping ("North - The Ostrogoth War Room")
	if m := reScanDir.FindStringSubmatch(trimmed); m != nil {
		if vm.curVnum != "" && w != nil {
			dir := strings.ToLower(m[1])
			nbrName := strings.TrimSpace(m[2])
			vm.recordScannedNeighbor(w, dir, nbrName)
		}
		return "", "", false
	}

	// 3. Room header line ("On the Catalaunian Fields   12pm |    N") finalizes captured ASCII minimap.
	if m := reRoomHeader.FindStringSubmatch(trimmed); m != nil {
		vm.justAnchored = false
		vm.anchorFromVnum = ""
		roomTitle := strings.TrimSpace(m[1])
		if roomTitle != "" && vm.pending.name == "" {
			vm.pending.name = roomTitle
		}
		if vm.minimapHasAt && len(vm.minimapBuf) >= 2 {
			vnum, area, snapped := vm.processMinimap(w, roomTitle, vm.minimapBuf)
			vm.minimapBuf = nil
			vm.minimapHasAt = false
			if snapped {
				return vnum, area, true
			}
		} else {
			vm.minimapBuf = nil
			vm.minimapHasAt = false
		}
		// Same-room refresh (e.g. `look` or exit change without moving): reconcile current virtual room exits
		// when the room header matches our anchored room name.
		if vm.anchored && vm.curVnum != "" && w != nil && len(vm.pending.exits) > 0 &&
			(roomTitle == "" || vm.pending.name == "" || strings.EqualFold(roomTitle, vm.pending.name)) {
			vm.upsertCurrent(w, "", "")
		}
		return "", "", false
	}

	// 4. Accumulate contiguous ASCII minimap lines above the room header.
	if trimmed == "" {
		// Keep buffer across a single blank separator line between minimap and room title.
		return "", "", false
	}
	if reMinimapLine.MatchString(stripped) && (strings.Contains(stripped, ".") || strings.Contains(stripped, "@") || strings.Contains(stripped, "o") || strings.Contains(stripped, "+") || strings.Contains(stripped, "(")) {
		if len(vm.minimapBuf) < 15 {
			vm.minimapBuf = append(vm.minimapBuf, strings.TrimRight(stripped, " \t"))
			if strings.Contains(stripped, "@") {
				vm.minimapHasAt = true
			}
		}
		return "", "", false
	}

	// Non-minimap text resets any partial minimap buffer so combat lines never leak in.
	vm.minimapBuf = nil
	vm.minimapHasAt = false
	return "", "", false
}

func (vm *VirtualMapper) advanceMove(w *atlas.World, dir string) (string, string) {
	delta, ok := dirDelta[dir]
	if !ok {
		return vm.curVnum, vm.effectiveArea()
	}

	// GMCP Room.Info for a fixed anchor (e.g. "Emerging from the Strange Glade") arrives
	// right before the matching "You ride <dir>." line for that same step. Link the entry
	// exit and stay on the anchor instead of double-advancing past it!
	if vm.justAnchored {
		vm.justAnchored = false
		from := vm.anchorFromVnum
		vm.anchorFromVnum = ""
		if _, _, _, isAnchor := fixedVirtualAnchor(vm.pending.name); isAnchor {
			if w != nil && from != "" {
				vm.upsertCurrent(w, from, dir)
			}
			vm.enteredReal = ""
			return vm.curVnum, vm.effectiveArea()
		}
	}

	// First move into a "?" zone from a known real vnum establishes a persistent anchored zone.
	if vm.curVnum == "" {
		if zone, anchorPos, anchorArea, ok := fixedVirtualAnchor(vm.pending.name); ok {
			vm.zone = zone
			vm.pos = anchorPos
			vm.anchored = true
			if anchorArea != "" {
				vm.pending.area = anchorArea
			}
		} else if vm.enteredReal != "" {
			vm.zone = inferZoneFromEntry(vm.pending.name, vm.enteredReal)
			vm.pos = coord3{0, 0, 0}
			vm.anchored = true
		} else {
			// Started/reconnected mid-zone with no anchor yet: use temporary local frame until
			// minimap fingerprinting or a fixed anchor snaps us into the permanent frame.
			vm.zone = inferZoneFromEntry(vm.pending.name, "local")
			vm.pos = coord3{0, 0, 0}
			vm.anchored = false
		}
		vm.curVnum = vm.formatCurrentVnum()
		if w != nil {
			vm.upsertCurrent(w, vm.enteredReal, dir)
		}
		vm.enteredReal = ""
		return vm.curVnum, vm.effectiveArea()
	}

	// If we just stepped onto a fixed anchor (e.g. walked from Strange Glade into Emerging from the Strange Glade),
	// switch cleanly to that anchor's coordinate frame.
	if zone, anchorPos, anchorArea, ok := fixedVirtualAnchor(vm.pending.name); ok && zone != vm.zone {
		prevVnum := vm.curVnum
		vm.zone = zone
		vm.pos = anchorPos
		vm.anchored = true
		if anchorArea != "" {
			vm.pending.area = anchorArea
		}
		vm.curVnum = formatVirtualVnum(zone, anchorPos)
		if w != nil {
			vm.upsertCurrent(w, prevVnum, dir)
		}
		return vm.curVnum, vm.effectiveArea()
	}

	prevVnum := vm.curVnum
	vm.pos = coord3{
		x: vm.pos.x + delta.x,
		y: vm.pos.y + delta.y,
		z: vm.pos.z + delta.z,
	}
	vm.curVnum = vm.formatCurrentVnum()
	if w != nil {
		vm.upsertCurrent(w, prevVnum, dir)
	}
	return vm.curVnum, vm.effectiveArea()
}

func (vm *VirtualMapper) processMinimap(w *atlas.World, roomTitle string, lines []string) (string, string, bool) {
	name := vm.pending.name
	if name == "" {
		name = roomTitle
	}
	fp := computeMinimapFingerprint(lines, name, vm.pending.exits)
	if fp == "" {
		return "", "", false
	}

	// When ALREADY anchored, trust dead-reckoning from the anchor and NEVER warp `vm.pos`
	// via minimap fingerprints (many interior rooms share identical all-dots minimaps!).
	// Always record and persist the fingerprint onto this room so both live memory and
	// LoadFromWorld across restarts detect collisions and mark duplicate fingerprints ambiguous ("").
	if vm.anchored && vm.curVnum != "" {
		vm.recordFingerprint(fp, vm.curVnum)
		if w != nil {
			if r, ok := w.GetRoom(vm.curVnum); ok {
				if r.Metadata == nil {
					r.Metadata = make(map[string]any)
				}
				r.Metadata["minimap_fp"] = fp
				r.Metadata["minimap_fps"] = appendUniqueStr(extractStringSlice(r.Metadata["minimap_fps"]), fp, 8)
				w.UpsertRoom(r)
			}
		}
		return "", "", false
	}

	// Unanchored (e.g. reconnected mid-zone): localize ONLY if this fingerprint is provably
	// unique (`matchedVnum != ""`, not marked ambiguous by multiple rooms).
	if matchedVnum, ok := vm.fpIndex[fp]; ok && matchedVnum != "" {
		if zone, pos, parsed := parseVirtualVnum(matchedVnum); parsed {
			changed := vm.curVnum != matchedVnum || !vm.anchored
			vm.zone = zone
			vm.pos = pos
			vm.anchored = true
			vm.curVnum = matchedVnum
			if w != nil {
				vm.upsertCurrent(w, "", "")
			}
			return vm.curVnum, vm.effectiveArea(), changed
		}
	}
	return "", "", false
}

func (vm *VirtualMapper) upsertCurrent(w *atlas.World, fromVnum, moveDir string) {
	if w == nil || vm.curVnum == "" {
		return
	}
	// Only persist anchored virtual rooms into SQLite-backed World; ephemeral unanchored frames
	// still live in RAM (`v:tmp_...`) so the TUI map pane renders live while exploring!
	existing, exists := w.GetRoom(vm.curVnum)
	if !exists {
		existing = atlas.Room{
			MUD:   "kallisti",
			Vnum:  vm.curVnum,
			Exits: make(map[string]atlas.Exit),
		}
	}
	existing.AreaName = vm.effectiveArea()
	if vm.pending.name != "" {
		existing.Name = vm.pending.name
	}
	if vm.pending.terrain != "" {
		existing.Terrain = vm.pending.terrain
	} else if existing.Terrain == "" {
		existing.Terrain = inferVirtualTerrain(existing.Name)
	}
	existing.LastVisited = time.Now()
	if existing.Metadata == nil {
		existing.Metadata = make(map[string]any)
	}
	existing.Metadata["vzone"] = vm.zone
	existing.Metadata["vx"] = vm.pos.x
	existing.Metadata["vy"] = vm.pos.y
	if vm.pos.z != 0 {
		existing.Metadata["vz"] = vm.pos.z
	}

	// Reconcile server exits: drop stale cardinal exits no longer reported by the server,
	// snap same-zone virtual links to exact Euclidean neighbors on revisit, and complete
	// reciprocal links on adjacent rooms/stubs so the map never shows half-corridors.
	type recipUpdate struct {
		nbrVnum string
		revDir  string
	}
	var recips []recipUpdate
	sameZonePrefix := virtualVnumPrefix + vm.zone + ":"
	tmpZonePrefix := virtualVnumPrefix + "tmp_"

	if len(vm.pending.exits) > 0 {
		for _, d := range []string{"north", "south", "east", "west", "up", "down"} {
			if _, ok := vm.pending.exits[d]; !ok {
				if cur, ok := existing.Exits[d]; ok && cur.Commands == "" {
					delete(existing.Exits, d)
				}
			}
		}
		for dir, val := range vm.pending.exits {
			ex := existing.Exits[dir]
			ex.FromVnum = vm.curVnum
			ex.Direction = dir
			if val == "L" {
				ex.Locks = true
				ex.Closes = true
			} else if val == "C" {
				ex.Closes = true
			}
			// Snap to exact adjacent Euclidean virtual coordinate when unlinked or pointing to a stale same-zone/tmp vnum.
			if delta, ok := dirDelta[dir]; ok {
				cand := vm.formatCoordVnum(coord3{vm.pos.x + delta.x, vm.pos.y + delta.y, vm.pos.z + delta.z})
				if nbr, hasNbr := w.GetRoom(cand); hasNbr {
					if ex.ToVnum == "" || strings.HasPrefix(ex.ToVnum, sameZonePrefix) || strings.HasPrefix(ex.ToVnum, tmpZonePrefix) {
						ex.ToVnum = cand
					}
					if rev, okRev := reverseDir[dir]; okRev {
						if nbrEx, hasRev := nbr.Exits[rev]; hasRev {
							if nbrEx.ToVnum == "" || (nbrEx.ToVnum != vm.curVnum && (strings.HasPrefix(nbrEx.ToVnum, sameZonePrefix) || strings.HasPrefix(nbrEx.ToVnum, tmpZonePrefix))) {
								recips = append(recips, recipUpdate{nbrVnum: cand, revDir: rev})
							}
						} else if nbr.LastVisited.IsZero() {
							// Unvisited scanned stub: connect reciprocal corridor back to this visited room.
							recips = append(recips, recipUpdate{nbrVnum: cand, revDir: rev})
						}
					}
				}
			}
			existing.Exits[dir] = ex
		}
	}

	// Link reverse exit back to fromVnum when permitted by current room's exits.
	if fromVnum != "" && moveDir != "" {
		if rev, ok := reverseDir[moveDir]; ok {
			if _, hasRev := vm.pending.exits[rev]; hasRev || len(vm.pending.exits) == 0 {
				ex := existing.Exits[rev]
				ex.FromVnum = vm.curVnum
				ex.Direction = rev
				ex.ToVnum = fromVnum
				existing.Exits[rev] = ex
			}
		}
	}

	w.UpsertRoom(existing)

	// Link forward exit from previous room -> current room.
	if fromVnum != "" && moveDir != "" {
		w.SetExit(fromVnum, moveDir, vm.curVnum, "", "")
	}

	// Complete reciprocal links on already-mapped neighbors & scanned stubs.
	for _, rc := range recips {
		w.SetExit(rc.nbrVnum, rc.revDir, vm.curVnum, "", "")
	}
}

func (vm *VirtualMapper) recordScannedNeighbor(w *atlas.World, dir, nbrName string) {
	delta, ok := dirDelta[dir]
	if !ok || vm.curVnum == "" {
		return
	}
	// Only pre-map directions that actually exist from our current room.
	if len(vm.pending.exits) > 0 {
		if _, exists := vm.pending.exits[dir]; !exists {
			return
		}
	}
	nbrCoord := coord3{vm.pos.x + delta.x, vm.pos.y + delta.y, vm.pos.z + delta.z}
	nbrVnum := vm.formatCoordVnum(nbrCoord)

	nbr, exists := w.GetRoom(nbrVnum)
	if !exists {
		nbr = atlas.Room{
			MUD:      "kallisti",
			Vnum:     nbrVnum,
			AreaName: vm.effectiveArea(),
			Name:     nbrName,
			Terrain:  inferVirtualTerrain(nbrName),
			Exits:    make(map[string]atlas.Exit),
			Metadata: map[string]any{
				"vzone":   vm.zone,
				"vx":      nbrCoord.x,
				"vy":      nbrCoord.y,
				"scanned": true,
			},
		}
		if rev, ok := reverseDir[dir]; ok {
			nbr.Exits[rev] = atlas.Exit{
				FromVnum:  nbrVnum,
				Direction: rev,
				ToVnum:    vm.curVnum,
			}
		}
		w.UpsertRoom(nbr)
	} else {
		dirty := false
		if nbr.Name == "" && nbrName != "" {
			nbr.Name = nbrName
			if nbr.Terrain == "" {
				nbr.Terrain = inferVirtualTerrain(nbrName)
			}
			dirty = true
		}
		if rev, okRev := reverseDir[dir]; okRev {
			if nbr.Exits == nil {
				nbr.Exits = make(map[string]atlas.Exit)
			}
			if curRev, hasRev := nbr.Exits[rev]; hasRev {
				if curRev.ToVnum == "" {
					curRev.ToVnum = vm.curVnum
					nbr.Exits[rev] = curRev
					dirty = true
				}
			} else if nbr.LastVisited.IsZero() {
				nbr.Exits[rev] = atlas.Exit{
					FromVnum:  nbrVnum,
					Direction: rev,
					ToVnum:    vm.curVnum,
				}
				dirty = true
			}
		}
		if dirty {
			w.UpsertRoom(nbr)
		}
	}
	w.SetExit(vm.curVnum, dir, nbrVnum, "", "")
}

func (vm *VirtualMapper) formatCurrentVnum() string {
	return vm.formatCoordVnum(vm.pos)
}

func (vm *VirtualMapper) formatCoordVnum(c coord3) string {
	z := vm.zone
	if z == "" {
		z = "unknown"
	}
	if !vm.anchored {
		z = "tmp_" + strings.TrimPrefix(z, "tmp_")
	}
	return formatVirtualVnum(z, c)
}

func (vm *VirtualMapper) effectiveArea() string {
	if vm.zone == "catalaunia" || strings.HasPrefix(vm.zone, "tmp_catalaunia") {
		return "Catalaunia"
	}
	if vm.pending.area != "" && !strings.EqualFold(vm.pending.area, "Unknown") {
		return vm.pending.area
	}
	if vm.zone != "" {
		return strings.TrimPrefix(vm.zone, "tmp_")
	}
	return "Unknown"
}

func formatVirtualVnum(zone string, c coord3) string {
	if c.z != 0 {
		return fmt.Sprintf("%s%s:%d,%d,%d", virtualVnumPrefix, zone, c.x, c.y, c.z)
	}
	return fmt.Sprintf("%s%s:%d,%d", virtualVnumPrefix, zone, c.x, c.y)
}

func parseVirtualVnum(vnum string) (string, coord3, bool) {
	if !strings.HasPrefix(vnum, virtualVnumPrefix) {
		return "", coord3{}, false
	}
	body := strings.TrimPrefix(vnum, virtualVnumPrefix)
	idx := strings.LastIndex(body, ":")
	if idx <= 0 {
		return "", coord3{}, false
	}
	zone := body[:idx]
	parts := strings.Split(body[idx+1:], ",")
	if len(parts) < 2 || len(parts) > 3 {
		return "", coord3{}, false
	}
	x, err1 := strconv.Atoi(parts[0])
	y, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil {
		return "", coord3{}, false
	}
	var z int
	if len(parts) == 3 {
		var err3 error
		z, err3 = strconv.Atoi(parts[2])
		if err3 != nil {
			return "", coord3{}, false
		}
	}
	return zone, coord3{x, y, z}, true
}

func fixedVirtualAnchor(roomName string) (zone string, pos coord3, area string, ok bool) {
	switch strings.ToLower(strings.TrimSpace(roomName)) {
	case "emerging from the strange glade":
		return "catalaunia", coord3{0, -1, 0}, "Catalaunia", true
	// All 10 uniquely-named Catalaunia boss tents/war rooms (verified Euclidean grid in 224.wld + 245.wld,
	// relative to [22460] Along the River = 0,0):
	case "within aetius' tent":
		return "catalaunia", coord3{0, 10, 0}, "Catalaunia", true
	case "inside the tent of aetius' advisors":
		return "catalaunia", coord3{-1, 9, 0}, "Catalaunia", true
	case "the tent of sangiban's war counsil":
		return "catalaunia", coord3{-2, 7, 0}, "Catalaunia", true
	case "inside sangiban's tent":
		return "catalaunia", coord3{-3, 6, 0}, "Catalaunia", true
	case "the tent of theodric the goth":
		return "catalaunia", coord3{-3, 1, 0}, "Catalaunia", true
	case "the gothic war counsel":
		return "catalaunia", coord3{-2, 0, 0}, "Catalaunia", true
	case "the ostrogoth war room":
		return "catalaunia", coord3{11, 8, 0}, "Catalaunia", true
	case "war room of ardaric the goth":
		return "catalaunia", coord3{12, 7, 0}, "Catalaunia", true
	case "the yurt of attila the hun":
		return "catalaunia", coord3{11, 2, 0}, "Catalaunia", true
	case "the tent of attila's shamans":
		return "catalaunia", coord3{10, 1, 0}, "Catalaunia", true
	}
	return "", coord3{}, "", false
}

func inferZoneFromEntry(roomName, entryVnum string) string {
	lr := strings.ToLower(strings.TrimSpace(roomName))
	if strings.Contains(lr, "catalaun") || lr == "along the river" || strings.Contains(lr, "war room") ||
		strings.Contains(lr, "yurt") || strings.Contains(lr, "war couns") {
		return "catalaunia"
	}
	if strings.Contains(lr, "strange glade") {
		return "glade"
	}
	if entryVnum != "" {
		return "from_" + entryVnum
	}
	return "unknown"
}

func inferVirtualTerrain(roomName string) string {
	lr := strings.ToLower(strings.TrimSpace(roomName))
	switch {
	case strings.Contains(lr, "war room") || strings.Contains(lr, "tent") || strings.Contains(lr, "yurt") ||
		strings.Contains(lr, "war couns") || strings.Contains(lr, "pavilion"):
		return "Inside"
	case strings.Contains(lr, "river"):
		return "Water"
	case strings.Contains(lr, "glade") || strings.Contains(lr, "forest"):
		return "Forest"
	default:
		return "Field"
	}
}

func computeMinimapFingerprint(lines []string, roomName string, exits map[string]string) string {
	if len(lines) == 0 {
		return ""
	}
	// Strip common leading spaces so terminal alignment differences never alter the fingerprint.
	minIndent := -1
	for _, l := range lines {
		if strings.TrimSpace(l) == "" {
			continue
		}
		indent := len(l) - len(strings.TrimLeft(l, " "))
		if minIndent == -1 || indent < minIndent {
			minIndent = indent
		}
	}
	if minIndent < 0 {
		minIndent = 0
	}
	var norm []string
	for _, l := range lines {
		if len(l) >= minIndent {
			norm = append(norm, strings.TrimRight(l[minIndent:], " \t"))
		} else {
			norm = append(norm, strings.TrimRight(l, " \t"))
		}
	}
	var exKeys []string
	for k := range exits {
		exKeys = append(exKeys, strings.ToLower(k))
	}
	sort.Strings(exKeys)

	payload := strings.ToLower(strings.TrimSpace(roomName)) + "|" + strings.Join(exKeys, ",") + "\n" + strings.Join(norm, "\n")
	sum := sha256.Sum256([]byte(payload))
	return hex.EncodeToString(sum[:6]) // 12 hex chars (48 bits)
}

func copyStrMap(src map[string]string) map[string]string {
	if len(src) == 0 {
		return nil
	}
	dst := make(map[string]string, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func extractStringSlice(v any) []string {
	switch s := v.(type) {
	case []string:
		return append([]string(nil), s...)
	case []any:
		out := make([]string, 0, len(s))
		for _, item := range s {
			if str, ok := item.(string); ok {
				out = append(out, str)
			}
		}
		return out
	default:
		return nil
	}
}

func appendUniqueStr(list []string, val string, maxLen int) []string {
	for _, existing := range list {
		if existing == val {
			return list
		}
	}
	list = append(list, val)
	if maxLen > 0 && len(list) > maxLen {
		list = list[len(list)-maxLen:]
	}
	return list
}
