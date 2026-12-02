package postgres

import (
	"context"
	"database/sql"
)

// credentialRequestRemovalMigrationVersion drops the credential requests:
// website logins and payment cards are service connections now, asked for
// with request_connection. Migrations 62 and 89 that created and changed the
// table are retired.
const credentialRequestRemovalMigrationVersion int64 = 91

// migrateRemoveCredentialRequests is PostgreSQL migration 91. The table's
// work outbox trigger goes with it; its function does not.
func (s *Store) migrateRemoveCredentialRequests(ctx context.Context, tx *sql.Tx) error {
	applied, err := s.postgresMigrationApplied(ctx, tx, credentialRequestRemovalMigrationVersion)
	if err != nil || applied {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DROP TABLE IF EXISTS `+s.table("credential_requests")+` CASCADE;
		DROP FUNCTION IF EXISTS `+s.table(workOutboxTrigger{table: "credential_requests", name: "work_outbox_update"}.function())+`()`); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO `+s.table("schema_migrations")+`(version, name)
		VALUES ($1, 'remove credential requests') ON CONFLICT (version) DO NOTHING`, credentialRequestRemovalMigrationVersion)
	return err
}
