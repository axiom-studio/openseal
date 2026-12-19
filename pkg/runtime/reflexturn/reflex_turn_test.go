package reflexturn

import (
	"context"
	"strings"
	"testing"

	"github.com/axiom-studio/openseal/pkg/capability"
	"github.com/axiom-studio/openseal/pkg/computer"
	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
	"github.com/axiom-studio/openseal/pkg/runtime/conversation"
)

func TestReflexRunMayFinishWithoutAnswer(t *testing.T) {
	binding := &agentrun.TurnRunnerBinding{SpokenUpdates: &agentrun.SpokenUpdates{MaxChars: 280}}
	New(DefaultConfig()).Attach(&models.ChannelMessage{RunMode: models.RunModeReflex, ResponseMode: "spoken"}, nil, binding)
	if !binding.Authority.FinishWithoutAnswer {
		t.Fatalf("authority = %#v, want FinishWithoutAnswer", binding.Authority)
	}
	// A Reflex call turn says nothing while it acts.
	if binding.SpokenUpdates != nil {
		t.Fatalf("spoken updates = %#v, want none", binding.SpokenUpdates)
	}
	if len(binding.Prompt.Sections) != 1 || binding.Prompt.Sections[0].ID != sectionID {
		t.Fatalf("sections = %#v", binding.Prompt.Sections)
	}
}

func TestStandardRunKeepsItsAnswer(t *testing.T) {
	updates := &agentrun.SpokenUpdates{MaxChars: 280}
	binding := &agentrun.TurnRunnerBinding{SpokenUpdates: updates}
	New(DefaultConfig()).Attach(&models.ChannelMessage{ResponseMode: "spoken"}, nil, binding)
	if binding.Authority.FinishWithoutAnswer || binding.SpokenUpdates != updates || len(binding.Prompt.Sections) != 0 {
		t.Fatalf("binding changed: authority = %#v, sections = %#v", binding.Authority, binding.Prompt.Sections)
	}
}

// The rules ask for silence on success and one line otherwise, and keep the
// direct-command and act guidance.
func TestReflexRulesAskForSilentSuccess(t *testing.T) {
	for _, want := range []string{
		"no text before or between your tool calls",
		"end with an empty reply",
		"one short line saying what stopped it",
		"xdg-open",
		"wait_for",
		"read_screen",
		"don't zoom strip by strip",
	} {
		if !strings.Contains(sectionText, want) {
			t.Errorf("reflex rules miss %q", want)
		}
	}
	if strings.Contains(sectionText, "a few words") {
		t.Errorf("reflex rules still allow a few words before tool calls")
	}
}

type namedProducer string

func (namedProducer) Kind() models.StepProducerKind { return models.StepProducerModel }
func (namedProducer) Produce(context.Context, agentrun.StepInput) (agentrun.StepOutput, error) {
	return agentrun.StepOutput{}, nil
}

func TestRemoteReplacesOnlyAReflexRunsProducer(t *testing.T) {
	config := DefaultConfig()
	config.Remote = func(_ *models.ChannelMessage, binding *agentrun.TurnRunnerBinding) agentrun.StepProducer {
		return namedProducer("remote")
	}
	reflex := &agentrun.TurnRunnerBinding{Producer: namedProducer("model")}
	New(config).Attach(&models.ChannelMessage{RunMode: models.RunModeReflex}, nil, reflex)
	if reflex.Producer != namedProducer("remote") {
		t.Fatalf("reflex producer = %v, want the remote one", reflex.Producer)
	}
	standard := &agentrun.TurnRunnerBinding{Producer: namedProducer("model")}
	New(config).Attach(&models.ChannelMessage{}, nil, standard)
	if standard.Producer != namedProducer("model") {
		t.Fatalf("standard producer = %v, want it unchanged", standard.Producer)
	}
}

func TestReflexRulesExplainTheStillTalkingMark(t *testing.T) {
	if !strings.Contains(sectionText, conversation.StillTalking) {
		t.Fatal("the Reflex rules must name the still-talking mark messages carry")
	}
}

// A Reflex message sent from a computer acts on that computer: the run
// context names it and a call without a computer goes there, so the Run
// gets no list_computers. One sent from elsewhere keeps it.
func TestReflexFromAComputerHasNoListComputers(t *testing.T) {
	actions := []capability.ModelAction{
		{SkillID: computer.SkillID, Name: computer.ListComputers},
		{SkillID: computer.SkillID, Name: computer.Launch},
		{SkillID: "openseal.other", Name: "other"},
	}
	for _, tc := range []struct {
		from string
		want []string
	}{
		{from: "computer-1", want: []string{computer.Launch}},
		{from: "", want: []string{computer.ListComputers, computer.Launch}},
	} {
		binding := &agentrun.TurnRunnerBinding{ModelActions: actions}
		New(DefaultConfig()).Attach(&models.ChannelMessage{RunMode: models.RunModeReflex, SentFromComputerID: tc.from}, nil, binding)
		if got := binding.Capabilities.Actions; strings.Join(got, ",") != strings.Join(tc.want, ",") {
			t.Errorf("sent from %q: actions = %v, want %v", tc.from, got, tc.want)
		}
	}
	if !strings.Contains(sectionText, "leave computer out") || !strings.Contains(sectionText, "launch") {
		t.Error("the Reflex rules must say to act on the computer in use and to open apps with launch")
	}
}

// Only a Run whose steps a computer with a decider may run is asked to
// plan acts for it.
func TestReflexRulesPlanActsOnlyWithADecider(t *testing.T) {
	remote := func(_ *models.ChannelMessage, binding *agentrun.TurnRunnerBinding) agentrun.StepProducer {
		return binding.Producer
	}
	for _, tc := range []struct {
		model, from string
		want        bool
	}{
		{"ollama/clef-2", "computer-1", true},
		{"", "computer-1", false},
		{"ollama/clef-2", "", false},
	} {
		config := DefaultConfig()
		config.Remote, config.DecisionModel = remote, tc.model
		binding := &agentrun.TurnRunnerBinding{}
		New(config).Attach(&models.ChannelMessage{RunMode: models.RunModeReflex, SentFromComputerID: tc.from}, nil, binding)
		if got := strings.Contains(binding.Prompt.Sections[0].Text, plannedActText); got != tc.want {
			t.Errorf("model %q from %q: planned-act rules %v, want %v", tc.model, tc.from, got, tc.want)
		}
	}
}
