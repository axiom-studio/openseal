package callsession

import (
	"context"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

	"github.com/axiom-studio/openseal/pkg/models"
)

// A listener who talks over an Agent's spoken reply stops it (barge-in).
// The host records how much of the reply was heard, so every reader shows
// the unheard rest as not said, for a call and a meeting alike.

type CutRequest struct {
	Scope          models.Scope
	ConversationID string
	CallSessionID  string
	// MessageID is the Agent's reply that was stopped.
	MessageID string
	// HeardCharacters is how many characters of the reply were played.
	HeardCharacters int
}

// cutAttempts bounds retries while other writes move the session.
const cutAttempts = 3

// Cut records where a reply of the session was stopped. Cutting a reply
// again moves the mark; the same mark replays. A session that has ended
// still takes the cut of its last reply.
func (s *Service) Cut(ctx context.Context, req CutRequest) (*models.CallSession, error) {
	reply, err := s.conversations.GetChannelMessage(ctx, req.Scope, req.ConversationID, req.MessageID)
	if err != nil {
		return nil, err
	}
	if reply == nil || reply.CallSessionID != req.CallSessionID || reply.Sender.Type != models.ConversationParticipantAgent {
		return nil, fmt.Errorf("%w: only an Agent's reply in this session can be cut", models.ErrInvalidCallSession)
	}
	if req.HeardCharacters < 0 || req.HeardCharacters > utf8.RuneCountInString(reply.Content) {
		return nil, fmt.Errorf("%w: heard characters must be within the reply", models.ErrInvalidCallSession)
	}
	for range cutAttempts {
		session, err := s.session(ctx, req.Scope, req.ConversationID, req.CallSessionID)
		if err != nil {
			return nil, err
		}
		next, changed := withCut(session, reply.ID, req.HeardCharacters, s.now().UTC())
		if !changed {
			return session, nil
		}
		err = s.store.SaveCallSession(ctx, next, session.Revision)
		if err == nil {
			return next, nil
		}
		if !errors.Is(err, models.ErrCallSessionConflict) {
			return nil, err
		}
	}
	return nil, models.ErrCallSessionConflict
}

func withCut(session *models.CallSession, messageID string, heard int, at time.Time) (*models.CallSession, bool) {
	next := models.CloneCallSession(session)
	next.Revision++
	for i := range next.Cuts {
		if next.Cuts[i].MessageID != messageID {
			continue
		}
		if next.Cuts[i].HeardCharacters == heard {
			return session, false
		}
		next.Cuts[i].HeardCharacters, next.Cuts[i].CutAt = heard, at
		return next, true
	}
	next.Cuts = append(next.Cuts, models.CallReplyCut{MessageID: messageID, HeardCharacters: heard, CutAt: at})
	return next, true
}
