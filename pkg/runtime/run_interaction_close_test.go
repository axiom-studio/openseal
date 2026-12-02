package runtime

import (
	"context"
	"testing"
	"time"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
	"github.com/axiom-studio/openseal/pkg/runtime/portfolio"
	"github.com/axiom-studio/openseal/pkg/runtime/skillbinding"
	"github.com/axiom-studio/openseal/pkg/runtime/skillbinding/skillbindingtest"
	"github.com/axiom-studio/openseal/pkg/runtime/store/sqlite"
)

// interactionCallsStore adds recorded interaction calls to a store's listing.
type interactionCallsStore struct {
	*sqlite.Store
	calls []*models.ActionCall
}

func (s interactionCallsStore) ListActionCalls(ctx context.Context, filter models.ActionFilter) ([]*models.ActionCall, error) {
	calls, err := s.Store.ListActionCalls(ctx, filter)
	if err != nil {
		return nil, err
	}
	for _, call := range s.calls {
		if call.Scope == filter.Scope && call.RunID == filter.RunID {
			calls = append(calls, call)
		}
	}
	return calls, nil
}

func interactionCall(scope models.Scope, runID, id, action, key, requestID string) *models.ActionCall {
	return &models.ActionCall{ID: id, Scope: scope, RunID: runID, DeploymentID: "agent", SkillID: models.SkillManagementSkillID, SkillVersion: skillbinding.SkillManagementSkillVersion,
		Action: action, Status: models.ActionCallStatusSucceeded, Output: map[string]interface{}{key: map[string]interface{}{"id": requestID}}}
}

// Dev run e655b041 was canceled while its card was still pending, and the
// card stayed in the chat. Canceling a Run closes the in-chat requests it
// left open.
func TestCanceledRunDismissesItsOpenInteractionRequests(t *testing.T) {
	ctx, store, catalog, _, scope := skillbindingtest.InteractionDispatchFixture(t)
	f, _ := proposeInteractionCall(t, ctx, store, catalog, scope, agentrun.SkillActionRequestSetup, map[string]interface{}{
		"kind": "configure", "skillId": "skill-x", "skillVersion": "latest", "reason": "Connect X"})
	run := f.Run
	// The loop parks the Run on the card at step end.
	f.Park(models.AgentRunStatusWaitingForEvent, &models.WakeCondition{Type: skillbinding.ConnectAppWakeType, Reference: "setup-1"})
	parked := f.Current()
	setup := &models.SkillSetupRequest{ID: "setup-1", Scope: scope, Owner: models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "agent"}, DeploymentID: "agent", AgentID: "agent", ConversationID: "chat", TriggerMessageID: "message", RunID: run.ID,
		ActionCallID: "setup-call", Kind: "configure", SkillID: "skill-x", SkillVersion: "1.0.0", SkillName: "X", Reason: "Connect X",
		Status: "pending", Revision: 1, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}
	if err := store.SaveSkillSetupRequest(ctx, setup, 0); err != nil {
		t.Fatal(err)
	}
	commands := agentrun.NewRunCommandService(interactionCallsStore{store, []*models.ActionCall{interactionCall(scope, run.ID, "setup-call", agentrun.SkillActionRequestSetup, "setupRequest", "setup-1")}})
	canceled, err := commands.CommandAgentRun(ctx, agentrun.CommandRequest{Scope: scope, RunID: run.ID, ExpectedRevision: parked.Revision,
		Kind: agentrun.CommandCancel, Actor: models.ActivityActor{Type: "user", ID: "user-1"}})
	if err != nil || canceled.Run.Status != models.AgentRunStatusCanceled {
		t.Fatalf("cancel: %#v %v", canceled, err)
	}
	closed, err := store.GetSkillSetupRequest(ctx, scope, "setup-1")
	if err != nil || closed.Status != "dismissed" || closed.ResolvedBy != agentrun.TerminalRunInteractionCloser {
		t.Fatalf("setup request after cancel: %#v %v", closed, err)
	}
	// Reconciling the terminal Run again is a no-op.
	if err := commands.CascadeTerminalRun(ctx, canceled.Run); err != nil {
		t.Fatal(err)
	}
}

// A completed foreground reply may leave a Skill setup form for the user to
// finish later.
func TestFinishedRunKeepsSetupForms(t *testing.T) {
	for _, status := range []models.AgentRunStatus{models.AgentRunStatusCompleted, models.AgentRunStatusFailed} {
		t.Run(string(status), func(t *testing.T) { testFinishedRunKeepsSetupForms(t, status) })
	}
}

// A Run that failed after its setup form went up leaves the form open too.
func testFinishedRunKeepsSetupForms(t *testing.T, status models.AgentRunStatus) {
	ctx, store, _, _, scope := skillbindingtest.InteractionDispatchFixture(t)
	now := time.Now().UTC()
	created, err := portfolio.NewService(store).CreateAgentRun(ctx, models.CreateAgentRunRequest{Scope: scope, Kind: models.RunKindConversation, Owner: models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "agent"},
		AssignedAgentID: "agent", Goal: "Reply in the chat", Source: models.RunSourceChat})
	if err != nil {
		t.Fatal(err)
	}
	run := models.CloneAgentRun(created)
	run.Status = status
	run.Revision++
	if _, err := store.UpdateAgentRunWithEvent(ctx, run, created.Revision, &models.ActivityEvent{
		ID: "run-finished", Scope: scope, EventType: "run.updated", Severity: models.ActivitySeverityInfo, AgentID: "agent", RunID: run.ID,
		Actor: models.ActivityActor{Type: "worker", ID: "worker"}, Summary: "Run finished", Visibility: models.ActivityVisibilityScope, CreatedAt: now,
	}, nil); err != nil {
		t.Fatal(err)
	}
	setup := &models.SkillSetupRequest{ID: "setup-2", Scope: scope, Owner: models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "agent"}, DeploymentID: "agent", AgentID: "agent", ConversationID: "chat", TriggerMessageID: "message", RunID: run.ID,
		ActionCallID: "c2", Kind: "configure", SkillID: "skill-x", SkillVersion: "1.0.0", SkillName: "X", Reason: "Connect X",
		Status: "pending", Revision: 1, CreatedAt: now, UpdatedAt: now}
	if err := store.SaveSkillSetupRequest(ctx, setup, 0); err != nil {
		t.Fatal(err)
	}
	calls := interactionCallsStore{store, []*models.ActionCall{
		interactionCall(scope, run.ID, "c2", agentrun.SkillActionRequestSetup, "setupRequest", "setup-2")}}
	if err := agentrun.NewRunCommandService(calls).CascadeTerminalRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.GetSkillSetupRequest(ctx, scope, "setup-2"); got.Status != "pending" {
		t.Fatalf("setup request = %#v", got)
	}
}
