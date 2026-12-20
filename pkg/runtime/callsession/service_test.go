package callsession

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/conversation"
	"github.com/axiom-studio/openseal/pkg/runtime/conversation/conversationtest"
	"github.com/axiom-studio/openseal/pkg/runtime/kerneltest"
)

// recordedRuns records the triggers whose Runs were canceled: a withdrawn
// turn's in canceled, the session's at its end in ended.
type recordedRuns struct{ canceled, ended []string }

func (r *recordedRuns) CancelTurnRuns(_ context.Context, _ models.Scope, _ string, messageIDs []string, why string) error {
	if why == "The call ended." {
		r.ended = append(r.ended, messageIDs...)
		return nil
	}
	r.canceled = append(r.canceled, messageIDs...)
	return nil
}

type callFixture struct {
	t            *testing.T
	ctx          context.Context
	scope        models.Scope
	store        models.ConversationStore
	chats        *conversation.Service
	runs         *recordedRuns
	calls        *Service
	conversation *models.Conversation
	clock        time.Time
}

var (
	ana         = models.ConversationParticipant{Type: models.ConversationParticipantUser, ID: "7"}
	coordinator = models.ConversationParticipant{Type: models.ConversationParticipantService, ID: models.VoiceCallCoordinatorParticipantID}
	finn        = models.ConversationParticipant{Type: models.ConversationParticipantAgent, ID: "finn"}
)

func newCallFixture(t *testing.T) *callFixture {
	t.Helper()
	f := &callFixture{t: t, ctx: context.Background(), scope: models.Scope{Kind: "tenant", ID: "1"}, runs: &recordedRuns{},
		clock: time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)}
	store := kerneltest.NewStore(t)
	f.store = store
	conversationtest.SeedSpace(t, store, f.scope)
	clock := models.WithClock(func() time.Time { return f.clock })
	f.chats = conversation.NewService(store, clock)
	created, _, err := f.chats.CreateConversation(f.ctx, conversation.CreateConversationRequest{
		Scope: f.scope, Owner: models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "finn"}, Title: "Call", IdempotencyKey: "chat",
	})
	if err != nil {
		t.Fatal(err)
	}
	f.conversation = created
	f.calls, err = New(store, f.chats, f.runs, clock)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *callFixture) revision() int64 {
	f.t.Helper()
	current, err := f.chats.GetConversation(f.ctx, f.scope, f.conversation.ID)
	if err != nil {
		f.t.Fatal(err)
	}
	return current.Revision
}

func (f *callFixture) start(id string, kind models.CallSessionKind) *SessionResult {
	f.t.Helper()
	result, err := f.calls.Start(f.ctx, f.startRequest(id, kind))
	if err != nil {
		f.t.Fatalf("start: %v", err)
	}
	return result
}

func (f *callFixture) startRequest(id string, kind models.CallSessionKind) StartRequest {
	return StartRequest{
		Scope: f.scope, ConversationID: f.conversation.ID, CallSessionID: id, Kind: kind, StartedBy: ana, ExpectedRevision: f.revision(),
		Line: Line{Sender: coordinator, SenderDisplayName: "Voice call", Initiator: &ana, Content: "Voice call started.", ResponseMode: "spoken",
			RequiresResponse: true, IdempotencyKey: id + ":start"},
	}
}

func (f *callFixture) turn(session, text, key string, provisional bool) *models.ChannelMessage {
	f.t.Helper()
	posted, err := f.calls.PostTurn(f.ctx, f.turnRequest(session, text, key, provisional))
	if err != nil {
		f.t.Fatalf("post turn %q: %v", text, err)
	}
	return posted.Message
}

func (f *callFixture) turnRequest(session, text, key string, provisional bool) TurnRequest {
	return TurnRequest{CallSessionID: session, Provisional: provisional, Message: conversation.PostChannelMessageRequest{
		Scope: f.scope, ConversationID: f.conversation.ID, ExpectedRevision: f.revision(), Sender: ana, Intent: models.MessageIntentQuestion,
		Content: text, Audience: models.ConversationAudience{Kind: models.ConversationAudienceChannel}, IdempotencyKey: key,
	}}
}

func (f *callFixture) reply(session, text, key string) {
	f.t.Helper()
	if _, err := f.chats.PostChannelMessage(f.ctx, conversation.PostChannelMessageRequest{
		Scope: f.scope, ConversationID: f.conversation.ID, ExpectedRevision: f.revision(), Sender: finn, Intent: models.MessageIntentAnswer,
		Content: text, ResponseMode: "spoken", CallSessionID: session, Audience: models.ConversationAudience{Kind: models.ConversationAudienceChannel}, IdempotencyKey: key,
	}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *callFixture) listedIDs() []string {
	f.t.Helper()
	messages, err := f.chats.ListChannelMessages(f.ctx, models.ChannelMessageFilter{Scope: f.scope, ConversationID: f.conversation.ID, Limit: 100})
	if err != nil {
		f.t.Fatal(err)
	}
	ids := make([]string, 0, len(messages))
	for _, message := range messages {
		ids = append(ids, message.ID)
	}
	return ids
}

func TestStartPostsTheCallLineOnce(t *testing.T) {
	f := newCallFixture(t)
	first := f.start("call-1", models.CallSessionCall)
	line := first.Message.Message
	if first.Session.Status != models.CallSessionActive || first.Session.StartMessageID != line.ID || first.Session.StartedBy != ana {
		t.Fatalf("session = %+v", first.Session)
	}
	if line.CallSessionID != "call-1" || line.Intent != models.MessageIntentUpdate || !line.RequiresResponse || line.Content != "Voice call started." {
		t.Fatalf("call line = %+v", line)
	}
	again := f.start("call-1", models.CallSessionCall)
	if !again.Message.Replayed || again.Message.Message.ID != line.ID || again.Session.Revision != 1 {
		t.Fatalf("restart = %+v", again)
	}
	if _, err := f.calls.Start(f.ctx, f.startRequest("call-1", models.CallSessionMeeting)); !errors.Is(err, models.ErrCallSessionConflict) {
		t.Fatalf("restart as a meeting: %v", err)
	}
}

func TestALineWithoutResponseIsASystemRow(t *testing.T) {
	f := newCallFixture(t)
	request := f.startRequest("meeting-1", models.CallSessionMeeting)
	request.BrowserSessionID, request.Line.RequiresResponse, request.Line.Content = "browser-1", false, "Joined the meeting."
	request.Title, request.Platform = " Courses ", "Google Meet"
	started, err := f.calls.Start(f.ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	if line := started.Message.Message; line.Intent != models.MessageIntentSystem || line.RequiresResponse {
		t.Fatalf("meeting line = %+v", line)
	}
	if started.Session.BrowserSessionID != "browser-1" || started.Session.Kind != models.CallSessionMeeting ||
		started.Session.Title != "Courses" || started.Session.Platform != "Google Meet" {
		t.Fatalf("meeting session = %+v", started.Session)
	}
	request.Title = "Other meeting"
	if _, err := f.calls.Start(f.ctx, request); !errors.Is(err, models.ErrCallSessionConflict) {
		t.Fatalf("restart under another title: %v", err)
	}
	request.Title = strings.Repeat("x", models.MaximumCallLabelBytes+1)
	request.CallSessionID, request.Line.IdempotencyKey = "meeting-2", "meeting-2:start"
	if _, err := f.calls.Start(f.ctx, request); !errors.Is(err, models.ErrInvalidCallSession) {
		t.Fatalf("overlong title: %v", err)
	}
}

func TestTurnsAreSpokenMessagesOfAnActiveSession(t *testing.T) {
	f := newCallFixture(t)
	f.start("call-1", models.CallSessionCall)
	turn := f.turn("call-1", "what's on today", "turn-1", false)
	if turn.CallSessionID != "call-1" || turn.ResponseMode != "spoken" || turn.Provisional {
		t.Fatalf("turn = %+v", turn)
	}
	if _, err := f.store.GetCallTurn(f.ctx, f.scope, f.conversation.ID, turn.ID); !errors.Is(err, models.ErrCallTurnNotFound) {
		t.Fatalf("a settled turn has a turn record: %v", err)
	}
	if _, err := f.calls.PostTurn(f.ctx, f.turnRequest("call-2", "hello", "turn-x", false)); !errors.Is(err, models.ErrCallSessionNotFound) {
		t.Fatalf("turn of an unknown session: %v", err)
	}
	f.end("call-1")
	if _, err := f.calls.PostTurn(f.ctx, f.turnRequest("call-1", "one more thing", "turn-2", false)); !errors.Is(err, models.ErrCallSessionEnded) {
		t.Fatalf("turn after the end: %v", err)
	}
}

func (f *callFixture) end(id string) *SessionResult {
	f.t.Helper()
	result, err := f.calls.End(f.ctx, f.endRequest(id, ""))
	if err != nil {
		f.t.Fatalf("end: %v", err)
	}
	return result
}

func (f *callFixture) endRequest(id, outcome string) EndRequest {
	return EndRequest{
		Scope: f.scope, ConversationID: f.conversation.ID, CallSessionID: id, Reason: "hangup", Outcome: outcome, ExpectedRevision: f.revision(),
		Line: Line{Sender: coordinator, SenderDisplayName: "Voice call", Content: "Voice call ended.", ResponseMode: "spoken", IdempotencyKey: id + ":end"},
	}
}

func TestEndKeepsTheHostsOutcomeLine(t *testing.T) {
	f := newCallFixture(t)
	f.start("call-1", models.CallSessionCall)
	if _, err := f.calls.End(f.ctx, f.endRequest("call-1", "Booked a table\nfor four")); !errors.Is(err, models.ErrInvalidCallSession) {
		t.Fatalf("two-line outcome: %v", err)
	}
	ended, err := f.calls.End(f.ctx, f.endRequest("call-1", " Booked a table for four "))
	if err != nil || ended.Session.Summary.Outcome != "Booked a table for four" {
		t.Fatalf("end = %+v, %v", ended, err)
	}
}

func TestProvisionalTurnConfirmedWithTheSameWords(t *testing.T) {
	f := newCallFixture(t)
	f.start("call-1", models.CallSessionCall)
	turn := f.turn("call-1", "book a table", "turn-1", true)
	if !turn.Provisional {
		t.Fatalf("turn = %+v", turn)
	}
	record, err := f.store.GetCallTurn(f.ctx, f.scope, f.conversation.ID, turn.ID)
	if err != nil || record.State != models.CallTurnProvisional || record.CallSessionID != "call-1" {
		t.Fatalf("turn record = %+v, %v", record, err)
	}
	for range 2 { // the second confirm replays
		confirmed, err := f.calls.Confirm(f.ctx, ConfirmRequest{Scope: f.scope, ConversationID: f.conversation.ID, CallSessionID: "call-1", MessageID: turn.ID, Content: " book a table "})
		if err != nil || confirmed.Replaced || confirmed.Message.ID != turn.ID || confirmed.Turn.State != models.CallTurnConfirmed {
			t.Fatalf("confirm = %+v, %v", confirmed, err)
		}
	}
	if len(f.runs.canceled) != 0 {
		t.Fatalf("a confirmed turn canceled Runs: %v", f.runs.canceled)
	}
	if _, err := f.calls.Confirm(f.ctx, ConfirmRequest{Scope: f.scope, ConversationID: f.conversation.ID, CallSessionID: "call-1", MessageID: turn.ID, Content: "other"}); !errors.Is(err, models.ErrCallTurnSettled) {
		t.Fatalf("confirm a confirmed turn with other words: %v", err)
	}
	if _, err := f.calls.Withdraw(f.ctx, WithdrawRequest{Scope: f.scope, ConversationID: f.conversation.ID, CallSessionID: "call-1", MessageID: turn.ID}); !errors.Is(err, models.ErrCallTurnSettled) {
		t.Fatalf("withdraw a confirmed turn: %v", err)
	}
}

func TestProvisionalTurnConfirmedWithOtherWordsIsReplaced(t *testing.T) {
	f := newCallFixture(t)
	f.start("call-1", models.CallSessionCall)
	turn := f.turn("call-1", "book a table for", "turn-1", true)
	confirm := ConfirmRequest{Scope: f.scope, ConversationID: f.conversation.ID, CallSessionID: "call-1", MessageID: turn.ID, Content: "book a table for four"}
	replaced, err := f.calls.Confirm(f.ctx, confirm)
	if err != nil || !replaced.Replaced || replaced.Turn.State != models.CallTurnWithdrawn || replaced.Turn.ReplacedByMessageID != replaced.Message.ID {
		t.Fatalf("confirm = %+v, %v", replaced, err)
	}
	committed := replaced.Message
	if committed.Content != "book a table for four" || committed.Provisional || committed.CallSessionID != "call-1" || committed.Sender != ana || committed.ResponseMode != "spoken" {
		t.Fatalf("committed turn = %+v", committed)
	}
	if !slices.Equal(f.runs.canceled, []string{turn.ID}) {
		t.Fatalf("canceled = %v", f.runs.canceled)
	}
	again, err := f.calls.Confirm(f.ctx, confirm)
	if err != nil || again.Message.ID != committed.ID {
		t.Fatalf("replayed confirm = %+v, %v", again, err)
	}
	listed := f.listedIDs()
	if slices.Contains(listed, turn.ID) || !slices.Contains(listed, committed.ID) {
		t.Fatalf("listed = %v (withdrawn %s, committed %s)", listed, turn.ID, committed.ID)
	}
	if kept, err := f.chats.GetChannelMessage(f.ctx, f.scope, f.conversation.ID, turn.ID); err != nil || kept == nil {
		t.Fatalf("the withdrawn turn is gone from direct reads: %v", err)
	}
}

func TestWithdrawHidesTheTurn(t *testing.T) {
	f := newCallFixture(t)
	f.start("call-1", models.CallSessionCall)
	turn := f.turn("call-1", "uh so", "turn-1", true)
	withdraw := WithdrawRequest{Scope: f.scope, ConversationID: f.conversation.ID, CallSessionID: "call-1", MessageID: turn.ID}
	for range 2 { // the second withdraw replays
		withdrawn, err := f.calls.Withdraw(f.ctx, withdraw)
		if err != nil || withdrawn.State != models.CallTurnWithdrawn {
			t.Fatalf("withdraw = %+v, %v", withdrawn, err)
		}
	}
	if !slices.Equal(f.runs.canceled, []string{turn.ID}) {
		t.Fatalf("canceled = %v", f.runs.canceled)
	}
	if slices.Contains(f.listedIDs(), turn.ID) {
		t.Fatal("the withdrawn turn is still listed")
	}
	if _, err := f.calls.Confirm(f.ctx, ConfirmRequest{Scope: f.scope, ConversationID: f.conversation.ID, CallSessionID: "call-1", MessageID: turn.ID, Content: "uh so"}); !errors.Is(err, models.ErrCallTurnSettled) {
		t.Fatalf("confirm a withdrawn turn: %v", err)
	}
	if _, err := f.calls.Withdraw(f.ctx, WithdrawRequest{Scope: f.scope, ConversationID: f.conversation.ID, CallSessionID: "call-2", MessageID: turn.ID}); !errors.Is(err, models.ErrCallTurnNotFound) {
		t.Fatalf("withdraw through another session: %v", err)
	}
}

func TestEndCountsTheSessionAndWithdrawsOpenTurns(t *testing.T) {
	f := newCallFixture(t)
	started := f.start("call-1", models.CallSessionCall)
	f.reply("call-1", "Hi, what can I do?", "greeting")
	f.turn("call-1", "what's on today", "turn-1", false)
	f.reply("call-1", "Two meetings.", "reply-1")
	gone := f.turn("call-1", "and tomorrow", "turn-2", true)
	if _, err := f.calls.Withdraw(f.ctx, WithdrawRequest{Scope: f.scope, ConversationID: f.conversation.ID, CallSessionID: "call-1", MessageID: gone.ID}); err != nil {
		t.Fatal(err)
	}
	open := f.turn("call-1", "thanks b", "turn-3", true)
	typed, _ := f.chats.PostChannelMessage(f.ctx, conversation.PostChannelMessageRequest{ // typed outside the call
		Scope: f.scope, ConversationID: f.conversation.ID, ExpectedRevision: f.revision(), Sender: ana, Intent: models.MessageIntentQuestion,
		Content: "typed", Audience: models.ConversationAudience{Kind: models.ConversationAudienceChannel}, IdempotencyKey: "typed",
	})
	f.clock = f.clock.Add(95 * time.Second)

	ended := f.end("call-1")
	session := ended.Session
	if session.Status != models.CallSessionEnded || session.EndReason != "hangup" || session.EndMessageID != ended.Message.Message.ID ||
		session.EndedAt == nil || !session.StartedAt.Equal(started.Session.StartedAt) {
		t.Fatalf("ended session = %+v", session)
	}
	if want := (models.CallSummary{Turns: 1, Replies: 2, DurationSeconds: 95}); *session.Summary != want {
		t.Fatalf("summary = %+v, want %+v", *session.Summary, want)
	}
	if row := ended.Message.Message; row.CallSessionID != "call-1" || row.Intent != models.MessageIntentSystem || row.Content != "Voice call ended." {
		t.Fatalf("end row = %+v", row)
	}
	turn, err := f.store.GetCallTurn(f.ctx, f.scope, f.conversation.ID, open.ID)
	if err != nil || turn.State != models.CallTurnWithdrawn {
		t.Fatalf("open turn after the end = %+v, %v", turn, err)
	}
	// The end cancels the Runs every message of the call started, the call
	// line first, and not the typed message's.
	if len(f.runs.ended) != 4 || f.runs.ended[0] != started.Session.StartMessageID || slices.Contains(f.runs.ended, typed.Message.ID) ||
		slices.Contains(f.runs.ended, open.ID) || slices.Contains(f.runs.ended, ended.Message.Message.ID) {
		t.Fatalf("Runs canceled at the end were triggered by %v", f.runs.ended)
	}
	replay := f.end("call-1")
	if replay.Session.Revision != session.Revision || replay.Message.Message.ID != session.EndMessageID {
		t.Fatalf("replayed end = %+v", replay)
	}
}

func TestConcurrentStartsOpenOneSession(t *testing.T) {
	f := newCallFixture(t)
	request := f.startRequest("call-1", models.CallSessionCall)
	results := make(chan error, 6)
	for range cap(results) {
		go func() {
			_, err := f.calls.Start(f.ctx, request)
			results <- err
		}()
	}
	for range cap(results) {
		if err := <-results; err != nil {
			t.Fatalf("concurrent start: %v", err)
		}
	}
	sessions, err := f.store.ListCallSessions(f.ctx, models.CallSessionFilter{Scope: f.scope, ConversationID: f.conversation.ID, Limit: 10})
	if err != nil || len(sessions) != 1 {
		t.Fatalf("sessions = %v, %v", sessions, err)
	}
}

func TestCutMarksHowMuchOfAReplyWasHeard(t *testing.T) {
	f := newCallFixture(t)
	f.start("call-1", models.CallSessionCall)
	f.reply("call-1", "Two meetings today, then dinner.", "reply-1")
	listed, err := f.chats.ListChannelMessages(f.ctx, models.ChannelMessageFilter{Scope: f.scope, ConversationID: f.conversation.ID, Limit: 10, Descending: true})
	if err != nil {
		t.Fatal(err)
	}
	reply := listed[0]
	cut := CutRequest{Scope: f.scope, ConversationID: f.conversation.ID, CallSessionID: "call-1", MessageID: reply.ID, HeardCharacters: 12}
	session, err := f.calls.Cut(f.ctx, cut)
	if err != nil || len(session.Cuts) != 1 || session.Cuts[0].MessageID != reply.ID || session.Cuts[0].HeardCharacters != 12 {
		t.Fatalf("cut = %+v, %v", session, err)
	}
	replayed, err := f.calls.Cut(f.ctx, cut)
	if err != nil || replayed.Revision != session.Revision {
		t.Fatalf("same cut again = %+v, %v", replayed, err)
	}
	cut.HeardCharacters = 15
	if moved, err := f.calls.Cut(f.ctx, cut); err != nil || len(moved.Cuts) != 1 || moved.Cuts[0].HeardCharacters != 15 {
		t.Fatalf("moved cut = %+v, %v", moved, err)
	}
	f.end("call-1")
	cut.HeardCharacters = 16
	if _, err := f.calls.Cut(f.ctx, cut); err != nil {
		t.Fatalf("cut after the end: %v", err)
	}
	for name, bad := range map[string]CutRequest{
		"beyond the reply": {Scope: f.scope, ConversationID: f.conversation.ID, CallSessionID: "call-1", MessageID: reply.ID, HeardCharacters: 1000},
		"another session":  {Scope: f.scope, ConversationID: f.conversation.ID, CallSessionID: "call-2", MessageID: reply.ID},
		"a person's turn":  {Scope: f.scope, ConversationID: f.conversation.ID, CallSessionID: "call-1", MessageID: listed[len(listed)-1].ID},
	} {
		if _, err := f.calls.Cut(f.ctx, bad); !errors.Is(err, models.ErrInvalidCallSession) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func (f *callFixture) endLine(session *models.CallSession) Line {
	return Line{Sender: coordinator, SenderDisplayName: "Voice call", Initiator: &ana, Content: "Voice call ended.", ResponseMode: "spoken",
		IdempotencyKey: session.ID + ":end"}
}

// A new call by the same person in the conversation ends their live one
// first, so only one session posts what they say; a meeting of theirs and
// another person's call stay live.
func TestStartEndsTheStartersOtherLiveCall(t *testing.T) {
	f := newCallFixture(t)
	f.start("call-1", models.CallSessionCall)
	meeting := f.startRequest("meeting-1", models.CallSessionMeeting)
	meeting.BrowserSessionID, meeting.Title, meeting.Platform = "browser-1", "Courses", "Google Meet"
	if _, err := f.calls.Start(f.ctx, meeting); err != nil {
		t.Fatal(err)
	}
	other := f.startRequest("call-ben", models.CallSessionCall)
	other.StartedBy = models.ConversationParticipant{Type: models.ConversationParticipantUser, ID: "8"}
	if _, err := f.calls.Start(f.ctx, other); err != nil {
		t.Fatal(err)
	}

	request := f.startRequest("call-2", models.CallSessionCall)
	if _, err := f.calls.Start(f.ctx, request); !errors.Is(err, models.ErrInvalidCallSession) {
		t.Fatalf("start without an end line over a live call: %v", err)
	}
	request.EndLine = f.endLine
	started, err := f.calls.Start(f.ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	if started.Session.Status != models.CallSessionActive {
		t.Fatalf("new session = %+v", started.Session)
	}
	old, err := f.store.GetCallSession(f.ctx, f.scope, "call-1")
	if err != nil || old.Status != models.CallSessionEnded || old.EndReason != ReasonSuperseded {
		t.Fatalf("superseded session = %+v, %v", old, err)
	}
	for _, id := range []string{"meeting-1", "call-ben"} {
		kept, err := f.store.GetCallSession(f.ctx, f.scope, id)
		if err != nil || kept.Status != models.CallSessionActive {
			t.Fatalf("%s = %+v, %v", id, kept, err)
		}
	}
	if _, err := f.calls.PostTurn(f.ctx, f.turnRequest("call-1", "hello", "late", false)); !errors.Is(err, models.ErrCallSessionEnded) {
		t.Fatalf("turn into the superseded call: %v", err)
	}
	// Starting the new session again replays it and ends nothing more.
	if again, err := f.calls.Start(f.ctx, f.startRequest("call-2", models.CallSessionCall)); err != nil || again.Session.ID != "call-2" {
		t.Fatalf("restart = %+v, %v", again, err)
	}
}
