// Package relay is a live.Session over our model gateway: the gateway
// holds the provider session and the two sides speak package wire.
//
// The relay behaves like a direct adapter of the session's model: it
// refuses what the model's Caps don't allow locally, with
// live.ErrUnsupported, and drops frames faster than Caps.MaxFPS before
// they leave the machine.
package relay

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
	"github.com/axiom-studio/openseal/pkg/llm/live/wire"
	"github.com/gorilla/websocket"
)

const (
	frameLimit  = 4 << 20
	writeWait   = 10 * time.Second
	createdWait = 10 * time.Second
	// closeWait bounds Close's wait for session.closed, which carries
	// the final usage.
	closeWait = 5 * time.Second
)

// Dialer opens sessions through the gateway.
type Dialer struct {
	// BaseURL is the gateway's, …/rest/v1/llm-gateway/v1.
	BaseURL string
	// Grant returns the run's live grant, the bearer credential that
	// opens a session.
	Grant func(ctx context.Context) (string, error)
	// HTTP opens sessions; nil uses a client with a 20 s timeout.
	HTTP *http.Client
	// WS connects the socket; nil uses a dialer with a 10 s handshake.
	WS *websocket.Dialer

	// now is the frame throttle's clock (tests).
	now func() time.Time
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

func (d *Dialer) clock() time.Time {
	if d.now != nil {
		return d.now()
	}
	return time.Now()
}

// Dial opens a session on the gateway and connects its socket.
func (d *Dialer) Dial(ctx context.Context, c live.Config) (live.Session, error) {
	if d.Grant == nil {
		return nil, &live.Error{Code: live.CodeAuth, Message: "live relay: no grant"}
	}
	grant, err := d.Grant(ctx)
	if err != nil {
		return nil, fmt.Errorf("live relay: grant: %w", err)
	}
	ticket, err := d.open(ctx, grant, c)
	if err != nil {
		return nil, err
	}
	conn, resp, err := d.wsDialer().DialContext(ctx, d.socketURL(ticket.URL), http.Header{"Authorization": {"Bearer " + ticket.Token}})
	if err != nil {
		if resp != nil && resp.StatusCode >= 300 {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
			return nil, statusError(resp.StatusCode, body)
		}
		return nil, &live.Error{Code: live.CodeProviderUnavailable, Message: "live relay: connect: " + err.Error()}
	}
	conn.SetReadLimit(frameLimit)
	caps, err := awaitCreated(ctx, conn, ticket.Capabilities)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	return start(d, conn, caps), nil
}

func (d *Dialer) open(ctx context.Context, grant string, c live.Config) (wire.Ticket, error) {
	body, err := json.Marshal(wire.SessionRequest(c))
	if err != nil {
		return wire.Ticket{}, &live.Error{Code: live.CodeInvalidRequest, Message: err.Error()}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(d.BaseURL, "/")+wire.SessionsPath, bytes.NewReader(body))
	if err != nil {
		return wire.Ticket{}, &live.Error{Code: live.CodeInvalidRequest, Message: err.Error()}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+grant)
	resp, err := d.httpClient().Do(req)
	if err != nil {
		return wire.Ticket{}, &live.Error{Code: live.CodeProviderUnavailable, Message: "live relay: open: " + err.Error()}
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return wire.Ticket{}, statusError(resp.StatusCode, data)
	}
	var ticket wire.Ticket
	if err := json.Unmarshal(data, &ticket); err != nil || ticket.Token == "" {
		return wire.Ticket{}, &live.Error{Code: live.CodeProviderError, Message: "live relay: the gateway sent no ticket"}
	}
	return ticket, nil
}

// socketURL is the ticket's URL, or the gateway's live socket when the
// ticket has none, as ws(s).
func (d *Dialer) socketURL(ticketURL string) string {
	u := ticketURL
	if u == "" {
		u = strings.TrimRight(d.BaseURL, "/") + wire.SocketPath
	}
	switch {
	case strings.HasPrefix(u, "https://"):
		return "wss://" + strings.TrimPrefix(u, "https://")
	case strings.HasPrefix(u, "http://"):
		return "ws://" + strings.TrimPrefix(u, "http://")
	}
	return u
}

// liveCodes are codes a gateway error may carry as they are.
var liveCodes = map[string]bool{
	live.CodeProviderUnavailable: true, live.CodeProviderError: true, live.CodeSessionsFull: true,
	live.CodeInsufficientCredits: true, live.CodeTimeLimit: true, live.CodeAuth: true,
	live.CodeInvalidRequest: true, live.CodeConnectionLost: true,
}

// statusError maps a refused open to a stable code. The gateway answers
// {"error":{"code","type","message"}}, where code is a string code or the
// HTTP status.
func statusError(status int, body []byte) *live.Error {
	var parsed struct {
		Error struct {
			Code    json.RawMessage `json:"code"`
			Type    string          `json:"type"`
			Message string          `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &parsed)
	var code string
	_ = json.Unmarshal(parsed.Error.Code, &code)
	message := parsed.Error.Message
	if message == "" {
		message = fmt.Sprintf("the gateway refused the session (status %d)", status)
	}
	e := &live.Error{Code: live.CodeProviderError, Message: message}
	credit := strings.Contains(code, "credit") || strings.Contains(parsed.Error.Type, "credit")
	switch {
	case liveCodes[code]:
		e.Code = code
	case liveCodes[parsed.Error.Type]:
		e.Code = parsed.Error.Type
	case status == http.StatusPaymentRequired || credit:
		e.Code = live.CodeInsufficientCredits
	case status == http.StatusTooManyRequests:
		e.Code = live.CodeSessionsFull
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		e.Code = live.CodeAuth
	case status == http.StatusBadRequest || status == http.StatusNotFound || status == http.StatusUnprocessableEntity:
		e.Code = live.CodeInvalidRequest
	case status >= 500:
		e.Code = live.CodeProviderUnavailable
	}
	return e
}

// awaitCreated waits for session.created and returns the session's caps.
func awaitCreated(ctx context.Context, conn *websocket.Conn, fallback live.Caps) (live.Caps, error) {
	deadline := time.Now().Add(createdWait)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	_ = conn.SetReadDeadline(deadline)
	defer conn.SetReadDeadline(time.Time{})
	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			return live.Caps{}, &live.Error{Code: live.CodeProviderUnavailable, Message: "live relay: waiting for the session: " + err.Error()}
		}
		m, err := wire.Decode(data)
		if err != nil {
			continue
		}
		switch m.Type {
		case wire.TypeSessionCreated:
			if m.Capabilities != nil {
				return *m.Capabilities, nil
			}
			return fallback, nil
		case wire.TypeError:
			e := m.Error
			if e == nil {
				e = &live.Error{Code: live.CodeProviderError}
			}
			failed := *e
			failed.Recoverable = false
			return live.Caps{}, &failed
		}
	}
}
