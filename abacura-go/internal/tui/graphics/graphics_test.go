package graphics

import (
	"image"
	"image/color"
	"strings"
	"testing"
)

func TestHalfBlockAndNativeTeaImage(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			img.Set(x, y, color.RGBA{R: 255, G: 120, B: 40, A: 255})
		}
	}

	rendered := RenderHalfBlock(img, 8, 4)
	lines := strings.Split(rendered, "\n")
	if len(lines) != 4 || !strings.Contains(rendered, "▀") {
		t.Fatalf("expected 4 half-block rows, got %d", len(lines))
	}

	native := NativeTeaImage(img, 2, 2, 20, 10)
	if native.Width != 20 || native.Height != 10 {
		t.Fatalf("unexpected tea.Image bounds: %+v", native)
	}
}
