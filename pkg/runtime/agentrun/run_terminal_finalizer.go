package agentrun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/skill"
	"github.com/google/uuid"
)

const (
	runResourcesReleasedEvent    = "run.resources_released"
	runResourcesQuarantinedEvent = "run.resources_release_quarantined"
)

// RunTerminalFinalizer releases temporary capability resources after a Run
// reaches any terminal state. Implementations must be idempotent because the
// worker reconciles terminal Runs after process restarts.
type RunTerminalFinalizer interface {
	FinalizeRun(context.Context, *models.AgentRun) error
}

type RunTerminalFinalizerFunc func(context.Context, *models.AgentRun) error

func (f RunTerminalFinalizerFunc) FinalizeRun(ctx context.Context, run *models.AgentRun) error {
	return f(ctx, run)
}

// ActionRunTerminalFinalizer executes Skill-declared finalizer actions for
// every succeeded resource-acquisition action in the Run. Finalizer arguments
// are projected deterministically from same-named action outputs, falling back
// to persisted non-secret inputs. The model never participates in cleanup.
type ActionRunTerminalFinalizer struct {
	store      models.KernelStore
	catalog    ActionExecutionCatalog
	dispatcher ActionDispatcher
	now        func() time.Time
	newID      func() string
}

func NewActionRunTerminalFinalizer(store models.KernelStore, catalog ActionExecutionCatalog, dispatcher ActionDispatcher, opts ...models.ServiceOption) *ActionRunTerminalFinalizer {
	return &ActionRunTerminalFinalizer{store: store, catalog: catalog, dispatcher: dispatcher, now: models.ClockFrom(opts), newID: uuid.NewString}
}

func (f *ActionRunTerminalFinalizer) FinalizeRun(ctx context.Context, run *models.AgentRun) error {
	if f == nil || f.store == nil || f.catalog == nil || f.dispatcher == nil {
		return errors.New("Run terminal finalizer is not configured")
	}
	if run == nil || !models.IsTerminalAgentRunStatus(run.Status) {
		return errors.New("only terminal Runs can be finalized")
	}
	events, err := f.store.ListActivity(ctx, models.ActivityFilter{
		Scope: run.Scope, RunID: run.ID,
		EventTypes: []string{runResourcesReleasedEvent, runResourcesQuarantinedEvent}, Descending: true, Limit: 1,
	})
	if err != nil {
		return err
	}
	if len(events) > 0 {
		return nil
	}
	calls, err := f.store.ListActionCalls(ctx, models.ActionFilter{
		Scope: run.Scope, RunID: run.ID, Status: []models.ActionCallStatus{models.ActionCallStatusSucceeded}, Limit: 1000,
	})
	if err != nil {
		return err
	}
	// Resolve as the run, as its action calls were: bindings the host builds
	// per run (a person's connected apps) exist only for that actor.
	resolveCtx := skill.WithRunActor(ctx, models.RunSkillActor(run))
	finalized := 0
	seenFinalizers := make(map[string]struct{})
	for index := len(calls) - 1; index >= 0; index-- {
		call := calls[index]
		if call == nil {
			continue
		}
		selection := []skill.BindingReference(nil)
		if call.BindingID != "" || call.BindingRevision != 0 {
			selection = append(selection, skill.BindingReference{ID: call.BindingID, Revision: call.BindingRevision})
		}
		acquisition, err := f.catalog.Resolve(resolveCtx, skill.ScopeReference{Kind: run.Scope.Kind, ID: run.Scope.ID},
			call.DeploymentID, call.SkillID, call.SkillVersion, call.Action, selection...)
		if err != nil {
			if errors.Is(err, skill.ErrBindingUnavailable) {
				return f.quarantine(ctx, run, call, finalized, "exact historical Skill binding is unavailable")
			}
			return fmt.Errorf("resolve acquisition action %s: %w", call.ID, err)
		}
		finalizerName := strings.TrimSpace(acquisition.Action.FinalizerAction)
		if finalizerName == "" {
			continue
		}
		finalizer, err := f.catalog.Resolve(resolveCtx, skill.ScopeReference{Kind: run.Scope.Kind, ID: run.Scope.ID},
			call.DeploymentID, call.SkillID, call.SkillVersion, finalizerName, selection...)
		if err != nil {
			if errors.Is(err, skill.ErrBindingUnavailable) {
				return f.quarantine(ctx, run, call, finalized, "exact historical Skill finalizer binding is unavailable")
			}
			return fmt.Errorf("resolve finalizer for action %s: %w", call.ID, err)
		}
		arguments := terminalFinalizerArguments(finalizer.Action.InputSchema, call)
		if err := f.catalog.ValidateInput(ctx, finalizer, arguments); err != nil {
			return fmt.Errorf("project finalizer inputs for action %s: %w", call.ID, err)
		}
		encodedArguments, err := json.Marshal(arguments)
		if err != nil {
			return fmt.Errorf("encode finalizer inputs for action %s: %w", call.ID, err)
		}
		finalizerKey := strings.Join([]string{
			call.BindingID, fmt.Sprint(call.BindingRevision), call.SkillID,
			call.SkillVersion, finalizerName, string(encodedArguments),
		}, "\x00")
		if _, seen := seenFinalizers[finalizerKey]; seen {
			continue
		}
		seenFinalizers[finalizerKey] = struct{}{}
		finalizerCall := &models.ActionCall{
			ID: f.newID(), Scope: run.Scope, RunID: run.ID, DeploymentID: call.DeploymentID,
			BindingID: call.BindingID, BindingRevision: call.BindingRevision,
			SkillID: call.SkillID, SkillVersion: call.SkillVersion, Action: finalizerName,
			Status: models.ActionCallStatusRunning, Risk: finalizer.Action.Risk, SideEffect: finalizer.Action.SideEffect,
			Arguments: arguments, MaxAttempts: 1, Attempt: 1, AvailableAt: f.now().UTC(),
			Revision: 1, CreatedAt: f.now().UTC(), UpdatedAt: f.now().UTC(),
		}
		output, err := f.dispatcher.DispatchAction(ctx, ActionDispatchInput{
			Call: finalizerCall, Run: models.CloneAgentRun(run), Bound: finalizer, Arguments: maps.Clone(arguments),
		})
		if err != nil {
			return fmt.Errorf("execute finalizer %s for action %s: %w", finalizerName, call.ID, err)
		}
		if err := f.catalog.ValidateOutput(ctx, finalizer, output); err != nil {
			return fmt.Errorf("validate finalizer %s for action %s: %w", finalizerName, call.ID, err)
		}
		finalized++
	}
	_, err = f.store.AppendActivity(ctx, &models.ActivityEvent{
		ID: f.newID(), Scope: run.Scope, RunID: run.ID, AgentID: run.AssignedAgentID,
		ObjectiveID: run.ObjectiveID, TeamID: models.TeamIDForRun(run),
		EventType: runResourcesReleasedEvent, Severity: models.ActivitySeverityInfo,
		Summary:    "Released temporary resources owned by the terminal Run",
		Actor:      models.ActivityActor{Type: "runtime", ID: "run-finalizer"},
		Visibility: models.ActivityVisibilityScope, CreatedAt: f.now().UTC(),
		Payload: map[string]interface{}{"finalizersExecuted": finalized, "terminalStatus": run.Status},
	})
	return err
}

func (f *ActionRunTerminalFinalizer) quarantine(ctx context.Context, run *models.AgentRun, call *models.ActionCall, finalized int, reason string) error {
	_, err := f.store.AppendActivity(ctx, &models.ActivityEvent{
		ID: f.newID(), Scope: run.Scope, RunID: run.ID, AgentID: run.AssignedAgentID,
		ObjectiveID: run.ObjectiveID, TeamID: models.TeamIDForRun(run),
		EventType: runResourcesQuarantinedEvent, Severity: models.ActivitySeverityWarning,
		Summary:    "Stopped terminal resource cleanup for an unavailable historical binding",
		Actor:      models.ActivityActor{Type: "runtime", ID: "run-finalizer"},
		Visibility: models.ActivityVisibilityScope, CreatedAt: f.now().UTC(),
		Payload: map[string]interface{}{
			"actionCallId": call.ID, "bindingId": call.BindingID, "bindingRevision": call.BindingRevision,
			"finalizersExecuted": finalized, "reason": reason, "terminalStatus": run.Status,
		},
	})
	return err
}

func terminalFinalizerArguments(schema map[string]interface{}, call *models.ActionCall) map[string]interface{} {
	result := make(map[string]interface{})
	properties, _ := schema["properties"].(map[string]interface{})
	for name := range properties {
		if call.Output != nil {
			if value, ok := call.Output[name]; ok {
				result[name] = cloneTerminalFinalizerValue(value)
				continue
			}
		}
		if call.Arguments != nil {
			if value, ok := call.Arguments[name]; ok {
				result[name] = cloneTerminalFinalizerValue(value)
			}
		}
	}
	return result
}

func cloneTerminalFinalizerValue(value interface{}) interface{} {
	return maps.Clone(map[string]interface{}{"value": value})["value"]
}
