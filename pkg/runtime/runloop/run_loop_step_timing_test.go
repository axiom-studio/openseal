package runloop

import (
	"context"
	"testing"
	"time"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/steptiming"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

func TestStepTimingLineCarriesPhasesAndGap(t *testing.T) {
	core, logs := observer.New(zapcore.InfoLevel)
	d := &drive{l: &Loop{logger: zap.New(core).Sugar()}, run: &models.AgentRun{ID: "run-1"}, driveStart: time.Now().Add(-3 * time.Second)}
	step := &models.AgentTurn{ID: "step-1", Sequence: 4}

	timings := steptiming.New()
	ctx := steptiming.With(context.Background(), timings)
	steptiming.From(ctx).Add("load_path", 12*time.Millisecond)
	steptiming.From(ctx).Add("model_call", 1400*time.Millisecond)
	d.logStepTiming(step, stepResult{kind: stepNext}, timings, time.Now().Add(-2*time.Second))
	d.logStepTiming(step, stepResult{kind: stepExit, exit: Exit{Reason: ExitParked}}, steptiming.New(), time.Now())

	entries := logs.FilterMessage("run step timing").All()
	if len(entries) != 2 {
		t.Fatalf("logged %d timing lines, want 2", len(entries))
	}
	first := entries[0].ContextMap()
	if first["run"] != "run-1" || first["step"] != "step-1" || first["sequence"] != int64(4) || first["outcome"] != "next" {
		t.Fatalf("first line identity = %v", first)
	}
	if first["load_path_ms"] != int64(12) || first["model_call_ms"] != int64(1400) {
		t.Fatalf("first line phases = %v", first)
	}
	if total, _ := first["total_ms"].(int64); total < 2000 {
		t.Fatalf("total_ms = %v, want at least 2000", first["total_ms"])
	}
	if _, ok := first["since_last_step_ms"]; ok {
		t.Fatal("the claim's first step has no previous step to measure from")
	}
	if since, _ := first["since_claim_ms"].(int64); since < 1000 {
		t.Fatalf("since_claim_ms = %v, want the claim's setup before the first step", first["since_claim_ms"])
	}
	second := entries[1].ContextMap()
	if second["outcome"] != string(ExitParked) {
		t.Fatalf("second outcome = %v", second["outcome"])
	}
	if _, ok := second["since_last_step_ms"]; !ok {
		t.Fatal("a later step reports the gap since the previous one ended")
	}
	if _, ok := second["since_claim_ms"]; ok {
		t.Fatal("only the claim's first step reports since_claim_ms")
	}
}
