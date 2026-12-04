package conversation

import (
	"strings"
	"testing"
	"time"

	kernelagent "github.com/axiom-studio/openseal/pkg/agent"
	"github.com/axiom-studio/openseal/pkg/models"
)

func TestPersonRunningACommandGetsItsPrompt(t *testing.T) {
	commands := []kernelagent.Command{
		{Name: "follow-up", Description: "Follow up", Prompt: "Write a short, warm follow-up to {recruiter} at {company}.", Blanks: []string{"recruiter", "company"}},
		{Name: "digest", Description: "Digest", Prompt: "Summarize today."},
	}
	person := models.ConversationParticipant{Type: models.ConversationParticipantUser, ID: "u_7"}
	at := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	body := func(sender models.ConversationParticipant, content string) string {
		message := &models.ChannelMessage{ID: "m_1", Sender: sender, SenderDisplayName: "Maya", CreatedAt: at, Content: content}
		return renderConversationMessageBody(message, conversationAttributionUser, nil, commands)
	}

	t.Run("exact block after the text as typed", func(t *testing.T) {
		got := body(person, "/follow-up Priya Nair · Northwind · 9")
		want := "[Maya (user u_7) · m_1 · 2026-12-04 09:00 UTC]\n" +
			"/follow-up Priya Nair · Northwind · 9\n" +
			"<command name=\"follow-up\">\n" +
			"The person ran the /follow-up command. Do what its prompt says, filling each {blank} from what they wrote after the command. Ask only for a blank you cannot fill.\n" +
			"Prompt:\n" +
			"Write a short, warm follow-up to {recruiter} at {company}.\n" +
			"</command>"
		if got != want {
			t.Fatalf("body\n got %q\nwant %q", got, want)
		}
	})

	for name, content := range map[string]string{
		"leading whitespace": "  \n/digest",
		"slack mention":      "<@U0BOT> /digest please",
		"plain mention":      "@Finn   /digest",
		"command alone":      "/digest",
	} {
		t.Run(name, func(t *testing.T) {
			if got := body(person, content); !strings.Contains(got, "<command name=\"digest\">\nThe person ran the /digest command. Do what its prompt says.\nPrompt:\nSummarize today.\n</command>") {
				t.Fatalf("no command block in %q", got)
			}
		})
	}

	for name, testCase := range map[string]struct {
		sender  models.ConversationParticipant
		content string
	}{
		"unknown word":            {person, "/standup tomorrow"},
		"prefix of a command":     {person, "/dig"},
		"name glued to text":      {person, "/digest,now"},
		"slash later in the text": {person, "please /digest"},
		"two mentions":            {person, "@Finn @Rio /digest"},
		"an agent's message":      {models.ConversationParticipant{Type: models.ConversationParticipantAgent, ID: "a_2"}, "/digest"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := body(testCase.sender, testCase.content); strings.Contains(got, "<command") {
				t.Fatalf("ordinary text got a command block: %q", got)
			}
		})
	}
}
