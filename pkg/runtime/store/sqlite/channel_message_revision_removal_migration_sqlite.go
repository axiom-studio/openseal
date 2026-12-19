package sqlite

import "database/sql"

// migrateRemoveChannelMessageRevisionsSQLite mirrors PostgreSQL migration
// 95: messages are no longer changed in place, so the revision column and
// its index go.
func migrateRemoveChannelMessageRevisionsSQLite(db *sql.DB) error {
	if _, err := db.Exec(`DROP INDEX IF EXISTS idx_channel_messages_revision`); err != nil {
		return err
	}
	exists, err := sqliteColumnExists(db, "channel_messages", "revision")
	if err != nil || !exists {
		return err
	}
	_, err = db.Exec(`ALTER TABLE channel_messages DROP COLUMN revision`)
	return err
}
