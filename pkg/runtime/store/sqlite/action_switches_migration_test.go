package sqlite

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/axiom-studio/openseal/pkg/skill"
)

func TestSQLiteMigrationSwitchesActionsOfPersonConnectionsOnly(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "switches.db")
	store, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	db := openTestSQLiteDB(t, path)
	scope := skill.ScopeReference{Kind: "tenant", ID: "1"}
	bindings := map[string]map[string]skill.CredentialReference{
		"saved-account": {"slack_bot_token": {Kind: "slack_bot_token", ID: "vault://Nori.bot_token"}},
		"own-sign-in":   {"google": {Kind: "google_access_token", ID: skill.PersonCredentialReferenceID}},
		"platform-slot": {"website-login-1": {Kind: "http_basic_auth", ID: "vault-collection://website-logins/1"}},
		"no-account":    nil,
	}
	for id, credentials := range bindings {
		binding := skill.Binding{ID: id, Scope: scope, DeploymentID: "agent", SkillID: "app", SkillVersion: "1.0.0",
			AllowedActions: []string{"read"}, MaximumRisk: skill.RiskLevelRead, Credentials: credentials, Revision: 1}
		payload, _ := json.Marshal(binding)
		if _, err := db.ExecContext(ctx, `INSERT INTO skill_bindings (scope_kind, scope_id, deployment_id, id, skill_id, skill_version, source_identity, revision, payload)
			VALUES (?, ?, ?, ?, ?, ?, '', 1, ?)`, scope.Kind, scope.ID, "agent", id, "app", "1.0.0", string(payload)); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	want := map[string]bool{"saved-account": true, "own-sign-in": true, "platform-slot": false, "no-account": false}
	for id, switched := range want {
		var payload string
		if err := db.QueryRowContext(ctx, `SELECT payload FROM skill_bindings WHERE id = ?`, id).Scan(&payload); err != nil {
			t.Fatal(err)
		}
		var binding skill.Binding
		if err := json.Unmarshal([]byte(payload), &binding); err != nil {
			t.Fatal(err)
		}
		if binding.ActionSwitches != switched || binding.Revision != 1 || len(binding.AllowedActions) != 1 {
			t.Fatalf("%s migrated to %+v", id, binding)
		}
	}
}
