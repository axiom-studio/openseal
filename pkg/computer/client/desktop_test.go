package client

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"strings"
	"testing"

	"github.com/axiom-studio/openseal/pkg/capability"
	"github.com/axiom-studio/openseal/pkg/computer/bridge"
	"github.com/axiom-studio/openseal/pkg/computer/desktop"
	"github.com/axiom-studio/openseal/pkg/workspace"
)

// fakeDesktop records what the bridge asked of the screen, pointer and
// keyboard.
type fakeDesktop struct {
	displays []desktop.Display
	captured []image.Rectangle
	events   []string
	// shade is the brightness every captured pixel has.
	shade uint8
}

func (f *fakeDesktop) Displays(context.Context) ([]desktop.Display, error) { return f.displays, nil }

func (f *fakeDesktop) Capture(_ context.Context, area image.Rectangle, _ image.Point) (image.Image, error) {
	f.captured = append(f.captured, area)
	picture := image.NewRGBA(image.Rectangle{Max: area.Size()})
	for i := range picture.Pix {
		picture.Pix[i] = f.shade
	}
	return picture, nil
}

func (f *fakeDesktop) MoveTo(_ context.Context, at image.Point) error {
	f.events = append(f.events, fmt.Sprintf("move %d,%d", at.X, at.Y))
	return nil
}

func (f *fakeDesktop) Button(_ context.Context, button desktop.Button, down bool, click int) error {
	f.events = append(f.events, fmt.Sprintf("button %d %v %d", button, down, click))
	return nil
}

func (f *fakeDesktop) Scroll(_ context.Context, dx, dy int) error {
	f.events = append(f.events, fmt.Sprintf("scroll %d,%d", dx, dy))
	return nil
}

func (f *fakeDesktop) Key(_ context.Context, key desktop.Key, down bool) error {
	f.events = append(f.events, fmt.Sprintf("key %s %v", key.Label(), down))
	return nil
}

func (f *fakeDesktop) Type(_ context.Context, text string) error {
	f.events = append(f.events, "type "+text)
	return nil
}

func newFakeScreen() (*screenControl, *fakeDesktop) {
	fake := &fakeDesktop{displays: []desktop.Display{{Bounds: image.Rect(0, 0, 2048, 1280), Primary: true}, {Bounds: image.Rect(2048, 0, 3968, 1080)}}}
	return newScreenControl(func() (Desktop, error) { return Desktop{Screen: fake, Input: fake}, nil }, nil), fake
}

func desktopCall(t *testing.T, s *screenControl, op string, args any) bridge.Result {
	t.Helper()
	encoded, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return s.execute(t.Context(), bridge.Call{ID: "c1", Op: op, Args: encoded})
}

// fullShot takes a full screenshot as the host does (capture), with args
// as a screenshot's input, and answers as a call would.
func fullShot(t *testing.T, s *screenControl, run string, args map[string]any) bridge.Result {
	t.Helper()
	var in workspace.ScreenshotInput
	encoded, _ := json.Marshal(args)
	if err := json.Unmarshal(encoded, &in); err != nil {
		t.Fatal(err)
	}
	shot, err := s.capture(t.Context(), run, in)
	if err != nil {
		var callErr *bridge.CallError
		errors.As(err, &callErr)
		return bridge.Result{ID: "c1", Error: callErr}
	}
	out, _ := json.Marshal(shot)
	return bridge.Result{ID: "c1", OK: true, Result: out}
}

func (f *fakeDesktop) took(t *testing.T, want ...string) {
	t.Helper()
	if strings.Join(f.events, "\n") != strings.Join(want, "\n") {
		t.Fatalf("events:\n%s\nwant:\n%s", strings.Join(f.events, "\n"), strings.Join(want, "\n"))
	}
	f.events = nil
}

func TestScreenshotStatesItsScaleAndClicksUseItsPixels(t *testing.T) {
	s, fake := newFakeScreen()
	result := fullShot(t, s, "", map[string]any{})
	if !result.OK {
		t.Fatalf("screenshot = %+v", result.Error)
	}
	var shot workspace.ScreenshotResult
	if err := json.Unmarshal(result.Result, &shot); err != nil {
		t.Fatal(err)
	}
	if shot.Width != 1024 || shot.Height != 640 || shot.Scale != 2 || shot.ModelMedia.MediaType != "image/jpeg" || len(shot.Displays) != 2 || !shot.Displays[0].Primary {
		t.Fatalf("screenshot = %+v", shot)
	}
	data, err := base64.StdEncoding.DecodeString(shot.ModelMedia.ContentBase64)
	if err != nil {
		t.Fatal(err)
	}
	if config, err := jpeg.DecodeConfig(strings.NewReader(string(data))); err != nil || config.Width != 1024 || config.Height != 640 {
		t.Fatalf("picture = %+v, %v", config, err)
	}

	result = desktopCall(t, s, workspace.OpClick, map[string]any{"x": 640, "y": 400, "clicks": 2, "modifiers": []string{"cmd", "shift"}})
	if !result.OK {
		t.Fatalf("click = %+v", result.Error)
	}
	fake.took(t, "move 1281,801", "key cmd true", "key shift true",
		"button 0 true 1", "button 0 false 1", "button 0 true 2", "button 0 false 2",
		"key shift false", "key cmd false")

	result = desktopCall(t, s, workspace.OpClick, map[string]any{"x": 1024, "y": 0})
	if result.OK || !strings.Contains(result.Error.Message, "outside the full screenshot") {
		t.Fatalf("click outside = %+v", result)
	}
}

// A region screenshot is a zoomed picture only: clicks, later regions and
// act steps stay in the full screenshot's pixels, even after two zooms.
func TestRegionScreenshotZoomsButCoordinatesStayFull(t *testing.T) {
	s, fake := newFakeScreen()
	fullShot(t, s, "", map[string]any{})
	result := desktopCall(t, s, workspace.OpScreenshot, map[string]any{"region": map[string]any{"x": 100, "y": 100, "width": 200, "height": 100}, "format": "png"})
	if !result.OK {
		t.Fatalf("region = %+v", result.Error)
	}
	if got := fake.captured[1]; got != image.Rect(200, 200, 600, 400) {
		t.Fatalf("captured %v", got)
	}
	var shot workspace.ScreenshotResult
	_ = json.Unmarshal(result.Result, &shot)
	if shot.Width != 400 || shot.Height != 200 || shot.Scale != 1 || shot.ModelMedia.MediaType != "image/png" {
		t.Fatalf("region screenshot = %+v", shot)
	}
	if shot.View != workspace.ViewZoom || shot.Region == nil || *shot.Region != (workspace.Region{X: 100, Y: 100, Width: 200, Height: 100}) ||
		!strings.Contains(shot.Note, "of the full 1024×640 screenshot; x and y stay in the full screenshot's pixels") ||
		!strings.Contains(shot.Note, `(x 0–399, y 0–199) with "region": {"x": 100, "y": 100, "width": 200, "height": 100}`) {
		t.Fatalf("region screenshot view = %q, region %+v, note %q", shot.View, shot.Region, shot.Note)
	}
	desktopCall(t, s, workspace.OpMove, map[string]any{"x": 0, "y": 0})
	fake.took(t, "move 1,1")

	// A second region outside the first zoom's 400×200 but inside the full
	// 1024×640 screenshot is read in the full screenshot's pixels.
	result = desktopCall(t, s, workspace.OpScreenshot, map[string]any{"region": map[string]any{"x": 800, "y": 500, "width": 224, "height": 140}})
	if !result.OK {
		t.Fatalf("second region = %+v", result.Error)
	}
	if got := fake.captured[len(fake.captured)-1]; got != image.Rect(1600, 1000, 2048, 1280) {
		t.Fatalf("second region captured %v", got)
	}
	result = desktopCall(t, s, workspace.OpAct, map[string]any{"steps": []map[string]any{{"op": "click", "x": 1023, "y": 639}}})
	if !result.OK {
		t.Fatalf("act after zooms = %+v", result.Error)
	}
	result = desktopCall(t, s, workspace.OpScreenshot, map[string]any{"region": map[string]any{"x": 1000, "y": 600, "width": 100, "height": 50}})
	if result.OK || !strings.Contains(result.Error.Message, "inside the full screenshot, which is 1024×640 pixels") {
		t.Fatalf("region past the full screenshot = %+v", result)
	}

	result = desktopCall(t, s, workspace.OpScreenshot, map[string]any{"display": 1, "region": map[string]any{"x": 0, "y": 0, "width": 1, "height": 1}})
	if result.OK {
		t.Fatal("display and region together must be refused")
	}
	result = desktopCall(t, s, workspace.OpScreenshot, map[string]any{})
	if result.OK || result.Error.Message != workspace.ScreenshotNeedsRegion {
		t.Fatalf("a screenshot without a region must be refused: %+v", result)
	}
	fullShot(t, s, "", map[string]any{"display": 1})
	if got := fake.captured[len(fake.captured)-1]; got != image.Rect(2048, 0, 3968, 1080) {
		t.Fatalf("display 1 captured %v", got)
	}
}

func TestActionsBeforeAScreenshotUseTheDefaultView(t *testing.T) {
	s, fake := newFakeScreen()
	if result := desktopCall(t, s, workspace.OpScroll, map[string]any{"x": 0, "y": 639, "direction": "up", "amount": 4}); !result.OK {
		t.Fatalf("scroll = %+v", result.Error)
	}
	fake.took(t, "move 1,1279", "scroll 0,-4")
	if result := desktopCall(t, s, workspace.OpDrag, map[string]any{"x": 0, "y": 0, "toX": 10, "toY": 0}); !result.OK {
		t.Fatalf("drag = %+v", result.Error)
	}
	if first, last := fake.events[1], fake.events[len(fake.events)-1]; first != "button 0 true 1" || last != "button 0 false 1" {
		t.Fatalf("drag events = %v", fake.events)
	}
}

func TestKeyCombinationsPressInOrderAndReleaseInReverse(t *testing.T) {
	s, fake := newFakeScreen()
	if result := desktopCall(t, s, workspace.OpKey, map[string]any{"keys": "Control+Shift+T", "repeat": 2}); !result.OK {
		t.Fatalf("key = %+v", result.Error)
	}
	fake.took(t, "key ctrl true", "key shift true", "key t true", "key t false", "key shift false", "key ctrl false",
		"key ctrl true", "key shift true", "key t true", "key t false", "key shift false", "key ctrl false")
	if result := desktopCall(t, s, workspace.OpKey, map[string]any{"keys": "cmd++"}); !result.OK {
		t.Fatalf("cmd++ = %+v", result.Error)
	}
	fake.took(t, "key cmd true", "key + true", "key + false", "key cmd false")
	if result := desktopCall(t, s, workspace.OpKey, map[string]any{"keys": "hyper+x"}); result.OK || !strings.Contains(result.Error.Message, `"hyper" is not a key`) {
		t.Fatalf("hyper+x = %+v", result)
	}
	if result := desktopCall(t, s, workspace.OpType, map[string]any{"text": "héllo\n"}); !result.OK {
		t.Fatalf("type = %+v", result.Error)
	}
	fake.took(t, "type héllo\n")
}

func TestDesktopFailuresReadAsSentences(t *testing.T) {
	none := newScreenControl(nil, nil)
	result := none.execute(t.Context(), bridge.Call{ID: "c", Op: workspace.OpScreenshot, Args: json.RawMessage(`{"region":{"x":0,"y":0,"width":1,"height":1}}`)})
	if result.OK || result.Error.Message != "Seeing and using the screen is not supported on this computer." {
		t.Fatalf("no desktop = %+v", result.Error)
	}
	failing := newScreenControl(func() (Desktop, error) { return Desktop{}, errors.New("the bridge sees no graphical session") }, nil)
	if result := failing.execute(t.Context(), bridge.Call{ID: "c", Op: workspace.OpClick}); result.Error.Message != "The bridge sees no graphical session." {
		t.Fatalf("open failure = %+v", result.Error)
	}
	fake := &fakeDesktop{displays: []desktop.Display{{Bounds: image.Rect(0, 0, 100, 100), Primary: true}}}
	readOnly := newScreenControl(func() (Desktop, error) { return Desktop{Screen: fake}, nil }, nil)
	if result := readOnly.execute(t.Context(), bridge.Call{ID: "c", Op: workspace.OpType, Args: json.RawMessage(`{"text":"x"}`)}); result.OK || !strings.Contains(result.Error.Message, "not supported") {
		t.Fatalf("no input = %+v", result.Error)
	}
}

// fakeConfirmer records the steps it was asked about and answers each with
// answer.
type fakeConfirmer struct {
	asked  []Pending
	answer error
}

func (f *fakeConfirmer) Confirm(_ context.Context, step Pending) error {
	f.asked = append(f.asked, step)
	return f.answer
}

func newConfirmedScreen(answer error) (*screenControl, *fakeDesktop, *fakeConfirmer) {
	screen, fake := newFakeScreen()
	confirm := &fakeConfirmer{answer: answer}
	screen.confirm = confirm
	return screen, fake, confirm
}

func TestConsequentialStepsAskTheConfirmerFirst(t *testing.T) {
	screen, fake, confirm := newConfirmedScreen(nil)
	if result := desktopCall(t, screen, workspace.OpClick, map[string]any{"x": 412, "y": 230, "clicks": 2, "consequential": true}); !result.OK {
		t.Fatalf("click: %+v", result.Error)
	}
	if result := desktopCall(t, screen, workspace.OpKey, map[string]any{"keys": "return", "consequential": true}); !result.OK {
		t.Fatalf("key: %+v", result.Error)
	}
	if len(confirm.asked) != 2 {
		t.Fatalf("asked %d times, want 2", len(confirm.asked))
	}
	click, key := confirm.asked[0], confirm.asked[1]
	if click.Op != workspace.OpClick || click.Summary != "Double-clicking at 412, 230" || click.At == nil {
		t.Errorf("click step = %+v", click)
	}
	if key.Op != workspace.OpKey || key.Summary != "Pressing return" || key.At != nil {
		t.Errorf("key step = %+v", key)
	}
	if len(fake.events) == 0 {
		t.Error("confirmed steps must run")
	}
}

func TestOrdinaryStepsDoNotAskTheConfirmer(t *testing.T) {
	screen, _, confirm := newConfirmedScreen(ErrCancelled)
	for op, args := range map[string]map[string]any{
		workspace.OpClick: {"x": 10, "y": 10},
		workspace.OpKey:   {"keys": "tab"},
		workspace.OpType:  {"text": "hello"},
	} {
		if result := desktopCall(t, screen, op, args); !result.OK {
			t.Errorf("%s: %+v", op, result.Error)
		}
	}
	if len(confirm.asked) != 0 {
		t.Errorf("asked about %+v", confirm.asked)
	}
}

func TestCancelledStepDoesNothingAndTellsTheModel(t *testing.T) {
	screen, fake, _ := newConfirmedScreen(ErrCancelled)
	for op, args := range map[string]map[string]any{
		workspace.OpClick: {"x": 412, "y": 230, "consequential": true},
		workspace.OpKey:   {"keys": "enter", "consequential": true},
	} {
		result := desktopCall(t, screen, op, args)
		if result.OK || result.Error == nil || result.Error.Code != bridge.ErrorCancelled || !strings.HasPrefix(result.Error.Message, "The person cancelled this step.") {
			t.Errorf("%s: %+v, want a cancelled result", op, result.Error)
		}
	}
	if len(fake.events) != 0 {
		t.Errorf("a cancelled step must not touch the computer: %v", fake.events)
	}
}

func TestInvalidConsequentialStepFailsBeforeAsking(t *testing.T) {
	screen, _, confirm := newConfirmedScreen(nil)
	if result := desktopCall(t, screen, workspace.OpKey, map[string]any{"keys": "nokey", "consequential": true}); result.OK {
		t.Fatal("an unknown key must fail")
	}
	if len(confirm.asked) != 0 {
		t.Error("the person must not be asked about a step that cannot run")
	}
}

func TestWithoutAConfirmerConsequentialStepsRun(t *testing.T) {
	screen, fake := newFakeScreen()
	if result := desktopCall(t, screen, workspace.OpKey, map[string]any{"keys": "enter", "consequential": true}); !result.OK {
		t.Fatalf("key: %+v", result.Error)
	}
	fake.took(t, "key enter true", "key enter false")
}

func TestScaleToKeepsAPictureOfTheRightSize(t *testing.T) {
	picture := image.NewRGBA(image.Rect(0, 0, 1280, 800))
	if scaleTo(picture, 1280, 800) != image.Image(picture) {
		t.Error("a picture already 1280×800 must not be scaled again")
	}
	if got := scaleTo(image.NewRGBA(image.Rect(0, 0, 3840, 2400)), 1280, 800).Bounds().Size(); got != image.Pt(1280, 800) {
		t.Errorf("scaled size = %v", got)
	}
}

func TestShrinkAveragesBlocks(t *testing.T) {
	// A 4×2 picture of white and black columns halves to mid grey.
	picture := image.NewRGBA(image.Rect(0, 0, 4, 2))
	for y := range 2 {
		for x := range 4 {
			v := uint8(0)
			if x%2 == 0 {
				v = 200
			}
			i := picture.PixOffset(x, y)
			copy(picture.Pix[i:i+4], []uint8{v, v, v, 255})
		}
	}
	small := shrink(picture, 2, 1)
	if small.Bounds().Size() != image.Pt(2, 1) {
		t.Fatalf("size = %v", small.Bounds().Size())
	}
	if got := small.RGBAAt(1, 0); got.R != 100 || got.A != 255 {
		t.Errorf("pixel = %+v, want grey 100", got)
	}
}

func TestInputActionsReturnTheScreenAfterThem(t *testing.T) {
	s, fake := newFakeScreen()
	fullShot(t, s, "", map[string]any{"maxWidth": 640, "maxHeight": 400})
	for op, args := range map[string]map[string]any{
		workspace.OpClick:  {"x": 10, "y": 10},
		workspace.OpMove:   {"x": 10, "y": 10},
		workspace.OpDrag:   {"x": 10, "y": 10, "toX": 20, "toY": 20},
		workspace.OpScroll: {"x": 10, "y": 10, "direction": "down"},
		workspace.OpType:   {"text": "hi"},
		workspace.OpKey:    {"keys": "enter"},
	} {
		before := len(fake.captured)
		result := desktopCall(t, s, op, args)
		if !result.OK {
			t.Fatalf("%s: %+v", op, result.Error)
		}
		var out workspace.DesktopActionResult
		if err := json.Unmarshal(result.Result, &out); err != nil {
			t.Fatal(err)
		}
		// The picture is of the same display at the size the last
		// screenshot asked for, so coordinates keep their meaning.
		if !out.Success || out.ScreenshotResult == nil || out.ModelMedia.MediaType != "image/jpeg" || out.Width != 640 || out.Display != 0 {
			t.Fatalf("%s result = %s", op, result.Result)
		}
		// It waits for the screen to hold still: at least two frames.
		if len(fake.captured) < before+2 || fake.captured[len(fake.captured)-1] != image.Rect(0, 0, 2048, 1280) {
			t.Fatalf("%s captured %v", op, fake.captured[before:])
		}
	}
}

func TestScreenshotAfterARegionShowsTheWholeDisplay(t *testing.T) {
	s, fake := newFakeScreen()
	fullShot(t, s, "", map[string]any{"display": 1})
	desktopCall(t, s, workspace.OpScreenshot, map[string]any{"region": map[string]any{"x": 0, "y": 0, "width": 100, "height": 100}})
	result := desktopCall(t, s, workspace.OpClick, map[string]any{"x": 50, "y": 50})
	var out workspace.DesktopActionResult
	_ = json.Unmarshal(result.Result, &out)
	if out.ScreenshotResult == nil || out.Display != 1 || fake.captured[len(fake.captured)-1] != image.Rect(2048, 0, 3968, 1080) {
		t.Fatalf("after a region click: %s, captured %v", result.Result, fake.captured)
	}
}

func shotOutput(t *testing.T, s *screenControl) map[string]any {
	t.Helper()
	result := fullShot(t, s, "run-1", map[string]any{})
	if !result.OK {
		t.Fatalf("capture = %+v", result.Error)
	}
	var out map[string]any
	_ = json.Unmarshal(result.Result, &out)
	return out
}

func runOutput(t *testing.T, s *screenControl, op string, args any) map[string]any {
	t.Helper()
	encoded, _ := json.Marshal(args)
	result := s.execute(t.Context(), bridge.Call{ID: "c1", Run: "run-1", Op: op, Args: encoded})
	if !result.OK {
		t.Fatalf("%s = %+v", op, result.Error)
	}
	var out map[string]any
	_ = json.Unmarshal(result.Result, &out)
	return out
}

// The bridge says when a call showed or did nothing new, so the run loop
// can tell a run that keeps looking without getting anywhere.
func TestDesktopResultsSayWhenTheyMadeNoProgress(t *testing.T) {
	s, _ := newFakeScreen()
	if out := shotOutput(t, s); out["progress"] != nil {
		t.Fatalf("first screenshot progress = %v", out["progress"])
	}
	if out := shotOutput(t, s); out["progress"] != capability.ResultProgressNone {
		t.Fatalf("same screen again progress = %v", out["progress"])
	}
	region := map[string]any{"region": map[string]any{"x": 0, "y": 0, "width": 100, "height": 100}}
	if out := runOutput(t, s, workspace.OpScreenshot, region); out["progress"] != capability.ResultProgressNone {
		t.Fatalf("zoom progress = %v", out["progress"])
	}
	if out := runOutput(t, s, workspace.OpScroll, map[string]any{"x": 10, "y": 10, "direction": "down"}); out["progress"] != capability.ResultProgressNone {
		t.Fatalf("scroll that changed nothing = %v", out)
	}
}

// A scroll that changed the screen only moved the view; other input that
// changed it made progress.
func TestInputProgressOfAChangedScreen(t *testing.T) {
	changed := workspace.DesktopActionResult{Success: true}
	scrolls, _ := json.Marshal(workspace.ActInput{Steps: []workspace.ActStep{{Op: workspace.OpScroll}, {Op: workspace.OpWait, Ms: 100}}})
	typing, _ := json.Marshal(workspace.ActInput{Steps: []workspace.ActStep{{Op: workspace.OpScroll}, {Op: workspace.OpType, Text: "hi"}}})
	for call, want := range map[*bridge.Call]string{
		{Op: workspace.OpScroll}:             capability.ResultProgressMoved,
		{Op: workspace.OpAct, Args: scrolls}: capability.ResultProgressMoved,
		{Op: workspace.OpAct, Args: typing}:  "",
		{Op: workspace.OpClick}:              "",
	} {
		if got := inputProgress(*call, changed); got != want {
			t.Errorf("%s %s = %q, want %q", call.Op, call.Args, got, want)
		}
	}
	unchanged := workspace.DesktopActionResult{Success: true, ScreenNote: workspace.ScreenUnchanged}
	if got := inputProgress(bridge.Call{Op: workspace.OpClick}, unchanged); got != capability.ResultProgressNone {
		t.Errorf("unchanged click = %q", got)
	}
}

// A pointer call that names a zoom's region takes x and y in the zoom's
// pixels, and maps them back onto the screen: zoom-to-click.
func TestPointingInAZoomMapsBackToTheScreen(t *testing.T) {
	s, fake := newFakeScreen()
	fullShot(t, s, "", map[string]any{})
	region := map[string]any{"x": 100, "y": 100, "width": 20, "height": 10}
	result := desktopCall(t, s, workspace.OpScreenshot, map[string]any{"region": region})
	var shot workspace.ScreenshotResult
	_ = json.Unmarshal(result.Result, &shot)
	// 20×10 full pixels are 40×20 screen pixels, captured at their own size.
	if shot.Width != 40 || shot.Height != 20 {
		t.Fatalf("zoom = %dx%d", shot.Width, shot.Height)
	}
	if result := desktopCall(t, s, workspace.OpClick, map[string]any{"region": region, "x": 39, "y": 0}); !result.OK {
		t.Fatalf("click in zoom = %+v", result.Error)
	}
	fake.took(t, "move 239,200", "button 0 true 1", "button 0 false 1")

	result = desktopCall(t, s, workspace.OpAct, map[string]any{"steps": []map[string]any{
		{"op": "drag", "region": region, "x": 0, "y": 0, "toX": 39, "toY": 19},
	}})
	if !result.OK || fake.events[0] != "move 200,200" || fake.events[len(fake.events)-2] != "move 239,219" {
		t.Fatalf("drag in zoom = %+v, events %v", result, fake.events)
	}
	fake.events = nil

	if result := desktopCall(t, s, workspace.OpClick, map[string]any{"region": region, "x": 40, "y": 0}); result.OK ||
		!strings.Contains(result.Error.Message, "40,0 is outside that zoom, which is 40×20 pixels: x must be 0–39 and y 0–19") {
		t.Fatalf("click past the zoom = %+v", result)
	}
	other := map[string]any{"x": 0, "y": 0, "width": 20, "height": 10}
	if result := desktopCall(t, s, workspace.OpMove, map[string]any{"region": other, "x": 1, "y": 1}); result.OK ||
		!strings.Contains(result.Error.Message, "no zoom of region x 0, y 0, width 20, height 10") {
		t.Fatalf("move in a region never zoomed = %+v", result)
	}

	// A full screenshot of another size makes a new space: the zoom's
	// region meant a part of the old one.
	fullShot(t, s, "", map[string]any{"maxWidth": 512})
	if result := desktopCall(t, s, workspace.OpClick, map[string]any{"region": region, "x": 1, "y": 1}); result.OK {
		t.Fatal("a zoom of an earlier full screenshot must be refused")
	}
}

// The run's screen at start reuses the warm-up's encoded picture when the
// screen still looks the same, and encodes again once it changed.
func TestScreenshotReusesTheLastPictureOfAnUnchangedScreen(t *testing.T) {
	s, fake := newFakeScreen()
	var log strings.Builder
	s.log = &log
	first := fullShot(t, s, "", map[string]any{})
	again := fullShot(t, s, "", map[string]any{})
	if !first.OK || !again.OK {
		t.Fatalf("screenshots = %+v, %+v", first.Error, again.Error)
	}
	if !strings.Contains(log.String(), "reused") || string(first.Result) != string(again.Result) {
		t.Fatalf("unchanged screen was encoded again:\n%s", log.String())
	}
	log.Reset()
	fake.shade = 200
	changed := fullShot(t, s, "", map[string]any{})
	if !changed.OK || strings.Contains(log.String(), "reused") {
		t.Fatalf("changed screen reused the old picture:\n%s", log.String())
	}
}

// A 4K capture scaled to a 1024-wide screenshot and a 160-wide comparison
// frame, as backends that capture at full size need.
func BenchmarkScaleTo4K(b *testing.B) {
	full := image.NewRGBA(image.Rect(0, 0, 3840, 2160))
	for i := range full.Pix {
		full.Pix[i] = byte(i * 7)
	}
	for _, size := range []image.Point{{1024, 576}, {160, 90}} {
		b.Run(fmt.Sprintf("%dx%d", size.X, size.Y), func(b *testing.B) {
			for b.Loop() {
				scaleTo(full, size.X, size.Y)
			}
		})
	}
}

func TestScreenshotOfDenseScreenFitsTheBudgetAndPlainKeepsItsQuality(t *testing.T) {
	encodeAt := func(picture image.Image, quality int) []byte {
		var out bytes.Buffer
		if err := jpeg.Encode(&out, picture, &jpeg.Options{Quality: quality}); err != nil {
			t.Fatal(err)
		}
		return out.Bytes()
	}
	plain := image.NewRGBA(image.Rect(0, 0, 1024, 576))
	for i := range plain.Pix {
		plain.Pix[i] = 0xf0
	}
	data, _, err := encodeScreenshot(plain, "", screenshotQualities, screenshotBudget)
	if err != nil || !bytes.Equal(data, encodeAt(plain, screenshotQualities[0])) {
		t.Fatalf("a plain screen must keep quality %d (err %v)", screenshotQualities[0], err)
	}
	// Small text everywhere: fine strokes on a dark ground, as a terminal
	// shrunk from 4K shows.
	dense := image.NewRGBA(image.Rect(0, 0, 1024, 576))
	for y := 0; y < 576; y++ {
		for x := 0; x < 1024; x++ {
			v := uint8(20)
			if y%12 < 5 && (x*7+y*3)%5 < 2 && (x/40+y/12)%5 == 0 {
				v = 200
			}
			o := dense.PixOffset(x, y)
			dense.Pix[o], dense.Pix[o+1], dense.Pix[o+2], dense.Pix[o+3] = v, v, v+20, 0xff
		}
	}
	if len(encodeAt(dense, screenshotQualities[0])) <= screenshotBudget {
		t.Fatalf("the dense screen must be over the budget at the first quality, is %d", len(encodeAt(dense, screenshotQualities[0])))
	}
	data, _, err = encodeScreenshot(dense, "", screenshotQualities, screenshotBudget)
	if err != nil || len(data) > screenshotBudget {
		t.Fatalf("dense screen %d bytes, budget %d (err %v)", len(data), screenshotBudget, err)
	}
}
