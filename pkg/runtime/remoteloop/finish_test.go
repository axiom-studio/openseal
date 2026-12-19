package remoteloop

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep/modelsteptest"
)

func finishToolCall(id string) models.ModelToolCall {
	return models.ModelToolCall{ID: id, Name: string(models.ControlToolFinish), Arguments: json.RawMessage(`{}`)}
}

// A step that acts and calls finish runs its actions on the computer and
// ends the steps there: one model call, the finish left for the host.
func TestDriverEndsTheStepsWhenAStepActsAndFinishes(t *testing.T) {
	end, calls, recorder, host := drive(t, testFrame(), &memoryJournal{}, func(_ int, req models.ModelStepRequest) models.ModelStepResult {
		return modelsteptest.StepResult(req, "", keyCall("k"), finishToolCall("f"))
	})
	if end != EndFinished || len(host.Requests) != 1 || len(calls.ran) != 1 {
		t.Fatalf("end %q, model calls %d, ran %v; want one model call, the key, then finished", end, len(host.Requests), calls.ran)
	}
	step := recorder.steps[0]
	if !step.Finishes() || !step.Results[1].Open || step.Results[0].Open {
		t.Fatalf("recorded %+v; want the key's result and finish left open", step.Results)
	}
	if err := CheckSteps(testFrame(), []Step{step}); err != nil {
		t.Fatalf("the host refuses the finishing step: %v", err)
	}
}

// When an action of the step reports it failed, finish is answered with why
// and the steps go on: the model reads the failure.
type failingCalls struct{ countingCalls }

func (c *failingCalls) Run(ctx context.Context, run string, action string, input map[string]interface{}) (map[string]interface{}, error) {
	c.ran = append(c.ran, action)
	return map[string]interface{}{"success": false, "error": "no such key"}, nil
}

func TestDriverGoesOnWhenAFinishingStepsActionFailed(t *testing.T) {
	n := 0
	host := &modelsteptest.RecordingStepHost{Reply: func(req models.ModelStepRequest) models.ModelStepResult {
		n++
		if n == 1 {
			return modelsteptest.StepResult(req, "", keyCall("k"), finishToolCall("f"))
		}
		return modelsteptest.StepResult(req, "That key does not exist.")
	}}
	recorder := &memoryRecorder{}
	end, err := (&Driver{Host: host, Calls: &failingCalls{}, Journal: &memoryJournal{}, Recorder: recorder}).Run(context.Background(), testFrame())
	if err != nil || end != EndFinished || n != 2 {
		t.Fatalf("end %q, err %v, model calls %d; want the model to see the failure", end, err, n)
	}
	first := recorder.steps[0]
	if first.Finishes() || !first.Results[1].NotRun || first.Results[1].Error == "" {
		t.Fatalf("finish %+v; want it answered with why the run went on", first.Results[1])
	}
	if err := CheckSteps(testFrame(), recorder.steps); err != nil {
		t.Fatalf("the host refuses the steps: %v", err)
	}
}

// The host keeps a finishing step running with finish open: its loop
// settles finish, which delivers the answer.
func TestKeeperLeavesAFinishingStepsFinishOpen(t *testing.T) {
	store := newKeeperStore()
	step := Step{Index: 0, Assistant: modelsteptest.StepResult(models.ModelStepRequest{}, "", keyCall("call-1"), finishToolCall("f")).Assistant,
		Results: []CallResult{{ToolCallID: "call-1", Output: map[string]interface{}{"ok": true}}, {ToolCallID: "f", Open: true}}}
	if _, err := (&Keeper{Store: store}).Keep(context.Background(), testFrame(), []Step{step}); err != nil {
		t.Fatal(err)
	}
	write := store.wrote[0].Steps[0]
	if write.Turn.Status != models.AgentTurnStatusRunning || write.Turn.LeaseOwner != "" {
		t.Fatalf("row %+v; want it running and unleased for the loop", write.Turn)
	}
	if write.Entries[1].State != models.ToolEntryCompleted || write.Entries[2].State != models.ToolEntryPending || len(write.Calls) != 1 {
		t.Fatalf("entries %s, %s; want the key settled and finish open", write.Entries[1].State, write.Entries[2].State)
	}
}

func TestCheckStepsRefusesAnOpenCallThatIsNotFinish(t *testing.T) {
	step := Step{Assistant: models.AssistantEntry{ToolCalls: []models.ModelToolCall{keyCall("c1")}},
		Results: []CallResult{{ToolCallID: "c1", Open: true}}}
	if err := CheckSteps(testFrame(), []Step{step}); err == nil {
		t.Fatal("an open key call was accepted")
	}
	finishing := Step{Assistant: models.AssistantEntry{ToolCalls: []models.ModelToolCall{keyCall("c1"), finishToolCall("f")}},
		Results: []CallResult{{ToolCallID: "c1", Output: map[string]interface{}{"ok": true}}, {ToolCallID: "f", Open: true}}}
	next := Step{Index: 1, Assistant: models.AssistantEntry{Text: "more"}}
	if err := CheckSteps(testFrame(), []Step{finishing, next}); err == nil {
		t.Fatal("a step after a finishing step was accepted")
	}
}

// A call the computer could not run at all blocks finish the same way.
type erroringCalls struct{ countingCalls }

func (c *erroringCalls) Run(_ context.Context, _ string, action string, _ map[string]interface{}) (map[string]interface{}, error) {
	c.ran = append(c.ran, action)
	return nil, errors.New("the person moved the mouse during this action")
}

func TestDriverGoesOnWhenAFinishingStepsCallErred(t *testing.T) {
	n := 0
	host := &modelsteptest.RecordingStepHost{Reply: func(req models.ModelStepRequest) models.ModelStepResult {
		n++
		if n == 1 {
			return modelsteptest.StepResult(req, "", keyCall("k"), finishToolCall("f"))
		}
		return modelsteptest.StepResult(req, "")
	}}
	recorder := &memoryRecorder{}
	end, err := (&Driver{Host: host, Calls: &erroringCalls{}, Journal: &memoryJournal{}, Recorder: recorder}).Run(context.Background(), testFrame())
	if err != nil || end != EndFinished || n != 2 {
		t.Fatalf("end %q, err %v, model calls %d; want a second step that sees the error", end, err, n)
	}
	if first := recorder.steps[0]; first.Finishes() || !first.Results[1].NotRun {
		t.Fatalf("first step %+v; want finish answered, not left open", first.Results)
	}
}
