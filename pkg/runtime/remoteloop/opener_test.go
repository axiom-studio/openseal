package remoteloop

import (
	"context"
	"strings"
	"testing"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep/modelsteptest"
)

type fixedOpener struct {
	opening *Opening
	asked   []string
	settled []bool
}

func (o *fixedOpener) Settled(_ *Opening, ranWell bool) { o.settled = append(o.settled, ranWell) }

func (o *fixedOpener) Open(_ context.Context, _ *Frame, request string) *Opening {
	o.asked = append(o.asked, request)
	return o.opening
}

// slowFirstHost answers its first model call only when that call is
// cancelled, so the opener always has the first step first.
type slowFirstHost struct {
	*modelsteptest.RecordingStepHost
	calls int
}

func (h *slowFirstHost) ExecuteModelStep(ctx context.Context, req models.ModelStepRequest) (models.ModelStepResult, error) {
	h.calls++
	if h.calls == 1 {
		<-ctx.Done()
		return models.ModelStepResult{}, ctx.Err()
	}
	return h.RecordingStepHost.ExecuteModelStep(ctx, req)
}

// slowOpener opens only when it is cancelled, too late.
type slowOpener struct{ fixedOpener }

func (o *slowOpener) Open(ctx context.Context, frame *Frame, request string) *Opening {
	<-ctx.Done()
	return o.fixedOpener.Open(ctx, frame, request)
}

func TestDriverTakesTheModelsFirstStepWhenItComesBeforeTheOpener(t *testing.T) {
	opener := &slowOpener{fixedOpener{opening: decidedKey(true)}}
	host := &modelsteptest.RecordingStepHost{Reply: func(req models.ModelStepRequest) models.ModelStepResult {
		return modelsteptest.StepResult(req, "")
	}}
	calls, recorder := &countingCalls{}, &memoryRecorder{}
	end, err := (&Driver{Host: host, Calls: calls, Journal: &memoryJournal{}, Recorder: recorder, Opener: opener}).Run(context.Background(), testFrame())
	if err != nil || end != EndFinished || len(calls.ran) != 0 || len(recorder.steps) != 1 || recorder.steps[0].Assistant.Decider != nil {
		t.Fatalf("end %q, err %v, ran %v, steps %+v; want the model's final step", end, err, calls.ran, recorder.steps)
	}
}

func decidedKey(finish bool) *Opening {
	return &Opening{Finish: finish, Assistant: models.AssistantEntry{
		Provider: models.ModelStepProviderChat, Model: "ollama/clef-2", StopReason: models.ModelStopToolCalls,
		ToolCalls: []models.ModelToolCall{keyCall("decided-1")},
		Decider:   &models.AssistantDecider{By: models.DecidedModel, Confidence: 0.98, DurationMS: 700},
	}}
}

func TestDriverRunsTheOpenersStepThenFinishesWithoutTheModel(t *testing.T) {
	opener := &fixedOpener{opening: decidedKey(true)}
	host := &slowFirstHost{RecordingStepHost: &modelsteptest.RecordingStepHost{Reply: func(req models.ModelStepRequest) models.ModelStepResult {
		return modelsteptest.StepResult(req, "")
	}}}
	calls, recorder := &countingCalls{}, &memoryRecorder{}
	frame := testFrame()
	end, err := (&Driver{Host: host, Calls: calls, Journal: &memoryJournal{}, Recorder: recorder, Opener: opener}).Run(context.Background(), frame)
	if err != nil || end != EndFinished {
		t.Fatalf("end %q, err %v", end, err)
	}
	if len(calls.ran) != 1 || len(opener.settled) != 1 || !opener.settled[0] {
		t.Fatalf("computer calls %v, settled %v; want the decided call only, settled well", calls.ran, opener.settled)
	}
	if len(opener.asked) != 1 || opener.asked[0] != "open the downloads folder" {
		t.Fatalf("opener asked %q", opener.asked)
	}
	if len(recorder.steps) != 2 || recorder.steps[0].Assistant.Decider == nil || !recorder.steps[1].Final() || recorder.steps[1].Assistant.Decider == nil {
		t.Fatalf("recorded %+v", recorder.steps)
	}
	if err := CheckSteps(frame, recorder.steps); err != nil {
		t.Fatalf("the host refuses the decided steps: %v", err)
	}
}

func TestDriverHandsTheRestToTheModelAfterTheOpenersStep(t *testing.T) {
	opener := &fixedOpener{opening: decidedKey(false)}
	host := &slowFirstHost{RecordingStepHost: &modelsteptest.RecordingStepHost{Reply: func(req models.ModelStepRequest) models.ModelStepResult {
		return modelsteptest.StepResult(req, "")
	}}}
	recorder := &memoryRecorder{}
	end, err := (&Driver{Host: host, Calls: &countingCalls{}, Journal: &memoryJournal{}, Recorder: recorder, Opener: opener}).Run(context.Background(), testFrame())
	if err != nil || end != EndFinished || len(host.Requests) != 1 || host.calls != 2 {
		t.Fatalf("end %q, err %v, model calls %d; want the dropped first one and the next", end, err, host.calls)
	}
	if got := len(host.Requests[0].Entries); got != 3 {
		t.Fatalf("the model's step renders %d entries, want the message, the decided call and its result", got)
	}
}

func TestDriverAsksTheModelWhenANewMessageArrivesAfterTheOpenersStep(t *testing.T) {
	inbox := &queuedInbox{}
	opener := &fixedOpener{opening: decidedKey(true)}
	calls := &countingCalls{}
	host := &slowFirstHost{RecordingStepHost: &modelsteptest.RecordingStepHost{Reply: func(req models.ModelStepRequest) models.ModelStepResult {
		return modelsteptest.StepResult(req, "")
	}}}
	driver := &Driver{Host: host, Calls: messagingCalls{calls, inbox}, Journal: &memoryJournal{}, Recorder: &memoryRecorder{}, Inbox: inbox, Opener: opener}
	if end, err := driver.Run(context.Background(), testFrame()); err != nil || end != EndFinished || len(host.Requests) != 1 {
		t.Fatalf("end %q, err %v, model calls %d; the new message is the model's", end, err, len(host.Requests))
	}
}

// messagingCalls runs calls and, meanwhile, the person says more.
type messagingCalls struct {
	*countingCalls
	inbox *queuedInbox
}

func (c messagingCalls) Run(ctx context.Context, runID, action string, input map[string]interface{}) (map[string]interface{}, error) {
	c.inbox.messages = append(c.inbox.messages, followUp("i1", "and then the music folder"))
	return c.countingCalls.Run(ctx, runID, action, input)
}

func TestCheckStepsRefusesADecidedStepWithTheModelsWords(t *testing.T) {
	step := Step{Index: 0, Assistant: decidedKey(false).Assistant, Results: []CallResult{{ToolCallID: "decided-1", Output: map[string]interface{}{"ok": true}}}}
	step.Assistant.Text = "Opening it"
	if err := CheckSteps(testFrame(), []Step{step}); err == nil {
		t.Fatal("a decided step with words was kept")
	}
}

func TestKeeperKeepsDecidedStepsUnderTheDecisionModel(t *testing.T) {
	store := newKeeperStore()
	decided := Step{Index: 0, Assistant: decidedKey(true).Assistant, Results: []CallResult{{ToolCallID: "decided-1", Output: map[string]interface{}{"ok": true}}}}
	final := Step{Index: 1, Assistant: *finalAfter(decided.Assistant)}
	if _, err := (&Keeper{Store: store}).Keep(context.Background(), testFrame(), []Step{decided, final}); err != nil {
		t.Fatal(err)
	}
	first := store.wrote[0].Steps[0]
	if first.Turn.Model != "ollama/clef-2" || first.Entries[0].Assistant.Decider == nil || first.Entries[0].Assistant.Decider.By != models.DecidedModel {
		t.Fatalf("step %+v, assistant %+v; want the decision model and the decider's mark", first.Turn, first.Entries[0].Assistant)
	}
}

func TestDriverKeepsTheModelsFirstStepWhenTheOpenerPasses(t *testing.T) {
	opener := &fixedOpener{}
	n := 0
	host := &modelsteptest.RecordingStepHost{Reply: func(req models.ModelStepRequest) models.ModelStepResult {
		n++
		if n == 1 {
			return modelsteptest.StepResult(req, "", keyCall("call-1"))
		}
		return modelsteptest.StepResult(req, "")
	}}
	calls, recorder := &countingCalls{}, &memoryRecorder{}
	end, err := (&Driver{Host: host, Calls: calls, Journal: &memoryJournal{}, Recorder: recorder, Opener: opener}).Run(context.Background(), testFrame())
	if err != nil || end != EndFinished || len(host.Requests) != 2 || len(calls.ran) != 1 || recorder.steps[0].Assistant.Decider != nil {
		t.Fatalf("end %q, err %v, model calls %d, ran %v", end, err, len(host.Requests), calls.ran)
	}
}

func TestDriverLogsWhereEachStepsTimeWent(t *testing.T) {
	var log strings.Builder
	host := &modelsteptest.RecordingStepHost{Reply: func(req models.ModelStepRequest) models.ModelStepResult {
		return modelsteptest.StepResult(req, "")
	}}
	if _, err := (&Driver{Host: host, Calls: &countingCalls{}, Journal: &memoryJournal{}, Recorder: &memoryRecorder{}, Log: &log}).Run(context.Background(), testFrame()); err != nil {
		t.Fatal(err)
	}
	if line := log.String(); !strings.Contains(line, "steps: step 0: model ") || !strings.Contains(line, "journal_ms=") {
		t.Fatalf("log = %q", line)
	}
}
