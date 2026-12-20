package client

import (
	"context"
	"encoding/json"
	"image"
	"math"
	"time"

	"github.com/axiom-studio/openseal/pkg/capability"
	"github.com/axiom-studio/openseal/pkg/computer/bridge"
	"github.com/axiom-studio/openseal/pkg/trace"
	"github.com/axiom-studio/openseal/pkg/workspace"
)

// An input action's screenshot is taken once the screen holds still: the
// first frame after settleFirst, then one every settleEvery (or as soon as
// the last capture ends, when capturing takes longer) until two in a row
// look the same (still), or settleMost after the action, whichever is
// first. Most clicks and keys repaint within a frame or two (16 ms at
// 60 Hz), and a frame costs a few milliseconds once the backend shrinks
// it while capturing, so a screen that holds still is seen within ~50 ms.
const (
	settleFirst = 20 * time.Millisecond
	settleEvery = 25 * time.Millisecond
	settleMost  = 120 * time.Millisecond
)

// fingerprintWidth is how many cells across a fingerprint has: a cell is
// 8×8 pixels of a 1024-wide screenshot, small enough that a caret, a tick
// in a checkbox or a changed digit changes its cell.
const fingerprintWidth = 128

// cellChange is how far a cell's mean brightness (0–255) may move before
// the screen counts as changed. Screen captures are exact, so anything
// that really changed moves a cell by far more.
const cellChange = 3

// stillCells is how many cells may differ between two frames that still
// count as the screen holding still: a blinking caret or a spinner changes
// a cell or two and never holds still, while anything a step opens changes
// far more. Telling what changed (same) counts every cell.
const stillCells = 4

// maxRunsRemembered bounds the runs whose last picture the bridge keeps a
// fingerprint of.
const maxRunsRemembered = 16

// fingerprint is a screenshot reduced to the mean brightness of a grid of
// cells, for telling whether two pictures of a display show the same.
// masked cells are under the app's own overlays and are not compared.
type fingerprint struct {
	size   image.Point
	cells  []uint8
	masked []bool
}

// fingerprintOf reduces picture; overlays are rectangles in its pixels
// that the app draws over the screen (its own pointer), which change
// without the screen changing.
func fingerprintOf(picture *image.RGBA, overlays []image.Rectangle) fingerprint {
	bounds := picture.Bounds()
	if bounds.Empty() {
		return fingerprint{}
	}
	width := min(fingerprintWidth, bounds.Dx())
	height := max(1, int(math.Round(float64(bounds.Dy())*float64(width)/float64(bounds.Dx()))))
	sums := make([]uint32, width*height)
	counts := make([]uint32, width*height)
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		row := picture.Pix[picture.PixOffset(bounds.Min.X, y):][:bounds.Dx()*4]
		cy := (y - bounds.Min.Y) * height / bounds.Dy()
		for x := 0; x < bounds.Dx(); x++ {
			p := row[x*4 : x*4+3 : x*4+3]
			cell := cy*width + x*width/bounds.Dx()
			sums[cell] += (299*uint32(p[0]) + 587*uint32(p[1]) + 114*uint32(p[2])) / 1000
			counts[cell]++
		}
	}
	fp := fingerprint{size: bounds.Size(), cells: make([]uint8, len(sums)), masked: make([]bool, len(sums))}
	for i, sum := range sums {
		if counts[i] > 0 {
			fp.cells[i] = uint8(sum / counts[i])
		}
	}
	for _, overlay := range overlays {
		overlay = overlay.Sub(bounds.Min).Intersect(image.Rectangle{Max: bounds.Size()})
		if overlay.Empty() {
			continue
		}
		for cy := overlay.Min.Y * height / bounds.Dy(); cy <= (overlay.Max.Y-1)*height/bounds.Dy(); cy++ {
			for cx := overlay.Min.X * width / bounds.Dx(); cx <= (overlay.Max.X-1)*width/bounds.Dx(); cx++ {
				fp.masked[cy*width+cx] = true
			}
		}
	}
	return fp
}

// same reports whether two fingerprints show the same screen: pictures of
// one size whose cells, outside either's overlays, all match.
func (f fingerprint) same(other fingerprint) bool {
	if f.size != other.size || len(f.cells) == 0 || len(f.cells) != len(other.cells) {
		return false
	}
	for i, cell := range f.cells {
		if f.masked[i] || other.masked[i] {
			continue
		}
		if d := int(cell) - int(other.cells[i]); d > cellChange || d < -cellChange {
			return false
		}
	}
	return true
}

// still reports whether two frames show a screen holding still: same,
// but for at most stillCells cells.
func (f fingerprint) still(other fingerprint) bool {
	if f.size != other.size || len(f.cells) == 0 || len(f.cells) != len(other.cells) {
		return false
	}
	changed := 0
	for i, cell := range f.cells {
		if f.masked[i] || other.masked[i] {
			continue
		}
		if d := int(cell) - int(other.cells[i]); d > cellChange || d < -cellChange {
			if changed++; changed > stillCells {
				return false
			}
		}
	}
	return true
}

// overlaysIn are the app's overlays in the pixels of a picture showing
// area at width × height.
func (s *screenControl) overlaysIn(area image.Rectangle, width, height int) []image.Rectangle {
	if s.desktop.Overlays == nil {
		return nil
	}
	shown := view{area: area, width: width, height: height}
	var out []image.Rectangle
	for _, overlay := range s.desktop.Overlays() {
		overlay = overlay.Intersect(area)
		if overlay.Empty() {
			continue
		}
		x0, y0, _ := shown.fromScreen(overlay.Min)
		x1, y1, _ := shown.fromScreen(overlay.Max.Sub(image.Pt(1, 1)))
		out = append(out, image.Rect(x0, y0, x1+1, y1+1))
	}
	return out
}

// frame is a picture of area at width × height, and its fingerprint.
func (s *screenControl) frame(ctx context.Context, area image.Rectangle, width, height int) (*image.RGBA, fingerprint, error) {
	grabbed := time.Now()
	picture, err := s.desktop.Screen.Capture(ctx, area, image.Pt(width, height))
	trace.Since(ctx, "capture.grab", grabbed)
	if err != nil {
		return nil, fingerprint{}, err
	}
	scaling := time.Now()
	scaled := asRGBA(scaleTo(picture, width, height))
	trace.Since(ctx, "capture.scale", scaling, "width", width, "height", height)
	return scaled, fingerprintOf(scaled, s.overlaysIn(area, width, height)), nil
}

// settledFrame is frame once the screen holds still after an input
// action (see settleFirst), or at most after most, and how many frames
// that took.
func (s *screenControl) settledFrame(ctx context.Context, area image.Rectangle, width, height int, most time.Duration) (*image.RGBA, fingerprint, int, error) {
	s.held = false
	started := time.Now()
	if err := settle(ctx, settleFirst); err != nil {
		return nil, fingerprint{}, 0, err
	}
	taken := time.Now()
	picture, fp, err := s.frame(ctx, area, width, height)
	if err != nil {
		return nil, fingerprint{}, 0, err
	}
	frames := 1
	for {
		left := most - time.Since(started)
		if left <= 0 {
			return picture, fp, frames, nil
		}
		// Frames are settleEvery apart from start to start: a capture
		// slower than that is followed by the next at once.
		if wait := min(settleEvery-time.Since(taken), left); wait > 0 {
			if err := settle(ctx, wait); err != nil {
				return nil, fingerprint{}, frames, err
			}
		}
		taken = time.Now()
		next, nextFP, err := s.frame(ctx, area, width, height)
		if err != nil {
			return nil, fingerprint{}, frames, err
		}
		frames++
		if nextFP.still(fp) {
			s.held = true
			return next, nextFP, frames, nil
		}
		picture, fp = next, nextFP
	}
}

// shown is the fingerprint of the last full picture of display the
// current call's run was sent, if any.
func (s *screenControl) shown(display int) (fingerprint, bool) {
	if s.caller == "" {
		return fingerprint{}, false
	}
	fp, ok := s.sent[s.caller][display]
	return fp, ok
}

// remember notes the full picture of display just sent to the current
// call's run.
func (s *screenControl) remember(display int, fp fingerprint) {
	if s.caller == "" {
		return
	}
	if s.sent == nil || len(s.sent) >= maxRunsRemembered && s.sent[s.caller] == nil {
		// Old runs are forgotten all at once: a run forgotten too early
		// is only sent a picture it already has.
		s.sent = map[string]map[int]fingerprint{}
	}
	if s.sent[s.caller] == nil {
		s.sent[s.caller] = map[int]fingerprint{}
	}
	s.sent[s.caller][display] = fp
}

// inputProgress is an input action's progress: none when the screen did
// not change, moved when it only scrolled (a scroll, or an act of scroll
// steps), and "" when it changed the screen otherwise or took no picture
// to tell.
func inputProgress(call bridge.Call, result workspace.DesktopActionResult) string {
	if result.ScreenNote == workspace.ScreenUnchanged {
		return capability.ResultProgressNone
	}
	switch call.Op {
	case workspace.OpScroll:
		return capability.ResultProgressMoved
	case workspace.OpAct:
		var in workspace.ActInput
		if json.Unmarshal(call.Args, &in) != nil || len(in.Steps) == 0 {
			return ""
		}
		for _, step := range in.Steps {
			if step.Op != workspace.OpScroll && step.Op != workspace.OpWait && step.Op != workspace.OpWaitFor {
				return ""
			}
		}
		return capability.ResultProgressMoved
	}
	return ""
}
