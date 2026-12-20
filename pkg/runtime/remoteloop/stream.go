package remoteloop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep"
)

// Stream runs a step's calls while the step's model response still
// streams (Driver.Starts): each call whose arguments are complete starts at
// once, in call order, when the remote runs it itself and Starts lets it
// go before the whole response is in. A call that may not start early
// stops the ones after it too; they run once the response is in, as every
// call did before.
//
// What ran is never run again. Each call is journaled before it runs, so a
// crash after it is resumed as interrupted. A response that restarts (a
// provider retry) or fails after a call ran ends the step's model call;
// the step is recorded with the calls that ran and their results, and the
// next model call reads them.
//
// The step host passes it to the model call as its preview (StreamOf): its
// methods are the provider layer's Preview (llm.Preview, llm.StepAnswerer).
type Stream struct {
	driver *Driver
	ctx    context.Context
	frame  *Frame
	base   Step

	mu      sync.Mutex
	api     models.ModelStepProvider
	model   string
	queued  []models.ModelToolCall
	results []CallResult
	sealed  bool
	working bool
	idle    *sync.Cond
	err     error
	first   time.Time
}

// ErrRestartedAfterActing ends a step's model call whose response restarts
// after a call of it already ran on the remote.
var ErrRestartedAfterActing = errors.New("the model response restarted after a call of it already ran")

type streamKey struct{}

// StreamOf is the Stream of the step whose model call ctx carries, nil when
// its calls wait for the whole response.
func StreamOf(ctx context.Context) *Stream {
	stream, _ := ctx.Value(streamKey{}).(*Stream)
	return stream
}

// stream is a Stream for step, run with ctx; nil when the driver starts no
// call early.
func (d *Driver) stream(ctx context.Context, frame *Frame, step *Step) *Stream {
	if d.Starts == nil {
		return nil
	}
	s := &Stream{driver: d, ctx: ctx, frame: frame, base: Step{Index: step.Index, Steering: step.Steering, Screen: step.Screen}}
	s.idle = sync.NewCond(&s.mu)
	return s
}

// with is ctx carrying s for the step host.
func (s *Stream) with(ctx context.Context) context.Context {
	if s == nil {
		return ctx
	}
	return context.WithValue(ctx, streamKey{}, s)
}

// Answering takes the API and model that answer the step: the assistant
// entry of calls that ran from a response that then failed names them.
func (s *Stream) Answering(api models.ModelStepProvider, model string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.api, s.model = api, model
}

func (s *Stream) Thinking(context.Context) {}

func (s *Stream) Text(context.Context, string) error { return nil }

// ToolCalls takes the calls streamed so far and starts the next ones that
// are complete and may start. It never blocks the stream.
func (s *Stream) ToolCalls(_ context.Context, calls []models.ModelToolCall) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sealed {
		return nil
	}
	for i, call := range s.queued {
		if i >= len(calls) || calls[i].ID != call.ID {
			// Not the response the queued calls came from.
			s.sealed = true
			return nil
		}
	}
	added := false
	// A call still streaming may show arguments that parse ("{}") before
	// its real ones arrive. Its arguments are in for certain once the
	// provider marks it Complete, or, where the provider marks no call
	// (Chat Completions), once another call follows it; such a last call
	// waits for the whole response.
	for i := len(s.queued); i < len(calls); i++ {
		call := calls[i]
		if !(call.Complete || i < len(calls)-1) || !s.startsEarly(call) {
			break
		}
		call.Arguments = append(json.RawMessage(nil), call.Arguments...)
		s.queued = append(s.queued, call)
		added = true
	}
	if added && !s.working {
		s.working = true
		go s.work()
	}
	return nil
}

// Restart ends the model call when a call already ran: the retry would
// answer again what the person already saw happen.
func (s *Stream) Restart(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sealed = true
	if len(s.queued) == 0 {
		s.sealed = false
		return nil
	}
	return ErrRestartedAfterActing
}

// startsEarly reports whether call may start before the response is in:
// its arguments are complete, the remote runs it itself (no finish, no
// call for the host) and Driver.Starts lets it.
func (s *Stream) startsEarly(call models.ModelToolCall) bool {
	if call.ID == "" || call.Name == "" || call.ArgumentsError != "" || !completeArguments(call.Arguments) {
		return false
	}
	if call.Name == string(models.ControlToolFinish) || !s.frame.RunsHere(call) {
		return false
	}
	action := s.frame.Action(call.Name)
	input, err := modelstep.ParseGovernedToolInput(*action, call.Arguments, nil)
	if err != nil {
		return false
	}
	return s.driver.Starts(action.Action, action.ActionInput(input.Arguments))
}

// completeArguments reports whether streamed arguments are a whole JSON
// object: nothing but whitespace may follow its closing brace.
func completeArguments(arguments json.RawMessage) bool {
	trimmed := bytes.TrimSpace(arguments)
	return len(trimmed) > 1 && trimmed[0] == '{' && json.Valid(trimmed)
}

// work runs the queued calls in order until none is left or the stream is
// sealed, journaling each before it runs.
func (s *Stream) work() {
	for {
		s.mu.Lock()
		next := len(s.results)
		if s.sealed || next >= len(s.queued) || s.err != nil {
			s.queued = s.queued[:next]
			s.working = false
			s.idle.Broadcast()
			s.mu.Unlock()
			return
		}
		call := s.queued[next]
		step := s.journaled(next)
		if s.first.IsZero() {
			s.first = s.driver.now()
		}
		s.mu.Unlock()

		if err := s.driver.Journal.Save(s.ctx, s.frame.LeaseID, step); err != nil {
			s.mu.Lock()
			s.err = err
			s.mu.Unlock()
			continue
		}
		result := s.driver.run(s.ctx, s.frame, call)
		s.mu.Lock()
		s.results = append(s.results, result)
		s.mu.Unlock()
	}
}

// journaled is the step as the journal keeps it while call index runs:
// the calls up to it and the results before it. Resumed from there, the
// call that has no result is interrupted.
func (s *Stream) journaled(index int) Step {
	step := s.base
	step.Assistant = models.AssistantEntry{Provider: s.api, Model: s.model, StopReason: models.ModelStopToolCalls,
		ToolCalls: append([]models.ModelToolCall(nil), s.queued[:index+1]...)}
	step.Results = append([]CallResult(nil), s.results...)
	return step
}

// stop seals the stream once its response is in (or failed) and waits for
// the running call: the calls that ran and their results, in order, and
// when the first of them started.
func (s *Stream) stop() ([]models.ModelToolCall, []CallResult, time.Time, error) {
	if s == nil {
		return nil, nil, time.Time{}, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sealed = true
	for s.working {
		s.idle.Wait()
	}
	return s.queued, s.results, s.first, s.err
}

// settle is the step's assistant entry and the results of its first calls
// once a response is in (out) or failed (failure), given the calls that
// already ran. The response's own entry is kept when it is the one they
// came from and the remote runs the rest of its calls itself (a step that
// ran something is never handed back). Otherwise the step is the calls
// that ran, as the answering model made them.
func (s *Stream) settle(out *models.AssistantEntry, failure error, ran []models.ModelToolCall, results []CallResult) (models.AssistantEntry, []CallResult, string) {
	if failure == nil && out != nil && s.continues(out, ran) {
		return *out, results, ""
	}
	why := "the response then failed"
	assistant := models.AssistantEntry{Provider: s.api, Model: s.model, StopReason: models.ModelStopToolCalls}
	switch {
	case errors.Is(failure, ErrRestartedAfterActing):
		why = "the response then restarted"
	case failure == nil && out != nil:
		why = "the rest of the response is not the remote's to run"
		assistant.Provider, assistant.Model, assistant.Usage = out.Provider, out.Model, out.Usage
	}
	assistant.ToolCalls = append([]models.ModelToolCall(nil), ran...)
	return assistant, results, why
}

// continues reports whether out is the response the calls that ran came
// from, with the same arguments, and the remote runs the rest of its calls
// itself but for one finish.
func (s *Stream) continues(out *models.AssistantEntry, ran []models.ModelToolCall) bool {
	if len(out.ToolCalls) < len(ran) {
		return false
	}
	for i, call := range ran {
		got := out.ToolCalls[i]
		if got.ID != call.ID || got.Name != call.Name || got.ArgumentsError != "" || !sameJSON(got.Arguments, call.Arguments) {
			return false
		}
	}
	step := Step{Assistant: *out}
	finish := finishCall(&step)
	if finish == -2 {
		return false
	}
	for i, call := range out.ToolCalls[len(ran):] {
		if len(ran)+i != finish && !s.frame.RunsHere(call) {
			return false
		}
	}
	return true
}

// sameJSON reports whether a and b are the same JSON text but for
// whitespace.
func sameJSON(a, b json.RawMessage) bool {
	var compactA, compactB bytes.Buffer
	if json.Compact(&compactA, a) != nil || json.Compact(&compactB, b) != nil {
		return bytes.Equal(a, b)
	}
	return bytes.Equal(compactA.Bytes(), compactB.Bytes())
}
