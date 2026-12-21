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
	"slices"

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
	sectionText  = "You act on the person's own computer for them, like someone told what to do, and don't talk about it. " +
		"Call tools silently: no text before, with or between tool calls, never \"I'm going to...\". " +
		"Answer each request in one response: one act call with every step it needs (wait_for steps where the screen must change first), planned from the screen you see and what you know of the app, also through screens you haven't seen yet (its window, menus, shortcuts, where its parts are), never one action per response. " +
		"Name the app in act's app when the steps are in an app. " +
		"Give that act an expect saying what the screen surely shows once it worked (the app's window focused, a window open or gone, a region of the screenshot that changed or must stay as it was) and done true: the computer checks expect itself and the run ends with no further look; you hear back only when a step failed or expect didn't hold. " +
		"Set done true on whichever call completes the request, instead of a separate finish; leave it out only when what to do next depends on something you can't state in expect. " +
		"When you hear back, answer the same way: one act with what is left, its expect and done; go on like that until the whole request is done, however many steps, batching repeats (duplicate, array, copy and paste), and stop only when it truly can't be done or the person stops you. " +
		"Earlier requests in the chat are done: their act calls, or the lines listing earlier steps, say what was done; don't redo or check them. " +
		"When a \"" + computer.ScreenAtStart + "\" message follows the request, it is the computer's screen as you started (the focused window, the other windows and, when attached, a screenshot whose pixels clicks use): act on it; screenshot only zooms into part of the last full one. " +
		"When the run context says which computer the person is talking from, that is the computer: leave computer out of your calls and act on it. " +
		"Open an app, or switch to one already open, with launch and its name: one call, never the launcher, the window switcher or typing its name. To only open it, call launch with done true, with no wait_for after it. " +
		"Work through the app's own UI (clicks, keys, menus, shortcuts when faster); never type code into a console, terminal or script editor unless the person asks for that. " +
		"Wait with wait_for, never with repeated screenshots or a fixed wait; keep its default timeout. " +
		workspace.ReadingRule + " " +
		"Don't check again what an act already showed. " +
		"A message marked \"" + conversation.StillTalking + "\" was sent while the person was still speaking: start on what it surely needs (opening, finding, looking), and leave sending, deleting and paying until they finish: anything they add arrives as a new message, and the computer holds those clicks and keys until then. " +
		"When its words don't say yet what to do, reply with nothing and don't ask: the rest of their words follow. " +
		"When it is done, write nothing at all: no confirmation, \"Done\", \"Opened\" or recap. " +
		"Only when the person asked for information, give it in one short line. " +
		"If a thing the person named isn't on the screen and one try to reveal it doesn't show it, say so in one short sentence and stop; that is for a missing target, not a long task. " +
		"If you can't do it or something blocks you, reply with one short line saying what stopped it, such as \"Chrome isn't installed.\" or \"No 'Followers' link on the page.\", and nothing else."
)

// Config is everything the module sets for a Reflex Run.
type Config struct {
	// ComputerSkillID is the Skill whose actions the Run keeps, and
	// ComputerActions which of them: Reflex works the computer as a person
	// does, through its screen with the pointer and keyboard (screenshot,
	// click, move, drag, scroll, type, key, act, wait_for), and opens apps
	// with launch: one call of about a second, where the launcher took
	// three model steps and a click that only selected the app. No
	// commands, file operations, present or list_computers:
	// they are other ways of working, and every tool is input on every
	// step.
	ComputerSkillID string
	ComputerActions []string
	// HistoryMessages is how many of the newest chat messages the steps
	// read, with what followed each.
	HistoryMessages int
	// FullSteps is how many of the newest model steps the requests keep
	// whole (agentrun.PromptContribution.FullSteps): older ones become a
	// line each and only the newest steps' reasoning is sent back, so a
	// long Run's request stays small enough to go out in one round trip.
	FullSteps int
	// ContextSections are the run_context sections the Run gets.
	ContextSections []string
	// Remote, when set, lets the Run's steps run on the computer the
	// message was sent from: it returns the producer the binding uses in
	// place of the one it has (remoteloop.Producer), or that one unchanged.
	Remote RemoteSteps
}

// RemoteSteps picks a Reflex Run's step producer from the message it
// answers and its narrowed binding.
type RemoteSteps func(trigger *models.ChannelMessage, binding *agentrun.TurnRunnerBinding) agentrun.StepProducer

// DefaultConfig is the module's configuration for HelloSeal.
func DefaultConfig() Config {
	return Config{
		ComputerSkillID: computer.SkillID,
		ComputerActions: []string{computer.Screenshot, computer.Click, computer.Move, computer.Drag, computer.Scroll,
			computer.Type, computer.Key, computer.Launch, computer.Act, workspace.OpWaitFor},
		HistoryMessages: 3,
		FullSteps:       3,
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
		if action.SkillID != m.config.ComputerSkillID || !slices.Contains(m.config.ComputerActions, action.Action) {
			continue
		}
		actions = append(actions, action.Name)
	}
	binding.Capabilities = agentrun.CapabilityFocus{Only: true, Actions: actions}
	narrowAuthority(&binding.Authority)
	binding.Prompt.AgentInstructions = nil
	binding.Prompt.Sections = []models.ModelStepSystemSection{{ID: sectionID, Title: sectionTitle, Text: sectionText}}
	binding.Prompt.OwnPromptOnly = true
	binding.Prompt.HistoryMessages = m.config.HistoryMessages
	binding.Prompt.FullSteps = m.config.FullSteps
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
