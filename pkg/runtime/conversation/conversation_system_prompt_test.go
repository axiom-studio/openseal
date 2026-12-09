package conversation

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep"
)

func conversationSectionIDs(sections []models.ModelStepSystemSection) []string {
	ids := make([]string, 0, len(sections))
	for _, section := range sections {
		ids = append(ids, section.ID)
	}
	return ids
}

func TestConversationSystemSectionsStableAcrossRuns(t *testing.T) {
	conversation := &models.Conversation{ID: "conversation-1", Title: "Launch"}
	first := &models.AgentRun{ID: "run-1", Kind: models.RunKindConversation, Owner: models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "agent-1"}, Goal: "first", SessionID: "session-1"}
	second := &models.AgentRun{ID: "run-2", Kind: models.RunKindConversation, Owner: models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "agent-1"}, Goal: "second message", SessionID: "session-1", Revision: 9}
	a, err := json.Marshal(SystemSections(conversation, first))
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(SystemSections(conversation, second))
	if err != nil {
		t.Fatal(err)
	}
	if string(a) != string(b) {
		t.Fatalf("sections differ across Runs of one session:\n%s\n%s", a, b)
	}
	got := conversationSectionIDs(SystemSections(conversation, first))
	if strings.Join(got, ",") != "conversation_channel,conversation_attachments" {
		t.Fatalf("ids = %v", got)
	}
}

func TestExternalAndTeamSectionsIncludedByConversationKind(t *testing.T) {
	external := &models.Conversation{ID: "conversation-1", Origin: &models.ConversationReference{Kind: models.ConversationReferenceExternalSource, ID: "source-1"}}
	teamRun := &models.AgentRun{ID: "run-1", Kind: models.RunKindConversation, Owner: models.ObjectiveOwner{Type: models.OwnerTypeTeam, ID: "team-1"}, AssignedAgentID: "agent-1"}
	agentRun := &models.AgentRun{ID: "run-2", Kind: models.RunKindConversation, Owner: models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "agent-1"}}
	cases := []struct {
		name         string
		conversation *models.Conversation
		run          *models.AgentRun
		want         string
	}{
		{"plain", &models.Conversation{ID: "c"}, agentRun, "conversation_channel,conversation_attachments"},
		{"external", external, agentRun, "conversation_channel,conversation_attachments,conversation_external_source"},
		{"team", &models.Conversation{ID: "c"}, teamRun, "conversation_channel,conversation_attachments,team_channel"},
		{"external team", external, teamRun, "conversation_channel,conversation_attachments,conversation_external_source,team_channel"},
		{"non-external origin", &models.Conversation{ID: "c", Origin: &models.ConversationReference{Kind: models.ConversationReferenceAgentControl, ID: "agent-1"}}, agentRun, "conversation_channel,conversation_attachments"},
	}
	for _, tc := range cases {
		sections := SystemSections(tc.conversation, tc.run)
		if got := strings.Join(conversationSectionIDs(sections), ","); got != tc.want {
			t.Errorf("%s: ids = %s, want %s", tc.name, got, tc.want)
		}
		for _, section := range sections {
			if section.Title == "" || section.Text == "" {
				t.Errorf("%s: section %q has empty title or text", tc.name, section.ID)
			}
		}
	}
	sections := SystemSections(external, teamRun)
	if sections[2].Text != ExternalSourceRules || sections[3].Text != teamChannelRules {
		t.Fatalf("external/team texts not used: %+v", sections)
	}
}

func TestSystemSectionsHaveNoFormWords(t *testing.T) {
	external := &models.Conversation{ID: "c", Origin: &models.ConversationReference{Kind: models.ConversationReferenceExternalSource, ID: "s"}}
	teamRun := &models.AgentRun{ID: "run-1", Owner: models.ObjectiveOwner{Type: models.OwnerTypeTeam, ID: "team-1"}}
	idPattern := regexp.MustCompile(`^[a-z0-9_.-]{1,64}$`)
	seen := map[string]bool{}
	for _, section := range SystemSections(external, teamRun) {
		if !idPattern.MatchString(section.ID) || seen[section.ID] {
			t.Errorf("section id %q is invalid or repeated", section.ID)
		}
		seen[section.ID] = true
		for _, kernelID := range modelstep.LoopKernelSectionOrder {
			if section.ID == kernelID {
				t.Errorf("section id %q collides with a kernel section", section.ID)
			}
		}
		for _, word := range []string{"output.summary", "runOutput", "proposed", "continuationCheckpoint", "Turn", "historyCompaction", "this turn"} {
			if strings.Contains(section.Text, word) {
				t.Errorf("section %q contains form word %q", section.ID, word)
			}
		}
	}
}


func TestChannelRulesProposeLastingInstructionsAsAgentChanges(t *testing.T) {
	for _, want := range []string{
		"meant to hold beyond this conversation",
		"with amend_behavior rather than keeping it only in this chat",
		"If they decline, keep it as a note in this chat and say it only applies here.",
	} {
		if !strings.Contains(ChannelRules, want) {
			t.Errorf("ChannelRules is missing %q", want)
		}
	}
}
