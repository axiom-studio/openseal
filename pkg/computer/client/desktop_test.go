package client

import (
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
	tree     desktop.Tree
}

func (f *fakeDesktop) Displays(context.Context) ([]desktop.Display, error) { return f.displays, nil }

func (f *fakeDesktop) Capture(_ context.Context, area image.Rectangle, _ image.Point) (image.Image, error) {
	f.captured = append(f.captured, area)
	return image.NewRGBA(image.Rectangle{Max: area.Size()}), nil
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

func (f *fakeDesktop) Tree(context.Context, bool, int) (desktop.Tree, error) { return f.tree, nil }

func newFakeScreen() (*screenControl, *fakeDesktop) {
	fake := &fakeDesktop{displays: []desktop.Display{{Bounds: image.Rect(0, 0, 2048, 1280), Primary: true}, {Bounds: image.Rect(2048, 0, 3968, 1080)}}}
	return newScreenControl(func() (Desktop, error) { return Desktop{Screen: fake, Input: fake, Reader: fake}, nil }, nil), fake
}

func desktopCall(t *testing.T, s *screenControl, op string, args any) bridge.Result {
	t.Helper()
	encoded, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return s.execute(t.Context(), bridge.Call{ID: "c1", Op: op, Args: encoded})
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
	result := desktopCall(t, s, workspace.OpScreenshot, map[string]any{})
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
	desktopCall(t, s, workspace.OpScreenshot, map[string]any{})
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
	result = desktopCall(t, s, workspace.OpAct, map[string]any{"screenshot": false, "steps": []map[string]any{{"op": "click", "x": 1023, "y": 639}}})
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
	desktopCall(t, s, workspace.OpScreenshot, map[string]any{"display": 1})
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

func TestReadScreenPlacesElementsInTheLastScreenshot(t *testing.T) {
	s, fake := newFakeScreen()
	fake.tree = desktop.Tree{App: "Mail", Window: "Inbox", Nodes: []desktop.Node{
		{Depth: 0, Role: "window", Name: "Inbox", Bounds: image.Rect(0, 0, 2048, 1280)},
		{Depth: 1, Role: "button", Name: "Send", Bounds: image.Rect(100, 200, 140, 240), Focused: true},
		{Depth: 1, Role: "link", Name: strings.Repeat("é", 300)},
		{Depth: 1, Role: "button", Name: "Elsewhere", Bounds: image.Rect(3000, 10, 3010, 20)},
	}}
	result := desktopCall(t, s, workspace.OpReadScreen, map[string]any{})
	if !result.OK {
		t.Fatalf("read_screen = %+v", result.Error)
	}
	var read workspace.ReadScreenResult
	_ = json.Unmarshal(result.Result, &read)
	if read.App != "Mail" || read.Width != 1024 || read.Scale != 2 || len(read.Nodes) != 4 {
		t.Fatalf("read = %+v", read)
	}
	send := read.Nodes[1]
	if send.X == nil || *send.X != 60 || *send.Y != 110 || send.Width != 20 || !send.Focused {
		t.Fatalf("send = %+v", send)
	}
	if len(read.Nodes[2].Name) > workspace.ScreenTextBytes+len("…") || read.Nodes[3].X != nil {
		t.Fatalf("text not clipped or off-screen node placed: %+v", read.Nodes[2:])
	}
}

// read_screen's text is the window's text in tree order with positions:
// plain text is read there and not listed in nodes, a line an enclosing
// element already said is left out, and the result stays within its limit.
func TestReadScreenReturnsTheVisibleTextInReadingOrder(t *testing.T) {
	s, fake := newFakeScreen()
	fake.tree = desktop.Tree{App: "WhatsApp", Window: "WhatsApp", Nodes: []desktop.Node{
		{Depth: 0, Role: "frame", Name: "WhatsApp"},
		{Depth: 1, Role: "list item", Name: "Ranjan: the build is broken", Bounds: image.Rect(0, 100, 400, 140)},
		{Depth: 2, Role: "static", Name: "Ranjan: the build is broken"},
		{Depth: 1, Role: "paragraph", Value: "Prod is down \uFFFC since 9", Bounds: image.Rect(600, 400, 1600, 440)},
		{Depth: 2, Role: "link", Name: "status page", Bounds: image.Rect(800, 400, 900, 440)},
		{Depth: 1, Role: "section"},
		{Depth: 1, Role: "entry", Name: "Type a message", Focused: true, Bounds: image.Rect(600, 1200, 1600, 1240)},
	}}
	result := desktopCall(t, s, workspace.OpReadScreen, map[string]any{})
	if !result.OK {
		t.Fatalf("read_screen = %+v", result.Error)
	}
	var read workspace.ReadScreenResult
	_ = json.Unmarshal(result.Result, &read)
	want := "# WhatsApp\n" +
		"Ranjan: the build is broken @100,60\n" +
		"Prod is down since 9 @550,210\n" +
		"status page @425,210\n" +
		"Type a message @550,610\n"
	if read.Text != want {
		t.Fatalf("text =\n%s\nwant\n%s", read.Text, want)
	}
	if read.Note != "" {
		t.Fatalf("note = %q", read.Note)
	}
	var roles []string
	for _, node := range read.Nodes {
		roles = append(roles, node.Role)
	}
	if strings.Join(roles, ",") != "frame,list item,link,entry" {
		t.Fatalf("nodes = %v", roles)
	}
}

func TestReadScreenTextIsCutAtItsLimitWithANote(t *testing.T) {
	tree := desktop.Tree{Window: "Chat"}
	for i := range 400 {
		tree.Nodes = append(tree.Nodes, desktop.Node{Depth: 1, Role: "static", Name: fmt.Sprintf("message %d %s", i, strings.Repeat("x", 60))})
	}
	text, lines, cut := screenText(tree, view{area: image.Rect(0, 0, 100, 100), width: 100, height: 100}, workspace.ScreenTextLimit)
	if !cut || len(text) > workspace.ScreenTextLimit || lines == 0 {
		t.Fatalf("cut = %v, %d bytes, %d lines", cut, len(text), lines)
	}
	if note := screenNote(tree, lines, cut); !strings.Contains(note, "scroll and read_screen again") {
		t.Fatalf("note = %q", note)
	}
	if note := screenNote(desktop.Tree{}, 0, false); !strings.Contains(note, "no text") {
		t.Fatalf("empty note = %q", note)
	}
}

func TestDesktopFailuresReadAsSentences(t *testing.T) {
	none := newScreenControl(nil, nil)
	result := none.execute(t.Context(), bridge.Call{ID: "c", Op: workspace.OpScreenshot})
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

func TestBoxShrinkAveragesBlocks(t *testing.T) {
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
	small := boxShrink(picture, 2)
	if small.Bounds().Size() != image.Pt(2, 1) {
		t.Fatalf("size = %v", small.Bounds().Size())
	}
	if got := small.RGBAAt(1, 0); got.R != 100 || got.A != 255 {
		t.Errorf("pixel = %+v, want grey 100", got)
	}
}

func TestInputActionsReturnTheScreenAfterThem(t *testing.T) {
	s, fake := newFakeScreen()
	desktopCall(t, s, workspace.OpScreenshot, map[string]any{"maxWidth": 640, "maxHeight": 400})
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

func TestInputActionCanSkipItsScreenshot(t *testing.T) {
	s, fake := newFakeScreen()
	result := desktopCall(t, s, workspace.OpKey, map[string]any{"keys": "tab", "screenshot": false})
	if !result.OK {
		t.Fatalf("key: %+v", result.Error)
	}
	if string(result.Result) != `{"success":true}` || len(fake.captured) != 0 {
		t.Fatalf("result = %s, captured %v; want no picture", result.Result, fake.captured)
	}
}

func TestScreenshotAfterARegionShowsTheWholeDisplay(t *testing.T) {
	s, fake := newFakeScreen()
	desktopCall(t, s, workspace.OpScreenshot, map[string]any{"display": 1})
	desktopCall(t, s, workspace.OpScreenshot, map[string]any{"region": map[string]any{"x": 0, "y": 0, "width": 100, "height": 100}})
	result := desktopCall(t, s, workspace.OpClick, map[string]any{"x": 50, "y": 50})
	var out workspace.DesktopActionResult
	_ = json.Unmarshal(result.Result, &out)
	if out.ScreenshotResult == nil || out.Display != 1 || fake.captured[len(fake.captured)-1] != image.Rect(2048, 0, 3968, 1080) {
		t.Fatalf("after a region click: %s, captured %v", result.Result, fake.captured)
	}
}

// A screenshot taken to read is the display at up to ReadScreenshotEdge,
// or at its full resolution when asked; the screenshots after input
// actions stay at the size of the last one taken to act.
func TestReadingScreenshotIsLargerAndActionsStaySmall(t *testing.T) {
	s, _ := newFakeScreen()
	desktopCall(t, s, workspace.OpScreenshot, map[string]any{})
	result := desktopCall(t, s, workspace.OpScreenshot, map[string]any{"purpose": workspace.PurposeRead})
	if !result.OK {
		t.Fatalf("read screenshot = %+v", result.Error)
	}
	var shot workspace.ScreenshotResult
	_ = json.Unmarshal(result.Result, &shot)
	if shot.Width != workspace.ReadScreenshotEdge || shot.Height != 1000 || shot.View != workspace.ViewZoom ||
		shot.Region == nil || *shot.Region != (workspace.Region{Width: 1024, Height: 640}) {
		t.Fatalf("read screenshot = %dx%d scale %v view %s region %+v", shot.Width, shot.Height, shot.Scale, shot.View, shot.Region)
	}
	result = desktopCall(t, s, workspace.OpScreenshot, map[string]any{"purpose": workspace.PurposeRead, "maxWidth": 4096, "maxHeight": 4096})
	_ = json.Unmarshal(result.Result, &shot)
	if shot.Width != 2048 || shot.Height != 1280 || shot.Scale != 1 {
		t.Fatalf("full-resolution read screenshot = %dx%d scale %v", shot.Width, shot.Height, shot.Scale)
	}
	result = desktopCall(t, s, workspace.OpKey, map[string]any{"keys": "pagedown"})
	var after workspace.DesktopActionResult
	_ = json.Unmarshal(result.Result, &after)
	if after.ScreenshotResult == nil || after.Width != workspace.DefaultScreenshotWidth {
		t.Fatalf("after = %s", result.Result)
	}
	if bad := desktopCall(t, s, workspace.OpScreenshot, map[string]any{"purpose": "look"}); bad.OK || !strings.Contains(bad.Error.Message, "purpose") {
		t.Fatalf("unknown purpose = %+v", bad)
	}
}

// fakeOCR recognizes the same lines in any picture, in its pixels.
type fakeOCR struct {
	lines []desktop.TextLine
	sizes []image.Point
	err   error
}

func (f *fakeOCR) ReadText(_ context.Context, picture image.Image) ([]desktop.TextLine, error) {
	f.sizes = append(f.sizes, picture.Bounds().Size())
	return f.lines, f.err
}

func newFakeScreenWithOCR(ocr *fakeOCR) *screenControl {
	fake := &fakeDesktop{displays: []desktop.Display{{Bounds: image.Rect(0, 0, 2048, 1280), Primary: true}}}
	return newScreenControl(func() (Desktop, error) {
		return Desktop{Screen: fake, Input: fake, Reader: fake, Text: ocr}, nil
	}, nil)
}

// A screenshot with text recognizes the screen at its full resolution,
// sends a zoom and places each line in the pixels of the full screenshot
// input actions answer with, for a region too.
func TestScreenshotWithTextReturnsLinesInFullScreenshotPixels(t *testing.T) {
	ocr := &fakeOCR{lines: []desktop.TextLine{{Text: "Ranjan: prod is down", Bounds: image.Rect(200, 100, 600, 140)}}}
	s := newFakeScreenWithOCR(ocr)
	result := desktopCall(t, s, workspace.OpScreenshot, map[string]any{"text": true})
	if !result.OK {
		t.Fatalf("screenshot = %+v", result.Error)
	}
	var shot workspace.ScreenshotResult
	_ = json.Unmarshal(result.Result, &shot)
	if ocr.sizes[0] != image.Pt(2048, 1280) || shot.Width != workspace.ReadScreenshotEdge {
		t.Fatalf("recognized %v, picture %dx%d; want text read at full resolution, a %d-wide picture", ocr.sizes, shot.Width, shot.Height, workspace.ReadScreenshotEdge)
	}
	if len(shot.Lines) != 1 || shot.Lines[0] != (workspace.ScreenTextLine{Text: "Ranjan: prod is down", X: 200, Y: 60, Width: 200, Height: 20}) {
		t.Fatalf("lines = %+v", shot.Lines)
	}
	// A 1024-wide screenshot, then a region of it: the region's picture
	// shows 400×200 screen pixels at its own size, and lines land in the
	// 1024-wide screenshot's pixels.
	desktopCall(t, s, workspace.OpScreenshot, map[string]any{})
	ocr.lines = []desktop.TextLine{{Text: "hello", Bounds: image.Rect(0, 0, 100, 20)}}
	result = desktopCall(t, s, workspace.OpScreenshot, map[string]any{"text": true, "region": map[string]any{"x": 100, "y": 50, "width": 200, "height": 100}})
	_ = json.Unmarshal(result.Result, &shot)
	if !result.OK || len(shot.Lines) != 1 || shot.Lines[0] != (workspace.ScreenTextLine{Text: "hello", X: 125, Y: 55, Width: 50, Height: 10}) {
		t.Fatalf("region lines = %s", result.Result)
	}
}

func TestScreenshotWithTextSaysWhenOCRIsMissing(t *testing.T) {
	s, _ := newFakeScreen()
	result := desktopCall(t, s, workspace.OpScreenshot, map[string]any{"text": true})
	if result.OK || !strings.Contains(result.Error.Message, "OCR isn't available on this computer") {
		t.Fatalf("without OCR = %+v", result)
	}
	missing := newFakeScreenWithOCR(&fakeOCR{err: fmt.Errorf("%w: install Tesseract", desktop.ErrNoOCR)})
	result = desktopCall(t, missing, workspace.OpScreenshot, map[string]any{"text": true})
	if result.OK || !strings.Contains(result.Error.Message, "OCR isn't available on this computer: install Tesseract") {
		t.Fatalf("tesseract missing = %+v", result)
	}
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
	s, fake := newFakeScreen()
	fake.tree = desktop.Tree{Window: "Chat", Nodes: []desktop.Node{{Role: "static", Name: "hello"}}}
	if out := runOutput(t, s, workspace.OpScreenshot, map[string]any{}); out["progress"] != nil {
		t.Fatalf("first screenshot progress = %v", out["progress"])
	}
	if out := runOutput(t, s, workspace.OpScreenshot, map[string]any{}); out["progress"] != capability.ResultProgressNone {
		t.Fatalf("same screen again progress = %v", out["progress"])
	}
	region := map[string]any{"region": map[string]any{"x": 0, "y": 0, "width": 100, "height": 100}}
	if out := runOutput(t, s, workspace.OpScreenshot, region); out["progress"] != capability.ResultProgressNone {
		t.Fatalf("zoom progress = %v", out["progress"])
	}
	if out := runOutput(t, s, workspace.OpScroll, map[string]any{"x": 10, "y": 10, "direction": "down"}); out["progress"] != capability.ResultProgressNone {
		t.Fatalf("scroll that changed nothing = %v", out)
	}
	if out := runOutput(t, s, workspace.OpReadScreen, map[string]any{}); out["progress"] != nil {
		t.Fatalf("first read progress = %v", out["progress"])
	}
	if out := runOutput(t, s, workspace.OpReadScreen, map[string]any{}); out["progress"] != capability.ResultProgressNone {
		t.Fatalf("same text again progress = %v", out["progress"])
	}
	fake.tree.Nodes[0].Name = "a new message"
	if out := runOutput(t, s, workspace.OpReadScreen, map[string]any{}); out["progress"] != nil {
		t.Fatalf("new text progress = %v", out["progress"])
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

// A picture taken to read is a zoom: the space x and y are in stays the
// full screenshot input actions answer with, so a point read off the
// larger picture is refused rather than landing elsewhere. Run
// b1117a40 clicked 1371,142 after a 1600-wide read and 892,173 (meant in
// 1024-wide pixels) after another, on a space that flipped between them.
func TestReadingScreenshotKeepsTheSpaceOfActions(t *testing.T) {
	s, fake := newFakeScreen()
	desktopCall(t, s, workspace.OpScreenshot, map[string]any{})
	desktopCall(t, s, workspace.OpScreenshot, map[string]any{"purpose": workspace.PurposeRead})
	result := desktopCall(t, s, workspace.OpClick, map[string]any{"x": 1371, "y": 142})
	if result.OK || !strings.Contains(result.Error.Message, "1371,142 is outside the full screenshot, which is 1024×640 pixels: x must be 0–1023 and y 0–639") {
		t.Fatalf("click past the full screenshot = %+v", result)
	}
	desktopCall(t, s, workspace.OpScreenshot, map[string]any{"purpose": workspace.PurposeRead})
	if result := desktopCall(t, s, workspace.OpClick, map[string]any{"x": 892, "y": 173, "screenshot": false}); !result.OK {
		t.Fatalf("click = %+v", result.Error)
	}
	fake.took(t, "move 1785,347", "button 0 true 1", "button 0 false 1")

	// A read of another display makes that display's full screenshot the
	// space, at the size actions answer with.
	result = desktopCall(t, s, workspace.OpScreenshot, map[string]any{"purpose": workspace.PurposeRead, "display": 1})
	var shot workspace.ScreenshotResult
	_ = json.Unmarshal(result.Result, &shot)
	if shot.View != workspace.ViewZoom || shot.Display != 1 || *shot.Region != (workspace.Region{Width: 1024, Height: 576}) {
		t.Fatalf("read of display 1 = %s", result.Result)
	}
	desktopCall(t, s, workspace.OpMove, map[string]any{"x": 0, "y": 0, "screenshot": false})
	fake.took(t, "move 2048,0")
}

// A pointer call that names a zoom's region takes x and y in the zoom's
// pixels, and maps them back onto the screen: zoom-to-click.
func TestPointingInAZoomMapsBackToTheScreen(t *testing.T) {
	s, fake := newFakeScreen()
	desktopCall(t, s, workspace.OpScreenshot, map[string]any{})
	region := map[string]any{"x": 100, "y": 100, "width": 20, "height": 10}
	result := desktopCall(t, s, workspace.OpScreenshot, map[string]any{"region": region, "purpose": workspace.PurposeRead})
	var shot workspace.ScreenshotResult
	_ = json.Unmarshal(result.Result, &shot)
	// 20×10 full pixels are 40×20 screen pixels, captured at their own size.
	if shot.Width != 40 || shot.Height != 20 {
		t.Fatalf("zoom = %dx%d", shot.Width, shot.Height)
	}
	if result := desktopCall(t, s, workspace.OpClick, map[string]any{"region": region, "x": 39, "y": 0, "screenshot": false}); !result.OK {
		t.Fatalf("click in zoom = %+v", result.Error)
	}
	fake.took(t, "move 239,200", "button 0 true 1", "button 0 false 1")

	result = desktopCall(t, s, workspace.OpAct, map[string]any{"screenshot": false, "steps": []map[string]any{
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
	if result := desktopCall(t, s, workspace.OpClick, map[string]any{"region": region, "target": map[string]any{"text": "OK"}}); result.OK {
		t.Fatal("region with a target must be refused")
	}

	// A full screenshot of another size makes a new space: the zoom's
	// region meant a part of the old one.
	desktopCall(t, s, workspace.OpScreenshot, map[string]any{"maxWidth": 512})
	if result := desktopCall(t, s, workspace.OpClick, map[string]any{"region": region, "x": 1, "y": 1}); result.OK {
		t.Fatal("a zoom of an earlier full screenshot must be refused")
	}
}
