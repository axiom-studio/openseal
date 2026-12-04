package runtime

// Provisional call turns on the real run loop: a Run started by a turn
// posted before its speaker finished thinks at once, but its tool calls and
// its reply wait until the turn is confirmed. Withdrawing the turn cancels
// the Run before it acts; confirming with other words cancels it and answers
// the committed words instead.

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
	"github.com/axiom-studio/openseal/pkg/runtime/callsession"
	runtimeconversation "github.com/axiom-studio/openseal/pkg/runtime/conversation"
	"github.com/axiom-studio/openseal/pkg/runtime/looptest"
	"github.com/axiom-studio/openseal/pkg/runtime/runloop"
)

// callFixtureConversations posts through the fixture's conversation service
// and schedules what a post starts, as the Engine does.
type callFixtureConversations struct{ f *looptest.Fixture }

func (c callFixtureConversations) GetConversation(ctx context.Context, scope models.Scope, id string) (*models.Conversation, error) {
	return c.f.Convs.GetConversation(ctx, scope, id)
}

func (c callFixtureConversations) GetChannelMessage(ctx context.Context, scope models.Scope, conversationID, messageID string) (*models.ChannelMessage, error) {
	return c.f.Convs.GetChannelMessage(ctx, scope, conversationID, messageID)
}

func (c callFixtureConversations) ListChannelMessages(ctx context.Context, filter models.ChannelMessageFilter) ([]*models.ChannelMessage, error) {
	return c.f.Convs.ListChannelMessages(ctx, filter)
}

func (c callFixtureConversations) PostChannelMessage(ctx context.Context, req runtimeconversation.PostChannelMessageRequest) (*models.ChannelMessageCommitResult, error) {
	posted, err := c.f.Convs.PostChannelMessage(ctx, req)
	if err != nil {
		return nil, err
	}
	scheduled, _, err := c.f.Scheduler.ScheduleMessage(ctx, posted.Message.Scope, posted.Message.ConversationID, posted.Message.ID)
	if err != nil {
		return nil, err
	}
	if scheduled != nil {
		posted.Run = scheduled.Run
	}
	return posted, nil
}

type callFixtureRuns struct{ f *looptest.Fixture }

func (r callFixtureRuns) ListAgentRuns(ctx context.Context, filter models.AgentRunFilter) ([]*models.AgentRun, error) {
	return r.f.Chats.ListAgentRuns(ctx, filter)
}

func (r callFixtureRuns) GetAgentRun(ctx context.Context, scope models.Scope, runID string) (*models.AgentRun, error) {
	return r.f.Chats.GetAgentRun(ctx, scope, runID)
}

func (r callFixtureRuns) CommandAgentRun(ctx context.Context, req agentrun.CommandRequest) (*agentrun.CommandResult, error) {
	return agentrun.NewRunCommandService(r.f.Chats, models.WithClock(r.f.Clock.Now)).CommandAgentRun(ctx, req)
}

type callScenario struct {
	f            *looptest.Fixture
	calls        *callsession.Service
	conversation *models.Conversation
	session      string
}

func newCallScenario(t *testing.T, f *looptest.Fixture) *callScenario {
	t.Helper()
	calls, err := callsession.New(f.Chats, callFixtureConversations{f}, callsession.NewRunCanceller(callFixtureRuns{f}), models.WithClock(f.Clock.Now))
	if err != nil {
		t.Fatal(err)
	}
	conversation, _, err := f.Convs.CreateConversation(f.Ctx, runtimeconversation.CreateConversationRequest{
		Scope: f.Scope, Owner: models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: looptest.FixtureAgent}, Title: "Call", IdempotencyKey: "call-chat",
	})
	if err != nil {
		t.Fatal(err)
	}
	ana := models.ConversationParticipant{Type: models.ConversationParticipantUser, ID: looptest.FixtureUser}
	if _, err := calls.Start(f.Ctx, callsession.StartRequest{
		Scope: f.Scope, ConversationID: conversation.ID, CallSessionID: "call-1", Kind: models.CallSessionCall, StartedBy: ana,
		ExpectedRevision: conversation.Revision,
		Line: callsession.Line{Sender: models.ConversationParticipant{Type: models.ConversationParticipantService, ID: models.VoiceCallCoordinatorParticipantID},
			Content: "Voice call started.", IdempotencyKey: "call-1:start"},
	}); err != nil {
		t.Fatal(err)
	}
	return &callScenario{f: f, calls: calls, conversation: conversation, session: "call-1"}
}

func (s *callScenario) provisional(t *testing.T, text, key string) (*models.ChannelMessage, *models.AgentRun) {
	t.Helper()
	current, err := s.f.Convs.GetConversation(s.f.Ctx, s.f.Scope, s.conversation.ID)
	if err != nil {
		t.Fatal(err)
	}
	posted, err := s.calls.PostTurn(s.f.Ctx, callsession.TurnRequest{CallSessionID: s.session, Provisional: true, Message: runtimeconversation.PostChannelMessageRequest{
		Scope: s.f.Scope, ConversationID: s.conversation.ID, ExpectedRevision: current.Revision,
		Sender: models.ConversationParticipant{Type: models.ConversationParticipantUser, ID: looptest.FixtureUser}, Intent: models.MessageIntentQuestion,
		Content: text, Audience: models.ConversationAudience{Kind: models.ConversationAudienceChannel}, IdempotencyKey: key,
	}})
	if err != nil || posted.Run == nil {
		t.Fatalf("post provisional turn = %#v, %v", posted, err)
	}
	return posted.Message, posted.Run
}

// claimInBackground drives one claim of runID and reports its exit.
func claimInBackground(f *looptest.Fixture, runID string) <-chan runloop.Exit {
	done := make(chan runloop.Exit, 1)
	claimed := f.Claim(runID)
	binding := f.Binding(claimed)
	if binding.Session != nil && claimed.SessionID != binding.Session.ID {
		claimed = f.MustRun(runID)
	}
	go func() {
		done <- f.Loop.Drive(f.Ctx, runloop.Claim{Run: claimed, WorkerID: f.WorkerID, Binding: binding})
	}()
	return done
}

// stillHeld fails the test when the claim ended or anything acted.
func stillHeld(t *testing.T, f *looptest.Fixture, done <-chan runloop.Exit, runID, conversationID string) {
	t.Helper()
	select {
	case exit := <-done:
		t.Fatalf("the held claim ended: %s %v", exit.Reason, exit.Err)
	case <-time.After(300 * time.Millisecond):
	}
	if got := heldReports(f, runID); got != 0 {
		t.Fatalf("%d actions ran before the turn was confirmed", got)
	}
	if replies := f.AgentReplies(conversationID); len(replies) != 0 {
		t.Fatalf("replied before the turn was confirmed: %q", replies)
	}
}

// heldReport is the action a call turn's Run takes before it answers: the
// voice has control tools only, so it reports progress, which the person
// hears (turn.commentary).
const heldReport = "Looking it up."

// heldReports counts the Run's heldReport updates.
func heldReports(f *looptest.Fixture, runID string) int {
	n := 0
	for _, event := range f.Events(runID, "turn.commentary") {
		if event.Summary == heldReport {
			n++
		}
	}
	return n
}

func lookupThenAnswer() looptest.Option {
	return looptest.WithRules(
		&looptest.ModelRule{Name: "report", When: stepPurpose, Times: 1, Reply: func(looptest.StepView) models.ModelStepResult {
			return looptest.Act("Checking.", looptest.Call(string(models.ControlToolReportProgress), map[string]any{"summary": heldReport}))
		}},
		&looptest.ModelRule{Name: "answer", When: stepPurpose, Reply: func(v looptest.StepView) models.ModelStepResult {
			return looptest.Say("Done: " + steerText(v.LastUserText()))
		}},
	)
}

func TestCallTurnHoldsToolCallsUntilConfirmed(t *testing.T) {
	looptest.EachStore(t, "call_turn_confirm", func(t *testing.T, store models.KernelStore) {
		f := looptest.NewFixture(t, store, lookupThenAnswer())
		call := newCallScenario(t, f)
		turn, run := call.provisional(t, "look up order seven", "turn-1")

		done := claimInBackground(f, run.ID)
		stillHeld(t, f, done, run.ID, call.conversation.ID)
		if steps := len(f.Model.Calls(models.ModelStepPurposeStep)); steps != 1 {
			t.Fatalf("model steps while held = %d, want the first step to run", steps)
		}
		if _, err := call.calls.Confirm(f.Ctx, callsession.ConfirmRequest{
			Scope: f.Scope, ConversationID: call.conversation.ID, CallSessionID: call.session, MessageID: turn.ID, Content: "look up order seven",
		}); err != nil {
			t.Fatal(err)
		}
		<-done
		finished := f.MustRun(run.ID)
		if finished.Status == models.AgentRunStatusQueued {
			finished = f.DriveToRest(run.ID, 4)
		}
		f.MustStatus(finished, models.AgentRunStatusCompleted)
		if got := heldReports(f, run.ID); got != 1 {
			t.Fatalf("actions after confirm = %d, want 1", got)
		}
		replies := replyMessages(f, call.conversation.ID)
		if len(replies) != 1 || replies[0].CallSessionID != call.session || replies[0].ResponseMode != "spoken" {
			t.Fatalf("replies = %#v", replies)
		}
	})
}

func TestCallTurnHoldsTheReplyUntilConfirmed(t *testing.T) {
	looptest.EachStore(t, "call_turn_reply", func(t *testing.T, store models.KernelStore) {
		f := looptest.NewFixture(t, store, looptest.WithRules(&looptest.ModelRule{Name: "answer", When: stepPurpose, Reply: func(v looptest.StepView) models.ModelStepResult {
			return looptest.Say("It is sunny.")
		}}))
		call := newCallScenario(t, f)
		turn, run := call.provisional(t, "what's the weather", "turn-1")

		done := claimInBackground(f, run.ID)
		stillHeld(t, f, done, run.ID, call.conversation.ID)
		if _, err := call.calls.Confirm(f.Ctx, callsession.ConfirmRequest{
			Scope: f.Scope, ConversationID: call.conversation.ID, CallSessionID: call.session, MessageID: turn.ID, Content: "what's the weather",
		}); err != nil {
			t.Fatal(err)
		}
		<-done
		f.MustStatus(f.MustRun(run.ID), models.AgentRunStatusCompleted)
		if replies := f.AgentReplies(call.conversation.ID); !slices.Equal(replies, []string{"It is sunny."}) {
			t.Fatalf("replies = %q", replies)
		}
	})
}

func TestWithdrawnCallTurnNeverActs(t *testing.T) {
	looptest.EachStore(t, "call_turn_withdraw", func(t *testing.T, store models.KernelStore) {
		f := looptest.NewFixture(t, store, lookupThenAnswer())
		call := newCallScenario(t, f)
		turn, run := call.provisional(t, "delete order seven", "turn-1")

		done := claimInBackground(f, run.ID)
		stillHeld(t, f, done, run.ID, call.conversation.ID)
		if _, err := call.calls.Withdraw(f.Ctx, callsession.WithdrawRequest{
			Scope: f.Scope, ConversationID: call.conversation.ID, CallSessionID: call.session, MessageID: turn.ID,
		}); err != nil {
			t.Fatal(err)
		}
		<-done
		f.MustStatus(f.MustRun(run.ID), models.AgentRunStatusCanceled)
		if got := heldReports(f, run.ID); got != 0 {
			t.Fatalf("a withdrawn turn ran %d actions", got)
		}
		for _, message := range f.Messages(call.conversation.ID) {
			if message.ID == turn.ID {
				t.Fatal("the withdrawn turn is still listed")
			}
		}
		if replies := f.AgentReplies(call.conversation.ID); len(replies) != 0 {
			t.Fatalf("a withdrawn turn was answered: %q", replies)
		}
	})
}

func TestCallTurnConfirmedWithOtherWordsIsAnsweredAgain(t *testing.T) {
	looptest.EachStore(t, "call_turn_replace", func(t *testing.T, store models.KernelStore) {
		f := looptest.NewFixture(t, store, lookupThenAnswer())
		call := newCallScenario(t, f)
		turn, run := call.provisional(t, "look up order", "turn-1")

		done := claimInBackground(f, run.ID)
		stillHeld(t, f, done, run.ID, call.conversation.ID)
		confirmed, err := call.calls.Confirm(f.Ctx, callsession.ConfirmRequest{
			Scope: f.Scope, ConversationID: call.conversation.ID, CallSessionID: call.session, MessageID: turn.ID, Content: "look up order seventeen",
		})
		if err != nil || !confirmed.Replaced || confirmed.Message.Content != "look up order seventeen" || confirmed.Message.Provisional ||
			confirmed.Message.CallSessionID != call.session {
			t.Fatalf("confirm = %#v, %v", confirmed, err)
		}
		<-done
		f.MustStatus(f.MustRun(run.ID), models.AgentRunStatusCanceled)
		if got := heldReports(f, run.ID); got != 0 {
			t.Fatalf("the replaced turn ran %d actions", got)
		}
		var again *models.AgentRun
		for _, candidate := range f.ConversationRuns(call.conversation.ID) {
			if trigger, _ := candidate.Context[models.ConversationRunTriggerIDContextKey].(string); trigger == confirmed.Message.ID {
				again = candidate
			}
		}
		if again == nil {
			t.Fatal("the committed words started no Run")
		}
		f.MustStatus(f.DriveToRest(again.ID, 4), models.AgentRunStatusCompleted)
		if replies := f.AgentReplies(call.conversation.ID); !slices.Equal(replies, []string{"Done: look up order seventeen"}) {
			t.Fatalf("replies = %q", replies)
		}
	})
}

func replyMessages(f *looptest.Fixture, conversationID string) []*models.ChannelMessage {
	var replies []*models.ChannelMessage
	for _, message := range f.Messages(conversationID) {
		if message.Sender.Type == models.ConversationParticipantAgent {
			replies = append(replies, message)
		}
	}
	return replies
}
