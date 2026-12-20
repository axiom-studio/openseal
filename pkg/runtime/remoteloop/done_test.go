package remoteloop

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep/modelsteptest"
)

// donePlanCall is planCall with done set: the plan completes the request.
func donePlanCall(id string) models.ModelToolCall {
	return models.ModelToolCall{ID: id, Name: "computer_act", Arguments: json.RawMessage(`{"steps":[` +
		`{"op":"launch","app":"blender"},{"op":"key","keys":"escape"}],"app":"blender",` +
		`"expect":[{"window":"Blender"}],"done":true}`)}
}

// doneFrame is planFrame whose act takes done.
func doneFrame() *Frame {
	frame := planFrame()
	for _, action := range frame.Actions {
		if action.Tool == "computer_act" {
			action.Action.InputSchema["properties"].(map[string]interface{})["done"] = map[string]interface{}{"type": "boolean"}
		}
	}
	return frame
}

func driveDone(t *testing.T, calls *planCalls) (EndReason, *modelsteptest.RecordingStepHost, *memoryRecorder) {
	t.Helper()
	host := &modelsteptest.RecordingStepHost{Reply: func(req models.ModelStepRequest) models.ModelStepResult {
		if len(req.Entries) > 2 {
			return modelsteptest.StepResult(req, "")
		}
		return modelsteptest.StepResult(req, "", donePlanCall("plan"))
	}}
	recorder := &memoryRecorder{}
	end, err := (&Driver{Host: host, Calls: calls, Journal: &memoryJournal{}, Recorder: recorder}).Run(context.Background(), doneFrame())
	if err != nil {
		t.Fatalf("driver: %v", err)
	}
	return end, host, recorder
}

// One response with act and done, whose expect holds, is the whole command:
// one model call and no finish.
func TestPlanWithDoneAndAHeldExpectationIsOneModelCall(t *testing.T) {
	calls := &planCalls{}
	end, host, recorder := driveDone(t, calls)
	if end != EndFinished || len(host.Requests) != 1 || len(calls.ran) != 1 || len(recorder.steps) != 1 {
		t.Fatalf("end %q, model calls %d, acts %d, steps %d; want finished after 1, 1, 1", end, len(host.Requests), len(calls.ran), len(recorder.steps))
	}
	step := recorder.steps[0]
	if !step.Done || !step.Last() || step.Finishes() {
		t.Fatalf("step %+v; want it done, ending the steps", step)
	}
	if err := CheckSteps(doneFrame(), recorder.steps); err != nil {
		t.Fatalf("the host refuses the done step: %v", err)
	}
}

// A done call whose expect did not hold leaves done unset: the model sees
// the failure in a second step.
func TestDoneIsIgnoredWhenTheExpectationFailed(t *testing.T) {
	calls := &planCalls{diverges: map[int]bool{1: true}}
	end, host, recorder := driveDone(t, calls)
	if end != EndFinished || len(host.Requests) != 2 || len(recorder.steps) != 2 {
		t.Fatalf("end %q, model calls %d, steps %d; want a second model call that reads the failure", end, len(host.Requests), len(recorder.steps))
	}
	if recorder.steps[0].Done {
		t.Fatal("a failed plan ended the run")
	}
	if err := CheckSteps(doneFrame(), recorder.steps); err != nil {
		t.Fatalf("the host refuses the steps: %v", err)
	}
}

// The host keeps a done step finished and final, so the Run ends with no
// answer when it wakes; it refuses one whose call did not succeed or that
// set no done.
func TestKeeperKeepsADoneStepFinalAndRefusesAFalseOne(t *testing.T) {
	assistant := modelsteptest.StepResult(models.ModelStepRequest{}, "", donePlanCall("plan")).Assistant
	step := Step{Assistant: assistant, Done: true,
		Results: []CallResult{{ToolCallID: "plan", Output: map[string]interface{}{"success": true, "expected": true}}}}
	store := newKeeperStore()
	if _, err := (&Keeper{Store: store}).Keep(context.Background(), doneFrame(), []Step{step}); err != nil {
		t.Fatal(err)
	}
	turn := store.wrote[0].Steps[0].Turn
	if turn.Status != models.AgentTurnStatusCompleted || !turn.Final || turn.ToolCallCount != 1 {
		t.Fatalf("row %+v; want it completed and final", turn)
	}

	failed := step
	failed.Results = []CallResult{{ToolCallID: "plan", Output: map[string]interface{}{"success": false, "error": divergence}}}
	if _, err := (&Keeper{Store: newKeeperStore()}).Keep(context.Background(), doneFrame(), []Step{failed}); err == nil {
		t.Fatal("a done step whose act failed was kept")
	}
	unmarked := step
	unmarked.Assistant = modelsteptest.StepResult(models.ModelStepRequest{}, "", planCall("plan")).Assistant
	if err := CheckSteps(doneFrame(), []Step{unmarked}); err == nil {
		t.Fatal("a done step with no call that set done was accepted")
	}
}
