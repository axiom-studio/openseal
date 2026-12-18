package client

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/axiom-studio/openseal/pkg/computer/bridge"
	"github.com/axiom-studio/openseal/pkg/workspace"
)

func TestActRunsItsStepsInOrderAndShowsTheScreenOnce(t *testing.T) {
	s, fake := newFakeScreen()
	desktopCall(t, s, workspace.OpScreenshot, map[string]any{})
	captured := len(fake.captured)
	result := desktopCall(t, s, workspace.OpAct, map[string]any{"steps": []map[string]any{
		{"op": "click", "x": 100, "y": 50},
		{"op": "type", "text": "hello"},
		{"op": "wait", "ms": 1},
		{"op": "key", "keys": "enter"},
	}})
	if !result.OK {
		t.Fatalf("act: %+v", result.Error)
	}
	fake.took(t, "move 201,101", "button 0 true 1", "button 0 false 1", "type hello", "key enter true", "key enter false")
	var out workspace.DesktopActionResult
	if err := json.Unmarshal(result.Result, &out); err != nil {
		t.Fatal(err)
	}
	if !out.Success || out.Steps != 4 || out.ScreenshotResult == nil || len(fake.captured) <= captured {
		t.Fatalf("act result = %s, captured %d pictures", result.Result, len(fake.captured)-captured)
	}
}

func TestActChecksEveryStepBeforeDoingAny(t *testing.T) {
	s, fake := newFakeScreen()
	desktopCall(t, s, workspace.OpScreenshot, map[string]any{})
	for _, steps := range [][]map[string]any{
		{{"op": "click", "x": 10, "y": 10}, {"op": "key", "keys": "hyper+x"}},
		{{"op": "click", "x": 10, "y": 10}, {"op": "click", "x": 5000, "y": 10}},
		{{"op": "type", "text": "a"}, {"op": "scroll", "x": 1, "y": 1}},
		{{"op": "type", "text": "a"}, {"op": "launch"}},
		{{"op": "wait", "ms": 60000}},
	} {
		result := desktopCall(t, s, workspace.OpAct, map[string]any{"steps": steps})
		if result.OK || !strings.Contains(result.Error.Message, "No step was done.") {
			t.Errorf("act %v = %+v, want a failure before any step", steps, result.Error)
		}
	}
	if len(fake.events) != 0 {
		t.Fatalf("a refused act touched the computer: %v", fake.events)
	}
	result := desktopCall(t, s, workspace.OpAct, map[string]any{"steps": []map[string]any{}})
	if result.OK || !strings.Contains(result.Error.Message, "at least 1 step") {
		t.Fatalf("no steps = %+v", result.Error)
	}
}

// act has no step limit: a long sequence runs to the end in one call.
func TestActRunsManySteps(t *testing.T) {
	s, _ := newFakeScreen()
	desktopCall(t, s, workspace.OpScreenshot, map[string]any{})
	steps := make([]map[string]any, 12)
	for i := range steps {
		steps[i] = map[string]any{"op": "key", "keys": "tab"}
	}
	result := desktopCall(t, s, workspace.OpAct, map[string]any{"steps": steps})
	if !result.OK {
		t.Fatalf("act of %d steps: %+v", len(steps), result.Error)
	}
	var out workspace.DesktopActionResult
	if err := json.Unmarshal(result.Result, &out); err != nil {
		t.Fatal(err)
	}
	if !out.Success || out.Steps != len(steps) {
		t.Fatalf("act result = %s", result.Result)
	}
}

func TestActStopsAtACancelledStep(t *testing.T) {
	s, fake, confirm := newConfirmedScreen(ErrCancelled)
	desktopCall(t, s, workspace.OpScreenshot, map[string]any{})
	fake.captured = nil
	result := desktopCall(t, s, workspace.OpAct, map[string]any{"steps": []map[string]any{
		{"op": "type", "text": "see you soon"},
		{"op": "key", "keys": "enter", "consequential": true},
		{"op": "type", "text": "never typed"},
	}})
	if result.OK || result.Error.Code != bridge.ErrorCancelled {
		t.Fatalf("act = %+v, want cancelled", result.Error)
	}
	if !strings.HasPrefix(result.Error.Message, "Step 2 of 3 (key): The person cancelled this step.") || !strings.HasSuffix(result.Error.Message, "Step 1 was done.") {
		t.Errorf("message = %q", result.Error.Message)
	}
	if len(confirm.asked) != 1 || confirm.asked[0].Summary != "Pressing enter" {
		t.Errorf("asked = %+v", confirm.asked)
	}
	fake.took(t, "type see you soon")
	if len(fake.captured) != 0 {
		t.Error("a failed act takes no picture")
	}
}
