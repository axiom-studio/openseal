package models

import (
	"errors"
	"testing"
	"time"
)

func callTurnMessage() *ChannelMessage {
	return &ChannelMessage{
		ID: "turn-1", Scope: Scope{Kind: "tenant", ID: "1"}, ConversationID: "chat", Sequence: 2,
		Sender: ConversationParticipant{Type: ConversationParticipantUser, ID: "7"}, Intent: MessageIntentAnswer, Content: "what's on today",
		ResponseMode: "spoken", Audience: ConversationAudience{Kind: ConversationAudienceChannel}, IdempotencyKey: "turn-1", CreatedAt: time.Now(),
		CallSessionID: "call-1",
	}
}

func TestChannelMessageCallFields(t *testing.T) {
	if err := callTurnMessage().Validate(); err != nil {
		t.Fatalf("call turn: %v", err)
	}
	provisional := callTurnMessage()
	provisional.Provisional = true
	if err := provisional.Validate(); err != nil {
		t.Fatalf("provisional call turn: %v", err)
	}
	for name, mutate := range map[string]func(*ChannelMessage){
		"provisional outside a call": func(m *ChannelMessage) { m.Provisional, m.CallSessionID = true, "" },
		"provisional agent reply": func(m *ChannelMessage) {
			m.Provisional, m.Sender = true, ConversationParticipant{Type: ConversationParticipantAgent, ID: "agent"}
		},
		"unportable session id": func(m *ChannelMessage) { m.CallSessionID = "call/1" },
	} {
		message := callTurnMessage()
		mutate(message)
		if err := message.Validate(); !errors.Is(err, ErrInvalidConversation) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
