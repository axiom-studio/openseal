package gemini

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/axiom-studio/openseal/pkg/llm/live"
	"github.com/gorilla/websocket"
)

// fakeGoogle is a Live Interactions server: it answers the create request
// and runs script on each socket connection in turn.
type fakeGoogle struct {
	t      *testing.T
	srv    *httptest.Server
	mu     sync.Mutex
	body   map[string]any
	conns  int
	script func(n int, c *websocket.Conn)
}

func newFakeGoogle(t *testing.T, script func(n int, c *websocket.Conn)) *fakeGoogle {
	f := &fakeGoogle{t: t, script: script}
	up := websocket.Upgrader{}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1beta/interactions", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-goog-api-key") != "key" {
			http.Error(w, `{"error":{"code":401,"message":"bad key"}}`, http.StatusUnauthorized)
			return
		}
		data, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		_ = json.Unmarshal(data, &f.body)
		f.mu.Unlock()
		_, _ = w.Write([]byte(`{"id":"int-1"}`))
	})
	mux.HandleFunc("GET /v1beta/interactions/live", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-goog-api-key") != "key" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		f.mu.Lock()
		f.conns++
		n := f.conns
		f.mu.Unlock()
		msg := readUntil(t, c, "interaction.connect")
		if msg["id"] != "int-1" {
			t.Errorf("connect id = %v", msg["id"])
		}
		send(c, `{"event_type":"interaction.connected"}`)
		f.script(n, c)
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeGoogle) dialer() *Dialer {
	return &Dialer{APIKey: "key", BaseURL: f.srv.URL + "/v1beta"}
}

func send(c *websocket.Conn, s string) { _ = c.WriteMessage(websocket.TextMessage, []byte(s)) }

// readUntil reads client events until one of type typ.
func readUntil(t *testing.T, c *websocket.Conn, typ string) map[string]any {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		_, data, err := c.ReadMessage()
		if err != nil {
			t.Errorf("waiting for %s: %v", typ, err)
			return nil
		}
		var m map[string]any
		_ = json.Unmarshal(data, &m)
		if m["event_type"] == typ {
			return m
		}
	}
}

func waitFor(t *testing.T, events <-chan live.Event, kind live.EventKind) (live.Event, []live.Event) {
	t.Helper()
	var seen []live.Event
	timeout := time.After(5 * time.Second)
	for {
		select {
		case e, ok := <-events:
			if !ok {
				t.Fatalf("events closed waiting for %s (saw %v)", kind, seen)
			}
			if e.Kind == kind {
				return e, seen
			}
			seen = append(seen, e)
		case <-timeout:
			t.Fatalf("no %s event (saw %v)", kind, seen)
		}
	}
}

func TestSessionFlow(t *testing.T) {
	results := make(chan map[string]any, 1)
	f := newFakeGoogle(t, func(n int, c *websocket.Conn) {
		switch n {
		case 1:
			send(c, `{"event_type":"output.transcript.start","transcript_id":"u1","source":"user"}`)
			send(c, `{"event_type":"output.transcript.delta","transcript_id":"u1","transcription_type":"interim","text":"hel"}`)
			send(c, `{"event_type":"output.transcript.delta","transcript_id":"u1","transcription_type":"final","text":"hello"}`)
			send(c, `{"event_type":"output.transcript.stop","transcript_id":"u1"}`)
			send(c, `{"event_type":"output.audio.start","mime_type":"audio/pcm;rate=24000","stream_id":"a"}`)
			send(c, `{"event_type":"output.audio.append","stream_id":"a","data":"AAAA"}`)
			send(c, `{"event_type":"output.transcript.start","transcript_id":"m1","source":"model"}`)
			send(c, `{"event_type":"output.transcript.delta","transcript_id":"m1","transcription_type":"final","text":"Hi "}`)
			send(c, `{"event_type":"output.transcript.delta","transcript_id":"m1","transcription_type":"final","text":"there"}`)
			send(c, `{"event_type":"function_call","call_id":"c1","name":"ask","arguments":{"request":"x"}}`)
			send(c, `{"event_type":"interaction.status_update","status":"idle","usage":{"total_input_tokens":10,"total_output_tokens":5,"total_thought_tokens":3,"total_cached_tokens":2,"total_tool_use_tokens":1}}`)
			send(c, `{"event_type":"output.audio.stop","stream_id":"a"}`)
			send(c, `{"event_type":"output.transcript.stop","transcript_id":"m1"}`)
			send(c, `{"event_type":"interaction.requires_reconnection"}`)
			// Google closes the drained connection once the client has
			// had time to see the drain.
			time.Sleep(200 * time.Millisecond)
			_ = c.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(time.Second))
		case 2:
			results <- readUntil(t, c, "function_result")
			send(c, `{"event_type":"interaction.status_update","status":"in_progress","usage":{"total_input_tokens":20,"total_output_tokens":6}}`)
			readUntil(t, c, "interaction.complete")
			send(c, `{"event_type":"interaction.completed","usage":{"total_input_tokens":30,"total_output_tokens":7,"total_thought_tokens":4,"total_cached_tokens":5}}`)
		}
	})
	params := json.RawMessage(`{"type":"object"}`)
	s, err := f.dialer().Dial(context.Background(), live.Config{
		Model: "gemini-live-duplex-1", Instructions: "be brief",
		Tools:   []live.Tool{{Name: "ask", Description: "hand over", Parameters: params}},
		History: []live.Turn{{FromPerson: true, Text: "hi"}, {Text: "hello"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if s.Caps() != (live.Caps{FullDuplex: true, AutoTurns: true, MaxFPS: 1}) {
		t.Fatalf("caps = %+v", s.Caps())
	}
	for _, unsupported := range []error{s.SendText("x"), s.EndTurn(), s.SendImage(live.Image{})} {
		if unsupported != live.ErrUnsupported {
			t.Fatalf("got %v, want ErrUnsupported", unsupported)
		}
	}
	f.mu.Lock()
	body := f.body
	f.mu.Unlock()
	if body["model"] != "gemini-live-duplex-1" || body["store"] != false || body["system_instruction"] != "be brief" || body["input_mode"] != "silent" {
		t.Fatalf("create body = %v", body)
	}
	if steps := body["input"].([]any); len(steps) != 2 || steps[0].(map[string]any)["type"] != "user_input" || steps[1].(map[string]any)["type"] != "model_output" {
		t.Fatalf("history = %v", body["input"])
	}
	if tools := body["tools"].([]any); tools[0].(map[string]any)["name"] != "ask" || tools[0].(map[string]any)["type"] != "function" {
		t.Fatalf("tools = %v", body["tools"])
	}

	ev := s.Events()
	got, _ := waitFor(t, ev, live.EventTranscript)
	if got.Text != "hello" || got.Final || got.ItemID != "u1" {
		t.Fatalf("person delta = %+v", got)
	}
	got, _ = waitFor(t, ev, live.EventTranscript)
	if got.Text != "hello" || !got.Final {
		t.Fatalf("person final = %+v", got)
	}
	var texts []string
	for {
		e, _ := waitFor(t, ev, live.EventText)
		texts = append(texts, e.Text)
		if e.Final {
			break
		}
	}
	if len(texts) != 3 || texts[0] != "Hi " || texts[1] != "there" || texts[2] != "Hi there" {
		t.Fatalf("reply texts = %q", texts)
	}
	done, _ := waitFor(t, ev, live.EventResponseDone)
	if done.Usage == nil || done.Usage.InputTokens != 11 || done.Usage.ThinkingTokens != 3 || done.Usage.CachedTokens != 2 || done.Usage.OutputTokens != 5 {
		t.Fatalf("response done usage = %+v", done.Usage)
	}
	waitFor(t, ev, live.EventReconnecting)
	// The answer to the call made before the drain must reach the new
	// connection.
	if err := s.SendToolResult(live.ToolResult{CallID: "c1", Output: json.RawMessage(`"done"`)}); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-results:
		if r["call_id"] != "c1" || r["name"] != "ask" || r["is_error"] != false || r["result"].(map[string]any)["output"] != "done" {
			t.Fatalf("function_result = %v", r)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no function_result after reconnect")
	}
	usage, _ := waitFor(t, ev, live.EventUsage)
	if usage.Usage.InputTokens != 20 {
		t.Fatalf("usage event = %+v", usage.Usage)
	}
	final, err := s.Close(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if final.InputTokens != 30 || final.OutputTokens != 7 || final.ThinkingTokens != 4 || final.CachedTokens != 5 || final.Seconds <= 0 {
		t.Fatalf("final usage = %+v", final)
	}
	for e := range ev {
		if e.Kind == live.EventError {
			t.Fatalf("unexpected error %+v", e.Err)
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.conns != 2 {
		t.Fatalf("connections = %d, want 2", f.conns)
	}
}

func TestAudioStreamsSilenceAndMutes(t *testing.T) {
	chunks := make(chan []byte, 64)
	f := newFakeGoogle(t, func(n int, c *websocket.Conn) {
		for {
			_, raw, err := c.ReadMessage()
			if err != nil {
				return
			}
			var m map[string]any
			_ = json.Unmarshal(raw, &m)
			if m["event_type"] != "input.audio.append" {
				continue
			}
			data, _ := base64.StdEncoding.DecodeString(m["data"].(string))
			select {
			case chunks <- data:
			default:
			}
		}
	})
	s, err := f.dialer().Dial(context.Background(), live.Config{Model: "gemini-live-duplex-1"})
	if err != nil {
		t.Fatal(err)
	}
	speech := bytes.Repeat([]byte{1}, 3200)
	_ = s.SendAudio(speech)
	var sawSpeech, sawSilence bool
	for !sawSpeech || !sawSilence {
		select {
		case c := <-chunks:
			if bytes.Equal(c, speech) {
				sawSpeech = true
			} else if len(c) == silentChunk && bytes.Count(c, []byte{0}) == silentChunk {
				sawSilence = true
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("speech %v silence %v", sawSpeech, sawSilence)
		}
	}
	_ = s.Mute(true)
	_ = s.SendAudio(speech)
	for i := 0; i < 3; i++ {
		if c := <-chunks; bytes.Count(c, []byte{0}) != len(c) {
			t.Fatal("muted audio was sent")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	_, _ = s.Close(ctx)
}

func TestFramesThrottledAndBilled(t *testing.T) {
	frames := make(chan string, 8)
	f := newFakeGoogle(t, func(n int, c *websocket.Conn) {
		_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
		for {
			_, data, err := c.ReadMessage()
			if err != nil {
				return
			}
			var m map[string]any
			_ = json.Unmarshal(data, &m)
			switch m["event_type"] {
			case "input.video.append":
				frames <- m["mime_type"].(string)
			case "interaction.complete":
				send(c, `{"event_type":"interaction.completed"}`)
			}
		}
	})
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	now := t0
	d := f.dialer()
	d.now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	at := func(offset time.Duration) { mu.Lock(); now = t0.Add(offset); mu.Unlock() }
	s, err := d.Dial(context.Background(), live.Config{Model: "gemini-live-duplex-1"})
	if err != nil {
		t.Fatal(err)
	}
	jpeg := live.Image{MIME: "image/jpeg", Data: []byte{0xff, 0xd8}}
	_ = s.SendFrame(jpeg)
	at(500 * time.Millisecond)
	_ = s.SendFrame(jpeg) // dropped: under a second after the last
	at(1200 * time.Millisecond)
	_ = s.SendFrame(jpeg)
	at(5 * time.Second)
	u, err := s.Close(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(frames) != 2 {
		t.Fatalf("frames sent = %d, want 2", len(frames))
	}
	if u.VideoSeconds != 2 || u.Seconds != 3 {
		t.Fatalf("seconds = %v audio, %v video; want 3 and 2", u.Seconds, u.VideoSeconds)
	}
}

func TestProviderErrorEndsSession(t *testing.T) {
	f := newFakeGoogle(t, func(n int, c *websocket.Conn) {
		send(c, `{"event_type":"error","error":{"code":"resource_exhausted","message":"quota"}}`)
		time.Sleep(100 * time.Millisecond)
	})
	s, err := f.dialer().Dial(context.Background(), live.Config{Model: "gemini-live-duplex-1"})
	if err != nil {
		t.Fatal(err)
	}
	e, _ := waitFor(t, s.Events(), live.EventError)
	if e.Err.Code != live.CodeProviderError || e.Err.Recoverable {
		t.Fatalf("error = %+v", e.Err)
	}
	if _, ok := <-s.Events(); ok {
		t.Fatal("events not closed after a provider error")
	}
	if err := s.SendAudio([]byte{0, 0}); err != live.ErrClosed {
		t.Fatalf("send after end = %v", err)
	}
}

func TestCreateErrors(t *testing.T) {
	f := newFakeGoogle(t, func(int, *websocket.Conn) {})
	d := f.dialer()
	d.APIKey = "wrong"
	_, err := d.Dial(context.Background(), live.Config{Model: "gemini-live-duplex-1"})
	if le, ok := err.(*live.Error); !ok || le.Code != live.CodeAuth {
		t.Fatalf("err = %v", err)
	}
}

func TestUnknownTurnsAreRefused(t *testing.T) {
	d := &Dialer{BaseURL: "http://127.0.0.1:1/v1beta"}
	_, err := d.Dial(context.Background(), live.Config{Model: "gemini-live-duplex-1", Turns: "sometimes"})
	if le, ok := err.(*live.Error); !ok || le.Code != live.CodeInvalidRequest {
		t.Fatalf("err = %v; want invalid_request", err)
	}
}

func TestEndpoints(t *testing.T) {
	d := &Dialer{}
	if d.interactionsURL() != DefaultBaseURL+"/interactions" || d.liveURL() != "wss://generativelanguage.googleapis.com/v1beta/interactions/live" {
		t.Fatalf("endpoints %s %s", d.interactionsURL(), d.liveURL())
	}
}

// collectResponse reads events up to the next ResponseDone and returns the
// calls and final model text it carried.
func collectResponse(t *testing.T, events <-chan live.Event) (calls []string, texts []string) {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		select {
		case e, ok := <-events:
			if !ok {
				t.Fatalf("events closed before response done (calls %v, texts %v)", calls, texts)
			}
			switch {
			case e.Kind == live.EventToolCall:
				calls = append(calls, e.Call.Name)
			case e.Kind == live.EventText && e.Final:
				texts = append(texts, e.Text)
			case e.Kind == live.EventResponseDone:
				return calls, texts
			}
		case <-timeout:
			t.Fatalf("no response done (calls %v, texts %v)", calls, texts)
		}
	}
}

func spoken(c *websocket.Conn, id, text string) {
	send(c, `{"event_type":"output.transcript.start","transcript_id":"`+id+`","source":"model"}`)
	send(c, `{"event_type":"output.transcript.delta","transcript_id":"`+id+`","transcription_type":"final","text":"`+text+`"}`)
	send(c, `{"event_type":"output.transcript.stop","transcript_id":"`+id+`"}`)
}

// Duplex's voice announces an action and goes idle before its background
// model's call arrives (run 858e80fc): the call belongs to that response.
func TestCallAfterIdleJoinsTheResponse(t *testing.T) {
	f := newFakeGoogle(t, func(n int, c *websocket.Conn) {
		send(c, `{"event_type":"interaction.status_update","status":"in_progress"}`)
		spoken(c, "m1", "I'll launch Blender for you.")
		send(c, `{"event_type":"interaction.status_update","status":"idle"}`)
		time.Sleep(100 * time.Millisecond)
		send(c, `{"event_type":"function_call","call_id":"c1","name":"launch","arguments":{"app":"Blender"}}`)
		readUntil(t, c, "interaction.complete")
	})
	d := f.dialer()
	d.textSettle = time.Second
	s, err := d.Dial(context.Background(), live.Config{Model: "gemini-live-duplex-1"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(context.Background())
	calls, texts := collectResponse(t, s.Events())
	if len(calls) != 1 || calls[0] != "launch" || len(texts) != 1 {
		t.Fatalf("response = calls %v texts %q; want the late call with the announcement", calls, texts)
	}
}

// With a call open the interaction need not go idle until its result is
// back: the response ends shortly after the call so the call can run.
func TestCallWithoutIdleEnds(t *testing.T) {
	f := newFakeGoogle(t, func(n int, c *websocket.Conn) {
		send(c, `{"event_type":"interaction.status_update","status":"in_progress"}`)
		send(c, `{"event_type":"function_call","call_id":"c1","name":"click","arguments":{}}`)
		send(c, `{"event_type":"function_call","call_id":"c2","name":"type","arguments":"{\"text\":\"hi\"}"}`)
		readUntil(t, c, "interaction.complete")
	})
	d := f.dialer()
	d.callSettle = 50 * time.Millisecond
	s, err := d.Dial(context.Background(), live.Config{Model: "gemini-live-duplex-1"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(context.Background())
	calls, _ := collectResponse(t, s.Events())
	if len(calls) != 2 {
		t.Fatalf("calls = %v; want both parallel calls in one response", calls)
	}
}

// A spoken-only reply ends once it has been idle for textSettle; speech
// resuming meanwhile keeps it open.
func TestSpokenReplyEndsAfterSettle(t *testing.T) {
	f := newFakeGoogle(t, func(n int, c *websocket.Conn) {
		spoken(c, "m1", "Sure.")
		send(c, `{"event_type":"interaction.status_update","status":"idle"}`)
		time.Sleep(50 * time.Millisecond)
		spoken(c, "m2", "Anything else?")
		send(c, `{"event_type":"interaction.status_update","status":"idle"}`)
		readUntil(t, c, "interaction.complete")
	})
	d := f.dialer()
	d.textSettle = 300 * time.Millisecond
	s, err := d.Dial(context.Background(), live.Config{Model: "gemini-live-duplex-1"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(context.Background())
	start := time.Now()
	calls, texts := collectResponse(t, s.Events())
	if len(calls) != 0 || len(texts) != 2 {
		t.Fatalf("response = calls %v texts %q; want both lines, no calls", calls, texts)
	}
	if took := time.Since(start); took < 300*time.Millisecond {
		t.Fatalf("response ended after %v, before the settle", took)
	}
}
