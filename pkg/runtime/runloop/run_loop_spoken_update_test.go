package runloop

import (
	"strings"
	"testing"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
)

func TestSpokenUpdateRule(t *testing.T) {
	policy := agentrun.DefaultSpokenUpdates()
	work := []models.ModelToolCall{{ID: "c1", Name: "search_capabilities"}, {ID: "c2", Name: "calendar_list_events"}}
	call := func(name models.ControlToolName) models.ModelToolCall {
		return models.ModelToolCall{ID: "c-" + string(name), Name: string(name)}
	}
	step := func(text string, calls ...models.ModelToolCall) *models.AssistantEntry {
		return &models.AssistantEntry{Text: text, ToolCalls: calls}
	}
	cases := []struct {
		name   string
		policy *agentrun.SpokenUpdates
		a      *models.AssistantEntry
		want   bool
	}{
		{"a step with work calls", &policy, step(" Let me check your calendar. ", work...), true},
		{"no policy", nil, step("Let me check.", work...), false},
		{"no tool calls", &policy, step("It is Friday."), false},
		{"no text", &policy, step("  ", work...), false},
		{"more than one line", &policy, step("Let me check.\nThen I will compare.", work...), false},
		{"too long", &policy, step(strings.Repeat("a", policy.MaxChars+1), work...), false},
		{"longest allowed", &policy, step(strings.Repeat("a", policy.MaxChars), work...), true},
		{"wide characters counted as clients count them", &policy, step(strings.Repeat("😀", policy.MaxChars/2+1), work...), false},
		{"next to a control call that speaks", &policy, step("On it.", work[0], call(models.ControlToolAskUser)), false},
		{"next to a progress report", &policy, step("On it.", call(models.ControlToolReportProgress)), false},
		{"next to the final decision", &policy, step("Done.", call(models.ControlToolRequestDecision)), false},
		{"handing work to a subagent", &policy, step("On it, give me a moment.", call(models.ControlToolStartSubagents)), true},
		{"answering while subagents work", &policy, step("It is noon.", call(models.ControlToolWaitSubagents)), true},
		{"passing an instruction on", &policy, step("Sure, only the north wing.", call(models.ControlToolMessageSubagent)), true},
		{"stopping the work", &policy, step("Okay, I stopped it.", call(models.ControlToolStopSubagents)), true},
	}
	for _, tc := range cases {
		if got := spokenUpdate(tc.policy, tc.a); got != tc.want {
			t.Errorf("%s: spokenUpdate = %t, want %t", tc.name, got, tc.want)
		}
	}
}
