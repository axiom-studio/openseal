package client

import (
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"strings"
	"testing"

	"github.com/axiom-studio/openseal/pkg/computer/desktop"
	"github.com/axiom-studio/openseal/pkg/workspace"
)

// changingScreen is a screen whose accessibility tree and picture change
// as it is read: trees[i] is the tree on the i-th read (the last one
// stays), frames[i] the grey of the i-th capture. A nil trees has no
// tree at all.
type changingScreen struct {
	*fakeDesktop
	trees  []desktop.Tree
	reads  int
	frames []uint8
	shots  int
}

func (c *changingScreen) Tree(context.Context, bool, int) (desktop.Tree, error) {
	if c.trees == nil {
		return desktop.Tree{}, errors.New("no window has focus, or its app does not expose its accessibility tree")
	}
	tree := c.trees[min(c.reads, len(c.trees)-1)]
	c.reads++
	return tree, nil
}

func (c *changingScreen) Capture(_ context.Context, area image.Rectangle, size image.Point) (image.Image, error) {
	grey := uint8(0)
	if len(c.frames) > 0 {
		grey = c.frames[min(c.shots, len(c.frames)-1)]
	}
	c.shots++
	picture := image.NewRGBA(image.Rectangle{Max: size})
	for y := range size.Y {
		for x := range size.X {
			picture.SetRGBA(x, y, color.RGBA{grey, grey, grey, 255})
		}
	}
	return picture, nil
}

func newChangingScreen(screen *changingScreen) *screenControl {
	screen.fakeDesktop = &fakeDesktop{displays: []desktop.Display{{Bounds: image.Rect(0, 0, 1600, 1000), Primary: true}}}
	return newScreenControl(func() (Desktop, error) {
		return Desktop{Screen: screen, Input: screen.fakeDesktop, Reader: screen}, nil
	}, nil)
}

func actResult(t *testing.T, s *screenControl, steps ...map[string]any) workspace.DesktopActionResult {
	t.Helper()
	result := desktopCall(t, s, workspace.OpAct, map[string]any{"steps": steps})
	if !result.OK {
		t.Fatalf("act failed: %+v", result.Error)
	}
	var out workspace.DesktopActionResult
	if err := json.Unmarshal(result.Result, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestWaitForWaitsUntilTheElementAppears(t *testing.T) {
	inbox := desktop.Tree{Nodes: []desktop.Node{{Role: "push button", Name: "Compose"}, {Role: "label", Name: "Inbox (3)"}}}
	screen := &changingScreen{trees: []desktop.Tree{{}, {}, inbox}}
	s := newChangingScreen(screen)
	out := actResult(t, s,
		map[string]any{"op": "key", "keys": "cmd+space"},
		map[string]any{"op": "wait_for", "target": map[string]any{"text": "inbox"}},
		map[string]any{"op": "wait_for", "target": map[string]any{"text": "compose", "role": "button"}},
		map[string]any{"op": "type", "text": "hi"})
	if !out.Success || out.Steps != 4 || out.Error != "" {
		t.Fatalf("act = %+v", out)
	}
	if screen.reads != 4 {
		t.Errorf("read the tree %d times, want 3 polls then 1", screen.reads)
	}
}

func TestWaitForGoneWaitsUntilTheElementGoes(t *testing.T) {
	dialog := desktop.Tree{Window: "Saving…"}
	screen := &changingScreen{trees: []desktop.Tree{dialog, dialog, {Window: "Report"}}}
	out := actResult(t, newChangingScreen(screen), map[string]any{"op": "wait_for", "target": map[string]any{"text": "saving"}, "gone": true})
	if !out.Success || screen.reads != 3 {
		t.Fatalf("act = %+v after %d reads", out, screen.reads)
	}
}

func TestWaitForTimeoutStopsTheStepsAndShowsTheScreen(t *testing.T) {
	screen := &changingScreen{trees: []desktop.Tree{{}}}
	s := newChangingScreen(screen)
	out := actResult(t, s,
		map[string]any{"op": "click", "x": 10, "y": 10},
		map[string]any{"op": "wait_for", "target": map[string]any{"text": "Inbox"}, "timeoutMs": 300},
		map[string]any{"op": "type", "text": "never typed"})
	if out.Success || out.Steps != 1 || out.ScreenshotResult == nil {
		t.Fatalf("act = %+v, want stopped at step 2 with a screenshot", out)
	}
	if out.Error != "Step 2 of 3 (wait_for): Waited 0.3 s for 'Inbox' and it didn't appear. Step 1 was done." {
		t.Errorf("error = %q", out.Error)
	}
	for _, event := range screen.fakeDesktop.events {
		if strings.HasPrefix(event, "type") {
			t.Fatal("steps after a timed-out wait_for must not run")
		}
	}
}

func TestWaitForTextNeedsTheTree(t *testing.T) {
	out := actResult(t, newChangingScreen(&changingScreen{}), map[string]any{"op": "wait_for", "target": map[string]any{"text": "Inbox"}})
	if out.Success || !strings.Contains(out.Error, "Take a screenshot instead") || !strings.Contains(out.Error, "accessibility tree") {
		t.Fatalf("act = %+v, want a failure that says to take a screenshot", out)
	}
}

func TestWaitForWithoutTextWaitsForTheScreenToSettle(t *testing.T) {
	// The window opens over two frames, then holds still.
	screen := &changingScreen{frames: []uint8{0, 0, 120, 200, 200}}
	out := actResult(t, newChangingScreen(screen), map[string]any{"op": "wait_for"})
	if !out.Success {
		t.Fatalf("act = %+v", out)
	}
	still := &changingScreen{frames: []uint8{40}}
	out = actResult(t, newChangingScreen(still), map[string]any{"op": "wait_for", "timeoutMs": 400})
	if out.Success || !strings.Contains(out.Error, "Waited 0.4 s for the screen to change and it didn't.") {
		t.Fatalf("still screen = %+v", out)
	}
}

func TestWaitForNamesItsElementInTarget(t *testing.T) {
	s, fake := newFakeScreen()
	result := desktopCall(t, s, workspace.OpAct, map[string]any{"steps": []map[string]any{
		{"op": "key", "keys": "tab"}, {"op": "wait_for", "text": "Inbox"}}})
	if result.OK || !strings.Contains(result.Error.Message, "wait_for names its element in target") || len(fake.events) != 0 {
		t.Fatalf("act = %+v, events %v", result.Error, fake.events)
	}
}

func TestWaitForChecksItsTimeout(t *testing.T) {
	s, fake := newFakeScreen()
	result := desktopCall(t, s, workspace.OpAct, map[string]any{"steps": []map[string]any{
		{"op": "key", "keys": "tab"}, {"op": "wait_for", "target": map[string]any{"text": "x"}, "timeoutMs": workspace.MaximumWaitForMs + 1}}})
	if result.OK || !strings.Contains(result.Error.Message, "No step was done.") || len(fake.events) != 0 {
		t.Fatalf("act = %+v, events %v", result.Error, fake.events)
	}
}
