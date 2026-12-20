//go:build linux

package hyprland

import (
	"image"
	"testing"
)

func TestCursorPointMapsThroughTheLayout(t *testing.T) {
	double := func(r image.Rectangle) image.Rectangle { return image.Rectangle{Min: r.Min.Mul(2), Max: r.Max.Mul(2)} }
	if got := pointToScreen(image.Pt(100, 40), double); got != image.Pt(200, 80) {
		t.Fatalf("pointToScreen = %v, want 200,80", got)
	}
}
