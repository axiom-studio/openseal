package sqlite

import (
	"context"
	"database/sql"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/internal/sqlstore"
)

const sqliteCallSessionSchema = `
		CREATE TABLE IF NOT EXISTS call_sessions (
			scope_kind TEXT NOT NULL, scope_id TEXT NOT NULL, conversation_id TEXT NOT NULL, id TEXT NOT NULL,
			status TEXT NOT NULL, revision INTEGER NOT NULL, started_at DATETIME NOT NULL,
			started_by_type TEXT NOT NULL, started_by_id TEXT NOT NULL, owner_type TEXT NOT NULL, owner_id TEXT NOT NULL, payload TEXT NOT NULL,
			PRIMARY KEY (scope_kind, scope_id, id)
		);
		CREATE INDEX IF NOT EXISTS call_sessions_conversation_idx ON call_sessions (scope_kind, scope_id, conversation_id, started_at);
		CREATE INDEX IF NOT EXISTS call_sessions_person_idx ON call_sessions (scope_kind, scope_id, started_by_type, started_by_id, started_at);
		CREATE INDEX IF NOT EXISTS call_sessions_owner_idx ON call_sessions (scope_kind, scope_id, owner_type, owner_id, started_at);
		CREATE TABLE IF NOT EXISTS call_turns (
			scope_kind TEXT NOT NULL, scope_id TEXT NOT NULL, conversation_id TEXT NOT NULL, message_id TEXT NOT NULL,
			call_session_id TEXT NOT NULL, state TEXT NOT NULL, revision INTEGER NOT NULL, updated_at DATETIME NOT NULL, payload TEXT NOT NULL,
			PRIMARY KEY (scope_kind, scope_id, conversation_id, message_id)
		);
		CREATE INDEX IF NOT EXISTS call_turns_state_idx ON call_turns (scope_kind, scope_id, conversation_id, state);
`

// sqliteWithoutWithdrawnCallTurns leaves withdrawn call turns out of a
// channel_messages listing.
const sqliteWithoutWithdrawnCallTurns = ` AND NOT EXISTS (SELECT 1 FROM call_turns WHERE call_turns.scope_kind = channel_messages.scope_kind
	AND call_turns.scope_id = channel_messages.scope_id AND call_turns.conversation_id = channel_messages.conversation_id
	AND call_turns.message_id = channel_messages.id AND call_turns.state = 'withdrawn')`

func migrateSQLiteCallSessions(db *sql.DB) error {
	_, err := db.Exec(sqliteCallSessionSchema)
	return err
}

func (s *Store) GetCallSession(ctx context.Context, scope models.Scope, id string) (*models.CallSession, error) {
	return sqlstore.GetCallSession(ctx, s.db, "call_sessions", scope, id)
}

func (s *Store) ListCallSessions(ctx context.Context, filter models.CallSessionFilter) ([]*models.CallSession, error) {
	return sqlstore.ListCallSessions(ctx, s.db, "call_sessions", filter)
}

func (s *Store) SaveCallSession(ctx context.Context, session *models.CallSession, expected int64) error {
	return sqlstore.SaveCallSession(ctx, s.db, "call_sessions", session, expected)
}

func (s *Store) GetCallTurn(ctx context.Context, scope models.Scope, conversationID, messageID string) (*models.CallTurn, error) {
	return sqlstore.GetCallTurn(ctx, s.db, "call_turns", scope, conversationID, messageID)
}

func (s *Store) ListCallTurns(ctx context.Context, scope models.Scope, conversationID string, state models.CallTurnState) ([]*models.CallTurn, error) {
	return sqlstore.ListCallTurns(ctx, s.db, "call_turns", scope, conversationID, state)
}

func (s *Store) SaveCallTurn(ctx context.Context, turn *models.CallTurn, expected int64) error {
	return sqlstore.SaveCallTurn(ctx, s.db, "call_turns", turn, expected)
}
