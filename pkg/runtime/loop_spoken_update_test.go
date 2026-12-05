package runtime

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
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
// is heard twice. Here the voice hands the work to a subagent ("On it.")
// and then waits for it. Nothing new happened while it waits, so the text
// of the waiting step ("Almost there.") stays narration and is not heard.
func TestSpokenUpdatesAreCommentaryBeforeEachStepsTools(t *testing.T) {
	const opening = "On it, give me a moment."
	const later = "Almost there."
	looptest.EachStore(t, "spoken_updates_chat", func(t *testing.T, store models.KernelStore) {
		var c *childFixture
		var parentID string
		var heard []string
		c = newChildFixture(t, store, looptest.WithRules(
			&looptest.ModelRule{Name: "subagent", When: isForkBranch, Reply: func(looptest.StepView) models.ModelStepResult {
				// The voice's first update is out before its subagent works.
				for _, event := range c.Events(parentID, activity.EventTurnCommentary) {
					heard = append(heard, event.Summary)
				}
				return looptest.Say("issue 4 is open")
			}},
			&looptest.ModelRule{Name: "open", Times: 1, When: notParent, Reply: func(looptest.StepView) models.ModelStepResult {
				return looptest.Act(opening, childStartCall(true, "check issue 4"))
			}},
			&looptest.ModelRule{Name: "wait", Times: 1, When: notParent, Reply: func(looptest.StepView) models.ModelStepResult {
				return looptest.Act(later, looptest.Call(string(models.ControlToolWaitSubagents), map[string]any{}))
			}},
			&looptest.ModelRule{Name: "answer", When: notParent, Reply: func(looptest.StepView) models.ModelStepResult { return looptest.Say("Issue 4 is open.") }},
		))
		conversation, run := c.StartChatIn("Is issue 4 open?", spokenturn.ResponseMode)
		parentID = run.ID
		c.work(10)
		c.MustStatus(c.MustRun(run.ID), models.AgentRunStatusCompleted)
		if !slices.Equal(heard, []string{opening}) {
			t.Fatalf("updates out before the subagent worked = %q", heard)
		}
		steps := c.SortedSteps(run.ID)
		if len(steps) != 3 || steps[0].OutputSummary != "" || steps[1].OutputSummary != later {
			t.Fatalf("step summaries = %q", stepSummaries(steps))
		}
		commentary := c.Events(run.ID, activity.EventTurnCommentary)
		if len(commentary) != 1 || commentary[0].Summary != opening || commentary[0].TurnID != steps[0].ID {
			t.Fatalf("turn.commentary = %#v", commentary)
		}
		if narration := c.Events(run.ID, activity.EventTurnNarration); len(narration) != 1 || narration[0].Summary != later {
			t.Fatalf("turn.narration = %#v", narration)
		}
		replies := agentReplies(c.Fixture, conversation.ID)
		if len(replies) != 1 || replies[0].Content != "Issue 4 is open." {
			t.Fatalf("channel = %s", looptest.DescribeMessages(c.Messages(conversation.ID)))
		}
		// The last update was said before the result came back, so it did
		// not say the answer: the call speaks the answer.
		if replies[0].SummaryUpdateID != "" {
			t.Fatalf("answer marked as said by update %s", replies[0].SummaryUpdateID)
		}
	})
}

// The voice says the result as an update (turn_report_progress) and then
// posts the full answer: the answer names that update (SummaryUpdateID), so
// a call speaks the update and only shows the answer.
func TestSpokenSummaryUpdateMarksTheAnswer(t *testing.T) {
	const short = "There are 3 boxes."
	looptest.EachStore(t, "spoken_summary_update", func(t *testing.T, store models.KernelStore) {
		c := newChildFixture(t, store, looptest.WithRules(
			&looptest.ModelRule{Name: "subagent", When: isForkBranch, Reply: func(looptest.StepView) models.ModelStepResult {
				return looptest.Say("2 boxes in the north wing, 1 in the south")
			}},
			&looptest.ModelRule{Name: "hand off", Times: 1, When: notParent, Reply: func(looptest.StepView) models.ModelStepResult {
				return looptest.Act("On it.", childStartCall(true, "count the boxes"))
			}},
			&looptest.ModelRule{Name: "wait", Times: 1, When: notParent, Reply: func(looptest.StepView) models.ModelStepResult {
				return looptest.Act("", looptest.Call(string(models.ControlToolWaitSubagents), map[string]any{}))
			}},
			&looptest.ModelRule{Name: "say the result", Times: 1, When: notParent, Reply: func(looptest.StepView) models.ModelStepResult {
				return looptest.Act("", looptest.Call(string(models.ControlToolReportProgress), map[string]any{"summary": short}))
			}},
			&looptest.ModelRule{Name: "full answer", When: notParent, Reply: func(looptest.StepView) models.ModelStepResult {
				return looptest.Say("There are 3 boxes: 2 in the north wing and 1 in the south.")
			}},
		))
		conversation, run := c.StartChatIn("How many boxes are there?", spokenturn.ResponseMode)
		c.work(10)
		c.MustStatus(c.MustRun(run.ID), models.AgentRunStatusCompleted)
		var said string
		for _, event := range c.Events(run.ID, activity.EventTurnCommentary) {
			if event.Summary == short {
				said = event.ID
			}
		}
		replies := agentReplies(c.Fixture, conversation.ID)
		if said == "" || len(replies) != 1 || replies[0].SummaryUpdateID != said || replies[0].ResponseMode != spokenturn.ResponseMode {
			t.Fatalf("summary update %q, replies %#v", said, replies)
		}
	})
}

// A plain spoken answer has no summary update: the call speaks it.
func TestPlainSpokenAnswerHasNoSummaryUpdate(t *testing.T) {
	looptest.EachStore(t, "spoken_plain_answer", func(t *testing.T, store models.KernelStore) {
		f := looptest.NewFixture(t, store, looptest.WithRules(
			&looptest.ModelRule{Name: "answer", Reply: func(looptest.StepView) models.ModelStepResult { return looptest.Say("Hi, I am here.") }},
		))
		conversation, run := f.StartChatIn("Are you there?", spokenturn.ResponseMode)
		f.MustStatus(f.DriveToRest(run.ID, 3), models.AgentRunStatusCompleted)
		replies := agentReplies(f, conversation.ID)
		if len(replies) != 1 || replies[0].SummaryUpdateID != "" {
			t.Fatalf("replies = %#v", replies)
		}
	})
}

func agentReplies(f *looptest.Fixture, conversationID string) []*models.ChannelMessage {
	var replies []*models.ChannelMessage
	for _, message := range f.Messages(conversationID) {
		if message.Sender.Type == models.ConversationParticipantAgent {
			replies = append(replies, message)
		}
	}
	return replies
}

// Text next to a control call that speaks for itself is not a spoken
// update: a progress report says its own line.
func TestSpokenUpdateSkipsControlCallsThatSpeak(t *testing.T) {
	looptest.EachStore(t, "spoken_updates_control", func(t *testing.T, store models.KernelStore) {
		f := looptest.NewFixture(t, store, looptest.WithRules(
			&looptest.ModelRule{Name: "report", Times: 1, Reply: func(looptest.StepView) models.ModelStepResult {
				return looptest.Act("Starting on it.",
					looptest.Call(string(models.ControlToolReportProgress), map[string]any{"summary": "Looking into issue 4."}))
			}},
			&looptest.ModelRule{Name: "answer", Reply: func(looptest.StepView) models.ModelStepResult { return looptest.Say("Issue 4 is open.") }},
		))
		_, run := f.StartChatIn("Is issue 4 open?", spokenturn.ResponseMode)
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

// While its subagent works, the voice answers what the person just said
// beside its next wait: that step took in the new message, so its text is a
// spoken update. The wait before the message had nothing new to say, so its
// text stays narration.
func TestSpokenWaitSpeaksOnlyAfterANewMessage(t *testing.T) {
	looptest.EachStore(t, "spoken_wait_message", func(t *testing.T, store models.KernelStore) {
		c := newChildFixture(t, store, looptest.WithRules(
			&looptest.ModelRule{Name: "subagent", When: isForkBranch, Reply: func(looptest.StepView) models.ModelStepResult {
				return looptest.Say("3 boxes")
			}},
			&looptest.ModelRule{Name: "start", Times: 1, When: notParent, Reply: func(looptest.StepView) models.ModelStepResult {
				return looptest.Act("On it.", childStartCall(true, "count boxes"))
			}},
			&looptest.ModelRule{Name: "wait", Times: 1, When: notParent, Reply: func(looptest.StepView) models.ModelStepResult {
				return looptest.Act("I'll use your local time.", looptest.Call(string(models.ControlToolWaitSubagents), map[string]any{}))
			}},
			&looptest.ModelRule{Name: "answer the message, wait again", Times: 1, When: func(v looptest.StepView) bool {
				return notParent(v) && slices.Contains(steerUserTexts(v), "what time is it?")
			}, Reply: func(looptest.StepView) models.ModelStepResult {
				return looptest.Act("It is noon.", looptest.Call(string(models.ControlToolWaitSubagents), map[string]any{"ids": []string{"s1"}}))
			}},
			&looptest.ModelRule{Name: "answer", When: notParent, Reply: func(looptest.StepView) models.ModelStepResult { return looptest.Say("There are 3 boxes.") }},
		))
		conversation, parent := c.StartChatIn("count the boxes please", spokenturn.ResponseMode)
		c.drive(parent.ID)
		children := c.children(parent.ID)
		if len(children) != 1 {
			t.Fatalf("children = %d", len(children))
		}
		child := children[0]
		commands := agentrun.NewRunCommandService(c.Store.(models.RunCommandStore), models.WithClock(c.Clock.Now))
		owner := models.ActivityActor{Type: "user", ID: looptest.FixtureUser}
		if _, err := commands.CommandAgentRun(c.Ctx, agentrun.CommandRequest{Scope: c.Scope, RunID: child.ID, ExpectedRevision: child.Revision, Kind: agentrun.CommandPause, Actor: owner}); err != nil {
			t.Fatalf("pause the subagent: %v", err)
		}
		c.PostUser(conversation.ID, looptest.FixtureUser, "what time is it?")
		c.work(10)
		paused := c.MustRun(child.ID)
		if _, err := commands.CommandAgentRun(c.Ctx, agentrun.CommandRequest{Scope: c.Scope, RunID: child.ID, ExpectedRevision: paused.Revision, Kind: agentrun.CommandResume, Actor: owner}); err != nil {
			t.Fatalf("resume the subagent: %v", err)
		}
		c.work(10)
		c.MustStatus(c.MustRun(parent.ID), models.AgentRunStatusCompleted)
		var said []string
		for _, event := range c.Events(parent.ID, activity.EventTurnCommentary) {
			said = append(said, event.Summary)
		}
		if !slices.Equal(said, []string{"On it.", "It is noon."}) {
			t.Fatalf("spoken updates = %q", said)
		}
		narration := c.Events(parent.ID, activity.EventTurnNarration)
		if len(narration) != 1 || narration[0].Summary != "I'll use your local time." {
			t.Fatalf("turn.narration = %#v", narration)
		}
	})
}
