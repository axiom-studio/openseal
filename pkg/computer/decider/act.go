package decider

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/axiom-studio/openseal/pkg/llm"
	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/workspace"
)

// Pauses between the steps of a planned act: a quick hand's pace before
// reading the screen for the next target, a little longer before checking
// what a step should have left on screen, and once more when that check
// was not sure (the app may still be drawing).
const (
	stepPause    = 80 * time.Millisecond
	expectPause  = 250 * time.Millisecond
	recheckPause = 500 * time.Millisecond
)

// Question names of a step's decision.
const (
	questionTarget = "target"
	questionExpect = "expect"
)

// unsureBelow is the probability under which an expect is plainly not so;
// between it and the decider's confidence it is checked once more.
const unsureBelow = 0.2

// Planned reports whether an act's steps give the decider anything to do:
// a click or type step naming its element by target, or an expect.
func Planned(in workspace.ActInput) bool {
	for _, step := range in.Steps {
		if step.Expect != "" || step.Target != nil && (step.Op == workspace.OpClick || step.Op == workspace.OpType) {
			return true
		}
	}
	return false
}

// Act runs a planned act (input is act's) one step at a time through run:
// before a step that names its element by target, the decider reads the
// screen and finds the element, exactly or by asking its model; after a
// step with expect it checks the screen shows it, in the same question
// batch as the next step's target. Each step then runs as an act of its
// own with the element's x and y. The first step it is not sure of, or
// whose expect is not so, stops the act there, as a failing act step does:
// success false, error says which and why, and the screenshot shows where
// it stopped. A consequential step's element must be named exactly: the
// decider never guesses one. The output is act's, with what the decider
// chose (decided). An act with nothing to decide runs as it is.
func (d *Decider) Act(ctx context.Context, run Run, input map[string]interface{}) (map[string]interface{}, error) {
	in, err := decode[workspace.ActInput](input)
	if err != nil || len(in.Steps) == 0 || !Planned(in) || !d.Ready() {
		return run(ctx, workspace.OpAct, input)
	}
	plan := planned{decider: d, run: run, total: len(in.Steps)}
	started := d.now()
	for i, step := range in.Steps {
		if i > 0 {
			if err := sleep(ctx, stepPause); err != nil {
				return nil, err
			}
		}
		stopped, err := plan.step(ctx, i, step)
		if err != nil {
			return nil, err
		}
		if stopped != "" {
			d.logf("act stopped at step %d of %d after %s: %s", i+1, plan.total, d.now().Sub(started).Round(time.Millisecond), stopped)
			return plan.result(ctx, i, stopped, in.Screenshot)
		}
	}
	if plan.expect != nil {
		stopped, err := plan.check(ctx, nil)
		if err != nil {
			return nil, err
		}
		if stopped != "" {
			d.logf("act stopped after its last step: %s", stopped)
			return plan.result(ctx, plan.total, stopped, in.Screenshot)
		}
	}
	d.logf("act of %d steps done in %s", plan.total, d.now().Sub(started).Round(time.Millisecond))
	return plan.result(ctx, plan.total, "", in.Screenshot)
}

// planned is a planned act as it runs.
type planned struct {
	decider *Decider
	run     Run
	total   int
	decided []workspace.DecidedStep
	// expect is the last step's expect, still to check.
	expect *expectation
}

type expectation struct {
	step int
	text string
}

// step runs step i: finds its element and checks the step before it, then
// does it. stopped says why it did not.
func (p *planned) step(ctx context.Context, i int, step workspace.ActStep) (stopped string, err error) {
	targeted := step.Target != nil && (step.Op == workspace.OpClick || step.Op == workspace.OpType)
	resolved := []workspace.ActStep{step}
	if targeted || p.expect != nil {
		var target *targetStep
		if targeted {
			target = &targetStep{index: i, step: step}
		}
		if stopped, err := p.check(ctx, target); stopped != "" || err != nil {
			return stopped, err
		}
		if target != nil {
			resolved = at(step, target.found)
		}
	}
	resolved[len(resolved)-1].Expect = ""
	steps, err := jsonValue(resolved)
	if err != nil {
		return "", err
	}
	// The input is as the model's would be (plain JSON values), so the
	// computer's own checks, such as holding a consequential step, read it.
	output, err := p.run(ctx, workspace.OpAct, map[string]interface{}{"steps": steps, "screenshot": false})
	if err != nil {
		return "", err
	}
	if failure, ok := output["error"].(string); ok && output["success"] == false {
		return stepFailure(i, p.total, step.Op, innerReason(failure)), nil
	}
	if step.Expect != "" {
		p.expect = &expectation{step: i + 1, text: step.Expect}
	}
	return "", nil
}

// targetStep is a step whose element is still to find.
type targetStep struct {
	index int
	step  workspace.ActStep
	found Element
}

// check reads the screen and, in one decision, checks the pending expect
// and finds target's element (when given). A target named exactly needs no
// model; an expect always does. stopped says what failed.
func (p *planned) check(ctx context.Context, target *targetStep) (stopped string, err error) {
	d := p.decider
	if p.expect != nil {
		if err := sleep(ctx, expectPause); err != nil {
			return "", err
		}
	}
	screen, err := read(ctx, p.run)
	if err != nil {
		return "", err
	}
	exact := false
	if target != nil {
		if target.found, exact = screen.Exact(*target.step.Target); !exact && p.expect == nil {
			// The screen may still be changing from the step before:
			// read once more before asking.
			if err := sleep(ctx, recheckPause); err != nil {
				return "", err
			}
			if screen, err = read(ctx, p.run); err != nil {
				return "", err
			}
			target.found, exact = screen.Exact(*target.step.Target)
		}
		if exact {
			p.decided = append(p.decided, workspace.DecidedStep{Step: target.index + 1, By: models.DecidedExact, Found: target.found.Label()})
			d.logf("step %d: %s found exactly", target.index+1, target.found.Label())
		}
	}
	if p.expect == nil && (target == nil || exact) {
		return "", nil
	}
	ask := target
	if exact {
		ask = nil
	}
	return p.decide(ctx, screen, ask, true)
}

// decide asks the decision model about screen: whether the pending expect
// holds, and which element target means (when given).
func (p *planned) decide(ctx context.Context, screen Screen, target *targetStep, recheck bool) (stopped string, err error) {
	d := p.decider
	var questions []llm.DecisionQuestion
	if p.expect != nil {
		questions = append(questions, llm.DecisionQuestion{Type: llm.DecisionPredicate, Name: questionExpect,
			Instructions: fmt.Sprintf("A step was just done on this screen. Is this so on the screen now: %q?", p.expect.text)})
	}
	if target != nil {
		if len(screen.Elements) == 0 {
			return stepFailure(target.index, p.total, target.step.Op, "the screen shows no elements to choose from, so "+described(target.step)+" can't be found."), nil
		}
		questions = append(questions, llm.DecisionQuestion{Type: llm.DecisionChoice, Name: questionTarget,
			Instructions: "Which element on the screen does this step mean: " + described(target.step) + "? Answer none when no element is clearly it.",
			Choices:      screen.Choices(*target.step.Target)})
	}
	reply, took, err := d.ask(ctx, "The screen's text:\n"+screen.Text, questions)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		d.logf("decision failed after %s: %v", took.Round(time.Millisecond), err)
		return p.unsure(target, "the computer could not decide it ("+err.Error()+")"), nil
	}
	if p.expect != nil {
		probability := reply.Answer(questionExpect).Probability
		if answer := reply.Answer(questionExpect); answer == nil || answer.Type != llm.DecisionPredicate {
			probability = 0
		}
		d.logf("step %d expect %q: %.2f in %s", p.expect.step, p.expect.text, probability, took.Round(time.Millisecond))
		if probability < d.minConfidence() {
			if recheck && probability >= unsureBelow {
				if err := sleep(ctx, recheckPause); err != nil {
					return "", err
				}
				again, err := read(ctx, p.run)
				if err != nil {
					return "", err
				}
				return p.decide(ctx, again, target, false)
			}
			return fmt.Sprintf("After step %d of %d the screen does not show %q (%.0f%% sure it does). Steps 1–%d were done.",
				p.expect.step, p.total, p.expect.text, probability*100, p.expect.step), nil
		}
		p.decided = append(p.decided, workspace.DecidedStep{Step: p.expect.step, By: models.DecidedModel, Expect: p.expect.text,
			Confidence: probability, DurationMS: took.Milliseconds()})
		p.expect = nil
	}
	if target == nil {
		return "", nil
	}
	value, confidence, ok := reply.Answer(questionTarget).Chosen()
	element, known := screen.Element(value)
	d.logf("step %d %s: %s (%.2f) in %s", target.index+1, described(target.step), value, confidence, took.Round(time.Millisecond))
	switch {
	case !ok || value == noneChoice || !known:
		return p.unsure(target, "no element on the screen is clearly "+described(target.step)), nil
	case confidence < d.minConfidence():
		return p.unsure(target, fmt.Sprintf("the closest element is %s, only %.0f%% sure", element.Label(), confidence*100)), nil
	case target.step.Consequential:
		return stepFailure(target.index, p.total, target.step.Op, fmt.Sprintf("this step can't be taken back, and its element was not named exactly; "+
			"the closest is %s. Name it exactly (its text and role) or click its x and y.", element.Label())), nil
	}
	target.found = element
	p.decided = append(p.decided, workspace.DecidedStep{Step: target.index + 1, By: models.DecidedModel, Found: element.Label(),
		Confidence: confidence, DurationMS: took.Milliseconds()})
	return "", nil
}

// unsure is a step the decider stops at because it is not sure of its
// element (or, without a target, of the decision).
func (p *planned) unsure(target *targetStep, why string) string {
	if target == nil {
		return fmt.Sprintf("After step %d of %d, %s. Steps 1–%d were done.", p.expect.step, p.total, why, p.expect.step)
	}
	return stepFailure(target.index, p.total, target.step.Op, why+".")
}

// result is the planned act's output after done steps: act's result with
// what the decider chose, and the screenshot unless the act asked for
// none.
func (p *planned) result(ctx context.Context, done int, stopped string, screenshot *bool) (map[string]interface{}, error) {
	result := workspace.DesktopActionResult{Success: stopped == "", Steps: done, Error: stopped, Decided: p.decided}
	raw, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	var output map[string]interface{}
	if err := json.Unmarshal(raw, &output); err != nil {
		return nil, err
	}
	if !workspace.WantsScreenshot(screenshot) {
		return output, nil
	}
	shot, err := p.run(ctx, workspace.OpScreenshot, map[string]interface{}{})
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		output["screenshotError"] = err.Error()
		return output, nil
	}
	for key, value := range shot {
		if _, taken := output[key]; !taken {
			output[key] = value
		}
	}
	return output, nil
}

// read reads the screen: the focused window's accessibility tree, or the
// text recognized in a screenshot when the window exposes no elements.
func read(ctx context.Context, run Run) (Screen, error) {
	output, err := run(ctx, workspace.OpReadScreen, map[string]interface{}{"scope": workspace.ScopeWindow})
	if err == nil {
		if tree, err := decode[workspace.ReadScreenResult](output); err == nil {
			if screen := screenOfTree(tree); len(screen.Elements) > 0 {
				return screen, nil
			}
		}
	} else if ctx.Err() != nil {
		return Screen{}, ctx.Err()
	}
	output, err = run(ctx, workspace.OpScreenshot, map[string]interface{}{"text": true})
	if err != nil {
		if ctx.Err() != nil {
			return Screen{}, ctx.Err()
		}
		// No tree and no text recognition: nothing to choose from, so
		// the step that needs an element stops and says so.
		return Screen{}, nil
	}
	shot, err := decode[workspace.ScreenshotResult](output)
	if err != nil {
		return Screen{}, err
	}
	return screenOfLines(shot.Lines), nil
}

// at is step aimed at element: a click there, or for a type step a click
// on its field and then the typing.
func at(step workspace.ActStep, element Element) []workspace.ActStep {
	x, y := element.X, element.Y
	click := step
	if step.Op == workspace.OpType {
		click = workspace.ActStep{Op: workspace.OpClick}
	}
	click.Target, click.X, click.Y, click.Text = nil, &x, &y, ""
	if step.Op == workspace.OpClick {
		return []workspace.ActStep{click}
	}
	typing := step
	typing.Target = nil
	return []workspace.ActStep{click, typing}
}

// described is a step's target as the decision model reads it.
func described(step workspace.ActStep) string {
	what := fmt.Sprintf("%q", step.Target.Text)
	if step.Target.Role != "" {
		what += " (" + step.Target.Role + ")"
	}
	if step.Op == workspace.OpType {
		return fmt.Sprintf("the field %s to type %q into", what, clip(step.Text, 80))
	}
	return "the element " + what + " to " + step.Op
}

// stepFailure is a stopped step as act words it.
func stepFailure(index, total int, op, why string) string {
	done := "No step was done."
	switch index {
	case 0:
	case 1:
		done = "Step 1 was done."
	default:
		done = fmt.Sprintf("Steps 1–%d were done.", index)
	}
	return fmt.Sprintf("Step %d of %d (%s): %s %s", index+1, total, op, why, done)
}

// innerReason is why a one-step act failed, without its own step counts.
func innerReason(failure string) string {
	if i := strings.Index(failure, "): "); i >= 0 && strings.HasPrefix(failure, "Step ") {
		failure = failure[i+3:]
	}
	for _, done := range []string{" No step was done.", " Step 1 was done."} {
		failure = strings.TrimSuffix(failure, done)
	}
	return failure
}

// jsonValue is v as plain JSON values ([]interface{}, map[string]interface{}).
func jsonValue(v interface{}) (interface{}, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var out interface{}
	err = json.Unmarshal(raw, &out)
	return out, err
}

func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
