// Package steptest holds the model step fixtures the provider adapters'
// tests share: a tool list, entry views and a preview recorder.
package steptest

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/axiom-studio/openseal/pkg/llm"
	"github.com/axiom-studio/openseal/pkg/models"
)

// Tools are a harness, a core and a loaded tool, all callable from the start.
var Tools = []models.ModelStepTool{
	{Name: "turn_report_progress", Description: "Report progress", InputSchema: map[string]interface{}{"type": "object"}, Group: models.ModelStepToolHarness},
	{Name: "lookup_order", Description: "Look up an order", InputSchema: map[string]interface{}{"type": "object", "properties": map[string]interface{}{"id": map[string]interface{}{"type": "string"}}}, Group: models.ModelStepToolCore},
	{Name: "loaded_tool", Description: "Loaded later", InputSchema: map[string]interface{}{"type": "object"}, Group: models.ModelStepToolLoaded},
}

// System is the system prompt the fixtures render with.
const System = "You are an agent."

// UserView, ToolView, NoteView and AssistantView are session entry views.
func UserView(id string, sequence int64, text string) models.SessionEntryView {
	return models.SessionEntryView{ID: id, Sequence: sequence, Type: models.SessionEntryUser, CreatedAt: time.Now(),
		User: &models.UserEntryView{Content: []models.ContentPart{{Type: models.ContentPartText, Text: text}}}}
}

func ToolView(id string, sequence int64, callID, name, text string) models.SessionEntryView {
	return models.SessionEntryView{ID: id, Sequence: sequence, Type: models.SessionEntryTool, CreatedAt: time.Now(),
		Tool: &models.ToolEntryView{CallID: callID, Name: name, Arguments: json.RawMessage(`{}`), State: models.ToolEntryCompleted,
			Result: models.ToolResultView{Content: []models.ContentPart{{Type: models.ContentPartText, Text: text}}}}}
}

func NoteView(id string, sequence int64, text string) models.SessionEntryView {
	return models.SessionEntryView{ID: id, Sequence: sequence, Type: models.SessionEntryNote, CreatedAt: time.Now(),
		Note: &models.NoteEntryView{Kind: "run_context", Text: text}}
}

func AssistantView(id string, sequence int64, assistant models.AssistantEntry) models.SessionEntryView {
	return models.SessionEntryView{ID: id, Sequence: sequence, Type: models.SessionEntryAssistant, CreatedAt: time.Now(), Assistant: &assistant}
}

// Stamped returns an outcome's assistant entry as the executor stores it.
func Stamped(outcome *llm.Outcome) models.AssistantEntry {
	assistant := outcome.Assistant
	assistant.SystemDigest = llm.ModelStepDigest([]byte(System))
	assistant.ToolsDigest = llm.ToolsDigest(Tools)
	return assistant
}

// ToolCall is a tool call with arguments as given.
func ToolCall(id, name, arguments string) models.ModelToolCall {
	return models.ModelToolCall{ID: id, Name: name, Arguments: json.RawMessage(arguments)}
}

// ClientCall is c sent through client.
func ClientCall(c llm.Call, client *http.Client) llm.Call {
	c.Client = client
	return c
}

// Preview records what a step adapter feeds its preview, in order:
// "thinking", "text:<reply so far>", "tools:<name>(<arguments>),..." and
// "restart". Complete holds each tools event's calls again, with "!" after
// a call the adapter marked Complete.
type Preview struct{ Events, Complete []string }

func (p *Preview) Thinking(context.Context) { p.Events = append(p.Events, "thinking") }

func (p *Preview) Text(_ context.Context, content string) error {
	p.Events = append(p.Events, "text:"+content)
	return nil
}

func (p *Preview) ToolCalls(_ context.Context, calls []models.ModelToolCall) error {
	parts := make([]string, 0, len(calls))
	marked := make([]string, 0, len(calls))
	for _, call := range calls {
		part := call.Name + "(" + string(call.Arguments) + ")"
		parts = append(parts, part)
		if call.Complete {
			part += "!"
		}
		marked = append(marked, part)
	}
	p.Events = append(p.Events, "tools:"+strings.Join(parts, ","))
	p.Complete = append(p.Complete, strings.Join(marked, ","))
	return nil
}

func (p *Preview) Restart(context.Context) error {
	p.Events = append(p.Events, "restart")
	return nil
}

// Phases is the kinds of the Events, a run of one kind once.
func (p *Preview) Phases() string {
	var kinds []string
	for _, event := range p.Events {
		kind, _, _ := strings.Cut(event, ":")
		if len(kinds) == 0 || kinds[len(kinds)-1] != kind {
			kinds = append(kinds, kind)
		}
	}
	return strings.Join(kinds, ",")
}

// Last is the last event of kind, "" when there is none.
func (p *Preview) Last(kind string) string {
	for i := len(p.Events) - 1; i >= 0; i-- {
		if strings.HasPrefix(p.Events[i], kind) {
			return p.Events[i]
		}
	}
	return ""
}
