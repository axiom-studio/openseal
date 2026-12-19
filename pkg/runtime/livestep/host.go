package livestep

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/axiom-studio/openseal/pkg/llm"
	"github.com/axiom-studio/openseal/pkg/llm/live"
	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
	"github.com/axiom-studio/openseal/pkg/runtime/remoteloop"
)

// Provider labels the assistant entries of live steps. They carry no
// provider-native content, only text and tool calls, which every step
// renderer replays from the plain fields whatever the label; and their
// model (the live model) never matches a standard step's, so no reasoning
// is ever replayed from them. When the server continues the Run with its
// standard model (a hand-back, a fallback) the entries render as any
// other provider's tool calls and text. The relay speaks the
// Responses-shaped item names (function_call, function_call_output), so
// that is the label.
const Provider = models.ModelStepProviderResponses

// Host is one Run's model step host on a Conversation
// (agentrun.StepHost); remoteloop.Driver runs the Run's steps with it.
type Host struct {
	conv  *Conversation
	model string
	// systemDigest and toolsDigest are a standard step's for the frame,
	// so entries carry what the request was made of.
	systemDigest, toolsDigest string
	started                   bool
	now                       func() time.Time
}

var _ agentrun.StepHost = (*Host)(nil)

// Host is frame's Run's step host on the session. The frame must name the
// session's model.
func (c *Conversation) Host(frame *remoteloop.Frame) (*Host, error) {
	if frame == nil || frame.LiveModel == "" {
		return nil, errors.New("a live step host needs a live run's frame")
	}
	if frame.LiveModel != c.model {
		return nil, fmt.Errorf("the run's live model %q is not the session's %q", frame.LiveModel, c.model)
	}
	_, system := llm.SystemPrompt(frame.Request.System, frame.Request.Tools)
	return &Host{conv: c, model: c.model, systemDigest: system, toolsDigest: llm.ToolsDigest(frame.Request.Tools), now: time.Now}, nil
}

// ExecuteModelStep sends the session what it has not seen of req and
// returns its next response as the step's result.
func (h *Host) ExecuteModelStep(ctx context.Context, req models.ModelStepRequest) (models.ModelStepResult, error) {
	started := h.now()
	first := !h.started
	h.started = true
	asks, err := h.conv.sendDelta(req, first)
	if err != nil {
		return models.ModelStepResult{}, err
	}
	if h.conv.caps.ManualTurns && (asks || first && h.conv.seeded()) {
		if err := h.conv.session.EndTurn(); err != nil {
			return models.ModelStepResult{}, err
		}
	}
	r, err := h.conv.next(ctx)
	if err != nil {
		return models.ModelStepResult{}, err
	}
	h.conv.took(req, r)
	return h.result(req, r, h.now().Sub(started)), nil
}

// ExecuteHostTool is refused: a live Run's tools are the computer's
// actions and control tools.
func (*Host) ExecuteHostTool(context.Context, models.HostToolRequest) (models.HostToolResult, error) {
	return models.HostToolResult{}, errors.New("a live session runs no host tools")
}

func (h *Host) result(req models.ModelStepRequest, r Round, took time.Duration) models.ModelStepResult {
	assistant := models.AssistantEntry{
		Provider: Provider, Model: h.model, Gateway: true, SystemDigest: h.systemDigest, ToolsDigest: h.toolsDigest,
		Text: r.Text, StopReason: models.ModelStopEnd,
		Usage: models.ModelStepUsage{
			InputTokens: r.Usage.InputTokens, OutputTokens: r.Usage.OutputTokens, ReasoningTokens: r.Usage.ThinkingTokens,
			CacheReadTokens: r.Usage.CachedTokens, DurationMS: took.Milliseconds(), Attempts: 1,
		},
	}
	for _, call := range r.Calls {
		assistant.ToolCalls = append(assistant.ToolCalls, toolCall(call))
	}
	result := models.ModelStepResult{APIVersion: models.ModelStepAPIVersion, StepID: req.StepID, Assistant: assistant,
		Model: models.ModelStepModelInfo{Provider: Provider, Model: h.model}}
	if len(assistant.ToolCalls) > 0 {
		result.Assistant.StopReason = models.ModelStopToolCalls
		result.Narration = r.Text
	}
	return result
}

// toolCall is a live call as a step's call: arguments that are not a JSON
// object are kept as {} with why, as a standard step keeps them.
func toolCall(call live.ToolCall) models.ModelToolCall {
	out := models.ModelToolCall{ID: call.ID, Name: call.Name, Arguments: call.Arguments}
	trimmed := bytes.TrimSpace(call.Arguments)
	if len(trimmed) == 0 {
		out.Arguments = json.RawMessage(`{}`)
		return out
	}
	var object map[string]json.RawMessage
	if trimmed[0] != '{' || json.Unmarshal(trimmed, &object) != nil {
		out.Arguments = json.RawMessage(`{}`)
		out.ArgumentsError = "the arguments were not a JSON object"
	}
	return out
}

// sendDelta sends the session the entries of req it has not seen: the
// results of its own calls, words it did not hear (and the start screen's
// text) when it takes text, and then the newest picture. asks reports
// whether something was sent that the model answers: a result, or words
// the person did not say into the session.
func (c *Conversation) sendDelta(req models.ModelStepRequest, first bool) (asks bool, err error) {
	observation := ""
	if first {
		observation = models.SessionEntryID(req.SessionID, models.ObservationSourceKey(req.StepID))
	}
	c.mu.Lock()
	heard := c.heard
	c.mu.Unlock()
	var picture *live.Image
	for i := range req.Entries {
		entry := &req.Entries[i]
		if !c.markSeen(entry.ID) {
			continue
		}
		switch {
		case entry.Type == models.SessionEntryTool && entry.Tool != nil:
			if !c.answer(entry.Tool.CallID) {
				continue
			}
			if err := c.session.SendToolResult(toolResult(entry.Tool)); err != nil {
				return false, err
			}
			asks = true
			if img := lastImage(entry.Tool.Result.Content); img != nil {
				picture = img
			}
		case entry.Type == models.SessionEntryUser && entry.User != nil:
			observed := entry.ID == observation
			if !observed && heard && byPerson(entry.User) {
				// The person said it into the session.
				continue
			}
			if img := lastImage(entry.User.Content); img != nil {
				picture = img
			}
			text := viewText(entry.User)
			if text == "" {
				continue
			}
			if !c.caps.TextTurns {
				if observed {
					// The picture shows the screen; its words can't go.
					continue
				}
				return false, &live.Error{Code: live.CodeInvalidRequest, Message: "this live model takes the person's words only as speech"}
			}
			if err := c.session.SendText(text); err != nil {
				return false, err
			}
			// The start screen is context for the turn the person ends;
			// words they did not say are a turn of their own.
			asks = asks || !observed
		}
	}
	if picture != nil {
		if err := c.sendPicture(*picture); err != nil {
			return false, err
		}
	}
	return asks, nil
}

// sendPicture sends a screenshot as the model takes one: an input item, a
// frame, or not at all.
func (c *Conversation) sendPicture(img live.Image) error {
	switch {
	case c.caps.ImageItems:
		return c.session.SendImage(img)
	case c.caps.MaxFPS > 0:
		return c.session.SendFrame(img)
	}
	return nil
}

// markSeen marks entry id seen and reports whether it was new.
func (c *Conversation) markSeen(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.seen[id] {
		return false
	}
	c.seen[id] = true
	return true
}

// answer reports whether callID is a call of the session waiting for its
// result, and marks it answered.
func (c *Conversation) answer(callID string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.pending[callID] {
		return false
	}
	delete(c.pending, callID)
	return true
}

// seeded ends a fresh session's seeding (its first step sent its delta)
// and reports whether the person's turn ended meanwhile.
func (c *Conversation) seeded() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	released := c.released
	c.seeding, c.released = false, false
	return released
}

// took records round as req's step: its assistant entry is the session's
// own, and its calls wait for results.
func (c *Conversation) took(req models.ModelStepRequest, r Round) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seeding, c.released = false, false
	c.seen[models.SessionEntryID(req.SessionID, models.AssistantEntryKey(req.StepID))] = true
	for _, call := range r.Calls {
		c.pending[call.ID] = true
	}
}

// byPerson reports whether a user entry holds a person's words (the Run's
// requester or another person), not an agent's or the host's.
func byPerson(user *models.UserEntryView) bool {
	return user.Author == nil || user.Author.Kind == models.EntryAuthorPerson
}

// viewText is a user entry's text, attributed as a step renders it.
func viewText(user *models.UserEntryView) string {
	text := partsText(user.Content)
	if text != "" && user.Author != nil && strings.TrimSpace(user.Author.Label) != "" {
		text = "[" + strings.TrimSpace(user.Author.Label) + "]\n" + text
	}
	return text
}

// toolResult is a tool entry's result for the session: its text and JSON
// parts (the picture goes separately).
func toolResult(tool *models.ToolEntryView) live.ToolResult {
	var texts []string
	var values []json.RawMessage
	for _, part := range tool.Result.Content {
		switch part.Type {
		case models.ContentPartText:
			texts = append(texts, part.Text)
			value, _ := json.Marshal(part.Text)
			values = append(values, value)
		case models.ContentPartJSON:
			values = append(values, part.Value)
		}
	}
	var output json.RawMessage
	switch {
	case len(values) == len(texts):
		output, _ = json.Marshal(strings.Join(texts, "\n"))
	case len(values) == 1:
		output = values[0]
	default:
		output, _ = json.Marshal(values)
	}
	return live.ToolResult{CallID: tool.CallID, Name: tool.Name, Output: output, Failed: tool.Result.IsError}
}

// lastImage is the last picture of parts with its bytes, nil without one.
func lastImage(parts []models.ContentPart) *live.Image {
	for i := len(parts) - 1; i >= 0; i-- {
		part := parts[i]
		if part.Type != models.ContentPartImage || part.DataBase64 == "" {
			continue
		}
		data, err := base64.StdEncoding.DecodeString(part.DataBase64)
		if err != nil {
			continue
		}
		return &live.Image{MIME: part.MediaType, Data: data}
	}
	return nil
}
