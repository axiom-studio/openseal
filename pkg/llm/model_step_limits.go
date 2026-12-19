package llm

import (
	"errors"
	"strings"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep"
)

// Model limits and preflight for one model step (section 06 §9.1). The kernel
// owns compaction (when to compact and how much to keep); the step only
// reports the model's window, refuses input that cannot fit, and caps the
// call's output.

// stepSummaryOutputCeiling keeps a compaction call cheap. It is a ceiling for
// the summary call only, not a Run budget.
const stepSummaryOutputCeiling = 16384

// stepImageTokens is the preflight allowance for one rendered image.
const stepImageTokens = 1600

// stepModelInfo reports the binding's window as the gateway catalog knows it,
// for the provider API api. MaxOutputTokens is filled by the executor with
// the cap it used.
func stepModelInfo(binding Binding, api models.ModelStepProvider) models.ModelStepModelInfo {
	return models.ModelStepModelInfo{
		Provider:         api,
		Model:            strings.TrimSpace(binding.Model),
		InputLimitTokens: stepModelInputLimit(binding),
		ContextTokens:    stepContextTokens(binding),
	}
}

// stepContextTokens is the model's context window as the gateway catalog
// knows it; zero is unknown.
func stepContextTokens(binding Binding) int64 {
	if allowance := binding.OutputAllowance; allowance != nil && allowance.ModelLimits != nil && allowance.ModelLimits.ContextTokens > 0 {
		return allowance.ModelLimits.ContextTokens
	}
	return 0
}

// stepModelInputLimit is the most input the model takes in tokens: the
// catalog's MaxInputTokens, capped so at least 1024 tokens of the context are
// left for output. Zero means unknown.
func stepModelInputLimit(binding Binding) int64 {
	if binding.OutputAllowance == nil || binding.OutputAllowance.ModelLimits == nil {
		return 0
	}
	limits := binding.OutputAllowance.ModelLimits
	limit := limits.MaxInputTokens
	if limits.ContextTokens > 0 && (limit <= 0 || limits.ContextTokens-1024 < limit) {
		limit = limits.ContextTokens - 1024
	}
	return max(limit, 0)
}

// stepInputEstimate is a preflight estimate, not provider token accounting:
// about four bytes per token of the marshalled provider params, a fixed
// allowance, and a flat allowance per image in place of its base64 bytes.
func stepInputEstimate(rendered []byte, imageCount, imageBytes int) int64 {
	text := max(len(rendered)-imageBytes, 0)
	return int64((text+3)/4) + 1024 + int64(stepImageTokens*imageCount)
}

// stepOutputCap is the call's output cap: the smallest positive value among
// the Run's per-step reservation, the binding's per-call allowance and what
// the context leaves after the input estimate (and the summary ceiling for
// a summary call). 0 means the provider default; the Anthropic adapter
// resolves its own required max_tokens from there. The source says which
// limit bound the cap, for the truncation message.
func stepOutputCap(request models.ModelStepRequest, binding Binding, estimate int64) (int64, OutputLimitSource) {
	var limit int64
	var source OutputLimitSource
	consider := func(value int64, from OutputLimitSource) {
		if value > 0 && (limit == 0 || value < limit) {
			limit, source = value, from
		}
	}
	consider(request.MaxOutputTokens, OutputLimitRun)
	consider(binding.MaxOutputTokens, OutputLimitProvider)
	if contextTokens := stepContextTokens(binding); contextTokens > 0 {
		consider(contextTokens-estimate, OutputLimitContextEstimate)
	}
	if request.Purpose == models.ModelStepPurposeSummary {
		consider(stepSummaryOutputCeiling, OutputLimitSummary)
	}
	if limit == 0 {
		source = OutputLimitNone
	}
	return limit, source
}

// stepAllowanceFields describes the binding's per-call allowance for the cap
// log: the gateway's allowance and its source, or a Vault provider's maximum.
func stepAllowanceFields(binding Binding) []any {
	if allowance := binding.OutputAllowance; allowance != nil {
		return []any{"allowance_tokens", allowance.Tokens, "allowance_source", allowance.Source}
	}
	if binding.MaxOutputTokens > 0 {
		return []any{"allowance_tokens", binding.MaxOutputTokens, "allowance_source", "vault_provider"}
	}
	return []any{"allowance_tokens", int64(0), "allowance_source", "none"}
}

// stepContextExceeded is the failure for input that does not fit the model.
// It always carries the estimate and the limit: the kernel compacts and
// retries once.
func stepContextExceeded(binding Binding, estimate, limit int64) error {
	model := strings.TrimSpace(binding.Model)
	if model == "" {
		model = "this model"
	}
	return &modelstep.TurnHostFailure{
		Code:            modelstep.TurnHostContextExceeded,
		Message:         "This conversation is too long for " + model + " to read at once.",
		ContextPressure: &modelstep.HostedContextPressure{EstimatedTokens: estimate, LimitTokens: max(limit, 1)},
	}
}

// stepContextRejection turns a provider's rejection of oversized input into
// a context failure with pressure, so the kernel learns the limit even when
// the catalog had none. Any other error is returned as is.
func stepContextRejection(binding Binding, estimate int64, err error) error {
	var failure *modelstep.TurnHostFailure
	if !errors.As(err, &failure) || failure.Code != modelstep.TurnHostContextExceeded || failure.ContextPressure != nil {
		return err
	}
	return stepContextExceeded(binding, estimate, stepModelInputLimit(binding))
}
