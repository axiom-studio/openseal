//go:build integration

package runtime

import (
	"context"
	"testing"
	"time"

	"github.com/axiom-studio/openseal/pkg/models"
	runtimeconversation "github.com/axiom-studio/openseal/pkg/runtime/conversation"
	"github.com/axiom-studio/openseal/pkg/runtime/store/postgres"
	"github.com/axiom-studio/openseal/pkg/runtime/storetest"
)

// An Agent searches only the chats the person it acts for had with it: by
// words in their titles and messages, or listed oldest or newest first.
// Another person's chat with the same Agent and the person's chat with
// another Agent stay out.
func TestPostgresChatSearchKeepsToOnePersonAndOwner(t *testing.T) {
	pgSchema := storetest.NewPostgresSchema(t, "chatsearch_")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	store, err := postgres.New(ctx, pgSchema.DSN, postgres.WithSchema(pgSchema.Name))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	scope := models.Scope{Kind: "tenant", ID: "one"}
	seedTestSpace(t, store, scope)
	service := runtimeconversation.NewService(store)
	agent := models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "sim"}
	ana := models.ConversationParticipant{Type: models.ConversationParticipantUser, ID: "ana"}
	bo := models.ConversationParticipant{Type: models.ConversationParticipantUser, ID: "bo"}
	chat := func(owner models.ObjectiveOwner, person models.ConversationParticipant, title, text string) *models.Conversation {
		conversation, _, err := service.CreateConversation(ctx, runtimeconversation.CreateConversationRequest{Scope: scope, Owner: owner, Title: title, IdempotencyKey: title})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := service.PostChannelMessage(ctx, runtimeconversation.PostChannelMessageRequest{Scope: scope, ConversationID: conversation.ID, ExpectedRevision: conversation.Revision,
			Sender: person, Intent: models.MessageIntentQuestion, Content: text, Audience: models.ConversationAudience{Kind: models.ConversationAudienceChannel}, IdempotencyKey: title + "-q"}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(5 * time.Millisecond) // distinct creation times
		return conversation
	}
	first := chat(agent, ana, "Credit limit", "Ask the bank for a higher credit limit")
	visa := chat(agent, ana, "Trip", "Which documents does the Spain visa need?")
	other := chat(agent, bo, "Bo's visa", "My Spain visa appointment")
	elsewhere := chat(models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "finn"}, ana, "Finn visa", "Spain visa with Finn")

	search := func(req postgres.ChatSearchRequest) []postgres.ChatSearchHit {
		t.Helper()
		req.Scope, req.Owner, req.Person, req.Limit = scope, agent, ana, 20
		hits, err := store.SearchPersonChats(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		return hits
	}
	hits := search(postgres.ChatSearchRequest{Query: "spain visa"})
	if len(hits) != 1 || hits[0].Conversation.ID != visa.ID || hits[0].Message == nil || hits[0].Message.Content != "Which documents does the Spain visa need?" {
		t.Fatalf("search hits = %+v, want only ana's visa chat with sim", hits)
	}
	if oldest := search(postgres.ChatSearchRequest{Oldest: true}); len(oldest) != 2 || oldest[0].Conversation.ID != first.ID || oldest[0].Message != nil {
		t.Fatalf("oldest chats = %+v", oldest)
	}
	if newest := search(postgres.ChatSearchRequest{}); len(newest) != 2 || newest[0].Conversation.ID != visa.ID {
		t.Fatalf("newest chats = %+v", newest)
	}
	for _, id := range []string{other.ID, elsewhere.ID} {
		if got := search(postgres.ChatSearchRequest{ConversationID: id}); len(got) != 0 {
			t.Fatalf("chat %s is not ana's with sim, found %+v", id, got)
		}
	}
	if got := search(postgres.ChatSearchRequest{ConversationID: first.ID}); len(got) != 1 {
		t.Fatalf("ana's own chat not found: %+v", got)
	}
}
