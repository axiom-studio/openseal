package llm

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/axiom-studio/openseal/pkg/runtime/modelstep"
)

// ModelCallRetryDelays are the waits before each retry of a model call
// that failed transiently: a reset connection, a stream that ended in a
// provider error, or a provider 5xx or 429. Each wait is jittered.
var ModelCallRetryDelays = []time.Duration{time.Second, 3 * time.Second}

// StreamFailureRetries bounds retries of a stream the provider accepted
// and then ended with an error. Unlike a reset connection or an overloaded
// provider, that failure usually repeats for the identical request: on
// 2026-11-03 every attempt of a run failed the same way about a second after
// dispatch, and this retry plus the kernel's requeue of the retryable turn
// sent it ten times. It is retried once, and the turn then fails without a
// kernel requeue.
const StreamFailureRetries = 1

// hostedModelCallRetryAfterCap bounds how long a provider's Retry-After hint
// can hold a turn before its next attempt.
const hostedModelCallRetryAfterCap = 10 * time.Second

// hostedRetryAfterFailure carries a provider's Retry-After hint from the SDK
// error to the retry loop, which unwraps it before the failure leaves the call.
type hostedRetryAfterFailure struct {
	error
	retryAfter time.Duration
}

func (f hostedRetryAfterFailure) Unwrap() error { return f.error }

type hostedModelAttemptKey struct{}

// hostedModelAttemptFields names the retry attempt of the current model call
// for provider failure logs. The first attempt is 0.
func hostedModelAttemptFields(ctx context.Context) []any {
	attempt, _ := ctx.Value(hostedModelAttemptKey{}).(int)
	return []any{"attempt", attempt}
}

// retryModelCall resends one identical model step call after a transient
// failure and returns the outcome, the number of provider calls made and the
// error. No tool runs inside a step, so a retry repeats no side effect; it
// only replaces the failed attempt's provisional answer preview, which is
// reset first (resetPreview). Deterministic rejections and the caller's own
// cancellation or deadline return at once. It runs call until it succeeds,
// fails deterministically or the retry delays run out. Each attempt's context carries its attempt number
// for provider failure logs. A stream the provider accepted and then failed
// is retried only hostedStreamFailureRetries times and then reported as not
// retryable, so the kernel does not send it again either.
func retryModelCall[T any](ctx context.Context, binding Binding, resetPreview func(context.Context) error,
	call func(ctx context.Context) (T, error)) (T, int, error) {
	for attempt := 0; ; attempt++ {
		result, err := call(context.WithValue(ctx, hostedModelAttemptKey{}, attempt))
		calls := attempt + 1
		if err == nil {
			return result, calls, nil
		}
		var hinted hostedRetryAfterFailure
		retryAfter := time.Duration(0)
		if errors.As(err, &hinted) {
			err, retryAfter = hinted.error, hinted.retryAfter
		}
		if ctx.Err() != nil || !hostedModelCallRetryable(err) {
			return result, calls, err
		}
		if hostedStreamFailure(err) && attempt >= StreamFailureRetries {
			var failure *modelstep.TurnHostFailure
			errors.As(err, &failure)
			// Already retried here: not retryable by the kernel either.
			return result, calls, modelstep.NewTurnHostFailure(failure.Code, failure.Message, false)
		}
		if attempt >= len(ModelCallRetryDelays) {
			return result, calls, err
		}
		delay := ModelCallRetryDelays[attempt]
		delay += time.Duration((rand.Float64() - 0.5) * 0.4 * float64(delay))
		delay = max(delay, min(retryAfter, hostedModelCallRetryAfterCap))
		code := ""
		var failure *modelstep.TurnHostFailure
		if errors.As(err, &failure) {
			code = failure.Code
		}
		slog.WarnContext(ctx, "hosted model call retrying", append(hostedTurnIdentityFields(ctx), "provider", binding.Provider, "model", binding.Model,
			"attempt", attempt+1, "failure_code", code, "delay_ms", delay.Milliseconds())...)
		// The failed attempt may have streamed a provisional answer. Reset it
		// so the retry's preview starts clean.
		if err := resetPreview(ctx); err != nil {
			var zero T
			return zero, calls, err
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			var zero T
			return zero, calls, err
		case <-timer.C:
		}
		retryHostedModelTrace(ctx, attempt+1)
	}
}

// hostedModelCallRetryable reports whether a failed model call may be sent
// again unchanged: the host classified it as transient, or a deadline that
// was not the caller's own expired.
func hostedModelCallRetryable(err error) bool {
	var failure *modelstep.TurnHostFailure
	if errors.As(err, &failure) {
		return failure.Retryable
	}
	return errors.Is(err, context.DeadlineExceeded)
}

// hostedStreamFailure reports a stream the provider accepted and then ended
// with an error (hostedResponsesStreamFailure's provider_response_failed).
func hostedStreamFailure(err error) bool {
	var failure *modelstep.TurnHostFailure
	return errors.As(err, &failure) && failure.Code == "provider_response_failed"
}

// hostedRetryAfter reads a provider's retry-after-ms or Retry-After header.
func hostedRetryAfter(response *http.Response) time.Duration {
	if response == nil {
		return 0
	}
	if value, err := strconv.ParseFloat(strings.TrimSpace(response.Header.Get("Retry-After-Ms")), 64); err == nil && value > 0 {
		return time.Duration(value * float64(time.Millisecond))
	}
	value := strings.TrimSpace(response.Header.Get("Retry-After"))
	if seconds, err := strconv.ParseFloat(value, 64); err == nil && seconds > 0 {
		return time.Duration(seconds * float64(time.Second))
	}
	if at, err := http.ParseTime(value); err == nil {
		return max(time.Until(at), 0)
	}
	return 0
}

// hostedResponsesStreamFailure classifies a Responses stream that the
// provider accepted and then ended with response.failed or an error event.
// Codes that describe the request itself are deterministic rejections; any
// other failure, including one the gateway reports without a known code, is
// a provider-side failure the host retries.
func hostedResponsesStreamFailure(code string) error {
	normalized := strings.ToLower(strings.TrimSpace(code))
	switch {
	case normalized == "invalid_prompt", normalized == "modality_contract_violation", strings.HasPrefix(normalized, "invalid_"),
		strings.Contains(normalized, "image"), strings.Contains(normalized, "content_policy"), strings.Contains(normalized, "context_length"):
		return modelstep.NewTurnHostFailure("provider_request_rejected", "Model provider rejected the Responses request; verify model compatibility.", false)
	default:
		return modelstep.NewTurnHostFailure("provider_response_failed", "The model provider ended the response with an error.", true)
	}
}
