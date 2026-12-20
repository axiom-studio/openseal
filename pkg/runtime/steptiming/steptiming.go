// Package steptiming measures where the server time of one run step goes.
// The run loop puts a Timings on the step's context; every layer the step
// passes through (the producer, the model transport, the tool executor,
// governed actions and their hosts) adds the time its phase took under a
// short name. The loop writes them all on one log line when the step ends,
// so the overhead between model calls can be read per phase on any
// environment without a profiler.
package steptiming

import (
	"context"
	"sort"
	"sync"
	"time"
)

// Timings is the per-phase time of one step. It is safe for concurrent use:
// the calls of one step run in parallel.
type Timings struct {
	mu     sync.Mutex
	phases map[string]time.Duration
	counts map[string]int
	// observe, when set, is told each phase as it is added (Observe).
	observe func(phase string, start time.Time, d time.Duration)
}

func New() *Timings {
	return &Timings{phases: map[string]time.Duration{}, counts: map[string]int{}}
}

type contextKey struct{}

// With returns ctx carrying t.
func With(ctx context.Context, t *Timings) context.Context {
	if t == nil {
		return ctx
	}
	return context.WithValue(ctx, contextKey{}, t)
}

// From is the Timings ctx carries, nil when none.
func From(ctx context.Context) *Timings {
	if ctx == nil {
		return nil
	}
	t, _ := ctx.Value(contextKey{}).(*Timings)
	return t
}

// Observe tells fn each phase as it is added, with the time it started
// (taken as d before the Add), so each phase can also be written on its own
// (trace.Phases). Set it before the step's phases run.
func (t *Timings) Observe(fn func(phase string, start time.Time, d time.Duration)) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.observe = fn
	t.mu.Unlock()
}

// Add adds d to phase. A phase added more than once (a path loaded twice, two
// parallel calls) sums its durations and counts the times.
func (t *Timings) Add(phase string, d time.Duration) {
	if t == nil || phase == "" {
		return
	}
	t.mu.Lock()
	t.phases[phase] += d
	t.counts[phase]++
	observe := t.observe
	t.mu.Unlock()
	if observe != nil {
		observe(phase, time.Now().Add(-d), d)
	}
}

// Since adds the time since start to phase of the Timings ctx carries. It is
// a no-op without one, so callers time unconditionally:
//
//	defer steptiming.Since(ctx, "policy", time.Now())
func Since(ctx context.Context, phase string, start time.Time) {
	From(ctx).Add(phase, time.Since(start))
}

// Fields are the phases as log fields: "<phase>_ms" with the summed
// milliseconds, and "<phase>_n" when the phase ran more than once. Phases are
// in name order, so lines compare at a glance.
func (t *Timings) Fields() []interface{} {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	names := make([]string, 0, len(t.phases))
	for name := range t.phases {
		names = append(names, name)
	}
	sort.Strings(names)
	fields := make([]interface{}, 0, 2*len(names))
	for _, name := range names {
		fields = append(fields, name+"_ms", t.phases[name].Milliseconds())
		if n := t.counts[name]; n > 1 {
			fields = append(fields, name+"_n", n)
		}
	}
	return fields
}

// Duration is the summed time of phase.
func (t *Timings) Duration(phase string) time.Duration {
	if t == nil {
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.phases[phase]
}
