package client

import (
	"context"
	"fmt"
	"image"
	"strings"
	"time"

	"github.com/axiom-studio/openseal/pkg/computer/bridge"
	"github.com/axiom-studio/openseal/pkg/computer/desktop"
	"github.com/axiom-studio/openseal/pkg/trace"
	"github.com/axiom-studio/openseal/pkg/workspace"
)

// ranAlready ends a divergence after every step ran: redoing steps that
// took (typing a text again, deleting another object) is worse than the
// divergence, and a too strict expect is often all that failed.
const ranAlready = " The steps ran: check the screenshot before doing any again."

// expectPoll is how often act looks again at conditions of its expect that
// do not hold yet.
const expectPoll = 50 * time.Millisecond

// regionFrame bounds the frames a region of expect is compared in.
const regionFrame = 256

// regionLook is how a region condition's region looked before act's first
// step, and where to look at it again.
type regionLook struct {
	area          image.Rectangle
	width, height int
	before        fingerprint
	// picture is the region before the steps, for comparing only the part
	// of it inside the focused window.
	picture *image.RGBA
}

// checkExpectations finds what would make act's expect fail before any
// step runs.
func (s *screenControl) checkExpectations(ctx context.Context, in workspace.ActInput) error {
	if len(in.Expect) > workspace.MaximumExpectations {
		return callError(bridge.ErrorFailed, fmt.Sprintf("expect may have at most %d conditions.", workspace.MaximumExpectations))
	}
	if in.ExpectTimeoutMs < 0 || in.ExpectTimeoutMs > workspace.MaximumWaitForMs {
		return callError(bridge.ErrorFailed, fmt.Sprintf("expectTimeoutMs must be 1–%d.", workspace.MaximumWaitForMs))
	}
	for i, condition := range in.Expect {
		if err := s.checkExpectation(ctx, condition); err != nil {
			return callError(bridge.ErrorFailed, fmt.Sprintf("expect %d: %s", i+1, screenError(err).Message))
		}
	}
	return nil
}

func (s *screenControl) checkExpectation(ctx context.Context, condition workspace.Expectation) error {
	switch {
	case condition.Window == "" && condition.Changed == nil && condition.Unchanged == nil:
		return callError(bridge.ErrorFailed, "give window, changed or unchanged.")
	case (condition.Gone || condition.Open) && condition.Window == "":
		return callError(bridge.ErrorFailed, "gone and open go with window.")
	case condition.Gone && condition.Open:
		return callError(bridge.ErrorFailed, "a window can't be gone and open.")
	case len(condition.Window) > workspace.MaximumWindowText:
		return callError(bridge.ErrorFailed, fmt.Sprintf("window may be at most %d bytes.", workspace.MaximumWindowText))
	case condition.Window != "" && s.desktop.Windows == nil:
		return unsupported("no list of windows")
	case condition.Changed != nil && s.desktop.Windows == nil:
		// Only a change inside the focused window counts, and this
		// computer can't say where that is.
		return unsupported("no list of windows")
	}
	for _, region := range []*workspace.Region{condition.Changed, condition.Unchanged} {
		if region == nil {
			continue
		}
		shown, err := s.current(ctx)
		if err != nil {
			return err
		}
		if _, err := shown.region(*region); err != nil {
			return err
		}
	}
	return nil
}

// conditions splits each checked condition of expect into one per thing it
// names: a window (with open or gone) and each region hold apart, and all
// must hold.
func conditions(expect []workspace.Expectation) []workspace.Expectation {
	var split []workspace.Expectation
	for _, condition := range expect {
		if condition.Window != "" {
			split = append(split, workspace.Expectation{Window: condition.Window, Open: condition.Open, Gone: condition.Gone})
		}
		if condition.Changed != nil {
			split = append(split, workspace.Expectation{Changed: condition.Changed})
		}
		if condition.Unchanged != nil {
			split = append(split, workspace.Expectation{Unchanged: condition.Unchanged})
		}
	}
	return split
}

// expectedRegion is a region condition's region.
func expectedRegion(condition workspace.Expectation) *workspace.Region {
	if condition.Changed != nil {
		return condition.Changed
	}
	return condition.Unchanged
}

// regionLooks takes how each region condition's region looks now, before
// act's first step; window conditions have none.
func (s *screenControl) regionLooks(ctx context.Context, expect []workspace.Expectation) (map[int]regionLook, error) {
	looks := map[int]regionLook{}
	for i, condition := range expect {
		region := expectedRegion(condition)
		if region == nil {
			continue
		}
		shown, err := s.current(ctx)
		if err != nil {
			return nil, err
		}
		area, err := shown.region(*region)
		if err != nil {
			return nil, err
		}
		width, height := fit(area.Size(), regionFrame, regionFrame)
		picture, before, err := s.frame(ctx, area, width, height)
		if err != nil {
			return nil, err
		}
		looks[i] = regionLook{area: area, width: width, height: height, before: before, picture: picture}
	}
	return looks, nil
}

// expect waits until every condition of in's expect holds, at most its
// timeout after the last step. diverged names the first condition that
// did not hold, as the model reads it; err is a failure to look.
func (s *screenControl) expect(ctx context.Context, in workspace.ActInput, looks map[int]regionLook) (diverged *bridge.CallError, err error) {
	if len(in.Expect) == 0 {
		return nil, nil
	}
	defer trace.Since(ctx, "expect", time.Now(), "conditions", len(in.Expect))
	timeout := time.Duration(bounded(in.ExpectTimeoutMs, workspace.DefaultExpectMs, 1, workspace.MaximumWaitForMs)) * time.Millisecond
	deadline := time.Now().Add(timeout)
	for {
		why, err := s.unmet(ctx, in.Expect, looks)
		if err != nil || why == "" {
			return nil, err
		}
		if !time.Now().Add(expectPoll).Before(deadline) {
			return callError(bridge.ErrorFailed, fmt.Sprintf("All %d steps were done, but after %g s: %s%s", len(in.Steps), timeout.Seconds(), why, ranAlready)), nil
		}
		if err := settle(ctx, expectPoll); err != nil {
			return nil, err
		}
	}
}

// unmet says why the first condition that does not hold now doesn't; ""
// when all hold.
func (s *screenControl) unmet(ctx context.Context, expect []workspace.Expectation, looks map[int]regionLook) (string, error) {
	var windows []desktop.Window
	listed := false
	list := func() error {
		if listed {
			return nil
		}
		var err error
		// The call holds the screen's lock: read the desktop's list
		// directly (screenControl.windows takes the lock).
		windows, err = s.desktop.Windows.Windows(ctx)
		listed = err == nil
		return err
	}
	for i, condition := range expect {
		if condition.Changed != nil {
			if err := list(); err != nil {
				return "", err
			}
		}
		if condition.Window == "" {
			why, err := s.regionUnmet(ctx, condition, looks[i], windows)
			if err != nil || why != "" {
				return why, err
			}
			continue
		}
		if err := list(); err != nil {
			return "", err
		}
		if why := windowUnmet(condition, windows); why != "" {
			return why, nil
		}
	}
	return "", nil
}

// regionUnmet says why a region condition does not hold now; "" when it
// holds. A changed region counts only its part inside the focused window
// (windows lists them): a video playing in an app behind it is no change.
func (s *screenControl) regionUnmet(ctx context.Context, condition workspace.Expectation, look regionLook, windows []desktop.Window) (string, error) {
	region := expectedRegion(condition)
	where := fmt.Sprintf("region x %d, y %d, %d×%d", region.X, region.Y, region.Width, region.Height)
	picture, now, err := s.frame(ctx, look.area, look.width, look.height)
	if err != nil {
		return "", err
	}
	if condition.Unchanged != nil {
		if !now.same(look.before) {
			return fmt.Sprintf("expected %s to stay as it was; it changed.", where), nil
		}
		return "", nil
	}
	focused, ok := focusedWindow(windows)
	if !ok || focused.Bounds.Empty() {
		return fmt.Sprintf("expected %s to change in the focused window; no window has the focus where it can be seen.", where), nil
	}
	inside := pixelsOf(look, look.area.Intersect(focused.Bounds))
	if inside.Empty() {
		return fmt.Sprintf("expected %s to change; it is outside the focused window '%s'.", where, windowName(focused)), nil
	}
	overlays := s.overlaysIn(look.area, look.width, look.height)
	before := fingerprintOf(look.picture.SubImage(inside).(*image.RGBA), overlays)
	if fingerprintOf(picture.SubImage(inside).(*image.RGBA), overlays).same(before) {
		return fmt.Sprintf("expected %s to change; inside the focused window '%s' it looks as before the steps.", where, windowName(focused)), nil
	}
	return "", nil
}

// pixelsOf is part (screen points, inside look.area) in the pixels of
// look's pictures.
func pixelsOf(look regionLook, part image.Rectangle) image.Rectangle {
	if part.Empty() {
		return image.Rectangle{}
	}
	scale := func(v, origin, span, pixels int) int { return (v - origin) * pixels / span }
	return image.Rect(
		scale(part.Min.X, look.area.Min.X, look.area.Dx(), look.width), scale(part.Min.Y, look.area.Min.Y, look.area.Dy(), look.height),
		scale(part.Max.X, look.area.Min.X, look.area.Dx(), look.width), scale(part.Max.Y, look.area.Min.Y, look.area.Dy(), look.height),
	).Intersect(image.Rect(0, 0, look.width, look.height))
}

// focusedWindow is the window that has the focus, if one does.
func focusedWindow(windows []desktop.Window) (desktop.Window, bool) {
	for _, window := range windows {
		if window.Focused {
			return window, true
		}
	}
	return desktop.Window{}, false
}

// windowUnmet says why a window condition does not hold among windows; ""
// when it holds.
func windowUnmet(condition workspace.Expectation, windows []desktop.Window) string {
	var matching []desktop.Window
	for _, window := range windows {
		if windowNamed(window, condition.Window) {
			matching = append(matching, window)
		}
	}
	focused, hasFocus := focusedWindow(windows)
	switch {
	case condition.Gone && len(matching) > 0:
		return fmt.Sprintf("expected no window '%s'; '%s' is still open.", condition.Window, windowName(matching[0]))
	case condition.Gone:
		return ""
	case condition.Open && len(matching) == 0:
		return fmt.Sprintf("expected a window '%s' open; none is (open: %s).", condition.Window, windowNames(windows))
	case condition.Open:
		return ""
	case !hasFocus:
		return fmt.Sprintf("expected '%s' focused; no window has the focus.", condition.Window)
	case !windowNamed(focused, condition.Window):
		return fmt.Sprintf("expected '%s' focused; '%s' is.", condition.Window, windowName(focused))
	}
	return ""
}

// windowNamed reports whether window's title or app contains name, as
// wait_for and expect match windows.
func windowNamed(window desktop.Window, name string) bool {
	want := strings.ToLower(strings.TrimSpace(name))
	return strings.Contains(strings.ToLower(window.Title), want) || strings.Contains(strings.ToLower(window.App), want)
}

// windowName is a window as a divergence names it.
func windowName(window desktop.Window) string {
	if window.Title != "" {
		return window.Title
	}
	return window.App
}

// windowNames are the first few windows, for a divergence's one line.
func windowNames(windows []desktop.Window) string {
	const shown = 5
	if len(windows) == 0 {
		return "no windows"
	}
	names := make([]string, 0, shown)
	for _, window := range windows[:min(shown, len(windows))] {
		names = append(names, "'"+windowName(window)+"'")
	}
	if len(windows) > shown {
		names = append(names, fmt.Sprintf("%d more", len(windows)-shown))
	}
	return strings.Join(names, ", ")
}
