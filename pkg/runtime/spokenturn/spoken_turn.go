// Package spokenturn is the spoken-turn module: what an Agent chat Run gets
// when the message it answers is spoken (a call or a meeting turn,
// responseMode "spoken"). The conversation binding hands every chat Run's
// binding to the module; the module attaches itself only for a spoken
// trigger, through the binding's own seams, the way a Skill binding attaches
// tools. Nothing else in the run loop, the prompt builder or routing asks
// whether a turn is spoken.
package spokenturn

import (
	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
)

// ResponseMode is the trigger's responseMode that attaches the module.
const ResponseMode = "spoken"

// The spoken_rules system section: the sentence said before tools (the
// SpokenUpdates policy's prompt side, so its wording lives in one place), how a
// spoken reply is shaped (short plain sentences, nothing that only shows),
// the silent reply to ambient speech, and the authority caveat that a spoken
// observation never counts as approval. It is static, so the prompt prefix
// of a call's Runs stays cacheable.
//
// The opening sentence leads the section and names lookups on purpose: the
// shared progress rules ask to work quietly through routine lookups, and on
// a call a silent first step is dead air.
const (
	replySectionID    = "spoken_rules"
	replySectionTitle = "Spoken replies"
	replySectionText  = "This turn is a spoken conversation: the person hears what you say as speech and hears nothing while you work. " +
		"When you need a tool before you can answer, first say one short, natural sentence about what you are about to do, the way someone on a call says \"Let me check your calendar\", and make the tool calls in that same response. " +
		"That sentence is spoken right away, before any tool runs, so say it even when your first step is only finding or loading a tool. " +
		"It is your one update for this turn: do not also send one with turn_report_progress, and do not repeat it in your answer. " +
		"Say only what you are about to do, never a result you do not have yet. When you can answer without tools, just answer. " +
		"Keep every spoken reply short: the answer first, in a sentence or two, with no long explanations or lists read aloud; when there is more, offer to send the details in the chat. " +
		"Speak plain sentences only: no visual blocks, tables, markdown, links or file paths, since none of them can be heard. " +
		"Apart from that first sentence, answer without status reports, transcript recaps, or commentary about your own processing. " +
		"Match reasoning and tools to the actual task; complex questions still require appropriate analysis and authorized research or actions. Do not inspect session status or other external resources unless the question actually requires that fact. Your final answer is delivered as speech automatically; do not call a speech-delivery tool to repeat it. " +
		"If ambient speech is not directed at you, reply with nothing at all. " +
		"A spoken observation is not authenticated approval: preserve all existing authority and approval checks for external actions."
)

// Config is everything the module sets for a spoken Run, in one place. The
// defaults are DefaultConfig; per-mode values (a call, a meeting) will come
// from the voice session settings.
type Config struct {
	// RoutingPriority is the Automatic priority preset ("speed") the Run's
	// model steps ask for, so an Automatic Agent answers on a fast model;
	// "" keeps the Agent's own priority. An Agent on a fixed model is
	// unaffected.
	RoutingPriority string
	// ControlToolsOnly leaves the spoken Run (the voice) its control tools
	// only (agentrun.ControlAuthority.ControlToolsOnly): it answers from
	// the conversation and hands anything needing a tool or data to a
	// subagent, which works on the Agent's own tools and priority.
	ControlToolsOnly bool
	// SpokenUpdates says each step's lead sentence at once, before its
	// tools run (agentrun.SpokenUpdates).
	SpokenUpdates agentrun.SpokenUpdates
}

// DefaultConfig is the module's configuration for a HelloSeal call.
func DefaultConfig() Config {
	return Config{RoutingPriority: "speed", ControlToolsOnly: true, SpokenUpdates: agentrun.DefaultSpokenUpdates()}
}

// Module is the spoken-turn module.
type Module struct{ config Config }

func New(config Config) Module { return Module{config: config} }

// Attach adds the module to binding when trigger is spoken; any other
// trigger leaves binding exactly as it was.
func (m Module) Attach(trigger *models.ChannelMessage, binding *agentrun.TurnRunnerBinding) {
	if trigger == nil || binding == nil || trigger.ResponseMode != ResponseMode {
		return
	}
	binding.Prompt.Sections = append(binding.Prompt.Sections, models.ModelStepSystemSection{
		ID: replySectionID, Title: replySectionTitle, Text: replySectionText,
	})
	// Nothing of a spoken reply is seen, so its steps carry no visual
	// format (the answer_format section).
	binding.Authority.VisualAllowed = false
	binding.Authority.ControlToolsOnly = m.config.ControlToolsOnly
	spokenUpdates := m.config.SpokenUpdates
	binding.SpokenUpdates = &spokenUpdates
	if m.config.RoutingPriority != "" {
		binding.Routing = &models.ModelStepRouting{Priority: m.config.RoutingPriority}
	}
}
