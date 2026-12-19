package agentrun

import (
	"time"

	"github.com/axiom-studio/openseal/pkg/models"
)

type FinalAnswerMode string

const (
	FinalModeDefault  FinalAnswerMode = "default"
	FinalModeDecision FinalAnswerMode = "decision" // Run.Context[AgentRequestInboxContextKey]
	FinalModeSpoken   FinalAnswerMode = "spoken"   // conversation responseMode == "spoken"
)

// ControlAuthority is resolved once per claim
// (control.ResolveControlAuthority) and is constant for the claim, so the
// advertised tool list is stable. It carries the conversation flags of section 05 §7.
type ControlAuthority struct {
	AgentID           string
	FinalMode         FinalAnswerMode // "" = default
	VisualAllowed     bool
	ForkAllowed       bool
	ForkTargets       []HostedAgentTarget // other Agents a branch may target; empty = self only
	DelegateTargets   []HostedAgentTarget
	Operations        []HostedRunbookOperation
	TaskStart         *models.HostedConversationTaskContext // offered iff non-nil && CanStart && !VoiceCallStarted
	CanReportProgress bool
	CanReact          bool
	CanAskUser        bool
	CanWait           bool
	// Conversation flags (section 05 §7).
	ExternalChannelReply bool
	VoiceCallStarted     bool
	ApprovalMode         models.ConversationApprovalMode
	// RoutineOccurrence marks a Run started by a routine (schedule or
	// event), not a chat reply: it may finish silent when nothing needs the
	// person and it changed nothing.
	RoutineOccurrence bool
	// FinishWithoutAnswer lets an empty reply finish the Run with nothing
	// posted or spoken: the work it did is the reply, and the Run's
	// completion (output "silent") is what marks the message handled. A
	// turn module sets it for Runs that act for the person, such as Reflex.
	FinishWithoutAnswer bool
	// SilentAfterActions lets a reply whose actions did what the person
	// asked (finish) end with nothing posted: the actions show in the
	// chat, and a confirmation would only repeat them. Set for a reply to
	// a person's message in a HelloSeal chat; a routine, a subagent or an
	// external channel, where nobody watches the actions, still answers.
	SilentAfterActions bool
	// ControlToolsOnly offers the Run's steps its control tools and nothing
	// else: no capability search or load, host or governed tool, so none
	// can be loaded or called either. Work the Run cannot do itself goes to
	// a subagent, which resolves its own authority. The spoken-turn module
	// sets it for the voice of a call.
	ControlToolsOnly bool
}

func (a ControlAuthority) EffectiveFinalMode() FinalAnswerMode {
	if a.FinalMode == "" {
		return FinalModeDefault
	}
	return a.FinalMode
}

// ControlOrigin says who authored a control call: the model, or a
// deterministic producer (runbook engine, section 04 §12) whose calls carry a
// kernel directive and are preauthorized.
type ControlOrigin string

// ControlContext is built by the loop for each control call.
type ControlContext struct {
	Run       *models.AgentRun // re-read; Status running; LeaseOwner == WorkerID
	WorkerID  string
	Step      *models.AgentTurn // settle phase: the entry's producing step: completed && Sequence <= Run.LastAppliedTurn
	Session   *models.AgentSession
	Path      *models.AgentSessionPath // the step's session path (URL provenance, §11.4)
	Binding   *TurnRunnerBinding
	Assistant *models.SessionEntry // assistant entry holding the call
	Entry     *models.SessionEntry // this call's tool entry
	Authority ControlAuthority
	Origin    ControlOrigin
	// Arguments is the strictly decoded call input (rule 4), set by the
	// dispatcher before a handler runs. Handlers type-assert it to the value
	// their decode returned.
	Arguments interface{}
}

func (cc ControlContext) ToolName() models.ControlToolName {
	if cc.Entry == nil || cc.Entry.Tool == nil {
		return ""
	}
	return models.ControlToolName(cc.Entry.Tool.Name)
}

func (cc ControlContext) LeaseGuard(now time.Time) models.AgentRunLeaseGuard {
	return models.AgentRunLeaseGuard{WorkerID: cc.WorkerID, Now: now}
}

// OffersCapabilities is false for decision Runs, which are offered only
// their own final tool, and for a ControlToolsOnly Run: neither gets a
// capability, host or governed tool.
func (a ControlAuthority) OffersCapabilities() bool {
	return !a.ControlToolsOnly && a.EffectiveFinalMode() != FinalModeDecision
}
