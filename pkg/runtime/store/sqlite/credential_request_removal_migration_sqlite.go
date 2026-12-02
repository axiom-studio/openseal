package sqlite

import "database/sql"

// migrateRemoveCredentialRequestsSQLite mirrors PostgreSQL migration 91:
// credential requests are gone; website logins and payment cards are service
// connections.
func migrateRemoveCredentialRequestsSQLite(db *sql.DB) error {
	_, err := db.Exec(`DROP TABLE IF EXISTS credential_requests`)
	return err
}
