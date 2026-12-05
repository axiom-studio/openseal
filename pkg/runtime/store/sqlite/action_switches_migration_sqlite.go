package sqlite

import (
	"context"
	"database/sql"

	"github.com/axiom-studio/openseal/pkg/runtime/internal/sqlstore"
)

// migrateActionSwitchesSQLite mirrors PostgreSQL migration 93. It is safe to
// replay on every open: a binding that has switches is left alone, and one a
// person connected since gets them from its writer.
func migrateActionSwitchesSQLite(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := sqlstore.EnableActionSwitchesOnPersonConnections(context.Background(), tx, func(name string) string { return name }, func(int) string { return "?" }); err != nil {
		return err
	}
	return tx.Commit()
}
