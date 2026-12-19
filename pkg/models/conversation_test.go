package models

import (
	"errors"
	"testing"
	"time"
)

func TestConversationFactsValidateStructuredChannelState(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	scope := Scope{Kind: "tenant", ID: "one"}
	conversation := &Conversation{
		ID: "release-channel", Scope: scope, Owner: ObjectiveOwner{Type: OwnerTypeTeam, ID: "product"},
		Title: "Release coordination", Status: ConversationStatusActive, Revision: 1, CreatedAt: now, UpdatedAt: now,
	}
	if err := conversation.Validate(); err != nil {
		t.Fatal(err)
	}
	message := &ChannelMessage{
		ID: "message-1", Scope: scope, ConversationID: conversation.ID, Sequence: 1,
		Sender: ConversationParticipant{Type: ConversationParticipantAgent, ID: "developer"},
		Intent: MessageIntentQuestion, Content: "@reviewer, is the launch evidence sufficient?",
		Audience: ConversationAudience{Kind: ConversationAudienceParticipants, Participants: []ConversationParticipant{{Type: ConversationParticipantAgent, ID: "reviewer"}}},
		Mentions: []ConversationParticipant{{Type: ConversationParticipantAgent, ID: "reviewer"}},
		References: []ConversationReference{
			{Kind: ConversationReferenceRun, ID: "run-42"},
			{Kind: ConversationReferenceArtifact, ID: "launch-evidence", Version: 3},
		},
		RequiresResponse: true, IdempotencyKey: "release-question-v1", CreatedAt: now,
	}
	if err := message.Validate(); err != nil {
		t.Fatal(err)
	}
	cursor := &ConversationCursor{
		Scope: scope, ConversationID: conversation.ID, Participant: ConversationParticipant{Type: ConversationParticipantUser, ID: "operator"},
		DeliveredSequence: 1, ReadSequence: 1, Revision: 1, UpdatedAt: now,
	}
	if err := cursor.Validate(); err != nil {
		t.Fatal(err)
	}
	presence := &ConversationPresence{
		Scope: scope, ConversationID: conversation.ID, Participant: ConversationParticipant{Type: ConversationParticipantAgent, ID: "reviewer"},
		State: ConversationPresenceWorking, Summary: "Reviewing launch evidence", RunID: "run-43", LeaseID: "presence-lease-1",
		Revision: 1, UpdatedAt: now, ExpiresAt: now.Add(30 * time.Second),
	}
	if err := presence.Validate(); err != nil {
		t.Fatal(err)
	}
	thinking := *presence
	thinking.State = ConversationPresenceThinking
	thinking.RunID = ""
	if err := thinking.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestConversationFactsRejectInventedOrUntruthfulState(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	scope := Scope{Kind: "tenant", ID: "one"}
	invalidCursor := &ConversationCursor{
		Scope: scope, ConversationID: "release", Participant: ConversationParticipant{Type: ConversationParticipantAgent, ID: "reviewer"},
		DeliveredSequence: 2, ReadSequence: 3, Revision: 1, UpdatedAt: now,
	}
	if err := invalidCursor.Validate(); !errors.Is(err, ErrInvalidConversation) {
		t.Fatalf("cursor error = %v", err)
	}
	expiredPresence := &ConversationPresence{
		Scope: scope, ConversationID: "release", Participant: ConversationParticipant{Type: ConversationParticipantAgent, ID: "reviewer"},
		State: ConversationPresenceTyping, LeaseID: "lease", Revision: 1, UpdatedAt: now, ExpiresAt: now,
	}
	if err := expiredPresence.Validate(); !errors.Is(err, ErrInvalidConversation) {
		t.Fatalf("presence error = %v", err)
	}
	workingWithoutRun := *expiredPresence
	workingWithoutRun.State = ConversationPresenceWorking
	workingWithoutRun.ExpiresAt = now.Add(time.Minute)
	if err := workingWithoutRun.Validate(); !errors.Is(err, ErrInvalidConversation) {
		t.Fatalf("working presence without Run error = %v", err)
	}
	invalidMessage := &ChannelMessage{
		ID: "message", Scope: scope, ConversationID: "release", Sequence: 1,
		Sender: ConversationParticipant{Type: ConversationParticipantAgent, ID: "reviewer"}, Intent: MessageIntentUpdate,
		Content: "Update", Audience: ConversationAudience{Kind: ConversationAudienceChannel, Participants: []ConversationParticipant{{Type: ConversationParticipantAgent, ID: "other"}}}, CreatedAt: now,
	}
	if err := invalidMessage.Validate(); !errors.Is(err, ErrInvalidConversation) {
		t.Fatalf("message error = %v", err)
	}
}

func TestChannelMessageFilesOnly(t *testing.T) {
	at := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	file := ConversationReference{Kind: ConversationReferenceArtifact, ID: "attachment-1", Version: 1}
	message := func(sender ConversationParticipantType, references ...ConversationReference) *ChannelMessage {
		return &ChannelMessage{
			ID: "m_1", Scope: Scope{Kind: "organization", ID: "files"}, ConversationID: "c_1", Sequence: 1,
			Sender: ConversationParticipant{Type: sender, ID: "u_7"}, Intent: MessageIntentUpdate,
			Audience: ConversationAudience{Kind: ConversationAudienceChannel}, References: references, CreatedAt: at,
		}
	}
	if err := message(ConversationParticipantUser, file).Validate(); err != nil {
		t.Fatalf("a person's files-only message refused: %v", err)
	}
	if err := message(ConversationParticipantUser).Validate(); !errors.Is(err, ErrInvalidConversation) {
		t.Fatalf("empty message without files = %v, want invalid", err)
	}
	if err := message(ConversationParticipantAgent, file).Validate(); !errors.Is(err, ErrInvalidConversation) {
		t.Fatalf("agent files-only message = %v, want invalid", err)
	}
	anchored := file
	anchored.Anchor = &ArtifactAnchor{}
	if err := message(ConversationParticipantUser, anchored).Validate(); !errors.Is(err, ErrInvalidConversation) {
		t.Fatalf("comment without text = %v, want invalid", err)
	}
}

// A live model is a person's Reflex message's, sent from their computer.
func TestChannelMessageLiveModel(t *testing.T) {
	at := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	message := func(mutate func(*ChannelMessage)) *ChannelMessage {
		m := &ChannelMessage{
			ID: "m_1", Scope: Scope{Kind: "tenant", ID: "1"}, ConversationID: "c_1", Sequence: 1,
			Sender: ConversationParticipant{Type: ConversationParticipantUser, ID: "u_7"}, Intent: MessageIntentQuestion, Content: "Open Chrome",
			Audience: ConversationAudience{Kind: ConversationAudienceChannel}, SentFromComputerID: "computer-2",
			RunMode: RunModeReflex, LiveModel: "openai/gpt-realtime-2.1", CreatedAt: at,
		}
		mutate(m)
		return m
	}
	if err := message(func(*ChannelMessage) {}).Validate(); err != nil {
		t.Fatalf("a person's live Reflex message refused: %v", err)
	}
	for name, mutate := range map[string]func(*ChannelMessage){
		"standard run mode":   func(m *ChannelMessage) { m.RunMode = "" },
		"not from a computer": func(m *ChannelMessage) { m.SentFromComputerID = "" },
		"an Agent's message": func(m *ChannelMessage) {
			m.Sender.Type = ConversationParticipantAgent
			m.SentFromComputerID = ""
			m.RunMode = ""
		},
		"not a model name": func(m *ChannelMessage) { m.LiveModel = "openai/gpt realtime" },
	} {
		if err := message(mutate).Validate(); !errors.Is(err, ErrInvalidConversation) {
			t.Fatalf("%s = %v, want invalid", name, err)
		}
	}
}

// A live turn has no words until its live session hears them; only a
// person's provisional message with a live model may be posted empty.
func TestChannelMessageLiveTurn(t *testing.T) {
	at := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	message := func(mutate func(*ChannelMessage)) *ChannelMessage {
		m := &ChannelMessage{
			ID: "m_1", Scope: Scope{Kind: "tenant", ID: "1"}, ConversationID: "c_1", Sequence: 1,
			Sender: ConversationParticipant{Type: ConversationParticipantUser, ID: "u_7"}, Intent: MessageIntentQuestion,
			Audience: ConversationAudience{Kind: ConversationAudienceChannel}, SentFromComputerID: "computer-2",
			RunMode: RunModeReflex, LiveModel: "openai/gpt-realtime-2.1", Provisional: true, CreatedAt: at,
		}
		mutate(m)
		return m
	}
	live := message(func(*ChannelMessage) {})
	if err := live.Validate(); err != nil || !live.IsLiveTurn() {
		t.Fatalf("a person's live turn = %v, live %v", err, live.IsLiveTurn())
	}
	confirmed := message(func(m *ChannelMessage) { m.Content, m.Provisional, m.Revision = "open spotify", false, 4 })
	if err := confirmed.Validate(); err != nil || confirmed.IsLiveTurn() {
		t.Fatalf("a confirmed live turn = %v, live %v", err, confirmed.IsLiveTurn())
	}
	if posted := confirmed.AsPosted(); posted.Content != "" || !posted.Provisional || posted.Revision != 0 || confirmed.Content != "open spotify" {
		t.Fatalf("as posted = %#v, the confirmed one = %#v", posted, confirmed)
	}
	for name, mutate := range map[string]func(*ChannelMessage){
		"no live model":       func(m *ChannelMessage) { m.LiveModel, m.RunMode = "", "" },
		"not provisional":     func(m *ChannelMessage) { m.Provisional = false },
		"a negative revision": func(m *ChannelMessage) { m.Content, m.Revision = "hi", -1 },
		"an Agent's provisional": func(m *ChannelMessage) {
			m.Sender.Type, m.SentFromComputerID, m.RunMode, m.LiveModel, m.Content = ConversationParticipantAgent, "", "", "", "hi"
		},
	} {
		if err := message(mutate).Validate(); !errors.Is(err, ErrInvalidConversation) {
			t.Fatalf("%s = %v, want invalid", name, err)
		}
	}
}

// Only a person sends from a computer: their own message, or a host line
// they started, such as a call's greeting.
func TestChannelMessageSentFromComputer(t *testing.T) {
	at := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	message := func(sender ConversationParticipantType, computer string) *ChannelMessage {
		return &ChannelMessage{
			ID: "m_1", Scope: Scope{Kind: "tenant", ID: "1"}, ConversationID: "c_1", Sequence: 1,
			Sender: ConversationParticipant{Type: sender, ID: "u_7"}, Intent: MessageIntentQuestion, Content: "Open Chrome",
			Audience: ConversationAudience{Kind: ConversationAudienceChannel}, SentFromComputerID: computer, CreatedAt: at,
		}
	}
	if err := message(ConversationParticipantUser, "computer-2").Validate(); err != nil {
		t.Fatalf("a person's message from their computer refused: %v", err)
	}
	if err := message(ConversationParticipantAgent, "computer-2").Validate(); !errors.Is(err, ErrInvalidConversation) {
		t.Fatalf("an Agent's message from a computer = %v, want invalid", err)
	}
	if err := message(ConversationParticipantUser, "../computer").Validate(); !errors.Is(err, ErrInvalidConversation) {
		t.Fatalf("a computer id with a path = %v, want invalid", err)
	}
	line := message(ConversationParticipantService, "computer-2")
	line.Intent = MessageIntentUpdate
	if err := line.Validate(); !errors.Is(err, ErrInvalidConversation) {
		t.Fatalf("a service line nobody started = %v, want invalid", err)
	}
	line.Initiator = &ConversationParticipant{Type: ConversationParticipantUser, ID: "u_7"}
	if err := line.Validate(); err != nil {
		t.Fatalf("a call greeting the person started refused: %v", err)
	}
}
