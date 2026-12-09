package conversation

import (
	"context"
	"errors"
	"time"
	"unicode/utf8"

	"github.com/axiom-studio/openseal/pkg/models"
)

// HistoryReadStore must enforce Viewer on both reads. This is a
// provider-neutral kernel contract; hosts derive scope/owner/viewer from a run.
type HistoryReadStore interface {
	GetConversation(context.Context, models.Scope, string) (*models.Conversation, error)
	ListChannelMessages(context.Context, models.ChannelMessageFilter) ([]*models.ChannelMessage, error)
	GetVisibleChannelMessage(context.Context, models.Scope, string, string, models.ConversationViewer) (*models.ChannelMessage, error)
}

type HistoryReadRequest struct {
	// ConversationID names another chat to read, one search_chats found;
	// the host decides whether the Run may read it and passes the chat to
	// ReadConversationHistory. "" is the Run's own chat.
	ConversationID string `json:"conversationId,omitempty"`
	MessageID      string `json:"messageId,omitempty"`
	BeforeSequence int64  `json:"beforeSequence,omitempty"`
	AfterSequence  *int64 `json:"afterSequence,omitempty"`
	OffsetBytes    int    `json:"offsetBytes,omitempty"`
	Limit          int    `json:"limit,omitempty"`
}

type HistoryExcerpt struct {
	CreatedAt        time.Time                        `json:"createdAt"`
	Intent           models.ConversationMessageIntent `json:"intent"`
	ReplyToMessageID string                           `json:"replyToMessageId,omitempty"`
	Quote            *models.ChannelMessageQuote      `json:"quote,omitempty"`
	ID               string                           `json:"id"`
	Sequence         int64                            `json:"sequence"`
	Sender           models.ConversationParticipant   `json:"sender"`
	Content          string                           `json:"content"`
	OffsetBytes      int                              `json:"offsetBytes"`
	NextOffsetBytes  *int                             `json:"nextOffsetBytes,omitempty"`
	References       []models.ConversationReference   `json:"references,omitempty"`
}

type HistoryReadResult struct {
	Messages           []HistoryExcerpt `json:"messages"`
	NextBeforeSequence int64            `json:"nextBeforeSequence,omitempty"`
	NextAfterSequence  int64            `json:"nextAfterSequence,omitempty"`
}

// ReadConversationHistory returns bounded excerpts of durable originals, not a
// synthesized recollection. Paging offsets are UTF-8 byte boundaries. Hidden
// messages and their identifiers are never included in cursors or results.
func ReadConversationHistory(ctx context.Context, store HistoryReadStore, scope models.Scope, owner models.ObjectiveOwner, conversationID string, viewer models.ConversationViewer, request HistoryReadRequest, trustedThreadRoot ...string) (*HistoryReadResult, error) {
	denied := errors.New("conversation history is unavailable to this run")
	if store == nil || scope.Validate() != nil || owner.Validate() != nil || viewer.Validate() != nil || conversationID == "" {
		return nil, denied
	}
	if request.Limit < 0 || request.Limit > 10 || request.BeforeSequence < 0 || request.OffsetBytes < 0 || request.MessageID == "" && request.OffsetBytes != 0 || request.MessageID != "" && request.BeforeSequence != 0 {
		return nil, errors.New("invalid history page")
	}
	forward := request.AfterSequence != nil
	var after int64
	if forward {
		after = *request.AfterSequence
		if after < 0 || request.BeforeSequence != 0 || request.MessageID != "" {
			return nil, errors.New("invalid history page")
		}
	}
	conversation, err := store.GetConversation(ctx, scope, conversationID)
	if err != nil || conversation == nil || conversation.ID != conversationID || conversation.Scope != scope || conversation.Owner != owner {
		return nil, denied
	}
	threadRoot := ""
	if len(trustedThreadRoot) > 0 {
		threadRoot = trustedThreadRoot[0]
	}
	if threadRoot != "" {
		if !models.IsValidOpaqueIdentifier(threadRoot, 128) {
			return nil, denied
		}
		root, err := store.GetVisibleChannelMessage(ctx, scope, conversationID, threadRoot, viewer)
		if err != nil || root == nil || root.ID != threadRoot || root.Scope != scope || root.ConversationID != conversationID || root.ThreadRootID != "" && root.ThreadRootID != root.ID {
			return nil, denied
		}
	}
	var messages []*models.ChannelMessage
	limit := request.Limit
	if limit == 0 {
		limit = 5
	}
	if request.MessageID != "" {
		message, err := store.GetVisibleChannelMessage(ctx, scope, conversationID, request.MessageID, viewer)
		if err != nil || message == nil || threadRoot != "" && message.ID != threadRoot && message.ThreadRootID != threadRoot {
			return nil, denied
		}
		messages = []*models.ChannelMessage{message}
	} else {
		messages, err = store.ListChannelMessages(ctx, models.ChannelMessageFilter{Scope: scope, ConversationID: conversationID, ThreadRootID: threadRoot, Viewer: &viewer, BeforeSequence: request.BeforeSequence, AfterSequence: after, Descending: !forward, Limit: limit + 1})
		if err != nil {
			return nil, denied
		}
	}
	result := &HistoryReadResult{Messages: make([]HistoryExcerpt, 0)}
	if len(messages) > limit {
		messages = messages[:limit]
		if messages[len(messages)-1] == nil {
			return nil, denied
		}
		if forward {
			result.NextAfterSequence = messages[len(messages)-1].Sequence
		} else {
			result.NextBeforeSequence = messages[len(messages)-1].Sequence
		}
	}
	for _, message := range messages {
		if message == nil || message.Scope != scope || message.ConversationID != conversationID || !models.CanViewChannelMessage(message, viewer) {
			return nil, denied
		}
		start := request.OffsetBytes
		if start > len(message.Content) || start < len(message.Content) && !utf8.RuneStart(message.Content[start]) {
			return nil, errors.New("invalid history byte offset")
		}
		end := min(len(message.Content), start+4096)
		for end < len(message.Content) && !utf8.RuneStart(message.Content[end]) {
			end--
		}
		excerpt := HistoryExcerpt{CreatedAt: message.CreatedAt, Intent: message.Intent, ReplyToMessageID: message.ReplyToMessageID, Quote: models.CloneChannelMessageQuote(message.Quote), ID: message.ID, Sequence: message.Sequence, Sender: message.Sender, Content: message.Content[start:end], OffsetBytes: start, References: append([]models.ConversationReference(nil), message.References...)}
		if end < len(message.Content) {
			next := end
			excerpt.NextOffsetBytes = &next
		}
		result.Messages = append(result.Messages, excerpt)
	}
	return result, nil
}
