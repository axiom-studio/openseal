package llm

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func TestHostedExecutionTraceSeparatesWaitOutputAndPublicDelivery(t *testing.T) {
	t.Setenv("OPENSEAL_PROMPT_PROFILE", "1")
	var log bytes.Buffer
	original := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&log, nil)))
	t.Cleanup(func() { slog.SetDefault(original) })
	ctx := WithStepTrace(context.Background(), "run", "turn")
	startHostedModelTrace(ctx, 0)
	var timing hostedProviderStreamTiming
	observeHostedProviderTiming(ctx, &timing, time.Second, false)
	observeHostedProviderTiming(ctx, &timing, 2*time.Second, false)
	observeHostedProviderTiming(ctx, &timing, 3*time.Second, true)
	TracePhase(ctx, "model.completed")
	TracePhase(ctx, "public_update.emitted")
	startHostedModelTrace(ctx, 1)
	text := log.String()
	last := -1
	for _, phase := range []string{"step.started", "model.started", "model.first_event", "model.first_output", "model.completed", "public_update.emitted"} {
		at := strings.Index(text, `"phase":"`+phase+`"`)
		if at <= last {
			t.Fatalf("phase order lost: %s", text)
		}
		last = at
	}
	if strings.Count(text, `"phase":"model.first_event"`) != 1 || strings.Contains(text, "private request") || !strings.Contains(text, `"model_call":2,"attempt":1`) || !strings.Contains(text, `"run_id":"run","turn_id":"turn"`) {
		t.Fatalf("trace identity or privacy failed: %s", text)
	}
}
