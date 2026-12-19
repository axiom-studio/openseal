package livestep

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"

	"github.com/axiom-studio/openseal/pkg/llm"
	"github.com/axiom-studio/openseal/pkg/llm/live"
	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/remoteloop"
)

// Config is how a live session for frame's Run starts: the frame's live
// model, the system prompt a standard step of the frame would send, the
// frame's tools (the server narrows them; this package never names one)
// and the chat so far as silent history. The message the Run answers is
// left out: it reaches the session as the person's voice or, at the first
// step, as text. Turns is left to Open: it is how the person talks, not
// part of the Run.
func Config(frame *remoteloop.Frame) live.Config {
	instructions, _ := llm.SystemPrompt(frame.Request.System, frame.Request.Tools)
	config := live.Config{Model: frame.LiveModel, Instructions: instructions}
	for _, tool := range frame.Request.Tools {
		var parameters json.RawMessage
		if tool.InputSchema != nil {
			parameters, _ = json.Marshal(tool.InputSchema)
		}
		config.Tools = append(config.Tools, live.Tool{Name: tool.Name, Description: tool.Description, Parameters: parameters})
	}
	for _, entry := range frame.Path.Entries {
		if entry == nil || isTrigger(frame, entry) {
			continue
		}
		switch {
		case entry.Type == models.SessionEntryUser && entry.User != nil && entry.User.Origin != models.UserEntryObservation:
			if text := partsText(entry.User.Content); text != "" {
				config.History = append(config.History, live.Turn{FromPerson: true, Text: text})
			}
		case entry.Type == models.SessionEntryAssistant && entry.Assistant != nil:
			if text := strings.TrimSpace(entry.Assistant.Text); text != "" {
				config.History = append(config.History, live.Turn{Text: text})
			}
		}
	}
	return config
}

// Fingerprint names what a session was started with that a later Run must
// share to reuse it: model, instructions, tools and turns (a push to talk
// session can't serve a hands-free call, nor the reverse). History is not
// part of it; a reused session has heard the chat itself.
func Fingerprint(c live.Config) string {
	data, _ := json.Marshal(struct {
		Model        string      `json:"model"`
		Instructions string      `json:"instructions"`
		Tools        []live.Tool `json:"tools"`
		Turns        live.Turns  `json:"turns,omitempty"`
	}{c.Model, c.Instructions, c.Tools, c.Turns})
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// isTrigger reports whether entry is the message frame's Run answers.
func isTrigger(frame *remoteloop.Frame, entry *models.SessionEntry) bool {
	id := frame.Trigger.MessageID
	return id != "" && entry.Type == models.SessionEntryUser && entry.User != nil && entry.User.MessageID == id
}

// partsText is the text of content parts, one part per line.
func partsText(parts []models.ContentPart) string {
	var lines []string
	for _, part := range parts {
		if part.Type == models.ContentPartText && strings.TrimSpace(part.Text) != "" {
			lines = append(lines, strings.TrimSpace(part.Text))
		}
	}
	return strings.Join(lines, "\n")
}
