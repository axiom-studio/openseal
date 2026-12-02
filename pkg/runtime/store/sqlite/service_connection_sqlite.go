package sqlite

import (
	"context"
	"database/sql"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/internal/sqlstore"
)

func migrateServiceConnections(db *sql.DB) error {
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS service_connections (scope_kind TEXT NOT NULL, scope_id TEXT NOT NULL, owner_type TEXT NOT NULL, owner_id TEXT NOT NULL, id TEXT NOT NULL, name TEXT NOT NULL, revision INTEGER NOT NULL, created_at DATETIME NOT NULL, payload TEXT NOT NULL, PRIMARY KEY(scope_kind,scope_id,id))`); err != nil {
		return err
	}
	_, err := db.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS service_connections_owner_name_idx ON service_connections(scope_kind,scope_id,owner_type,owner_id,name)`)
	return err
}

func (s *Store) GetServiceConnection(ctx context.Context, scope models.Scope, owner models.ObjectiveOwner, id string) (*models.ServiceConnection, error) {
	return sqlstore.GetServiceConnection(ctx, s.db, "service_connections", scope, owner, id)
}

func (s *Store) FindServiceConnection(ctx context.Context, scope models.Scope, id string) (*models.ServiceConnection, error) {
	return sqlstore.FindServiceConnection(ctx, s.db, "service_connections", scope, id)
}

func (s *Store) ListServiceConnections(ctx context.Context, scope models.Scope, owner models.ObjectiveOwner) ([]*models.ServiceConnection, error) {
	return sqlstore.ListServiceConnections(ctx, s.db, "service_connections", scope, owner)
}

func (s *Store) SaveServiceConnection(ctx context.Context, c *models.ServiceConnection, expected int64) error {
	return sqlstore.SaveServiceConnection(ctx, s.db, "service_connections", c, expected)
}
