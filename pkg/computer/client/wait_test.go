package client

import (
	"context"
	"encoding/json"
	"image"
	"image/color"
	"strings"
	"testing"
	"time"

	"github.com/axiom-studio/openseal/pkg/computer/bridge"
	"github.com/axiom-studio/openseal/pkg/computer/desktop"
	"github.com/axiom-studio/openseal/pkg/trace"
	"github.com/axiom-studio/openseal/pkg/workspace"
)

// changingScreen is a screen whose picture changes as it is captured:
// frames[i] is the grey of the i-th capture (the last one stays).
type changingScreen struct {
	*fakeDesktop
	frames []uint8
	shots  int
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

func TestWaitForWithoutAWindowWaitsForTheScreenToSettle(t *testing.T) {
	// The window opens over two frames, then holds still.
	screen := &changingScreen{frames: []uint8{0, 0, 120, 200, 200}}
	out := actResult(t, newWaitScreen(screen, nil), map[string]any{"op": "wait_for"})
	if !out.Success {
		t.Fatalf("act = %+v", out)
	}
	still := &changingScreen{frames: []uint8{40}}
	out = actResult(t, newWaitScreen(still, nil), map[string]any{"op": "wait_for", "timeoutMs": 400})
	if out.Success || !strings.Contains(out.Error, "Waited 0.4 s for the screen to change and it didn't.") {
		t.Fatalf("still screen = %+v", out)
	}
}

func TestWaitForChecksItsTimeout(t *testing.T) {
	s, fake := newFakeScreen()
	result := desktopCall(t, s, workspace.OpAct, map[string]any{"steps": []map[string]any{
		{"op": "key", "keys": "tab"}, {"op": "wait_for", "window": "x", "timeoutMs": workspace.MaximumWaitForMs + 1}}})
	if result.OK || !strings.Contains(result.Error.Message, "No step was done.") || len(fake.events) != 0 {
		t.Fatalf("act = %+v, events %v", result.Error, fake.events)
	}
}

// changingWindows lists windows[i] on the i-th call (the last one stays).
type changingWindows struct {
	windows [][]desktop.Window
	calls   int
}

func (l *changingWindows) Windows(context.Context) ([]desktop.Window, error) {
	list := l.windows[min(l.calls, len(l.windows)-1)]
	l.calls++
	return list, nil
}

func newWaitScreen(screen *changingScreen, windows Windows) *screenControl {
	screen.fakeDesktop = &fakeDesktop{displays: []desktop.Display{{Bounds: image.Rect(0, 0, 1600, 1000), Primary: true}}}
	return newScreenControl(func() (Desktop, error) {
		return Desktop{Screen: screen, Input: screen.fakeDesktop, Windows: windows}, nil
	}, nil)
}

func waitResult(t *testing.T, s *screenControl, args map[string]any) workspace.DesktopActionResult {
	t.Helper()
	result := desktopCall(t, s, workspace.OpWaitFor, args)
	if !result.OK {
		t.Fatalf("wait_for failed: %+v", result.Error)
	}
	var out workspace.DesktopActionResult
	if err := json.Unmarshal(result.Result, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestWaitForActionWaitsForAWindowToAppearAndGo(t *testing.T) {
	windows := &changingWindows{windows: [][]desktop.Window{{{App: "kitty", Title: "~"}}, {{App: "kitty"}, {App: "Spotify", Title: "Spotify Premium"}}}}
	out := waitResult(t, newWaitScreen(&changingScreen{}, windows), map[string]any{"window": "spotify"})
	if !out.Success || windows.calls != 2 {
		t.Fatalf("wait_for = %+v after %d lists", out, windows.calls)
	}
	gone := &changingWindows{windows: [][]desktop.Window{{{App: "Firefox", Title: "Save As"}}, {{App: "Firefox", Title: "Inbox"}}}}
	out = waitResult(t, newWaitScreen(&changingScreen{}, gone), map[string]any{"window": "save as", "gone": true})
	if !out.Success {
		t.Fatalf("wait_for gone = %+v", out)
	}
}

// Running out of time is an answer, not a failed call: success false,
// what did not happen, and the screen as it is.
func TestWaitForActionThatRunsOutOfTimeShowsTheScreen(t *testing.T) {
	windows := &changingWindows{windows: [][]desktop.Window{{{App: "kitty"}}}}
	out := waitResult(t, newWaitScreen(&changingScreen{}, windows), map[string]any{"window": "Spotify", "timeoutMs": 300})
	if out.Success || out.ScreenshotResult == nil || !strings.Contains(out.Error, "Waited 0.3 s for the window 'Spotify' and it didn't appear.") {
		t.Fatalf("wait_for = %+v", out)
	}
}

func TestWaitForSettleWaitsOnlyForTheScreenToHoldStill(t *testing.T) {
	// A still screen has settled at once: no change needed first.
	still := &changingScreen{frames: []uint8{40}}
	if out := waitResult(t, newWaitScreen(still, nil), map[string]any{"until": "settle"}); !out.Success {
		t.Fatalf("still screen = %+v", out)
	}
	moving := &changingScreen{frames: []uint8{0, 60, 120, 180, 240, 30, 90, 150, 210}}
	out := waitResult(t, newWaitScreen(moving, nil), map[string]any{"until": "settle", "timeoutMs": 300})
	if out.Success || !strings.Contains(out.Error, "the screen kept changing") {
		t.Fatalf("moving screen = %+v", out)
	}
}

func TestWaitForRefusesMixedArguments(t *testing.T) {
	for _, args := range []map[string]any{
		{"until": "settle", "window": "y"},
		{"until": "soon"},
		{"gone": true},
	} {
		if result := desktopCall(t, newWaitScreen(&changingScreen{}, nil), workspace.OpWaitFor, args); result.OK {
			t.Errorf("wait_for %v was accepted", args)
		}
	}
}

// A wait_for that runs out of time stops act's later steps, and the call
// answers with the screen where they stopped.
func TestWaitForTimeoutStopsTheStepsAndShowsTheScreen(t *testing.T) {
	screen := &changingScreen{}
	windows := &changingWindows{windows: [][]desktop.Window{{{App: "kitty"}}}}
	out := actResult(t, newWaitScreen(screen, windows),
		map[string]any{"op": "click", "x": 10, "y": 10},
		map[string]any{"op": "wait_for", "window": "Inbox", "timeoutMs": 300},
		map[string]any{"op": "type", "text": "never typed"})
	if out.Success || out.Steps != 1 || out.ScreenshotResult == nil {
		t.Fatalf("act = %+v, want stopped at step 2 with a screenshot", out)
	}
	if out.Error != "Step 2 of 3 (wait_for): Waited 0.3 s for the window 'Inbox' and it didn't appear. Step 1 was done." {
		t.Errorf("error = %q", out.Error)
	}
	for _, event := range screen.fakeDesktop.events {
		if strings.HasPrefix(event, "type") {
			t.Fatal("steps after a timed-out wait_for must not run")
		}
	}
}

// wait is a most: it ends once the screen holds still after the step
// before it, and at once when no step came before.
func TestActWaitEndsOnceTheScreenHoldsStill(t *testing.T) {
	still := &changingScreen{frames: []uint8{40}}
	started := time.Now()
	out := actResult(t, newWaitScreen(still, nil), map[string]any{"op": "key", "keys": "f3"}, map[string]any{"op": "wait", "ms": 3000})
	if !out.Success || time.Since(started) > time.Second {
		t.Fatalf("act = %+v after %s; want the wait over once the screen held still", out, time.Since(started))
	}
	started = time.Now()
	out = actResult(t, newWaitScreen(&changingScreen{}, nil), map[string]any{"op": "wait", "ms": 3000})
	if !out.Success || time.Since(started) > time.Second {
		t.Fatalf("act = %+v after %s; want a first wait to end at once", out, time.Since(started))
	}
}

// menuScreen opens a menu, changing the whole screen, on the first key:
// the change has happened by the time the key's step ends.
type menuScreen struct{ *fakeDesktop }

func (m menuScreen) Key(ctx context.Context, key desktop.Key, down bool) error {
	m.shade = 200
	return m.fakeDesktop.Key(ctx, key, down)
}

// Replay of a prod act: a key opens a menu at once, and the wait_for on a
// change after it ends at once too, instead of waiting out its timeout
// for a second change. The result screenshot is grabbed once at full size.
func TestWaitForCountsAChangeThePreviousStepMade(t *testing.T) {
	fake := &fakeDesktop{displays: []desktop.Display{{Bounds: image.Rect(0, 0, 1600, 1000), Primary: true}}}
	screen := menuScreen{fake}
	s := newScreenControl(func() (Desktop, error) { return Desktop{Screen: fake, Input: screen}, nil }, nil)
	var waited time.Duration
	fullGrabs := 0
	ctx := trace.WithSink(t.Context(), func(span trace.Span) {
		switch {
		case span.Name == "input" && span.Attrs["op"] == workspace.OpWaitFor:
			waited = span.Duration
		case span.Name == "capture.scale" && span.Attrs["width"] == 1024:
			fullGrabs++
		}
	})
	encoded, _ := json.Marshal(map[string]any{"steps": []map[string]any{{"op": "key", "keys": "shift+a"}, {"op": "wait_for", "until": "change"}}})
	result := s.execute(ctx, bridge.Call{ID: "c1", Op: workspace.OpAct, Args: encoded})
	var out workspace.DesktopActionResult
	if err := json.Unmarshal(result.Result, &out); err != nil || !result.OK || !out.Success {
		t.Fatalf("act = %+v, %q", result.Error, out.Error)
	}
	if waited == 0 || waited >= 50*time.Millisecond {
		t.Errorf("wait_for took %s, want under 50 ms", waited)
	}
	if fullGrabs != 1 {
		t.Errorf("result screenshot grabbed %d full-size frames, want 1", fullGrabs)
	}
}
