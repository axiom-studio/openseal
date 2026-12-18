package remoteloop

import (
	"context"
	"testing"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep/modelsteptest"
)

// heldCalls runs nothing: its policy holds every call.
type heldCalls struct{}

func (heldCalls) Run(context.Context, string, string, map[string]interface{}) (map[string]interface{}, error) {
	return nil, &NotRunError{Reason: "Not done: the person was still talking."}
}

func TestDriverRecordsACallItsPolicyHeldAsNotRun(t *testing.T) {
	n := 0
	host := &modelsteptest.RecordingStepHost{Reply: func(req models.ModelStepRequest) models.ModelStepResult {
		n++
		if n == 1 {
			return modelsteptest.StepResult(req, "", keyCall("call-1"))
		}
		return modelsteptest.StepResult(req, "")
	}}
	recorder := &memoryRecorder{}
	if _, err := (&Driver{Host: host, Calls: heldCalls{}, Journal: &memoryJournal{}, Recorder: recorder}).Run(context.Background(), testFrame()); err != nil {
		t.Fatal(err)
	}
	result := recorder.steps[0].Results[0]
	if !result.NotRun || result.Error == "" || recorder.steps[0].Acted() {
		t.Fatalf("result %+v; want the call recorded as not run", result)
	}
	if err := CheckSteps(testFrame(), recorder.steps); err != nil {
		t.Fatalf("the host must keep a held call: %v", err)
	}
}
