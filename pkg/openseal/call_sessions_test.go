package openseal

import (
	"context"
	"errors"
	"testing"
)

func TestEngineCallSessionLifecycle(t *testing.T) {
	t.Parallel()
	engine, err := New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { engine.Close() })
	ctx := context.Background()
	scope := Scope{Kind: "local", ID: "calls"}
	seedSpace(t, engine, scope, "")
	conversation, _, err := engine.CreateConversation(ctx, CreateConversationRequest{
		Scope: scope, Owner: ObjectiveOwner{Type: OwnerTypeAgent, ID: "finn"}, Title: "Call", IdempotencyKey: "call-chat",
	})
	if err != nil {
		t.Fatal(err)
	}
	ana := ConversationParticipant{Type: ConversationParticipantUser, ID: "7"}
	service := ConversationParticipant{Type: ConversationParticipantService, ID: VoiceCallCoordinatorParticipantID}
	revision := func() int64 {
		current, err := engine.GetConversation(ctx, scope, conversation.ID)
		if err != nil {
			t.Fatal(err)
		}
		return current.Revision
	}
	started, err := engine.StartCallSession(ctx, StartCallSessionRequest{
		Scope: scope, ConversationID: conversation.ID, CallSessionID: "call-1", Kind: CallSessionCall, StartedBy: ana, ExpectedRevision: revision(),
		Line: CallLine{Sender: service, Content: "Voice call started.", IdempotencyKey: "call-1:start"},
	})
	if err != nil || started.Message.Message.CallSessionID != "call-1" {
		t.Fatalf("start = %#v, %v", started, err)
	}
	turn, err := engine.PostCallTurn(ctx, PostCallTurnRequest{CallSessionID: "call-1", Provisional: true, Message: PostChannelMessageRequest{
		Scope: scope, ConversationID: conversation.ID, ExpectedRevision: revision(), Sender: ana, Intent: MessageIntentQuestion,
		Content: "never mind", Audience: ConversationAudience{Kind: ConversationAudienceChannel}, IdempotencyKey: "turn-1",
	}})
	if err != nil || !turn.Message.Provisional {
		t.Fatalf("turn = %#v, %v", turn, err)
	}
	withdrawn, err := engine.WithdrawCallTurn(ctx, WithdrawCallTurnRequest{Scope: scope, ConversationID: conversation.ID, CallSessionID: "call-1", MessageID: turn.Message.ID})
	if err != nil || withdrawn.State != CallTurnWithdrawn {
		t.Fatalf("withdraw = %#v, %v", withdrawn, err)
	}
	if turn.Run != nil {
		run, err := engine.GetAgentRun(ctx, scope, turn.Run.ID)
		if err != nil || run.Status != AgentRunStatusCanceled {
			t.Fatalf("the withdrawn turn's run = %#v, %v", run, err)
		}
	}
	ended, err := engine.EndCallSession(ctx, EndCallSessionRequest{
		Scope: scope, ConversationID: conversation.ID, CallSessionID: "call-1", Reason: "hangup", ExpectedRevision: revision(),
		Line: CallLine{Sender: service, Content: "Voice call ended.", IdempotencyKey: "call-1:end"},
	})
	if err != nil || ended.Session.Status != CallSessionEnded || ended.Session.Summary.Turns != 0 {
		t.Fatalf("end = %#v, %v", ended, err)
	}
	listed, err := engine.ListCallSessions(ctx, ListCallSessionsRequest{Scope: scope, StartedBy: &ana})
	if err != nil || len(listed.Sessions) != 1 || listed.Sessions[0].ID != "call-1" {
		t.Fatalf("list = %#v, %v", listed, err)
	}
	transcript, err := engine.ReadCallTranscript(ctx, CallTranscriptRequest{Scope: scope, ConversationID: conversation.ID, CallSessionID: "call-1"})
	if err != nil || len(transcript.Entries) != 0 {
		t.Fatalf("transcript of a call whose only turn was withdrawn = %#v, %v", transcript, err)
	}
	if found, err := engine.FindCallSession(ctx, scope, "call-1"); err != nil || found.ConversationID != conversation.ID {
		t.Fatalf("find = %#v, %v", found, err)
	}
	if _, err := engine.GetCallSession(ctx, scope, "another-chat", "call-1"); !errors.Is(err, ErrCallSessionNotFound) {
		t.Fatalf("session read through another conversation: %v", err)
	}
}

// A call placed from the person's computer carries that computer on its
// greeting and every turn; the kernel's own end line does not.
func TestEngineCallSessionSentFromComputer(t *testing.T) {
	t.Parallel()
	engine, err := New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { engine.Close() })
	ctx := context.Background()
	scope := Scope{Kind: "local", ID: "calls-from-computer"}
	seedSpace(t, engine, scope, "")
	conversation, _, err := engine.CreateConversation(ctx, CreateConversationRequest{
		Scope: scope, Owner: ObjectiveOwner{Type: OwnerTypeAgent, ID: "finn"}, Title: "Call", IdempotencyKey: "call-chat",
	})
	if err != nil {
		t.Fatal(err)
	}
	ana := ConversationParticipant{Type: ConversationParticipantUser, ID: "7"}
	service := ConversationParticipant{Type: ConversationParticipantService, ID: VoiceCallCoordinatorParticipantID}
	revision := func() int64 {
		current, err := engine.GetConversation(ctx, scope, conversation.ID)
		if err != nil {
			t.Fatal(err)
		}
		return current.Revision
	}
	start := StartCallSessionRequest{
		Scope: scope, ConversationID: conversation.ID, CallSessionID: "call-1", Kind: CallSessionCall, StartedBy: ana, ExpectedRevision: revision(),
		SentFromComputerID: "computer-2",
		Line:               CallLine{Sender: service, Initiator: &ana, Content: "Voice call started.", IdempotencyKey: "call-1:start"},
	}
	started, err := engine.StartCallSession(ctx, start)
	if err != nil || started.Session.SentFromComputerID != "computer-2" || started.Message.Message.SentFromComputerID != "computer-2" {
		t.Fatalf("start = %#v, %v", started, err)
	}
	start.SentFromComputerID = "computer-1"
	if _, err := engine.StartCallSession(ctx, start); !errors.Is(err, ErrCallSessionConflict) {
		t.Fatalf("restart from another computer = %v, want a conflict", err)
	}
	turn, err := engine.PostCallTurn(ctx, PostCallTurnRequest{CallSessionID: "call-1", Message: PostChannelMessageRequest{
		Scope: scope, ConversationID: conversation.ID, ExpectedRevision: revision(), Sender: ana, Intent: MessageIntentQuestion,
		Content: "open reddit on chrome", Audience: ConversationAudience{Kind: ConversationAudienceChannel}, IdempotencyKey: "turn-1",
	}})
	if err != nil || turn.Message.SentFromComputerID != "computer-2" {
		t.Fatalf("turn = %#v, %v", turn, err)
	}
	ended, err := engine.EndCallSession(ctx, EndCallSessionRequest{
		Scope: scope, ConversationID: conversation.ID, CallSessionID: "call-1", Reason: "hangup", ExpectedRevision: revision(),
		Line: CallLine{Sender: service, Content: "Voice call ended.", IdempotencyKey: "call-1:end"},
	})
	if err != nil || ended.Message.Message.SentFromComputerID != "" {
		t.Fatalf("end = %#v, %v", ended, err)
	}
}
