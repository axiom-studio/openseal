package relay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/axiom-studio/openseal/pkg/llm/live"
	"github.com/axiom-studio/openseal/pkg/llm/live/wire"
	"github.com/gorilla/websocket"
)

// scripted is the provider session the fake gateway holds: it records
// what it was asked and emits what the test pushes.
type scripted struct {
	caps   live.Caps
	calls  chan string
	events chan live.Event
	usage  live.Usage
}

func (s *scripted) record(format string, args ...any) error {
	s.calls <- fmt.Sprintf(format, args...)
	return nil
}
func (s *scripted) SendAudio(pcm []byte) error   { return s.record("audio %d", len(pcm)) }
func (s *scripted) SendFrame(f live.Image) error { return s.record("frame %s", f.MIME) }
func (s *scripted) SendImage(img live.Image) error {
	return s.record("image %s %d", img.MIME, len(img.Data))
}
func (s *scripted) SendToolResult(r live.ToolResult) error {
	return s.record("result %s %s %v", r.CallID, r.Output, r.Failed)
}
func (s *scripted) SendText(text string) error { return s.record("text %s", text) }
func (s *scripted) EndTurn() error             { return s.record("end turn") }
func (s *scripted) Mute(on bool) error         { return s.record("mute %v", on) }
func (s *scripted) Events() <-chan live.Event  { return s.events }
func (s *scripted) Caps() live.Caps            { return s.caps }
func (s *scripted) Close(context.Context) (live.Usage, error) {
	return s.usage, nil
}

// fakeGateway serves the sessions endpoint and the live socket over one
// scripted session.
type fakeGateway struct {
	srv     *httptest.Server
	session *scripted
	config  chan live.Config
	conn    chan *websocket.Conn
	refuse  func(w http.ResponseWriter) bool
}

func newFakeGateway(t *testing.T, caps live.Caps) *fakeGateway {
	g := &fakeGateway{
		session: &scripted{caps: caps, calls: make(chan string, 32), events: make(chan live.Event, 32), usage: live.Usage{Seconds: 12, InputTokens: 40}},
		config:  make(chan live.Config, 1), conn: make(chan *websocket.Conn, 1),
	}
	up := websocket.Upgrader{}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /gw/v1"+wire.SessionsPath, func(w http.ResponseWriter, r *http.Request) {
		if g.refuse != nil && g.refuse(w) {
			return
		}
		if r.Header.Get("Authorization") != "Bearer grant-1" {
			http.Error(w, `{"error":{"message":"bad grant","type":"auth_error","code":401}}`, http.StatusUnauthorized)
			return
		}
		var c live.Config
		_ = json.NewDecoder(r.Body).Decode(&c)
		g.config <- c
		_ = json.NewEncoder(w).Encode(wire.Ticket{Token: "tok-1", URL: g.srv.URL + "/gw/v1" + wire.SocketPath, ExpiresIn: 30, Capabilities: caps})
	})
	mux.HandleFunc("GET /gw/v1"+wire.SocketPath, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok-1" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		g.serve(c)
	})
	g.srv = httptest.NewServer(mux)
	t.Cleanup(g.srv.Close)
	return g
}

// serve is the gateway's side of the socket, built on package wire.
func (g *fakeGateway) serve(c *websocket.Conn) {
	var mu sync.Mutex
	write := func(data []byte) {
		mu.Lock()
		defer mu.Unlock()
		_ = c.WriteMessage(websocket.TextMessage, data)
	}
	write(wire.SessionCreated("s1", "gemini-live-duplex-1", g.session.caps))
	g.conn <- c
	go func() {
		for e := range g.session.events {
			write(wire.EncodeEvent(e))
		}
	}()
	for {
		_, data, err := c.ReadMessage()
		if err != nil {
			return
		}
		m, err := wire.Decode(data)
		if err != nil {
			continue
		}
		if m.Type == wire.TypeAudioCommit {
			// Apply ignores a commit; the tests still check who sends one.
			_ = g.session.record("commit")
		}
		err = wire.Apply(g.session, m)
		if errors.Is(err, wire.ErrClose) {
			usage, _ := g.session.Close(context.Background())
			write(wire.SessionClosed(usage))
			return
		}
		var le *live.Error
		if errors.As(err, &le) {
			write(wire.ErrorEvent(le))
		}
	}
}

func (g *fakeGateway) dialer() *Dialer {
	return &Dialer{BaseURL: g.srv.URL + "/gw/v1", Grant: func(context.Context) (string, error) { return "grant-1", nil }}
}

func (g *fakeGateway) call(t *testing.T) string {
	t.Helper()
	select {
	case c := <-g.session.calls:
		return c
	case <-time.After(3 * time.Second):
		t.Fatal("the gateway's session got no call")
		return ""
	}
}

func (g *fakeGateway) noCall(t *testing.T) {
	t.Helper()
	select {
	case c := <-g.session.calls:
		t.Fatalf("unexpected call %q", c)
	case <-time.After(50 * time.Millisecond):
	}
}

func next(t *testing.T, events <-chan live.Event) live.Event {
	t.Helper()
	select {
	case e := <-events:
		return e
	case <-time.After(3 * time.Second):
		t.Fatal("no event")
		return live.Event{}
	}
}

func TestDuplexSession(t *testing.T) {
	caps := live.Caps{FullDuplex: true, MaxFPS: 1}
	g := newFakeGateway(t, caps)
	t0 := time.Unix(1000, 0)
	var mu sync.Mutex
	now := t0
	d := g.dialer()
	d.now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	s, err := d.Dial(context.Background(), live.Config{Model: "gemini-live-duplex-1", Instructions: "hi", History: []live.Turn{{FromPerson: true, Text: "a"}}})
	if err != nil {
		t.Fatal(err)
	}
	if c := <-g.config; c.Model != "gemini-live-duplex-1" || c.Instructions != "hi" || len(c.History) != 1 {
		t.Fatalf("config = %+v", c)
	}
	if s.Caps() != caps {
		t.Fatalf("caps = %+v", s.Caps())
	}
	// Refused locally, as the direct adapter would.
	for _, err := range []error{s.SendText("x"), s.EndTurn(), s.SendImage(live.Image{MIME: "image/png"})} {
		if err != live.ErrUnsupported {
			t.Fatalf("got %v, want ErrUnsupported", err)
		}
	}
	_ = s.SendAudio(make([]byte, 320))
	if c := g.call(t); c != "audio 320" {
		t.Fatalf("call = %q", c)
	}
	_ = s.SendFrame(live.Image{MIME: "image/jpeg", Data: []byte{1}})
	_ = s.SendFrame(live.Image{MIME: "image/jpeg", Data: []byte{2}}) // same instant: dropped
	if c := g.call(t); c != "frame image/jpeg" {
		t.Fatalf("call = %q", c)
	}
	g.noCall(t)
	mu.Lock()
	now = t0.Add(time.Second)
	mu.Unlock()
	_ = s.SendFrame(live.Image{MIME: "image/jpeg", Data: []byte{3}})
	g.call(t)
	_ = s.Mute(true)
	if c := g.call(t); c != "mute true" {
		t.Fatalf("call = %q", c)
	}
	_ = s.SendToolResult(live.ToolResult{CallID: "c1", Output: json.RawMessage(`{"ok":true}`)})
	if c := g.call(t); c != `result c1 {"ok":true} false` {
		t.Fatalf("call = %q", c)
	}

	g.session.events <- live.Event{Kind: live.EventTranscript, ItemID: "u1", Text: "hello", Final: true}
	g.session.events <- live.Event{Kind: live.EventToolCall, Call: &live.ToolCall{ID: "c2", Name: "ask", Arguments: json.RawMessage(`{"q":1}`)}}
	g.session.events <- live.Event{Kind: live.EventReconnecting}
	g.session.events <- live.Event{Kind: live.EventUsage, Usage: &live.Usage{Seconds: 3}}
	ev := s.Events()
	if e := next(t, ev); e.Kind != live.EventTranscript || e.Text != "hello" || !e.Final || e.ItemID != "u1" {
		t.Fatalf("event = %+v", e)
	}
	if e := next(t, ev); e.Kind != live.EventToolCall || e.Call.ID != "c2" || string(e.Call.Arguments) != `{"q":1}` {
		t.Fatalf("event = %+v", e)
	}
	if e := next(t, ev); e.Kind != live.EventReconnecting {
		t.Fatalf("event = %+v", e)
	}
	if e := next(t, ev); e.Kind != live.EventUsage || e.Usage.Seconds != 3 {
		t.Fatalf("event = %+v", e)
	}
	u, err := s.Close(context.Background())
	if err != nil || u != g.session.usage {
		t.Fatalf("close = %+v, %v", u, err)
	}
	if _, ok := <-ev; ok {
		t.Fatal("events not closed")
	}
	if err := s.SendAudio(nil); err != live.ErrClosed {
		t.Fatalf("send after close = %v", err)
	}
}

func TestTurnSession(t *testing.T) {
	g := newFakeGateway(t, live.Caps{ManualTurns: true, TextTurns: true, SyncTools: true, ImageItems: true})
	s, err := g.dialer().Dial(context.Background(), live.Config{Model: "gpt-realtime-2.1"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(context.Background())
	if err := s.SendFrame(live.Image{}); err != live.ErrUnsupported {
		t.Fatalf("SendFrame = %v", err)
	}
	_ = s.SendImage(live.Image{MIME: "image/png", Data: []byte{1, 2}})
	_ = s.SendText("open it")
	_ = s.EndTurn()
	for _, want := range []string{"image image/png 2", "text open it", "commit", "end turn"} {
		if c := g.call(t); c != want {
			t.Fatalf("call = %q, want %q", c, want)
		}
	}
	g.session.events <- live.Event{Kind: live.EventText, ItemID: "o1", Text: "Sure"}
	g.session.events <- live.Event{Kind: live.EventResponseDone, Usage: &live.Usage{InputTokens: 9}}
	if e := next(t, s.Events()); e.Kind != live.EventText || e.Text != "Sure" {
		t.Fatalf("event = %+v", e)
	}
	if e := next(t, s.Events()); e.Kind != live.EventResponseDone || e.Usage.InputTokens != 9 {
		t.Fatalf("event = %+v", e)
	}
}

func TestAutoTurnSession(t *testing.T) {
	g := newFakeGateway(t, live.Caps{ManualTurns: true, AutoTurns: true, TextTurns: true})
	s, err := g.dialer().Dial(context.Background(), live.Config{Model: "gpt-realtime-2.1", Turns: live.TurnsAuto})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(context.Background())
	if c := <-g.config; c.Turns != live.TurnsAuto {
		t.Fatalf("the gateway got turns %q", c.Turns)
	}
	if !s.Caps().AutoTurns {
		t.Fatalf("caps = %+v", s.Caps())
	}
	g.session.events <- live.Event{Kind: live.EventSpeechStarted, ItemID: "i1"}
	g.session.events <- live.Event{Kind: live.EventSpeechStopped, ItemID: "i1"}
	g.session.events <- live.Event{Kind: live.EventTranscript, ItemID: "i1", Text: "open"}
	g.session.events <- live.Event{Kind: live.EventTranscript, ItemID: "i1", Text: "open it", Final: true}
	for _, want := range []live.Event{
		{Kind: live.EventSpeechStarted, ItemID: "i1"}, {Kind: live.EventSpeechStopped, ItemID: "i1"},
		{Kind: live.EventTranscript, ItemID: "i1", Text: "open"}, {Kind: live.EventTranscript, ItemID: "i1", Text: "open it", Final: true},
	} {
		if e := next(t, s.Events()); e.Kind != want.Kind || e.ItemID != want.ItemID || e.Text != want.Text || e.Final != want.Final {
			t.Fatalf("event = %+v, want %+v", e, want)
		}
	}
	_ = s.EndTurn()
	if c := g.call(t); c != "end turn" {
		t.Fatalf("call = %q", c)
	}
	g.noCall(t)
}

func TestDroppedSocket(t *testing.T) {
	g := newFakeGateway(t, live.Caps{FullDuplex: true})
	s, err := g.dialer().Dial(context.Background(), live.Config{Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	(<-g.conn).Close()
	if e := next(t, s.Events()); e.Kind != live.EventError || e.Err.Code != live.CodeConnectionLost {
		t.Fatalf("event = %+v", e)
	}
	if _, ok := <-s.Events(); ok {
		t.Fatal("events not closed")
	}
}

func TestOpenErrors(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		want   string
	}{
		{http.StatusTooManyRequests, `{"error":{"message":"Every live session of this model is in use.","type":"live_sessions_full","code":429}}`, live.CodeSessionsFull},
		{http.StatusTooManyRequests, `{"error":{"message":"slow down","type":"rate_limited","code":429}}`, live.CodeSessionsFull},
		{http.StatusPaymentRequired, `{"error":{"code":"insufficient_credits","message":"top up"}}`, live.CodeInsufficientCredits},
		{http.StatusForbidden, `{"error":{"code":"credit_limit_reached","message":"limit"}}`, live.CodeInsufficientCredits},
		{http.StatusUnauthorized, `{"error":{"message":"no","type":"unauthorized","code":401}}`, live.CodeAuth},
		{http.StatusBadRequest, `{"error":{"message":"bad","type":"invalid_request_error","code":400}}`, live.CodeInvalidRequest},
		{http.StatusBadGateway, `{"error":{"message":"down","type":"provider_unavailable","code":502}}`, live.CodeProviderUnavailable},
		{http.StatusInternalServerError, `not json`, live.CodeProviderUnavailable},
	} {
		g := newFakeGateway(t, live.Caps{})
		g.refuse = func(w http.ResponseWriter) bool {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte(tc.body))
			return true
		}
		_, err := g.dialer().Dial(context.Background(), live.Config{Model: "m"})
		var le *live.Error
		if !errors.As(err, &le) || le.Code != tc.want {
			t.Fatalf("%d %s: err = %v, want %s", tc.status, tc.body, err, tc.want)
		}
		if strings.HasPrefix(tc.body, "{") && le.Message == "" {
			t.Fatalf("no message for %s", tc.body)
		}
	}
}

func TestSocketURL(t *testing.T) {
	d := &Dialer{BaseURL: "https://gw.example/rest/v1/llm-gateway/v1/"}
	if got := d.socketURL(""); got != "wss://gw.example/rest/v1/llm-gateway/v1/live" {
		t.Fatalf("socket = %s", got)
	}
	if got := d.socketURL("wss://other/live"); got != "wss://other/live" {
		t.Fatalf("socket = %s", got)
	}
}
