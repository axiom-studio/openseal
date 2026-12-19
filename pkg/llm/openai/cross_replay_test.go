package openai

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/axiom-studio/openseal/pkg/llm/internal/steptest"
	"github.com/axiom-studio/openseal/pkg/models"
)

// Cross-provider replay into the Responses API (see the anthropic
// package for replay into Messages).

func TestCrossReplayAnthropicHistoryToResponsesIsValid(t *testing.T) {
	claude := models.AssistantEntry{Provider: models.ModelStepProviderAnthropic, Model: "claude-haiku-test", StopReason: models.ModelStopToolCalls,
		Text: "Looking up the order.", ToolCalls: []models.ModelToolCall{steptest.ToolCall("toolu_014JCGZfNVAr3hbTjdRj94XC", "lookup_order", `{"id":"42"}`)},
		Native: &models.AssistantNative{Anthropic: []json.RawMessage{
			json.RawMessage(`{"type":"thinking","thinking":"Order 42 needs a lookup.","signature":"EqQBCkgIARABGAIiQL"}`),
			json.RawMessage(`{"type":"redacted_thinking","data":"EmwKAhgBEgy3va"}`),
			json.RawMessage(`{"type":"text","text":"Looking up the order."}`),
			json.RawMessage(`{"type":"tool_use","id":"toolu_014JCGZfNVAr3hbTjdRj94XC","name":"lookup_order","input":{"id":"42"}}`),
		}}}
	entries := []models.SessionEntryView{
		steptest.UserView("u1", 1, "Where is order 42?"),
		steptest.AssistantView("a1", 2, claude),
		steptest.ToolView("t1", 3, "toolu_014JCGZfNVAr3hbTjdRj94XC", "lookup_order", "shipped"),
		steptest.UserView("u2", 4, "And when does it arrive?"),
	}
	fake := newFakeResponses(t, "/v1/responses")
	params, _, _, err := Responses{}.Render(rsStepCall(fake.binding(), entries))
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
