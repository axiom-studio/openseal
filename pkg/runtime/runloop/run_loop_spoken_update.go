package runloop

import (
	"strings"
	"unicode/utf16"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
	"github.com/axiom-studio/openseal/pkg/runtime/control"
)

// spokenUpdate applies the binding's SpokenUpdates policy to a recorded step:
// it reports whether the text the step wrote before its tool calls is the
// Run's opening update, said to the person at once (turn.commentary), rather
// than the step's narration.
//
// Only the Run's first step opens: no step of the Run has applied yet, so
// nothing of the reply has reached the person. Its calls must all be work
// (governed actions, host tools, capability search and loads): a control
// call speaks for itself (ask_user, conversation_start_task's
// acknowledgement, turn_report_progress) or ends the step, so text next to
// one stays narration and nothing is said twice.
func spokenUpdate(policy *agentrun.SpokenUpdates, run *models.AgentRun, a *models.AssistantEntry) bool {
	if policy == nil || run == nil || run.LastAppliedTurn != 0 || a == nil || len(a.ToolCalls) == 0 {
		return false
	}
	text := models.BoundStepNarration(a.Text)
	if text == "" || len(utf16.Encode([]rune(text))) > policy.MaxChars || strings.Contains(text, "\n") {
		return false
	}
	for _, call := range a.ToolCalls {
		if control.IsControlTool(call.Name) {
			return false
		}
	}
	return true
}
