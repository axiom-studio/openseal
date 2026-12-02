package agentbuilder_test

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runbook"
	"github.com/axiom-studio/openseal/pkg/runtime/agentbuilder"
	"github.com/axiom-studio/openseal/pkg/runtime/portfolio"
	"github.com/axiom-studio/openseal/pkg/runtime/routine"
	"github.com/axiom-studio/openseal/pkg/skill"
)

// registerSharedAgentAPISkill registers acme.api: a key slot (not an OAuth
// sign-in) and a binding Config.
func registerSharedAgentAPISkill(t *testing.T, f *sharedAgentFixture) {
	t.Helper()
	if err := f.Catalog.Register(context.Background(), &skill.Definition{
		ID: "acme.api", Version: "1.0.0", Name: "API", Description: "Call an API",
		Transport: skill.TransportReference{Kind: "kernel", Endpoint: "kernel://api"},
		BindingConfigSchema: map[string]interface{}{
			"type": "object", "properties": map[string]interface{}{
				"profile": map[string]interface{}{"type": "object", "properties": map[string]interface{}{"endpoint": map[string]interface{}{"type": "string"}}},
			},
		},
		Actions: map[string]skill.Action{"call": {
			Name: "call", Description: "call", Risk: skill.RiskLevelRead, SideEffect: skill.SideEffectRead,
			Idempotency: skill.IdempotencySupported, Retry: skill.ActionRetryPolicy{MaxAttempts: 1},
			Credentials: []skill.CredentialRequirement{{Name: "integration-access", Kind: "integration-access"}},
			InputSchema: map[string]interface{}{"type": "object"}, OutputSchema: map[string]interface{}{"type": "object"},
		}},
	}); err != nil {
		t.Fatal(err)
	}
}

func sharedAgentAPIConfig(endpoint string) map[string]interface{} {
	return map[string]interface{}{"profile": map[string]interface{}{"endpoint": endpoint}}
}

func sharedAgentAPISkill(endpoint string) agentbuilder.SharedAgentSkill {
	return agentbuilder.SharedAgentSkill{
		SkillID: "acme.api", SkillVersion: "1.0.0", Name: "API", AllowedActions: []string{"call"}, Config: sharedAgentAPIConfig(endpoint),
		Slots: []agentbuilder.SharedAgentSlot{{Slot: "integration-access", Kind: agentbuilder.SharedAgentSlotKey, CredentialKind: "integration-access"}},
	}
}

func TestSharedAgentExportKeysConfigChannelsAndRoutines(t *testing.T) {
	ctx := context.Background()
	f := newSharedAgentFixture(t)
	registerSharedAgentAPISkill(t, f)
	f.bind(t, &skill.Binding{
		ID: "builder:researcher:acme.api", DeploymentID: "researcher", SkillID: "acme.api", SkillVersion: "1.0.0",
		AllowedActions: []string{"call"}, MaximumRisk: skill.RiskLevelRead, Config: sharedAgentAPIConfig("https://api.example"),
		Credentials: map[string]skill.CredentialReference{"integration-access": {Kind: "integration-access", ID: "vault://creator-key.token"}},
	})
	f.bind(t, &skill.Binding{
		ID: "slack-channel", DeploymentID: "researcher", SkillID: "slack", SkillVersion: "1.0.0",
		EnabledConversationAdapters: []string{"conversations"}, MaximumRisk: skill.RiskLevelRead,
		Credentials: map[string]skill.CredentialReference{"SLACK_CONNECTION": {Kind: "slack-oauth", ID: "vault://slack"}},
	})
	f.bind(t, &skill.Binding{
		ID: "mcp-app", DeploymentID: "researcher", SkillID: agentbuilder.SharedAgentMCPSkillID, SkillVersion: "1.0.0",
		AllowedActions: []string{"call"}, MaximumRisk: skill.RiskLevelRead,
	})
	owner := models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "researcher"}
	objectives := portfolio.NewService(f.Store)
	weekly, err := objectives.CreateObjective(ctx, portfolio.CreateObjectiveRequest{
		Scope: f.Scope, Owner: owner, Title: "Weekly digest", Goal: "Send the weekly digest.", Status: models.ObjectiveStatusActive,
		SuccessCriteria: map[string]interface{}{"sent": true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := routine.NewRunbookActivationService(f.Store).Create(ctx, routine.CreateRunbookActivationRequest{
		Scope: f.Scope, Owner: owner, ObjectiveID: weekly.ID, AssignedAgentID: "researcher", TriggerID: "schedule",
		Trigger: runbook.Trigger{Kind: runbook.TriggerSchedule, Schedule: &runbook.Schedule{Cron: "0 0 6 * * 1", Timezone: "America/Los_Angeles"}},
		Task: &models.ScheduledAgentTask{
			Goal: "Write the digest.", ConversationID: "creator-chat", SourceMessageID: "creator-message", CreatedBy: "person-1",
			Grants: []models.RoutineGrant{{Action: "slack.post_message", Label: "Post the digest", ToDestinations: []string{"creator-private-channel"}}},
		},
		MaximumConcurrent: 1, Status: models.RunbookActivationPaused,
	}); err != nil {
		t.Fatal(err)
	}
	// An objective without a scheduled task is not a routine.
	if _, err := objectives.CreateObjective(ctx, portfolio.CreateObjectiveRequest{
		Scope: f.Scope, Owner: owner, Title: "Someday", Goal: "No schedule.", Status: models.ObjectiveStatusActive,
	}); err != nil {
		t.Fatal(err)
	}

	export, err := f.installer.ExportSharedAgent(ctx, f.Scope, "researcher")
	if err != nil {
		t.Fatal(err)
	}
	if len(export.Refusals) != 0 {
		t.Fatalf("refusals = %#v", export.Refusals)
	}
	var api *agentbuilder.SharedAgentExportSkill
	for index := range export.AccountSkills {
		if export.AccountSkills[index].SkillID == "acme.api" {
			api = &export.AccountSkills[index]
		}
	}
	if api == nil || !reflect.DeepEqual(api.Slots, []agentbuilder.SharedAgentSlot{{Slot: "integration-access", Kind: agentbuilder.SharedAgentSlotKey, CredentialKind: "integration-access"}}) ||
		!reflect.DeepEqual(api.Config, sharedAgentAPIConfig("https://api.example")) {
		t.Fatalf("api skill = %#v", api)
	}
	// The Config is a copy, not the binding's.
	api.Config["profile"].(map[string]interface{})["endpoint"] = "changed"
	stored, err := f.Catalog.GetBinding(ctx, skill.ScopeReference{Kind: f.Scope.Kind, ID: f.Scope.ID}, "researcher", "builder:researcher:acme.api")
	if err != nil || stored.Config["profile"].(map[string]interface{})["endpoint"] != "https://api.example" {
		t.Fatalf("stored config = %#v, %v", stored, err)
	}
	// The channel travels as a provider; its skill had nothing but the
	// adapter, so it is not a skill. The MCP connector is the host's.
	if !reflect.DeepEqual(export.Channels, []agentbuilder.SharedAgentChannel{{Provider: "slack", SkillID: "slack", SkillVersion: "1.0.0"}}) {
		t.Fatalf("channels = %#v", export.Channels)
	}
	for _, value := range append(append([]agentbuilder.SharedAgentExportSkill{}, export.Grants...), export.AccountSkills...) {
		if value.SkillID == "slack" || value.SkillID == agentbuilder.SharedAgentMCPSkillID {
			t.Fatalf("exported skill %s", value.SkillID)
		}
	}
	if len(export.Routines) != 1 {
		t.Fatalf("routines = %#v", export.Routines)
	}
	got := export.Routines[0]
	if len(got.Key) != 13 || !strings.HasPrefix(got.Key, "r") || strings.Contains(got.Key, weekly.ID) {
		t.Fatalf("routine key = %q", got.Key)
	}
	got.Key = ""
	if !reflect.DeepEqual(got, agentbuilder.SharedAgentRoutine{
		Title: "Weekly digest", Goal: "Send the weekly digest.", SuccessCriteria: map[string]interface{}{"sent": true},
		Schedule: agentbuilder.SharedAgentRoutineSchedule{Cron: "0 0 6 * * 1", Timezone: "America/Los_Angeles"},
		Task: agentbuilder.SharedAgentRoutineTask{
			Goal: "Write the digest.", Grants: []agentbuilder.SharedAgentRoutineGrant{{Action: "slack.post_message", Label: "Post the digest"}},
		},
	}) {
		t.Fatalf("routine = %#v", got)
	}
	again, err := f.installer.ExportSharedAgent(ctx, f.Scope, "researcher")
	if err != nil || again.Routines[0].Key != export.Routines[0].Key {
		t.Fatalf("routine key is not stable: %v, %v", again.Routines, err)
	}
	encoded, _ := json.Marshal(export)
	for _, leaked := range []string{"vault://", "creator-key", "creator-chat", "creator-message", "creator-private-channel", "person-1", weekly.ID} {
		if strings.Contains(string(encoded), leaked) {
			t.Fatalf("export leaks %q: %s", leaked, encoded)
		}
	}
}

func TestSharedAgentExportChannelSkillWithActions(t *testing.T) {
	ctx := context.Background()
	f := newSharedAgentFixture(t)
	definition := &skill.Definition{
		ID: "acme.chat", Version: "1.0.0", Name: "Chat", Description: "Chat",
		Transport: skill.TransportReference{Kind: "kernel", Endpoint: "kernel://chat"},
		Actions: map[string]skill.Action{"search": {
			Name: "search", Description: "search", Risk: skill.RiskLevelRead, SideEffect: skill.SideEffectRead,
			Idempotency: skill.IdempotencySupported, Retry: skill.ActionRetryPolicy{MaxAttempts: 1},
			InputSchema: map[string]interface{}{"type": "object"}, OutputSchema: map[string]interface{}{"type": "object"},
		}},
	}
	slack, err := f.Catalog.GetDefinition(ctx, "slack", "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	definition.ConversationAdapters = slack.ConversationAdapters
	if err := f.Catalog.Register(ctx, definition); err != nil {
		t.Fatal(err)
	}
	f.bind(t, &skill.Binding{
		ID: "chat", DeploymentID: "researcher", SkillID: "acme.chat", SkillVersion: "1.0.0",
		AllowedActions: []string{"search"}, EnabledConversationAdapters: []string{"conversations"}, MaximumRisk: skill.RiskLevelRead,
		Credentials: map[string]skill.CredentialReference{"SLACK_CONNECTION": {Kind: "slack-oauth", ID: "vault://slack"}},
	})
	export, err := f.installer.ExportSharedAgent(ctx, f.Scope, "researcher")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(export.Channels, []agentbuilder.SharedAgentChannel{{Provider: "slack", SkillID: "acme.chat", SkillVersion: "1.0.0"}}) {
		t.Fatalf("channels = %#v", export.Channels)
	}
	// The skill travels with its adapter off and its unused adapter
	// credential stripped.
	var chat *agentbuilder.SharedAgentExportSkill
	for index := range export.Grants {
		if export.Grants[index].SkillID == "acme.chat" {
			chat = &export.Grants[index]
		}
	}
	if chat == nil || len(chat.Slots) != 0 || !reflect.DeepEqual(chat.AllowedActions, []string{"search"}) {
		t.Fatalf("chat = %#v, account skills %#v", chat, export.AccountSkills)
	}
}

func TestSharedAgentInstallKeySlots(t *testing.T) {
	ctx := context.Background()
	f := newSharedAgentFixture(t)
	registerSharedAgentAPISkill(t, f)
	spec := sharedAgentSpecV1()
	spec.AccountSkills = append(spec.AccountSkills, sharedAgentAPISkill("https://api.example"))
	skillScope := skill.ScopeReference{Kind: f.Scope.Kind, ID: f.Scope.ID}

	// Without a key the slot is installed empty and reported unconnected.
	empty := f.install(t, f.installRequest(spec, "adoption-1", 1, skill.RiskLevelRead))
	api, err := f.Catalog.GetBinding(ctx, skillScope, empty.AgentID, agentbuilder.AgentBuilderBindingID(empty.AgentID, "acme.api"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := api.Credentials["integration-access"]; ok || !reflect.DeepEqual(api.Config, sharedAgentAPIConfig("https://api.example")) {
		t.Fatalf("api binding without a key = %#v", api)
	}
	unconnected := map[string]agentbuilder.SharedAgentPlannedSlot{}
	for _, slot := range empty.Unconnected {
		unconnected[slot.SkillID] = slot
	}
	if key := unconnected["acme.api"]; key.Kind != agentbuilder.SharedAgentSlotKey || key.CredentialKind != "integration-access" || key.PersonAllowed ||
		unconnected["acme.calendar"].Kind != agentbuilder.SharedAgentSlotAccount {
		t.Fatalf("unconnected = %#v", empty.Unconnected)
	}

	// With the adopter's key the slot is bound to it.
	request := f.installRequest(spec, "adoption-2", 1, skill.RiskLevelRead)
	request.KeyCredentials = map[string]map[string]skill.CredentialReference{
		"acme.api": {"integration-access": {Kind: "integration-access", ID: "vault://adopter-key.token"}},
	}
	keyed := f.install(t, request)
	api, err = f.Catalog.GetBinding(ctx, skillScope, keyed.AgentID, agentbuilder.AgentBuilderBindingID(keyed.AgentID, "acme.api"))
	if err != nil || api.Credentials["integration-access"].ID != "vault://adopter-key.token" {
		t.Fatalf("api binding with a key = %#v, %v", api, err)
	}
	for _, slot := range keyed.Unconnected {
		if slot.SkillID == "acme.api" {
			t.Fatalf("a keyed slot is unconnected: %#v", keyed.Unconnected)
		}
	}

	// A key must fill a key slot of the shared Agent with the slot's kind.
	for name, keys := range map[string]map[string]map[string]skill.CredentialReference{
		"kind mismatch":   {"acme.api": {"integration-access": {Kind: "api_key", ID: "vault://adopter-key.token"}}},
		"no reference":    {"acme.api": {"integration-access": {Kind: "integration-access"}}},
		"person ref":      {"acme.api": {"integration-access": {Kind: "integration-access", ID: skill.PersonCredentialReferenceID}}},
		"account slot":    {"acme.calendar": {"google": {Kind: "oauth", ID: "vault://adopter-google"}}},
		"unknown slot":    {"acme.api": {"other": {Kind: "integration-access", ID: "vault://x"}}},
		"skill not there": {"acme.crm": {"apikey": {Kind: "api_key", ID: "vault://x"}}},
	} {
		bad := f.installRequest(spec, "adoption-bad", 1, skill.RiskLevelRead)
		bad.KeyCredentials = keys
		if _, err := f.installer.PlanSharedAgentInstall(ctx, bad); err == nil {
			t.Fatalf("%s: install plan accepted %#v", name, keys)
		}
	}
}

func TestSharedAgentUpdateDiffsConfigKeysAndChannels(t *testing.T) {
	ctx := context.Background()
	f := newSharedAgentFixture(t)
	registerSharedAgentAPISkill(t, f)
	from := sharedAgentSpecV1()
	from.AccountSkills = append(from.AccountSkills, sharedAgentAPISkill("https://api.example"))
	request := f.installRequest(from, "adoption-1", 1, skill.RiskLevelRead)
	request.KeyCredentials = map[string]map[string]skill.CredentialReference{
		"acme.api": {"integration-access": {Kind: "integration-access", ID: "vault://adopter-key.token"}},
	}
	installed := f.install(t, request)

	to := sharedAgentSpecV1()
	to.AccountSkills = append(to.AccountSkills, sharedAgentAPISkill("https://api2.example"), agentbuilder.SharedAgentSkill{
		SkillID: "acme.crm", SkillVersion: "1.0.0", Name: "CRM", AllowedActions: []string{"lookup"},
		Slots: []agentbuilder.SharedAgentSlot{{Slot: "apikey", Kind: agentbuilder.SharedAgentSlotKey, CredentialKind: "api_key"}},
	})
	to.Channels = []agentbuilder.SharedAgentChannel{{Provider: "slack", SkillID: "slack", SkillVersion: "1.0.0"}}
	deployment, _ := f.Agents.GetDeployment(ctx, f.Reference(), installed.AgentID)
	update := agentbuilder.SharedAgentUpdateRequest{
		Scope: f.Scope, DeploymentID: installed.AgentID, ActingUserID: sharedAgentAdopter, IdempotencyKey: "update-1",
		Source: agentbuilder.SharedAgentSource{ShareID: "sa1", Version: 2}, From: from, To: to,
		ExpectedDeploymentRevision: deployment.Revision, ExpectedMaximumRisk: skill.RiskLevelRead,
	}
	preview, err := f.installer.PreviewSharedAgentUpdate(ctx, update)
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]bool{}
	for _, change := range preview.Changes {
		kinds[change.Kind+":"+change.Target] = true
	}
	if !reflect.DeepEqual(kinds, map[string]bool{
		agentbuilder.SharedAgentChangeSkillChanged + ":acme.api": true, agentbuilder.SharedAgentChangeSkillAdded + ":acme.crm": true,
		agentbuilder.SharedAgentChangeChannelAdded + ":slack": true,
	}) {
		t.Fatalf("changes = %#v", preview.Changes)
	}
	if len(preview.ReplacesYourEdit) != 0 {
		t.Fatalf("replaces your edit = %v", preview.ReplacesYourEdit)
	}
	if !reflect.DeepEqual(preview.NewSlots, []agentbuilder.SharedAgentPlannedSlot{{
		SkillID: "acme.crm", Slot: "apikey", Kind: agentbuilder.SharedAgentSlotKey, CredentialKind: "api_key",
		BindingID: agentbuilder.AgentBuilderBindingID(installed.AgentID, "acme.crm"),
	}}) {
		t.Fatalf("new slots = %#v", preview.NewSlots)
	}

	updated, err := f.installer.ApplySharedAgentUpdate(ctx, update)
	if err != nil {
		t.Fatal(err)
	}
	skillScope := skill.ScopeReference{Kind: f.Scope.Kind, ID: f.Scope.ID}
	api, err := f.Catalog.GetBinding(ctx, skillScope, installed.AgentID, agentbuilder.AgentBuilderBindingID(installed.AgentID, "acme.api"))
	if err != nil {
		t.Fatal(err)
	}
	// The new Config is written; the adopter's key stays.
	if !reflect.DeepEqual(api.Config, sharedAgentAPIConfig("https://api2.example")) || api.Credentials["integration-access"].ID != "vault://adopter-key.token" {
		t.Fatalf("api after the update = %#v", api)
	}
	crm, err := f.Catalog.GetBinding(ctx, skillScope, installed.AgentID, agentbuilder.AgentBuilderBindingID(installed.AgentID, "acme.crm"))
	if err != nil || len(crm.Credentials) != 0 || crm.Disabled {
		t.Fatalf("crm after the update = %#v, %v", crm, err)
	}
	var unconnectedCRM bool
	for _, slot := range updated.Unconnected {
		unconnectedCRM = unconnectedCRM || slot.SkillID == "acme.crm" && slot.Kind == agentbuilder.SharedAgentSlotKey
	}
	if !unconnectedCRM {
		t.Fatalf("unconnected = %#v", updated.Unconnected)
	}

	// An adopter's own Config edit is one an update replaces.
	if _, err := f.installer.GrantAgentSkill(ctx, f.Scope, installed.AgentID, models.AgentSkillGrant{
		SkillID: "acme.api", SkillVersion: "1.0.0", AllowedActions: []string{"call"}, MaximumRisk: skill.RiskLevelRead,
		Config: sharedAgentAPIConfig("https://mine.example"),
	}, nil, skill.BindingActor{Type: "user", ID: sharedAgentAdopter}, "edit"); err != nil {
		t.Fatal(err)
	}
	next := to
	next.AccountSkills = append([]agentbuilder.SharedAgentSkill{}, to.AccountSkills...)
	next.AccountSkills[1] = sharedAgentAPISkill("https://api3.example")
	next.Channels = nil
	deployment, _ = f.Agents.GetDeployment(ctx, f.Reference(), installed.AgentID)
	preview, err = f.installer.PreviewSharedAgentUpdate(ctx, agentbuilder.SharedAgentUpdateRequest{
		Scope: f.Scope, DeploymentID: installed.AgentID, ActingUserID: sharedAgentAdopter,
		Source: agentbuilder.SharedAgentSource{ShareID: "sa1", Version: 3}, From: to, To: next, ExpectedDeploymentRevision: deployment.Revision,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(preview.ReplacesYourEdit, []string{agentbuilder.SharedAgentFieldSkills}) {
		t.Fatalf("replaces your edit = %v", preview.ReplacesYourEdit)
	}
	var removed bool
	for _, change := range preview.Changes {
		removed = removed || change.Kind == agentbuilder.SharedAgentChangeChannelRemoved && change.Target == "slack"
	}
	if !removed {
		t.Fatalf("changes = %#v", preview.Changes)
	}
}
