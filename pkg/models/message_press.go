package models

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"
)

// MessagePressKind names what a person pressed to send a message.
type MessagePressKind string

const (
	MessagePressApp    MessagePressKind = "app"    // a control in an app the Agent built
	MessagePressVisual MessagePressKind = "visual" // a card component of a visual (choice, quiz, form, poll, ...)
)

// MessagePressResult is the grade of a press that has one (a quiz answer).
type MessagePressResult string

const (
	MessagePressCorrect   MessagePressResult = "correct"
	MessagePressIncorrect MessagePressResult = "incorrect"
)

// Limits of a press. Label is a short action ("Rebuild now", "Chose Pro").
const (
	MaximumMessagePressIDBytes     = 128
	MaximumMessagePressTitleBytes  = 200
	MaximumMessagePressLabelBytes  = 160
	MaximumMessagePressValuesBytes = 16 << 10
)

// MessagePress says a person's message was sent by pressing something in an
// app or a visual rather than typed: where (the source artifact and its
// title), what (a short label) and the values it sent. Hosts show the
// message as a compact receipt from it; the Agent reads it as a line under
// the message text. It never changes the sender's authority.
type MessagePress struct {
	Kind        MessagePressKind   `json:"kind"`
	SourceID    string             `json:"sourceId"`
	SourceTitle string             `json:"sourceTitle,omitempty"`
	Label       string             `json:"label"`
	Values      json.RawMessage    `json:"values,omitempty"`
	Result      MessagePressResult `json:"result,omitempty"`
}

// Validate checks a press as stored on a message.
func (p *MessagePress) Validate() error {
	if p == nil {
		return nil
	}
	if p.Kind != MessagePressApp && p.Kind != MessagePressVisual {
		return fmt.Errorf("%w: press kind must be %q or %q", ErrInvalidConversation, MessagePressApp, MessagePressVisual)
	}
	if !IsValidOpaqueIdentifier(p.SourceID, MaximumMessagePressIDBytes) {
		return fmt.Errorf("%w: a press names its source artifact", ErrInvalidConversation)
	}
	if err := pressLine("source title", p.SourceTitle, MaximumMessagePressTitleBytes); err != nil {
		return err
	}
	if p.Label == "" {
		return fmt.Errorf("%w: a press needs a label", ErrInvalidConversation)
	}
	if err := pressLine("label", p.Label, MaximumMessagePressLabelBytes); err != nil {
		return err
	}
	if len(p.Values) > 0 {
		var object map[string]json.RawMessage
		if len(p.Values) > MaximumMessagePressValuesBytes || json.Unmarshal(p.Values, &object) != nil || object == nil {
			return fmt.Errorf("%w: press values must be a JSON object of at most %d KB", ErrInvalidConversation, MaximumMessagePressValuesBytes>>10)
		}
	}
	if p.Result != "" && p.Result != MessagePressCorrect && p.Result != MessagePressIncorrect {
		return fmt.Errorf("%w: press result must be %q or %q", ErrInvalidConversation, MessagePressCorrect, MessagePressIncorrect)
	}
	return nil
}

func pressLine(field, value string, limit int) error {
	if value != strings.TrimSpace(value) || len(value) > limit || !utf8.ValidString(value) || strings.ContainsAny(value, "\r\n") {
		return fmt.Errorf("%w: press %s must be one trimmed line of at most %d bytes", ErrInvalidConversation, field, limit)
	}
	return nil
}

// NormalizeMessagePress is the stored form of a request's press: one-line
// trimmed text and compact values. It returns a copy; nil stays nil.
func NormalizeMessagePress(in *MessagePress) *MessagePress {
	if in == nil {
		return nil
	}
	line := func(value string) string { return strings.Join(strings.Fields(value), " ") }
	out := &MessagePress{Kind: MessagePressKind(strings.TrimSpace(string(in.Kind))), SourceID: strings.TrimSpace(in.SourceID),
		SourceTitle: line(in.SourceTitle), Label: line(in.Label), Result: MessagePressResult(strings.TrimSpace(string(in.Result)))}
	if len(in.Values) > 0 {
		var compact bytes.Buffer
		if json.Compact(&compact, in.Values) == nil && compact.String() != "null" && compact.String() != "{}" {
			out.Values = compact.Bytes()
		} else if compact.Len() == 0 {
			out.Values = append(json.RawMessage(nil), in.Values...)
		}
	}
	return out
}

// CloneMessagePress copies a press.
func CloneMessagePress(in *MessagePress) *MessagePress {
	if in == nil {
		return nil
	}
	out := *in
	out.Values = append(json.RawMessage(nil), in.Values...)
	if len(out.Values) == 0 {
		out.Values = nil
	}
	return &out
}
