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
	for _, op := range []string{OpScreenshot, OpReadScreen} {
		if !DesktopOpReads(op) {
			t.Errorf("%s only looks at the screen", op)
		}
	}
	for _, op := range []string{OpClick, OpMove, OpDrag, OpScroll, OpType, OpKey} {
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
	if !strings.Contains(screenshot.Description, "sets the pixels every later x and y is in") {
		t.Errorf("screenshot must say later coordinates are its pixels: %q", screenshot.Description)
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

// read_screen and act's wait_for tell the model what to do when the focused
// app exposes no accessibility tree, so it stops asking for one.
func TestScreenTreeDescriptionsSayWhatToDoWithoutATree(t *testing.T) {
	if text := desktopDescription(OpReadScreen); !strings.Contains(text, "exposes no tree, don't call it again for that app: use screenshots") {
		t.Errorf("read_screen = %q", text)
	}
	if text := desktopDescription(OpWaitFor); !strings.Contains(text, "OCR") || !strings.Contains(text, "no tree") {
		t.Errorf("wait_for = %q", text)
	}
}

// click and act's click and wait_for steps name an element by its text,
// and the descriptions say when to prefer it over coordinates.
func TestClickNamesAnElementInsteadOfAPoint(t *testing.T) {
	operations := DesktopOperations(ComputerTarget("computer", map[string]interface{}{"type": "string"}))
	for _, operation := range operations {
		properties := operation.InputSchema["properties"].(map[string]interface{})
		_, hasTarget := properties["target"]
		if hasTarget != (operation.Op == OpClick || operation.Op == OpWaitFor) {
			t.Errorf("%s: target offered = %v", operation.Op, hasTarget)
		}
		if operation.Op != OpClick {
			continue
		}
		if _, required := operation.InputSchema["required"]; required {
			t.Error("click must take x and y or target, so neither is required")
		}
		for _, phrase := range []string{"Prefer target", "accessibility tree", "use x and y", "canvases"} {
			if !strings.Contains(operation.Description, phrase) {
				t.Errorf("click description lacks %q", phrase)
			}
		}
		target := properties["target"].(map[string]interface{})
		if fmt.Sprint(target["required"]) != "[text]" || target["additionalProperties"] != false {
			t.Errorf("target schema = %v", target)
		}
	}
	var act MachineOperation
	for _, operation := range operations {
		if operation.Op == OpAct {
			act = operation
		}
	}
	step := act.InputSchema["properties"].(map[string]interface{})["steps"].(map[string]interface{})["items"].(map[string]interface{})["properties"].(map[string]interface{})
	if _, ok := step["target"]; !ok {
		t.Error("act steps must take a target")
	}
	if _, ok := step["role"]; ok {
		t.Error("wait_for's role moved into target")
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
		if property["type"] != "boolean" || !strings.Contains(description, "sends") || !strings.Contains(description, "cancel") {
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

func TestInputActionsOfferTheScreenshotAfterThem(t *testing.T) {
	for _, operation := range DesktopOperations(ComputerTarget("computer", map[string]interface{}{"type": "string"})) {
		properties := operation.InputSchema["properties"].(map[string]interface{})
		_, offered := properties["screenshot"]
		output := operation.OutputSchema["properties"].(map[string]interface{})
		_, returned := output["modelMedia"]
		if !DesktopOpShowsAfter(operation.Op) {
			if offered || returned && !operation.Reads {
				t.Errorf("%s has no screenshot after it", operation.Op)
			}
			continue
		}
		if offered == (operation.Op == OpWaitFor) || !returned || !strings.Contains(operation.Description, "screenshot") {
			t.Errorf("%s: screenshot offered %v, returned %v, described %q", operation.Op, offered, returned, operation.Description)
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
	if !strings.Contains(screenshot.Description, "x and y stay in the full screenshot's pixels") {
		t.Errorf("screenshot must say a zoom keeps coordinates in the full screenshot: %q", screenshot.Description)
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
	for _, phrase := range []string{"in one call", "in order", "in one response run at the same time", "consequential", "stop at the first that fails", "wait_for its window"} {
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

// screenshot and read_screen tell the model to read text, not zoom
// into strip after strip.
func TestDesktopDescriptionsSayHowToReadTheScreen(t *testing.T) {
	for _, op := range []string{OpScreenshot, OpReadScreen} {
		if !strings.Contains(desktopDescription(op), ReadingRule) {
			t.Errorf("%s description misses the reading rule", op)
		}
	}
}
func TestRoleMatchesAcrossPlatforms(t *testing.T) {
	for _, tc := range []struct {
		role, asked string
		want        bool
	}{
		{"push button", "button", true}, {"AXButton", "button", true}, {"Button", "button", true},
		{"hyperlink", "link", true}, {"Hyperlink", "link", true},
		{"entry", "textbox", true}, {"Edit", "textbox", true}, {"TextField", "textbox", true},
		{"check box", "checkbox", true}, {"CheckBox", "checkbox", true},
		{"menu item", "menuitem", true}, {"page tab", "tab", true},
		{"link", "button", false}, {"label", "textbox", false}, {"anything", "", true},
	} {
		if got := RoleMatches(tc.role, tc.asked); got != tc.want {
			t.Errorf("RoleMatches(%q, %q) = %v", tc.role, tc.asked, got)
		}
	}
}
