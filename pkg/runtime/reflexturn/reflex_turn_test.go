package reflexturn

import (
	"strings"
	"testing"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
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
