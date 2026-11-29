package conversationrun

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runbook"
	"github.com/axiom-studio/openseal/pkg/runtime/conversation"
)

func runReportingChannelKey(owner models.ObjectiveOwner, policy *runbook.ReportingPolicy) string {
	if policy == nil {
		return ""
	}
	return "run-reporting-channel:" + string(owner.Type) + ":" + owner.ID + ":" + policy.Channel
}

// PrepareRunReporting opens the reporting channel a Runbook's policy selects
// and records it in a new Run's context values; it returns the channel and the
// key of the Run's start message.
func PrepareRunReporting(
	ctx context.Context,
	store models.ConversationStore,
	scope models.Scope,
	owner models.ObjectiveOwner,
	policy *runbook.ReportingPolicy,
	person string,
	runID string,
	contextValues map[string]interface{},
) (*models.Conversation, string, error) {
	if policy == nil {
		return nil, "", nil
	}
	if store == nil {
		return nil, "", errors.New("run reporting requires a conversation store")
	}
	channel, err := EnsureRunReportingChannel(ctx, store, scope, owner, policy, person)
	if err != nil {
		return nil, "", err
	}
	messageKey := "run-reporting-start:" + runID
	messageID := models.StableConversationID(scope, messageKey, "message")
	contextValues[models.ConversationRunConversationIDContextKey] = channel.ID
	contextValues[models.ConversationRunTriggerIDContextKey] = messageID
	contextValues[models.RunReportingRootRunIDContextKey] = runID
	milestones := make([]interface{}, len(policy.Milestones))
	for index, milestone := range policy.Milestones {
		milestones[index] = string(milestone)
	}
	contextValues[models.RunReportingMilestonesContextKey] = milestones
	return channel, messageKey, nil
}

// EnsureRunReportingChannel materializes the durable work channel selected by
// an active Runbook. Activations and Runs both call this boundary so accepted
// compositions expose their channel immediately while execution safely reuses
// the same owner-scoped Conversation. person is the one the activation acts
// for; the channel is created for them.
func EnsureRunReportingChannel(
	ctx context.Context,
	store models.ConversationStore,
	scope models.Scope,
	owner models.ObjectiveOwner,
	policy *runbook.ReportingPolicy,
	person string,
) (*models.Conversation, error) {
	if policy == nil {
		return nil, nil
	}
	if store == nil {
		return nil, errors.New("run reporting requires a conversation store")
	}
	channel, _, err := conversation.NewService(store).CreateConversation(ctx, conversation.CreateConversationRequest{
		Scope: scope, Owner: owner, Title: strings.TrimSpace(policy.Title), CreatedBy: person,
		IdempotencyKey: runReportingChannelKey(owner, policy),
	})
	return channel, err
}

// ProjectRunReportingStart posts a Run's start message to its reporting
// channel when the Run reports the started milestone.
func ProjectRunReportingStart(
	ctx context.Context,
	store models.ConversationStore,
	channel *models.Conversation,
	messageKey string,
	run *models.AgentRun,
) error {
	if store == nil || channel == nil || run == nil || messageKey == "" || !models.RunReportsMilestone(run, runbook.ReportingStarted) {
		return nil
	}
	service := conversation.NewService(store)
	_, err := service.PostChannelMessage(ctx, conversation.PostChannelMessageRequest{
		Scope: channel.Scope, ConversationID: channel.ID, ExpectedRevision: channel.Revision,
		Sender:            models.ConversationParticipant{Type: models.ConversationParticipantAgent, ID: run.AssignedAgentID},
		SenderDisplayName: "Agent", Intent: models.MessageIntentUpdate,
		Content: "Started: " + strings.TrimSpace(run.Goal), Audience: models.ConversationAudience{Kind: models.ConversationAudienceChannel},
		References:     []models.ConversationReference{{Kind: models.ConversationReferenceRun, ID: run.ID}},
		IdempotencyKey: messageKey,
	})
	if errors.Is(err, models.ErrRevisionConflict) {
		latest, getErr := service.GetConversation(ctx, channel.Scope, channel.ID)
		if getErr != nil {
			return getErr
		}
		_, err = service.PostChannelMessage(ctx, conversation.PostChannelMessageRequest{
			Scope: latest.Scope, ConversationID: latest.ID, ExpectedRevision: latest.Revision,
			Sender:            models.ConversationParticipant{Type: models.ConversationParticipantAgent, ID: run.AssignedAgentID},
			SenderDisplayName: "Agent", Intent: models.MessageIntentUpdate,
			Content: "Started: " + strings.TrimSpace(run.Goal), Audience: models.ConversationAudience{Kind: models.ConversationAudienceChannel},
			References:     []models.ConversationReference{{Kind: models.ConversationReferenceRun, ID: run.ID}},
			IdempotencyKey: messageKey,
		})
	}
	return err
}

// ProjectConversationRunbookStart acknowledges an on-demand operation as soon
// as its durable child Run exists. The conversation parent may remain blocked
// on work or approval for hours; users must not need to send the command again
// merely to learn whether it started. A Run may start several operations, so
// the message is keyed per child.
func ProjectConversationRunbookStart(ctx context.Context, store models.ConversationStore, source *models.AgentRun, summary string, child *models.AgentRun) error {
	summary = strings.TrimSpace(summary)
	if store == nil || source == nil || summary == "" || child == nil || source.Kind != models.RunKindConversation {
		return nil
	}
	conversationID, _ := source.Context[models.ConversationRunConversationIDContextKey].(string)
	triggerID, _ := source.Context[models.ConversationRunTriggerIDContextKey].(string)
	conversationID, triggerID = strings.TrimSpace(conversationID), strings.TrimSpace(triggerID)
	if conversationID == "" || triggerID == "" {
		return nil
	}
	service := conversation.NewService(store)
	channel, err := service.GetConversation(ctx, source.Scope, conversationID)
	if err != nil {
		return err
	}
	post := func(current *models.Conversation) error {
		_, postErr := service.PostChannelMessage(ctx, conversation.PostChannelMessageRequest{
			Scope: current.Scope, ConversationID: current.ID, ExpectedRevision: current.Revision,
			Sender:            models.ConversationParticipant{Type: models.ConversationParticipantAgent, ID: source.AssignedAgentID},
			SenderDisplayName: "Agent", Intent: models.MessageIntentUpdate,
			Content:  "Started: " + summary,
			Audience: models.ConversationAudience{Kind: models.ConversationAudienceChannel}, ReplyToMessageID: triggerID,
			References:     []models.ConversationReference{{Kind: models.ConversationReferenceRun, ID: child.ID}},
			IdempotencyKey: "conversation-runbook-start:" + source.ID + ":" + child.ID,
		})
		return postErr
	}
	if err = post(channel); errors.Is(err, models.ErrRevisionConflict) {
		channel, err = service.GetConversation(ctx, source.Scope, conversationID)
		if err != nil {
			return err
		}
		err = post(channel)
	}
	return err
}

// ProjectTerminalRunReporting posts a terminal Run's report to the
// conversation it reports to.
func ProjectTerminalRunReporting(ctx context.Context, store models.ConversationStore, run *models.AgentRun) error {
	if store == nil || run == nil || !models.IsTerminalAgentRunStatus(run.Status) {
		return nil
	}
	if models.FailedConversationReportCandidate(run) {
		return ProjectFailedConversationReply(ctx, store, run)
	}
	rootRunID, _ := run.Context[models.RunReportingRootRunIDContextKey].(string)
	if strings.TrimSpace(rootRunID) == "" || strings.TrimSpace(rootRunID) != run.ID {
		return nil
	}
	conversationID, _ := run.Context[models.ConversationRunConversationIDContextKey].(string)
	rootMessageID, _ := run.Context[models.ConversationRunTriggerIDContextKey].(string)
	conversationID, rootMessageID = strings.TrimSpace(conversationID), strings.TrimSpace(rootMessageID)
	if conversationID == "" || rootMessageID == "" {
		return nil
	}
	milestone := runbook.ReportingCompleted
	content := "Completed: " + strings.TrimSpace(run.Goal)
	if run.Status != models.AgentRunStatusCompleted {
		milestone = runbook.ReportingFailed
		content = fmt.Sprintf("%s: %s", terminalRunStatusLabel(run.Status), strings.TrimSpace(run.Goal))
		if run.Status == models.AgentRunStatusFailed {
			content = conversation.TerminalRunFailureReply(ctx, store, store, run)
		}
	}
	if !models.RunReportsMilestone(run, milestone) {
		return nil
	}
	// A task's work Run answers through the chat delivery; the only task
	// report is its source Run's acknowledgment.
	task, sourceTaskReport, taskErr := conversation.TaskForReport(ctx, store, run)
	if taskErr != nil {
		return taskErr
	}
	if task != nil && !sourceTaskReport {
		return models.ErrInvalidConversationTask
	}
	if task == nil && run.Kind == models.RunKindConversation {
		// A chat Run (a routine occurrence, say) answered through the chat
		// delivery; its end only drives the external mirror of that answer.
		return nil
	}
	intent := models.MessageIntentUpdate
	audience := models.ConversationAudience{Kind: models.ConversationAudienceChannel}
	broadcast := true
	responseMode := ""
	references := []models.ConversationReference{{Kind: models.ConversationReferenceRun, ID: run.ID}}
	if task != nil {
		source, err := store.GetChannelMessage(ctx, task.Scope, task.ConversationID, task.SourceMessageID)
		if err != nil {
			return err
		}
		if source == nil {
			return models.ErrChannelMessageNotFound
		}
		responseMode = source.ResponseMode
		// Visibility inherits the canonical source and its thread ancestors.
		// Channel here preserves the original sender's implicit access to a
		// directed question without widening access past those ancestors.
		audience = models.ConversationAudience{Kind: models.ConversationAudienceChannel}
		broadcast = source.ThreadRootID == "" || source.BroadcastToChannel
		// The acknowledgment leaves the request open, like a continued
		// task's handoff: the task's own reply resolves it, and a canceled
		// task gets the same cancellation notice as any chat Run.
		content = task.Acknowledgment
		intent = models.MessageIntentAnswer
		references = append(references, models.ConversationReference{Kind: models.ConversationReferenceTask, ID: task.ID},
			models.ConversationReference{Kind: models.ConversationReferenceRun, ID: task.WorkRunID})
	}
	replyTo := rootMessageID
	service := conversation.NewService(store)
	channel, err := service.GetConversation(ctx, run.Scope, conversationID)
	if err != nil {
		return err
	}
	request := conversation.PostChannelMessageRequest{
		Scope: run.Scope, ConversationID: channel.ID, ExpectedRevision: channel.Revision,
		Sender:            models.ConversationParticipant{Type: models.ConversationParticipantAgent, ID: run.AssignedAgentID},
		SenderDisplayName: "Agent", Intent: intent, Content: content,
		Audience: audience, ReplyToMessageID: replyTo, BroadcastToChannel: broadcast,
		ResponseMode:   responseMode,
		References:     references,
		IdempotencyKey: "run-reporting-terminal:" + run.ID + ":" + string(run.Status),
	}
	_, err = service.PostChannelMessage(ctx, request)
	if errors.Is(err, models.ErrRevisionConflict) {
		latest, getErr := service.GetConversation(ctx, run.Scope, conversationID)
		if getErr != nil {
			return getErr
		}
		request.ExpectedRevision = latest.Revision
		_, err = service.PostChannelMessage(ctx, request)
	}
	if errors.Is(err, models.ErrMessageConflict) {
		if saved, replayErr := service.ReplayLegacySpokenResponse(ctx, request); replayErr != nil {
			return replayErr
		} else if saved != nil {
			return nil
		}
	}
	return err
}

// conversationReplyPlacement is where a chat Run's answer goes: a reply
// that resolves its trigger; for a task's Run, a reply after the
// acknowledgment that resolved it; for a routine occurrence, a new top-level
// message in the chat. An occurrence's trigger is the message that made the
// routine, which it does not answer.
func conversationReplyPlacement(run *models.AgentRun, triggerID string) (replyTo, resolves string) {
	if models.RoutineOccurrenceRun(run) {
		return "", ""
	}
	// The chat Run that started a task already answered its request with
	// the acknowledgment; the task's answer follows it in the thread.
	if run != nil && run.Context[models.ConversationTaskContextKey] != nil {
		return triggerID, ""
	}
	return triggerID, triggerID
}

// FindConversationRunAnswer is the answer a terminal chat Run posted: its
// reply, or the failure reply it got. It is nil when the Run posted nothing,
// as a silent routine occurrence does.
func FindConversationRunAnswer(ctx context.Context, store models.ConversationStore, run *models.AgentRun) (*models.ChannelMessage, error) {
	conversationID, _ := run.Context[models.ConversationRunConversationIDContextKey].(string)
	for _, key := range []string{models.ConversationTaskFinalResponseKey(run), TerminalConversationFailureReplyKey(run)} {
		message, err := store.FindChannelMessageByIdempotencyKey(ctx, run.Scope, conversationID, key)
		if errors.Is(err, models.ErrChannelMessageNotFound) {
			continue
		}
		if err != nil || message != nil {
			return message, err
		}
	}
	return nil, nil
}

func terminalRunStatusLabel(status models.AgentRunStatus) string {
	label := strings.ReplaceAll(strings.TrimSpace(string(status)), "_", " ")
	if label == "" {
		return "Stopped"
	}
	runes := []rune(label)
	runes[0] = []rune(strings.ToUpper(string(runes[0])))[0]
	return string(runes)
}

// ProjectRunReportingStartForRun posts the start message of a reporting root
// Run to the channel named in its context.
func ProjectRunReportingStartForRun(ctx context.Context, store models.ConversationStore, run *models.AgentRun) error {
	if store == nil || run == nil || !models.RunReportsMilestone(run, runbook.ReportingStarted) {
		return nil
	}
	rootRunID, _ := run.Context[models.RunReportingRootRunIDContextKey].(string)
	conversationID, _ := run.Context[models.ConversationRunConversationIDContextKey].(string)
	if strings.TrimSpace(rootRunID) != run.ID || strings.TrimSpace(conversationID) == "" {
		return nil
	}
	channel, err := conversation.NewService(store).GetConversation(ctx, run.Scope, conversationID)
	if err != nil {
		return err
	}
	return ProjectRunReportingStart(ctx, store, channel, "run-reporting-start:"+run.ID, run)
}
