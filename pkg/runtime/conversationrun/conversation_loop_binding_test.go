package conversationrun

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
	"github.com/axiom-studio/openseal/pkg/runtime/conversation"
	"github.com/axiom-studio/openseal/pkg/runtime/spokenturn"
)

func TestConversationLoopBindingSetsSeams(t *testing.T) {
	forBindingStores(t, func(t *testing.T, f *bindingFixture) {
		trigger := f.post("trigger", "user-1", "Hi")
		run := f.startRun(trigger)
		binding := f.bind(run, bindingProducer{}, runStartStandIn{})
		if binding.Session == nil || binding.Session.Revision == 0 || binding.Session.Kind != models.AgentSessionKindConversation {
			t.Fatalf("lane session not opened: %#v", binding.Session)
		}
		if _, ok := binding.Final.(conversationObservedFinal); !ok || binding.ToolCheck == nil || binding.AfterTool == nil || len(binding.Preparers) != 2 {
			t.Fatalf("seams = final %T check %v after %v preparers %d", binding.Final, binding.ToolCheck != nil, binding.AfterTool != nil, len(binding.Preparers))
		}
		if reflect.TypeOf(binding.Preparers[0]) != reflect.TypeOf(runStartStandIn{}) {
			t.Fatalf("the run-start preparer must stay first: %T", binding.Preparers[0])
		}
		authority := binding.Authority
		if !authority.CanReact || !authority.CanAskUser || authority.ExternalChannelReply || authority.EffectiveFinalMode() != agentrun.FinalModeDefault {
			t.Fatalf("authority = %#v", authority)
		}
		want := conversation.SystemSections(f.conversation, run)
		if len(binding.Prompt.Sections) != len(want) || binding.Prompt.Sections[0].ID != want[0].ID {
			t.Fatalf("prompt sections = %#v", binding.Prompt.Sections)
		}
		// Only a spoken Run opens with its first step's lead sentence.
		if binding.SpokenUpdates != nil {
			t.Fatalf("a typed chat has a speak-first policy: %#v", binding.SpokenUpdates)
		}
		// A second claim binds the same session and byte-identical sections.
		again := f.bind(run, bindingProducer{}, runStartStandIn{})
		a, _ := json.Marshal(binding.Prompt.Sections)
		b, _ := json.Marshal(again.Prompt.Sections)
		if again.Session.ID != binding.Session.ID || string(a) != string(b) {
			t.Fatal("rebinding changed the session or the system sections")
		}
		// apply only narrows: an authority that offers no ask or react tool
		// (Deterministic, decision, review) does not gain one, and a decision
		// or review authority gets no chat flags.
		chat := ConversationLoopAuthority{CanAskConversationQuestion: true, CanReact: true, ExternalChannelReply: true, ApprovalMode: models.ConversationApprovalAuto}
		if got := chat.apply(agentrun.ControlAuthority{AgentID: "agent-1"}); got.CanAskUser || got.CanReact || !got.ExternalChannelReply || got.ApprovalMode != models.ConversationApprovalAuto {
			t.Fatalf("deterministic authority = %#v", got)
		}
		if got := chat.apply(agentrun.ControlAuthority{AgentID: "agent-1", FinalMode: agentrun.FinalModeDecision}); got.CanAskUser || got.CanReact || got.ExternalChannelReply || got.ApprovalMode != "" {
			t.Fatalf("decision authority = %#v", got)
		}
		if got := (ConversationLoopAuthority{}).apply(agentrun.ControlAuthority{CanAskUser: true, CanReact: true}); got.CanAskUser || got.CanReact {
			t.Fatalf("a chat without the ask right kept it: %#v", got)
		}
	})
}

// Every chat Run's binding is offered the turn modules; the spoken-turn
// module attaches its sections after the conversation sections only when
// the trigger is spoken.
func TestConversationLoopBindingAttachesSpokenTurnModule(t *testing.T) {
	forBindingStores(t, func(t *testing.T, f *bindingFixture) {
		trigger := f.postAs("spoken", "user-1", "What's on today?", spokenturn.ResponseMode)
		run := f.startRun(trigger)
		binding := f.bind(run, bindingProducer{}, runStartStandIn{})
		sections := binding.Prompt.Sections
		want := conversation.SystemSections(f.conversation, run)
		if len(sections) != len(want)+2 || sections[len(sections)-2].ID != "answer_files" || sections[len(sections)-1].ID != "spoken_rules" {
			t.Fatalf("spoken chat sections = %#v", sections)
		}
		if binding.SpokenUpdates == nil {
			t.Fatal("a spoken chat has no speak-first policy")
		}
	})
}

// Golden check: the turn modules leave a typed chat's binding byte-identical
// to the binding of a runner without them. Only a spoken trigger changes it.
func TestTypedChatBindingUnchangedByTurnModules(t *testing.T) {
	forBindingStores(t, func(t *testing.T, f *bindingFixture) {
		trigger := f.post("typed", "user-1", "What's on today?")
		run := f.startRun(trigger)
		with := f.bind(run, bindingProducer{}, runStartStandIn{})
		modules := f.runner.modules
		f.runner.modules = nil
		without := f.bind(run, bindingProducer{}, runStartStandIn{})
		f.runner.modules = modules
		if len(modules) == 0 {
			t.Fatal("the runner has no turn modules")
		}
		if !reflect.DeepEqual(moduleView(with), moduleView(without)) {
			t.Fatalf("typed chat binding changed by the modules:\n%#v\nwant\n%#v", moduleView(with), moduleView(without))
		}
	})
}

// moduleView is what a turn module may change on a binding.
func moduleView(binding *agentrun.TurnRunnerBinding) []interface{} {
	return []interface{}{binding.Prompt, binding.Routing, binding.SpokenUpdates, binding.Authority, binding.Model, binding.ModelActions}
}
