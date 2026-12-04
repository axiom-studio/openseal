package callsession

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"time"

	"github.com/axiom-studio/openseal/pkg/models"
)

// Reading call sessions: hosts, Agents and the apps Agents build list
// sessions and read what was said in them. The same shapes serve a call
// and a meeting; a session's kind, title and platform say which it was.

// DefaultListPage is the page size of a listing that names none.
const DefaultListPage = 20

type ListRequest struct {
	Scope models.Scope
	// At least one of ConversationID, StartedBy and Owner selects sessions.
	ConversationID string
	StartedBy      *models.ConversationParticipant
	Owner          *models.ObjectiveOwner
	// Cursor continues a listing from its NextCursor.
	Cursor string
	Limit  int
}

type ListPage struct {
	Sessions   []*models.CallSession `json:"sessions"`
	NextCursor string                `json:"nextCursor,omitempty"`
}

// List lists sessions newest first.
func (s *Service) List(ctx context.Context, req ListRequest) (*ListPage, error) {
	limit := req.Limit
	if limit == 0 {
		limit = DefaultListPage
	}
	filter := models.CallSessionFilter{Scope: req.Scope, ConversationID: req.ConversationID, StartedBy: req.StartedBy, Owner: req.Owner, Limit: limit}
	if req.Cursor != "" {
		before, err := decodeListCursor(req.Cursor)
		if err != nil {
			return nil, err
		}
		filter.Before = before
	}
	sessions, err := s.store.ListCallSessions(ctx, filter)
	if err != nil {
		return nil, err
	}
	page := &ListPage{Sessions: sessions}
	if len(sessions) == limit {
		last := sessions[len(sessions)-1]
		page.NextCursor = encodeListCursor(models.CallSessionCursor{StartedAt: last.StartedAt, ID: last.ID})
	}
	return page, nil
}

type listCursor struct {
	StartedAt time.Time `json:"t"`
	ID        string    `json:"id"`
}

func encodeListCursor(cursor models.CallSessionCursor) string {
	encoded, _ := json.Marshal(listCursor{StartedAt: cursor.StartedAt.UTC(), ID: cursor.ID})
	return base64.RawURLEncoding.EncodeToString(encoded)
}

func decodeListCursor(value string) (*models.CallSessionCursor, error) {
	decoded, err := base64.RawURLEncoding.DecodeString(value)
	var cursor listCursor
	if err != nil || json.Unmarshal(decoded, &cursor) != nil || cursor.StartedAt.IsZero() || !models.IsValidOpaqueIdentifier(cursor.ID, 128) {
		return nil, fmt.Errorf("%w: invalid cursor", models.ErrInvalidCallSession)
	}
	return &models.CallSessionCursor{StartedAt: cursor.StartedAt, ID: cursor.ID}, nil
}

// Transcript page sizes: entries returned, and the messages one read scans
// for them (a long chat between turns of a meeting).
const (
	DefaultTranscriptPage = 50
	MaximumTranscriptPage = 200
	transcriptScanPage    = 200
	transcriptScanPages   = 5
)

type TranscriptRequest struct {
	Scope          models.Scope
	ConversationID string
	CallSessionID  string
	// Viewer reads as a participant: messages it may not see are left out.
	// Hosts pass the person or Agent reading.
	Viewer *models.ConversationViewer
	// AfterSequence continues from a page's NextAfterSequence.
	AfterSequence int64
	Limit         int
}

// TranscriptEntry is one thing said in a session: a person's turn or an
// Agent's reply.
type TranscriptEntry struct {
	MessageID string                         `json:"messageId"`
	Sequence  int64                          `json:"sequence"`
	Speaker   models.ConversationParticipant `json:"speaker"`
	// SpeakerLabel is the display label of who spoke ("" when unknown).
	SpeakerLabel string    `json:"speakerLabel,omitempty"`
	Role         string    `json:"role"` // "person" or "agent"
	Text         string    `json:"text"`
	At           time.Time `json:"at"`
	// Provisional marks a turn not yet confirmed.
	Provisional bool `json:"provisional,omitempty"`
	// HeardCharacters is set on a reply a listener cut off: only its first
	// HeardCharacters characters were said.
	HeardCharacters *int `json:"heardCharacters,omitempty"`
}

const (
	TranscriptRolePerson = "person"
	TranscriptRoleAgent  = "agent"
)

type Transcript struct {
	Session *models.CallSession `json:"session"`
	Entries []TranscriptEntry   `json:"entries"`
	// NextAfterSequence continues the transcript when more may follow.
	NextAfterSequence int64 `json:"nextAfterSequence,omitempty"`
}

// Transcript reads what was said in a session, oldest first. Withdrawn
// turns are never part of it.
func (s *Service) Transcript(ctx context.Context, req TranscriptRequest) (*Transcript, error) {
	limit := req.Limit
	if limit == 0 {
		limit = DefaultTranscriptPage
	}
	if limit < 0 || limit > MaximumTranscriptPage || req.AfterSequence < 0 {
		return nil, fmt.Errorf("%w: page size must be between 1 and %d", models.ErrInvalidCallSession, MaximumTranscriptPage)
	}
	session, err := s.session(ctx, req.Scope, req.ConversationID, req.CallSessionID)
	if err != nil {
		return nil, err
	}
	start, err := s.conversations.GetChannelMessage(ctx, req.Scope, req.ConversationID, session.StartMessageID)
	if err != nil {
		return nil, err
	}
	open, err := s.openTurns(ctx, session)
	if err != nil {
		return nil, err
	}
	heard := make(map[string]int, len(session.Cuts))
	for _, cut := range session.Cuts {
		heard[cut.MessageID] = cut.HeardCharacters
	}
	transcript := &Transcript{Session: session, Entries: []TranscriptEntry{}}
	after := max(req.AfterSequence, start.Sequence)
	for range transcriptScanPages {
		page, err := s.conversations.ListChannelMessages(ctx, models.ChannelMessageFilter{
			Scope: req.Scope, ConversationID: req.ConversationID, AfterSequence: after, Limit: transcriptScanPage, Viewer: req.Viewer,
		})
		if err != nil {
			return nil, err
		}
		for _, message := range page {
			after = message.Sequence
			entry, ok := transcriptEntry(message, session.ID, open, heard)
			if !ok {
				continue
			}
			transcript.Entries = append(transcript.Entries, entry)
			if len(transcript.Entries) == limit {
				transcript.NextAfterSequence = after
				return transcript, nil
			}
		}
		if len(page) < transcriptScanPage {
			return transcript, nil
		}
	}
	transcript.NextAfterSequence = after
	return transcript, nil
}

func transcriptEntry(message *models.ChannelMessage, sessionID string, open map[string]bool, heard map[string]int) (TranscriptEntry, bool) {
	if message.CallSessionID != sessionID {
		return TranscriptEntry{}, false
	}
	entry := TranscriptEntry{
		MessageID: message.ID, Sequence: message.Sequence, Speaker: message.Sender, SpeakerLabel: message.SenderDisplayName,
		Text: message.Content, At: message.CreatedAt, Provisional: open[message.ID],
	}
	switch message.Sender.Type {
	case models.ConversationParticipantUser:
		entry.Role = TranscriptRolePerson
	case models.ConversationParticipantAgent:
		entry.Role = TranscriptRoleAgent
		if count, cut := heard[message.ID]; cut {
			entry.HeardCharacters = &count
		}
	default:
		return TranscriptEntry{}, false // the call line and end row
	}
	return entry, true
}

// openTurns are the session's turns still provisional.
func (s *Service) openTurns(ctx context.Context, session *models.CallSession) (map[string]bool, error) {
	turns, err := s.store.ListCallTurns(ctx, session.Scope, session.ConversationID, models.CallTurnProvisional)
	if err != nil {
		return nil, err
	}
	open := make(map[string]bool, len(turns))
	for _, turn := range turns {
		if turn.CallSessionID == session.ID {
			open[turn.MessageID] = true
		}
	}
	return open, nil
}
