// Package gemini is the live.Session of Gemini Live Duplex
// (gemini-live-duplex-1) over Google's Live Interactions API: an
// interaction is created over REST, then streamed on a WebSocket.
//
// The model is full duplex and always speaks. Its audio is dropped here;
// its own final transcript of what it said is the reply text. It needs an
// unbroken 16 kHz mic stream, so the session sends a chunk every 100 ms and
// silence when the person is muted or quiet.
package gemini

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/axiom-studio/openseal/pkg/llm/live"
	"github.com/gorilla/websocket"
)

// DefaultBaseURL is Google's API root; the interactions endpoint and the
// live socket hang off it.
const DefaultBaseURL = "https://generativelanguage.googleapis.com/v1beta"

const (
	frameLimit  = 1 << 20
	writeWait   = 10 * time.Second
	connectWait = 10 * time.Second
	// completeWait bounds Close's wait for interaction.completed, which
	// carries the session's final usage.
	completeWait = 5 * time.Second
	// chunkEvery is how often audio goes up: Google needs a chunk every
	// 100–500 ms, silence included, or the session stalls and ends.
	chunkEvery = 100 * time.Millisecond
	// silentChunk is chunkEvery of 16 kHz s16le mono silence.
	silentChunk = 3200
	// maxBuffered bounds mic audio waiting for the next chunk (2 s).
	maxBuffered = 64000
	// frameEvery is Google's frame rate cap (1 fps); faster frames are
	// dropped. A second within frameEvery of a frame bills at the video
	// rate.
	frameEvery = time.Second
	// callSettle is how long a response with calls waits for more calls
	// when the interaction doesn't go idle: parallel calls arrive close
	// together, and idle may wait for their results.
	callSettle = 500 * time.Millisecond
	// textSettle is how long a spoken-only response that went idle waits
	// for a late call from Duplex's background reasoning model.
	textSettle = 3 * time.Second
)

// Dialer opens Gemini Live Duplex sessions.
type Dialer struct {
	APIKey string
	// BaseURL defaults to DefaultBaseURL; the socket is its ws(s) form.
	BaseURL string
	// HTTP creates interactions; nil uses a client with a 20 s timeout.
	HTTP *http.Client
	// WS connects the socket; nil uses a dialer with a 10 s handshake.
	WS *websocket.Dialer

	// now is the session clock (tests).
	now func() time.Time
	// callSettle and textSettle replace the defaults (tests).
	callSettle, textSettle time.Duration
}

// caps: Duplex always finds the person's turns itself, whichever Turns
// the caller asked for.
var caps = live.Caps{FullDuplex: true, AutoTurns: true, MaxFPS: 1}

func (d *Dialer) base() string {
	if d.BaseURL == "" {
		return DefaultBaseURL
	}
	return strings.TrimRight(d.BaseURL, "/")
}

func (d *Dialer) interactionsURL() string { return d.base() + "/interactions" }

func (d *Dialer) liveURL() string {
	base := d.base()
	switch {
	case strings.HasPrefix(base, "https://"):
		base = "wss://" + strings.TrimPrefix(base, "https://")
	case strings.HasPrefix(base, "http://"):
		base = "ws://" + strings.TrimPrefix(base, "http://")
	}
	return base + "/interactions/live"
}

func (d *Dialer) httpClient() *http.Client {
	if d.HTTP != nil {
		return d.HTTP
	}
	return &http.Client{Timeout: 20 * time.Second}
}

func (d *Dialer) wsDialer() *websocket.Dialer {
	if d.WS != nil {
		return d.WS
	}
	return &websocket.Dialer{HandshakeTimeout: 10 * time.Second}
}

func (d *Dialer) settleAfterCall() time.Duration {
	if d.callSettle > 0 {
		return d.callSettle
	}
	return callSettle
}

func (d *Dialer) settleAfterText() time.Duration {
	if d.textSettle > 0 {
		return d.textSettle
	}
	return textSettle
}

func (d *Dialer) clock() time.Time {
	if d.now != nil {
		return d.now()
	}
	return time.Now()
}

// Dial creates the interaction and connects its socket.
func (d *Dialer) Dial(ctx context.Context, c live.Config) (live.Session, error) {
	if err := c.Turns.Validate(); err != nil {
		return nil, err
	}
	id, err := d.create(ctx, c)
	if err != nil {
		return nil, err
	}
	conn, err := d.connect(ctx, id)
	if err != nil {
		return nil, err
	}
	return start(d, id, conn), nil
}

// interactionBody is the create request. History goes in silently so the
// model knows what was said without answering it.
func interactionBody(c live.Config) map[string]any {
	body := map[string]any{"model": c.Model, "store": false, "generation_config": map[string]any{"thinking_level": "low"}}
	if c.Instructions != "" {
		body["system_instruction"] = c.Instructions
	}
	if len(c.Tools) > 0 {
		tools := make([]map[string]any, 0, len(c.Tools))
		for _, t := range c.Tools {
			tool := map[string]any{"type": "function", "name": t.Name, "description": t.Description}
			if len(t.Parameters) > 0 {
				tool["parameters"] = t.Parameters
			}
			tools = append(tools, tool)
		}
		body["tools"] = tools
	}
	if len(c.History) > 0 {
		steps := make([]map[string]any, 0, len(c.History))
		for _, turn := range c.History {
			kind := "model_output"
			if turn.FromPerson {
				kind = "user_input"
			}
			steps = append(steps, map[string]any{"type": kind, "content": []map[string]string{{"type": "text", "text": turn.Text}}})
		}
		body["input"], body["input_mode"] = steps, "silent"
	}
	return body
}

func (d *Dialer) create(ctx context.Context, c live.Config) (string, error) {
	data, err := json.Marshal(interactionBody(c))
	if err != nil {
		return "", &live.Error{Code: live.CodeInvalidRequest, Message: err.Error()}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.interactionsURL(), bytes.NewReader(data))
	if err != nil {
		return "", &live.Error{Code: live.CodeInvalidRequest, Message: err.Error()}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-goog-api-key", d.APIKey)
	resp, err := d.httpClient().Do(req)
	if err != nil {
		return "", &live.Error{Code: live.CodeProviderUnavailable, Message: "create interaction: " + err.Error()}
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return "", statusError(resp.StatusCode, body)
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &created); err != nil || created.ID == "" {
		return "", &live.Error{Code: live.CodeProviderError, Message: "create interaction: no id in the response"}
	}
	return created.ID, nil
}

// statusError maps a failed create to a stable code; Google's error body
// is {"error":{"code","message","status"}}.
func statusError(status int, body []byte) *live.Error {
	var parsed struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &parsed)
	message := fmt.Sprintf("create interaction: status %d", status)
	if parsed.Error.Message != "" {
		message += ": " + parsed.Error.Message
	}
	code := live.CodeProviderError
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		code = live.CodeAuth
	case status == http.StatusBadRequest || status == http.StatusNotFound || status == http.StatusUnprocessableEntity:
		code = live.CodeInvalidRequest
	case status == http.StatusTooManyRequests || status >= 500:
		code = live.CodeProviderUnavailable
	}
	return &live.Error{Code: code, Message: message}
}

// connect opens a socket on the interaction and waits for
// interaction.connected. Reconnecting after a drain is the same call.
func (d *Dialer) connect(ctx context.Context, id string) (*websocket.Conn, error) {
	conn, resp, err := d.wsDialer().DialContext(ctx, d.liveURL(), http.Header{"x-goog-api-key": {d.APIKey}})
	if err != nil {
		code := live.CodeProviderUnavailable
		if resp != nil && (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden) {
			code = live.CodeAuth
		}
		return nil, &live.Error{Code: code, Message: "connect interaction: " + err.Error()}
	}
	conn.SetReadLimit(frameLimit)
	_ = conn.SetWriteDeadline(time.Now().Add(writeWait))
	if err := conn.WriteJSON(map[string]string{"event_type": "interaction.connect", "id": id}); err != nil {
		_ = conn.Close()
		return nil, &live.Error{Code: live.CodeProviderUnavailable, Message: "connect interaction: " + err.Error()}
	}
	deadline := time.Now().Add(connectWait)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	_ = conn.SetReadDeadline(deadline)
	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			_ = conn.Close()
			return nil, &live.Error{Code: live.CodeProviderUnavailable, Message: "connect interaction: " + err.Error()}
		}
		var e event
		if json.Unmarshal(data, &e) != nil {
			continue
		}
		switch e.Type {
		case "interaction.connected":
			_ = conn.SetReadDeadline(time.Time{})
			return conn, nil
		case "error":
			_ = conn.Close()
			return nil, &live.Error{Code: live.CodeProviderError, Message: "connect interaction: " + e.errorText()}
		}
	}
}
