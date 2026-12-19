package relay

import (
	"context"
	"sync"
	"time"

	"github.com/axiom-studio/openseal/pkg/llm/live"
	"github.com/axiom-studio/openseal/pkg/llm/live/wire"
	"github.com/gorilla/websocket"
)

type session struct {
	d      *Dialer
	conn   *websocket.Conn
	caps   live.Caps
	events chan live.Event

	writeMu sync.Mutex // serializes writes

	closing    chan struct{}
	closeOnce  sync.Once
	readerDone chan struct{}

	mu        sync.Mutex
	usage     live.Usage
	lastFrame time.Time
}

func start(d *Dialer, conn *websocket.Conn, caps live.Caps) *session {
	s := &session{d: d, conn: conn, caps: caps, events: make(chan live.Event, 256),
		closing: make(chan struct{}), readerDone: make(chan struct{})}
	go s.read()
	return s
}

func (s *session) Caps() live.Caps           { return s.caps }
func (s *session) Events() <-chan live.Event { return s.events }

func (s *session) write(frames ...[]byte) error {
	select {
	case <-s.readerDone:
		return live.ErrClosed
	case <-s.closing:
		return live.ErrClosed
	default:
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	for _, f := range frames {
		_ = s.conn.SetWriteDeadline(time.Now().Add(writeWait))
		if err := s.conn.WriteMessage(websocket.TextMessage, f); err != nil {
			return &live.Error{Code: live.CodeConnectionLost, Message: err.Error()}
		}
	}
	return nil
}

func (s *session) SendAudio(pcm []byte) error { return s.write(wire.ClientAudio(pcm)) }

func (s *session) SendFrame(f live.Image) error {
	if s.caps.MaxFPS <= 0 {
		return live.ErrUnsupported
	}
	now := s.d.clock()
	every := time.Duration(float64(time.Second) / s.caps.MaxFPS)
	s.mu.Lock()
	if !s.lastFrame.IsZero() && now.Sub(s.lastFrame) < every {
		s.mu.Unlock()
		return nil
	}
	s.lastFrame = now
	s.mu.Unlock()
	return s.write(wire.ClientFrame(f))
}

func (s *session) SendImage(img live.Image) error {
	if !s.caps.ImageItems {
		return live.ErrUnsupported
	}
	return s.write(wire.ClientImage(img))
}

func (s *session) SendToolResult(r live.ToolResult) error { return s.write(wire.ClientToolResult(r)) }

func (s *session) SendText(text string) error {
	if !s.caps.TextTurns {
		return live.ErrUnsupported
	}
	return s.write(wire.ClientText(text))
}

// EndTurn commits and asks for a response, as an OpenAI Realtime client
// does; the gateway ends the turn on response.create. A session that
// detects turns committed the audio itself, so it only asks.
func (s *session) EndTurn() error {
	if !s.caps.ManualTurns {
		return live.ErrUnsupported
	}
	if s.caps.AutoTurns {
		return s.write(wire.ClientResponse())
	}
	return s.write(wire.ClientCommit(), wire.ClientResponse())
}

func (s *session) Mute(on bool) error { return s.write(wire.ClientMute(on)) }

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
			select {
			case <-s.closing:
			default:
				s.emit(live.Event{Kind: live.EventError, Err: &live.Error{Code: live.CodeConnectionLost, Message: err.Error()}})
			}
			return
		}
		m, err := wire.Decode(data)
		if err != nil {
			continue
		}
		if m.Type == wire.TypeSessionClosed {
			s.setUsage(m.Usage)
			return
		}
		e, ok := wire.DecodeEvent(m)
		if !ok {
			continue
		}
		s.setUsage(e.Usage)
		s.emit(e)
	}
}

// setUsage keeps the latest cumulative usage, so Close has one even if
// session.closed never comes.
func (s *session) setUsage(u *live.Usage) {
	if u == nil {
		return
	}
	s.mu.Lock()
	s.usage = *u
	s.mu.Unlock()
}

// Close asks the gateway to end the session and waits (bounded) for
// session.closed with the final usage.
func (s *session) Close(ctx context.Context) (live.Usage, error) {
	s.closeOnce.Do(func() {
		_ = s.write(wire.ClientClose())
		close(s.closing)
		wait := time.NewTimer(closeWait)
		defer wait.Stop()
		select {
		case <-s.readerDone:
		case <-ctx.Done():
		case <-wait.C:
		}
		s.writeMu.Lock()
		_ = s.conn.Close()
		s.writeMu.Unlock()
	})
	<-s.readerDone
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.usage, nil
}
