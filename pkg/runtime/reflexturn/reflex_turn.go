// Package reflexturn is the Reflex turn module: what an Agent chat Run gets
// when the person asked for the reflex run mode (models.RunModeReflex), for
// quick clicks and typing on their own computer. The Run keeps the
// computer's actions and the control tools it needs to finish, a short
// system prompt that asks it to act without a word and the last few
// messages of the chat, and it may finish without an answer. The model, its
// effort and its tier stay the Agent's own choice.
// Like every turn module it attaches only through the binding's seams.
package reflexturn

import (
	"github.com/axiom-studio/openseal/pkg/computer"
	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
	"github.com/axiom-studio/openseal/pkg/runtime/conversation"
	"github.com/axiom-studio/openseal/pkg/workspace"
)

// The reflex_rules system section is the whole prompt of a Reflex Run
// besides the kernel's own sections: no persona, Skill instructions or chat
// rules, which are most of a standard prompt and all prefill before the
// first action. Reflex is the person telling someone what to do: the act is
// the reply, so a Run that did it finishes with an empty reply and nothing
// is posted or spoken (FinishWithoutAnswer). Words are only for an answer
// the person asked for or for what stopped the act.
const (
	sectionID    = "reflex_rules"
	sectionTitle = "Reflex"
	sectionText  = "You act on the person's own computer for them, like someone told what to do: do it with the computer tools, don't talk about it. " +
		"Write no text before or between your tool calls, not even a few words. " +
		"Look at the screen only when you need to. For a predictable sequence use one act call, with wait_for where the screen has to change before the next step; use single actions when the next step depends on what you see. " +
		"Wait for what the step should show with wait_for (a text, an element or a window), not with a fixed wait: a wait is only a short pause when nothing visible marks the step done. " +
		"When the run context says which computer the person is talking from, that is the computer: leave computer out of your calls and act on it. " +
		"Take the direct way over clicking through menus: open an app with launch by its name (in act, a launch step then wait_for its window), files, folders and URLs with a command (open on macOS, xdg-open on Linux, start on Windows), and use keyboard shortcuts. " +
		"When the screen tree works, find what to click by its name with read_screen instead of a screenshot. " +
		"Do as much as you can in each step: put shell work in one command (chain it with && or a short script) instead of a command per query, and put a predictable run of input in one act. " +
		"Don't check again what a command or act already confirmed; look at the screen only when its result can't tell you. " +
		workspace.ReadingRule + " " +
		"A message marked \"" + conversation.StillTalking + "\" was sent while the person was still speaking: start on what it surely needs (opening, finding, looking), and leave sending, deleting, paying, commands and file changes until they finish: anything they add arrives as a new message, and the computer holds those calls until then. " +
		"When its words don't say yet what to do, reply with nothing and don't ask: the rest of their words follow. " +
		"When it is done, end with an empty reply: write nothing at all, no confirmation, \"Done\", \"Opened\" or recap. " +
		"Only when the person asked for information, give it in one short line. " +
		"If you can't do it or something blocks you, reply with one short line saying what stopped it, such as \"Chrome isn't installed.\" or \"No 'Followers' link on the page.\", and nothing else."

	// plannedActText joins the rules when the computer running the steps
	// has a decider (Config.DecisionModel): it finds a planned act's
	// elements and checks its steps itself, so one model step plans what
	// took a step per action.
	plannedActText = " The computer has a decider: plan the input you can foresee as one act before looking, even across screens. " +
		"Name each element in target by what it shows or what it is (\"the Replies setting\", \"the message box\"), give a type step the field it types into as target, " +
		"and give a step whose result the next one needs an expect: what the screen shows once it worked (\"Replies shows Voice selected\"). " +
		"The computer finds each element and checks each expect, and stops at the first it is not sure of, telling you where: look then, and go on from there. " +
		"Name the element of a step that sends, deletes or pays exactly as the screen shows it. " +
		"Launch an installed app the run context lists by its name, without looking for it first."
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
	// Remote, when set, lets the Run's steps run on the computer the
	// message was sent from: it returns the producer the binding uses in
	// place of the one it has (remoteloop.Producer), or that one unchanged.
	Remote RemoteSteps
	// DecisionModel is the decision model a computer running a Run's steps
	// decides with (remoteloop.Frame.DecisionModel). Set, a Run sent from
	// a computer gets the planned-act rules; empty, Reflex is as without
	// a decider.
	DecisionModel string
}

// RemoteSteps picks a Reflex Run's step producer from the message it
// answers and its narrowed binding.
type RemoteSteps func(trigger *models.ChannelMessage, binding *agentrun.TurnRunnerBinding) agentrun.StepProducer

// DefaultConfig is the module's configuration for HelloSeal.
func DefaultConfig() Config {
	return Config{
		ComputerSkillID: computer.SkillID,
		HistoryMessages: 3,
		ContextSections: []string{conversation.ContextSectionRespondTo, conversation.ContextSectionReplyParent, conversation.ContextSectionWorkMachine},
	}
}

// Module is the Reflex turn module.
type Module struct{ config Config }

func New(config Config) Module { return Module{config: config} }

// Attach narrows binding to Reflex when trigger asks for it; any other
// trigger leaves binding exactly as it was. It runs after the spoken-turn
// module, so a Reflex call turn keeps its spoken delivery but none of the
// voice's hand-off rules: Reflex has no subagents. Nor does it speak a
// step's lead text as an update: it says nothing while it acts, and only a
// final line (an answer asked for, or what stopped it) is spoken.
func (m Module) Attach(trigger *models.ChannelMessage, _ *models.CallSession, binding *agentrun.TurnRunnerBinding) {
	if trigger == nil || binding == nil || trigger.RunMode != models.RunModeReflex {
		return
	}
	var actions []string
	for _, action := range binding.ModelActions {
		if action.SkillID != m.config.ComputerSkillID {
			continue
		}
		// A message sent from a computer names it in the run context
		// (work_machine), and a call without a computer acts on it, so
		// listing the computers would be a step for nothing; on the
		// computer's own loop it is also one the host has to take back.
		if action.Name == computer.ListComputers && trigger.SentFromComputerID != "" {
			continue
		}
		actions = append(actions, action.Name)
	}
	binding.Capabilities = agentrun.CapabilityFocus{Only: true, Actions: actions}
	narrowAuthority(&binding.Authority)
	binding.Prompt.AgentInstructions = nil
	text := sectionText
	if m.config.DecisionModel != "" && m.config.Remote != nil && trigger.SentFromComputerID != "" {
		text += plannedActText
	}
	binding.Prompt.Sections = []models.ModelStepSystemSection{{ID: sectionID, Title: sectionTitle, Text: text}}
	binding.Prompt.OwnPromptOnly = true
	binding.Prompt.HistoryMessages = m.config.HistoryMessages
	binding.Prompt.ContextSections = append([]string{}, m.config.ContextSections...)
	binding.SpokenUpdates = nil
	if m.config.Remote != nil && binding.Producer != nil {
		binding.Producer = m.config.Remote(trigger, binding)
	}
}

// narrowAuthority leaves a Reflex Run the control tools it needs to finish:
// its answer and asking the person. No subagents, delegation, tasks,
// operations, waits, reactions, progress reports or visual answers. A Run
// that did what it was told finishes without an answer.
func narrowAuthority(a *agentrun.ControlAuthority) {
	a.ControlToolsOnly = false
	a.FinishWithoutAnswer = true
	a.VisualAllowed = false
	a.ForkAllowed, a.ForkTargets, a.DelegateTargets, a.Operations = false, nil, nil, nil
	a.CanReact, a.CanWait, a.CanReportProgress = false, false, false
	if a.TaskStart != nil && a.TaskStart.CanStart {
		tasks := *a.TaskStart
		tasks.CanStart = false
		a.TaskStart = &tasks
	}
}
