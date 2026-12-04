package runloop

import (
	"strings"
	"testing"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
)

func TestSpokenUpdateRule(t *testing.T) {
	policy := agentrun.DefaultSpokenUpdates()
	first := &models.AgentRun{ID: "run-1"}
	work := []models.ModelToolCall{{ID: "c1", Name: "search_capabilities"}, {ID: "c2", Name: "calendar_list_events"}}
	step := func(text string, calls ...models.ModelToolCall) *models.AssistantEntry {
		return &models.AssistantEntry{Text: text, ToolCalls: calls}
	}
	cases := []struct {
		name   string
		policy *agentrun.SpokenUpdates
		run    *models.AgentRun
		a      *models.AssistantEntry
		want   bool
	}{
		{"first step with work calls", &policy, first, step(" Let me check your calendar. ", work...), true},
		{"no policy", nil, first, step("Let me check.", work...), false},
		{"a later step", &policy, &models.AgentRun{ID: "run-1", LastAppliedTurn: 1}, step("Let me check.", work...), false},
		{"no tool calls", &policy, first, step("It is Friday."), false},
		{"no text", &policy, first, step("  ", work...), false},
		{"more than one line", &policy, first, step("Let me check.\nThen I will compare.", work...), false},
		{"too long", &policy, first, step(strings.Repeat("a", policy.MaxChars+1), work...), false},
		{"longest allowed", &policy, first, step(strings.Repeat("a", policy.MaxChars), work...), true},
		{"wide characters counted as clients count them", &policy, first, step(strings.Repeat("😀", policy.MaxChars/2+1), work...), false},
		{"next to a control call", &policy, first, step("On it.", work[0], models.ModelToolCall{ID: "c3", Name: string(models.ControlToolAskUser)}), false},
	}
	for _, tc := range cases {
		if got := spokenUpdate(tc.policy, tc.run, tc.a); got != tc.want {
			t.Errorf("%s: spokenUpdate = %t, want %t", tc.name, got, tc.want)
		}
	}
}
