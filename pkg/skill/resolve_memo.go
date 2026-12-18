package skill

import (
	"context"
	"sync"
	"time"
)

// ResolveMemoMaxAge bounds how long a memoized binding read serves Resolve.
// Stored bindings are fenced again when a call is recorded (the proposal
// locks the exact binding row and checks its revision), so their age only
// costs a refused proposal. Host bindings have no row to fence: a host change
// that keeps a binding's id and revision (a revoked share, a removed
// computer) reaches calls of a claim within this age. The host still checks
// the run's authority over a connection when its credentials are redeemed.
const ResolveMemoMaxAge = 15 * time.Second

// resolveMemo keeps one claim's binding reads for Resolve: a deployment's
// stored bindings merged with its host bindings, per run actor. Each step's
// governed calls resolve their exact binding reference from it instead of
// reading the store and asking every host provider again; the provider for
// connected apps reads several tables per answer.
type resolveMemo struct {
	now func() time.Time

	mu      sync.Mutex
	entries map[resolveMemoKey]resolveMemoEntry
}

type resolveMemoKey struct {
	scope      ScopeReference
	deployment string
	actor      RunActor
	hasActor   bool
	excluded   bool
}

type resolveMemoEntry struct {
	at       time.Time
	bindings []*Binding
	hosted   *hostBindings
}

type resolveMemoContextKey struct{}

// WithResolveMemo returns ctx whose Resolve calls with an exact binding
// reference reuse their deployment's binding reads for up to
// ResolveMemoMaxAge. The run loop sets it once per claim; the memo ends with
// the claim's context.
func WithResolveMemo(ctx context.Context) context.Context {
	return context.WithValue(ctx, resolveMemoContextKey{}, &resolveMemo{now: time.Now, entries: map[resolveMemoKey]resolveMemoEntry{}})
}

func resolveMemoFrom(ctx context.Context) *resolveMemo {
	memo, _ := ctx.Value(resolveMemoContextKey{}).(*resolveMemo)
	return memo
}

func newResolveMemoKey(ctx context.Context, scope ScopeReference, deploymentID string) resolveMemoKey {
	actor, ok := RunActorFromContext(ctx)
	return resolveMemoKey{scope: scope, deployment: deploymentID, actor: actor, hasActor: ok, excluded: ConnectionsExcluded(ctx)}
}

func (m *resolveMemo) get(key resolveMemoKey) (resolveMemoEntry, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	entry, ok := m.entries[key]
	if !ok || m.now().Sub(entry.at) >= ResolveMemoMaxAge {
		return resolveMemoEntry{}, false
	}
	return entry, true
}

func (m *resolveMemo) put(key resolveMemoKey, entry resolveMemoEntry) {
	m.mu.Lock()
	m.entries[key] = entry
	m.mu.Unlock()
}

// resolveBindings is a deployment's stored bindings merged with the host
// bindings of the run ctx acts for, and the host bindings alone. With a memo
// and fresh false it may answer from the memo; reused reports that it did.
// A durable catalog is required for reuse: its proposals fence the binding.
func (c *Catalog) resolveBindings(ctx context.Context, scope ScopeReference, deploymentID string, fresh bool) (bindings []*Binding, hosted *hostBindings, reused bool, err error) {
	memo := resolveMemoFrom(ctx)
	if c.store == nil {
		memo = nil
	}
	var key resolveMemoKey
	if memo != nil {
		key = newResolveMemoKey(ctx, scope, deploymentID)
		if entry, ok := memo.get(key); ok && !fresh {
			return entry.bindings, entry.hosted, true, nil
		}
	}
	stored, err := c.bindingsFor(ctx, scope, deploymentID)
	if err != nil {
		return nil, nil, false, err
	}
	hosted, err = c.hostBindingsFor(ctx, scope, deploymentID)
	if err != nil {
		return nil, nil, false, err
	}
	if bindings, err = withHostBindings(stored, hosted); err != nil {
		return nil, nil, false, err
	}
	if memo != nil {
		memo.put(key, resolveMemoEntry{at: memo.now(), bindings: bindings, hosted: hosted})
	}
	return bindings, hosted, false, nil
}
