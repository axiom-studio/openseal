package remoteloop

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/activity"
	"github.com/axiom-studio/openseal/pkg/runtime/control"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep"
	"github.com/axiom-studio/openseal/pkg/runtime/runloop"
	"github.com/axiom-studio/openseal/pkg/trace"
)

// KeeperStore is what a Keeper reads and writes: the Run, the step row the
// remote took over (or the one the Run's loop began where a late step
// goes) and the remote step write.
type KeeperStore interface {
	models.RemoteStepStore
	GetAgentRun(ctx context.Context, scope models.Scope, runID string) (*models.AgentRun, error)
	GetAgentTurn(ctx context.Context, scope models.Scope, turnID string) (*models.AgentTurn, error)
	ListAgentTurns(ctx context.Context, filter models.AgentTurnFilter) ([]*models.AgentTurn, error)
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
// by step, each after the user entries of the Run's messages it read
// (Step.Steering). It returns the action calls of the calls the remote ran, for the
// host's own records of them. models.ErrRemoteStepsClosed means the Run no
// longer waits on this remote.
func (k *Keeper) Keep(ctx context.Context, frame *Frame, steps []Step) ([]*models.ActionCall, error) {
	if k == nil || k.Store == nil {
		return nil, errors.New("remote step keeper is not configured")
	}
	if len(steps) == 0 {
		return nil, nil
	}
	checking := time.Now()
	if err := CheckSteps(frame, steps); err != nil {
		return nil, &RefusedError{Err: err}
	}
	trace.Since(ctx, "steps.check", checking, "steps", len(steps))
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
		var current *models.AgentTurn
		if step.Index == 0 {
			if current, err = k.firstStep(ctx, frame); err != nil {
				return nil, err
			}
		}
		write, rec, err := k.stepWrite(ctx, frame, run, step, frame.StepIDAt(frame.FirstStep+int64(step.Index)), current, now)
		if err != nil {
			return nil, err
		}
		if err := steeringWrite(&write, run, step, sessionID, frame.FirstStep+int64(step.Index)); err != nil {
			return nil, err
		}
		req.Steps = append(req.Steps, write)
		calls = append(calls, rec.calls...)
	}
	storing := time.Now()
	_, err = k.Store.RecordRemoteSteps(ctx, req)
	trace.Since(ctx, "steps.store", storing, "steps", len(steps), "ok", err == nil)
	if errors.Is(err, models.ErrRemoteSteeringMoved) {
		return nil, &RefusedError{Err: err}
	}
	if err != nil {
		return nil, err
	}
	return calls, nil
}

// steeringWrite fills write's steering from the Run's own copy of the
// messages step read: they must be the Run's pending interventions in
// order, one after the other. The store checks they start at the Run's
// cursor when it writes the step.
func steeringWrite(write *models.RemoteStepWrite, run *models.AgentRun, step *Step, sessionID string, sequence int64) error {
	if len(step.Steering) == 0 {
		return nil
	}
	first := -1
	for i := range run.PendingInterventions {
		if run.PendingInterventions[i].ID == step.Steering[0].ID {
			first = i
			break
		}
	}
	if first < 0 || first+len(step.Steering) > len(run.PendingInterventions) {
		return &RefusedError{Err: fmt.Errorf("step %d read a message the run does not have", step.Index)}
	}
	for i, message := range step.Steering {
		intervention := run.PendingInterventions[first+i]
		if intervention.ID != message.ID {
			return &RefusedError{Err: fmt.Errorf("step %d read the run's messages out of order", step.Index)}
		}
		entry, err := runloop.SteeringEntry(intervention, sessionID, sequence)
		if err != nil {
			return &RefusedError{Err: err}
		}
		if entry != nil {
			write.Steering = append(write.Steering, entry)
		}
	}
	write.SteeringFrom, write.SteeringThrough = first, first+len(step.Steering)
	return nil
}

// KeepLate stores step, one the remote ran under its lease that reached the
// host after the Run stopped waiting on it (models.LateRemoteStep): a new
// message took the Run back, or the lease ran out, while the remote was in
// the step. Only a step that acted on the remote is kept, since the Run's
// model must see what happened there; a final or handed-back step, or one
// that ran nothing, is the host's to make again. It is kept only as the
// remote's next step and only while the Run has not moved past it; it then
// fills the step row the Run's loop began at its place, if any.
// models.ErrRemoteStepsClosed otherwise, also for a retry of a late step
// already kept. The host lets one late step in per lease.
func (k *Keeper) KeepLate(ctx context.Context, frame *Frame, step Step) ([]*models.ActionCall, error) {
	if k == nil || k.Store == nil {
		return nil, errors.New("remote step keeper is not configured")
	}
	if err := CheckSteps(frame, []Step{step}); err != nil {
		return nil, &RefusedError{Err: err}
	}
	// The Run moved on without it: the step is the Run's to read, no
	// longer its end.
	step.Done = false
	if !step.Acted() || len(step.Steering) > 0 {
		// A step that read messages the Run no longer waited for them:
		// the Run reads them itself.
		return nil, models.ErrRemoteStepsClosed
	}
	run, err := k.Store.GetAgentRun(ctx, frame.Scope, frame.RunID)
	if err != nil {
		return nil, err
	}
	if !models.TakesLateRemoteStep(run, frame.LeaseID) {
		return nil, models.ErrRemoteStepsClosed
	}
	sequence := frame.FirstStep + int64(step.Index)
	var current *models.AgentTurn
	if step.Index == 0 {
		current, err = k.firstStep(ctx, frame)
	} else {
		current, err = k.stepAt(ctx, frame, sequence)
	}
	if err != nil {
		return nil, err
	}
	if current != nil && current.Status != models.AgentTurnStatusRunning {
		// The Run finished a step of its own there (or this one, kept
		// before): either way it has moved past the remote.
		return nil, models.ErrRemoteStepsClosed
	}
	stepID := frame.StepIDAt(sequence)
	if current != nil {
		stepID = current.ID
	}
	now := k.now()
	sessionID := frame.Path.Session.ID
	write, rec, err := k.stepWrite(ctx, frame, run, &step, stepID, current, now)
	if err != nil {
		return nil, err
	}
	late := &models.LateRemoteStep{}
	if step.Index > 0 {
		late.PreviousEntryID = models.SessionEntryID(sessionID, models.AssistantEntryKey(frame.StepIDAt(sequence-1)))
	}
	if _, err := k.Store.RecordRemoteSteps(ctx, models.RecordRemoteStepsRequest{
		Scope: frame.Scope, RunID: frame.RunID, SessionID: sessionID, LeaseID: frame.LeaseID, Steps: []models.RemoteStepWrite{write},
		Late: late, Now: now,
	}); err != nil {
		return nil, err
	}
	return rec.calls, nil
}

// firstStep is the step row the remote took over.
func (k *Keeper) firstStep(ctx context.Context, frame *Frame) (*models.AgentTurn, error) {
	current, err := k.Store.GetAgentTurn(ctx, frame.Scope, frame.StepID)
	if err != nil {
		return nil, err
	}
	if current == nil || current.RunID != frame.RunID || current.Sequence != frame.FirstStep {
		return nil, &RefusedError{Err: errors.New("the frame's step is not the run's")}
	}
	return current, nil
}

// stepAt is the Run's step row at sequence, nil when the Run has none yet.
func (k *Keeper) stepAt(ctx context.Context, frame *Frame, sequence int64) (*models.AgentTurn, error) {
	turns, err := k.Store.ListAgentTurns(ctx, models.AgentTurnFilter{Scope: frame.Scope, RunID: frame.RunID, AfterSequence: sequence - 1, Limit: 1})
	if err != nil {
		return nil, err
	}
	if len(turns) == 0 || turns[0].Sequence != sequence {
		return nil, nil
	}
	return turns[0], nil
}

// stepWrite is step's row and records as step stepID. current is the row
// the step fills (nil: a new row). A step that ran its calls is recorded
// and finished as the loop records and finishes a model step; a
// handed-back step stays running without a lease, with its calls open, for
// the loop to resume when the Run wakes, and so does a finishing step with
// its finish call open.
func (k *Keeper) stepWrite(ctx context.Context, frame *Frame, run *models.AgentRun, step *Step, stepID string, current *models.AgentTurn, now time.Time) (models.RemoteStepWrite, *recorded, error) {
	if err := checkAssistant(step); err != nil {
		return models.RemoteStepWrite{}, nil, &RefusedError{Err: err}
	}
	rec, err := record(ctx, frame, step, stepID, frame.Path.Session.ID, now)
	if err != nil {
		return models.RemoteStepWrite{}, nil, &RefusedError{Err: err}
	}
	if step.Done {
		if reason, _ := control.FinishBlocker(rec.tools, ""); reason != "" {
			return models.RemoteStepWrite{}, nil, &RefusedError{Err: fmt.Errorf("step %d is done although %s", step.Index, reason)}
		}
	}
	write := models.RemoteStepWrite{Entries: append([]*models.SessionEntry{rec.assistant}, rec.tools...), Calls: rec.calls}
	if step.Screen != nil {
		entry, call, err := observation(frame, step, stepID, frame.Path.Session.ID, now)
		if err != nil {
			return models.RemoteStepWrite{}, nil, &RefusedError{Err: err}
		}
		write.Observed = []*models.SessionEntry{entry}
		if call != nil {
			// Kept like the screenshots the remote ran for the model.
			rec.calls = append([]*models.ActionCall{call}, rec.calls...)
			write.Calls = rec.calls
		}
	}
	var turn *models.AgentTurn
	if current != nil {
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
	if step.Handback || step.Finishes() {
		// The Run's loop resumes the step: it runs a handed-back step's
		// calls, or settles a finishing step's finish call, which
		// delivers its final answer.
		turn.LeaseOwner, turn.LeaseExpiresAt, turn.UpdatedAt = "", nil, now
		if write.ExpectedRevision > 0 {
			turn.Revision++
		}
		write.Turn = turn
		return write, rec, nil
	}
	assistant := rec.assistant.Assistant
	usage := modelstep.TurnUsageFromModelStep(assistant.Usage)
	narration := ""
	// A finish step's text is its final answer, not narration.
	if len(assistant.ToolCalls) > 0 && !control.IsFinishCall(assistant.ToolCalls) {
		narration = assistant.Text
	}
	events, err := activity.ApplyStepModelRecord(turn, run, activity.StepModelRecord{
		WorkerID: "remote:" + frame.LeaseID, ModelProvider: string(assistant.Provider), Model: assistant.Model,
		AssistantEntryID: rec.assistant.ID, OutputSummary: narration, ToolCallCount: len(assistant.ToolCalls),
		// A done step is the Run's last: when it wakes, it ends with no
		// answer (runloop's resumePlainFinal).
		StopReason: string(assistant.StopReason), Final: len(assistant.ToolCalls) == 0 || step.Done, Usage: usage,
	}, now)
	if err != nil {
		return write, rec, &RefusedError{Err: err}
	}
	activity.ApplyFinish(turn, activity.FinishAgentTurnRequest{Status: models.AgentTurnStatusCompleted}, now)
	write.Turn, write.Events = turn, events
	return write, rec, nil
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
