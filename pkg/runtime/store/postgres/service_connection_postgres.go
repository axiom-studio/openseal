package postgres

import (
	"context"
	"database/sql"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/internal/sqlstore"
)

// serviceConnectionMigrationVersion adds the service connections an Agent or
// Team defines for services no catalog app covers.
const serviceConnectionMigrationVersion int64 = 90

// migrateServiceConnections is PostgreSQL migration 90.
func (s *Store) migrateServiceConnections(ctx context.Context, tx *sql.Tx) error {
	applied, err := s.postgresMigrationApplied(ctx, tx, serviceConnectionMigrationVersion)
	if err != nil || applied {
		return err
	}
	if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS `+s.table("service_connections")+` (scope_kind TEXT NOT NULL, scope_id TEXT NOT NULL, owner_type TEXT NOT NULL, owner_id TEXT NOT NULL, id TEXT NOT NULL, name TEXT NOT NULL, revision BIGINT NOT NULL, created_at TIMESTAMPTZ NOT NULL, payload JSONB NOT NULL, PRIMARY KEY(scope_kind,scope_id,id))`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `CREATE UNIQUE INDEX IF NOT EXISTS service_connections_owner_name_idx ON `+s.table("service_connections")+`(scope_kind,scope_id,owner_type,owner_id,name)`); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO `+s.table("schema_migrations")+`(version,name) VALUES($1,'service connections') ON CONFLICT(version) DO NOTHING`, serviceConnectionMigrationVersion)
	return err
}

func (s *Store) GetServiceConnection(ctx context.Context, scope models.Scope, owner models.ObjectiveOwner, id string) (*models.ServiceConnection, error) {
	return sqlstore.GetServiceConnection(ctx, s.db, s.table("service_connections"), scope, owner, id)
}

func (s *Store) FindServiceConnection(ctx context.Context, scope models.Scope, id string) (*models.ServiceConnection, error) {
	return sqlstore.FindServiceConnection(ctx, s.db, s.table("service_connections"), scope, id)
}

func (s *Store) ListServiceConnections(ctx context.Context, scope models.Scope, owner models.ObjectiveOwner) ([]*models.ServiceConnection, error) {
	return sqlstore.ListServiceConnections(ctx, s.db, s.table("service_connections"), scope, owner)
}

func (s *Store) SaveServiceConnection(ctx context.Context, c *models.ServiceConnection, expected int64) error {
	return sqlstore.SaveServiceConnection(ctx, s.db, s.table("service_connections"), c, expected)
}
