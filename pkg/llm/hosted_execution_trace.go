package llm

import (
	"context"
	"log/slog"
	"os"
	"time"

	"github.com/axiom-studio/openseal/pkg/runtime/steptiming"
	"github.com/axiom-studio/openseal/pkg/trace"
)

type hostedExecutionTraceKey struct{}
type hostedExecutionTrace struct {
	runID, turnID string
	started       time.Time
	call, attempt int
}

// Trace lifecycle boundaries, never prompts, tool arguments, credentials, or
// reasoning. Start events make an in-flight request observable before it ends.
//
// WithStepTrace names the model step in logs written below it, such as
// provider request failures and retries, and starts the optional phase trace.
// A step's turn id is its step id.
func WithStepTrace(ctx context.Context, runID, stepID string) context.Context {
	ctx = context.WithValue(ctx, hostedTurnIdentityKey{}, hostedTurnIdentity{runID: runID, turnID: stepID})
	// The step's provider calls carry its trace id to the gateway.
	ctx = trace.WithID(ctx, trace.ID{Run: runID, Step: stepID})
	if os.Getenv("OPENSEAL_PROMPT_PROFILE") != "1" {
		return ctx
	}
	ctx = context.WithValue(ctx, hostedExecutionTraceKey{}, &hostedExecutionTrace{runID: runID, turnID: stepID, started: time.Now()})
	TracePhase(ctx, "step.started")
	return ctx
}

// hostedTurnIdentityKey carries the turn's Run and turn IDs to logs written
// below the turn loop, such as provider request failures.
type hostedTurnIdentityKey struct{}
type hostedTurnIdentity struct{ runID, turnID string }

// StepIdentity is the Run and step WithStepTrace named on ctx; ok is false
// when ctx names none. A host's transport can check that a provider call
// belongs to a step.
func StepIdentity(ctx context.Context) (runID, stepID string, ok bool) {
	identity, ok := ctx.Value(hostedTurnIdentityKey{}).(hostedTurnIdentity)
	return identity.runID, identity.turnID, ok
}

func StepIdentityFields(ctx context.Context) []any {
	identity, _ := ctx.Value(hostedTurnIdentityKey{}).(hostedTurnIdentity)
	return []any{"run_id", identity.runID, "turn_id", identity.turnID}
}

func TracePhase(ctx context.Context, phase string, fields ...any) {
	trace, _ := ctx.Value(hostedExecutionTraceKey{}).(*hostedExecutionTrace)
	if trace == nil {
		return
	}
	args := []any{"run_id", trace.runID, "turn_id", trace.turnID, "model_call", trace.call, "attempt", trace.attempt, "phase", phase, "elapsed_ms", time.Since(trace.started).Milliseconds()}
	slog.InfoContext(ctx, "hosted execution phase", append(args, fields...)...)
}

func startHostedModelTrace(ctx context.Context, attempt int) {
	if trace, _ := ctx.Value(hostedExecutionTraceKey{}).(*hostedExecutionTrace); trace != nil {
		trace.call++
		trace.attempt = attempt
	}
	TracePhase(ctx, "model.started")
}

// retryHostedModelTrace keeps the model call and records the next attempt
// at the same request.
func retryHostedModelTrace(ctx context.Context, attempt int) {
	if trace, _ := ctx.Value(hostedExecutionTraceKey{}).(*hostedExecutionTrace); trace != nil {
		trace.attempt = attempt
	}
	TracePhase(ctx, "model.retried")
}

func ObserveTiming(ctx context.Context, timing *StreamTiming, elapsed time.Duration, output bool) {
	firstEvent := timing.FirstEventMS == nil
	firstOutput := output && timing.FirstOutputDeltaMS == nil
	timing.observe(elapsed, output)
	if firstEvent {
		TracePhase(ctx, "model.first_event", "provider_elapsed_ms", elapsed.Milliseconds())
		// From sending the request to the first byte of the reply: the
		// upload, the gateway and the model's time to start.
		steptiming.From(ctx).Add("first_event", elapsed)
	}
	if firstOutput {
		TracePhase(ctx, "model.first_output", "provider_elapsed_ms", elapsed.Milliseconds())
		// From sending the request to the first token of the reply.
		steptiming.From(ctx).Add("first_output", elapsed)
	}
}
