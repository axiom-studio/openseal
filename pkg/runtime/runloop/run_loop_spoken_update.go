package runloop

import (
	"strings"
	"unicode/utf16"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
	"github.com/axiom-studio/openseal/pkg/runtime/control"
)

// spokenUpdate applies the binding's SpokenUpdates policy to a recorded
// step: it reports whether the text the step wrote before its tool calls is
// a spoken update, said to the person at once (turn.commentary), rather than
// the step's narration. Any step of the Run may speak one; each is its own
// event.
//
// A call that speaks for itself (ask_user, conversation_start_task's
// acknowledgement, turn_report_progress) or ends the step keeps the text
// narration, so nothing is said twice. Work calls (governed actions, host
// tools, capability search and loads) and silent control calls (subagents,
// a timed wait) leave it an update: "On it." beside start_subagents is
// heard.
//
// A step that only waits (control.Waits) speaks only when steered, that is
// when its context took in a new message from the person: then the text is
// the answer to it while the work goes on. Otherwise nothing has happened
// to tell, and the text stays narration.
func spokenUpdate(policy *agentrun.SpokenUpdates, a *models.AssistantEntry, steered bool) bool {
	if policy == nil || a == nil || len(a.ToolCalls) == 0 {
		return false
	}
	text := models.BoundStepNarration(a.Text)
	if text == "" || len(utf16.Encode([]rune(text))) > policy.MaxChars || strings.Contains(text, "\n") {
		return false
	}
	onlyWaits := true
	for _, call := range a.ToolCalls {
		if control.SpeaksForItself(call.Name) {
			return false
		}
		onlyWaits = onlyWaits && control.Waits(call.Name)
	}
	return steered || !onlyWaits
}

// steeredByMessage reports whether a step's steering took in a conversation
// message.
func steeredByMessage(plan agentrun.SteeringPlan) bool {
	for _, intervention := range plan.Prefix {
		if intervention.ConversationMessage != nil {
			return true
		}
	}
	return false
}
