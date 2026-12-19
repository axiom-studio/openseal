package models

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// A call session is one live voice exchange in a conversation: a person's
// call with an Agent, or an Agent in a meeting. Every message said in it
// (the call line, each turn, each reply, the end row) carries its
// CallSessionID, so a transcript is the conversation's messages grouped by
// it. The host owns audio; the kernel owns the session, its turns and its
// end.

var (
	ErrInvalidCallSession  = errors.New("invalid call session")
	ErrCallSessionNotFound = errors.New("call session not found")
	// ErrCallSessionEnded refuses a turn for a session that has ended.
	ErrCallSessionEnded = errors.New("call session has ended")
	// ErrCallSessionConflict is a stale revision, or an ID reused with other
	// facts.
	ErrCallSessionConflict = errors.New("call session conflict")
	ErrCallTurnNotFound    = errors.New("call turn not found")
	// ErrCallTurnSettled refuses to confirm or withdraw a turn that is no
	// longer provisional in a different way.
	ErrCallTurnSettled = errors.New("call turn is already settled")
	// ErrCallTurnWithdrawn is what a provisional turn's held Run sees when
	// the turn was withdrawn or replaced.
	ErrCallTurnWithdrawn = errors.New("call turn was withdrawn")
)

type CallSessionKind string

const (
	// CallSessionCall is a person calling an Agent from a chat.
	CallSessionCall CallSessionKind = "call"
	// CallSessionMeeting is an Agent listening and speaking in a meeting
	// through a browser session.
	CallSessionMeeting CallSessionKind = "meeting"
)

type CallSessionStatus string

const (
	CallSessionActive CallSessionStatus = "active"
	CallSessionEnded  CallSessionStatus = "ended"
)

// MaximumCallLabelBytes bounds a session's title and platform.
const MaximumCallLabelBytes = 200

// MaximumCallEndReasonBytes bounds the host's end reason ("hangup",
// "meeting_left", "error").
const MaximumCallEndReasonBytes = 64

type CallSession struct {
	ID             string          `json:"id"`
	Scope          Scope           `json:"scope"`
	ConversationID string          `json:"conversationId"`
	Kind           CallSessionKind `json:"kind"`
	// Owner is the conversation's owner (the Agent or Team called), so a
	// person's sessions with one Agent can be listed across chats.
	Owner ObjectiveOwner `json:"owner"`
	// StartedBy is the person who placed the call or added the Agent to the
	// meeting; that act is the consent to listen.
	StartedBy ConversationParticipant `json:"startedBy"`
	// BrowserSessionID is the browser session a meeting's audio runs through.
	BrowserSessionID string `json:"browserSessionId,omitempty"`
	// Title and Platform name a meeting as its host saw it ("Courses",
	// "Google Meet"); a call from a chat has neither.
	Title    string `json:"title,omitempty"`
	Platform string `json:"platform,omitempty"`
	// ServiceTier is the provider service tier the host asks for on the
	// session's opening line ("" = the provider's default). Each turn names
	// its own (ChannelMessage.ServiceTier), so the caller can change it
	// mid-call.
	ServiceTier string `json:"serviceTier,omitempty"`
	// SentFromComputerID is the person's own computer whose app placed the
	// call, set by the host from the caller's verified session. Every turn
	// carries it (ChannelMessage.SentFromComputerID).
	SentFromComputerID string            `json:"sentFromComputerId,omitempty"`
	Status             CallSessionStatus `json:"status"`
	StartMessageID     string            `json:"startMessageId,omitempty"`
	EndMessageID       string            `json:"endMessageId,omitempty"`
	EndReason          string            `json:"endReason,omitempty"`
	Summary            *CallSummary      `json:"summary,omitempty"`
	// Cuts are the Agent replies a listener cut off by talking over them,
	// with how much of each was heard.
	Cuts      []CallReplyCut `json:"cuts,omitempty"`
	Revision  int64          `json:"revision"`
	StartedAt time.Time      `json:"startedAt"`
	EndedAt   *time.Time     `json:"endedAt,omitempty"`
}

// CallSummary is what an ended session said, counted by the kernel from
// its messages: turns heard (withdrawn ones excluded), replies given, and
// how long it ran.
type CallSummary struct {
	Turns           int   `json:"turns"`
	Replies         int   `json:"replies"`
	DurationSeconds int64 `json:"durationSeconds"`
	// Outcome is one short line on what the call came to ("Booked a table
	// for four on Friday"). The host that ends the session writes it (the
	// call engine, from the transcript); a session ended without one has
	// none. The kernel never generates it.
	Outcome string `json:"outcome,omitempty"`
}

// CallReplyCut is where a listener stopped an Agent's spoken reply: the
// first HeardCharacters characters (Unicode code points) of the reply's
// content were played, the rest never was.
type CallReplyCut struct {
	MessageID       string    `json:"messageId"`
	HeardCharacters int       `json:"heardCharacters"`
	CutAt           time.Time `json:"cutAt"`
}

// MaximumCallReplyCuts bounds the cuts one session keeps.
const MaximumCallReplyCuts = 1000

// MaximumCallOutcomeBytes bounds a summary's outcome line.
const MaximumCallOutcomeBytes = 500

func (s *CallSession) Validate() error {
	if s == nil {
		return fmt.Errorf("%w: session is required", ErrInvalidCallSession)
	}
	if err := s.Scope.Validate(); err != nil {
		return err
	}
	if !IsValidOpaqueIdentifier(s.ID, 128) || !IsValidOpaqueIdentifier(s.ConversationID, 128) {
		return fmt.Errorf("%w: session and conversation ids must be portable", ErrInvalidCallSession)
	}
	if s.Kind != CallSessionCall && s.Kind != CallSessionMeeting {
		return fmt.Errorf("%w: kind must be call or meeting", ErrInvalidCallSession)
	}
	if err := s.Owner.Validate(); err != nil {
		return fmt.Errorf("%w: a session belongs to its conversation's owner", ErrInvalidCallSession)
	}
	if err := s.StartedBy.Validate(); err != nil || s.StartedBy.Type != ConversationParticipantUser {
		return fmt.Errorf("%w: a session is started by a person", ErrInvalidCallSession)
	}
	for _, label := range []string{s.Title, s.Platform} {
		if len(label) > MaximumCallLabelBytes || strings.ContainsAny(label, "\r\n") || label != strings.TrimSpace(label) {
			return fmt.Errorf("%w: title and platform are one short trimmed line", ErrInvalidCallSession)
		}
	}
	if s.BrowserSessionID != "" && !IsValidOpaqueIdentifier(s.BrowserSessionID, 128) {
		return fmt.Errorf("%w: browser session id must be portable", ErrInvalidCallSession)
	}
	if s.SentFromComputerID != "" && !IsValidOpaqueIdentifier(s.SentFromComputerID, 128) {
		return fmt.Errorf("%w: the computer a call was placed from must be a portable id", ErrInvalidCallSession)
	}
	for _, id := range []string{s.StartMessageID, s.EndMessageID} {
		if id != "" && !IsValidOpaqueIdentifier(id, 128) {
			return fmt.Errorf("%w: message ids must be portable", ErrInvalidCallSession)
		}
	}
	if s.Revision <= 0 || s.StartedAt.IsZero() {
		return fmt.Errorf("%w: revision and start time are required", ErrInvalidCallSession)
	}
	switch s.Status {
	case CallSessionActive:
		if s.EndedAt != nil || s.EndMessageID != "" || s.Summary != nil || s.EndReason != "" {
			return fmt.Errorf("%w: an active session has no end", ErrInvalidCallSession)
		}
	case CallSessionEnded:
		if s.EndedAt == nil || s.EndMessageID == "" || s.Summary == nil {
			return fmt.Errorf("%w: an ended session has its end row and summary", ErrInvalidCallSession)
		}
	default:
		return fmt.Errorf("%w: status must be active or ended", ErrInvalidCallSession)
	}
	if s.Summary != nil && (len(s.Summary.Outcome) > MaximumCallOutcomeBytes || strings.ContainsAny(s.Summary.Outcome, "\r\n")) {
		return fmt.Errorf("%w: the outcome is one short line", ErrInvalidCallSession)
	}
	if len(s.Cuts) > MaximumCallReplyCuts {
		return fmt.Errorf("%w: too many reply cuts", ErrInvalidCallSession)
	}
	cut := make(map[string]bool, len(s.Cuts))
	for _, c := range s.Cuts {
		if !IsValidOpaqueIdentifier(c.MessageID, 128) || cut[c.MessageID] || c.HeardCharacters < 0 || c.CutAt.IsZero() {
			return fmt.Errorf("%w: a reply cut names one reply once, with what was heard and when", ErrInvalidCallSession)
		}
		cut[c.MessageID] = true
	}
	if len(s.EndReason) > MaximumCallEndReasonBytes || strings.ContainsAny(s.EndReason, "\r\n") {
		return fmt.Errorf("%w: end reason is one short line", ErrInvalidCallSession)
	}
	return nil
}

func CloneCallSession(in *CallSession) *CallSession {
	if in == nil {
		return nil
	}
	out := *in
	if in.Summary != nil {
		summary := *in.Summary
		out.Summary = &summary
	}
	if in.EndedAt != nil {
		endedAt := *in.EndedAt
		out.EndedAt = &endedAt
	}
	out.Cuts = append([]CallReplyCut(nil), in.Cuts...)
	return &out
}

// CallTurnState is where a provisional turn stands. A turn posted settled
// has no CallTurn record at all.
type CallTurnState string

const (
	// CallTurnProvisional: posted on a stable partial before the speaker
	// finished; its Run thinks but every action waits.
	CallTurnProvisional CallTurnState = "provisional"
	// CallTurnConfirmed: the committed words matched; the Run goes on.
	CallTurnConfirmed CallTurnState = "confirmed"
	// CallTurnWithdrawn: speech went on or the words changed; the Run was
	// canceled and the message is hidden from the transcript and from every
	// later context. ReplacedByMessageID names the turn re-posted with the
	// committed words, if any.
	CallTurnWithdrawn CallTurnState = "withdrawn"
)

type CallTurn struct {
	Scope          Scope  `json:"scope"`
	ConversationID string `json:"conversationId"`
	// CallSessionID is the session the turn was said in; empty for a
	// withdrawn live turn (ChannelMessage.IsLiveTurn), which no call holds.
	CallSessionID       string        `json:"callSessionId"`
	MessageID           string        `json:"messageId"`
	State               CallTurnState `json:"state"`
	ReplacedByMessageID string        `json:"replacedByMessageId,omitempty"`
	Revision            int64         `json:"revision"`
	UpdatedAt           time.Time     `json:"updatedAt"`
}

func (t *CallTurn) Validate() error {
	if t == nil {
		return fmt.Errorf("%w: turn is required", ErrInvalidCallSession)
	}
	if err := t.Scope.Validate(); err != nil {
		return err
	}
	for _, id := range []string{t.ConversationID, t.MessageID} {
		if !IsValidOpaqueIdentifier(id, 128) {
			return fmt.Errorf("%w: turn ids must be portable", ErrInvalidCallSession)
		}
	}
	if t.CallSessionID != "" && !IsValidOpaqueIdentifier(t.CallSessionID, 128) {
		return fmt.Errorf("%w: turn ids must be portable", ErrInvalidCallSession)
	}
	if t.ReplacedByMessageID != "" && (t.State != CallTurnWithdrawn || !IsValidOpaqueIdentifier(t.ReplacedByMessageID, 128)) {
		return fmt.Errorf("%w: only a withdrawn turn is replaced", ErrInvalidCallSession)
	}
	switch t.State {
	case CallTurnProvisional, CallTurnConfirmed, CallTurnWithdrawn:
	default:
		return fmt.Errorf("%w: unknown turn state", ErrInvalidCallSession)
	}
	if t.Revision <= 0 || t.UpdatedAt.IsZero() {
		return fmt.Errorf("%w: revision and update time are required", ErrInvalidCallSession)
	}
	return nil
}

// CallSessionFilter selects call sessions in one scope: those of a
// conversation, those a person started, those of an owner, or any
// combination; at least one is required. Before continues a listing after
// the last session of the previous page.
type CallSessionFilter struct {
	Scope          Scope
	ConversationID string
	StartedBy      *ConversationParticipant
	Owner          *ObjectiveOwner
	Before         *CallSessionCursor
	Limit          int
}

// MaximumCallSessionPage bounds one listing.
const MaximumCallSessionPage = 100

// CallSessionCursor is a position in a newest-first listing.
type CallSessionCursor struct {
	StartedAt time.Time
	ID        string
}

func (f CallSessionFilter) Validate() error {
	if err := f.Scope.Validate(); err != nil {
		return err
	}
	if f.ConversationID == "" && f.StartedBy == nil && f.Owner == nil {
		return fmt.Errorf("%w: list a conversation's, a person's or an owner's sessions", ErrInvalidCallSession)
	}
	if f.Limit <= 0 || f.Limit > MaximumCallSessionPage {
		return fmt.Errorf("%w: page size must be between 1 and %d", ErrInvalidCallSession, MaximumCallSessionPage)
	}
	if f.Before != nil && (f.Before.StartedAt.IsZero() || !IsValidOpaqueIdentifier(f.Before.ID, 128)) {
		return fmt.Errorf("%w: invalid listing position", ErrInvalidCallSession)
	}
	return nil
}

// CallSessionStore keeps call sessions and the state of their provisional
// turns. Save* create a record at expected revision 0 and otherwise replace
// the record whose revision is expected (Revision must be expected+1);
// anything else is ErrCallSessionConflict.
type CallSessionStore interface {
	// GetCallSession returns ErrCallSessionNotFound when scope has no
	// session with the ID.
	GetCallSession(ctx context.Context, scope Scope, id string) (*CallSession, error)
	// ListCallSessions lists the sessions filter selects, newest first.
	ListCallSessions(ctx context.Context, filter CallSessionFilter) ([]*CallSession, error)
	SaveCallSession(ctx context.Context, session *CallSession, expected int64) error
	// GetCallTurn returns ErrCallTurnNotFound for a message that was not
	// posted provisional.
	GetCallTurn(ctx context.Context, scope Scope, conversationID, messageID string) (*CallTurn, error)
	// ListCallTurns lists a conversation's turns in one state, oldest
	// update first.
	ListCallTurns(ctx context.Context, scope Scope, conversationID string, state CallTurnState) ([]*CallTurn, error)
	SaveCallTurn(ctx context.Context, turn *CallTurn, expected int64) error
}
