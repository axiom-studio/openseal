package client

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/draw"
	"strings"
	"time"

	"github.com/axiom-studio/openseal/pkg/computer/bridge"
	"github.com/axiom-studio/openseal/pkg/computer/desktop"
	"github.com/axiom-studio/openseal/pkg/workspace"
)

// waitPoll is how often wait_for looks again.
const waitPoll = 150 * time.Millisecond

// changeFrame bounds the small frames wait_for compares when it waits for
// the screen to change: enough to see a window open, cheap to scale.
const changeFrame = 160

// The mean difference per colour channel, 0–255, at which two small
// frames count as changed, and below which the screen counts as settled.
const (
	changedBy = 1.5
	settledBy = 0.5
)

// waitFor waits until an element matching step's target is on screen (or
// gone, with step.Gone), reading the accessibility tree every waitPoll; no
// screenshot is taken. Without a target it waits for the screen to change
// and settle. When the tree cannot see the screen, the wait fails, so the
// model takes a screenshot instead.
func (s *screenControl) waitFor(ctx context.Context, step workspace.ActStep) error {
	timeout := time.Duration(bounded(step.TimeoutMs, workspace.DefaultWaitForMs, 1, workspace.MaximumWaitForMs)) * time.Millisecond
	deadline := time.Now().Add(timeout)
	if step.Target == nil {
		return s.waitForChange(ctx, deadline, timeout)
	}
	target := *step.Target
	for {
		tree, err := s.readTree(ctx, deadline)
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case errors.Is(err, errAccessSlow):
			// The tree can't say when the element shows: wait for the
			// screen to change and settle instead.
			return s.waitForChange(ctx, deadline, time.Until(deadline))
		case err != nil && !time.Now().Before(deadline):
			return waitedFor(target, step.Gone, timeout)
		case err != nil:
			reason := strings.TrimSuffix(screenError(err).Message, ".")
			return callError(bridge.ErrorFailed, fmt.Sprintf("wait_for cannot look for %q: the accessibility tree does not show this screen (%s). Take a screenshot instead.", target.Text, reason))
		}
		if onScreen(tree, target) != step.Gone {
			return nil
		}
		if !time.Now().Add(waitPoll).Before(deadline) {
			return waitedFor(target, step.Gone, timeout)
		}
		if err := settle(ctx, waitPoll); err != nil {
			return err
		}
	}
}

// readTree reads every window's tree, giving up at deadline.
func (s *screenControl) readTree(ctx context.Context, deadline time.Time) (desktop.Tree, error) {
	limited, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	return s.tree(limited, true, workspace.MaximumScreenNodes)
}

// onScreen reports whether tree has an element whose name or value
// contains target's text and whose role matches its role (roleMatches),
// ignoring case. Without a role, the window's title counts too.
func onScreen(tree desktop.Tree, target workspace.Target) bool {
	text := strings.ToLower(strings.TrimSpace(target.Text))
	has := func(field string) bool { return strings.Contains(strings.ToLower(field), text) }
	if target.Role == "" && (has(tree.Window) || has(tree.App)) {
		return true
	}
	for _, node := range tree.Nodes {
		if workspace.RoleMatches(node.Role, target.Role) && (has(node.Name) || has(node.Value)) {
			return true
		}
	}
	return false
}

// waitedFor is a wait_for that ran out of time, as the model reads it.
func waitedFor(target workspace.Target, gone bool, timeout time.Duration) error {
	what := fmt.Sprintf("'%s'", target.Text)
	if target.Role != "" {
		what += " (" + target.Role + ")"
	}
	outcome := "it didn't appear"
	if gone {
		outcome = "it didn't go away"
	}
	return callError(bridge.ErrorTimeout, fmt.Sprintf("Waited %g s for %s and %s.", timeout.Seconds(), what, outcome))
}

// waitForChange waits until the display the agent works on changes and
// then holds still, comparing small frames every waitPoll. A screen that
// changed but is still moving at the deadline (a video, a spinner) counts
// as changed.
func (s *screenControl) waitForChange(ctx context.Context, deadline time.Time, timeout time.Duration) error {
	if s.desktop.Screen == nil {
		return unsupported("no screen capture")
	}
	shown, err := s.current(ctx)
	if err != nil {
		return err
	}
	width, height := fit(shown.area.Size(), changeFrame, changeFrame)
	frame := func() (*image.RGBA, error) {
		picture, err := s.desktop.Screen.Capture(ctx, shown.area, image.Pt(width, height))
		if err != nil {
			return nil, err
		}
		return asRGBA(scaleTo(picture, width, height)), nil
	}
	first, err := frame()
	if err != nil {
		return err
	}
	previous, changed := first, false
	for {
		if !time.Now().Add(waitPoll).Before(deadline) {
			if changed {
				return nil
			}
			return callError(bridge.ErrorTimeout, fmt.Sprintf("Waited %g s for the screen to change and it didn't.", timeout.Seconds()))
		}
		if err := settle(ctx, waitPoll); err != nil {
			return err
		}
		next, err := frame()
		if err != nil {
			return err
		}
		switch {
		case !changed:
			changed = difference(first, next) > changedBy
		case difference(previous, next) < settledBy:
			return nil
		}
		previous = next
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
