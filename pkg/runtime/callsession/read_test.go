package callsession

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/axiom-studio/openseal/pkg/models"
)

func TestListPagesSessionsNewestFirst(t *testing.T) {
	f := newCallFixture(t)
	for _, id := range []string{"call-1", "call-2", "call-3"} {
		f.start(id, models.CallSessionCall)
		f.end(id)
		f.clock = f.clock.Add(time.Minute)
	}
	var seen []string
	cursor := ""
	for range 3 {
		page, err := f.calls.List(f.ctx, ListRequest{Scope: f.scope, ConversationID: f.conversation.ID, Cursor: cursor, Limit: 2})
		if err != nil {
			t.Fatal(err)
		}
		for _, session := range page.Sessions {
			seen = append(seen, session.ID)
		}
		if cursor = page.NextCursor; cursor == "" {
			break
		}
	}
	if !slices.Equal(seen, []string{"call-3", "call-2", "call-1"}) {
		t.Fatalf("listed = %v", seen)
	}
	mine, err := f.calls.List(f.ctx, ListRequest{Scope: f.scope, StartedBy: &ana, Owner: &f.conversation.Owner})
	if err != nil || len(mine.Sessions) != 3 || mine.Sessions[0].Owner != f.conversation.Owner {
		t.Fatalf("a person's sessions with the Agent = %+v, %v", mine, err)
	}
	if _, err := f.calls.List(f.ctx, ListRequest{Scope: f.scope, ConversationID: f.conversation.ID, Cursor: "not-a-cursor"}); !errors.Is(err, models.ErrInvalidCallSession) {
		t.Fatalf("bad cursor: %v", err)
	}
}

func TestTranscriptIsWhatWasSaid(t *testing.T) {
	f := newCallFixture(t)
	f.start("call-1", models.CallSessionCall)
	f.reply("call-1", "Hi, what can I do?", "greeting")
	f.turn("call-1", "what's on today", "turn-1", false)
	f.reply("call-1", "Two meetings, then dinner.", "reply-1")
	gone := f.turn("call-1", "uh", "turn-2", true)
	if _, err := f.calls.Withdraw(f.ctx, WithdrawRequest{Scope: f.scope, ConversationID: f.conversation.ID, CallSessionID: "call-1", MessageID: gone.ID}); err != nil {
		t.Fatal(err)
	}
	open := f.turn("call-1", "and tomorrow", "turn-3", true)
	transcript, err := f.calls.Transcript(f.ctx, TranscriptRequest{Scope: f.scope, ConversationID: f.conversation.ID, CallSessionID: "call-1"})
	if err != nil {
		t.Fatal(err)
	}
	var said []string
	for _, entry := range transcript.Entries {
		said = append(said, entry.Role+": "+entry.Text)
	}
	if !slices.Equal(said, []string{"agent: Hi, what can I do?", "person: what's on today", "agent: Two meetings, then dinner.", "person: and tomorrow"}) {
		t.Fatalf("transcript = %q", said)
	}
	last := transcript.Entries[3]
	if !last.Provisional || last.MessageID != open.ID || transcript.NextAfterSequence != 0 {
		t.Fatalf("open turn = %+v, next %d", last, transcript.NextAfterSequence)
	}
	reply := transcript.Entries[2]
	if _, err := f.calls.Cut(f.ctx, CutRequest{Scope: f.scope, ConversationID: f.conversation.ID, CallSessionID: "call-1", MessageID: reply.MessageID, HeardCharacters: 12}); err != nil {
		t.Fatal(err)
	}
	first, err := f.calls.Transcript(f.ctx, TranscriptRequest{Scope: f.scope, ConversationID: f.conversation.ID, CallSessionID: "call-1", Limit: 3})
	if err != nil || len(first.Entries) != 3 || first.NextAfterSequence == 0 || first.Entries[2].HeardCharacters == nil || *first.Entries[2].HeardCharacters != 12 {
		t.Fatalf("first page = %+v, %v", first, err)
	}
	rest, err := f.calls.Transcript(f.ctx, TranscriptRequest{Scope: f.scope, ConversationID: f.conversation.ID, CallSessionID: "call-1", AfterSequence: first.NextAfterSequence})
	if err != nil || len(rest.Entries) != 1 || rest.Entries[0].MessageID != open.ID {
		t.Fatalf("rest = %+v, %v", rest, err)
	}
}
