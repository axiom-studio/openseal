package llm

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/axiom-studio/openseal/pkg/models"
)

func TestHostedProviderTimingPreservesFirstObservations(t *testing.T) {
	var timing hostedProviderStreamTiming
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
	empty, _ := json.Marshal(hostedProviderStreamTiming{})
	if string(empty) != `{"streamed":false,"first_event_ms":null,"first_output_delta_ms":null}` {
		t.Fatalf("unobserved timings must be null: %s", empty)
	}
}

// Reasoning deltas are not output: the first output delta is the answer
// text that follows them.
func TestHostedChatTimingExcludesReasoning(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Write([]byte("data: " + `{"id":"c","choices":[{"index":0,"delta":{"role":"assistant","reasoning_content":"private"}}]}` + "\n\n"))
		w.(http.Flusher).Flush()
		time.Sleep(30 * time.Millisecond)
		w.Write([]byte("data: " + `{"id":"c","choices":[{"index":0,"delta":{"content":"answer"},"finish_reason":"stop"}]}` + "\n\ndata: [DONE]\n\n"))
	}))
	defer server.Close()
	binding := Binding{Endpoint: server.URL + "/v1/chat/completions", APIKey: "test", Model: "model", Provider: "generic_llm_api"}
	outcome, err := chatStepProvider{}.call(t.Context(), providerCall{
		client: server.Client(), binding: binding, system: "system", entries: []models.SessionEntryView{anthUserView("u1", 1, "input")}, maxTokens: 2048,
	})
	if err != nil {
		t.Fatal(err)
	}
	timing := outcome.timing
	if timing.FirstEventMS == nil || timing.FirstOutputDeltaMS == nil || *timing.FirstOutputDeltaMS-*timing.FirstEventMS < 20 {
		t.Fatalf("reasoning counted as output: %+v", timing)
	}
}
