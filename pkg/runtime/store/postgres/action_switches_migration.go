package postgres

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/axiom-studio/openseal/pkg/runtime/internal/sqlstore"
)

const actionSwitchesMigrationVersion int64 = 93

// migrateActionSwitches is PostgreSQL migration 93: bindings a person
// connected get action switches, so their app's new actions are on.
func (s *Store) migrateActionSwitches(ctx context.Context, tx *sql.Tx) error {
	applied, err := s.postgresMigrationApplied(ctx, tx, actionSwitchesMigrationVersion)
	if err != nil || applied {
		return err
	}
	if err := sqlstore.EnableActionSwitchesOnPersonConnections(ctx, tx, s.table, func(n int) string { return fmt.Sprintf("$%d", n) }); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO `+s.table("schema_migrations")+`(version, name)
		VALUES ($1, 'action switches on person connections') ON CONFLICT (version) DO NOTHING`, actionSwitchesMigrationVersion)
	return err
}
