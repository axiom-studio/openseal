// Package callsession owns call sessions: one live voice exchange in a
// conversation (a person's call with an Agent, or an Agent in a meeting),
// its turns, and its end. The host runs the audio and words the call line
// and end row; this package tags every message said in the session with its
// id, keeps provisional turns honest (confirm, replace, withdraw) and counts
// the summary when the session ends.
//
// Nothing here depends on whether a session is a call or a meeting: the kind
// is a recorded fact for readers, not a branch.
package callsession

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/conversation"
)

// Conversations is what the service needs from the conversation side.
// PostChannelMessage commits a message and schedules the Run it starts (the
// Engine's).
type Conversations interface {
	GetConversation(ctx context.Context, scope models.Scope, conversationID string) (*models.Conversation, error)
	GetChannelMessage(ctx context.Context, scope models.Scope, conversationID, messageID string) (*models.ChannelMessage, error)
	ListChannelMessages(ctx context.Context, filter models.ChannelMessageFilter) ([]*models.ChannelMessage, error)
	PostChannelMessage(ctx context.Context, request conversation.PostChannelMessageRequest) (*models.ChannelMessageCommitResult, error)
}

// TurnRuns cancels the Runs the call's messages started, so a withdrawn or
// replaced turn stops thinking and never acts, and hanging up stops the work
// the call started.
type TurnRuns interface {
	CancelTurnRuns(ctx context.Context, scope models.Scope, conversationID string, messageIDs []string, why string) error
}

type Service struct {
	store         models.CallSessionStore
	conversations Conversations
	runs          TurnRuns
	now           func() time.Time
}

func New(store models.CallSessionStore, conversations Conversations, runs TurnRuns, opts ...models.ServiceOption) (*Service, error) {
	if store == nil || conversations == nil || runs == nil {
		return nil, errors.New("call sessions need a store, conversations and turn runs")
	}
	return &Service{store: store, conversations: conversations, runs: runs, now: models.ClockFrom(opts)}, nil
}

// Line is a row the host words and the session posts: the call line at the
// start, the end row at the end. The session adds its id.
type Line struct {
	Sender            models.ConversationParticipant
	SenderDisplayName string
	Initiator         *models.ConversationParticipant
	Content           string
	ResponseMode      string
	// RequiresResponse makes the row an update the Agent answers (a call's
	// greeting); without it the row is a system record that starts no Run.
	RequiresResponse bool
	IdempotencyKey   string
}

type StartRequest struct {
	Scope            models.Scope
	ConversationID   string
	CallSessionID    string
	Kind             models.CallSessionKind
	StartedBy        models.ConversationParticipant
	BrowserSessionID string
	// Title and Platform name a meeting ("Courses", "Google Meet").
	Title    string
	Platform string
	// ServiceTier is the provider tier the host asks for on the call line
	// ("" = the provider's default). Each turn names its own.
	ServiceTier string
	// SentFromComputerID is the person's computer whose app placed the
	// call; the host sets it only after checking the computer is theirs.
	// The call line and every turn carry it.
	SentFromComputerID string
	ExpectedRevision   int64
	Line               Line
	// EndLine words the end row of a session this start supersedes: the
	// starter's other live session of the same kind in the conversation.
	EndLine func(*models.CallSession) Line
}

// ReasonSuperseded ends a session its starter replaced with a new one in
// the same conversation.
const ReasonSuperseded = "superseded"

type SessionResult struct {
	Session *models.CallSession                `json:"session"`
	Message *models.ChannelMessageCommitResult `json:"message"`
}

// Start opens a session with its call line. Starting the same session again
// with the same facts replays it; the call line's idempotency key keeps the
// line single, so a reconnecting host never greets twice. A new session
// ends the starter's other live sessions of its kind in the conversation
// first: one person has one live call per conversation, so an abandoned
// or duplicate session can never post their words twice.
func (s *Service) Start(ctx context.Context, req StartRequest) (*SessionResult, error) {
	existing, err := s.store.GetCallSession(ctx, req.Scope, req.CallSessionID)
	switch {
	case errors.Is(err, models.ErrCallSessionNotFound):
	case err != nil:
		return nil, err
	case !sameStart(existing, req):
		return nil, fmt.Errorf("%w: session %s was started with other facts", models.ErrCallSessionConflict, req.CallSessionID)
	}
	chat, err := s.conversations.GetConversation(ctx, req.Scope, req.ConversationID)
	if err != nil {
		return nil, err
	}
	// The session is checked before its call line is posted, so a refused
	// session leaves nothing behind.
	session := &models.CallSession{
		ID: req.CallSessionID, Scope: req.Scope, ConversationID: req.ConversationID, Kind: req.Kind, Owner: chat.Owner, StartedBy: req.StartedBy,
		BrowserSessionID: strings.TrimSpace(req.BrowserSessionID), Title: strings.TrimSpace(req.Title), Platform: strings.TrimSpace(req.Platform),
		ServiceTier: strings.TrimSpace(req.ServiceTier), SentFromComputerID: strings.TrimSpace(req.SentFromComputerID), Status: models.CallSessionActive, Revision: 1, StartedAt: s.now().UTC(),
	}
	if err := session.Validate(); err != nil {
		return nil, err
	}
	revision := req.ExpectedRevision
	if existing == nil {
		if revision, err = s.supersede(ctx, req); err != nil {
			return nil, err
		}
	}
	posted, err := s.conversations.PostChannelMessage(ctx, s.lineRequest(req.Scope, req.ConversationID, session, revision, req.Line))
	if err != nil {
		return nil, err
	}
	if existing != nil {
		return &SessionResult{Session: existing, Message: posted}, nil
	}
	session.StartMessageID, session.StartedAt = posted.Message.ID, posted.Message.CreatedAt
	err = s.store.SaveCallSession(ctx, session, 0)
	if errors.Is(err, models.ErrCallSessionConflict) {
		// A concurrent start of the same session saved it first.
		return s.startedConcurrently(ctx, req, posted)
	}
	if err != nil {
		return nil, err
	}
	return &SessionResult{Session: session, Message: posted}, nil
}

// supersede ends the starter's live sessions of req's kind in the
// conversation, each at the revision the last end left, and returns the
// revision the new call line is posted at.
func (s *Service) supersede(ctx context.Context, req StartRequest) (int64, error) {
	starter := req.StartedBy
	sessions, err := s.store.ListCallSessions(ctx, models.CallSessionFilter{
		Scope: req.Scope, ConversationID: req.ConversationID, StartedBy: &starter, Limit: models.MaximumCallSessionPage,
	})
	if err != nil {
		return 0, err
	}
	revision := req.ExpectedRevision
	for _, live := range sessions {
		if live.Status != models.CallSessionActive || live.Kind != req.Kind || live.ID == req.CallSessionID {
			continue
		}
		if req.EndLine == nil {
			return 0, fmt.Errorf("%w: session %s is still live and the start has no end line to end it", models.ErrInvalidCallSession, live.ID)
		}
		ended, err := s.End(ctx, EndRequest{
			Scope: req.Scope, ConversationID: req.ConversationID, CallSessionID: live.ID, Reason: ReasonSuperseded,
			ExpectedRevision: revision, Line: req.EndLine(live),
		})
		if err != nil {
			return 0, fmt.Errorf("end superseded call session %s: %w", live.ID, err)
		}
		if revision, err = s.revisionAfter(ctx, req, ended.Message); err != nil {
			return 0, err
		}
	}
	return revision, nil
}

// revisionAfter is the conversation's revision after an end row's commit
// (a replayed commit carries none: read it).
func (s *Service) revisionAfter(ctx context.Context, req StartRequest, committed *models.ChannelMessageCommitResult) (int64, error) {
	if committed.Conversation != nil {
		return committed.Conversation.Revision, nil
	}
	chat, err := s.conversations.GetConversation(ctx, req.Scope, req.ConversationID)
	if err != nil {
		return 0, err
	}
	return chat.Revision, nil
}

func (s *Service) startedConcurrently(ctx context.Context, req StartRequest, posted *models.ChannelMessageCommitResult) (*SessionResult, error) {
	existing, err := s.store.GetCallSession(ctx, req.Scope, req.CallSessionID)
	if err != nil {
		return nil, err
	}
	if !sameStart(existing, req) {
		return nil, fmt.Errorf("%w: session %s was started with other facts", models.ErrCallSessionConflict, req.CallSessionID)
	}
	return &SessionResult{Session: existing, Message: posted}, nil
}

func sameStart(existing *models.CallSession, req StartRequest) bool {
	return existing.ConversationID == req.ConversationID && existing.Kind == req.Kind && existing.StartedBy == req.StartedBy &&
		existing.BrowserSessionID == strings.TrimSpace(req.BrowserSessionID) &&
		existing.Title == strings.TrimSpace(req.Title) && existing.Platform == strings.TrimSpace(req.Platform) &&
		existing.ServiceTier == strings.TrimSpace(req.ServiceTier) &&
		existing.SentFromComputerID == strings.TrimSpace(req.SentFromComputerID)
}

type EndRequest struct {
	Scope          models.Scope
	ConversationID string
	CallSessionID  string
	Reason         string
	// Outcome is the optional one-line outcome of the call
	// (CallSummary.Outcome), written by the host that ends it.
	Outcome          string
	ExpectedRevision int64
	Line             Line
}

// End closes a session with its end row and summary. Turns still
// provisional are withdrawn: their speaker hung up before finishing. Every
// unfinished Run a message of the session started is canceled with its
// subagents: ending the call ends the work it started. The Runs are canceled
// before the end row, so a failed cancel leaves the session open and the
// host's retry cancels again. Ending an ended session replays it.
func (s *Service) End(ctx context.Context, req EndRequest) (*SessionResult, error) {
	session, err := s.session(ctx, req.Scope, req.ConversationID, req.CallSessionID)
	if err != nil {
		return nil, err
	}
	if session.Status == models.CallSessionEnded {
		message, err := s.conversations.GetChannelMessage(ctx, req.Scope, req.ConversationID, session.EndMessageID)
		if err != nil {
			return nil, err
		}
		return &SessionResult{Session: session, Message: &models.ChannelMessageCommitResult{Message: message, Replayed: true}}, nil
	}
	outcome := strings.TrimSpace(req.Outcome)
	if len(outcome) > models.MaximumCallOutcomeBytes || strings.ContainsAny(outcome, "\r\n") {
		return nil, fmt.Errorf("%w: the outcome is one short line", models.ErrInvalidCallSession)
	}
	if err := s.withdrawOpenTurns(ctx, session); err != nil {
		return nil, err
	}
	summary, said, err := s.summarize(ctx, session)
	if err != nil {
		return nil, err
	}
	if err := s.runs.CancelTurnRuns(ctx, session.Scope, session.ConversationID, said, "The call ended."); err != nil {
		return nil, err
	}
	summary.Outcome = outcome
	posted, err := s.conversations.PostChannelMessage(ctx, s.lineRequest(req.Scope, req.ConversationID, session, req.ExpectedRevision, req.Line))
	if err != nil {
		return nil, err
	}
	ended := models.CloneCallSession(session)
	endedAt := posted.Message.CreatedAt
	summary.DurationSeconds = int64(endedAt.Sub(session.StartedAt).Seconds())
	ended.Status, ended.EndedAt, ended.EndMessageID, ended.EndReason, ended.Summary = models.CallSessionEnded, &endedAt, posted.Message.ID, strings.TrimSpace(req.Reason), summary
	ended.Revision++
	if err := s.store.SaveCallSession(ctx, ended, session.Revision); err != nil {
		return nil, err
	}
	return &SessionResult{Session: ended, Message: posted}, nil
}

// Find returns a session by its id alone, for a reader that checks who may
// see it (a person's sessions across chats).
func (s *Service) Find(ctx context.Context, scope models.Scope, callSessionID string) (*models.CallSession, error) {
	return s.store.GetCallSession(ctx, scope, callSessionID)
}

// Get returns a conversation's session.
func (s *Service) Get(ctx context.Context, scope models.Scope, conversationID, callSessionID string) (*models.CallSession, error) {
	return s.session(ctx, scope, conversationID, callSessionID)
}

func (s *Service) session(ctx context.Context, scope models.Scope, conversationID, callSessionID string) (*models.CallSession, error) {
	session, err := s.store.GetCallSession(ctx, scope, callSessionID)
	if err != nil {
		return nil, err
	}
	if session.ConversationID != conversationID {
		return nil, models.ErrCallSessionNotFound
	}
	return session, nil
}

func (s *Service) lineRequest(scope models.Scope, conversationID string, session *models.CallSession, expectedRevision int64, line Line) conversation.PostChannelMessageRequest {
	intent := models.MessageIntentSystem
	if line.RequiresResponse {
		intent = models.MessageIntentUpdate
	}
	request := conversation.PostChannelMessageRequest{
		Scope: scope, ConversationID: conversationID, ExpectedRevision: expectedRevision,
		Sender: line.Sender, SenderDisplayName: line.SenderDisplayName, Initiator: models.CloneConversationParticipant(line.Initiator),
		Intent: intent, Content: line.Content, ResponseMode: line.ResponseMode, ServiceTier: session.ServiceTier, RequiresResponse: line.RequiresResponse,
		Audience: models.ConversationAudience{Kind: models.ConversationAudienceChannel}, CallSessionID: session.ID,
		IdempotencyKey: line.IdempotencyKey,
	}
	// A line a person started (the call's greeting) was asked from where
	// they placed the call; the kernel's own lines were not.
	if line.Initiator != nil {
		request.SentFromComputerID = session.SentFromComputerID
	}
	return request
}

// summarizePage is how many messages one summary read takes.
const summarizePage = 500

// summarize counts what the session said from its messages: a person's turns
// (withdrawn ones are not listed) and the Agents' replies. It also returns
// the ids of the session's messages, the call line first: the triggers of
// the Runs the call started.
func (s *Service) summarize(ctx context.Context, session *models.CallSession) (*models.CallSummary, []string, error) {
	start, err := s.conversations.GetChannelMessage(ctx, session.Scope, session.ConversationID, session.StartMessageID)
	if err != nil {
		return nil, nil, err
	}
	summary := &models.CallSummary{}
	said := []string{start.ID}
	after := start.Sequence
	for {
		page, err := s.conversations.ListChannelMessages(ctx, models.ChannelMessageFilter{
			Scope: session.Scope, ConversationID: session.ConversationID, AfterSequence: after, Limit: summarizePage,
		})
		if err != nil {
			return nil, nil, err
		}
		for _, message := range page {
			if message.CallSessionID != session.ID {
				continue
			}
			said = append(said, message.ID)
			switch message.Sender.Type {
			case models.ConversationParticipantUser:
				summary.Turns++
			case models.ConversationParticipantAgent:
				summary.Replies++
			}
		}
		if len(page) < summarizePage {
			return summary, said, nil
		}
		after = page[len(page)-1].Sequence
	}
}
