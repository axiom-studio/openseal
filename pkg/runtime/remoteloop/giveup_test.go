package remoteloop

import (
	"context"
	"fmt"
	"testing"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep/modelsteptest"
)

// A model that keeps looking for what isn't there is stopped after
// GiveUpAfter steps: the Run ends with the give-up line, no further model
// call, and the host keeps that line as the Run's answer.
func TestDriverGivesUpAfterStepsWithoutEndingTheRun(t *testing.T) {
	frame := testFrame()
	frame.GiveUpAfter = 8
	end, calls, recorder, host := drive(t, frame, &memoryJournal{}, func(n int, req models.ModelStepRequest) models.ModelStepResult {
		return modelsteptest.StepResult(req, "", keyCall(fmt.Sprintf("call-%d", n)))
	})
	if end != EndFinished || len(host.Requests) != 8 || len(calls.ran) != 8 || len(recorder.steps) != 9 {
		t.Fatalf("end %q, model calls %d, calls %d, steps %d; want finished after 8 model calls and a give-up step", end, len(host.Requests), len(calls.ran), len(recorder.steps))
	}
	last := recorder.steps[8]
	if !last.Final() || last.Assistant.Text != GiveUpText || last.Assistant.Model != recorder.steps[7].Assistant.Model {
		t.Fatalf("last step %+v; want the give-up line", last)
	}
	if err := CheckSteps(frame, recorder.steps); err != nil {
		t.Fatalf("the host refuses the steps: %v", err)
	}
	if _, err := (&Keeper{Store: newKeeperStore()}).Keep(context.Background(), frame, recorder.steps); err != nil {
		t.Fatalf("the host does not keep the steps: %v", err)
	}
}

// A Run that ends before the limit is untouched by it.
func TestDriverEndingBeforeGiveUpAfterAnswersAsTheModelDid(t *testing.T) {
	frame := testFrame()
	frame.GiveUpAfter = 8
	end, _, recorder, _ := drive(t, frame, &memoryJournal{}, func(n int, req models.ModelStepRequest) models.ModelStepResult {
		if n < 3 {
			return modelsteptest.StepResult(req, "", keyCall(fmt.Sprintf("call-%d", n)))
		}
		return modelsteptest.StepResult(req, "")
	})
	if end != EndFinished || len(recorder.steps) != 3 || recorder.steps[2].Assistant.Text == GiveUpText {
		t.Fatalf("end %q, steps %+v", end, recorder.steps)
	}
}
