//go:build integration

package postgres

import (
	"context"
	"testing"
)

// A v94 database has channel_messages.revision, its index and the ledger
// row of migration 94; migration 95 drops them and the ledger is current.
func TestPostgresChannelMessageRevisionRemovalMigration(t *testing.T) {
	store, _, _ := newAgentSessionMigrationStore(t, "channel_message_revision_removal_")
	ctx := context.Background()
	revisionColumns := func() int {
		return postgresCount(t, store, `SELECT COUNT(*) FROM information_schema.columns
			WHERE table_schema = $1 AND table_name = 'channel_messages' AND column_name = 'revision'`, store.schema)
	}
	if revisionColumns() != 0 {
		t.Fatal("a fresh schema has channel_messages.revision")
	}
	assertPostgresLedgerCurrent(t, store)

	messages := store.table("channel_messages")
	for _, statement := range []string{
		`ALTER TABLE ` + messages + ` ADD COLUMN revision BIGINT NOT NULL DEFAULT 0`,
		`CREATE INDEX channel_messages_revision_idx ON ` + messages + ` (scope_kind, scope_id, conversation_id, revision) WHERE revision > 0`,
		`DELETE FROM ` + store.table("schema_migrations") + ` WHERE version = 95`,
		`INSERT INTO ` + store.table("schema_migrations") + ` (version, name) VALUES (94, 'retired')`,
	} {
		if _, err := store.db.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	assertPostgresLedgerCurrent(t, store)
	if revisionColumns() != 0 {
		t.Fatal("channel_messages.revision survived")
	}
	if postgresRelationPresent(t, store, "channel_messages_revision_idx") {
		t.Fatal("channel_messages_revision_idx survived")
	}
	if err := store.RollbackPostgresMigrations(ctx, 0); err != nil {
		t.Fatalf("full rollback: %v", err)
	}
}
