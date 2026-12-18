package skill

import (
	"context"
	"errors"
	"testing"
	"time"
)

// A claim resolves its calls' exact binding references from one read of its
// bindings; a reference the memo lacks reads again, and the memo expires.
func TestResolveMemoReusesAClaimsBindingReads(t *testing.T) {
	catalog, writer, store, definition, binding := prepareCacheCatalog(t, 1)
	ctx := WithResolveMemo(context.Background())
	memo := resolveMemoFrom(ctx)
	now := time.Unix(1000, 0)
	memo.now = func() time.Time { return now }
	resolve := func(ctx context.Context, revision int64) (*BoundAction, error) {
		return catalog.Resolve(ctx, binding.Scope, binding.DeploymentID, definition.ID, definition.Version, "deploy", BindingReference{ID: binding.ID, Revision: revision})
	}
	for range 3 {
		if bound, err := resolve(ctx, 1); err != nil || bound.Binding.Revision != 1 {
			t.Fatalf("resolve = %#v, %v", bound, err)
		}
	}
	if reads := store.bindingReads.Load(); reads != 1 {
		t.Fatalf("binding reads = %d, want 1", reads)
	}

	// An upgraded binding is not in the memo at its new revision: read again.
	binding.Revision++
	if err := writer.Bind(context.Background(), binding); err != nil {
		t.Fatal(err)
	}
	store.bindingReads.Store(0)
	if bound, err := resolve(ctx, 2); err != nil || bound.Binding.Revision != 2 {
		t.Fatalf("upgraded resolve = %#v, %v", bound, err)
	}
	if reads := store.bindingReads.Load(); reads != 1 {
		t.Fatalf("binding reads after upgrade = %d, want 1", reads)
	}
	// The stale revision is refused once the memo holds the new read.
	if _, err := resolve(ctx, 1); !errors.Is(err, ErrBindingUnavailable) {
		t.Fatalf("stale revision = %v, want unavailable", err)
	}

	// Past its age the memo reads again.
	store.bindingReads.Store(0)
	now = now.Add(ResolveMemoMaxAge)
	if _, err := resolve(ctx, 2); err != nil {
		t.Fatal(err)
	}
	if reads := store.bindingReads.Load(); reads != 1 {
		t.Fatalf("binding reads after expiry = %d, want 1", reads)
	}

	// Without a memo, or without an exact reference, every Resolve reads.
	store.bindingReads.Store(0)
	if _, err := resolve(context.Background(), 2); err != nil {
		t.Fatal(err)
	}
	if _, err := catalog.Resolve(ctx, binding.Scope, binding.DeploymentID, definition.ID, definition.Version, "deploy"); err != nil {
		t.Fatal(err)
	}
	if reads := store.bindingReads.Load(); reads != 2 {
		t.Fatalf("binding reads without reuse = %d, want 2", reads)
	}
}

// Host bindings are memoized per run actor: another run never sees this
// run's connected apps from the memo.
func TestResolveMemoKeysHostBindingsByRunActor(t *testing.T) {
	catalog, _, _, definition, binding := prepareCacheCatalog(t, 1)
	calls := 0
	catalog.SetHostBindingProvider(func(_ context.Context, scope ScopeReference, deploymentID string, actor RunActor) (*HostBindingSet, error) {
		calls++
		if actor.RunID != "run-mine" {
			return nil, nil
		}
		hosted := cloneBinding(binding)
		hosted.ID, hosted.Slug, hosted.Scope, hosted.DeploymentID, hosted.Lifecycle = "host:release", "hosted-release", scope, deploymentID, nil
		return &HostBindingSet{Bindings: []*Binding{hosted}, Fingerprint: "r1"}, nil
	})
	ctx := WithResolveMemo(context.Background())
	actor := func(runID string) context.Context {
		return WithRunActor(ctx, RunActor{RunID: runID, AgentID: binding.DeploymentID, Umbrella: Umbrella{Kind: UmbrellaAgent, ID: binding.DeploymentID}})
	}
	ref := BindingReference{ID: "host:release", Revision: 1}
	for range 2 {
		bound, err := catalog.Resolve(actor("run-mine"), binding.Scope, binding.DeploymentID, definition.ID, definition.Version, "deploy", ref)
		if err != nil || !bound.Host {
			t.Fatalf("host resolve = %#v, %v", bound, err)
		}
	}
	if calls != 1 {
		t.Fatalf("provider calls = %d, want 1", calls)
	}
	if _, err := catalog.Resolve(actor("run-theirs"), binding.Scope, binding.DeploymentID, definition.ID, definition.Version, "deploy", ref); !errors.Is(err, ErrBindingUnavailable) {
		t.Fatalf("another run resolved this run's host binding: %v", err)
	}
}
