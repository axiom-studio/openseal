package llm

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep"
	"github.com/axiom-studio/openseal/pkg/runtime/steptiming"
)

// Failure codes produced by the executor itself (section 06 §14).
const (
	FailureInvalidRequest     = "invalid_model_step_request"
	FailureSummary            = "summary_failed"
	FailureOpaqueContext      = "provider_opaque_context_rejected"
	FailureImageUnsupported   = "model_image_input_unsupported"
	FailureOutputLimitUnknown = "model_output_limit_unknown"
)

// NarrationLimit caps the narration in bytes, cut on a rune boundary
// (SPEC A13).
const NarrationLimit = 2000

// stepProviderFor picks the adapter for the binding's provider API.
func stepProviderFor(binding Binding) stepProvider {
	switch ProviderAPI(binding) {
	case models.ModelStepProviderResponses:
		return responsesStepProvider{}
	case models.ModelStepProviderAnthropic:
		return anthropicStepProvider{}
	default:
		return chatStepProvider{}
	}
}

// CacheKey keys the provider prompt cache (and the gateway's Automatic
// lane) by the root of the session's fork chain, so one conversation stays
// on one cache shard (§7.4) and a background task or fork child, whose
// prompt starts with its parent's, lands on the parent's warm shard.
func CacheKey(request models.ModelStepRequest) string {
	sum := sha256.Sum256([]byte(request.Scope.Kind + "\x00" + request.Scope.ID + "\x00" + request.AgentID + "\x00" + request.PromptSessionID))
	return "atlas-" + hex.EncodeToString(sum[:])[:24]
}

// stepCallPlan is what the preflight of one rendered call found.
type stepCallPlan struct {
	estimate    int64
	images      int
	outputCap   int64 // the cap sent (Anthropic: its resolved max_tokens)
	limitSource hostedOutputLimitSource
}

// planStepCall renders the call once to estimate its input, refuses input
// that cannot fit the model, and sets the call's output cap (§9.1).
func planStepCall(provider stepProvider, request models.ModelStepRequest, c *providerCall) (stepCallPlan, error) {
	c.maxTokens = 0
	params, images, imageBytes, err := provider.render(*c)
	if err != nil {
		return stepCallPlan{}, err
	}
	rendered, err := json.Marshal(params)
	if err != nil {
		return stepCallPlan{}, fmt.Errorf("marshal model step params: %w", err)
	}
	plan := stepCallPlan{estimate: stepInputEstimate(rendered, images, imageBytes), images: images}
	if limit := stepModelInputLimit(c.binding); limit > 0 && plan.estimate > limit {
		return plan, stepContextExceeded(c.binding, plan.estimate, limit)
	}
	c.maxTokens, plan.limitSource = stepOutputCap(request, c.binding, plan.estimate)
	plan.outputCap = c.maxTokens
	if _, anthropic := provider.(anthropicStepProvider); anthropic {
		tokens, source := anthropicStepMaxTokens(*c)
		if tokens == 0 {
			return plan, anthropicOutputLimitUnknown(c.binding)
		}
		if source != "" {
			plan.outputCap, plan.limitSource = tokens, source
		}
	}
	return plan, nil
}

// stepCorrections records which bounded in-step correction already ran;
// each runs at most once per step.
type stepCorrections struct {
	toolArguments, reasoning, images, summaryTools bool
}

// RunStep runs the step's provider calls through client with
// preview taking what a non-summary step streams.
func RunStep(ctx context.Context, client *http.Client, binding Binding, request models.ModelStepRequest, preview Preview, started time.Time) (*models.ModelStepResult, error) {
	provider := stepProviderFor(binding)
	system, systemDigest := SystemPrompt(request.System, request.Tools)
	toolsDigest := ToolsDigest(request.Tools)
	current := newStepBinding(binding, systemDigest, toolsDigest)
	now := time.Now()
	summary := request.Purpose == models.ModelStepPurposeSummary
	call := providerCall{
		client:          client,
		binding:         binding,
		system:          system,
		tools:           request.Tools,
		entries:         request.Entries,
		cutoff:          reasoningCutoff(request.Entries, current, now, false),
		toolChoiceNone:  summary,
		cacheKey:        CacheKey(request),
		summaryText:     stepSummaryUserText(request),
		surfaceGuidance: stepSurfaceGuidance(request.Tools, request.Entries),
	}
	if !summary {
		call.preview = preview
	}

	attempts := 0
	var corrected stepCorrections
	var outcome *providerOutcome
	var plan stepCallPlan
	for {
		var err error
		planStart := time.Now()
		plan, err = planStepCall(provider, request, &call)
		steptiming.Since(ctx, "plan", planStart)
		if err != nil {
			return nil, err
		}
		// One line per call so a truncation can be traced from the run's logs.
		slog.InfoContext(ctx, "model step output cap", append(append(hostedTurnIdentityFields(ctx),
			"model", binding.Model, "gateway", current.gateway, "output_cap", plan.outputCap, "cap_source", string(plan.limitSource)),
			stepAllowanceFields(binding)...)...)
		startHostedModelTrace(ctx, 0)
		var calls int
		var gatewayCap atomic.Int64
		providerStart := time.Now()
		outcome, calls, err = retryModelCall(withGatewayOutputCap(ctx, &gatewayCap), binding, call.previewer().Restart, func(ctx context.Context) (*providerOutcome, error) {
			return provider.call(ctx, call)
		})
		steptiming.Since(ctx, "provider", providerStart)
		attempts += calls
		// The gateway lowered the limit (an Automatic route): the call ran
		// with that one, so logs and a cutoff name it.
		if applied := gatewayCap.Load(); applied > 0 && (plan.outputCap == 0 || applied < plan.outputCap) {
			slog.InfoContext(ctx, "model step output cap lowered by the gateway", append(hostedTurnIdentityFields(ctx),
				"model", binding.Model, "asked", plan.outputCap, "applied", applied)...)
			plan.outputCap, plan.limitSource = applied, hostedOutputLimitProvider
		}
		if err != nil {
			err = stepContextRejection(binding, plan.estimate, err)
			if !correctStepFailure(ctx, request, current, now, plan, &call, &corrected, err) {
				return nil, err
			}
			continue
		}
		if outcome.truncated {
			if summary || strings.TrimSpace(outcome.assistant.Text) == "" {
				return nil, hostedProviderOutputTruncatedFailure(hostedOutputLimit{tokens: plan.outputCap, source: plan.limitSource, gateway: current.gateway}, outcome.usage.OutputTokens)
			}
			keepCutOffText(ctx, outcome, plan.outputCap)
			break
		}
		if summary {
			if len(outcome.assistant.ToolCalls) == 0 {
				break
			}
			if corrected.summaryTools {
				return nil, modelstep.NewTurnHostFailure(FailureSummary, "The model called a tool instead of summarizing the conversation.", false)
			}
			corrected.summaryTools = true
			continue
		}
		if invalid := stepInvalidToolArguments(outcome.assistant.ToolCalls); len(invalid) > 0 {
			if !corrected.toolArguments {
				corrected.toolArguments = true
				if err := call.previewer().Restart(ctx); err != nil {
					return nil, err
				}
				slog.InfoContext(ctx, "model step retrying invalid tool arguments", append(hostedTurnIdentityFields(ctx), "provider", binding.Provider, "model", binding.Model, "calls", len(invalid))...)
				continue
			}
			for index, reason := range invalid {
				outcome.assistant.ToolCalls[index].Arguments = json.RawMessage("{}")
				outcome.assistant.ToolCalls[index].ArgumentsError = reason
			}
		}
		break
	}
	return stepResult(request, binding, current, outcome, plan, call, attempts, started)
}

// correctStepFailure decides whether a failed call gets one of the bounded
// in-step corrections (§9.3) and, if so, changes the call for the retry.
func correctStepFailure(ctx context.Context, request models.ModelStepRequest, current stepBinding, now time.Time,
	plan stepCallPlan, call *providerCall, corrected *stepCorrections, err error) bool {
	var failure *modelstep.TurnHostFailure
	if !errors.As(err, &failure) || ctx.Err() != nil {
		return false
	}
	switch failure.Code {
	case FailureOpaqueContext:
		if corrected.reasoning {
			return false
		}
		corrected.reasoning = true
		dropped := reasoningCutoff(request.Entries, current, now, true)
		if dropped <= call.cutoff {
			return false
		}
		call.cutoff = dropped
		slog.WarnContext(ctx, "model step reasoning dropped", append(hostedTurnIdentityFields(ctx), "provider", call.binding.Provider, "model", call.binding.Model, "gateway", current.gateway)...)
	case FailureImageUnsupported:
		if corrected.images || plan.images == 0 || call.omitImages {
			return false
		}
		corrected.images = true
		call.omitImages = true
	default:
		return false
	}
	if err := call.previewer().Restart(ctx); err != nil {
		return false
	}
	return true
}

// stepInvalidToolArguments returns, by call index, why a call's arguments are
// not a JSON object. Empty arguments count as {}: a call to a tool without
// parameters may stream none.
func stepInvalidToolArguments(calls []models.ModelToolCall) map[int]string {
	var invalid map[int]string
	for index := range calls {
		call := &calls[index]
		if strings.TrimSpace(string(call.Arguments)) == "" {
			call.Arguments = json.RawMessage("{}")
			continue
		}
		var object map[string]json.RawMessage
		err := json.Unmarshal(call.Arguments, &object)
		if err == nil && object == nil {
			err = errors.New("arguments are null")
		}
		if err != nil {
			if invalid == nil {
				invalid = map[int]string{}
			}
			invalid[index] = fmt.Sprintf("%s: arguments are not a JSON object (%s)", call.Name, err.Error())
		}
	}
	return invalid
}

// stepResult builds the step's result from the final outcome.
func stepResult(request models.ModelStepRequest, binding Binding, current stepBinding, outcome *providerOutcome,
	plan stepCallPlan, call providerCall, attempts int, started time.Time) (*models.ModelStepResult, error) {
	assistant := outcome.assistant
	assistant.Provider = current.provider
	assistant.Model = current.model
	assistant.Gateway = current.gateway
	assistant.SystemDigest = current.systemDigest
	assistant.ToolsDigest = current.toolsDigest
	assistant.Usage = outcome.usage
	assistant.Usage.Attempts = max(attempts, 1)
	assistant.Usage.DurationMS = time.Since(started).Milliseconds()
	if request.Purpose == models.ModelStepPurposeSummary {
		assistant.Text = strings.TrimSpace(assistant.Text)
		if assistant.Text == "" {
			return nil, modelstep.NewTurnHostFailure(FailureSummary, "The model returned an empty summary of the conversation.", false)
		}
	}
	narration := ""
	if len(assistant.ToolCalls) > 0 {
		narration = Narration(outcome.narration)
	}
	model := stepModelInfo(binding)
	model.MaxOutputTokens = plan.outputCap
	// The step reports the model that served it: Automatic's pick, not the
	// router. The assistant entry keeps the binding's model for replay.
	if current.gateway && binding.Routed && outcome.reported != "" {
		model.Model = outcome.reported
	}
	return &models.ModelStepResult{
		APIVersion: models.ModelStepAPIVersion,
		StepID:     request.StepID,
		Assistant:  assistant,
		Narration:  narration,
		Model:      model,
		Render: models.ModelStepRenderInfo{
			EstimatedInputTokens:    plan.estimate,
			ReasoningCutoffSequence: call.cutoff,
			ImagesOmitted:           call.omitImages,
		},
	}, nil
}

// Narration collapses whitespace runs to one space and caps the text at
// stepNarrationLimit bytes on a rune boundary.
func Narration(text string) string {
	var out strings.Builder
	space := false
	for _, r := range strings.TrimSpace(text) {
		if unicode.IsSpace(r) {
			space = true
			continue
		}
		if space {
			if out.Len()+1 > NarrationLimit {
				break
			}
			out.WriteByte(' ')
			space = false
		}
		if out.Len()+utf8.RuneLen(r) > NarrationLimit {
			break
		}
		out.WriteRune(r)
	}
	return strings.TrimSpace(out.String())
}
