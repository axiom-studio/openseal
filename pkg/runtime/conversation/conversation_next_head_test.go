package conversation

import (
	"testing"
	"time"

	"github.com/axiom-studio/openseal/pkg/models"
)

// hostHead is the head the host writes for a person's message in a
// windowed (Reflex) Run: the run context with every section, then the
// message's entry.
func hostHead(session *models.AgentSession, runID string, message *models.ChannelMessage) []*models.SessionEntry {
	in := ContextInput{Run: &models.AgentRun{ID: runID, Source: models.RunSourceChat}, Session: session,
		Conversation: &models.Conversation{Owner: models.ObjectiveOwner{Type: models.OwnerTypeAgent}}, Trigger: message}
	note := ContextNote(session, runID, []ContextSection{
		{Name: ContextSectionRespondTo, Always: true, Text: RunContextRespondTo(in)},
		{Name: ContextSectionReplyParent, Always: true},
		{Name: ContextSectionWorkMachine, Text: "The person is talking from their computer Desk.", None: "Files and commands: the chat's secure VM."},
	}, map[string]string{})
	note.Step = 1
	entry := conversationMessageEntry(session.ID, runID, message, conversationMessageAttribution(message, session, false), conversationMessageAttachments{}, nil)
	return []*models.SessionEntry{note, entry}
}

func TestNextRunHeadIsTheHeadTheHostWritesForTheNextMessage(t *testing.T) {
	scope := models.Scope{Kind: "tenant", ID: "7"}
	session := &models.AgentSession{ID: "session-1", Scope: scope, AgentID: "agent-1"}
	person := models.ConversationParticipant{Type: models.ConversationParticipantUser, ID: "42"}
	first := &models.ChannelMessage{ID: "m1", Scope: scope, Sender: person, SenderDisplayName: "Kevin", Content: "open blender",
		CreatedAt: time.Date(2026, 12, 20, 9, 14, 3, 0, time.UTC), ResponseMode: "spoken"}
	second := &models.ChannelMessage{ID: "m2", Scope: scope, Sender: person, SenderDisplayName: "Kevin", Content: "delete the cube",
		CreatedAt: time.Date(2026, 12, 20, 9, 15, 41, 0, time.UTC), Provisional: true}

	got, err := NextRunHead(hostHead(session, "run-1", first), session, "run-2", 1, NextMessage{
		ID: "m2", Content: "delete the cube", CreatedAt: second.CreatedAt.Add(-300 * time.Millisecond), Provisional: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	want := hostHead(session, "run-2", second)
	if len(got) != len(want) {
		t.Fatalf("head has %d entries, want %d", len(got), len(want))
	}
	if got[0].Note.Text != want[0].Note.Text {
		t.Fatalf("run context:\n%s\nwant:\n%s", got[0].Note.Text, want[0].Note.Text)
	}
	if got[1].User.Content[0].Text != want[1].User.Content[0].Text || got[1].ID != want[1].ID || got[1].User.MessageID != "m2" {
		t.Fatalf("message entry:\n%q\nwant:\n%q", got[1].User.Content[0].Text, want[1].User.Content[0].Text)
	}
}

func TestNextRunHeadRefusesAHeadItCannotCarryOver(t *testing.T) {
	session := &models.AgentSession{ID: "session-1", Scope: models.Scope{Kind: "tenant", ID: "7"}}
	service := &models.SessionEntry{Type: models.SessionEntryUser, User: &models.UserEntry{Origin: models.UserEntryChannelMessage, Author: models.SessionAuthor{Type: "service", ID: "voice"}}}
	if _, err := NextRunHead([]*models.SessionEntry{service}, session, "run-2", 1, NextMessage{ID: "m2"}); err != ErrUnknownHead {
		t.Fatalf("err = %v, want ErrUnknownHead for a service's message", err)
	}
}

func TestMessageRunIDIsTheRunTheMessageStarts(t *testing.T) {
	scope := models.Scope{Kind: "tenant", ID: "7"}
	conversation := &models.Conversation{ID: "chat-1", Scope: scope, Owner: models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "agent-1"}}
	request := AgentRunRequest(conversation, &models.ChannelMessage{ID: "m2", Scope: scope, ConversationID: "chat-1"})
	if request.IdempotencyKey != conversationRunIdempotencyKey(scope, "chat-1", "m2") {
		t.Fatal("a chat run is no longer idempotent by its message")
	}
	if MessageRunID(scope, "chat-1", "m2") == MessageRunID(scope, "chat-1", "m3") {
		t.Fatal("two messages name the same run")
	}
}
