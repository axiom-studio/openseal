package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/internal/sqlstore"
)

// migrateChannelMessageRevisionsSQLite mirrors PostgreSQL migration 94: the
// revision a message was last changed in place at, so change readers find
// revised messages without reading the whole conversation.
func migrateChannelMessageRevisionsSQLite(db *sql.DB) error {
	exists, err := sqliteColumnExists(db, "channel_messages", "revision")
	if err != nil {
		return err
	}
	if !exists {
		if _, err := db.Exec(`ALTER TABLE channel_messages ADD COLUMN revision INTEGER NOT NULL DEFAULT 0`); err != nil {
			return err
		}
	}
	_, err = db.Exec(`CREATE INDEX IF NOT EXISTS idx_channel_messages_revision
		ON channel_messages(scope_kind, scope_id, conversation_id, revision) WHERE revision > 0`)
	return err
}

func (s *Store) ReviseChannelMessage(ctx context.Context, record models.ChannelMessageRevisionRecord) (*models.ChannelMessageCommitResult, error) {
	if err := models.ValidateChannelMessageRevisionRecord(record); err != nil {
		return nil, err
	}
	next := models.CloneChannelMessage(record.Message)
	var updated *models.Conversation
	err := s.withImmediateTx(ctx, func(conn *sql.Conn) error {
		conversation, err := getSQLiteConversation(ctx, conn, next.Scope, next.ConversationID)
		if err != nil {
			return err
		}
		if conversation == nil {
			return models.ErrConversationNotFound
		}
		stored, err := getSQLiteChannelMessage(ctx, conn, next.Scope, next.ConversationID, next.ID)
		if err != nil {
			return err
		}
		if err := models.CheckChannelMessageRevision(stored, record); err != nil {
			return err
		}
		updated = models.CloneConversation(conversation)
		updated.Revision++
		updated.UpdatedAt = record.UpdatedAt.UTC()
		if err := updateSQLiteConversation(ctx, conn, updated, conversation.Revision); err != nil {
			return err
		}
		next.Revision = updated.Revision
		payload, err := json.Marshal(models.PersistedChannelMessage(next))
		if err != nil {
			return err
		}
		result, err := conn.ExecContext(ctx, `UPDATE channel_messages SET revision = ?, payload = ?
			WHERE scope_kind = ? AND scope_id = ? AND conversation_id = ? AND id = ?`,
			next.Revision, string(payload), next.Scope.Kind, next.Scope.ID, next.ConversationID, next.ID)
		return sqlstore.ExpectRevisionRow(result, err)
	})
	if err != nil {
		return nil, err
	}
	return &models.ChannelMessageCommitResult{Conversation: updated, Message: next}, nil
}
