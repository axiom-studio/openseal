package action_test

import (
	"context"
	"testing"
	"time"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/action"
	"github.com/axiom-studio/openseal/pkg/runtime/action/actiontest"
	"github.com/axiom-studio/openseal/pkg/runtime/kerneltest"
	"github.com/axiom-studio/openseal/pkg/skill"
)

// upgradingCatalog upgrades the binding right after each Resolve, as an
// upgrade committed between a memoized Resolve and the proposal's record.
type upgradingCatalog struct {
	*skill.Catalog
	upgrade func()
}

func (c upgradingCatalog) Resolve(ctx context.Context, scope skill.ScopeReference, deploymentID, skillID, version, actionName string, selected ...skill.BindingReference) (*skill.BoundAction, error) {
	bound, err := c.Catalog.Resolve(ctx, scope, deploymentID, skillID, version, actionName, selected...)
	c.upgrade()
	return bound, err
}

// A binding that changed after Resolve is refused by the record's fence, and
// the model gets the same capability refusal a fresh Resolve gives.
func TestLoopProposeRefusesBindingChangedBeforeItsRecord(t *testing.T) {
	ctx := context.Background()
	store := kerneltest.NewStore(t)
	scope := models.Scope{Kind: "tenant", ID: "one"}
	now := time.Now().UTC().Truncate(time.Millisecond)
	run := actiontest.ClaimedOwnedRun(t, store, scope, now, loopProposeWorker, models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "release-agent"})
	catalog := skill.NewCatalogWithStore(store)
	if err := catalog.Register(ctx, &skill.Definition{
		ID: "release", Version: "1.0.0", Name: "Release", Transport: skill.TransportReference{Kind: "http", Endpoint: "https://release.invalid"},
		Actions: map[string]skill.Action{"status": {
			Name: "status", Description: "Read release status", SideEffect: skill.SideEffectRead, Risk: skill.RiskLevelRead,
			InputSchema: map[string]interface{}{"type": "object", "additionalProperties": false},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	binding := &skill.Binding{
		ID: "release-binding", Scope: skill.ScopeReference{Kind: scope.Kind, ID: scope.ID}, DeploymentID: "release-agent",
		SkillID: "release", SkillVersion: "1.0.0", AllowedActions: []string{"status"}, MaximumRisk: skill.RiskLevelRead, Revision: 1,
	}
	if err := catalog.Bind(ctx, binding); err != nil {
		t.Fatal(err)
	}
	upgraded := false
	coordinator := action.NewCoordinator(store, store, upgradingCatalog{Catalog: catalog, upgrade: func() {
		if upgraded {
			return
		}
		upgraded = true
		next := *binding
		next.Revision = 2
		if err := catalog.Bind(ctx, &next); err != nil {
			t.Fatal(err)
		}
	}}, action.PolicyEvaluatorFunc(func(context.Context, action.PolicyInput) (action.PolicyDecision, error) {
		return action.PolicyDecision{Disposition: action.DispositionAllow}, nil
	}), nil, models.WithClock(func() time.Time { return now.Add(time.Second) }))
	_, err := coordinator.Propose(ctx, actiontest.LoopProposeRequest(action.ProposeActionRequest{
		Scope: scope, RunID: run.ID, WorkerID: loopProposeWorker, DeploymentID: "release-agent",
		BindingID: binding.ID, BindingRevision: 1, SkillID: "release", SkillVersion: "1.0.0", Action: "status",
		Arguments: map[string]interface{}{}, Summary: "Read the release status",
	}, "call-1"))
	f := &loopProposeFixture{t: t}
	f.requireRejection(err, action.ProposalRejectionCapabilityUnavailable)
	if !upgraded {
		t.Fatal("the binding was never upgraded")
	}
}
