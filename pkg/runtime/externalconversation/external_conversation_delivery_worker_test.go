package externalconversation

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/axiom-studio/openseal/pkg/capability"
	"github.com/axiom-studio/openseal/pkg/models"
	runtimeconversation "github.com/axiom-studio/openseal/pkg/runtime/conversation"
	"github.com/axiom-studio/openseal/pkg/skill"
)

// countingProviderHost accepts every delivery under a new provider message,
// as a chat provider does for each post.
type countingProviderHost struct{ calls int }

func (h *countingProviderHost) LookupExternalConversationDelivery(context.Context, DeliveryHostRequest) (*DeliveryAcknowledgement, error) {
	return &DeliveryAcknowledgement{Status: AcknowledgementUnknown}, nil
}

func (h *countingProviderHost) DeliverExternalConversation(context.Context, DeliveryHostRequest) (*DeliveryHostResult, error) {
	h.calls++
	return &DeliveryHostResult{Outcome: DeliveryOutcomeDelivered, ProviderMessageID: "1796499839." + strconv.Itoa(h.calls)}, nil
}

// Once the provider accepts a delivery, failing to map its provider message
// (the channel message is already mapped to another one) must not send it
// again: every retry would post another copy.
func TestExternalDeliveryAcceptedButAlreadyMappedIsNotSentAgain(t *testing.T) {
	for _, operation := range []capability.ConversationDeliveryOperation{capability.ConversationDeliveryMessageSend, capability.ConversationDeliveryMessageUpdate} {
		t.Run(string(operation), func(t *testing.T) {
			ctx := t.Context()
			store, catalog, endpoint := endpointFixtureWithOperations(t, ctx, "slack", []skill.ConversationDeliveryOperation{
				skill.ConversationDeliveryMessageSend, skill.ConversationDeliveryMessageUpdate,
			})
			conversations := runtimeconversation.NewService(store)
			conversation, _, err := conversations.CreateConversation(ctx, runtimeconversation.CreateConversationRequest{
				Scope: endpoint.Scope, Owner: endpoint.Owner, Title: "Slack thread", IdempotencyKey: "accepted-unmapped",
			})
			if err != nil {
				t.Fatal(err)
			}
			posted, err := conversations.PostChannelMessage(ctx, runtimeconversation.PostChannelMessageRequest{
				Scope: endpoint.Scope, ConversationID: conversation.ID, ExpectedRevision: conversation.Revision,
				Sender: models.ConversationParticipant{Type: models.ConversationParticipantAgent, ID: endpoint.Owner.ID},
				Intent: models.MessageIntentAcknowledgment, Content: "Mockup is rendered.",
				Audience: models.ConversationAudience{Kind: models.ConversationAudienceChannel}, IdempotencyKey: "mockup-rendered",
			})
			if err != nil {
				t.Fatal(err)
			}
			first, err := NewTransportService(store, catalog).Enqueue(ctx, EnqueueExternalConversationDeliveryRequest{
				Scope: endpoint.Scope, EndpointID: endpoint.ID, Operation: capability.ConversationDeliveryMessageSend,
				ConversationID: conversation.ID, ChannelMessageID: posted.Message.ID, ExternalConversationID: "C1",
				IdempotencyKey: "first-path",
			})
			if err != nil {
				t.Fatal(err)
			}
			host := &countingProviderHost{}
			clock := time.Now().UTC().Add(time.Second)
			worker, err := NewDeliveryWorker(store, catalog, host, DeliveryWorkerConfig{
				WorkerID: "worker", BaseRetry: time.Nanosecond, MaximumRetry: time.Nanosecond,
			}, models.WithClock(func() time.Time { return clock }))
			if err != nil {
				t.Fatal(err)
			}
			if delivered, err := worker.ProcessOne(ctx, endpoint.Scope); err != nil || delivered.Status != models.ExternalConversationDeliveryDelivered {
				t.Fatalf("first delivery = %#v, %v", delivered, err)
			}
			// A second delivery of the same message, as queued by another
			// path before the transport refused duplicates.
			second := models.CloneExternalConversationDelivery(first.Delivery)
			second.IdempotencyKey = "second-path"
			second.ID = stableExternalConversationID(endpoint.Scope, endpoint.ID, "delivery", second.IdempotencyKey)
			second.Operation = operation
			if operation == capability.ConversationDeliveryMessageUpdate {
				second.Parameters = map[string]interface{}{"providerMessageId": "1796499839.1"}
			}
			second.Status, second.Attempt, second.Revision = models.ExternalConversationDeliveryPending, 0, 1
			second.ProviderMessageID, second.DeliveredAt = "", time.Time{}
			second.AvailableAt, second.CreatedAt, second.UpdatedAt = clock, clock, clock
			if _, _, err := store.EnqueueExternalConversationDelivery(ctx, second); err != nil {
				t.Fatal(err)
			}
			for range 3 {
				clock = clock.Add(time.Minute)
				_, _ = worker.ProcessOne(ctx, endpoint.Scope)
			}
			if host.calls != 2 {
				t.Fatalf("provider received %d posts, want 2 (no retry after the provider accepted)", host.calls)
			}
			ended, err := store.GetExternalConversationDelivery(ctx, endpoint.Scope, second.ID)
			if err != nil || ended.Status != models.ExternalConversationDeliveryDelivered || ended.ProviderMessageID != "1796499839.2" ||
				ended.Summary != alreadyMappedSummary {
				t.Fatalf("second delivery = %#v, %v", ended, err)
			}
			mapping, err := store.GetExternalMessageMapping(ctx, endpoint.Scope, endpoint.ID, models.ExternalMessageOutbound, "1796499839.1")
			if err != nil || mapping == nil || mapping.ChannelMessageID != posted.Message.ID {
				t.Fatalf("first mapping changed: %#v, %v", mapping, err)
			}
		})
	}
}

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
