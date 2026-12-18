package llm

import (
	"log/slog"
	"time"
)

// Transport observations, not user-visible TTFT. A role/header or reasoning
// event is not output. Nil means unobserved, rather than zero milliseconds.
// Buffered responses normalized to SSE may produce their first delta only
// when the complete response is available.
type hostedProviderStreamTiming struct {
	Streamed           bool   `json:"streamed"`
	FirstEventMS       *int64 `json:"first_event_ms"`
	FirstOutputDeltaMS *int64 `json:"first_output_delta_ms"`
}

func (t hostedProviderStreamTiming) LogValue() slog.Value {
	value := func(ms *int64) any {
		if ms == nil {
			return nil
		}
		return *ms
	}
	return slog.GroupValue(
		slog.Bool("streamed", t.Streamed),
		slog.Any("first_event_ms", value(t.FirstEventMS)),
		slog.Any("first_output_delta_ms", value(t.FirstOutputDeltaMS)),
	)
}

func (t *hostedProviderStreamTiming) observe(elapsed time.Duration, output bool) {
	t.Streamed = true
	ms := elapsed.Milliseconds()
	if t.FirstEventMS == nil {
		t.FirstEventMS = &ms
	}
	if output && t.FirstOutputDeltaMS == nil {
		t.FirstOutputDeltaMS = &ms
	}
}
