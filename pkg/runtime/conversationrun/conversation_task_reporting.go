package conversationrun

import (
	"context"
	"errors"
	"strings"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/conversation"
)

// FindConversationTaskResultMessage resolves the saved answer of a task's
// work Run: the chat reply it delivered, its failure reply, or its
// cancellation notice.
func FindConversationTaskResultMessage(ctx context.Context, store models.ConversationStore, task *models.ConversationTask, run *models.AgentRun) (*models.ChannelMessage, error) {
	if store == nil || !models.ConversationTaskMatchesWorkRun(task, run) || !models.IsTerminalAgentRunStatus(run.Status) {
		return nil, models.ErrInvalidConversationTask
	}
	verified, sourceReport, err := conversation.TaskForReport(ctx, store, run)
	if err != nil {
		return nil, err
	}
	if verified == nil || sourceReport || !models.SameConversationTask(task, verified) {
		return nil, models.ErrInvalidConversationTask
	}
	keys := []string{
		TerminalConversationFailureReplyKey(run),
		models.ConversationTaskFinalResponseKey(run),
		"team-action-outcome:" + models.SHA256DigestString(run.Scope.Kind+"\x00"+run.Scope.ID+"\x00"+run.ID+"\x00"+task.SourceMessageID),
		"conversation-run-canceled-result:" + run.ID,
	}
	for _, key := range keys {
		message, err := store.FindChannelMessageByIdempotencyKey(ctx, task.Scope, task.ConversationID, key)
		if errors.Is(err, models.ErrChannelMessageNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if message == nil {
			continue
		}
		if !conversationTaskResultMessageMatches(task, run, message, false) {
			return nil, models.ErrInvalidConversationTask
		}
		return message, nil
	}
	// Team coordination can save several answers in one canonical round. This
	// Run's own Agent's answer is the stable task result link; the round still
	// owns the complete answer set.
	key := "participation-round:" + models.SHA256DigestString(run.Scope.Kind+"\x00"+run.Scope.ID+"\x00"+task.ConversationID+"\x00"+task.SourceMessageID)
	round, err := store.FindParticipationRoundByIdempotencyKey(ctx, task.Scope, task.ConversationID, key)
	if err != nil {
		return nil, err
	}
	if run.Status == models.AgentRunStatusCompleted && round != nil && round.Round != nil && round.Round.TriggerMessageID == task.SourceMessageID {
		for _, message := range round.Messages {
			if conversationTaskResultMessageMatches(task, run, message, false) {
				return message, nil
			}
		}
		message, err := store.FindChannelMessageByIdempotencyKey(ctx, task.Scope, task.ConversationID, "team-participation-unanswered:"+round.Round.ID)
		if err != nil {
			return nil, err
		}
		if message != nil && conversationTaskResultMessageMatches(task, run, message, false) {
			return message, nil
		}
	}
	return nil, nil
}

func conversationTaskResultMessageMatches(task *models.ConversationTask, run *models.AgentRun, message *models.ChannelMessage, requireTaskReference bool) bool {
	if message == nil || message.Scope != task.Scope || message.ConversationID != task.ConversationID ||
		message.ReplyToMessageID != task.SourceMessageID || message.ThreadRootID != task.ThreadRootID ||
		message.Intent != models.MessageIntentAnswer && message.Intent != models.MessageIntentSystem || strings.TrimSpace(message.Content) == "" {
		return false
	}
	if message.Sender.Type != models.ConversationParticipantAgent && (message.Sender.Type != models.ConversationParticipantService || message.Sender.ID != "openseal.conversation") {
		return false
	}
	// A result is the expected speaker's own answer, never another member's.
	want := task.TargetAgentID
	if want == "" {
		want = strings.TrimSpace(run.AssignedAgentID)
	}
	if want == "" {
		want = task.Owner.ID
	}
	if message.Sender.Type == models.ConversationParticipantAgent && message.Sender.ID != want {
		return false
	}
	runReference, taskReference := false, false
	for _, reference := range message.References {
		if reference.Kind == models.ConversationReferenceRun && reference.ID == run.ID {
			runReference = true
		}
		if reference.Kind == models.ConversationReferenceTask {
			if reference.ID != task.ID {
				return false
			}
			taskReference = true
		}
	}
	return runReference && (!requireTaskReference || taskReference)
}

// projectTaskAcknowledgment posts the acknowledgment of the task run works
// for before the run's own answer. The acknowledgment is the source Run's
// terminal report and travels through the reporting outbox, which a fast task
// could otherwise overtake. A continued task has no separate source Run; its
// handoff message is committed with the promotion.
func projectTaskAcknowledgment(ctx context.Context, store models.ConversationStore, run *models.AgentRun) error {
	if run == nil || run.Context[models.ConversationTaskContextKey] == nil {
		return nil
	}
	task, _, err := conversation.TaskForReport(ctx, store, run)
	if err != nil {
		return err
	}
	if task == nil || task.Mode == models.ConversationTaskModeContinuation {
		return nil
	}
	runs, ok := store.(models.PortfolioStore)
	if !ok {
		return models.ErrInvalidConversationTask
	}
	source, err := runs.GetAgentRun(ctx, task.Scope, task.SourceRunID)
	if err != nil {
		return err
	}
	if source == nil || source.Status != models.AgentRunStatusCompleted {
		return models.ErrInvalidConversationTask
	}
	return ProjectTerminalRunReporting(ctx, store, source)
}
