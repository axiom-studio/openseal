package conversation_test

import (
	"context"
	"testing"
	"time"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/conversation"
	"github.com/axiom-studio/openseal/pkg/runtime/conversation/conversationtest"
	"github.com/axiom-studio/openseal/pkg/runtime/kerneltest"
)

func TestChangesCarryCallSessionsAndTheirOpenTurns(t *testing.T) {
	ctx := context.Background()
	store := kerneltest.NewStore(t)
	scope := models.Scope{Kind: "tenant", ID: "calls"}
	conversationtest.SeedSpace(t, store, scope)
	chat, _, err := conversation.NewService(store).CreateConversation(ctx, conversation.CreateConversationRequest{
		Scope: scope, Owner: models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "finn"}, Title: "Call", IdempotencyKey: "chat",
	})
	if err != nil {
		t.Fatal(err)
	}
	changes, err := conversation.NewChangeService(store, store)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	session := &models.CallSession{ID: "call-1", Scope: scope, ConversationID: chat.ID, Kind: models.CallSessionCall, Owner: chat.Owner,
		StartedBy: models.ConversationParticipant{Type: models.ConversationParticipantUser, ID: "7"}, Status: models.CallSessionActive,
		StartMessageID: "line", Revision: 1, StartedAt: now}
	if err := store.SaveCallSession(ctx, session, 0); err != nil {
		t.Fatal(err)
	}
	turn := &models.CallTurn{Scope: scope, ConversationID: chat.ID, CallSessionID: "call-1", MessageID: "turn-1",
		State: models.CallTurnProvisional, Revision: 1, UpdatedAt: now}
	if err := store.SaveCallTurn(ctx, turn, 0); err != nil {
		t.Fatal(err)
	}

	first, err := changes.ListChanges(ctx, conversation.ChangeRequest{Scope: scope, ConversationID: chat.ID})
	if err != nil {
		t.Fatal(err)
	}
	if !first.CallsChanged || len(first.Calls.Sessions) != 1 || len(first.Calls.Turns) != 1 || first.Calls.Turns[0].State != models.CallTurnProvisional {
		t.Fatalf("initial calls = %+v (changed %v)", first.Calls, first.CallsChanged)
	}
	quiet, err := changes.ListChanges(ctx, conversation.ChangeRequest{Scope: scope, ConversationID: chat.ID, Cursor: first.Cursor})
	if err != nil {
		t.Fatal(err)
	}
	if quiet.CallsChanged || len(quiet.Calls.Sessions) != 0 || len(quiet.Calls.Turns) != 0 {
		t.Fatalf("unchanged calls were sent again: %+v", quiet.Calls)
	}
	withdrawn := *turn
	withdrawn.State, withdrawn.Revision = models.CallTurnWithdrawn, 2
	if err := store.SaveCallTurn(ctx, &withdrawn, 1); err != nil {
		t.Fatal(err)
	}
	next, err := changes.ListChanges(ctx, conversation.ChangeRequest{Scope: scope, ConversationID: chat.ID, Cursor: quiet.Cursor})
	if err != nil {
		t.Fatal(err)
	}
	if !next.CallsChanged || !next.HasChanges || len(next.Calls.Turns) != 1 || next.Calls.Turns[0].State != models.CallTurnWithdrawn {
		t.Fatalf("after withdraw = %+v (changed %v)", next.Calls, next.CallsChanged)
	}
}
