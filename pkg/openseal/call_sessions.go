package openseal

import (
	"context"
	"errors"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/callsession"
)

type (
	CallSession             = models.CallSession
	CallSessionKind         = models.CallSessionKind
	CallSessionStatus       = models.CallSessionStatus
	CallSummary             = models.CallSummary
	CallTurn                = models.CallTurn
	CallTurnState           = models.CallTurnState
	CallLine                = callsession.Line
	StartCallSessionRequest = callsession.StartRequest
	EndCallSessionRequest   = callsession.EndRequest
	CallSessionResult       = callsession.SessionResult
	PostCallTurnRequest     = callsession.TurnRequest
	ConfirmCallTurnRequest  = callsession.ConfirmRequest
	ConfirmCallTurnResult   = callsession.ConfirmResult
	WithdrawCallTurnRequest = callsession.WithdrawRequest
	CallReplyCut            = models.CallReplyCut
	CutCallReplyRequest     = callsession.CutRequest
	ListCallSessionsRequest = callsession.ListRequest
	CallSessionPage         = callsession.ListPage
	CallTranscriptRequest   = callsession.TranscriptRequest
	CallTranscript          = callsession.Transcript
	CallTranscriptEntry     = callsession.TranscriptEntry
)

const (
	CallSessionCall     = models.CallSessionCall
	CallSessionMeeting  = models.CallSessionMeeting
	CallSessionActive   = models.CallSessionActive
	CallSessionEnded    = models.CallSessionEnded
	CallTurnProvisional = models.CallTurnProvisional
	CallTurnConfirmed   = models.CallTurnConfirmed
	CallTurnWithdrawn   = models.CallTurnWithdrawn
	// MaximumCallEndReasonBytes bounds a session's end reason.
	MaximumCallEndReasonBytes = models.MaximumCallEndReasonBytes
	// MaximumCallLabelBytes bounds a session's title and platform.
	MaximumCallLabelBytes = models.MaximumCallLabelBytes
	// MaximumCallSessionPage and MaximumCallTranscriptPage bound one page
	// of a listing and of a transcript.
	MaximumCallSessionPage    = models.MaximumCallSessionPage
	MaximumCallTranscriptPage = callsession.MaximumTranscriptPage
	// MaximumCallOutcomeBytes bounds a summary's outcome line.
	MaximumCallOutcomeBytes = models.MaximumCallOutcomeBytes
)

var (
	ErrInvalidCallSession  = models.ErrInvalidCallSession
	ErrCallSessionNotFound = models.ErrCallSessionNotFound
	ErrCallSessionEnded    = models.ErrCallSessionEnded
	ErrCallSessionConflict = models.ErrCallSessionConflict
	ErrCallTurnNotFound    = models.ErrCallTurnNotFound
	ErrCallTurnSettled     = models.ErrCallTurnSettled
)

// callSessions is the call session service over the engine's store, its
// conversations (posting through the engine schedules Runs) and its Runs.
func (e *Engine) callSessions() (*callsession.Service, error) {
	store, ok := e.store.(models.ConversationStore)
	if !ok || e.conversations == nil {
		return nil, errors.New("conversation store is not configured")
	}
	return callsession.New(store, e, callsession.NewRunCanceller(e))
}

// StartCallSession opens a call or meeting session with its call line.
func (e *Engine) StartCallSession(ctx context.Context, request StartCallSessionRequest) (*CallSessionResult, error) {
	service, err := e.callSessions()
	if err != nil {
		return nil, err
	}
	return service.Start(ctx, request)
}

// EndCallSession closes a session with its end row and summary.
func (e *Engine) EndCallSession(ctx context.Context, request EndCallSessionRequest) (*CallSessionResult, error) {
	service, err := e.callSessions()
	if err != nil {
		return nil, err
	}
	return service.End(ctx, request)
}

// GetCallSession reads a conversation's session.
func (e *Engine) GetCallSession(ctx context.Context, scope Scope, conversationID, callSessionID string) (*CallSession, error) {
	service, err := e.callSessions()
	if err != nil {
		return nil, err
	}
	return service.Get(ctx, scope, conversationID, callSessionID)
}

// FindCallSession reads a session by its id alone; the caller checks that
// its reader may see it.
func (e *Engine) FindCallSession(ctx context.Context, scope Scope, callSessionID string) (*CallSession, error) {
	service, err := e.callSessions()
	if err != nil {
		return nil, err
	}
	return service.Find(ctx, scope, callSessionID)
}

// PostCallTurn posts what a speaker said in an active session, settled or
// provisional.
func (e *Engine) PostCallTurn(ctx context.Context, request PostCallTurnRequest) (*ChannelMessageCommitResult, error) {
	service, err := e.callSessions()
	if err != nil {
		return nil, err
	}
	return service.PostTurn(ctx, request)
}

// ConfirmCallTurn settles a provisional turn with the committed words.
func (e *Engine) ConfirmCallTurn(ctx context.Context, request ConfirmCallTurnRequest) (*ConfirmCallTurnResult, error) {
	service, err := e.callSessions()
	if err != nil {
		return nil, err
	}
	return service.Confirm(ctx, request)
}

// WithdrawCallTurn drops a provisional turn and cancels its Runs.
func (e *Engine) WithdrawCallTurn(ctx context.Context, request WithdrawCallTurnRequest) (*CallTurn, error) {
	service, err := e.callSessions()
	if err != nil {
		return nil, err
	}
	return service.Withdraw(ctx, request)
}

// CutCallReply records how much of an Agent's spoken reply was heard before
// a listener talked over it.
func (e *Engine) CutCallReply(ctx context.Context, request CutCallReplyRequest) (*CallSession, error) {
	service, err := e.callSessions()
	if err != nil {
		return nil, err
	}
	return service.Cut(ctx, request)
}

// ListCallSessions lists call sessions newest first: a conversation's, a
// person's, an owner's, or any combination.
func (e *Engine) ListCallSessions(ctx context.Context, request ListCallSessionsRequest) (*CallSessionPage, error) {
	service, err := e.callSessions()
	if err != nil {
		return nil, err
	}
	return service.List(ctx, request)
}

// ReadCallTranscript reads what was said in a call session, oldest first.
func (e *Engine) ReadCallTranscript(ctx context.Context, request CallTranscriptRequest) (*CallTranscript, error) {
	service, err := e.callSessions()
	if err != nil {
		return nil, err
	}
	return service.Transcript(ctx, request)
}
