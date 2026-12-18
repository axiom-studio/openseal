package action_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/action"
	"github.com/axiom-studio/openseal/pkg/runtime/action/actiontest"
	"github.com/axiom-studio/openseal/pkg/runtime/activity"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
	"github.com/axiom-studio/openseal/pkg/runtime/internal/sqlstore"
	"github.com/axiom-studio/openseal/pkg/runtime/kerneltest"
	"github.com/axiom-studio/openseal/pkg/runtime/portfolio"
	"github.com/axiom-studio/openseal/pkg/runtime/skillbinding"
	"github.com/axiom-studio/openseal/pkg/runtime/store/sqlite"
	"github.com/axiom-studio/openseal/pkg/runtime/storetest"
	"github.com/axiom-studio/openseal/pkg/skill"
)

const loopWorkerID = "loop-worker"

// loopWorkerFixture is one running Run of release-agent claimed by
// loopWorkerID for an hour, whose step-1 proposes loop calls.
type loopWorkerFixture struct {
	t       *testing.T
	store   models.KernelStore
	catalog *skill.Catalog
	scope   models.Scope
	now     time.Time
	clock   time.Time
	run     *models.AgentRun

	catalogCalls, credentialCalls, dispatches int
}

func newLoopWorkerFixture(t *testing.T, store models.KernelStore, budget *models.BudgetPolicy) *loopWorkerFixture {
	t.Helper()
	scope := models.Scope{Kind: "tenant", ID: "loop-worker"}
	now := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	portfolio := portfolio.NewService(store, models.WithClock(func() time.Time { return now }))
	created, err := portfolio.CreateAgentRun(context.Background(), models.CreateAgentRunRequest{
		Scope: scope, Owner: models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "release-agent"}, AssignedAgentID: "release-agent",
		Goal: "ship the release", Source: models.RunSourceObjective, Budget: budget,
	})
	if err != nil {
		t.Fatal(err)
	}
	run, err := store.ClaimNextAgentRun(context.Background(), models.AgentRunClaim{Scope: scope, WorkerID: loopWorkerID, Now: now, LeaseDuration: time.Hour, AgingInterval: time.Minute})
	if err != nil || run == nil || run.ID != created.ID {
		t.Fatalf("claim = %#v, %v", run, err)
	}
	return &loopWorkerFixture{t: t, store: store, catalog: actiontest.LoopWorkerCatalog(t, scope), scope: scope, now: now, clock: now.Add(2 * time.Second), run: run}
}

func (f *loopWorkerFixture) propose(id, action string) *models.ActionCall {
	f.t.Helper()
	result := actiontest.ProposeLoopAction(f.t, f.store, f.catalog, f.run, loopWorkerID, f.now.Add(time.Second), actiontest.LoopActionSpec{
		ID: id, SkillID: "release", Version: "1.0.0", Action: action, Arguments: map[string]interface{}{"environment": "production"},
	})
	f.run = f.currentRun()
	return result.Call
}

// worker counts catalog resolutions, credential resolutions and dispatches;
// its clock is f.clock.
func (f *loopWorkerFixture) worker(dispatch action.DispatcherFunc) *action.Worker {
	return f.workerWithClock(dispatch, func() time.Time { return f.clock })
}

// workerWithClock is worker reading time from clock.
func (f *loopWorkerFixture) workerWithClock(dispatch action.DispatcherFunc, clock models.Clock) *action.Worker {
	worker := action.NewWorker(f.store, &actiontest.CountingCatalog{ActionExecutionCatalog: f.catalog, Calls: &f.catalogCalls},
		action.CredentialResolverFunc(func(context.Context, action.CredentialResolutionRequest) (map[string]string, error) {
			f.credentialCalls++
			return map[string]string{"token": "loop-secret"}, nil
		}), action.DispatcherFunc(func(ctx context.Context, input agentrun.ActionDispatchInput) (map[string]interface{}, error) {
			f.dispatches++
			return dispatch(ctx, input)
		}), models.WithClock(clock))
	return worker
}

func (f *loopWorkerFixture) execute(worker *action.Worker, id string) (*models.ActionExecutionResult, error) {
	return worker.ExecuteOwnLoopCall(context.Background(), f.scope, id, loopWorkerID, nil)
}

func (f *loopWorkerFixture) currentRun() *models.AgentRun {
	f.t.Helper()
	run, err := f.store.GetAgentRun(context.Background(), f.scope, f.run.ID)
	if err != nil || run == nil {
		f.t.Fatalf("get Run = %#v, %v", run, err)
	}
	return run
}

func (f *loopWorkerFixture) call(id string) *models.ActionCall {
	f.t.Helper()
	call, err := f.store.GetActionCall(context.Background(), f.scope, id)
	if err != nil {
		f.t.Fatal(err)
	}
	return call
}

// setRunStatus moves the Run to status outside its lease, as a park, pause
// or cancel does.
func (f *loopWorkerFixture) setRunStatus(status models.AgentRunStatus) {
	f.t.Helper()
	current := f.currentRun()
	updated := models.CloneAgentRun(current)
	updated.Status = status
	updated.Revision++
	updated.UpdatedAt = f.clock
	if status != models.AgentRunStatusRunning {
		updated.LeaseOwner, updated.LeaseExpiresAt = "", nil
	}
	if models.IsTerminalAgentRunStatus(status) {
		completed := f.clock
		updated.CompletedAt = &completed
	}
	event := actiontest.CallEvent(&models.ActionCall{Scope: f.scope, RunID: f.run.ID, DeploymentID: "release-agent"}, fmt.Sprintf("status-%s-%d", status, updated.Revision), "run.status_changed", f.clock)
	if _, err := f.store.UpdateAgentRunWithEvent(context.Background(), updated, current.Revision, event, nil); err != nil {
		f.t.Fatalf("set Run %s: %v", status, err)
	}
	f.run = f.currentRun()
}

func (f *loopWorkerFixture) requireNoAuthority() {
	f.t.Helper()
	if f.catalogCalls != 0 || f.credentialCalls != 0 || f.dispatches != 0 {
		f.t.Fatalf("call reached provider authority: catalog=%d credentials=%d dispatches=%d", f.catalogCalls, f.credentialCalls, f.dispatches)
	}
}

func succeedDispatch(context.Context, agentrun.ActionDispatchInput) (map[string]interface{}, error) {
	return map[string]interface{}{"providerResult": "delivered"}, nil
}

func TestExecuteOwnLoopCallDispatchesInlineUnderCallLease(t *testing.T) {
	actiontest.ForEachStore(t, func(t *testing.T, store models.KernelStore) {
		f := newLoopWorkerFixture(t, store, nil)
		call := f.propose("deploy-1", "deploy")
		before := f.currentRun()
		poolClaimedDuringDispatch := false
		var clockTicks atomic.Int64
		worker := f.workerWithClock(func(ctx context.Context, input agentrun.ActionDispatchInput) (map[string]interface{}, error) {
			if input.Call.Status != models.ActionCallStatusRunning || input.Call.LeaseOwner != loopWorkerID || input.Credentials["token"] != "loop-secret" ||
				input.Run == nil || input.Run.ID != call.RunID || input.Arguments["environment"] != "production" {
				t.Fatalf("dispatch input = %#v", input)
			}
			if claimed, err := store.ClaimNextAction(ctx, models.ActionClaim{Scope: f.scope, WorkerID: "pool-worker", Now: f.now.Add(time.Hour), LeaseDuration: time.Minute}); err != nil || claimed != nil {
				poolClaimedDuringDispatch = true
			}
			deadline := time.NewTimer(2 * time.Second)
			defer deadline.Stop()
			ticker := time.NewTicker(2 * time.Millisecond)
			defer ticker.Stop()
			for {
				current, err := store.GetActionCall(ctx, f.scope, call.ID)
				if err != nil {
					return nil, err
				}
				if current.Revision >= input.Call.Revision+2 {
					return map[string]interface{}{"deploymentId": "deploy-123", "echo": "Bearer loop-secret"}, nil
				}
				select {
				case <-ticker.C:
				case <-deadline.C:
					return nil, errors.New("the loop call lease was not renewed")
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
		}, func() time.Time { return f.clock.Add(time.Duration(clockTicks.Add(1)) * 10 * time.Millisecond) })
		worker.SetLoopLease(45 * time.Millisecond)
		onClaim := false
		worker.SetOnClaim(func() { onClaim = true })
		result, err := f.execute(worker, call.ID)
		if err != nil {
			t.Fatal(err)
		}
		if result.Call.Status != models.ActionCallStatusSucceeded || result.Call.Attempt != 1 || result.Call.LeaseOwner != "" || result.Call.Output["deploymentId"] != "deploy-123" ||
			result.Call.Output["echo"] != "Bearer [REDACTED]" || f.dispatches != 1 || onClaim || poolClaimedDuringDispatch {
			t.Fatalf("inline execution = %#v dispatches=%d onClaim=%t pool=%t", result.Call, f.dispatches, onClaim, poolClaimedDuringDispatch)
		}
		if result.Run != nil {
			t.Fatalf("an unbudgeted loop outcome changed its Run: %#v", result.Run)
		}
		if after := f.currentRun(); after.Revision != before.Revision || after.Status != models.AgentRunStatusRunning || after.LeaseOwner != loopWorkerID {
			t.Fatalf("loop outcome touched the Run: before=%#v after=%#v", before, after)
		}
		encoded, _ := json.Marshal(result.Event)
		if result.Event.EventType != "action.succeeded" || result.Event.Payload["origin"] != string(models.ActionOriginLoop) || result.Event.Payload["execution"] != string(models.ActionExecutionLoop) ||
			strings.Contains(string(encoded), "loop-secret") || strings.Contains(string(encoded), "deploy-123") {
			t.Fatalf("outcome event = %s", encoded)
		}
		assertActionLifecycleTerminalEvents(t, store, call, models.ActionCallStatusSucceeded, 1)
	})
}

func TestExecuteOwnLoopCallNotClaimable(t *testing.T) {
	actiontest.ForEachStore(t, func(t *testing.T, store models.KernelStore) {
		f := newLoopWorkerFixture(t, store, nil)
		live := f.propose("live-lease", "deploy")
		if claimed, err := store.ClaimNextAction(t.Context(), models.ActionClaim{Scope: f.scope, WorkerID: loopWorkerID, Now: f.clock, LeaseDuration: time.Hour, OwnActionID: live.ID}); err != nil || claimed == nil {
			t.Fatalf("own claim = %#v, %v", claimed, err)
		}
		worker := f.worker(succeedDispatch)
		if _, err := f.execute(worker, live.ID); !errors.Is(err, action.ErrLoopActionNotClaimable) {
			t.Fatalf("running call with a live lease = %v", err)
		}
		done := f.propose("done", "status")
		if result, err := f.execute(worker, done.ID); err != nil || result.Call.Status != models.ActionCallStatusSucceeded {
			t.Fatalf("first execution = %#v, %v", result, err)
		}
		if _, err := f.execute(worker, done.ID); !errors.Is(err, action.ErrLoopActionNotClaimable) || f.dispatches != 1 {
			t.Fatalf("terminal call = %v dispatches=%d", err, f.dispatches)
		}
		if _, err := f.execute(worker, "missing"); !errors.Is(err, models.ErrActionNotFound) {
			t.Fatalf("missing call = %v", err)
		}
	})
}

func TestExecuteOwnLoopCallNotOwnedAfterLeaseLossCancels(t *testing.T) {
	for _, loss := range []string{"foreign_worker", "expired_run_lease", "parked_run", "canceled_during_credentials"} {
		t.Run(loss, func(t *testing.T) {
			actiontest.ForEachStore(t, func(t *testing.T, store models.KernelStore) {
				f := newLoopWorkerFixture(t, store, &models.BudgetPolicy{MaxActions: 10})
				call := f.propose("deploy-1", "deploy")
				worker := f.worker(succeedDispatch)
				workerID := loopWorkerID
				switch loss {
				case "foreign_worker":
					workerID = "other-replica"
				case "expired_run_lease":
					f.clock = f.now.Add(2 * time.Hour)
				case "parked_run":
					f.setRunStatus(models.AgentRunStatusWaitingForApproval)
				case "canceled_during_credentials":
					worker.SetCredentials(action.CredentialResolverFunc(func(context.Context, action.CredentialResolutionRequest) (map[string]string, error) {
						f.credentialCalls++
						f.setRunStatus(models.AgentRunStatusCanceled)
						return map[string]string{"token": "loop-secret"}, nil
					}))
				}
				before := f.currentRun()
				result, err := worker.ExecuteOwnLoopCall(t.Context(), f.scope, call.ID, workerID, nil)
				if err != nil {
					t.Fatal(err)
				}
				if result.Call.Status != models.ActionCallStatusCanceled || result.Call.CompletedAt == nil || result.Call.LeaseOwner != "" ||
					result.Call.Error != "owning Run no longer waits for this action" || f.dispatches != 0 {
					t.Fatalf("unowned loop call = %#v dispatches=%d", result.Call, f.dispatches)
				}
				if loss != "canceled_during_credentials" && (f.catalogCalls != 0 || f.credentialCalls != 0) {
					t.Fatalf("unowned call resolved authority: catalog=%d credentials=%d", f.catalogCalls, f.credentialCalls)
				}
				if loss == "canceled_during_credentials" {
					before = f.run
				}
				after := f.currentRun()
				if after.Status != before.Status || after.LeaseOwner != before.LeaseOwner || !reflect.DeepEqual(after.WakeCondition, before.WakeCondition) {
					t.Fatalf("cancellation changed the Run: before=%#v after=%#v", before, after)
				}
				if _, reserved := after.BudgetReservations[agentrun.ActionBudgetReservationID(call.ID)]; reserved || after.BudgetUsage.Actions != 0 {
					t.Fatalf("cancellation did not release the action reservation: %#v", after)
				}
				assertActionLifecycleTerminalEvents(t, store, call, models.ActionCallStatusCanceled, 0)
			})
		})
	}
}

func TestLoopRecoveredRunningWriteFailsWithoutDispatch(t *testing.T) {
	actiontest.ForEachStore(t, func(t *testing.T, store models.KernelStore) {
		f := newLoopWorkerFixture(t, store, &models.BudgetPolicy{MaxActions: 10})
		call := f.propose("deploy-1", "deploy")
		first, err := store.ClaimNextAction(t.Context(), models.ActionClaim{Scope: f.scope, WorkerID: loopWorkerID, Now: f.clock, LeaseDuration: models.LoopActionLease, OwnActionID: call.ID})
		if err != nil || first == nil {
			t.Fatalf("crashed claim = %#v, %v", first, err)
		}
		f.clock = first.LeaseExpiresAt.Add(time.Millisecond)
		result, err := f.execute(f.worker(succeedDispatch), call.ID)
		if err != nil {
			t.Fatal(err)
		}
		if result.Call.Status != models.ActionCallStatusFailed || !result.Call.RecoveredRunning || result.Call.FailurePhase != models.ActionFailureAfterDispatch || result.Call.Attempt != 2 ||
			!strings.Contains(result.Call.Error, "may already have taken effect") {
			t.Fatalf("recovered write = %#v", result.Call)
		}
		f.requireNoAuthority()
		after := f.currentRun()
		if after.Status != models.AgentRunStatusRunning || after.LeaseOwner != loopWorkerID || after.BudgetUsage.Actions != 1 || len(after.BudgetReservations) != 0 {
			t.Fatalf("recovered write changed the Run beyond its budget: %#v", after)
		}
		actiontest.AssertUnclaimable(t, store, call, f.clock.Add(time.Hour))
	})
}

func TestRecoveredRunningWriteHasInterruptedCode(t *testing.T) {
	actiontest.ForEachStore(t, func(t *testing.T, store models.KernelStore) {
		f := newLoopWorkerFixture(t, store, nil)
		write := f.propose("deploy-1", "deploy")
		read := f.propose("status-1", "status")
		for _, call := range []*models.ActionCall{write, read} {
			if claimed, err := store.ClaimNextAction(t.Context(), models.ActionClaim{Scope: f.scope, WorkerID: loopWorkerID, Now: f.clock, LeaseDuration: models.LoopActionLease, OwnActionID: call.ID}); err != nil || claimed == nil {
				t.Fatalf("crashed claim = %#v, %v", claimed, err)
			}
		}
		f.clock = f.clock.Add(models.LoopActionLease + time.Second)
		worker := f.worker(succeedDispatch)
		interrupted, err := f.execute(worker, write.ID)
		if err != nil {
			t.Fatal(err)
		}
		if interrupted.Call.ErrorCode != models.ActionErrorCodeInterrupted || interrupted.Call.ErrorDetails != nil {
			t.Fatalf("recovered write error code = %#v", interrupted.Call)
		}
		stored := f.call(write.ID)
		if stored.Status != models.ActionCallStatusFailed || stored.ErrorCode != models.ActionErrorCodeInterrupted {
			t.Fatalf("stored recovered write = %#v", stored)
		}
		reread, err := f.execute(worker, read.ID)
		if err != nil || reread.Call.Status != models.ActionCallStatusSucceeded || reread.Call.ErrorCode != "" {
			t.Fatalf("recovered read = %#v, %v", reread, err)
		}
	})
}

func TestLoopRecoveredRunningReadRedispatches(t *testing.T) {
	actiontest.ForEachStore(t, func(t *testing.T, store models.KernelStore) {
		f := newLoopWorkerFixture(t, store, nil)
		call := f.propose("status-1", "status")
		first, err := store.ClaimNextAction(t.Context(), models.ActionClaim{Scope: f.scope, WorkerID: loopWorkerID, Now: f.clock, LeaseDuration: models.LoopActionLease, OwnActionID: call.ID})
		if err != nil || first == nil {
			t.Fatalf("crashed claim = %#v, %v", first, err)
		}
		f.clock = first.LeaseExpiresAt.Add(time.Millisecond)
		result, err := f.execute(f.worker(func(context.Context, agentrun.ActionDispatchInput) (map[string]interface{}, error) {
			return map[string]interface{}{"healthy": true}, nil
		}), call.ID)
		if err != nil {
			t.Fatal(err)
		}
		if result.Call.Status != models.ActionCallStatusSucceeded || !result.Call.RecoveredRunning || result.Call.FailurePhase != "" || result.Call.Attempt != 2 || result.Call.Output["healthy"] != true {
			t.Fatalf("recovered read = %#v", result.Call)
		}
		if f.catalogCalls != 1 || f.credentialCalls != 1 || f.dispatches != 1 {
			t.Fatalf("recovered read authority: catalog=%d credentials=%d dispatches=%d", f.catalogCalls, f.credentialCalls, f.dispatches)
		}
	})
}

func TestLoopMaintenanceAtExecutionParks(t *testing.T) {
	for _, boundary := range []string{"before_claim", "after_claim", "after_catalog"} {
		t.Run(boundary, func(t *testing.T) {
			actiontest.ForEachBackend(t, func(t *testing.T, store models.KernelStore, backend actiontest.Backend) {
				if boundary == "before_claim" {
					if _, ok := store.(*sqlite.Store); !ok {
						t.Skip("the store-side claim gate is seeded through the SQLite store")
					}
				}
				f := newLoopWorkerFixture(t, store, &models.BudgetPolicy{MaxActions: 10})
				call := f.propose("deploy-1", "deploy")
				before := f.currentRun()
				gate := &models.SkillRuntimeMaintenance{Scope: f.scope, SkillID: "release", OperationID: "upgrade-release", Owner: "controller", Active: true, Revision: 1}
				wrapped := &loopMaintenanceStore{KernelStore: store, gate: gate, active: boundary != "after_catalog"}
				if boundary == "before_claim" {
					if err := sqlstore.WriteSkillRuntimeMaintenance(t.Context(), backend.DB, "skill_runtime_maintenance", gate, false); err != nil {
						t.Fatal(err)
					}
				}
				catalogCalls := 0
				catalog := &actiontest.MaintenanceCatalog{ActionExecutionCatalog: f.catalog, Calls: &catalogCalls}
				if boundary == "after_catalog" {
					catalog.AfterResolve = func() { wrapped.active = true }
				}
				worker := action.NewWorker(wrapped, catalog, action.CredentialResolverFunc(func(context.Context, action.CredentialResolutionRequest) (map[string]string, error) {
					f.credentialCalls++
					return map[string]string{"token": "loop-secret"}, nil
				}), action.DispatcherFunc(func(ctx context.Context, input agentrun.ActionDispatchInput) (map[string]interface{}, error) {
					f.dispatches++
					return succeedDispatch(ctx, input)
				}), models.WithClock(func() time.Time { return f.clock }))
				result, err := f.execute(worker, call.ID)
				var held *action.LoopActionMaintenanceError
				if result != nil || !errors.As(err, &held) || !errors.Is(err, models.ErrSkillRuntimeMaintenance) {
					t.Fatalf("maintenance at execution = %#v, %v", result, err)
				}
				if held.Maintenance.OperationID != "upgrade-release" || !held.RetryAt.Equal(f.clock.Add(action.LoopActionMaintenanceRetry)) ||
					held.Call == nil || held.Call.ID != call.ID || held.Call.Status != models.ActionCallStatusReady {
					t.Fatalf("maintenance park = %#v", held)
				}
				if f.dispatches != 0 || boundary != "after_catalog" && (catalogCalls != 0 || f.credentialCalls != 0) {
					t.Fatalf("maintenance reached authority: catalog=%d credentials=%d dispatches=%d", catalogCalls, f.credentialCalls, f.dispatches)
				}
				stored := f.call(call.ID)
				if stored.Status != models.ActionCallStatusReady || stored.CompletedAt != nil || stored.LeaseOwner != "" || stored.Error != "" {
					t.Fatalf("maintenance closed the call: %#v", stored)
				}
				if after := f.currentRun(); !reflect.DeepEqual(before, after) {
					t.Fatalf("maintenance changed the Run: before=%#v after=%#v", before, after)
				}

				// Maintenance ends: the same call executes on resume.
				wrapped.active = false
				if boundary == "before_claim" {
					storetest.ExecSQL(t, backend.DB, `DELETE FROM skill_runtime_maintenance WHERE scope_kind = ? AND scope_id = ? AND skill_id = ?`, f.scope.Kind, f.scope.ID, "release")
				}
				catalog.AfterResolve = nil
				f.clock = held.RetryAt
				resumed, err := f.execute(worker, call.ID)
				if err != nil || resumed.Call.Status != models.ActionCallStatusSucceeded || f.dispatches != 1 {
					t.Fatalf("resumed call = %#v, %v dispatches=%d", resumed, err, f.dispatches)
				}
				assertActionLifecycleTerminalEvents(t, store, call, models.ActionCallStatusSucceeded, 1)
			})
		})
	}
}

type loopMaintenanceStore struct {
	models.KernelStore
	gate   *models.SkillRuntimeMaintenance
	active bool
}

func (s *loopMaintenanceStore) GetSkillRuntimeMaintenance(ctx context.Context, scope models.Scope, skillID string) (*models.SkillRuntimeMaintenance, error) {
	if s.active && scope == s.gate.Scope && skillID == s.gate.SkillID {
		gate := *s.gate
		return &gate, nil
	}
	return nil, models.ErrSkillRuntimeMaintenanceNotFound
}

func TestLoopOutcomeLeavesRunUnchangedExceptBudgetAndHumanIntervention(t *testing.T) {
	actiontest.ForEachStore(t, func(t *testing.T, store models.KernelStore) {
		f := newLoopWorkerFixture(t, store, nil)
		succeeded := f.propose("status-ok", "status")
		failed := f.propose("deploy-fails", "deploy")
		human := f.propose("status-human", "status")
		before := f.currentRun()
		worker := f.worker(func(_ context.Context, input agentrun.ActionDispatchInput) (map[string]interface{}, error) {
			switch input.Call.ID {
			case failed.ID:
				return nil, errors.New("provider rejected loop-secret")
			case human.ID:
				return map[string]interface{}{"requiresHuman": true, "challenges": []interface{}{"captcha", "captcha"}, "currentUrl": "https://example.invalid/?t=loop-secret"}, nil
			}
			return map[string]interface{}{"healthy": true}, nil
		})
		ids := []string{"event-ok", "human-request", "event-human", "event-failed"}
		worker.SetNewID(func() string {
			id := ids[0]
			ids = ids[1:]
			return id
		})
		ok, err := f.execute(worker, succeeded.ID)
		if err != nil || ok.Call.Status != models.ActionCallStatusSucceeded || ok.Run != nil {
			t.Fatalf("succeeded = %#v, %v", ok, err)
		}
		requested, err := f.execute(worker, human.ID)
		if err != nil || requested.Call.Status != models.ActionCallStatusSucceeded || requested.Run == nil {
			t.Fatalf("human intervention = %#v, %v", requested, err)
		}
		if requested.Run.Status != models.AgentRunStatusRunning || requested.Run.WakeCondition != nil || requested.Run.LeaseOwner != loopWorkerID || len(requested.Run.HumanInterventions) != 1 {
			t.Fatalf("human intervention changed more than the request list: %#v", requested.Run)
		}
		request := requested.Run.HumanInterventions[0]
		encoded, _ := json.Marshal(request)
		if request.ID != "human-request" || request.ActionCallID != human.ID || request.Status != models.HumanInterventionStatusPending ||
			len(request.Challenge) != 1 || request.Challenge[0] != "captcha" || strings.Contains(string(encoded), "loop-secret") {
			t.Fatalf("human intervention request = %s", encoded)
		}
		if requested.Event.EventType != "action.human_intervention_required" || requested.Event.Payload["humanInterventionId"] != "human-request" || requested.Event.Severity != models.ActivitySeverityWarning {
			t.Fatalf("human intervention event = %#v", requested.Event)
		}
		failure, err := f.execute(worker, failed.ID)
		if err != nil || failure.Call.Status != models.ActionCallStatusFailed || failure.Run != nil || failure.Call.FailurePhase != models.ActionFailureAfterDispatch ||
			!strings.Contains(failure.Call.Error, "[REDACTED]") || strings.Contains(failure.Call.Error, "loop-secret") || failure.Call.ErrorCode != "" {
			t.Fatalf("failed = %#v, %v", failure, err)
		}
		after := f.currentRun()
		if after.Status != before.Status || after.LeaseOwner != before.LeaseOwner || !reflect.DeepEqual(after.Checkpoint, before.Checkpoint) ||
			after.WakeCondition != nil || after.Error != "" || after.Revision != before.Revision+1 || len(after.HumanInterventions) != 1 {
			t.Fatalf("loop outcomes changed the Run: before=%#v after=%#v", before, after)
		}
	})
	t.Run("budget", func(t *testing.T) {
		actiontest.ForEachStore(t, func(t *testing.T, store models.KernelStore) {
			f := newLoopWorkerFixture(t, store, &models.BudgetPolicy{MaxActions: 10})
			call := f.propose("deploy-1", "deploy")
			reserved := f.currentRun()
			if _, ok := reserved.BudgetReservations[agentrun.ActionBudgetReservationID(call.ID)]; !ok {
				t.Fatalf("fixture did not reserve the action: %#v", reserved)
			}
			result, err := f.execute(f.worker(succeedDispatch), call.ID)
			if err != nil || result.Run == nil {
				t.Fatalf("budgeted outcome = %#v, %v", result, err)
			}
			after := f.currentRun()
			if after.BudgetUsage.Actions != 1 || len(after.BudgetReservations) != 0 || after.Status != models.AgentRunStatusRunning ||
				after.LeaseOwner != loopWorkerID || !reflect.DeepEqual(after.Checkpoint, reserved.Checkpoint) || after.Revision != reserved.Revision+1 {
				t.Fatalf("budget settlement changed more than the budget: before=%#v after=%#v", reserved, after)
			}
		})
	})
}

func TestLoopConnectAccountParkedCallKeepsCardOutput(t *testing.T) {
	store := kerneltest.NewStore(t)
	now := time.Now().UTC()
	catalog, scope := actiontest.PersonCatalog(t)
	run := actiontest.ClaimedPersonChatRun(t, store, scope, now, actiontest.ActingUser)
	proposal := actiontest.ProposeLoopAction(t, store, catalog, run, "agent-worker", now, actiontest.LoopActionSpec{
		ID: "send-1", SkillID: "mail", Version: "1.0.0", Action: "send", Arguments: map[string]interface{}{"to": "ana@example.com"},
		ExternalOperation: &activity.ExternalOperationIdentity{Resource: "mailbox-ana", Operation: "send"},
	})
	if proposal.Call.ExternalOperationDigest == "" {
		t.Fatal("test needs an external operation")
	}
	before, _ := store.GetAgentRun(t.Context(), scope, run.ID)
	dispatches := 0
	worker := action.NewWorker(store, catalog, action.CredentialResolverFunc(func(context.Context, action.CredentialResolutionRequest) (map[string]string, error) {
		return map[string]string{"google": "token"}, nil
	}), action.DispatcherFunc(func(context.Context, agentrun.ActionDispatchInput) (map[string]interface{}, error) {
		dispatches++
		return map[string]interface{}{"sent": true}, nil
	}), models.WithClock(func() time.Time { return now.Add(time.Second) }))
	worker.SetCredentialAvailabilityChecker(actiontest.AvailabilityFunc(func(context.Context, action.CredentialAvailabilityRequest) (action.CredentialAvailability, error) {
		return action.CredentialAvailability{Gaps: map[string]action.CredentialGap{"google": action.CredentialGapPersonSignIn}}, nil
	}))
	result, err := worker.ExecuteOwnLoopCall(t.Context(), scope, proposal.Call.ID, "agent-worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	call := result.Call
	if dispatches != 0 || call.Status != models.ActionCallStatusFailed || call.FailurePhase != models.ActionFailureBeforeDispatch ||
		!strings.HasPrefix(call.Error, "connect_account_required: ") || call.ExternalOperationDigest != "" || !skillbinding.IsParkedConnectAccountCall(call) {
		t.Fatalf("parked call = %#v", call)
	}
	card, err := store.GetSkillSetupRequest(t.Context(), scope, "connect-account:"+call.ID)
	if err != nil || card == nil || card.Status != "pending" || card.RunID != run.ID {
		t.Fatalf("card = %#v, %v", card, err)
	}
	if call.Output["message"] != card.Reason {
		t.Fatalf("parked call lost its card output: %#v", call.Output)
	}
	if result.Event.EventType != "action.connection_requested" || result.Run != nil {
		t.Fatalf("parked outcome = event %#v run %#v", result.Event, result.Run)
	}
	after, _ := store.GetAgentRun(t.Context(), scope, run.ID)
	if after.Status != models.AgentRunStatusRunning || after.WakeCondition != nil || after.Revision != before.Revision {
		t.Fatalf("a parked loop call parked the Run itself: %#v", after)
	}
}

func TestPoolClosesAbandonedLoopCallOfEndedRun(t *testing.T) {
	for _, ended := range []models.AgentRunStatus{models.AgentRunStatusCanceled, models.AgentRunStatusFailed, models.AgentRunStatusCompleted} {
		t.Run(string(ended), func(t *testing.T) {
			actiontest.ForEachStore(t, func(t *testing.T, store models.KernelStore) {
				f := newLoopWorkerFixture(t, store, &models.BudgetPolicy{MaxActions: 10})
				ready := f.propose("ready-call", "deploy")
				running := f.propose("running-call", "status")
				if claimed, err := store.ClaimNextAction(t.Context(), models.ActionClaim{Scope: f.scope, WorkerID: loopWorkerID, Now: f.clock, LeaseDuration: models.LoopActionLease, OwnActionID: running.ID}); err != nil || claimed == nil {
					t.Fatalf("loop claim = %#v, %v", claimed, err)
				}
				f.setRunStatus(ended)
				endedRun := f.currentRun()
				f.clock = f.clock.Add(models.LoopActionLease + time.Second)
				worker := f.worker(succeedDispatch)
				closed := map[string]*models.ActionCall{}
				for range 2 {
					result, err := worker.RunOnce(t.Context(), f.scope, "pool-worker", time.Minute)
					if err != nil || result == nil {
						t.Fatalf("pool close = %#v, %v", result, err)
					}
					closed[result.Call.ID] = result.Call
				}
				f.requireNoAuthority()
				if call := closed[ready.ID]; call == nil || call.Status != models.ActionCallStatusCanceled || call.Error != action.ErrLoopActionAbandoned.Error() || call.CompletedAt == nil {
					t.Fatalf("abandoned ready call = %#v", call)
				}
				if call := closed[running.ID]; call == nil || call.Status != models.ActionCallStatusFailed || call.FailurePhase != models.ActionFailureAfterDispatch ||
					call.Error != action.ErrLoopActionAbandoned.Error() || !call.RecoveredRunning {
					t.Fatalf("abandoned running call = %#v", call)
				}
				after := f.currentRun()
				if after.Status != endedRun.Status || len(after.BudgetReservations) != 0 || after.BudgetUsage.Actions != 1 || !reflect.DeepEqual(after.Checkpoint, endedRun.Checkpoint) {
					t.Fatalf("closing abandoned calls changed the ended Run beyond its budget: %#v", after)
				}
				actiontest.AssertUnclaimable(t, store, ready, f.clock.Add(time.Hour))
			})
		})
	}
}

func TestPoolWorkerNeverRunsLoopCallOfLiveRun(t *testing.T) {
	for _, status := range []models.AgentRunStatus{models.AgentRunStatusRunning, models.AgentRunStatusQueued, models.AgentRunStatusWaitingForApproval, models.AgentRunStatusWaitingForEvent, models.AgentRunStatusPaused} {
		t.Run(string(status), func(t *testing.T) {
			actiontest.ForEachStore(t, func(t *testing.T, store models.KernelStore) {
				f := newLoopWorkerFixture(t, store, nil)
				call := f.propose("deploy-1", "deploy")
				if status != models.AgentRunStatusRunning {
					f.setRunStatus(status)
				}
				worker := f.worker(succeedDispatch)
				f.clock = f.clock.Add(time.Hour)
				if result, err := worker.RunOnce(t.Context(), f.scope, "pool-worker", time.Minute); err != nil || result != nil {
					t.Fatalf("pool took a live Run's loop call: %#v, %v", result, err)
				}
				f.requireNoAuthority()
				if stored := f.call(call.ID); stored.Status != models.ActionCallStatusReady || stored.Attempt != 0 {
					t.Fatalf("pool touched the loop call: %#v", stored)
				}
			})
		})
	}
}

// A loop call executed right after its proposal reuses the action the
// proposal resolved; anything that is not that exact binding resolves again.
func TestExecuteOwnLoopCallReusesTheProposedBinding(t *testing.T) {
	actiontest.ForEachStore(t, func(t *testing.T, store models.KernelStore) {
		f := newLoopWorkerFixture(t, store, nil)
		resolve := func(call *models.ActionCall) *skill.BoundAction {
			bound, err := f.catalog.Resolve(skill.WithRunActor(context.Background(), models.RunSkillActor(f.run)), skill.ScopeReference{Kind: f.scope.Kind, ID: f.scope.ID},
				call.DeploymentID, call.SkillID, call.SkillVersion, call.Action, skill.BindingReference{ID: call.BindingID, Revision: call.BindingRevision})
			if err != nil {
				t.Fatalf("resolve: %v", err)
			}
			return bound
		}
		succeed := func(context.Context, agentrun.ActionDispatchInput) (map[string]interface{}, error) {
			return map[string]interface{}{"deploymentId": "deploy-123"}, nil
		}

		first := f.propose("deploy-1", "deploy")
		result, err := f.worker(succeed).ExecuteOwnLoopCall(context.Background(), f.scope, first.ID, loopWorkerID, resolve(first))
		if err != nil || result == nil || result.Call.Status != models.ActionCallStatusSucceeded {
			t.Fatalf("execute with the proposed binding = %#v, %v", result, err)
		}
		if f.catalogCalls != 0 || f.dispatches != 1 {
			t.Fatalf("catalog resolves = %d, dispatches = %d; want the proposal's binding reused", f.catalogCalls, f.dispatches)
		}

		second := f.propose("deploy-2", "deploy")
		stale := resolve(second)
		stale.Binding = &skill.Binding{ID: stale.Binding.ID, Revision: stale.Binding.Revision + 1, DeploymentID: stale.Binding.DeploymentID}
		result, err = f.worker(succeed).ExecuteOwnLoopCall(context.Background(), f.scope, second.ID, loopWorkerID, stale)
		if err != nil || result == nil || result.Call.Status != models.ActionCallStatusSucceeded {
			t.Fatalf("execute with another binding revision = %#v, %v", result, err)
		}
		if f.catalogCalls != 1 {
			t.Fatalf("catalog resolves = %d, want a fresh resolve for a mismatched binding", f.catalogCalls)
		}
	})
}

// A loop call its proposal records already claimed runs at once for its
// worker, without a separate claim; no other worker can take it, and a crash
// before dispatch leaves a claimed call whose expired lease never re-sends a
// write.
func TestLoopCallClaimedByItsProposalExecutesWithoutAClaim(t *testing.T) {
	actiontest.ForEachStore(t, func(t *testing.T, store models.KernelStore) {
		f := newLoopWorkerFixture(t, store, nil)
		coordinator := action.NewCoordinator(store, store, f.catalog, action.PolicyEvaluatorFunc(func(context.Context, action.PolicyInput) (action.PolicyDecision, error) {
			return action.PolicyDecision{Disposition: action.DispositionAllow}, nil
		}), nil, models.WithClock(func() time.Time { return f.now.Add(time.Second) }))
		propose := func(toolCallID string) *models.ActionCall {
			t.Helper()
			proposal, err := coordinator.Propose(context.Background(), actiontest.LoopProposeRequest(action.ProposeActionRequest{
				Scope: f.scope, RunID: f.run.ID, WorkerID: loopWorkerID, DeploymentID: "release-agent",
				SkillID: "release", SkillVersion: "1.0.0", Action: "deploy", Arguments: map[string]interface{}{"environment": "production"},
				Summary: "Deploy to production", ClaimLease: time.Minute,
			}, toolCallID))
			if err != nil || !proposal.Created {
				t.Fatalf("propose = %#v, %v", proposal, err)
			}
			call := proposal.Call
			if call.Status != models.ActionCallStatusRunning || call.LeaseOwner != loopWorkerID || call.Attempt != 1 || call.LeaseExpiresAt == nil || call.StartedAt == nil {
				t.Fatalf("proposed call = %#v", call)
			}
			if claimed, err := store.ClaimNextAction(context.Background(), models.ActionClaim{Scope: f.scope, WorkerID: "pool-worker", Now: f.now.Add(2 * time.Second), LeaseDuration: time.Minute}); err != nil || claimed != nil {
				t.Fatalf("another worker claimed a held loop call: %#v, %v", claimed, err)
			}
			return call
		}

		call := propose("deploy-1")
		worker := f.worker(succeedDispatch)
		onClaim := false
		worker.SetOnClaim(func() { onClaim = true })
		result, err := worker.ExecuteClaimedLoopCall(context.Background(), call, loopWorkerID, nil)
		if err != nil || result.Call.Status != models.ActionCallStatusSucceeded || result.Call.Attempt != 1 || f.dispatches != 1 || onClaim {
			t.Fatalf("claimed execution = %#v, %v dispatches=%d onClaim=%t", result, err, f.dispatches, onClaim)
		}
		if _, err := worker.ExecuteClaimedLoopCall(context.Background(), call, "another-worker", nil); err == nil {
			t.Fatal("a call claimed by another worker was executed")
		}

		// The worker crashed after the proposal: once the lease expires the
		// loop's re-claim fails the write without sending it.
		crashed := propose("deploy-2")
		f.clock = f.now.Add(2 * time.Minute)
		recovered, err := f.execute(f.worker(succeedDispatch), crashed.ID)
		if err != nil || recovered.Call.Status != models.ActionCallStatusFailed || f.dispatches != 1 {
			t.Fatalf("recovered = %#v, %v dispatches=%d", recovered, err, f.dispatches)
		}
	})
}
