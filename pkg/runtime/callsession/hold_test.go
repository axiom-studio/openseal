package callsession

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/axiom-studio/openseal/pkg/models"
)

type turnStates struct {
	mu    sync.Mutex
	state models.CallTurnState
	reads int
}

func (s *turnStates) set(state models.CallTurnState) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state = state
}

func (s *turnStates) GetCallTurn(context.Context, models.Scope, string, string) (*models.CallTurn, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads++
	return &models.CallTurn{State: s.state}, nil
}

func provisionalTrigger() *models.ChannelMessage {
	return &models.ChannelMessage{ID: "turn-1", Scope: models.Scope{Kind: "tenant", ID: "1"}, ConversationID: "chat", CallSessionID: "call-1", Provisional: true}
}

func TestHoldForASettledMessageIsNone(t *testing.T) {
	trigger := provisionalTrigger()
	trigger.Provisional = false
	if hold := HoldFor(&turnStates{}, trigger); hold != nil {
		t.Fatalf("hold = %#v, want none", hold)
	}
	if hold := HoldFor(&turnStates{}, nil); hold != nil {
		t.Fatalf("hold for no trigger = %#v", hold)
	}
}

// A live turn's live session acts on the person's own voice: nothing waits
// for its words.
func TestHoldForALiveTurnIsNone(t *testing.T) {
	trigger := provisionalTrigger()
	trigger.CallSessionID, trigger.LiveModel = "", "openai/gpt-realtime"
	trigger.Sender = models.ConversationParticipant{Type: models.ConversationParticipantUser, ID: "7"}
	if hold := HoldFor(&turnStates{}, trigger); hold != nil {
		t.Fatalf("hold = %#v, want none", hold)
	}
}

func TestHoldWaitsForConfirmation(t *testing.T) {
	states := &turnStates{state: models.CallTurnProvisional}
	hold := HoldFor(states, provisionalTrigger())
	done := make(chan error, 1)
	go func() { done <- hold.Await(context.Background()) }()
	select {
	case err := <-done:
		t.Fatalf("a provisional turn released its hold: %v", err)
	case <-time.After(150 * time.Millisecond):
	}
	states.set(models.CallTurnConfirmed)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("the hold did not release after confirmation")
	}
	reads := states.reads
	if err := hold.Await(context.Background()); err != nil || states.reads != reads {
		t.Fatalf("a confirmed hold read the turn again: %v (reads %d → %d)", err, reads, states.reads)
	}
}

func TestHoldEndsForAWithdrawnTurn(t *testing.T) {
	states := &turnStates{state: models.CallTurnWithdrawn}
	if err := HoldFor(states, provisionalTrigger()).Await(context.Background()); !errors.Is(err, models.ErrCallTurnWithdrawn) {
		t.Fatalf("await = %v", err)
	}
}

func TestHoldEndsWithTheRun(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- HoldFor(&turnStates{state: models.CallTurnProvisional}, provisionalTrigger()).Await(ctx)
	}()
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("await = %v", err)
	}
}

func TestHoldGivesUpOnAnOpenTurn(t *testing.T) {
	hold := HoldFor(&turnStates{state: models.CallTurnProvisional}, provisionalTrigger()).(*TurnHold)
	hold.timeout = 80 * time.Millisecond
	if err := hold.Await(context.Background()); err == nil || !strings.Contains(err.Error(), "neither confirmed nor withdrawn") {
		t.Fatalf("await = %v", err)
	}
}
