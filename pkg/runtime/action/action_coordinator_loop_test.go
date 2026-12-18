package action_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/action"
	"github.com/axiom-studio/openseal/pkg/runtime/action/actiontest"
	"github.com/axiom-studio/openseal/pkg/runtime/activity"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
	"github.com/axiom-studio/openseal/pkg/runtime/kerneltest"
	"github.com/axiom-studio/openseal/pkg/runtime/portfolio"
	"github.com/axiom-studio/openseal/pkg/runtime/storetest"
	"github.com/axiom-studio/openseal/pkg/skill"
)

const loopProposeWorker = "loop-worker"

// loopProposeFixture is one running Run of release-agent claimed by
// loopProposeWorker, proposing the governed release.deploy action through
// a coordinator with a switchable policy.
type loopProposeFixture struct {
	t           *testing.T
	ctx         context.Context
	store       models.KernelStore
	scope       models.Scope
	now         time.Time
	run         *models.AgentRun
	coordinator *action.Coordinator
	catalog     *skill.Catalog
	clock       func() time.Time // the coordinator's clock
	decision    action.PolicyDecision
	evaluations int
}

func newLoopProposeFixture(t *testing.T, store models.KernelStore, mutate func(*models.CreateAgentRunRequest), validators ...action.ProposalValidator) *loopProposeFixture {
	t.Helper()
	catalog, scope := actiontest.GovernedCatalog(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	f := &loopProposeFixture{t: t, ctx: context.Background(), store: store, scope: scope, now: now, decision: action.PolicyDecision{Disposition: action.DispositionAllow}}
	f.catalog = catalog
	f.run = claimLoopProposeRun(t, store, scope, now, loopProposeWorker, mutate)
	f.clock = func() time.Time { return now.Add(time.Second) }
	f.coordinator = action.NewCoordinator(store, store, catalog, action.PolicyEvaluatorFunc(func(context.Context, action.PolicyInput) (action.PolicyDecision, error) {
		f.evaluations++
		return f.decision, nil
	}), validators, models.WithClock(func() time.Time { return f.clock() }))
	return f
}

// claimLoopProposeRun creates a Run of release-agent and claims it for
// worker under an hour-long lease.
func claimLoopProposeRun(t *testing.T, store models.KernelStore, scope models.Scope, now time.Time, worker string, mutate func(*models.CreateAgentRunRequest)) *models.AgentRun {
	t.Helper()
	portfolio := portfolio.NewService(store, models.WithClock(func() time.Time { return now }))
	req := models.CreateAgentRunRequest{
		Scope: scope, Owner: models.ObjectiveOwner{Type: models.OwnerTypeTeam, ID: "release-team"}, AssignedAgentID: "release-agent", Goal: "deploy", Source: models.RunSourceObjective,
	}
	if mutate != nil {
		mutate(&req)
	}
	created, err := portfolio.CreateAgentRun(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := store.ClaimNextAgentRun(context.Background(), models.AgentRunClaim{Scope: scope, WorkerID: worker, Now: now, LeaseDuration: time.Hour, AgingInterval: time.Minute})
	if err != nil || claimed == nil || claimed.ID != created.ID {
		t.Fatalf("claim = %#v, %v", claimed, err)
	}
	return claimed
}

func (f *loopProposeFixture) request(toolCallID string) action.ProposeActionRequest {
	return actiontest.LoopProposeRequest(action.ProposeActionRequest{
		Scope: f.scope, RunID: f.run.ID, WorkerID: loopProposeWorker, DeploymentID: "release-agent",
		SkillID: "release", SkillVersion: "1.0.0", Action: "deploy",
		Arguments: map[string]interface{}{"environment": "staging"}, Summary: "Deploy the release to staging",
	}, toolCallID)
}

func (f *loopProposeFixture) propose(req action.ProposeActionRequest) *models.ActionProposalResult {
	f.t.Helper()
	result, err := f.coordinator.Propose(f.ctx, req)
	if err != nil {
		f.t.Fatalf("propose %s: %v", req.IdempotencyKey, err)
	}
	return result
}

func (f *loopProposeFixture) calls() []*models.ActionCall {
	f.t.Helper()
	calls, err := f.store.ListActionCalls(f.ctx, models.ActionFilter{Scope: f.scope, RunID: f.run.ID})
	if err != nil {
		f.t.Fatal(err)
	}
	return calls
}

func (f *loopProposeFixture) requireRejection(err error, code string) {
	f.t.Helper()
	var rejection *action.ProposalRejection
	if !errors.As(err, &rejection) || rejection.Code != code || rejection.Message == "" || len(rejection.Message) > action.MaximumProposalRejectionMessageBytes {
		f.t.Fatalf("error = %#v (%v), want rejection %s", err, err, code)
	}
}

func (f *loopProposeFixture) requireApproval() {
	f.decision = action.PolicyDecision{
		Disposition: action.DispositionRequireApproval, Reason: "deploys need review",
		EligibleApprovers: []models.ApprovalPrincipal{{Type: "role", ID: "release-manager"}}, ApprovalTTL: time.Hour,
	}
}

// succeedLoopCall completes call as its loop executes it: own claim, then success
// without a Run change.
func succeedLoopCall(t *testing.T, store models.KernelStore, call *models.ActionCall, worker string, at time.Time) *models.ActionCall {
	t.Helper()
	ctx := context.Background()
	claimed, err := store.ClaimNextAction(ctx, models.ActionClaim{Scope: call.Scope, WorkerID: worker, Now: at, LeaseDuration: models.LoopActionLease, OwnActionID: call.ID})
	if err != nil || claimed == nil {
		t.Fatalf("own claim = %#v, %v", claimed, err)
	}
	run, err := store.GetAgentRun(ctx, call.Scope, call.RunID)
	if err != nil {
		t.Fatal(err)
	}
	completed := models.CloneActionCall(claimed)
	completed.Status = models.ActionCallStatusSucceeded
	completed.Output = map[string]interface{}{"receipt": "external-42"}
	completed.CompletedAt = &at
	completed.LeaseOwner, completed.LeaseExpiresAt = "", nil
	completed.UpdatedAt = at
	completed.Revision++
	result, err := store.PersistActionExecution(ctx, models.ActionExecutionRecord{
		Call: completed, ExpectedCallRevision: claimed.Revision, ExpectedRunRevision: run.Revision, WorkerID: worker, Now: at,
		Event: &models.ActivityEvent{ID: "succeeded-" + call.ID, Scope: call.Scope, RunID: call.RunID, EventType: "action.succeeded", Summary: "Action succeeded", CreatedAt: at},
	})
	if err != nil {
		t.Fatal(err)
	}
	return result.Call
}

func TestLoopProposeAllowCreatesReadyLoopCallAndLeavesRun(t *testing.T) {
	actiontest.RunLoopStoreScenario(t, func(t *testing.T, store models.KernelStore) {
		f := newLoopProposeFixture(t, store, nil)
		result := f.propose(f.request("call-1"))
		call := result.Call
		if !result.Created || result.Run != nil || result.Approval != nil || result.BudgetExhausted || call.Status != models.ActionCallStatusReady ||
			call.Origin != models.ActionOriginLoop || call.Execution != models.ActionExecutionLoop || call.TurnID != "step-1" || call.OriginRef != "" ||
			call.IdempotencyKey != "loop:step-1:call-1" || call.BindingID != "release-binding" {
			t.Fatalf("allowed loop proposal = %#v", result)
		}
		if result.Event.EventType != "action.proposed" || result.Event.TurnID != "step-1" || result.Event.Summary != "Deploy the release to staging" ||
			result.Event.Payload["origin"] != "loop" || result.Event.Payload["execution"] != "loop" {
			t.Fatalf("proposal event = %#v", result.Event)
		}
		actiontest.AssertRunUntouched(t, store, f.run)
		// Only the loop runs its calls: the pool never takes it while the Run lives.
		if claimed, err := store.ClaimNextAction(f.ctx, models.ActionClaim{Scope: f.scope, WorkerID: "pool", Now: f.now.Add(time.Minute), LeaseDuration: time.Minute}); err != nil || claimed != nil {
			t.Fatalf("pool claimed a live loop call: %#v, %v", claimed, err)
		}
	})
}

func TestLoopProposeDenyLeavesRunRunning(t *testing.T) {
	actiontest.RunLoopStoreScenario(t, func(t *testing.T, store models.KernelStore) {
		f := newLoopProposeFixture(t, store, nil)
		f.decision = action.PolicyDecision{Disposition: action.DispositionDeny, Reason: "production freeze"}
		result := f.propose(f.request("call-1"))
		if result.Call.Status != models.ActionCallStatusDenied || result.Call.Error != "production freeze" || result.Call.CompletedAt == nil ||
			result.Approval != nil || result.Run != nil || result.Event.EventType != "action.denied" || result.Event.Payload["policyReason"] != "production freeze" {
			t.Fatalf("denied loop proposal = %#v", result)
		}
		actiontest.AssertRunUntouched(t, store, f.run)
	})
}

func TestLoopProposeApprovalCreatesPendingApprovalWithoutRunChange(t *testing.T) {
	actiontest.RunLoopStoreScenario(t, func(t *testing.T, store models.KernelStore) {
		f := newLoopProposeFixture(t, store, nil)
		f.requireApproval()
		result := f.propose(f.request("call-1"))
		if result.Call.Status != models.ActionCallStatusWaitingApproval || result.Approval == nil || result.Call.ApprovalID != result.Approval.ID ||
			result.Approval.Status != models.ApprovalStatusPending || result.Approval.Summary != "Deploy the release to staging" || result.Run != nil ||
			result.Event.EventType != "action.approval_requested" {
			t.Fatalf("approval loop proposal = %#v", result)
		}
		approval, err := store.GetApproval(f.ctx, f.scope, result.Approval.ID)
		if err != nil || approval.Status != models.ApprovalStatusPending || approval.ActionCallID != result.Call.ID {
			t.Fatalf("stored approval = %#v, %v", approval, err)
		}
		actiontest.AssertRunUntouched(t, store, f.run)
	})
}

func TestLoopProposeApprovalWithoutSummaryIsRejected(t *testing.T) {
	f := newLoopProposeFixture(t, kerneltest.NewStore(t), nil)
	f.requireApproval()
	req := f.request("call-1")
	req.Summary = "   "
	_, err := f.coordinator.Propose(f.ctx, req)
	f.requireRejection(err, action.ProposalRejectionReviewSummaryRequired)
	if err.Error() != action.ProposalRejectionReviewSummaryRequiredMessage {
		t.Fatalf("rejection text = %q", err.Error())
	}
	if calls := f.calls(); len(calls) != 0 {
		t.Fatalf("rejected proposal was recorded: %#v", calls)
	}
	// An allowed call needs no summary; activity keeps its audit fallback.
	f.decision = action.PolicyDecision{Disposition: action.DispositionAllow}
	result := f.propose(req)
	if result.Call.Status != models.ActionCallStatusReady || result.Event.Summary != "Proposed release.deploy" {
		t.Fatalf("allowed call without summary = %#v", result)
	}
}

func TestLoopProposeBudgetExhaustedDenies(t *testing.T) {
	actiontest.RunLoopStoreScenario(t, func(t *testing.T, store models.KernelStore) {
		f := newLoopProposeFixture(t, store, func(req *models.CreateAgentRunRequest) {
			req.Budget = &models.BudgetPolicy{MaxActions: 1}
		})
		first := f.propose(f.request("call-1"))
		if first.Call.Status != models.ActionCallStatusReady || first.BudgetExhausted || first.Run == nil || first.Run.Revision != f.run.Revision+1 ||
			first.Run.Status != models.AgentRunStatusRunning || first.Run.LeaseOwner != loopProposeWorker {
			t.Fatalf("first proposal = %#v", first)
		}
		if _, ok := first.Run.BudgetReservations[agentrun.ActionBudgetReservationID(first.Call.ID)]; !ok {
			t.Fatalf("budget was not reserved: %#v", first.Run.BudgetReservations)
		}
		reserved, err := store.GetAgentRun(f.ctx, f.scope, f.run.ID)
		if err != nil || reserved.Revision != f.run.Revision+1 {
			t.Fatalf("reserved Run = %#v, %v", reserved, err)
		}
		second := f.propose(f.request("call-2"))
		if !second.BudgetExhausted || second.Call.Status != models.ActionCallStatusDenied || second.Call.Error != "run action budget is exhausted" ||
			second.Event.EventType != "budget.exhausted" || second.Run != nil {
			t.Fatalf("exhausted proposal = %#v", second)
		}
		replayed := f.propose(f.request("call-2"))
		if replayed.Created || !replayed.BudgetExhausted || replayed.Call.ID != second.Call.ID {
			t.Fatalf("replayed exhausted proposal = %#v", replayed)
		}
		actiontest.AssertRunUntouched(t, store, reserved)
	})
}

type failingProposalValidator struct{ err error }

func (v failingProposalValidator) ValidateActionProposal(_ context.Context, input agentrun.ActionProposalValidationInput) (map[string]interface{}, error) {
	if input.History == nil {
		return nil, errors.New("validator got no Run action history")
	}
	if input.Arguments["environment"] == "blocked" {
		return nil, v.err
	}
	return nil, nil
}

func TestLoopProposeValidationErrorsAreRejections(t *testing.T) {
	validatorErr := errors.New("the environment is not admitted for this Run")
	f := newLoopProposeFixture(t, kerneltest.NewStore(t), nil, failingProposalValidator{err: validatorErr})

	missing := f.request("missing")
	missing.Action = "rollback"
	_, err := f.coordinator.Propose(f.ctx, missing)
	f.requireRejection(err, action.ProposalRejectionCapabilityUnavailable)

	invalid := f.request("invalid")
	invalid.Arguments = map[string]interface{}{"environment": 42}
	_, err = f.coordinator.Propose(f.ctx, invalid)
	f.requireRejection(err, action.ProposalRejectionToolArgumentsInvalid)

	blocked := f.request("blocked")
	blocked.Arguments = map[string]interface{}{"environment": "blocked"}
	_, err = f.coordinator.Propose(f.ctx, blocked)
	f.requireRejection(err, action.ProposalRejectionNotAdmitted)
	if err.Error() != validatorErr.Error() || !errors.Is(err, validatorErr) {
		t.Fatalf("validator rejection = %v", err)
	}
	if calls := f.calls(); len(calls) != 0 || f.evaluations != 0 {
		t.Fatalf("rejected proposals reached policy or the store: calls=%#v evaluations=%d", calls, f.evaluations)
	}
	actiontest.AssertRunUntouched(t, f.store, f.run)
}

func TestLoopProposeRefusesActionAwaitingItsCredential(t *testing.T) {
	f := newLoopProposeFixture(t, kerneltest.NewStore(t), nil)
	if err := f.catalog.Bind(f.ctx, &skill.Binding{
		ID: "release-binding", Scope: skill.ScopeReference{Kind: f.scope.Kind, ID: f.scope.ID}, DeploymentID: "release-agent",
		SkillID: "release", SkillVersion: "1.0.0", AllowedActions: []string{"deploy"}, MaximumRisk: skill.RiskLevelProduction, Revision: 2,
	}); err != nil {
		t.Fatal(err)
	}
	_, err := f.coordinator.Propose(f.ctx, f.request("awaiting"))
	f.requireRejection(err, action.ProposalRejectionCapabilityUnavailable)
	if !strings.Contains(err.Error(), "api-token credential (token)") || !strings.Contains(err.Error(), "request_setup") {
		t.Fatalf("rejection = %v", err)
	}
	if calls := f.calls(); len(calls) != 0 || f.evaluations != 0 {
		t.Fatalf("a proposal awaiting its credential reached policy or the store: calls=%#v evaluations=%d", calls, f.evaluations)
	}
}

func TestLoopProposeCrossRunExternalReceiptSuppressesWithoutRunChange(t *testing.T) {
	actiontest.RunLoopStoreScenario(t, func(t *testing.T, store models.KernelStore) {
		f := newLoopProposeFixture(t, store, nil)
		identity := &activity.ExternalOperationIdentity{Resource: "https://Forum.Example/topics/42?b=2&a=1#reply", Operation: "comment:create"}
		first := f.request("comment")
		first.IdempotencyKey = "routine:comment-42"
		first.ExternalOperation = identity
		proposed := f.propose(first)
		succeedLoopCall(t, store, proposed.Call, loopProposeWorker, f.now.Add(2*time.Second))

		secondRun := claimLoopProposeRun(t, store, f.scope, f.now.Add(3*time.Second), "loop-worker-2", nil)
		second := f.request("comment")
		second.RunID, second.WorkerID = secondRun.ID, "loop-worker-2"
		second.IdempotencyKey = "routine:comment-42"
		second.ExternalOperation = &activity.ExternalOperationIdentity{Resource: "https://forum.example/topics/42?a=1&b=2", Operation: "COMMENT:CREATE"}
		suppressed := f.propose(second)
		call := suppressed.Call
		if call.Status != models.ActionCallStatusSucceeded || call.DuplicateOfActionCallID != proposed.Call.ID || call.Origin != models.ActionOriginLoop ||
			call.Execution != models.ActionExecutionLoop || call.TurnID != "step-1" || call.Output["duplicateSuppressed"] != true ||
			call.Output["priorActionCallId"] != proposed.Call.ID || call.Output["priorRunId"] != f.run.ID || suppressed.Run != nil ||
			suppressed.Approval != nil || suppressed.Event.EventType != "action.duplicate_suppressed" || suppressed.Event.Payload["origin"] != "loop" {
			t.Fatalf("suppressed proposal = %#v", suppressed)
		}
		if f.evaluations != 1 {
			t.Fatalf("policy evaluations = %d, the duplicate is suppressed before policy", f.evaluations)
		}
		actiontest.AssertRunUntouched(t, store, secondRun)
		receipt, err := store.GetActionCallByExternalOperation(f.ctx, f.scope, proposed.Call.ExternalOperationDigest)
		if err != nil || receipt.ID != proposed.Call.ID {
			t.Fatalf("authoritative receipt = %#v, %v", receipt, err)
		}
		replay := f.propose(second)
		if replay.Created || replay.Call.ID != call.ID {
			t.Fatalf("replayed suppression = %#v", replay)
		}
	})
}

func TestLoopProposeInFlightExternalOperationConflicts(t *testing.T) {
	actiontest.RunLoopStoreScenario(t, func(t *testing.T, store models.KernelStore) {
		f := newLoopProposeFixture(t, store, nil)
		identity := &activity.ExternalOperationIdentity{Resource: "https://forum.example/topics/42", Operation: "comment:create"}
		first := f.request("comment")
		first.IdempotencyKey = "routine:comment-42"
		first.ExternalOperation = identity
		proposed := f.propose(first)

		secondRun := claimLoopProposeRun(t, store, f.scope, f.now.Add(time.Second), "loop-worker-2", nil)
		second := first
		second.RunID, second.WorkerID = secondRun.ID, "loop-worker-2"
		_, err := f.coordinator.Propose(f.ctx, second)
		var conflict *models.ExternalOperationConflictError
		if !errors.As(err, &conflict) || conflict.Prior == nil || conflict.Prior.ID != proposed.Call.ID {
			t.Fatalf("in-flight conflict = %v", err)
		}
		calls, err := store.ListActionCalls(f.ctx, models.ActionFilter{Scope: f.scope, RunID: secondRun.ID})
		if err != nil || len(calls) != 0 {
			t.Fatalf("conflicting proposal was recorded: %#v, %v", calls, err)
		}
		actiontest.AssertRunUntouched(t, store, secondRun)
	})
}

func TestLoopProposeReplayWithSameKeyReturnsSameCall(t *testing.T) {
	actiontest.RunLoopStoreScenario(t, func(t *testing.T, store models.KernelStore) {
		f := newLoopProposeFixture(t, store, nil)
		req := f.request("call-1")
		req.ExternalOperation = &activity.ExternalOperationIdentity{Resource: "https://forum.example/topics/42", Operation: "comment:create"}
		first := f.propose(req)
		replay := f.propose(req)
		if replay.Created || replay.Call.ID != first.Call.ID || replay.Call.Status != models.ActionCallStatusReady {
			t.Fatalf("replay of a ready call = %#v", replay)
		}
		succeedLoopCall(t, store, first.Call, loopProposeWorker, f.now.Add(2*time.Second))
		done := f.propose(req)
		if done.Created || done.Call.ID != first.Call.ID || done.Call.Status != models.ActionCallStatusSucceeded || done.Call.DuplicateOfActionCallID != "" {
			t.Fatalf("replay of a succeeded call = %#v", done)
		}
		changed := req
		changed.Arguments = map[string]interface{}{"environment": "production"}
		if _, err := f.coordinator.Propose(f.ctx, changed); !errors.Is(err, models.ErrIdempotencyConflict) {
			t.Fatalf("changed replay error = %v", err)
		}
		if calls := f.calls(); len(calls) != 1 {
			t.Fatalf("replays recorded more calls: %#v", calls)
		}
	})
}

func TestLoopProposeRequiresLiveLeaseOfRunningRun(t *testing.T) {
	f := newLoopProposeFixture(t, kerneltest.NewStore(t), nil)
	foreign := f.request("foreign")
	foreign.WorkerID = "other-worker"
	if _, err := f.coordinator.Propose(f.ctx, foreign); !errors.Is(err, models.ErrLeaseLost) {
		t.Fatalf("foreign worker error = %v", err)
	}
	expired := f.request("expired")
	f.clock = func() time.Time { return f.now.Add(2 * time.Hour) }
	if _, err := f.coordinator.Propose(f.ctx, expired); !errors.Is(err, models.ErrLeaseLost) {
		t.Fatalf("expired lease error = %v", err)
	}
	for name, mutate := range map[string]func(*action.ProposeActionRequest){
		"no origin":      func(req *action.ProposeActionRequest) { req.Origin, req.Execution = "", "" },
		"host execution": func(req *action.ProposeActionRequest) { req.Execution = models.ActionExecutionHost },
		"no step":        func(req *action.ProposeActionRequest) { req.TurnID = "" },
		"origin ref":     func(req *action.ProposeActionRequest) { req.OriginRef = "command-1" },
	} {
		req := f.request("shape")
		mutate(&req)
		var rejection *action.ProposalRejection
		if _, err := f.coordinator.Propose(f.ctx, req); err == nil || errors.As(err, &rejection) {
			t.Fatalf("%s: error = %v", name, err)
		}
	}
	if calls := f.calls(); len(calls) != 0 {
		t.Fatalf("refused proposals were recorded: %#v", calls)
	}
}

func TestLoopProposeValidatorsReadRunActionHistory(t *testing.T) {
	store := kerneltest.NewStore(t)
	var seen []*models.ActionCall
	f := newLoopProposeFixture(t, store, nil, actiontest.ProposalValidatorFunc(func(ctx context.Context, input agentrun.ActionProposalValidationInput) (map[string]interface{}, error) {
		calls, err := input.History.Calls(ctx)
		seen = calls
		return nil, err
	}))
	first := f.propose(f.request("call-1"))
	succeedLoopCall(t, store, first.Call, loopProposeWorker, f.now.Add(2*time.Second))
	storetest.SeedActionCall(t, store, &models.ActionCall{
		ID: "vm-call", Scope: f.scope, RunID: f.run.ID, TurnID: "step-1", DeploymentID: "release-agent", SkillID: "release", SkillVersion: "1.0.0", Action: "deploy",
		Origin: models.ActionOriginVM, Status: models.ActionCallStatusSucceeded, MaxAttempts: 1, AvailableAt: f.now, Revision: 1, CreatedAt: f.now, UpdatedAt: f.now,
	})
	f.propose(f.request("call-2"))
	if len(seen) != 1 || seen[0].ID != first.Call.ID || seen[0].Status != models.ActionCallStatusSucceeded {
		t.Fatalf("history = %#v", seen)
	}
}

func TestRunActionHistoryListsTerminalNonVMCallsNewestFirst(t *testing.T) {
	store := kerneltest.NewStore(t)
	scope := models.Scope{Kind: "tenant", ID: "one"}
	base := time.Date(2026, 11, 7, 10, 0, 0, 0, time.UTC)
	add := func(id, runID string, origin models.ActionOrigin, status models.ActionCallStatus, completed time.Duration) {
		call := &models.ActionCall{ID: id, Scope: scope, RunID: runID, TurnID: "step-1", Origin: origin, Status: status, CreatedAt: base, UpdatedAt: base}
		if completed > 0 {
			at := base.Add(completed)
			call.CompletedAt = &at
		}
		storetest.SeedActionCall(t, store, call)
	}
	add("old", "run", models.ActionOriginLoop, models.ActionCallStatusSucceeded, time.Minute)
	add("new", "run", models.ActionOriginLoop, models.ActionCallStatusFailed, 3*time.Minute)
	add("refused", "run", models.ActionOriginLoop, models.ActionCallStatusRefused, 2*time.Minute)
	add("denied", "run", models.ActionOriginLoop, models.ActionCallStatusDenied, 90*time.Second)
	add("ready", "run", models.ActionOriginLoop, models.ActionCallStatusReady, 0)
	add("waiting", "run", models.ActionOriginLoop, models.ActionCallStatusWaitingApproval, 0)
	add("vm", "run", models.ActionOriginVM, models.ActionCallStatusSucceeded, 4*time.Minute)
	add("other-run", "other", models.ActionOriginLoop, models.ActionCallStatusSucceeded, 5*time.Minute)
	history := agentrun.NewRunActionHistory(store, scope, "run")
	calls, err := history.Calls(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, len(calls))
	for _, call := range calls {
		ids = append(ids, call.ID)
	}
	if strings.Join(ids, ",") != "new,refused,denied,old" {
		t.Fatalf("history = %v", ids)
	}
	// One read per Propose: later rows are not seen, and callers get copies.
	add("later", "run", models.ActionOriginLoop, models.ActionCallStatusSucceeded, 6*time.Minute)
	calls[0].Status = models.ActionCallStatusCanceled
	again, err := history.Calls(context.Background())
	if err != nil || len(again) != 4 || again[0].ID != "new" || again[0].Status != models.ActionCallStatusFailed {
		t.Fatalf("memoized history = %#v, %v", again, err)
	}
}

// Stores cap one page at 500 and default to 100, oldest first; the history
// pages until a short page so a long Run's newest calls are kept.
func TestRunActionHistoryPagesPastStorePageLimits(t *testing.T) {
	store := kerneltest.NewStore(t)
	scope := models.Scope{Kind: "tenant", ID: "one"}
	base := time.Date(2026, 11, 7, 10, 0, 0, 0, time.UTC)
	const total = 1020
	for i := 0; i < total; i++ {
		created := base.Add(time.Duration(i) * time.Second)
		completed := created.Add(time.Millisecond)
		id := fmt.Sprintf("call-%04d", i)
		storetest.SeedActionCall(t, store, &models.ActionCall{
			ID: id, Scope: scope, RunID: "run", TurnID: "step-1", Origin: models.ActionOriginLoop,
			Status: models.ActionCallStatusSucceeded, CreatedAt: created, UpdatedAt: completed, CompletedAt: &completed,
		})
	}
	calls, err := agentrun.NewRunActionHistory(store, scope, "run").Calls(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != total || calls[0].ID != "call-1019" || calls[total-1].ID != "call-0000" {
		t.Fatalf("history has %d calls, first %q", len(calls), calls[0].ID)
	}
}

func TestNestedProposeHasNoCheckpointGuards(t *testing.T) {
	ctx := context.Background()
	store := kerneltest.NewStore(t)
	f := newNestedActionFixture(t, store)
	current, err := store.GetAgentRun(ctx, f.scope, f.run.ID)
	if err != nil {
		t.Fatal(err)
	}
	updated := models.CloneAgentRun(current)
	updated.Checkpoint = map[string]interface{}{
		"failure":    map[string]interface{}{"kind": "execution", "message": "failed"},
		"correction": map[string]interface{}{"sourceAccessChallenge": true},
	}
	updated.Revision++
	event := &models.ActivityEvent{ID: "old-checkpoint", Scope: f.scope, RunID: f.run.ID, EventType: "run.status_changed", Severity: models.ActivitySeverityInfo,
		Actor: models.ActivityActor{Type: "worker", ID: "agent-worker"}, Summary: "Arbitrary checkpoint keys", Visibility: models.ActivityVisibilityScope, CreatedAt: f.now}
	if _, err := store.UpdateAgentRunWithEvent(ctx, updated, current.Revision, event, nil); err != nil {
		t.Fatal(err)
	}
	result, err := f.coordinator.ProposeNested(ctx, f.request("repo.read_file", "bridge-guards"))
	if err != nil || !result.Created || result.Call.Status != models.ActionCallStatusReady || result.Call.Origin != models.ActionOriginVM {
		t.Fatalf("nested proposal with old checkpoint keys = %#v, %v", result, err)
	}
}

func TestLoopProposePersonCredentialApproverIsActingUser(t *testing.T) {
	store := kerneltest.NewStore(t)
	now := time.Now().UTC()
	catalog, scope := actiontest.PersonCatalog(t)
	run := actiontest.ClaimedPersonChatRun(t, store, scope, now, actiontest.ActingUser)
	coordinator := action.NewCoordinator(store, store, catalog, action.PolicyEvaluatorFunc(func(context.Context, action.PolicyInput) (action.PolicyDecision, error) {
		return action.PolicyDecision{Disposition: action.DispositionRequireApproval, EligibleApprovers: []models.ApprovalPrincipal{{Type: "role", ID: "operator"}, {Type: "user", ID: "9"}}, ApprovalTTL: time.Hour}, nil
	}), nil, models.WithClock(func() time.Time { return now }))
	proposal, err := coordinator.Propose(context.Background(), actiontest.LoopProposeRequest(action.ProposeActionRequest{
		Scope: scope, RunID: run.ID, WorkerID: "agent-worker", DeploymentID: "release-agent",
		SkillID: "mail", SkillVersion: "1.0.0", Action: "send", Arguments: map[string]interface{}{"to": "ada@example.com"},
		Summary: "Send the weekly update to Ada",
	}, "send-1"))
	if err != nil {
		t.Fatal(err)
	}
	if proposal.Approval == nil || len(proposal.Approval.EligibleApprovers) != 1 || proposal.Approval.EligibleApprovers[0] != (models.ApprovalPrincipal{Type: "user", ID: actiontest.ActingUser}) {
		t.Fatalf("approval = %#v", proposal.Approval)
	}
	actiontest.AssertRunUntouched(t, store, run)
}

// A new loop call carries the action its proposal resolved, for the inline
// execution that follows; a replay of the same tool call does not.
func TestLoopProposeHandsTheResolvedActionToItsExecution(t *testing.T) {
	actiontest.RunLoopStoreScenario(t, func(t *testing.T, store models.KernelStore) {
		f := newLoopProposeFixture(t, store, nil)
		created := f.propose(f.request("call-1"))
		if created.Bound == nil || created.Bound.Binding.ID != created.Call.BindingID || created.Bound.Binding.Revision != created.Call.BindingRevision ||
			created.Bound.Action.Name != created.Call.Action || created.Bound.Definition.ID != created.Call.SkillID {
			t.Fatalf("proposed bound = %#v for call %#v", created.Bound, created.Call)
		}
		replayed := f.propose(f.request("call-1"))
		if replayed.Created || replayed.Bound != nil {
			t.Fatalf("replayed proposal = created %v, bound %#v", replayed.Created, replayed.Bound)
		}
	})
}
