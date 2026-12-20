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
		{llm.Credential{Provider: CredentialOpenAI, APIKey: "k", Endpoint: "https://gw.example/llm-gateway/v1", Model: "gpt"}, "https://gw.example/llm-gateway/v1/responses", CredentialOpenAI, models.ModelStepProviderResponses},
		{llm.Credential{Provider: CredentialGenericLLM, Responses: true, APIKey: "k", Endpoint: "https://gw.example/v1/chat/completions", Model: "m"}, "https://gw.example/v1/responses", CredentialOpenAI, models.ModelStepProviderResponses},
		{llm.Credential{Provider: CredentialAnthropic, APIKey: "k", Endpoint: "https://gw.example/v1", Model: "claude"}, "https://gw.example/v1/messages", CredentialAnthropic, models.ModelStepProviderAnthropic},
		{llm.Credential{Provider: "deepseek_api", APIKey: "k", Endpoint: "https://gw.example/v1/", Model: "deepseek"}, "https://gw.example/v1/chat/completions", "deepseek_api", models.ModelStepProviderChat},
	} {
		binding, err := Binding(test.credential)
		if err != nil {
			t.Fatal(err)
		}
		if binding.Endpoint != test.endpoint || binding.Provider != test.provider || Step(binding).API() != test.api {
			t.Errorf("%s: binding = %+v", test.credential.Provider, binding)
		}
		if binding.ThinkingMode != llm.ThinkingDefault || binding.ThinkingEffort != llm.DefaultThinkingEffort || binding.StructuredOutputMode != llm.DefaultStructuredOutputMode || binding.ImageInputMode != llm.DefaultImageInputMode {
			t.Errorf("%s: defaults = %+v", test.credential.Provider, binding)
		}
	}
}

func TestCredentialBindingRefusesAnIncompleteCredential(t *testing.T) {
	for _, credential := range []llm.Credential{
		{Provider: CredentialOpenAI, Endpoint: "https://gw.example/v1", Model: "gpt"},
		{Provider: CredentialOpenAI, APIKey: "k", Endpoint: "https://gw.example/v1"},
		{Provider: CredentialOpenAI, APIKey: "k", Endpoint: "ftp://gw.example/v1", Model: "gpt"},
		{Provider: CredentialOpenAI, APIKey: "k", Endpoint: "https://user:pw@gw.example/v1", Model: "gpt"},
	} {
		if _, err := Binding(credential); err == nil {
			t.Errorf("%+v: no error", credential)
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
	client := Client(server.Client(), func(context.Context, models.ModelStepRequest) (llm.Binding, error) {
		asked++
		return Binding(llm.Credential{Provider: "deepseek_api", APIKey: "agw.grant", Endpoint: server.URL + "/v1", Model: "m"})
	})
	scope := models.Scope{Kind: "tenant", ID: "7"}
	request := models.ModelStepRequest{
		APIVersion: models.ModelStepAPIVersion, Purpose: models.ModelStepPurposeStep, Scope: scope, RunID: "run-1", StepID: "step-1",
		AgentID: "agent-1", SessionID: "session-1", PromptSessionID: "session-1",
		Entries: []models.SessionEntryView{{ID: "u1", Sequence: 1, Type: models.SessionEntryUser, CreatedAt: time.Now(),
			User: &models.UserEntryView{Content: []models.ContentPart{{Type: models.ContentPartText, Text: "hi"}}}}},
	}
	preview := &answeringPreview{}
	result, err := client.Step(context.Background(), request, preview)
	if err != nil {
		t.Fatal(err)
	}
	if asked != 1 || auth != "Bearer agw.grant" || path != "/v1/chat/completions" || result.Assistant.Text != "Done." || result.StepID != "step-1" {
		t.Fatalf("asked %d auth %q path %q result %+v", asked, auth, path, result)
	}
	// A preview that records calls by their model is told it first.
	if preview.api != models.ModelStepProviderChat || preview.model != "m" {
		t.Fatalf("preview told %q %q; want the chat API and model m", preview.api, preview.model)
	}
}

type answeringPreview struct {
	api   models.ModelStepProvider
	model string
}

func (p *answeringPreview) Answering(api models.ModelStepProvider, model string) {
	p.api, p.model = api, model
}
func (*answeringPreview) Thinking(context.Context)           {}
func (*answeringPreview) Text(context.Context, string) error { return nil }
func (*answeringPreview) ToolCalls(context.Context, []models.ModelToolCall) error {
	return nil
}
func (*answeringPreview) Restart(context.Context) error { return nil }
