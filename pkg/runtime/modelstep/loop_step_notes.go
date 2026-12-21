package modelstep

import (
	"encoding/json"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/axiom-studio/openseal/pkg/models"
)

// Shortened steps (SessionRenderOptions.FullSteps). A long Run's request
// grows with every step: its tool call arguments, its results and, on
// reasoning models, the encrypted reasoning replayed with each assistant
// entry. With FullSteps = K only the newest K to 2K-1 model steps render
// whole; each older step renders as one line of a note, built from its
// stored reply, arguments and result alone, so the same path always gives
// the same bytes. This is a view rule: the stored entries keep everything.
//
//   - The boundary moves K steps at a time, counted from the path's first
//     step, like HistoryLastMessages: between moves a new step only adds to
//     the request the step before sent, so the provider's cached prefix
//     holds. Lines of adjacent shortened steps share one note, and a move
//     appends lines to it, so even a move keeps the bytes before them.
//   - A shortened step has no assistant entry and no tool entries left, only
//     text: no tool call can lose its result, and its reasoning (Responses
//     encrypted items, Anthropic thinking, Gemini thought signatures) goes
//     with it, which every provider allows for an earlier step.
//   - A step whose result still holds a picture the model sees (the newest
//     of its group) is never shortened, nor any step after it: the
//     boundary stops at the block before it.

const (
	stepNoteHeader = "Earlier steps, one line each (tool, arguments → outcome); they ran as listed:"
	// stepLineArgumentBytes and stepLineOutcomeBytes cap a call's arguments
	// and outcome in its line; stepLineStringRunes caps one string in them.
	stepLineArgumentBytes = 320
	stepLineOutcomeBytes  = 240
	stepLineStringRunes   = 80
	stepLineListItems     = 16
)

// shortenedSteps is the set of assistant entry IDs on entries that render
// as step lines when full steps stay whole; nil when none do.
func shortenedSteps(entries []*models.SessionEntry, tools map[string]*models.SessionEntry, superseded map[string]supersededResult, full int) map[string]bool {
	if full <= 0 {
		return nil
	}
	var assistants []*models.SessionEntry
	for _, entry := range entries {
		if entry != nil && entry.Type == models.SessionEntryAssistant && entry.Assistant != nil {
			assistants = append(assistants, entry)
		}
	}
	if len(assistants) < 2*full {
		return nil
	}
	cut := (len(assistants) - full) / full * full
	for i, assistant := range assistants[:cut] {
		if !stepShortens(assistant, tools, superseded) {
			cut = i / full * full
			break
		}
	}
	if cut == 0 {
		return nil
	}
	shortened := make(map[string]bool, cut)
	for _, assistant := range assistants[:cut] {
		shortened[assistant.ID] = true
	}
	return shortened
}

// stepShortens reports whether a step may become a line: all its calls
// finished and none holds a picture the model still sees.
func stepShortens(assistant *models.SessionEntry, tools map[string]*models.SessionEntry, superseded map[string]supersededResult) bool {
	for _, call := range assistant.Assistant.ToolCalls {
		tool := tools[assistant.StepID+"\x00"+call.ID]
		if tool == nil || tool.Tool == nil {
			continue
		}
		if !tool.State.Terminal() {
			return false
		}
		if _, replaced := superseded[tool.ID]; !replaced && tool.Tool.Result != nil && imageParts(tool.Tool.Result.Content) > 0 {
			return false
		}
	}
	return true
}

// stepNoteView is the note a shortened step renders as.
func stepNoteView(assistant *models.SessionEntry, tools map[string]*models.SessionEntry) models.SessionEntryView {
	return models.SessionEntryView{
		ID: assistant.ID + "#line", Type: models.SessionEntryNote, CreatedAt: assistant.CreatedAt,
		Note: &models.NoteEntryView{Kind: string(models.NoteStepsShortened), Text: stepNoteHeader + "\n- " + stepLine(assistant, tools)},
	}
}

// appendViews appends views to out, folding a step note into a step note
// right before it.
func appendViews(out []models.SessionEntryView, views []models.SessionEntryView) []models.SessionEntryView {
	for _, view := range views {
		if n := len(out); n > 0 && isStepNote(view) && isStepNote(out[n-1]) {
			note := *out[n-1].Note
			note.Text += strings.TrimPrefix(view.Note.Text, stepNoteHeader)
			out[n-1].Note = &note
			continue
		}
		out = append(out, view)
	}
	return out
}

func isStepNote(view models.SessionEntryView) bool {
	return view.Type == models.SessionEntryNote && view.Note != nil && view.Note.Kind == string(models.NoteStepsShortened)
}

// stepLine is one step: what it said and each call with its outcome.
func stepLine(assistant *models.SessionEntry, tools map[string]*models.SessionEntry) string {
	var parts []string
	if text := strings.TrimSpace(assistant.Assistant.Text); text != "" {
		parts = append(parts, "said "+quoteShort(oneLineText(text), 2*stepLineStringRunes))
	}
	for _, call := range assistant.Assistant.ToolCalls {
		line := call.Name
		if args := capBytes(summarizeJSON(call.Arguments), stepLineArgumentBytes); args != "" {
			line += " " + args
		}
		parts = append(parts, line+" → "+capBytes(stepOutcome(tools[assistant.StepID+"\x00"+call.ID]), stepLineOutcomeBytes))
	}
	if len(parts) == 0 {
		return "(no reply)"
	}
	return strings.Join(parts, "; ")
}

// stepOutcome summarizes a call's stored result: the scalar fields of its
// output (or of the result object), prefixed "failed:" when it did not
// succeed. A succeeded result leaves out long strings, which are notes for
// the step that read them; a failed one keeps them, cut, since they say
// what went wrong.
func stepOutcome(tool *models.SessionEntry) string {
	if tool == nil || tool.Tool == nil {
		return "no result"
	}
	if !tool.State.Terminal() {
		return "not finished"
	}
	result := tool.Tool.Result
	if result == nil {
		return string(tool.State)
	}
	failed := tool.State != models.ToolEntryCompleted || (result.Status != "" && result.Status != models.ToolResultSucceeded)
	summary := ""
	for _, part := range result.Content {
		switch part.Type {
		case models.ContentPartJSON:
			summary = summarizeOutcome(part.Value, failed)
		case models.ContentPartText:
			summary = quoteShort(oneLineText(part.Text), 2*stepLineStringRunes)
		}
		if summary != "" {
			break
		}
	}
	switch {
	case failed && summary == "":
		return "failed"
	case failed:
		return "failed: " + summary
	case summary == "":
		return "done"
	}
	return summary
}

// summarizeOutcome is the scalar fields of a result's output object, or of
// the result itself when it has none, in their stored order.
func summarizeOutcome(raw json.RawMessage, failed bool) string {
	var value struct {
		Output json.RawMessage `json:"output"`
	}
	if json.Unmarshal(raw, &value) == nil && len(value.Output) > 0 && value.Output[0] == '{' {
		raw = value.Output
	}
	fields, ok := orderedObject(raw)
	if !ok {
		return ""
	}
	out := make([]string, 0, len(fields))
	for _, field := range fields {
		switch typed := field.value.(type) {
		case orderedFields, []interface{}, nil:
			continue
		case string:
			if !failed && utf8.RuneCountInString(typed) > stepLineStringRunes {
				continue
			}
			out = append(out, field.key+"="+bareOrQuoted(typed, 2*stepLineStringRunes))
		default:
			out = append(out, field.key+"="+summarizeValue(typed, 0))
		}
	}
	return strings.Join(out, " ")
}

// summarizeJSON is arguments as key=value pairs in the order the model
// wrote them, "" for none.
func summarizeJSON(raw json.RawMessage) string {
	if fields, ok := orderedObject(raw); ok {
		return summarizeObject(fields, 0)
	}
	value, ok := orderedValue(raw)
	if !ok {
		return ""
	}
	return summarizeValue(value, 0)
}

func summarizeValue(value interface{}, depth int) string {
	switch typed := value.(type) {
	case string:
		return bareOrQuoted(typed, stepLineStringRunes)
	case json.Number:
		return typed.String()
	case bool:
		return strconv.FormatBool(typed)
	case nil:
		return "null"
	case orderedFields:
		if depth > 2 {
			return "{…}"
		}
		return "{" + summarizeObject(typed, depth+1) + "}"
	case []interface{}:
		if depth > 2 {
			return "[…]"
		}
		items := make([]string, 0, min(len(typed), stepLineListItems)+1)
		for i, item := range typed {
			if i == stepLineListItems {
				items = append(items, "+"+strconv.Itoa(len(typed)-i)+" more")
				break
			}
			if object, ok := item.(orderedFields); ok {
				items = append(items, summarizeObject(object, depth+1))
				continue
			}
			items = append(items, summarizeValue(item, depth+1))
		}
		return "[" + strings.Join(items, ", ") + "]"
	}
	return ""
}

func summarizeObject(fields orderedFields, depth int) string {
	out := make([]string, 0, len(fields))
	for _, field := range fields {
		out = append(out, field.key+"="+summarizeValue(field.value, depth))
	}
	return strings.Join(out, " ")
}

// orderedFields is a JSON object's fields in their written order, so a line
// reads as the model wrote the call (op before its keys).
type orderedFields []orderedField

type orderedField struct {
	key   string
	value interface{}
}

func orderedObject(raw json.RawMessage) (orderedFields, bool) {
	value, ok := orderedValue(raw)
	fields, isObject := value.(orderedFields)
	return fields, ok && isObject
}

// orderedValue decodes raw with objects as orderedFields and numbers as
// json.Number.
func orderedValue(raw json.RawMessage) (interface{}, bool) {
	if len(raw) == 0 {
		return nil, false
	}
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.UseNumber()
	value, err := decodeOrdered(decoder)
	return value, err == nil
}

func decodeOrdered(decoder *json.Decoder) (interface{}, error) {
	token, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	switch token {
	case json.Delim('{'):
		var fields orderedFields
		for decoder.More() {
			key, err := decoder.Token()
			if err != nil {
				return nil, err
			}
			value, err := decodeOrdered(decoder)
			if err != nil {
				return nil, err
			}
			name, _ := key.(string)
			fields = append(fields, orderedField{key: name, value: value})
		}
		if fields == nil {
			fields = orderedFields{}
		}
		_, err := decoder.Token()
		return fields, err
	case json.Delim('['):
		items := []interface{}{}
		for decoder.More() {
			item, err := decodeOrdered(decoder)
			if err != nil {
				return nil, err
			}
			items = append(items, item)
		}
		_, err := decoder.Token()
		return items, err
	}
	return token, nil
}

// bareOrQuoted is a short plain word as it is and anything else quoted,
// cut to runes.
func bareOrQuoted(text string, runes int) string {
	if text != "" && utf8.RuneCountInString(text) <= runes && strings.IndexFunc(text, notBare) < 0 {
		return text
	}
	return quoteShort(text, runes)
}

func notBare(r rune) bool {
	return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("_.+-:/@#", r))
}

func quoteShort(text string, runes int) string {
	if utf8.RuneCountInString(text) > runes {
		text = string([]rune(text)[:runes]) + "…"
	}
	return strconv.Quote(text)
}

func oneLineText(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

// capBytes cuts text to at most limit bytes on a rune boundary, marking the
// cut.
func capBytes(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	return models.TruncateUTF8(text, limit-len("…")) + "…"
}
