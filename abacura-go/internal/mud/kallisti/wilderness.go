package kallisti

import (
	"strconv"

	"github.com/perlsaiyan/abacura/abacura-go/internal/atlas"
)

const (
	WildernessWidth              = 351
	WildernessHeight             = 166
	WildernessUpperLeft          = 69999
	WildernessHoleVnum           = 87523
	WildernessGummtonOutsideVnum = "82298" // Gummton Outpost outside gate (14E, 130N in orienteering; 14,35 in grid)
	WildernessGummtonInsideVnum  = "69571" // Gummton Outpost inside (book cargo -> Midgaard)
)

// WildernessGrid implements Legends of Kallisti's 351x166 wilderness coordinate math
// (including the single-room hole at vnum 87523).
type WildernessGrid struct{}

var holeBlockedExits = map[string]string{
	"87172": "south",
	"87522": "east",
	"87523": "west",
	"87873": "north",
	"94739": "north",
	"94389": "west",
	"94037": "south",
}

// IsWildernessVnum reports whether vnum lies in the Kallisti wilderness range.
func (WildernessGrid) IsWildernessVnum(vnum string) bool {
	v, err := strconv.Atoi(vnum)
	return err == nil && v >= WildernessUpperLeft
}

// Point returns the (x, y) grid coordinates for a wilderness vnum.
func (WildernessGrid) Point(vnum string) (x, y int, ok bool) {
	v, err := strconv.Atoi(vnum)
	if err != nil || v < WildernessUpperLeft {
		return 0, 0, false
	}
	if v >= WildernessHoleVnum {
		v++
	}
	d := v - WildernessUpperLeft
	y = d / WildernessWidth
	x = d % WildernessWidth
	if x < 0 || x >= WildernessWidth || y < 0 || y >= WildernessHeight {
		return 0, 0, false
	}
	return x, y, true
}

// OrienteeringPoint returns Kallisti's 1-indexed (east, north) orienteering coordinates.
func (g WildernessGrid) OrienteeringPoint(vnum string) (ox, oy int, ok bool) {
	x, y, ok := g.Point(vnum)
	if !ok {
		return 0, 0, false
	}
	return x + 1, 165 - y, true
}

// VnumFromOrienteering converts Kallisti 1-indexed (east, north) orienteering coordinates back to a vnum.
func (g WildernessGrid) VnumFromOrienteering(east, north int) string {
	return g.VnumAt(east-1, 165-north)
}

// VnumAt returns the vnum at grid point (x, y), or "" if out of bounds or on the hole.
func (WildernessGrid) VnumAt(x, y int) string {
	if x < 0 || x >= WildernessWidth || y < 0 || y >= WildernessHeight {
		return ""
	}
	if y == 49 && x == 325 {
		return ""
	}
	v := WildernessUpperLeft + WildernessWidth*y + x
	if v >= WildernessHoleVnum {
		v--
	}
	return strconv.Itoa(v)
}

// Distance returns the Manhattan distance between two wilderness vnums (0 if either is non-wilderness).
func (g WildernessGrid) Distance(fromVnum, toVnum string) float64 {
	fx, fy, ok1 := g.Point(fromVnum)
	tx, ty, ok2 := g.Point(toVnum)
	if !ok1 || !ok2 {
		return 0
	}
	dx := fx - tx
	if dx < 0 {
		dx = -dx
	}
	dy := fy - ty
	if dy < 0 {
		dy = -dy
	}
	return float64(dx + dy)
}

// VirtualExits computes the N/S/E/W wilderness exits for a wilderness room vnum.
func (g WildernessGrid) VirtualExits(vnum string) map[string]atlas.Exit {
	x, y, ok := g.Point(vnum)
	if !ok {
		return nil
	}

	blocked := holeBlockedExits[vnum]
	candidates := [4]struct {
		dir    string
		nx, ny int
	}{
		{"west", x - 1, y},
		{"east", x + 1, y},
		{"north", x, y - 1},
		{"south", x, y + 1},
	}

	exits := make(map[string]atlas.Exit, 4)
	for _, c := range candidates {
		if c.dir == blocked {
			continue
		}
		to := g.VnumAt(c.nx, c.ny)
		if to == "" {
			continue
		}
		tx, ty, ok := g.Point(to)
		if !ok {
			continue
		}
		if absInt(x-tx) < 3 && absInt(y-ty) < 3 {
			exits[c.dir] = atlas.Exit{
				FromVnum:  vnum,
				Direction: c.dir,
				ToVnum:    to,
				MaxLevel:  110,
				Temporary: true,
			}
		}
	}
	return exits
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
