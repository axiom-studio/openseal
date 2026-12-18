package llm

import (
	"context"
	"errors"
	"net/http"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep"
	"github.com/axiom-studio/openseal/pkg/workspace"
)

// providerCall is one rendered provider call of a model step (section 06 §7).
// The executor builds it once per attempt; an in-step correction changes
// cutoff or omitImages and builds a new one.
type providerCall struct {
	// client sends the call; the caller's transport (credential refresh,
	// gateway headers) is already on it.
	client         *http.Client
	binding        Binding
	system         string
	tools          []models.ModelStepTool
	entries        []models.SessionEntryView
	cutoff         int64
	omitImages     bool    // §9.4: images render as stepImageOmittedText
	toolChoiceNone bool    // purpose=summary: same tools, tool_choice none
	maxTokens      int64   // effective cap (§9.1); 0 = provider default
	cacheKey       string  // §7.4
	summaryText    string  // purpose=summary: stepSummaryUserText, appended as the last user text
	preview        Preview // nil when no preview
	// surfaceGuidance is the live-browser guidance appended to a surfacing
	// tool entry's result, by entry id (stepSurfaceGuidance).
	surfaceGuidance map[string]string
}

// Preview takes what a step streams while it runs: reasoning, the
// plain reply so far and the tool calls so far. restart drops what an
// attempt previewed before the step's call is sent again.
type Preview interface {
	Thinking(ctx context.Context)
	Text(ctx context.Context, content string) error
	ToolCalls(ctx context.Context, calls []models.ModelToolCall) error
	Restart(ctx context.Context) error
}

// noStepPreview previews nothing.
type noStepPreview struct{}

func (noStepPreview) Thinking(context.Context)                                {}
func (noStepPreview) Text(context.Context, string) error                      { return nil }
func (noStepPreview) ToolCalls(context.Context, []models.ModelToolCall) error { return nil }
func (noStepPreview) Restart(context.Context) error                           { return nil }

// previewer is the call's preview, or one that previews nothing.
func (c providerCall) previewer() Preview {
	if c.preview == nil {
		return noStepPreview{}
	}
	return c.preview
}

// providerOutcome is what one successful provider call produced.
//
// assistant.SystemDigest/ToolsDigest, Usage.Attempts and Usage.DurationMS are
// filled by the executor. ToolCalls[i].Arguments is the provider's argument
// text as streamed: it may be invalid JSON or not an object, and the executor
// must check it (§9.3) before the assistant entry is marshalled.
type providerOutcome struct {
	assistant models.AssistantEntry
	narration string // text before the first tool call, trimmed
	truncated bool   // the call stopped on its output limit
	timing    hostedProviderStreamTiming
	usage     models.ModelStepUsage
	// reported is the model id the provider says answered the call. A
	// routed gateway binding (Automatic) reports the model it picked.
	reported string
}

// stepProvider is one provider API adapter (Messages, Responses, Chat).
type stepProvider interface {
	// render builds the provider request params for the call. imageCount and
	// imageBytes (base64 bytes) feed the preflight estimate (§9.1).
	render(c providerCall) (params any, imageCount int, imageBytes int, err error)
	// call renders, streams and accumulates one provider call.
	call(ctx context.Context, c providerCall) (*providerOutcome, error)
}

// Failure codes produced by the adapters themselves.
const (
	FailureStreamIncomplete = "provider_stream_incomplete"
	FailureToolsUnsupported = "model_tools_unsupported"
)

func stepStreamIncompleteFailure() error {
	return modelstep.NewTurnHostFailure(FailureStreamIncomplete, "Model provider ended its response before completing the step.", false)
}

// stepToolsUnsupportedFailure replaces errHostedNativeToolsUnsupported for
// model steps (§9.3).
func stepToolsUnsupportedFailure() error {
	return modelstep.NewTurnHostFailure(FailureToolsUnsupported, "This Agent's model can't use tools; choose a model that supports tool calling.", false)
}

// stepProviderError classifies a provider SDK error for a model step: the
// shared hostedSDKErrorWithDiagnostics mapping, with a tool-support rejection
// reported as model_tools_unsupported.
func stepProviderError(ctx context.Context, binding Binding, surface string, err error, tools []models.ModelStepTool) error {
	// The shared classifier only needs to know that tools were offered.
	operations := make([]workspace.Operation, len(tools))
	for i, tool := range tools {
		operations[i] = workspace.Operation{Name: tool.Name}
	}
	failure := hostedSDKErrorWithDiagnostics(ctx, binding, surface, err, operations...)
	if errors.Is(failure, errHostedNativeToolsUnsupported) {
		return stepToolsUnsupportedFailure()
	}
	return failure
}

// stepImageMedia checks an image view part with the hosted media rules and
// returns its normalized detail.
func stepImageMedia(part models.ContentPart) (string, error) {
	return validateHostedMedia(part)
}

// stepUsageFromTiming fills the timing fields of one call's usage.
func stepUsageFromTiming(usage *models.ModelStepUsage, timing hostedProviderStreamTiming, providerMS int64) {
	usage.ProviderDurationMS = providerMS
	usage.DurationMS = providerMS
	if timing.FirstOutputDeltaMS != nil {
		usage.FirstOutputMS = *timing.FirstOutputDeltaMS
	}
}
