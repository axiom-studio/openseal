package wire

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/axiom-studio/openseal/pkg/llm/live"
)

// recorder is a live.Session that records what Apply sent it.
type recorder struct {
	audio   [][]byte
	frames  []live.Image
	images  []live.Image
	results []live.ToolResult
	texts   []string
	turns   int
	muted   []bool
}

func (r *recorder) SendAudio(pcm []byte) error   { r.audio = append(r.audio, pcm); return nil }
func (r *recorder) SendFrame(f live.Image) error { r.frames = append(r.frames, f); return nil }
func (r *recorder) SendImage(i live.Image) error { r.images = append(r.images, i); return nil }
func (r *recorder) SendToolResult(t live.ToolResult) error {
	r.results = append(r.results, t)
	return nil
}
func (r *recorder) SendText(t string) error                   { r.texts = append(r.texts, t); return nil }
func (r *recorder) EndTurn() error                            { r.turns++; return nil }
func (r *recorder) Mute(on bool) error                        { r.muted = append(r.muted, on); return nil }
func (r *recorder) Events() <-chan live.Event                 { return nil }
func (r *recorder) Caps() live.Caps                           { return live.Caps{} }
func (r *recorder) Close(context.Context) (live.Usage, error) { return live.Usage{}, nil }

func apply(t *testing.T, s live.Session, data []byte) error {
	t.Helper()
	m, err := Decode(data)
	if err != nil {
		t.Fatal(err)
	}
	return Apply(s, m)
}

func TestClientEventsApplyToTheSession(t *testing.T) {
	r := &recorder{}
	png := live.Image{MIME: "image/png", Data: []byte{1, 2, 3}}
	for _, data := range [][]byte{
		ClientAudio([]byte{9, 8}), ClientCommit(), ClientResponse(), ClientFrame(live.Image{MIME: "image/jpeg", Data: []byte{7}}),
		ClientMute(true), ClientImage(png), ClientText("hi"),
		ClientToolResult(live.ToolResult{CallID: "c1", Name: "act", Output: json.RawMessage(`{"ok":true}`), Failed: true}),
	} {
		if err := apply(t, r, data); err != nil {
			t.Fatalf("apply %s: %v", data, err)
		}
	}
	if len(r.audio) != 1 || string(r.audio[0]) != string([]byte{9, 8}) || r.turns != 1 || len(r.frames) != 1 || r.frames[0].MIME != "image/jpeg" {
		t.Fatalf("audio/turn/frame: %+v", r)
	}
	if len(r.muted) != 1 || !r.muted[0] || len(r.images) != 1 || string(r.images[0].Data) != string(png.Data) || r.images[0].MIME != "image/png" {
		t.Fatalf("mute/image: %+v", r)
	}
	if len(r.texts) != 1 || r.texts[0] != "hi" || len(r.results) != 1 || r.results[0].CallID != "c1" || !r.results[0].Failed || string(r.results[0].Output) != `{"ok":true}` {
		t.Fatalf("text/result: %+v", r)
	}
	if err := apply(t, r, ClientClose()); !errors.Is(err, ErrClose) {
		t.Fatalf("close: %v", err)
	}
}

func TestSessionUpdateIsRefused(t *testing.T) {
	err := apply(t, &recorder{}, []byte(`{"type":"session.update","session":{"model":"x"}}`))
	var liveErr *live.Error
	if !errors.As(err, &liveErr) || liveErr.Code != live.CodeInvalidRequest {
		t.Fatalf("got %v", err)
	}
}

func TestPlainTextToolOutputBecomesAJSONString(t *testing.T) {
	r := &recorder{}
	if err := apply(t, r, []byte(`{"type":"conversation.item.create","item":{"type":"function_call_output","call_id":"c","output":"done"}}`)); err != nil {
		t.Fatal(err)
	}
	if string(r.results[0].Output) != `"done"` {
		t.Fatalf("output %s", r.results[0].Output)
	}
}

func TestEventsRoundTrip(t *testing.T) {
	usage := &live.Usage{InputTokens: 10, CachedTokens: 4, OutputTokens: 2}
	for _, e := range []live.Event{
		{Kind: live.EventTranscript, ItemID: "i", Text: "op"},
		{Kind: live.EventTranscript, ItemID: "i", Text: "open spotify", Final: true},
		{Kind: live.EventText, ItemID: "r", Text: "Do"},
		{Kind: live.EventText, ItemID: "r", Text: "Done.", Final: true},
		{Kind: live.EventToolCall, Call: &live.ToolCall{ID: "c", Name: "act", Arguments: json.RawMessage(`{"x":1}`)}},
		{Kind: live.EventSpeechStarted}, {Kind: live.EventSpeechStopped},
		{Kind: live.EventResponseDone, Usage: usage}, {Kind: live.EventUsage, Usage: usage},
		{Kind: live.EventReconnecting},
		{Kind: live.EventError, Err: &live.Error{Code: live.CodeSessionsFull, Message: "full"}},
	} {
		m, err := Decode(EncodeEvent(e))
		if err != nil {
			t.Fatal(err)
		}
		got, ok := DecodeEvent(m)
		if !ok {
			t.Fatalf("%v not an event", e.Kind)
		}
		want, _ := json.Marshal(e)
		have, _ := json.Marshal(got)
		if string(want) != string(have) {
			t.Fatalf("%v: got %s want %s", e.Kind, have, want)
		}
	}
	m, _ := Decode(SessionCreated("s", "m", live.Caps{ManualTurns: true}))
	if _, ok := DecodeEvent(m); ok || m.Capabilities == nil || !m.Capabilities.ManualTurns || m.Session.Model != "m" {
		t.Fatalf("session.created: %+v", m)
	}
}

func TestTurnsRideTheRequestAndCaps(t *testing.T) {
	data, _ := json.Marshal(SessionRequest{Model: "m", Turns: live.TurnsAuto})
	var req SessionRequest
	if err := json.Unmarshal(data, &req); err != nil || req.Turns != live.TurnsAuto {
		t.Fatalf("request %s -> %+v, %v", data, req, err)
	}
	if manual, _ := json.Marshal(SessionRequest{Model: "m"}); strings.Contains(string(manual), "turns") {
		t.Fatalf("push to talk request %s names turns", manual)
	}
	m, _ := Decode(SessionCreated("s", "m", live.Caps{ManualTurns: true, AutoTurns: true}))
	if m.Capabilities == nil || !m.Capabilities.AutoTurns {
		t.Fatalf("session.created: %+v", m)
	}
	m, _ = Decode(EncodeEvent(live.Event{Kind: live.EventSpeechStopped, ItemID: "i1"}))
	if m.Type != TypeSpeechStopped || m.ItemID != "i1" {
		t.Fatalf("speech stopped = %+v", m)
	}
}
