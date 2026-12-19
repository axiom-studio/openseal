package anthropic

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/axiom-studio/openseal/pkg/llm"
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
func anthropicAPIError(err error) *llm.APIError {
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
	return &llm.APIError{
		Status: anthropicErr.StatusCode,
		Body:   []byte(anthropicErr.RawJSON()),
		RejectsTools: parsed &&
			llm.RejectsNativeTools(anthropicErr.StatusCode, envelope.Error.Param, envelope.Error.Message, envelope.Error.Type),
		LogFields: []any{"type", llm.DiagnosticIdentifier(envelope.Error.Type),
			"param", llm.DiagnosticParameter(envelope.Error.Param), "hint", llm.DiagnosticHint(envelope.Error.Message)},
		Message:  message,
		Response: anthropicErr.Response,
	}
}
