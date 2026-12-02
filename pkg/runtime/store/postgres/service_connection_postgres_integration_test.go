package postgres

import (
	"context"
	"testing"
	"time"

	"github.com/axiom-studio/openseal/pkg/runtime/storetest"
)

func TestServiceConnectionStore(t *testing.T) {
	pgSchema := storetest.NewPostgresSchema(t, "openseal_service_connection_")
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	store, err := New(ctx, pgSchema.DSN, WithSchema(pgSchema.Name))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	storetest.RunServiceConnectionContract(t, store)
}
