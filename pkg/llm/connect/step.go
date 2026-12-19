// Package connect is the one place that picks a provider: the adapter a
// model step is sent through. It sits above the provider packages, so code
// outside pkg/llm never names a provider.
package connect

import (
	"github.com/axiom-studio/openseal/pkg/llm"
	"github.com/axiom-studio/openseal/pkg/llm/anthropic"
	"github.com/axiom-studio/openseal/pkg/llm/openai"
	"github.com/axiom-studio/openseal/pkg/models"
)

// stepProviderFor picks the adapter for the binding's provider API.
func stepProviderFor(binding llm.Binding) llm.StepProvider {
	switch ProviderAPI(binding) {
	case models.ModelStepProviderResponses:
		return openai.Responses{}
	case models.ModelStepProviderAnthropic:
		return anthropic.Messages{}
	default:
		return openai.Chat{}
	}
}

// ProviderAPI names the provider API a binding is called through: OpenAI
// credentials use Responses, Anthropic credentials use Messages, and every
// other credential (DeepSeek, Groq, Mistral, Azure, ...) uses Chat
// Completions.
func ProviderAPI(binding llm.Binding) models.ModelStepProvider {
	switch binding.Provider {
	case llm.CredentialOpenAI:
		return models.ModelStepProviderResponses
	case llm.CredentialAnthropic:
		return models.ModelStepProviderAnthropic
	default:
		return models.ModelStepProviderChat
	}
}
