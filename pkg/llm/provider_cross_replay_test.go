package llm

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"github.com/axiom-studio/openseal/pkg/models"
)

// Cross-provider replay: a chat that switches models mid-session replays
// steps another provider produced. These tests build histories shaped like
// prod sessions (54e38e5c: gpt-6.2-sol for 13 live-browser steps, then
// claude-haiku-5-5) and check the rendered request against the target API's
// rules.

// gptResponsesStep is an assistant entry as the Responses adapter stores it:
// reasoning with encrypted content, a commentary message and function calls.
func gptResponsesStep(text string, calls ...models.ModelToolCall) models.AssistantEntry {
	native := []json.RawMessage{
		json.RawMessage(`{"id":"rs_0b87","type":"reasoning","content":[],"summary":[],"encrypted_content":"gAAAAABq_ZiAenc"}`),
		json.RawMessage(`{"id":"msg_0b87","role":"assistant","type":"message","phase":"commentary","status":"completed","content":[{"text":` +
			string(replayJSON(text)) + `,"type":"output_text","logprobs":[],"annotations":[]}]}`),
	}
	for _, call := range calls {
		native = append(native, json.RawMessage(`{"id":"fc_0b87`+call.ID+`","name":"`+call.Name+`","type":"function_call","status":"completed","call_id":"`+
			call.ID+`","arguments":`+string(replayJSON(string(call.Arguments)))+`}`))
	}
	stop := models.ModelStopEnd
	if len(calls) > 0 {
		stop = models.ModelStopToolCalls
	}
	return models.AssistantEntry{Provider: models.ModelStepProviderResponses, Model: "gpt-6.2-sol", Gateway: true, StopReason: stop,
		Text: text, ToolCalls: calls, Native: &models.AssistantNative{Responses: native}}
}

func toolCall(id, name, arguments string) models.ModelToolCall {
	return models.ModelToolCall{ID: id, Name: name, Arguments: json.RawMessage(arguments)}
}

func crossToolEntry(id string, sequence int64, callID, name, text string, state models.ToolEntryState, parts ...models.ContentPart) models.SessionEntryView {
	entry := anthToolView(id, sequence, callID, name, text)
	entry.Tool.State = state
	entry.Tool.Result.Content = append(entry.Tool.Result.Content, parts...)
	return entry
}

// gptSessionEntries is a live-browser session run on GPT through the
// Responses API: parallel calls, an error result, a screenshot, a
// reasoning-only answer, then a new user message for the switched model.
func gptSessionEntries() []models.SessionEntryView {
	screenshot := models.ContentPart{Type: models.ContentPartImage, MediaType: "image/png", DataBase64: "iVBORw0KGgo="}
	return []models.SessionEntryView{
		anthUserView("u1", 1, "Open my Airbnb listing and read the reviews."),
		anthNoteView("n1", 2, "<run_context>Reply to message m1.</run_context>"),
		anthAssistantView("a1", 3, gptResponsesStep("I'll open the listing.",
			toolCall("call_P2W8e4jNgKMzFv9UXCwrvh8C", "lookup_order", `{"id":"listing"}`),
			toolCall("call_46f53c35b1ca4cf484727d8e3852faba", "lookup_order", `{"id":"reviews"}`))),
		crossToolEntry("t1", 4, "call_P2W8e4jNgKMzFv9UXCwrvh8C", "lookup_order", `{"elements":[]}`, models.ToolEntryCompleted, screenshot),
		crossToolEntry("t2", 5, "call_46f53c35b1ca4cf484727d8e3852faba", "lookup_order", `{"error":"timeout"}`, models.ToolEntryError),
		anthAssistantView("a2", 6, gptResponsesStep("I'll give you my take.", toolCall("call_HhuhcfsvgwlM0qdY1XQ196yu", "turn_report_progress", `{"summary":"Reviews read."}`))),
		crossToolEntry("t3", 7, "call_HhuhcfsvgwlM0qdY1XQ196yu", "turn_report_progress", `{"status":"reported"}`, models.ToolEntryCompleted),
		anthUserView("u2", 8, "how far is the old town?"),
		anthAssistantView("a3", 9, gptResponsesStep("About 3.7 km.")),
		anthUserView("u3", 10, "Also what do I get staying there?"),
	}
}

var anthropicIDRule = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

// checkAnthropicRequest fails on anything the Messages API rejects in a
// replayed history: roles out of order, empty text, thinking blocks (only an
// Anthropic signature validates them), tool_use ids outside the allowed
// form, a tool_result without a tool_use in the previous assistant message,
// a tool_use without its result, text before tool results in a user message,
// non-object tool input, and provider artifacts of another API.
func checkAnthropicRequest(t *testing.T, request anthropicTestRequest) {
	t.Helper()
	for _, leaked := range []string{"encrypted_content", "gAAAA", "rs_0b87", "fc_0b87", "msg_0b87", "reasoning_content"} {
		if strings.Contains(string(request.raw), leaked) {
			t.Errorf("request carries another provider's artifact %q", leaked)
		}
	}
	if len(request.Messages) == 0 || request.Messages[0].Role != "user" || request.Messages[len(request.Messages)-1].Role != "user" {
		t.Fatalf("messages must start and end with user: %s", request.raw)
	}
	for i, message := range request.Messages {
		if i > 0 && request.Messages[i-1].Role == message.Role {
			t.Errorf("message %d repeats role %s", i, message.Role)
		}
		if len(message.Content) == 0 {
			t.Errorf("message %d is empty", i)
		}
		var uses []string
		seenOther := false
		for _, block := range message.Content {
			switch block["type"] {
			case "text":
				if strings.TrimSpace(block["text"].(string)) == "" {
					t.Errorf("message %d has an empty text block", i)
				}
				seenOther = true
			case "thinking", "redacted_thinking":
				t.Errorf("message %d replays a thinking block to another provider", i)
			case "tool_use":
				id, _ := block["id"].(string)
				if !anthropicIDRule.MatchString(id) {
					t.Errorf("tool_use id %q breaks ^[a-zA-Z0-9_-]+$", id)
				}
				if _, ok := block["input"].(map[string]any); !ok {
					t.Errorf("tool_use %s input is not an object: %#v", id, block["input"])
				}
				uses = append(uses, id)
			case "tool_result":
				if seenOther {
					t.Errorf("message %d has a tool_result after other content", i)
				}
				id, _ := block["tool_use_id"].(string)
				if i == 0 || !anthropicHasToolUse(request.Messages[i-1].Content, id) {
					t.Errorf("tool_result %q has no tool_use in the previous assistant message", id)
				}
				for _, part := range block["content"].([]any) {
					if part.(map[string]any)["type"] == "text" && part.(map[string]any)["text"] == "" {
						t.Errorf("tool_result %q has an empty text part", id)
					}
				}
			case "image":
				source, _ := block["source"].(map[string]any)
				if source["type"] != "base64" || source["data"] == "" {
					t.Errorf("message %d has an unreadable image: %#v", i, source)
				}
				seenOther = true
			default:
				seenOther = true
			}
		}
		for _, id := range uses {
			if i+1 >= len(request.Messages) || !anthropicHasToolResult(request.Messages[i+1].Content, id) {
				t.Errorf("tool_use %q has no tool_result in the next message", id)
			}
		}
	}
}

func anthropicHasToolUse(blocks []map[string]any, id string) bool {
	for _, block := range blocks {
		if block["type"] == "tool_use" && block["id"] == id {
			return true
		}
	}
	return false
}

func anthropicHasToolResult(blocks []map[string]any, id string) bool {
	for _, block := range blocks {
		if block["type"] == "tool_result" && block["tool_use_id"] == id {
			return true
		}
	}
	return false
}

func renderAnthropicTestRequest(t *testing.T, entries []models.SessionEntryView) anthropicTestRequest {
	t.Helper()
	binding := Binding{Endpoint: "https://gateway.test/llm-gateway/v1/messages", APIKey: "agw.test", Model: "claude-haiku-test",
		Provider: CredentialAnthropic, ThinkingMode: ThinkingEnabled}
	params, _, _, err := anthropicStepProvider{}.Render(anthStepCall(binding, entries))
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	var request anthropicTestRequest
	if err := json.Unmarshal(raw, &request); err != nil {
		t.Fatal(err)
	}
	request.raw = raw
	return request
}

func TestCrossReplayGPTHistoryToAnthropicIsValid(t *testing.T) {
	request := renderAnthropicTestRequest(t, gptSessionEntries())
	checkAnthropicRequest(t, request)
	// Each GPT step keeps its text and calls, in the Messages shape.
	first := request.Messages[1]
	if got := strings.Join(blockTypes(first.Content), ","); first.Role != "assistant" || got != "text,tool_use,tool_use" {
		t.Fatalf("first GPT step rendered as %s %s", first.Role, got)
	}
	if first.Content[0]["text"] != "I'll open the listing." || first.Content[1]["id"] != "call_P2W8e4jNgKMzFv9UXCwrvh8C" {
		t.Fatalf("first GPT step = %#v", first.Content)
	}
	results := request.Messages[2].Content
	if got := strings.Join(blockTypes(results), ","); got != "tool_result,tool_result" {
		t.Fatalf("parallel results rendered as %s", got)
	}
	if results[1]["is_error"] != true {
		t.Fatalf("error result = %#v", results[1])
	}
}

func TestCrossReplayDeepSeekHistoryToAnthropicIsValid(t *testing.T) {
	// DeepSeek through the gateway's Responses surface stores plaintext
	// reasoning items with a UUID id and "call_00_" ids; through Chat it
	// stores reasoning_content. Some OpenAI-compatible providers use ids
	// such as "functions.lookup_order:0".
	viaResponses := models.AssistantEntry{Provider: models.ModelStepProviderResponses, Model: "deepseek-v4-flash", Gateway: true, StopReason: models.ModelStopToolCalls,
		Text: "I'll look both up.", ToolCalls: []models.ModelToolCall{
			toolCall("call_00_gFhYCc561zlIQFKzyZtP1090", "lookup_order", `{"id":"a"}`),
			toolCall("call_01_HoSEbxSCKYwygD91Bbpl1639", "lookup_order", `{"id":"b"}`)},
		Native: &models.AssistantNative{Responses: []json.RawMessage{
			json.RawMessage(`{"id":"86d4a4b0-52e2-4dcb-849e-3663d6a4e376","type":"reasoning","status":"completed","content":[{"text":"The user asks","type":"reasoning_text"}]}`),
		}}}
	viaChat := models.AssistantEntry{Provider: models.ModelStepProviderChat, Model: "deepseek-v4.1-flash", StopReason: models.ModelStopToolCalls,
		ToolCalls: []models.ModelToolCall{toolCall("functions.lookup_order:0", "lookup_order", `{"id":"c"}`)},
		Native:    &models.AssistantNative{ChatReasoningField: "reasoning_content", ChatReasoning: "Need order c."}}
	entries := []models.SessionEntryView{
		anthUserView("u1", 1, "Where are orders a, b and c?"),
		anthAssistantView("a1", 2, viaResponses),
		anthToolView("t1", 3, "call_00_gFhYCc561zlIQFKzyZtP1090", "lookup_order", "shipped"),
		anthToolView("t2", 4, "call_01_HoSEbxSCKYwygD91Bbpl1639", "lookup_order", "pending"),
		anthAssistantView("a2", 5, viaChat),
		anthToolView("t3", 6, "functions.lookup_order:0", "lookup_order", "lost"),
		anthUserView("u2", 7, "Thanks, and now?"),
	}
	request := renderAnthropicTestRequest(t, entries)
	checkAnthropicRequest(t, request)
	if strings.Contains(string(request.raw), "The user asks") || strings.Contains(string(request.raw), "Need order c.") {
		t.Fatalf("DeepSeek reasoning was replayed to Anthropic: %s", request.raw)
	}
	// Valid ids pass unchanged; the foreign one maps to the same stable id
	// on its call and its result, on every render.
	if id := request.Messages[1].Content[1]["id"]; id != "call_00_gFhYCc561zlIQFKzyZtP1090" {
		t.Fatalf("valid id rewritten to %v", id)
	}
	mapped := request.Messages[3].Content[0]["id"]
	if mapped != anthropicToolUseID("functions.lookup_order:0") || request.Messages[4].Content[0]["tool_use_id"] != mapped {
		t.Fatalf("foreign id mapped to %v / %v", mapped, request.Messages[4].Content[0]["tool_use_id"])
	}
	if again := renderAnthropicTestRequest(t, entries); string(again.raw) != string(request.raw) {
		t.Fatal("the same history renders different bytes")
	}
}

func TestCrossReplayAnthropicHistoryToResponsesIsValid(t *testing.T) {
	claude := models.AssistantEntry{Provider: models.ModelStepProviderAnthropic, Model: "claude-haiku-test", StopReason: models.ModelStopToolCalls,
		Text: "Looking up the order.", ToolCalls: []models.ModelToolCall{toolCall("toolu_014JCGZfNVAr3hbTjdRj94XC", "lookup_order", `{"id":"42"}`)},
		Native: &models.AssistantNative{Anthropic: []json.RawMessage{
			json.RawMessage(`{"type":"thinking","thinking":"Order 42 needs a lookup.","signature":"EqQBCkgIARABGAIiQL"}`),
			json.RawMessage(`{"type":"redacted_thinking","data":"EmwKAhgBEgy3va"}`),
			json.RawMessage(`{"type":"text","text":"Looking up the order."}`),
			json.RawMessage(`{"type":"tool_use","id":"toolu_014JCGZfNVAr3hbTjdRj94XC","name":"lookup_order","input":{"id":"42"}}`),
		}}}
	entries := []models.SessionEntryView{
		anthUserView("u1", 1, "Where is order 42?"),
		anthAssistantView("a1", 2, claude),
		anthToolView("t1", 3, "toolu_014JCGZfNVAr3hbTjdRj94XC", "lookup_order", "shipped"),
		anthUserView("u2", 4, "And when does it arrive?"),
	}
	fake := newFakeResponses(t, "/v1/responses")
	params, _, _, err := responsesStepProvider{}.Render(rsStepCall(fake.binding(), entries))
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(params)
	for _, leaked := range []string{"thinking", "signature", "EqQBCkgIARABGAIiQL", "EmwKAhgBEgy3va"} {
		if strings.Contains(string(encoded), leaked) {
			t.Fatalf("Anthropic artifact %q reached the Responses request: %s", leaked, encoded)
		}
	}
	var request responsesTestRequest
	if err := json.Unmarshal(encoded, &request); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(inputItemKinds(t, request.Input), ","); got != "user,assistant,function_call,function_call_output,user" {
		t.Fatalf("input kinds = %s\n%s", got, encoded)
	}
	call := inputItem(t, request.Input[2])
	output := inputItem(t, request.Input[3])
	if call["call_id"] != "toolu_014JCGZfNVAr3hbTjdRj94XC" || output["call_id"] != call["call_id"] || call["arguments"] != `{"id":"42"}` {
		t.Fatalf("function_call / output = %#v / %#v", call, output)
	}
	for i, raw := range request.Input {
		if _, ok := inputItem(t, raw)["id"]; ok {
			t.Fatalf("item %d carries a provider item id: %s", i, raw)
		}
	}
}

func TestCrossReplaySameProviderKeepsNativeBlocks(t *testing.T) {
	native := []json.RawMessage{
		json.RawMessage(`{"signature":"EqQBCkgIARABGAIiQL+/s1g==","thinking":"Order 42 needs a lookup.","type":"thinking"}`),
		json.RawMessage(`{"text":"Looking up the order.","type":"text"}`),
		json.RawMessage(`{"id":"toolu_014JCGZfNVAr3hbTjdRj94XC","input":{"id":"42"},"name":"lookup_order","type":"tool_use"}`),
	}
	claude := models.AssistantEntry{Provider: models.ModelStepProviderAnthropic, Model: "claude-test", StopReason: models.ModelStopToolCalls,
		SystemDigest: ModelStepDigest([]byte(stepTestSystem)), ToolsDigest: ToolsDigest(stepTestTools),
		Text: "Looking up the order.", ToolCalls: []models.ModelToolCall{toolCall("toolu_014JCGZfNVAr3hbTjdRj94XC", "lookup_order", `{"id":"42"}`)},
		Native: &models.AssistantNative{Anthropic: native}}
	entries := []models.SessionEntryView{
		anthUserView("u1", 1, "Where is order 42?"),
		anthAssistantView("a1", 2, claude),
		anthToolView("t1", 3, "toolu_014JCGZfNVAr3hbTjdRj94XC", "lookup_order", "shipped"),
	}
	binding := Binding{Endpoint: "https://api.anthropic.test/v1/messages", APIKey: "secret", Model: "claude-test", Provider: CredentialAnthropic}
	call := anthStepCall(binding, entries)
	if call.Cutoff != 0 {
		t.Fatalf("cutoff = %d, want 0", call.Cutoff)
	}
	params, _, _, err := renderAnthropicStep(call)
	if err != nil {
		t.Fatal(err)
	}
	replayed := params.Messages[1].Content
	if len(replayed) != len(native) {
		t.Fatalf("replayed %d blocks, want %d", len(replayed), len(native))
	}
	for i, block := range replayed {
		encoded, err := json.Marshal(block)
		if err != nil {
			t.Fatal(err)
		}
		var got, want map[string]any
		_ = json.Unmarshal(encoded, &got)
		_ = json.Unmarshal(native[i], &want)
		delete(got, "cache_control")
		if string(replayJSON(got)) != string(replayJSON(want)) {
			t.Fatalf("block %d replayed as %s, stored %s", i, encoded, native[i])
		}
	}
}

func replayJSON(value any) []byte {
	encoded, _ := json.Marshal(value)
	return encoded
}
