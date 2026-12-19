package gemini

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/axiom-studio/openseal/pkg/llm/live"
	"github.com/gorilla/websocket"
)

// event is a Live Interactions server event: only the fields read here.
type event struct {
	Type              string          `json:"event_type"`
	TranscriptID      string          `json:"transcript_id"`
	Source            string          `json:"source"`
	TranscriptionType string          `json:"transcription_type"`
	Text              string          `json:"text"`
	CallID            string          `json:"call_id"`
	Name              string          `json:"name"`
	Arguments         json.RawMessage `json:"arguments"`
	Status            string          `json:"status"`
	Usage             *usage          `json:"usage"`
	Error             *struct {
		Code    any    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func (e event) errorText() string {
	if e.Error == nil {
		return "unknown error"
	}
	if e.Error.Message == "" {
		return fmt.Sprint(e.Error.Code)
	}
	return fmt.Sprint(e.Error.Code) + ": " + e.Error.Message
}

// usage is Google's cumulative usage of a duration-billed session, as the
// status updates and the terminal event carry it.
type usage struct {
	InputTokens   int64 `json:"total_input_tokens"`
	OutputTokens  int64 `json:"total_output_tokens"`
	ThoughtTokens int64 `json:"total_thought_tokens"`
	CachedTokens  int64 `json:"total_cached_tokens"`
	ToolUseTokens int64 `json:"total_tool_use_tokens"`
}

// tokens is u as live.Usage. Tool-use tokens are prompt tokens Google adds
// for tool declarations and results, billed as input, so they count as
// input here.
func (u usage) tokens() live.Usage {
	return live.Usage{
		InputTokens:    u.InputTokens + u.ToolUseTokens,
		CachedTokens:   u.CachedTokens,
		OutputTokens:   u.OutputTokens,
		ThinkingTokens: u.ThoughtTokens,
	}
}

type transcript struct {
	person bool
	text   strings.Builder
}

type session struct {
	d       *Dialer
	id      string
	events  chan live.Event
	started time.Time

	closing    chan struct{} // closed when Close starts
	closeOnce  sync.Once
	readerDone chan struct{} // closed when the reader ends: the session is over
	completed  chan struct{} // closed on interaction.completed or cancelled

	// connMu guards conn, draining and pending, and serializes writes.
	connMu sync.Mutex
	conn   *websocket.Conn
	// draining is set from interaction.requires_reconnection until the
	// new connection is up; tool results meanwhile wait in pending, so a
	// drain never loses an answer the model is waiting for.
	draining bool
	pending  [][]byte

	mu         sync.Mutex
	buf        []byte
	muted      bool
	lastFrame  time.Time
	videoUntil time.Time
	video      time.Duration
	tokens     live.Usage
	ended      time.Time
	names      map[string]string // call id -> function name

	// turnMu guards the response state below: the reader and the settle
	// timer both end responses.
	turnMu      sync.Mutex
	transcripts map[string]*transcript
	modelOpen   int  // model transcripts started and not stopped
	responded   bool // the model said or called something since the last ResponseDone
	calls       int  // calls made since the last ResponseDone
	idle        bool // the interaction went idle since the last ResponseDone
	settleTimer *time.Timer
	settleGen   int  // bumped whenever the timer is disarmed, so a fired one is stale
	finished    bool // the reader is done and events is closed
}

func start(d *Dialer, id string, conn *websocket.Conn) *session {
	s := &session{
		d: d, id: id, conn: conn, events: make(chan live.Event, 256), started: d.clock(),
		closing: make(chan struct{}), readerDone: make(chan struct{}), completed: make(chan struct{}),
		names: map[string]string{}, transcripts: map[string]*transcript{},
	}
	go s.read()
	go s.pump()
	return s
}

func (s *session) Caps() live.Caps           { return caps }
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

// SendAudio buffers mic audio for the next chunk; the model takes 16 kHz
// as is. Audio past maxBuffered is dropped: it is a live stream.
func (s *session) SendAudio(pcm []byte) error {
	if s.over() {
		return live.ErrClosed
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.muted || len(s.buf)+len(pcm) > maxBuffered {
		return nil
	}
	s.buf = append(s.buf, pcm...)
	return nil
}

func (s *session) Mute(on bool) error {
	if s.over() {
		return live.ErrClosed
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.muted = on
	if on {
		s.buf = nil
	}
	return nil
}

// SendFrame sends at most one frame a second and counts the seconds that
// had one: Google bills them at the video rate.
func (s *session) SendFrame(f live.Image) error {
	if s.over() {
		return live.ErrClosed
	}
	now := s.d.clock()
	s.mu.Lock()
	if !s.lastFrame.IsZero() && now.Sub(s.lastFrame) < frameEvery {
		s.mu.Unlock()
		return nil
	}
	s.lastFrame = now
	from := now
	if s.videoUntil.After(from) {
		from = s.videoUntil
	}
	s.videoUntil = now.Add(frameEvery)
	s.video += s.videoUntil.Sub(from)
	s.mu.Unlock()
	mime := f.MIME
	if mime == "" {
		mime = "image/jpeg"
	}
	return s.send(map[string]string{"event_type": "input.video.append", "mime_type": mime, "data": base64.StdEncoding.EncodeToString(f.Data)}, false)
}

func (s *session) SendImage(live.Image) error { return live.ErrUnsupported }
func (s *session) SendText(string) error      { return live.ErrUnsupported }
func (s *session) EndTurn() error             { return live.ErrUnsupported }

// SendToolResult answers a call. Google takes the result as an object, so
// any other JSON value goes in as {"output": value}.
func (s *session) SendToolResult(r live.ToolResult) error {
	if s.over() {
		return live.ErrClosed
	}
	name := r.Name
	if name == "" {
		s.mu.Lock()
		name = s.names[r.CallID]
		s.mu.Unlock()
	}
	var result any = json.RawMessage(`{}`)
	if trimmed := strings.TrimSpace(string(r.Output)); trimmed != "" {
		if strings.HasPrefix(trimmed, "{") {
			result = json.RawMessage(trimmed)
		} else {
			result = map[string]json.RawMessage{"output": json.RawMessage(trimmed)}
		}
	}
	return s.send(map[string]any{"event_type": "function_result", "call_id": r.CallID, "name": name, "is_error": r.Failed, "result": result}, true)
}

// send writes one event. While a drained connection is being replaced,
// audio and frames are lost (a live stream, not a queue) and kept events
// wait for the new connection.
func (s *session) send(v any, keep bool) error {
	data, err := json.Marshal(v)
	if err != nil {
		return &live.Error{Code: live.CodeInvalidRequest, Message: err.Error(), Recoverable: true}
	}
	s.connMu.Lock()
	defer s.connMu.Unlock()
	if s.draining {
		if keep {
			s.pending = append(s.pending, data)
			return nil
		}
		_ = s.conn.SetWriteDeadline(time.Now().Add(writeWait))
		_ = s.conn.WriteMessage(websocket.TextMessage, data)
		return nil
	}
	_ = s.conn.SetWriteDeadline(time.Now().Add(writeWait))
	if err := s.conn.WriteMessage(websocket.TextMessage, data); err != nil {
		return &live.Error{Code: live.CodeConnectionLost, Message: err.Error()}
	}
	return nil
}

// pump sends the person's audio every chunkEvery, and silence when there
// is none, so the model's input stream stays unbroken.
func (s *session) pump() {
	tick := time.NewTicker(chunkEvery)
	defer tick.Stop()
	for {
		select {
		case <-s.closing:
			return
		case <-s.readerDone:
			return
		case <-tick.C:
		}
		s.mu.Lock()
		chunk := s.buf
		s.buf = nil
		s.mu.Unlock()
		if len(chunk) == 0 {
			chunk = make([]byte, silentChunk)
		}
		// A failed write means the socket is gone; the reader reports it.
		_ = s.send(map[string]string{"event_type": "input.audio.append", "data": base64.StdEncoding.EncodeToString(chunk)}, false)
	}
}

func (s *session) emit(e live.Event) {
	select {
	case s.events <- e:
	case <-s.closing:
	}
}

func (s *session) currentConn() *websocket.Conn {
	s.connMu.Lock()
	defer s.connMu.Unlock()
	return s.conn
}

func (s *session) isDraining() bool {
	s.connMu.Lock()
	defer s.connMu.Unlock()
	return s.draining
}

func (s *session) read() {
	defer func() {
		s.turnMu.Lock()
		s.finished = true
		s.disarm()
		s.turnMu.Unlock()
		s.mu.Lock()
		if s.ended.IsZero() {
			s.ended = s.d.clock()
		}
		s.mu.Unlock()
		close(s.readerDone)
		close(s.events)
	}()
	for {
		_, data, err := s.currentConn().ReadMessage()
		if err != nil {
			if s.over() || isClosed(s.completed) {
				return
			}
			if s.isDraining() && s.reconnect() {
				continue
			}
			s.emit(live.Event{Kind: live.EventError, Err: &live.Error{Code: live.CodeConnectionLost, Message: err.Error()}})
			return
		}
		var e event
		if json.Unmarshal(data, &e) != nil || e.Type == "" {
			continue
		}
		if done := s.handle(e); done {
			return
		}
	}
}

// reconnect moves the session to a new connection on the same interaction
// after Google drained the old one, then sends the kept events.
func (s *session) reconnect() bool {
	ctx, cancel := context.WithTimeout(context.Background(), connectWait)
	defer cancel()
	go func() {
		select {
		case <-s.closing:
			cancel()
		case <-ctx.Done():
		}
	}()
	next, err := s.d.connect(ctx, s.id)
	if err != nil {
		return false
	}
	s.connMu.Lock()
	defer s.connMu.Unlock()
	_ = s.conn.Close()
	s.conn, s.draining = next, false
	for _, data := range s.pending {
		_ = next.SetWriteDeadline(time.Now().Add(writeWait))
		if err := next.WriteMessage(websocket.TextMessage, data); err != nil {
			break
		}
	}
	s.pending = nil
	return true
}

// handle maps one event; done ends the session.
func (s *session) handle(e event) (done bool) {
	s.turnMu.Lock()
	defer s.turnMu.Unlock()
	switch e.Type {
	case "output.transcript.start":
		person := e.Source == "user"
		s.transcripts[e.TranscriptID] = &transcript{person: person}
		if !person {
			s.modelOpen++
			s.settle()
		}
	case "output.transcript.delta":
		s.delta(e)
	case "output.transcript.stop":
		s.stop(e.TranscriptID)
	case "function_call":
		s.mu.Lock()
		s.names[e.CallID] = e.Name
		s.mu.Unlock()
		s.responded = true
		s.calls++
		s.emit(live.Event{Kind: live.EventToolCall, ItemID: e.CallID, Call: &live.ToolCall{ID: e.CallID, Name: e.Name, Arguments: arguments(e.Arguments)}})
		s.settle()
	case "interaction.status_update":
		s.setUsage(e.Usage)
		switch e.Status {
		case "idle":
			s.idle = true
			s.settle()
		case "in_progress":
			// The model is at work again (its background reasoning
			// included): a reply that went idle isn't done yet.
			s.idle = false
			s.settle()
			s.emitUsage(e.Usage)
		case "failed":
			s.emit(live.Event{Kind: live.EventError, Err: &live.Error{Code: live.CodeProviderError, Message: "the interaction failed"}})
			return true
		default:
			s.emitUsage(e.Usage)
		}
	case "interaction.requires_reconnection":
		s.connMu.Lock()
		s.draining = true
		s.connMu.Unlock()
		s.emit(live.Event{Kind: live.EventReconnecting})
	case "interaction.completed", "interaction.cancelled":
		s.setUsage(e.Usage)
		close(s.completed)
		return true
	case "error":
		s.emit(live.Event{Kind: live.EventError, Err: &live.Error{Code: live.CodeProviderError, Message: e.errorText()}})
		return true
	}
	// output.audio.* is the model's voice: replies are text only, so it
	// is dropped. step.* and other events carry nothing a session needs.
	return false
}

// delta passes on final transcript pieces only: an interim piece is
// replaced by later ones, so it can't be a delta.
func (s *session) delta(e event) {
	t := s.transcripts[e.TranscriptID]
	if t == nil || e.Text == "" || e.TranscriptionType == "interim" {
		return
	}
	t.text.WriteString(e.Text)
	kind := live.EventTranscript
	if !t.person {
		kind = live.EventText
		s.responded = true
	}
	s.emit(live.Event{Kind: kind, ItemID: e.TranscriptID, Text: e.Text})
}

func (s *session) stop(id string) {
	t := s.transcripts[id]
	delete(s.transcripts, id)
	if t == nil {
		return
	}
	text := strings.TrimSpace(t.text.String())
	kind := live.EventTranscript
	if !t.person {
		kind = live.EventText
		s.modelOpen--
	}
	if text != "" {
		s.emit(live.Event{Kind: kind, ItemID: id, Text: text, Final: true})
	}
	if !t.person {
		s.settle()
	}
}

// settle decides whether the response is done; s.turnMu is held.
//
// Duplex speaks with one model and calls tools from a bundled background
// reasoning model, asynchronously: it can say "I'll open it" and go idle
// before the call arrives, and with a call open it need not go idle until
// the call's result is back. So a response is done
//   - at idle when it made a call;
//   - callSettle after its last call when no idle comes, so the call runs;
//   - textSettle after idle when it only spoke, so a late call joins it.
//
// Nothing is done while a model transcript is open: every reply line is
// out before the response ends.
func (s *session) settle() {
	s.disarm()
	if s.modelOpen > 0 || !s.responded {
		return
	}
	switch {
	case s.idle && s.calls > 0:
		s.responseDone()
	case s.calls > 0:
		s.arm(s.d.settleAfterCall())
	case s.idle:
		s.arm(s.d.settleAfterText())
	}
}

func (s *session) arm(after time.Duration) {
	gen := s.settleGen
	s.settleTimer = time.AfterFunc(after, func() {
		s.turnMu.Lock()
		defer s.turnMu.Unlock()
		if s.finished || gen != s.settleGen {
			return
		}
		s.responseDone()
	})
}

func (s *session) disarm() {
	s.settleGen++
	if s.settleTimer != nil {
		s.settleTimer.Stop()
		s.settleTimer = nil
	}
}

// responseDone ends the response; s.turnMu is held.
func (s *session) responseDone() {
	s.disarm()
	if !s.responded {
		return
	}
	s.responded, s.calls, s.idle = false, 0, false
	u := s.Usage()
	s.emit(live.Event{Kind: live.EventResponseDone, Usage: &u})
}

// emitUsage reports the session's usage when an event carried some.
func (s *session) emitUsage(reported *usage) {
	if reported == nil {
		return
	}
	u := s.Usage()
	s.emit(live.Event{Kind: live.EventUsage, Usage: &u})
}

func (s *session) setUsage(u *usage) {
	if u == nil {
		return
	}
	s.mu.Lock()
	s.tokens = u.tokens()
	s.mu.Unlock()
}

// Usage is the session's usage so far: Google's cumulative tokens and the
// connected seconds, split by whether a frame was on screen.
func (s *session) Usage() live.Usage {
	s.mu.Lock()
	defer s.mu.Unlock()
	end := s.ended
	if end.IsZero() {
		end = s.d.clock()
	}
	video := s.video
	if s.videoUntil.After(end) {
		video -= s.videoUntil.Sub(end)
	}
	u := s.tokens
	u.VideoSeconds = video.Seconds()
	u.Seconds = end.Sub(s.started).Seconds() - u.VideoSeconds
	if u.Seconds < 0 {
		u.Seconds = 0
	}
	return u
}

// Close completes the interaction so Google stops billing, waits (bounded)
// for its final usage, and closes the socket.
func (s *session) Close(ctx context.Context) (live.Usage, error) {
	first := false
	s.closeOnce.Do(func() { first = true })
	if !first {
		<-s.readerDone
		return s.Usage(), nil
	}
	finished := isClosed(s.readerDone)
	if !finished {
		_ = s.send(map[string]string{"event_type": "interaction.complete"}, false)
	}
	s.mu.Lock()
	if s.ended.IsZero() {
		s.ended = s.d.clock()
	}
	s.mu.Unlock()
	close(s.closing)
	if !finished {
		wait := time.NewTimer(completeWait)
		select {
		case <-s.completed:
		case <-s.readerDone:
		case <-ctx.Done():
		case <-wait.C:
		}
		wait.Stop()
	}
	s.connMu.Lock()
	_ = s.conn.Close()
	s.connMu.Unlock()
	<-s.readerDone
	return s.Usage(), nil
}

func isClosed(ch chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// arguments is a call's arguments as a JSON object; a JSON string holding
// one is unwrapped.
func arguments(raw json.RawMessage) json.RawMessage {
	var text string
	if json.Unmarshal(raw, &text) == nil && json.Valid([]byte(text)) {
		return json.RawMessage(text)
	}
	if len(raw) == 0 {
		return json.RawMessage(`{}`)
	}
	return raw
}
