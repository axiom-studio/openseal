package llm

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"
)

// Credential is a resolved model provider as a host hands it out (the
// model gateway grant a run's steps use): the provider type, the key, the
// endpoint and the model with its settings.
type Credential struct {
	OutputAllowance   *OutputAllowance `json:"outputAllowance,omitempty"`
	ImageInputCatalog bool             `json:"imageInputCatalog,omitempty"`
	// Responses: a generic provider that speaks OpenAI Responses.
	Responses              bool   `json:"responses,omitempty"`
	Provider               string `json:"provider"`
	APIKey                 string `json:"apiKey"`
	Endpoint               string `json:"endpoint,omitempty"`
	Model                  string `json:"model,omitempty"`
	ThinkingMode           string `json:"thinkingMode,omitempty"`
	ThinkingEffort         string `json:"thinkingEffort,omitempty"`
	ServiceTier            string `json:"serviceTier,omitempty"`
	StructuredOutputMode   string `json:"structuredOutputMode,omitempty"`
	ImageInputMode         string `json:"imageInputMode,omitempty"`
	MaxOutputTokens        int64  `json:"maxOutputTokens,omitempty"`
	ResponsesToolAdditions bool   `json:"responsesToolAdditions,omitempty"`
	DeferredChatTools      bool   `json:"deferredChatTools,omitempty"`
}

// Defaults of a credential's settings.
const (
	DefaultThinkingEffort       = "automatic"
	DefaultStructuredOutputMode = "default"
	DefaultImageInputMode       = "disabled"
)

// ProviderEndpoint is the URL of a provider API (suffix "/responses",
// "/messages" or "/chat/completions") under value, a base URL or the URL
// of another of those APIs.
func ProviderEndpoint(value, suffix string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(value))
	if err != nil || parsed == nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", errors.New("hosted turn provider endpoint must be an HTTP(S) base URL without credentials, query, or fragment")
	}
	path := strings.TrimRight(parsed.EscapedPath(), "/")
	if strings.HasSuffix(path, "/chat/completions") {
		path = strings.TrimSuffix(path, "/chat/completions")
	}
	if strings.HasSuffix(path, "/responses") {
		path = strings.TrimSuffix(path, "/responses")
	}
	if !strings.HasSuffix(path, suffix) {
		path += suffix
	}
	if path == "" {
		path = suffix
	}
	parsed.RawPath = ""
	parsed.Path = path
	return parsed.String(), nil
}

// GatewayGrantExpiry reads when a model gateway grant ("agw." token) runs
// out, without verifying it: only the gateway and its issuer hold the key,
// and this only decides when to ask for a new one.
func GatewayGrantExpiry(token string) (time.Time, bool) {
	parts := strings.Split(strings.TrimPrefix(token, "agw."), ".")
	if len(parts) != 3 {
		return time.Time{}, false
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return time.Time{}, false
	}
	var claims struct {
		ExpiresAt int64 `json:"exp"`
	}
	if json.Unmarshal(payload, &claims) != nil || claims.ExpiresAt == 0 {
		return time.Time{}, false
	}
	return time.Unix(claims.ExpiresAt, 0), true
}
