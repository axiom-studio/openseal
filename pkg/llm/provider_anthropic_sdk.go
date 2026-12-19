package llm

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/anthropics/anthropic-sdk-go"
)

func anthropicMessageText(message anthropic.Message) string {
	var result strings.Builder
	for _, block := range message.Content {
		if typed, ok := block.AsAny().(anthropic.TextBlock); ok {
			result.WriteString(typed.Text)
		}
	}
	return result.String()
}

// anthropicAPIError reads an anthropic-sdk-go error response for the shared
// classification (ProviderError); nil when err is not one.
func anthropicAPIError(err error) *APIError {
	var anthropicErr *anthropic.Error
	if !errors.As(err, &anthropicErr) {
		return nil
	}
	var envelope struct {
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
			Param   string `json:"param"`
		} `json:"error"`
	}
	parsed := json.Unmarshal([]byte(anthropicErr.RawJSON()), &envelope) == nil
	message := envelope.Error.Message
	if strings.TrimSpace(message) == "" {
		message = anthropicErr.RawJSON()
	}
	return &APIError{
		Status: anthropicErr.StatusCode,
		Body:   []byte(anthropicErr.RawJSON()),
		RejectsTools: parsed &&
			RejectsNativeTools(anthropicErr.StatusCode, envelope.Error.Param, envelope.Error.Message, envelope.Error.Type),
		LogFields: []any{"type", DiagnosticIdentifier(envelope.Error.Type),
			"param", DiagnosticParameter(envelope.Error.Param), "hint", DiagnosticHint(envelope.Error.Message)},
		Message:  message,
		Response: anthropicErr.Response,
	}
}
