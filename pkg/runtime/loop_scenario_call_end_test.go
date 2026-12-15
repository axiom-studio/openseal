package runtime

// Ending a call ends the work it started: the voice Run a call turn started
// and the subagent it handed the work to are canceled when the call ends,
// while a Run a typed message started in the same chat keeps going.

import (
	"testing"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/callsession"
	runtimeconversation "github.com/axiom-studio/openseal/pkg/runtime/conversation"
	"github.com/axiom-studio/openseal/pkg/runtime/looptest"
	"github.com/axiom-studio/openseal/pkg/runtime/runloop"
)

func TestEndingACallCancelsTheWorkItStarted(t *testing.T) {
	looptest.EachStore(t, "call_end_cancels", func(t *testing.T, store models.KernelStore) {
		startedSubagent := func(v looptest.StepView) bool {
			_, _, ok := v.ToolResult(string(models.ControlToolStartSubagents))
			return ok
		}
		c := newChildFixture(t, store, looptest.WithRules(
			&looptest.ModelRule{Name: "subagent", When: isForkBranch, Reply: func(looptest.StepView) models.ModelStepResult {
				return looptest.Say("order seven shipped")
			}},
			&looptest.ModelRule{Name: "hand off", When: func(v looptest.StepView) bool { return notParent(v) && !startedSubagent(v) },
				Reply: func(looptest.StepView) models.ModelStepResult {
					return looptest.Act("On it.", childStartCall(true, "look up order seven"))
				}},
			&looptest.ModelRule{Name: "wait", When: notParent, Reply: func(looptest.StepView) models.ModelStepResult {
				return looptest.Act("", looptest.Call(string(models.ControlToolWaitSubagents), map[string]any{}))
			}},
		))
		call := newCallScenario(t, c.Fixture)
		ana := models.ConversationParticipant{Type: models.ConversationParticipantUser, ID: looptest.FixtureUser}
		post := func(req runtimeconversation.PostChannelMessageRequest) *models.ChannelMessageCommitResult {
			t.Helper()
			current, err := c.Convs.GetConversation(c.Ctx, c.Scope, call.conversation.ID)
			if err != nil {
				t.Fatal(err)
			}
			req.Scope, req.ConversationID, req.ExpectedRevision, req.Sender = c.Scope, call.conversation.ID, current.Revision, ana
			req.Intent, req.Audience = models.MessageIntentQuestion, models.ConversationAudience{Kind: models.ConversationAudienceChannel}
			posted, err := callFixtureConversations{c.Fixture}.PostChannelMessage(c.Ctx, req)
			if err != nil || posted.Run == nil {
				t.Fatalf("post %q = %#v, %v", req.Content, posted, err)
			}
			return posted
		}

		// The voice hands the lookup to a subagent and waits for it.
		turn, err := call.calls.PostTurn(c.Ctx, callsession.TurnRequest{CallSessionID: call.session, Message: runtimeconversation.PostChannelMessageRequest{
			Scope: c.Scope, ConversationID: call.conversation.ID, ExpectedRevision: c.revision(t, call.conversation.ID), Sender: ana,
			Intent: models.MessageIntentQuestion, Content: "look up order seven",
			Audience: models.ConversationAudience{Kind: models.ConversationAudienceChannel}, IdempotencyKey: "turn-1",
		}})
		if err != nil || turn.Run == nil {
			t.Fatalf("post turn = %#v, %v", turn, err)
		}
		voice := turn.Run
		if exit, _ := c.drive(voice.ID); exit.Reason != runloop.ExitParked {
			t.Fatalf("voice exit = %s", exit.Reason)
		}
		subagents := c.children(voice.ID)
		if waiting := c.MustRun(voice.ID); waiting.Status != models.AgentRunStatusWaitingForDependency || len(subagents) != 1 ||
			models.IsTerminalAgentRunStatus(subagents[0].Status) {
			t.Fatalf("voice %s with subagents %v", waiting.Status, subagents)
		}
		// Typed in a thread of the same chat: its own Run, not the call's.
		typed := post(runtimeconversation.PostChannelMessageRequest{Content: "draft the weekly report", StartThread: true, IdempotencyKey: "typed"}).Run

		if _, err := call.calls.End(c.Ctx, callsession.EndRequest{
			Scope: c.Scope, ConversationID: call.conversation.ID, CallSessionID: call.session, Reason: "hangup",
			ExpectedRevision: c.revision(t, call.conversation.ID),
			Line: callsession.Line{Sender: models.ConversationParticipant{Type: models.ConversationParticipantService, ID: models.VoiceCallCoordinatorParticipantID},
				Content: "Voice call ended.", IdempotencyKey: "call-1:end"},
		}); err != nil {
			t.Fatal(err)
		}
		c.MustStatus(c.MustRun(voice.ID), models.AgentRunStatusCanceled)
		c.MustStatus(c.MustRun(subagents[0].ID), models.AgentRunStatusCanceled)
		if after := c.MustRun(typed.ID); after.Status != models.AgentRunStatusQueued {
			t.Fatalf("the typed Run is %s after the call ended", after.Status)
		}
	})
}

func (c *childFixture) revision(t *testing.T, conversationID string) int64 {
	t.Helper()
	current, err := c.Convs.GetConversation(c.Ctx, c.Scope, conversationID)
	if err != nil {
		t.Fatal(err)
	}
	return current.Revision
}
