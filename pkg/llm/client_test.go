package llm

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/axiom-studio/openseal/pkg/models"
)

func TestCredentialBindingPicksTheProviderAPI(t *testing.T) {
	for _, test := range []struct {
		credential Credential
		endpoint   string
		provider   string
		api        models.ModelStepProvider
	}{
		{Credential{Provider: CredentialOpenAI, APIKey: "k", Endpoint: "https://gw.example/llm-gateway/v1", Model: "gpt"}, "https://gw.example/llm-gateway/v1/responses", CredentialOpenAI, models.ModelStepProviderResponses},
		{Credential{Provider: CredentialGenericLLM, Responses: true, APIKey: "k", Endpoint: "https://gw.example/v1/chat/completions", Model: "m"}, "https://gw.example/v1/responses", CredentialOpenAI, models.ModelStepProviderResponses},
		{Credential{Provider: CredentialAnthropic, APIKey: "k", Endpoint: "https://gw.example/v1", Model: "claude"}, "https://gw.example/v1/messages", CredentialAnthropic, models.ModelStepProviderAnthropic},
		{Credential{Provider: "deepseek_api", APIKey: "k", Endpoint: "https://gw.example/v1/", Model: "deepseek"}, "https://gw.example/v1/chat/completions", "deepseek_api", models.ModelStepProviderChat},
	} {
		binding, err := test.credential.Binding()
		if err != nil {
			t.Fatal(err)
		}
		if binding.Endpoint != test.endpoint || binding.Provider != test.provider || ProviderAPI(binding) != test.api {
			t.Errorf("%s: binding = %+v", test.credential.Provider, binding)
		}
		if binding.ThinkingMode != ThinkingDefault || binding.ThinkingEffort != DefaultThinkingEffort || binding.StructuredOutputMode != DefaultStructuredOutputMode || binding.ImageInputMode != DefaultImageInputMode {
			t.Errorf("%s: defaults = %+v", test.credential.Provider, binding)
		}
	}
}

func TestCredentialBindingRefusesAnIncompleteCredential(t *testing.T) {
	for _, credential := range []Credential{
		{Provider: CredentialOpenAI, Endpoint: "https://gw.example/v1", Model: "gpt"},
		{Provider: CredentialOpenAI, APIKey: "k", Endpoint: "https://gw.example/v1"},
		{Provider: CredentialOpenAI, APIKey: "k", Endpoint: "ftp://gw.example/v1", Model: "gpt"},
		{Provider: CredentialOpenAI, APIKey: "k", Endpoint: "https://user:pw@gw.example/v1", Model: "gpt"},
	} {
		if _, err := credential.Binding(); err == nil {
			t.Errorf("%+v: no error", credential)
		}
	}
}

func TestGatewayGrantExpiryReadsTheClaim(t *testing.T) {
	expires := time.Unix(1900000000, 0)
	token := "agw." + strings.Join([]string{"e30", base64.RawURLEncoding.EncodeToString([]byte(`{"exp":1900000000}`)), "sig"}, ".")
	if got, ok := GatewayGrantExpiry(token); !ok || !got.Equal(expires) {
		t.Fatalf("expiry = %v %v", got, ok)
	}
	if _, ok := GatewayGrantExpiry("sk-plain"); ok {
		t.Fatal("a plain key has no expiry")
	}
}

// The client sends a step to the binding's endpoint with its key and
// turns the streamed reply into the step's result.
func TestClientStepSendsToTheBindingEndpoint(t *testing.T) {
	var auth, path string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth, path = r.Header.Get("Authorization"), r.URL.Path
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set(GatewayOutputCapHeader, "512")
		w.Write([]byte("data: " + `{"id":"c","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":"Done."},"finish_reason":"stop"}]}` + "\n\ndata: [DONE]\n\n"))
	}))
	defer server.Close()
	asked := 0
	client := &Client{HTTP: server.Client(), Binding: func(context.Context, models.ModelStepRequest) (Binding, error) {
		asked++
		return Credential{Provider: "deepseek_api", APIKey: "agw.grant", Endpoint: server.URL + "/v1", Model: "m"}.Binding()
	}, Provider: stepProviderFor}
	scope := models.Scope{Kind: "tenant", ID: "7"}
	request := models.ModelStepRequest{
		APIVersion: models.ModelStepAPIVersion, Purpose: models.ModelStepPurposeStep, Scope: scope, RunID: "run-1", StepID: "step-1",
		AgentID: "agent-1", SessionID: "session-1", PromptSessionID: "session-1",
		Entries: []models.SessionEntryView{{ID: "u1", Sequence: 1, Type: models.SessionEntryUser, CreatedAt: time.Now(),
			User: &models.UserEntryView{Content: []models.ContentPart{{Type: models.ContentPartText, Text: "hi"}}}}},
	}
	result, err := client.Step(context.Background(), request, nil)
	if err != nil {
		t.Fatal(err)
	}
	if asked != 1 || auth != "Bearer agw.grant" || path != "/v1/chat/completions" || result.Assistant.Text != "Done." || result.StepID != "step-1" {
		t.Fatalf("asked %d auth %q path %q result %+v", asked, auth, path, result)
	}
}
