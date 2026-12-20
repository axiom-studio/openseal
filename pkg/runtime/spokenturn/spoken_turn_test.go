package spokenturn

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/axiom-studio/openseal/pkg/capability"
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
		New(DefaultConfig()).Attach(trigger, nil, binding)
		if !reflect.DeepEqual(binding, chatBinding()) {
			t.Fatalf("trigger %#v changed the binding: %#v", trigger, binding)
		}
	}
}

func TestModuleAddsSpokenReplyRules(t *testing.T) {
	binding := chatBinding()
	New(DefaultConfig()).Attach(&models.ChannelMessage{ID: "m", ResponseMode: ResponseMode}, nil, binding)
	if !binding.Authority.ControlToolsOnly || binding.Authority.OffersCapabilities() {
		t.Fatalf("authority = %#v, want control tools only", binding.Authority)
	}
	if binding.SpokenUpdates == nil || *binding.SpokenUpdates != agentrun.DefaultSpokenUpdates() {
		t.Fatalf("speak first = %#v, want the default policy", binding.SpokenUpdates)
	}
	if binding.Routing == nil || binding.Routing.Priority != "speed" || binding.Routing.Step == nil ||
		*binding.Routing.Step != (models.ModelStepRoutingStep{Kind: "tools", Difficulty: "easy", AnswerTokens: 80, Effort: "none"}) {
		t.Fatalf("routing = %#v, want the speed preset for short, easy tool steps at no reasoning effort on the default tier", binding.Routing)
	}
	sections := binding.Prompt.Sections
	if len(sections) != 3 || sections[0].ID != "conversation_channel" || sections[1].ID != "answer_files" ||
		sections[2].ID != "spoken_rules" || sections[2].Title != "Spoken replies" {
		t.Fatalf("sections = %#v", sections)
	}
	text := sections[2].Text
	// The voice's full answer is markdown: it drops the visual block catalog
	// (most of a chat prompt) and keeps how to link files.
	if binding.Authority.VisualAllowed || !strings.Contains(sections[1].Text, "markdown links to files") {
		t.Fatalf("a spoken Run kept visuals (%t) or lost file links: %q", binding.Authority.VisualAllowed, sections[1].Text)
	}
	// The hand-off leads the section, right after what a call is.
	if !strings.HasPrefix(text, "This turn is a spoken conversation") || strings.Index(text, "hand it to a background subagent") > 400 {
		t.Errorf("spoken_rules does not open with the hand-off: %q", text)
	}
	for _, want := range []string{"you do no tool work yourself", "start_subagents with background true", "self-contained goal", "first say one short, natural sentence",
		"never a result you do not have yet", "call wait_subagents", "the wait ends", "message_subagent", "stop_subagents",
		"with turn_report_progress, then give the full answer as your final reply", "is not spoken, so it may use markdown lists, tables and file links",
		"plain speech, with no visual blocks", "Never answer from memory", "reply with nothing at all", "not authenticated approval"} {
		if !strings.Contains(text, want) {
			t.Errorf("spoken_rules lacks %q: %q", want, text)
		}
	}
	if strings.Contains(text, "runOutput") {
		t.Errorf("spoken_rules kept the old form wording: %q", text)
	}
}

// The voice's steps ask for the tier the host set on the turn, else on its
// call; without either they stay on the provider's default tier.
func TestModuleUsesHostServiceTier(t *testing.T) {
	cases := []struct {
		name    string
		trigger string
		call    *models.CallSession
		want    string
	}{
		{name: "none", want: ""},
		{name: "turn", trigger: "ultrafast", want: "ultrafast"},
		{name: "call", call: &models.CallSession{ServiceTier: "priority"}, want: "priority"},
		{name: "turn over call", trigger: "ultrafast", call: &models.CallSession{ServiceTier: "priority"}, want: "ultrafast"},
		{name: "call without tier", call: &models.CallSession{}, want: ""},
	}
	for _, tc := range cases {
		binding := chatBinding()
		New(DefaultConfig()).Attach(&models.ChannelMessage{ID: "m", ResponseMode: ResponseMode, ServiceTier: tc.trigger}, tc.call, binding)
		if binding.Routing == nil || binding.Routing.Step == nil || binding.Routing.Step.ServiceTier != tc.want {
			t.Fatalf("%s: routing = %#v, want service tier %q", tc.name, binding.Routing, tc.want)
		}
	}
}

// The call-start greeting is never offered start_task, so the voice never
// is: otherwise the tools and system sections change after the greeting and
// no turn of the call reuses the cached prompt. The binding's own task
// context is not changed in place.
func TestModuleWithdrawsTaskStart(t *testing.T) {
	binding := chatBinding()
	tasks := &models.HostedConversationTaskContext{ConversationID: "c", CanStart: true}
	binding.Authority.TaskStart = tasks
	New(DefaultConfig()).Attach(&models.ChannelMessage{ID: "m", ResponseMode: ResponseMode}, nil, binding)
	if got := binding.Authority.TaskStart; got == nil || got.CanStart || got.ConversationID != "c" {
		t.Fatalf("task start = %#v, want the snapshots without the start right", got)
	}
	if !tasks.CanStart {
		t.Fatal("Attach changed the resolved task context in place")
	}
}

// In a call the voice reads its history from the call's start message on,
// a fixed point, so a long chat is not sent on every turn and the call's
// prompt stays a growing, cached prefix. Outside a call nothing is cut.
func TestModuleStartsTheVoicesHistoryAtTheCall(t *testing.T) {
	spoken := &models.ChannelMessage{ID: "m", ResponseMode: ResponseMode, CallSessionID: "call-1"}
	binding := chatBinding()
	New(DefaultConfig()).Attach(spoken, &models.CallSession{ID: "call-1", StartMessageID: "start"}, binding)
	if binding.Prompt.HistoryFromMessageID != "start" {
		t.Fatalf("history from %q, want the call's start message", binding.Prompt.HistoryFromMessageID)
	}
	binding = chatBinding()
	New(DefaultConfig()).Attach(&models.ChannelMessage{ID: "m", ResponseMode: ResponseMode}, nil, binding)
	if binding.Prompt.HistoryFromMessageID != "" {
		t.Fatalf("a spoken turn outside a call reads history from %q", binding.Prompt.HistoryFromMessageID)
	}
}

// A spoken turn working on the computer's screen reads the pictures its
// actions return instead of taking screenshots or zooming strip by strip.
func TestComputerRulesSayHowToReadTheScreen(t *testing.T) {
	if !strings.Contains(computerSectionText, "take no screenshot just to look") || !strings.Contains(computerSectionText, "zoom into a region only to check a small detail") {
		t.Errorf("computer rules = %q", computerSectionText)
	}
}

// A person's spoken turn sent from their computer gets its screen actions;
// a service's line in that call (its greeting) carries where the call was
// placed but gets none: it asks nothing of the computer.
func TestOnlyAPersonsTurnGetsTheComputer(t *testing.T) {
	config := DefaultConfig()
	click := capability.ModelAction{Name: "action_openseal_computer_click", SkillID: config.ComputerSkillID, Action: "click"}
	for sender, want := range map[models.ConversationParticipantType]bool{
		models.ConversationParticipantUser:    true,
		models.ConversationParticipantService: false,
	} {
		binding := chatBinding()
		binding.ModelActions = []capability.ModelAction{click}
		trigger := &models.ChannelMessage{ID: "m", ResponseMode: ResponseMode, SentFromComputerID: "computer-1",
			Sender: models.ConversationParticipant{Type: sender, ID: "x"}}
		New(config).Attach(trigger, nil, binding)
		if got := slices.Contains(binding.Capabilities.Actions, click.Name); got != want {
			t.Errorf("%s: computer actions %v, want %v", sender, binding.Capabilities.Actions, want)
		}
	}
}
