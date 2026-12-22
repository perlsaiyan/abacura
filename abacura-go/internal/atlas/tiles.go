package atlas

import (
	"image"
	"image/color"
	"strconv"
	"strings"
)

// RenderTileImage renders the BFS map around startVnum as a crisp pixel-art RGBA image
// sized to match a terminal cell box (cellW x cellH, assuming ~1:2 terminal cell aspect ratio).
// tilePx controls zoom level (typical values: 16, 24, 32, 40; defaults to 24).
func (w *World) RenderTileImage(startVnum string, cellW, cellH, tilePx int) *image.RGBA {
	if startVnum == "" || cellW <= 0 || cellH <= 0 {
		return nil
	}
	if tilePx < 12 {
		tilePx = 24
	}
	if tilePx > 64 {
		tilePx = 64
	}

	// Cap pixel canvas to a fast, crisp budget so full-screen F8 Kitty/Sixel uploads stay instant (<15ms).
	gridW, gridH := tileGridDims(cellW, cellH, tilePx)
	grid := w.BuildBFSGrid(startVnum, gridW, gridH)
	if len(grid) == 0 {
		return nil
	}

	// Render exact canvas dimensions matching grid * tilePx so FitContain keeps square tiles crisp!
	canvasW := gridW * tilePx
	canvasH := gridH * tilePx
	img := image.NewRGBA(image.Rect(0, 0, canvasW, canvasH))

	// Check if we're in an open-world Wilderness grid -> render seamless terrain-blended biome tiles!
	if center := grid[gridH/2][gridW/2]; center != nil && isWildernessRoom(center) {
		w.renderWildernessTileImage(img, grid, startVnum, tilePx)
		return img
	}

	// Fill warm Catppuccin Mocha Mantle cartography canvas background + subtle grid dots.
	bgCol := color.RGBA{R: 24, G: 24, B: 37, A: 255}
	dotCol := color.RGBA{R: 49, G: 50, B: 68, A: 255}
	fillRect(img, 0, 0, canvasW, canvasH, bgCol)
	for gy := 0; gy < gridH; gy++ {
		for gx := 0; gx < gridW; gx++ {
			img.SetRGBA(gx*tilePx+tilePx/2, gy*tilePx+tilePx/2, dotCol)
		}
	}

	pad := max(2, tilePx/5)
	corridorW := max(2, tilePx/6)
	corridorCol := color.RGBA{R: 138, G: 148, B: 178, A: 255}
	doorCol := color.RGBA{R: 196, G: 138, B: 74, A: 255}
	lockCol := color.RGBA{R: 245, G: 196, B: 72, A: 255}

	// Pass 1: Draw exit corridors under room tiles.
	for gy, row := range grid {
		for gx, room := range row {
			if room == nil {
				continue
			}
			cx := gx*tilePx + tilePx/2
			cy := gy*tilePx + tilePx/2
			x0 := gx * tilePx
			y0 := gy * tilePx

			if ex, ok := room.Exits["north"]; ok {
				fillRect(img, cx-corridorW/2, y0, cx+corridorW/2+1, cy, corridorCol)
				drawDoorBar(img, cx-corridorW-1, y0+1, cx+corridorW+2, y0+3, ex, doorCol, lockCol)
			}
			if ex, ok := room.Exits["south"]; ok {
				fillRect(img, cx-corridorW/2, cy, cx+corridorW/2+1, y0+tilePx, corridorCol)
				drawDoorBar(img, cx-corridorW-1, y0+tilePx-3, cx+corridorW+2, y0+tilePx-1, ex, doorCol, lockCol)
			}
			if ex, ok := room.Exits["west"]; ok {
				fillRect(img, x0, cy-corridorW/2, cx, cy+corridorW/2+1, corridorCol)
				drawDoorBar(img, x0+1, cy-corridorW-1, x0+3, cy+corridorW+2, ex, doorCol, lockCol)
			}
			if ex, ok := room.Exits["east"]; ok {
				fillRect(img, cx, cy-corridorW/2, x0+tilePx, cy+corridorW/2+1, corridorCol)
				drawDoorBar(img, x0+tilePx-3, cy-corridorW-1, x0+tilePx-1, cy+corridorW+2, ex, doorCol, lockCol)
			}
		}
	}

	// Pass 2: Draw beveled terrain room tiles, textures, and room feature icons.
	for gy, row := range grid {
		for gx, room := range row {
			if room == nil {
				continue
			}
			ts := w.TerrainFor(room.Terrain)
			base := parseHexRGBA(ts.BG, color.RGBA{R: 58, G: 68, B: 88, A: 255})
			accent := parseHexRGBA(ts.FG, lighten(base, 40))

			rx0 := gx*tilePx + pad
			ry0 := gy*tilePx + pad
			rx1 := (gx+1)*tilePx - pad
			ry1 := (gy+1)*tilePx - pad
			if rx1 <= rx0+2 || ry1 <= ry0+2 {
				rx0, ry0 = gx*tilePx+1, gy*tilePx+1
				rx1, ry1 = (gx+1)*tilePx-1, (gy+1)*tilePx-1
			}

			// Drop shadow + base fill + subtle 1px top/left highlight bevel.
			fillRect(img, rx0+1, ry0+1, rx1+1, ry1+1, color.RGBA{R: 10, G: 10, B: 16, A: 255})
			fillRect(img, rx0, ry0, rx1, ry1, base)
			drawBevel(img, rx0, ry0, rx1, ry1, lighten(base, 35), darken(base, 35))

			// Terrain procedural micro-texture.
			drawTerrainTexture(img, rx0+1, ry0+1, rx1-1, ry1-1, room.Terrain, accent, base)

			// Up / Down stair chevrons in top-right / bottom-right corners.
			if _, hasUp := room.Exits["up"]; hasUp {
				drawUpMarker(img, rx1-4, ry0+2, color.RGBA{R: 255, G: 255, B: 255, A: 255})
			}
			if _, hasDown := room.Exits["down"]; hasDown {
				drawDownMarker(img, rx1-4, ry1-4, color.RGBA{R: 255, G: 255, B: 255, A: 255})
			}

			// Feature badges (bank, recall, deathtrap).
			if room.Bank {
				fillRect(img, rx0+2, ry0+2, rx0+5, ry0+5, color.RGBA{R: 255, G: 215, B: 64, A: 255})
			} else if room.SetRecall {
				fillRect(img, rx0+2, ry0+2, rx0+5, ry0+5, color.RGBA{R: 125, G: 207, B: 255, A: 255})
			}
			if room.Deathtrap {
				drawCross(img, (rx0+rx1)/2, (ry0+ry1)/2, 3, color.RGBA{R: 255, G: 40, B: 40, A: 255})
			}

			// Current room glowing beacon + bright frame.
			if room.Vnum == startVnum {
				drawRectBorder(img, rx0-1, ry0-1, rx1+1, ry1+1, color.RGBA{R: 255, G: 100, B: 110, A: 255})
				cx, cy := (rx0+rx1)/2, (ry0+ry1)/2
				r := max(2, (rx1-rx0)/4)
				drawDiamond(img, cx, cy, r+1, color.RGBA{R: 255, G: 230, B: 120, A: 255})
				drawDiamond(img, cx, cy, r, color.RGBA{R: 255, G: 55, B: 65, A: 255})
				img.SetRGBA(cx, cy, color.RGBA{R: 255, G: 255, B: 255, A: 255})
			}
		}
	}

	return img
}

func isWildernessRoom(r *Room) bool {
	if r == nil {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(r.AreaName), "The Wilderness")
}

// biomeClass normalizes Kallisti terrain names into coarse visual biome groups for seamless autotiling.
func biomeClass(terrain string) string {
	lower := strings.ToLower(strings.TrimSpace(terrain))
	switch {
	case strings.Contains(lower, "water") || strings.Contains(lower, "ocean") || strings.Contains(lower, "river") || strings.Contains(lower, "lake") || strings.Contains(lower, "shallow") || strings.Contains(lower, "deep"):
		return "water"
	case strings.Contains(lower, "forest") || strings.Contains(lower, "jungle") || strings.Contains(lower, "woods") || strings.Contains(lower, "lush"):
		return "forest"
	case strings.Contains(lower, "mountain") || strings.Contains(lower, "peak") || strings.Contains(lower, "crag"):
		return "mountain"
	case strings.Contains(lower, "hill"):
		return "hills"
	case strings.Contains(lower, "swamp") || strings.Contains(lower, "marsh") || strings.Contains(lower, "bog"):
		return "swamp"
	case strings.Contains(lower, "desert") || strings.Contains(lower, "sand") || strings.Contains(lower, "dune") || strings.Contains(lower, "beach"):
		return "desert"
	case strings.Contains(lower, "bridge"):
		return "bridge"
	case strings.Contains(lower, "path") || strings.Contains(lower, "road"):
		return "path"
	case strings.Contains(lower, "city") || strings.Contains(lower, "town") || strings.Contains(lower, "inside"):
		return "city"
	case strings.Contains(lower, "field") || strings.Contains(lower, "plain") || strings.Contains(lower, "grass") || strings.Contains(lower, "meadow"):
		return "field"
	default:
		return lower
	}
}

func hashTile(s string) uint32 {
	var h uint32 = 2166136261
	for i := 0; i < len(s); i++ {
		h ^= uint32(s[i])
		h *= 16777619
	}
	return h
}

func blendRGBA(a, b color.RGBA, num, den int) color.RGBA {
	return color.RGBA{
		R: uint8((int(a.R)*(den-num) + int(b.R)*num) / den),
		G: uint8((int(a.G)*(den-num) + int(b.G)*num) / den),
		B: uint8((int(a.B)*(den-num) + int(b.B)*num) / den),
		A: 255,
	}
}

func shiftRGB(c color.RGBA, dr, dg, db int) color.RGBA {
	return color.RGBA{
		R: clampU8(int(c.R) + dr),
		G: clampU8(int(c.G) + dg),
		B: clampU8(int(c.B) + db),
		A: 255,
	}
}

// renderWildernessTileImage draws contiguous, zero-gap Wilderness overworld tiles with
// 4-neighbor biome grouping, shoreline/transition blending, and deterministic per-tile variety.
func (w *World) renderWildernessTileImage(img *image.RGBA, grid [][]*Room, startVnum string, tilePx int) {
	gridH := len(grid)
	gridW := len(grid[0])
	canvasW := gridW * tilePx
	canvasH := gridH * tilePx

	// Unexplored fog-of-war backdrop (Catppuccin Mocha Crust with subtle dot texture).
	fogCol := color.RGBA{R: 20, G: 21, B: 32, A: 255}
	fogDot := color.RGBA{R: 36, G: 38, B: 54, A: 255}
	fillRect(img, 0, 0, canvasW, canvasH, fogCol)
	for gy := 0; gy < gridH; gy++ {
		for gx := 0; gx < gridW; gx++ {
			if grid[gy][gx] == nil {
				img.SetRGBA(gx*tilePx+tilePx/2, gy*tilePx+tilePx/2, fogDot)
			}
		}
	}

	// Precompute base colors and biome classes for O(1) neighbor lookups.
	biomes := make([][]string, gridH)
	bases := make([][]color.RGBA, gridH)
	accents := make([][]color.RGBA, gridH)
	hashes := make([][]uint32, gridH)

	for gy := 0; gy < gridH; gy++ {
		biomes[gy] = make([]string, gridW)
		bases[gy] = make([]color.RGBA, gridW)
		accents[gy] = make([]color.RGBA, gridW)
		hashes[gy] = make([]uint32, gridW)
		for gx := 0; gx < gridW; gx++ {
			r := grid[gy][gx]
			if r == nil {
				continue
			}
			b := biomeClass(r.Terrain)
			biomes[gy][gx] = b
			h := hashTile(r.Vnum)
			hashes[gy][gx] = h
			base, accent := wildernessBiomePalette(w, r.Terrain, b)
			// Subtle organic per-tile shade shift (±6 RGB) so large plains/forests don't look flat.
			jitter := int(h%13) - 6
			bases[gy][gx] = shiftRGB(base, jitter, jitter, jitter/2)
			accents[gy][gx] = accent
		}
	}

	neighborBiome := func(gx, gy int) (string, color.RGBA, bool) {
		if gy < 0 || gy >= gridH || gx < 0 || gx >= gridW || grid[gy][gx] == nil {
			return "", fogCol, false
		}
		return biomes[gy][gx], bases[gy][gx], true
	}

	// Pass 1: Edge-to-edge terrain fills + grouped interior shading + smooth biome borders.
	seamW := max(1, tilePx/10)
	shoreW := max(2, tilePx/7)

	for gy := 0; gy < gridH; gy++ {
		for gx := 0; gx < gridW; gx++ {
			r := grid[gy][gx]
			if r == nil {
				continue
			}
			x0, y0 := gx*tilePx, gy*tilePx
			x1, y1 := x0+tilePx, y0+tilePx
			b := biomes[gy][gx]
			base := bases[gy][gx]
			accent := accents[gy][gx]
			h := hashes[gy][gx]

			nB, nCol, nOK := neighborBiome(gx, gy-1)
			sB, sCol, sOK := neighborBiome(gx, gy+1)
			wB, wCol, wOK := neighborBiome(gx-1, gy)
			eB, eCol, eOK := neighborBiome(gx+1, gy)

			sameCount := 0
			if nOK && nB == b {
				sameCount++
			}
			if sOK && sB == b {
				sameCount++
			}
			if wOK && wB == b {
				sameCount++
			}
			if eOK && eB == b {
				sameCount++
			}

			// Interior depth: tiles completely surrounded by the same biome get richer/deeper tone.
			fillBase := base
			if sameCount == 4 {
				switch b {
				case "water":
					fillBase = darken(base, 14)
				case "forest":
					fillBase = darken(base, 12)
				case "mountain":
					fillBase = darken(base, 10)
				case "field":
					fillBase = lighten(base, 4)
				}
			} else if sameCount <= 1 && b == "water" {
				fillBase = lighten(base, 12)
			}

			fillRect(img, x0, y0, x1, y1, fillBase)

			// Seamless biome border transitions (shoreline foam on water, soft blend between land biomes,
			// crisp dark edge against unexplored fog-of-war).
			drawEdge := func(side string, nb string, nc color.RGBA, ok bool) {
				if ok && nb == b {
					return
				}
				var ex0, ey0, ex1, ey1 int
				wPx := seamW
				var col color.RGBA
				if !ok {
					col = darken(fillBase, 26)
					wPx = 1
				} else if b == "water" && nb != "water" {
					// Bright shallow shoreline + subtle coastal rim where water meets land.
					col = blendRGBA(lighten(fillBase, 42), nc, 2, 5)
					wPx = shoreW
				} else if b != "water" && nb == "water" {
					// Sandy/damp bank where land meets water.
					col = blendRGBA(fillBase, color.RGBA{R: 176, G: 158, B: 112, A: 255}, 2, 5)
					wPx = max(1, shoreW-1)
				} else {
					// Soft biome seam between differing land terrains.
					col = blendRGBA(fillBase, nc, 2, 5)
					wPx = seamW
				}
				switch side {
				case "n":
					ex0, ey0, ex1, ey1 = x0, y0, x1, y0+wPx
				case "s":
					ex0, ey0, ex1, ey1 = x0, y1-wPx, x1, y1
				case "w":
					ex0, ey0, ex1, ey1 = x0, y0, x0+wPx, y1
				case "e":
					ex0, ey0, ex1, ey1 = x1-wPx, y0, x1, y1
				}
				fillRect(img, ex0, ey0, ex1, ey1, col)
			}

			drawEdge("n", nB, nCol, nOK)
			drawEdge("s", sB, sCol, sOK)
			drawEdge("w", wB, wCol, wOK)
			drawEdge("e", eB, eCol, eOK)

			// Procedural biome artwork varied by tile hash & interior grouping.
			drawWildernessBiomeArt(img, x0, y0, x1, y1, b, fillBase, accent, h, sameCount)

			// Special room overlays (portals/entrances like Gummton Outpost, banks, recall, deathtraps).
			for dir := range r.Exits {
				if dir != "north" && dir != "south" && dir != "east" && dir != "west" && dir != "up" && dir != "down" {
					// Custom portal/outpost entrance marker (bright cyan arch)
					cx, cy := (x0+x1)/2, (y0+y1)/2
					drawRectBorder(img, cx-3, cy-3, cx+4, cy+4, color.RGBA{R: 137, G: 220, B: 235, A: 255})
					fillRect(img, cx-1, cy-1, cx+2, cy+2, color.RGBA{R: 203, G: 166, B: 247, A: 255})
					break
				}
			}
			if r.Bank {
				fillRect(img, x0+2, y0+2, x0+5, y0+5, color.RGBA{R: 255, G: 215, B: 64, A: 255})
			} else if r.SetRecall {
				fillRect(img, x0+2, y0+2, x0+5, y0+5, color.RGBA{R: 125, G: 207, B: 255, A: 255})
			}
			if r.Deathtrap {
				drawCross(img, (x0+x1)/2, (y0+y1)/2, 3, color.RGBA{R: 255, G: 40, B: 40, A: 255})
			}

			// Current player location: bright animated-style compass diamond with crisp halo.
			if r.Vnum == startVnum {
				cx, cy := (x0+x1)/2, (y0+y1)/2
				rad := max(3, tilePx/4)
				drawDiamond(img, cx, cy, rad+2, color.RGBA{R: 20, G: 20, B: 30, A: 255})
				drawDiamond(img, cx, cy, rad+1, color.RGBA{R: 255, G: 232, B: 120, A: 255})
				drawDiamond(img, cx, cy, rad, color.RGBA{R: 243, G: 72, B: 92, A: 255})
				img.SetRGBA(cx, cy, color.RGBA{R: 255, G: 255, B: 255, A: 255})
			}
		}
	}
}

func wildernessBiomePalette(w *World, terrain, biome string) (base, accent color.RGBA) {
	switch biome {
	case "field":
		return color.RGBA{R: 92, G: 142, B: 74, A: 255}, color.RGBA{R: 146, G: 194, B: 108, A: 255}
	case "forest":
		return color.RGBA{R: 42, G: 88, B: 52, A: 255}, color.RGBA{R: 78, G: 138, B: 78, A: 255}
	case "hills":
		return color.RGBA{R: 128, G: 112, B: 78, A: 255}, color.RGBA{R: 168, G: 150, B: 108, A: 255}
	case "mountain":
		return color.RGBA{R: 96, G: 94, B: 106, A: 255}, color.RGBA{R: 224, G: 230, B: 240, A: 255}
	case "water":
		return color.RGBA{R: 40, G: 98, B: 158, A: 255}, color.RGBA{R: 120, G: 186, B: 236, A: 255}
	case "swamp":
		return color.RGBA{R: 62, G: 84, B: 64, A: 255}, color.RGBA{R: 110, G: 136, B: 88, A: 255}
	case "desert":
		return color.RGBA{R: 186, G: 160, B: 102, A: 255}, color.RGBA{R: 218, G: 196, B: 136, A: 255}
	case "bridge":
		return color.RGBA{R: 136, G: 96, B: 62, A: 255}, color.RGBA{R: 182, G: 140, B: 96, A: 255}
	case "path":
		return color.RGBA{R: 150, G: 130, B: 98, A: 255}, color.RGBA{R: 186, G: 168, B: 134, A: 255}
	case "city":
		return color.RGBA{R: 124, G: 126, B: 142, A: 255}, color.RGBA{R: 180, G: 184, B: 204, A: 255}
	default:
		ts := w.TerrainFor(terrain)
		b := parseHexRGBA(ts.BG, color.RGBA{R: 72, G: 96, B: 72, A: 255})
		a := parseHexRGBA(ts.FG, lighten(b, 40))
		return b, a
	}
}

func drawWildernessBiomeArt(img *image.RGBA, x0, y0, x1, y1 int, biome string, base, accent color.RGBA, h uint32, sameCount int) {
	w, ht := x1-x0, y1-y0
	if w < 6 || ht < 6 {
		return
	}
	switch biome {
	case "field":
		// Varied grass tufts & occasional tiny wildflowers so open plains feel alive.
		tuft := lighten(base, 24)
		shade := darken(base, 14)
		nTufts := 2 + int(h%3)
		for i := 0; i < nTufts; i++ {
			sh := h >> uint(i*5)
			px := x0 + 2 + int(sh%uint32(max(1, w-4)))
			py := y0 + 2 + int((sh>>3)%uint32(max(1, ht-4)))
			img.SetRGBA(px, py, tuft)
			if px+1 < x1-1 {
				img.SetRGBA(px+1, py+1, shade)
			}
			if py-1 > y0 {
				img.SetRGBA(px, py-1, accent)
			}
		}
		if h%7 == 0 {
			// Subtle wildflower speck (gold or lavender)
			fx := x0 + 3 + int((h>>7)%uint32(max(1, w-6)))
			fy := y0 + 3 + int((h>>11)%uint32(max(1, ht-6)))
			fCol := color.RGBA{R: 249, G: 226, B: 175, A: 255}
			if h%14 == 0 {
				fCol = color.RGBA{R: 203, G: 166, B: 247, A: 255}
			}
			img.SetRGBA(fx, fy, fCol)
		}

	case "forest":
		// Clustered round tree canopies — denser & darker inside deep woods (`sameCount >= 3`).
		canopyHi := accent
		canopyMid := lighten(base, 16)
		trunk := color.RGBA{R: 64, G: 46, B: 32, A: 255}
		trees := 2
		if sameCount >= 3 {
			trees = 3
		}
		for i := 0; i < trees; i++ {
			sh := h >> uint(i*6)
			cx := x0 + 3 + int(sh%uint32(max(1, w-6)))
			cy := y0 + 3 + int((sh>>4)%uint32(max(1, ht-6)))
			r := max(2, w/6)
			fillRect(img, cx-r, cy-r+1, cx+r+1, cy+r, canopyMid)
			fillRect(img, cx-r+1, cy-r, cx+r, cy+r-1, canopyHi)
			if cy+r < y1 {
				img.SetRGBA(cx, cy+r, trunk)
			}
		}

	case "hills":
		// Soft rolling hill mound arc with warm sunlit top and shaded base.
		cx := x0 + w/2 + int(h%3) - 1
		by := y0 + (ht*2)/3
		hw := max(3, w/3)
		hi := accent
		lo := darken(base, 22)
		for dx := -hw; dx <= hw; dx++ {
			arch := (hw*hw - dx*dx) / max(1, hw*2)
			py := by - arch
			if cx+dx >= x0 && cx+dx < x1 && py >= y0 && py < y1 {
				img.SetRGBA(cx+dx, py, hi)
				if py+1 < y1 {
					img.SetRGBA(cx+dx, py+1, lighten(base, 14))
				}
				if by+1 < y1 {
					img.SetRGBA(cx+dx, by+1, lo)
				}
			}
		}

	case "mountain":
		// Crisp jagged peak with snow cap + dark cliff shadow (distinct from passable hills).
		cx := x0 + w/2 + int(h%3) - 1
		topY := y0 + 2
		botY := y1 - 2
		peakH := max(4, botY-topY)
		rockHi := lighten(base, 26)
		rockLo := darken(base, 32)
		snow := accent
		for dy := 0; dy < peakH; dy++ {
			span := (dy * (w / 2)) / max(1, peakH)
			y := topY + dy
			if dy < max(2, peakH/3) {
				fillRect(img, cx-span, y, cx+span+1, y+1, snow)
			} else {
				fillRect(img, cx-span, y, cx+1, y+1, rockHi)
				fillRect(img, cx+1, y, cx+span+1, y+1, rockLo)
			}
		}

	case "water":
		// Gentle horizontal shimmer ripples staggered by tile hash.
		wave := accent
		deep := darken(base, 14)
		for row := 0; row < 2; row++ {
			sh := h >> uint(row*7)
			wy := y0 + 3 + row*(ht/2) + int(sh%3)
			wx := x0 + 2 + int((sh>>3)%uint32(max(1, w-7)))
			if wy < y1-1 {
				fillRect(img, wx, wy, min(x1-1, wx+4), wy+1, wave)
				if wy+1 < y1 {
					fillRect(img, wx+1, wy+1, min(x1-1, wx+4), wy+2, deep)
				}
			}
		}

	case "swamp":
		pool := color.RGBA{R: 46, G: 76, B: 82, A: 255}
		reed := accent
		px := x0 + 2 + int(h%uint32(max(1, w-7)))
		py := y0 + 3 + int((h>>4)%uint32(max(1, ht-6)))
		fillRect(img, px, py, min(x1-1, px+5), min(y1-1, py+2), pool)
		img.SetRGBA(min(x1-2, px+1), max(y0+1, py-1), reed)
		img.SetRGBA(min(x1-2, px+3), max(y0+1, py-1), reed)

	case "desert":
		// Windblown dune ripple.
		dune := accent
		dy := y0 + ht/2 + int(h%3) - 1
		for dx := 2; dx < w-2; dx++ {
			waveY := dy + ((dx / 3) % 2)
			if waveY < y1-1 {
				img.SetRGBA(x0+dx, waveY, dune)
			}
		}

	case "bridge":
		plank := darken(base, 26)
		rail := accent
		fillRect(img, x0, y0+1, x1, y0+2, rail)
		fillRect(img, x0, y1-2, x1, y1-1, rail)
		for px := x0 + 2; px < x1; px += 3 {
			fillRect(img, px, y0+2, px+1, y1-2, plank)
		}

	case "city":
		roof := accent
		wall := darken(base, 20)
		fillRect(img, x0+3, y0+3, x1-3, y1-3, wall)
		fillRect(img, x0+4, y0+4, x1-4, y0+4+(ht-8)/2, roof)
	}
}

func drawDoorBar(img *image.RGBA, x0, y0, x1, y1 int, ex Exit, doorCol, lockCol color.RGBA) {
	if ex.Locks {
		fillRect(img, x0, y0, x1, y1, lockCol)
	} else if ex.Closes || ex.Door != "" {
		fillRect(img, x0, y0, x1, y1, doorCol)
	}
}

func drawTerrainTexture(img *image.RGBA, x0, y0, x1, y1 int, terrain string, accent, base color.RGBA) {
	w, h := x1-x0, y1-y0
	if w < 4 || h < 4 {
		return
	}
	lower := strings.ToLower(terrain)
	switch {
	case strings.Contains(lower, "water") || strings.Contains(lower, "ocean") || strings.Contains(lower, "shallow") || strings.Contains(lower, "deep"):
		wave := lighten(base, 45)
		for y := y0 + 2; y < y1-1; y += 3 {
			for x := x0 + 1; x < x1-1; x += 4 {
				img.SetRGBA(x, y, wave)
				if x+1 < x1-1 {
					img.SetRGBA(x+1, y, wave)
				}
			}
		}
	case strings.Contains(lower, "forest") || strings.Contains(lower, "jungle") || strings.Contains(lower, "lush"):
		leaf := accent
		for y := y0 + 1; y < y1-1; y += 4 {
			for x := x0 + 1 + ((y/4)%2)*2; x < x1-2; x += 4 {
				fillRect(img, x, y, x+2, y+2, leaf)
			}
		}
	case strings.Contains(lower, "mountain") || strings.Contains(lower, "peak") || strings.Contains(lower, "hills"):
		cx := (x0 + x1) / 2
		peak := lighten(accent, 50)
		for dy := 0; dy < min(4, h/2); dy++ {
			fillRect(img, cx-dy, y0+2+dy, cx+dy+1, y0+3+dy, peak)
		}
	case strings.Contains(lower, "city") || strings.Contains(lower, "inside") || strings.Contains(lower, "bridge"):
		stone := lighten(base, 22)
		for y := y0 + 2; y < y1-1; y += 3 {
			for x := x0 + 2; x < x1-1; x += 4 {
				img.SetRGBA(x, y, stone)
			}
		}
	case strings.Contains(lower, "lava"):
		ember := color.RGBA{R: 255, G: 195, B: 40, A: 255}
		for y := y0 + 2; y < y1-1; y += 4 {
			for x := x0 + 2; x < x1-1; x += 4 {
				img.SetRGBA(x, y, ember)
			}
		}
	}
}

func fillRect(img *image.RGBA, x0, y0, x1, y1 int, c color.RGBA) {
	b := img.Bounds()
	x0 = max(b.Min.X, x0)
	y0 = max(b.Min.Y, y0)
	x1 = min(b.Max.X, x1)
	y1 = min(b.Max.Y, y1)
	if x0 >= x1 || y0 >= y1 {
		return
	}
	for y := y0; y < y1; y++ {
		off := img.PixOffset(x0, y)
		for x := x0; x < x1; x++ {
			img.Pix[off] = c.R
			img.Pix[off+1] = c.G
			img.Pix[off+2] = c.B
			img.Pix[off+3] = c.A
			off += 4
		}
	}
}

func drawBevel(img *image.RGBA, x0, y0, x1, y1 int, hi, lo color.RGBA) {
	for x := x0; x < x1; x++ {
		img.SetRGBA(x, y0, hi)
		img.SetRGBA(x, y1-1, lo)
	}
	for y := y0; y < y1; y++ {
		img.SetRGBA(x0, y, hi)
		img.SetRGBA(x1-1, y, lo)
	}
}

func drawRectBorder(img *image.RGBA, x0, y0, x1, y1 int, c color.RGBA) {
	b := img.Bounds()
	for x := max(b.Min.X, x0); x < min(b.Max.X, x1); x++ {
		if y0 >= b.Min.Y && y0 < b.Max.Y {
			img.SetRGBA(x, y0, c)
		}
		if y1-1 >= b.Min.Y && y1-1 < b.Max.Y {
			img.SetRGBA(x, y1-1, c)
		}
	}
	for y := max(b.Min.Y, y0); y < min(b.Max.Y, y1); y++ {
		if x0 >= b.Min.X && x0 < b.Max.X {
			img.SetRGBA(x0, y, c)
		}
		if x1-1 >= b.Min.X && x1-1 < b.Max.X {
			img.SetRGBA(x1-1, y, c)
		}
	}
}

func drawDiamond(img *image.RGBA, cx, cy, r int, c color.RGBA) {
	b := img.Bounds()
	for dy := -r; dy <= r; dy++ {
		span := r - abs(dy)
		for dx := -span; dx <= span; dx++ {
			x, y := cx+dx, cy+dy
			if x >= b.Min.X && x < b.Max.X && y >= b.Min.Y && y < b.Max.Y {
				img.SetRGBA(x, y, c)
			}
		}
	}
}

func drawCross(img *image.RGBA, cx, cy, r int, c color.RGBA) {
	b := img.Bounds()
	for d := -r; d <= r; d++ {
		for _, pt := range [2][2]int{{cx + d, cy + d}, {cx + d, cy - d}} {
			if pt[0] >= b.Min.X && pt[0] < b.Max.X && pt[1] >= b.Min.Y && pt[1] < b.Max.Y {
				img.SetRGBA(pt[0], pt[1], c)
			}
		}
	}
}

func drawUpMarker(img *image.RGBA, cx, y0 int, c color.RGBA) {
	img.SetRGBA(cx, y0, c)
	img.SetRGBA(cx-1, y0+1, c)
	img.SetRGBA(cx, y0+1, c)
	img.SetRGBA(cx+1, y0+1, c)
}

func drawDownMarker(img *image.RGBA, cx, y0 int, c color.RGBA) {
	img.SetRGBA(cx-1, y0, c)
	img.SetRGBA(cx, y0, c)
	img.SetRGBA(cx+1, y0, c)
	img.SetRGBA(cx, y0+1, c)
}

func parseHexRGBA(hex string, fallback color.RGBA) color.RGBA {
	s := strings.TrimPrefix(strings.TrimSpace(hex), "#")
	if len(s) != 6 {
		return fallback
	}
	v, err := strconv.ParseUint(s, 16, 32)
	if err != nil {
		return fallback
	}
	return color.RGBA{
		R: uint8((v >> 16) & 0xff),
		G: uint8((v >> 8) & 0xff),
		B: uint8(v & 0xff),
		A: 255,
	}
}

func lighten(c color.RGBA, delta int) color.RGBA {
	return color.RGBA{
		R: clampU8(int(c.R) + delta),
		G: clampU8(int(c.G) + delta),
		B: clampU8(int(c.B) + delta),
		A: 255,
	}
}

func darken(c color.RGBA, delta int) color.RGBA {
	return color.RGBA{
		R: clampU8(int(c.R) - delta),
		G: clampU8(int(c.G) - delta),
		B: clampU8(int(c.B) - delta),
		A: 255,
	}
}

func clampU8(v int) uint8 {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return uint8(v)
}

func tileGridDims(cellW, cellH, tilePx int) (gridW, gridH int) {
	const maxCanvasW = 560
	const maxCanvasH = 384
	if tilePx < 12 {
		tilePx = 24
	}
	if tilePx > 64 {
		tilePx = 64
	}
	pxW := max(tilePx*3, cellW*8)
	pxH := max(tilePx*3, cellH*16)
	if pxW > maxCanvasW || pxH > maxCanvasH {
		scaleW := float64(maxCanvasW) / float64(pxW)
		scaleH := float64(maxCanvasH) / float64(pxH)
		scale := min(scaleW, scaleH)
		pxW = max(tilePx*3, int(float64(pxW)*scale))
		pxH = max(tilePx*3, int(float64(pxH)*scale))
	}
	gridW = max(3, pxW/tilePx)
	gridH = max(3, pxH/tilePx)
	if gridW%2 == 0 && gridW > 3 {
		gridW--
	}
	if gridH%2 == 0 && gridH > 3 {
		gridH--
	}
	return gridW, gridH
}

// RoomAtCell maps a relative mouse click (relCol, relRow) inside a map viewport (cellW x cellH)
// back to the exact Room under the cursor across all map styles (tiles, 5x3, 3x3, 1x1, wilderness).
func (w *World) RoomAtCell(startVnum string, cellW, cellH, relCol, relRow int, style MapStyle, tilePx int, wilderness bool) (Room, bool) {
	if startVnum == "" || cellW <= 0 || cellH <= 0 || relCol < 0 || relRow < 0 || relCol >= cellW || relRow >= cellH {
		return Room{}, false
	}
	if style == "" || style == MapStyleAuto {
		if wilderness {
			style = MapStyleWilderness
		} else {
			style = MapStyle3x3
		}
	}

	var gw, gh, gx, gy int
	switch style {
	case MapStyleTiles:
		if tilePx < 12 {
			tilePx = 24
		}
		if tilePx > 64 {
			tilePx = 64
		}
		gw, gh = tileGridDims(cellW, cellH, tilePx)
		// Account for Bubble Tea FitContain letterboxing inside the cell box (~1:2 cell aspect).
		boxW := float64(cellW) * 8.0
		boxH := float64(cellH) * 16.0
		imgW := float64(gw * tilePx)
		imgH := float64(gh * tilePx)
		scale := min(boxW/imgW, boxH/imgH)
		drawW := imgW * scale
		drawH := imgH * scale
		offX := (boxW - drawW) / 2.0
		offY := (boxH - drawH) / 2.0
		clickX := (float64(relCol) + 0.5) * 8.0
		clickY := (float64(relRow) + 0.5) * 16.0
		if clickX < offX || clickX >= offX+drawW || clickY < offY || clickY >= offY+drawH {
			return Room{}, false
		}
		gx = int(((clickX - offX) / drawW) * float64(gw))
		gy = int(((clickY - offY) / drawH) * float64(gh))
	case MapStyle5x3:
		gw, gh = cellW/5, cellH/3
		if gw < 1 || gh < 1 {
			return w.RoomAtCell(startVnum, cellW, cellH, relCol, relRow, MapStyle3x3, tilePx, wilderness)
		}
		gx, gy = relCol/5, relRow/3
	case MapStyle1x1, MapStyleWilderness:
		gw, gh = cellW, cellH
		gx, gy = relCol, relRow
	default: // 3x3
		gw, gh = cellW/3, cellH/3
		if gw < 1 || gh < 1 {
			gw, gh = cellW, cellH
			gx, gy = relCol, relRow
		} else {
			gx, gy = relCol/3, relRow/3
		}
	}

	if gx < 0 || gx >= gw || gy < 0 || gy >= gh {
		return Room{}, false
	}
	grid := w.BuildBFSGrid(startVnum, gw, gh)
	if gy >= len(grid) || gx >= len(grid[gy]) || grid[gy][gx] == nil {
		return Room{}, false
	}
	return *grid[gy][gx], true
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
