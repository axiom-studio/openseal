package runtime

import (
	"sync/atomic"
	"testing"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/activity"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
	"github.com/axiom-studio/openseal/pkg/runtime/looptest"
)

// Speak first (agentrun.SpeakFirst): in a chat, the sentence the first step
// writes before its tool calls is said to the person at once, as
// turn.commentary, before any tool runs. It is not also the step's
// narration, and the answer is its own message, so nothing appears twice.
// Later steps keep their text as narration.
func TestChatOpeningUpdateIsCommentaryBeforeTheFirstTool(t *testing.T) {
	const opening = "Let me look up issue 4."
	const later = "Checking issue 5 as well."
	looptest.EachStore(t, "speak_first_chat", func(t *testing.T, store models.KernelStore) {
		f := looptest.NewFixture(t, store, looptest.WithRules(
			&looptest.ModelRule{Name: "open", Times: 1, Reply: func(v looptest.StepView) models.ModelStepResult {
				return looptest.Act(opening, looptest.Call(looptest.GovernedTool(v, "lookup"), map[string]any{"id": "4"}))
			}},
			&looptest.ModelRule{Name: "more", Times: 1, Reply: func(v looptest.StepView) models.ModelStepResult {
				return looptest.Act(later, looptest.Call(looptest.GovernedTool(v, "lookup"), map[string]any{"id": "5"}))
			}},
			&looptest.ModelRule{Name: "answer", Reply: func(looptest.StepView) models.ModelStepResult { return looptest.Say("Both issues are open.") }},
		))
		conversation, run := f.StartChat("Are issues 4 and 5 open?")
		var heard atomic.Bool
		f.Dispatch.On("lookup", func(in agentrun.ActionDispatchInput) (map[string]interface{}, error) {
			if commentary := f.Events(run.ID, activity.EventTurnCommentary); len(commentary) == 1 && commentary[0].Summary == opening {
				heard.Store(true)
			}
			return map[string]interface{}{"status": "open"}, nil
		})
		f.MustStatus(f.DriveToRest(run.ID, 4), models.AgentRunStatusCompleted)
		if !heard.Load() {
			t.Fatal("the opening update was not written before the first tool ran")
		}
		steps := f.SortedSteps(run.ID)
		if len(steps) != 3 || steps[0].OutputSummary != "" || steps[1].OutputSummary != later {
			t.Fatalf("step summaries = %q", stepSummaries(steps))
		}
		commentary := f.Events(run.ID, activity.EventTurnCommentary)
		if len(commentary) != 1 || commentary[0].Summary != opening || commentary[0].TurnID != steps[0].ID {
			t.Fatalf("turn.commentary = %#v", commentary)
		}
		narration := f.Events(run.ID, activity.EventTurnNarration)
		if len(narration) != 1 || narration[0].Summary != later || narration[0].TurnID != steps[1].ID {
			t.Fatalf("turn.narration = %#v", narration)
		}
		messages := f.Messages(conversation.ID)
		if len(messages) != 2 || messages[1].Content != "Both issues are open." {
			t.Fatalf("channel = %s", looptest.DescribeMessages(messages))
		}
		if !hasSection(f.Model.Calls(models.ModelStepPurposeStep)[0], "speak_first") {
			t.Fatal("the chat step has no speak_first section")
		}
	})
}

// Text next to a control call is not an opening: ask_user, task starts and
// progress reports speak for themselves.
func TestChatOpeningSkipsControlCalls(t *testing.T) {
	looptest.EachStore(t, "speak_first_control", func(t *testing.T, store models.KernelStore) {
		f := looptest.NewFixture(t, store, looptest.WithRules(
			&looptest.ModelRule{Name: "report", Times: 1, Reply: func(v looptest.StepView) models.ModelStepResult {
				return looptest.Act("Starting on it.",
					looptest.Call(string(models.ControlToolReportProgress), map[string]any{"summary": "Looking into issue 4."}),
					looptest.Call(looptest.GovernedTool(v, "lookup"), map[string]any{"id": "4"}))
			}},
			&looptest.ModelRule{Name: "answer", Reply: func(looptest.StepView) models.ModelStepResult { return looptest.Say("Issue 4 is open.") }},
		))
		_, run := f.StartChat("Is issue 4 open?")
		f.Dispatch.On("lookup", func(agentrun.ActionDispatchInput) (map[string]interface{}, error) {
			return map[string]interface{}{"status": "open"}, nil
		})
		f.MustStatus(f.DriveToRest(run.ID, 3), models.AgentRunStatusCompleted)
		commentary := f.Events(run.ID, activity.EventTurnCommentary)
		if len(commentary) != 1 || commentary[0].Summary != "Looking into issue 4." {
			t.Fatalf("turn.commentary = %#v, want only the progress report", commentary)
		}
		if steps := f.SortedSteps(run.ID); steps[0].OutputSummary != "Starting on it." {
			t.Fatalf("step 1 narration = %q", steps[0].OutputSummary)
		}
	})
}

// A Run nobody is waiting on (an objective Run here) gets no opening: its
// first step's text stays narration.
func TestWorkRunHasNoOpeningUpdate(t *testing.T) {
	looptest.EachStore(t, "speak_first_work", func(t *testing.T, store models.KernelStore) {
		f := looptest.NewFixture(t, store, looptest.WithRules(
			&looptest.ModelRule{Name: "lookup", Times: 1, Reply: func(v looptest.StepView) models.ModelStepResult {
				return looptest.Act("Looking it up.", looptest.Call(looptest.GovernedTool(v, "lookup"), map[string]any{"id": "7"}))
			}},
			&looptest.ModelRule{Name: "answer", Reply: func(looptest.StepView) models.ModelStepResult { return looptest.Say("Issue 7 is open.") }},
		))
		run := f.StartRun(models.RunKindAgentWork, "Check issue 7")
		f.Dispatch.On("lookup", func(agentrun.ActionDispatchInput) (map[string]interface{}, error) {
			return map[string]interface{}{"status": "open"}, nil
		})
		f.MustStatus(f.DriveToRest(run.ID, 3), models.AgentRunStatusCompleted)
		if commentary := f.Events(run.ID, activity.EventTurnCommentary); len(commentary) != 0 {
			t.Fatalf("a work Run opened: %#v", commentary)
		}
		if hasSection(f.Model.Calls(models.ModelStepPurposeStep)[0], "speak_first") {
			t.Fatal("a work Run got the speak_first section")
		}
	})
}

func stepSummaries(steps []*models.AgentTurn) []string {
	summaries := make([]string, 0, len(steps))
	for _, step := range steps {
		summaries = append(summaries, step.OutputSummary)
	}
	return summaries
}

func hasSection(req models.ModelStepRequest, id string) bool {
	for _, section := range req.System.Sections {
		if section.ID == id {
			return true
		}
	}
	return false
}
