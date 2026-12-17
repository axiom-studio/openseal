package conversation_test

import (
	"errors"
	"testing"

	"github.com/axiom-studio/openseal/pkg/models"
	runtimeconversation "github.com/axiom-studio/openseal/pkg/runtime/conversation"
	"github.com/axiom-studio/openseal/pkg/runtime/conversation/conversationtest"
	"github.com/axiom-studio/openseal/pkg/runtime/kerneltest"
)

// A person's message keeps the computer the host says it was sent from, the
// Run it starts carries it, and replaying its key from another computer is a
// different message.
func TestSentFromComputerReachesTheRun(t *testing.T) {
	ctx := t.Context()
	store := kerneltest.NewStore(t)
	service := runtimeconversation.NewService(store)
	scope := models.Scope{Kind: "tenant", ID: "sent-from"}
	conversationtest.SeedSpace(t, store, scope)
	conversation, _, err := service.CreateConversation(ctx, runtimeconversation.CreateConversationRequest{
		Scope: scope, Owner: models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "agent"},
		Title: "Conversation", IdempotencyKey: "conversation",
	})
	if err != nil {
		t.Fatal(err)
	}
	request := runtimeconversation.PostChannelMessageRequest{
		Scope: scope, ConversationID: conversation.ID, ExpectedRevision: conversation.Revision,
		Sender: models.ConversationParticipant{Type: models.ConversationParticipantUser, ID: "42"},
		Intent: models.MessageIntentQuestion, Content: "Open reddit in Chrome",
		Audience:         models.ConversationAudience{Kind: models.ConversationAudienceChannel},
		RequiresResponse: true, SentFromComputerID: " computer-2 ", IdempotencyKey: "open-reddit",
	}
	posted, err := service.PostChannelMessage(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	if posted.Message.SentFromComputerID != "computer-2" {
		t.Fatalf("sent from = %q, want computer-2", posted.Message.SentFromComputerID)
	}
	run := runtimeconversation.AgentRunRequest(conversation, posted.Message)
	if run.Context[models.SentFromComputerContextKey] != "computer-2" {
		t.Fatalf("run context = %#v, want the computer it was sent from", run.Context)
	}
	if _, err := service.PostChannelMessage(ctx, request); err != nil {
		t.Fatalf("same replay = %v", err)
	}
	request.SentFromComputerID = "computer-1"
	if _, err := service.PostChannelMessage(ctx, request); !errors.Is(err, models.ErrMessageConflict) {
		t.Fatalf("replay from another computer = %v, want a conflict", err)
	}
}

// A message nobody sent from a computer starts a Run without one.
func TestRunRequestWithoutComputer(t *testing.T) {
	conversation := &models.Conversation{ID: "c", Scope: models.Scope{Kind: "tenant", ID: "1"}, Owner: models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "agent"}}
	message := &models.ChannelMessage{ID: "m", Sequence: 1, Sender: models.ConversationParticipant{Type: models.ConversationParticipantUser, ID: "42"}}
	if _, ok := runtimeconversation.AgentRunRequest(conversation, message).Context[models.SentFromComputerContextKey]; ok {
		t.Fatal("a message not sent from a computer named one")
	}
}
