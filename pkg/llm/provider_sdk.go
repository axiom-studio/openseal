package llm

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep"
	"github.com/axiom-studio/openseal/pkg/workspace"
	openai "github.com/openai/openai-go"
	openaioption "github.com/openai/openai-go/option"
)

func openAISDKClient(client *http.Client, provider Binding, suffix string) (openai.Client, error) {
	baseURL, err := hostedSDKBaseURL(provider.Endpoint, suffix)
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

func hostedSDKBaseURL(endpoint, suffix string) (string, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(endpoint), "/")
	suffix = "/" + strings.Trim(suffix, "/")
	if strings.HasSuffix(trimmed, suffix) {
		trimmed = strings.TrimSuffix(trimmed, suffix)
	}
	if trimmed == "" {
		return "", errors.New("hosted provider endpoint does not match its SDK transport")
	}
	return trimmed + "/", nil
}

// hostedGatewayCost is the call's cost in credits as the gateway reports it
// (usage.cost, passed as raw JSON), or zero when the call was not billed in
// credits. The SDKs keep fields they have no type for as raw JSON in
// usage.JSON.ExtraFields and never mark them Valid.
func hostedGatewayCost(raw string) float64 {
	cost, err := strconv.ParseFloat(raw, 64)
	if err != nil || cost < 0 {
		return 0
	}
	return cost
}

func anthropicMessageText(message anthropic.Message) string {
	var result strings.Builder
	for _, block := range message.Content {
		if typed, ok := block.AsAny().(anthropic.TextBlock); ok {
			result.WriteString(typed.Text)
		}
	}
	return result.String()
}

func validateHostedMedia(attachment models.ContentPart) (string, error) {
	if attachment.MediaType != "image/png" && attachment.MediaType != "image/jpeg" && attachment.MediaType != "image/webp" {
		return "", modelstep.NewTurnHostFailure("invalid_image_input", "hosted model media type is unsupported", false)
	}
	detail := strings.TrimSpace(attachment.Detail)
	if detail == "" {
		detail = "auto"
	}
	if detail != "auto" && detail != "low" && detail != "high" {
		return "", modelstep.NewTurnHostFailure("invalid_image_input", "hosted model media detail is unsupported", false)
	}
	decoded, err := base64.StdEncoding.DecodeString(attachment.DataBase64)
	if err != nil || len(decoded) == 0 || len(decoded) > 1<<20 {
		return "", modelstep.NewTurnHostFailure("invalid_image_input", "hosted model media payload is invalid or exceeds 1 MiB", false)
	}
	return detail, nil
}

var errHostedNativeToolsUnsupported = errors.New("model provider does not support native tools")

// hostedRootErrorType is the Go type of the innermost wrapped error: a
// bounded identifier, never the error text.
func hostedRootErrorType(err error) string {
	for next := errors.Unwrap(err); next != nil; next = errors.Unwrap(err) {
		err = next
	}
	return fmt.Sprintf("%T", err)
}

// hostedTransportKind names how a request failed below the provider API
// without recording the error text, which can carry URLs or payload bytes.
func hostedTransportKind(err error) string {
	var netErr net.Error
	var syntaxErr *json.SyntaxError
	var typeErr *json.UnmarshalTypeError
	switch {
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		return "timeout"
	case errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, io.EOF):
		return "eof"
	case errors.Is(err, syscall.ECONNRESET), errors.Is(err, syscall.EPIPE), hostedHTTP2StreamError(err):
		return "reset"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "refused"
	case errors.As(err, &syntaxErr), errors.As(err, &typeErr):
		return "decode"
	case errors.As(err, &netErr):
		return "network"
	default:
		return "other"
	}
}

// hostedHTTP2StreamError recognizes an HTTP/2 stream reset, GOAWAY or lost
// connection by the error's type, which net/http does not export.
func hostedHTTP2StreamError(err error) bool {
	for ; err != nil; err = errors.Unwrap(err) {
		if strings.Contains(fmt.Sprintf("%T", err), "http2") {
			return true
		}
	}
	return false
}

// A rejected model request is logged with its HTTP status, the provider's
// error type and code, the host's classification and the provider's own
// message, so a failure such as a 413 for an oversized request is
// explainable. The message is the provider's response, never the request:
// one line, the request's credential redacted, at most
// hostedProviderMessageMaxRunes characters.
func hostedSDKErrorWithDiagnostics(ctx context.Context, provider Binding, surface string, err error, nativeTools ...workspace.Operation) error {
	failure := hostedSDKError(err, nativeTools...)
	fields := append(append(hostedTurnIdentityFields(ctx), hostedModelAttemptFields(ctx)...), "provider", provider.Provider, "model", provider.Model, "surface", surface,
		"native_tools", len(nativeTools), "structured_output", provider.StructuredOutputMode)
	var openAIErr *openai.Error
	var anthropicErr *anthropic.Error
	switch {
	case errors.As(err, &openAIErr):
		message := openAIErr.Message
		if strings.TrimSpace(message) == "" {
			message = openAIErr.RawJSON()
		}
		fields = append(fields, "status", openAIErr.StatusCode, "type", hostedDiagnosticIdentifier(openAIErr.Type),
			"code", hostedDiagnosticIdentifier(openAIErr.Code), "param", hostedDiagnosticParameter(openAIErr.Param),
			"hint", hostedDiagnosticHint(openAIErr.Message), "provider_message", hostedProviderMessage(provider, message))
	case errors.As(err, &anthropicErr):
		var envelope struct {
			Error struct {
				Type    string `json:"type"`
				Message string `json:"message"`
				Param   string `json:"param"`
			} `json:"error"`
		}
		_ = json.Unmarshal([]byte(anthropicErr.RawJSON()), &envelope)
		message := envelope.Error.Message
		if strings.TrimSpace(message) == "" {
			message = anthropicErr.RawJSON()
		}
		fields = append(fields, "status", anthropicErr.StatusCode, "type", hostedDiagnosticIdentifier(envelope.Error.Type),
			"param", hostedDiagnosticParameter(envelope.Error.Param), "hint", hostedDiagnosticHint(envelope.Error.Message),
			"provider_message", hostedProviderMessage(provider, message))
	default:
		fields = append(fields, "category", "transport", "transport_kind", hostedTransportKind(err), "error_type", hostedRootErrorType(err))
	}
	var classified *modelstep.TurnHostFailure
	if errors.As(failure, &classified) {
		fields = append(fields, "failure_code", classified.Code)
	}
	slog.WarnContext(ctx, "hosted model request failed", fields...)
	var retryAfter time.Duration
	if openAIErr != nil {
		retryAfter = hostedRetryAfter(openAIErr.Response)
	} else if anthropicErr != nil {
		retryAfter = hostedRetryAfter(anthropicErr.Response)
	}
	if retryAfter > 0 {
		return hostedRetryAfterFailure{error: failure, retryAfter: retryAfter}
	}
	return failure
}

// hostedProviderMessageMaxRunes bounds a provider error message in logs.
const hostedProviderMessageMaxRunes = 500

// hostedProviderMessage prepares a provider's error message for a log line:
// whitespace collapsed to one line, the request's credential redacted and the
// result truncated.
func hostedProviderMessage(provider Binding, message string) string {
	message = strings.Join(strings.Fields(message), " ")
	if provider.APIKey != "" {
		message = redactProviderSecret(message, provider.APIKey)
	}
	if runes := []rune(message); len(runes) > hostedProviderMessageMaxRunes {
		message = string(runes[:hostedProviderMessageMaxRunes]) + "…"
	}
	return message
}

// redactProviderSecret replaces each occurrence of secret in message with
// [REDACTED]; overlapping occurrences become one.
func redactProviderSecret(message, secret string) string {
	var spans [][2]int
	for start := 0; ; {
		at := strings.Index(message[start:], secret)
		if at < 0 {
			break
		}
		at += start
		if n := len(spans); n > 0 && at < spans[n-1][1] {
			spans[n-1][1] = at + len(secret)
		} else {
			spans = append(spans, [2]int{at, at + len(secret)})
		}
		start = at + 1
	}
	if len(spans) == 0 {
		return message
	}
	var out strings.Builder
	last := 0
	for _, span := range spans {
		out.WriteString(message[last:span[0]])
		out.WriteString("[REDACTED]")
		last = span[1]
	}
	out.WriteString(message[last:])
	return out.String()
}

func hostedDiagnosticIdentifier(value string) string {
	if value == "" || len(value) > 64 {
		return ""
	}
	for _, char := range value {
		if !(char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' ||
			char >= '0' && char <= '9' || char == '_' || char == '-' || char == '.') {
			return ""
		}
	}
	return value
}

func hostedDiagnosticParameter(value string) string {
	if value == "" || len(value) > 128 {
		return ""
	}
	for _, char := range value {
		if !(char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' ||
			char >= '0' && char <= '9' || char == '_' || char == '-' || char == '.' ||
			char == '[' || char == ']') {
			return ""
		}
	}
	return value
}

func hostedDiagnosticHint(message string) string {
	message = strings.ToLower(message)
	for _, hint := range []string{"max_completion_tokens", "max_output_tokens", "max_tokens", "reasoning_effort", "response_format", "tool_choice", "parallel_tool_calls", "context_length", "image_url", "model", "tools"} {
		if strings.Contains(message, hint) {
			return hint
		}
	}
	return ""
}

func hostedSDKError(err error, nativeTools ...workspace.Operation) error {
	var openAIErr *openai.Error
	if errors.As(err, &openAIErr) {
		if len(nativeTools) > 0 && hostedProviderRejectsNativeTools(openAIErr.StatusCode, openAIErr.Param, openAIErr.Message, openAIErr.Code) {
			return errHostedNativeToolsUnsupported
		}
		// The provider's own body carries details, such as which input a model
		// does not accept, that the SDK's parsed fields leave out.
		body := []byte(openAIErr.RawJSON())
		if !json.Valid(body) {
			body = []byte(fmt.Sprintf(`{"error":{"message":%q,"type":%q,"code":%q}}`, openAIErr.Message, openAIErr.Type, openAIErr.Code))
		}
		return hostedProviderResponseError(openAIErr.StatusCode, body)
	}
	var anthropicErr *anthropic.Error
	if errors.As(err, &anthropicErr) {
		if len(nativeTools) > 0 {
			var body struct {
				Error struct {
					Message string `json:"message"`
					Type    string `json:"type"`
					Param   string `json:"param"`
				} `json:"error"`
			}
			if json.Unmarshal([]byte(anthropicErr.RawJSON()), &body) == nil &&
				hostedProviderRejectsNativeTools(anthropicErr.StatusCode, body.Error.Param, body.Error.Message, body.Error.Type) {
				return errHostedNativeToolsUnsupported
			}
		}
		return hostedProviderResponseError(anthropicErr.StatusCode, []byte(anthropicErr.RawJSON()))
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if hostedTransportKind(err) == "decode" {
		// A malformed frame in an accepted stream: prod saw OpenAI send one
		// mid-turn (2026-11-05, 2026-11-06) and the same request then succeed.
		// It may repeat, so it is retried once like any failed stream.
		return modelstep.NewTurnHostFailure("provider_response_failed", "The model provider ended the response with an error.", true)
	}
	return modelstep.NewTurnHostFailure("provider_transport_unavailable", "Model provider is temporarily unreachable.", hostedTransportTransient(err))
}

// hostedTransportTransient reports a dropped, reset or refused connection, or
// an I/O timeout. Every transport error reaches the SDK as a net.Error, so a
// transport that refused the request outright is excluded: it would fail the
// same way again. A response the host could not decode is a failed stream.
func hostedTransportTransient(err error) bool {
	switch hostedTransportKind(err) {
	case "timeout", "eof", "reset", "refused":
		return true
	}
	var opErr *net.OpError
	return errors.As(err, &opErr)
}

func hostedProviderRejectsNativeTools(status int, param, message, code string) bool {
	if status != http.StatusBadRequest && status != http.StatusUnprocessableEntity {
		return false
	}
	param, message, code = strings.ToLower(strings.TrimSpace(param)), strings.ToLower(message), strings.ToLower(code)
	if (param == "tools" || param == "tool_choice") &&
		(strings.Contains(code, "unsupported") || strings.Contains(message, "not support") || strings.Contains(message, "unsupported")) {
		return true
	}
	toolMentioned := strings.Contains(message, "tool calling") || strings.Contains(message, "function calling") || strings.Contains(message, "tools are")
	return toolMentioned && (strings.Contains(message, "not support") || strings.Contains(message, "unsupported") || strings.Contains(message, "not available"))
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

// GatewayOutputCapHeader is the output limit the Cloud gateway sent a call
// with when it lowered the one asked for (an Automatic route to a model with
// a smaller maximum).
const GatewayOutputCapHeader = "X-Axiom-Output-Cap"

type gatewayOutputCapKey struct{}

// withGatewayOutputCap has the transport record, into applied, the output
// limit the gateway reports for calls made with the returned context.
func withGatewayOutputCap(ctx context.Context, applied *atomic.Int64) context.Context {
	return context.WithValue(ctx, gatewayOutputCapKey{}, applied)
}

func RecordGatewayOutputCap(ctx context.Context, header http.Header) {
	applied, _ := ctx.Value(gatewayOutputCapKey{}).(*atomic.Int64)
	if applied == nil {
		return
	}
	if n, err := strconv.ParseInt(strings.TrimSpace(header.Get(GatewayOutputCapHeader)), 10, 64); err == nil && n > 0 {
		applied.Store(n)
	}
}
