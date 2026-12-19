package connect

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/axiom-studio/openseal/pkg/llm"
	"github.com/axiom-studio/openseal/pkg/models"
)

func TestCredentialBindingPicksTheProviderAPI(t *testing.T) {
	for _, test := range []struct {
		credential llm.Credential
		endpoint   string
		provider   string
		api        models.ModelStepProvider
	}{
		{llm.Credential{Provider: llm.CredentialOpenAI, APIKey: "k", Endpoint: "https://gw.example/llm-gateway/v1", Model: "gpt"}, "https://gw.example/llm-gateway/v1/responses", llm.CredentialOpenAI, models.ModelStepProviderResponses},
		{llm.Credential{Provider: llm.CredentialGenericLLM, Responses: true, APIKey: "k", Endpoint: "https://gw.example/v1/chat/completions", Model: "m"}, "https://gw.example/v1/responses", llm.CredentialOpenAI, models.ModelStepProviderResponses},
		{llm.Credential{Provider: llm.CredentialAnthropic, APIKey: "k", Endpoint: "https://gw.example/v1", Model: "claude"}, "https://gw.example/v1/messages", llm.CredentialAnthropic, models.ModelStepProviderAnthropic},
		{llm.Credential{Provider: "deepseek_api", APIKey: "k", Endpoint: "https://gw.example/v1/", Model: "deepseek"}, "https://gw.example/v1/chat/completions", "deepseek_api", models.ModelStepProviderChat},
	} {
		binding, err := test.credential.Binding()
		if err != nil {
			t.Fatal(err)
		}
		if binding.Endpoint != test.endpoint || binding.Provider != test.provider || ProviderAPI(binding) != test.api {
			t.Errorf("%s: binding = %+v", test.credential.Provider, binding)
		}
		if binding.ThinkingMode != llm.ThinkingDefault || binding.ThinkingEffort != llm.DefaultThinkingEffort || binding.StructuredOutputMode != llm.DefaultStructuredOutputMode || binding.ImageInputMode != llm.DefaultImageInputMode {
			t.Errorf("%s: defaults = %+v", test.credential.Provider, binding)
		}
	}
}

// The client sends a step to the binding's endpoint with its key and
// turns the streamed reply into the step's result.
func TestClientStepSendsToTheBindingEndpoint(t *testing.T) {
	var auth, path string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth, path = r.Header.Get("Authorization"), r.URL.Path
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set(llm.GatewayOutputCapHeader, "512")
		w.Write([]byte("data: " + `{"id":"c","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":"Done."},"finish_reason":"stop"}]}` + "\n\ndata: [DONE]\n\n"))
	}))
	defer server.Close()
	asked := 0
	client := &llm.Client{HTTP: server.Client(), Binding: func(context.Context, models.ModelStepRequest) (llm.Binding, error) {
		asked++
		return llm.Credential{Provider: "deepseek_api", APIKey: "agw.grant", Endpoint: server.URL + "/v1", Model: "m"}.Binding()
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
