package client

import (
	"context"
	"fmt"
	"image"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/axiom-studio/openseal/pkg/computer/apps"
	"github.com/axiom-studio/openseal/pkg/computer/bridge"
	"github.com/axiom-studio/openseal/pkg/runtime/steptiming"
	"github.com/axiom-studio/openseal/pkg/trace"
	"github.com/axiom-studio/openseal/pkg/workspace"
)

// stepSettleMost bounds the wait between two of act's steps for the screen
// to hold still: long enough for a menu or dialog to open, short enough
// that a screen that never holds still (a video) costs little.
const stepSettleMost = 400 * time.Millisecond

// keyGap is the pause between two of act's steps that need no settled
// screen (settles): keys and text go to the focused window in the order
// they are sent, whatever it shows meanwhile.
const keyGap = 30 * time.Millisecond

// act runs act's steps in order and returns how many it did. Every step and
// every condition of expect is checked against the last full screenshot
// first, so a mistyped step fails the call before anything happens.
// Between steps it waits for the screen to hold still when the next step
// needs that (between), and before checking the end. A step
// that fails while running stops the rest: stopped says which and why, and
// the call still answers, with the screen where it stopped. After the last
// step it waits for expect to hold (expect); one that doesn't is stopped
// too, naming it. A cancelled step, or the call running out of time, fails
// the call instead.
// Consequential steps ask the Confirmer as click and key do.
// With an app, act focuses it before the first step (focusApp), and each
// step and the end need it still focused: keys sent to whatever else is
// in front never pass for the steps.
func (s *screenControl) act(ctx context.Context, in workspace.ActInput) (done int, stopped *bridge.CallError, err error) {
	total := len(in.Steps)
	if total == 0 {
		return 0, nil, callError(bridge.ErrorFailed, "steps is required: at least 1 step.")
	}
	for i, step := range in.Steps {
		if err := s.checkStep(ctx, step); err != nil {
			return 0, nil, stepError(i, total, step.Op, err, 0)
		}
	}
	if err := s.checkExpectations(ctx, in); err != nil {
		return 0, nil, err
	}
	in.Expect = conditions(in.Expect)
	if in.Done && strings.TrimSpace(in.App) == "" {
		return 0, nil, callError(bridge.ErrorFailed, "done needs app: name the app the steps are in, so the end is checked in it. No step was done.")
	}
	var app *apps.App
	if strings.TrimSpace(in.App) != "" {
		found, err := s.focusApp(ctx, in.App)
		if err != nil {
			return 0, nil, err
		}
		app = &found
	}
	looks, err := s.regionLooks(ctx, in.Expect)
	if err != nil {
		return 0, nil, err
	}
	var baseline *image.RGBA
	for i, step := range in.Steps {
		if i > 0 {
			if err := s.between(ctx, in.Steps[i-1], step); err != nil {
				return i, nil, stepError(i, total, step.Op, err, i)
			}
		}
		if app != nil {
			focusStart := time.Now()
			why, err := s.outOfApp(ctx, *app)
			steptiming.Since(ctx, "focus", focusStart)
			if err != nil {
				return i, nil, stepError(i, total, step.Op, err, i)
			}
			if why != "" {
				return i, stepError(i, total, step.Op, callError(bridge.ErrorFailed, why), i), nil
			}
		}
		var prev *workspace.ActStep
		if i > 0 {
			prev = &in.Steps[i-1]
		}
		// before is from before prev: a wait_for on a change compares
		// against it.
		before := baseline
		if baseline, err = s.baselineFor(ctx, in.Steps, i, before); err != nil {
			return i, nil, stepError(i, total, step.Op, err, i)
		}
		if err := s.step(ctx, prev, step, before); err != nil {
			failure := stepError(i, total, step.Op, err, i)
			if ctx.Err() != nil || failure.Code == bridge.ErrorCancelled {
				return i, nil, failure
			}
			return i, failure, nil
		}
	}
	// The end is checked on the screen the steps left, once it holds still.
	if (app != nil || len(in.Expect) > 0) && !s.held {
		if err := s.settleStep(ctx); err != nil {
			return total, nil, screenError(err)
		}
	}
	if app != nil {
		why, err := s.outOfApp(ctx, *app)
		if err != nil {
			return total, nil, screenError(err)
		}
		if why != "" {
			return total, callError(bridge.ErrorFailed, fmt.Sprintf("All %d steps were done, but %s%s", total, why, ranAlready)), nil
		}
	}
	diverged, err := s.expect(ctx, in, looks)
	if err != nil {
		return total, nil, screenError(err)
	}
	return total, diverged, nil
}

// actOutcome is a successful act's one line, so its result reads as done
// at a glance: the model has no reason to look again.
func actOutcome(steps int, in workspace.ActInput) string {
	outcome := fmt.Sprintf("All %d steps done.", steps)
	if len(in.Expect) > 0 {
		outcome = fmt.Sprintf("All %d steps done; expect held.", steps)
	}
	if in.Done {
		outcome += " The request is done."
	}
	return outcome
}

// focusApp focuses the app name means (findApp) before act's first step,
// as launch switches to it or opens it, and waits for it to have the
// focus, at most s.launchWait. An app that doesn't get it fails the call
// before any step.
func (s *screenControl) focusApp(ctx context.Context, name string) (apps.App, error) {
	if s.desktop.Windows == nil {
		return apps.App{}, unsupported("no list of windows")
	}
	app, err := s.findApp(ctx, name)
	if err != nil {
		return app, err
	}
	why, err := s.outOfApp(ctx, app)
	if err != nil || why == "" {
		return app, err
	}
	if err := s.openApp(ctx, app); err != nil {
		return app, err
	}
	deadline := time.Now().Add(s.launchWait)
	for {
		if why, err = s.outOfApp(ctx, app); err != nil || why == "" {
			return app, err
		}
		if !time.Now().Before(deadline) {
			return app, callError(bridge.ErrorFailed, fmt.Sprintf("app: %s did not get the focus: %s No step was done.", app.Label(), why))
		}
		if err := settle(ctx, expectPoll); err != nil {
			return app, err
		}
	}
}

// outOfApp says why app doesn't have the focus now; "" when it does. The
// call holds the screen's lock: it reads the desktop's list directly.
func (s *screenControl) outOfApp(ctx context.Context, app apps.App) (string, error) {
	windows, err := s.desktop.Windows.Windows(ctx)
	if err != nil {
		return "", err
	}
	focused, ok := focusedWindow(windows)
	switch {
	case !ok:
		return fmt.Sprintf("no window has the focus, not %s.", app.Label()), nil
	case !app.Owns(focused.App):
		return fmt.Sprintf("'%s' has the focus, not %s.", windowName(focused), app.Label()), nil
	}
	return "", nil
}

// step runs one step; prev is the one before it, nil for the first, and
// before a small frame from before prev, for a wait_for on a change.
func (s *screenControl) step(ctx context.Context, prev *workspace.ActStep, step workspace.ActStep, before *image.RGBA) error {
	defer trace.Since(ctx, "input", time.Now(), "op", step.Op)
	if step.Op != workspace.OpWait && step.Op != workspace.OpWaitFor {
		s.held = false
	}
	switch step.Op {
	case workspace.OpWait:
		return s.waitStill(ctx, prev, time.Duration(step.Ms)*time.Millisecond)
	case workspace.OpWaitFor:
		return s.waitFor(ctx, step, before)
	case workspace.OpType:
		return s.typeText(ctx, step.Typing())
	case workspace.OpKey:
		return s.key(ctx, step.Press())
	case workspace.OpLaunch:
		_, err := s.launch(ctx, step.App)
		return err
	}
	return s.pointer(ctx, step.Op, step.Pointer())
}

// baselineFor is the small frame a wait_for on a change after step i
// compares against: taken before step i, so a change step i makes counts
// at once. A wait step passes on the one from before the step it follows
// (last). Nil when no such wait_for comes next.
func (s *screenControl) baselineFor(ctx context.Context, steps []workspace.ActStep, i int, last *image.RGBA) (*image.RGBA, error) {
	next := i + 1
	for next < len(steps) && steps[next].Op == workspace.OpWait {
		next++
	}
	if next == len(steps) || !waitsForChange(steps[next]) || s.desktop.Screen == nil {
		return nil, nil
	}
	if steps[i].Op == workspace.OpWait && last != nil {
		return last, nil
	}
	return s.changeFrame(ctx)
}

// checkStep finds what would make a step fail before any step runs: an
// unknown op, a point outside its picture, a missing or unknown
// argument.
func (s *screenControl) checkStep(ctx context.Context, step workspace.ActStep) error {
	points := func(coordinates ...*int) error {
		for i := 0; i < len(coordinates); i += 2 {
			if _, err := s.point(ctx, step.Region, coordinates[i], coordinates[i+1]); err != nil {
				return err
			}
		}
		return nil
	}
	switch step.Op {
	case workspace.OpClick:
		if _, err := button(step.Button); err != nil {
			return err
		}
		for _, name := range step.Modifiers {
			if key, ok := keyNamed(name); !ok || !key.Modifier() {
				return callError(bridge.ErrorFailed, fmt.Sprintf("%q is not a modifier; use %s.", name, strings.Join(workspace.Modifiers, ", ")))
			}
		}
		return points(step.X, step.Y)
	case workspace.OpMove:
		return points(step.X, step.Y)
	case workspace.OpDrag:
		return points(step.X, step.Y, &step.ToX, &step.ToY)
	case workspace.OpScroll:
		switch step.Direction {
		case workspace.ScrollUp, workspace.ScrollDown, workspace.ScrollLeft, workspace.ScrollRight:
		default:
			return callError(bridge.ErrorFailed, "direction must be up, down, left or right.")
		}
		return points(step.X, step.Y)
	case workspace.OpType:
		if step.Text == "" {
			return callError(bridge.ErrorFailed, "text is required.")
		}
		if count := utf8.RuneCountInString(step.Text); count > workspace.MaximumTypeText {
			return callError(bridge.ErrorTooLarge, fmt.Sprintf("The text is %d characters; type at most %d at a time.", count, workspace.MaximumTypeText))
		}
		return nil
	case workspace.OpKey:
		_, err := parseKeys(step.Keys)
		return err
	case workspace.OpLaunch:
		if strings.TrimSpace(step.App) == "" {
			return callError(bridge.ErrorFailed, "app is required.")
		}
		if s.desktop.Apps == nil {
			return unsupported("no app launcher")
		}
		return nil
	case workspace.OpWait:
		if step.Ms < 1 || step.Ms > workspace.MaximumWaitMs {
			return callError(bridge.ErrorFailed, fmt.Sprintf("ms must be 1–%d.", workspace.MaximumWaitMs))
		}
		return nil
	case workspace.OpWaitFor:
		return checkWaitFor(step)
	}
	return callError(bridge.ErrorFailed, fmt.Sprintf("op must be one of %s.", strings.Join(workspace.ActStepOps, ", ")))
}

// stepError is a step's failure as the model reads it: which step, why,
// and how many steps before it were done. It keeps the failure's code, so
// a cancelled step still reads as cancelled.
func stepError(index, total int, op string, err error, done int) *bridge.CallError {
	failure := screenError(err)
	var did string
	switch done {
	case 0:
		did = "No step was done."
	case 1:
		did = "Step 1 was done."
	default:
		did = fmt.Sprintf("Steps 1–%d were done.", done)
	}
	if op == "" {
		op = "no op"
	}
	return callError(failure.Code, fmt.Sprintf("Step %d of %d (%s): %s %s", index+1, total, op, failure.Message, did))
}

// between waits between act's steps prev and next: until the screen holds
// still when next aims at it or prev may have changed which window takes
// the keys (settles), else keyGap.
func (s *screenControl) between(ctx context.Context, prev, next workspace.ActStep) error {
	if !settles(prev, next) {
		defer steptiming.Since(ctx, "gap", time.Now())
		return settle(ctx, keyGap)
	}
	return s.settleStep(ctx)
}

// settles reports whether next waits for the screen to hold still after
// prev. A pointer step aims at what the screen shows, so it waits for what
// the last step opened. A step after a click, a drag, a key combination
// with ctrl, alt or cmd, a launch or a wait_for waits too: those may open a
// window or move the focus, and keys sent meanwhile would go to the old
// one. Between other keys and text it does not: the focused window takes
// them in the order they were sent, so typing into a field, or into the
// search a plain key just opened in the same window, needs no look.
func settles(prev, next workspace.ActStep) bool {
	if pointerOp(next.Op) {
		return true
	}
	switch prev.Op {
	case workspace.OpKey:
		keys, err := parseKeys(prev.Keys)
		if err != nil {
			return true
		}
		for _, key := range keys {
			if key.Modifier() && key.Name != "shift" {
				return true
			}
		}
		return false
	case workspace.OpType, workspace.OpWait, workspace.OpMove, workspace.OpScroll:
		return false
	}
	return true
}

// pointerOp reports whether op is a pointer step, which aims at a point of
// the screen.
func pointerOp(op string) bool {
	switch op {
	case workspace.OpClick, workspace.OpMove, workspace.OpDrag, workspace.OpScroll:
		return true
	}
	return false
}

// settleStep waits until the screen holds still, so the next step acts on
// what the last one opened, at most stepSettleMost.
func (s *screenControl) settleStep(ctx context.Context) error {
	return s.settleWithin(ctx, stepSettleMost)
}

// waitStill is act's wait step: ms is at most how long it waits, for the
// screen to hold still after prev. Nothing is pending before the first
// step, after another wait or once the screen was seen holding still
// since the last input (held), so it ends at once there. A fixed wait
// mostly waited for a screen that had long finished.
func (s *screenControl) waitStill(ctx context.Context, prev *workspace.ActStep, most time.Duration) error {
	if prev == nil || prev.Op == workspace.OpWait || prev.Op == workspace.OpWaitFor || s.held {
		return nil
	}
	if s.desktop.Screen == nil {
		// Nothing to look at: the wait is all there is.
		return settle(ctx, most)
	}
	return s.settleWithin(ctx, most)
}

// settleWithin waits until the screen holds still, at most most.
func (s *screenControl) settleWithin(ctx context.Context, most time.Duration) error {
	defer steptiming.Since(ctx, "settle", time.Now())
	if s.desktop.Screen == nil {
		// Nothing to look at: a step without a screen is a key or text.
		return settle(ctx, min(settleFirst, most))
	}
	shown, err := s.current(ctx)
	if err != nil {
		return err
	}
	width, height := fit(shown.area.Size(), changeFrame, changeFrame)
	_, _, _, err = s.settledFrame(ctx, shown.area, width, height, most)
	return err
}
