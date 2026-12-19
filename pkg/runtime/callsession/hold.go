package callsession

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
)

// Hold timing: how often a held Run looks at its turn, and how long a turn
// may stay provisional. The host confirms or withdraws within a second of
// the speaker stopping; a turn still open after holdTimeout means the host
// lost it, and the Run fails rather than act on words nobody confirmed.
// Vars so tests can shorten them.
var (
	holdPoll    = 50 * time.Millisecond
	holdTimeout = 30 * time.Second
)

// CallTurnReader reads a call turn (models.CallSessionStore).
type CallTurnReader interface {
	GetCallTurn(ctx context.Context, scope models.Scope, conversationID, messageID string) (*models.CallTurn, error)
}

// TurnHold is the ActionHold of a Run started by a provisional turn: its
// actions wait until the turn is confirmed. A withdrawn turn's Runs are
// canceled, which ends the wait through ctx; ErrCallTurnWithdrawn covers a
// Run that was not.
type TurnHold struct {
	turns   CallTurnReader
	scope   models.Scope
	convID  string
	turnID  string
	timeout time.Duration
	// confirmed is set once the turn is confirmed; a confirmed turn never
	// changes again, so later actions do not read it.
	confirmed atomic.Bool
}

// HoldFor is the hold a Run answering trigger needs: a TurnHold for a
// provisional call turn, nil (act at once) for any other message. A live
// turn is not held: its live session acts on the person's own voice, not on
// a partial transcript that later words could correct.
func HoldFor(turns CallTurnReader, trigger *models.ChannelMessage) agentrun.ActionHold {
	if trigger == nil || !trigger.Provisional || trigger.IsLiveTurn() {
		return nil
	}
	return &TurnHold{turns: turns, scope: trigger.Scope, convID: trigger.ConversationID, turnID: trigger.ID, timeout: holdTimeout}
}

func (h *TurnHold) Await(ctx context.Context) error {
	if h.confirmed.Load() {
		return nil
	}
	deadline := time.NewTimer(h.timeout)
	defer deadline.Stop()
	poll := time.NewTicker(holdPoll)
	defer poll.Stop()
	for {
		turn, err := h.turns.GetCallTurn(ctx, h.scope, h.convID, h.turnID)
		if err != nil {
			return err
		}
		switch turn.State {
		case models.CallTurnConfirmed:
			h.confirmed.Store(true)
			return nil
		case models.CallTurnWithdrawn:
			return models.ErrCallTurnWithdrawn
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return fmt.Errorf("call turn %s was neither confirmed nor withdrawn within %s", h.turnID, h.timeout)
		case <-poll.C:
		}
	}
}
