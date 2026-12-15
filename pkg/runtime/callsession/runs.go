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

// RunCanceller cancels every unfinished Run a call's messages triggered: the
// Agent's Run and, in a Team chat, its routing and member Runs. Canceling a
// Run cancels the Runs beneath it (its subagents) with it, and a Run waiting
// on an approval has that approval canceled, as for any canceled Run.
type RunCanceller struct{ runs RunStore }

func NewRunCanceller(runs RunStore) RunCanceller { return RunCanceller{runs: runs} }

// openRunStatuses are the statuses a turn's Run can be canceled from.
var openRunStatuses = []models.AgentRunStatus{
	models.AgentRunStatusQueued, models.AgentRunStatusPlanning, models.AgentRunStatusRunning, models.AgentRunStatusPaused,
	models.AgentRunStatusSleeping, models.AgentRunStatusWaitingForDependency, models.AgentRunStatusWaitingForAgent,
	models.AgentRunStatusWaitingForApproval, models.AgentRunStatusWaitingForEvent,
}

// runsPage is how many open Runs one read takes.
const runsPage = 100

// cancelAttempts bounds retries when the Run moves between the read and the
// cancel.
const cancelAttempts = 3

// CancelTurnRuns cancels the unfinished Runs whose trigger is one of
// messageIDs. A Run is linked to the call only by the message that started
// it: work a typed message started is never canceled here, even when the
// call's turns were delivered to it.
func (c RunCanceller) CancelTurnRuns(ctx context.Context, scope models.Scope, conversationID string, messageIDs []string, why string) error {
	triggers := make(map[string]bool, len(messageIDs))
	for _, id := range messageIDs {
		triggers[id] = true
	}
	// Every open Run is read before any is canceled, so canceling does not
	// shift the pages.
	var matched []*models.AgentRun
	for offset := 0; ; offset += runsPage {
		page, err := c.runs.ListAgentRuns(ctx, models.AgentRunFilter{
			Scope: scope, ConversationID: conversationID, IncludeDescendants: true, Statuses: openRunStatuses, Limit: runsPage, Offset: offset,
		})
		if err != nil {
			return err
		}
		for _, run := range page {
			if trigger, _ := run.Context[models.ConversationRunTriggerIDContextKey].(string); triggers[trigger] {
				matched = append(matched, run)
			}
		}
		if len(page) < runsPage {
			break
		}
	}
	for _, run := range matched {
		if err := c.cancel(ctx, run, why); err != nil {
			return err
		}
	}
	return nil
}

func (c RunCanceller) cancel(ctx context.Context, run *models.AgentRun, why string) error {
	revision := run.Revision
	for range cancelAttempts {
		_, err := c.runs.CommandAgentRun(ctx, agentrun.CommandRequest{
			Scope: run.Scope, RunID: run.ID, ExpectedRevision: revision, Kind: agentrun.CommandCancel,
			Actor:   models.ActivityActor{Type: "service", ID: models.VoiceCallCoordinatorParticipantID},
			Summary: why,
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
