package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/axiom-studio/openseal/pkg/models"
)

// MaximumChatSearchPage bounds one page of SearchPersonChats.
const MaximumChatSearchPage = 20

// ChatSearchRequest finds one person's chats with one owner (an Agent or a
// Team): the owner's active conversations in which the person sent a
// message. A chat with no message from the person, such as one the owner
// started on its own, is not theirs to search.
//
// With Query it returns the chats whose title or messages match it, best
// first; without, the chats themselves, newest first or with Oldest oldest
// first. ConversationID keeps only that chat, so a host can check that a
// chat is the person's before reading it.
type ChatSearchRequest struct {
	Scope          models.Scope
	Owner          models.ObjectiveOwner
	Person         models.ConversationParticipant
	Query          string
	Oldest         bool
	ConversationID string
	Limit, Offset  int
}

// ChatSearchHit is a chat, and the message that matched when a message did.
// Hosts still apply message visibility before showing Message.
type ChatSearchHit struct {
	Conversation *models.Conversation
	Message      *models.ChannelMessage
}

func (s *Store) SearchPersonChats(ctx context.Context, req ChatSearchRequest) ([]ChatSearchHit, error) {
	req.Query = strings.TrimSpace(req.Query)
	if err := req.Scope.Validate(); err != nil {
		return nil, err
	}
	if req.Owner.Validate() != nil || req.Person.Validate() != nil || len(req.Query) > 256 ||
		req.Limit < 1 || req.Limit > MaximumChatSearchPage || req.Offset < 0 {
		return nil, fmt.Errorf("invalid chat search")
	}
	chats := `WITH chats AS (
			SELECT c.id, c.payload, c.created_at, c.updated_at FROM ` + s.table("conversations") + ` c
			WHERE c.scope_kind=$1 AND c.scope_id=$2 AND c.owner_type=$3 AND c.owner_id=$4 AND c.status='active'
			AND ($7 = '' OR c.id = $7)
			AND EXISTS (SELECT 1 FROM ` + s.table("channel_messages") + ` p WHERE p.scope_kind=c.scope_kind AND p.scope_id=c.scope_id
				AND p.conversation_id=c.id AND p.sender_type=$5 AND p.sender_id=$6))`
	args := []any{req.Scope.Kind, req.Scope.ID, string(req.Owner.Type), req.Owner.ID, string(req.Person.Type), req.Person.ID, req.ConversationID, req.Limit, req.Offset}
	var statement string
	if req.Query == "" {
		order := "DESC"
		if req.Oldest {
			order = "ASC"
		}
		statement = chats + ` SELECT payload, NULL::jsonb FROM chats ORDER BY created_at ` + order + `, id LIMIT $8 OFFSET $9`
	} else {
		search := `plainto_tsquery('simple', $10)`
		args = append(args, req.Query)
		statement = chats + ` SELECT chat, message FROM (
			SELECT ch.payload AS chat, NULL::jsonb AS message, ch.id AS chat_id, '' AS message_id,
				ts_rank_cd(to_tsvector('simple', coalesce(ch.payload->>'title', '')), ` + search + `)::float8 AS score, ch.updated_at AS at
			FROM chats ch WHERE to_tsvector('simple', coalesce(ch.payload->>'title', '')) @@ ` + search + `
			UNION ALL
			SELECT ch.payload, m.payload, ch.id, m.id,
				ts_rank_cd(to_tsvector('simple', coalesce(m.payload->>'content', '')), ` + search + `)::float8, m.created_at
			FROM ` + s.table("channel_messages") + ` m JOIN chats ch ON m.scope_kind=$1 AND m.scope_id=$2 AND m.conversation_id=ch.id
			WHERE to_tsvector('simple', coalesce(m.payload->>'content', '')) @@ ` + search + s.withoutWithdrawnCallTurns() + `
		) hits ORDER BY score DESC, at DESC, chat_id, message_id LIMIT $8 OFFSET $9`
	}
	rows, err := s.db.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	hits := make([]ChatSearchHit, 0, req.Limit)
	for rows.Next() {
		var chat, message []byte
		if err := rows.Scan(&chat, &message); err != nil {
			return nil, err
		}
		var hit ChatSearchHit
		hit.Conversation = &models.Conversation{}
		if err := json.Unmarshal(chat, hit.Conversation); err != nil {
			return nil, err
		}
		if message != nil {
			hit.Message = &models.ChannelMessage{}
			if err := json.Unmarshal(message, hit.Message); err != nil {
				return nil, err
			}
		}
		hits = append(hits, hit)
	}
	return hits, rows.Err()
}
