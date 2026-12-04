package postgres

import (
	"context"
	"database/sql"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/internal/sqlstore"
)

// callSessionMigrationVersion adds call sessions and the state of their
// provisional turns.
const callSessionMigrationVersion int64 = 92

// migrateCallSessions is PostgreSQL migration 92.
func (s *Store) migrateCallSessions(ctx context.Context, tx *sql.Tx) error {
	applied, err := s.postgresMigrationApplied(ctx, tx, callSessionMigrationVersion)
	if err != nil || applied {
		return err
	}
	sessions, turns := s.table("call_sessions"), s.table("call_turns")
	for _, statement := range []string{
		`CREATE TABLE IF NOT EXISTS ` + sessions + ` (
			scope_kind TEXT NOT NULL, scope_id TEXT NOT NULL, conversation_id TEXT NOT NULL, id TEXT NOT NULL,
			status TEXT NOT NULL, revision BIGINT NOT NULL, started_at TIMESTAMPTZ NOT NULL,
			started_by_type TEXT NOT NULL, started_by_id TEXT NOT NULL, owner_type TEXT NOT NULL, owner_id TEXT NOT NULL, payload JSONB NOT NULL,
			PRIMARY KEY (scope_kind, scope_id, id), CHECK (revision > 0)
		)`,
		`CREATE INDEX IF NOT EXISTS call_sessions_conversation_idx ON ` + sessions + ` (scope_kind, scope_id, conversation_id, started_at)`,
		`CREATE INDEX IF NOT EXISTS call_sessions_person_idx ON ` + sessions + ` (scope_kind, scope_id, started_by_type, started_by_id, started_at)`,
		`CREATE INDEX IF NOT EXISTS call_sessions_owner_idx ON ` + sessions + ` (scope_kind, scope_id, owner_type, owner_id, started_at)`,
		`CREATE TABLE IF NOT EXISTS ` + turns + ` (
			scope_kind TEXT NOT NULL, scope_id TEXT NOT NULL, conversation_id TEXT NOT NULL, message_id TEXT NOT NULL,
			call_session_id TEXT NOT NULL, state TEXT NOT NULL, revision BIGINT NOT NULL, updated_at TIMESTAMPTZ NOT NULL, payload JSONB NOT NULL,
			PRIMARY KEY (scope_kind, scope_id, conversation_id, message_id), CHECK (revision > 0)
		)`,
		`CREATE INDEX IF NOT EXISTS call_turns_state_idx ON ` + turns + ` (scope_kind, scope_id, conversation_id, state)`,
	} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO `+s.table("schema_migrations")+`(version,name) VALUES($1,'call sessions') ON CONFLICT(version) DO NOTHING`, callSessionMigrationVersion)
	return err
}

// withoutWithdrawnCallTurns leaves withdrawn call turns out of a
// channel_messages listing aliased m.
func (s *Store) withoutWithdrawnCallTurns() string {
	return ` AND NOT EXISTS (SELECT 1 FROM ` + s.table("call_turns") + ` t WHERE t.scope_kind = m.scope_kind AND t.scope_id = m.scope_id
		AND t.conversation_id = m.conversation_id AND t.message_id = m.id AND t.state = 'withdrawn')`
}

func (s *Store) GetCallSession(ctx context.Context, scope models.Scope, id string) (*models.CallSession, error) {
	return sqlstore.GetCallSession(ctx, s.db, s.table("call_sessions"), scope, id)
}

func (s *Store) ListCallSessions(ctx context.Context, filter models.CallSessionFilter) ([]*models.CallSession, error) {
	return sqlstore.ListCallSessions(ctx, s.db, s.table("call_sessions"), filter)
}

func (s *Store) SaveCallSession(ctx context.Context, session *models.CallSession, expected int64) error {
	return sqlstore.SaveCallSession(ctx, s.db, s.table("call_sessions"), session, expected)
}

func (s *Store) GetCallTurn(ctx context.Context, scope models.Scope, conversationID, messageID string) (*models.CallTurn, error) {
	return sqlstore.GetCallTurn(ctx, s.db, s.table("call_turns"), scope, conversationID, messageID)
}

func (s *Store) ListCallTurns(ctx context.Context, scope models.Scope, conversationID string, state models.CallTurnState) ([]*models.CallTurn, error) {
	return sqlstore.ListCallTurns(ctx, s.db, s.table("call_turns"), scope, conversationID, state)
}

func (s *Store) SaveCallTurn(ctx context.Context, turn *models.CallTurn, expected int64) error {
	return sqlstore.SaveCallTurn(ctx, s.db, s.table("call_turns"), turn, expected)
}
