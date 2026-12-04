package runtime

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/activity"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
	"github.com/axiom-studio/openseal/pkg/runtime/looptest"
	"github.com/axiom-studio/openseal/pkg/runtime/spokenturn"
)

// Spoken updates (agentrun.SpokenUpdates): in a spoken Run, the sentence
// each step writes before its tool calls is said to the person at once, as a
// turn.commentary event of its own, before that step's tools run. It is not
// also the step's narration, and the answer is its own message, so nothing
// is heard twice.
func TestSpokenUpdatesAreCommentaryBeforeEachStepsTools(t *testing.T) {
	const opening = "Let me look up issue 4."
	const later = "Checking issue 5 as well."
	looptest.EachStore(t, "spoken_updates_chat", func(t *testing.T, store models.KernelStore) {
		f := looptest.NewFixture(t, store, looptest.WithRules(
			&looptest.ModelRule{Name: "open", Times: 1, Reply: func(v looptest.StepView) models.ModelStepResult {
				return looptest.Act(opening, looptest.Call(looptest.GovernedTool(v, "lookup"), map[string]any{"id": "4"}))
			}},
			&looptest.ModelRule{Name: "more", Times: 1, Reply: func(v looptest.StepView) models.ModelStepResult {
				return looptest.Act(later, looptest.Call(looptest.GovernedTool(v, "lookup"), map[string]any{"id": "5"}))
			}},
			&looptest.ModelRule{Name: "answer", Reply: func(looptest.StepView) models.ModelStepResult { return looptest.Say("Both issues are open.") }},
		))
		conversation, run := f.StartChatIn("Are issues 4 and 5 open?", spokenturn.ResponseMode)
		var heard []string
		f.Dispatch.On("lookup", func(in agentrun.ActionDispatchInput) (map[string]interface{}, error) {
			var said []string
			for _, event := range f.Events(run.ID, activity.EventTurnCommentary) {
				said = append(said, event.Summary)
			}
			heard = append(heard, strings.Join(said, "|"))
			return map[string]interface{}{"status": "open"}, nil
		})
		f.MustStatus(f.DriveToRest(run.ID, 4), models.AgentRunStatusCompleted)
		if want := []string{opening, opening + "|" + later}; !slices.Equal(heard, want) {
			t.Fatalf("updates heard before each lookup = %q, want %q", heard, want)
		}
		steps := f.SortedSteps(run.ID)
		if len(steps) != 3 || steps[0].OutputSummary != "" || steps[1].OutputSummary != "" {
			t.Fatalf("step summaries = %q", stepSummaries(steps))
		}
		commentary := f.Events(run.ID, activity.EventTurnCommentary)
		if len(commentary) != 2 || commentary[0].Summary != opening || commentary[0].TurnID != steps[0].ID ||
			commentary[1].Summary != later || commentary[1].TurnID != steps[1].ID || commentary[0].ID == commentary[1].ID {
			t.Fatalf("turn.commentary = %#v", commentary)
		}
		if narration := f.Events(run.ID, activity.EventTurnNarration); len(narration) != 0 {
			t.Fatalf("turn.narration = %#v", narration)
		}
		messages := f.Messages(conversation.ID)
		if len(messages) != 2 || messages[1].Content != "Both issues are open." {
			t.Fatalf("channel = %s", looptest.DescribeMessages(messages))
		}
	})
}

// Text next to a control call that speaks for itself is not a spoken
// update: ask_user, task starts and progress reports say their own line.
func TestSpokenUpdateSkipsControlCallsThatSpeak(t *testing.T) {
	looptest.EachStore(t, "spoken_updates_control", func(t *testing.T, store models.KernelStore) {
		f := looptest.NewFixture(t, store, looptest.WithRules(
			&looptest.ModelRule{Name: "report", Times: 1, Reply: func(v looptest.StepView) models.ModelStepResult {
				return looptest.Act("Starting on it.",
					looptest.Call(string(models.ControlToolReportProgress), map[string]any{"summary": "Looking into issue 4."}),
					looptest.Call(looptest.GovernedTool(v, "lookup"), map[string]any{"id": "4"}))
			}},
			&looptest.ModelRule{Name: "answer", Reply: func(looptest.StepView) models.ModelStepResult { return looptest.Say("Issue 4 is open.") }},
		))
		_, run := f.StartChatIn("Is issue 4 open?", spokenturn.ResponseMode)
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

// A Run nobody is waiting on (an objective Run here) gets no spoken
// update: its steps' text stays narration.
func TestWorkRunHasNoSpokenUpdate(t *testing.T) {
	looptest.EachStore(t, "spoken_updates_work", func(t *testing.T, store models.KernelStore) {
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
	})
}

// A typed chat has no spoken update: its first step's lead text is that
// step's narration (turn.narration), never turn.commentary, exactly as
// before speak first existed, and its step prompt is byte-identical to
// testdata/typed_chat_first_step.json, recorded from the code before speak
// first (openseal 2b585608^). Set OPENSEAL_UPDATE_GOLDEN=1 to rewrite it.
func TestTypedChatFirstStepIsNarration(t *testing.T) {
	const lead = "Let me look up issue 4."
	looptest.EachStore(t, "typed_chat_narration", func(t *testing.T, store models.KernelStore) {
		f := looptest.NewFixture(t, store, looptest.WithRules(
			&looptest.ModelRule{Name: "lookup", Times: 1, Reply: func(v looptest.StepView) models.ModelStepResult {
				return looptest.Act(lead, looptest.Call(looptest.GovernedTool(v, "lookup"), map[string]any{"id": "4"}))
			}},
			&looptest.ModelRule{Name: "answer", Reply: func(looptest.StepView) models.ModelStepResult { return looptest.Say("Issue 4 is open.") }},
		))
		_, run := f.StartChat("Is issue 4 open?")
		f.Dispatch.On("lookup", func(agentrun.ActionDispatchInput) (map[string]interface{}, error) {
			return map[string]interface{}{"status": "open"}, nil
		})
		f.MustStatus(f.DriveToRest(run.ID, 3), models.AgentRunStatusCompleted)
		if commentary := f.Events(run.ID, activity.EventTurnCommentary); len(commentary) != 0 {
			t.Fatalf("a typed chat opened: %#v", commentary)
		}
		steps := f.SortedSteps(run.ID)
		narration := f.Events(run.ID, activity.EventTurnNarration)
		if steps[0].OutputSummary != lead || len(narration) != 1 || narration[0].Summary != lead || narration[0].TurnID != steps[0].ID {
			t.Fatalf("step 1 narration = %q, events %#v", steps[0].OutputSummary, narration)
		}
		first := f.Model.Calls(models.ModelStepPurposeStep)[0]
		got, err := json.MarshalIndent(map[string]any{"system": first.System, "tools": first.Tools}, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		golden := filepath.Join("testdata", "typed_chat_first_step.json")
		if os.Getenv("OPENSEAL_UPDATE_GOLDEN") == "1" {
			if err := os.MkdirAll("testdata", 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(golden, append(got, '\n'), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		want, err := os.ReadFile(golden)
		if err != nil {
			t.Fatal(err)
		}
		if string(want) != string(got)+"\n" {
			t.Fatalf("typed chat step prompt differs from %s:\n%s", golden, got)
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
