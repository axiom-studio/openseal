package remoteloop

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep/modelsteptest"
)

// streamingHost answers each model call with reply, which streams through
// the call's Stream as a provider adapter does.
type streamingHost struct {
	requests []models.ModelStepRequest
	reply    func(ctx context.Context, n int, stream *Stream, req models.ModelStepRequest) (models.ModelStepResult, error)
}

func (h *streamingHost) ExecuteModelStep(ctx context.Context, req models.ModelStepRequest) (models.ModelStepResult, error) {
	h.requests = append(h.requests, req)
	stream := StreamOf(ctx)
	if stream != nil {
		stream.Answering(models.ModelStepProviderResponses, "streaming-model")
	}
	return h.reply(ctx, len(h.requests), stream, req)
}

func (h *streamingHost) ExecuteHostTool(context.Context, models.HostToolRequest) (models.HostToolResult, error) {
	return models.HostToolResult{}, models.ErrHostToolUnsupported
}

// signalCalls runs every call, says so on ran and checks that the call was
// journaled before it ran.
type signalCalls struct {
	journal *memoryJournal
	ran     chan string
	mu      sync.Mutex
	actions []string
	unsaved []string
}

func newSignalCalls(journal *memoryJournal) *signalCalls {
	return &signalCalls{journal: journal, ran: make(chan string, 8)}
}

func (c *signalCalls) Run(_ context.Context, _ string, action string, input map[string]interface{}) (map[string]interface{}, error) {
	c.mu.Lock()
	c.actions = append(c.actions, action)
	steps := c.journal.steps["lease-1"]
	if len(steps) == 0 || len(steps[len(steps)-1].Assistant.ToolCalls) == 0 {
		c.unsaved = append(c.unsaved, action)
	}
	c.mu.Unlock()
	c.ran <- action
	return map[string]interface{}{"ok": true, "keys": input["keys"]}, nil
}

func (c *signalCalls) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.actions)
}

func (c *signalCalls) waitRan(t *testing.T) {
	t.Helper()
	select {
	case <-c.ran:
	case <-time.After(5 * time.Second):
		t.Fatal("the complete call did not start while the response streamed")
	}
}

func finishCallOf(id string) models.ModelToolCall {
	return models.ModelToolCall{ID: id, Name: string(models.ControlToolFinish), Arguments: json.RawMessage(`{}`)}
}

func streamDriver(host *streamingHost, calls *signalCalls, starts func(string, map[string]interface{}) bool) (*Driver, *memoryRecorder) {
	recorder := &memoryRecorder{}
	return &Driver{Host: host, Calls: calls, Journal: calls.journal, Recorder: recorder, Starts: starts}, recorder
}

func startsAll(string, map[string]interface{}) bool { return true }

// A call whose arguments are complete runs while the rest of the response
// still streams, journaled first, and is not run again once the response
// is in.
func TestStreamStartsACompleteCallBeforeTheResponseIsIn(t *testing.T) {
	frame := testFrame()
	journal := &memoryJournal{}
	calls := newSignalCalls(journal)
	host := &streamingHost{reply: func(ctx context.Context, n int, stream *Stream, req models.ModelStepRequest) (models.ModelStepResult, error) {
		if n > 1 {
			return modelsteptest.StepResult(req, ""), nil
		}
		partial := models.ModelToolCall{ID: "k1", Name: "computer_key", Arguments: json.RawMessage(`{"keys":"ctr`)}
		_ = stream.ToolCalls(ctx, []models.ModelToolCall{partial})
		if calls.count() != 0 {
			t.Fatal("a call ran before its arguments were complete")
		}
		// Still the last call: "{}"-like arguments may not be its real ones.
		_ = stream.ToolCalls(ctx, []models.ModelToolCall{keyCall("k1")})
		if calls.count() != 0 {
			t.Fatal("the last call ran before another call followed it")
		}
		_ = stream.ToolCalls(ctx, []models.ModelToolCall{keyCall("k1"), {ID: "f1", Name: string(models.ControlToolFinish), Arguments: json.RawMessage(`{`)}})
		calls.waitRan(t)
		return modelsteptest.StepResult(req, "", keyCall("k1"), finishCallOf("f1")), nil
	}}
	driver, recorder := streamDriver(host, calls, startsAll)
	end, err := driver.Run(context.Background(), frame)
	if err != nil {
		t.Fatal(err)
	}
	if end != EndFinished || calls.count() != 1 || len(host.requests) != 1 {
		t.Fatalf("end %q, ran %d, model calls %d; want the key once and the finish ending the run", end, calls.count(), len(host.requests))
	}
	if len(calls.unsaved) != 0 {
		t.Fatalf("%v ran before the journal had it", calls.unsaved)
	}
	step := recorder.steps[0]
	if len(step.Results) != 2 || step.Results[0].Output == nil || !step.Results[1].Open || step.Assistant.Model != "test-model" {
		t.Fatalf("recorded %+v; want the response's own entry, the key's result and the finish open", step)
	}
	if err := CheckSteps(frame, recorder.steps); err != nil {
		t.Fatalf("the host refuses the steps: %v", err)
	}
}

// The last call starts while the response still streams once the provider
// marks its arguments Complete, but not on arguments that merely parse
// ("{}" before the real ones), and it is not run again once the response
// is in.
func TestStreamStartsTheLastCallOnceItIsComplete(t *testing.T) {
	journal := &memoryJournal{}
	calls := newSignalCalls(journal)
	host := &streamingHost{reply: func(ctx context.Context, n int, stream *Stream, req models.ModelStepRequest) (models.ModelStepResult, error) {
		if n > 1 {
			return modelsteptest.StepResult(req, ""), nil
		}
		_ = stream.ToolCalls(ctx, []models.ModelToolCall{{ID: "k1", Name: "computer_key", Arguments: json.RawMessage(`{}`)}})
		_ = stream.ToolCalls(ctx, []models.ModelToolCall{keyCall("k1")})
		time.Sleep(20 * time.Millisecond)
		if calls.count() != 0 {
			t.Fatal("the last call ran before the provider marked it complete")
		}
		complete := keyCall("k1")
		complete.Complete = true
		_ = stream.ToolCalls(ctx, []models.ModelToolCall{complete})
		calls.waitRan(t)
		return modelsteptest.StepResult(req, "", keyCall("k1")), nil
	}}
	driver, _ := streamDriver(host, calls, startsAll)
	if _, err := driver.Run(context.Background(), testFrame()); err != nil {
		t.Fatal(err)
	}
	if calls.count() != 1 || len(calls.unsaved) != 0 || len(host.requests) != 2 {
		t.Fatalf("ran %d (unjournaled %v), model calls %d; want the key once, journaled, then the next model call", calls.count(), calls.unsaved, len(host.requests))
	}
}

// A call Starts holds back (one that can't be taken back) waits for the
// whole response, as do the calls after it, even when complete.
func TestStreamLeavesAHeldCallForTheWholeResponse(t *testing.T) {
	journal := &memoryJournal{}
	calls := newSignalCalls(journal)
	host := &streamingHost{reply: func(ctx context.Context, n int, stream *Stream, req models.ModelStepRequest) (models.ModelStepResult, error) {
		if n > 1 {
			return modelsteptest.StepResult(req, ""), nil
		}
		held := models.ModelToolCall{ID: "k1", Name: "computer_key", Arguments: json.RawMessage(`{"keys":"enter"}`), Complete: true}
		after := keyCall("k2")
		after.Complete = true
		_ = stream.ToolCalls(ctx, []models.ModelToolCall{held, after})
		time.Sleep(20 * time.Millisecond)
		if calls.count() != 0 {
			t.Fatal("a held call, or one after it, ran before the response was in")
		}
		return modelsteptest.StepResult(req, "", held, keyCall("k2")), nil
	}}
	driver, _ := streamDriver(host, calls, func(_ string, input map[string]interface{}) bool { return input["keys"] != "enter" })
	if _, err := driver.Run(context.Background(), testFrame()); err != nil {
		t.Fatal(err)
	}
	if calls.count() != 2 {
		t.Fatalf("ran %d calls; want both once the response was in", calls.count())
	}
}

// A response that restarts or fails after a call ran keeps that call and
// its result as the step; the next model call reads them and nothing runs
// twice.
func TestStreamNeverRunsACallAgainAfterTheResponseRestartsOrFails(t *testing.T) {
	for name, fail := range map[string]func(ctx context.Context, stream *Stream) error{
		"restart": func(ctx context.Context, stream *Stream) error { return stream.Restart(ctx) },
		"failure": func(context.Context, *Stream) error { return errors.New("provider stream broke") },
	} {
		t.Run(name, func(t *testing.T) {
			frame := testFrame()
			journal := &memoryJournal{}
			calls := newSignalCalls(journal)
			host := &streamingHost{reply: func(ctx context.Context, n int, stream *Stream, req models.ModelStepRequest) (models.ModelStepResult, error) {
				if n > 1 {
					return modelsteptest.StepResult(req, ""), nil
				}
				_ = stream.ToolCalls(ctx, []models.ModelToolCall{keyCall("k1"), {ID: "k2", Name: "computer_key", Arguments: json.RawMessage(`{`)}})
				calls.waitRan(t)
				return models.ModelStepResult{}, fail(ctx, stream)
			}}
			driver, recorder := streamDriver(host, calls, startsAll)
			end, err := driver.Run(context.Background(), frame)
			if err != nil {
				t.Fatal(err)
			}
			if end != EndFinished || calls.count() != 1 || len(host.requests) != 2 {
				t.Fatalf("end %q, ran %d, model calls %d; want the key once and one more model call", end, calls.count(), len(host.requests))
			}
			step := recorder.steps[0]
			if len(step.Assistant.ToolCalls) != 1 || step.Assistant.Provider != models.ModelStepProviderResponses ||
				step.Assistant.Model != "streaming-model" || len(step.Results) != 1 || step.Results[0].Output == nil {
				t.Fatalf("recorded %+v; want the key that ran under the answering model, with its result", step)
			}
			if err := CheckSteps(frame, recorder.steps); err != nil {
				t.Fatalf("the host refuses the steps: %v", err)
			}
			if got := len(host.requests[1].Entries); got != 3 {
				t.Fatalf("the next request renders %d entries; want the message, the key and its result", got)
			}
		})
	}
}

// A response whose later call is the host's can't be handed back once a
// call of it ran: the step keeps the calls that ran and the model goes on.
func TestStreamKeepsOnlyWhatRanWhenTheRestIsTheHosts(t *testing.T) {
	frame := testFrame()
	journal := &memoryJournal{}
	calls := newSignalCalls(journal)
	host := &streamingHost{reply: func(ctx context.Context, n int, stream *Stream, req models.ModelStepRequest) (models.ModelStepResult, error) {
		if n > 1 {
			return modelsteptest.StepResult(req, ""), nil
		}
		hosts := models.ModelToolCall{ID: "r1", Name: "run_command", Arguments: json.RawMessage(`{"command":"ls"}`)}
		_ = stream.ToolCalls(ctx, []models.ModelToolCall{keyCall("k1"), hosts})
		calls.waitRan(t)
		return modelsteptest.StepResult(req, "", keyCall("k1"), hosts), nil
	}}
	driver, recorder := streamDriver(host, calls, startsAll)
	end, err := driver.Run(context.Background(), frame)
	if err != nil {
		t.Fatal(err)
	}
	if end != EndFinished || calls.count() != 1 || len(host.requests) != 2 {
		t.Fatalf("end %q, ran %d, model calls %d; want the key alone and the model asked again", end, calls.count(), len(host.requests))
	}
	step := recorder.steps[0]
	if step.Handback || len(step.Assistant.ToolCalls) != 1 || step.Assistant.Model != "test-model" {
		t.Fatalf("recorded %+v; want only the key that ran", step)
	}
	if err := CheckSteps(frame, recorder.steps); err != nil {
		t.Fatalf("the host refuses the steps: %v", err)
	}
}

// A crash while an early call runs resumes it as interrupted: the journal
// had it before it ran, so the model call is not made again for it.
func TestStreamJournalsACallBeforeItRuns(t *testing.T) {
	journal := &memoryJournal{}
	calls := newSignalCalls(journal)
	ctx, cancel := context.WithCancel(context.Background())
	host := &streamingHost{reply: func(c context.Context, _ int, stream *Stream, req models.ModelStepRequest) (models.ModelStepResult, error) {
		_ = stream.ToolCalls(c, []models.ModelToolCall{keyCall("k1"), {ID: "k2", Name: "computer_key", Arguments: json.RawMessage(`{`)}})
		calls.waitRan(t)
		cancel()
		return models.ModelStepResult{}, c.Err()
	}}
	driver, _ := streamDriver(host, calls, startsAll)
	if _, err := driver.Run(ctx, testFrame()); err != nil {
		t.Fatal(err)
	}
	saved := journal.steps["lease-1"]
	if len(saved) != 1 || len(saved[0].Assistant.ToolCalls) != 1 || saved[0].Assistant.ToolCalls[0].ID != "k1" {
		t.Fatalf("journal %+v; want the step with the key that ran", saved)
	}
}
