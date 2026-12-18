package steptiming

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestTimingsSumPhasesAndCountRepeats(t *testing.T) {
	timings := New()
	ctx := With(context.Background(), timings)
	From(ctx).Add("load_path", 3*time.Millisecond)
	From(ctx).Add("load_path", 4*time.Millisecond)
	From(ctx).Add("model_call", 1500*time.Millisecond)

	fields := timings.Fields()
	want := []interface{}{"load_path_ms", int64(7), "load_path_n", 2, "model_call_ms", int64(1500)}
	if len(fields) != len(want) {
		t.Fatalf("fields = %v, want %v", fields, want)
	}
	for i := range want {
		if fields[i] != want[i] {
			t.Fatalf("fields = %v, want %v", fields, want)
		}
	}
	if got := timings.Duration("load_path"); got != 7*time.Millisecond {
		t.Fatalf("load_path = %s", got)
	}
}

func TestSinceWithoutTimingsIsANoOp(t *testing.T) {
	Since(context.Background(), "policy", time.Now())
	var timings *Timings
	timings.Add("policy", time.Second)
	if timings.Fields() != nil || timings.Duration("policy") != 0 {
		t.Fatal("a nil Timings must record nothing")
	}
}

func TestTimingsTakeParallelCalls(t *testing.T) {
	timings := New()
	ctx := With(context.Background(), timings)
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			From(ctx).Add("action_dispatch", time.Millisecond)
		}()
	}
	wg.Wait()
	if got := timings.Duration("action_dispatch"); got != 16*time.Millisecond {
		t.Fatalf("action_dispatch = %s, want 16ms", got)
	}
}
