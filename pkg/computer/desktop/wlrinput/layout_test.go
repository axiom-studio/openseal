package wlrinput

import (
	"image"
	"testing"
)

func TestPlaceOneMonitor(t *testing.T) {
	// A 1.5-scaled 2560×1440 monitor: 1707×960 logical, screenshot at
	// 2560×1440 pixels.
	outputs := []output{{name: "eDP-1", bounds: image.Rect(0, 0, 1707, 960)}}
	got, err := place(image.Pt(1280, 720), image.Rect(0, 0, 2560, 1440), outputs)
	if err != nil {
		t.Fatal(err)
	}
	// Pixel 1280's centre is 1280.5 × 1707/2560 ≈ 853.84 logical.
	if got.output != 0 || got.extent != image.Pt(1707*subpixel, 960*subpixel) {
		t.Fatalf("place = %+v", got)
	}
	if x := float64(got.x) / subpixel; x < 853.75 || x > 853.9 {
		t.Errorf("x = %v, want ≈853.84", x)
	}
}

func TestPlaceSecondMonitor(t *testing.T) {
	// Two monitors side by side, the second scaled 2 (logical 1920×1080):
	// the portal screenshot renders the 3840×1080 layout at scale 2.
	outputs := []output{
		{name: "DP-1", bounds: image.Rect(0, 0, 1920, 1080)},
		{name: "DP-2", bounds: image.Rect(1920, 0, 3840, 1080)},
	}
	screen := image.Rect(0, 0, 7680, 2160)
	got, err := place(image.Pt(4000, 100), screen, outputs)
	if err != nil {
		t.Fatal(err)
	}
	if got.output != 1 {
		t.Fatalf("output = %d, want 1", got.output)
	}
	// 4000.5/2 = 2000.25 in the layout, 80.25 into DP-2.
	if got.x != 80*subpixel+4 || got.y != 50*subpixel+4 {
		t.Errorf("at %d,%d (1/16 px), want %d,%d", got.x, got.y, 80*subpixel+4, 50*subpixel+4)
	}
	whole := got.relative(outputs)
	if whole.x != 2000*subpixel+4 || whole.extent != image.Pt(3840*subpixel, 1080*subpixel) {
		t.Errorf("relative = %+v", whole)
	}
}

func TestPlaceNegativeOrigin(t *testing.T) {
	// A monitor left of the origin: the screenshot starts at the layout's
	// left edge.
	outputs := []output{
		{name: "left", bounds: image.Rect(-1280, 0, 0, 1024)},
		{name: "main", bounds: image.Rect(0, 0, 1920, 1080)},
	}
	got, err := place(image.Pt(10, 10), image.Rect(0, 0, 3200, 1080), outputs)
	if err != nil {
		t.Fatal(err)
	}
	if got.output != 0 || got.x != 10*subpixel+8 {
		t.Errorf("place = %+v", got)
	}
}

func TestPlaceRefuses(t *testing.T) {
	outputs := []output{
		{name: "a", bounds: image.Rect(0, 0, 1920, 1080)},
		{name: "b", bounds: image.Rect(1920, 0, 3200, 720)},
	}
	if _, err := place(image.Pt(3000, 900), image.Rect(0, 0, 3200, 1080), outputs); err == nil {
		t.Error("a point between monitors was placed")
	}
	if _, err := place(image.Pt(10, 10), image.Rect(0, 0, 1920, 1080), outputs); err == nil {
		t.Error("a screenshot of one monitor was taken for the layout")
	}
	if _, err := place(image.Pt(10, 10), image.Rectangle{}, outputs); err == nil {
		t.Error("an empty screen was accepted")
	}
	if _, err := place(image.Pt(10, 10), image.Rect(0, 0, 100, 100), nil); err == nil {
		t.Error("no outputs was accepted")
	}
}
