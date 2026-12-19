package postgres

import (
	"context"
	"database/sql"
)

// channelMessageRevisionRemovalMigrationVersion drops the revision a
// message was changed in place at: only Reflex Live's turns were changed in
// place, and they are gone. Migration 94 that added the column is retired.
const channelMessageRevisionRemovalMigrationVersion int64 = 95

// migrateRemoveChannelMessageRevisions is PostgreSQL migration 95.
func (s *Store) migrateRemoveChannelMessageRevisions(ctx context.Context, tx *sql.Tx) error {
	applied, err := s.postgresMigrationApplied(ctx, tx, channelMessageRevisionRemovalMigrationVersion)
	if err != nil || applied {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DROP INDEX IF EXISTS `+s.table("channel_messages_revision_idx")+`;
		ALTER TABLE `+s.table("channel_messages")+` DROP COLUMN IF EXISTS revision`); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO `+s.table("schema_migrations")+`(version, name)
		VALUES ($1, 'remove channel message revisions') ON CONFLICT (version) DO NOTHING`, channelMessageRevisionRemovalMigrationVersion)
	return err
}
