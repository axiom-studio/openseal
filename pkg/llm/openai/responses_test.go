package openai

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/axiom-studio/openseal/pkg/llm"
	"github.com/axiom-studio/openseal/pkg/llm/internal/steptest"
	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep"
)

// responsesTestResponse is the terminal response a fake Responses stream
// ends with.
type responsesTestResponse struct {
	status     string // completed (default) | incomplete
	reason     string // incomplete_details.reason
	output     []map[string]any
	usageExtra map[string]any
}

func rsReasoning(id, encrypted string) map[string]any {
	return map[string]any{"type": "reasoning", "id": id, "summary": []any{}, "encrypted_content": encrypted}
}

func rsMessage(id, text string) map[string]any {
	return map[string]any{"type": "message", "id": id, "role": "assistant", "status": "completed",
		"content": []any{map[string]any{"type": "output_text", "text": text, "annotations": []any{}}}}
}

func rsRefusal(id, text string) map[string]any {
	return map[string]any{"type": "message", "id": id, "role": "assistant", "status": "completed",
		"content": []any{map[string]any{"type": "refusal", "refusal": text}}}
}

func rsFunctionCall(id, callID, name, arguments string) map[string]any {
	return map[string]any{"type": "function_call", "id": id, "call_id": callID, "name": name, "arguments": arguments, "status": "completed"}
}

func rsEvent(value map[string]any) string {
	data, _ := json.Marshal(value)
	return "event: " + value["type"].(string) + "\ndata: " + string(data) + "\n\n"
}

// responsesTestStream renders a complete Responses SSE stream: an
// output_item.added per item, its text or argument deltas, then the terminal
// event carrying the whole response.
func responsesTestStream(r responsesTestResponse) string {
	status := r.status
	if status == "" {
		status = "completed"
	}
	var out strings.Builder
	out.WriteString(rsEvent(map[string]any{"type": "response.created", "sequence_number": 0,
		"response": map[string]any{"id": "resp_1", "object": "response", "model": "gpt-test", "status": "in_progress", "output": []any{}}}))
	for index, item := range r.output {
		out.WriteString(rsEvent(map[string]any{"type": "response.output_item.added", "output_index": index, "sequence_number": 1, "item": item}))
		switch item["type"] {
		case "message":
			for _, content := range item["content"].([]any) {
				part := content.(map[string]any)
				if part["type"] == "output_text" {
					out.WriteString(rsEvent(map[string]any{"type": "response.output_text.delta", "output_index": index, "content_index": 0,
						"item_id": item["id"], "sequence_number": 2, "delta": part["text"]}))
				}
			}
		case "function_call":
			out.WriteString(rsEvent(map[string]any{"type": "response.function_call_arguments.delta", "output_index": index,
				"item_id": item["id"], "sequence_number": 2, "delta": item["arguments"]}))
		}
	}
	usage := map[string]any{"input_tokens": 120, "output_tokens": 30, "total_tokens": 150,
		"input_tokens_details": map[string]any{"cached_tokens": 80}, "output_tokens_details": map[string]any{"reasoning_tokens": 12}}
	for key, value := range r.usageExtra {
		usage[key] = value
	}
	response := map[string]any{"id": "resp_1", "object": "response", "model": "gpt-test-2026-01-01", "status": status, "output": r.output, "usage": usage}
	terminal := "response.completed"
	if status == "incomplete" {
		terminal = "response.incomplete"
		response["incomplete_details"] = map[string]any{"reason": r.reason}
	}
	out.WriteString(rsEvent(map[string]any{"type": terminal, "sequence_number": 3, "response": response}))
	return out.String()
}

// fakeResponses answers each Responses request with the next queued stream
// and records the request bodies.
type fakeResponses struct {
	server  *httptest.Server
	path    string
	mu      sync.Mutex
	streams []string
	bodies  [][]byte
}

func newFakeResponses(t *testing.T, path string, streams ...string) *fakeResponses {
	t.Helper()
	fake := &fakeResponses{streams: streams, path: path}
	fake.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		fake.mu.Lock()
		fake.bodies = append(fake.bodies, body)
		var stream string
		if len(fake.streams) > 0 {
			stream, fake.streams = fake.streams[0], fake.streams[1:]
		}
		fake.mu.Unlock()
		if stream == "" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"type":"invalid_request_error","message":"no stream queued"}}`))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(stream))
	}))
	t.Cleanup(fake.server.Close)
	return fake
}

func (f *fakeResponses) binding() llm.Binding {
	return llm.Binding{Endpoint: f.server.URL + f.path, APIKey: "secret", Model: "gpt-test", Provider: "openai_api"}
}

func (f *fakeResponses) client() *http.Client {
	return f.server.Client()
}

type responsesTestRequest struct {
	raw             []byte
	Instructions    string            `json:"instructions"`
	Store           *bool             `json:"store"`
	Include         []string          `json:"include"`
	PromptCacheKey  string            `json:"prompt_cache_key"`
	ToolChoice      any               `json:"tool_choice"`
	ParallelCalls   *bool             `json:"parallel_tool_calls"`
	MaxOutputTokens int64             `json:"max_output_tokens"`
	Tools           []map[string]any  `json:"tools"`
	Input           []json.RawMessage `json:"input"`
}

func (f *fakeResponses) request(t *testing.T, n int) responsesTestRequest {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if n >= len(f.bodies) {
		t.Fatalf("request %d was not sent (%d sent)", n, len(f.bodies))
	}
	var request responsesTestRequest
	if err := json.Unmarshal(f.bodies[n], &request); err != nil {
		t.Fatalf("decode request %d: %v\n%s", n, err, f.bodies[n])
	}
	request.raw = f.bodies[n]
	return request
}

func inputItem(t *testing.T, raw json.RawMessage) map[string]any {
	t.Helper()
	var item map[string]any
	if err := json.Unmarshal(raw, &item); err != nil {
		t.Fatalf("decode input item %s: %v", raw, err)
	}
	return item
}

func inputItemKinds(t *testing.T, items []json.RawMessage) []string {
	t.Helper()
	kinds := make([]string, len(items))
	for i, raw := range items {
		item := inputItem(t, raw)
		// Messages are named by role; other items by type.
		kind, _ := item["type"].(string)
		if role, ok := item["role"].(string); ok && (kind == "" || kind == "message" && role == "user") {
			kind = role
		}
		kinds[i] = kind
	}
	return kinds
}

func rsStepCall(binding llm.Binding, entries []models.SessionEntryView) llm.Call {
	current := llm.NewStepBinding(Responses{}, binding, llm.ModelStepDigest([]byte(steptest.System)), llm.ToolsDigest(steptest.Tools))
	return llm.Call{Binding: binding, System: steptest.System, Tools: steptest.Tools, Entries: entries,
		Cutoff: llm.ReasoningCutoff(entries, current, time.Now(), false), MaxTokens: 2048, CacheKey: "atlas-session-a"}
}

func runResponsesStep(t *testing.T, fake *fakeResponses, call llm.Call) *llm.Outcome {
	t.Helper()
	outcome, err := Responses{}.Call(t.Context(), steptest.ClientCall(call, fake.client()))
	if err != nil {
		t.Fatalf("responses step: %v", err)
	}
	return outcome
}

// twoStepReplay runs a first step that reasons and calls a tool, then a
// second step over the session the kernel would have appended.
func twoStepReplay(t *testing.T, path string) (*fakeResponses, *llm.Outcome) {
	t.Helper()
	first := responsesTestStream(responsesTestResponse{output: []map[string]any{
		rsReasoning("rs_1", "gAAAA-encrypted-1"),
		rsMessage("msg_1", "Checking the order."),
		rsFunctionCall("fc_1", "call_1", "lookup_order", `{"id":"42"}`),
	}})
	second := responsesTestStream(responsesTestResponse{output: []map[string]any{rsMessage("msg_2", "Order 42 shipped.")}})
	fake := newFakeResponses(t, path, first, second)
	user := steptest.UserView("u1", 1, "Where is order 42?")
	outcome := runResponsesStep(t, fake, rsStepCall(fake.binding(), []models.SessionEntryView{user}))
	entries := []models.SessionEntryView{user, steptest.AssistantView("a1", 2, steptest.Stamped(outcome)), steptest.ToolView("t1", 3, "call_1", "lookup_order", "shipped")}
	runResponsesStep(t, fake, rsStepCall(fake.binding(), entries))
	return fake, outcome
}

func TestResponsesStepReplaysEncryptedReasoningItemsVerbatim(t *testing.T) {
	fake, outcome := twoStepReplay(t, "/v1/responses")
	native := outcome.Assistant.Native
	if native == nil || len(native.Responses) != 3 {
		t.Fatalf("native = %#v", native)
	}
	request := fake.request(t, 1)
	if got := strings.Join(inputItemKinds(t, request.Input), ","); got != "user,reasoning,message,function_call,function_call_output" {
		t.Fatalf("input kinds = %s\n%s", got, request.raw)
	}
	for i, raw := range native.Responses {
		if !bytes.Equal(request.Input[1+i], raw) {
			t.Fatalf("item %d replayed as %s, stored %s", i, request.Input[1+i], raw)
		}
	}
	if item := inputItem(t, request.Input[1]); item["encrypted_content"] != "gAAAA-encrypted-1" {
		t.Fatalf("reasoning item = %#v", item)
	}
	output := inputItem(t, request.Input[4])
	if output["call_id"] != "call_1" || output["output"] != "shipped" {
		t.Fatalf("function_call_output = %#v", output)
	}
	// The stored items survive the session round trip byte for byte.
	encoded, _ := json.Marshal(outcome.Assistant)
	var decoded models.AssistantEntry
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	for i := range native.Responses {
		if !bytes.Equal(decoded.Native.Responses[i], native.Responses[i]) {
			t.Fatalf("item %d changed in round trip: %s", i, decoded.Native.Responses[i])
		}
	}
}

func TestResponsesStepNeutralRenderAfterDropHasNoItemIDs(t *testing.T) {
	stored := models.AssistantEntry{Provider: models.ModelStepProviderResponses, Model: "gpt-older", StopReason: models.ModelStopToolCalls,
		Text: "Checking.", ToolCalls: []models.ModelToolCall{{ID: "call_1", Name: "lookup_order", Arguments: json.RawMessage(`{"id":"42"}`)}},
		Native: &models.AssistantNative{Responses: []json.RawMessage{
			json.RawMessage(`{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":"gAAAA"}`),
			json.RawMessage(`{"type":"message","id":"msg_1","role":"assistant","status":"completed","content":[{"type":"output_text","text":"Checking.","annotations":[]}]}`),
			json.RawMessage(`{"type":"function_call","id":"fc_1","call_id":"call_1","name":"lookup_order","arguments":"{\"id\":\"42\"}","status":"completed"}`),
		}}}
	anthropicEntry := models.AssistantEntry{Provider: models.ModelStepProviderAnthropic, Model: "claude-test", StopReason: models.ModelStopToolCalls,
		ToolCalls: []models.ModelToolCall{{ID: "toolu_2", Name: "lookup_order", Arguments: json.RawMessage(`{"id":"43"}`)}},
		Native:    &models.AssistantNative{Anthropic: []json.RawMessage{json.RawMessage(`{"type":"thinking","thinking":"x","signature":"sig"}`)}}}
	entries := []models.SessionEntryView{
		steptest.UserView("u1", 1, "Where is order 42?"),
		steptest.AssistantView("a1", 2, stored),
		steptest.ToolView("t1", 3, "call_1", "lookup_order", "shipped"),
		steptest.AssistantView("a2", 4, anthropicEntry),
		steptest.ToolView("t2", 5, "toolu_2", "lookup_order", "pending"),
	}
	fake := newFakeResponses(t, "/v1/responses")
	call := rsStepCall(fake.binding(), entries)
	if call.Cutoff < 4 {
		t.Fatalf("cutoff = %d, want the model change to drop both entries", call.Cutoff)
	}
	params, _, _, err := Responses{}.Render(call)
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(params)
	var request responsesTestRequest
	if err := json.Unmarshal(encoded, &request); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(inputItemKinds(t, request.Input), ","); got != "user,assistant,function_call,function_call_output,function_call,function_call_output" {
		t.Fatalf("input kinds = %s\n%s", got, encoded)
	}
	for i, raw := range request.Input {
		item := inputItem(t, raw)
		if _, ok := item["id"]; ok {
			t.Fatalf("item %d carries an id: %s", i, raw)
		}
	}
	if strings.Contains(string(encoded), "gAAAA") || strings.Contains(string(encoded), `"sig"`) {
		t.Fatalf("dropped reasoning was rendered: %s", encoded)
	}
	message := inputItem(t, request.Input[1])
	if message["content"] != "Checking." {
		t.Fatalf("assistant message = %#v", message)
	}
	call1 := inputItem(t, request.Input[2])
	if call1["call_id"] != "call_1" || call1["name"] != "lookup_order" || call1["arguments"] != `{"id":"42"}` {
		t.Fatalf("function_call = %#v", call1)
	}
	if call2 := inputItem(t, request.Input[4]); call2["call_id"] != "toolu_2" {
		t.Fatalf("cross-provider function_call = %#v", call2)
	}
}

func TestResponsesStepGatewayKeepsFullReplay(t *testing.T) {
	fake, outcome := twoStepReplay(t, "/llm-gateway/v1/responses")
	if !outcome.Assistant.Gateway {
		t.Fatalf("gateway entry not marked: %#v", outcome.Assistant)
	}
	request := fake.request(t, 1)
	if got := strings.Join(inputItemKinds(t, request.Input), ","); got != "user,reasoning,message,function_call,function_call_output" {
		t.Fatalf("gateway input kinds = %s\n%s", got, request.raw)
	}
	for i, raw := range outcome.Assistant.Native.Responses {
		if !bytes.Equal(request.Input[1+i], raw) {
			t.Fatalf("gateway item %d replayed as %s", i, request.Input[1+i])
		}
	}
	if request.Store == nil || *request.Store || len(request.Include) != 1 || request.Include[0] != "reasoning.encrypted_content" {
		t.Fatalf("store/include = %v %v", request.Store, request.Include)
	}
	if request.Instructions != steptest.System {
		t.Fatalf("gateway instructions changed: %q", request.Instructions)
	}
}

func TestResponsesStepToolImagesFollowOutputsAsUserMessage(t *testing.T) {
	const png = "iVBORw0KGgo="
	assistant := models.AssistantEntry{Provider: models.ModelStepProviderResponses, Model: "gpt-test", StopReason: models.ModelStopToolCalls,
		ToolCalls: []models.ModelToolCall{{ID: "call_1", Name: "browser_screenshot", Arguments: json.RawMessage(`{}`)}, {ID: "call_2", Name: "lookup_order", Arguments: json.RawMessage(`{}`)}}}
	user := steptest.UserView("u1", 1, "look")
	user.User.Author = &models.EntryAuthor{Kind: "person", Label: "Ana"}
	user.User.Content = append(user.User.Content, models.ContentPart{Type: models.ContentPartImage, MediaType: "image/png", DataBase64: png, Detail: "high"})
	shot := steptest.ToolView("t1", 3, "call_1", "browser_screenshot", "page captured")
	shot.Tool.Result.Content = append(shot.Tool.Result.Content, models.ContentPart{Type: models.ContentPartImage, MediaType: "image/png", DataBase64: png})
	entries := []models.SessionEntryView{user, steptest.AssistantView("a1", 2, assistant), shot,
		steptest.ToolView("t2", 4, "call_2", "lookup_order", "shipped"), steptest.NoteView("n1", 5, "Budget is low.")}

	fake := newFakeResponses(t, "/v1/responses")
	params, images, imageBytes, err := Responses{}.Render(rsStepCall(fake.binding(), entries))
	if err != nil || images != 2 || imageBytes != 2*len(png) {
		t.Fatalf("render images=%d bytes=%d err=%v", images, imageBytes, err)
	}
	encoded, _ := json.Marshal(params)
	var request responsesTestRequest
	_ = json.Unmarshal(encoded, &request)
	if got := strings.Join(inputItemKinds(t, request.Input), ","); got != "user,function_call,function_call,function_call_output,function_call_output,user,user" {
		t.Fatalf("input kinds = %s\n%s", got, encoded)
	}
	first := inputItem(t, request.Input[0])["content"].([]any)
	if len(first) != 3 || first[0].(map[string]any)["text"] != "[Ana]\n" || first[2].(map[string]any)["type"] != "input_image" ||
		first[2].(map[string]any)["detail"] != "high" || first[2].(map[string]any)["image_url"] != "data:image/png;base64,"+png {
		t.Fatalf("user content = %#v", first)
	}
	if output := inputItem(t, request.Input[3]); output["output"] != "page captured" {
		t.Fatalf("screenshot output = %#v", output)
	}
	images5 := inputItem(t, request.Input[5])["content"].([]any)
	if len(images5) != 2 || images5[0].(map[string]any)["text"] != "Images from browser_screenshot:" || images5[1].(map[string]any)["type"] != "input_image" {
		t.Fatalf("tool image message = %#v", images5)
	}
	if note := inputItem(t, request.Input[6]); note["content"] != "[Host note] Budget is low." {
		t.Fatalf("note = %#v", note)
	}

	omitted := rsStepCall(fake.binding(), entries)
	omitted.OmitImages = true
	params, images, _, err = Responses{}.Render(omitted)
	encoded, _ = json.Marshal(params)
	if err != nil || images != 0 || strings.Contains(string(encoded), "input_image") || strings.Contains(string(encoded), "Images from") ||
		strings.Count(string(encoded), llm.ImageOmittedText) != 2 {
		t.Fatalf("omitted images render = %s err=%v", encoded, err)
	}

	bad := rsStepCall(fake.binding(), []models.SessionEntryView{{ID: "u1", Sequence: 1, Type: models.SessionEntryUser,
		User: &models.UserEntryView{Content: []models.ContentPart{{Type: models.ContentPartImage, MediaType: "image/gif", DataBase64: png}}}}})
	var failure *modelstep.TurnHostFailure
	if _, _, _, err := (Responses{}).Render(bad); !errors.As(err, &failure) || failure.Code != "invalid_image_input" {
		t.Fatalf("unsupported image media = %v", err)
	}
}

func TestResponsesStepPromptCacheKeyPerSession(t *testing.T) {
	stream := func() string {
		return responsesTestStream(responsesTestResponse{output: []map[string]any{rsMessage("msg_1", "Hello.")}})
	}
	fake := newFakeResponses(t, "/v1/responses", stream(), stream())
	entries := []models.SessionEntryView{steptest.UserView("u1", 1, "hi")}
	a := rsStepCall(fake.binding(), entries)
	b := rsStepCall(fake.binding(), entries)
	b.CacheKey = "atlas-session-b"
	runResponsesStep(t, fake, a)
	runResponsesStep(t, fake, b)
	first, second := fake.request(t, 0), fake.request(t, 1)
	if first.PromptCacheKey != "atlas-session-a" || second.PromptCacheKey != "atlas-session-b" {
		t.Fatalf("prompt_cache_key = %q, %q", first.PromptCacheKey, second.PromptCacheKey)
	}
	// The rest of the prefix is identical, so only the key separates the
	// sessions' caches.
	if first.Instructions != second.Instructions || len(first.Tools) != len(second.Tools) {
		t.Fatalf("prefix differs between sessions")
	}
	if first.ParallelCalls != nil || first.ToolChoice != nil || first.MaxOutputTokens != 2048 {
		t.Fatalf("parallel=%v toolChoice=%v max=%d", first.ParallelCalls, first.ToolChoice, first.MaxOutputTokens)
	}
	if len(first.Tools) != len(steptest.Tools) || first.Tools[1]["name"] != "lookup_order" || first.Tools[1]["strict"] != false {
		t.Fatalf("tools = %#v", first.Tools)
	}
}

func TestResponsesStepSummaryToolChoiceNoneSameTools(t *testing.T) {
	fake := newFakeResponses(t, "/v1/responses", responsesTestStream(responsesTestResponse{output: []map[string]any{rsMessage("msg_1", "Summary.")}}))
	call := rsStepCall(fake.binding(), []models.SessionEntryView{steptest.UserView("u1", 1, "hi")})
	call.ToolChoiceNone = true
	call.SummaryText = "Summarize the conversation."
	outcome := runResponsesStep(t, fake, call)
	request := fake.request(t, 0)
	if request.ToolChoice != "none" || len(request.Tools) != len(steptest.Tools) {
		t.Fatalf("tool_choice=%v tools=%d", request.ToolChoice, len(request.Tools))
	}
	if last := inputItem(t, request.Input[len(request.Input)-1]); last["role"] != "user" || last["content"] != "Summarize the conversation." {
		t.Fatalf("last item = %#v", last)
	}
	if outcome.Assistant.Text != "Summary." || outcome.Assistant.StopReason != models.ModelStopEnd {
		t.Fatalf("summary outcome = %#v", outcome.Assistant)
	}
}

func TestResponsesStepOutcomeNarrationStopAndUsage(t *testing.T) {
	stream := responsesTestStream(responsesTestResponse{usageExtra: map[string]any{"cost": 0.25}, output: []map[string]any{
		rsReasoning("rs_1", "gAAAA"),
		rsMessage("msg_1", " Let me check. "),
		rsFunctionCall("fc_1", "call_1", "lookup_order", `{"id":"42"}`),
		rsMessage("msg_2", "after"),
	}})
	fake := newFakeResponses(t, "/v1/responses", stream)
	outcome := runResponsesStep(t, fake, rsStepCall(fake.binding(), []models.SessionEntryView{steptest.UserView("u1", 1, "hi")}))
	a := outcome.Assistant
	if a.Provider != models.ModelStepProviderResponses || a.Model != "gpt-test" || a.StopReason != models.ModelStopToolCalls || a.Gateway {
		t.Fatalf("assistant = %#v", a)
	}
	if outcome.Narration != "Let me check." || a.Text != "Let me check. after" {
		t.Fatalf("narration=%q text=%q", outcome.Narration, a.Text)
	}
	if len(a.ToolCalls) != 1 || a.ToolCalls[0].ID != "call_1" || string(a.ToolCalls[0].Arguments) != `{"id":"42"}` {
		t.Fatalf("tool calls = %#v", a.ToolCalls)
	}
	u := outcome.Usage
	if u.InputTokens != 120 || u.OutputTokens != 30 || u.ReasoningTokens != 12 || u.CacheReadTokens != 80 || u.Cost != 0.25 || a.Usage != u {
		t.Fatalf("usage = %#v", u)
	}

	cases := []struct {
		name     string
		response responsesTestResponse
		stop     models.ModelStopReason
		trunc    bool
	}{
		{"max_output_tokens", responsesTestResponse{status: "incomplete", reason: "max_output_tokens", output: []map[string]any{rsMessage("m", "partial")}}, models.ModelStopMaxTokens, true},
		{"content_filter", responsesTestResponse{status: "incomplete", reason: "content_filter"}, models.ModelStopRefusal, false},
		{"refusal part", responsesTestResponse{output: []map[string]any{rsRefusal("m", "I can't help with that.")}}, models.ModelStopRefusal, false},
		{"end", responsesTestResponse{output: []map[string]any{rsMessage("m", "Done.")}}, models.ModelStopEnd, false},
	}
	for _, tc := range cases {
		fake := newFakeResponses(t, "/v1/responses", responsesTestStream(tc.response))
		outcome, err := Responses{}.Call(t.Context(), steptest.ClientCall(rsStepCall(fake.binding(), []models.SessionEntryView{steptest.UserView("u1", 1, "hi")}), fake.client()))
		if err != nil || outcome.Assistant.StopReason != tc.stop || outcome.Truncated != tc.trunc {
			t.Fatalf("%s: outcome=%#v err=%v", tc.name, outcome, err)
		}
	}
}

func TestResponsesStepEmptyAndIncompleteStream(t *testing.T) {
	var failure *modelstep.TurnHostFailure
	fake := newFakeResponses(t, "/v1/responses", responsesTestStream(responsesTestResponse{output: []map[string]any{rsReasoning("rs_1", "gAAAA")}}))
	empty, err := Responses{}.Call(t.Context(), steptest.ClientCall(rsStepCall(fake.binding(), []models.SessionEntryView{steptest.UserView("u1", 1, "hi")}), fake.client()))
	if err != nil || empty.Assistant.StopReason != models.ModelStopEnd || empty.Assistant.Text != "" {
		t.Fatalf("empty reply = %#v, %v", empty, err)
	}

	full := responsesTestStream(responsesTestResponse{output: []map[string]any{rsMessage("m", "Hello there.")}})
	partial := full[:strings.Index(full, "event: response.completed")]
	fake = newFakeResponses(t, "/v1/responses", partial)
	_, err = Responses{}.Call(t.Context(), steptest.ClientCall(rsStepCall(fake.binding(), []models.SessionEntryView{steptest.UserView("u1", 1, "hi")}), fake.client()))
	if !errors.As(err, &failure) || failure.Code != llm.FailureStreamIncomplete {
		t.Fatalf("incomplete stream = %v", err)
	}

	failed := rsEvent(map[string]any{"type": "response.failed", "sequence_number": 1, "response": map[string]any{"id": "resp_1", "object": "response", "status": "failed",
		"output": []any{}, "error": map[string]any{"code": "server_error", "message": "boom"}}})
	fake = newFakeResponses(t, "/v1/responses", failed)
	_, err = Responses{}.Call(t.Context(), steptest.ClientCall(rsStepCall(fake.binding(), []models.SessionEntryView{steptest.UserView("u1", 1, "hi")}), fake.client()))
	if !errors.As(err, &failure) || failure.Code != "provider_response_failed" || !failure.Retryable {
		t.Fatalf("failed response = %v", err)
	}
}

// With tool additions, a surfaced tool is declared by an additional_tools
// item right after the surfacing output and its images, and the top-level
// tools are only the tools callable from the start.
func TestResponsesAdditionalToolsAtSurface(t *testing.T) {
	tools := append([]models.ModelStepTool(nil), steptest.Tools...)
	tools[2].Surface = "t1"
	image := models.ContentPart{Type: models.ContentPartImage, MediaType: "image/png", DataBase64: "iVBORw0KGgo="}
	load := steptest.ToolView("t1", 3, "call_1", "load_capabilities", "Loaded.")
	load.Tool.Result.Content = append(load.Tool.Result.Content, image)
	load.Surfaces = []string{"loaded_tool"}
	calls := models.AssistantEntry{Provider: models.ModelStepProviderResponses, Model: "gpt-test", StopReason: models.ModelStopToolCalls,
		ToolCalls: []models.ModelToolCall{{ID: "call_1", Name: "load_capabilities", Arguments: json.RawMessage(`{}`)}, {ID: "call_2", Name: "lookup_order", Arguments: json.RawMessage(`{}`)}}}
	entries := []models.SessionEntryView{steptest.UserView("u1", 1, "go"), steptest.AssistantView("a1", 2, calls), load,
		steptest.ToolView("t2", 4, "call_2", "lookup_order", "found"), steptest.UserView("u2", 5, "next")}
	render := func(additions bool) map[string]any {
		t.Helper()
		params, _, _, err := renderResponsesStep(llm.Call{Binding: llm.Binding{Model: "gpt-test", ToolAdditions: additions}, System: steptest.System, Tools: tools, Entries: entries})
		if err != nil {
			t.Fatal(err)
		}
		body, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		var decoded map[string]any
		if err := json.Unmarshal(body, &decoded); err != nil {
			t.Fatal(err)
		}
		return decoded
	}
	kinds := func(body map[string]any) []string {
		var out []string
		for _, item := range bodyList(body["input"]) {
			kind := bodyString(item, "type")
			if kind == "" || kind == "message" {
				kind = bodyString(item, "role")
			}
			out = append(out, kind)
		}
		return out
	}

	with := render(true)
	if got := bodyList(with["tools"]); len(got) != 2 || bodyString(got[1], "name") != "lookup_order" {
		t.Fatalf("top-level tools = %v", got)
	}
	// The addition follows both outputs and the image message of the turn.
	if got, want := kinds(with), []string{"user", "function_call", "function_call", "function_call_output", "function_call_output", "user", "additional_tools", "user"}; !slices.Equal(got, want) {
		t.Fatalf("input kinds = %v, want %v", got, want)
	}
	addition, err := json.Marshal(bodyList(with["input"])[6])
	if err != nil {
		t.Fatal(err)
	}
	const golden = `{"role":"developer","tools":[{"description":"Loaded later","name":"loaded_tool","parameters":{"type":"object"},"strict":false,"type":"function"}],"type":"additional_tools"}`
	if string(addition) != golden {
		t.Fatalf("additional_tools item =\n%s\nwant\n%s", addition, golden)
	}

	without := render(false)
	if got := bodyList(without["tools"]); len(got) != 3 || bodyString(got[2], "name") != "loaded_tool" {
		t.Fatalf("grow-only tools = %v", got)
	}
	if slices.Contains(kinds(without), "additional_tools") {
		t.Fatalf("grow-only input declares an addition: %v", kinds(without))
	}
}

func TestResponsesStepPreviewsReasoningNarrationAndCalls(t *testing.T) {
	fake := newFakeResponses(t, "/v1/responses", responsesTestStream(responsesTestResponse{output: []map[string]any{
		rsReasoning("rs_1", "enc"), rsMessage("msg_1", "Checking the order."), rsFunctionCall("fc_1", "call_1", "lookup_order", `{"id":"7"}`),
	}}))
	preview := &steptest.Preview{}
	call := rsStepCall(fake.binding(), []models.SessionEntryView{steptest.UserView("u1", 1, "go")})
	call.Preview = preview
	if _, err := (Responses{}).Call(t.Context(), steptest.ClientCall(call, fake.client())); err != nil {
		t.Fatal(err)
	}
	if preview.Phases() != "thinking,text,tools" || preview.Last("text") != "text:Checking the order." || preview.Last("tools") != `tools:lookup_order({"id":"7"})` {
		t.Fatalf("preview events = %q", preview.Events)
	}
}

// Through the gateway, Responses reasoning is replayed for 23 hours and at
// most 128 encrypted items at a time; older steps' reasoning may be left out.
func TestResponsesStepReplayRules(t *testing.T) {
	want := llm.ReplayRules{GatewayTTL: 23 * time.Hour, GatewayEncryptedCap: 128, DropsOlderReasoning: true}
	if got := (Responses{}).Replay(); got != want {
		t.Fatalf("replay rules = %+v, want %+v", got, want)
	}
}

func TestResponsesStreamFailureSeparatesRejectionsFromFailedResponses(t *testing.T) {
	for _, test := range []struct {
		code      string
		wantCode  string
		retryable bool
	}{
		{"modality_contract_violation", "provider_request_rejected", false},
		{"invalid_prompt", "provider_request_rejected", false},
		{"image_too_large", "provider_request_rejected", false},
		{"server_error", "provider_response_failed", true},
		{"rate_limit_exceeded", "provider_response_failed", true},
		{"provider_response_failed", "provider_response_failed", true},
		{"", "provider_response_failed", true},
	} {
		var failure *modelstep.TurnHostFailure
		if err := hostedResponsesStreamFailure(test.code); !errors.As(err, &failure) || failure.Code != test.wantCode || failure.Retryable != test.retryable {
			t.Fatalf("code=%s failure=%+v", test.code, failure)
		}
	}
}

// A function call is previewed Complete only once Responses says its
// arguments are final (function_call_arguments.done, or output_item.done
// when that comes first), not when its arguments merely parse.
func TestResponsesStepPreviewMarksCallsCompleteOnDone(t *testing.T) {
	added := func(index int, callID string) string {
		return rsEvent(map[string]any{"type": "response.output_item.added", "output_index": index, "sequence_number": 1,
			"item": map[string]any{"type": "function_call", "id": "fc_" + callID, "call_id": callID, "name": "lookup_order", "arguments": "", "status": "in_progress"}})
	}
	delta := func(index int, piece string) string {
		return rsEvent(map[string]any{"type": "response.function_call_arguments.delta", "output_index": index, "item_id": "fc", "sequence_number": 2, "delta": piece})
	}
	output := []map[string]any{rsFunctionCall("fc_call_1", "call_1", "lookup_order", `{"id":"7"}`), rsFunctionCall("fc_call_2", "call_2", "lookup_order", `{"id":"8"}`)}
	stream := rsEvent(map[string]any{"type": "response.created", "sequence_number": 0,
		"response": map[string]any{"id": "resp_1", "object": "response", "model": "gpt-test", "status": "in_progress", "output": []any{}}}) +
		added(0, "call_1") + delta(0, `{}`) +
		rsEvent(map[string]any{"type": "response.function_call_arguments.done", "output_index": 0, "item_id": "fc_call_1", "sequence_number": 3, "arguments": `{"id":"7"}`}) +
		rsEvent(map[string]any{"type": "response.output_item.done", "output_index": 0, "sequence_number": 4, "item": output[0]}) +
		added(1, "call_2") + delta(1, `{"id":`) + delta(1, `"8"}`) +
		rsEvent(map[string]any{"type": "response.output_item.done", "output_index": 1, "sequence_number": 5, "item": output[1]}) +
		rsEvent(map[string]any{"type": "response.completed", "sequence_number": 6, "response": map[string]any{"id": "resp_1", "object": "response",
			"model": "gpt-test", "status": "completed", "output": output, "usage": map[string]any{"input_tokens": 1, "output_tokens": 1, "total_tokens": 2}}})
	fake := newFakeResponses(t, "/v1/responses", stream)
	preview := &steptest.Preview{}
	call := rsStepCall(fake.binding(), []models.SessionEntryView{steptest.UserView("u1", 1, "go")})
	call.Preview = preview
	if _, err := (Responses{}).Call(t.Context(), steptest.ClientCall(call, fake.client())); err != nil {
		t.Fatal(err)
	}
	want := []string{
		`lookup_order()`,
		`lookup_order({})`,
		`lookup_order({"id":"7"})!`,
		`lookup_order({"id":"7"})!,lookup_order()`,
		`lookup_order({"id":"7"})!,lookup_order({"id":)`,
		`lookup_order({"id":"7"})!,lookup_order({"id":"8"})`,
		`lookup_order({"id":"7"})!,lookup_order({"id":"8"})!`,
	}
	if !slices.Equal(preview.Complete, want) {
		t.Fatalf("previewed calls =\n%q\nwant\n%q", preview.Complete, want)
	}
}
