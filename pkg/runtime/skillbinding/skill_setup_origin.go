package skillbinding

import (
	"context"
	"errors"
	"strings"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
)

var errSkillSetupOriginUnproven = errors.New("Skill setup requires a verified conversation origin")

// Task context is a lookup hint. Only the canonical immutable task aggregate,
// source message/actor/thread, settled source turn and exact work lineage can
// route an account setup back to its originating conversation. The run's
// acting member is member and its umbrella must own the conversation.
func (d *ActionDispatcher) skillSetupConversationOrigin(ctx context.Context, run *models.AgentRun, member string, umbrella models.ObjectiveOwner) (string, string, error) {
	return skillSetupConversationOrigin(ctx, d.store, run, member, umbrella)
}

// skillSetupConversationOrigin returns the conversation and trigger message a
// run's in-chat card belongs to, or an error when the origin is unproven.
func skillSetupConversationOrigin(ctx context.Context, store models.KernelStore, run *models.AgentRun, member string, umbrella models.ObjectiveOwner) (string, string, error) {
	denied := errSkillSetupOriginUnproven
	if run == nil || run.Owner != umbrella {
		return "", "", denied
	}
	if run.ParentRunID != "" {
		return subagentConversationOrigin(ctx, store, run, member, umbrella)
	}
	_, taskHint := run.Context[models.ConversationTaskContextKey]
	if run.Kind == models.RunKindConversation && !taskHint && !strings.HasPrefix(run.ConcurrencyKey, "task:") {
		conversationID, _ := run.Context[models.ConversationRunConversationIDContextKey].(string)
		messageID, _ := run.Context[models.ConversationRunTriggerIDContextKey].(string)
		if conversationID == "" || messageID == "" {
			return "", "", denied
		}
		// A chat Run carries its conversation's owner, checked above.
		return conversationID, messageID, nil
	}
	proof, ok := store.(models.ConversationTaskProofStore)
	if !ok {
		return "", "", denied
	}
	canonical, err := store.GetAgentRun(ctx, run.Scope, run.ID)
	if err != nil {
		return "", "", err
	}
	if canonical == nil || canonical.Scope != run.Scope || canonical.ID != run.ID || canonical.AssignedAgentID != member || canonical.Owner != run.Owner {
		return "", "", denied
	}
	task, err := agentrun.PersistedTaskWorkOrigin(ctx, store, canonical)
	if err != nil {
		return "", "", err
	}
	if task == nil {
		return "", "", denied
	}
	root, err := store.GetAgentRun(ctx, task.Scope, task.WorkRunID)
	if err != nil {
		return "", "", err
	}
	verified, err := agentrun.VerifyConversationTaskWorkRun(ctx, proof, task, root)
	if err != nil {
		return "", "", err
	}
	if !verified || task.TargetAgentID != member || task.Owner != umbrella {
		return "", "", denied
	}
	conversation, err := proof.GetConversation(ctx, task.Scope, task.ConversationID)
	if err != nil {
		return "", "", err
	}
	if conversation == nil || conversation.Status != models.ConversationStatusActive || conversation.Owner != task.Owner {
		return "", "", denied
	}
	onRoster, err := models.AgentOnChatRoster(ctx, models.TeamRosterReaderOf(store), conversation.Scope, conversation.Owner, member)
	if err != nil {
		return "", "", err
	}
	if !onRoster {
		return "", "", denied
	}
	if task.Mode == models.ConversationTaskModeIndependent {
		ok, err := independentTaskStartedByStep(ctx, store, task)
		if err != nil {
			return "", "", err
		}
		if !ok {
			return "", "", denied
		}
	}
	return task.ConversationID, task.SourceMessageID, nil
}

// independentTaskStartedByStep proves an independent task was admitted from
// its source Run's completed step through that step's completed
// conversation_start_task tool entry (section 04 §7.6): the entry's decoded
// goal and acknowledgment are the task's, and the task key derives from the
// entry id. Tasks without a source tool entry are unproven.
func independentTaskStartedByStep(ctx context.Context, store models.KernelStore, task *models.ConversationTask) (bool, error) {
	sessions, ok := store.(models.AgentSessionStore)
	if !ok || task.SourceToolEntryID == "" || task.SourceTurnID == "" {
		return false, nil
	}
	step, err := store.GetAgentTurn(ctx, task.Scope, task.SourceTurnID)
	if err != nil {
		return false, err
	}
	if step == nil || step.ID != task.SourceTurnID || step.Scope != task.Scope || step.RunID != task.SourceRunID ||
		step.Sequence != task.SourceTurnNumber || step.Status != models.AgentTurnStatusCompleted {
		return false, nil
	}
	entry, err := models.OptionalSessionEntry(sessions.GetSessionEntry(ctx, task.Scope, task.SourceToolEntryID))
	if err != nil {
		return false, err
	}
	if entry == nil || entry.ID != task.SourceToolEntryID || entry.Type != models.SessionEntryTool || entry.Tool == nil ||
		entry.RunID != task.SourceRunID || entry.StepID != task.SourceTurnID || entry.Step != task.SourceTurnNumber ||
		entry.Tool.Name != string(models.ControlToolStartTask) || entry.State != models.ToolEntryCompleted || models.StartTaskKey(entry.ID) != task.TaskKey {
		return false, nil
	}
	args := models.StartTaskEntryArgs(entry)
	if args == nil || args.Goal != task.Goal || args.Acknowledgment != task.Acknowledgment {
		return false, nil
	}
	return true, nil
}

// subagentConversationOrigin is the origin of the Run that started run: a
// subagent works for that Run, so its card goes under the message that Run
// is answering. Both Runs are read from the store, and the parent must have
// the same owner and Agent.
func subagentConversationOrigin(ctx context.Context, store models.KernelStore, run *models.AgentRun, member string, umbrella models.ObjectiveOwner) (string, string, error) {
	child, err := store.GetAgentRun(ctx, run.Scope, run.ID)
	if err != nil {
		return "", "", err
	}
	if child == nil || child.Scope != run.Scope || child.ParentRunID != run.ParentRunID || child.Owner != umbrella || child.AssignedAgentID != member {
		return "", "", errSkillSetupOriginUnproven
	}
	parent, err := store.GetAgentRun(ctx, child.Scope, child.ParentRunID)
	if err != nil {
		return "", "", err
	}
	if parent == nil || parent.ID != child.ParentRunID || parent.Scope != child.Scope || parent.Owner != child.Owner || parent.AssignedAgentID != child.AssignedAgentID {
		return "", "", errSkillSetupOriginUnproven
	}
	return skillSetupConversationOrigin(ctx, store, parent, member, umbrella)
}
