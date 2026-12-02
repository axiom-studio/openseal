package openseal

import (
	"context"
	"errors"
	"time"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/activity"
)

// interactionContinuation is one settled in-chat request whose Run may be
// waiting for it.
type interactionContinuation struct {
	scope models.Scope
	// owner and agentID are the umbrella and member that asked; the Run
	// resumes only while it still acts as both.
	owner                                                  models.ObjectiveOwner
	agentID                                                string
	runID, requestID, actionCallID, status                 string
	revision                                               int64
	updatedAt                                              time.Time
	wakeType, coordinator, eventType, summary, instruction string
	interventionPrefix                                     string
	// requestedFor is the person the request was for; the run resumes only
	// while it still acts for that person. Empty for manager requests.
	requestedFor string
}

// continueInteractionRun hands a settled in-chat request to the Run that
// asked for it, under the Run's revision CAS. A Run parked on the request is
// queued with the result for the requesting tool call. A Run that is still
// held (its step has not parked yet) keeps its status, and the appended result
// bumps its revision, so the step-end park CAS fails and re-plans instead of
// waiting on a settled request. It reports false when the Run already ended,
// or no longer acts for the umbrella and member that asked, so the host starts
// a new reply instead.
func (e *Engine) continueInteractionRun(ctx context.Context, c interactionContinuation) (bool, error) {
	interventionID := c.interventionPrefix + c.requestID
	for attempt := 0; attempt < 4; attempt++ {
		run, err := e.store.GetAgentRun(ctx, c.scope, c.runID)
		if err != nil {
			return false, err
		}
		if run == nil {
			return false, nil
		}
		switch run.Status {
		case models.AgentRunStatusCompleted, models.AgentRunStatusFailed, models.AgentRunStatusCanceled:
			return false, nil
		}
		if c.requestedFor != "" && run.ActingUser != c.requestedFor {
			return false, nil
		}
		resumable, err := models.InteractionRunResumable(ctx, e, run, c.owner, c.agentID)
		if err != nil || !resumable {
			return false, err
		}
		waiting := run.Status == models.AgentRunStatusWaitingForEvent && run.WakeCondition != nil &&
			run.WakeCondition.Type == c.wakeType && run.WakeCondition.Reference == c.requestID
		if !waiting && interactionDelivered(run, interventionID) {
			return true, nil
		}
		status, wake := models.AgentRunStatusQueued, (*models.WakeCondition)(nil)
		if !waiting {
			status, wake = run.Status, run.WakeCondition
		}
		actor := models.ActivityActor{Type: "service", ID: c.coordinator}
		_, _, err = activity.NewRunActivityService(e.store, e.store).TransitionRun(ctx, c.scope, run.ID, activity.RunTransitionRequest{
			ExpectedRevision: run.Revision, Status: status, WakeCondition: wake,
			Summary: c.summary, EventType: c.eventType,
			Actor: actor, CorrelationID: c.requestID, CausationID: c.actionCallID,
			Payload: map[string]interface{}{"requestId": c.requestID, "status": c.status, "revision": c.revision},
			Intervention: &models.AgentRunIntervention{ID: interventionID, Actor: actor,
				Instruction: c.instruction, CreatedAt: c.updatedAt, ActionCallID: c.actionCallID},
		})
		if errors.Is(err, models.ErrRevisionConflict) {
			continue
		}
		if err != nil {
			return false, err
		}
		if waiting {
			e.wakeAgentWorkersForScope(c.scope)
		}
		return true, nil
	}
	return false, models.ErrRevisionConflict
}

// interactionDelivered reports whether the Run already holds this request's
// settled result, so a replayed settle does not append it twice.
func interactionDelivered(run *models.AgentRun, interventionID string) bool {
	for _, intervention := range run.PendingInterventions {
		if intervention.ID == interventionID {
			return true
		}
	}
	return false
}
