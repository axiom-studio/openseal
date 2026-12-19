package livestep

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/axiom-studio/openseal/pkg/llm/live"
	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/remoteloop"
)

type fakeSession struct {
	caps   live.Caps
	events chan live.Event

	mu  sync.Mutex
	log []string
}

func newFake(caps live.Caps) *fakeSession {
	return &fakeSession{caps: caps, events: make(chan live.Event, 64)}
}

func (f *fakeSession) record(s string) error {
	f.mu.Lock()
	f.log = append(f.log, s)
	f.mu.Unlock()
	return nil
}

func (f *fakeSession) calls() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.log, " ")
}

func (f *fakeSession) SendAudio([]byte) error { return f.record("audio") }
func (f *fakeSession) SendFrame(img live.Image) error {
	if f.caps.MaxFPS == 0 {
		return live.ErrUnsupported
	}
	return f.record("frame:" + string(img.Data))
}
func (f *fakeSession) SendImage(img live.Image) error {
	if !f.caps.ImageItems {
		return live.ErrUnsupported
	}
	return f.record("image:" + string(img.Data))
}
func (f *fakeSession) SendToolResult(r live.ToolResult) error {
	return f.record("result:" + r.CallID + "=" + string(r.Output))
}
func (f *fakeSession) SendText(text string) error {
	if !f.caps.TextTurns {
		return live.ErrUnsupported
	}
	return f.record("text:" + strings.SplitN(text, "\n", 2)[0])
}
func (f *fakeSession) EndTurn() error {
	if !f.caps.ManualTurns {
		return live.ErrUnsupported
	}
	return f.record("end")
}
func (f *fakeSession) Mute(on bool) error {
	if on {
		return f.record("mute")
	}
	return f.record("unmute")
}
func (f *fakeSession) Events() <-chan live.Event { return f.events }
func (f *fakeSession) Caps() live.Caps           { return f.caps }
func (f *fakeSession) Close(context.Context) (live.Usage, error) {
	close(f.events)
	return live.Usage{}, nil
}

type fakeDialer struct {
	session *fakeSession
	config  live.Config
}

func (d *fakeDialer) Dial(_ context.Context, c live.Config) (live.Session, error) {
	d.config = c
	return d.session, nil
}

var realtime = live.Caps{ManualTurns: true, TextTurns: true, SyncTools: true, ImageItems: true}
var handsFree = live.Caps{ManualTurns: true, AutoTurns: true, TextTurns: true, SyncTools: true, ImageItems: true}
var duplex = live.Caps{FullDuplex: true, AutoTurns: true, MaxFPS: 1}

const sessionID = "session-1"

func testFrame() *remoteloop.Frame {
	text := func(s string) []models.ContentPart {
		return []models.ContentPart{{Type: models.ContentPartText, Text: s}}
	}
	return &remoteloop.Frame{
		RunID: "run-1", LeaseID: "lease-1", StepID: "step-1", FirstStep: 1, LiveModel: "openai/gpt-realtime-2.1",
		Trigger: remoteloop.Trigger{MessageID: "m2"},
		Request: models.ModelStepRequest{
			System: models.ModelStepSystem{AgentInstructions: []string{"Work the screen."}},
			Tools: []models.ModelStepTool{{Name: "computer_click", Description: "Click.", InputSchema: map[string]interface{}{"type": "object"}},
				{Name: "finish", Description: "Finish.", InputSchema: map[string]interface{}{"type": "object"}}},
		},
		Path: remoteloop.Path{Session: &models.AgentSession{ID: sessionID}, Chain: []*models.AgentSession{{ID: sessionID}}, Entries: []*models.SessionEntry{
			{ID: "e1", Type: models.SessionEntryUser, User: &models.UserEntry{Origin: models.UserEntryChannelMessage, MessageID: "m1", Content: text("open notes")}},
			{ID: "e2", Type: models.SessionEntryAssistant, Assistant: &models.AssistantEntry{Text: "Opened Notes."}},
			{ID: "e3", Type: models.SessionEntryUser, User: &models.UserEntry{Origin: models.UserEntryChannelMessage, MessageID: "m2", Content: text("open spotify")}},
		}},
	}
}

func picture(data string) models.ContentPart {
	return models.ContentPart{Type: models.ContentPartImage, MediaType: "image/jpeg", DataBase64: base64.StdEncoding.EncodeToString([]byte(data))}
}

// firstRequest is the first step's request: the history, the trigger and
// the start screen.
func firstRequest() models.ModelStepRequest {
	return models.ModelStepRequest{StepID: "step-1", SessionID: sessionID, Entries: []models.SessionEntryView{
		{ID: "e1", Type: models.SessionEntryUser, User: &models.UserEntryView{Content: []models.ContentPart{{Type: models.ContentPartText, Text: "open notes"}}}},
		{ID: "e2", Type: models.SessionEntryAssistant, Assistant: &models.AssistantEntry{Text: "Opened Notes."}},
		{ID: "e3", Type: models.SessionEntryUser, User: &models.UserEntryView{Content: []models.ContentPart{{Type: models.ContentPartText, Text: "open spotify"}}}},
		{ID: models.SessionEntryID(sessionID, models.ObservationSourceKey("step-1")), Type: models.SessionEntryUser,
			User: &models.UserEntryView{Content: []models.ContentPart{{Type: models.ContentPartText, Text: "Screen at start"}, picture("start")}}},
	}}
}

// secondRequest adds the first step's assistant entry and its call's
// result with a screenshot.
func secondRequest() models.ModelStepRequest {
	req := firstRequest()
	req.StepID = "step-2"
	req.Entries = append(req.Entries,
		models.SessionEntryView{ID: models.SessionEntryID(sessionID, models.AssistantEntryKey("step-1")), Type: models.SessionEntryAssistant,
			Assistant: &models.AssistantEntry{ToolCalls: []models.ModelToolCall{{ID: "c1", Name: "computer_click"}}}},
		models.SessionEntryView{ID: "t1", Type: models.SessionEntryTool, Tool: &models.ToolEntryView{CallID: "c1", Name: "computer_click",
			Result: models.ToolResultView{Content: []models.ContentPart{{Type: models.ContentPartText, Text: "clicked"}, picture("after")}}}},
	)
	return req
}

func open(t *testing.T, caps live.Caps) (*Conversation, *fakeSession, *fakeDialer) {
	t.Helper()
	return openTurns(t, caps, live.TurnsManual, nil)
}

func openTurns(t *testing.T, caps live.Caps, turns live.Turns, observe func(live.Event)) (*Conversation, *fakeSession, *fakeDialer) {
	t.Helper()
	fake := newFake(caps)
	dialer := &fakeDialer{session: fake}
	conv, err := Open(t.Context(), dialer, testFrame(), turns, observe)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = conv.Close(context.Background()) })
	return conv, fake, dialer
}

func respond(f *fakeSession, usage live.Usage, events ...live.Event) {
	for _, e := range events {
		f.events <- e
	}
	f.events <- live.Event{Kind: live.EventResponseDone, Usage: &usage}
}

func call(id, name string) live.Event {
	return live.Event{Kind: live.EventToolCall, Call: &live.ToolCall{ID: id, Name: name, Arguments: json.RawMessage(`{"x":1}`)}}
}

func step(t *testing.T, h *Host, req models.ModelStepRequest) models.ModelStepResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	result, err := h.ExecuteModelStep(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestConfigSeedsFromTheFrame(t *testing.T) {
	c := Config(testFrame())
	if c.Model != "openai/gpt-realtime-2.1" || !strings.Contains(c.Instructions, "Work the screen.") {
		t.Fatalf("config = %+v", c)
	}
	if len(c.Tools) != 2 || c.Tools[0].Name != "computer_click" || string(c.Tools[0].Parameters) != `{"type":"object"}` {
		t.Fatalf("tools = %+v", c.Tools)
	}
	want := []live.Turn{{FromPerson: true, Text: "open notes"}, {Text: "Opened Notes."}}
	if len(c.History) != 2 || c.History[0] != want[0] || c.History[1] != want[1] {
		t.Fatalf("history = %+v; want %+v without the trigger", c.History, want)
	}
}

func TestRealtimeStepsSendOnlyTheDelta(t *testing.T) {
	conv, fake, _ := open(t, realtime)
	h, err := conv.Host(testFrame())
	if err != nil {
		t.Fatal(err)
	}
	// Spoken, then let go before the first step: the turn ends right after
	// the start screen goes in.
	conv.StartTask()
	_ = conv.Press()
	_ = conv.Audio([]byte{0, 0})
	_ = conv.Release()
	respond(fake, live.Usage{InputTokens: 100, OutputTokens: 10}, live.Event{Kind: live.EventText, ItemID: "i1", Text: "Clicking."}, call("c1", "computer_click"))
	first := step(t, h, firstRequest())
	if got := fake.calls(); got != "audio text:Screen at start image:start end" {
		t.Fatalf("first step sent %q", got)
	}
	a := first.Assistant
	if a.Provider != Provider || a.Model != "openai/gpt-realtime-2.1" || a.StopReason != models.ModelStopToolCalls ||
		len(a.ToolCalls) != 1 || a.ToolCalls[0].ID != "c1" || first.Narration != "Clicking." || a.Usage.InputTokens != 100 {
		t.Fatalf("first result = %+v", first)
	}
	fake.log = nil
	respond(fake, live.Usage{InputTokens: 250, OutputTokens: 14}, live.Event{Kind: live.EventText, ItemID: "i2", Text: "Done", Final: true})
	second := step(t, h, secondRequest())
	if got := fake.calls(); got != `result:c1="clicked" image:after end` {
		t.Fatalf("second step sent %q", got)
	}
	if second.Assistant.Text != "Done" || len(second.Assistant.ToolCalls) != 0 || second.Assistant.Usage.InputTokens != 150 || second.Assistant.Usage.OutputTokens != 4 {
		t.Fatalf("second result = %+v", second.Assistant)
	}
}

func TestATypedTriggerIsSentAsText(t *testing.T) {
	conv, fake, _ := open(t, realtime)
	h, _ := conv.Host(testFrame())
	conv.StartTask()
	respond(fake, live.Usage{}, live.Event{Kind: live.EventText, ItemID: "i1", Text: "Hi", Final: true})
	step(t, h, firstRequest())
	if got := fake.calls(); got != "text:open spotify text:Screen at start image:start end" {
		t.Fatalf("sent %q", got)
	}
}

func TestCallsBeforeTheRunAreHeldForIt(t *testing.T) {
	conv, fake, _ := open(t, realtime)
	_ = conv.seeded() // a warm session: its first task is long done
	// An old response nobody asked for is dropped when the task starts.
	respond(fake, live.Usage{}, live.Event{Kind: live.EventText, ItemID: "old", Text: "stale", Final: true})
	waitRounds(t, conv, 1)
	conv.StartTask()
	_ = conv.Press()
	_ = conv.Audio([]byte{1})
	_ = conv.Release()
	respond(fake, live.Usage{}, call("c1", "computer_click"))
	waitRounds(t, conv, 1)
	if strings.Contains(fake.calls(), "result") {
		t.Fatal("something answered the call before the run took it")
	}
	h, _ := conv.Host(testFrame())
	result := step(t, h, firstRequest())
	if len(result.Assistant.ToolCalls) != 1 || result.Assistant.ToolCalls[0].ID != "c1" {
		t.Fatalf("first step = %+v; want the held call", result.Assistant)
	}
	if got := fake.calls(); got != "audio end text:Screen at start image:start" {
		t.Fatalf("sent %q; the release ended the turn and the step adds no second one", got)
	}
}

func waitRounds(t *testing.T, conv *Conversation, n int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		conv.mu.Lock()
		got := len(conv.rounds)
		conv.mu.Unlock()
		if got >= n {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("no %d rounds", n)
}

func TestPushToTalkByCaps(t *testing.T) {
	conv, fake, _ := open(t, duplex)
	_ = conv.Audio([]byte{0})
	_ = conv.Press()
	_ = conv.Audio([]byte{1})
	_ = conv.Release()
	if got := fake.calls(); got != "mute audio unmute audio mute" {
		t.Fatalf("duplex sent %q", got)
	}
	rt, rfake, _ := open(t, realtime)
	_ = rt.seeded()
	_ = rt.Audio([]byte{0})
	_ = rt.Press()
	_ = rt.Audio([]byte{1})
	_ = rt.Release()
	if got := rfake.calls(); got != "audio end" {
		t.Fatalf("realtime sent %q; want audio only while held, then end", got)
	}
}

func TestDuplexGetsFramesAndRefusesUnspokenWords(t *testing.T) {
	conv, fake, _ := open(t, duplex)
	h, _ := conv.Host(testFrame())
	conv.StartTask()
	_ = conv.Press()
	_ = conv.Audio([]byte{1})
	_ = conv.Release()
	respond(fake, live.Usage{}, call("c1", "computer_click"))
	step(t, h, firstRequest())
	if got := fake.calls(); got != "mute unmute audio mute frame:start" {
		t.Fatalf("sent %q", got)
	}
	typed, _, _ := open(t, duplex)
	th, _ := typed.Host(testFrame())
	_, err := th.ExecuteModelStep(t.Context(), firstRequest())
	var failed *live.Error
	if !errors.As(err, &failed) || failed.Code != live.CodeInvalidRequest {
		t.Fatalf("typed words to duplex = %v; want invalid_request", err)
	}
}

func TestEmptyDuplexResponsesAreNotSteps(t *testing.T) {
	conv, fake, _ := open(t, duplex)
	respond(fake, live.Usage{Seconds: 2})
	respond(fake, live.Usage{Seconds: 5}, call("c1", "computer_click"))
	waitRounds(t, conv, 1)
	r, err := conv.next(t.Context())
	if err != nil || len(r.Calls) != 1 || r.Usage.Seconds != 5 {
		t.Fatalf("round = %+v, %v", r, err)
	}
}

func TestASessionFailureEndsTheStep(t *testing.T) {
	conv, fake, _ := open(t, realtime)
	h, _ := conv.Host(testFrame())
	fake.events <- live.Event{Kind: live.EventError, Err: &live.Error{Code: live.CodeProviderError, Recoverable: true}}
	fake.events <- live.Event{Kind: live.EventError, Err: &live.Error{Code: live.CodeSessionsFull}}
	_, err := h.ExecuteModelStep(t.Context(), firstRequest())
	var failed *live.Error
	if !errors.As(err, &failed) || failed.Code != live.CodeSessionsFull {
		t.Fatalf("err = %v; want live_sessions_full", err)
	}
	if conv.Fits(testFrame(), live.TurnsManual) {
		t.Fatal("a failed session fits a run")
	}
}

func TestFits(t *testing.T) {
	conv, fake, _ := open(t, realtime)
	h, _ := conv.Host(testFrame())
	respond(fake, live.Usage{}, call("c1", "computer_click"))
	step(t, h, firstRequest())
	next := testFrame()
	next.Path.Entries = append(next.Path.Entries,
		&models.SessionEntry{ID: models.SessionEntryID(sessionID, models.AssistantEntryKey("step-1")), Type: models.SessionEntryAssistant},
		&models.SessionEntry{ID: "t1", Type: models.SessionEntryTool, ToolCallID: "c1"},
		&models.SessionEntry{ID: "m3", Type: models.SessionEntryUser})
	if !conv.Fits(next, live.TurnsManual) {
		t.Fatal("the next run of the chat does not fit; its own steps and a new message are all it missed")
	}
	other := testFrame()
	other.Path.Entries = append(other.Path.Entries, &models.SessionEntry{ID: "std", Type: models.SessionEntryAssistant})
	if conv.Fits(other, live.TurnsManual) {
		t.Fatal("a run continued by the standard model fits")
	}
	changed := testFrame()
	changed.Request.Tools = changed.Request.Tools[:1]
	if conv.Fits(changed, live.TurnsManual) {
		t.Fatal("a run with other tools fits")
	}
	if conv.Fits(next, live.TurnsAuto) {
		t.Fatal("a push to talk session fits a hands-free run")
	}
	wrong := testFrame()
	wrong.LiveModel = "google/gemini-live-duplex-1"
	if _, err := conv.Host(wrong); err == nil {
		t.Fatal("a host for another model")
	}
}

func TestOpenAsksForTheTurns(t *testing.T) {
	_, _, dialer := openTurns(t, handsFree, live.TurnsAuto, nil)
	if dialer.config.Turns != live.TurnsAuto {
		t.Fatalf("dialed turns %q", dialer.config.Turns)
	}
	manual, auto := Config(testFrame()), Config(testFrame())
	auto.Turns = live.TurnsAuto
	if Fingerprint(manual) == Fingerprint(auto) {
		t.Fatal("push to talk and hands-free sessions share a fingerprint")
	}
}

// waitFor waits until the session was asked for want.
func waitFor(t *testing.T, fake *fakeSession, want string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if fake.calls() == want {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("sent %q, want %q", fake.calls(), want)
}

func TestHeardSpeechEndsTheTurn(t *testing.T) {
	var mu sync.Mutex
	var seen []live.EventKind
	conv, fake, _ := openTurns(t, handsFree, live.TurnsAuto, func(e live.Event) {
		mu.Lock()
		seen = append(seen, e.Kind)
		mu.Unlock()
	})
	_ = conv.seeded() // a warm session
	_ = conv.Press()
	_ = conv.Audio([]byte{1})
	fake.events <- live.Event{Kind: live.EventSpeechStarted}
	fake.events <- live.Event{Kind: live.EventSpeechStopped}
	waitFor(t, fake, "audio end")
	// The turn is over: audio waits for the next press, and the app's
	// own release (or a second stop) ends nothing twice.
	_ = conv.Audio([]byte{2})
	fake.events <- live.Event{Kind: live.EventSpeechStopped}
	respond(fake, live.Usage{}, live.Event{Kind: live.EventText, ItemID: "r", Text: "Hi", Final: true})
	waitRounds(t, conv, 1)
	if got := fake.calls(); got != "audio end" {
		t.Fatalf("sent %q", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) < 3 || seen[0] != live.EventSpeechStarted || seen[1] != live.EventSpeechStopped {
		t.Fatalf("observed %v", seen)
	}
	// Hanging up mid-sentence still ends the turn.
	_ = conv.Press()
	_ = conv.Release()
	if got := fake.calls(); got != "audio end end" {
		t.Fatalf("release sent %q", got)
	}
}

func TestSpeechHeardWhileSeedingEndsTheTurnAfterTheStartScreen(t *testing.T) {
	conv, fake, _ := openTurns(t, handsFree, live.TurnsAuto, nil)
	h, _ := conv.Host(testFrame())
	conv.StartTask()
	_ = conv.Press()
	_ = conv.Audio([]byte{1})
	fake.events <- live.Event{Kind: live.EventSpeechStopped}
	waitPressed(t, conv, false)
	respond(fake, live.Usage{}, call("c1", "computer_click"))
	step(t, h, firstRequest())
	if got := fake.calls(); got != "audio text:Screen at start image:start end" {
		t.Fatalf("first step sent %q", got)
	}
}

func TestSpeechStopsOnlyEndTurnsOfAutoSessions(t *testing.T) {
	conv, fake, _ := open(t, realtime)
	_ = conv.seeded()
	_ = conv.Press()
	_ = conv.Audio([]byte{1})
	fake.events <- live.Event{Kind: live.EventSpeechStopped}
	respond(fake, live.Usage{}, live.Event{Kind: live.EventText, ItemID: "r", Text: "x", Final: true})
	waitRounds(t, conv, 1)
	if got := fake.calls(); got != "audio" {
		t.Fatalf("push to talk sent %q on a speech stop", got)
	}
}

func waitPressed(t *testing.T, conv *Conversation, want bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		conv.mu.Lock()
		got := conv.pressed
		conv.mu.Unlock()
		if got == want {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("pressed stayed %v", !want)
}
