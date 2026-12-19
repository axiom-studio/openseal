package connect

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/axiom-studio/openseal/pkg/llm/live"
	"github.com/axiom-studio/openseal/pkg/llm/live/gemini"
	"github.com/axiom-studio/openseal/pkg/llm/live/openai"
)

// LiveModel is a live model as the catalog lists it.
type LiveModel struct {
	// Provider is the catalog vendor: "openai", or "gemini" ("google").
	Provider string
	ID       string
}

// LiveAuth is how to reach the provider. An empty BaseURL is the
// provider's own API.
type LiveAuth struct {
	APIKey  string
	BaseURL string
	// HTTP is used where the provider opens sessions over REST.
	HTTP *http.Client
}

// Live returns the dialer of m's provider.
func Live(m LiveModel, auth LiveAuth) (live.Dialer, error) {
	switch strings.ToLower(strings.TrimSpace(m.Provider)) {
	case "openai":
		return &openai.Dialer{APIKey: auth.APIKey, BaseURL: auth.BaseURL}, nil
	case "gemini", "google":
		return &gemini.Dialer{APIKey: auth.APIKey, BaseURL: auth.BaseURL, HTTP: auth.HTTP}, nil
	}
	return nil, fmt.Errorf("connect: live model %q: provider %q has no live adapter", m.ID, m.Provider)
}
