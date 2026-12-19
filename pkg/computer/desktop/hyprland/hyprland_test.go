//go:build linux

package hyprland

import (
	"image"
	"testing"

	"github.com/axiom-studio/openseal/pkg/computer/desktop/atspi"
)

func TestPlaceFindsTheWindowByProcessThenTitle(t *testing.T) {
	double := func(r image.Rectangle) image.Rectangle { return image.Rect(r.Min.X*2, r.Min.Y*2, r.Max.X*2, r.Max.Y*2) }
	p := placer{toScreen: double, clients: []Client{
		{PID: 10, Title: "Mail", At: [2]int{100, 50}},
		{PID: 20, Title: "Home / X - Chromium", At: [2]int{960, 0}},
		{PID: 20, Title: "Docs - Chromium", At: [2]int{0, 540}},
	}}
	toScreen, ok := p.Place(atspi.Window{Title: "Inbox", PID: 10})
	if !ok || toScreen(image.Rect(10, 10, 20, 20)) != image.Rect(220, 120, 240, 140) {
		t.Fatalf("one window of the process: ok %v", ok)
	}
	toScreen, ok = p.Place(atspi.Window{Title: "Docs - Chromium", PID: 20})
	if !ok || toScreen(image.Rect(0, 0, 1, 1)).Min != image.Pt(0, 1080) {
		t.Fatalf("by title: ok %v", ok)
	}
	if _, ok := p.Place(atspi.Window{Title: "Settings", PID: 20}); ok {
		t.Error("a window that can't be told apart must not be placed")
	}
	if _, ok := p.Place(atspi.Window{Title: "Mail", PID: 99}); ok {
		t.Error("a process with no visible window must not be placed")
	}
	if _, ok := p.Place(atspi.Window{Title: "Mail"}); !ok {
		t.Error("without a process, a unique title places the window")
	}
}

func TestCursorPointMapsThroughTheLayout(t *testing.T) {
	double := func(r image.Rectangle) image.Rectangle { return image.Rectangle{Min: r.Min.Mul(2), Max: r.Max.Mul(2)} }
	if got := pointToScreen(image.Pt(100, 40), double); got != image.Pt(200, 80) {
		t.Fatalf("pointToScreen = %v, want 200,80", got)
	}
}
