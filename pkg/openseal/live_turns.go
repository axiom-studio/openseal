package openseal

import (
	"context"
	"errors"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/liveturn"
)

type (
	PostLiveTurnRequest     = liveturn.PostRequest
	ConfirmLiveTurnRequest  = liveturn.ConfirmRequest
	WithdrawLiveTurnRequest = liveturn.WithdrawRequest
)

var (
	ErrLiveTurnNotFound = models.ErrLiveTurnNotFound
	ErrLiveTurnSettled  = models.ErrLiveTurnSettled
)

// liveTurns is the live turn service over the engine's store, its
// conversations (posting through the engine schedules the Run) and its Runs.
func (e *Engine) liveTurns() (*liveturn.Service, error) {
	store, ok := e.store.(liveturn.Store)
	if !ok || e.conversations == nil {
		return nil, errors.New("conversation store is not configured")
	}
	return liveturn.New(store, e, e)
}

// PostLiveTurn posts a person's live turn as they start talking to a live
// model: no words yet, its Run starts at once.
func (e *Engine) PostLiveTurn(ctx context.Context, request PostLiveTurnRequest) (*ChannelMessageCommitResult, error) {
	service, err := e.liveTurns()
	if err != nil {
		return nil, err
	}
	return service.Post(ctx, request)
}

// ConfirmLiveTurn fills a live turn with the words the live session heard;
// its Run goes on.
func (e *Engine) ConfirmLiveTurn(ctx context.Context, request ConfirmLiveTurnRequest) (*ChannelMessage, error) {
	service, err := e.liveTurns()
	if err != nil {
		return nil, err
	}
	return service.Confirm(ctx, request)
}

// WithdrawLiveTurn drops a live turn the person said nothing in and cancels
// its Runs.
func (e *Engine) WithdrawLiveTurn(ctx context.Context, request WithdrawLiveTurnRequest) (*CallTurn, error) {
	service, err := e.liveTurns()
	if err != nil {
		return nil, err
	}
	return service.Withdraw(ctx, request)
}
