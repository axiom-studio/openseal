package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// The Decisions API answers questions about an input with probabilities
// instead of generated text: a predicate (is it so?), a choice among given
// values, or a score on given levels. The model gateway serves it at
// <gateway>/decisions in OpenAI's shape for every vendor that has it.
const (
	DecisionPredicate = "predicate"
	DecisionChoice    = "choice"
	DecisionScore     = "score"
)

// MaximumDecisionChoices bounds one choice question's values.
const MaximumDecisionChoices = 255

// DecisionCredential is a grant for the Decisions API a host hands out
// with a model credential (Credential.Decisions): its key and the decision
// model it covers. Its calls go to the same gateway as the credential's.
type DecisionCredential struct {
	APIKey string `json:"apiKey"`
	Model  string `json:"model"`
}

// DecisionRequest asks Questions about Input with Model.
type DecisionRequest struct {
	Model     string             `json:"model"`
	Input     string             `json:"input"`
	Questions []DecisionQuestion `json:"questions"`
}

// DecisionQuestion is one question; Choices are a choice question's values.
type DecisionQuestion struct {
	Type         string                 `json:"type"`
	Name         string                 `json:"name"`
	Instructions string                 `json:"instructions"`
	Choices      []DecisionChoiceOption `json:"choices,omitempty"`
}

// DecisionChoiceOption is a value a choice question may answer, with what
// it means.
type DecisionChoiceOption struct {
	Value       string `json:"value"`
	Description string `json:"description,omitempty"`
}

// DecisionReply answers a DecisionRequest, an answer per question.
type DecisionReply struct {
	Answers []DecisionAnswer `json:"answers"`
	Usage   DecisionUsage    `json:"usage"`
}

// DecisionUsage is a decision's token usage.
type DecisionUsage struct {
	InputTokens  int64 `json:"input_tokens"`
	OutputTokens int64 `json:"output_tokens"`
}

// DecisionAnswer is one answer: a predicate's Probability that it is so, a
// choice's Choice with its Confidence and the probability of each value.
// Type "refusal" is a question the model would not answer.
type DecisionAnswer struct {
	Type          string                `json:"type"`
	Name          string                `json:"name"`
	Probability   float64               `json:"probability"`
	Choice        json.RawMessage       `json:"choice,omitempty"`
	Confidence    *float64              `json:"confidence,omitempty"`
	Probabilities []DecisionProbability `json:"probabilities,omitempty"`
}

// DecisionProbability is the probability of one value of a choice.
type DecisionProbability struct {
	Value       json.RawMessage `json:"value"`
	Probability float64         `json:"probability"`
}

// Answer is the answer to question name, nil when the reply has none.
func (r *DecisionReply) Answer(name string) *DecisionAnswer {
	if r == nil {
		return nil
	}
	for i := range r.Answers {
		if r.Answers[i].Name == name {
			return &r.Answers[i]
		}
	}
	return nil
}

// Chosen is a choice answer's value and confidence: the confidence the
// model gave, else the chosen value's probability. ok is false for a
// refusal or an answer that is no string choice.
func (a *DecisionAnswer) Chosen() (value string, confidence float64, ok bool) {
	if a == nil || a.Type != DecisionChoice || json.Unmarshal(a.Choice, &value) != nil {
		return "", 0, false
	}
	if a.Confidence != nil {
		return value, *a.Confidence, true
	}
	for _, p := range a.Probabilities {
		var v string
		if json.Unmarshal(p.Value, &v) == nil && v == value {
			return value, p.Probability, true
		}
	}
	return value, 0, true
}

// DecisionClient calls the Decisions API.
type DecisionClient struct {
	// HTTP sends the calls; give the one client model steps use, so the
	// connection to the gateway is kept alive for both.
	HTTP *http.Client
	// Grant is the endpoint (the gateway's base URL) and credential of
	// the next call, asked before each so a caller can renew it.
	Grant func(ctx context.Context) (endpoint string, credential DecisionCredential, err error)
}

// maxDecisionReplyBytes bounds a reply: a few hundred answers.
const maxDecisionReplyBytes = 4 << 20

// Decide asks req's questions. Model, when empty, is the grant's.
func (c *DecisionClient) Decide(ctx context.Context, req DecisionRequest) (*DecisionReply, error) {
	if c == nil || c.Grant == nil {
		return nil, errors.New("decision client has no grant")
	}
	if len(req.Questions) == 0 {
		return nil, errors.New("a decision needs a question")
	}
	for _, q := range req.Questions {
		if len(q.Choices) > MaximumDecisionChoices {
			return nil, fmt.Errorf("question %s has %d choices, at most %d", q.Name, len(q.Choices), MaximumDecisionChoices)
		}
	}
	base, credential, err := c.Grant(ctx)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(credential.APIKey) == "" {
		return nil, errors.New("decision credential has no key")
	}
	if req.Model == "" {
		req.Model = credential.Model
	}
	if req.Model == "" || req.Model != credential.Model {
		return nil, fmt.Errorf("decision model %q is not the grant's", req.Model)
	}
	endpoint, err := DecisionEndpoint(base)
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+credential.APIKey)
	client := c.HTTP
	if client == nil {
		client = defaultHTTP
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxDecisionReplyBytes))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("decision call answered %d: %s", resp.StatusCode, strings.TrimSpace(string(raw[:min(len(raw), 300)])))
	}
	var reply DecisionReply
	if err := json.Unmarshal(raw, &reply); err != nil {
		return nil, fmt.Errorf("decision reply could not be read: %w", err)
	}
	return &reply, nil
}

// DecisionEndpoint is the Decisions API's URL under a gateway's base URL,
// or under the URL of one of its model APIs.
func DecisionEndpoint(base string) (string, error) {
	base = strings.TrimSpace(base)
	for _, suffix := range []string{"/messages", "/chat/completions", "/responses"} {
		base = strings.TrimSuffix(strings.TrimRight(base, "/"), suffix)
	}
	return ProviderEndpoint(base, "/decisions")
}
