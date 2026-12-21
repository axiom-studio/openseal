package reflexturn

import (
	"context"
	"slices"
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
	// A long Run's older steps go to the model as a line each.
	if binding.Prompt.FullSteps != 3 {
		t.Fatalf("full steps = %d, want 3", binding.Prompt.FullSteps)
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
		"Call tools silently: no text before, with or between tool calls",
		"When it is done, write nothing at all",
		"and done true: the computer checks expect itself",
		"When you hear back, answer the same way: one act with what is left",
		"never with repeated screenshots or a fixed wait",
		"one short line saying what stopped it",
		"Open an app, or switch to one already open, with launch",
		"call launch with done true, with no wait_for after it",
		"wait_for",
		"one act call",
		"Give that act an expect",
		"Name the app in act's app when the steps are in an app",
		"Earlier requests in the chat are done",
		"never one action per response",
		"take no screenshot just to look",
		"\"Screen at start\" message follows the request",
		"screenshot only zooms into part of the last full one",
		"one try to reveal it doesn't show it, say so in one short sentence and stop",
		"that is for a missing target, not a long task",
		"go on like that until the whole request is done, however many steps",
		"never type code into a console, terminal or script editor unless the person asks for that",
	} {
		if !strings.Contains(sectionText, want) {
			t.Errorf("reflex rules miss %q", want)
		}
	}
	if strings.Contains(sectionText, "a few words") {
		t.Errorf("reflex rules still allow a few words before tool calls")
	}
	// The screen is seen in pictures only.
	for _, gone := range []string{"text true", "OCR", "accessibility", "read_screen", "a text appearing"} {
		if strings.Contains(sectionText, gone) {
			t.Errorf("reflex rules still mention %q", gone)
		}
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

// A Reflex Run works the screen with the pointer and keyboard and opens
// apps with launch: no commands, file operations, present or
// list_computers, wherever it was sent from.
func TestReflexWorksTheScreenAndLaunches(t *testing.T) {
	// A ModelAction's Name is its tool name, Action the Skill's action.
	tool := func(action string) string { return "action_openseal_computer_" + action }
	var actions []capability.ModelAction
	for _, action := range computer.Actions() {
		actions = append(actions, capability.ModelAction{SkillID: computer.SkillID, Name: tool(action), Action: action})
	}
	actions = append(actions, capability.ModelAction{SkillID: "openseal.other", Name: "action_openseal_other_act", Action: computer.Act})
	var want []string
	for _, action := range []string{computer.Screenshot, computer.Click, computer.Move, computer.Drag, computer.Scroll, computer.Type, computer.Key, computer.Launch, computer.Act, "wait_for"} {
		want = append(want, tool(action))
	}
	for _, from := range []string{"computer-1", ""} {
		binding := &agentrun.TurnRunnerBinding{ModelActions: actions}
		New(DefaultConfig()).Attach(&models.ChannelMessage{RunMode: models.RunModeReflex, SentFromComputerID: from}, nil, binding)
		got := slices.Clone(binding.Capabilities.Actions)
		slices.Sort(got)
		sorted := slices.Clone(want)
		slices.Sort(sorted)
		if !slices.Equal(got, sorted) {
			t.Errorf("sent from %q: actions = %v, want %v", from, got, sorted)
		}
	}
	for _, gone := range []string{"&&", "xdg-open", "read_screen"} {
		if strings.Contains(sectionText, gone) {
			t.Errorf("reflex rules still mention %q", gone)
		}
	}
}
