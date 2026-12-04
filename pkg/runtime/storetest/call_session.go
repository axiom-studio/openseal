package storetest

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/axiom-studio/openseal/pkg/models"
)

// RunCallSessionContract checks a store's call sessions and call turns:
// create, read, list newest first per conversation, revision CAS, and turns
// listed by state.
func RunCallSessionContract(t *testing.T, store models.CallSessionStore) {
	t.Helper()
	ctx := context.Background()
	scope := models.Scope{Kind: "tenant", ID: "1"}
	start := time.Now().UTC().Truncate(time.Millisecond)
	session := func(id, conversationID string, at time.Time) *models.CallSession {
		return &models.CallSession{ID: id, Scope: scope, ConversationID: conversationID, Kind: models.CallSessionCall,
			StartedBy: models.ConversationParticipant{Type: models.ConversationParticipantUser, ID: "7"},
			Status:    models.CallSessionActive, StartMessageID: "start-" + id, Revision: 1, StartedAt: at}
	}
	first, second := session("call-1", "chat", start), session("call-2", "chat", start.Add(time.Minute))
	for _, s := range []*models.CallSession{first, second, session("call-3", "other", start)} {
		if err := store.SaveCallSession(ctx, s, 0); err != nil {
			t.Fatalf("create %s: %v", s.ID, err)
		}
	}
	if err := store.SaveCallSession(ctx, session("call-1", "chat", start), 0); !errors.Is(err, models.ErrCallSessionConflict) {
		t.Fatalf("create twice: %v", err)
	}
	listed, err := store.ListCallSessions(ctx, scope, "chat", 10)
	if err != nil || len(listed) != 2 || listed[0].ID != "call-2" || listed[1].ID != "call-1" {
		t.Fatalf("list = %v, %v", listed, err)
	}
	if limited, err := store.ListCallSessions(ctx, scope, "chat", 1); err != nil || len(limited) != 1 || limited[0].ID != "call-2" {
		t.Fatalf("limited list = %v, %v", limited, err)
	}
	if _, err := store.GetCallSession(ctx, models.Scope{Kind: "tenant", ID: "2"}, "call-1"); !errors.Is(err, models.ErrCallSessionNotFound) {
		t.Fatalf("another scope's session: %v", err)
	}
	ended := models.CloneCallSession(first)
	endedAt := start.Add(5 * time.Minute)
	ended.Status, ended.EndedAt, ended.EndMessageID, ended.EndReason, ended.Revision = models.CallSessionEnded, &endedAt, "end-1", "hangup", 2
	ended.Summary = &models.CallSummary{Turns: 3, Replies: 2, DurationSeconds: 300}
	if err := store.SaveCallSession(ctx, ended, 1); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveCallSession(ctx, ended, 1); !errors.Is(err, models.ErrCallSessionConflict) {
		t.Fatalf("stale revision: %v", err)
	}
	moved := models.CloneCallSession(ended)
	moved.ConversationID, moved.Revision = "other", 3
	if err := store.SaveCallSession(ctx, moved, 2); !errors.Is(err, models.ErrCallSessionConflict) {
		t.Fatalf("moved to another conversation: %v", err)
	}
	reread, err := store.GetCallSession(ctx, scope, "call-1")
	if err != nil || reread.Status != models.CallSessionEnded || reread.Summary == nil || reread.Summary.Turns != 3 || reread.EndReason != "hangup" {
		t.Fatalf("after end = %+v, %v", reread, err)
	}

	turn := func(messageID string, at time.Time) *models.CallTurn {
		return &models.CallTurn{Scope: scope, ConversationID: "chat", CallSessionID: "call-2", MessageID: messageID,
			State: models.CallTurnProvisional, Revision: 1, UpdatedAt: at}
	}
	for i, id := range []string{"m1", "m2", "m3"} {
		if err := store.SaveCallTurn(ctx, turn(id, start.Add(time.Duration(i)*time.Second)), 0); err != nil {
			t.Fatalf("create turn %s: %v", id, err)
		}
	}
	if _, err := store.GetCallTurn(ctx, scope, "chat", "settled"); !errors.Is(err, models.ErrCallTurnNotFound) {
		t.Fatalf("a turn that was never provisional: %v", err)
	}
	withdrawn := turn("m1", start.Add(time.Minute))
	withdrawn.State, withdrawn.ReplacedByMessageID, withdrawn.Revision = models.CallTurnWithdrawn, "m4", 2
	if err := store.SaveCallTurn(ctx, withdrawn, 1); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveCallTurn(ctx, withdrawn, 1); !errors.Is(err, models.ErrCallSessionConflict) {
		t.Fatalf("stale turn revision: %v", err)
	}
	confirmed := turn("m2", start.Add(time.Minute))
	confirmed.State, confirmed.Revision = models.CallTurnConfirmed, 2
	if err := store.SaveCallTurn(ctx, confirmed, 1); err != nil {
		t.Fatal(err)
	}
	provisional, err := store.ListCallTurns(ctx, scope, "chat", models.CallTurnProvisional)
	if err != nil || len(provisional) != 1 || provisional[0].MessageID != "m3" {
		t.Fatalf("provisional turns = %v, %v", provisional, err)
	}
	gone, err := store.ListCallTurns(ctx, scope, "chat", models.CallTurnWithdrawn)
	if err != nil || len(gone) != 1 || gone[0].MessageID != "m1" || gone[0].ReplacedByMessageID != "m4" {
		t.Fatalf("withdrawn turns = %v, %v", gone, err)
	}
	if got, err := store.GetCallTurn(ctx, scope, "chat", "m2"); err != nil || got.State != models.CallTurnConfirmed || got.Revision != 2 {
		t.Fatalf("confirmed turn = %+v, %v", got, err)
	}
}
