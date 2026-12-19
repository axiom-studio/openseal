package openai

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/axiom-studio/openseal/pkg/llm/live"
	"github.com/gorilla/websocket"
)

// fakeOpenAI is a Realtime server: it runs the session setup, then hands
// every later client event to got and the connection to the test, which
// writes the provider's events.
type fakeOpenAI struct {
	srv    *httptest.Server
	update chan map[string]any
	items  chan map[string]any
	got    chan map[string]any
	conn   chan *websocket.Conn
}

func newFakeOpenAI(t *testing.T, history int) *fakeOpenAI {
	f := &fakeOpenAI{update: make(chan map[string]any, 1), items: make(chan map[string]any, 8), got: make(chan map[string]any, 64), conn: make(chan *websocket.Conn, 1)}
	up := websocket.Upgrader{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/realtime" || r.URL.Query().Get("model") != "gpt-realtime-2.1" || r.Header.Get("Authorization") != "Bearer key" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		_ = c.WriteMessage(websocket.TextMessage, []byte(`{"type":"session.created","session":{}}`))
		f.update <- read(c)
		for i := 0; i < history; i++ {
			f.items <- read(c)
		}
		_ = c.WriteMessage(websocket.TextMessage, []byte(`{"type":"session.updated","session":{}}`))
		f.conn <- c
		for {
			m := read(c)
			if m == nil {
				close(f.got)
				return
			}
			f.got <- m
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func read(c *websocket.Conn) map[string]any {
	_, data, err := c.ReadMessage()
	if err != nil {
		return nil
	}
	var m map[string]any
	_ = json.Unmarshal(data, &m)
	return m
}

func (f *fakeOpenAI) dial(t *testing.T, c live.Config) (live.Session, *websocket.Conn) {
	t.Helper()
	d := &Dialer{APIKey: "key", BaseURL: f.srv.URL + "/v1"}
	c.Model = "gpt-realtime-2.1"
	s, err := d.Dial(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.Close(context.Background()) })
	return s, <-f.conn
}

func (f *fakeOpenAI) next(t *testing.T) map[string]any {
	t.Helper()
	select {
	case m := <-f.got:
		return m
	case <-time.After(3 * time.Second):
		t.Fatal("no client event")
		return nil
	}
}

func (f *fakeOpenAI) none(t *testing.T) {
	t.Helper()
	select {
	case m := <-f.got:
		t.Fatalf("unexpected client event %v", m)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestSetup(t *testing.T) {
	f := newFakeOpenAI(t, 2)
	s, _ := f.dial(t, live.Config{
		Instructions: "be brief",
		Tools:        []live.Tool{{Name: "click", Description: "click it", Parameters: json.RawMessage(`{"type":"object"}`)}},
		History:      []live.Turn{{FromPerson: true, Text: "hi"}, {Text: "hello"}},
	})
	if s.Caps() != (live.Caps{ManualTurns: true, TextTurns: true, SyncTools: true, ImageItems: true}) {
		t.Fatalf("caps = %+v", s.Caps())
	}
	u := <-f.update
	session := u["session"].(map[string]any)
	input := session["audio"].(map[string]any)["input"].(map[string]any)
	if u["type"] != "session.update" || session["type"] != "realtime" || session["instructions"] != "be brief" || session["tool_choice"] != "auto" {
		t.Fatalf("session.update = %v", u)
	}
	if mods := session["output_modalities"].([]any); len(mods) != 1 || mods[0] != "text" {
		t.Fatalf("output_modalities = %v", mods)
	}
	if td, ok := input["turn_detection"]; !ok || td != nil {
		t.Fatalf("turn_detection = %v (present %v), want null", td, ok)
	}
	if input["format"].(map[string]any)["rate"] != float64(24000) || input["transcription"].(map[string]any)["model"] != DefaultTranscribeModel {
		t.Fatalf("audio input = %v", input)
	}
	if tool := session["tools"].([]any)[0].(map[string]any); tool["type"] != "function" || tool["name"] != "click" {
		t.Fatalf("tools = %v", session["tools"])
	}
	user, assistant := (<-f.items)["item"].(map[string]any), (<-f.items)["item"].(map[string]any)
	if user["role"] != "user" || user["content"].([]any)[0].(map[string]any)["type"] != "input_text" ||
		assistant["role"] != "assistant" || assistant["content"].([]any)[0].(map[string]any)["type"] != "output_text" {
		t.Fatalf("history = %v / %v", user, assistant)
	}
}

func TestAutoTurns(t *testing.T) {
	f := newFakeOpenAI(t, 0)
	s, _ := f.dial(t, live.Config{Turns: live.TurnsAuto})
	if c := s.Caps(); !c.AutoTurns || !c.ManualTurns {
		t.Fatalf("caps = %+v", c)
	}
	input := (<-f.update)["session"].(map[string]any)["audio"].(map[string]any)["input"].(map[string]any)
	td, _ := input["turn_detection"].(map[string]any)
	if td["type"] != "server_vad" || td["create_response"] != false || td["interrupt_response"] != false {
		t.Fatalf("turn_detection = %v", input["turn_detection"])
	}
	if input["transcription"].(map[string]any)["model"] != DefaultTranscribeModel {
		t.Fatalf("transcription = %v", input["transcription"])
	}
	_ = s.SendAudio(make([]byte, 3200))
	if got := f.next(t)["type"]; got != "input_audio_buffer.append" {
		t.Fatalf("sent %v", got)
	}
	// The VAD committed the audio: ending the turn only asks for a reply.
	_ = s.EndTurn()
	if got := f.next(t)["type"]; got != "response.create" {
		t.Fatalf("end turn sent %v", got)
	}
	f.none(t)
}

func TestUnknownTurnsAreRefused(t *testing.T) {
	d := &Dialer{APIKey: "key", BaseURL: "http://127.0.0.1:1/v1"}
	_, err := d.Dial(context.Background(), live.Config{Model: "gpt-realtime-2.1", Turns: "sometimes"})
	var le *live.Error
	if !errors.As(err, &le) || le.Code != live.CodeInvalidRequest {
		t.Fatalf("err = %v; want invalid_request", err)
	}
}

func TestClientEvents(t *testing.T) {
	f := newFakeOpenAI(t, 0)
	s, _ := f.dial(t, live.Config{})

	pcm := make([]byte, 3200) // 100 ms at 16 kHz
	if err := s.SendAudio(pcm); err != nil {
		t.Fatal(err)
	}
	m := f.next(t)
	audio, _ := base64.StdEncoding.DecodeString(m["audio"].(string))
	if m["type"] != "input_audio_buffer.append" || len(audio) != 2399*2 {
		t.Fatalf("append = %v (%d bytes)", m["type"], len(audio))
	}
	_ = s.EndTurn()
	if a, b := f.next(t)["type"], f.next(t)["type"]; a != "input_audio_buffer.commit" || b != "response.create" {
		t.Fatalf("end turn sent %v, %v", a, b)
	}
	// No audio since the commit: no commit.
	_ = s.EndTurn()
	if got := f.next(t)["type"]; got != "response.create" {
		t.Fatalf("end turn without audio sent %v", got)
	}

	_ = s.Mute(true)
	_ = s.SendAudio(pcm)
	f.none(t)
	_ = s.EndTurn()
	if got := f.next(t)["type"]; got != "response.create" {
		t.Fatalf("muted end turn sent %v", got)
	}
	_ = s.Mute(false)

	_ = s.SendToolResult(live.ToolResult{CallID: "c1", Output: json.RawMessage(`{"ok":true}`)})
	item := f.next(t)["item"].(map[string]any)
	if item["type"] != "function_call_output" || item["call_id"] != "c1" || item["output"] != `{"ok":true}` {
		t.Fatalf("tool result = %v", item)
	}
	_ = s.SendToolResult(live.ToolResult{CallID: "c2", Output: json.RawMessage(`"plain"`)})
	if item := f.next(t)["item"].(map[string]any); item["output"] != "plain" {
		t.Fatalf("string tool result = %v", item)
	}
	// The adapter never asks for a response after a result.
	f.none(t)

	_ = s.SendImage(live.Image{MIME: "image/png", Data: []byte{1, 2}})
	part := f.next(t)["item"].(map[string]any)["content"].([]any)[0].(map[string]any)
	if part["type"] != "input_image" || part["image_url"] != "data:image/png;base64,AQI=" {
		t.Fatalf("image = %v", part)
	}
	_ = s.SendText("hello")
	part = f.next(t)["item"].(map[string]any)["content"].([]any)[0].(map[string]any)
	if part["type"] != "input_text" || part["text"] != "hello" {
		t.Fatalf("text = %v", part)
	}
	if err := s.SendFrame(live.Image{}); err != live.ErrUnsupported {
		t.Fatalf("SendFrame = %v", err)
	}
}

func waitFor(t *testing.T, events <-chan live.Event, kind live.EventKind) live.Event {
	t.Helper()
	select {
	case e, ok := <-events:
		if !ok {
			t.Fatalf("events closed waiting for %s", kind)
		}
		if e.Kind != kind {
			t.Fatalf("got %s %+v, want %s", e.Kind, e, kind)
		}
		return e
	case <-time.After(3 * time.Second):
		t.Fatalf("no %s event", kind)
	}
	return live.Event{}
}

func TestServerEvents(t *testing.T) {
	f := newFakeOpenAI(t, 0)
	s, c := f.dial(t, live.Config{})
	ev := s.Events()
	for _, msg := range []string{
		`{"type":"input_audio_buffer.speech_started","item_id":"i1"}`,
		`{"type":"input_audio_buffer.speech_stopped","item_id":"i1"}`,
		`{"type":"conversation.item.input_audio_transcription.delta","item_id":"i1","content_index":0,"delta":"open"}`,
		`{"type":"conversation.item.input_audio_transcription.completed","item_id":"i1","content_index":0,"transcript":"open it "}`,
		`{"type":"response.output_text.delta","item_id":"o1","delta":"Sure"}`,
		`{"type":"response.output_text.done","item_id":"o1","text":"Sure."}`,
		`{"type":"response.function_call_arguments.done","item_id":"f1","call_id":"c1","name":"click","arguments":"{\"x\":1}"}`,
		`{"type":"response.done","response":{"id":"r1","status":"completed","usage":{"total_tokens":30,"input_tokens":20,"output_tokens":10,"input_token_details":{"text_tokens":5,"audio_tokens":10,"image_tokens":5,"cached_tokens":8,"cached_tokens_details":{"text_tokens":2,"audio_tokens":4,"image_tokens":2}}}}}`,
		`{"type":"error","error":{"type":"invalid_request_error","code":"input_audio_buffer_commit_empty","message":"empty"}}`,
		`{"type":"response.done","response":{"id":"r2","status":"failed","status_details":{"error":{"type":"server_error","message":"boom"}},"usage":{"input_tokens":1,"output_tokens":2,"input_token_details":{"cached_tokens":1}}}}`,
		`{"type":"error","error":{"type":"invalid_request_error","code":"session_expired","message":"60 minutes"}}`,
	} {
		_ = c.WriteMessage(websocket.TextMessage, []byte(msg))
	}
	waitFor(t, ev, live.EventSpeechStarted)
	waitFor(t, ev, live.EventSpeechStopped)
	if e := waitFor(t, ev, live.EventTranscript); e.Text != "open" || e.Final || e.ItemID != "i1" {
		t.Fatalf("transcript delta = %+v", e)
	}
	if e := waitFor(t, ev, live.EventTranscript); e.Text != "open it" || !e.Final {
		t.Fatalf("transcript = %+v", e)
	}
	if e := waitFor(t, ev, live.EventText); e.Text != "Sure" || e.Final {
		t.Fatalf("text delta = %+v", e)
	}
	if e := waitFor(t, ev, live.EventText); e.Text != "Sure." || !e.Final {
		t.Fatalf("text = %+v", e)
	}
	if e := waitFor(t, ev, live.EventToolCall); e.Call.ID != "c1" || e.Call.Name != "click" || string(e.Call.Arguments) != `{"x":1}` {
		t.Fatalf("call = %+v", e.Call)
	}
	want := live.Usage{InputTokens: 20, OutputTokens: 10, CachedTokens: 8, TextInTokens: 5, AudioInTokens: 10, ImageTokens: 5, CachedAudioTokens: 4, CachedImageTokens: 2}
	if e := waitFor(t, ev, live.EventResponseDone); *e.Usage != want {
		t.Fatalf("usage = %+v", *e.Usage)
	}
	if e := waitFor(t, ev, live.EventError); e.Err.Code != live.CodeInvalidRequest || !e.Err.Recoverable {
		t.Fatalf("recoverable error = %+v", e.Err)
	}
	if e := waitFor(t, ev, live.EventError); e.Err.Code != live.CodeProviderError || !e.Err.Recoverable {
		t.Fatalf("failed response = %+v", e.Err)
	}
	want.InputTokens, want.OutputTokens, want.CachedTokens = 21, 12, 9
	if e := waitFor(t, ev, live.EventResponseDone); *e.Usage != want {
		t.Fatalf("cumulative usage = %+v", *e.Usage)
	}
	if e := waitFor(t, ev, live.EventError); e.Err.Code != live.CodeTimeLimit || e.Err.Recoverable {
		t.Fatalf("expired = %+v", e.Err)
	}
	if _, ok := <-ev; ok {
		t.Fatal("events not closed after a terminal error")
	}
	if err := s.SendText("x"); err != live.ErrClosed {
		t.Fatalf("send after end = %v", err)
	}
	u, _ := s.Close(context.Background())
	if u != want {
		t.Fatalf("close usage = %+v", u)
	}
}

func TestDroppedSocket(t *testing.T) {
	f := newFakeOpenAI(t, 0)
	s, c := f.dial(t, live.Config{})
	_ = c.Close()
	if e := waitFor(t, s.Events(), live.EventError); e.Err.Code != live.CodeConnectionLost {
		t.Fatalf("error = %+v", e.Err)
	}
}

func TestSetupError(t *testing.T) {
	up := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		_ = c.WriteMessage(websocket.TextMessage, []byte(`{"type":"session.created"}`))
		read(c)
		_ = c.WriteMessage(websocket.TextMessage, []byte(`{"type":"error","error":{"type":"invalid_request_error","code":"invalid_value","message":"bad tool"}}`))
		read(c)
	}))
	defer srv.Close()
	_, err := (&Dialer{BaseURL: srv.URL}).Dial(context.Background(), live.Config{Model: "gpt-realtime-2.1"})
	if le, ok := err.(*live.Error); !ok || le.Code != live.CodeInvalidRequest {
		t.Fatalf("err = %v", err)
	}
}

func samples(pcm []byte) []int16 {
	out := make([]int16, len(pcm)/2)
	for i := range out {
		out[i] = int16(binary.LittleEndian.Uint16(pcm[2*i:]))
	}
	return out
}

func TestUpsampler(t *testing.T) {
	// A 16 kHz ramp of step 30 is a 24 kHz ramp of step 20.
	in := make([]byte, 0, 2000)
	for i := 0; i < 1000; i++ {
		in = binary.LittleEndian.AppendUint16(in, uint16(int16(i*30-15000)))
	}
	var whole upsampler
	want := samples(whole.push(in))
	if len(want) != 1499 { // positions 0, 2/3, … 998 2/3; the last input waits for the next chunk
		t.Fatalf("len = %d", len(want))
	}
	for i, v := range want {
		if exp := int16(i*20 - 15000); v != exp {
			t.Fatalf("sample %d = %d, want %d", i, v, exp)
		}
	}
	// Chunked at odd byte boundaries, the stream is the same.
	var chunked upsampler
	var got []byte
	for _, size := range []int{1, 7, 300, 33, 1000} {
		if size > len(in) {
			size = len(in)
		}
		got = append(got, chunked.push(in[:size])...)
		in = in[size:]
	}
	got = append(got, chunked.push(in)...)
	if !bytes.Equal(got, func() []byte {
		out := make([]byte, 0, len(want)*2)
		for _, v := range want {
			out = binary.LittleEndian.AppendUint16(out, uint16(v))
		}
		return out
	}()) {
		t.Fatal("chunked output differs")
	}
}
