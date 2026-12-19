package models

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/axiom-studio/openseal/pkg/capability"
	kernelteam "github.com/axiom-studio/openseal/pkg/team"
)

// ConversationMessageDelivery is the durable receipt for a channel message
// that the scheduler delivered to an already-active foreground conversation
// Run as pending human input.
type ConversationMessageDelivery struct {
	ConversationID      string                  `json:"conversationId"`
	MessageID           string                  `json:"messageId"`
	Sequence            int64                   `json:"sequence"`
	ThreadRootMessageID string                  `json:"threadRootMessageId,omitempty"`
	Sender              ConversationParticipant `json:"sender"`
}

func ConversationFollowUpInterventionID(scope Scope, messageID string) string {
	return StableConversationID(scope, "conversation-follow-up:"+messageID, "intervention")
}

// ConversationRunFollowUps returns the messages delivered to this foreground
// Run after its trigger, in delivery order.
func ConversationRunFollowUps(run *AgentRun) []ConversationMessageDelivery {
	if run == nil {
		return nil
	}
	conversationID, _ := run.Context[ConversationRunConversationIDContextKey].(string)
	var result []ConversationMessageDelivery
	for _, intervention := range run.PendingInterventions {
		delivery := intervention.ConversationMessage
		if delivery != nil && delivery.ConversationID == conversationID && delivery.MessageID != "" &&
			intervention.ID == ConversationFollowUpInterventionID(run.Scope, delivery.MessageID) {
			result = append(result, *delivery)
		}
	}
	return result
}

const (
	ConversationRunConversationIDContextKey = "conversationId"
	ConversationRunTriggerIDContextKey      = "triggerMessageId"
	ConversationRunSchedulerParticipant     = "conversation-run-scheduler"
	// ConversationRunModelContextKey is the model the person picked in the
	// conversation's composer. The host runs the Run's model steps on it
	// instead of the Agent's saved model.
	ConversationRunModelContextKey = "conversationModel"
	// ServiceTierContextKey is the provider service tier the Run's trigger
	// message asked for (ChannelMessage.ServiceTier). Every subagent of the
	// Run inherits it (InheritServiceTier).
	ServiceTierContextKey = "serviceTier"
	// SentFromComputerContextKey is the person's computer the Run's trigger
	// message was sent from (ChannelMessage.SentFromComputerID). Every
	// subagent of the Run inherits it (InheritSentFromComputer).
	SentFromComputerContextKey = "sentFromComputerId"
	// RunModeContextKey is the run mode the Run's trigger message asked for
	// (ChannelMessage.RunMode).
	RunModeContextKey = "runMode"
)

// RunModeReflex is the run mode for quick work on the person's computer:
// the Run gets the computer's actions, a short prompt, recent history only
// and the fastest routing.
const RunModeReflex = "reflex"

// ValidRunMode reports whether mode is a run mode a message may ask for.
func ValidRunMode(mode string) bool { return mode == "" || mode == RunModeReflex }

// liveModelNamePattern is a gateway model name, such as
// openai/gpt-realtime-2.1.
var liveModelNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,199}$`)

// ValidLiveModelName reports whether model can name the live model a
// message asks for (ChannelMessage.LiveModel).
func ValidLiveModelName(model string) bool { return liveModelNamePattern.MatchString(model) }

// RunMode is the run mode the work was asked in, "" for standard.
func RunMode(run *AgentRun) string {
	if run == nil {
		return ""
	}
	mode, _ := run.Context[RunModeContextKey].(string)
	return strings.TrimSpace(mode)
}

// RunServiceTier is the provider service tier the host asked for on run, or
// "" for the provider's default.
func RunServiceTier(run *AgentRun) string {
	if run == nil {
		return ""
	}
	tier, _ := run.Context[ServiceTierContextKey].(string)
	return strings.TrimSpace(tier)
}

// InheritServiceTier sets a child Run's context to its source Run's service
// tier, whatever the child's Agent or task: the tier follows the client the
// work was asked from. A branch cannot pick a tier of its own.
func InheritServiceTier(source *AgentRun, context map[string]interface{}) map[string]interface{} {
	tier := RunServiceTier(source)
	if tier == "" {
		delete(context, ServiceTierContextKey)
		return context
	}
	if context == nil {
		context = map[string]interface{}{}
	}
	context[ServiceTierContextKey] = tier
	return context
}

// RunSentFromComputer is the id of the person's computer the work was asked
// from, or "" when it was not asked from one.
func RunSentFromComputer(run *AgentRun) string {
	if run == nil {
		return ""
	}
	id, _ := run.Context[SentFromComputerContextKey].(string)
	return strings.TrimSpace(id)
}

// InheritSentFromComputer sets a child Run's context to the computer its
// source Run was asked from: a subagent works for the same person at the
// same computer. A branch cannot name a computer of its own.
func InheritSentFromComputer(source *AgentRun, context map[string]interface{}) map[string]interface{} {
	id := RunSentFromComputer(source)
	if id == "" {
		delete(context, SentFromComputerContextKey)
		return context
	}
	if context == nil {
		context = map[string]interface{}{}
	}
	context[SentFromComputerContextKey] = id
	return context
}

func ValidateConversationRun(run *AgentRun) error {
	if run == nil || run.Kind != RunKindConversation || (run.Owner.Type != OwnerTypeTeam && run.Owner.Type != OwnerTypeAgent) {
		return fmt.Errorf("%w: Team- or Agent-owned conversation Run is required", ErrInvalidAgentRun)
	}
	if run.Owner.Type == OwnerTypeAgent && run.AssignedAgentID != run.Owner.ID {
		return fmt.Errorf("%w: Agent-owned conversation Run must be assigned to its owner", ErrInvalidAgentRun)
	}
	conversationID, conversationOK := run.Context[ConversationRunConversationIDContextKey].(string)
	triggerID, triggerOK := run.Context[ConversationRunTriggerIDContextKey].(string)
	root, _ := run.Context["threadRootMessageId"].(string)
	if root != "" && !IsValidOpaqueIdentifier(root, 128) {
		return ErrInvalidAgentRun
	}
	reason, _ := run.Context[RoutingReasonContextKey].(string)
	if !conversationOK || !triggerOK || !IsValidOpaqueIdentifier(conversationID, 128) || !IsValidOpaqueIdentifier(triggerID, 128) ||
		run.ConcurrencyKey != ConversationRunLane(conversationID, root, run.AssignedAgentID) || len(reason) > MaximumRoutingReasonBytes {
		return fmt.Errorf("%w: conversation Run context or concurrency key is invalid", ErrInvalidAgentRun)
	}
	return validateConversationRunSession(run)
}

// External provider messages never inherit the agent’s other private work.
func IsExternalChannelConversation(conversation *Conversation) bool {
	return conversation != nil && conversation.Origin != nil && conversation.Origin.Kind == ConversationReferenceExternalSource
}

// An explicit thread remains inside its conversation. Its root scopes model
// context and execution; unthreaded application chats have no such scope.
func ExternalConversationThreadRoot(conversation *Conversation, trigger *ChannelMessage) string {
	if trigger == nil {
		return ""
	}
	// Telegram DM reply IDs identify quoted messages, not separate conversations.
	// Keep real Telegram topics isolated, and retain Slack's thread semantics.
	if source := trigger.ExternalSource; IsExternalChannelConversation(conversation) && source != nil &&
		source.Provider == "telegram" && source.ChannelType == "private" &&
		!strings.HasPrefix(source.ThreadID, "topic:") && !strings.HasPrefix(source.ThreadID, "direct-topic:") {
		return ""
	}
	if trigger.ThreadRootID != "" {
		return trigger.ThreadRootID
	}
	if trigger.StartsThread {
		return trigger.ID
	}
	if IsExternalChannelConversation(conversation) {
		return trigger.ID
	}
	return ""
}

// TeamRosterReader reads the current Team deployment for roster checks.
type TeamRosterReader interface {
	GetTeamDeployment(context.Context, capability.ScopeReference, string) (*kernelteam.Deployment, error)
}

type TeamHandoffMessageReader interface {
	GetChannelMessage(context.Context, Scope, string, string) (*ChannelMessage, error)
}

const (
	// RoutingReasonContextKey carries the router's reason onto the answer.
	RoutingReasonContextKey = "routingReason"
)

// IsTeamMemberRun reports whether run is a Team member's answer to a Team
// channel message: an ordinary conversation Run, assigned to that member.
func IsTeamMemberRun(run *AgentRun) bool {
	return run != nil && run.Kind == RunKindConversation && run.Owner.Type == OwnerTypeTeam &&
		strings.TrimSpace(run.AssignedAgentID) != ""
}

// ConversationRunLane is a conversation Run's concurrency key: the channel or
// one thread of it, then the Agent working in it. It is the same rule for an
// Agent's own chat and a Team member's, so once a member is assigned its Run
// is an Agent Run like any other. Only a Team's unassigned routing Run keeps
// the bare channel lane. Hosts that verify a Run's chat origin compare against
// it.
func ConversationRunLane(conversationID, threadRoot, assignedAgentID string) string {
	lane := conversationID
	if threadRoot != "" {
		lane += ":thread:" + threadRoot
	}
	if assignedAgentID != "" {
		lane += ":agent:" + assignedAgentID
	}
	return lane
}

// ConversationRunContextLane is the lane a conversation Run's chat context
// names: its conversation, thread and Agent. It equals the concurrency key of
// a foreground Run; the work Run of a background conversation task keeps the
// lane of the chat it came from in its context while it runs on its own
// "task:<id>" key.
func ConversationRunContextLane(run *AgentRun) string {
	if run == nil {
		return ""
	}
	conversationID, _ := run.Context[ConversationRunConversationIDContextKey].(string)
	if conversationID == "" {
		return ""
	}
	root, _ := run.Context["threadRootMessageId"].(string)
	return ConversationRunLane(conversationID, root, run.AssignedAgentID)
}

// ReplyRunGuard fences a final reply: the reply commits only while the Run is
// running under WorkerID's live lease with InterventionCount interventions.
type ReplyRunGuard struct {
	Scope             Scope
	RunID             string
	WorkerID          string
	ConcurrencyKey    string
	InterventionCount int
}
