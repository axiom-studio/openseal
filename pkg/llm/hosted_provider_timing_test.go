package llm

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func TestHostedProviderTimingPreservesFirstObservations(t *testing.T) {
	var timing StreamTiming
	timing.observe(0, false)
	timing.observe(25*time.Millisecond, false)
	if timing.FirstOutputDeltaMS != nil {
		t.Fatal("metadata must not count as output")
	}
	timing.observe(50*time.Millisecond, true)
	timing.observe(100*time.Millisecond, true)
	if !timing.Streamed || *timing.FirstEventMS != 0 || *timing.FirstOutputDeltaMS != 50 {
		t.Fatalf("wrong timing: %+v", timing)
	}
	var log bytes.Buffer
	slog.New(slog.NewTextHandler(&log, nil)).Info("timing", "provider", timing)
	if !strings.Contains(log.String(), "provider.first_output_delta_ms=50") {
		t.Fatalf("timings must log numeric values, not pointer addresses: %s", log.String())
	}
	empty, _ := json.Marshal(StreamTiming{})
	if string(empty) != `{"streamed":false,"first_event_ms":null,"first_output_delta_ms":null}` {
		t.Fatalf("unobserved timings must be null: %s", empty)
	}
}
