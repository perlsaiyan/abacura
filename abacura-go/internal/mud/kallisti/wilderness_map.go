package kallisti

import (
	"regexp"
	"strings"

	"github.com/perlsaiyan/abacura/abacura-go/internal/atlas"
)

var reWildRadarLine = regexp.MustCompile(`^\s*[\.\*\(\)\^~=\+#:,@%ox_MP]{10,}\s*$`)

// WildernessRadarParser parses Kallisti's 25x29 Wilderness ASCII overworld map
// centered on `@` and bulk-seeds the surrounding ~700 tiles with their real terrain
// into atlas.World so the TUI Kitty/Sixel map pane and A* pathfinder see full terrain
// immediately upon entering or moving through The Wilderness.
type WildernessRadarParser struct {
	grid   WildernessGrid
	vnum   string
	lines  []string
	hasAt  bool
	active bool
}

func newWildernessRadarParser() *WildernessRadarParser {
	return &WildernessRadarParser{}
}

func (p *WildernessRadarParser) Reset() {
	p.vnum = ""
	p.lines = nil
	p.hasAt = false
	p.active = false
}

// OnRoomChange prepares the parser when GMCP Room.Info reports a Wilderness vnum.
func (p *WildernessRadarParser) OnRoomChange(vnum string) {
	if !p.grid.IsWildernessVnum(vnum) {
		p.Reset()
		return
	}
	p.vnum = vnum
	p.lines = nil
	p.hasAt = false
	p.active = true
}

// OnLine accumulates contiguous ASCII overworld map lines and flushes them into w
// as soon as the block completes. Returns the number of newly seeded terrain stubs.
func (p *WildernessRadarParser) OnLine(w *atlas.World, curVnum, stripped string) int {
	if !p.grid.IsWildernessVnum(curVnum) {
		if p.active {
			p.Reset()
		}
		return 0
	}
	if p.vnum != curVnum {
		p.OnRoomChange(curVnum)
	}

	if reWildRadarLine.MatchString(stripped) {
		if len(p.lines) < 35 {
			p.lines = append(p.lines, strings.TrimRight(stripped, " \t"))
			if strings.ContainsRune(stripped, '@') {
				p.hasAt = true
			}
		}
		return 0
	}

	// Non-radar line arrived -> flush any completed radar block!
	if p.hasAt && len(p.lines) >= 7 {
		n := p.flush(w)
		p.lines = nil
		p.hasAt = false
		return n
	}
	p.lines = nil
	p.hasAt = false
	return 0
}

func (p *WildernessRadarParser) flush(w *atlas.World) int {
	if w == nil || len(p.lines) < 7 || !p.hasAt {
		return 0
	}
	cx, cy, ok := p.grid.Point(p.vnum)
	if !ok {
		return 0
	}

	// Normalize common leading indentation so row columns align cleanly.
	minIndent := -1
	for _, l := range p.lines {
		indent := len(l) - len(strings.TrimLeft(l, " "))
		if minIndent == -1 || indent < minIndent {
			minIndent = indent
		}
	}
	if minIndent < 0 {
		minIndent = 0
	}

	atRow, atCol := -1, -1
	norm := make([]string, len(p.lines))
	for r, l := range p.lines {
		s := l
		if len(s) >= minIndent {
			s = s[minIndent:]
		}
		norm[r] = s
		if c := strings.IndexByte(s, '@'); c >= 0 {
			atRow, atCol = r, c
		}
	}
	if atRow < 0 || atCol < 0 {
		return 0
	}

	stubs := make([]atlas.Room, 0, len(norm)*29)
	for r, rowStr := range norm {
		dy := r - atRow
		for c := 0; c < len(rowStr); c++ {
			ch := rowStr[c]
			if ch == '@' || ch == ' ' {
				continue
			}
			terrain := wildGlyphTerrain(ch)
			if terrain == "" {
				continue
			}
			dx := c - atCol
			tv := p.grid.VnumAt(cx+dx, cy+dy)
			if tv == "" {
				continue
			}
			stubs = append(stubs, atlas.Room{
				MUD:      "kallisti",
				Vnum:     tv,
				AreaName: "The Wilderness",
				Name:     terrain,
				Terrain:  terrain,
			})
		}
	}
	return w.UpsertTerrainStubs(stubs)
}

func wildGlyphTerrain(ch byte) string {
	switch ch {
	case '.':
		return "Field"
	case '*':
		return "Forest"
	case '(', ')':
		return "Hills"
	case '^', 'M':
		return "Mountains"
	case '~':
		return "Water"
	case '=':
		return "Bridge"
	case '+', 'P':
		return "Path"
	case '#', 'o':
		return "City"
	case ':', ',':
		return "Desert"
	case '%':
		return "Swamp"
	case 'x':
		return "Jungle"
	case '_':
		return "Snow"
	default:
		return ""
	}
}
