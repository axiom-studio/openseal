package runtime

import (
	"strings"
	"testing"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/presentation"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
	"github.com/axiom-studio/openseal/pkg/runtime/looptest"
)

// A routine occurrence is a chat Run in its chat's lane. It starts from its
// brief and answers through the same delivery as a reply: the file it links
// is stored and attached, and the answer is a new top-level message, not a
// reply to the message that made the routine.
func TestLoopRoutineOccurrenceAnswerAttachesLinkedFileTopLevel(t *testing.T) {
	looptest.EachStore(t, "routine_linked_file", func(t *testing.T, store models.KernelStore) {
		const brief = "Chart this week's signups."
		occurrenceStep := func(v looptest.StepView) bool {
			for _, text := range v.UserTexts() {
				if strings.Contains(text, brief) {
					return true
				}
			}
			return false
		}
		f := looptest.NewFixture(t, store, looptest.WithRules(
			&looptest.ModelRule{Name: "chart", When: occurrenceStep, Times: 1, Reply: func(v looptest.StepView) models.ModelStepResult {
				return looptest.Act("Drawing the chart.", looptest.Call(looptest.GovernedTool(v, "lookup"), map[string]any{"id": "signups"}))
			}},
			&looptest.ModelRule{Name: "report", When: occurrenceStep, Reply: func(looptest.StepView) models.ModelStepResult {
				return looptest.Say("Signups grew 12%.\n\n![Signups](images/signups.png)")
			}},
			&looptest.ModelRule{Name: "chat", Reply: func(looptest.StepView) models.ModelStepResult {
				return looptest.Say("Done, you will get it every Monday.")
			}},
		))
		f.Dispatch.On("lookup", func(agentrun.ActionDispatchInput) (map[string]interface{}, error) {
			return map[string]interface{}{"artifactRefs": []interface{}{
				map[string]interface{}{"id": "signups-png", "version": 2, "path": "images/signups.png"},
			}}, nil
		})
		conversation, created := routineOccurrence(f, "chart the signups every monday", brief)
		done := f.DriveToRest(created.ID, 4)
		f.MustStatus(done, models.AgentRunStatusCompleted)

		var answer *models.ChannelMessage
		for _, m := range portAgentMessages(f, conversation.ID) {
			if strings.Contains(m.Content, "Signups grew 12%") {
				answer = m
			}
		}
		if answer == nil {
			t.Fatalf("no occurrence answer in %s", looptest.DescribeMessages(f.Messages(conversation.ID)))
		}
		if want := "Signups grew 12%.\n\n![Signups](" + presentation.ArtifactContentURL("signups-png", 2) + ")"; answer.Content != want {
			t.Fatalf("answer = %q, want %q", answer.Content, want)
		}
		if answer.ReplyToMessageID != "" || answer.ResolvesMessageID != "" || answer.ThreadRootID != "" {
			t.Fatalf("answer is not top-level: reply %q resolves %q thread %q", answer.ReplyToMessageID, answer.ResolvesMessageID, answer.ThreadRootID)
		}
		want := []models.ConversationReference{
			{Kind: models.ConversationReferenceRun, ID: created.ID},
			{Kind: models.ConversationReferenceArtifact, ID: "signups-png", Version: 2},
		}
		if got := answer.References; len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
			t.Fatalf("references = %#v, want %#v", got, want)
		}
	})
}

// A routine occurrence with nothing to report finishes silent and posts
// nothing, through the same delivery.
func TestLoopRoutineOccurrenceSilentPostsNothing(t *testing.T) {
	looptest.EachStore(t, "routine_silent", func(t *testing.T, store models.KernelStore) {
		const brief = "Tell me if a new invoice arrived."
		f := looptest.NewFixture(t, store, looptest.WithRules(
			&looptest.ModelRule{Name: "quiet", When: func(v looptest.StepView) bool {
				for _, text := range v.UserTexts() {
					if strings.Contains(text, brief) {
						return true
					}
				}
				return false
			}, Reply: func(looptest.StepView) models.ModelStepResult { return looptest.Say("") }},
			&looptest.ModelRule{Name: "chat", Reply: func(looptest.StepView) models.ModelStepResult {
				return looptest.Say("I will check every morning.")
			}},
		))
		conversation, created := routineOccurrence(f, "check for new invoices every morning", brief)
		before := len(f.Messages(conversation.ID))
		done := f.DriveToRest(created.ID, 4)
		f.MustStatus(done, models.AgentRunStatusCompleted)
		if done.Output[agentrun.FinalOutputSilentKey] != true {
			t.Fatalf("output = %#v, want silent", done.Output)
		}
		if after := f.Messages(conversation.ID); len(after) != before {
			t.Fatalf("a silent occurrence posted %s", looptest.DescribeMessages(after[before:]))
		}
	})
}

// routineOccurrence makes a chat in which the person asks for a routine,
// lets the Agent answer, and creates one occurrence as
// startActivationOccurrence does: a chat Run in the chat's lane whose trigger
// is the message that made the routine.
func routineOccurrence(f *looptest.Fixture, request, brief string) (*models.Conversation, *models.AgentRun) {
	f.T.Helper()
	conversation, chat := f.StartChat(request)
	f.MustStatus(f.DriveToRest(chat.ID, 3), models.AgentRunStatusCompleted)
	made, _ := f.MustRun(chat.ID).Context[models.ConversationRunTriggerIDContextKey].(string)
	lane := models.ConversationRunLane(conversation.ID, "", looptest.FixtureAgent)
	created, err := f.Portfolio.CreateAgentRun(f.Ctx, models.CreateAgentRunRequest{
		Scope: f.Scope, Kind: models.RunKindConversation, Owner: models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: looptest.FixtureAgent},
		AssignedAgentID: looptest.FixtureAgent, ActingUser: looptest.FixtureUser, Goal: brief, Source: models.RunSourceSchedule,
		ConcurrencyKey: lane, SessionID: models.ConversationSessionID(f.Scope, lane),
		Context: map[string]interface{}{
			models.ConversationRunConversationIDContextKey: conversation.ID, models.ConversationRunTriggerIDContextKey: made,
			models.ScheduledTaskContextKey: true,
		},
	})
	if err != nil {
		f.T.Fatal(err)
	}
	return conversation, created
}
