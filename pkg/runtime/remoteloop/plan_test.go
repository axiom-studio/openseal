package remoteloop

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/axiom-studio/openseal/pkg/capability"
	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep/modelsteptest"
)

// planFrame is testFrame with the computer's act, the action a plan is.
func planFrame() *Frame {
	frame := testFrame()
	schema := map[string]interface{}{"type": "object", "properties": map[string]interface{}{
		"steps": map[string]interface{}{"type": "array"}, "expect": map[string]interface{}{"type": "array"},
		"expectTimeoutMs": map[string]interface{}{"type": "integer"}, "computer": map[string]interface{}{"type": "string"},
	}}
	frame.Request.Tools = append(frame.Request.Tools, models.ModelStepTool{Name: "computer_act", Description: "Do steps", InputSchema: schema, Group: models.ModelStepToolCore, Capability: "act"})
	frame.Actions = append(frame.Actions, ToolAction{Tool: "computer_act", Action: capability.ModelAction{
		Name: "act", DeploymentID: "agent-1", SkillID: "openseal.computer", Version: "2.1.0", Action: "act", InputSchema: schema,
		Risk: capability.RiskLevelWrite, SideEffect: capability.SideEffectWrite,
	}, Here: true})
	return frame
}

// planCall is a three-action plan with what the screen shows once it
// worked.
func planCall(id string) models.ModelToolCall {
	return models.ModelToolCall{ID: id, Name: "computer_act", Arguments: json.RawMessage(`{"steps":[` +
		`{"op":"launch","app":"blender"},{"op":"key","keys":"escape"},{"op":"key","keys":"delete"}],` +
		`"expect":[{"window":"Blender"}]}`)}
}

// divergence is what the computer's act answers when expect did not hold
// (pkg/computer/client expect).
const divergence = "All 3 steps were done, but after 2 s: expected 'Blender' focused; 'kitty — ~' is. The steps ran: check the screenshot before doing any again."

// planCalls answers act as the computer does: expect held, or, for the
// plans listed in diverges, the one-line divergence with the screen.
type planCalls struct {
	ran      []map[string]interface{}
	diverges map[int]bool
}

func (c *planCalls) Run(_ context.Context, _ string, action string, input map[string]interface{}) (map[string]interface{}, error) {
	c.ran = append(c.ran, input)
	if action != "act" {
		return map[string]interface{}{"success": true}, nil
	}
	steps, _ := input["steps"].([]interface{})
	if c.diverges[len(c.ran)] {
		return map[string]interface{}{"success": false, "steps": len(steps), "error": divergence}, nil
	}
	return map[string]interface{}{"success": true, "steps": len(steps), "expected": true, "outcome": fmt.Sprintf("All %d steps done; expect held.", len(steps))}, nil
}

// A plan whose expect holds, with finish beside it, is the whole command:
// exactly one model call, its actions run and checked on the computer.
func TestPlanWithAHeldExpectationAndFinishIsOneModelCall(t *testing.T) {
	host := &modelsteptest.RecordingStepHost{Reply: func(req models.ModelStepRequest) models.ModelStepResult {
		return modelsteptest.StepResult(req, "", planCall("plan"), finishToolCall("f"))
	}}
	calls, recorder := &planCalls{}, &memoryRecorder{}
	end, err := (&Driver{Host: host, Calls: calls, Journal: &memoryJournal{}, Recorder: recorder}).Run(context.Background(), planFrame())
	if err != nil || end != EndFinished {
		t.Fatalf("end %q, err %v", end, err)
	}
	if len(host.Requests) != 1 || len(calls.ran) != 1 || len(recorder.steps) != 1 {
		t.Fatalf("model calls %d, acts %d, steps recorded %d; want 1, 1, 1", len(host.Requests), len(calls.ran), len(recorder.steps))
	}
	step := recorder.steps[0]
	if !step.Finishes() || step.Results[0].Output["expected"] != true {
		t.Fatalf("recorded %+v; want the act's held expect and finish left open", step.Results)
	}
	if err := CheckSteps(planFrame(), recorder.steps); err != nil {
		t.Fatalf("the host refuses the step: %v", err)
	}
}

// An expect that did not hold is the one surprise: finish does not end the
// Run, and exactly one more model call re-plans from the divergence note.
func TestFailedExpectationReplansOnceWithTheDivergence(t *testing.T) {
	host := &modelsteptest.RecordingStepHost{Reply: func(req models.ModelStepRequest) models.ModelStepResult {
		return modelsteptest.StepResult(req, "", planCall("plan"), finishToolCall("f"))
	}}
	calls, recorder := &planCalls{diverges: map[int]bool{1: true}}, &memoryRecorder{}
	end, err := (&Driver{Host: host, Calls: calls, Journal: &memoryJournal{}, Recorder: recorder}).Run(context.Background(), planFrame())
	if err != nil || end != EndFinished {
		t.Fatalf("end %q, err %v", end, err)
	}
	if len(host.Requests) != 2 || len(calls.ran) != 2 {
		t.Fatalf("model calls %d, acts %d; want 2, 2 (one re-plan)", len(host.Requests), len(calls.ran))
	}
	first := recorder.steps[0]
	if first.Finishes() || !first.Results[1].NotRun || !strings.Contains(first.Results[1].Error, "did not succeed") {
		t.Fatalf("first step %+v; want finish answered with why the run went on", first.Results)
	}
	replan, err := json.Marshal(host.Requests[1])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(replan), "expected 'Blender' focused; 'kitty — ~' is.") {
		t.Fatalf("the re-plan's request lacks the divergence note: %s", replan)
	}
	if first, _ := json.Marshal(host.Requests[0]); strings.Contains(string(first), "kitty") {
		t.Fatal("the first request already carried a divergence")
	}
	if err := CheckSteps(planFrame(), recorder.steps); err != nil {
		t.Fatalf("the host refuses the steps: %v", err)
	}
}
