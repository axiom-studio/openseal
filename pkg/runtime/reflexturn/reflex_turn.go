// Package reflexturn is the Reflex turn module: what an Agent chat Run gets
// when the person asked for the reflex run mode (models.RunModeReflex), for
// quick clicks and typing on their own computer. The Run keeps the
// computer's actions and the control tools it needs to finish, a short
// system prompt, the last few messages of the chat and the fastest routing.
// Like every turn module it attaches only through the binding's seams.
package reflexturn

import (
	"github.com/axiom-studio/openseal/pkg/computer"
	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
	"github.com/axiom-studio/openseal/pkg/runtime/conversation"
)

// The reflex_rules system section is the whole prompt of a Reflex Run
// besides the kernel's own sections: no persona, Skill instructions or chat
// rules, which are most of a standard prompt and all prefill before the
// first action.
const (
	sectionID    = "reflex_rules"
	sectionTitle = "Reflex"
	sectionText  = "Act on the person's own computer for them, as fast as you can. Do the request with the computer tools. " +
		"Look at the screen only when you need to. For a predictable sequence use one act call, with wait_for where the screen has to change before the next step; use single actions when the next step depends on what you see. " +
		"Write nothing before your tool calls but a few words at most. Never narrate, explain or recap your steps. " +
		"When it is done, reply with one short line. If something blocks you, say what in one short line."
)

// Config is everything the module sets for a Reflex Run.
type Config struct {
	// ComputerSkillID is the Skill whose actions the Run keeps.
	ComputerSkillID string
	// HistoryMessages is how many of the newest chat messages the steps
	// read, with what followed each.
	HistoryMessages int
	// ContextSections are the run_context sections the Run gets.
	ContextSections []string
	// Routing is what the Run's steps ask of the model: Automatic's speed
	// preset, easy tool steps with a short answer, no reasoning (held on a
	// fixed model too) and the fastest service tier.
	Routing *models.ModelStepRouting
}

// DefaultConfig is the module's configuration for HelloSeal.
func DefaultConfig() Config {
	return Config{
		ComputerSkillID: computer.SkillID,
		HistoryMessages: 3,
		ContextSections: []string{conversation.ContextSectionRespondTo, conversation.ContextSectionReplyParent, conversation.ContextSectionWorkMachine},
		Routing: &models.ModelStepRouting{Priority: "speed", Step: &models.ModelStepRoutingStep{
			Kind: "tools", Difficulty: "easy", AnswerTokens: 40, Effort: "none", FixedModelEffort: true, ServiceTier: "ultrafast",
		}},
	}
}

// Module is the Reflex turn module.
type Module struct{ config Config }

func New(config Config) Module { return Module{config: config} }

// Attach narrows binding to Reflex when trigger asks for it; any other
// trigger leaves binding exactly as it was. It runs after the spoken-turn
// module, so a Reflex call turn keeps its spoken delivery but none of the
// voice's hand-off rules: Reflex has no subagents.
func (m Module) Attach(trigger *models.ChannelMessage, _ *models.CallSession, binding *agentrun.TurnRunnerBinding) {
	if trigger == nil || binding == nil || trigger.RunMode != models.RunModeReflex {
		return
	}
	var actions []string
	for _, action := range binding.ModelActions {
		if action.SkillID == m.config.ComputerSkillID {
			actions = append(actions, action.Name)
		}
	}
	binding.Capabilities = agentrun.CapabilityFocus{Only: true, Actions: actions}
	narrowAuthority(&binding.Authority)
	binding.Prompt.AgentInstructions = nil
	binding.Prompt.Sections = []models.ModelStepSystemSection{{ID: sectionID, Title: sectionTitle, Text: sectionText}}
	binding.Prompt.OwnPromptOnly = true
	binding.Prompt.HistoryMessages = m.config.HistoryMessages
	binding.Prompt.ContextSections = append([]string{}, m.config.ContextSections...)
	if m.config.Routing != nil {
		binding.Routing = m.config.Routing.Clone()
	}
}

// narrowAuthority leaves a Reflex Run the control tools it needs to finish:
// its answer and asking the person. No subagents, delegation, tasks,
// operations, waits, reactions, progress reports or visual answers.
func narrowAuthority(a *agentrun.ControlAuthority) {
	a.ControlToolsOnly = false
	a.VisualAllowed = false
	a.ForkAllowed, a.ForkTargets, a.DelegateTargets, a.Operations = false, nil, nil, nil
	a.CanReact, a.CanWait, a.CanReportProgress = false, false, false
	if a.TaskStart != nil && a.TaskStart.CanStart {
		tasks := *a.TaskStart
		tasks.CanStart = false
		a.TaskStart = &tasks
	}
}
