// Package openai is the live.Session of OpenAI's Realtime API (GA,
// gpt-realtime-2.1) over its WebSocket.
//
// Sessions are text out and the caller asks for every response: it streams
// mic audio, adds screenshots and tool results as conversation items, and
// calls EndTurn. With manual turns EndTurn commits the audio first; with
// automatic turns the server's voice activity detection commits it where
// the person stops talking, and EndTurn only asks for the response.
// Nothing is sent on the caller's behalf: after tool results the caller
// sends any images and then EndTurn.
package openai

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/axiom-studio/openseal/pkg/llm/live"
	"github.com/gorilla/websocket"
)

// DefaultBaseURL is OpenAI's API root; the socket is its ws(s) form plus
// /realtime.
const DefaultBaseURL = "https://api.openai.com/v1"

// DefaultTranscribeModel transcribes the person's audio for the
// transcript events; the realtime model hears the audio itself.
const DefaultTranscribeModel = "gpt-transcribe"

const (
	frameLimit  = 4 << 20
	writeWait   = 10 * time.Second
	connectWait = 10 * time.Second
	// closeWait bounds Close's wait for the reader once the socket is
	// closed.
	closeWait = 2 * time.Second
	// inputRate is the PCM rate the session is configured for; the
	// caller's audio is 16 kHz.
	inputRate = 24000
)

// Dialer opens Realtime sessions.
type Dialer struct {
	APIKey string
	// BaseURL defaults to DefaultBaseURL.
	BaseURL string
	// TranscribeModel defaults to DefaultTranscribeModel.
	TranscribeModel string
	// WS connects the socket; nil uses a dialer with a 10 s handshake.
	WS *websocket.Dialer
}

func capsFor(turns live.Turns) live.Caps {
	return live.Caps{ManualTurns: true, AutoTurns: turns == live.TurnsAuto, TextTurns: true, SyncTools: true, ImageItems: true}
}

func (d *Dialer) socketURL(model string) string {
	base := strings.TrimRight(d.BaseURL, "/")
	if base == "" {
		base = DefaultBaseURL
	}
	switch {
	case strings.HasPrefix(base, "https://"):
		base = "wss://" + strings.TrimPrefix(base, "https://")
	case strings.HasPrefix(base, "http://"):
		base = "ws://" + strings.TrimPrefix(base, "http://")
	}
	return base + "/realtime?model=" + url.QueryEscape(model)
}

func (d *Dialer) wsDialer() *websocket.Dialer {
	if d.WS != nil {
		return d.WS
	}
	return &websocket.Dialer{HandshakeTimeout: 10 * time.Second}
}

// Dial connects, configures the session and seeds its history; it returns
// once OpenAI has accepted the configuration.
func (d *Dialer) Dial(ctx context.Context, c live.Config) (live.Session, error) {
	if err := c.Turns.Validate(); err != nil {
		return nil, err
	}
	conn, resp, err := d.wsDialer().DialContext(ctx, d.socketURL(c.Model), http.Header{"Authorization": {"Bearer " + d.APIKey}})
	if err != nil {
		code := live.CodeProviderUnavailable
		if resp != nil && (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden) {
			code = live.CodeAuth
		}
		return nil, &live.Error{Code: code, Message: "connect realtime: " + err.Error()}
	}
	conn.SetReadLimit(frameLimit)
	deadline := time.Now().Add(connectWait)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	_ = conn.SetReadDeadline(deadline)
	if err := d.setup(conn, c); err != nil {
		_ = conn.Close()
		return nil, err
	}
	_ = conn.SetReadDeadline(time.Time{})
	return start(conn, c.Turns), nil
}

func (d *Dialer) setup(conn *websocket.Conn, c live.Config) error {
	if _, err := awaitEvent(conn, "session.created"); err != nil {
		return err
	}
	update, err := json.Marshal(d.sessionUpdate(c))
	if err != nil {
		return &live.Error{Code: live.CodeInvalidRequest, Message: "session config: " + err.Error()}
	}
	frames := [][]byte{update}
	for _, turn := range c.History {
		item, err := json.Marshal(historyItem(turn))
		if err != nil {
			return &live.Error{Code: live.CodeInvalidRequest, Message: "history: " + err.Error()}
		}
		frames = append(frames, item)
	}
	for _, f := range frames {
		_ = conn.SetWriteDeadline(time.Now().Add(writeWait))
		if err := conn.WriteMessage(websocket.TextMessage, f); err != nil {
			return &live.Error{Code: live.CodeProviderUnavailable, Message: "configure realtime: " + err.Error()}
		}
	}
	_, err = awaitEvent(conn, "session.updated")
	return err
}

// awaitEvent reads until an event of type typ; an error event first fails
// the setup.
func awaitEvent(conn *websocket.Conn, typ string) (serverEvent, error) {
	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			return serverEvent{}, &live.Error{Code: live.CodeProviderUnavailable, Message: "realtime setup: " + err.Error()}
		}
		var e serverEvent
		if json.Unmarshal(data, &e) != nil {
			continue
		}
		switch e.Type {
		case typ:
			return e, nil
		case "error":
			le := mapError(e.Error)
			le.Recoverable = false
			return serverEvent{}, le
		}
	}
}

// sessionUpdate configures text replies, the turns and transcription of
// the person's audio, which both modes need for their transcript.
func (d *Dialer) sessionUpdate(c live.Config) map[string]any {
	transcribe := d.TranscribeModel
	if transcribe == "" {
		transcribe = DefaultTranscribeModel
	}
	session := map[string]any{
		"type":              "realtime",
		"model":             c.Model,
		"output_modalities": []string{"text"},
		"audio": map[string]any{
			"input": map[string]any{
				"format":         map[string]any{"type": "audio/pcm", "rate": inputRate},
				"transcription":  map[string]any{"model": transcribe},
				"turn_detection": turnDetection(c.Turns),
			},
		},
		"tool_choice": "auto",
	}
	if c.Instructions != "" {
		session["instructions"] = c.Instructions
	}
	tools := make([]map[string]any, 0, len(c.Tools))
	for _, t := range c.Tools {
		tool := map[string]any{"type": "function", "name": t.Name, "description": t.Description}
		if len(t.Parameters) > 0 {
			tool["parameters"] = t.Parameters
		} else {
			tool["parameters"] = map[string]any{"type": "object", "properties": map[string]any{}}
		}
		tools = append(tools, tool)
	}
	session["tools"] = tools
	return map[string]any{"type": "session.update", "session": session}
}

// turnDetection is none for manual turns (EndTurn commits). Automatic
// turns run server VAD for detection only: it neither answers nor cuts a
// response short by itself, because the caller decides when the model
// answers and a step in progress must not be interrupted.
func turnDetection(turns live.Turns) map[string]any {
	if turns != live.TurnsAuto {
		return nil
	}
	return map[string]any{"type": "server_vad", "create_response": false, "interrupt_response": false}
}

func historyItem(turn live.Turn) map[string]any {
	role, part := "assistant", "output_text"
	if turn.FromPerson {
		role, part = "user", "input_text"
	}
	return map[string]any{"type": "conversation.item.create", "item": map[string]any{
		"type": "message", "role": role, "content": []map[string]any{{"type": part, "text": turn.Text}},
	}}
}
