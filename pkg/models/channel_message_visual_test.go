package models

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func visualAnswer() *ChannelMessage {
	return &ChannelMessage{
		ID: "answer-1", Scope: Scope{Kind: "tenant", ID: "1"}, ConversationID: "chat", Sequence: 3,
		Sender: ConversationParticipant{Type: ConversationParticipantAgent, ID: "agent"}, Intent: MessageIntentAnswer, Content: "Revenue is up.\n\n::visual{#revenue}",
		Audience: ConversationAudience{Kind: ConversationAudienceChannel}, IdempotencyKey: "answer-1", CreatedAt: time.Now(),
		References: []ConversationReference{{Kind: ConversationReferenceArtifact, ID: "visual-1", Version: 1}},
		Visual:     &ChannelMessageVisual{ID: "visual-1", Version: 1, Surface: json.RawMessage(`{"components":[]}`)},
	}
}

func TestChannelMessageVisual(t *testing.T) {
	if err := visualAnswer().Validate(); err != nil {
		t.Fatalf("answer with its visual: %v", err)
	}
	for name, mutate := range map[string]func(*ChannelMessage){
		"on a person's message": func(m *ChannelMessage) { m.Sender = ConversationParticipant{Type: ConversationParticipantUser, ID: "7"} },
		"not referenced":        func(m *ChannelMessage) { m.Visual.ID = "visual-2" },
		"another version":       func(m *ChannelMessage) { m.Visual.Version = 2 },
		"not JSON":              func(m *ChannelMessage) { m.Visual.Surface = json.RawMessage(`{`) },
		"empty":                 func(m *ChannelMessage) { m.Visual.Surface = nil },
		"too large": func(m *ChannelMessage) {
			m.Visual.Surface = json.RawMessage(`"` + strings.Repeat("x", 4<<20) + `"`)
		},
	} {
		message := visualAnswer()
		mutate(message)
		if err := message.Validate(); !errors.Is(err, ErrInvalidConversation) {
			t.Errorf("%s: %v", name, err)
		}
	}
	original := visualAnswer()
	clone := CloneChannelMessage(original)
	clone.Visual.Surface[0] = '['
	if original.Visual.Surface[0] != '{' || clone.Visual == original.Visual {
		t.Fatalf("clone shares the visual")
	}
}
