package openseal

import (
	"context"
	"errors"
	"testing"

	"github.com/axiom-studio/openseal/pkg/skill"
)

func TestSharedAgentEngineInstallsAndExports(t *testing.T) {
	ctx := context.Background()
	scope := Scope{Kind: "tenant", ID: "one"}
	engine, err := New(WithAgentManagementActions(), WithAgentBuilderHost(agentBuilderEngineHost{}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { engine.Close() })
	if err := engine.RegisterSkill(ctx, &skill.Definition{
		ID: "acme.search", Version: "1.0.0", Name: "Search", Description: "Search the web",
		Transport: skill.TransportReference{Kind: "kernel", Endpoint: "kernel://search"},
		Actions: map[string]skill.Action{"search": {
			Name: "search", Description: "Search", Risk: skill.RiskLevelRead, SideEffect: skill.SideEffectRead,
			Idempotency: skill.IdempotencySupported, Retry: skill.ActionRetryPolicy{MaxAttempts: 1},
			InputSchema: map[string]interface{}{"type": "object"}, OutputSchema: map[string]interface{}{"type": "object"},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	home := seedSpace(t, engine, scope, "person-2")
	request := SharedAgentInstallRequest{
		Scope: scope, ActingUserID: "person-2", IdempotencyKey: "adoption-1",
		Source:  SharedAgentSource{ShareID: "sa1", Version: 1},
		Profile: SharedAgentProfile{DisplayName: "Scout", Purpose: "Find things.", SystemPrompt: "Find things on the web."},
		SpaceID: home.ID, ExpectedMaximumRisk: skill.RiskLevelRead,
		Grants:        []SharedAgentSkill{{SkillID: "acme.search", AllowedActions: []string{"search"}}},
		SkillVersions: map[string]string{"acme.search": "1.0.0"},
	}
	plan, err := engine.PlanSharedAgentInstall(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	installed, err := engine.InstallSharedAgent(ctx, plan)
	if err != nil || installed.ConversationID == "" || len(installed.Bindings) != 1 {
		t.Fatalf("installed = %#v, %v", installed, err)
	}
	reference := skill.ScopeReference{Kind: scope.Kind, ID: scope.ID}
	if _, err := engine.ExportSharedAgent(ctx, reference, installed.AgentID); err != nil {
		t.Fatalf("export of the copy = %v", err)
	}
	if err := engine.RetireSharedAgentInstall(ctx, reference, installed.AgentID, "person-2"); err != nil {
		t.Fatal(err)
	}

	bare, err := New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { bare.Close() })
	if _, err := bare.ExportSharedAgent(ctx, reference, "any"); !errors.Is(err, errSharedAgentsUnavailable) {
		t.Fatalf("export without the builder actions = %v", err)
	}
}
