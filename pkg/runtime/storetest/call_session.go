package storetest

import (
	"context"
	"errors"
	"slices"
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
	finn := models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "finn"}
	ana := models.ConversationParticipant{Type: models.ConversationParticipantUser, ID: "7"}
	session := func(id, conversationID string, at time.Time) *models.CallSession {
		return &models.CallSession{ID: id, Scope: scope, ConversationID: conversationID, Kind: models.CallSessionCall, Owner: finn,
			StartedBy: ana,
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
	ids := func(filter models.CallSessionFilter) []string {
		t.Helper()
		filter.Scope = scope
		listed, err := store.ListCallSessions(ctx, filter)
		if err != nil {
			t.Fatalf("list %+v: %v", filter, err)
		}
		out := []string{}
		for _, s := range listed {
			out = append(out, s.ID)
		}
		return out
	}
	if got := ids(models.CallSessionFilter{ConversationID: "chat", Limit: 10}); !slices.Equal(got, []string{"call-2", "call-1"}) {
		t.Fatalf("conversation list = %v", got)
	}
	if got := ids(models.CallSessionFilter{ConversationID: "chat", Limit: 1}); !slices.Equal(got, []string{"call-2"}) {
		t.Fatalf("first page = %v", got)
	}
	if got := ids(models.CallSessionFilter{ConversationID: "chat", Limit: 10, Before: &models.CallSessionCursor{StartedAt: second.StartedAt, ID: second.ID}}); !slices.Equal(got, []string{"call-1"}) {
		t.Fatalf("next page = %v", got)
	}
	if got := ids(models.CallSessionFilter{StartedBy: &ana, Owner: &finn, Limit: 10}); !slices.Equal(got, []string{"call-2", "call-3", "call-1"}) {
		t.Fatalf("person's sessions with finn = %v", got)
	}
	other := models.ConversationParticipant{Type: models.ConversationParticipantUser, ID: "8"}
	if got := ids(models.CallSessionFilter{StartedBy: &other, Limit: 10}); len(got) != 0 {
		t.Fatalf("another person's sessions = %v", got)
	}
	if _, err := store.ListCallSessions(ctx, models.CallSessionFilter{Scope: scope, Limit: 10}); !errors.Is(err, models.ErrInvalidCallSession) {
		t.Fatalf("unfiltered list: %v", err)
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
