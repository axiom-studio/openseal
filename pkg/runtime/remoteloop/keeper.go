package remoteloop

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/activity"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep"
)

// KeeperStore is what a Keeper reads and writes: the Run, the step row the
// remote took over and the remote step write.
type KeeperStore interface {
	models.RemoteStepStore
	GetAgentRun(ctx context.Context, scope models.Scope, runID string) (*models.AgentRun, error)
	GetAgentTurn(ctx context.Context, scope models.Scope, turnID string) (*models.AgentTurn, error)
}

// Keeper is the host's side of a remote's steps: it stores each step the
// remote sends straight into the Run's session log, with its step row,
// action calls and narration, as the Run's loop would have recorded it.
// The Run waits on the remote meanwhile; what reads the log (web, mobile,
// the loop once it wakes) sees each step as soon as it is kept.
type Keeper struct {
	Store KeeperStore
	Now   func() time.Time
}

// RefusedError is a batch a Keeper will never keep: it broke the frame's
// rules. The host ends the lease.
type RefusedError struct{ Err error }

func (e *RefusedError) Error() string { return "refused remote steps: " + e.Err.Error() }
func (e *RefusedError) Unwrap() error { return e.Err }

// Keep checks steps against frame and stores them in one write, idempotent
// by step. It returns the action calls of the calls the remote ran, for the
// host's own records of them. models.ErrRemoteStepsClosed means the Run no
// longer waits on this remote.
func (k *Keeper) Keep(ctx context.Context, frame *Frame, steps []Step) ([]*models.ActionCall, error) {
	if k == nil || k.Store == nil {
		return nil, errors.New("remote step keeper is not configured")
	}
	if len(steps) == 0 {
		return nil, nil
	}
	if err := CheckSteps(frame, steps); err != nil {
		return nil, &RefusedError{Err: err}
	}
	run, err := k.Store.GetAgentRun(ctx, frame.Scope, frame.RunID)
	if err != nil {
		return nil, err
	}
	if run == nil || !models.WaitsOnRemote(run, frame.LeaseID) {
		return nil, models.ErrRemoteStepsClosed
	}
	now := k.now()
	sessionID := frame.Path.Session.ID
	req := models.RecordRemoteStepsRequest{Scope: frame.Scope, RunID: frame.RunID, SessionID: sessionID, LeaseID: frame.LeaseID, Now: now}
	var calls []*models.ActionCall
	for i := range steps {
		step := &steps[i]
		if err := checkAssistant(step); err != nil {
			return nil, &RefusedError{Err: err}
		}
		rec, err := record(ctx, frame, step, sessionID, now)
		if err != nil {
			return nil, &RefusedError{Err: err}
		}
		write, err := k.stepWrite(ctx, frame, run, step, rec, now)
		if err != nil {
			return nil, err
		}
		req.Steps = append(req.Steps, write)
		calls = append(calls, rec.calls...)
	}
	if _, err := k.Store.RecordRemoteSteps(ctx, req); err != nil {
		return nil, err
	}
	return calls, nil
}

// stepWrite is step's row and records. The first step fills the step the
// remote took over; later ones are new rows. A step that ran its calls is
// recorded and finished as the loop records and finishes a model step; a
// handed-back step stays running without a lease, with its calls open, for
// the loop to resume when the Run wakes.
func (k *Keeper) stepWrite(ctx context.Context, frame *Frame, run *models.AgentRun, step *Step, rec *recorded, now time.Time) (models.RemoteStepWrite, error) {
	write := models.RemoteStepWrite{Entries: append([]*models.SessionEntry{rec.assistant}, rec.tools...), Calls: rec.calls}
	var turn *models.AgentTurn
	if step.Index == 0 {
		current, err := k.Store.GetAgentTurn(ctx, frame.Scope, frame.StepID)
		if err != nil {
			return write, err
		}
		if current == nil || current.RunID != frame.RunID || current.Sequence != frame.FirstStep {
			return write, &RefusedError{Err: errors.New("the frame's step is not the run's")}
		}
		turn = models.CloneAgentTurn(current)
		write.ExpectedRevision = current.Revision
	} else {
		turn = &models.AgentTurn{
			ID: rec.stepID, Scope: frame.Scope, RunID: frame.RunID, Sequence: rec.sequence, Status: models.AgentTurnStatusRunning,
			Producer: models.StepProducerModel, SessionID: frame.Path.Session.ID,
			DefinitionID: frame.DefinitionID, DefinitionVersion: frame.DefinitionVersion,
			Revision: 1, CreatedAt: now, UpdatedAt: now, StartedAt: now,
		}
	}
	if step.Handback {
		turn.LeaseOwner, turn.LeaseExpiresAt, turn.UpdatedAt = "", nil, now
		if write.ExpectedRevision > 0 {
			turn.Revision++
		}
		write.Turn = turn
		return write, nil
	}
	assistant := rec.assistant.Assistant
	usage := modelstep.TurnUsageFromModelStep(assistant.Usage)
	narration := ""
	if len(assistant.ToolCalls) > 0 {
		narration = assistant.Text
	}
	events, err := activity.ApplyStepModelRecord(turn, run, activity.StepModelRecord{
		WorkerID: "remote:" + frame.LeaseID, ModelProvider: string(assistant.Provider), Model: assistant.Model,
		AssistantEntryID: rec.assistant.ID, OutputSummary: narration, ToolCallCount: len(assistant.ToolCalls),
		StopReason: string(assistant.StopReason), Final: len(assistant.ToolCalls) == 0, Usage: usage,
	}, now)
	if err != nil {
		return write, &RefusedError{Err: err}
	}
	activity.ApplyFinish(turn, activity.FinishAgentTurnRequest{Status: models.AgentTurnStatusCompleted}, now)
	write.Turn, write.Events = turn, events
	return write, nil
}

// checkAssistant checks a remote step's model output as the host checks
// its own model step's result.
func checkAssistant(step *Step) error {
	assistant := step.Assistant
	assistant.Limits = nil
	req := models.ModelStepRequest{StepID: "remote", Purpose: models.ModelStepPurposeStep}
	res := models.ModelStepResult{
		APIVersion: models.ModelStepAPIVersion, StepID: "remote", Assistant: assistant,
		Model: models.ModelStepModelInfo{Provider: assistant.Provider, Model: assistant.Model},
	}
	if err := modelstep.ValidateModelStepResult(req, res); err != nil {
		return fmt.Errorf("step %d: %w", step.Index, err)
	}
	if strings.TrimSpace(assistant.Model) == "" {
		return fmt.Errorf("step %d names no model", step.Index)
	}
	return nil
}

func (k *Keeper) now() time.Time {
	if k.Now != nil {
		return k.Now().UTC()
	}
	return time.Now().UTC()
}
