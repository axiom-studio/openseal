package remoteloop

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep"
)

// Calls runs one governed action on the remote machine and returns its
// output as the host would store it, or the failure the model is shown. A
// *NotRunError says the remote's own policy did not run it.
type Calls interface {
	Run(ctx context.Context, runID string, action string, input map[string]interface{}) (map[string]interface{}, error)
}

// Journal keeps a Run's steps on the remote machine. A step is saved before
// anything else happens to it (right after its model call, again with its
// results), so a crash or a lost connection never repeats a model call:
// the Driver resumes from the journal.
type Journal interface {
	// Steps are the Run's saved steps in index order.
	Steps(ctx context.Context, runID string) ([]Step, error)
	// Save stores step, replacing the one of the same index.
	Save(ctx context.Context, runID string, step Step) error
}

// Recorder sends steps to the host. Record must not block on the network:
// it queues the step and the recorder uploads it in the background, retrying
// the upload (never the model call) until the host has it.
type Recorder interface {
	Record(step Step)
}

// Inbox holds the Run's new messages the host sent while its steps run
// (Messages). Read returns the ones not read yet, in the Run's order, and
// marks them read; the Driver reads at each step boundary.
type Inbox interface {
	Read(runID string) []models.AgentRunIntervention
}

// Opener may take a Run's first step without a model call: a decider that
// sees at once what the request starts with, such as opening an installed
// app. It is asked once, before the first step's model call, with the
// words of the request (the trigger and any message read with it).
type Opener interface {
	// Open is the first step's call, nil when the model makes the step.
	Open(ctx context.Context, frame *Frame, request string) *Opening
}

// Opening is a first step a decider made.
type Opening struct {
	// Assistant has one tool call and Decider set (models.AssistantDecider).
	Assistant models.AssistantEntry
	// Finish says the call is all the request asks for: when it ran
	// without a failure and no new message arrived, the Run ends after it
	// with an empty final step, decided too, and no model step.
	Finish bool
}

// Driver runs a Run's steps on the remote machine.
type Driver struct {
	// Host makes the model calls: the provider client, the same one the
	// host's steps use.
	Host     agentrun.StepHost
	Calls    Calls
	Journal  Journal
	Recorder Recorder
	// Inbox, when set, steers the steps with the Run's new messages: each
	// step's model call sees the messages that arrived before it, and the
	// step carries them for the host to keep (Step.Steering).
	Inbox Inbox
	// Opener, when set, may take the first step (Opener).
	Opener Opener
	Now    func() time.Time
}

// framePreparer gives every step the frame's prepared request; the producer
// renders the entries itself.
type framePreparer struct{ request models.ModelStepRequest }

func (p framePreparer) PrepareModelStep(context.Context, agentrun.StepInput) (models.ModelStepRequest, error) {
	req := p.request
	req.Tools = append([]models.ModelStepTool(nil), p.request.Tools...)
	req.Entries = nil
	return req, nil
}

// Run runs the frame's steps until one ends the Run, a step is the host's
// (handed back before any of it ran), the step limit, ctx ending
// (EndStopped) or a failure (EndFailed with the error). Steps already in the
// journal are not run again.
func (d *Driver) Run(ctx context.Context, frame *Frame) (EndReason, error) {
	if err := frame.Validate(); err != nil {
		return EndFailed, err
	}
	if d.Host == nil || d.Calls == nil || d.Journal == nil || d.Recorder == nil {
		return EndFailed, errors.New("remote loop driver is not configured")
	}
	local := newSession(frame)
	producer, err := modelstep.NewProducer(d.Host, framePreparer{request: frame.Request}, local)
	if err != nil {
		return EndFailed, err
	}
	producer.Media = modelstep.Media{ImageInput: func(context.Context, agentrun.StepInput, models.ModelStepRequest) bool { return frame.ImageInput }}
	producer.Now = d.now

	saved, err := d.Journal.Steps(ctx, frame.RunID)
	if err != nil {
		return EndFailed, err
	}
	index := 0
	read := map[string]bool{}
	for i := range saved {
		step := saved[i]
		if step.Index != index {
			return EndFailed, fmt.Errorf("journal of run %s skips step %d", frame.RunID, index)
		}
		for _, message := range step.Steering {
			read[message.ID] = true
		}
		if err := local.steer(&step); err != nil {
			return EndFailed, err
		}
		if end, done := d.resume(ctx, frame, local, &step); done {
			return end, nil
		}
		index++
	}
	var finishing *models.AssistantEntry
	for ; ; index++ {
		if ctx.Err() != nil {
			return EndStopped, nil
		}
		if frame.MaxSteps > 0 && index >= frame.MaxSteps {
			return EndHandback, nil
		}
		step := Step{Index: index, Steering: d.messages(frame.RunID, read)}
		if err := local.steer(&step); err != nil {
			return EndFailed, err
		}
		var opening *Opening
		switch {
		case finishing != nil && len(step.Steering) == 0:
			step.Assistant = *finishing
		case index == 0:
			opening = d.open(ctx, frame, local, &step)
		}
		finishing = nil
		if opening != nil {
			step.Assistant = opening.Assistant
		} else if step.Assistant.Decider == nil {
			out, err := producer.Produce(ctx, local.input(index))
			if err != nil {
				if ctx.Err() != nil {
					return EndStopped, nil
				}
				return EndFailed, err
			}
			step.Assistant = *out.Assistant
		}
		step.Assistant.Limits = nil
		if err := d.Journal.Save(ctx, frame.RunID, step); err != nil {
			return EndFailed, err
		}
		if end, done := d.finish(ctx, frame, local, &step); done {
			return end, nil
		}
		if opening != nil && opening.Finish && ranWell(&step) {
			finishing = finalAfter(opening.Assistant)
		}
	}
}

// open asks the Opener for the first step. Its call must be one the
// remote runs itself; anything else is the model's step.
func (d *Driver) open(ctx context.Context, frame *Frame, local *session, step *Step) *Opening {
	if d.Opener == nil {
		return nil
	}
	opening := d.Opener.Open(ctx, frame, local.request())
	if opening == nil || opening.Assistant.Decider == nil || len(opening.Assistant.ToolCalls) != 1 || !frame.RunsHere(opening.Assistant.ToolCalls[0]) {
		return nil
	}
	return opening
}

// ranWell reports whether every call of step ran without a failure.
func ranWell(step *Step) bool {
	for _, result := range step.Results {
		if result.NotRun || result.Error != "" {
			return false
		}
	}
	return !step.Handback && len(step.Results) > 0
}

// finalAfter is the empty final step after a decided step that was all
// the request asked for.
func finalAfter(decided models.AssistantEntry) *models.AssistantEntry {
	return &models.AssistantEntry{
		Provider: decided.Provider, Model: decided.Model, Gateway: decided.Gateway, StopReason: models.ModelStopEnd,
		Decider: &models.AssistantDecider{By: decided.Decider.By},
	}
}

// messages are the Run's new messages for the next step: the inbox's,
// without those an earlier step already read (a journal resumed after a
// restart).
func (d *Driver) messages(runID string, read map[string]bool) []models.AgentRunIntervention {
	if d.Inbox == nil {
		return nil
	}
	var fresh []models.AgentRunIntervention
	for _, message := range d.Inbox.Read(runID) {
		if !read[message.ID] {
			read[message.ID] = true
			fresh = append(fresh, message)
		}
	}
	return fresh
}

// resume continues a journaled step. One whose calls were not all settled
// may have run them without keeping their results: those are recorded as
// interrupted, which the model is told, and the steps go on. Every
// journaled step is sent again (the host keeps each once).
func (d *Driver) resume(ctx context.Context, frame *Frame, local *session, step *Step) (EndReason, bool) {
	if !step.Complete() {
		step.Results = notRun(step, notRunInterrupted)
		if err := d.Journal.Save(ctx, frame.RunID, *step); err != nil {
			return EndFailed, true
		}
	}
	return d.settled(ctx, frame, local, step)
}

// finish runs a fresh step's calls when the remote may run all of them, or
// hands the step back before running any.
func (d *Driver) finish(ctx context.Context, frame *Frame, local *session, step *Step) (EndReason, bool) {
	if !step.Final() {
		step.Handback = !runsAll(frame, step)
		if !step.Handback {
			for _, call := range step.Assistant.ToolCalls {
				if ctx.Err() != nil {
					break
				}
				step.Results = append(step.Results, d.run(ctx, frame, call))
			}
			// Stopped between calls: the rest never ran.
			step.Results = notRun(step, notRunStopped)
		}
		if err := d.Journal.Save(ctx, frame.RunID, *step); err != nil {
			return EndFailed, true
		}
	}
	return d.settled(ctx, frame, local, step)
}

// settled records a settled step and says how the steps go on.
func (d *Driver) settled(ctx context.Context, frame *Frame, local *session, step *Step) (EndReason, bool) {
	if step.Handback {
		// A step the host cannot keep (a tool only the Run's binding knows)
		// is not sent: the host makes that model call again.
		if recordable(frame, step) {
			d.Recorder.Record(*step)
		}
		return EndHandback, true
	}
	d.Recorder.Record(*step)
	if step.Final() {
		return EndFinished, true
	}
	if ctx.Err() != nil {
		return EndStopped, true
	}
	if err := local.apply(ctx, step, d.now()); err != nil {
		return EndFailed, true
	}
	return "", false
}

// runsAll reports whether the remote runs every call of step itself.
func runsAll(frame *Frame, step *Step) bool {
	for _, call := range step.Assistant.ToolCalls {
		if !frame.RunsHere(call) {
			return false
		}
	}
	return true
}

// recordable reports whether the host can keep every call of a handed-back
// step open for itself.
func recordable(frame *Frame, step *Step) bool {
	for _, call := range step.Assistant.ToolCalls {
		if !frame.Recordable(call) {
			return false
		}
	}
	return true
}

// notRun completes step's results with why each remaining call has none.
func notRun(step *Step, why string) []CallResult {
	results := step.Results
	for _, call := range step.Assistant.ToolCalls[len(results):] {
		results = append(results, CallResult{ToolCallID: call.ID, Error: why, NotRun: true})
	}
	return results
}

// run runs one call with the input the host would give its action.
func (d *Driver) run(ctx context.Context, frame *Frame, call models.ModelToolCall) CallResult {
	result := CallResult{ToolCallID: call.ID}
	action := frame.Action(call.Name)
	input, err := modelstep.ParseGovernedToolInput(*action, call.Arguments, nil)
	if err != nil {
		result.Error = err.Error()
		return result
	}
	output, err := d.Calls.Run(ctx, frame.RunID, action.Action, action.ActionInput(input.Arguments))
	var notRun *NotRunError
	if errors.As(err, &notRun) {
		result.Error, result.NotRun = notRun.Reason, true
		return result
	}
	if err != nil {
		result.Error = err.Error()
		return result
	}
	if output == nil {
		output = map[string]interface{}{}
	}
	result.Output = output
	return result
}

func (d *Driver) now() time.Time {
	if d.Now != nil {
		return d.Now().UTC()
	}
	return time.Now().UTC()
}
