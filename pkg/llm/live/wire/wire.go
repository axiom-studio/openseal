// Package wire is the model gateway's one live protocol: what a client and
// the gateway say over a live socket, and the request that opens one.
//
// Event names are OpenAI Realtime GA's; our additions are
// input_video_frame.append, input_audio.mute, session.usage.updated,
// session.reconnecting and session.closed, and the capabilities on
// session.created. The gateway reads client events into a live.Session
// (Apply) and writes the session's events back (EncodeEvent); a client
// (live/relay) does the reverse with the Client* builders and DecodeEvent.
//
// Replies are text only: there is no output audio event.
package wire

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/axiom-studio/openseal/pkg/llm/live"
)

// Paths under the gateway's base URL (…/rest/v1/llm-gateway/v1).
const (
	// SessionsPath opens a session: POST SessionRequest, answered with a
	// Ticket. It is authenticated with a live grant.
	SessionsPath = "/live/sessions"
	// SocketPath is the live socket; the client connects with the
	// ticket's token as a bearer credential.
	SocketPath = "/live"
)

// SessionRequest opens a session. The config is the gateway's from then
// on: a client can't change it on the socket. Its turns field picks push
// to talk or the provider's turn detection, which then reports
// input_audio_buffer.speech_started and speech_stopped.
type SessionRequest = live.Config

// Ticket is a session the gateway opened for one client connection.
type Ticket struct {
	// Token is single use and must be presented within ExpiresIn seconds.
	Token     string `json:"token"`
	URL       string `json:"url"`
	ExpiresIn int    `json:"expires_in"`
	// Capabilities are the session model's.
	Capabilities live.Caps `json:"capabilities"`
}

// Client event types.
const (
	TypeAudioAppend = "input_audio_buffer.append"
	TypeAudioCommit = "input_audio_buffer.commit"
	TypeResponse    = "response.create"
	TypeFrame       = "input_video_frame.append"
	TypeMute        = "input_audio.mute"
	TypeItemCreate  = "conversation.item.create"
	TypeClose       = "session.close"
	// TypeSessionUpdate is refused: the config is the gateway's.
	TypeSessionUpdate = "session.update"
)

// Server event types.
const (
	TypeSessionCreated      = "session.created"
	TypeTranscriptDelta     = "conversation.item.input_audio_transcription.delta"
	TypeTranscriptCompleted = "conversation.item.input_audio_transcription.completed"
	TypeTextDelta           = "response.output_text.delta"
	TypeTextDone            = "response.output_text.done"
	TypeCallDone            = "response.function_call_arguments.done"
	TypeSpeechStarted       = "input_audio_buffer.speech_started"
	TypeSpeechStopped       = "input_audio_buffer.speech_stopped"
	TypeResponseDone        = "response.done"
	TypeUsage               = "session.usage.updated"
	TypeReconnecting        = "session.reconnecting"
	TypeError               = "error"
	TypeSessionClosed       = "session.closed"
)

// Item types of conversation.item.create.
const (
	ItemCallOutput = "function_call_output"
	ItemMessage    = "message"
	PartImage      = "input_image"
	PartText       = "input_text"
)

// Message is every event on the socket, both ways: only the fields its
// type uses are set.
type Message struct {
	Type    string `json:"type"`
	EventID string `json:"event_id,omitempty"`

	// input_audio_buffer.append: base64 16 kHz s16le mono PCM.
	Audio string `json:"audio,omitempty"`
	// input_video_frame.append: a base64 picture and its type.
	Image string `json:"image,omitempty"`
	MIME  string `json:"mime_type,omitempty"`
	// input_audio.mute
	Muted *bool `json:"muted,omitempty"`
	// conversation.item.create
	Item *Item `json:"item,omitempty"`

	// session.created
	Session      *SessionInfo `json:"session,omitempty"`
	Capabilities *live.Caps   `json:"capabilities,omitempty"`

	ItemID     string `json:"item_id,omitempty"`
	Delta      string `json:"delta,omitempty"`
	Transcript string `json:"transcript,omitempty"`
	Text       string `json:"text,omitempty"`
	// response.function_call_arguments.done
	CallID    string `json:"call_id,omitempty"`
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments,omitempty"`
	// response.done, session.usage.updated, session.closed: the session's
	// cumulative usage, normalized.
	Usage *live.Usage `json:"usage,omitempty"`
	// error
	Error *live.Error `json:"error,omitempty"`
}

// SessionInfo names the session's model.
type SessionInfo struct {
	ID    string `json:"id,omitempty"`
	Model string `json:"model"`
}

// Item is a conversation item a client adds.
type Item struct {
	Type string `json:"type"`
	// function_call_output
	CallID string `json:"call_id,omitempty"`
	Name   string `json:"name,omitempty"`
	Output string `json:"output,omitempty"`
	Failed bool   `json:"failed,omitempty"`
	// message
	Role    string `json:"role,omitempty"`
	Content []Part `json:"content,omitempty"`
}

// Part is a part of a message item.
type Part struct {
	Type string `json:"type"`
	// input_image: a data URL.
	ImageURL string `json:"image_url,omitempty"`
	Text     string `json:"text,omitempty"`
}

func encode(m Message) []byte {
	data, err := json.Marshal(m)
	if err != nil {
		// Message has only marshalable fields.
		panic(err)
	}
	return data
}

// Decode reads one socket message.
func Decode(data []byte) (Message, error) {
	var m Message
	if err := json.Unmarshal(data, &m); err != nil {
		return Message{}, fmt.Errorf("live wire: %w", err)
	}
	if m.Type == "" {
		return Message{}, errors.New("live wire: message has no type")
	}
	return m, nil
}

// Client builders: the events a client sends.

func ClientAudio(pcm []byte) []byte {
	return encode(Message{Type: TypeAudioAppend, Audio: base64.StdEncoding.EncodeToString(pcm)})
}

func ClientCommit() []byte { return encode(Message{Type: TypeAudioCommit}) }

func ClientResponse() []byte { return encode(Message{Type: TypeResponse}) }

func ClientFrame(img live.Image) []byte {
	return encode(Message{Type: TypeFrame, MIME: img.MIME, Image: base64.StdEncoding.EncodeToString(img.Data)})
}

func ClientMute(on bool) []byte { return encode(Message{Type: TypeMute, Muted: &on}) }

func ClientImage(img live.Image) []byte {
	return encode(Message{Type: TypeItemCreate, Item: &Item{Type: ItemMessage, Role: "user", Content: []Part{{Type: PartImage, ImageURL: DataURL(img)}}}})
}

func ClientText(text string) []byte {
	return encode(Message{Type: TypeItemCreate, Item: &Item{Type: ItemMessage, Role: "user", Content: []Part{{Type: PartText, Text: text}}}})
}

func ClientToolResult(r live.ToolResult) []byte {
	return encode(Message{Type: TypeItemCreate, Item: &Item{Type: ItemCallOutput, CallID: r.CallID, Name: r.Name, Output: string(r.Output), Failed: r.Failed}})
}

func ClientClose() []byte { return encode(Message{Type: TypeClose}) }

// DataURL is img as a data: URL.
func DataURL(img live.Image) string {
	return "data:" + img.MIME + ";base64," + base64.StdEncoding.EncodeToString(img.Data)
}

// ParseDataURL reads a base64 data: URL of an image.
func ParseDataURL(value string) (live.Image, error) {
	rest, ok := strings.CutPrefix(value, "data:")
	if !ok {
		return live.Image{}, errors.New("live wire: image is not a data URL")
	}
	mime, data, ok := strings.Cut(rest, ";base64,")
	if !ok || !strings.HasPrefix(mime, "image/") {
		return live.Image{}, errors.New("live wire: image data URL is not base64 image data")
	}
	raw, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		return live.Image{}, fmt.Errorf("live wire: image data: %w", err)
	}
	return live.Image{MIME: mime, Data: raw}, nil
}

// ErrClose is returned by Apply for session.close: the client is done.
var ErrClose = errors.New("live wire: client closed the session")

// Apply runs one client event on s (the gateway's side). session.update and
// unknown events are refused with an invalid_request error.
func Apply(s live.Session, m Message) error {
	switch m.Type {
	case TypeAudioAppend:
		pcm, err := base64.StdEncoding.DecodeString(m.Audio)
		if err != nil {
			return invalid("audio is not base64")
		}
		return s.SendAudio(pcm)
	case TypeAudioCommit:
		// Committing is half of ending a turn; the turn ends on
		// response.create, which a client always sends after it.
		return nil
	case TypeResponse:
		return s.EndTurn()
	case TypeFrame:
		data, err := base64.StdEncoding.DecodeString(m.Image)
		if err != nil {
			return invalid("frame is not base64")
		}
		return s.SendFrame(live.Image{MIME: m.MIME, Data: data})
	case TypeMute:
		if m.Muted == nil {
			return invalid("mute needs muted")
		}
		return s.Mute(*m.Muted)
	case TypeItemCreate:
		return applyItem(s, m.Item)
	case TypeClose:
		return ErrClose
	case TypeSessionUpdate:
		return invalid("the session's config is the gateway's and can't be updated")
	}
	return invalid("unknown event " + m.Type)
}

func applyItem(s live.Session, item *Item) error {
	if item == nil {
		return invalid("conversation.item.create needs an item")
	}
	switch item.Type {
	case ItemCallOutput:
		if item.CallID == "" {
			return invalid("function_call_output needs call_id")
		}
		output := json.RawMessage(item.Output)
		if !json.Valid(output) {
			// A plain-text output is sent as a JSON string.
			quoted, _ := json.Marshal(item.Output)
			output = quoted
		}
		return s.SendToolResult(live.ToolResult{CallID: item.CallID, Name: item.Name, Output: output, Failed: item.Failed})
	case ItemMessage:
		for _, part := range item.Content {
			var err error
			switch part.Type {
			case PartImage:
				var img live.Image
				if img, err = ParseDataURL(part.ImageURL); err != nil {
					return invalid(err.Error())
				}
				err = s.SendImage(img)
			case PartText:
				err = s.SendText(part.Text)
			default:
				err = invalid("unknown content part " + part.Type)
			}
			if err != nil {
				return err
			}
		}
		return nil
	}
	return invalid("unknown item " + item.Type)
}

func invalid(message string) error {
	return &live.Error{Code: live.CodeInvalidRequest, Message: message, Recoverable: true}
}

// Server side: the session's events as the gateway sends them.

// SessionCreated is the first event on a socket.
func SessionCreated(id, model string, caps live.Caps) []byte {
	return encode(Message{Type: TypeSessionCreated, Session: &SessionInfo{ID: id, Model: model}, Capabilities: &caps})
}

// SessionClosed is the last event on a socket, with the final usage.
func SessionClosed(usage live.Usage) []byte {
	return encode(Message{Type: TypeSessionClosed, Usage: &usage})
}

// ErrorEvent is an error event.
func ErrorEvent(e *live.Error) []byte { return encode(Message{Type: TypeError, Error: e}) }

// EncodeEvent is e as the gateway sends it.
func EncodeEvent(e live.Event) []byte {
	m := Message{ItemID: e.ItemID}
	switch e.Kind {
	case live.EventTranscript:
		m.Type = TypeTranscriptDelta
		m.Delta = e.Text
		if e.Final {
			m.Type, m.Delta, m.Transcript = TypeTranscriptCompleted, "", e.Text
		}
	case live.EventText:
		m.Type = TypeTextDelta
		m.Delta = e.Text
		if e.Final {
			m.Type, m.Delta, m.Text = TypeTextDone, "", e.Text
		}
	case live.EventToolCall:
		m.Type = TypeCallDone
		if e.Call != nil {
			m.CallID, m.Name, m.Arguments = e.Call.ID, e.Call.Name, string(e.Call.Arguments)
		}
	case live.EventSpeechStarted:
		m.Type = TypeSpeechStarted
	case live.EventSpeechStopped:
		m.Type = TypeSpeechStopped
	case live.EventResponseDone:
		m.Type, m.Usage = TypeResponseDone, e.Usage
	case live.EventUsage:
		m.Type, m.Usage = TypeUsage, e.Usage
	case live.EventReconnecting:
		m.Type = TypeReconnecting
	case live.EventError:
		m.Type, m.Error = TypeError, e.Err
	default:
		m.Type = TypeError
		m.Error = &live.Error{Code: live.CodeProviderError, Message: "unknown event " + e.Kind.String(), Recoverable: true}
	}
	return encode(m)
}

// DecodeEvent is a server message as a session event (the client's side);
// ok is false for messages that are not session events (session.created,
// session.closed).
func DecodeEvent(m Message) (e live.Event, ok bool) {
	e.ItemID = m.ItemID
	switch m.Type {
	case TypeTranscriptDelta:
		e.Kind, e.Text = live.EventTranscript, m.Delta
	case TypeTranscriptCompleted:
		e.Kind, e.Text, e.Final = live.EventTranscript, m.Transcript, true
	case TypeTextDelta:
		e.Kind, e.Text = live.EventText, m.Delta
	case TypeTextDone:
		e.Kind, e.Text, e.Final = live.EventText, m.Text, true
	case TypeCallDone:
		e.Kind = live.EventToolCall
		e.Call = &live.ToolCall{ID: m.CallID, Name: m.Name, Arguments: json.RawMessage(m.Arguments)}
	case TypeSpeechStarted:
		e.Kind = live.EventSpeechStarted
	case TypeSpeechStopped:
		e.Kind = live.EventSpeechStopped
	case TypeResponseDone:
		e.Kind, e.Usage = live.EventResponseDone, m.Usage
	case TypeUsage:
		e.Kind, e.Usage = live.EventUsage, m.Usage
	case TypeReconnecting:
		e.Kind = live.EventReconnecting
	case TypeError:
		e.Kind, e.Err = live.EventError, m.Error
		if e.Err == nil {
			e.Err = &live.Error{Code: live.CodeProviderError}
		}
	default:
		return live.Event{}, false
	}
	return e, true
}
