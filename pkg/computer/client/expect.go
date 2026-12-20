package client

import (
	"context"
	"fmt"
	"image"
	"strings"
	"time"

	"github.com/axiom-studio/openseal/pkg/computer/bridge"
	"github.com/axiom-studio/openseal/pkg/computer/desktop"
	"github.com/axiom-studio/openseal/pkg/workspace"
)

// expectPoll is how often act looks again at conditions of its expect that
// do not hold yet.
const expectPoll = 100 * time.Millisecond

// regionFrame bounds the frames a region of expect is compared in.
const regionFrame = 256

// regionLook is how a region condition's region looked before act's first
// step, and where to look at it again.
type regionLook struct {
	area          image.Rectangle
	width, height int
	before        fingerprint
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
	set := 0
	for _, given := range []bool{condition.Window != "", condition.Changed != nil, condition.Unchanged != nil} {
		if given {
			set++
		}
	}
	switch {
	case set != 1:
		return callError(bridge.ErrorFailed, "give exactly one of window, changed and unchanged.")
	case (condition.Gone || condition.Focused) && condition.Window == "":
		return callError(bridge.ErrorFailed, "gone and focused go with window.")
	case condition.Gone && condition.Focused:
		return callError(bridge.ErrorFailed, "a window can't be gone and focused.")
	case len(condition.Window) > workspace.MaximumWindowText:
		return callError(bridge.ErrorFailed, fmt.Sprintf("window may be at most %d bytes.", workspace.MaximumWindowText))
	case condition.Window != "" && s.desktop.Windows == nil:
		return unsupported("no list of windows")
	case condition.Window != "":
		return nil
	}
	shown, err := s.current(ctx)
	if err != nil {
		return err
	}
	_, err = shown.region(*expectedRegion(condition))
	return err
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
		_, before, err := s.frame(ctx, area, width, height)
		if err != nil {
			return nil, err
		}
		looks[i] = regionLook{area: area, width: width, height: height, before: before}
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
	timeout := time.Duration(bounded(in.ExpectTimeoutMs, workspace.DefaultExpectMs, 1, workspace.MaximumWaitForMs)) * time.Millisecond
	deadline := time.Now().Add(timeout)
	for {
		why, err := s.unmet(ctx, in.Expect, looks)
		if err != nil || why == "" {
			return nil, err
		}
		if !time.Now().Add(expectPoll).Before(deadline) {
			return callError(bridge.ErrorFailed, fmt.Sprintf("All %d steps were done, but after %g s: %s", len(in.Steps), timeout.Seconds(), why)), nil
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
	for i, condition := range expect {
		if condition.Window == "" {
			look := looks[i]
			_, now, err := s.frame(ctx, look.area, look.width, look.height)
			if err != nil {
				return "", err
			}
			if why := regionUnmet(condition, now.same(look.before)); why != "" {
				return why, nil
			}
			continue
		}
		if !listed {
			var err error
			// The call holds the screen's lock: read the desktop's list
			// directly (screenControl.windows takes the lock).
			if windows, err = s.desktop.Windows.Windows(ctx); err != nil {
				return "", err
			}
			listed = true
		}
		if why := windowUnmet(condition, windows); why != "" {
			return why, nil
		}
	}
	return "", nil
}

// regionUnmet says why a region condition does not hold, given whether its
// region looks as before; "" when it holds.
func regionUnmet(condition workspace.Expectation, same bool) string {
	region := expectedRegion(condition)
	where := fmt.Sprintf("region x %d, y %d, %d×%d", region.X, region.Y, region.Width, region.Height)
	switch {
	case condition.Changed != nil && same:
		return fmt.Sprintf("expected %s to change; it looks as before the steps.", where)
	case condition.Unchanged != nil && !same:
		return fmt.Sprintf("expected %s to stay as it was; it changed.", where)
	}
	return ""
}

// windowUnmet says why a window condition does not hold among windows; ""
// when it holds.
func windowUnmet(condition workspace.Expectation, windows []desktop.Window) string {
	var matching []desktop.Window
	var focused *desktop.Window
	for i, window := range windows {
		if windowNamed(window, condition.Window) {
			matching = append(matching, window)
		}
		if window.Focused {
			focused = &windows[i]
		}
	}
	switch {
	case condition.Gone && len(matching) > 0:
		return fmt.Sprintf("expected no window '%s'; '%s' is still open.", condition.Window, windowName(matching[0]))
	case condition.Gone:
		return ""
	case condition.Focused && focused == nil:
		return fmt.Sprintf("expected '%s' focused; no window has the focus.", condition.Window)
	case condition.Focused && !windowNamed(*focused, condition.Window):
		return fmt.Sprintf("expected '%s' focused; '%s' is.", condition.Window, windowName(*focused))
	case len(matching) == 0:
		return fmt.Sprintf("expected a window '%s'; none is open (open: %s).", condition.Window, windowNames(windows))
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
