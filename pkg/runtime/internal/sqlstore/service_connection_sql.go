package sqlstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/axiom-studio/openseal/pkg/models"
)

func GetServiceConnection(ctx context.Context, db *sql.DB, table string, scope models.Scope, owner models.ObjectiveOwner, id string) (*models.ServiceConnection, error) {
	if scope.Validate() != nil || owner.Validate() != nil {
		return nil, models.ErrInvalidServiceConnection
	}
	return scanServiceConnection(db.QueryRowContext(ctx, `SELECT payload FROM `+table+` WHERE scope_kind=$1 AND scope_id=$2 AND owner_type=$3 AND owner_id=$4 AND id=$5`,
		scope.Kind, scope.ID, string(owner.Type), owner.ID, id))
}

// FindServiceConnection reads a connection by its ID alone.
func FindServiceConnection(ctx context.Context, db *sql.DB, table string, scope models.Scope, id string) (*models.ServiceConnection, error) {
	if scope.Validate() != nil {
		return nil, models.ErrInvalidServiceConnection
	}
	return scanServiceConnection(db.QueryRowContext(ctx, `SELECT payload FROM `+table+` WHERE scope_kind=$1 AND scope_id=$2 AND id=$3`, scope.Kind, scope.ID, id))
}

func scanServiceConnection(row *sql.Row) (*models.ServiceConnection, error) {
	var payload []byte
	err := row.Scan(&payload)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, models.ErrServiceConnectionNotFound
	}
	if err != nil {
		return nil, err
	}
	var c models.ServiceConnection
	if err := json.Unmarshal(payload, &c); err != nil {
		return nil, err
	}
	return &c, nil
}

func ListServiceConnections(ctx context.Context, db *sql.DB, table string, scope models.Scope, owner models.ObjectiveOwner) ([]*models.ServiceConnection, error) {
	if scope.Validate() != nil || owner.Validate() != nil {
		return nil, models.ErrInvalidServiceConnection
	}
	rows, err := db.QueryContext(ctx, `SELECT payload FROM `+table+` WHERE scope_kind=$1 AND scope_id=$2 AND owner_type=$3 AND owner_id=$4 ORDER BY name`,
		scope.Kind, scope.ID, string(owner.Type), owner.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []*models.ServiceConnection{}
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			return nil, err
		}
		var c models.ServiceConnection
		if err := json.Unmarshal(payload, &c); err != nil {
			return nil, err
		}
		result = append(result, &c)
	}
	return result, rows.Err()
}

// SaveServiceConnection creates (expected 0) or replaces a connection. Its
// owner and name never change: an update naming another is a conflict.
func SaveServiceConnection(ctx context.Context, db *sql.DB, table string, c *models.ServiceConnection, expected int64) error {
	if err := c.Validate(); err != nil {
		return err
	}
	if expected < 0 || c.Revision != expected+1 {
		return models.ErrServiceConnectionConflict
	}
	payload, err := json.Marshal(c)
	if err != nil {
		return err
	}
	var result sql.Result
	if expected == 0 {
		result, err = db.ExecContext(ctx, `INSERT INTO `+table+`(scope_kind,scope_id,owner_type,owner_id,id,name,revision,created_at,payload) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9) ON CONFLICT DO NOTHING`,
			c.Scope.Kind, c.Scope.ID, string(c.Owner.Type), c.Owner.ID, c.ID, c.Name, c.Revision, c.CreatedAt, string(payload))
	} else {
		result, err = db.ExecContext(ctx, `UPDATE `+table+` SET revision=$1,payload=$2 WHERE scope_kind=$3 AND scope_id=$4 AND owner_type=$5 AND owner_id=$6 AND id=$7 AND name=$8 AND revision=$9`,
			c.Revision, string(payload), c.Scope.Kind, c.Scope.ID, string(c.Owner.Type), c.Owner.ID, c.ID, c.Name, expected)
	}
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return models.ErrServiceConnectionConflict
	}
	return nil
}
