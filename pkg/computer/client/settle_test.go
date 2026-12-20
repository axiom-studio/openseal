package client

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"testing"

	"github.com/axiom-studio/openseal/pkg/computer/bridge"
	"github.com/axiom-studio/openseal/pkg/workspace"
)

func runCall(t *testing.T, s *screenControl, run, op string, args any) workspace.DesktopActionResult {
	t.Helper()
	encoded, _ := json.Marshal(args)
	result := s.execute(t.Context(), bridge.Call{ID: "c", Op: op, Args: encoded, Run: run})
	if !result.OK {
		t.Fatalf("%s: %+v", op, result.Error)
	}
	var out workspace.DesktopActionResult
	if err := json.Unmarshal(result.Result, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestUnchangedScreenIsNotSentAgain(t *testing.T) {
	s, _ := newFakeScreen()
	if shot := fullShot(t, s, "run-1", map[string]any{}); !shot.OK || !bytes.Contains(shot.Result, []byte("contentBase64")) {
		t.Fatal("a screenshot always has a picture")
	}
	out := runCall(t, s, "run-1", workspace.OpKey, map[string]any{"keys": "tab"})
	if out.ScreenshotResult != nil || out.ScreenNote != workspace.ScreenUnchanged || !out.Success {
		t.Fatalf("unchanged screen = %+v, want no picture and the note", out)
	}
	// Another run was never shown this screen.
	if out := runCall(t, s, "run-2", workspace.OpKey, map[string]any{"keys": "tab"}); out.ScreenshotResult == nil || out.ScreenNote != "" {
		t.Fatalf("other run = %+v, want a picture", out)
	}
	// An explicit screenshot is always sent.
	if shot := fullShot(t, s, "run-1", map[string]any{}); !shot.OK {
		t.Fatal("an explicit screenshot of an unchanged screen must still have a picture")
	}
	// Without a run the bridge can't know what was shown: always a picture.
	fullShot(t, s, "", map[string]any{})
	if out := runCall(t, s, "", workspace.OpKey, map[string]any{"keys": "tab"}); out.ScreenshotResult == nil {
		t.Fatal("a call without a run must get a picture")
	}
}

func TestChangedScreenIsSent(t *testing.T) {
	screen := &changingScreen{frames: []uint8{10, 200}}
	s := newWaitScreen(screen, nil)
	fullShot(t, s, "run-1", map[string]any{})
	if out := runCall(t, s, "run-1", workspace.OpKey, map[string]any{"keys": "tab"}); out.ScreenshotResult == nil || out.ScreenNote != "" {
		t.Fatalf("changed screen = %+v, want a picture", out)
	}
}

func TestSettledFrameWaitsForTheScreenToHoldStill(t *testing.T) {
	screen := &changingScreen{frames: []uint8{10, 90, 200, 200}}
	s := newWaitScreen(screen, nil)
	fullShot(t, s, "", map[string]any{})
	screen.shots = 1
	_, fp, frames, err := s.settledFrame(t.Context(), image.Rect(0, 0, 1600, 1000), 1024, 640, settleMost)
	if err != nil {
		t.Fatal(err)
	}
	if frames != 3 || fp.cells[0] != 200 {
		t.Fatalf("settled after %d frames on grey %d, want 3 frames on 200", frames, fp.cells[0])
	}
	// A screen that keeps moving is taken at settleMost.
	moving := &changingScreen{frames: []uint8{0, 40, 80, 120, 160, 200, 240}}
	m := newWaitScreen(moving, nil)
	fullShot(t, m, "", map[string]any{})
	if _, _, frames, err := m.settledFrame(t.Context(), image.Rect(0, 0, 1600, 1000), 1024, 640, settleMost); err != nil || frames > 5 {
		t.Fatalf("moving screen: %d frames, %v", frames, err)
	}
}

func picture(width, height int, grey uint8) *image.RGBA {
	p := image.NewRGBA(image.Rect(0, 0, width, height))
	for i := range p.Pix {
		p.Pix[i] = grey
		if i%4 == 3 {
			p.Pix[i] = 255
		}
	}
	return p
}

func TestFingerprintSeesSmallChangesButNotOverlays(t *testing.T) {
	before := picture(1024, 640, 255)
	after := picture(1024, 640, 255)
	// A text caret: one dark pixel column, 12 tall.
	for y := 300; y < 312; y++ {
		after.SetRGBA(500, y, color.RGBA{0, 0, 0, 255})
	}
	if fingerprintOf(before, nil).same(fingerprintOf(after, nil)) {
		t.Error("a caret appearing must count as a change")
	}
	if !fingerprintOf(before, nil).same(fingerprintOf(picture(1024, 640, 254), nil)) {
		t.Error("a change of one brightness level is no change")
	}
	overlay := []image.Rectangle{image.Rect(490, 290, 520, 320)}
	if !fingerprintOf(before, overlay).same(fingerprintOf(after, overlay)) {
		t.Error("a change under the app's own overlay must not count")
	}
	if fingerprintOf(before, nil).same(fingerprintOf(picture(1024, 576, 255), nil)) {
		t.Error("pictures of different sizes differ")
	}
}

func TestOverlaysAreMappedIntoThePicture(t *testing.T) {
	s, _ := newFakeScreen()
	s.desktop.Overlays = func() []image.Rectangle {
		return []image.Rectangle{image.Rect(200, 100, 260, 140), image.Rect(5000, 0, 5010, 10)}
	}
	got := s.overlaysIn(image.Rect(0, 0, 2048, 1280), 1024, 640)
	if len(got) != 1 || got[0] != image.Rect(100, 50, 130, 70) {
		t.Fatalf("overlays = %v", got)
	}
}

// A blinking caret never holds still; the screen around it does.
func TestACaretBlinkingStillCountsAsHoldingStill(t *testing.T) {
	before := picture(1024, 640, 255)
	caret := picture(1024, 640, 255)
	for y := 300; y < 312; y++ {
		caret.SetRGBA(500, y, color.RGBA{0, 0, 0, 255})
	}
	if !fingerprintOf(before, nil).still(fingerprintOf(caret, nil)) {
		t.Error("a caret blinking must not keep the screen from holding still")
	}
	if fingerprintOf(before, nil).same(fingerprintOf(caret, nil)) {
		t.Error("same still sees the caret")
	}
	menu := picture(1024, 640, 255)
	for y := 100; y < 300; y++ {
		for x := 100; x < 300; x++ {
			menu.SetRGBA(x, y, color.RGBA{40, 40, 40, 255})
		}
	}
	if fingerprintOf(before, nil).still(fingerprintOf(menu, nil)) {
		t.Error("a menu opening is no screen holding still")
	}
}
