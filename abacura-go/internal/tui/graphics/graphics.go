package graphics

import (
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"os"
	"strings"

	tea "charm.land/bubbletea/v2"
)

// Protocol represents the selected terminal graphics mode.
type Protocol string

const (
	ProtocolAuto      Protocol = "auto"
	ProtocolKitty     Protocol = "kitty"
	ProtocolSixel     Protocol = "sixel"
	ProtocolHalfBlock Protocol = "halfblock"
	ProtocolNone      Protocol = "none"
)

// DetectProtocol inspects environment hints to select the best graphics mode.
func DetectProtocol(configured string) Protocol {
	switch strings.ToLower(strings.TrimSpace(configured)) {
	case "kitty":
		return ProtocolKitty
	case "sixel":
		return ProtocolSixel
	case "halfblock":
		return ProtocolHalfBlock
	case "none":
		return ProtocolNone
	}

	term := strings.ToLower(os.Getenv("TERM"))
	prog := strings.ToLower(os.Getenv("TERM_PROGRAM"))
	if os.Getenv("KITTY_WINDOW_ID") != "" || strings.Contains(term, "kitty") || prog == "ghostty" || prog == "wezterm" {
		return ProtocolKitty
	}
	if strings.Contains(term, "sixel") || prog == "mintty" || prog == "foot" || prog == "mlterm" {
		return ProtocolSixel
	}
	return ProtocolHalfBlock
}

// LoadImage decodes a PNG, JPEG, or GIF image from disk.
func LoadImage(path string) (image.Image, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	img, _, err := image.Decode(f)
	if err != nil {
		return nil, fmt.Errorf("decode image %s: %w", path, err)
	}
	return img, nil
}

// NativeTeaImage creates a Bubble Tea v2 native Image overlay positioned in terminal cells
// (rendered via Kitty/Sixel automatically by Bubble Tea v2's compositor when supported).
func NativeTeaImage(img image.Image, x, y, width, height int) tea.Image {
	return tea.Image{
		Image:  img,
		X:      x,
		Y:      y,
		Width:  width,
		Height: height,
	}
}

// RenderHalfBlock renders any image.Image into a TrueColor Unicode half-block (`▀`) ANSI string
// fitting cleanly inside (cols x rows) cells — universal fallback for terminals without Kitty/Sixel!
func RenderHalfBlock(img image.Image, cols, rows int) string {
	if img == nil || cols <= 0 || rows <= 0 {
		return ""
	}
	b := img.Bounds()
	srcW := b.Dx()
	srcH := b.Dy()
	if srcW <= 0 || srcH <= 0 {
		return ""
	}

	pixelH := rows * 2
	var out strings.Builder
	for y := 0; y < pixelH; y += 2 {
		syTop := b.Min.Y + (y*srcH)/pixelH
		syBot := b.Min.Y + ((y+1)*srcH)/pixelH
		if syBot >= b.Max.Y {
			syBot = b.Max.Y - 1
		}
		for x := 0; x < cols; x++ {
			sx := b.Min.X + (x*srcW)/cols
			r1, g1, b1, _ := img.At(sx, syTop).RGBA()
			r2, g2, b2, _ := img.At(sx, syBot).RGBA()
			fmt.Fprintf(&out, "\x1b[38;2;%d;%d;%d;48;2;%d;%d;%dm▀",
				r1>>8, g1>>8, b1>>8, r2>>8, g2>>8, b2>>8)
		}
		out.WriteString("\x1b[0m")
		if y+2 < pixelH {
			out.WriteByte('\n')
		}
	}
	return out.String()
}
