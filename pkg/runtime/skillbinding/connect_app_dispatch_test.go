package skillbinding_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/axiom-studio/openseal/pkg/capability"
	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
	"github.com/axiom-studio/openseal/pkg/runtime/skillbinding"
	"github.com/axiom-studio/openseal/pkg/runtime/skillbinding/skillbindingtest"
	"github.com/axiom-studio/openseal/pkg/skill"
)

func TestFindAppsListsCatalogAppsAndWhetherTheyAreConnected(t *testing.T) {
	ctx, store, _, dispatcher, scope, connected := skillbindingtest.ConnectAppFixture(t)
	run := skillbindingtest.ClaimedSkillActionRun(t, ctx, store, scope, "agent", "worker")
	result, err := dispatcher.FindApps(ctx, agentrun.ActionDispatchInput{Arguments: map[string]interface{}{"query": "linear", "limit": 8}}, run, models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "agent"})
	if err != nil {
		t.Fatal(err)
	}
	apps := result["apps"].([]interface{})
	first, second := apps[0].(map[string]interface{}), apps[1].(map[string]interface{})
	if len(apps) != 2 || first["app"] != "linear" || first["official"] != true || first["signIn"] != "oauth" || first["connected"] != false || second["signIn"] != "unknown" {
		t.Fatalf("apps: %#v", apps)
	}
	// Every app says what it is and the one action that connects it.
	for _, app := range apps {
		if item := app.(map[string]interface{}); item["type"] != "app" || item["setup"] != agentrun.SkillActionRequestConnection {
			t.Fatalf("app without its type and setup path: %#v", item)
		}
	}
	connected.Store(true)
	result, err = dispatcher.FindApps(ctx, agentrun.ActionDispatchInput{Arguments: map[string]interface{}{"query": "linear"}}, run, models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "agent"})
	if err != nil {
		t.Fatal(err)
	}
	first = result["apps"].([]interface{})[0].(map[string]interface{})
	tools, _ := first["tools"].([]interface{})
	if first["connected"] != true || len(tools) != 1 || tools[0] != "mcp.linear.list_issues" {
		t.Fatalf("connected app: %#v", first)
	}
	if _, err := dispatcher.FindApps(ctx, agentrun.ActionDispatchInput{Arguments: map[string]interface{}{"query": "linear", "limit": 9}}, run, models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "agent"}); err != nil {
		t.Fatalf("an oversized limit is capped by the schema, not an error here: %v", err)
	}
}

func TestFindAppsAlsoListsSkillsTheUserCanSetUp(t *testing.T) {
	ctx, store, _, dispatcher, scope, _ := skillbindingtest.ConnectAppFixture(t)
	var queried skill.DiscoveryRequest
	dispatcher.SetDiscovery(skill.DiscoveryProviderFunc(func(_ context.Context, request skill.DiscoveryRequest) (*skill.DiscoveryPage, error) {
		queried = request
		return &skill.DiscoveryPage{Items: []skill.DiscoveryCandidate{
			{ID: "google-workspace", Version: "1.4.0", SourceIdentity: "axiomstudio/skill-google-workspace", Name: "Google Workspace", Description: "Gmail, Calendar and Drive", Readiness: skill.DiscoveryReadinessNeedsInstallation},
			{ID: "gmail-bound", Version: "1.0.0", Name: "Gmail (bound)", Readiness: skill.DiscoveryReadinessBindable},
			{ID: "gmail-blocked", Version: "1.0.0", Name: "Gmail (blocked)", Readiness: skill.DiscoveryReadinessUnavailable,
				Compatibility: []skill.DiscoveryCompatibility{{Requirement: "network", Compatible: false, Evidence: "egress blocked"}}},
		}}, nil
	}))
	run := skillbindingtest.ClaimedSkillActionRun(t, ctx, store, scope, "agent", "worker")
	result, err := dispatcher.FindApps(ctx, agentrun.ActionDispatchInput{Arguments: map[string]interface{}{"query": "gmail", "limit": 3}}, run, models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "agent"})
	if err != nil {
		t.Fatal(err)
	}
	if queried.Query != "gmail" || queried.Limit != 3 || queried.DeploymentID != "agent" {
		t.Fatalf("discovery request: %#v", queried)
	}
	skills := result["skills"].([]interface{})
	if len(skills) != 2 {
		t.Fatalf("skills: %#v", skills)
	}
	first, second := skills[0].(map[string]interface{}), skills[1].(map[string]interface{})
	if first["skillId"] != "google-workspace" || first["skillVersion"] != "latest" || first["sourceIdentity"] != "axiomstudio/skill-google-workspace" ||
		first["setupKind"] != "install" || first["summary"] != "Gmail, Calendar and Drive" || second["setupKind"] != "configure" {
		t.Fatalf("skills: %#v", skills)
	}
	for _, found := range skills {
		if item := found.(map[string]interface{}); item["type"] != "skill" || item["setup"] != agentrun.SkillActionRequestSetup {
			t.Fatalf("skill without its type and setup path: %#v", item)
		}
	}
}

func TestRequestConnectionByAddressAndRefusals(t *testing.T) {
	ctx, store, _, dispatcher, scope, connected := skillbindingtest.ConnectAppFixture(t)
	run := skillbindingtest.ClaimedSkillActionRun(t, ctx, store, scope, "agent", "worker")
	run.Context = map[string]interface{}{"conversationId": "chat", "triggerMessageId": "message"}
	result, err := dispatcher.RequestConnection(ctx, agentrun.ActionDispatchInput{Call: &models.ActionCall{ID: "custom"}, Arguments: map[string]interface{}{"app": map[string]interface{}{"address": "https://MCP.Example.com/mcp"}}}, run, "agent", models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "agent"}, models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "agent"})
	if err != nil {
		t.Fatal(err)
	}
	created := result["setupRequest"].(map[string]interface{})
	app := created["app"].(map[string]interface{})
	if app["address"] != "https://mcp.example.com/mcp" || app["name"] != "mcp.example.com" || app["signIn"] != "unknown" || created["reason"] == "" {
		t.Fatalf("custom request: %#v", created)
	}
	for name, arguments := range map[string]map[string]interface{}{
		"unknown slug":   {"app": "nope"},
		"path slug":      {"app": "../etc"},
		"http address":   {"app": map[string]interface{}{"address": "http://mcp.example.com"}},
		"query address":  {"app": map[string]interface{}{"address": "https://mcp.example.com/?key=1"}},
		"extra property": {"app": map[string]interface{}{"address": "https://mcp.example.com", "token": "x"}},
	} {
		if _, err := dispatcher.RequestConnection(ctx, agentrun.ActionDispatchInput{Call: &models.ActionCall{ID: "refused"}, Arguments: arguments}, run, "agent", models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "agent"}, models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "agent"}); !isInteractionRefusal(err) {
			t.Errorf("%s: %v", name, err)
		}
	}
	slashed, err := dispatcher.RequestConnection(ctx, agentrun.ActionDispatchInput{Call: &models.ActionCall{ID: "neon"}, Arguments: map[string]interface{}{"app": "neondatabase/mcp-server-neon"}}, run, "agent", models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "agent"}, models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "agent"})
	if err != nil || slashed["setupRequest"].(map[string]interface{})["app"].(map[string]interface{})["catalogSlug"] != "neondatabase/mcp-server-neon" {
		t.Fatalf("slug with a slash: %#v %v", slashed, err)
	}
	// A connection to the same address counts as connected.
	connected.Store(true)
	done, err := dispatcher.RequestConnection(ctx, agentrun.ActionDispatchInput{Call: &models.ActionCall{ID: "linear-address"}, Arguments: map[string]interface{}{"app": "https://mcp.linear.app/mcp"}}, run, "agent", models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "agent"}, models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "agent"})
	if err != nil || done["connected"] == nil {
		t.Fatalf("address of a connected app: %#v %v", done, err)
	}
	// No conversation: the card cannot be shown.
	run.Context = nil
	connected.Store(false)
	if _, err := dispatcher.RequestConnection(ctx, agentrun.ActionDispatchInput{Call: &models.ActionCall{ID: "routine"}, Arguments: map[string]interface{}{"app": "linear"}}, run, "agent", models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "agent"}, models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "agent"}); !isInteractionRefusal(err) {
		t.Fatalf("no conversation: %v", err)
	}
}

func isInteractionRefusal(err error) bool {
	var refusal *skillbinding.InteractionRequestRefusal
	return errors.As(err, &refusal)
}

// An app is only ever connected and a Skill only ever set up: each action
// refuses the other type and names the right one.
func TestAppsAndSkillsCannotTakeEachOthersSetupPath(t *testing.T) {
	ctx, store, _, dispatcher, scope, _ := skillbindingtest.ConnectAppFixture(t)
	dispatcher.SetDiscovery(skill.DiscoveryProviderFunc(func(_ context.Context, request skill.DiscoveryRequest) (*skill.DiscoveryPage, error) {
		return &skill.DiscoveryPage{Items: []skill.DiscoveryCandidate{{ID: "google-workspace", Version: "1.4.0", SourceIdentity: "axiomstudio/skill-google-workspace",
			Name: "Google Workspace", Readiness: skill.DiscoveryReadinessNeedsInstallation}}}, nil
	}))
	run := skillbindingtest.ClaimedSkillActionRun(t, ctx, store, scope, "agent", "worker")
	run.Context = map[string]interface{}{"conversationId": "chat", "triggerMessageId": "message"}
	var refusal *skillbinding.InteractionRequestRefusal

	// The app's slug is not a Skill.
	_, err := dispatcher.RequestSkillSetup(ctx, agentrun.ActionDispatchInput{Call: &models.ActionCall{ID: "setup-app", Scope: scope, RunID: run.ID},
		Arguments: map[string]interface{}{"kind": "install", "skillId": "linear", "skillVersion": "latest", "reason": "Connect Linear"}}, run, "agent", models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "agent"}, models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "agent"})
	if !errors.As(err, &refusal) || !strings.Contains(refusal.Error(), "request_connection") || !strings.Contains(refusal.Error(), "mcp-server") {
		t.Fatalf("request_setup for an app = %v", err)
	}
	// The Skill's id is not an app.
	_, err = dispatcher.RequestConnection(ctx, agentrun.ActionDispatchInput{Call: &models.ActionCall{ID: "connect-skill"}, Arguments: map[string]interface{}{"app": "google-workspace"}}, run, "agent", models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "agent"}, models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "agent"})
	if !errors.As(err, &refusal) || !strings.Contains(refusal.Error(), "request_setup") {
		t.Fatalf("request_connection for a Skill = %v", err)
	}
	if requests, _ := store.ListSkillSetupRequests(ctx, scope, "agent", "chat"); len(requests) != 0 {
		t.Fatalf("a refused path created a request: %#v", requests)
	}
	// Each takes its own type.
	connect, err := dispatcher.RequestConnection(ctx, agentrun.ActionDispatchInput{Call: &models.ActionCall{ID: "connect-app"}, Arguments: map[string]interface{}{"app": "linear"}}, run, "agent", models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "agent"}, models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "agent"})
	if err != nil || connect["setupRequest"] == nil {
		t.Fatalf("request_connection for an app = %#v, %v", connect, err)
	}
	setup, err := dispatcher.RequestSkillSetup(ctx, agentrun.ActionDispatchInput{Call: &models.ActionCall{ID: "setup-skill", Scope: scope, RunID: run.ID},
		Arguments: map[string]interface{}{"kind": "install", "skillId": "google-workspace", "skillVersion": "latest", "sourceIdentity": "axiomstudio/skill-google-workspace", "reason": "Use Gmail"}}, run, "agent", models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "agent"}, models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "agent"})
	if errors.As(err, &refusal) && strings.Contains(refusal.Error(), "mcp-server") {
		t.Fatalf("a Skill was refused as an app: %v", err)
	}
	_ = setup
}

// A per_person app is asked of the person in the run; a card is reused only
// within its own run and for the same person.
func TestRequestConnectionPerPersonModeAndNoCrossRunReuse(t *testing.T) {
	ctx, store, catalog, dispatcher, scope, _ := skillbindingtest.ConnectAppFixture(t)
	catalog.SetHostBindingProvider(func(context.Context, skill.ScopeReference, string, skill.RunActor) (*skill.HostBindingSet, error) {
		return &skill.HostBindingSet{Fingerprint: "personal", PersonalApps: map[string]string{"linear": "Linear"}}, nil
	})
	umbrella := models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "agent"}
	run := skillbindingtest.ClaimedSkillActionRun(t, ctx, store, scope, "agent", "worker")
	run.Context = map[string]interface{}{"conversationId": "chat", "triggerMessageId": "message"}
	run.ActingUser = "7"
	first, err := dispatcher.RequestConnection(ctx, agentrun.ActionDispatchInput{Call: &models.ActionCall{ID: "first"}, Arguments: map[string]interface{}{"app": "linear"}}, run, "agent", umbrella, umbrella)
	if err != nil {
		t.Fatal(err)
	}
	card := first["setupRequest"].(map[string]interface{})
	stored, err := store.GetSkillSetupRequest(ctx, scope, card["id"].(string))
	if err != nil || stored.Mode != "per_person" || stored.RequestedFor != "7" {
		t.Fatalf("per_person card = %#v %v", stored, err)
	}
	again, err := dispatcher.RequestConnection(ctx, agentrun.ActionDispatchInput{Call: &models.ActionCall{ID: "again"}, Arguments: map[string]interface{}{"app": "linear"}}, run, "agent", umbrella, umbrella)
	if err != nil || again["setupRequest"].(map[string]interface{})["id"] != stored.ID {
		t.Fatalf("same run must reuse its card: %#v %v", again, err)
	}
	other := *run
	other.ID = "other-run"
	second, err := dispatcher.RequestConnection(ctx, agentrun.ActionDispatchInput{Call: &models.ActionCall{ID: "second"}, Arguments: map[string]interface{}{"app": "linear"}}, &other, "agent", umbrella, umbrella)
	if err != nil || second["setupRequest"].(map[string]interface{})["id"] == stored.ID {
		t.Fatalf("another run reused the card: %#v %v", second, err)
	}
	other.ID, other.ActingUser = "third-run", ""
	if _, err := dispatcher.RequestConnection(ctx, agentrun.ActionDispatchInput{Call: &models.ActionCall{ID: "third"}, Arguments: map[string]interface{}{"app": "linear"}}, &other, "agent", umbrella, umbrella); !isInteractionRefusal(err) {
		t.Fatalf("a per_person app without a person must be refused: %v", err)
	}
	// An app the umbrella shares (not personal) is asked of its managers.
	catalog.SetHostBindingProvider(func(context.Context, skill.ScopeReference, string, skill.RunActor) (*skill.HostBindingSet, error) {
		return nil, nil
	})
	other.ID, other.ActingUser = "fourth-run", "7"
	shared, err := dispatcher.RequestConnection(ctx, agentrun.ActionDispatchInput{Call: &models.ActionCall{ID: "fourth"}, Arguments: map[string]interface{}{"app": "linear"}}, &other, "agent", umbrella, umbrella)
	if err != nil {
		t.Fatal(err)
	}
	managed, _ := store.GetSkillSetupRequest(ctx, scope, shared["setupRequest"].(map[string]interface{})["id"].(string))
	if managed == nil || managed.Mode != "" || managed.RequestedFor != "7" {
		t.Fatalf("manager card = %#v", managed)
	}
}

func skillAppFixture(t *testing.T) (context.Context, *skill.Catalog, *skillbinding.ActionDispatcher, models.Scope, func() *models.AgentRun) {
	t.Helper()
	ctx, store, catalog, dispatcher, scope, _ := skillbindingtest.ConnectAppFixture(t)
	definition := &skill.Definition{ID: "skill-acme-crm", Version: "1.1.0", Name: "Acme CRM", Summary: "Deals in Acme CRM.",
		Transport: skill.TransportReference{Kind: "local", Endpoint: "internal://acme-crm"},
		Account:   &capability.AppAccount{Fields: []capability.AppAccountField{{Name: "api_token", Kind: "acme-crm-credential", Label: "API token"}}},
		Actions: map[string]skill.Action{"list-deals": {Name: "list-deals", Description: "List deals", Risk: skill.RiskLevelRead, SideEffect: skill.SideEffectNone,
			Idempotency: skill.IdempotencySupported, Credentials: []skill.CredentialRequirement{{Name: "acmecrm", Kind: "acme-crm-credential"}},
			InputSchema: map[string]interface{}{"type": "object", "additionalProperties": false}}}}
	if err := catalog.Register(ctx, definition); err != nil {
		t.Fatal(err)
	}
	apps := &skillbinding.AppCatalogRef{}
	apps.Set(skillbindingtest.AppCatalog{Entries: []skillbinding.AppCatalogEntry{
		{Slug: "skill-acme-crm", Skill: &models.ConnectAppSkill{ID: "skill-acme-crm", Version: "1.1.0"}, Name: "Acme CRM", Official: true, SignIn: models.AppSignInAPIKey},
	}})
	dispatcher.UseAppCatalog(apps)
	dispatcher.SetDiscovery(skill.DiscoveryProviderFunc(func(context.Context, skill.DiscoveryRequest) (*skill.DiscoveryPage, error) {
		return &skill.DiscoveryPage{Items: []skill.DiscoveryCandidate{{ID: "skill-acme-crm", Version: "1.1.0", Name: "Acme CRM", Readiness: skill.DiscoveryReadinessNeedsInstallation}}}, nil
	}))
	newRun := func() *models.AgentRun {
		run := skillbindingtest.ClaimedSkillActionRun(t, ctx, store, scope, "agent", "worker")
		run.Context = map[string]interface{}{"conversationId": "chat", "triggerMessageId": "message"}
		run.ActingUser = "7"
		return run
	}
	return ctx, catalog, dispatcher, scope, newRun
}

func TestFindAppsListsSkillAppsOnceAsApps(t *testing.T) {
	ctx, _, dispatcher, _, newRun := skillAppFixture(t)
	run := newRun()
	result, err := dispatcher.FindApps(ctx, agentrun.ActionDispatchInput{Arguments: map[string]interface{}{"query": "acme"}}, run, models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "agent"})
	if err != nil {
		t.Fatal(err)
	}
	apps := result["apps"].([]interface{})
	if len(apps) != 1 {
		t.Fatalf("apps: %#v", apps)
	}
	app := apps[0].(map[string]interface{})
	if app["type"] != "app" || app["setup"] != agentrun.SkillActionRequestConnection || app["signIn"] != "api-key" || app["connected"] != false ||
		app["app"].(map[string]interface{})["skill"] != "skill-acme-crm" {
		t.Fatalf("skill app: %#v", app)
	}
	if skills := result["skills"].([]interface{}); len(skills) != 0 {
		t.Fatalf("a Skill app is listed again as a Skill: %#v", skills)
	}
}

func TestRequestConnectionConnectsASkillApp(t *testing.T) {
	ctx, catalog, dispatcher, scope, newRun := skillAppFixture(t)
	run := newRun()
	owner := models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "agent"}
	arguments := map[string]interface{}{"app": map[string]interface{}{"skill": "skill-acme-crm"}}
	result, err := dispatcher.RequestConnection(ctx, agentrun.ActionDispatchInput{Call: &models.ActionCall{ID: "acmecrm"}, Arguments: arguments}, run, "agent", owner, owner)
	if err != nil {
		t.Fatal(err)
	}
	created := result["setupRequest"].(map[string]interface{})
	app := created["app"].(map[string]interface{})
	if created["skillId"] != "skill-acme-crm" || created["skillVersion"] != "1.1.0" || app["signIn"] != "api-key" || app["catalogSlug"] != nil ||
		app["skill"].(map[string]interface{})["id"] != "skill-acme-crm" || created["mode"] != nil {
		t.Fatalf("skill app card: %#v", created)
	}
	if _, err := dispatcher.RequestConnection(ctx, agentrun.ActionDispatchInput{Call: &models.ActionCall{ID: "unknown"}, Arguments: map[string]interface{}{"app": map[string]interface{}{"skill": "skill-unknown"}}}, run, "agent", owner, owner); !isInteractionRefusal(err) {
		t.Fatalf("unknown Skill app: %v", err)
	}
	// Bound with each person's own account and available: connected.
	if err := catalog.Bind(ctx, &skill.Binding{ID: "acmecrm", Revision: 1, Scope: skill.ScopeReference{Kind: scope.Kind, ID: scope.ID}, DeploymentID: "agent",
		SkillID: "skill-acme-crm", SkillVersion: "1.1.0", AllowedActions: []string{"list-deals"}, MaximumRisk: skill.RiskLevelRead,
		Credentials: map[string]skill.CredentialReference{"acmecrm": {Kind: "acme-crm-credential", ID: skill.PersonCredentialReferenceID}}}); err != nil {
		t.Fatal(err)
	}
	dispatcher.UseAccountAvailability(skillbindingtest.Accounts{Available: false})
	pending, err := dispatcher.RequestConnection(ctx, agentrun.ActionDispatchInput{Call: &models.ActionCall{ID: "acmecrm-personal"}, Arguments: arguments}, newRun(), "agent", owner, owner)
	if err != nil || pending["setupRequest"].(map[string]interface{})["mode"] != models.SkillSetupModePerPerson {
		t.Fatalf("per_person skill app card: %#v %v", pending, err)
	}
	dispatcher.UseAccountAvailability(skillbindingtest.Accounts{Available: true})
	done, err := dispatcher.RequestConnection(ctx, agentrun.ActionDispatchInput{Call: &models.ActionCall{ID: "acmecrm-done"}, Arguments: arguments}, run, "agent", owner, owner)
	if err != nil || done["connected"] == nil {
		t.Fatalf("connected skill app: %#v %v", done, err)
	}
	if tools := done["connected"].(map[string]interface{})["tools"].([]interface{}); len(tools) != 1 || tools[0] != "skill-acme-crm.list-deals" {
		t.Fatalf("tools: %#v", tools)
	}
}

func TestFindAppsWithNoMatchPointsToAServiceConnection(t *testing.T) {
	ctx, store, _, dispatcher, scope, _ := skillbindingtest.ConnectAppFixture(t)
	run := skillbindingtest.ClaimedSkillActionRun(t, ctx, store, scope, "agent", "worker")
	owner := models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "agent"}
	result, err := dispatcher.FindApps(ctx, agentrun.ActionDispatchInput{Arguments: map[string]interface{}{"query": "acme orders"}}, run, owner)
	if err != nil {
		t.Fatal(err)
	}
	if instruction, _ := result["instruction"].(string); len(result["apps"].([]interface{})) != 0 || !strings.Contains(instruction, agentrun.SkillActionRequestConnection) {
		t.Fatalf("no-match result = %#v", result)
	}
	if matched, _ := dispatcher.FindApps(ctx, agentrun.ActionDispatchInput{Arguments: map[string]interface{}{"query": "linear"}}, run, owner); matched["instruction"] != nil {
		t.Fatalf("a match carries the no-match instruction: %#v", matched)
	}
}
