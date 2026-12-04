package callsession

import (
	"context"
	"errors"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
)

// RunStore lists a conversation's Runs, reads one and cancels one.
type RunStore interface {
	ListAgentRuns(ctx context.Context, filter models.AgentRunFilter) ([]*models.AgentRun, error)
	GetAgentRun(ctx context.Context, scope models.Scope, runID string) (*models.AgentRun, error)
	CommandAgentRun(ctx context.Context, req agentrun.CommandRequest) (*agentrun.CommandResult, error)
}

// RunCanceller cancels every unfinished Run a turn triggered: the Agent's
// Run and, in a Team chat, its routing and member Runs.
type RunCanceller struct{ runs RunStore }

func NewRunCanceller(runs RunStore) RunCanceller { return RunCanceller{runs: runs} }

// openRunStatuses are the statuses a turn's Run can be canceled from.
var openRunStatuses = []models.AgentRunStatus{
	models.AgentRunStatusQueued, models.AgentRunStatusPlanning, models.AgentRunStatusRunning, models.AgentRunStatusPaused,
	models.AgentRunStatusSleeping, models.AgentRunStatusWaitingForDependency, models.AgentRunStatusWaitingForAgent,
	models.AgentRunStatusWaitingForApproval, models.AgentRunStatusWaitingForEvent,
}

// cancelAttempts bounds retries when the Run moves between the read and the
// cancel.
const cancelAttempts = 3

func (c RunCanceller) CancelTurnRuns(ctx context.Context, scope models.Scope, conversationID, messageID string) error {
	runs, err := c.runs.ListAgentRuns(ctx, models.AgentRunFilter{
		Scope: scope, ConversationID: conversationID, IncludeDescendants: true, Statuses: openRunStatuses, Limit: 100,
	})
	if err != nil {
		return err
	}
	for _, run := range runs {
		if trigger, _ := run.Context[models.ConversationRunTriggerIDContextKey].(string); trigger != messageID {
			continue
		}
		if err := c.cancel(ctx, run); err != nil {
			return err
		}
	}
	return nil
}

func (c RunCanceller) cancel(ctx context.Context, run *models.AgentRun) error {
	revision := run.Revision
	for range cancelAttempts {
		_, err := c.runs.CommandAgentRun(ctx, agentrun.CommandRequest{
			Scope: run.Scope, RunID: run.ID, ExpectedRevision: revision, Kind: agentrun.CommandCancel,
			Actor:   models.ActivityActor{Type: "service", ID: models.VoiceCallCoordinatorParticipantID},
			Summary: "The call turn was withdrawn.",
		})
		if err == nil {
			return nil
		}
		if !errors.Is(err, models.ErrRevisionConflict) {
			return err
		}
		current, getErr := c.runs.GetAgentRun(ctx, run.Scope, run.ID)
		if getErr != nil {
			return getErr
		}
		if current == nil || models.IsTerminalAgentRunStatus(current.Status) {
			return nil
		}
		revision = current.Revision
	}
	return models.ErrRevisionConflict
}
