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
