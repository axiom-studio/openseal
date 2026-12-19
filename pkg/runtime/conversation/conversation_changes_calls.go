package conversation

import (
	"context"
	"encoding/json"
	"sort"

	"github.com/axiom-studio/openseal/pkg/models"
)

// conversationCallProjectionLimit is how many of a conversation's newest
// call sessions the change stream carries.
const conversationCallProjectionLimit = 20

// CallProjection is the current state of a conversation's calls: its newest
// sessions, and the turns of those sessions that are not plain messages
// (still provisional, or withdrawn). It also carries the newest withdrawn
// live turns, which no session holds. A reader hides a withdrawn turn it
// already received; message listings never return one again.
type CallProjection struct {
	Sessions []*models.CallSession `json:"sessions"`
	Turns    []*models.CallTurn    `json:"turns"`
}

func (s *ChangeService) listConversationCalls(ctx context.Context, scope models.Scope, conversationID string) (CallProjection, error) {
	store := s.conversations.store
	sessions, err := store.ListCallSessions(ctx, models.CallSessionFilter{Scope: scope, ConversationID: conversationID, Limit: conversationCallProjectionLimit})
	if err != nil {
		return CallProjection{}, err
	}
	listed := make(map[string]bool, len(sessions))
	for _, session := range sessions {
		listed[session.ID] = true
	}
	projection := CallProjection{Sessions: sessions, Turns: []*models.CallTurn{}}
	var live []*models.CallTurn
	for _, state := range []models.CallTurnState{models.CallTurnProvisional, models.CallTurnWithdrawn} {
		turns, err := store.ListCallTurns(ctx, scope, conversationID, state)
		if err != nil {
			return CallProjection{}, err
		}
		for _, turn := range turns {
			switch {
			case turn.CallSessionID == "":
				live = append(live, turn)
			case listed[turn.CallSessionID]:
				projection.Turns = append(projection.Turns, turn)
			}
		}
	}
	// A reader only needs the live turns withdrawn since it last read: the
	// newest ones, like the newest sessions.
	sort.SliceStable(live, func(i, j int) bool { return live[i].UpdatedAt.After(live[j].UpdatedAt) })
	if len(live) > conversationCallProjectionLimit {
		live = live[:conversationCallProjectionLimit]
	}
	projection.Turns = append(projection.Turns, live...)
	return projection, nil
}

func conversationCallProjectionDigest(projection CallProjection) (string, error) {
	type sessionVersion struct {
		ID       string `json:"id"`
		Revision int64  `json:"revision"`
	}
	type turnVersion struct {
		MessageID string `json:"messageId"`
		Revision  int64  `json:"revision"`
	}
	values := struct {
		Sessions []sessionVersion `json:"sessions"`
		Turns    []turnVersion    `json:"turns"`
	}{}
	for _, session := range projection.Sessions {
		values.Sessions = append(values.Sessions, sessionVersion{ID: session.ID, Revision: session.Revision})
	}
	for _, turn := range projection.Turns {
		values.Turns = append(values.Turns, turnVersion{MessageID: turn.MessageID, Revision: turn.Revision})
	}
	encoded, err := json.Marshal(values)
	if err != nil {
		return "", err
	}
	return models.SHA256Digest(encoded), nil
}
