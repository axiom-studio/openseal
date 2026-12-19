// Package live is one open session with a live model: the person's audio
// and the screen go in, the model's text and tool calls come out, and the
// caller answers each call on the same session.
//
// Every live provider sits behind Session; callers branch on Caps, never on
// the provider. An operation a model can't do returns ErrUnsupported and is
// never emulated. Replies are text only: a model that always speaks (Gemini
// Live Duplex) has its audio dropped by its adapter and its own transcript
// of what it said is the reply text.
//
// The adapters live in the provider subpackages (live/openai, live/gemini)
// and the session over our gateway in live/relay; llm/connect picks one.
package live

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

// ErrUnsupported is returned by an operation the session's model can't do.
var ErrUnsupported = errors.New("live: not supported by this model")

// ErrClosed is returned by an operation on a session that has ended.
var ErrClosed = errors.New("live: session closed")

// Session is one open live model session; safe for concurrent use.
type Session interface {
	// SendAudio sends the person's mic audio: 16 kHz s16le mono PCM. The
	// adapter converts it to the provider's rate.
	SendAudio(pcm []byte) error
	// SendFrame sends one screen frame; ErrUnsupported when Caps.MaxFPS is 0.
	// Frames faster than Caps.MaxFPS are dropped by the adapter.
	SendFrame(f Image) error
	// SendImage adds one screenshot to the conversation as an input item;
	// ErrUnsupported unless Caps.ImageItems.
	SendImage(img Image) error
	// SendToolResult answers a ToolCall.
	SendToolResult(r ToolResult) error
	// SendText adds a written line from the person; ErrUnsupported unless
	// Caps.TextTurns.
	SendText(text string) error
	// EndTurn asks for the model's reply, ending the person's turn first
	// unless the session detects it (Caps.AutoTurns); ErrUnsupported
	// unless Caps.ManualTurns.
	EndTurn() error
	// Mute stops (true) or resumes the person's audio. A full-duplex model
	// gets silence while muted, so its stream stays unbroken.
	Mute(on bool) error
	// Events is the session's output, closed when the session ends.
	Events() <-chan Event
	Caps() Caps
	// Close ends the session and returns the provider's final usage.
	Close(ctx context.Context) (Usage, error)
}

// Dialer opens sessions.
type Dialer interface {
	Dial(ctx context.Context, c Config) (Session, error)
}

// Config is how a session starts; the session keeps it for its life.
type Config struct {
	// Model is the provider's model id (gemini-live-duplex-1,
	// gpt-realtime-2.1); over the gateway, the gateway's model name.
	Model        string `json:"model"`
	Instructions string `json:"instructions,omitempty"`
	Tools        []Tool `json:"tools,omitempty"`
	// History seeds the session silently: what was said before it.
	History []Turn `json:"history,omitempty"`
	// Turns is who finds where the person's turn ends.
	Turns Turns `json:"turns,omitempty"`
}

// Turns is how a session finds the end of the person's turn.
type Turns string

const (
	// TurnsManual is push to talk: EndTurn ends the person's turn.
	TurnsManual Turns = ""
	// TurnsAuto is hands free: the provider's voice activity detection
	// finds where the person starts and stops talking and reports it as
	// EventSpeechStarted and EventSpeechStopped. The caller still decides
	// when the model answers (EndTurn), so detection alone never makes
	// the model speak over a step in progress.
	TurnsAuto Turns = "auto"
)

// Validate refuses a value no adapter knows rather than guessing a mode.
func (t Turns) Validate() error {
	switch t {
	case TurnsManual, TurnsAuto:
		return nil
	}
	return &Error{Code: CodeInvalidRequest, Message: fmt.Sprintf("unknown turns %q", string(t))}
}

// Tool is a function the model may call.
type Tool struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	// Parameters is a JSON Schema object.
	Parameters json.RawMessage `json:"parameters,omitempty"`
}

// Turn is one line of seed history.
type Turn struct {
	FromPerson bool   `json:"fromPerson,omitempty"`
	Text       string `json:"text"`
}

// Image is one picture: a screen frame or a screenshot.
type Image struct {
	MIME string // image/jpeg or image/png
	Data []byte
}

// Caps is what a session's model can do.
type Caps struct {
	// FullDuplex: the model owns turn-taking and may act while the person
	// talks.
	FullDuplex bool `json:"full_duplex"`
	// ManualTurns: EndTurn asks for the reply (and ends the person's turn
	// unless AutoTurns).
	ManualTurns bool `json:"manual_turns"`
	// AutoTurns: the session runs automatic turn detection and reports
	// where the person stops talking (EventSpeechStopped).
	AutoTurns bool `json:"auto_turns"`
	// TextTurns: SendText.
	TextTurns bool `json:"text_turns"`
	// SyncTools: the model waits for each call's result before it goes on.
	SyncTools bool `json:"sync_tools"`
	// ImageItems: SendImage.
	ImageItems bool `json:"image_items"`
	// MaxFPS bounds SendFrame; 0 = no frames.
	MaxFPS float64 `json:"max_fps"`
}

// EventKind is what an Event carries.
type EventKind int

const (
	// EventTranscript is the person's speech as the model heard it.
	EventTranscript EventKind = iota + 1
	// EventText is the model's reply text.
	EventText
	// EventToolCall is a call the caller runs and answers with
	// SendToolResult.
	EventToolCall
	// EventSpeechStarted and EventSpeechStopped: the model heard the
	// person start and stop talking.
	EventSpeechStarted
	EventSpeechStopped
	// EventResponseDone ends one model response: its calls and text are
	// all out. Usage carries the session's usage so far when the provider
	// reports it with the response.
	EventResponseDone
	// EventUsage is the session's cumulative usage.
	EventUsage
	// EventReconnecting: the provider is moving the session to a new
	// connection; nothing sent meanwhile is lost to the caller's view, but
	// audio and frames sent during it may be.
	EventReconnecting
	// EventError is a failure; the session ends after it unless Err says
	// it is Recoverable.
	EventError
)

func (k EventKind) String() string {
	switch k {
	case EventTranscript:
		return "transcript"
	case EventText:
		return "text"
	case EventToolCall:
		return "tool_call"
	case EventSpeechStarted:
		return "speech_started"
	case EventSpeechStopped:
		return "speech_stopped"
	case EventResponseDone:
		return "response_done"
	case EventUsage:
		return "usage"
	case EventReconnecting:
		return "reconnecting"
	case EventError:
		return "error"
	}
	return fmt.Sprintf("event(%d)", int(k))
}

// Event is one thing the session produced.
type Event struct {
	Kind EventKind
	// ItemID groups the deltas of one transcript or reply text.
	ItemID string
	// Text is a delta, or the whole text when Final.
	Text  string
	Final bool
	Call  *ToolCall
	Usage *Usage
	Err   *Error
}

// ToolCall is one call the model made.
type ToolCall struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

// ToolResult answers a ToolCall. Output is a JSON value; an image the call
// produced goes separately with SendImage or SendFrame.
type ToolResult struct {
	CallID string          `json:"call_id"`
	Name   string          `json:"name,omitempty"`
	Output json.RawMessage `json:"output"`
	Failed bool            `json:"failed,omitempty"`
}

// Usage is a session's cumulative usage as its provider reports it.
type Usage struct {
	// Seconds and VideoSeconds are connected time of a duration-billed
	// model: seconds with only audio, and seconds with a screen frame.
	Seconds      float64 `json:"seconds,omitempty"`
	VideoSeconds float64 `json:"video_seconds,omitempty"`
	// Token counts; input counts include the cached ones.
	InputTokens    int64 `json:"input_tokens,omitempty"`
	CachedTokens   int64 `json:"cached_tokens,omitempty"`
	OutputTokens   int64 `json:"output_tokens,omitempty"`
	ThinkingTokens int64 `json:"thinking_tokens,omitempty"`
	// The input tokens by modality, where the provider splits them.
	AudioInTokens int64 `json:"audio_in_tokens,omitempty"`
	ImageTokens   int64 `json:"image_tokens,omitempty"`
	TextInTokens  int64 `json:"text_in_tokens,omitempty"`
	// CachedAudioTokens and CachedImageTokens are the cached part of the
	// audio and image input.
	CachedAudioTokens int64 `json:"cached_audio_tokens,omitempty"`
	CachedImageTokens int64 `json:"cached_image_tokens,omitempty"`
}

// Add returns u with v's counts added: per-response usage summed into a
// session's.
func (u Usage) Add(v Usage) Usage {
	u.Seconds += v.Seconds
	u.VideoSeconds += v.VideoSeconds
	u.InputTokens += v.InputTokens
	u.CachedTokens += v.CachedTokens
	u.OutputTokens += v.OutputTokens
	u.ThinkingTokens += v.ThinkingTokens
	u.AudioInTokens += v.AudioInTokens
	u.ImageTokens += v.ImageTokens
	u.TextInTokens += v.TextInTokens
	u.CachedAudioTokens += v.CachedAudioTokens
	u.CachedImageTokens += v.CachedImageTokens
	return u
}

// Error is a session failure with a stable code.
type Error struct {
	// Code is stable: provider_unavailable, provider_error,
	// live_sessions_full, insufficient_credits, session_time_limit_exceeded,
	// auth_error, invalid_request, connection_lost.
	Code    string `json:"code"`
	Message string `json:"message"`
	// Recoverable: the session goes on after it.
	Recoverable bool `json:"recoverable,omitempty"`
}

func (e *Error) Error() string {
	if e.Message == "" {
		return "live: " + e.Code
	}
	return "live: " + e.Code + ": " + e.Message
}

// Error codes.
const (
	CodeProviderUnavailable = "provider_unavailable"
	CodeProviderError       = "provider_error"
	CodeSessionsFull        = "live_sessions_full"
	CodeInsufficientCredits = "insufficient_credits"
	CodeTimeLimit           = "session_time_limit_exceeded"
	CodeAuth                = "auth_error"
	CodeInvalidRequest      = "invalid_request"
	CodeConnectionLost      = "connection_lost"
)
