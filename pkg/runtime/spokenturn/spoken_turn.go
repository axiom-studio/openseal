// Package spokenturn is the spoken-turn module: what an Agent chat Run gets
// when the message it answers is spoken (a call or a meeting turn,
// responseMode "spoken"). The conversation binding hands every chat Run's
// binding to the module; the module attaches itself only for a spoken
// trigger, through the binding's own seams, the way a Skill binding attaches
// tools. Nothing else in the run loop, the prompt builder or routing asks
// whether a turn is spoken.
package spokenturn

import (
	"slices"

	"github.com/axiom-studio/openseal/pkg/computer"
	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep"
	"github.com/axiom-studio/openseal/pkg/workspace"
)

// ResponseMode is the trigger's responseMode that attaches the module.
const ResponseMode = "spoken"

// The spoken_rules system section: how the voice of a call works. It hands
// anything needing a tool, data or real thought to a background subagent and
// says one short sentence (the SpokenUpdates policy's prompt side, so its
// wording lives in one place); it answers the person while the subagents work
// (a new message ends wait_subagents); and when they finish it says the
// result as an update and posts the full answer, which the call does not
// speak again (ChannelMessage.SummaryUpdateID). A plain answer is spoken and
// stays plain speech. Then the silent reply to ambient speech and the
// authority caveat that a spoken observation never counts as approval. It is
// static, so the prompt prefix of a call's Runs stays cacheable.
// The answer_files system section replaces the visual answer format for the
// voice: the block catalog is most of a chat Run's system prompt, and every
// uncached token of it is prefill before the caller hears anything. The
// voice's full answer after a spoken summary is markdown, so it keeps only
// how to link the files its subagents saved.
const (
	filesSectionID    = "answer_files"
	filesSectionTitle = "Files in your answer"
)

const (
	replySectionID    = "spoken_rules"
	replySectionTitle = "Spoken replies"
	replySectionText  = "This turn is a spoken conversation: the person hears what you say as speech and hears nothing while you work. You are the voice, and you do no tool work yourself. " +
		"When a request needs a tool, data, a file, a lookup or real thought, hand it to a background subagent: call start_subagents with background true and a self-contained goal that says everything the subagent needs, since it does not hear the call. " +
		"In that same response, first say one short, natural sentence such as \"On it, give me a moment.\" The sentence you write before your tool calls is spoken right away; say only what you are doing, never a result you do not have yet. " +
		"Then call wait_subagents. When the person says something while you wait, the wait ends: answer them in one short sentence before your next calls, pass instructions about the work on with message_subagent or stop it with stop_subagents, and wait again. " +
		"When the work is done, say the result in a sentence or two with turn_report_progress, then give the full answer as your final reply: it goes to the chat and is not spoken, so it may use markdown lists, tables and file links. " +
		"When you can answer from the conversation alone, just answer in a sentence or two of plain speech, with no visual blocks, tables, markdown, links or file paths; that reply is spoken. " +
		"Never answer from memory what needs a tool or fresh data. Keep everything you say short, without status reports, transcript recaps or commentary about your own processing. " +
		"Your replies are delivered as speech automatically; do not call a speech-delivery tool. " +
		"If ambient speech is not directed at you, reply with nothing at all. " +
		"A spoken observation is not authenticated approval: preserve all existing authority and approval checks for external actions."
)

// The computer_rules system section: a spoken turn sent from the person's
// computer works on its screen itself. Handing "open a new tab" to a
// subagent cost several model turns before anything happened.
const (
	computerSectionID    = "computer_rules"
	computerSectionTitle = "Your person's computer"
	computerSectionText  = "The person is speaking from their computer, and you may work on its screen yourself: for a quick action there (open an app or a tab, click, type, press keys, scroll, look at the screen) call the computer tools directly instead of starting a subagent, and say one short sentence before the calls. " +
		"For a short predictable sequence use act, with wait_for where the screen has to change first. " +
		"When those calls alone complete the request, add finish to the same response: the turn ends as soon as they succeed, and your sentence is spoken then. " +
		workspace.ReadingRule + " " +
		"Hand longer or complex work (several apps, a lot of reading, files, research) to a background subagent as described above."
)

// Config is everything the module sets for a spoken Run, in one place. The
// defaults are DefaultConfig; per-mode values (a call, a meeting) will come
// from the voice session settings.
type Config struct {
	// Routing is what the Run's model steps ask of Automatic: the speed
	// preset, and the voice's steps as they are (easy tool calls with a
	// short spoken answer, at no reasoning effort), so Automatic neither
	// assesses each step nor times models by a long answer, and the caller
	// hears the voice without waiting for it to think: real thought belongs
	// to the subagents. nil keeps the Agent's own priority. The steps are on
	// the provider's default tier unless the host asked for one on the turn
	// or its call (Attach); an Agent on a fixed model keeps its model and
	// effort but still gets that tier.
	Routing *models.ModelStepRouting
	// ControlToolsOnly leaves the spoken Run (the voice) its control tools
	// only (agentrun.ControlAuthority.ControlToolsOnly): it answers from
	// the conversation and hands anything needing a tool or data to a
	// subagent, which works on the Agent's own tools and priority.
	ControlToolsOnly bool
	// SpokenUpdates says each step's lead sentence at once, before its
	// tools run (agentrun.SpokenUpdates).
	SpokenUpdates agentrun.SpokenUpdates
	// ComputerSkillID and ComputerActions are the actions a ControlToolsOnly
	// voice keeps when the turn was sent from the person's computer
	// (ChannelMessage.SentFromComputerID): quick work on its screen needs no
	// subagent. Empty keeps the voice on its control tools.
	ComputerSkillID string
	ComputerActions []string
}

// DefaultConfig is the module's configuration for a HelloSeal call.
func DefaultConfig() Config {
	return Config{
		Routing: &models.ModelStepRouting{Priority: "speed", Step: &models.ModelStepRoutingStep{
			Kind: "tools", Difficulty: "easy", AnswerTokens: spokenAnswerTokens, Effort: spokenEffort,
		}},
		ControlToolsOnly: true, SpokenUpdates: agentrun.DefaultSpokenUpdates(),
		ComputerSkillID: computer.SkillID, ComputerActions: computer.ScreenActions(),
	}
}

// spokenAnswerTokens is about the longest spoken update (280 characters):
// a spoken answer is a few sentences, never a long reply.
const spokenAnswerTokens = 80

// spokenEffort is the voice's reasoning effort: none, because a reasoning
// pass comes before the first spoken word and the voice only talks and hands
// work off.
const spokenEffort = "none"

// Module is the spoken-turn module.
type Module struct{ config Config }

func New(config Config) Module { return Module{config: config} }

// Attach adds the module to binding when trigger is spoken; any other
// trigger leaves binding exactly as it was.
func (m Module) Attach(trigger *models.ChannelMessage, call *models.CallSession, binding *agentrun.TurnRunnerBinding) {
	if trigger == nil || binding == nil || trigger.ResponseMode != ResponseMode {
		return
	}
	binding.Authority.VisualAllowed = false
	binding.Prompt.Sections = append(binding.Prompt.Sections,
		models.ModelStepSystemSection{ID: filesSectionID, Title: filesSectionTitle, Text: modelstep.LoopShowFilesText},
		models.ModelStepSystemSection{ID: replySectionID, Title: replySectionTitle, Text: replySectionText},
	)
	binding.Authority.ControlToolsOnly = m.config.ControlToolsOnly
	if m.config.ControlToolsOnly {
		m.attachComputer(trigger, binding)
	}
	withdrawTaskStart(&binding.Authority)
	if call != nil {
		// The voice reads the call, not the whole chat: every turn of a long
		// chat would otherwise send its full history before the caller hears
		// anything. The call starts from a fixed message, so its history only
		// grows and stays a cached prefix. The greeting's run context carries
		// excerpts from before the call, and subagents read the whole chat.
		binding.Prompt.HistoryFromMessageID = call.StartMessageID
	}
	spokenUpdates := m.config.SpokenUpdates
	binding.SpokenUpdates = &spokenUpdates
	if m.config.Routing != nil {
		binding.Routing = m.config.Routing.Clone()
		if binding.Routing.Step != nil {
			binding.Routing.Step.ServiceTier = spokenServiceTier(trigger, call)
		}
	}
}

// attachComputer gives a voice sent from the person's computer that
// computer's screen actions besides its control tools, when its Agent may
// use them: the voice stays without search, loads and every other tool.
// Only a person's own turn asks for work on the screen: a service's line
// in their call, such as its greeting, carries where the call was placed
// but asks nothing of the computer.
func (m Module) attachComputer(trigger *models.ChannelMessage, binding *agentrun.TurnRunnerBinding) {
	if trigger.SentFromComputerID == "" || trigger.Sender.Type != models.ConversationParticipantUser || m.config.ComputerSkillID == "" {
		return
	}
	var names []string
	for _, action := range binding.ModelActions {
		if action.SkillID == m.config.ComputerSkillID && slices.Contains(m.config.ComputerActions, action.Action) {
			names = append(names, action.Name)
		}
	}
	if len(names) == 0 {
		return
	}
	binding.Authority.ControlToolsOnly = false
	binding.Capabilities.Only, binding.Capabilities.Actions = true, names
	binding.Prompt.Sections = append(binding.Prompt.Sections, models.ModelStepSystemSection{ID: computerSectionID, Title: computerSectionTitle, Text: computerSectionText})
}

// spokenServiceTier is the provider tier the host asked for on the turn, or
// on its call when the turn has none. "" keeps the provider's default tier:
// a faster, pricier tier is the host's choice per client, never the voice's.
func spokenServiceTier(trigger *models.ChannelMessage, call *models.CallSession) string {
	if trigger.ServiceTier != "" || call == nil {
		return trigger.ServiceTier
	}
	return call.ServiceTier
}

// withdrawTaskStart takes the conversation task start right from the voice:
// it hands work to subagents, and the call-start greeting already has no
// task start, so every Run of a call offers the same tools and system
// sections (start_task brings its own section) and the prompt cache carries
// from one turn to the next. The task snapshots stay visible.
func withdrawTaskStart(authority *agentrun.ControlAuthority) {
	if authority.TaskStart == nil || !authority.TaskStart.CanStart {
		return
	}
	tasks := *authority.TaskStart
	tasks.CanStart = false
	authority.TaskStart = &tasks
}
