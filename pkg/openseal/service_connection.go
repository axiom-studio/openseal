package openseal

import (
	"context"
	"time"

	"github.com/axiom-studio/openseal/pkg/models"
)

type (
	ServiceConnection      = models.ServiceConnection
	ServiceConnectionField = models.ServiceConnectionField
	ServiceConnectionCheck = models.ServiceConnectionCheck
	ServiceConnectionStore = models.ServiceConnectionStore
	ConnectAppService      = models.ConnectAppService
	HostToolConnection     = models.HostToolConnection
)

const (
	ServiceConnectionIDPrefix         = models.ServiceConnectionIDPrefix
	ServiceConnectionUnverified       = models.ServiceConnectionUnverified
	ServiceConnectionReady            = models.ServiceConnectionReady
	ServiceConnectionFailing          = models.ServiceConnectionFailing
	HostToolOperationVerifyConnection = models.HostToolOperationVerifyConnection
)

var (
	ErrServiceConnectionNotFound = models.ErrServiceConnectionNotFound
	ErrServiceConnectionConflict = models.ErrServiceConnectionConflict
	ErrInvalidServiceConnection  = models.ErrInvalidServiceConnection
)

// ServiceConnectionAppKey is the App of the app account holding a
// connection's values.
func ServiceConnectionAppKey(id string) string { return models.ServiceConnectionAppKey(id) }

// ListServiceConnections lists the service connections of an Agent or Team.
func (e *Engine) ListServiceConnections(ctx context.Context, scope models.Scope, owner ObjectiveOwner) ([]*models.ServiceConnection, error) {
	return e.store.ListServiceConnections(ctx, scope, owner)
}

// GetServiceConnection returns one service connection of an Agent or Team.
func (e *Engine) GetServiceConnection(ctx context.Context, scope models.Scope, owner ObjectiveOwner, id string) (*models.ServiceConnection, error) {
	return e.store.GetServiceConnection(ctx, scope, owner, id)
}

// FindServiceConnection returns the service connection with the ID in scope,
// whoever owns it: a host reads an app account's connection by the ID its
// App names.
func (e *Engine) FindServiceConnection(ctx context.Context, scope models.Scope, id string) (*models.ServiceConnection, error) {
	return e.store.FindServiceConnection(ctx, scope, id)
}

// ServiceAccountEvidence is the account a person saved from a service card.
// The host checked that it is the resolver's own app account of app
// ServiceConnectionAppKey(id), linked to the request's owner; the kernel
// records it as the card's binding.
type ServiceAccountEvidence struct {
	AccountID       string
	AccountRevision int64
}

// ResolveServiceConnectionRequest resolves a service connection's connect
// card with the account the person saved. Who may resolve it is the same as
// for any connect card; the waiting Run (and every sibling card's run)
// resumes and is told to verify the connection. The connection becomes
// unverified (its values changed), or ready when no verify command checks
// its kind (a website login or payment card). Dismissing a service card is
// ResolveConnectAppRequest with dismiss.
func (e *Engine) ResolveServiceConnectionRequest(ctx context.Context, scope models.Scope, owner ObjectiveOwner, requestID string, expected int64,
	resolver InteractionResolver, evidence ServiceAccountEvidence) (*ConnectAppResolution, error) {
	if !models.IsValidOpaqueIdentifier(evidence.AccountID, 256) || evidence.AccountRevision < 1 {
		return nil, models.NewSkillSetupValidationError("account", "must name a saved account and its revision")
	}
	return e.settleConnectAppRequest(ctx, scope, owner, requestID, expected, resolver, false, &evidence)
}

// markServiceConnectionSaved sets a card's connection's status for its new
// values before they are recorded: unverified until verify_connection checks
// them, or ready for a kind nothing verifies.
func (e *Engine) markServiceConnectionSaved(ctx context.Context, r *models.SkillSetupRequest) error {
	current, err := e.store.GetServiceConnection(ctx, r.Scope, r.Owner, r.App.Service.ConnectionID)
	if err != nil {
		return err
	}
	status := models.ServiceConnectionUnverified
	if !current.Verifiable() {
		status = models.ServiceConnectionReady
	}
	if current.Status == status {
		return nil
	}
	next := models.CloneServiceConnection(current)
	next.Status, next.Revision, next.UpdatedAt = status, current.Revision+1, time.Now().UTC()
	return e.store.SaveServiceConnection(ctx, next, current.Revision)
}
