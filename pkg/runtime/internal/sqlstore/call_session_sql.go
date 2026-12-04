package sqlstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/axiom-studio/openseal/pkg/models"
)

// Call sessions and call turns, shared by the SQLite and PostgreSQL stores
// (both take $n placeholders). Records are JSON payloads; the columns are
// what queries filter on.

func GetCallSession(ctx context.Context, db *sql.DB, table string, scope models.Scope, id string) (*models.CallSession, error) {
	if scope.Validate() != nil {
		return nil, models.ErrInvalidCallSession
	}
	var payload []byte
	err := db.QueryRowContext(ctx, `SELECT payload FROM `+table+` WHERE scope_kind=$1 AND scope_id=$2 AND id=$3`, scope.Kind, scope.ID, id).Scan(&payload)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, models.ErrCallSessionNotFound
	}
	if err != nil {
		return nil, err
	}
	var session models.CallSession
	if err := json.Unmarshal(payload, &session); err != nil {
		return nil, err
	}
	return &session, nil
}

func ListCallSessions(ctx context.Context, db *sql.DB, table string, filter models.CallSessionFilter) ([]*models.CallSession, error) {
	if err := filter.Validate(); err != nil {
		return nil, err
	}
	query := `SELECT payload FROM ` + table + ` WHERE scope_kind=$1 AND scope_id=$2`
	args := []interface{}{filter.Scope.Kind, filter.Scope.ID}
	// where adds a condition whose %d verbs number its values' placeholders.
	where := func(clause string, values ...interface{}) {
		positions := make([]interface{}, len(values))
		for i, value := range values {
			args = append(args, value)
			positions[i] = len(args)
		}
		query += " AND " + fmt.Sprintf(clause, positions...)
	}
	if filter.ConversationID != "" {
		where("conversation_id=$%d", filter.ConversationID)
	}
	if filter.StartedBy != nil {
		where("started_by_type=$%d AND started_by_id=$%d", string(filter.StartedBy.Type), filter.StartedBy.ID)
	}
	if filter.Owner != nil {
		where("owner_type=$%d AND owner_id=$%d", string(filter.Owner.Type), filter.Owner.ID)
	}
	if filter.Before != nil {
		at := filter.Before.StartedAt.UTC()
		where("(started_at < $%d OR (started_at = $%d AND id < $%d))", at, at, filter.Before.ID)
	}
	args = append(args, filter.Limit)
	query += fmt.Sprintf(" ORDER BY started_at DESC, id DESC LIMIT $%d", len(args))
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	sessions := []*models.CallSession{}
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			return nil, err
		}
		var session models.CallSession
		if err := json.Unmarshal(payload, &session); err != nil {
			return nil, err
		}
		sessions = append(sessions, &session)
	}
	return sessions, rows.Err()
}

// SaveCallSession creates (expected 0) or replaces a session. Its
// conversation never changes.
func SaveCallSession(ctx context.Context, db *sql.DB, table string, session *models.CallSession, expected int64) error {
	if err := session.Validate(); err != nil {
		return err
	}
	if expected < 0 || session.Revision != expected+1 {
		return models.ErrCallSessionConflict
	}
	payload, err := json.Marshal(session)
	if err != nil {
		return err
	}
	var result sql.Result
	if expected == 0 {
		result, err = db.ExecContext(ctx, `INSERT INTO `+table+`(scope_kind,scope_id,conversation_id,id,status,revision,started_at,started_by_type,started_by_id,owner_type,owner_id,payload)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12) ON CONFLICT DO NOTHING`,
			session.Scope.Kind, session.Scope.ID, session.ConversationID, session.ID, string(session.Status), session.Revision, session.StartedAt.UTC(),
			string(session.StartedBy.Type), session.StartedBy.ID, string(session.Owner.Type), session.Owner.ID, string(payload))
	} else {
		result, err = db.ExecContext(ctx, `UPDATE `+table+` SET status=$1,revision=$2,payload=$3 WHERE scope_kind=$4 AND scope_id=$5 AND conversation_id=$6 AND id=$7 AND revision=$8`,
			string(session.Status), session.Revision, string(payload), session.Scope.Kind, session.Scope.ID, session.ConversationID, session.ID, expected)
	}
	return oneCallRecordChanged(result, err)
}

func GetCallTurn(ctx context.Context, db *sql.DB, table string, scope models.Scope, conversationID, messageID string) (*models.CallTurn, error) {
	if scope.Validate() != nil {
		return nil, models.ErrInvalidCallSession
	}
	var payload []byte
	err := db.QueryRowContext(ctx, `SELECT payload FROM `+table+` WHERE scope_kind=$1 AND scope_id=$2 AND conversation_id=$3 AND message_id=$4`,
		scope.Kind, scope.ID, conversationID, messageID).Scan(&payload)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, models.ErrCallTurnNotFound
	}
	if err != nil {
		return nil, err
	}
	var turn models.CallTurn
	if err := json.Unmarshal(payload, &turn); err != nil {
		return nil, err
	}
	return &turn, nil
}

func ListCallTurns(ctx context.Context, db *sql.DB, table string, scope models.Scope, conversationID string, state models.CallTurnState) ([]*models.CallTurn, error) {
	if scope.Validate() != nil {
		return nil, models.ErrInvalidCallSession
	}
	rows, err := db.QueryContext(ctx, `SELECT payload FROM `+table+` WHERE scope_kind=$1 AND scope_id=$2 AND conversation_id=$3 AND state=$4 ORDER BY updated_at, message_id`,
		scope.Kind, scope.ID, conversationID, string(state))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	turns := []*models.CallTurn{}
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			return nil, err
		}
		var turn models.CallTurn
		if err := json.Unmarshal(payload, &turn); err != nil {
			return nil, err
		}
		turns = append(turns, &turn)
	}
	return turns, rows.Err()
}

// SaveCallTurn creates (expected 0) or replaces a turn. Its session never
// changes.
func SaveCallTurn(ctx context.Context, db *sql.DB, table string, turn *models.CallTurn, expected int64) error {
	if err := turn.Validate(); err != nil {
		return err
	}
	if expected < 0 || turn.Revision != expected+1 {
		return models.ErrCallSessionConflict
	}
	payload, err := json.Marshal(turn)
	if err != nil {
		return err
	}
	var result sql.Result
	if expected == 0 {
		result, err = db.ExecContext(ctx, `INSERT INTO `+table+`(scope_kind,scope_id,conversation_id,message_id,call_session_id,state,revision,updated_at,payload) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9) ON CONFLICT DO NOTHING`,
			turn.Scope.Kind, turn.Scope.ID, turn.ConversationID, turn.MessageID, turn.CallSessionID, string(turn.State), turn.Revision, turn.UpdatedAt, string(payload))
	} else {
		result, err = db.ExecContext(ctx, `UPDATE `+table+` SET state=$1,revision=$2,updated_at=$3,payload=$4 WHERE scope_kind=$5 AND scope_id=$6 AND conversation_id=$7 AND message_id=$8 AND call_session_id=$9 AND revision=$10`,
			string(turn.State), turn.Revision, turn.UpdatedAt, string(payload), turn.Scope.Kind, turn.Scope.ID, turn.ConversationID, turn.MessageID, turn.CallSessionID, expected)
	}
	return oneCallRecordChanged(result, err)
}

func oneCallRecordChanged(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return models.ErrCallSessionConflict
	}
	return nil
}
