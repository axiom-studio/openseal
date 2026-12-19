package runtime

// finish: a reply that acts and ends the Run in one model call. The step's
// actions run as always (approvals included); when they all succeed and
// none is a read, the Run ends with the reply's text, or silently in a
// chat, with no second model call. Anything else continues the loop.

import (
	"strings"
	"testing"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
	"github.com/axiom-studio/openseal/pkg/runtime/looptest"
)

func finishCall() looptest.ToolCall {
	return looptest.Call(string(models.ControlToolFinish), map[string]any{})
}

func closeIssueCall(v looptest.StepView) looptest.ToolCall {
	return looptest.ReviewedCall(looptest.GovernedTool(v, "update_status"), map[string]any{"id": "7", "status": "closed"}, "Close issue 7")
}

func modelSteps(f *looptest.Fixture) int {
	return len(f.Model.Calls(models.ModelStepPurposeStep))
}

func TestFinishEndsAWorkRunWithItsActionsInOneCall(t *testing.T) {
	looptest.EachStore(t, "finish_work_run", func(t *testing.T, store models.KernelStore) {
		f := looptest.NewFixture(t, store, looptest.WithRules(
			&looptest.ModelRule{Name: "close and finish", Times: 1, Reply: func(v looptest.StepView) models.ModelStepResult {
				return looptest.Act("Closed issue 7.", closeIssueCall(v), finishCall())
			}},
		))
		run := f.StartRun(models.RunKindAgentWork, "Close issue 7")
		done := f.DriveToRest(run.ID, 3)
		f.MustStatus(done, models.AgentRunStatusCompleted)
		if modelSteps(f) != 1 || f.Dispatch.Count("update_status") != 1 {
			t.Fatalf("model steps %d, update_status %d; want 1 and 1", modelSteps(f), f.Dispatch.Count("update_status"))
		}
		if summary, _ := done.Output["summary"].(string); summary != "Closed issue 7." {
			t.Fatalf("output = %#v", done.Output)
		}
		// The answer is the final answer, not narration of the step.
		if n := len(f.Events(run.ID, "turn.narration")); n != 0 {
			t.Fatalf("narration events = %d, want 0", n)
		}
	})
}

func TestFinishInAChatEndsSilently(t *testing.T) {
	looptest.EachStore(t, "finish_chat_silent", func(t *testing.T, store models.KernelStore) {
		f := looptest.NewFixture(t, store, looptest.WithRules(
			&looptest.ModelRule{Name: "close and finish", Times: 1, Reply: func(v looptest.StepView) models.ModelStepResult {
				return looptest.Act("", closeIssueCall(v), finishCall())
			}},
		))
		conversation, run := f.StartChat("close issue 7")
		done := f.DriveToRest(run.ID, 3)
		f.MustStatus(done, models.AgentRunStatusCompleted)
		if modelSteps(f) != 1 {
			t.Fatalf("model steps = %d, want 1", modelSteps(f))
		}
		if silent, _ := done.Output[agentrun.FinalOutputSilentKey].(bool); !silent {
			t.Fatalf("output = %#v, want silent", done.Output)
		}
		if messages := f.Messages(conversation.ID); len(messages) != 1 {
			t.Fatalf("channel = %s, want only the request", looptest.DescribeMessages(messages))
		}
	})
}

func TestFinishBesideAReadGoesOn(t *testing.T) {
	looptest.EachStore(t, "finish_after_read", func(t *testing.T, store models.KernelStore) {
		f := looptest.NewFixture(t, store, looptest.WithRules(
			&looptest.ModelRule{Name: "look and finish", Times: 1, Reply: func(v looptest.StepView) models.ModelStepResult {
				return looptest.Act("", looptest.Call(looptest.GovernedTool(v, "lookup"), map[string]any{"id": "7"}), finishCall())
			}},
			&looptest.ModelRule{Name: "answer", Reply: func(v looptest.StepView) models.ModelStepResult {
				for _, e := range v.ToolResultsSinceUser() {
					if strings.Contains(looptest.PartsText(e.Tool.Result.Content), "not_finished") {
						return looptest.Say("Issue 7 is open.")
					}
				}
				return looptest.Say("finish was not refused")
			}},
		))
		run := f.StartRun(models.RunKindAgentWork, "Check issue 7")
		done := f.DriveToRest(run.ID, 4)
		f.MustStatus(done, models.AgentRunStatusCompleted)
		if summary, _ := done.Output["summary"].(string); summary != "Issue 7 is open." || modelSteps(f) != 2 {
			t.Fatalf("output %#v after %d model steps", done.Output, modelSteps(f))
		}
	})
}

func TestFinishAfterAFailedActionGoesOn(t *testing.T) {
	looptest.EachStore(t, "finish_after_failure", func(t *testing.T, store models.KernelStore) {
		f := looptest.NewFixture(t, store, looptest.WithRules(
			&looptest.ModelRule{Name: "send and finish", Times: 1, Reply: func(v looptest.StepView) models.ModelStepResult {
				return looptest.Act("Sent.", looptest.ReviewedCall(looptest.GovernedTool(v, "send"), map[string]any{"to": "ana", "text": "hi"}, "Send hi to Ana"), finishCall())
			}},
			&looptest.ModelRule{Name: "explain", Reply: func(looptest.StepView) models.ModelStepResult {
				return looptest.Say("Sending failed.")
			}},
		))
		f.Dispatch.On("send", func(agentrun.ActionDispatchInput) (map[string]interface{}, error) {
			return map[string]interface{}{"sent": false, "success": false}, nil
		})
		run := f.StartRun(models.RunKindAgentWork, "Say hi to Ana")
		done := f.DriveToRest(run.ID, 4)
		f.MustStatus(done, models.AgentRunStatusCompleted)
		if summary, _ := done.Output["summary"].(string); summary != "Sending failed." || modelSteps(f) != 2 {
			t.Fatalf("output %#v after %d model steps", done.Output, modelSteps(f))
		}
	})
}

func TestFinishWaitsForTheApproval(t *testing.T) {
	looptest.EachStore(t, "finish_after_approval", func(t *testing.T, store models.KernelStore) {
		f := looptest.NewFixture(t, store, looptest.WithApprovalForWrites(), looptest.WithRules(
			&looptest.ModelRule{Name: "close and finish", Times: 1, Reply: func(v looptest.StepView) models.ModelStepResult {
				return looptest.Act("Closed issue 7.", closeIssueCall(v), finishCall())
			}},
		))
		run := f.StartRun(models.RunKindAgentWork, "Close issue 7")
		parked := f.DriveToRest(run.ID, 3)
		f.MustStatus(parked, models.AgentRunStatusWaitingForApproval)
		if f.Dispatch.Count("update_status") != 0 {
			t.Fatal("the write ran before approval")
		}
		f.Decide(run.ID, models.ApprovalDecisionApprove, "go ahead")
		done := f.DriveToRest(run.ID, 3)
		f.MustStatus(done, models.AgentRunStatusCompleted)
		if modelSteps(f) != 1 || f.Dispatch.Count("update_status") != 1 {
			t.Fatalf("model steps %d, update_status %d; want 1 and 1", modelSteps(f), f.Dispatch.Count("update_status"))
		}
	})
}
