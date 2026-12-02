//go:build integration

package postgres

import (
	"context"
	"testing"
)

// A v90 database still has the credential_requests table, its outbox trigger
// and function, and the ledger rows of migrations 62 and 89; migration 91
// drops them and the ledger is current.
func TestPostgresCredentialRequestRemovalMigration(t *testing.T) {
	store, _, _ := newAgentSessionMigrationStore(t, "credential_request_removal_")
	ctx := context.Background()
	if postgresRelationPresent(t, store, "credential_requests") {
		t.Fatal("a fresh schema has credential_requests")
	}
	assertPostgresLedgerCurrent(t, store)

	trigger := workOutboxTrigger{table: "credential_requests", name: "work_outbox_update", event: "UPDATE", when: statusChanged, rows: []string{`('conversation', NULL, false)`}}
	statements := append([]string{`CREATE TABLE ` + store.table("credential_requests") + ` (scope_kind TEXT NOT NULL, scope_id TEXT NOT NULL, id TEXT NOT NULL,
		deployment_id TEXT NOT NULL, conversation_id TEXT NOT NULL, status TEXT NOT NULL, revision BIGINT NOT NULL, created_at TIMESTAMPTZ NOT NULL,
		payload JSONB NOT NULL, PRIMARY KEY(scope_kind,scope_id,id))`}, store.workOutboxTriggerStatements(trigger)...)
	statements = append(statements, `DELETE FROM `+store.table("schema_migrations")+` WHERE version = 91`,
		`INSERT INTO `+store.table("schema_migrations")+` (version, name) VALUES (62, 'retired'), (89, 'retired')`)
	for _, statement := range statements {
		if _, err := store.db.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	assertPostgresLedgerCurrent(t, store)
	if postgresRelationPresent(t, store, "credential_requests") {
		t.Fatal("credential_requests survived")
	}
	if functions := postgresCount(t, store, `SELECT COUNT(*) FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
		WHERE n.nspname = $1 AND p.proname LIKE 'work_outbox_credential_requests_%'`, store.schema); functions != 0 {
		t.Fatalf("%d credential request outbox functions survived", functions)
	}
	if err := store.RollbackPostgresMigrations(ctx, 0); err != nil {
		t.Fatalf("full rollback: %v", err)
	}
}
