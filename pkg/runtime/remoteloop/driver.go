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
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep"
	"github.com/axiom-studio/openseal/pkg/runtime/steptiming"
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
// app. It is asked once, at the first step, with the words of the request
// (the trigger and any message read with it), while the first step's
// model call runs: when it opens the step, that model call is cancelled
// and its output dropped, so nothing is done twice, and the model's next
// step sees what the opener did.
type Opener interface {
	// Open is the first step's call, nil when the model makes the step.
	Open(ctx context.Context, frame *Frame, request string) *Opening
	// Settled tells the opener whether its step's call ran without a
	// failure.
	Settled(opening *Opening, ranWell bool)
}

// Opening is a first step a decider made.
type Opening struct {
	// Assistant has one tool call and Decider set (models.AssistantDecider).
	Assistant models.AssistantEntry
	// Finish says the call is all the request asks for: when it ran
	// without a failure and no new message arrived, the Run ends after it
	// with an empty final step, decided too, and no model step.
	Finish bool
	// Request is the words it was decided on.
	Request string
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
	// Listening, when set, keeps a model step with no tool calls from
	// ending the Run while the person may still be saying what they want
	// (a Run started on their first words): it waits until new words
	// reach the steps (more: the step is dropped and made again with
	// them) or the person finished (the step ends the Run). Its error
	// stops the steps.
	Listening func(ctx context.Context, frame *Frame) (more bool, err error)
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
	// heard are the messages a dropped step read: already in the local
	// session, they belong to the step made again in its place.
	var heard []models.AgentRunIntervention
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
		step.Steering, heard = append(heard, step.Steering...), nil
		var opening *Opening
		started := d.now()
		// Where the step's time goes, for its log line: the model call's
		// phases (llm), the computer's (capture, encode, ocr, read_screen)
		// and the driver's own.
		timings := steptiming.New()
		stepCtx := steptiming.With(ctx, timings)
		var out agentrun.StepOutput
		var err error
		switch {
		case finishing != nil && len(step.Steering) == 0:
			step.Assistant = *finishing
		case index == 0 && d.Opener != nil:
			opening, out, err = d.first(stepCtx, frame, local, producer)
		default:
			out, err = producer.Produce(stepCtx, local.input(index))
		}
		finishing = nil
		if err != nil {
			if ctx.Err() != nil {
				return EndStopped, nil
			}
			return EndFailed, err
		}
		switch {
		case opening != nil:
			step.Assistant = opening.Assistant
		case step.Assistant.Decider == nil:
			step.Assistant = *out.Assistant
		}
		decided := d.now()
		if step.Final() && step.Assistant.Decider == nil {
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
		step.Assistant.Limits = nil
		saved := d.now()
		if err := d.Journal.Save(ctx, frame.RunID, step); err != nil {
			return EndFailed, err
		}
		timings.Add("journal", d.now().Sub(saved))
		end, done := d.finish(stepCtx, frame, local, &step)
		d.logStep(&step, started, decided, timings)
		if done {
			return end, nil
		}
		if opening != nil {
			d.Opener.Settled(opening, ranWell(&step))
			if opening.Finish && ranWell(&step) {
				finishing = finalAfter(opening.Assistant)
			}
		}
	}
}

// listen reports whether the person said more since a step with no tool
// calls was made, waiting while they may still be talking (Listening).
func (d *Driver) listen(ctx context.Context, frame *Frame) (bool, error) {
	if d.Listening == nil {
		return false, nil
	}
	started := d.now()
	more, err := d.Listening(ctx, frame)
	if waited := d.now().Sub(started); waited >= 50*time.Millisecond {
		d.logf("listened %s for the person to finish (more words: %t)", waited.Round(time.Millisecond), more)
	}
	return more, err
}

// first makes the first step: the model call and the Opener at the same
// time, and whichever has the step first makes it. The Opener's step
// cancels the model call and drops its output (it never saw the opener's
// call), and the next step is the model's; a model step that comes first
// cancels the Opener. An Opener that passes leaves the step to the model.
func (d *Driver) first(ctx context.Context, frame *Frame, local *session, producer *modelstep.Producer) (*Opening, agentrun.StepOutput, error) {
	type produced struct {
		out agentrun.StepOutput
		err error
	}
	modelCtx, cancelModel := context.WithCancel(ctx)
	defer cancelModel()
	openCtx, cancelOpen := context.WithCancel(ctx)
	defer cancelOpen()
	model := make(chan produced, 1)
	opened := make(chan *Opening, 1)
	input, request := local.input(0), local.request()
	go func() {
		out, err := producer.Produce(modelCtx, input)
		model <- produced{out, err}
	}()
	go func() {
		opening := d.Opener.Open(openCtx, frame, request)
		if opening != nil && (opening.Assistant.Decider == nil || len(opening.Assistant.ToolCalls) != 1 || !frame.RunsHere(opening.Assistant.ToolCalls[0])) {
			opening = nil
		}
		opened <- opening
	}()
	started := d.now()
	select {
	case got := <-model:
		cancelOpen()
		<-opened
		d.logf("step 0: the model made it in %s, before the decider", d.now().Sub(started).Round(time.Millisecond))
		return nil, got.out, got.err
	case opening := <-opened:
		if opening == nil {
			got := <-model
			return nil, got.out, got.err
		}
		cancelModel()
		<-model
		d.logf("step 0: the decider took it (%s) after %s; the model call was dropped", opening.Assistant.Decider.By, d.now().Sub(started).Round(time.Millisecond))
		return opening, agentrun.StepOutput{}, nil
	}
}

// logStep logs where a step's time went: making it (model call or
// decision) and running its calls.
func (d *Driver) logStep(step *Step, started, decided time.Time, timings *steptiming.Timings) {
	by := "model"
	if step.Assistant.Decider != nil {
		by = "decider:" + step.Assistant.Decider.By
	}
	phases := timings.Fields()
	var detail strings.Builder
	for i := 0; i+1 < len(phases); i += 2 {
		fmt.Fprintf(&detail, " %v=%v", phases[i], phases[i+1])
	}
	d.logf("step %d: %s %s, calls %s (%d) %s, total %s;%s", step.Index, by, decided.Sub(started).Round(time.Millisecond),
		d.now().Sub(decided).Round(time.Millisecond), len(step.Assistant.ToolCalls), callNames(step), d.now().Sub(started).Round(time.Millisecond), detail.String())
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
				ran := d.now()
				step.Results = append(step.Results, d.run(ctx, frame, call))
				steptiming.From(ctx).Add("call", d.now().Sub(ran))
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
		// Refused as the host refuses it: the model reads why and calls
		// again; nothing ran.
		result.Error, result.NotRun = err.Error(), true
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
