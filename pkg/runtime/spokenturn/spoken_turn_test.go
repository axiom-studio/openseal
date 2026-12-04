package spokenturn

import (
	"reflect"
	"strings"
	"testing"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
)

func chatBinding() *agentrun.TurnRunnerBinding {
	return &agentrun.TurnRunnerBinding{
		DeploymentID: "agent-1", Model: "axiomcloud/automatic", Authority: agentrun.ControlAuthority{AgentID: "agent-1", VisualAllowed: true},
		Prompt: agentrun.PromptContribution{Sections: []models.ModelStepSystemSection{{ID: "conversation_channel", Title: "Chat channel", Text: "rules"}}},
	}
}

// A trigger that is not spoken leaves the binding byte-identical: the module
// adds nothing a typed chat would see.
func TestModuleLeavesOtherTriggersUntouched(t *testing.T) {
	for _, trigger := range []*models.ChannelMessage{nil, {ID: "m"}, {ID: "m", ResponseMode: "text"}} {
		binding := chatBinding()
		New(DefaultConfig()).Attach(trigger, binding)
		if !reflect.DeepEqual(binding, chatBinding()) {
			t.Fatalf("trigger %#v changed the binding: %#v", trigger, binding)
		}
	}
}

func TestModuleAddsSpokenReplyRules(t *testing.T) {
	binding := chatBinding()
	New(DefaultConfig()).Attach(&models.ChannelMessage{ID: "m", ResponseMode: ResponseMode}, binding)
	if !binding.Authority.ControlToolsOnly || binding.Authority.OffersCapabilities() {
		t.Fatalf("authority = %#v, want control tools only", binding.Authority)
	}
	if binding.SpokenUpdates == nil || *binding.SpokenUpdates != agentrun.DefaultSpokenUpdates() {
		t.Fatalf("speak first = %#v, want the default policy", binding.SpokenUpdates)
	}
	if binding.Routing == nil || binding.Routing.Priority != "speed" {
		t.Fatalf("routing = %#v, want the speed preset", binding.Routing)
	}
	sections := binding.Prompt.Sections
	if len(sections) != 2 || sections[0].ID != "conversation_channel" || sections[1].ID != "spoken_rules" || sections[1].Title != "Spoken replies" {
		t.Fatalf("sections = %#v", sections)
	}
	text := sections[1].Text
	if binding.Authority.VisualAllowed {
		t.Fatal("a spoken Run may still show visuals")
	}
	// The sentence said before tools leads the section, and covers a first
	// step that only finds or loads a tool.
	if !strings.HasPrefix(text, "This turn is a spoken conversation") || strings.Index(text, "first say one short, natural sentence") > 300 {
		t.Errorf("spoken_rules does not open with the sentence before tools: %q", text)
	}
	for _, want := range []string{"first say one short, natural sentence", "in that same response", "only finding or loading a tool", "do not also send one with turn_report_progress", "no visual blocks", "Apart from that first sentence", "reply with nothing at all", "not authenticated approval"} {
		if !strings.Contains(text, want) {
			t.Errorf("spoken_rules lacks %q: %q", want, text)
		}
	}
	if strings.Contains(text, "runOutput") {
		t.Errorf("spoken_rules kept the old form wording: %q", text)
	}
}
