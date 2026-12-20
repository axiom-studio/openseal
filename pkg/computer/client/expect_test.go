package client

import (
	"context"
	"encoding/json"
	"image"
	"strings"
	"testing"

	"github.com/axiom-studio/openseal/pkg/computer/apps"
	"github.com/axiom-studio/openseal/pkg/computer/desktop"
	"github.com/axiom-studio/openseal/pkg/workspace"
)

func actWith(t *testing.T, s *screenControl, args map[string]any) workspace.DesktopActionResult {
	t.Helper()
	result := desktopCall(t, s, workspace.OpAct, args)
	if !result.OK {
		t.Fatalf("act failed: %+v", result.Error)
	}
	var out workspace.DesktopActionResult
	if err := json.Unmarshal(result.Result, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestActExpectHoldsOnceTheWindowIsFocused(t *testing.T) {
	windows := &changingWindows{windows: [][]desktop.Window{
		{{App: "kitty", Title: "~", Focused: true}},
		{{App: "kitty", Title: "~"}, {App: "blender", Title: "Blender", Focused: true}},
	}}
	out := actWith(t, newWaitScreen(&changingScreen{}, windows), map[string]any{
		"steps":  []map[string]any{{"op": "key", "keys": "ctrl+n"}, {"op": "key", "keys": "enter"}, {"op": "key", "keys": "delete"}},
		"expect": []map[string]any{{"window": "blender"}},
	})
	if !out.Success || !out.Expected || out.Steps != 3 || windows.calls != 2 || out.Outcome != "All 3 steps done; expect held." {
		t.Fatalf("act = %+v after %d lists", out, windows.calls)
	}
}

// An expectation that never holds is the one surprise the model hears of:
// success false, one line naming it, the screen as it is.
func TestActExpectThatDoesNotHoldSaysWhatDiverged(t *testing.T) {
	windows := &changingWindows{windows: [][]desktop.Window{{{App: "kitty", Title: "kitty — ~", Focused: true}, {App: "blender", Title: "Blender"}}}}
	out := actWith(t, newWaitScreen(&changingScreen{}, windows), map[string]any{
		"steps":           []map[string]any{{"op": "key", "keys": "delete"}},
		"expect":          []map[string]any{{"window": "Blender"}},
		"expectTimeoutMs": 250,
	})
	want := "All 1 steps were done, but after 0.25 s: expected 'Blender' focused; 'kitty — ~' is. The steps ran: check the screenshot before doing any again."
	if out.Success || out.Expected || out.Error != want || out.Steps != 1 || out.ScreenshotResult == nil {
		t.Fatalf("act = %+v, want error %q", out, want)
	}
}

func TestActExpectComparesARegionWithBeforeTheSteps(t *testing.T) {
	// The first capture is the region before the steps; the next ones are
	// after.
	// One focused window covers the screen: a change anywhere counts.
	whole := &changingWindows{windows: [][]desktop.Window{{{App: "blender", Title: "Blender", Focused: true, Bounds: image.Rect(0, 0, 1600, 1000)}}}}
	changed := actWith(t, newWaitScreen(&changingScreen{frames: []uint8{0, 200}}, whole), map[string]any{
		"steps":  []map[string]any{{"op": "key", "keys": "delete"}},
		"expect": []map[string]any{{"changed": map[string]any{"x": 400, "y": 200, "width": 100, "height": 80}}},
	})
	if !changed.Success || !changed.Expected {
		t.Fatalf("changed region = %+v", changed)
	}
	still := actWith(t, newWaitScreen(&changingScreen{frames: []uint8{40}}, whole), map[string]any{
		"steps":           []map[string]any{{"op": "key", "keys": "delete"}},
		"expect":          []map[string]any{{"changed": map[string]any{"x": 400, "y": 200, "width": 100, "height": 80}}},
		"expectTimeoutMs": 250,
	})
	if still.Success || !strings.Contains(still.Error, "expected region x 400, y 200, 100×80 to change; inside the focused window 'Blender' it looks as before the steps.") {
		t.Fatalf("unchanged region = %+v", still)
	}
	covered := actWith(t, newWaitScreen(&changingScreen{frames: []uint8{0, 200}}, nil), map[string]any{
		"steps":           []map[string]any{{"op": "key", "keys": "delete"}},
		"expect":          []map[string]any{{"unchanged": map[string]any{"x": 0, "y": 0, "width": 50, "height": 50}}},
		"expectTimeoutMs": 250,
	})
	if covered.Success || !strings.Contains(covered.Error, "to stay as it was; it changed.") {
		t.Fatalf("covered region = %+v", covered)
	}
}

func TestActChecksExpectBeforeAnyStep(t *testing.T) {
	s, fake := newFakeScreen()
	fullShot(t, s, "", map[string]any{})
	for _, expect := range [][]map[string]any{
		{{}},
		{{"open": true}},
		{{"window": "x", "gone": true, "open": true}},
		{{"changed": map[string]any{"x": 0, "y": 0, "width": 5000, "height": 1}}},
		// This computer lists no windows.
		{{"window": "Blender"}},
	} {
		result := desktopCall(t, s, workspace.OpAct, map[string]any{"steps": []map[string]any{{"op": "key", "keys": "tab"}}, "expect": expect})
		if result.OK || !strings.HasPrefix(result.Error.Message, "expect 1: ") {
			t.Errorf("expect %v = %+v, want a refusal before any step", expect, result.Error)
		}
	}
	if len(fake.events) != 0 {
		t.Fatalf("a refused act touched the computer: %v", fake.events)
	}
}

// focusWindows lists windows and moves the focus to the one focused.
type focusWindows struct {
	windows []desktop.Window
	focused []string
}

func (f *focusWindows) Windows(context.Context) ([]desktop.Window, error) {
	return append([]desktop.Window{}, f.windows...), nil
}

func (f *focusWindows) Focus(_ context.Context, window desktop.Window) error {
	f.focused = append(f.focused, window.ID)
	for i := range f.windows {
		f.windows[i].Focused = f.windows[i].ID == window.ID
	}
	return nil
}

// The screen of a run asked to delete a cube: a browser in front playing
// a video over the region, Blender open behind it.
func cubeRunScreen() (*screenControl, *changingScreen, *focusWindows, *fakeApps) {
	windows := &focusWindows{windows: []desktop.Window{
		{App: "google-chrome", Title: "YouTube - Google Chrome", Focused: true, ID: "0x1", Bounds: image.Rect(0, 0, 1600, 1000)},
		{App: "blender", Title: "Blender", ID: "0x2", Bounds: image.Rect(0, 0, 1600, 1000)},
	}}
	installed := &fakeApps{installed: []apps.App{{Name: "Blender", ID: "blender"}, {Name: "Google Chrome", ID: "google-chrome"}}}
	screen := &changingScreen{frames: []uint8{0, 60, 120, 180, 240}}
	s := newWaitScreen(screen, windows)
	s.open = func() (Desktop, error) {
		return Desktop{Screen: screen, Input: screen.fakeDesktop, Windows: windows, Apps: installed}, nil
	}
	s.launchWait = 0
	return s, screen, windows, installed
}

// cubeSteps are the run's steps: click the cube, x, wait, enter.
var cubeSteps = []map[string]any{{"op": "click", "x": 378, "y": 300}, {"op": "key", "keys": "x"}, {"op": "wait", "ms": 100}, {"op": "key", "keys": "enter"}}

// The run's expect passed while every key went to the browser: the region
// changed (a video) and a Blender window was open. A window now means the
// focused one, so it fails while the browser is in front.
func TestActExpectFailsWhileAnotherAppIsFocused(t *testing.T) {
	s, _, _, _ := cubeRunScreen()
	fullShot(t, s, "", map[string]any{})
	out := actWith(t, s, map[string]any{
		"steps":           cubeSteps,
		"expect":          []map[string]any{{"changed": map[string]any{"x": 300, "y": 250, "width": 150, "height": 100}}, {"window": "Blender"}},
		"expectTimeoutMs": 250,
	})
	if out.Success || out.Expected || !strings.Contains(out.Error, "expected 'Blender' focused; 'YouTube - Google Chrome' is.") {
		t.Fatalf("act = %+v; want the Blender expectation to fail", out)
	}
	// Blender open behind the browser is still a window that is open.
	open := actWith(t, s, map[string]any{"steps": []map[string]any{{"op": "key", "keys": "tab"}}, "expect": []map[string]any{{"window": "Blender", "open": true}}})
	if !open.Success || !open.Expected {
		t.Fatalf("open window = %+v", open)
	}
}

// A change outside the focused window, such as a video in an app behind
// it, is no change.
func TestActChangedRegionCountsOnlyTheFocusedWindow(t *testing.T) {
	s, _, windows, _ := cubeRunScreen()
	windows.windows[0].Bounds = image.Rect(800, 0, 1600, 1000)
	fullShot(t, s, "", map[string]any{})
	out := actWith(t, s, map[string]any{
		"steps":           []map[string]any{{"op": "key", "keys": "x"}},
		"expect":          []map[string]any{{"changed": map[string]any{"x": 100, "y": 100, "width": 100, "height": 100}}},
		"expectTimeoutMs": 250,
	})
	if out.Success || !strings.Contains(out.Error, "it is outside the focused window 'YouTube - Google Chrome'.") {
		t.Fatalf("act = %+v; want the change outside the focused window refused", out)
	}
}

// With app, act focuses Blender before the first step: the click and keys
// go to it, not to the browser in front.
func TestActFocusesItsAppBeforeTheFirstStep(t *testing.T) {
	s, screen, windows, installed := cubeRunScreen()
	fullShot(t, s, "", map[string]any{})
	out := actWith(t, s, map[string]any{"app": "Blender", "steps": cubeSteps, "done": true,
		"expect": []map[string]any{{"changed": map[string]any{"x": 300, "y": 250, "width": 150, "height": 100}}, {"window": "Blender"}}})
	if !out.Success || !out.Expected || out.Steps != 4 {
		t.Fatalf("act = %+v", out)
	}
	if strings.Join(windows.focused, ",") != "0x2" || len(installed.launched) != 0 {
		t.Fatalf("focused %v, launched %v; want Blender's window focused, nothing launched", windows.focused, installed.launched)
	}
	if len(screen.events) == 0 || !strings.HasPrefix(screen.events[0], "move ") {
		t.Fatalf("events %v; want the click first", screen.events)
	}
}

// An app with no window is opened as launch opens it; one that still
// isn't focused fails act before any step.
func TestActOpensItsAppOrFailsBeforeAnyStep(t *testing.T) {
	s, screen, windows, installed := cubeRunScreen()
	windows.windows = windows.windows[:1]
	result := desktopCall(t, s, workspace.OpAct, map[string]any{"app": "Blender", "steps": cubeSteps})
	if result.OK || strings.Join(installed.launched, ",") != "blender" ||
		result.Error.Message != "app: Blender did not get the focus: 'YouTube - Google Chrome' has the focus, not Blender. No step was done." {
		t.Fatalf("act = %+v, launched %v", result.Error, installed.launched)
	}
	if len(screen.events) != 0 {
		t.Fatalf("a step ran: %v", screen.events)
	}
}

// Focus leaving the app mid-plan stops the steps there.
func TestActStopsWhenTheFocusLeavesItsApp(t *testing.T) {
	blender := desktop.Window{App: "blender", Title: "Blender", Focused: true, ID: "0x2"}
	chrome := desktop.Window{App: "google-chrome", Title: "YouTube - Google Chrome", Focused: true, ID: "0x1"}
	unfocused := blender
	unfocused.Focused = false
	windows := &changingWindows{windows: [][]desktop.Window{{blender}, {blender}, {chrome, unfocused}}}
	screen := &changingScreen{}
	s := newWaitScreen(screen, windows)
	installed := &fakeApps{installed: []apps.App{{Name: "Blender", ID: "blender"}}}
	s.open = func() (Desktop, error) {
		return Desktop{Screen: screen, Input: screen.fakeDesktop, Windows: windows, Apps: installed}, nil
	}
	out := actWith(t, s, map[string]any{"app": "Blender", "steps": []map[string]any{{"op": "key", "keys": "x"}, {"op": "key", "keys": "enter"}}})
	want := "Step 2 of 2 (key): 'YouTube - Google Chrome' has the focus, not Blender. Step 1 was done."
	if out.Success || out.Error != want || out.Steps != 1 {
		t.Fatalf("act = %+v, want %q", out, want)
	}
}

// done needs app, so the end of the steps is checked in it.
func TestActDoneNeedsItsApp(t *testing.T) {
	s, screen, _, _ := cubeRunScreen()
	result := desktopCall(t, s, workspace.OpAct, map[string]any{"steps": cubeSteps, "done": true})
	if result.OK || !strings.HasPrefix(result.Error.Message, "done needs app") || len(screen.events) != 0 {
		t.Fatalf("act = %+v, events %v", result.Error, screen.events)
	}
}

// Run dc5af147 ("delete the cube in blender") named the window and the
// cube's region in one condition and was refused before any step: one
// condition may name both, and each must hold.
func TestActConditionMayNameAWindowAndARegion(t *testing.T) {
	s, _, _, _ := cubeRunScreen()
	fullShot(t, s, "", map[string]any{})
	combined := []map[string]any{{"window": "Blender", "changed": map[string]any{"x": 300, "y": 250, "width": 150, "height": 100}}}
	out := actWith(t, s, map[string]any{"app": "Blender", "steps": cubeSteps, "done": true, "expect": combined})
	if !out.Success || !out.Expected || out.Steps != 4 || out.Outcome != "All 4 steps done; expect held. The request is done." {
		t.Fatalf("act = %+v, want both parts held", out)
	}
	// The window part still fails while another app is in front.
	s, _, _, _ = cubeRunScreen()
	fullShot(t, s, "", map[string]any{})
	out = actWith(t, s, map[string]any{"steps": cubeSteps, "expect": combined, "expectTimeoutMs": 250})
	if out.Success || !strings.Contains(out.Error, "expected 'Blender' focused; 'YouTube - Google Chrome' is.") {
		t.Fatalf("act = %+v, want the window part to fail", out)
	}
}

// A done act whose expect held ends the Run: nobody looks at the screen
// after it, so none is taken.
func TestADoneActThatHeldTakesNoScreenshot(t *testing.T) {
	s, _, _, _ := cubeRunScreen()
	fullShot(t, s, "", map[string]any{})
	out := actWith(t, s, map[string]any{"app": "Blender", "steps": cubeSteps, "done": true,
		"expect": []map[string]any{{"window": "Blender"}}})
	if !out.Success || !out.Expected || out.ScreenshotResult != nil || out.Outcome != "All 4 steps done; expect held. The request is done." {
		t.Fatalf("act = %+v; want done without a picture", out)
	}
	out = actWith(t, s, map[string]any{"app": "Blender", "steps": cubeSteps})
	if !out.Success || out.ScreenshotResult == nil && out.ScreenNote == "" {
		t.Fatalf("act = %+v; an act that isn't done shows the screen", out)
	}
}
