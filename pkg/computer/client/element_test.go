package client

import (
	"context"
	"fmt"
	"image"
	"testing"

	"github.com/axiom-studio/openseal/pkg/computer/bridge"
	"github.com/axiom-studio/openseal/pkg/computer/desktop"
	"github.com/axiom-studio/openseal/pkg/workspace"
)

// ownPointer is a desktop whose elements can be acted on and whose
// person's pointer, agent's pointer and clicks without the pointer are
// recorded in fake's events.
type ownPointer struct {
	fake *fakeDesktop
	// refuse are the element methods that fail with ErrNoAction.
	refuse map[string]bool
	// person is where the person's pointer is; moved, when set, is where
	// they move it during the next action.
	person image.Point
	moved  *image.Point
	// clicker makes the Desktop's Clicker; clickable says it can click.
	clicker, clickable bool
	yielded            int
}

func (o *ownPointer) element(op string, node desktop.Node, extra string) error {
	if o.refuse[op] {
		return fmt.Errorf("%w: test", desktop.ErrNoAction)
	}
	o.fake.events = append(o.fake.events, op+" "+node.Name+extra)
	return nil
}

func (o *ownPointer) Press(_ context.Context, node desktop.Node) error {
	return o.element("press", node, "")
}

func (o *ownPointer) Focus(_ context.Context, node desktop.Node) error {
	return o.element("focus", node, "")
}

func (o *ownPointer) Insert(_ context.Context, node desktop.Node, text string) error {
	return o.element("insert", node, " "+text)
}

func (o *ownPointer) Position(context.Context) (image.Point, error) { return o.person, nil }

func (o *ownPointer) ClickAt(_ context.Context, at image.Point, _ desktop.Button, clicks int) error {
	if !o.clickable {
		return fmt.Errorf("%w: test", desktop.ErrNoAction)
	}
	o.fake.events = append(o.fake.events, fmt.Sprintf("click without pointer %d,%d ×%d", at.X, at.Y, clicks))
	return nil
}

func (o *ownPointer) PointAt(_ context.Context, at image.Point) {
	o.fake.events = append(o.fake.events, fmt.Sprintf("agent pointer %d,%d", at.X, at.Y))
}

// input records the real pointer moving, so Position follows it as a
// backend's would, unless the person takes it.
type input struct {
	*fakeDesktop
	o *ownPointer
}

func (i input) MoveTo(ctx context.Context, at image.Point) error {
	i.o.person = at
	return i.fakeDesktop.MoveTo(ctx, at)
}

func (i input) Button(ctx context.Context, button desktop.Button, down bool, click int) error {
	if i.o.moved != nil && !down {
		i.o.person, i.o.moved = *i.o.moved, nil
	}
	return i.fakeDesktop.Button(ctx, button, down, click)
}

// agentPresses leaves presses of the agent's pointer out of the events.
type agentPresses struct{ *ownPointer }

func (agentPresses) Press(bool) {}

func newOwnPointerScreen(tree desktop.Tree) (*screenControl, *fakeDesktop, *ownPointer) {
	fake := &fakeDesktop{displays: []desktop.Display{{Bounds: image.Rect(0, 0, 2048, 1280), Primary: true}}}
	o := &ownPointer{fake: fake, refuse: map[string]bool{}, person: image.Pt(5, 5)}
	open := func() (Desktop, error) {
		d := Desktop{Screen: fake, Input: input{fake, o}, Reader: scopedTrees{focused: tree}, Elements: o, Cursor: o,
			Pointer: agentPresses{o}, Yield: func() { o.yielded++ }}
		if o.clicker {
			d.Clicker = o
		}
		return d, nil
	}
	return newScreenControl(open, nil), fake, o
}

var form = desktop.Tree{App: "Mail", Window: "New message", Nodes: []desktop.Node{
	{Depth: 1, Role: "push button", Name: "Send", Bounds: image.Rect(100, 100, 200, 140)},
	{Depth: 1, Role: "entry", Name: "Subject", Bounds: image.Rect(400, 100, 800, 140)},
	{Depth: 1, Role: "label", Name: "Draft saved", Bounds: image.Rect(400, 1000, 600, 1040)},
}}

func TestClickOnANamedElementPressesItWithoutThePointer(t *testing.T) {
	s, fake, _ := newOwnPointerScreen(form)
	if _, failure := clickTarget(t, s, map[string]any{"text": "Send"}); failure != "" {
		t.Fatal(failure)
	}
	fake.took(t, "agent pointer 150,120", "press Send")
}

func TestClickOnAFieldFocusesIt(t *testing.T) {
	s, fake, _ := newOwnPointerScreen(form)
	if _, failure := clickTarget(t, s, map[string]any{"text": "Subject"}); failure != "" {
		t.Fatal(failure)
	}
	fake.took(t, "agent pointer 600,120", "focus Subject")
}

func TestElementThatCantBePressedIsClickedAndThePointerGoesBack(t *testing.T) {
	s, fake, o := newOwnPointerScreen(form)
	o.refuse["press"] = true
	if _, failure := clickTarget(t, s, map[string]any{"text": "Draft saved"}); failure != "" {
		t.Fatal(failure)
	}
	fake.took(t, "agent pointer 500,1020", "agent pointer 500,1020", "move 500,1020", "button 0 true 1", "button 0 false 1", "move 5,5")
	if o.person != image.Pt(5, 5) {
		t.Fatalf("the person's pointer was left at %v", o.person)
	}
}

func TestRightClickTakesThePointerEvenOnAnElement(t *testing.T) {
	s, fake, _ := newOwnPointerScreen(form)
	result := desktopCall(t, s, workspace.OpClick, map[string]any{"target": map[string]any{"text": "Send"}, "button": "right", "screenshot": false})
	if !result.OK {
		t.Fatal(result.Error)
	}
	fake.took(t, "agent pointer 150,120", "move 150,120", "button 1 true 1", "button 1 false 1", "move 5,5")
}

func TestPointClicksGoWithoutThePointerWhenTheClickerCan(t *testing.T) {
	s, fake, o := newOwnPointerScreen(form)
	o.clicker, o.clickable = true, true
	result := desktopCall(t, s, workspace.OpClick, map[string]any{"x": 100, "y": 50, "clicks": 2, "screenshot": false})
	if !result.OK {
		t.Fatal(result.Error)
	}
	fake.took(t, "agent pointer 201,101", "click without pointer 201,101 ×2")
	o.clickable = false
	if result := desktopCall(t, s, workspace.OpClick, map[string]any{"x": 100, "y": 50, "screenshot": false}); !result.OK {
		t.Fatal(result.Error)
	}
	fake.took(t, "agent pointer 201,101", "move 201,101", "button 0 true 1", "button 0 false 1", "move 5,5")
}

func TestPersonMovingThePointerMidActionPausesTheAgent(t *testing.T) {
	s, fake, o := newOwnPointerScreen(form)
	o.moved = &image.Point{X: 900, Y: 700}
	result := desktopCall(t, s, workspace.OpClick, map[string]any{"x": 100, "y": 50, "screenshot": false})
	if result.OK || result.Error.Code != bridge.ErrorCancelled || o.yielded != 1 {
		t.Fatalf("click = %+v, yielded %d", result, o.yielded)
	}
	// The pointer is the person's now: it isn't moved back.
	fake.took(t, "agent pointer 201,101", "move 201,101", "button 0 true 1", "button 0 false 1")
}

func TestHoverLeavesThePointerUntilTheNextAction(t *testing.T) {
	s, fake, _ := newOwnPointerScreen(form)
	for _, call := range []map[string]any{{"x": 300, "y": 300}, {"x": 310, "y": 300}} {
		if result := desktopCall(t, s, workspace.OpMove, map[string]any{"x": call["x"], "y": call["y"], "screenshot": false}); !result.OK {
			t.Fatal(result.Error)
		}
	}
	if result := desktopCall(t, s, workspace.OpClick, map[string]any{"x": 320, "y": 310, "screenshot": false}); !result.OK {
		t.Fatal(result.Error)
	}
	// The click puts the pointer back where the person had it before the
	// first hover.
	fake.took(t, "agent pointer 601,601", "move 601,601", "agent pointer 621,601", "move 621,601",
		"agent pointer 641,621", "move 641,621", "button 0 true 1", "button 0 false 1", "move 5,5")
}

func TestTypeIntoAFieldGoesThroughAccessibility(t *testing.T) {
	s, fake, o := newOwnPointerScreen(form)
	act := func(text string) {
		t.Helper()
		result := desktopCall(t, s, workspace.OpAct, map[string]any{"screenshot": false, "steps": []map[string]any{
			{"op": "type", "text": text, "target": map[string]any{"text": "Subject"}}}})
		if !result.OK {
			t.Fatal(result.Error)
		}
	}
	act("Plans")
	fake.took(t, "agent pointer 600,120", "insert Subject Plans")
	// A line break is a key the app acts on: it is typed.
	act("Plans\n")
	fake.took(t, "agent pointer 600,120", "focus Subject", "type Plans\n")
	o.refuse["insert"], o.refuse["focus"] = true, true
	act("Plans")
	fake.took(t, "agent pointer 600,120", "agent pointer 600,120", "move 600,120", "button 0 true 1", "button 0 false 1", "move 5,5", "type Plans")
}

func TestUnplacedElementIsPressedThroughAccessibility(t *testing.T) {
	unplaced := desktop.Tree{Nodes: []desktop.Node{{Role: "push button", Name: "Send"}}}
	s, fake, o := newOwnPointerScreen(unplaced)
	if _, failure := clickTarget(t, s, map[string]any{"text": "Send"}); failure != "" {
		t.Fatal(failure)
	}
	fake.took(t, "press Send")
	o.refuse["press"] = true
	if _, failure := clickTarget(t, s, map[string]any{"text": "Send"}); failure == "" {
		t.Fatal("an unplaced element that can't be pressed was clicked somewhere")
	}
}
