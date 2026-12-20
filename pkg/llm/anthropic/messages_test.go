package anthropic

import (
	"context"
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

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/axiom-studio/openseal/pkg/llm"
	"github.com/axiom-studio/openseal/pkg/llm/internal/steptest"
	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep"
)

// anthropicTestBlock is one content block a fake Messages stream emits.
type anthropicTestBlock struct {
	kind      string // text | thinking | redacted_thinking | tool_use
	text      string // text, thinking or redacted data
	signature string
	id, name  string
	input     string // tool_use input JSON as streamed
}

func textBlock(text string) anthropicTestBlock { return anthropicTestBlock{kind: "text", text: text} }
func thinkingBlock(thinking, signature string) anthropicTestBlock {
	return anthropicTestBlock{kind: "thinking", text: thinking, signature: signature}
}
func toolUseBlock(id, name, input string) anthropicTestBlock {
	return anthropicTestBlock{kind: "tool_use", id: id, name: name, input: input}
}

func sseEvent(value map[string]any) string {
	data, _ := json.Marshal(value)
	return "event: " + value["type"].(string) + "\ndata: " + string(data) + "\n\n"
}

// anthropicTestStream renders a complete Messages SSE stream.
func anthropicTestStream(stopReason string, blocks ...anthropicTestBlock) string {
	return anthropicTestStreamFrom("claude-test", stopReason, blocks...)
}

// anthropicTestStreamFrom renders a stream whose message reports model.
func anthropicTestStreamFrom(model, stopReason string, blocks ...anthropicTestBlock) string {
	var out strings.Builder
	out.WriteString(sseEvent(map[string]any{"type": "message_start", "message": map[string]any{
		"id": "msg_1", "type": "message", "role": "assistant", "model": model, "content": []any{}, "stop_reason": nil,
		"usage": map[string]any{"input_tokens": 100, "output_tokens": 1, "cache_read_input_tokens": 30, "cache_creation_input_tokens": 20},
	}}))
	for index, block := range blocks {
		var start map[string]any
		var deltas []map[string]any
		switch block.kind {
		case "text":
			start = map[string]any{"type": "text", "text": ""}
			deltas = append(deltas, map[string]any{"type": "text_delta", "text": block.text})
		case "thinking":
			start = map[string]any{"type": "thinking", "thinking": "", "signature": ""}
			deltas = append(deltas, map[string]any{"type": "thinking_delta", "thinking": block.text},
				map[string]any{"type": "signature_delta", "signature": block.signature})
		case "redacted_thinking":
			start = map[string]any{"type": "redacted_thinking", "data": block.text}
		case "tool_use":
			start = map[string]any{"type": "tool_use", "id": block.id, "name": block.name, "input": map[string]any{}}
			if block.input != "" {
				deltas = append(deltas, map[string]any{"type": "input_json_delta", "partial_json": block.input})
			}
		}
		out.WriteString(sseEvent(map[string]any{"type": "content_block_start", "index": index, "content_block": start}))
		for _, delta := range deltas {
			out.WriteString(sseEvent(map[string]any{"type": "content_block_delta", "index": index, "delta": delta}))
		}
		out.WriteString(sseEvent(map[string]any{"type": "content_block_stop", "index": index}))
	}
	out.WriteString(sseEvent(map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": stopReason}, "usage": map[string]any{"output_tokens": 7, "cost": 0.5}}))
	out.WriteString(sseEvent(map[string]any{"type": "message_stop"}))
	return out.String()
}

// fakeAnthropic answers each Messages request with the next queued stream
// and records the request bodies.
type fakeAnthropic struct {
	server  *httptest.Server
	mu      sync.Mutex
	streams []string
	bodies  [][]byte
}

func newFakeAnthropic(t *testing.T, streams ...string) *fakeAnthropic {
	t.Helper()
	fake := &fakeAnthropic{streams: streams}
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
			_, _ = w.Write([]byte(`{"type":"error","error":{"type":"api_error","message":"no stream queued"}}`))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(stream))
	}))
	t.Cleanup(fake.server.Close)
	return fake
}

func (f *fakeAnthropic) binding() llm.Binding {
	return llm.Binding{Endpoint: f.server.URL + "/v1/messages", APIKey: "secret", Model: "claude-test", Provider: "anthropic_api"}
}

func (f *fakeAnthropic) client() *http.Client {
	return f.server.Client()
}

// request decodes the n-th recorded request body.
func (f *fakeAnthropic) request(t *testing.T, n int) anthropicTestRequest {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if n >= len(f.bodies) {
		t.Fatalf("request %d was not sent (%d sent)", n, len(f.bodies))
	}
	var request anthropicTestRequest
	if err := json.Unmarshal(f.bodies[n], &request); err != nil {
		t.Fatalf("decode request %d: %v\n%s", n, err, f.bodies[n])
	}
	request.raw = f.bodies[n]
	return request
}

type anthropicTestRequest struct {
	raw        []byte
	System     []map[string]any `json:"system"`
	Tools      []map[string]any `json:"tools"`
	ToolChoice map[string]any   `json:"tool_choice"`
	MaxTokens  int64            `json:"max_tokens"`
	Messages   []struct {
		Role    string           `json:"role"`
		Content []map[string]any `json:"content"`
	} `json:"messages"`
}

func blockTypes(blocks []map[string]any) []string {
	types := make([]string, len(blocks))
	for i, block := range blocks {
		types[i], _ = block["type"].(string)
	}
	return types
}

// stepCall builds the provider call the executor would build: digests and
// the cutoff computed from the entries.
func anthStepCall(binding llm.Binding, entries []models.SessionEntryView) llm.Call {
	current := llm.NewStepBinding(Messages{}, binding, llm.ModelStepDigest([]byte(steptest.System)), llm.ToolsDigest(steptest.Tools))
	return llm.Call{Binding: binding, System: steptest.System, Tools: steptest.Tools, Entries: entries,
		Cutoff: llm.ReasoningCutoff(entries, current, time.Now(), false), MaxTokens: 2048}
}

func runAnthropicStep(t *testing.T, fake *fakeAnthropic, call llm.Call) *llm.Outcome {
	t.Helper()
	outcome, err := Messages{}.Call(t.Context(), steptest.ClientCall(call, fake.client()))
	if err != nil {
		t.Fatalf("anthropic step: %v", err)
	}
	return outcome
}

func TestAnthropicStepReplaysSignedThinkingByteExact(t *testing.T) {
	const thinking = "The order id <ord-1> & the \"customer\" need a lookup.\nSecond line é."
	const signature = "EqQBCkgIARABGAIiQL+/s1g==/abc+def"
	fake := newFakeAnthropic(t,
		anthropicTestStream("tool_use", thinkingBlock(thinking, signature), textBlock("Looking up the order."), toolUseBlock("toolu_1", "lookup_order", `{"id": "ord-1"}`)),
		anthropicTestStream("end_turn", textBlock("It shipped.")),
	)
	entries := []models.SessionEntryView{steptest.UserView("u1", 1, "Where is my order?")}
	first := runAnthropicStep(t, fake, anthStepCall(fake.binding(), entries))
	if first.Assistant.StopReason != models.ModelStopToolCalls || len(first.Assistant.ToolCalls) != 1 {
		t.Fatalf("first step = %#v", first.Assistant)
	}

	// The stored entry survives a JSON round trip, as it does in the session log.
	stored, err := json.Marshal(steptest.Stamped(first))
	if err != nil {
		t.Fatal(err)
	}
	var assistant models.AssistantEntry
	if err := json.Unmarshal(stored, &assistant); err != nil {
		t.Fatal(err)
	}
	entries = append(entries, steptest.AssistantView("a1", 2, assistant), steptest.ToolView("t1", 3, "toolu_1", "lookup_order", "shipped"))
	call := anthStepCall(fake.binding(), entries)
	if call.Cutoff != 0 {
		t.Fatalf("cutoff = %d, want 0", call.Cutoff)
	}
	runAnthropicStep(t, fake, call)

	request := fake.request(t, 1)
	if len(request.Messages) != 3 || request.Messages[1].Role != "assistant" {
		t.Fatalf("messages = %s", request.raw)
	}
	replayed := request.Messages[1].Content
	if got := blockTypes(replayed); strings.Join(got, ",") != "thinking,text,tool_use" {
		t.Fatalf("replayed blocks = %v", got)
	}
	if replayed[0]["thinking"] != thinking || replayed[0]["signature"] != signature {
		t.Fatalf("thinking replayed as %q / %q", replayed[0]["thinking"], replayed[0]["signature"])
	}
	if _, ok := replayed[0]["cache_control"]; ok {
		t.Fatal("a thinking block carries a cache breakpoint")
	}
	if replayed[2]["id"] != "toolu_1" {
		t.Fatalf("tool_use replayed as %#v", replayed[2])
	}
}

func TestAnthropicStepAliasBindingReplaysThinking(t *testing.T) {
	// An alias binding is answered with a dated model id; the entry keeps
	// the binding's model so the next step still replays the thinking.
	fake := newFakeAnthropic(t,
		anthropicTestStreamFrom("claude-x-20250101", "tool_use", thinkingBlock("plan", "sig-x"), toolUseBlock("toolu_1", "lookup_order", `{"id":"a"}`)),
		anthropicTestStreamFrom("claude-x-20250101", "end_turn", textBlock("Done.")),
	)
	binding := fake.binding()
	binding.Model = "claude-x"
	entries := []models.SessionEntryView{steptest.UserView("u1", 1, "go")}
	first := runAnthropicStep(t, fake, anthStepCall(binding, entries))
	if first.Assistant.Model != "claude-x" {
		t.Fatalf("assistant model = %q, want the binding's", first.Assistant.Model)
	}
	entries = append(entries, steptest.AssistantView("a1", 2, steptest.Stamped(first)), steptest.ToolView("t1", 3, "toolu_1", "lookup_order", "ok"))
	call := anthStepCall(binding, entries)
	if call.Cutoff != 0 {
		t.Fatalf("cutoff = %d, want 0", call.Cutoff)
	}
	runAnthropicStep(t, fake, call)
	request := fake.request(t, 1)
	if got := strings.Join(blockTypes(request.Messages[1].Content), ","); got != "thinking,tool_use" {
		t.Fatalf("replayed blocks = %s", got)
	}
}

func TestAnthropicStepSkipsEmptyTextBlocks(t *testing.T) {
	fake := newFakeAnthropic(t,
		anthropicTestStream("tool_use", textBlock(""), toolUseBlock("toolu_1", "lookup_order", `{"id":"a"}`)),
		anthropicTestStream("end_turn", textBlock("Done.")),
	)
	entries := []models.SessionEntryView{steptest.UserView("u1", 1, "go")}
	first := runAnthropicStep(t, fake, anthStepCall(fake.binding(), entries))
	if len(first.Assistant.Native.Anthropic) != 1 {
		t.Fatalf("native blocks = %s", first.Assistant.Native.Anthropic)
	}
	stored := steptest.Stamped(first)
	// An entry stored with an empty text block is still replayed without it.
	stored.Native.Anthropic = append([]json.RawMessage{json.RawMessage(`{"type":"text","text":""}`)}, stored.Native.Anthropic...)
	entries = append(entries, steptest.AssistantView("a1", 2, stored), steptest.ToolView("t1", 3, "toolu_1", "lookup_order", "ok"))
	runAnthropicStep(t, fake, anthStepCall(fake.binding(), entries))
	request := fake.request(t, 1)
	if got := strings.Join(blockTypes(request.Messages[1].Content), ","); got != "tool_use" {
		t.Fatalf("replayed blocks = %s", got)
	}
}

func TestAnthropicStepPreservesInterleavedBlockOrder(t *testing.T) {
	fake := newFakeAnthropic(t,
		anthropicTestStream("tool_use",
			thinkingBlock("first", "sig-1"), textBlock("Checking two things."), toolUseBlock("toolu_1", "lookup_order", `{"id":"a"}`),
			anthropicTestBlock{kind: "redacted_thinking", text: "opaque"}, thinkingBlock("second", "sig-2"), toolUseBlock("toolu_2", "lookup_order", `{"id":"b"}`)),
		anthropicTestStream("end_turn", textBlock("Done.")),
	)
	entries := []models.SessionEntryView{steptest.UserView("u1", 1, "Check a and b")}
	first := runAnthropicStep(t, fake, anthStepCall(fake.binding(), entries))
	want := "thinking,text,tool_use,redacted_thinking,thinking,tool_use"
	var nativeTypes []string
	for _, raw := range first.Assistant.Native.Anthropic {
		var block struct {
			Type string `json:"type"`
		}
		_ = json.Unmarshal(raw, &block)
		nativeTypes = append(nativeTypes, block.Type)
	}
	if strings.Join(nativeTypes, ",") != want {
		t.Fatalf("native blocks = %v", nativeTypes)
	}
	entries = append(entries, steptest.AssistantView("a1", 2, steptest.Stamped(first)),
		steptest.ToolView("t1", 3, "toolu_1", "lookup_order", "a ok"), steptest.ToolView("t2", 4, "toolu_2", "lookup_order", "b ok"))
	runAnthropicStep(t, fake, anthStepCall(fake.binding(), entries))
	request := fake.request(t, 1)
	if got := strings.Join(blockTypes(request.Messages[1].Content), ","); got != want {
		t.Fatalf("replayed blocks = %s", got)
	}
	if request.Messages[1].Content[3]["data"] != "opaque" {
		t.Fatalf("redacted thinking replayed as %#v", request.Messages[1].Content[3])
	}
}

func TestAnthropicStepDropsThinkingAtCutoffKeepsToolUse(t *testing.T) {
	fake := newFakeAnthropic(t, anthropicTestStream("end_turn", textBlock("Done.")))
	assistant := models.AssistantEntry{Provider: models.ModelStepProviderAnthropic, Model: "claude-test",
		SystemDigest: "sha256:old-system", ToolsDigest: llm.ToolsDigest(steptest.Tools), StopReason: models.ModelStopToolCalls,
		Text: "Looking.", ToolCalls: []models.ModelToolCall{{ID: "toolu_1", Name: "lookup_order", Arguments: json.RawMessage(`{"id":"a"}`)}},
		Native: &models.AssistantNative{Anthropic: []json.RawMessage{
			json.RawMessage(`{"type":"thinking","thinking":"hm","signature":"sig"}`),
			json.RawMessage(`{"type":"text","text":"Looking."}`),
			json.RawMessage(`{"type":"redacted_thinking","data":"x"}`),
			json.RawMessage(`{"type":"tool_use","id":"toolu_1","name":"lookup_order","input":{"id":"a"}}`),
		}}}
	entries := []models.SessionEntryView{steptest.UserView("u1", 1, "go"), steptest.AssistantView("a1", 2, assistant), steptest.ToolView("t1", 3, "toolu_1", "lookup_order", "ok")}
	call := anthStepCall(fake.binding(), entries)
	if call.Cutoff < 2 {
		t.Fatalf("a changed system digest must force the cutoff past the entry, got %d", call.Cutoff)
	}
	runAnthropicStep(t, fake, call)
	request := fake.request(t, 0)
	if got := strings.Join(blockTypes(request.Messages[1].Content), ","); got != "text,tool_use" {
		t.Fatalf("assistant at the cutoff rendered as %s", got)
	}
	if request.Messages[1].Content[1]["id"] != "toolu_1" {
		t.Fatalf("tool_use = %#v", request.Messages[1].Content[1])
	}
}

func TestAnthropicStepToolResultsPrecedeNoteText(t *testing.T) {
	fake := newFakeAnthropic(t, anthropicTestStream("end_turn", textBlock("Done.")))
	assistant := models.AssistantEntry{Provider: models.ModelStepProviderAnthropic, Model: "claude-test", StopReason: models.ModelStopToolCalls,
		ToolCalls: []models.ModelToolCall{{ID: "toolu_1", Name: "lookup_order", Arguments: json.RawMessage(`{}`)}, {ID: "toolu_2", Name: "lookup_order", Arguments: json.RawMessage(`{}`)}}}
	failed := steptest.ToolView("t2", 5, "toolu_2", "lookup_order", "not found")
	failed.Tool.State = models.ToolEntryError
	entries := []models.SessionEntryView{
		steptest.UserView("u1", 1, "go"), steptest.AssistantView("a1", 2, assistant),
		steptest.ToolView("t1", 3, "toolu_1", "lookup_order", "ok"), steptest.NoteView("n1", 4, "The browser is waiting for a code."), failed,
	}
	runAnthropicStep(t, fake, anthStepCall(fake.binding(), entries))
	request := fake.request(t, 0)
	user := request.Messages[2]
	if user.Role != "user" || strings.Join(blockTypes(user.Content), ",") != "tool_result,tool_result,text" {
		t.Fatalf("merged user message = %s", request.raw)
	}
	if user.Content[2]["text"] != "[Host note] The browser is waiting for a code." {
		t.Fatalf("note text = %#v", user.Content[2])
	}
	if user.Content[0]["is_error"] != nil || user.Content[1]["is_error"] != true {
		t.Fatalf("tool result error flags = %#v / %#v", user.Content[0]["is_error"], user.Content[1]["is_error"])
	}
}

func TestAnthropicStepCacheBreakpointsAtMostFour(t *testing.T) {
	fake := newFakeAnthropic(t, anthropicTestStream("end_turn", textBlock("Done.")))
	assistant := func(id string) models.AssistantEntry {
		return models.AssistantEntry{Provider: models.ModelStepProviderAnthropic, Model: "claude-test", StopReason: models.ModelStopToolCalls,
			SystemDigest: llm.ModelStepDigest([]byte(steptest.System)), ToolsDigest: llm.ToolsDigest(steptest.Tools),
			ToolCalls: []models.ModelToolCall{{ID: id, Name: "lookup_order", Arguments: json.RawMessage(`{}`)}},
			Native: &models.AssistantNative{Anthropic: []json.RawMessage{
				json.RawMessage(`{"type":"tool_use","id":"` + id + `","name":"lookup_order","input":{}}`),
				json.RawMessage(`{"type":"thinking","thinking":"after","signature":"sig"}`),
			}}}
	}
	entries := []models.SessionEntryView{
		steptest.UserView("u1", 1, "go"),
		steptest.AssistantView("a1", 2, assistant("toolu_1")), steptest.ToolView("t1", 3, "toolu_1", "lookup_order", "one"),
		steptest.AssistantView("a2", 4, assistant("toolu_2")), steptest.ToolView("t2", 5, "toolu_2", "lookup_order", "two"),
	}
	// loaded_tool surfaced at t1: it is deferred and outside the prefix.
	entries[2].Surfaces = []string{"loaded_tool"}
	call := anthStepCall(fake.binding(), entries)
	call.Tools = surfacedStepTools("t1")
	runAnthropicStep(t, fake, call)
	request := fake.request(t, 0)
	if count := strings.Count(string(request.raw), `"cache_control"`); count != 4 {
		t.Fatalf("cache breakpoints = %d, want 4: %s", count, request.raw)
	}
	if _, ok := request.Tools[1]["cache_control"]; !ok {
		t.Fatal("B1 is not on the last non-deferred tool")
	}
	if _, ok := request.Tools[2]["cache_control"]; ok || request.Tools[2]["defer_loading"] != true {
		t.Fatalf("surfaced tool = %#v, want deferred without B1", request.Tools[2])
	}
	if _, ok := request.System[0]["cache_control"]; !ok {
		t.Fatal("B2 is not on the system block")
	}
	messages := request.Messages
	if len(messages) != 5 {
		t.Fatalf("messages = %d", len(messages))
	}
	last := messages[4].Content
	if _, ok := last[len(last)-1]["cache_control"]; !ok {
		t.Fatal("B3 is not on the last message")
	}
	// The last assistant message is 3; B4 is on the end of message 2.
	previous := messages[2].Content
	if _, ok := previous[len(previous)-1]["cache_control"]; !ok {
		t.Fatal("B4 is not on the previous request's tail")
	}

	// A message that ends with a thinking block is marked on its last
	// cacheable block instead.
	message := anthropic.NewAssistantMessage(
		anthropic.ContentBlockParamUnion{OfToolUse: &anthropic.ToolUseBlockParam{ID: "toolu_9", Name: "x", Input: json.RawMessage(`{}`)}},
		anthropic.NewThinkingBlock("sig", "thought"),
	)
	if anthropicMarkLastCacheable(&message, nil) == nil || message.Content[0].OfToolUse.CacheControl.Type == "" || message.Content[1].OfThinking == nil {
		t.Fatalf("breakpoint placement = %#v", message.Content)
	}
}

func TestAnthropicStepNoParallelRestriction(t *testing.T) {
	fake := newFakeAnthropic(t, anthropicTestStream("end_turn", textBlock("Done.")))
	runAnthropicStep(t, fake, anthStepCall(fake.binding(), []models.SessionEntryView{steptest.UserView("u1", 1, "go")}))
	request := fake.request(t, 0)
	if request.ToolChoice["type"] != "auto" {
		t.Fatalf("tool_choice = %#v", request.ToolChoice)
	}
	if _, ok := request.ToolChoice["disable_parallel_tool_use"]; ok {
		t.Fatalf("parallel tool use is restricted: %#v", request.ToolChoice)
	}
	if strings.Contains(string(request.raw), "output_config") || strings.Contains(string(request.raw), "output_format") {
		t.Fatalf("structured output was requested: %s", request.raw)
	}
}

func TestAnthropicStepNarrationIsTextBeforeFirstToolUse(t *testing.T) {
	fake := newFakeAnthropic(t,
		anthropicTestStream("tool_use", thinkingBlock("plan", "sig"), textBlock("  Looking up the order. "), toolUseBlock("toolu_1", "lookup_order", `{}`), textBlock("Then more.")),
		anthropicTestStream("end_turn", textBlock("It shipped.")),
	)
	outcome := runAnthropicStep(t, fake, anthStepCall(fake.binding(), []models.SessionEntryView{steptest.UserView("u1", 1, "go")}))
	if outcome.Narration != "Looking up the order." {
		t.Fatalf("narration = %q", outcome.Narration)
	}
	if outcome.Assistant.Text != "Looking up the order. Then more." {
		t.Fatalf("text = %q", outcome.Assistant.Text)
	}
	plain := runAnthropicStep(t, fake, anthStepCall(fake.binding(), []models.SessionEntryView{steptest.UserView("u1", 1, "go")}))
	if plain.Narration != "" || plain.Assistant.StopReason != models.ModelStopEnd {
		t.Fatalf("a text answer has narration %q / stop %s", plain.Narration, plain.Assistant.StopReason)
	}
}

func TestAnthropicStepRefusalIsResult(t *testing.T) {
	fake := newFakeAnthropic(t, anthropicTestStream("refusal"))
	outcome := runAnthropicStep(t, fake, anthStepCall(fake.binding(), []models.SessionEntryView{steptest.UserView("u1", 1, "go")}))
	if outcome.Assistant.StopReason != models.ModelStopRefusal || outcome.Truncated {
		t.Fatalf("refusal outcome = %#v", outcome.Assistant)
	}
}

func TestAnthropicStepSummaryToolChoiceNoneSameToolsAndSystem(t *testing.T) {
	fake := newFakeAnthropic(t, anthropicTestStream("end_turn", textBlock("Done.")), anthropicTestStream("end_turn", textBlock("Objective: ...")))
	assistant := models.AssistantEntry{Provider: models.ModelStepProviderAnthropic, Model: "claude-test", Text: "Answer.", StopReason: models.ModelStopEnd}
	entries := []models.SessionEntryView{steptest.UserView("u1", 1, "go"), steptest.AssistantView("a1", 2, assistant), steptest.UserView("u2", 3, "and then?")}
	runAnthropicStep(t, fake, anthStepCall(fake.binding(), entries))
	summary := anthStepCall(fake.binding(), entries)
	summary.ToolChoiceNone = true
	summary.SummaryText = "Write a summary."
	outcome := runAnthropicStep(t, fake, summary)
	if outcome.Assistant.Text != "Objective: ..." {
		t.Fatalf("summary text = %q", outcome.Assistant.Text)
	}
	step, compact := fake.request(t, 0), fake.request(t, 1)
	stepTools, _ := json.Marshal(step.Tools)
	compactTools, _ := json.Marshal(compact.Tools)
	stepSystem, _ := json.Marshal(step.System)
	compactSystem, _ := json.Marshal(compact.System)
	if string(stepTools) != string(compactTools) || string(stepSystem) != string(compactSystem) {
		t.Fatalf("summary changed the prefix:\n%s\n%s", stepTools, compactTools)
	}
	if compact.ToolChoice["type"] != "none" {
		t.Fatalf("summary tool_choice = %#v", compact.ToolChoice)
	}
	last := compact.Messages[len(compact.Messages)-1]
	if len(compact.Messages) != len(step.Messages) || last.Role != "user" {
		t.Fatalf("summary instruction was not merged into the trailing user message: %s", compact.raw)
	}
	if got := last.Content[len(last.Content)-1]["text"]; got != "Write a summary." {
		t.Fatalf("summary instruction = %#v", got)
	}

	// After an assistant entry the instruction is its own user message.
	fake = newFakeAnthropic(t, anthropicTestStream("end_turn", textBlock("Summary.")))
	summary = anthStepCall(fake.binding(), entries[:2])
	summary.ToolChoiceNone, summary.SummaryText = true, "Write a summary."
	runAnthropicStep(t, fake, summary)
	request := fake.request(t, 0)
	if len(request.Messages) != 3 || request.Messages[2].Role != "user" || request.Messages[2].Content[0]["text"] != "Write a summary." {
		t.Fatalf("summary after assistant = %s", request.raw)
	}
}

func TestAnthropicStepCrossProviderNeutralRender(t *testing.T) {
	fake := newFakeAnthropic(t, anthropicTestStream("end_turn", textBlock("Done.")))
	assistant := models.AssistantEntry{Provider: models.ModelStepProviderResponses, Model: "gpt-test", StopReason: models.ModelStopToolCalls,
		Text: "Checking.", ToolCalls: []models.ModelToolCall{{ID: "call_abc", Name: "lookup_order", Arguments: json.RawMessage(`{"id":"a"}`)}},
		Native: &models.AssistantNative{Responses: []json.RawMessage{json.RawMessage(`{"type":"reasoning","id":"rs_1","encrypted_content":"enc"}`)}}}
	entries := []models.SessionEntryView{steptest.UserView("u1", 1, "go"), steptest.AssistantView("a1", 2, assistant), steptest.ToolView("t1", 3, "call_abc", "lookup_order", "ok")}
	runAnthropicStep(t, fake, anthStepCall(fake.binding(), entries))
	request := fake.request(t, 0)
	blocks := request.Messages[1].Content
	if got := strings.Join(blockTypes(blocks), ","); got != "text,tool_use" {
		t.Fatalf("neutral render = %s", got)
	}
	if blocks[0]["text"] != "Checking." || blocks[1]["id"] != "call_abc" || blocks[1]["name"] != "lookup_order" {
		t.Fatalf("neutral blocks = %#v", blocks)
	}
	if input, _ := json.Marshal(blocks[1]["input"]); string(input) != `{"id":"a"}` {
		t.Fatalf("tool_use input = %s", input)
	}
	if strings.Contains(string(request.raw), "encrypted_content") || strings.Contains(string(request.raw), "rs_1") {
		t.Fatalf("Responses reasoning leaked into the Messages request: %s", request.raw)
	}
	if request.Messages[2].Content[0]["tool_use_id"] != "call_abc" {
		t.Fatalf("tool result = %#v", request.Messages[2].Content[0])
	}
}

func TestAnthropicStepImagesAndPlaceholders(t *testing.T) {
	const png = "iVBORw0KGgo="
	assistant := models.AssistantEntry{Provider: models.ModelStepProviderAnthropic, Model: "claude-test", StopReason: models.ModelStopToolCalls,
		ToolCalls: []models.ModelToolCall{{ID: "toolu_1", Name: "lookup_order", Arguments: json.RawMessage(`{}`)}}}
	user := steptest.UserView("u1", 1, "look")
	user.User.Author = &models.EntryAuthor{Kind: "person", Label: "Ana"}
	user.User.Content = append(user.User.Content, models.ContentPart{Type: models.ContentPartImage, MediaType: "image/png", DataBase64: png})
	tool := steptest.ToolView("t1", 3, "toolu_1", "lookup_order", "screenshot")
	tool.Tool.Result.Content = append(tool.Tool.Result.Content, models.ContentPart{Type: models.ContentPartImage, MediaType: "image/png", DataBase64: png})
	entries := []models.SessionEntryView{user, steptest.AssistantView("a1", 2, assistant), tool}

	fake := newFakeAnthropic(t)
	params, images, imageBytes, err := Messages{}.Render(anthStepCall(fake.binding(), entries))
	if err != nil || images != 2 || imageBytes != 2*len(png) {
		t.Fatalf("render images=%d bytes=%d err=%v", images, imageBytes, err)
	}
	encoded, _ := json.Marshal(params)
	var request anthropicTestRequest
	_ = json.Unmarshal(encoded, &request)
	if got := strings.Join(blockTypes(request.Messages[0].Content), ","); got != "text,text,image" || request.Messages[0].Content[0]["text"] != "[Ana]\n" {
		t.Fatalf("user message = %s", encoded)
	}
	result := request.Messages[2].Content[0]
	inner, _ := result["content"].([]any)
	if len(inner) != 2 || inner[1].(map[string]any)["type"] != "image" {
		t.Fatalf("tool result content = %#v", result)
	}

	omitted := anthStepCall(fake.binding(), entries)
	omitted.OmitImages = true
	params, images, _, err = Messages{}.Render(omitted)
	encoded, _ = json.Marshal(params)
	if err != nil || images != 0 || strings.Contains(string(encoded), `"image"`) || strings.Count(string(encoded), llm.ImageOmittedText) != 2 {
		t.Fatalf("omitted images render = %s err=%v", encoded, err)
	}

	bad := anthStepCall(fake.binding(), []models.SessionEntryView{{ID: "u1", Sequence: 1, Type: models.SessionEntryUser,
		User: &models.UserEntryView{Content: []models.ContentPart{{Type: models.ContentPartImage, MediaType: "image/gif", DataBase64: png}}}}})
	var failure *modelstep.TurnHostFailure
	if _, _, _, err := (Messages{}).Render(bad); !errors.As(err, &failure) || failure.Code != "invalid_image_input" {
		t.Fatalf("unsupported image media = %v", err)
	}
}

func TestAnthropicStepUsageAndCost(t *testing.T) {
	fake := newFakeAnthropic(t, anthropicTestStream("end_turn", textBlock("Done.")))
	outcome := runAnthropicStep(t, fake, anthStepCall(fake.binding(), []models.SessionEntryView{steptest.UserView("u1", 1, "go")}))
	usage := outcome.Assistant.Usage
	if usage.InputTokens != 150 || usage.CacheReadTokens != 30 || usage.CacheWriteTokens != 20 || usage.OutputTokens != 7 || usage.Cost != 0.5 {
		t.Fatalf("usage = %#v", usage)
	}
	if outcome.Assistant.Provider != models.ModelStepProviderAnthropic || outcome.Assistant.Model != "claude-test" || outcome.Assistant.Gateway {
		t.Fatalf("assistant identity = %#v", outcome.Assistant)
	}
	if request := fake.request(t, 0); request.MaxTokens != 2048 {
		t.Fatalf("max_tokens = %d", request.MaxTokens)
	}
}

func TestAnthropicStepTruncatedEmptyAndIncomplete(t *testing.T) {
	fake := newFakeAnthropic(t,
		anthropicTestStream("max_tokens", textBlock("partial")),
		anthropicTestStream("end_turn"),
		anthropicTestStream("pause_turn"),
	)
	entries := []models.SessionEntryView{steptest.UserView("u1", 1, "go")}
	truncated := runAnthropicStep(t, fake, anthStepCall(fake.binding(), entries))
	if !truncated.Truncated || truncated.Assistant.StopReason != models.ModelStopMaxTokens {
		t.Fatalf("max_tokens outcome = %#v", truncated)
	}
	var failure *modelstep.TurnHostFailure
	for _, name := range []string{"end_turn", "pause_turn"} {
		empty, err := Messages{}.Call(t.Context(), steptest.ClientCall(anthStepCall(fake.binding(), entries), fake.client()))
		if err != nil || empty.Assistant.Text != "" || len(empty.Assistant.ToolCalls) != 0 {
			t.Fatalf("empty %s = %#v, %v", name, empty, err)
		}
	}

	incomplete := anthropicTestStream("end_turn", textBlock("partial"))
	incomplete = incomplete[:strings.Index(incomplete, "event: message_delta")]
	fake = newFakeAnthropic(t, incomplete)
	_, err := Messages{}.Call(t.Context(), steptest.ClientCall(anthStepCall(fake.binding(), entries), fake.client()))
	if !errors.As(err, &failure) || failure.Code != llm.FailureStreamIncomplete {
		t.Fatalf("incomplete stream = %v", err)
	}
}

func TestAnthropicStepInvalidToolInputIsReturnedRaw(t *testing.T) {
	fake := newFakeAnthropic(t, anthropicTestStream("tool_use", toolUseBlock("toolu_1", "lookup_order", `{"id": "a`)))
	outcome := runAnthropicStep(t, fake, anthStepCall(fake.binding(), []models.SessionEntryView{steptest.UserView("u1", 1, "go")}))
	if len(outcome.Assistant.ToolCalls) != 1 || string(outcome.Assistant.ToolCalls[0].Arguments) != `{"id": "a` {
		t.Fatalf("tool calls = %#v", outcome.Assistant.ToolCalls)
	}
	if got := string(outcome.Assistant.Native.Anthropic[0]); !strings.Contains(got, `"input":{}`) {
		t.Fatalf("native block = %s", got)
	}
}

func TestAnthropicStepToolsUnsupportedCode(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"type":"error","error":{"type":"invalid_request_error","message":"This model does not support tool calling."}}`))
	}))
	defer server.Close()
	binding := llm.Binding{Endpoint: server.URL, APIKey: "secret", Model: "claude-test", Provider: "anthropic_api"}
	_, err := Messages{}.Call(context.Background(), steptest.ClientCall(anthStepCall(binding, []models.SessionEntryView{steptest.UserView("u1", 1, "go")}), server.Client()))
	var failure *modelstep.TurnHostFailure
	if !errors.As(err, &failure) || failure.Code != llm.FailureToolsUnsupported || failure.Retryable {
		t.Fatalf("tools unsupported = %v", err)
	}
}

// surfacedStepTools is steptest.Tools with loaded_tool surfaced at entry.
func surfacedStepTools(entry string) []models.ModelStepTool {
	tools := append([]models.ModelStepTool(nil), steptest.Tools...)
	tools[2].Surface = entry
	return tools
}

// The tool JSON is built from maps with sorted keys: 200 renders of a
// schema with several extra top-level keywords give the same bytes.
func TestAnthropicToolSchemaBytesDeterministic(t *testing.T) {
	schema := func() map[string]interface{} {
		return map[string]interface{}{
			"type": "object", "additionalProperties": false, "required": []interface{}{"kind"},
			"properties": map[string]interface{}{"kind": map[string]interface{}{"$ref": "#/$defs/kind"}, "z": map[string]interface{}{"type": "string"}, "a": map[string]interface{}{"type": "number"}},
			"oneOf":      []interface{}{map[string]interface{}{"required": []interface{}{"z"}}, map[string]interface{}{"required": []interface{}{"a"}}},
			"$defs":      map[string]interface{}{"kind": map[string]interface{}{"enum": []interface{}{"x", "y"}}},
			"title":      "Schema", "description": "Many keywords",
		}
	}
	tools := []models.ModelStepTool{
		{Name: "harness", Description: "H", InputSchema: schema(), Group: models.ModelStepToolHarness},
		{Name: "core", Description: "C", InputSchema: schema(), Group: models.ModelStepToolCore},
		{Name: "surfaced", Description: "S", InputSchema: schema(), Group: models.ModelStepToolLoaded, Surface: "t1"},
	}
	call := llm.Call{Binding: llm.Binding{Model: "claude-test"}, System: steptest.System, Tools: tools,
		Entries: []models.SessionEntryView{steptest.UserView("u1", 1, "go")}}
	var first []byte
	for i := 0; i < 200; i++ {
		for j := range tools {
			tools[j].InputSchema = schema()
		}
		params, _, _, err := renderAnthropicStep(call)
		if err != nil {
			t.Fatal(err)
		}
		encoded, err := json.Marshal(params.Tools)
		if err != nil {
			t.Fatal(err)
		}
		if first == nil {
			first = encoded
			continue
		}
		if string(encoded) != string(first) {
			t.Fatalf("render %d differs:\n%s\n%s", i, first, encoded)
		}
	}
	var decoded []map[string]any
	if err := json.Unmarshal(first, &decoded); err != nil || len(decoded) != 3 {
		t.Fatalf("tools = %s (%v)", first, err)
	}
	input, _ := decoded[0]["input_schema"].(map[string]any)
	if input["additionalProperties"] != false || input["$defs"] == nil || input["oneOf"] == nil || input["title"] != "Schema" {
		t.Fatalf("schema keywords lost: %s", first)
	}
}

func TestAnthropicB1OnLastNonDeferred(t *testing.T) {
	entries := []models.SessionEntryView{steptest.UserView("u1", 1, "go"), steptest.ToolView("t1", 2, "toolu_1", "load_capabilities", "Loaded.")}
	entries[1].Surfaces = []string{"loaded_tool"}
	for name, tools := range map[string][]models.ModelStepTool{
		// A carried loaded tool is callable from the start: B1 is on it.
		"carried":  steptest.Tools,
		"surfaced": surfacedStepTools("t1"),
	} {
		t.Run(name, func(t *testing.T) {
			path := entries
			if name == "carried" {
				path = []models.SessionEntryView{entries[0]}
			}
			params, _, _, err := renderAnthropicStep(llm.Call{Binding: llm.Binding{Model: "claude-test"}, System: steptest.System, Tools: tools, Entries: path})
			if err != nil {
				t.Fatal(err)
			}
			encoded, _ := json.Marshal(params.Tools)
			var decoded []map[string]any
			_ = json.Unmarshal(encoded, &decoded)
			want := 2
			if name == "surfaced" {
				want = 1
			}
			for i, tool := range decoded {
				if _, marked := tool["cache_control"]; marked != (i == want) {
					t.Fatalf("tool %d cache_control = %v, want B1 only on tool %d: %s", i, marked, want, encoded)
				}
			}
		})
	}
}

func TestAnthropicNoCacheControlOnDeferred(t *testing.T) {
	// Only surfaced tools, after a start list of one tool.
	tools := []models.ModelStepTool{
		steptest.Tools[0],
		{Name: "s1", Description: "One", InputSchema: map[string]interface{}{"type": "object"}, Group: models.ModelStepToolLoaded, Surface: "t1"},
		{Name: "s2", Description: "Two", InputSchema: map[string]interface{}{"type": "object"}, Group: models.ModelStepToolLoaded, Surface: "t1"},
	}
	load := models.AssistantEntry{Provider: models.ModelStepProviderAnthropic, Model: "claude-test", StopReason: models.ModelStopToolCalls,
		ToolCalls: []models.ModelToolCall{{ID: "toolu_1", Name: "load_capabilities", Arguments: json.RawMessage(`{}`)}}}
	entries := []models.SessionEntryView{steptest.UserView("u1", 1, "go"), steptest.AssistantView("a1", 2, load),
		steptest.ToolView("t1", 3, "toolu_1", "load_capabilities", "Loaded.")}
	entries[2].Surfaces = []string{"s1", "s2"}
	params, _, _, err := renderAnthropicStep(llm.Call{Binding: llm.Binding{Model: "claude-test"}, System: steptest.System, Tools: tools, Entries: entries})
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(params)
	var request anthropicTestRequest
	if err := json.Unmarshal(body, &request); err != nil {
		t.Fatal(err)
	}
	for _, tool := range request.Tools[1:] {
		if _, ok := tool["cache_control"]; ok || tool["defer_loading"] != true {
			t.Fatalf("deferred tool = %#v", tool)
		}
	}
	if _, ok := request.Tools[0]["cache_control"]; !ok {
		t.Fatalf("B1 = %#v", request.Tools[0])
	}
	// The load result holds only the references to the surfaced tools (the
	// Messages API rejects tool_reference beside other content); its text
	// follows in the same user message and carries the message breakpoint.
	turn := request.Messages[2].Content
	if len(turn) != 2 {
		t.Fatalf("user turn = %s", body)
	}
	result := turn[0]
	content, _ := result["content"].([]any)
	if result["type"] != "tool_result" || len(content) != 2 {
		t.Fatalf("tool_result content = %s", body)
	}
	for i, name := range []string{"s1", "s2"} {
		block, _ := content[i].(map[string]any)
		if block["type"] != "tool_reference" || block["tool_name"] != name || block["cache_control"] != nil {
			t.Fatalf("reference %d = %#v", i, block)
		}
	}
	text := turn[1]
	if text["type"] != "text" || text["text"] != "Result of load_capabilities (toolu_1):\nLoaded." {
		t.Fatalf("load result text = %#v", text)
	}
	if _, ok := text["cache_control"]; !ok {
		t.Fatalf("message breakpoint missing: %s", body)
	}
	if params.Metadata.UserID.Valid() {
		t.Fatalf("metadata.user_id without a cache key")
	}
	params, _, _, _ = renderAnthropicStep(llm.Call{Binding: llm.Binding{Model: "claude-test"}, System: steptest.System, Tools: tools, Entries: entries, CacheKey: "atlas-key"})
	if params.Metadata.UserID.Value != "atlas-key" {
		t.Fatalf("metadata.user_id = %#v", params.Metadata.UserID)
	}
}

func TestAnthropicRejectsUndeclaredReference(t *testing.T) {
	entries := []models.SessionEntryView{steptest.UserView("u1", 1, "go"), steptest.ToolView("t1", 2, "toolu_1", "load_capabilities", "Loaded.")}
	entries[1].Surfaces = []string{"ghost"}
	for name, tools := range map[string][]models.ModelStepTool{
		"missing":       steptest.Tools,
		"other surface": surfacedStepTools("t9"),
	} {
		t.Run(name, func(t *testing.T) {
			path := slicesCloneEntries(entries)
			if name == "other surface" {
				path[1].Surfaces = []string{"loaded_tool"}
			}
			_, _, _, err := renderAnthropicStep(llm.Call{Binding: llm.Binding{Model: "claude-test"}, System: steptest.System, Tools: tools, Entries: path})
			var failure *modelstep.TurnHostFailure
			if !errors.As(err, &failure) || failure.Code != "invalid_model_step_request" {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func slicesCloneEntries(entries []models.SessionEntryView) []models.SessionEntryView {
	return append([]models.SessionEntryView(nil), entries...)
}

func TestAnthropicStepPreviewsTextThenToolCalls(t *testing.T) {
	long := strings.Repeat("An answer line that reads like prose. ", 10)
	fake := newFakeAnthropic(t, anthropicTestStream("tool_use", textBlock(long), toolUseBlock("toolu_1", "lookup_order", "")))
	preview := &steptest.Preview{}
	call := anthStepCall(fake.binding(), []models.SessionEntryView{steptest.UserView("u1", 1, "go")})
	call.Preview = preview
	if _, err := (Messages{}).Call(t.Context(), steptest.ClientCall(call, fake.client())); err != nil {
		t.Fatal(err)
	}
	if preview.Phases() != "text,tools" || preview.Last("text") != "text:"+long || !strings.HasPrefix(preview.Last("tools"), "tools:lookup_order(") {
		t.Fatalf("preview events = %q", preview.Events)
	}
}

func TestAnthropicStepPreviewsReasoningNarrationAndCalls(t *testing.T) {
	fake := newFakeAnthropic(t, anthropicTestStream("tool_use", thinkingBlock("Plan the lookup.", "sig"), textBlock("Checking the order."), toolUseBlock("toolu_1", "lookup_order", `{"id":"7"}`)))
	preview := &steptest.Preview{}
	call := anthStepCall(fake.binding(), []models.SessionEntryView{steptest.UserView("u1", 1, "go")})
	call.Preview = preview
	if _, err := (Messages{}).Call(t.Context(), steptest.ClientCall(call, fake.client())); err != nil {
		t.Fatal(err)
	}
	if preview.Phases() != "thinking,text,tools" || preview.Last("text") != "text:Checking the order." {
		t.Fatalf("preview events = %q", preview.Events)
	}
}

// Anthropic reasoning is never replayed through the gateway, and its
// signatures bind the system prompt and the tool set.
func TestAnthropicStepReplayRules(t *testing.T) {
	if got, want := (Messages{}).Replay(), (llm.ReplayRules{GatewayDropsAll: true, SignsPrefix: true}); got != want {
		t.Fatalf("replay rules = %+v, want %+v", got, want)
	}
}

func TestAnthropicReplayBlocksDropsOnlyReasoning(t *testing.T) {
	native := &models.AssistantNative{Anthropic: []json.RawMessage{
		json.RawMessage(`{"type":"thinking","thinking":"t","signature":"s"}`),
		json.RawMessage(`{"type":"text","text":"Checking."}`),
		json.RawMessage(`{"type":"redacted_thinking","data":"d"}`),
		json.RawMessage(`{"type":"tool_use","id":"toolu_1","name":"lookup","input":{}}`),
	}}
	kept := anthropicReplayBlocks(native, true)
	if len(kept) != 4 {
		t.Fatalf("kept %d blocks, want 4", len(kept))
	}
	stripped := anthropicReplayBlocks(native, false)
	if len(stripped) != 2 || string(stripped[0]) != `{"type":"text","text":"Checking."}` || !strings.Contains(string(stripped[1]), "tool_use") {
		t.Fatalf("stripped = %s", stripped)
	}
}

// A tool_use block is previewed Complete only at its content_block_stop:
// the {} it starts with is not its input, nor is input that merely parses
// while it still streams. Input that is not JSON is never Complete.
func TestAnthropicStepPreviewMarksCallsCompleteOnBlockStop(t *testing.T) {
	fake := newFakeAnthropic(t, anthropicTestStream("tool_use", toolUseBlock("toolu_1", "lookup_order", `{"id":"7"}`),
		toolUseBlock("toolu_2", "lookup_order", ""), toolUseBlock("toolu_3", "lookup_order", `{"id":`)))
	preview := &steptest.Preview{}
	call := anthStepCall(fake.binding(), []models.SessionEntryView{steptest.UserView("u1", 1, "go")})
	call.Preview = preview
	if _, err := (Messages{}).Call(t.Context(), steptest.ClientCall(call, fake.client())); err != nil {
		t.Fatal(err)
	}
	first, second := `lookup_order({"id":"7"})!`, `lookup_order({})!`
	want := []string{
		`lookup_order({})`,
		`lookup_order({"id":"7"})`,
		first,
		first + `,lookup_order({})`,
		first + "," + second,
		first + "," + second + `,lookup_order({})`,
		first + "," + second + `,lookup_order({"id":)`,
		first + "," + second + `,lookup_order({})`,
	}
	if !slices.Equal(preview.Complete, want) {
		t.Fatalf("previewed calls =\n%q\nwant\n%q", preview.Complete, want)
	}
}
