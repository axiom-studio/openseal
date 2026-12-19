// Package liveturn owns live turns. A live turn is a person's message posted
// the moment they start talking to a live model (the desktop app's Live
// engine), before any words: posting it starts its Run, so the Run's live
// session opens while they still speak and hears them itself. The session's
// transcript of what they said then fills the message in place (Confirm)
// while the Run goes on, or the turn is withdrawn when they said nothing
// (Withdraw): its Runs are canceled and it leaves every message listing.
//
// No call session is involved; a live turn is a plain channel message whose
// words arrive late.
package liveturn

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/callsession"
	"github.com/axiom-studio/openseal/pkg/runtime/conversation"
)

// Conversations reads a message and posts one, scheduling the Run it starts
// (the Engine's PostChannelMessage).
type Conversations interface {
	GetChannelMessage(ctx context.Context, scope models.Scope, conversationID, messageID string) (*models.ChannelMessage, error)
	PostChannelMessage(ctx context.Context, request conversation.PostChannelMessageRequest) (*models.ChannelMessageCommitResult, error)
}

// Store is what confirming and withdrawing change: the message in place, the
// user entry its Runs read, and the withdrawn turn's record (models.CallTurn
// with no session), which keeps it out of every listing.
type Store interface {
	ReviseChannelMessage(ctx context.Context, record models.ChannelMessageRevisionRecord) (*models.ChannelMessageCommitResult, error)
	GetCallTurn(ctx context.Context, scope models.Scope, conversationID, messageID string) (*models.CallTurn, error)
	SaveCallTurn(ctx context.Context, turn *models.CallTurn, expected int64) error
	conversation.MessageEntrySessions
}

type Service struct {
	store         Store
	conversations Conversations
	runs          callsession.RunStore
	canceller     callsession.RunCanceller
	now           func() time.Time
}

func New(store Store, conversations Conversations, runs callsession.RunStore, opts ...models.ServiceOption) (*Service, error) {
	if store == nil || conversations == nil || runs == nil {
		return nil, errors.New("live turns need a store, conversations and runs")
	}
	return &Service{store: store, conversations: conversations, runs: runs, canceller: callsession.NewRunCanceller(runs), now: models.ClockFrom(opts)}, nil
}

// PostRequest is a person starting to talk to a live model. The turn is a
// Reflex question with no words that asks for an answer.
type PostRequest struct {
	Scope             models.Scope
	ConversationID    string
	ExpectedRevision  int64
	Sender            models.ConversationParticipant
	SenderDisplayName string
	// LiveModel is the live model the Run's steps run on.
	LiveModel string
	// ServiceTier is the provider tier the host asks for ("" = default).
	ServiceTier string
	// SentFromComputerID is the person's computer whose app runs the live
	// session; the host sets it only after checking the computer is theirs.
	SentFromComputerID string
	Audience           models.ConversationAudience
	IdempotencyKey     string
}

// Post posts a live turn. Posting it again with the same idempotency key
// replays it, also once it was confirmed.
func (s *Service) Post(ctx context.Context, req PostRequest) (*models.ChannelMessageCommitResult, error) {
	return s.conversations.PostChannelMessage(ctx, conversation.PostChannelMessageRequest{
		Scope: req.Scope, ConversationID: req.ConversationID, ExpectedRevision: req.ExpectedRevision,
		Sender: req.Sender, SenderDisplayName: req.SenderDisplayName, Intent: models.MessageIntentQuestion,
		Audience: req.Audience, RequiresResponse: true, RunMode: models.RunModeReflex, LiveModel: req.LiveModel,
		ServiceTier: req.ServiceTier, SentFromComputerID: req.SentFromComputerID, Provisional: true,
		IdempotencyKey: req.IdempotencyKey,
	})
}

type ConfirmRequest struct {
	Scope          models.Scope
	ConversationID string
	MessageID      string
	// Sender is who confirms: only the person who posted the turn.
	Sender models.ConversationParticipant
	// Content is the live session's transcript of what they said.
	Content string
}

// confirmAttempts bounds re-reading the turn when a concurrent confirm of
// the same turn revised it first.
const confirmAttempts = 2

// Confirm fills a live turn with the person's words in place. The Run it
// started goes on; the user entry the Run read is rewritten, so later Runs
// read the words. Confirming again with the same words replays; other words
// are refused once the turn is settled.
func (s *Service) Confirm(ctx context.Context, req ConfirmRequest) (*models.ChannelMessage, error) {
	content := strings.TrimSpace(req.Content)
	if content == "" {
		return nil, fmt.Errorf("%w: a live turn is confirmed with the words said", models.ErrInvalidConversation)
	}
	for range confirmAttempts {
		message, err := s.liveTurn(ctx, req.Scope, req.ConversationID, req.MessageID, req.Sender)
		if err != nil {
			return nil, err
		}
		if err := s.refuseWithdrawn(ctx, message); err != nil {
			return nil, err
		}
		if !message.Provisional {
			if message.Content != content {
				return nil, models.ErrLiveTurnSettled
			}
			// A replay finishes what a failed confirm left undone.
			return message, s.reviseEntries(ctx, message)
		}
		next := models.CloneChannelMessage(message)
		next.Content, next.Provisional = content, false
		revised, err := s.store.ReviseChannelMessage(ctx, models.ChannelMessageRevisionRecord{
			Message: next, ExpectedRevision: message.Revision, UpdatedAt: s.now().UTC(),
		})
		if errors.Is(err, models.ErrRevisionConflict) {
			continue
		}
		if err != nil {
			return nil, err
		}
		return revised.Message, s.reviseEntries(ctx, revised.Message)
	}
	return nil, models.ErrRevisionConflict
}

type WithdrawRequest struct {
	Scope          models.Scope
	ConversationID string
	MessageID      string
	Sender         models.ConversationParticipant
}

// Withdraw drops a live turn the person said nothing in. Its Runs are
// canceled and it leaves every message listing. Withdrawing a withdrawn turn
// replays; a confirmed one is refused.
func (s *Service) Withdraw(ctx context.Context, req WithdrawRequest) (*models.CallTurn, error) {
	message, err := s.liveTurn(ctx, req.Scope, req.ConversationID, req.MessageID, req.Sender)
	if err != nil {
		return nil, err
	}
	if turn, err := s.withdrawnTurn(ctx, message); err != nil || turn != nil {
		return turn, err
	}
	if !message.Provisional {
		return nil, models.ErrLiveTurnSettled
	}
	// The Runs are canceled before the turn is hidden, so a failed cancel
	// leaves it visible and the host's retry cancels again.
	if err := s.canceller.CancelTurnRuns(ctx, message.Scope, message.ConversationID, []string{message.ID}, "The live turn was withdrawn."); err != nil {
		return nil, err
	}
	turn := &models.CallTurn{
		Scope: message.Scope, ConversationID: message.ConversationID, MessageID: message.ID,
		State: models.CallTurnWithdrawn, Revision: 1, UpdatedAt: s.now().UTC(),
	}
	err = s.store.SaveCallTurn(ctx, turn, 0)
	if errors.Is(err, models.ErrCallSessionConflict) {
		// A concurrent withdraw saved it first.
		existing, getErr := s.withdrawnTurn(ctx, message)
		if getErr != nil || existing != nil {
			return existing, getErr
		}
	}
	if err != nil {
		return nil, err
	}
	return turn, nil
}

// liveTurn reads a live turn of sender: one still waiting for its words, or
// one confirmed (the only messages revised in place). Any other message is
// not a live turn.
func (s *Service) liveTurn(ctx context.Context, scope models.Scope, conversationID, messageID string, sender models.ConversationParticipant) (*models.ChannelMessage, error) {
	message, err := s.conversations.GetChannelMessage(ctx, scope, strings.TrimSpace(conversationID), strings.TrimSpace(messageID))
	if errors.Is(err, models.ErrChannelMessageNotFound) || err == nil && message == nil {
		return nil, models.ErrLiveTurnNotFound
	}
	if err != nil {
		return nil, err
	}
	if message.Sender != sender || !message.IsLiveTurn() && message.Revision == 0 {
		return nil, models.ErrLiveTurnNotFound
	}
	return message, nil
}

// withdrawnTurn is the turn's record when it was withdrawn, nil otherwise.
func (s *Service) withdrawnTurn(ctx context.Context, message *models.ChannelMessage) (*models.CallTurn, error) {
	turn, err := s.store.GetCallTurn(ctx, message.Scope, message.ConversationID, message.ID)
	if errors.Is(err, models.ErrCallTurnNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if turn.State != models.CallTurnWithdrawn {
		return nil, fmt.Errorf("%w: message %s is a call turn", models.ErrLiveTurnNotFound, message.ID)
	}
	return turn, nil
}

func (s *Service) refuseWithdrawn(ctx context.Context, message *models.ChannelMessage) error {
	turn, err := s.withdrawnTurn(ctx, message)
	if err != nil {
		return err
	}
	if turn != nil {
		return models.ErrLiveTurnSettled
	}
	return nil
}

// runsPage is how many of the conversation's Runs one read takes.
const runsPage = 100

// reviseEntries rewrites the message's user entry in the session of every
// Run it started. Runs are read newest first and the read stops at the first
// one created before the message, which it cannot have started.
func (s *Service) reviseEntries(ctx context.Context, message *models.ChannelMessage) error {
	revised := map[string]bool{}
	for offset := 0; ; offset += runsPage {
		page, err := s.runs.ListAgentRuns(ctx, models.AgentRunFilter{
			Scope: message.Scope, ConversationID: message.ConversationID, IncludeDescendants: true,
			Order: models.AgentRunOrderCreatedDesc, Limit: runsPage, Offset: offset,
		})
		if err != nil {
			return err
		}
		for _, run := range page {
			if run.CreatedAt.Before(message.CreatedAt) {
				return nil
			}
			trigger, _ := run.Context[models.ConversationRunTriggerIDContextKey].(string)
			if trigger != message.ID || revised[run.SessionID] {
				continue
			}
			revised[run.SessionID] = true
			if err := conversation.ReviseMessageEntry(ctx, s.store, run, message, s.now().UTC()); err != nil {
				return err
			}
		}
		if len(page) < runsPage {
			return nil
		}
	}
}
