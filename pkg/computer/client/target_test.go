package client

import (
	"context"
	"encoding/json"
	"errors"
	"image"
	"strings"
	"testing"

	"github.com/axiom-studio/openseal/pkg/computer/desktop"
	"github.com/axiom-studio/openseal/pkg/workspace"
)

// scopedTrees answers the focused window's tree and every window's apart;
// a nil error with an empty tree is a window with nothing in it.
type scopedTrees struct {
	focused, every       desktop.Tree
	focusedErr, everyErr error
}

func (r scopedTrees) Tree(_ context.Context, screen bool, _ int) (desktop.Tree, error) {
	if screen {
		return r.every, r.everyErr
	}
	return r.focused, r.focusedErr
}

// newTargetScreen is a 2048×1280 display shown at 1024×640 (scale 2) whose
// tree reader is r.
func newTargetScreen(r ScreenReader) (*screenControl, *fakeDesktop) {
	fake := &fakeDesktop{displays: []desktop.Display{{Bounds: image.Rect(0, 0, 2048, 1280), Primary: true}}}
	return newScreenControl(func() (Desktop, error) { return Desktop{Screen: fake, Input: fake, Reader: r}, nil }, nil), fake
}

func clickTarget(t *testing.T, s *screenControl, target map[string]any) (workspace.DesktopActionResult, string) {
	t.Helper()
	result := desktopCall(t, s, workspace.OpClick, map[string]any{"target": target, "screenshot": false})
	if !result.OK {
		return workspace.DesktopActionResult{}, result.Error.Message
	}
	var out workspace.DesktopActionResult
	if err := json.Unmarshal(result.Result, &out); err != nil {
		t.Fatal(err)
	}
	return out, ""
}

var profile = desktop.Tree{App: "Firefox", Window: "Profile", Nodes: []desktop.Node{
	{Depth: 0, Role: "frame", Name: "Profile", Bounds: image.Rect(0, 0, 2048, 1280)},
	{Depth: 1, Role: "link", Name: "Followers you know", Bounds: image.Rect(100, 900, 400, 940)},
	{Depth: 1, Role: "link", Name: "Followers", Bounds: image.Rect(800, 400, 1000, 440)},
	{Depth: 2, Role: "text", Name: "Followers", Bounds: image.Rect(820, 405, 980, 435)},
	{Depth: 1, Role: "push button", Name: "Follow", Bounds: image.Rect(1600, 200, 1800, 260)},
	{Depth: 1, Role: "push button", Name: "Save", Bounds: image.Rect(100, 100, 200, 140)},
	{Depth: 1, Role: "push button", Name: "Save", Bounds: image.Rect(1700, 1100, 1800, 1140)},
	{Depth: 1, Role: "link", Name: "Save", Bounds: image.Rect(1000, 1000, 1100, 1040)},
	{Depth: 1, Role: "push button", Name: "Delete", Disabled: true, Bounds: image.Rect(300, 300, 400, 340)},
}}

func TestClickByTargetClicksTheExactMatchsCentre(t *testing.T) {
	s, fake := newTargetScreen(scopedTrees{focused: profile})
	out, failure := clickTarget(t, s, map[string]any{"text": "followers"})
	if failure != "" {
		t.Fatal(failure)
	}
	// The link and the text inside it are one place: the text's centre.
	fake.took(t, "move 900,420", "button 0 true 1", "button 0 false 1")
	if out.Clicked != `text "Followers" at 450, 210` {
		t.Errorf("clicked = %q", out.Clicked)
	}
}

func TestClickByTargetRoleNarrowsAndAmbiguityListsCandidates(t *testing.T) {
	s, fake := newTargetScreen(scopedTrees{focused: profile})
	_, failure := clickTarget(t, s, map[string]any{"text": "Save"})
	if !strings.Contains(failure, `3 elements show "Save"`) || !strings.Contains(failure, `push button "Save" at 75, 60`) || !strings.Contains(failure, "Add role") {
		t.Fatalf("ambiguous = %q", failure)
	}
	if _, failure := clickTarget(t, s, map[string]any{"text": "Save", "role": "link"}); failure != "" {
		t.Fatal(failure)
	}
	fake.took(t, "move 1050,1020", "button 0 true 1", "button 0 false 1")
	if _, failure := clickTarget(t, s, map[string]any{"text": "Delete"}); !strings.Contains(failure, "disabled") {
		t.Fatalf("disabled = %q", failure)
	}
}

func TestClickByTargetLooksBeyondTheFocusedWindow(t *testing.T) {
	every := desktop.Tree{Nodes: []desktop.Node{{Role: "AXButton", Name: "Allow", Bounds: image.Rect(1000, 600, 1100, 640)}}}
	s, fake := newTargetScreen(scopedTrees{focused: profile, every: every})
	if _, failure := clickTarget(t, s, map[string]any{"text": "Allow", "role": "button"}); failure != "" {
		t.Fatal(failure)
	}
	fake.took(t, "move 1050,620", "button 0 true 1", "button 0 false 1")
	if _, failure := clickTarget(t, s, map[string]any{"text": "Nowhere"}); !strings.Contains(failure, `No element on the screen shows "Nowhere"`) {
		t.Fatalf("missing = %q", failure)
	}
}

func TestClickByTargetWithoutATreeFailsWithItsReason(t *testing.T) {
	noTree := errors.New("the focused app exposes no accessibility tree; take a screenshot instead")
	s, fake := newTargetScreen(scopedTrees{focusedErr: noTree, everyErr: noTree})
	if _, failure := clickTarget(t, s, map[string]any{"text": "Followers"}); failure != "The focused app exposes no accessibility tree; take a screenshot instead." {
		t.Fatalf("no tree = %q", failure)
	}
	unplaced := desktop.Tree{Nodes: []desktop.Node{{Role: "link", Name: "Followers"}}}
	s, _ = newTargetScreen(scopedTrees{focused: unplaced, every: unplaced})
	if _, failure := clickTarget(t, s, map[string]any{"text": "Followers"}); !strings.Contains(failure, "can't tell where it is") {
		t.Fatalf("unplaced = %q", failure)
	}
	readerless := newScreenControl(func() (Desktop, error) { return Desktop{Screen: fake, Input: fake}, nil }, nil)
	if _, failure := clickTarget(t, readerless, map[string]any{"text": "Followers"}); !strings.Contains(failure, "click x and y") {
		t.Fatalf("no reader = %q", failure)
	}
	if len(fake.events) != 0 {
		t.Fatalf("a failed target must not click: %v", fake.events)
	}
}

func TestClickTakesTargetOrPointNotBoth(t *testing.T) {
	s, _ := newTargetScreen(scopedTrees{focused: profile})
	result := desktopCall(t, s, workspace.OpClick, map[string]any{"x": 1, "y": 1, "target": map[string]any{"text": "Follow"}})
	if result.OK || !strings.Contains(result.Error.Message, "not both") {
		t.Fatalf("both = %+v", result)
	}
	if result := desktopCall(t, s, workspace.OpClick, map[string]any{}); result.OK || !strings.Contains(result.Error.Message, "x and y are required") {
		t.Fatalf("neither = %+v", result)
	}
	if result := desktopCall(t, s, workspace.OpMove, map[string]any{"target": map[string]any{"text": "Follow"}}); result.OK || !strings.Contains(result.Error.Message, "only click and wait_for") {
		t.Fatalf("move by target = %+v", result)
	}
}

func TestActClicksTargetsWhenTheirStepRuns(t *testing.T) {
	s, fake := newTargetScreen(scopedTrees{focused: profile})
	result := desktopCall(t, s, workspace.OpAct, map[string]any{"screenshot": false, "steps": []map[string]any{
		{"op": "key", "keys": "tab"},
		{"op": "click", "target": map[string]any{"text": "Follow", "role": "button"}},
	}})
	if !result.OK {
		t.Fatalf("act = %+v", result.Error)
	}
	fake.took(t, "key tab true", "key tab false", "move 1700,230", "button 0 true 1", "button 0 false 1")
	result = desktopCall(t, s, workspace.OpAct, map[string]any{"steps": []map[string]any{
		{"op": "scroll", "direction": "down", "target": map[string]any{"text": "Follow"}}}})
	if result.OK || !strings.Contains(result.Error.Message, "No step was done.") {
		t.Fatalf("scroll by target = %+v", result.Error)
	}
}

func TestActTypesIntoATargetField(t *testing.T) {
	search := desktop.Tree{App: "Files", Window: "Files", Nodes: []desktop.Node{
		{Depth: 1, Role: "entry", Name: "Search", Bounds: image.Rect(400, 100, 800, 140)},
	}}
	s, fake := newTargetScreen(scopedTrees{focused: search})
	result := desktopCall(t, s, workspace.OpAct, map[string]any{"screenshot": false, "steps": []map[string]any{
		{"op": "type", "text": "notes", "target": map[string]any{"text": "Search", "role": "textbox"}, "expect": "The search box shows notes"},
	}})
	if !result.OK {
		t.Fatalf("act = %+v", result.Error)
	}
	fake.took(t, "move 600,120", "button 0 true 1", "button 0 false 1", "type notes")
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
		if got := roleMatches(tc.role, tc.asked); got != tc.want {
			t.Errorf("roleMatches(%q, %q) = %v", tc.role, tc.asked, got)
		}
	}
}
