package llm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDecisionClientAsksTheGatewayWithTheGrant(t *testing.T) {
	var got DecisionRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/rest/v1/llm-gateway/v1/decisions" || r.Header.Get("Authorization") != "Bearer agw.k" {
			t.Errorf("call to %s with %q", r.URL.Path, r.Header.Get("Authorization"))
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		_, _ = w.Write([]byte(`{"answers":[{"type":"choice","name":"target","choice":"e2","confidence":0.97},` +
			`{"type":"predicate","name":"expect","probability":0.9}],"usage":{"input_tokens":120,"output_tokens":3}}`))
	}))
	defer server.Close()
	client := DecisionClient{Grant: func(context.Context) (string, DecisionCredential, error) {
		return server.URL + "/rest/v1/llm-gateway/v1", DecisionCredential{APIKey: "agw.k", Model: "ollama/clef-2"}, nil
	}}
	reply, err := client.Decide(context.Background(), DecisionRequest{Input: "screen", Questions: []DecisionQuestion{
		{Type: DecisionChoice, Name: "target", Instructions: "which", Choices: []DecisionChoiceOption{{Value: "e1"}, {Value: "e2"}}},
		{Type: DecisionPredicate, Name: "expect", Instructions: "is it so"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if got.Model != "ollama/clef-2" || len(got.Questions) != 2 {
		t.Fatalf("request = %+v", got)
	}
	value, confidence, ok := reply.Answer("target").Chosen()
	if !ok || value != "e2" || confidence != 0.97 || reply.Answer("expect").Probability != 0.9 || reply.Usage.InputTokens != 120 {
		t.Fatalf("reply = %+v", reply)
	}
}

func TestDecisionClientRefusesAnotherModelThanTheGrants(t *testing.T) {
	client := DecisionClient{Grant: func(context.Context) (string, DecisionCredential, error) {
		return "https://gateway.example/v1", DecisionCredential{APIKey: "agw.k", Model: "a"}, nil
	}}
	_, err := client.Decide(context.Background(), DecisionRequest{Model: "b", Input: "x", Questions: []DecisionQuestion{{Type: DecisionPredicate, Name: "p"}}})
	if err == nil || !strings.Contains(err.Error(), "not the grant's") {
		t.Fatalf("err = %v", err)
	}
}

func TestDecisionEndpointUnderAModelAPI(t *testing.T) {
	for _, base := range []string{"https://g.example/v1", "https://g.example/v1/", "https://g.example/v1/chat/completions", "https://g.example/v1/responses"} {
		if got, err := DecisionEndpoint(base); err != nil || got != "https://g.example/v1/decisions" {
			t.Errorf("DecisionEndpoint(%q) = %q, %v", base, got, err)
		}
	}
}
