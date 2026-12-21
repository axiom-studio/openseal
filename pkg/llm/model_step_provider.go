package llm

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep"
	"github.com/axiom-studio/openseal/pkg/workspace"
)

// Call is one rendered provider call of a model step (section 06 §7).
// The executor builds it once per attempt; an in-step correction changes
// Cutoff or OmitImages and builds a new one.
type Call struct {
	// Client sends the call; the caller's transport (credential refresh,
	// gateway headers) is already on it.
	Client         *http.Client
	Binding        Binding
	System         string
	Tools          []models.ModelStepTool
	Entries        []models.SessionEntryView
	Cutoff         int64
	OmitImages     bool    // §9.4: images render as stepImageOmittedText
	ToolChoiceNone bool    // purpose=summary: same tools, tool_choice none
	MaxTokens      int64   // effective cap (§9.1); 0 = provider default
	CacheKey       string  // §7.4
	SummaryText    string  // purpose=summary: stepSummaryUserText, appended as the last user text
	Preview        Preview // nil when no preview
	// SurfaceGuidance is the live-browser guidance appended to a surfacing
	// tool entry's result, by entry id (stepSurfaceGuidance).
	SurfaceGuidance map[string]string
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

// StepAnswerer is a Preview that is told which API and model answer the
// step before anything streams: a remote that runs calls while they stream
// records them under that model when the response then fails.
type StepAnswerer interface {
	Answering(api models.ModelStepProvider, model string)
}

// noStepPreview previews nothing.
type noStepPreview struct{}

func (noStepPreview) Thinking(context.Context)                                {}
func (noStepPreview) Text(context.Context, string) error                      { return nil }
func (noStepPreview) ToolCalls(context.Context, []models.ModelToolCall) error { return nil }
func (noStepPreview) Restart(context.Context) error                           { return nil }

// Previewer is the call's preview, or one that previews nothing.
func (c Call) Previewer() Preview {
	if c.Preview == nil {
		return noStepPreview{}
	}
	return c.Preview
}

// Outcome is what one successful provider call produced.
//
// assistant.SystemDigest/ToolsDigest, Usage.Attempts and Usage.DurationMS are
// filled by the executor. ToolCalls[i].Arguments is the provider's argument
// text as streamed: it may be invalid JSON or not an object, and the executor
// must check it (§9.3) before the assistant entry is marshalled.
type Outcome struct {
	Assistant models.AssistantEntry
	Narration string // text before the first tool call, trimmed
	Truncated bool   // the call stopped on its output limit
	Timing    StreamTiming
	Usage     models.ModelStepUsage
	// Reported is the model id the provider says answered the call. A
	// routed gateway binding (Automatic) reports the model it picked.
	Reported string
}

// StepProvider is one provider API adapter (Messages, Responses, Chat).
type StepProvider interface {
	// API is the wire name of the provider API, stored on the assistant
	// entries this adapter writes and compared on replay.
	API() models.ModelStepProvider
	// Replay is how far this API's stored reasoning may be replayed.
	Replay() ReplayRules
	// OutputCap is the output cap the call is sent with when the adapter
	// resolves its own (a source is returned), or an error when the API
	// needs a cap and none is known. A zero source keeps the shared cap.
	OutputCap(c Call) (tokens int64, source OutputLimitSource, err error)
	// Render builds the provider request params for the call. imageCount and
	// imageBytes (base64 bytes) feed the preflight estimate (§9.1).
	Render(c Call) (params any, imageCount int, imageBytes int, err error)
	// Call renders, streams and accumulates one provider Call.
	Call(ctx context.Context, c Call) (*Outcome, error)
}

// ReplayRules are the provider-specific limits on replaying stored
// reasoning (section 06 §6); ReasoningCutoff applies them.
type ReplayRules struct {
	// GatewayDropsAll: the gateway cannot carry this API's reasoning, so
	// none is replayed through it (A17: it rejects Anthropic signatures).
	GatewayDropsAll bool
	// SignsPrefix: reasoning signatures bind the system prompt and the tool
	// set, so a change to either drops the reasoning before it.
	SignsPrefix bool
	// GatewayTTL is how long reasoning stays replayable through the
	// gateway; 0 is no limit.
	GatewayTTL time.Duration
	// GatewayEncryptedCap is the most encrypted reasoning items the gateway
	// accepts in one request; 0 is no limit.
	GatewayEncryptedCap int
	// CurrentExchangeOnly: reasoning is replayed only after the last user
	// entry.
	CurrentExchangeOnly bool
	// DropsOlderReasoning: the API takes reasoning of only some steps of an
	// exchange, so a request may leave the older ones out
	// (ModelStepRequest.ReasoningSteps).
	DropsOlderReasoning bool
}

// Failure codes produced by the adapters themselves.
const (
	FailureStreamIncomplete = "provider_stream_incomplete"
	FailureToolsUnsupported = "model_tools_unsupported"
)

func StreamIncompleteFailure() error {
	return modelstep.NewTurnHostFailure(FailureStreamIncomplete, "Model provider ended its response before completing the step.", false)
}

// stepToolsUnsupportedFailure replaces errHostedNativeToolsUnsupported for
// model steps (§9.3).
func stepToolsUnsupportedFailure() error {
	return modelstep.NewTurnHostFailure(FailureToolsUnsupported, "This Agent's model can't use tools; choose a model that supports tool calling.", false)
}

// ProviderError classifies a provider SDK error for a model step: the
// shared hostedSDKErrorWithDiagnostics mapping, with a tool-support rejection
// reported as model_tools_unsupported.
func ProviderError(ctx context.Context, binding Binding, surface string, err error, api *APIError, tools []models.ModelStepTool) error {
	// The shared classifier only needs to know that tools were offered.
	operations := make([]workspace.Operation, len(tools))
	for i, tool := range tools {
		operations[i] = workspace.Operation{Name: tool.Name}
	}
	failure := hostedSDKErrorWithDiagnostics(ctx, binding, surface, err, api, operations...)
	if errors.Is(failure, errHostedNativeToolsUnsupported) {
		return stepToolsUnsupportedFailure()
	}
	return failure
}

// ImageMedia checks an image view part with the hosted media rules and
// returns its normalized detail.
func ImageMedia(part models.ContentPart) (string, error) {
	return validateHostedMedia(part)
}

// UsageFromTiming fills the timing fields of one call's usage.
func UsageFromTiming(usage *models.ModelStepUsage, timing StreamTiming, providerMS int64) {
	usage.ProviderDurationMS = providerMS
	usage.DurationMS = providerMS
	if timing.FirstOutputDeltaMS != nil {
		usage.FirstOutputMS = *timing.FirstOutputDeltaMS
	}
}
