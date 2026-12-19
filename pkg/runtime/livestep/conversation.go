package livestep

import (
	"context"
	"strings"
	"sync"

	"github.com/axiom-studio/openseal/pkg/llm/live"
	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/remoteloop"
)

// Round is one model response: the calls it made and its text, up to
// response done, with the usage it added.
type Round struct {
	Text  string
	Calls []live.ToolCall
	Usage live.Usage
}

// Conversation is one live session as the Runs of a chat share it. It is
// safe for concurrent use: the app's mic and push to talk call it while a
// Host waits on its rounds.
type Conversation struct {
	session     live.Session
	caps        live.Caps
	model       string
	turns       live.Turns
	fingerprint string
	observe     func(live.Event)

	mu sync.Mutex
	// seen are the chat's entries the session has: its seed, every entry
	// a step sent or skipped, and the assistant entries of its own rounds.
	seen map[string]bool
	// pending are the calls the session made whose results it has not
	// had; they go with the next step that has them, in this Run or the
	// next one (a Run that ended on a call left open).
	pending map[string]bool
	rounds  []Round
	current round
	// usage is the session's cumulative usage as last reported; charged
	// is the part already given to a round.
	usage, charged live.Usage
	err            error
	changed        chan struct{}
	// pressed is push to talk held; heard is the person's voice having
	// reached the session since the task began (StartTask).
	pressed, heard bool
	// seeding is a fresh session whose first step has not sent its
	// delta yet: a manual turn ended meanwhile waits for it (released),
	// so the model answers with the start screen in front of it.
	seeding, released bool
}

// round is a response being assembled.
type round struct {
	calls []live.ToolCall
	items []string
	text  map[string]string
}

// Open dials a session for frame's Run with turns: push to talk, or
// hands free with the session finding where the person stops talking.
// observe, when set, sees every event of the session (the person's
// transcript, speech starts) as the Conversation reads it; it must not
// block.
func Open(ctx context.Context, d live.Dialer, frame *remoteloop.Frame, turns live.Turns, observe func(live.Event)) (*Conversation, error) {
	config := Config(frame)
	config.Turns = turns
	session, err := d.Dial(ctx, config)
	if err != nil {
		return nil, err
	}
	c := newConversation(session, config, observe)
	for _, entry := range frame.Path.Entries {
		if entry != nil && !isTrigger(frame, entry) {
			c.seen[entry.ID] = true
		}
	}
	if c.caps.FullDuplex {
		// Nobody is talking until push to talk is pressed.
		_ = session.Mute(true)
	}
	go c.pump()
	return c, nil
}

func newConversation(session live.Session, config live.Config, observe func(live.Event)) *Conversation {
	return &Conversation{session: session, caps: session.Caps(), model: config.Model, turns: config.Turns, fingerprint: Fingerprint(config),
		observe: observe, seen: map[string]bool{}, pending: map[string]bool{}, changed: make(chan struct{}), seeding: true}
}

// Caps are the session's.
func (c *Conversation) Caps() live.Caps { return c.caps }

// Model is the session's live model.
func (c *Conversation) Model() string { return c.model }

// Fits reports whether frame's Run, with the person talking by turns, can
// run on this session: same model, instructions, tools and turns, the
// session alive, and nothing of the chat but
// people's messages has happened without it (a step handed back and run
// with the standard model, a compaction). Calls it made and never had
// answered are fine: the first step sends their results.
func (c *Conversation) Fits(frame *remoteloop.Frame, turns live.Turns) bool {
	if frame == nil {
		return false
	}
	config := Config(frame)
	config.Turns = turns
	if Fingerprint(config) != c.fingerprint {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return false
	}
	for _, entry := range frame.Path.Entries {
		if entry == nil || c.seen[entry.ID] {
			continue
		}
		switch entry.Type {
		case models.SessionEntryUser, models.SessionEntryNote:
		case models.SessionEntryTool:
			if !c.pending[entry.ToolCallID] {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// StartTask begins a new task on the session: responses it gave before
// (to nobody's request) are dropped, and the person's voice counts again
// from now (Heard).
func (c *Conversation) StartTask() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.rounds = nil
	c.heard = false
}

// Press is push to talk pressed, or in a hands-free call the app hearing
// the person start: a full-duplex model hears the person from now
// (unmuted); a model with manual turns gets their audio until Release or,
// when the session detects turns, until it hears them stop.
func (c *Conversation) Press() error {
	c.mu.Lock()
	c.pressed = true
	c.mu.Unlock()
	if c.caps.FullDuplex {
		return c.session.Mute(false)
	}
	return nil
}

// Release is push to talk let go: a full-duplex model stops hearing the
// person (muted; it ends their turn itself); on a model with manual turns
// the person's turn ends and the model answers. On a fresh session whose
// first step has not sent the start screen yet, the turn ends right after
// it does. In a hands-free call it is the app hanging up mid-sentence.
func (c *Conversation) Release() error { return c.endTurn(false) }

// endTurn is Release; whenPressed skips it when no turn is open, so a
// session hearing the person stop after a Release ends nothing twice.
func (c *Conversation) endTurn(whenPressed bool) error {
	c.mu.Lock()
	if whenPressed && !c.pressed {
		c.mu.Unlock()
		return nil
	}
	c.pressed = false
	wait := c.caps.ManualTurns && c.seeding
	if wait {
		c.released = true
	}
	c.mu.Unlock()
	switch {
	case c.caps.FullDuplex:
		return c.session.Mute(true)
	case c.caps.ManualTurns && !wait:
		return c.session.EndTurn()
	}
	return nil
}

// Audio sends mic audio (16 kHz s16le mono). A model with manual turns
// gets it only while push to talk is held; a full-duplex one always
// (silence while muted keeps its stream unbroken).
func (c *Conversation) Audio(pcm []byte) error {
	c.mu.Lock()
	pressed := c.pressed
	if pressed {
		c.heard = true
	}
	c.mu.Unlock()
	if !pressed && !c.caps.FullDuplex {
		return nil
	}
	return c.session.SendAudio(pcm)
}

// Heard reports whether the person's voice reached the session since the
// task began: their words are then not sent again as text.
func (c *Conversation) Heard() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.heard
}

// Err is why the session ended, nil while it is open.
func (c *Conversation) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

// Close ends the session.
func (c *Conversation) Close(ctx context.Context) (live.Usage, error) {
	return c.session.Close(ctx)
}

// pump reads the session's events into rounds until it ends.
func (c *Conversation) pump() {
	for e := range c.session.Events() {
		if c.observe != nil {
			c.observe(e)
		}
		if e.Kind == live.EventSpeechStopped && c.caps.AutoTurns {
			c.speechStopped()
		}
		c.take(e)
	}
	c.fail(&live.Error{Code: live.CodeConnectionLost, Message: "the live session ended"})
}

// speechStopped ends the person's turn where the session heard them stop,
// as Release would. A turn the session can't end fails the conversation:
// the step waiting on its answer would otherwise wait forever.
func (c *Conversation) speechStopped() {
	if err := c.endTurn(true); err != nil {
		c.fail(err)
	}
}

func (c *Conversation) take(e live.Event) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch e.Kind {
	case live.EventToolCall:
		if e.Call != nil {
			c.current.calls = append(c.current.calls, *e.Call)
		}
	case live.EventText:
		c.current.addText(e)
	case live.EventUsage:
		if e.Usage != nil {
			c.usage = *e.Usage
		}
	case live.EventResponseDone:
		if e.Usage != nil {
			c.usage = *e.Usage
		}
		c.finishRound()
	case live.EventError:
		if e.Err != nil && e.Err.Recoverable {
			return
		}
		err := e.Err
		if err == nil {
			err = &live.Error{Code: live.CodeProviderError}
		}
		c.failLocked(err)
	}
}

// finishRound closes the response being assembled; c.mu is held. A
// full-duplex model answers on its own (it always speaks): a response with
// neither calls nor text is not a step.
func (c *Conversation) finishRound() {
	r := Round{Calls: c.current.calls, Text: c.current.joined()}
	c.current = round{}
	if c.caps.FullDuplex && len(r.Calls) == 0 && r.Text == "" {
		return
	}
	r.Usage = subtract(c.usage, c.charged)
	c.charged = c.usage
	c.rounds = append(c.rounds, r)
	c.changeLocked()
}

func (c *Conversation) fail(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.failLocked(err)
}

func (c *Conversation) failLocked(err error) {
	if c.err == nil {
		c.err = err
		c.changeLocked()
	}
}

func (c *Conversation) changeLocked() {
	close(c.changed)
	c.changed = make(chan struct{})
}

// next waits for the session's next round. A round already waiting is
// returned even when the session failed since.
func (c *Conversation) next(ctx context.Context) (Round, error) {
	for {
		c.mu.Lock()
		if len(c.rounds) > 0 {
			r := c.rounds[0]
			c.rounds = c.rounds[1:]
			c.mu.Unlock()
			return r, nil
		}
		err, changed := c.err, c.changed
		c.mu.Unlock()
		if err != nil {
			return Round{}, err
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return Round{}, ctx.Err()
		}
	}
}

func (r *round) addText(e live.Event) {
	if r.text == nil {
		r.text = map[string]string{}
	}
	if _, ok := r.text[e.ItemID]; !ok {
		r.items = append(r.items, e.ItemID)
	}
	if e.Final {
		r.text[e.ItemID] = e.Text
	} else {
		r.text[e.ItemID] += e.Text
	}
}

func (r *round) joined() string {
	var texts []string
	for _, id := range r.items {
		if text := strings.TrimSpace(r.text[id]); text != "" {
			texts = append(texts, text)
		}
	}
	return strings.Join(texts, "\n")
}

// subtract is the usage a added over b.
func subtract(a, b live.Usage) live.Usage {
	return live.Usage{
		Seconds: a.Seconds - b.Seconds, VideoSeconds: a.VideoSeconds - b.VideoSeconds,
		InputTokens: a.InputTokens - b.InputTokens, CachedTokens: a.CachedTokens - b.CachedTokens,
		OutputTokens: a.OutputTokens - b.OutputTokens, ThinkingTokens: a.ThinkingTokens - b.ThinkingTokens,
		AudioInTokens: a.AudioInTokens - b.AudioInTokens, ImageTokens: a.ImageTokens - b.ImageTokens,
		TextInTokens: a.TextInTokens - b.TextInTokens, CachedAudioTokens: a.CachedAudioTokens - b.CachedAudioTokens,
		CachedImageTokens: a.CachedImageTokens - b.CachedImageTokens,
	}
}
