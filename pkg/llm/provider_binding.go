package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/openseal"
)

// Credential types that pick a binding's provider API (stepProviderOf): the
// Vault's types for OpenAI (Responses) and Anthropic (Messages). Every other
// type is called through Chat Completions.
const (
	CredentialOpenAI    = "openai_api"
	CredentialAnthropic = "anthropic_api"
)

// A binding's thinking modes; "default" leaves thinking to the provider.
const (
	ThinkingDefault  = "default"
	ThinkingEnabled  = "enabled"
	ThinkingDisabled = "disabled"
)

// OutputAllowance is the per-call output allowance the model
// gateway grants a binding, with the model's limits as its catalog knows
// them. Its JSON is the gateway's.
type OutputAllowance struct {
	Tokens      int64        `json:"tokens"`
	Source      string       `json:"source"`
	ModelLimits *ModelLimits `json:"model_limits,omitempty"`
}

// ModelLimits are a model's token limits; zero is unknown.
type ModelLimits struct {
	ContextTokens   int64 `json:"context_tokens,omitempty"`
	MaxInputTokens  int64 `json:"max_input_tokens,omitempty"`
	MaxOutputTokens int64 `json:"max_output_tokens,omitempty"`
}

type Binding struct {
	OutputAllowance   *OutputAllowance
	ImageInputCatalog bool
	Endpoint          string
	APIKey            string
	Model             string
	Provider          string
	ThinkingMode      string
	ThinkingEffort    string
	// ServiceTier is the OpenAI processing tier sent as service_tier
	// ("" is the provider's default).
	ServiceTier          string
	StructuredOutputMode string
	ImageInputMode       string
	MaxOutputTokens      int64
	// ToolAdditions: on Responses, surfaced tools are declared with an
	// additional_tools input item at their surfacing entry instead of in the
	// top-level tools (gateway catalog feature additional_tools).
	ToolAdditions bool
	// DeferredChatTools: on Chat Completions, surfaced tools are declared with
	// defer_loading and referenced from their surfacing tool message (the
	// gateway's chat completions; see model_step_surface.go).
	DeferredChatTools bool
	// Routed: the model is the gateway's router (Automatic), which picks
	// the model that answers each call.
	Routed bool
}

type hostedOutputLimitSource string

// Where a call's output cap came from: the smallest of the Run's per-step
// reservation, the binding's per-call allowance, the room the context leaves
// and the summary ceiling; for Messages without any of those, the model's
// documented maximum; none when the call has no cap.
const (
	hostedOutputLimitProvider        hostedOutputLimitSource = "provider"
	hostedOutputLimitRun             hostedOutputLimitSource = "run"
	hostedOutputLimitContextEstimate hostedOutputLimitSource = "model_context_estimate"
	hostedOutputLimitSummary         hostedOutputLimitSource = "summary"
	hostedOutputLimitModelMaximum    hostedOutputLimitSource = "model_maximum"
	hostedOutputLimitNone            hostedOutputLimitSource = "none"
)

type hostedOutputLimit struct {
	tokens  int64 // Maximum for one provider call.
	source  hostedOutputLimitSource
	gateway bool // the binding's allowance was granted by the Cloud gateway
}

// keepCutOffText makes a response cut off at its output limit a result the
// run loop keeps and resumes from (stop reason max_tokens): its text stays,
// and its tool calls and native blocks go. The last call was being written
// when the output stopped, and a provider replays native blocks only whole.
func keepCutOffText(ctx context.Context, outcome *providerOutcome, outputCap int64) {
	slog.WarnContext(ctx, "model step output cut off; keeping its text", append(hostedTurnIdentityFields(ctx),
		"output_tokens", outcome.usage.OutputTokens, "output_cap", outputCap, "dropped_tool_calls", len(outcome.assistant.ToolCalls))...)
	outcome.assistant.ToolCalls = nil
	outcome.assistant.Native = nil
	outcome.assistant.StopReason = models.ModelStopMaxTokens
}

// hostedProviderOutputTruncatedFailure names the cap that stopped the call
// and its value, so the message points at the limit that actually applied.
// outputTokens is what the provider reported for the call (0 when unknown):
// a provider that stops well short of the cap applied a lower limit of its
// own, and the message says so rather than naming the cap.
func hostedProviderOutputTruncatedFailure(outputLimit hostedOutputLimit, outputTokens int64) error {
	n := outputLimit.tokens
	ownLimit := outputLimit.source == hostedOutputLimitProvider || outputLimit.source == hostedOutputLimitModelMaximum
	if ownLimit && outputTokens > 0 && n > 0 && outputTokens < n*9/10 {
		return &openseal.TurnHostFailure{Code: openseal.TurnHostOutputTruncated, OutputLimitTokens: n, OutputTokens: outputTokens, Message: fmt.Sprintf(
			"The provider stopped the model's output at %d tokens, below the %d it was allowed; this model's real per-call output limit is lower than configured.", outputTokens, n)}
	}
	var message string
	switch outputLimit.source {
	case hostedOutputLimitRun:
		message = fmt.Sprintf("Model output was truncated at %d tokens by the Run budget; increase the Agent work output budget.", n)
	case hostedOutputLimitProvider:
		if outputLimit.gateway {
			message = fmt.Sprintf("Model output was truncated at %d tokens by the gateway's per-call output allowance for this model.", n)
		} else {
			message = fmt.Sprintf("Model output was truncated at %d tokens by the provider's per-call output allowance; increase the Vault provider maximum output tokens.", n)
		}
	case hostedOutputLimitContextEstimate:
		message = fmt.Sprintf("Model output was truncated at %d tokens, the room the model's context window left after the conversation.", n)
	case hostedOutputLimitSummary:
		message = fmt.Sprintf("The conversation summary was truncated at its %d-token ceiling.", n)
	case hostedOutputLimitModelMaximum:
		message = fmt.Sprintf("Model output was truncated at %d tokens, the model's maximum output.", n)
	default:
		message = "Model output stopped at the provider's own output maximum before producing a complete Agent turn."
	}
	// The run loop names the limit in the note that lets the model continue.
	return &openseal.TurnHostFailure{Code: openseal.TurnHostOutputTruncated, Message: message, OutputLimitTokens: max(n, 0), OutputTokens: max(outputTokens, 0)}
}

func hostedProviderResponseError(statusCode int, body []byte) error {
	var envelope struct {
		Error struct {
			Message string      `json:"message"`
			Type    string      `json:"type"`
			Code    interface{} `json:"code"`
			Feature string      `json:"feature"`
			Details struct {
				Missing struct {
					Inputs []string `json:"input_modalities"`
				} `json:"missing"`
			} `json:"details"`
		} `json:"error"`
		Message string `json:"message"`
	}
	var legacyEnvelope struct {
		Error   string `json:"error"`
		Feature string `json:"feature"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		_ = json.Unmarshal(body, &legacyEnvelope)
	} else if envelope.Error.Message == "" && envelope.Error.Type == "" {
		// Some SDKs hand over the inner error object rather than the envelope.
		_ = json.Unmarshal(body, &envelope.Error)
	}
	message := strings.TrimSpace(envelope.Error.Message)
	if message == "" {
		message = strings.TrimSpace(envelope.Message)
	}
	if message == "" {
		message = strings.TrimSpace(legacyEnvelope.Error)
	}
	normalized := strings.ToLower(strings.Join([]string{
		message,
		strings.TrimSpace(envelope.Error.Type),
		strings.TrimSpace(fmt.Sprint(envelope.Error.Code)),
	}, " "))
	quotaFailure := strings.Contains(normalized, "quota") || strings.Contains(normalized, "usage limit") ||
		strings.Contains(normalized, "billing cycle") || strings.Contains(normalized, "insufficient credit")
	gatewayCreditError := strings.EqualFold(strings.TrimSpace(envelope.Error.Feature), "llm-gateway") ||
		strings.EqualFold(strings.TrimSpace(legacyEnvelope.Feature), "llm-gateway")
	errorType := strings.ToLower(strings.TrimSpace(envelope.Error.Type))
	contextTooLong := statusCode == http.StatusRequestEntityTooLarge ||
		(statusCode == http.StatusBadRequest || statusCode == http.StatusUnprocessableEntity) && hostedContextLengthRejection(normalized)
	missingImages := false
	for _, input := range envelope.Error.Details.Missing.Inputs {
		missingImages = missingImages || input == "image"
	}
	switch {
	case (statusCode == http.StatusBadRequest || statusCode == http.StatusUnprocessableEntity) && missingImages:
		return openseal.NewTurnHostFailure("model_image_input_unsupported", "The Agent's model does not accept images, and this request included one.", false)
	case statusCode == http.StatusBadRequest && errorType == "invalid_input_modality" && strings.Contains(message, "opaque_semantic_state"):
		return openseal.NewTurnHostFailure("provider_opaque_context_rejected", "The model gateway cannot validate opaque reasoning state in this continuation.", false)
	case statusCode == http.StatusBadRequest && errorType == "invalid_input_modality" && strings.Contains(message, "referenced-context modalities are unavailable"):
		return openseal.NewTurnHostFailure("provider_referenced_context_rejected", "The model gateway requires explicit conversation context instead of provider-owned references.", false)
	case gatewayCreditError && statusCode == http.StatusTooManyRequests && strings.Contains(strings.ToLower(message), "daily usage limit"):
		return openseal.NewTurnHostFailure("gateway_daily_limit_reached", "This workspace has reached its daily LLM credit limit. Try again after the daily reset.", false)
	case gatewayCreditError && statusCode == http.StatusTooManyRequests && legacyEnvelope.Error != "":
		return openseal.NewTurnHostFailure("gateway_credits_exhausted", "This workspace has no LLM credits available.", false)
	case gatewayCreditError && errorType == "daily_limit_reached":
		return openseal.NewTurnHostFailure("gateway_daily_limit_reached", "This workspace has reached its daily LLM credit limit. Try again after the daily reset.", false)
	case gatewayCreditError && (errorType == "insufficient_credits" || errorType == "no_credit_allocation" || errorType == "insufficient_quota"):
		return openseal.NewTurnHostFailure("gateway_credits_exhausted", "This workspace has no LLM credits available.", false)
	case contextTooLong:
		return openseal.NewTurnHostFailure(openseal.TurnHostContextExceeded, "This conversation is too long for the model to read at once. Start a new chat to keep going.", false)
	case statusCode == http.StatusUnauthorized:
		return openseal.NewTurnHostFailure("provider_authentication_failed", "Model provider rejected its credential; choose a valid Vault credential.", false)
	case (statusCode == http.StatusPaymentRequired || statusCode == http.StatusForbidden || statusCode == http.StatusTooManyRequests) && quotaFailure:
		return openseal.NewTurnHostFailure("provider_quota_exhausted", "Model provider quota is exhausted; choose a credential with available quota.", false)
	case statusCode == http.StatusForbidden:
		return openseal.NewTurnHostFailure("provider_access_denied", "Model provider denied access; verify the credential and model entitlement.", false)
	case statusCode == http.StatusNotFound:
		return openseal.NewTurnHostFailure("provider_model_unavailable", "Configured model or provider endpoint is unavailable.", false)
	case statusCode == http.StatusRequestTimeout || statusCode == http.StatusTooManyRequests:
		return openseal.NewTurnHostFailure("provider_rate_limited", "Model provider is temporarily rate limited.", true)
	case statusCode >= 500:
		return openseal.NewTurnHostFailure("provider_unavailable", "Model provider is temporarily unavailable.", true)
	default:
		return openseal.NewTurnHostFailure("provider_request_rejected", "Model provider rejected the hosted request; verify model compatibility.", false)
	}
}

// hostedContextLengthRejection recognizes a provider's message for input
// longer than the model's context window.
func hostedContextLengthRejection(normalized string) bool {
	for _, phrase := range []string{
		"context_length_exceeded", "context length", "context window", "maximum context",
		"prompt is too long", "input is too long", "too many tokens", "too many input tokens",
		"exceeds the maximum number of tokens", "request too large", "string_above_max_length",
	} {
		if strings.Contains(normalized, phrase) {
			return true
		}
	}
	return false
}
