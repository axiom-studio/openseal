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
// output as the host would store it, or the failure the model is shown.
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

// Driver runs a Run's steps on the remote machine.
type Driver struct {
	// Host makes the model calls: the provider client, the same one the
	// host's steps use.
	Host     agentrun.StepHost
	Calls    Calls
	Journal  Journal
	Recorder Recorder
	Now      func() time.Time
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

// Run runs the frame's steps until one ends the Run, a call is the host's,
// the step limit, ctx ending (EndStopped) or a failure (EndFailed with the
// error). Steps already in the journal are not run again.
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
	for i := range saved {
		step := saved[i]
		if step.Index != index {
			return EndFailed, fmt.Errorf("journal of run %s skips step %d", frame.RunID, index)
		}
		if end, done := d.resume(ctx, frame, local, &step); done {
			return end, nil
		}
		index++
	}
	for ; ; index++ {
		if ctx.Err() != nil {
			return EndStopped, nil
		}
		if frame.MaxSteps > 0 && index >= frame.MaxSteps {
			return EndHandback, nil
		}
		out, err := producer.Produce(ctx, local.input(index))
		if err != nil {
			if ctx.Err() != nil {
				return EndStopped, nil
			}
			return EndFailed, err
		}
		step := Step{Index: index, Assistant: *out.Assistant}
		step.Assistant.Limits = nil
		if err := d.Journal.Save(ctx, frame.RunID, step); err != nil {
			return EndFailed, err
		}
		if end, done := d.finish(ctx, frame, local, &step); done {
			return end, nil
		}
	}
}

// resume continues a journaled step: a complete one is applied and sent
// again (the host takes each index once), an incomplete one is handed back,
// since its calls may have run without their results being saved.
func (d *Driver) resume(ctx context.Context, frame *Frame, local *session, step *Step) (EndReason, bool) {
	if !step.Complete() {
		step.Results, step.Handback = nil, true
		if err := d.Journal.Save(ctx, frame.RunID, *step); err != nil {
			return EndFailed, true
		}
	}
	d.Recorder.Record(*step)
	switch {
	case step.Final():
		return EndFinished, true
	case step.Handback:
		return EndHandback, true
	}
	if err := local.apply(step, d.now()); err != nil {
		return EndFailed, true
	}
	return "", false
}

// finish runs a fresh step's calls, saves and records it.
func (d *Driver) finish(ctx context.Context, frame *Frame, local *session, step *Step) (EndReason, bool) {
	if step.Final() {
		d.Recorder.Record(*step)
		return EndFinished, true
	}
	for _, call := range step.Assistant.ToolCalls {
		if !runsHere(frame, call) {
			step.Handback = true
			break
		}
	}
	if !step.Handback {
		for _, call := range step.Assistant.ToolCalls {
			if ctx.Err() != nil {
				break
			}
			step.Results = append(step.Results, d.run(ctx, frame, call))
		}
		if !step.Complete() {
			// Stopped between calls: the host decides about the rest.
			step.Results, step.Handback = nil, true
		}
	}
	if err := d.Journal.Save(ctx, frame.RunID, *step); err != nil {
		return EndFailed, true
	}
	d.Recorder.Record(*step)
	if step.Handback {
		if ctx.Err() != nil {
			return EndStopped, true
		}
		return EndHandback, true
	}
	if err := local.apply(step, d.now()); err != nil {
		return EndFailed, true
	}
	return "", false
}

// runsHere reports whether the remote runs call itself: a tool the frame
// lets it run, with arguments its action takes. Anything else, including
// arguments the host would refuse, is the host's.
func runsHere(frame *Frame, call models.ModelToolCall) bool {
	action := frame.Action(call.Name)
	if action == nil || call.ArgumentsError != "" || len(call.Arguments) > models.MaxToolArgumentsBytes {
		return false
	}
	_, err := modelstep.ParseGovernedToolInput(*action, call.Arguments, nil)
	return err == nil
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
	if err != nil {
		result.Error = err.Error()
		return result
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
