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
	"image/png"
	"io"
	"math"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	xdraw "golang.org/x/image/draw"

	"github.com/axiom-studio/openseal/pkg/capability"
	"github.com/axiom-studio/openseal/pkg/computer/apps"
	"github.com/axiom-studio/openseal/pkg/computer/bridge"
	"github.com/axiom-studio/openseal/pkg/computer/desktop"
	"github.com/axiom-studio/openseal/pkg/runtime/steptiming"
	"github.com/axiom-studio/openseal/pkg/workspace"
)

// Screen captures the computer's displays.
type Screen interface {
	// Displays are the screens, the primary one first.
	Displays(ctx context.Context) ([]desktop.Display, error)
	// Capture takes a picture of area, in screen coordinates, for a
	// screenshot of size pixels. A backend that can capture scaled returns
	// it at size; others return it as large as the screen shows it, and
	// the bridge scales it.
	Capture(ctx context.Context, area image.Rectangle, size image.Point) (image.Image, error)
}

// Input drives the computer's pointer and keyboard.
type Input interface {
	// MoveTo moves the pointer, dragging when a button is held.
	MoveTo(ctx context.Context, at image.Point) error
	// Button presses or releases a button where the pointer is; click is
	// 1 for a single click, 2 for the second of a double click, and so on.
	Button(ctx context.Context, button desktop.Button, down bool, click int) error
	// Scroll turns the wheel where the pointer is: dy notches down when
	// positive (up when negative), dx right when positive.
	Scroll(ctx context.Context, dx, dy int) error
	// Key presses or releases a key. Held modifiers apply to the pointer
	// too, such as cmd while clicking.
	Key(ctx context.Context, key desktop.Key, down bool) error
	// Type types text into whatever has keyboard focus.
	Type(ctx context.Context, text string) error
}

// Windows lists the windows on the screen, the focused one marked, from
// what the desktop says of them (names and focus, never their contents),
// so it is cheap.
type Windows interface {
	Windows(ctx context.Context) ([]desktop.Window, error)
}

// WindowFocuser is a Windows that can give one of the windows it listed
// the keyboard focus, bringing it forward.
type WindowFocuser interface {
	Focus(ctx context.Context, window desktop.Window) error
}

// Apps finds and opens the apps installed on the computer (apps.System).
type Apps interface {
	Installed(ctx context.Context) ([]apps.App, error)
	Launch(ctx context.Context, app apps.App) error
}

// Confirmer gives the person a moment to stop a step the model marked
// consequential (it can't be undone or acts outside this computer), such as a countdown
// with a Cancel button. How long it waits is the Confirmer's own; the
// protocol carries only the mark. Confirm returns nil to go ahead,
// ErrCancelled when the person stopped the step, or another error when it
// could not ask; ctx ends when the host stops waiting for the call.
type Confirmer interface {
	Confirm(ctx context.Context, step Pending) error
}

// Pending is the step a Confirmer asks about.
type Pending struct {
	// Op is workspace.OpClick or workspace.OpKey.
	Op string
	// Summary is the step in plain words, such as "Clicking at 412, 230"
	// or "Pressing enter".
	Summary string
	// At is where a click lands, in screen coordinates; nil for a key.
	At *image.Point
}

// ErrCancelled is what a Confirmer returns when the person stopped the step.
var ErrCancelled = errors.New("the person cancelled this step")

// Desktop is one computer's screen control, as a platform backend
// (pkg/computer/desktop/...) offers it. A nil part makes the operations
// that need it fail as not supported. Closer, when set, is closed when the
// bridge stops.
type Desktop struct {
	Screen Screen
	Input  Input
	// Apps, when set, opens installed apps by name (launch).
	Apps   Apps
	Closer io.Closer
	// Windows, when set, lists the windows on the screen.
	Windows Windows
	// Overlays, when set, are the screen areas (screen coordinates) the
	// app itself draws over the screen now, such as the agent's own
	// pointer. They change without the screen changing, so telling
	// whether the screen changed leaves them out.
	Overlays func() []image.Rectangle
	// Cursor, when set, says where the person's pointer is, so the real
	// pointer an action moved goes back there as the run's steps end
	// (pointer.go).
	Cursor Cursor
	// Clicker, when set, clicks without moving the person's pointer.
	Clicker Clicker
	// Pointer, when set, shows the agent's own pointer where it acts.
	Pointer AgentPointer
}

// screenControl runs the desktop operations (workspace.DesktopOps) on this
// computer's screen, one at a time: there is one pointer. It opens the
// desktop on first use, and again after a failed open (the person may log
// in to the desktop later), and keeps the last full screenshot's view, so
// the x and y of later calls are read in that screenshot's pixels. A zoom
// (a region) leaves the view alone: x and y are read in a zoom's pixels
// only when a call names its region.
type screenControl struct {
	open    func() (Desktop, error)
	confirm Confirmer
	// log receives one line per screenshot with how long its capture,
	// scaling and encoding took; nil logs nothing.
	log io.Writer

	mu      sync.Mutex
	opened  bool
	desktop Desktop
	// view is the last full screenshot's; zooms never replace it.
	view *view
	// zooms are the zooms taken of view, by the region of it they show,
	// so a call can give x and y in a zoom's pixels (zoomed).
	zooms map[workspace.Region]view
	// shotSize is the maxWidth and maxHeight the last whole-display
	// screenshot asked for (0 for the default); the screenshot after an
	// input action is taken at the same size.
	shotSize image.Point
	// caller is the run of the call running now (bridge.Call.Run), and
	// sent the fingerprint of the last full picture of each display each
	// run was sent (settle.go).
	caller string
	sent   map[string]map[int]fingerprint
	// held is set while the screen was last seen holding still and
	// nothing was sent to it since, within the current call: a wait, a
	// wait_for until settle, act's end or its picture then need not watch
	// it settle again (one look costs a screen copy, ~30 ms).
	held bool
	// lent is the person's pointer while a run has it (pointer.go).
	lent *lent
	// launchWait bounds the wait for a launched app's window (launchWait).
	launchWait time.Duration
	// encoded is the last full screenshot's encoded picture, reused by the
	// next one that shows the same screen soon after (reuseEncoded).
	encoded *encodedShot
}

// encodedShot is a full screenshot's encoded picture and what it showed.
type encodedShot struct {
	display, width, height int
	format                 string
	fp                     fingerprint
	data                   []byte
	mediaType              string
	at                     time.Time
}

// reuseShotWithin is how old an encoded screenshot may be and still stand
// for the screen when a new frame of it looks the same. The talk's
// warm-up takes one as the person starts speaking; the run's screen at
// start, taken a few seconds later, reuses it when nothing changed.
const reuseShotWithin = 10 * time.Second

// reuseEncoded is the encoded picture of the last full screenshot when it
// was of the same display, size and format, recent, and fp says the screen
// still looks the same; ok is false otherwise. Encoding is most of a
// screenshot's time once the frame is captured.
func (s *screenControl) reuseEncoded(display, width, height int, format string, fp fingerprint, now time.Time) (data []byte, mediaType string, age time.Duration, ok bool) {
	last := s.encoded
	if last == nil || last.display != display || last.width != width || last.height != height || last.format != format {
		return nil, "", 0, false
	}
	age = now.Sub(last.at)
	if age < 0 || age > reuseShotWithin || !last.fp.same(fp) {
		return nil, "", 0, false
	}
	return last.data, last.mediaType, age, true
}

func newScreenControl(open func() (Desktop, error), confirm Confirmer) *screenControl {
	return &screenControl{open: open, confirm: confirm, launchWait: launchWait}
}

// confirmed asks the Confirmer about a consequential step; without one the
// step runs like any other.
func (s *screenControl) confirmed(ctx context.Context, step Pending) error {
	if s.confirm == nil {
		return nil
	}
	return s.confirm.Confirm(ctx, step)
}

func (s *screenControl) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.opened && s.desktop.Closer != nil {
		_ = s.desktop.Closer.Close()
	}
	s.opened, s.desktop = false, Desktop{}
}

// unsupported is a missing part of the desktop as the model reads it.
func unsupported(what string) error {
	return fmt.Errorf("%w (%s)", desktop.ErrUnsupported, what)
}

// view is how a screenshot maps onto the screen: it shows area (screen
// coordinates) at width × height pixels.
type view struct {
	area    image.Rectangle
	width   int
	height  int
	display int
}

// scale is how many screen points one screenshot pixel covers.
func (v view) scale() float64 { return float64(v.area.Dx()) / float64(v.width) }

// toScreen is the screen point under pixel x,y of the picture: the centre
// of the area that pixel shows. what names the picture in the error of a
// point outside it.
func (v view) toScreen(x, y int, what string) (image.Point, error) {
	if x < 0 || y < 0 || x >= v.width || y >= v.height {
		return image.Point{}, callError(bridge.ErrorFailed, fmt.Sprintf("%d,%d is outside %s, which is %d×%d pixels: x must be 0–%d and y 0–%d.",
			x, y, what, v.width, v.height, v.width-1, v.height-1))
	}
	return image.Pt(
		v.area.Min.X+int(math.Floor((float64(x)+0.5)*float64(v.area.Dx())/float64(v.width))),
		v.area.Min.Y+int(math.Floor((float64(y)+0.5)*float64(v.area.Dy())/float64(v.height))),
	), nil
}

// fromScreen is the screenshot pixel showing screen point at; ok is false
// when the screenshot does not show it.
func (v view) fromScreen(at image.Point) (x, y int, ok bool) {
	x = int(math.Floor(float64(at.X-v.area.Min.X) * float64(v.width) / float64(v.area.Dx())))
	y = int(math.Floor(float64(at.Y-v.area.Min.Y) * float64(v.height) / float64(v.area.Dy())))
	return x, y, x >= 0 && y >= 0 && x < v.width && y < v.height
}

// fit is the size an area of size is shown at: as large as maxWidth ×
// maxHeight allows, keeping its shape, never larger than it is.
func fit(size image.Point, maxWidth, maxHeight int) (int, int) {
	ratio := math.Min(1, math.Min(float64(maxWidth)/float64(size.X), float64(maxHeight)/float64(size.Y)))
	return max(1, int(math.Round(float64(size.X)*ratio))), max(1, int(math.Round(float64(size.Y)*ratio)))
}

// current is the last full screenshot's view; before any, the one a
// default screenshot of the primary display has.
func (s *screenControl) current(ctx context.Context) (view, error) {
	if s.view != nil {
		return *s.view, nil
	}
	if s.desktop.Screen == nil {
		return view{}, unsupported("no screen capture")
	}
	displays, err := s.desktop.Screen.Displays(ctx)
	if err != nil {
		return view{}, err
	}
	if len(displays) == 0 {
		return view{}, errors.New("this computer reports no display")
	}
	return s.see(s.actView(displays[0].Bounds, 0)), nil
}

// actView is the view a full screenshot of a display has: at the size the
// last one asked for, or the default.
func (s *screenControl) actView(area image.Rectangle, display int) view {
	maxWidth := bounded(s.shotSize.X, workspace.DefaultScreenshotWidth, workspace.MinimumScreenshotEdge, workspace.MaximumScreenshotEdge)
	maxHeight := bounded(s.shotSize.Y, workspace.DefaultScreenshotHeight, workspace.MinimumScreenshotEdge, workspace.MaximumScreenshotEdge)
	width, height := fit(area.Size(), maxWidth, maxHeight)
	return view{area: area, width: width, height: height, display: display}
}

// see makes shown the view x and y are in. The zooms of another view are
// forgotten: their regions are in its pixels.
func (s *screenControl) see(shown view) view {
	if s.view == nil || *s.view != shown {
		s.zooms = nil
	}
	s.view = &shown
	return shown
}

// maxZooms bounds the zooms kept of one full screenshot.
const maxZooms = 16

// zoomed notes a zoom of region of the full screenshot, showing shown.
func (s *screenControl) zoomed(region workspace.Region, shown view) {
	if s.zooms == nil || len(s.zooms) >= maxZooms {
		s.zooms = map[workspace.Region]view{}
	}
	s.zooms[region] = shown
}

// execute runs one desktop operation.
func (s *screenControl) execute(ctx context.Context, call bridge.Call) bridge.Result {
	if call.DeadlineUnixMs > 0 {
		deadline := call.Deadline()
		if !time.Now().Before(deadline) {
			return failed(call.ID, callError(bridge.ErrorTimeout, "The call arrived after the host stopped waiting for it."))
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline)
		defer cancel()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.openLocked(); err != nil {
		return failed(call.ID, screenError(err))
	}
	s.caller = call.Run
	// Time passed since the last call: the screen may have moved.
	s.held = false
	output, err := s.run(ctx, call)
	if err != nil {
		return failed(call.ID, screenError(err))
	}
	if result, ok := output.(workspace.DesktopActionResult); ok {
		result.Progress = inputProgress(call, result)
		output = result
	}
	encoded, err := json.Marshal(output)
	if err != nil {
		return failed(call.ID, callError(bridge.ErrorFailed, "Could not encode the result."))
	}
	return bridge.Result{ID: call.ID, OK: true, Result: encoded}
}

// openLocked opens the desktop unless it is open; s.mu is held.
func (s *screenControl) openLocked() error {
	if s.opened {
		return nil
	}
	if s.open == nil {
		return desktop.ErrUnsupported
	}
	opened, err := s.open()
	if err != nil {
		return err
	}
	s.opened, s.desktop = true, opened
	return nil
}

// capture is a full screenshot of a display for the computer's own host
// (Executor.Capture), as run's screen: never a model's call, which only
// zooms.
func (s *screenControl) capture(ctx context.Context, run string, in workspace.ScreenshotInput) (workspace.ScreenshotResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.openLocked(); err != nil {
		return workspace.ScreenshotResult{}, screenError(err)
	}
	s.caller = run
	in.Region = nil
	shot, err := s.screenshot(ctx, in)
	if err != nil {
		return workspace.ScreenshotResult{}, screenError(err)
	}
	return shot, nil
}

// windows lists the windows on the screen (Desktop.Windows). It reads the
// desktop's own list without the screen's lock, so it never waits for an
// action.
func (s *screenControl) windows(ctx context.Context) ([]desktop.Window, error) {
	s.mu.Lock()
	err := s.openLocked()
	lister := s.desktop.Windows
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if lister == nil {
		return nil, unsupported("no list of windows")
	}
	return lister.Windows(ctx)
}

// focusWindow gives a window windows listed the focus; an error wrapping
// desktop.ErrUnsupported where this computer can't.
func (s *screenControl) focusWindow(ctx context.Context, window desktop.Window) error {
	s.mu.Lock()
	err := s.openLocked()
	focuser, _ := s.desktop.Windows.(WindowFocuser)
	s.mu.Unlock()
	if err != nil {
		return err
	}
	if focuser == nil {
		return unsupported("no focusing of windows")
	}
	return focuser.Focus(ctx, window)
}

// screenError is a failure as the model reads it: a sentence.
func screenError(err error) *bridge.CallError {
	var callErr *bridge.CallError
	if errors.As(err, &callErr) {
		return callErr
	}
	if errors.Is(err, ErrCancelled) {
		return callError(bridge.ErrorCancelled, "The person cancelled this step. Ask them before trying it again.")
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return callError(bridge.ErrorTimeout, "The screen did not answer in time.")
	}
	text := err.Error()
	first, size := utf8.DecodeRuneInString(text)
	text = string(unicode.ToUpper(first)) + text[size:]
	if !strings.HasSuffix(text, ".") {
		text += "."
	}
	return callError(bridge.ErrorFailed, text)
}

func decodeArgs(call bridge.Call, into any) error {
	if len(call.Args) == 0 {
		return nil
	}
	if err := json.Unmarshal(call.Args, into); err != nil {
		return callError(bridge.ErrorFailed, "The call's arguments are not valid: "+err.Error())
	}
	return nil
}

func (s *screenControl) run(ctx context.Context, call bridge.Call) (any, error) {
	if !workspace.DesktopOpReads(call.Op) && call.Op != workspace.OpLaunch && s.desktop.Input == nil {
		return nil, unsupported("no pointer or keyboard control")
	}
	switch call.Op {
	case workspace.OpScreenshot:
		var in workspace.ScreenshotInput
		if err := decodeArgs(call, &in); err != nil {
			return nil, err
		}
		if in.Region == nil {
			return nil, callError(bridge.ErrorFailed, workspace.ScreenshotNeedsRegion)
		}
		return s.screenshot(ctx, in)
	case workspace.OpType:
		var in workspace.TypeInput
		if err := decodeArgs(call, &in); err != nil {
			return nil, err
		}
		if err := s.typeText(ctx, in); err != nil {
			return nil, err
		}
		return s.after(ctx), nil
	case workspace.OpKey:
		var in workspace.KeyInput
		if err := decodeArgs(call, &in); err != nil {
			return nil, err
		}
		if err := s.key(ctx, in); err != nil {
			return nil, err
		}
		return s.after(ctx), nil
	case workspace.OpAct:
		var in workspace.ActInput
		if err := decodeArgs(call, &in); err != nil {
			return nil, err
		}
		steps, stopped, err := s.act(ctx, in)
		if err != nil {
			return nil, err
		}
		if in.Done && stopped == nil {
			// The request is done and what it expects held: the Run ends
			// here, and nobody looks at a picture of it.
			return workspace.DesktopActionResult{Success: true, Steps: steps, Expected: len(in.Expect) > 0, Outcome: actOutcome(steps, in)}, nil
		}
		// act waited for the screen to hold still after its last step
		// when it checked the end there, or saw it hold still (held).
		settled := s.held || steps == len(in.Steps) && (strings.TrimSpace(in.App) != "" || len(in.Expect) > 0)
		result := s.look(ctx, !settled)
		result.Steps = steps
		result.Expected = stopped == nil && len(in.Expect) > 0
		if stopped != nil {
			result.Success, result.Error = false, stopped.Message
		} else if result.Success {
			result.Outcome = actOutcome(steps, in)
		}
		return result, nil
	case workspace.OpClick:
		var in workspace.PointerInput
		if err := decodeArgs(call, &in); err != nil {
			return nil, err
		}
		if err := s.click(ctx, in); err != nil {
			return nil, err
		}
		return s.after(ctx), nil
	case workspace.OpMove, workspace.OpDrag, workspace.OpScroll:
		var in workspace.PointerInput
		if err := decodeArgs(call, &in); err != nil {
			return nil, err
		}
		if err := s.pointer(ctx, call.Op, in); err != nil {
			return nil, err
		}
		return s.after(ctx), nil
	case workspace.OpWaitFor:
		var in workspace.WaitForInput
		if err := decodeArgs(call, &in); err != nil {
			return nil, err
		}
		return s.waitAndLook(ctx, in)
	case workspace.OpLaunch:
		var in workspace.LaunchInput
		if err := decodeArgs(call, &in); err != nil {
			return nil, err
		}
		launched, err := s.launch(ctx, in.App)
		if err != nil {
			return nil, err
		}
		s.awaitLaunch(ctx)
		result := s.after(ctx)
		result.Launched = launched
		return result, nil
	}
	return nil, callError(bridge.ErrorFailed, fmt.Sprintf("This version of the bridge cannot run %q. Update the bridge on this computer and start it again.", call.Op))
}

// pointer runs click, move, drag or scroll.
func (s *screenControl) pointer(ctx context.Context, op string, in workspace.PointerInput) error {
	switch op {
	case workspace.OpClick:
		return s.click(ctx, in)
	case workspace.OpMove:
		return s.move(ctx, in)
	case workspace.OpDrag:
		return s.drag(ctx, in)
	}
	return s.scroll(ctx, in)
}

// after is an input action's result: a screenshot of the display the
// agent works on, taken once the screen has settled (settledFrame) and at
// the size its last screenshot asked for. Every action answers with it,
// so the model never needs a step of its own to look. When the run was
// last shown this very screen, the picture is left out and ScreenNote
// says so: the model keeps that picture, and learns its step changed
// nothing it can see. The action is done either way, so a
// failed screenshot is reported, not failed. A screen seen holding still
// since the action (held) is not watched settling again.
func (s *screenControl) after(ctx context.Context) workspace.DesktopActionResult {
	return s.look(ctx, !s.held)
}

// look is after, waiting for the screen to hold still first only when
// settle is set: a caller that just saw it hold still takes one frame.
func (s *screenControl) look(ctx context.Context, settle bool) workspace.DesktopActionResult {
	result := workspace.DesktopActionResult{Success: true}
	if s.desktop.Screen == nil {
		return result
	}
	shown, err := s.current(ctx)
	if err != nil {
		result.ScreenshotError = screenError(err).Message
		return result
	}
	display := shown.display
	shot, fp, err := s.shoot(ctx, workspace.ScreenshotInput{Display: &display, MaxWidth: s.shotSize.X, MaxHeight: s.shotSize.Y}, settle)
	if err != nil {
		result.ScreenshotError = screenError(err).Message
		return result
	}
	if last, ok := s.shown(display); ok && last.same(fp) {
		result.ScreenNote = workspace.ScreenUnchanged
		return result
	}
	s.remember(display, fp)
	result.ScreenshotResult = &shot
	return result
}

// waitAndLook answers wait_for: it waits on the computer (waitFor), then
// answers with one screenshot, as an input action does. Running out of
// time is no failure of the call: success false and error say what did
// not happen, and the picture shows the screen as it is.
func (s *screenControl) waitAndLook(ctx context.Context, in workspace.WaitForInput) (workspace.DesktopActionResult, error) {
	started := time.Now()
	err := s.waitFor(ctx, in.Step(), nil)
	var timedOut *bridge.CallError
	if err != nil && (!errors.As(err, &timedOut) || timedOut.Code != bridge.ErrorTimeout || ctx.Err() != nil) {
		return workspace.DesktopActionResult{}, err
	}
	result := s.after(ctx)
	result.WaitedMs = int(time.Since(started).Milliseconds())
	if err != nil {
		result.Success, result.Error = false, timedOut.Message
	}
	return result, nil
}

// bounded is a size argument: fallback when absent, within minimum and
// maximum.
func bounded(value, fallback, minimum, maximum int) int {
	if value == 0 {
		return fallback
	}
	return min(max(value, minimum), maximum)
}

// screenshot answers the screenshot op: always a picture, which the run
// is then known to have.
// A closer look at part of the screen, or a picture of the screen the run
// was last shown, shows nothing new (progress none).
func (s *screenControl) screenshot(ctx context.Context, in workspace.ScreenshotInput) (workspace.ScreenshotResult, error) {
	shot, fp, err := s.shoot(ctx, in, false)
	if err != nil {
		return shot, err
	}
	if shot.View != workspace.ViewFull {
		shot.Progress = capability.ResultProgressNone
		return shot, nil
	}
	if last, ok := s.shown(shot.Display); ok && last.same(fp) {
		shot.Progress = capability.ResultProgressNone
	}
	s.remember(shot.Display, fp)
	return shot, nil
}

// shoot takes a screenshot, once the screen holds still when settled is
// set (after an input action), with the fingerprint of its picture.
func (s *screenControl) shoot(ctx context.Context, in workspace.ScreenshotInput, settled bool) (workspace.ScreenshotResult, fingerprint, error) {
	if s.desktop.Screen == nil {
		return workspace.ScreenshotResult{}, fingerprint{}, unsupported("no screen capture")
	}
	displays, err := s.desktop.Screen.Displays(ctx)
	if err != nil {
		return workspace.ScreenshotResult{}, fingerprint{}, err
	}
	if len(displays) == 0 {
		return workspace.ScreenshotResult{}, fingerprint{}, errors.New("this computer reports no display")
	}
	var area image.Rectangle
	var full view
	// zoom is the region of the full screenshot a zoom shows; nil for a
	// full screenshot, which x and y are then in.
	var zoom *workspace.Region
	index := 0
	switch {
	case in.Region != nil && in.Display != nil:
		return workspace.ScreenshotResult{}, fingerprint{}, callError(bridge.ErrorFailed, "Give display or region, not both: a region is part of the last full screenshot, on its display.")
	case in.Region != nil:
		if full, err = s.current(ctx); err != nil {
			return workspace.ScreenshotResult{}, fingerprint{}, err
		}
		if area, err = full.region(*in.Region); err != nil {
			return workspace.ScreenshotResult{}, fingerprint{}, err
		}
		index, zoom = full.display, in.Region
	default:
		if in.Display != nil {
			index = *in.Display
		}
		if index < 0 || index >= len(displays) {
			return workspace.ScreenshotResult{}, fingerprint{}, callError(bridge.ErrorFailed, fmt.Sprintf("This computer has %d display(s), numbered 0–%d.", len(displays), len(displays)-1))
		}
		area = displays[index].Bounds
	}
	// The screenshots after input actions keep the size of the last full
	// one.
	if in.Region == nil {
		s.shotSize = image.Pt(in.MaxWidth, in.MaxHeight)
	}
	maxWidth := bounded(in.MaxWidth, workspace.DefaultScreenshotWidth, workspace.MinimumScreenshotEdge, workspace.MaximumScreenshotEdge)
	maxHeight := bounded(in.MaxHeight, workspace.DefaultScreenshotHeight, workspace.MinimumScreenshotEdge, workspace.MaximumScreenshotEdge)
	width, height := fit(area.Size(), maxWidth, maxHeight)
	started := time.Now()
	var (
		scaled *image.RGBA
		fp     fingerprint
		frames = 1
	)
	switch {
	case settled:
		// Small frames tell when the screen holds still; the picture is
		// then grabbed once at full size, which costs far more per grab.
		smallWidth, smallHeight := fit(area.Size(), changeFrame, changeFrame)
		if _, _, frames, err = s.settledFrame(ctx, area, smallWidth, smallHeight, settleMost); err == nil {
			scaled, fp, err = s.frame(ctx, area, width, height)
			frames++
		}
	default:
		scaled, fp, err = s.frame(ctx, area, width, height)
	}
	if err != nil {
		return workspace.ScreenshotResult{}, fingerprint{}, err
	}
	captured := time.Now()
	// The capture includes waiting for the screen to hold still after an
	// input action (settledFrame).
	steptiming.From(ctx).Add("capture", captured.Sub(started))
	data, mediaType, age, reused := []byte(nil), "", time.Duration(0), false
	if in.Region == nil {
		data, mediaType, age, reused = s.reuseEncoded(index, width, height, in.Format, fp, captured)
	}
	if !reused {
		qualities, budget := screenshotQualities, screenshotBudget
		switch {
		case in.Region != nil:
			qualities, budget = zoomQualities, workspace.MaximumScreenshotBytes
		case width > workspace.DefaultScreenshotWidth:
			// A larger screenshot was asked for to see more detail.
			budget = workspace.MaximumScreenshotBytes
		}
		if data, mediaType, err = encodeScreenshot(scaled, in.Format, qualities, budget); err != nil {
			return workspace.ScreenshotResult{}, fingerprint{}, err
		}
		if in.Region == nil {
			s.encoded = &encodedShot{display: index, width: width, height: height, format: in.Format, fp: fp, data: data, mediaType: mediaType, at: captured}
		}
	}
	steptiming.Since(ctx, "encode", captured)
	if s.log != nil {
		// Sending the result is timed by Serve's line for the call.
		encoded := "encoded in " + time.Since(captured).Round(time.Millisecond).String()
		if reused {
			encoded = "unchanged, picture of " + age.Round(time.Millisecond).String() + " ago reused"
		}
		fmt.Fprintf(s.log, "screenshot: %d frame(s) captured and scaled in %s, %s, %d×%d %s %d KB\n",
			frames, captured.Sub(started).Round(time.Millisecond), encoded, width, height, mediaType, len(data)>>10)
	}
	shown := view{area: area, width: width, height: height, display: index}
	result := workspace.ScreenshotResult{
		ModelMedia: workspace.ModelMedia{MediaType: mediaType, ContentBase64: base64.StdEncoding.EncodeToString(data)},
		Width:      width,
		Height:     height,
		Scale:      math.Round(shown.scale()*1000) / 1000,
		Display:    index,
		Displays:   make([]workspace.Display, len(displays)),
		View:       workspace.ViewFull,
		Note:       fullNote(width, height),
	}
	if zoom != nil {
		region := *zoom
		result.View, result.Region, result.Note = workspace.ViewZoom, &region, zoomNote(region, full, shown)
		s.zoomed(region, shown)
	} else {
		full = s.see(shown)
	}
	for i, display := range displays {
		result.Displays[i] = workspace.Display{Index: i, Width: display.Bounds.Dx(), Height: display.Bounds.Dy(), Primary: display.Primary}
	}
	return result, fp, nil
}

// fullNote says what a full screenshot's pixels are for.
func fullNote(width, height int) string {
	return fmt.Sprintf("x and y everywhere (click, move, drag, scroll, act steps, regions) are this screenshot's pixels, x 0–%d and y 0–%d, until the next full screenshot.", width-1, height-1)
}

// zoomNote says how a zoom maps onto the full screenshot x and y are in,
// and how to point at what it shows in its own pixels.
func zoomNote(region workspace.Region, full, shown view) string {
	return fmt.Sprintf("Zoom of x %d–%d, y %d–%d of the full %d×%d screenshot; x and y stay in the full screenshot's pixels. "+
		`To point at something in this picture instead, give its pixels here (x 0–%d, y 0–%d) with "region": {"x": %d, "y": %d, "width": %d, "height": %d}.`,
		region.X, region.X+region.Width-1, region.Y, region.Y+region.Height-1, full.width, full.height,
		shown.width-1, shown.height-1, region.X, region.Y, region.Width, region.Height)
}

// scaleTo is picture at width × height. A picture already that size is
// used as it is. A larger one is shrunk by averaging the block of pixels
// each new pixel covers (shrink), which keeps small text legible and
// costs about one read of the capture; anything else is interpolated.
// Backends that capture scaled (Screen.Capture) skip this.
func scaleTo(picture image.Image, width, height int) image.Image {
	size := picture.Bounds().Size()
	if size.X == width && size.Y == height {
		return picture
	}
	if rgba, ok := picture.(*image.RGBA); ok && width < size.X && height < size.Y {
		return shrink(rgba, width, height)
	}
	scaled := image.NewRGBA(image.Rect(0, 0, width, height))
	xdraw.ApproxBiLinear.Scale(scaled, scaled.Bounds(), picture, picture.Bounds(), xdraw.Src, nil)
	return scaled
}

// shrinkSamples bounds the pixels averaged across (and down) one pixel of
// a shrunk picture: a 4K capture at 1024 wide reads every pixel, a small
// comparison frame only a few of each block.
const shrinkSamples = 4

// shrink is picture at width × height, each pixel the mean of up to
// shrinkSamples × shrinkSamples pixels spread over the block it covers.
func shrink(picture *image.RGBA, width, height int) *image.RGBA {
	bounds := picture.Bounds()
	out := image.NewRGBA(image.Rect(0, 0, width, height))
	span := func(i, n, of int) (int, int) {
		start := i * of / n
		return start, max(start+1, (i+1)*of/n)
	}
	// Column x's samples are offsets[starts[x]:starts[x+1]], in bytes
	// from a row's start.
	starts := make([]int, width+1)
	offsets := make([]int, 0, width*shrinkSamples)
	for x := range width {
		x0, x1 := span(x, width, bounds.Dx())
		n := min(x1-x0, shrinkSamples)
		for i := range n {
			offsets = append(offsets, (x0+i*(x1-x0)/n)*4)
		}
		starts[x+1] = len(offsets)
	}
	rows := make([]int, 0, shrinkSamples)
	for y := range height {
		y0, y1 := span(y, height, bounds.Dy())
		n := min(y1-y0, shrinkSamples)
		rows = rows[:0]
		for i := range n {
			rows = append(rows, picture.PixOffset(bounds.Min.X, bounds.Min.Y+y0+i*(y1-y0)/n))
		}
		pix := out.Pix[y*out.Stride:]
		for x := range width {
			columns := offsets[starts[x]:starts[x+1]]
			var r, g, b, a uint32
			for _, row := range rows {
				line := picture.Pix[row:]
				for _, offset := range columns {
					p := line[offset : offset+4 : offset+4]
					r, g, b, a = r+uint32(p[0]), g+uint32(p[1]), b+uint32(p[2]), a+uint32(p[3])
				}
			}
			count := uint32(len(rows) * len(columns))
			o := pix[x*4 : x*4+4 : x*4+4]
			o[0], o[1], o[2], o[3] = uint8(r/count), uint8(g/count), uint8(b/count), uint8(a/count)
		}
	}
	return out
}

// region is the screen area a region of this full screenshot shows.
func (v view) region(r workspace.Region) (image.Rectangle, error) {
	if r.Width < 1 || r.Height < 1 || r.X < 0 || r.Y < 0 || r.X+r.Width > v.width || r.Y+r.Height > v.height {
		return image.Rectangle{}, callError(bridge.ErrorFailed, fmt.Sprintf("The region must lie inside the full screenshot, which is %d×%d pixels; regions are always in its pixels, never a zoomed picture's.", v.width, v.height))
	}
	at := func(x, y int) image.Point {
		return image.Pt(
			v.area.Min.X+int(math.Round(float64(x)*float64(v.area.Dx())/float64(v.width))),
			v.area.Min.Y+int(math.Round(float64(y)*float64(v.area.Dy())/float64(v.height))),
		)
	}
	area := image.Rectangle{Min: at(r.X, r.Y), Max: at(r.X+r.Width, r.Y+r.Height)}
	if area.Dx() < 1 || area.Dy() < 1 {
		return image.Rectangle{}, callError(bridge.ErrorFailed, "The region is smaller than one point of the screen.")
	}
	return area, nil
}

// screenshotQualities are the JPEG qualities a full screenshot is tried at
// until it fits screenshotBudget. 60 keeps interface text readable (its
// ringing stays fainter than the strokes) at about 60% of the bytes of
// 80, which mattered mostly for photos, not for screens; 45 and 35 each
// take off about a tenth more before 25.
var screenshotQualities = []int{60, 45, 35, 25}

// screenshotBudget is the size a full screenshot aims for. The picture goes
// to the model in every step's request, base64 and gzipped (to about 74% of
// the JPEG's bytes), next to instructions, tools and history that gzip to
// about 35–45 KB on a run's first steps; Cloudflare in front of the gateway
// waits one more round trip (~230 ms) for a body over 64 KiB. At 30 KB the
// picture is at most about 22 KB of a request, which keeps a typical one
// near 58 KB. A sparse screen fits at 60, a busy one (36–42 KB there) at
// 45 or 35, a screen full of small text at 25: shrunk to 1024 wide its
// text is a few pixels tall and barely sharper at 60 than at 25, while
// layout, buttons and colours hold; the model zooms (zoomQualities) to
// read it.
const screenshotBudget = 30 << 10

// zoomQualities are those of a region: it keeps more detail, falling back
// further only when a large picture would not fit.
var zoomQualities = []int{80, 60, 45, 35}

// encodeScreenshot encodes picture at the first of qualities whose bytes
// fit budget, else at the last of them, which must fit
// workspace.MaximumScreenshotBytes.
func encodeScreenshot(picture image.Image, format string, qualities []int, budget int) ([]byte, string, error) {
	limit := workspace.MaximumScreenshotBytes
	if format == workspace.FormatPNG {
		var out bytes.Buffer
		if err := png.Encode(&out, picture); err != nil {
			return nil, "", err
		}
		if out.Len() > limit {
			return nil, "", callError(bridge.ErrorTooLarge, fmt.Sprintf("The PNG is %d KB, more than the %d KB a screenshot may be; use jpeg, a region, or a smaller maxWidth and maxHeight.",
				out.Len()>>10, limit>>10))
		}
		return out.Bytes(), "image/png", nil
	}
	if format != "" && format != workspace.FormatJPEG {
		return nil, "", callError(bridge.ErrorFailed, fmt.Sprintf("format must be %s or %s.", workspace.FormatJPEG, workspace.FormatPNG))
	}
	for i, quality := range qualities {
		var out bytes.Buffer
		if err := jpeg.Encode(&out, picture, &jpeg.Options{Quality: quality}); err != nil {
			return nil, "", err
		}
		if out.Len() <= budget || (i == len(qualities)-1 && out.Len() <= limit) {
			return out.Bytes(), "image/jpeg", nil
		}
	}
	return nil, "", callError(bridge.ErrorTooLarge, "The screenshot is too large even at low quality; use a region or a smaller maxWidth and maxHeight.")
}

// settle gives the app under the pointer a moment to react, as a person's
// hand would: menus open on hover, and a drag needs motion between press
// and release.
func settle(ctx context.Context, wait time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(wait):
		return nil
	}
}

// point is the screen point under x,y of the last full screenshot, or of
// the zoom of region when one is given.
func (s *screenControl) point(ctx context.Context, region *workspace.Region, x, y *int) (image.Point, error) {
	if x == nil || y == nil {
		return image.Point{}, callError(bridge.ErrorFailed, "x and y are required.")
	}
	shown, err := s.current(ctx)
	if err != nil {
		return image.Point{}, err
	}
	if region == nil {
		return shown.toScreen(*x, *y, "the full screenshot")
	}
	zoom, ok := s.zooms[*region]
	if !ok {
		return image.Point{}, callError(bridge.ErrorFailed, fmt.Sprintf(
			"There is no zoom of region x %d, y %d, width %d, height %d since the last full screenshot: copy region from a zoom's result, or leave it out to use the full screenshot's pixels.",
			region.X, region.Y, region.Width, region.Height))
	}
	return zoom.toScreen(*x, *y, "that zoom")
}

func button(name string) (desktop.Button, error) {
	switch name {
	case "", workspace.ButtonLeft:
		return desktop.ButtonLeft, nil
	case workspace.ButtonRight:
		return desktop.ButtonRight, nil
	case workspace.ButtonMiddle:
		return desktop.ButtonMiddle, nil
	}
	return 0, callError(bridge.ErrorFailed, "button must be left, right or middle.")
}

// hold presses keys in order and returns what releases them in reverse;
// the release runs even when a later step fails, so no key stays down.
func (s *screenControl) hold(ctx context.Context, keys []desktop.Key) (func(), error) {
	var pressed []desktop.Key
	release := func() {
		for i := len(pressed) - 1; i >= 0; i-- {
			_ = s.desktop.Input.Key(context.WithoutCancel(ctx), pressed[i], false)
		}
	}
	for _, key := range keys {
		if err := s.desktop.Input.Key(ctx, key, true); err != nil {
			release()
			return nil, err
		}
		pressed = append(pressed, key)
	}
	return release, nil
}

// click clicks x,y of the last full screenshot, or of a zoom.
func (s *screenControl) click(ctx context.Context, in workspace.PointerInput) error {
	which, err := button(in.Button)
	if err != nil {
		return err
	}
	at, err := s.point(ctx, in.Region, in.X, in.Y)
	if err != nil {
		return err
	}
	return s.press(ctx, in, which, at)
}

// press clicks at as in asks: without the person's pointer when the
// Clicker can, else with it, borrowed.
func (s *screenControl) press(ctx context.Context, in workspace.PointerInput, which desktop.Button, at image.Point) error {
	modifiers := make([]desktop.Key, 0, len(in.Modifiers))
	for _, name := range in.Modifiers {
		key, ok := keyNamed(name)
		if !ok || !key.Modifier() {
			return callError(bridge.ErrorFailed, fmt.Sprintf("%q is not a modifier; use %s.", name, strings.Join(workspace.Modifiers, ", ")))
		}
		modifiers = append(modifiers, key)
	}
	clicks := bounded(in.Clicks, 1, 1, workspace.MaximumClicks)
	if in.Consequential {
		step := Pending{Op: workspace.OpClick, Summary: clickSummary(in, clicks), At: &at}
		if err := s.confirmed(ctx, step); err != nil {
			return err
		}
	}
	s.pointAt(ctx, at)
	s.pointPress(true)
	defer s.pointPress(false)
	started := time.Now()
	if s.desktop.Clicker != nil {
		release, err := s.hold(ctx, modifiers)
		if err != nil {
			return err
		}
		err = s.desktop.Clicker.ClickAt(ctx, at, which, clicks)
		release()
		if !errors.Is(err, desktop.ErrNoAction) {
			s.logClick("clicker", started)
			return err
		}
	}
	defer s.logClick("pointer", started)
	return s.withPointer(ctx, at, at, func() error {
		if err := settle(ctx, 20*time.Millisecond); err != nil {
			return err
		}
		release, err := s.hold(ctx, modifiers)
		if err != nil {
			return err
		}
		defer release()
		for click := 1; click <= clicks; click++ {
			if err := s.desktop.Input.Button(ctx, which, true, click); err != nil {
				return err
			}
			if err := s.desktop.Input.Button(context.WithoutCancel(ctx), which, false, click); err != nil {
				return err
			}
		}
		return nil
	})
}

// clickSummary is a click in plain words, such as "Double-clicking at 412,
// 230 with cmd held".
func clickSummary(in workspace.PointerInput, clicks int) string {
	verb := [...]string{"Clicking", "Double-clicking", "Triple-clicking"}[clicks-1]
	if in.Button == workspace.ButtonRight || in.Button == workspace.ButtonMiddle {
		verb = strings.ToUpper(in.Button[:1]) + in.Button[1:] + "-" + strings.ToLower(verb)
	}
	summary := verb
	if in.X != nil && in.Y != nil {
		summary = fmt.Sprintf("%s at %d, %d", verb, *in.X, *in.Y)
	}
	if len(in.Modifiers) > 0 {
		summary += " with " + strings.Join(in.Modifiers, "+") + " held"
	}
	return summary
}

// move hovers the real pointer at x,y, lent to the run like every action
// that moves it (withPointer).
func (s *screenControl) move(ctx context.Context, in workspace.PointerInput) error {
	at, err := s.point(ctx, in.Region, in.X, in.Y)
	if err != nil {
		return err
	}
	home, _, ok := s.home(ctx)
	s.pointAt(ctx, at)
	if err := s.desktop.Input.MoveTo(ctx, at); err != nil {
		return err
	}
	if ok {
		s.lent = &lent{home: home, at: at, run: s.caller}
	}
	return nil
}

// dragSteps is how many moves a drag makes between press and release.
const dragSteps = 12

func (s *screenControl) drag(ctx context.Context, in workspace.PointerInput) error {
	from, err := s.point(ctx, in.Region, in.X, in.Y)
	if err != nil {
		return err
	}
	to, err := s.point(ctx, in.Region, &in.ToX, &in.ToY)
	if err != nil {
		return err
	}
	s.pointAt(ctx, from)
	s.pointPress(true)
	s.pointAt(ctx, to)
	defer s.pointPress(false)
	return s.withPointer(ctx, from, to, func() (err error) {
		if err := s.desktop.Input.Button(ctx, desktop.ButtonLeft, true, 1); err != nil {
			return err
		}
		defer func() {
			if releaseErr := s.desktop.Input.Button(context.WithoutCancel(ctx), desktop.ButtonLeft, false, 1); err == nil {
				err = releaseErr
			}
		}()
		for step := 1; step <= dragSteps; step++ {
			if err := settle(ctx, 15*time.Millisecond); err != nil {
				return err
			}
			at := image.Pt(from.X+(to.X-from.X)*step/dragSteps, from.Y+(to.Y-from.Y)*step/dragSteps)
			if err := s.desktop.Input.MoveTo(ctx, at); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *screenControl) scroll(ctx context.Context, in workspace.PointerInput) error {
	at, err := s.point(ctx, in.Region, in.X, in.Y)
	if err != nil {
		return err
	}
	amount := bounded(in.Amount, workspace.DefaultScrollAmount, 1, workspace.MaximumScrollAmount)
	var dx, dy int
	switch in.Direction {
	case workspace.ScrollUp:
		dy = -amount
	case workspace.ScrollDown:
		dy = amount
	case workspace.ScrollLeft:
		dx = -amount
	case workspace.ScrollRight:
		dx = amount
	default:
		return callError(bridge.ErrorFailed, "direction must be up, down, left or right.")
	}
	s.pointAt(ctx, at)
	return s.withPointer(ctx, at, at, func() error { return s.desktop.Input.Scroll(ctx, dx, dy) })
}

func (s *screenControl) typeText(ctx context.Context, in workspace.TypeInput) error {
	if in.Text == "" {
		return callError(bridge.ErrorFailed, "text is required.")
	}
	if count := utf8.RuneCountInString(in.Text); count > workspace.MaximumTypeText {
		return callError(bridge.ErrorTooLarge, fmt.Sprintf("The text is %d characters; type at most %d at a time.", count, workspace.MaximumTypeText))
	}
	if err := s.desktop.Input.Type(ctx, in.Text); err != nil {
		return err
	}
	return nil
}

func (s *screenControl) key(ctx context.Context, in workspace.KeyInput) error {
	keys, err := parseKeys(in.Keys)
	if err != nil {
		return err
	}
	repeat := bounded(in.Repeat, 1, 1, workspace.MaximumKeyRepeat)
	if in.Consequential {
		summary := "Pressing " + strings.TrimSpace(in.Keys)
		if repeat > 1 {
			summary += fmt.Sprintf(" %d times", repeat)
		}
		if err := s.confirmed(ctx, Pending{Op: workspace.OpKey, Summary: summary}); err != nil {
			return err
		}
	}
	for range repeat {
		release, err := s.hold(ctx, keys)
		if err != nil {
			return err
		}
		release()
	}
	return nil
}

// keyAliases are other names people and models give keys.
var keyAliases = map[string]string{
	"control": "ctrl", "option": "alt", "opt": "alt",
	"command": "cmd", "meta": "cmd", "super": "cmd", "win": "cmd", "windows": "cmd",
	"return": "enter", "esc": "escape", "del": "delete", "spacebar": "space",
	"pgup": "pageup", "pgdn": "pagedown", "page_up": "pageup", "page_down": "pagedown",
	"arrowup": "up", "arrowdown": "down", "arrowleft": "left", "arrowright": "right",
}

// keyNamed is a named key: a modifier or one of workspace.NamedKeys.
func keyNamed(name string) (desktop.Key, bool) {
	name = strings.ToLower(name)
	if alias, ok := keyAliases[name]; ok {
		name = alias
	}
	for _, known := range append(append([]string{}, workspace.Modifiers...), workspace.NamedKeys...) {
		if name == known {
			return desktop.Key{Name: name}, true
		}
	}
	return desktop.Key{}, false
}

// parseKeys reads a combination such as ctrl+shift+t: named keys, or
// single characters (a letter is its key, whatever its case; shift is
// explicit). "+" itself is the last key in ctrl++.
func parseKeys(combination string) ([]desktop.Key, error) {
	combination = strings.TrimSpace(combination)
	var parts []string
	switch {
	case combination == "+":
		parts = []string{"+"}
	case strings.HasSuffix(combination, "++"):
		parts = append(strings.Split(strings.TrimSuffix(combination, "++"), "+"), "+")
	default:
		parts = strings.Split(combination, "+")
	}
	keys := make([]desktop.Key, 0, len(parts))
	for _, part := range parts {
		if key, ok := keyNamed(part); ok {
			keys = append(keys, key)
			continue
		}
		if utf8.RuneCountInString(part) == 1 {
			r, _ := utf8.DecodeRuneInString(part)
			keys = append(keys, desktop.Key{Rune: unicode.ToLower(r)})
			continue
		}
		return nil, callError(bridge.ErrorFailed, fmt.Sprintf("%q is not a key. Join keys with +, such as ctrl+c; keys are %s, %s, or a single character.",
			part, strings.Join(workspace.Modifiers, ", "), strings.Join(workspace.NamedKeys, ", ")))
	}
	return keys, nil
}
