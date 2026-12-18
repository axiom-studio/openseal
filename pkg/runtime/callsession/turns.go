package callsession

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/conversation"
)

// A turn is what one speaker said, posted as a spoken message of the
// session. A provisional turn is posted on a stable partial, before the
// speaker finished: its Run starts thinking at once, but every action and
// its reply wait (Hold) until the turn is confirmed. Confirming with other
// words cancels that Run and posts the turn again with the committed words;
// withdrawing cancels the Run and hides the turn from every reader. Tokens
// the canceled Run spent are charged like any Run's.

// spokenResponseMode is the response mode of every turn: it is said, and
// its reply is spoken.
const spokenResponseMode = "spoken"

type TurnRequest struct {
	CallSessionID string
	// Message is the turn as heard: sender, words, audience and mentions.
	// The session sets its id, the spoken response mode, its service tier
	// and Provisional.
	Message     conversation.PostChannelMessageRequest
	Provisional bool
}

// PostTurn posts a turn of an active session.
func (s *Service) PostTurn(ctx context.Context, req TurnRequest) (*models.ChannelMessageCommitResult, error) {
	session, err := s.session(ctx, req.Message.Scope, req.Message.ConversationID, req.CallSessionID)
	if err != nil {
		return nil, err
	}
	if session.Status != models.CallSessionActive {
		return nil, models.ErrCallSessionEnded
	}
	message := req.Message
	message.CallSessionID, message.ResponseMode, message.Provisional = session.ID, spokenResponseMode, req.Provisional
	message.ServiceTier, message.SentFromComputerID = session.ServiceTier, session.SentFromComputerID
	if req.Provisional {
		// The turn record exists before the message, so the Run the message
		// starts always finds what to wait on.
		key := strings.TrimSpace(message.IdempotencyKey)
		if key == "" {
			return nil, fmt.Errorf("%w: message idempotency key is required", models.ErrInvalidConversation)
		}
		if message.ID == "" {
			message.ID = models.StableConversationID(message.Scope, key, "message")
		}
		if err := s.openTurn(ctx, session, message.ID); err != nil {
			return nil, err
		}
	}
	return s.conversations.PostChannelMessage(ctx, message)
}

func (s *Service) openTurn(ctx context.Context, session *models.CallSession, messageID string) error {
	existing, err := s.store.GetCallTurn(ctx, session.Scope, session.ConversationID, messageID)
	switch {
	case err == nil:
		if existing.CallSessionID != session.ID {
			return fmt.Errorf("%w: message %s is a turn of another session", models.ErrCallSessionConflict, messageID)
		}
		return nil
	case !errors.Is(err, models.ErrCallTurnNotFound):
		return err
	}
	return s.store.SaveCallTurn(ctx, &models.CallTurn{
		Scope: session.Scope, ConversationID: session.ConversationID, CallSessionID: session.ID, MessageID: messageID,
		State: models.CallTurnProvisional, Revision: 1, UpdatedAt: s.now().UTC(),
	}, 0)
}

type ConfirmRequest struct {
	Scope          models.Scope
	ConversationID string
	CallSessionID  string
	MessageID      string
	// Content is the committed words.
	Content string
}

type ConfirmResult struct {
	Turn *models.CallTurn `json:"turn"`
	// Message is the turn that stands: the provisional message when the
	// words matched, else the one posted with the committed words.
	Message  *models.ChannelMessage `json:"message"`
	Replaced bool                   `json:"replaced"`
}

// Confirm settles a provisional turn with the committed words. Confirming
// again with the same words replays.
func (s *Service) Confirm(ctx context.Context, req ConfirmRequest) (*ConfirmResult, error) {
	turn, message, err := s.turn(ctx, req.Scope, req.ConversationID, req.CallSessionID, req.MessageID)
	if err != nil {
		return nil, err
	}
	content := strings.TrimSpace(req.Content)
	switch turn.State {
	case models.CallTurnConfirmed:
		if message.Content != content {
			return nil, models.ErrCallTurnSettled
		}
		return &ConfirmResult{Turn: turn, Message: message}, nil
	case models.CallTurnWithdrawn:
		return s.replayedReplacement(ctx, turn, content)
	}
	if message.Content == content {
		confirmed, err := s.settle(ctx, turn, models.CallTurnConfirmed, "")
		if err != nil {
			return nil, err
		}
		return &ConfirmResult{Turn: confirmed, Message: message}, nil
	}
	return s.replace(ctx, turn, message, content)
}

// replace cancels the provisional turn's Runs, posts the committed words as
// a settled turn and records the provisional one as withdrawn by it. The
// Runs are canceled first so a held action never runs on the old words.
func (s *Service) replace(ctx context.Context, turn *models.CallTurn, provisional *models.ChannelMessage, content string) (*ConfirmResult, error) {
	if err := s.runs.CancelTurnRuns(ctx, turn.Scope, turn.ConversationID, []string{turn.MessageID}, "The call turn was withdrawn."); err != nil {
		return nil, err
	}
	posted, err := s.postReplacement(ctx, provisional, content)
	if err != nil {
		return nil, err
	}
	withdrawn, err := s.settle(ctx, turn, models.CallTurnWithdrawn, posted.ID)
	if err != nil {
		return nil, err
	}
	return &ConfirmResult{Turn: withdrawn, Message: posted, Replaced: true}, nil
}

// replacementAttempts bounds re-reading the conversation revision while
// other messages land.
const replacementAttempts = 3

func (s *Service) postReplacement(ctx context.Context, provisional *models.ChannelMessage, content string) (*models.ChannelMessage, error) {
	for range replacementAttempts {
		current, err := s.conversations.GetConversation(ctx, provisional.Scope, provisional.ConversationID)
		if err != nil {
			return nil, err
		}
		result, err := s.conversations.PostChannelMessage(ctx, conversation.PostChannelMessageRequest{
			Scope: provisional.Scope, ConversationID: provisional.ConversationID, ExpectedRevision: current.Revision,
			Sender: provisional.Sender, SenderDisplayName: provisional.SenderDisplayName, Intent: provisional.Intent, Content: content,
			ResponseMode: spokenResponseMode, ServiceTier: provisional.ServiceTier, SentFromComputerID: provisional.SentFromComputerID, RunMode: provisional.RunMode, Audience: provisional.Audience, Mentions: provisional.Mentions, References: provisional.References,
			RequiresResponse: provisional.RequiresResponse, CallSessionID: provisional.CallSessionID,
			IdempotencyKey: replacementKey(provisional.IdempotencyKey),
		})
		if err == nil {
			return result.Message, nil
		}
		if !errors.Is(err, models.ErrRevisionConflict) {
			return nil, err
		}
	}
	return nil, models.ErrRevisionConflict
}

func replacementKey(provisionalKey string) string {
	return provisionalKey + ":committed"
}

func (s *Service) replayedReplacement(ctx context.Context, turn *models.CallTurn, content string) (*ConfirmResult, error) {
	if turn.ReplacedByMessageID == "" {
		return nil, models.ErrCallTurnSettled
	}
	replacement, err := s.conversations.GetChannelMessage(ctx, turn.Scope, turn.ConversationID, turn.ReplacedByMessageID)
	if err != nil {
		return nil, err
	}
	if replacement.Content != content {
		return nil, models.ErrCallTurnSettled
	}
	return &ConfirmResult{Turn: turn, Message: replacement, Replaced: true}, nil
}

type WithdrawRequest struct {
	Scope          models.Scope
	ConversationID string
	CallSessionID  string
	MessageID      string
}

// Withdraw drops a provisional turn: speech went on, or the words were
// noise. Its Runs are canceled and it leaves every message listing.
// Withdrawing a withdrawn turn replays.
func (s *Service) Withdraw(ctx context.Context, req WithdrawRequest) (*models.CallTurn, error) {
	turn, _, err := s.turn(ctx, req.Scope, req.ConversationID, req.CallSessionID, req.MessageID)
	if err != nil {
		return nil, err
	}
	switch turn.State {
	case models.CallTurnWithdrawn:
		return turn, nil
	case models.CallTurnConfirmed:
		return nil, models.ErrCallTurnSettled
	}
	return s.withdraw(ctx, turn)
}

func (s *Service) withdraw(ctx context.Context, turn *models.CallTurn) (*models.CallTurn, error) {
	if err := s.runs.CancelTurnRuns(ctx, turn.Scope, turn.ConversationID, []string{turn.MessageID}, "The call turn was withdrawn."); err != nil {
		return nil, err
	}
	return s.settle(ctx, turn, models.CallTurnWithdrawn, "")
}

// withdrawOpenTurns withdraws the session's turns still provisional.
func (s *Service) withdrawOpenTurns(ctx context.Context, session *models.CallSession) error {
	open, err := s.store.ListCallTurns(ctx, session.Scope, session.ConversationID, models.CallTurnProvisional)
	if err != nil {
		return err
	}
	for _, turn := range open {
		if turn.CallSessionID != session.ID {
			continue
		}
		if _, err := s.withdraw(ctx, turn); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) turn(ctx context.Context, scope models.Scope, conversationID, callSessionID, messageID string) (*models.CallTurn, *models.ChannelMessage, error) {
	turn, err := s.store.GetCallTurn(ctx, scope, conversationID, messageID)
	if err != nil {
		return nil, nil, err
	}
	if turn.CallSessionID != callSessionID {
		return nil, nil, models.ErrCallTurnNotFound
	}
	message, err := s.conversations.GetChannelMessage(ctx, scope, conversationID, messageID)
	if err != nil {
		return nil, nil, err
	}
	if message == nil {
		return nil, nil, models.ErrCallTurnNotFound
	}
	return turn, message, nil
}

func (s *Service) settle(ctx context.Context, turn *models.CallTurn, state models.CallTurnState, replacedBy string) (*models.CallTurn, error) {
	next := *turn
	next.State, next.ReplacedByMessageID, next.Revision, next.UpdatedAt = state, replacedBy, turn.Revision+1, s.now().UTC()
	if err := s.store.SaveCallTurn(ctx, &next, turn.Revision); err != nil {
		return nil, err
	}
	return &next, nil
}
