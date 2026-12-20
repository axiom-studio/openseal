package client

import (
	"encoding/json"
	"strings"
	"testing"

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
		"expect": []map[string]any{{"window": "blender", "focused": true}},
	})
	if !out.Success || !out.Expected || out.Steps != 3 || windows.calls != 2 {
		t.Fatalf("act = %+v after %d lists", out, windows.calls)
	}
}

// An expectation that never holds is the one surprise the model hears of:
// success false, one line naming it, the screen as it is.
func TestActExpectThatDoesNotHoldSaysWhatDiverged(t *testing.T) {
	windows := &changingWindows{windows: [][]desktop.Window{{{App: "kitty", Title: "kitty — ~", Focused: true}, {App: "blender", Title: "Blender"}}}}
	out := actWith(t, newWaitScreen(&changingScreen{}, windows), map[string]any{
		"steps":           []map[string]any{{"op": "key", "keys": "delete"}},
		"expect":          []map[string]any{{"window": "Blender", "focused": true}},
		"expectTimeoutMs": 250,
	})
	want := "All 1 steps were done, but after 0.25 s: expected 'Blender' focused; 'kitty — ~' is."
	if out.Success || out.Expected || out.Error != want || out.Steps != 1 || out.ScreenshotResult == nil {
		t.Fatalf("act = %+v, want error %q", out, want)
	}
}

func TestActExpectComparesARegionWithBeforeTheSteps(t *testing.T) {
	// The first capture is the region before the steps; the next ones are
	// after.
	changed := actWith(t, newWaitScreen(&changingScreen{frames: []uint8{0, 200}}, nil), map[string]any{
		"steps":  []map[string]any{{"op": "key", "keys": "delete"}},
		"expect": []map[string]any{{"changed": map[string]any{"x": 400, "y": 200, "width": 100, "height": 80}}},
	})
	if !changed.Success || !changed.Expected {
		t.Fatalf("changed region = %+v", changed)
	}
	still := actWith(t, newWaitScreen(&changingScreen{frames: []uint8{40}}, nil), map[string]any{
		"steps":           []map[string]any{{"op": "key", "keys": "delete"}},
		"expect":          []map[string]any{{"changed": map[string]any{"x": 400, "y": 200, "width": 100, "height": 80}}},
		"expectTimeoutMs": 250,
	})
	if still.Success || !strings.HasSuffix(still.Error, "expected region x 400, y 200, 100×80 to change; it looks as before the steps.") {
		t.Fatalf("unchanged region = %+v", still)
	}
	covered := actWith(t, newWaitScreen(&changingScreen{frames: []uint8{0, 200}}, nil), map[string]any{
		"steps":           []map[string]any{{"op": "key", "keys": "delete"}},
		"expect":          []map[string]any{{"unchanged": map[string]any{"x": 0, "y": 0, "width": 50, "height": 50}}},
		"expectTimeoutMs": 250,
	})
	if covered.Success || !strings.HasSuffix(covered.Error, "to stay as it was; it changed.") {
		t.Fatalf("covered region = %+v", covered)
	}
}

func TestActChecksExpectBeforeAnyStep(t *testing.T) {
	s, fake := newFakeScreen()
	desktopCall(t, s, workspace.OpScreenshot, map[string]any{})
	for _, expect := range [][]map[string]any{
		{{"window": "x", "changed": map[string]any{"x": 0, "y": 0, "width": 1, "height": 1}}},
		{{"focused": true}},
		{{"window": "x", "gone": true, "focused": true}},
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
