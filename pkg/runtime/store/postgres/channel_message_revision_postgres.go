package postgres

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/internal/sqlstore"
)

// channelMessageRevisionMigrationVersion adds the revision a message was
// last changed in place at, so change readers find revised messages without
// reading the whole conversation.
const channelMessageRevisionMigrationVersion int64 = 94

// migrateChannelMessageRevisions is PostgreSQL migration 94.
func (s *Store) migrateChannelMessageRevisions(ctx context.Context, tx *sql.Tx) error {
	applied, err := s.postgresMigrationApplied(ctx, tx, channelMessageRevisionMigrationVersion)
	if err != nil || applied {
		return err
	}
	messages := s.table("channel_messages")
	for _, statement := range []string{
		`ALTER TABLE ` + messages + ` ADD COLUMN IF NOT EXISTS revision BIGINT NOT NULL DEFAULT 0`,
		`CREATE INDEX IF NOT EXISTS channel_messages_revision_idx ON ` + messages + ` (scope_kind, scope_id, conversation_id, revision) WHERE revision > 0`,
	} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO `+s.table("schema_migrations")+`(version, name)
		VALUES ($1, 'channel message revisions') ON CONFLICT (version) DO NOTHING`, channelMessageRevisionMigrationVersion)
	return err
}

func (s *Store) rollbackChannelMessageRevisions(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `DROP INDEX IF EXISTS `+s.table("channel_messages_revision_idx")+`;
		ALTER TABLE `+s.table("channel_messages")+` DROP COLUMN IF EXISTS revision`)
	return err
}

func (s *Store) ReviseChannelMessage(ctx context.Context, record models.ChannelMessageRevisionRecord) (*models.ChannelMessageCommitResult, error) {
	if err := models.ValidateChannelMessageRevisionRecord(record); err != nil {
		return nil, err
	}
	next := models.CloneChannelMessage(record.Message)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	// Conversation row first, as a commit locks it, then the message.
	conversation, err := s.getPostgresConversation(ctx, tx, next.Scope, next.ConversationID, true)
	if err != nil {
		return nil, err
	}
	if conversation == nil {
		return nil, models.ErrConversationNotFound
	}
	stored, err := s.getPostgresChannelMessage(ctx, tx, next.Scope, next.ConversationID, next.ID, true)
	if err != nil {
		return nil, err
	}
	if err := models.CheckChannelMessageRevision(stored, record); err != nil {
		return nil, err
	}
	updated := models.CloneConversation(conversation)
	updated.Revision++
	updated.UpdatedAt = record.UpdatedAt.UTC()
	if err := s.updatePostgresConversationTx(ctx, tx, updated, conversation.Revision); err != nil {
		return nil, err
	}
	next.Revision = updated.Revision
	payload, err := json.Marshal(models.PersistedChannelMessage(next))
	if err != nil {
		return nil, err
	}
	result, err := tx.ExecContext(ctx, `UPDATE `+s.table("channel_messages")+` SET revision=$1, payload=$2::jsonb
		WHERE scope_kind=$3 AND scope_id=$4 AND conversation_id=$5 AND id=$6`,
		next.Revision, string(payload), next.Scope.Kind, next.Scope.ID, next.ConversationID, next.ID)
	if err := sqlstore.ExpectRevisionRow(result, err); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &models.ChannelMessageCommitResult{Conversation: updated, Message: next}, nil
}
