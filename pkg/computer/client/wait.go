package client

import (
	"context"
	"fmt"
	"image"
	"image/draw"
	"time"

	"github.com/axiom-studio/openseal/pkg/computer/bridge"
	"github.com/axiom-studio/openseal/pkg/workspace"
)

// waitPoll is how often wait_for looks again: small frames and the
// window list are cheap, and each poll it saves is the person's time.
const waitPoll = 50 * time.Millisecond

// changeFrame bounds the small frames wait_for compares when it waits for
// the screen to change: enough to see a window open, cheap to scale.
const changeFrame = 160

// The mean difference per colour channel, 0–255, at which two small
// frames count as changed, and below which the screen counts as settled.
const (
	changedBy = 1.5
	settledBy = 0.5
)

// checkWaitFor finds what would make a wait_for fail before it starts.
func checkWaitFor(step workspace.ActStep) error {
	switch {
	case step.TimeoutMs < 0 || step.TimeoutMs > workspace.MaximumWaitForMs:
		return callError(bridge.ErrorFailed, fmt.Sprintf("timeoutMs must be 1–%d.", workspace.MaximumWaitForMs))
	case len(step.Window) > workspace.MaximumWindowText:
		return callError(bridge.ErrorFailed, fmt.Sprintf("window may be at most %d bytes.", workspace.MaximumWindowText))
	case step.Until != "" && step.Until != workspace.UntilChange && step.Until != workspace.UntilSettle:
		return callError(bridge.ErrorFailed, "until must be change or settle.")
	case step.Until != "" && step.Window != "":
		return callError(bridge.ErrorFailed, "until is for waiting on the screen itself, without window.")
	case step.Gone && step.Window == "":
		return callError(bridge.ErrorFailed, "gone needs the window to wait for.")
	}
	return nil
}

// waitFor waits until what step names happens: a window by its title or
// app (or gone, with step.Gone); or, without one, the screen changing and
// settling (or only settling, Until settle). No screenshot is taken for
// the model; the caller takes one at the end.
// before is a small frame (changeFrame) taken before the step this one
// follows, or nil: a change that step already made counts at once, rather
// than wait_for waiting for a second change that never comes.
func (s *screenControl) waitFor(ctx context.Context, step workspace.ActStep, before *image.RGBA) error {
	if err := checkWaitFor(step); err != nil {
		return err
	}
	timeout := time.Duration(bounded(step.TimeoutMs, workspace.DefaultWaitForMs, 1, workspace.MaximumWaitForMs)) * time.Millisecond
	deadline := time.Now().Add(timeout)
	switch {
	case step.Window != "":
		s.held = false
		return s.waitForWindow(ctx, step.Window, step.Gone, deadline, timeout)
	case step.Until == workspace.UntilSettle:
		if s.held {
			// Seen holding still since the last input (act's settle
			// before this step): nothing is left to wait for.
			return nil
		}
		return s.waitForSettle(ctx, deadline, timeout)
	}
	return s.waitForChange(ctx, before, deadline, timeout)
}

// waitsForChange reports whether step is a wait_for on the screen
// changing, which compares against a frame from before the step it follows.
func waitsForChange(step workspace.ActStep) bool {
	return step.Op == workspace.OpWaitFor && step.Window == "" && step.Until != workspace.UntilSettle
}

// changeFrame is one small frame of the display the agent works on, as
// waitForChange compares them.
func (s *screenControl) changeFrame(ctx context.Context) (*image.RGBA, error) {
	frame, err := s.changeFrames(ctx)
	if err != nil {
		return nil, err
	}
	return frame()
}

// waitForWindow waits until a window whose title or app contains name is
// on the screen (or none is, with gone), from the desktop's list of
// windows.
func (s *screenControl) waitForWindow(ctx context.Context, name string, gone bool, deadline time.Time, timeout time.Duration) error {
	// The call holds the screen's lock already: read the desktop's list
	// directly (screenControl.windows takes the lock).
	if s.desktop.Windows == nil {
		return unsupported("no list of windows")
	}
	for {
		windows, err := s.desktop.Windows.Windows(ctx)
		if err != nil {
			return err
		}
		found := false
		for _, window := range windows {
			if windowNamed(window, name) {
				found = true
				break
			}
		}
		if found != gone {
			return nil
		}
		if !time.Now().Add(waitPoll).Before(deadline) {
			return waitedFor(name, gone, timeout)
		}
		if err := settle(ctx, waitPoll); err != nil {
			return err
		}
	}
}

// waitedFor is a wait_for on a window that ran out of time, as the model
// reads it.
func waitedFor(window string, gone bool, timeout time.Duration) error {
	what := fmt.Sprintf("the window '%s'", window)
	outcome := "it didn't appear"
	if gone {
		outcome = "it didn't go away"
	}
	return callError(bridge.ErrorTimeout, fmt.Sprintf("Waited %g s for %s and %s.", timeout.Seconds(), what, outcome))
}

// changeFrames captures small frames of the display the agent works on,
// cheap to compare.
func (s *screenControl) changeFrames(ctx context.Context) (func() (*image.RGBA, error), error) {
	if s.desktop.Screen == nil {
		return nil, unsupported("no screen capture")
	}
	shown, err := s.current(ctx)
	if err != nil {
		return nil, err
	}
	width, height := fit(shown.area.Size(), changeFrame, changeFrame)
	return func() (*image.RGBA, error) {
		picture, err := s.desktop.Screen.Capture(ctx, shown.area, image.Pt(width, height))
		if err != nil {
			return nil, err
		}
		return asRGBA(scaleTo(picture, width, height)), nil
	}, nil
}

// waitForSettle waits until the display holds still: two small frames in
// a row, waitPoll apart, that look the same. One still moving at the
// deadline (a video, a spinner) is a timeout.
func (s *screenControl) waitForSettle(ctx context.Context, deadline time.Time, timeout time.Duration) error {
	frame, err := s.changeFrames(ctx)
	if err != nil {
		return err
	}
	previous, err := frame()
	if err != nil {
		return err
	}
	for {
		if !time.Now().Add(waitPoll).Before(deadline) {
			return callError(bridge.ErrorTimeout, fmt.Sprintf("Waited %g s and the screen kept changing.", timeout.Seconds()))
		}
		if err := settle(ctx, waitPoll); err != nil {
			return err
		}
		next, err := frame()
		if err != nil {
			return err
		}
		if difference(previous, next) < settledBy {
			s.held = true
			return nil
		}
		previous = next
	}
}

// waitForChange waits until the display the agent works on changes from
// before and then holds still, comparing small frames every waitPoll, and
// settleEvery apart once it changed. Without before, the first frame is
// the baseline. A screen that changed but is still moving at the deadline
// (a video, a spinner) counts as changed.
func (s *screenControl) waitForChange(ctx context.Context, before *image.RGBA, deadline time.Time, timeout time.Duration) error {
	s.held = false
	frame, err := s.changeFrames(ctx)
	if err != nil {
		return err
	}
	// A baseline from before the last step is compared at once: that step
	// may have changed the screen already.
	wait := time.Duration(0)
	if before == nil {
		if before, err = frame(); err != nil {
			return err
		}
		wait = waitPoll
	}
	var previous *image.RGBA
	changed := false
	for {
		if wait > 0 {
			if !time.Now().Add(wait).Before(deadline) {
				if changed {
					return nil
				}
				return callError(bridge.ErrorTimeout, fmt.Sprintf("Waited %g s for the screen to change and it didn't.", timeout.Seconds()))
			}
			if err := settle(ctx, wait); err != nil {
				return err
			}
		}
		next, err := frame()
		if err != nil {
			return err
		}
		switch {
		case !changed:
			changed = difference(before, next) > changedBy
		case difference(previous, next) < settledBy:
			s.held = true
			return nil
		}
		previous, wait = next, waitPoll
		if changed {
			wait = settleEvery
		}
	}
}

func asRGBA(picture image.Image) *image.RGBA {
	if rgba, ok := picture.(*image.RGBA); ok {
		return rgba
	}
	rgba := image.NewRGBA(image.Rectangle{Max: picture.Bounds().Size()})
	draw.Draw(rgba, rgba.Rect, picture, picture.Bounds().Min, draw.Src)
	return rgba
}

// difference is the mean difference per colour channel of two frames of
// one size, 0–255; frames of different sizes differ completely.
func difference(a, b *image.RGBA) float64 {
	size := a.Bounds().Size()
	if size != b.Bounds().Size() || size.X == 0 || size.Y == 0 {
		return 255
	}
	var total int64
	for y := 0; y < size.Y; y++ {
		rowA := a.Pix[a.PixOffset(a.Rect.Min.X, a.Rect.Min.Y+y):][:size.X*4]
		rowB := b.Pix[b.PixOffset(b.Rect.Min.X, b.Rect.Min.Y+y):][:size.X*4]
		for i := 0; i < len(rowA); i += 4 {
			for c := 0; c < 3; c++ {
				d := int64(rowA[i+c]) - int64(rowB[i+c])
				if d < 0 {
					d = -d
				}
				total += d
			}
		}
	}
	return float64(total) / float64(size.X*size.Y*3)
}
