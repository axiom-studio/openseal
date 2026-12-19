package openai

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/axiom-studio/openseal/pkg/llm"
	openai "github.com/openai/openai-go"
	openaioption "github.com/openai/openai-go/option"
)

func openAISDKClient(client *http.Client, provider llm.Binding, suffix string) (openai.Client, error) {
	baseURL, err := llm.SDKBaseURL(provider.Endpoint, suffix)
	if err != nil {
		return openai.Client{}, err
	}
	return openai.NewClient(
		openaioption.WithAPIKey(provider.APIKey),
		openaioption.WithBaseURL(baseURL),
		openaioption.WithHTTPClient(client),
		openaioption.WithMaxRetries(0),
	), nil
}

// openAIAPIError reads an openai-go error response for the shared
// classification (ProviderError); nil when err is not one.
func openAIAPIError(err error) *llm.APIError {
	var openAIErr *openai.Error
	if !errors.As(err, &openAIErr) {
		return nil
	}
	message := openAIErr.Message
	if strings.TrimSpace(message) == "" {
		message = openAIErr.RawJSON()
	}
	// The provider's own body carries details, such as which input a model
	// does not accept, that the SDK's parsed fields leave out.
	body := []byte(openAIErr.RawJSON())
	if !json.Valid(body) {
		body = []byte(fmt.Sprintf(`{"error":{"message":%q,"type":%q,"code":%q}}`, openAIErr.Message, openAIErr.Type, openAIErr.Code))
	}
	return &llm.APIError{
		Status:       openAIErr.StatusCode,
		Body:         body,
		RejectsTools: llm.RejectsNativeTools(openAIErr.StatusCode, openAIErr.Param, openAIErr.Message, openAIErr.Code),
		LogFields: []any{"type", llm.DiagnosticIdentifier(openAIErr.Type), "code", llm.DiagnosticIdentifier(openAIErr.Code),
			"param", llm.DiagnosticParameter(openAIErr.Param), "hint", llm.DiagnosticHint(openAIErr.Message)},
		Message:  message,
		Response: openAIErr.Response,
	}
}

// hostedChatCachedTokens reads OpenAI-compatible cache accounting: OpenAI's
// prompt_tokens_details.cached_tokens, or DeepSeek's prompt_cache_hit_tokens.
// hostedChatGatewayCacheWriteTokens is the prompt-cache write count the
// AxiomCloud gateway reports on a Chat Completions usage: it puts cache writes
// in completion_tokens_details.cached_tokens (its billing convention), outside
// prompt_tokens and completion_tokens.
func hostedChatGatewayCacheWriteTokens(usage openai.CompletionUsage) int64 {
	field, ok := usage.CompletionTokensDetails.JSON.ExtraFields["cached_tokens"]
	if !ok {
		return 0
	}
	var tokens int64
	if json.Unmarshal([]byte(field.Raw()), &tokens) != nil || tokens < 0 {
		return 0
	}
	return tokens
}

func hostedChatCachedTokens(usage openai.CompletionUsage) int64 {
	if usage.PromptTokensDetails.CachedTokens > 0 {
		return usage.PromptTokensDetails.CachedTokens
	}
	if field, ok := usage.JSON.ExtraFields["prompt_cache_hit_tokens"]; ok {
		var tokens int64
		if json.Unmarshal([]byte(field.Raw()), &tokens) == nil && tokens > 0 {
			return tokens
		}
	}
	return 0
}
