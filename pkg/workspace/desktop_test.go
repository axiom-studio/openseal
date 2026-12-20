package workspace

import (
	"fmt"
	"strings"
	"testing"
)

func TestDesktopOpsAreComputerOnlyAndApartFromMachineOps(t *testing.T) {
	for _, op := range DesktopOps {
		if MachineOp(op) {
			t.Errorf("%s must not be a machine operation: a chat's secure VM has no screen", op)
		}
		if !DesktopOp(op) {
			t.Errorf("DesktopOp(%s) = false", op)
		}
	}
	if DesktopOp(OpReadFile) || DesktopOp("screenshots") {
		t.Fatal("DesktopOp accepts what is not a desktop operation")
	}
	for _, op := range []string{OpScreenshot, OpWaitFor} {
		if !DesktopOpReads(op) {
			t.Errorf("%s only looks at the screen", op)
		}
	}
	for _, op := range []string{OpClick, OpMove, OpDrag, OpScroll, OpType, OpKey, OpLaunch, OpAct} {
		if DesktopOpReads(op) {
			t.Errorf("%s changes the computer and must follow its approval setting", op)
		}
	}
}

func TestDesktopOperationsDescribeCoordinatesForTheModel(t *testing.T) {
	computer := map[string]interface{}{"type": "string"}
	operations := DesktopOperations(ComputerTarget("computer", computer))
	if len(operations) != len(DesktopOps) {
		t.Fatalf("operations = %d, want %d", len(operations), len(DesktopOps))
	}
	for i, operation := range operations {
		if operation.Op != DesktopOps[i] {
			t.Errorf("operation %d = %s, want %s", i, operation.Op, DesktopOps[i])
		}
		if !strings.HasPrefix(operation.Description, desktopPreamble) {
			t.Errorf("%s must say it acts on the person's computer", operation.Op)
		}
		if operation.Reads != DesktopOpReads(operation.Op) || operation.Repeatable == operation.Reads {
			t.Errorf("%s: reads %v, repeatable %v", operation.Op, operation.Reads, operation.Repeatable)
		}
		properties := operation.InputSchema["properties"].(map[string]interface{})
		if _, ok := properties["computer"]; !ok {
			t.Errorf("%s lacks the computer argument", operation.Op)
		}
		if operation.InputSchema["additionalProperties"] != false || operation.OutputSchema == nil {
			t.Errorf("%s must have a closed input and an output schema", operation.Op)
		}
		if _, ok := properties["x"]; ok && !strings.Contains(operation.Description, "pixels of the last full screenshot") {
			t.Errorf("%s takes x but does not say which pixels", operation.Op)
		}
	}
	screenshot := operations[0]
	if !strings.Contains(screenshot.Description, "Zoom into part of the last full screenshot") {
		t.Errorf("screenshot must say it only zooms: %q", screenshot.Description)
	}
	if required, _ := screenshot.InputSchema["required"].([]interface{}); len(required) == 0 || required[len(required)-1] != "region" {
		t.Errorf("screenshot must require a region: %v", screenshot.InputSchema["required"])
	}
	required := screenshot.OutputSchema["required"].([]interface{})
	for _, field := range []string{"width", "height", "scale", "modelMedia"} {
		found := false
		for _, name := range required {
			found = found || name == field
		}
		if !found {
			t.Errorf("screenshot output must require %s", field)
		}
	}
}

// The computer is seen in pictures and driven by pointer and keyboard
// only: no action names an element by its text, reads an accessibility
// tree or recognizes text, and click takes a point.
func TestDesktopOperationsArePixelsOnly(t *testing.T) {
	operations := DesktopOperations(ComputerTarget("computer", map[string]interface{}{"type": "string"}))
	for _, operation := range operations {
		properties := operation.InputSchema["properties"].(map[string]interface{})
		if operation.Op == OpAct {
			properties = properties["steps"].(map[string]interface{})["items"].(map[string]interface{})["properties"].(map[string]interface{})
		}
		for _, name := range []string{"target", "role", "purpose", "text", "screenshot", "scope", "maxNodes"} {
			if _, ok := properties[name]; ok && !(name == "text" && (operation.Op == OpType || operation.Op == OpAct)) {
				t.Errorf("%s takes %s", operation.Op, name)
			}
		}
		for _, word := range []string{"OCR", "accessibility", "read_screen"} {
			if strings.Contains(operation.Description, word) {
				t.Errorf("%s description mentions %s: %q", operation.Op, word, operation.Description)
			}
		}
		if operation.Op == OpClick && fmt.Sprint(operation.InputSchema["required"]) != "[x y]" {
			t.Errorf("click requires %v, want x and y", operation.InputSchema["required"])
		}
	}
}

func TestOnlyClickAndKeyCanBeMarkedConsequential(t *testing.T) {
	for _, operation := range DesktopOperations(ComputerTarget("computer", map[string]interface{}{"type": "string"})) {
		properties := operation.InputSchema["properties"].(map[string]interface{})
		property, ok := properties["consequential"].(map[string]interface{})
		want := operation.Op == OpClick || operation.Op == OpKey
		if ok != want {
			t.Errorf("%s: consequential offered = %v, want %v", operation.Op, ok, want)
			continue
		}
		if !ok {
			continue
		}
		description, _ := property["description"].(string)
		if property["type"] != "boolean" || !strings.Contains(description, "can't be undone or acts outside this computer") ||
			!strings.Contains(description, "Not for edits the app can undo") || !strings.Contains(description, "cancel") {
			t.Errorf("%s: consequential must be a boolean that says when to set it and what the person gets: %v", operation.Op, property)
		}
		required, _ := operation.InputSchema["required"].([]interface{})
		for _, name := range required {
			if name == "consequential" {
				t.Errorf("%s: consequential must be optional", operation.Op)
			}
		}
	}
}

// Every action but screenshot itself answers with the screen after it,
// launch included, with no way to opt out.
func TestEveryActionReturnsTheScreenshotAfterIt(t *testing.T) {
	for _, operation := range DesktopOperations(ComputerTarget("computer", map[string]interface{}{"type": "string"})) {
		output := operation.OutputSchema["properties"].(map[string]interface{})
		_, returned := output["modelMedia"]
		if DesktopOpShowsAfter(operation.Op) != (operation.Op != OpScreenshot) {
			t.Errorf("%s: shows after = %v", operation.Op, DesktopOpShowsAfter(operation.Op))
		}
		if !returned || !strings.Contains(operation.Description, "screenshot") {
			t.Errorf("%s: screenshot returned %v, described %q", operation.Op, returned, operation.Description)
		}
		for _, key := range []string{"display", "view"} {
			if _, ok := output[key]; !ok {
				t.Errorf("%s: output lacks %s, a key its picture is superseded by", operation.Op, key)
			}
		}
	}
}

// A zoomed region never becomes the space coordinates are in, and every
// description that takes coordinates or a region says so.
func TestRegionsAndCoordinatesStayInTheFullScreenshot(t *testing.T) {
	operations := DesktopOperations(ComputerTarget("computer", map[string]interface{}{"type": "string"}))
	screenshot := operations[0]
	if !strings.Contains(screenshot.Description, "give that region and x, y read off the zoom") {
		t.Errorf("screenshot must say how to point at what a zoom shows: %q", screenshot.Description)
	}
	region := screenshot.InputSchema["properties"].(map[string]interface{})["region"].(map[string]interface{})
	if description, _ := region["description"].(string); !strings.Contains(description, "last full screenshot") || !strings.Contains(description, "never a zoom") {
		t.Errorf("region must be in the full screenshot's pixels: %q", description)
	}
	view := screenshot.OutputSchema["properties"].(map[string]interface{})["view"].(map[string]interface{})
	if values := view["enum"].([]interface{}); len(values) != 2 || values[0] != ViewFull || values[1] != ViewZoom {
		t.Errorf("view = %v", values)
	}
	for _, operation := range operations {
		if strings.Contains(operation.Description, "last screenshot") {
			t.Errorf("%s still names the last screenshot, which may be a zoom: %q", operation.Op, operation.Description)
		}
		properties := operation.InputSchema["properties"].(map[string]interface{})
		if operation.Op == OpAct {
			properties = properties["steps"].(map[string]interface{})["items"].(map[string]interface{})["properties"].(map[string]interface{})
		}
		_, takesX := properties["x"]
		if _, ok := properties["region"]; takesX && !ok {
			t.Errorf("%s takes x and y but no zoom's region", operation.Op)
		}
	}
}

func TestActTellsTheModelWhenToUseIt(t *testing.T) {
	operations := DesktopOperations(ComputerTarget("computer", map[string]interface{}{"type": "string"}))
	var act MachineOperation
	for _, operation := range operations {
		if operation.Op == OpAct {
			act = operation
		}
	}
	if act.Op != OpAct || act.Reads {
		t.Fatalf("last operation = %s", act.Op)
	}
	for _, phrase := range []string{"in one call", "in order", "in one response run at the same time", "consequential", "stop at the first that fails", `"done": true`, "or several of these"} {
		if !strings.Contains(act.Description, phrase) {
			t.Errorf("act description lacks %q: %s", phrase, act.Description)
		}
	}
	steps := act.InputSchema["properties"].(map[string]interface{})["steps"].(map[string]interface{})
	if _, capped := steps["maxItems"]; capped || steps["minItems"] != 1 {
		t.Errorf("steps must take one or more, with no maximum: %v", steps)
	}
	op := steps["items"].(map[string]interface{})["properties"].(map[string]interface{})["op"].(map[string]interface{})
	if len(op["enum"].([]interface{})) != len(ActStepOps) {
		t.Errorf("op enum = %v", op["enum"])
	}
}
