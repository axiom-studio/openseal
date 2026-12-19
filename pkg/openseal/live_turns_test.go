package openseal

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/kerneltest"
	"github.com/axiom-studio/openseal/pkg/runtime/store/sqlite"
)

type liveTurnChat struct {
	t            *testing.T
	ctx          context.Context
	engine       *Engine
	store        *sqlite.Store
	scope        Scope
	conversation *Conversation
	ana          ConversationParticipant
}

// newLiveTurnChat is a chat with Agent finn whose messages schedule Runs;
// the Runs run only once the engine is started.
func newLiveTurnChat(t *testing.T, scopeID string) *liveTurnChat {
	t.Helper()
	store := kerneltest.NewStore(t)
	scope := Scope{Kind: "tenant", ID: scopeID}
	var engine *Engine
	host := &loopStepHost{decide: func(context.Context, ModelStepRequest) (loopReply, error) {
		return loopReply{Text: "Opened."}, nil
	}}
	resolver := loopResolver(&engine, host)
	var err error
	engine, err = New(WithStore(store), WithConversationCoordinator(
		ConversationParticipantSourceFunc(func(context.Context, ConversationParticipantQuery) ([]ConversationParticipantBinding, error) {
			return nil, errors.New("an Agent chat has no Team roster")
		}),
		ConversationRouterFunc(func(context.Context, ConversationRouteRequest) (ConversationRouteDecision, error) {
			return ConversationRouteDecision{}, errors.New("an Agent chat routes no Team messages")
		}), DefaultConversationCoordinatorConfig()),
		WithDynamicConversationRuns(ConversationRunConfig{
			Runner: ConversationRunTurnRunnerConfig{AgentTurns: resolver},
			Workers: DynamicAgentRunWorkerConfig{
				Kind: RunKindConversation, AssignedAgentID: "finn", Concurrency: 1, PollInterval: 5 * time.Millisecond,
				ReconcileInterval: 5 * time.Millisecond, LeaseDuration: time.Second, TurnLeaseDuration: time.Second,
			},
			Reconciler: ConversationRunReconcilerConfig{Interval: 100 * time.Millisecond},
		}, WorkerScopeSourceFunc(func(context.Context) ([]Scope, error) { return []Scope{scope}, nil })))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { engine.Close() })
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	t.Cleanup(cancel)
	registerLoopAgent(t, ctx, engine, scope, "finn")
	conversation, _, err := engine.CreateConversation(ctx, CreateConversationRequest{
		Scope: scope, Owner: ObjectiveOwner{Type: OwnerTypeAgent, ID: "finn"}, Title: "Desktop", IdempotencyKey: "desktop-chat",
	})
	if err != nil {
		t.Fatal(err)
	}
	return &liveTurnChat{t: t, ctx: ctx, engine: engine, store: store, scope: scope, conversation: conversation,
		ana: ConversationParticipant{Type: ConversationParticipantUser, ID: "operator"}}
}

func (c *liveTurnChat) revision() int64 {
	c.t.Helper()
	current, err := c.engine.GetConversation(c.ctx, c.scope, c.conversation.ID)
	if err != nil {
		c.t.Fatal(err)
	}
	return current.Revision
}

func (c *liveTurnChat) post(key string) *ChannelMessageCommitResult {
	c.t.Helper()
	posted, err := c.engine.PostLiveTurn(c.ctx, c.request(key))
	if err != nil {
		c.t.Fatalf("post live turn %s: %v", key, err)
	}
	return posted
}

func (c *liveTurnChat) request(key string) PostLiveTurnRequest {
	return PostLiveTurnRequest{
		Scope: c.scope, ConversationID: c.conversation.ID, ExpectedRevision: c.revision(), Sender: c.ana,
		LiveModel: "gpt-realtime", SentFromComputerID: "computer-1",
		Audience: ConversationAudience{Kind: ConversationAudienceChannel}, IdempotencyKey: key,
	}
}

func (c *liveTurnChat) listed(messageID string) bool {
	c.t.Helper()
	messages, err := c.engine.ListChannelMessages(c.ctx, ChannelMessageFilter{Scope: c.scope, ConversationID: c.conversation.ID, Limit: 100})
	if err != nil {
		c.t.Fatal(err)
	}
	for _, message := range messages {
		if message.ID == messageID {
			return true
		}
	}
	return false
}

// A live turn is posted with no words and starts its Run; confirming fills
// the words in place, keeps the Run and reaches change readers again.
func TestEngineLiveTurnConfirmFillsTheWordsInPlace(t *testing.T) {
	t.Parallel()
	chat := newLiveTurnChat(t, "live-confirm")
	posted := chat.post("talk-1")
	turn := posted.Message
	if !turn.Provisional || turn.Content != "" || turn.RunMode != RunModeReflex || turn.LiveModel != "gpt-realtime" || turn.Revision != 0 {
		t.Fatalf("posted live turn = %#v", turn)
	}
	changes, err := chat.engine.ListConversationChanges(chat.ctx, ConversationChangeRequest{Scope: chat.scope, ConversationID: chat.conversation.ID})
	if err != nil {
		t.Fatal(err)
	}

	if posted.Run == nil {
		t.Fatal("the live turn started no run")
	}
	// The Run may finish before the live session's transcript arrives.
	if err := chat.engine.Start(chat.ctx); err != nil {
		t.Fatal(err)
	}
	defer chat.engine.Stop()
	done := waitForRunStatus(t, chat.ctx, chat.engine, chat.scope, posted.Run.ID, AgentRunStatusCompleted)
	entry := func() *models.SessionEntry {
		entries, err := chat.store.ListAgentSessionEntries(chat.ctx, models.SessionEntryFilter{
			Scope: chat.scope, SessionID: done.SessionID, SourceKey: models.ChannelMessageSourceKey(turn.ID),
		})
		if err != nil || len(entries) != 1 {
			t.Fatalf("the Run's entry of the live turn = %#v, %v", entries, err)
		}
		return entries[0]
	}
	read := entry()
	if !strings.Contains(read.User.Content[0].Text, "spoken live") || strings.Contains(read.User.Content[0].Text, "(no text)") {
		t.Fatalf("the Run read the live turn as %#v", read)
	}

	confirm := ConfirmLiveTurnRequest{Scope: chat.scope, ConversationID: chat.conversation.ID, MessageID: turn.ID, Sender: chat.ana, Content: " open spotify "}
	confirmed, err := chat.engine.ConfirmLiveTurn(chat.ctx, confirm)
	if err != nil || confirmed.ID != turn.ID || confirmed.Content != "open spotify" || confirmed.Provisional || confirmed.Revision <= posted.Conversation.Revision {
		t.Fatalf("confirm = %#v, %v", confirmed, err)
	}
	if run, err := chat.engine.GetAgentRun(chat.ctx, chat.scope, posted.Run.ID); err != nil || run.Status != AgentRunStatusCompleted {
		t.Fatalf("the confirmed turn's run = %#v, %v", run, err)
	}
	read = entry()
	if !strings.HasSuffix(read.User.Content[0].Text, "\nopen spotify") || strings.Contains(read.User.Content[0].Text, "spoken live") {
		t.Fatalf("the Run's entry after confirm = %#v", read)
	}
	next, err := chat.engine.ListConversationChanges(chat.ctx, ConversationChangeRequest{Scope: chat.scope, ConversationID: chat.conversation.ID, Cursor: changes.Cursor})
	if err != nil || len(next.Messages) == 0 || next.Messages[0].ID != turn.ID || next.Messages[0].Content != "open spotify" {
		t.Fatalf("changes after confirm = %#v, %v", next, err)
	}
	quiet, err := chat.engine.ListConversationChanges(chat.ctx, ConversationChangeRequest{Scope: chat.scope, ConversationID: chat.conversation.ID, Cursor: next.Cursor})
	if err != nil || len(quiet.Messages) != 0 {
		t.Fatalf("changes past the confirm = %#v, %v", quiet, err)
	}

	if again, err := chat.engine.ConfirmLiveTurn(chat.ctx, confirm); err != nil || again.Revision != confirmed.Revision {
		t.Fatalf("confirm replay = %#v, %v", again, err)
	}
	confirm.Content = "open slack"
	if _, err := chat.engine.ConfirmLiveTurn(chat.ctx, confirm); !errors.Is(err, ErrLiveTurnSettled) {
		t.Fatalf("confirm with other words = %v, want settled", err)
	}
	if _, err := chat.engine.WithdrawLiveTurn(chat.ctx, WithdrawLiveTurnRequest{Scope: chat.scope, ConversationID: chat.conversation.ID, MessageID: turn.ID, Sender: chat.ana}); !errors.Is(err, ErrLiveTurnSettled) {
		t.Fatalf("withdraw a confirmed turn = %v, want settled", err)
	}
	reposted, err := chat.engine.PostLiveTurn(chat.ctx, PostLiveTurnRequest{
		Scope: chat.scope, ConversationID: chat.conversation.ID, ExpectedRevision: posted.Conversation.Revision, Sender: chat.ana,
		LiveModel: "gpt-realtime", SentFromComputerID: "computer-1",
		Audience: ConversationAudience{Kind: ConversationAudienceChannel}, IdempotencyKey: "talk-1",
	})
	if err != nil || !reposted.Replayed || reposted.Message.Content != "open spotify" {
		t.Fatalf("repost of a confirmed turn = %#v, %v", reposted, err)
	}
}

// A live turn the person said nothing in is withdrawn: its Run is canceled
// and it leaves the listing, and it can no longer be confirmed.
func TestEngineLiveTurnWithdrawCancelsAndHides(t *testing.T) {
	t.Parallel()
	chat := newLiveTurnChat(t, "live-withdraw")
	posted := chat.post("noise-1")
	turn := posted.Message
	if !chat.listed(turn.ID) {
		t.Fatal("the posted live turn is not listed")
	}
	withdraw := WithdrawLiveTurnRequest{Scope: chat.scope, ConversationID: chat.conversation.ID, MessageID: turn.ID, Sender: chat.ana}
	stranger := withdraw
	stranger.Sender = ConversationParticipant{Type: ConversationParticipantUser, ID: "8"}
	if _, err := chat.engine.WithdrawLiveTurn(chat.ctx, stranger); !errors.Is(err, ErrLiveTurnNotFound) {
		t.Fatalf("withdraw by another person = %v, want not found", err)
	}
	withdrawn, err := chat.engine.WithdrawLiveTurn(chat.ctx, withdraw)
	if err != nil || withdrawn.State != CallTurnWithdrawn || withdrawn.CallSessionID != "" {
		t.Fatalf("withdraw = %#v, %v", withdrawn, err)
	}
	if posted.Run == nil {
		t.Fatal("the live turn started no run")
	}
	{
		run, err := chat.engine.GetAgentRun(chat.ctx, chat.scope, posted.Run.ID)
		if err != nil || run.Status != AgentRunStatusCanceled {
			t.Fatalf("the withdrawn turn's run = %#v, %v", run, err)
		}
	}
	if chat.listed(turn.ID) {
		t.Fatal("the withdrawn live turn is still listed")
	}
	if again, err := chat.engine.WithdrawLiveTurn(chat.ctx, withdraw); err != nil || again.Revision != withdrawn.Revision {
		t.Fatalf("withdraw replay = %#v, %v", again, err)
	}
	if _, err := chat.engine.ConfirmLiveTurn(chat.ctx, ConfirmLiveTurnRequest{
		Scope: chat.scope, ConversationID: chat.conversation.ID, MessageID: turn.ID, Sender: chat.ana, Content: "hm",
	}); !errors.Is(err, ErrLiveTurnSettled) {
		t.Fatalf("confirm a withdrawn turn = %v, want settled", err)
	}
	changes, err := chat.engine.ListConversationChanges(chat.ctx, ConversationChangeRequest{Scope: chat.scope, ConversationID: chat.conversation.ID})
	if err != nil || len(changes.Calls.Turns) != 1 || changes.Calls.Turns[0].MessageID != turn.ID {
		t.Fatalf("changes carry the withdrawn live turn = %#v, %v", changes.Calls, err)
	}
}

// Only a live turn has no words, and only live turns are confirmed here.
func TestEngineLiveTurnNeedsLiveModelAndIsNotATypedMessage(t *testing.T) {
	t.Parallel()
	chat := newLiveTurnChat(t, "live-refuse")
	request := chat.request("talk-no-model")
	request.LiveModel = ""
	if _, err := chat.engine.PostLiveTurn(chat.ctx, request); !errors.Is(err, ErrInvalidConversation) {
		t.Fatalf("live turn without a live model = %v, want invalid", err)
	}
	request = chat.request("talk-no-computer")
	request.SentFromComputerID = ""
	if _, err := chat.engine.PostLiveTurn(chat.ctx, request); !errors.Is(err, ErrInvalidConversation) {
		t.Fatalf("live turn from no computer = %v, want invalid", err)
	}
	typed, err := chat.engine.PostChannelMessage(chat.ctx, PostChannelMessageRequest{
		Scope: chat.scope, ConversationID: chat.conversation.ID, ExpectedRevision: chat.revision(), Sender: chat.ana,
		Intent: MessageIntentQuestion, Content: "open spotify", RunMode: RunModeReflex, LiveModel: "gpt-realtime", SentFromComputerID: "computer-1",
		Audience: ConversationAudience{Kind: ConversationAudienceChannel}, IdempotencyKey: "typed-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := chat.engine.ConfirmLiveTurn(chat.ctx, ConfirmLiveTurnRequest{
		Scope: chat.scope, ConversationID: chat.conversation.ID, MessageID: typed.Message.ID, Sender: chat.ana, Content: "open spotify",
	}); !errors.Is(err, ErrLiveTurnNotFound) {
		t.Fatalf("confirm a typed message = %v, want not found", err)
	}
}
