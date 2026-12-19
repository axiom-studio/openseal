// Package connect is the one place that picks a provider: the adapter a
// model step is sent through and the endpoint of its API. It sits above the
// provider packages, so code outside pkg/llm never names a provider.
package connect

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/axiom-studio/openseal/pkg/llm"
	"github.com/axiom-studio/openseal/pkg/llm/anthropic"
	"github.com/axiom-studio/openseal/pkg/llm/openai"
	"github.com/axiom-studio/openseal/pkg/models"
)

// Credential types that pick a binding's provider API: the Vault's types
// for OpenAI (Responses) and Anthropic (Messages), and a provider
// configured by its endpoint, which with Responses is called like OpenAI.
// Every other type is called through Chat Completions.
const (
	CredentialOpenAI     = "openai_api"
	CredentialAnthropic  = "anthropic_api"
	CredentialGenericLLM = "generic_llm_api"
)

// Client is a model step client that sends each step through the adapter
// for its binding's provider API (Step). binding is asked before every step.
func Client(http *http.Client, binding func(ctx context.Context, request models.ModelStepRequest) (llm.Binding, error)) *llm.Client {
	return &llm.Client{HTTP: http, Binding: binding, Provider: Step}
}

// Step is the adapter a binding's steps are sent through: OpenAI
// credentials use Responses, Anthropic credentials use Messages, and every
// other credential (DeepSeek, Groq, Mistral, Azure, ...) uses Chat
// Completions. Its API() is the wire name stored on the step's entries.
func Step(binding llm.Binding) llm.StepProvider {
	switch binding.Provider {
	case CredentialOpenAI:
		return openai.Responses{}
	case CredentialAnthropic:
		return anthropic.Messages{}
	default:
		return openai.Chat{}
	}
}

// Endpoint is the provider API a credential of credentialType is called
// through, as the binding's provider, and that API's URL under endpoint.
// responses marks a generic provider that speaks OpenAI Responses.
func Endpoint(credentialType, endpoint string, responses bool) (provider, url string, err error) {
	switch {
	case credentialType == CredentialOpenAI || (credentialType == CredentialGenericLLM && responses):
		url, err = llm.ProviderEndpoint(endpoint, "/responses")
		return CredentialOpenAI, url, err
	case credentialType == CredentialAnthropic:
		url, err = llm.ProviderEndpoint(endpoint, "/messages")
	default:
		url, err = llm.ProviderEndpoint(endpoint, "/chat/completions")
	}
	return credentialType, url, err
}

// Binding is the binding a credential's calls are sent with: the provider
// API its type picks, the endpoint of that API and the settings with their
// defaults. It checks no setting against a catalog; the host that issued
// the credential did.
func Binding(c llm.Credential) (llm.Binding, error) {
	apiKey := strings.TrimSpace(c.APIKey)
	if apiKey == "" {
		return llm.Binding{}, errors.New("model credential has no key")
	}
	provider, endpoint, err := Endpoint(c.Provider, c.Endpoint, c.Responses)
	if err != nil {
		return llm.Binding{}, err
	}
	model := strings.TrimSpace(c.Model)
	if model == "" {
		return llm.Binding{}, errors.New("model credential names no model")
	}
	binding := llm.Binding{
		Endpoint: endpoint, APIKey: apiKey, Model: model, Provider: provider,
		ThinkingMode: strings.TrimSpace(c.ThinkingMode), ThinkingEffort: strings.TrimSpace(c.ThinkingEffort),
		ServiceTier:          strings.TrimSpace(c.ServiceTier),
		StructuredOutputMode: strings.TrimSpace(c.StructuredOutputMode), ImageInputMode: strings.TrimSpace(c.ImageInputMode),
		MaxOutputTokens: c.MaxOutputTokens, OutputAllowance: c.OutputAllowance, ImageInputCatalog: c.ImageInputCatalog,
		ToolAdditions:     provider == CredentialOpenAI && c.ResponsesToolAdditions,
		DeferredChatTools: c.DeferredChatTools,
	}
	if binding.ThinkingMode == "" {
		binding.ThinkingMode = llm.ThinkingDefault
	}
	if binding.ThinkingEffort == "" {
		binding.ThinkingEffort = llm.DefaultThinkingEffort
	}
	if binding.StructuredOutputMode == "" {
		binding.StructuredOutputMode = llm.DefaultStructuredOutputMode
	}
	if binding.ImageInputMode == "" {
		binding.ImageInputMode = llm.DefaultImageInputMode
	}
	return binding, nil
}
