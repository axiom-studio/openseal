package storetest

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/axiom-studio/openseal/pkg/models"
)

// RunServiceConnectionContract checks a store's service connections: create,
// read by owner, list by name, revision CAS, and one name per owner.
func RunServiceConnectionContract(t *testing.T, store models.ServiceConnectionStore) {
	t.Helper()
	ctx := context.Background()
	scope := models.Scope{Kind: "tenant", ID: "1"}
	agent := models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "agent"}
	team := models.ObjectiveOwner{Type: models.OwnerTypeTeam, ID: "team"}
	now := time.Now().UTC().Truncate(time.Millisecond)
	connection := func(owner models.ObjectiveOwner, name string) *models.ServiceConnection {
		return &models.ServiceConnection{Scope: scope, Owner: owner, ID: models.NewServiceConnectionID(), Name: name, Title: name,
			Kind: models.ServiceKindAPI, SignIn: models.ServiceSignInAPIKey, Fields: []models.ServiceConnectionField{{Name: "api_key", Label: "API key", Secret: true}},
			Verify: "true", Status: models.ServiceConnectionUnverified, Revision: 1, CreatedAt: now, UpdatedAt: now}
	}
	orders, billing := connection(agent, "orders"), connection(agent, "billing")
	for _, c := range []*models.ServiceConnection{orders, billing, connection(team, "orders")} {
		if err := store.SaveServiceConnection(ctx, c, 0); err != nil {
			t.Fatalf("create %s: %v", c.Name, err)
		}
	}
	if err := store.SaveServiceConnection(ctx, connection(agent, "orders"), 0); !errors.Is(err, models.ErrServiceConnectionConflict) {
		t.Fatalf("second connection named orders: %v", err)
	}
	listed, err := store.ListServiceConnections(ctx, scope, agent)
	if err != nil || len(listed) != 2 || listed[0].Name != "billing" || listed[1].Name != "orders" {
		t.Fatalf("list = %v, %v", listed, err)
	}
	if _, err := store.GetServiceConnection(ctx, scope, team, orders.ID); !errors.Is(err, models.ErrServiceConnectionNotFound) {
		t.Fatalf("another owner's connection: %v", err)
	}
	found, err := store.FindServiceConnection(ctx, scope, orders.ID)
	if err != nil || found.Owner != agent || found.Name != "orders" {
		t.Fatalf("find = %+v, %v", found, err)
	}
	if _, err := store.FindServiceConnection(ctx, models.Scope{Kind: "tenant", ID: "2"}, orders.ID); !errors.Is(err, models.ErrServiceConnectionNotFound) {
		t.Fatalf("find in another scope: %v", err)
	}
	stored, err := store.GetServiceConnection(ctx, scope, agent, orders.ID)
	if err != nil || stored.ID != orders.ID || stored.Fields[0].Name != "api_key" {
		t.Fatalf("get = %+v, %v", stored, err)
	}
	stored.Status, stored.Revision = models.ServiceConnectionReady, 2
	stored.LastCheck = &models.ServiceConnectionCheck{At: now, RunID: "run", ExitCode: 0, Output: "ok"}
	if err := store.SaveServiceConnection(ctx, stored, 1); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveServiceConnection(ctx, stored, 1); !errors.Is(err, models.ErrServiceConnectionConflict) {
		t.Fatalf("stale revision: %v", err)
	}
	renamed := models.CloneServiceConnection(stored)
	renamed.Name, renamed.Revision = "invoices", 3
	if err := store.SaveServiceConnection(ctx, renamed, 2); !errors.Is(err, models.ErrServiceConnectionConflict) {
		t.Fatalf("rename: %v", err)
	}
	reread, err := store.GetServiceConnection(ctx, scope, agent, orders.ID)
	if err != nil || reread.Revision != 2 || reread.Status != models.ServiceConnectionReady || reread.LastCheck == nil || reread.LastCheck.Output != "ok" {
		t.Fatalf("after update = %+v, %v", reread, err)
	}
}
