package atlas

import (
	"strings"

	"charm.land/lipgloss/v2"
)

// MapStyle controls how rooms are drawn on the minimap.
type MapStyle string

const (
	MapStyleAuto       MapStyle = "auto"
	MapStyleTiles      MapStyle = "tiles"
	MapStyle5x3        MapStyle = "5x3"
	MapStyle3x3        MapStyle = "3x3"
	MapStyle1x1        MapStyle = "1x1"
	MapStyleWilderness MapStyle = "wilderness"
)

type bfsPoint struct {
	vnum string
	x, y int
}

// BuildBFSGrid builds a 2D room grid centered on startVnum using an O(W*H) head-index ring queue
// (eliminating the Python O(n) list.pop(0) bottleneck).
func (w *World) BuildBFSGrid(startVnum string, width, height int) [][]*Room {
	if width <= 0 || height <= 0 {
		return nil
	}
	grid := make([][]*Room, height)
	for y := 0; y < height; y++ {
		grid[y] = make([]*Room, width)
	}

	w.mu.RLock()
	defer w.mu.RUnlock()

	if _, ok := w.rooms[startVnum]; !ok {
		return grid
	}

	cenX, cenY := width/2, height/2
	queue := make([]bfsPoint, 0, width*height)
	queue = append(queue, bfsPoint{vnum: startVnum, x: cenX, y: cenY})
	visited := make(map[string]struct{}, width*height)

	for head := 0; head < len(queue); head++ {
		pt := queue[head]
		if _, seen := visited[pt.vnum]; seen {
			continue
		}
		room, ok := w.rooms[pt.vnum]
		if !ok {
			continue
		}
		visited[pt.vnum] = struct{}{}
		if grid[pt.y][pt.x] != nil {
			continue
		}
		grid[pt.y][pt.x] = room

		checkDir := func(dir string, nx, ny int) {
			if nx < 0 || nx >= width || ny < 0 || ny >= height {
				return
			}
			var toVnum string
			if ex, ok := room.Exits[dir]; ok && ex.ToVnum != "" && ex.ToVnum != "?" {
				toVnum = ex.ToVnum
			} else if w.dynamicExits != nil {
				if dynEx, ok := w.dynamicExits(pt.vnum)[dir]; ok {
					toVnum = dynEx.ToVnum
				}
			}
			if toVnum != "" {
				if _, seen := visited[toVnum]; !seen {
					queue = append(queue, bfsPoint{vnum: toVnum, x: nx, y: ny})
				}
			}
		}

		checkDir("north", pt.x, pt.y-1)
		checkDir("south", pt.x, pt.y+1)
		checkDir("east", pt.x+1, pt.y)
		checkDir("west", pt.x-1, pt.y)
	}

	return grid
}

// RenderMap renders an ANSI-colored map centered on startVnum fitting within (charWidth x charHeight).
func (w *World) RenderMap(startVnum string, charWidth, charHeight int, style MapStyle, wilderness bool) string {
	if charWidth <= 0 || charHeight <= 0 || startVnum == "" {
		return ""
	}
	if style == "" || style == MapStyleAuto {
		if wilderness {
			style = MapStyleWilderness
		} else {
			style = MapStyle3x3
		}
	}

	switch style {
	case MapStyle5x3:
		return w.render5x3(startVnum, charWidth, charHeight)
	case MapStyle1x1:
		return w.render1x1(startVnum, charWidth, charHeight, false)
	case MapStyleWilderness:
		return w.render1x1(startVnum, charWidth, charHeight, true)
	default:
		return w.render3x3(startVnum, charWidth, charHeight)
	}
}

func (w *World) render3x3(startVnum string, charW, charH int) string {
	gw, gh := charW/3, charH/3
	if gw < 1 || gh < 1 {
		return w.render1x1(startVnum, charW, charH, false)
	}
	grid := w.BuildBFSGrid(startVnum, gw, gh)
	if len(grid) == 0 {
		return ""
	}

	var lines []string
	for _, row := range grid {
		var r0, r1, r2 strings.Builder
		for _, cell := range row {
			if cell == nil {
				r0.WriteString("   ")
				r1.WriteString("   ")
				r2.WriteString("   ")
				continue
			}
			ts := w.TerrainFor(cell.Terrain)
			bg := lipgloss.Color(ts.BG)
			base := lipgloss.NewStyle().Foreground(lipgloss.Color("#a9b1d6")).Background(bg)

			// Row 0: north exit
			nChar := " "
			if ex, ok := cell.Exits["north"]; ok {
				if ex.Locks {
					nChar = "║"
				} else {
					nChar = "│"
				}
			}
			r0.WriteString(base.Render(" " + nChar + " "))

			// Row 1: west + center + east
			wChar, eChar := " ", " "
			if ex, ok := cell.Exits["west"]; ok {
				if ex.Locks {
					wChar = "═"
				} else {
					wChar = "─"
				}
			}
			if ex, ok := cell.Exits["east"]; ok {
				if ex.Locks {
					eChar = "═"
				} else {
					eChar = "─"
				}
			}
			_, hasUp := cell.Exits["up"]
			_, hasDown := cell.Exits["down"]
			isCur := cell.Vnum == startVnum
			center := centerGlyph(isCur, hasUp, hasDown)
			cStyle := base
			if isCur {
				cStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#ff4444")).Background(bg)
			} else if hasUp || hasDown {
				cStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#ffffff")).Background(bg)
			}
			r1.WriteString(base.Render(wChar) + cStyle.Render(center) + base.Render(eChar))

			// Row 2: south exit
			sChar := " "
			if ex, ok := cell.Exits["south"]; ok {
				if ex.Locks {
					sChar = "║"
				} else {
					sChar = "│"
				}
			}
			r2.WriteString(base.Render(" " + sChar + " "))
		}
		lines = append(lines, r0.String(), r1.String(), r2.String())
	}
	return strings.Join(lines, "\n")
}

func (w *World) render5x3(startVnum string, charW, charH int) string {
	gw, gh := charW/5, charH/3
	if gw < 1 || gh < 1 {
		return w.render3x3(startVnum, charW, charH)
	}
	grid := w.BuildBFSGrid(startVnum, gw, gh)
	if len(grid) == 0 {
		return ""
	}

	var lines []string
	for _, row := range grid {
		var r0, r1, r2 strings.Builder
		for _, cell := range row {
			if cell == nil {
				r0.WriteString("     ")
				r1.WriteString("     ")
				r2.WriteString("     ")
				continue
			}
			ts := w.TerrainFor(cell.Terrain)
			bg := lipgloss.Color(ts.BG)
			base := lipgloss.NewStyle().Foreground(lipgloss.Color("#e0e0e0")).Background(bg)

			n := " "
			if _, ok := cell.Exits["north"]; ok {
				n = "|"
			}
			u := "  "
			if _, ok := cell.Exits["up"]; ok {
				u = "+ "
			}
			r0.WriteString(base.Render("  " + n + u))

			west := " ["
			if _, ok := cell.Exits["west"]; ok {
				west = "-["
			}
			east := "] "
			if _, ok := cell.Exits["east"]; ok {
				east = "]-"
			}
			mid := " "
			midStyle := base
			if cell.Vnum == startVnum {
				mid = "@"
				midStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#ff4444")).Background(bg)
			}
			r1.WriteString(base.Render(west) + midStyle.Render(mid) + base.Render(east))

			s := " "
			if _, ok := cell.Exits["south"]; ok {
				s = "|"
			}
			d := "  "
			if _, ok := cell.Exits["down"]; ok {
				d = "- "
			}
			r2.WriteString(base.Render("  " + s + d))
		}
		lines = append(lines, r0.String(), r1.String(), r2.String())
	}
	return strings.Join(lines, "\n")
}

func (w *World) render1x1(startVnum string, charW, charH int, showSymbols bool) string {
	grid := w.BuildBFSGrid(startVnum, charW, charH)
	if len(grid) == 0 {
		return ""
	}
	var lines []string
	for _, row := range grid {
		var b strings.Builder
		for _, cell := range row {
			if cell == nil {
				b.WriteString(" ")
				continue
			}
			ts := w.TerrainFor(cell.Terrain)
			bg := lipgloss.Color(ts.BG)
			if cell.Vnum == startVnum {
				b.WriteString(lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#ff4444")).Background(bg).Render("@"))
			} else if showSymbols {
				sym := ts.Symbol
				if sym == "" {
					sym = " "
				}
				b.WriteString(lipgloss.NewStyle().Foreground(lipgloss.Color(ts.FG)).Background(bg).Render(sym))
			} else {
				b.WriteString(lipgloss.NewStyle().Background(bg).Render(" "))
			}
		}
		lines = append(lines, b.String())
	}
	return strings.Join(lines, "\n")
}

func centerGlyph(current, up, down bool) string {
	switch {
	case up && down:
		return "↕"
	case up:
		return "↑"
	case down:
		return "↓"
	case current:
		return "▮"
	default:
		return "▯"
	}
}
