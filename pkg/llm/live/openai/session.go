package openai

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/axiom-studio/openseal/pkg/llm/live"
	"github.com/gorilla/websocket"
)

// serverEvent is a Realtime server event: only the fields read here.
type serverEvent struct {
	Type       string    `json:"type"`
	ItemID     string    `json:"item_id"`
	Delta      string    `json:"delta"`
	Transcript string    `json:"transcript"`
	Text       string    `json:"text"`
	CallID     string    `json:"call_id"`
	Name       string    `json:"name"`
	Arguments  string    `json:"arguments"`
	Error      *apiError `json:"error"`
	Response   *response `json:"response"`
}

type apiError struct {
	Type    string `json:"type"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

type response struct {
	ID            string `json:"id"`
	Status        string `json:"status"`
	StatusDetails *struct {
		Error *apiError `json:"error"`
	} `json:"status_details"`
	Usage *responseUsage `json:"usage"`
}

type tokenDetails struct {
	TextTokens  int64 `json:"text_tokens"`
	AudioTokens int64 `json:"audio_tokens"`
	ImageTokens int64 `json:"image_tokens"`
}

// responseUsage is one response's usage (response.done).
type responseUsage struct {
	InputTokens       int64 `json:"input_tokens"`
	OutputTokens      int64 `json:"output_tokens"`
	InputTokenDetails struct {
		tokenDetails
		CachedTokens        int64        `json:"cached_tokens"`
		CachedTokensDetails tokenDetails `json:"cached_tokens_details"`
	} `json:"input_token_details"`
}

func (u responseUsage) usage() live.Usage {
	in := u.InputTokenDetails
	return live.Usage{
		InputTokens:       u.InputTokens,
		OutputTokens:      u.OutputTokens,
		CachedTokens:      in.CachedTokens,
		TextInTokens:      in.TextTokens,
		AudioInTokens:     in.AudioTokens,
		ImageTokens:       in.ImageTokens,
		CachedAudioTokens: in.CachedTokensDetails.AudioTokens,
		CachedImageTokens: in.CachedTokensDetails.ImageTokens,
	}
}

// mapError maps an OpenAI error to a stable code. Realtime error events
// don't end the session (OpenAI closes the socket when it does), so they
// are recoverable, except an expired session and failed auth.
func mapError(e *apiError) *live.Error {
	if e == nil {
		return &live.Error{Code: live.CodeProviderError, Message: "unknown error", Recoverable: true}
	}
	message := e.Message
	if e.Code != "" {
		message = e.Code + ": " + message
	}
	le := &live.Error{Code: live.CodeProviderError, Message: message, Recoverable: true}
	switch {
	case e.Code == "session_expired":
		le.Code, le.Recoverable = live.CodeTimeLimit, false
	case e.Type == "authentication_error" || e.Code == "invalid_api_key":
		le.Code, le.Recoverable = live.CodeAuth, false
	case e.Type == "rate_limit_error" || e.Code == "rate_limit_exceeded" || e.Code == "insufficient_quota":
		le.Code = live.CodeProviderUnavailable
	case e.Type == "invalid_request_error":
		le.Code = live.CodeInvalidRequest
	}
	return le
}

type session struct {
	conn   *websocket.Conn
	caps   live.Caps
	events chan live.Event

	writeMu sync.Mutex // serializes writes

	closing    chan struct{}
	closeOnce  sync.Once
	readerDone chan struct{}

	mu sync.Mutex
	up upsampler
	// uncommitted: audio went up since the last commit. Committing an
	// empty buffer is an error, so EndTurn commits only then.
	uncommitted bool
	muted       bool
	usage       live.Usage
}

func start(conn *websocket.Conn, turns live.Turns) *session {
	s := &session{conn: conn, caps: capsFor(turns), events: make(chan live.Event, 256), closing: make(chan struct{}), readerDone: make(chan struct{})}
	go s.read()
	return s
}

func (s *session) Caps() live.Caps           { return s.caps }
func (s *session) Events() <-chan live.Event { return s.events }

func (s *session) over() bool {
	select {
	case <-s.readerDone:
		return true
	case <-s.closing:
		return true
	default:
		return false
	}
}

func (s *session) write(frames ...map[string]any) error {
	if s.over() {
		return live.ErrClosed
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	for _, f := range frames {
		data, err := json.Marshal(f)
		if err != nil {
			return &live.Error{Code: live.CodeInvalidRequest, Message: err.Error(), Recoverable: true}
		}
		_ = s.conn.SetWriteDeadline(time.Now().Add(writeWait))
		if err := s.conn.WriteMessage(websocket.TextMessage, data); err != nil {
			return &live.Error{Code: live.CodeConnectionLost, Message: err.Error()}
		}
	}
	return nil
}

// SendAudio resamples the person's 16 kHz audio to 24 kHz and appends it;
// while muted it is dropped.
func (s *session) SendAudio(pcm []byte) error {
	if s.over() {
		return live.ErrClosed
	}
	s.mu.Lock()
	if s.muted {
		s.mu.Unlock()
		return nil
	}
	out := s.up.push(pcm)
	if len(out) > 0 {
		s.uncommitted = true
	}
	s.mu.Unlock()
	if len(out) == 0 {
		return nil
	}
	return s.write(map[string]any{"type": "input_audio_buffer.append", "audio": base64.StdEncoding.EncodeToString(out)})
}

func (s *session) Mute(on bool) error {
	if s.over() {
		return live.ErrClosed
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.muted = on
	// Audio after a mute doesn't continue the audio before it.
	s.up = upsampler{}
	return nil
}

func (s *session) SendFrame(live.Image) error { return live.ErrUnsupported }

func (s *session) SendImage(img live.Image) error {
	url := "data:" + img.MIME + ";base64," + base64.StdEncoding.EncodeToString(img.Data)
	return s.write(userMessage(map[string]any{"type": "input_image", "image_url": url}))
}

func (s *session) SendText(text string) error {
	return s.write(userMessage(map[string]any{"type": "input_text", "text": text}))
}

func userMessage(part map[string]any) map[string]any {
	return map[string]any{"type": "conversation.item.create", "item": map[string]any{
		"type": "message", "role": "user", "content": []map[string]any{part},
	}}
}

// SendToolResult adds the call's output; it does not ask for a response.
// OpenAI takes the output as a string: a JSON string is sent as its text,
// any other JSON value as its JSON text.
func (s *session) SendToolResult(r live.ToolResult) error {
	output := string(r.Output)
	var text string
	if json.Unmarshal(r.Output, &text) == nil {
		output = text
	}
	return s.write(map[string]any{"type": "conversation.item.create", "item": map[string]any{
		"type": "function_call_output", "call_id": r.CallID, "output": output,
	}})
}

// EndTurn asks for a response. With manual turns it commits the person's
// audio first, if any went up since the last commit; with automatic turns
// the server's VAD already committed it, and a commit here would cut the
// person's next words into a turn of their own.
func (s *session) EndTurn() error {
	if s.caps.AutoTurns {
		return s.write(map[string]any{"type": "response.create"})
	}
	s.mu.Lock()
	commit := s.uncommitted
	s.uncommitted = false
	s.up = upsampler{}
	s.mu.Unlock()
	frames := []map[string]any{{"type": "response.create"}}
	if commit {
		frames = append([]map[string]any{{"type": "input_audio_buffer.commit"}}, frames...)
	}
	return s.write(frames...)
}

func (s *session) emit(e live.Event) {
	select {
	case s.events <- e:
	case <-s.closing:
	}
}

func (s *session) read() {
	defer func() {
		_ = s.conn.Close()
		close(s.readerDone)
		close(s.events)
	}()
	for {
		_, data, err := s.conn.ReadMessage()
		if err != nil {
			if !s.over() {
				s.emit(live.Event{Kind: live.EventError, Err: &live.Error{Code: live.CodeConnectionLost, Message: err.Error()}})
			}
			return
		}
		var e serverEvent
		if json.Unmarshal(data, &e) != nil || e.Type == "" {
			continue
		}
		if !s.handle(e) {
			return
		}
	}
}

// handle maps one event; false ends the session.
func (s *session) handle(e serverEvent) bool {
	switch e.Type {
	case "conversation.item.input_audio_transcription.delta":
		s.emit(live.Event{Kind: live.EventTranscript, ItemID: e.ItemID, Text: e.Delta})
	case "conversation.item.input_audio_transcription.completed":
		s.emit(live.Event{Kind: live.EventTranscript, ItemID: e.ItemID, Text: strings.TrimSpace(e.Transcript), Final: true})
	case "response.output_text.delta":
		s.emit(live.Event{Kind: live.EventText, ItemID: e.ItemID, Text: e.Delta})
	case "response.output_text.done":
		s.emit(live.Event{Kind: live.EventText, ItemID: e.ItemID, Text: e.Text, Final: true})
	case "response.function_call_arguments.done":
		args := json.RawMessage(e.Arguments)
		if !json.Valid(args) {
			args = json.RawMessage(`{}`)
		}
		s.emit(live.Event{Kind: live.EventToolCall, ItemID: e.ItemID, Call: &live.ToolCall{ID: e.CallID, Name: e.Name, Arguments: args}})
	case "input_audio_buffer.speech_started":
		s.emit(live.Event{Kind: live.EventSpeechStarted, ItemID: e.ItemID})
	case "input_audio_buffer.speech_stopped":
		s.emit(live.Event{Kind: live.EventSpeechStopped, ItemID: e.ItemID})
	case "response.done":
		s.responseDone(e.Response)
	case "error":
		le := mapError(e.Error)
		s.emit(live.Event{Kind: live.EventError, Err: le})
		return le.Recoverable
	}
	return true
}

// responseDone adds the response's usage to the session's and reports a
// failed response as a recoverable error before it.
func (s *session) responseDone(r *response) {
	if r == nil {
		r = &response{}
	}
	if r.Status == "failed" {
		var cause *apiError
		if r.StatusDetails != nil {
			cause = r.StatusDetails.Error
		}
		le := mapError(cause)
		le.Recoverable = true
		s.emit(live.Event{Kind: live.EventError, ItemID: r.ID, Err: le})
	}
	s.mu.Lock()
	if r.Usage != nil {
		s.usage = s.usage.Add(r.Usage.usage())
	}
	u := s.usage
	s.mu.Unlock()
	s.emit(live.Event{Kind: live.EventResponseDone, ItemID: r.ID, Usage: &u})
}

// Close closes the socket (Realtime has no end-of-session event) and
// returns the usage summed over every response.
func (s *session) Close(ctx context.Context) (live.Usage, error) {
	s.closeOnce.Do(func() {
		close(s.closing)
		s.writeMu.Lock()
		_ = s.conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(time.Second))
		s.writeMu.Unlock()
		_ = s.conn.Close()
	})
	wait := time.NewTimer(closeWait)
	defer wait.Stop()
	select {
	case <-s.readerDone:
	case <-ctx.Done():
	case <-wait.C:
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.usage, nil
}
