package remoteloop

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
	"github.com/axiom-studio/openseal/pkg/runtime/control"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep"
	"github.com/axiom-studio/openseal/pkg/runtime/steptiming"
	"github.com/axiom-studio/openseal/pkg/trace"
)

// Calls runs one governed action on the remote machine and returns its
// output as the host would store it, or the failure the model is shown. A
// *NotRunError says the remote's own policy did not run it.
type Calls interface {
	Run(ctx context.Context, runID string, action string, input map[string]interface{}) (map[string]interface{}, error)
}

// Journal keeps a lease's steps on the remote machine. A step is saved
// before anything else happens to it (right after its model call, again
// with its results), so a crash or a lost connection never repeats a model
// call: the Driver resumes from the journal. Steps are kept per lease, not
// per Run: a Run offered again numbers its next lease's steps from 0.
type Journal interface {
	// Steps are the lease's saved steps in index order.
	Steps(ctx context.Context, leaseID string) ([]Step, error)
	// Save stores step, replacing the one of the same index.
	Save(ctx context.Context, leaseID string, step Step) error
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
	// Listening, when set, keeps a model step with no tool calls from
	// ending the Run while the person may still be saying what they want
	// (a Run started on their first words): it waits until new words
	// reach the steps (more: the step is dropped and made again with
	// them) or the person finished (the step ends the Run). Its error
	// stops the steps.
	Listening func(ctx context.Context, frame *Frame) (more bool, err error)
	// Screen, when set, is the computer's screen as the steps began: the
	// first step's model call sees it right after the request, so the
	// model knows what is open without a step to look (Frame.StartScreen
	// keeps what the frame allows). A step made again on the person's
	// later words keeps it; a journaled first step keeps its own.
	Screen *Screen
	// Starts, when set, lets a call start while its step's model response
	// still streams (Stream): it reports whether the action may run with
	// input before the whole response is in, such as anything that can be
	// taken back. nil starts none early.
	Starts func(action string, input map[string]interface{}) bool
	// Admit, when set, holds the steps of a predicted frame (Speculation)
	// after the first step's model call until the host offers the Run, and
	// returns the host's frame, which the steps go on with. Nothing is
	// journaled, recorded or run before it returns; its error stops the
	// steps.
	Admit func(ctx context.Context) (*Frame, error)
	// Log, when set, takes a line per step with where its time went.
	Log io.Writer
	Now func() time.Time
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
	if trace.IDOf(ctx).Run == "" {
		ctx = trace.WithID(ctx, trace.ID{Run: frame.RunID})
	}
	local := newSession(frame)
	producer, err := d.producer(frame, local)
	if err != nil {
		return EndFailed, err
	}

	saved, err := d.Journal.Steps(ctx, frame.LeaseID)
	if err != nil {
		return EndFailed, err
	}
	index := 0
	read := map[string]bool{}
	for i := range saved {
		step := saved[i]
		if step.Index != index {
			return EndFailed, fmt.Errorf("journal of lease %s skips step %d", frame.LeaseID, index)
		}
		for _, message := range step.Steering {
			read[message.ID] = true
		}
		if err := local.observe(&step, d.now()); err != nil {
			return EndFailed, err
		}
		if err := local.steer(&step); err != nil {
			return EndFailed, err
		}
		if end, done := d.resume(ctx, frame, local, &step); done {
			return end, nil
		}
		index++
	}
	// heard are the messages a dropped step read: already in the local
	// session, they belong to the step made again in its place.
	var heard []models.AgentRunIntervention
	screen := frame.StartScreen(d.Screen)
	observed := false
	for ; ; index++ {
		if ctx.Err() != nil {
			return EndStopped, nil
		}
		step := Step{Index: index, Steering: d.messages(frame.RunID, read)}
		if index == 0 {
			step.Screen = screen
			if !observed {
				if err := local.observe(&step, d.now()); err != nil {
					return EndFailed, err
				}
				observed = true
			}
		}
		if err := local.steer(&step); err != nil {
			return EndFailed, err
		}
		step.Steering, heard = append(heard, step.Steering...), nil
		started := d.now()
		// Where the step's time goes, for its log line: the model call's
		// phases (llm), the computer's (capture, encode)
		// and the driver's own.
		timings := steptiming.New()
		timings.Observe(stepPhases(ctx, index))
		stepCtx := steptiming.With(ctx, timings)
		var stream *Stream
		if d.Admit == nil || index > 0 {
			// A predicted frame's first step runs nothing before the host
			// admits it, so none of its calls start while it streams.
			stream = d.stream(stepCtx, frame, &step)
		}
		out, err := producer.Produce(stream.with(stepCtx), local.input(index))
		ran, results, first, journalErr := stream.stop()
		if journalErr != nil {
			return EndFailed, journalErr
		}
		switch {
		case len(ran) > 0:
			// Calls ran while the response streamed: the step keeps them,
			// whatever became of the response.
			var assistant *models.AssistantEntry
			if err == nil {
				assistant = out.Assistant
			}
			var why string
			step.Assistant, step.Results, why = stream.settle(assistant, err, ran, results)
			d.logf("step %d: %d call(s) started %s before the response was in", index, len(ran), d.now().Sub(first).Round(time.Millisecond))
			if why != "" {
				d.logf("step %d: kept only the calls that ran: %s", index, why)
			}
		case err != nil:
			if ctx.Err() != nil {
				return EndStopped, nil
			}
			return EndFailed, err
		default:
			step.Assistant = *out.Assistant
		}
		made := d.now()
		trace.Emit(ctx, trace.Span{Name: "model.step", Start: started, Duration: made.Sub(started),
			Attrs: map[string]any{"index": index, "calls": len(step.Assistant.ToolCalls), "streamed_calls": len(ran)}})
		if step.Final() {
			more, err := d.listen(ctx, frame)
			if err != nil {
				if ctx.Err() != nil {
					return EndStopped, nil
				}
				return EndFailed, err
			}
			if more {
				d.logf("step %d: made before the person finished; made again with their new words", index)
				heard = step.Steering
				index--
				continue
			}
		}
		if d.Admit != nil && index == 0 {
			// A predicted frame's first step goes on only under the
			// host's frame, which the step's entries are made again on.
			admitting := time.Now()
			admitted, err := d.Admit(ctx)
			trace.Since(ctx, "admit", admitting, "ok", err == nil)
			if err != nil {
				if ctx.Err() != nil {
					return EndStopped, nil
				}
				return EndFailed, err
			}
			frame = admitted
			if local, producer, err = d.rebase(frame, &step); err != nil {
				return EndFailed, err
			}
			d.logf("step 0: admitted on lease %s, %s after its model call", frame.LeaseID, d.now().Sub(made).Round(time.Millisecond))
		}
		step.Assistant.Limits = nil
		saved := d.now()
		if err := d.Journal.Save(ctx, frame.LeaseID, step); err != nil {
			return EndFailed, err
		}
		timings.Add("journal", d.now().Sub(saved))
		end, done := d.finish(stepCtx, frame, local, &step)
		d.logStep(&step, started, made, timings)
		if done {
			return end, nil
		}
	}
}

// stepPhases writes each phase of step index as a span (trace.Phases)
// with the step's index.
func stepPhases(ctx context.Context, index int) func(string, time.Time, time.Duration) {
	if trace.SinkOf(ctx) == nil {
		return nil
	}
	return func(phase string, start time.Time, d time.Duration) {
		trace.Emit(ctx, trace.Span{Name: phase, Start: start, Duration: d, Attrs: map[string]any{"index": index}})
	}
}

// producer renders frame's steps from local, the remote's copy of its
// session.
func (d *Driver) producer(frame *Frame, local *session) (*modelstep.Producer, error) {
	producer, err := modelstep.NewProducer(d.Host, framePreparer{request: frame.Request}, local)
	if err != nil {
		return nil, err
	}
	producer.Media = modelstep.Media{ImageInput: func(context.Context, agentrun.StepInput, models.ModelStepRequest) bool { return frame.ImageInput }}
	producer.Now = d.now
	return producer, nil
}

// rebase starts the remote's session again from the host's frame, once it
// admitted a predicted one, with first's screen and messages, as the steps
// began: the frames have the same digests, so the next step renders what
// it would have, under the host's ids.
func (d *Driver) rebase(frame *Frame, first *Step) (*session, *modelstep.Producer, error) {
	if err := frame.Validate(); err != nil {
		return nil, nil, err
	}
	local := newSession(frame)
	if err := local.observe(first, d.now()); err != nil {
		return nil, nil, err
	}
	if err := local.steer(first); err != nil {
		return nil, nil, err
	}
	producer, err := d.producer(frame, local)
	return local, producer, err
}

// listen reports whether the person said more since a step with no tool
// calls was made, waiting while they may still be talking (Listening).
func (d *Driver) listen(ctx context.Context, frame *Frame) (bool, error) {
	if d.Listening == nil {
		return false, nil
	}
	started := d.now()
	more, err := d.Listening(ctx, frame)
	trace.Emit(ctx, trace.Span{Name: "listen", Start: started, Duration: d.now().Sub(started),
		Attrs: map[string]any{"reason": "step with no calls made while the person may be talking", "more": more}})
	if waited := d.now().Sub(started); waited >= 50*time.Millisecond {
		d.logf("listened %s for the person to finish (more words: %t)", waited.Round(time.Millisecond), more)
	}
	return more, err
}

// logStep logs where a step's time went: its model call and running its
// calls.
func (d *Driver) logStep(step *Step, started, made time.Time, timings *steptiming.Timings) {
	phases := timings.Fields()
	var detail strings.Builder
	for i := 0; i+1 < len(phases); i += 2 {
		fmt.Fprintf(&detail, " %v=%v", phases[i], phases[i+1])
	}
	d.logf("step %d: model %s, calls %s (%d) %s, total %s;%s", step.Index, made.Sub(started).Round(time.Millisecond),
		d.now().Sub(made).Round(time.Millisecond), len(step.Assistant.ToolCalls), callNames(step), d.now().Sub(started).Round(time.Millisecond), detail.String())
}

// callNames are the step's calls by tool, such as [computer_act].
func callNames(step *Step) string {
	names := make([]string, 0, len(step.Assistant.ToolCalls))
	for _, call := range step.Assistant.ToolCalls {
		names = append(names, call.Name)
	}
	return "[" + strings.Join(names, " ") + "]"
}

func (d *Driver) logf(format string, args ...interface{}) {
	if d.Log != nil {
		fmt.Fprintf(d.Log, "steps: "+format+"\n", args...)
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
		if err := d.Journal.Save(ctx, frame.LeaseID, *step); err != nil {
			return EndFailed, true
		}
	}
	return d.settled(ctx, frame, local, step)
}

// finish runs a fresh step's calls when the remote may run all of them, or
// hands the step back before running any. A step's finish call is not run:
// once the others have, it is left open for the host when they all
// succeeded (ending the Run's steps), or answered with why the Run goes on.
// A step without one whose call set done ends the Run's steps the same way
// once they all succeeded (Step.Done).
func (d *Driver) finish(ctx context.Context, frame *Frame, local *session, step *Step) (EndReason, bool) {
	if !step.Final() {
		finish := finishCall(step)
		// Calls that ran while the response streamed (Stream) already have
		// their results; such a step is the remote's.
		ran := len(step.Results)
		step.Handback = ran == 0 && (finish == -2 || !runsAll(frame, step, finish))
		if !step.Handback {
			for i, call := range step.Assistant.ToolCalls {
				if i < ran {
					continue
				}
				if ctx.Err() != nil {
					break
				}
				if i == finish {
					step.Results = append(step.Results, CallResult{ToolCallID: call.ID, Open: true})
					continue
				}
				ran := d.now()
				step.Results = append(step.Results, d.run(ctx, frame, call))
				steptiming.From(ctx).Add("call", d.now().Sub(ran))
			}
			// Stopped between calls: the rest never ran.
			step.Results = notRun(step, notRunStopped)
			if finish >= 0 && step.Results[finish].Open {
				if why := d.goesOn(ctx, frame, step, finish); why != "" {
					step.Results[finish] = CallResult{ToolCallID: step.Results[finish].ToolCallID, Error: why, NotRun: true}
				}
			}
			// A call that set done ends the Run as a finish beside it
			// would; a failure is left for the next step to read.
			step.Done = finish == -1 && ctx.Err() == nil && marksDone(step) && d.goesOn(ctx, frame, step, -1) == ""
		}
		if err := d.Journal.Save(ctx, frame.LeaseID, *step); err != nil {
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
	if step.Final() || step.Finishes() || step.Done {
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

// runsAll reports whether the remote runs every call of step itself, but
// for its finish call (index finish), which the host settles.
func runsAll(frame *Frame, step *Step, finish int) bool {
	for i, call := range step.Assistant.ToolCalls {
		if i == finish && frame.Recordable(call) {
			continue
		}
		if !frame.RunsHere(call) {
			return false
		}
	}
	return true
}

// goesOn says why a step's finish call (index finish; -1: a call that set
// done) does not end the Run's steps once the other calls ran: the host's
// own rule (control.FinishBlocker) on the step as the host will record it,
// or the person having said more meanwhile (Listening). "" ends them.
func (d *Driver) goesOn(ctx context.Context, frame *Frame, step *Step, finish int) string {
	stepID := frame.StepIDAt(frame.FirstStep + int64(step.Index))
	rec, err := record(ctx, frame, step, stepID, frame.Path.Session.ID, d.now())
	if err != nil {
		return "The run did not end: " + err.Error() + "."
	}
	finishID := ""
	if finish >= 0 {
		finishID = models.SessionEntryID(frame.Path.Session.ID, models.ToolEntryKey(stepID, step.Assistant.ToolCalls[finish].ID))
	}
	if reason, _ := control.FinishBlocker(rec.tools, finishID); reason != "" {
		return "The run did not end: " + reason + " Read the results and go on."
	}
	more, err := d.listen(ctx, frame)
	if err != nil || more {
		return "The run did not end: the person said more. Read it and go on."
	}
	return ""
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
		// Refused as the host refuses it: the model reads why and calls
		// again; nothing ran.
		result.Error, result.NotRun = err.Error(), true
		return result
	}
	started := time.Now()
	output, err := d.Calls.Run(ctx, frame.RunID, action.Action, action.ActionInput(input.Arguments))
	trace.Since(ctx, "tool", started, "action", action.Action, "ok", err == nil)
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
