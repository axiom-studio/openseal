package openai

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/axiom-studio/openseal/pkg/llm"
	"github.com/axiom-studio/openseal/pkg/llm/internal/steptest"
	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep"
)

// chatTestChunk renders one Chat Completions SSE chunk with a single choice.
func chatTestChunk(delta map[string]any, finish string) string {
	choice := map[string]any{"index": 0, "delta": delta}
	if finish != "" {
		choice["finish_reason"] = finish
	}
	data, _ := json.Marshal(map[string]any{"id": "chatcmpl-1", "object": "chat.completion.chunk", "created": 1, "model": "deepseek-test", "choices": []any{choice}})
	return "data: " + string(data) + "\n\n"
}

// chatTestUsage renders the final usage chunk.
func chatTestUsage() string {
	data, _ := json.Marshal(map[string]any{"id": "chatcmpl-1", "object": "chat.completion.chunk", "created": 1, "model": "deepseek-test", "choices": []any{},
		"usage": map[string]any{"prompt_tokens": 120, "completion_tokens": 30, "total_tokens": 150, "prompt_cache_hit_tokens": 80, "cost": 0.25,
			"completion_tokens_details": map[string]any{"reasoning_tokens": 12}}})
	return "data: " + string(data) + "\n\n"
}

func chatTestDone(chunks ...string) string {
	return strings.Join(chunks, "") + chatTestUsage() + "data: [DONE]\n\n"
}

// chatTestToolCallDelta is one streamed tool call fragment.
func chatTestToolCallDelta(index int, id, name, arguments string) map[string]any {
	call := map[string]any{"index": index, "function": map[string]any{"arguments": arguments}}
	if id != "" {
		call["id"] = id
		call["type"] = "function"
		call["function"].(map[string]any)["name"] = name
	}
	return map[string]any{"tool_calls": []any{call}}
}

// fakeChat answers each Chat Completions request with the next queued stream
// and records the request bodies.
type fakeChat struct {
	server  *httptest.Server
	mu      sync.Mutex
	streams []string
	bodies  [][]byte
}

func newFakeChat(t *testing.T, streams ...string) *fakeChat {
	t.Helper()
	fake := &fakeChat{streams: streams}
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
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":{"message":"no stream queued"}}`))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(stream))
	}))
	t.Cleanup(fake.server.Close)
	return fake
}

func (f *fakeChat) binding() llm.Binding {
	return llm.Binding{Endpoint: f.server.URL + "/chat/completions", APIKey: "secret", Model: "deepseek-test", Provider: "deepseek_api"}
}

func (f *fakeChat) client() *http.Client {
	return f.server.Client()
}

type chatTestRequest struct {
	raw               map[string]any
	Messages          []map[string]any `json:"messages"`
	Tools             []map[string]any `json:"tools"`
	ToolChoice        any              `json:"tool_choice"`
	PromptCacheKey    string           `json:"prompt_cache_key"`
	MaxTokens         int64            `json:"max_tokens"`
	ParallelToolCalls *bool            `json:"parallel_tool_calls"`
	ResponseFormat    any              `json:"response_format"`
	StreamOptions     map[string]any   `json:"stream_options"`
}

func (f *fakeChat) request(t *testing.T, n int) chatTestRequest {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if n >= len(f.bodies) {
		t.Fatalf("request %d was not sent (%d sent)", n, len(f.bodies))
	}
	var request chatTestRequest
	if err := json.Unmarshal(f.bodies[n], &request); err != nil {
		t.Fatalf("decode request %d: %v\n%s", n, err, f.bodies[n])
	}
	_ = json.Unmarshal(f.bodies[n], &request.raw)
	return request
}

func chatStepTestCall(binding llm.Binding, entries []models.SessionEntryView) llm.Call {
	current := llm.NewStepBinding(Chat{}, binding, llm.ModelStepDigest([]byte(steptest.System)), llm.ToolsDigest(steptest.Tools))
	return llm.Call{Binding: binding, System: steptest.System, Tools: steptest.Tools, Entries: entries,
		Cutoff: llm.ReasoningCutoff(entries, current, time.Now(), false), MaxTokens: 2048, CacheKey: "atlas-session"}
}

func runChatStep(t *testing.T, fake *fakeChat, call llm.Call) *llm.Outcome {
	t.Helper()
	outcome, err := Chat{}.Call(t.Context(), steptest.ClientCall(call, fake.client()))
	if err != nil {
		t.Fatalf("chat step: %v", err)
	}
	return outcome
}

// chatReasoningToolStream is a DeepSeek-style step: reasoning_content deltas,
// a short narration, then one tool call.
func chatReasoningToolStream(field string) string {
	return chatTestDone(
		chatTestChunk(map[string]any{"role": "assistant", field: "The user wants "}, ""),
		chatTestChunk(map[string]any{field: "order 7."}, ""),
		chatTestChunk(map[string]any{"content": "Checking the order."}, ""),
		chatTestChunk(chatTestToolCallDelta(0, "call_1", "lookup_order", `{"id":`), ""),
		chatTestChunk(chatTestToolCallDelta(0, "", "", `"7"}`), ""),
		chatTestChunk(map[string]any{}, "tool_calls"),
	)
}

func TestChatStepCapturesDeepSeekReasoningContentFromDeltas(t *testing.T) {
	fake := newFakeChat(t, chatReasoningToolStream("reasoning_content"))
	outcome := runChatStep(t, fake, chatStepTestCall(fake.binding(), []models.SessionEntryView{steptest.UserView("u1", 1, "where is order 7?")}))
	assistant := outcome.Assistant
	if assistant.Native == nil || assistant.Native.ChatReasoningField != "reasoning_content" || assistant.Native.ChatReasoning != "The user wants order 7." {
		t.Fatalf("native = %#v", assistant.Native)
	}
	if assistant.StopReason != models.ModelStopToolCalls || len(assistant.ToolCalls) != 1 ||
		assistant.ToolCalls[0].ID != "call_1" || assistant.ToolCalls[0].Name != "lookup_order" || string(assistant.ToolCalls[0].Arguments) != `{"id":"7"}` {
		t.Fatalf("assistant = %#v", assistant)
	}
	if assistant.Text != "Checking the order." || outcome.Narration != "Checking the order." {
		t.Fatalf("text = %q narration = %q", assistant.Text, outcome.Narration)
	}
	if assistant.Provider != models.ModelStepProviderChat || assistant.Model != "deepseek-test" || assistant.Gateway {
		t.Fatalf("identity = %#v", assistant)
	}
	usage := assistant.Usage
	if usage.InputTokens != 120 || usage.OutputTokens != 30 || usage.ReasoningTokens != 12 || usage.CacheReadTokens != 80 || usage.Cost != 0.25 {
		t.Fatalf("usage = %#v", usage)
	}
	request := fake.request(t, 0)
	if request.PromptCacheKey != "atlas-session" || request.MaxTokens != 2048 || request.StreamOptions["include_usage"] != true {
		t.Fatalf("request = %#v", request.raw)
	}
	if request.ResponseFormat != nil {
		t.Fatalf("response_format = %#v", request.ResponseFormat)
	}
	if len(request.Tools) != len(steptest.Tools) || request.Messages[0]["role"] != "system" || request.Messages[0]["content"] != steptest.System {
		t.Fatalf("tools/system = %#v %#v", request.Tools, request.Messages[0])
	}
}

func TestChatStepReplaysReasoningContentWithinExchange(t *testing.T) {
	fake := newFakeChat(t, chatReasoningToolStream("reasoning_content"),
		chatTestDone(chatTestChunk(map[string]any{"content": "Order 7 shipped."}, "stop")))
	user := steptest.UserView("u1", 1, "where is order 7?")
	first := runChatStep(t, fake, chatStepTestCall(fake.binding(), []models.SessionEntryView{user}))
	entries := []models.SessionEntryView{user, steptest.AssistantView("a1", 2, steptest.Stamped(first)), steptest.ToolView("t1", 3, "call_1", "lookup_order", "shipped")}
	second := runChatStep(t, fake, chatStepTestCall(fake.binding(), entries))
	if second.Assistant.StopReason != models.ModelStopEnd || second.Assistant.Native != nil || second.Narration != "" {
		t.Fatalf("second = %#v", second)
	}
	messages := fake.request(t, 1).Messages
	if len(messages) != 4 {
		t.Fatalf("messages = %#v", messages)
	}
	assistant := messages[2]
	if assistant["role"] != "assistant" || assistant["reasoning_content"] != "The user wants order 7." || assistant["content"] != "Checking the order." {
		t.Fatalf("assistant message = %#v", assistant)
	}
	calls, _ := assistant["tool_calls"].([]any)
	call, _ := calls[0].(map[string]any)
	function, _ := call["function"].(map[string]any)
	if len(calls) != 1 || call["id"] != "call_1" || function["name"] != "lookup_order" || function["arguments"] != `{"id":"7"}` {
		t.Fatalf("tool calls = %#v", calls)
	}
	if tool := messages[3]; tool["role"] != "tool" || tool["tool_call_id"] != "call_1" || tool["content"] != "shipped" {
		t.Fatalf("tool message = %#v", tool)
	}
}

func TestChatStepDropsReasoningContentBeforeLastUser(t *testing.T) {
	fake := newFakeChat(t, chatTestDone(chatTestChunk(map[string]any{"content": "Anything else?"}, "stop")))
	earlier := models.AssistantEntry{Provider: models.ModelStepProviderChat, Model: "deepseek-test", Text: "Order 7 shipped.", StopReason: models.ModelStopEnd,
		Native: &models.AssistantNative{ChatReasoningField: "reasoning_content", ChatReasoning: "old exchange"}}
	current := models.AssistantEntry{Provider: models.ModelStepProviderChat, Model: "deepseek-test", StopReason: models.ModelStopToolCalls,
		ToolCalls: []models.ModelToolCall{{ID: "call_2", Name: "lookup_order", Arguments: json.RawMessage(`{"id":"8"}`)}},
		Native:    &models.AssistantNative{ChatReasoningField: "reasoning_content", ChatReasoning: "this exchange"}}
	entries := []models.SessionEntryView{
		steptest.UserView("u1", 1, "where is order 7?"),
		steptest.AssistantView("a1", 2, earlier),
		steptest.UserView("u2", 3, "and order 8?"),
		steptest.AssistantView("a2", 4, current),
		steptest.ToolView("t2", 5, "call_2", "lookup_order", "pending"),
	}
	call := chatStepTestCall(fake.binding(), entries)
	if call.Cutoff != 2 {
		t.Fatalf("cutoff = %d", call.Cutoff)
	}
	runChatStep(t, fake, call)
	messages := fake.request(t, 0).Messages
	if _, ok := messages[2]["reasoning_content"]; ok || messages[2]["content"] != "Order 7 shipped." {
		t.Fatalf("earlier assistant replayed reasoning: %#v", messages[2])
	}
	if messages[4]["reasoning_content"] != "this exchange" {
		t.Fatalf("current assistant = %#v", messages[4])
	}
	if _, ok := messages[4]["content"]; ok {
		t.Fatalf("tool-only assistant has content: %#v", messages[4])
	}
}

// Gemini's OpenAI layer streams each parallel call whole under index 0 with
// its own id, and the first call's thought signature in extra_content.
func TestChatStepSplitsSameIndexCallsAndReplaysExtraContent(t *testing.T) {
	signed := chatTestToolCallDelta(0, "call_a", "lookup_order", `{"id":"7"}`)
	signed["tool_calls"].([]any)[0].(map[string]any)["extra_content"] = map[string]any{"google": map[string]any{"thought_signature": "CiQB"}}
	fake := newFakeChat(t, chatTestDone(
		chatTestChunk(signed, ""),
		chatTestChunk(chatTestToolCallDelta(0, "call_b", "loaded_tool", `{}`), ""),
		chatTestChunk(map[string]any{}, "tool_calls"),
	), chatTestDone(chatTestChunk(map[string]any{"content": "Done."}, "stop")))
	user := steptest.UserView("u1", 1, "go")
	first := runChatStep(t, fake, chatStepTestCall(fake.binding(), []models.SessionEntryView{user}))
	calls := first.Assistant.ToolCalls
	if len(calls) != 2 || calls[0].ID != "call_a" || calls[0].Name != "lookup_order" || string(calls[0].Arguments) != `{"id":"7"}` ||
		calls[1].ID != "call_b" || calls[1].Name != "loaded_tool" || string(calls[1].Arguments) != `{}` {
		t.Fatalf("tool calls = %#v", calls)
	}
	if native := first.Assistant.Native; native == nil || len(native.ChatToolCallExtras) != 1 ||
		string(native.ChatToolCallExtras["call_a"]) != `{"google":{"thought_signature":"CiQB"}}` {
		t.Fatalf("native = %#v", first.Assistant.Native)
	}
	entries := []models.SessionEntryView{user, steptest.AssistantView("a1", 2, steptest.Stamped(first)),
		steptest.ToolView("t1", 3, "call_a", "lookup_order", "ok"), steptest.ToolView("t2", 4, "call_b", "loaded_tool", "ok")}
	runChatStep(t, fake, chatStepTestCall(fake.binding(), entries))
	replayed, _ := fake.request(t, 1).Messages[2]["tool_calls"].([]any)
	if len(replayed) != 2 {
		t.Fatalf("replayed = %#v", replayed)
	}
	extra, _ := replayed[0].(map[string]any)["extra_content"].(map[string]any)
	google, _ := extra["google"].(map[string]any)
	if google["thought_signature"] != "CiQB" {
		t.Fatalf("first call = %#v", replayed[0])
	}
	if _, ok := replayed[1].(map[string]any)["extra_content"]; ok {
		t.Fatalf("second call = %#v", replayed[1])
	}
}

func TestChatStepCapturesReasoningFieldVariant(t *testing.T) {
	fake := newFakeChat(t, chatReasoningToolStream("reasoning"),
		chatTestDone(chatTestChunk(map[string]any{"content": "Done."}, "stop")))
	user := steptest.UserView("u1", 1, "go")
	first := runChatStep(t, fake, chatStepTestCall(fake.binding(), []models.SessionEntryView{user}))
	if first.Assistant.Native == nil || first.Assistant.Native.ChatReasoningField != "reasoning" || first.Assistant.Native.ChatReasoning != "The user wants order 7." {
		t.Fatalf("native = %#v", first.Assistant.Native)
	}
	entries := []models.SessionEntryView{user, steptest.AssistantView("a1", 2, steptest.Stamped(first)), steptest.ToolView("t1", 3, "call_1", "lookup_order", "ok")}
	runChatStep(t, fake, chatStepTestCall(fake.binding(), entries))
	assistant := fake.request(t, 1).Messages[2]
	if assistant["reasoning"] != "The user wants order 7." {
		t.Fatalf("assistant = %#v", assistant)
	}
	if _, ok := assistant["reasoning_content"]; ok {
		t.Fatalf("replayed in the wrong field: %#v", assistant)
	}
}

func TestChatStepParallelToolCallsLeftDefault(t *testing.T) {
	fake := newFakeChat(t, chatTestDone(
		chatTestChunk(chatTestToolCallDelta(0, "call_a", "lookup_order", `{"id":"1"}`), ""),
		chatTestChunk(chatTestToolCallDelta(1, "call_b", "lookup_order", `{"id":"2"}`), ""),
		chatTestChunk(map[string]any{}, "tool_calls"),
	))
	outcome := runChatStep(t, fake, chatStepTestCall(fake.binding(), []models.SessionEntryView{steptest.UserView("u1", 1, "go")}))
	if len(outcome.Assistant.ToolCalls) != 2 || outcome.Assistant.ToolCalls[1].ID != "call_b" || outcome.Narration != "" {
		t.Fatalf("outcome = %#v", outcome)
	}
	request := fake.request(t, 0)
	if _, ok := request.raw["parallel_tool_calls"]; ok {
		t.Fatalf("parallel_tool_calls sent: %#v", request.raw)
	}
	if _, ok := request.raw["tool_choice"]; ok {
		t.Fatalf("tool_choice sent for a step: %#v", request.raw)
	}
}

func TestChatStepIncompleteFinishFails(t *testing.T) {
	// The stream ends with [DONE] but the choice never reports finish_reason.
	fake := newFakeChat(t, chatTestDone(chatTestChunk(map[string]any{"content": "partial answer"}, "")))
	_, err := Chat{}.Call(t.Context(), steptest.ClientCall(chatStepTestCall(fake.binding(), []models.SessionEntryView{steptest.UserView("u1", 1, "go")}), fake.client()))
	var failure *modelstep.TurnHostFailure
	if !errors.As(err, &failure) || failure.Code != llm.FailureStreamIncomplete || failure.Retryable {
		t.Fatalf("incomplete = %v", err)
	}
}

func TestChatStepStopReasons(t *testing.T) {
	fake := newFakeChat(t,
		chatTestDone(chatTestChunk(map[string]any{"content": "partial"}, "length")),
		chatTestDone(chatTestChunk(map[string]any{"content": ""}, "content_filter")),
		chatTestDone(chatTestChunk(map[string]any{"content": ""}, "stop")),
	)
	entries := []models.SessionEntryView{steptest.UserView("u1", 1, "go")}
	truncated := runChatStep(t, fake, chatStepTestCall(fake.binding(), entries))
	if !truncated.Truncated || truncated.Assistant.StopReason != models.ModelStopMaxTokens {
		t.Fatalf("length = %#v", truncated)
	}
	refusal := runChatStep(t, fake, chatStepTestCall(fake.binding(), entries))
	if refusal.Assistant.StopReason != models.ModelStopRefusal {
		t.Fatalf("content_filter = %#v", refusal)
	}
	empty, err := Chat{}.Call(t.Context(), steptest.ClientCall(chatStepTestCall(fake.binding(), entries), fake.client()))
	if err != nil || empty.Assistant.StopReason != models.ModelStopEnd || empty.Assistant.Text != "" {
		t.Fatalf("empty = %#v, %v", empty, err)
	}
}

func TestChatStepSummaryToolChoiceNoneSameTools(t *testing.T) {
	fake := newFakeChat(t, chatTestDone(chatTestChunk(map[string]any{"content": "Objective: ..."}, "stop")))
	call := chatStepTestCall(fake.binding(), []models.SessionEntryView{steptest.UserView("u1", 1, "go")})
	call.ToolChoiceNone = true
	call.SummaryText = "Write a summary."
	runChatStep(t, fake, call)
	request := fake.request(t, 0)
	if request.ToolChoice != "none" || len(request.Tools) != len(steptest.Tools) {
		t.Fatalf("summary request = %#v", request.raw)
	}
	last := request.Messages[len(request.Messages)-1]
	if last["role"] != "user" || last["content"] != "Write a summary." {
		t.Fatalf("last message = %#v", last)
	}
}

func TestChatStepRendersNotesImagesAndCrossProviderEntries(t *testing.T) {
	fake := newFakeChat(t, chatTestDone(chatTestChunk(map[string]any{"content": "ok"}, "stop")))
	image := models.ContentPart{Type: models.ContentPartImage, MediaType: "image/png", DataBase64: "aGVsbG8="}
	anthropic := models.AssistantEntry{Provider: models.ModelStepProviderAnthropic, Model: "claude-test", Text: "Let me look.", StopReason: models.ModelStopToolCalls,
		ToolCalls: []models.ModelToolCall{{ID: "toolu_1", Name: "lookup_order", Arguments: json.RawMessage(`{"id":"1"}`)}},
		Native:    &models.AssistantNative{Anthropic: []json.RawMessage{json.RawMessage(`{"type":"thinking","thinking":"secret","signature":"sig"}`)}}}
	tool := steptest.ToolView("t1", 3, "toolu_1", "lookup_order", "found")
	tool.Tool.Result.Content = append(tool.Tool.Result.Content, image)
	entries := []models.SessionEntryView{
		{ID: "u1", Sequence: 1, Type: models.SessionEntryUser, CreatedAt: time.Now(), User: &models.UserEntryView{
			Author:  &models.EntryAuthor{Label: "Dana"},
			Content: []models.ContentPart{{Type: models.ContentPartText, Text: "see this"}, image}}},
		steptest.AssistantView("a1", 2, anthropic),
		tool,
		steptest.NoteView("n1", 4, "card updated"),
	}
	runChatStep(t, fake, chatStepTestCall(fake.binding(), entries))
	messages := fake.request(t, 0).Messages
	roles := make([]string, len(messages))
	for i, message := range messages {
		roles[i], _ = message["role"].(string)
	}
	if strings.Join(roles, ",") != "system,user,assistant,tool,user,user" {
		t.Fatalf("roles = %v\n%#v", roles, messages)
	}
	userParts, _ := messages[1]["content"].([]any)
	if len(userParts) != 3 || userParts[0].(map[string]any)["text"] != "[Dana]\n" || userParts[2].(map[string]any)["type"] != "image_url" {
		t.Fatalf("user parts = %#v", userParts)
	}
	if messages[2]["content"] != "Let me look." || messages[2]["reasoning_content"] != nil {
		t.Fatalf("cross-provider assistant = %#v", messages[2])
	}
	if messages[3]["content"] != "found" {
		t.Fatalf("tool = %#v", messages[3])
	}
	imageParts, _ := messages[4]["content"].([]any)
	if len(imageParts) != 2 || imageParts[0].(map[string]any)["text"] != "Images from lookup_order:" {
		t.Fatalf("tool images = %#v", imageParts)
	}
	if messages[5]["content"] != "[Host note] card updated" {
		t.Fatalf("note = %#v", messages[5])
	}

	params, images, imageBytes, err := Chat{}.Render(chatStepTestCall(fake.binding(), entries))
	if err != nil || images != 2 || imageBytes != 2*len(image.DataBase64) || params == nil {
		t.Fatalf("render = %d %d %v", images, imageBytes, err)
	}
	omitted := chatStepTestCall(fake.binding(), entries)
	omitted.OmitImages = true
	_, images, _, err = Chat{}.Render(omitted)
	if err != nil || images != 0 {
		t.Fatalf("omitted render = %d %v", images, err)
	}
}

// Through the gateway, a translated Anthropic call reports prompt-cache
// writes in completion_tokens_details.cached_tokens, outside prompt_tokens:
// they are recorded as cache writes and count as input.
func TestChatStepRecordsGatewayCacheWrites(t *testing.T) {
	usage, _ := json.Marshal(map[string]any{"id": "chatcmpl-1", "object": "chat.completion.chunk", "created": 1, "model": "claude-test", "choices": []any{},
		"usage": map[string]any{"prompt_tokens": 100, "completion_tokens": 5, "total_tokens": 145,
			"prompt_tokens_details": map[string]any{"cached_tokens": 60}, "completion_tokens_details": map[string]any{"cached_tokens": 40}}})
	stream := chatTestChunk(map[string]any{"content": "Done."}, "") + chatTestChunk(map[string]any{}, "stop") + "data: " + string(usage) + "\n\ndata: [DONE]\n\n"
	for _, gateway := range []bool{false, true} {
		fake := newFakeChat(t, stream)
		binding := fake.binding()
		if gateway {
			binding.APIKey = "agw.token"
		}
		outcome := runChatStep(t, fake, chatStepTestCall(binding, []models.SessionEntryView{steptest.UserView("u1", 1, "hi")}))
		got := outcome.Assistant.Usage
		wantWrite, wantInput := int64(0), int64(100)
		if gateway {
			wantWrite, wantInput = 40, 140
		}
		if got.CacheReadTokens != 60 || got.CacheWriteTokens != wantWrite || got.InputTokens != wantInput {
			t.Fatalf("gateway=%v usage = %#v", gateway, got)
		}
	}
}

// On the gateway a surfaced tool is declared with defer_loading after the
// start tools and referenced from its surfacing tool message, so the gateway
// can keep the cached prefix; elsewhere it is a plain tool and the message
// stays text.
func TestChatDeferredToolsAtSurface(t *testing.T) {
	tools := append([]models.ModelStepTool(nil), steptest.Tools...)
	tools[2].Surface = "t1"
	load := steptest.ToolView("t1", 3, "call_1", "load_capabilities", "Loaded.")
	load.Surfaces = []string{"loaded_tool"}
	calls := models.AssistantEntry{Provider: models.ModelStepProviderChat, Model: "m", StopReason: models.ModelStopToolCalls,
		ToolCalls: []models.ModelToolCall{{ID: "call_1", Name: "load_capabilities", Arguments: json.RawMessage(`{}`)}}}
	entries := []models.SessionEntryView{steptest.UserView("u1", 1, "go"), steptest.AssistantView("a1", 2, calls), load, steptest.UserView("u2", 4, "next")}
	render := func(deferred bool) map[string]any {
		t.Helper()
		params, _, _, err := renderChatStep(llm.Call{Binding: llm.Binding{Model: "m", DeferredChatTools: deferred}, System: steptest.System, Tools: tools, Entries: entries})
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
	toolMessage := func(body map[string]any) string {
		for _, message := range bodyList(body["messages"]) {
			if bodyString(message, "role") == "tool" {
				raw, _ := json.Marshal(message["content"])
				return string(raw)
			}
		}
		return ""
	}

	gateway := render(true)
	declared := bodyList(gateway["tools"])
	last := declared[len(declared)-1]
	if bodyString(last["function"].(map[string]any), "name") != "loaded_tool" || last["defer_loading"] != true {
		t.Fatalf("surfaced tool = %v, want the last tool with defer_loading", last)
	}
	for _, tool := range declared[:len(declared)-1] {
		if _, ok := tool["defer_loading"]; ok {
			t.Fatalf("start tool deferred: %v", tool)
		}
	}
	if got, want := toolMessage(gateway), `[{"text":"Loaded.","type":"text"},{"tool_name":"loaded_tool","type":"tool_reference"}]`; got != want {
		t.Fatalf("surfacing tool message = %s, want %s", got, want)
	}

	plain := render(false)
	for _, tool := range bodyList(plain["tools"]) {
		if _, ok := tool["defer_loading"]; ok {
			t.Fatalf("deferred tool outside the gateway: %v", tool)
		}
	}
	if got := toolMessage(plain); got != `"Loaded."` {
		t.Fatalf("plain tool message = %s", got)
	}
}

func TestChatStepCutsLeakedDeepSeekCallMarkup(t *testing.T) {
	leaked := ":::choices{#next}\nchips:\n- id: a\n  label: A\n:::</｜｜DSML｜｜ parameter>\n</｜｜DSML｜｜ invoke>\n</｜｜DSML｜｜ calls>"
	fake := newFakeChat(t, chatTestDone(chatTestChunk(map[string]any{"content": leaked}, "stop")))
	outcome := runChatStep(t, fake, chatStepTestCall(fake.binding(), []models.SessionEntryView{steptest.UserView("u1", 1, "go")}))
	if want := ":::choices{#next}\nchips:\n- id: a\n  label: A\n:::"; outcome.Assistant.Text != want {
		t.Fatalf("text = %q", outcome.Assistant.Text)
	}
}

// A binding on a processing tier sends it as service_tier on both OpenAI
// wires; without one the provider's default stands.
func TestStepSendsTheBindingsServiceTier(t *testing.T) {
	entries := []models.SessionEntryView{steptest.UserView("u1", 1, "hi")}
	for _, tier := range []string{"", "priority"} {
		binding := llm.Binding{Model: "m", ServiceTier: tier}
		chat, _, _, err := renderChatStep(chatStepTestCall(binding, entries))
		if err != nil {
			t.Fatal(err)
		}
		responsesParams, _, _, err := renderResponsesStep(chatStepTestCall(binding, entries))
		if err != nil {
			t.Fatal(err)
		}
		for wire, params := range map[string]any{"chat": chat, "responses": responsesParams} {
			raw, err := json.Marshal(params)
			if err != nil {
				t.Fatal(err)
			}
			var body map[string]any
			if err := json.Unmarshal(raw, &body); err != nil {
				t.Fatal(err)
			}
			if got, ok := body["service_tier"]; tier == "" && ok || tier != "" && got != tier {
				t.Errorf("%s service_tier = %v (sent %t), want %q", wire, got, ok, tier)
			}
		}
	}
}

// A streamed reply is previewed as text until the first tool call, then as
// the tool calls: the preview can drop the answer it showed.
func TestChatStepPreviewsTextThenToolCalls(t *testing.T) {
	long := strings.Repeat("An answer line that reads like prose. ", 10)
	fake := newFakeChat(t, chatTestDone(
		chatTestChunk(map[string]any{"content": long}, ""),
		chatTestChunk(chatTestToolCallDelta(0, "call_1", "lookup_order", `{}`), ""),
		chatTestChunk(map[string]any{}, "tool_calls"),
	))
	preview := &steptest.Preview{}
	call := chatStepTestCall(fake.binding(), []models.SessionEntryView{steptest.UserView("u1", 1, "go")})
	call.Preview = preview
	if _, err := (Chat{}).Call(t.Context(), steptest.ClientCall(call, fake.client())); err != nil {
		t.Fatal(err)
	}
	if preview.Phases() != "text,tools" || preview.Last("text") != "text:"+long || preview.Last("tools") != "tools:lookup_order({})" {
		t.Fatalf("preview events = %q", preview.Events)
	}
}

// Reasoning, then the narration, then the call's arguments as they stream.
func TestChatStepPreviewsReasoningNarrationAndCalls(t *testing.T) {
	fake := newFakeChat(t, chatReasoningToolStream("reasoning_content"))
	preview := &steptest.Preview{}
	call := chatStepTestCall(fake.binding(), []models.SessionEntryView{steptest.UserView("u1", 1, "go")})
	call.Preview = preview
	if _, err := (Chat{}).Call(t.Context(), steptest.ClientCall(call, fake.client())); err != nil {
		t.Fatal(err)
	}
	if preview.Phases() != "thinking,text,tools" || preview.Last("text") != "text:Checking the order." {
		t.Fatalf("preview events = %q", preview.Events)
	}
}

// bodyList is a request body's JSON array of objects.
func bodyList(value any) []map[string]any {
	items, _ := value.([]any)
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

// bodyString is a request body object's string field.
func bodyString(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

// Chat reasoning is replayed within the current exchange only.
func TestChatStepReplayRules(t *testing.T) {
	if got, want := (Chat{}).Replay(), (llm.ReplayRules{CurrentExchangeOnly: true}); got != want {
		t.Fatalf("replay rules = %+v, want %+v", got, want)
	}
}

// Reasoning deltas are not output: the first output delta is the answer
// text that follows them.
func TestHostedChatTimingExcludesReasoning(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Write([]byte("data: " + `{"id":"c","choices":[{"index":0,"delta":{"role":"assistant","reasoning_content":"private"}}]}` + "\n\n"))
		w.(http.Flusher).Flush()
		time.Sleep(30 * time.Millisecond)
		w.Write([]byte("data: " + `{"id":"c","choices":[{"index":0,"delta":{"content":"answer"},"finish_reason":"stop"}]}` + "\n\ndata: [DONE]\n\n"))
	}))
	defer server.Close()
	binding := llm.Binding{Endpoint: server.URL + "/v1/chat/completions", APIKey: "test", Model: "model", Provider: "generic_llm_api"}
	outcome, err := Chat{}.Call(t.Context(), llm.Call{
		Client: server.Client(), Binding: binding, System: "system", Entries: []models.SessionEntryView{steptest.UserView("u1", 1, "input")}, MaxTokens: 2048,
	})
	if err != nil {
		t.Fatal(err)
	}
	timing := outcome.Timing
	if timing.FirstEventMS == nil || timing.FirstOutputDeltaMS == nil || *timing.FirstOutputDeltaMS-*timing.FirstEventMS < 20 {
		t.Fatalf("reasoning counted as output: %+v", timing)
	}
}
