package externalconversation

import (
	"testing"
	"time"

	"github.com/axiom-studio/openseal/pkg/capability"
	"github.com/axiom-studio/openseal/pkg/models"
	runtimeconversation "github.com/axiom-studio/openseal/pkg/runtime/conversation"
)

// The transport keeps one delivery that puts a channel message on an
// endpoint, whichever path queues it, while a failed one may be replaced.
func TestExternalTransportQueuesOneSendPerChannelMessage(t *testing.T) {
	ctx := t.Context()
	store, catalog, endpoint := endpointFixture(t, ctx, "slack")
	conversations := runtimeconversation.NewService(store)
	conversation, _, err := conversations.CreateConversation(ctx, runtimeconversation.CreateConversationRequest{
		Scope: endpoint.Scope, Owner: endpoint.Owner, Title: "Slack thread", IdempotencyKey: "one-send",
	})
	if err != nil {
		t.Fatal(err)
	}
	posted, err := conversations.PostChannelMessage(ctx, runtimeconversation.PostChannelMessageRequest{
		Scope: endpoint.Scope, ConversationID: conversation.ID, ExpectedRevision: conversation.Revision,
		Sender: models.ConversationParticipant{Type: models.ConversationParticipantAgent, ID: endpoint.Owner.ID},
		Intent: models.MessageIntentAcknowledgment, Content: "Mockup is rendered.",
		Audience: models.ConversationAudience{Kind: models.ConversationAudienceChannel}, IdempotencyKey: "one-send-message",
	})
	if err != nil {
		t.Fatal(err)
	}
	transport := NewTransportService(store, catalog)
	send := func(key string) *EnqueueExternalConversationDeliveryResult {
		t.Helper()
		result, err := transport.Enqueue(ctx, EnqueueExternalConversationDeliveryRequest{
			Scope: endpoint.Scope, EndpointID: endpoint.ID, Operation: capability.ConversationDeliveryMessageSend,
			ConversationID: conversation.ID, ChannelMessageID: posted.Message.ID, IdempotencyKey: key,
		})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	first := send("commentary-path")
	again := send("projection-path")
	if !again.Replayed || again.Delivery.ID != first.Delivery.ID {
		t.Fatalf("second path queued its own send: %#v", again.Delivery)
	}
	leased, err := store.ClaimExternalConversationDelivery(ctx, endpoint.Scope, "worker", time.Now().UTC().Add(time.Second), time.Minute)
	if err != nil || leased == nil || leased.ID != first.Delivery.ID {
		t.Fatalf("claim = %#v, %v", leased, err)
	}
	failed := models.CloneExternalConversationDelivery(leased)
	failed.Status, failed.ErrorCode, failed.Revision = models.ExternalConversationDeliveryFailed, "adapter_delivery_unconfirmed", leased.Revision+1
	failed.LeaseOwner, failed.LeaseExpiresAt = "", time.Time{}
	if err := store.SaveExternalConversationDelivery(ctx, failed, leased.Revision, "worker"); err != nil {
		t.Fatal(err)
	}
	if replacement := send("projection-path"); replacement.Replayed || replacement.Delivery.ID == first.Delivery.ID {
		t.Fatalf("a failed send blocked another path: %#v", replacement.Delivery)
	}
}
