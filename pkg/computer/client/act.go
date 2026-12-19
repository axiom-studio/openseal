package client

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/axiom-studio/openseal/pkg/computer/bridge"
	"github.com/axiom-studio/openseal/pkg/workspace"
)

// stepPause is the pause between act's steps, a quick hand's pace: the app
// gets to open the menu or focus the field one step acted on before the
// next.
const stepPause = 80 * time.Millisecond

// act runs act's steps in order and returns how many it did. Every step is
// checked against the last full screenshot first, so a mistyped step fails the
// call before anything happens. A step that fails while running stops the
// rest: stopped says which and why, and the call still answers, with the
// screen where it stopped. A cancelled step, or the call running out of
// time, fails the call instead.
// Consequential steps ask the Confirmer as click and key do.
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
	for i, step := range in.Steps {
		if i > 0 {
			if err := settle(ctx, stepPause); err != nil {
				return i, nil, stepError(i, total, step.Op, err, i)
			}
		}
		if err := s.step(ctx, step); err != nil {
			failure := stepError(i, total, step.Op, err, i)
			if ctx.Err() != nil || failure.Code == bridge.ErrorCancelled {
				return i, nil, failure
			}
			return i, failure, nil
		}
	}
	return total, nil, nil
}

// step runs one step.
func (s *screenControl) step(ctx context.Context, step workspace.ActStep) error {
	switch step.Op {
	case workspace.OpWait:
		return settle(ctx, time.Duration(step.Ms)*time.Millisecond)
	case workspace.OpWaitFor:
		return s.waitFor(ctx, step)
	case workspace.OpType:
		if step.Target != nil {
			// The field is found when its step runs, then focused by a click.
			if err := s.pointer(ctx, workspace.OpClick, workspace.PointerInput{Target: step.Target}); err != nil {
				return err
			}
			if err := settle(ctx, stepPause); err != nil {
				return err
			}
		}
		return s.typeText(ctx, step.Typing())
	case workspace.OpKey:
		return s.key(ctx, step.Press())
	case workspace.OpLaunch:
		_, err := s.launch(ctx, step.App)
		return err
	}
	return s.pointer(ctx, step.Op, step.Pointer())
}

// checkStep finds what would make a step fail before any step runs: an
// unknown op, a point outside the last full screenshot, a missing or unknown
// argument.
func (s *screenControl) checkStep(ctx context.Context, step workspace.ActStep) error {
	points := func(coordinates ...*int) error {
		for i := 0; i < len(coordinates); i += 2 {
			if _, err := s.point(ctx, coordinates[i], coordinates[i+1]); err != nil {
				return err
			}
		}
		return nil
	}
	if step.Target != nil && step.Op != workspace.OpClick && step.Op != workspace.OpType && step.Op != workspace.OpWaitFor {
		return callError(bridge.ErrorFailed, step.Op+" takes no target; only click, type and wait_for do.")
	}
	if utf8.RuneCountInString(step.Expect) > workspace.MaximumExpect {
		return callError(bridge.ErrorFailed, fmt.Sprintf("expect may be at most %d characters.", workspace.MaximumExpect))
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
		// A target is found when its step runs: earlier steps change
		// the screen.
		if step.Target != nil {
			if step.X != nil || step.Y != nil {
				return callError(bridge.ErrorFailed, "Give target or x and y, not both.")
			}
			return checkTarget(*step.Target)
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
		if step.Target != nil {
			return checkTarget(*step.Target)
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
		if step.TimeoutMs < 0 || step.TimeoutMs > workspace.MaximumWaitForMs {
			return callError(bridge.ErrorFailed, fmt.Sprintf("timeoutMs must be 1–%d.", workspace.MaximumWaitForMs))
		}
		if step.Text != "" {
			return callError(bridge.ErrorFailed, `wait_for names its element in target, such as {"op": "wait_for", "target": {"text": "Inbox"}}.`)
		}
		if step.Target != nil {
			return checkTarget(*step.Target)
		}
		return nil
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
