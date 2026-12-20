package remoteloop

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/axiom-studio/openseal/pkg/trace"
)

// Reservation is a remote's next command in a chat, held for it by the
// host: the id the command's message takes, the id of the Run that message
// starts (conversation.MessageRunID) and a model grant for that Run, so the
// remote can make the Run's first model call before the host has the
// message. The grant bills that Run only; the remote renews it
// (bridge.PathLoopGrant with the Run and no lease) while it is in use.
type Reservation struct {
	ConversationID string          `json:"conversationId"`
	AgentID        string          `json:"agentId"`
	MessageID      string          `json:"messageId"`
	RunID          string          `json:"runId"`
	Grant          json.RawMessage `json:"grant"`
}

// SpeculationWait is how long a speculation's first step waits, once its
// model call is made, for the host to offer the Run. The host admits it
// within about a second; one never offered is abandoned and nothing of it
// is kept.
const SpeculationWait = 10 * time.Second

// Errors a speculation ends with.
var (
	// ErrSuperseded: the host offered the Run with another frame; the remote
	// runs that one.
	ErrSuperseded = errors.New("the host offered the run with another frame")
	// ErrAbandoned: the host will not offer the Run (it refused the
	// command, or never offered it in time).
	ErrAbandoned = errors.New("the host did not take the predicted run")
)

// Speculation is a Run's steps started on a predicted frame (Template.Next)
// before the host has the Run: its first model call leaves at once. The
// Driver holds the step after that call (Driver.Admit) until the host
// offers the Run, and the host stays the authority: an offer on the
// speculation's lease (the host found the same digests), or of a frame with
// the same digests, admits it and the steps go on under the host's frame;
// any other offer supersedes it, which cancels its model call at once.
// Nothing is journaled, recorded or run before admission.
type Speculation struct {
	Frame   *Frame
	Digests Digests

	ctx     context.Context
	cancel  context.CancelFunc
	started time.Time

	mu       sync.Mutex
	settled  chan struct{}
	admitted *Frame
	err      error
}

// NewSpeculation starts a speculation of frame under parent: its steps run
// with Context, which ends when it is superseded or abandoned.
func NewSpeculation(parent context.Context, frame *Frame) (*Speculation, error) {
	if err := frame.Validate(); err != nil {
		return nil, err
	}
	digests, err := FrameDigests(frame)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(trace.WithID(parent, trace.ID{Run: frame.RunID}))
	trace.Mark(ctx, "speculation.start", "lease", frame.LeaseID)
	return &Speculation{Frame: frame, Digests: digests, ctx: ctx, cancel: cancel, started: time.Now(), settled: make(chan struct{})}, nil
}

// Context is the context the speculation's steps run with.
func (s *Speculation) Context() context.Context { return s.ctx }

// Admit waits until the host offers the Run (Driver.Admit) and returns its
// frame, or why the steps stop: ErrSuperseded, ErrAbandoned, or ctx's end.
func (s *Speculation) Admit(ctx context.Context) (*Frame, error) {
	timer := time.NewTimer(SpeculationWait)
	defer timer.Stop()
	select {
	case <-s.settled:
	case <-timer.C:
		s.Abandon()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.admitted, s.err
}

// Settle takes the host's offer of the speculation's Run. It admits the
// speculation when the offer is on its lease (the host compared the
// digests) or its frame has the speculation's digests (a Run the host
// started itself, such as a call turn): the steps go on with the offered
// frame. Otherwise it supersedes it, cancelling its model call now, and
// reports false: the remote runs the offered frame from its first step.
func (s *Speculation) Settle(offered *Frame) bool {
	admit := offered != nil && offered.RunID == s.Frame.RunID
	if admit && offered.LeaseID != s.Frame.LeaseID {
		digests, err := FrameDigests(offered)
		admit = err == nil && len(digests.Differ(s.Digests)) == 0
	}
	if admit {
		s.settle(offered, nil)
		return true
	}
	s.settle(nil, ErrSuperseded)
	return false
}

// Abandon ends the speculation: the host will not offer its Run.
func (s *Speculation) Abandon() { s.settle(nil, ErrAbandoned) }

func (s *Speculation) settle(admitted *Frame, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case <-s.settled:
		return
	default:
	}
	s.admitted, s.err = admitted, err
	close(s.settled)
	outcome := "admitted"
	switch {
	case errors.Is(err, ErrSuperseded):
		outcome = "superseded"
	case errors.Is(err, ErrAbandoned):
		outcome = "abandoned"
	}
	// From the speculation's start to the host's answer: the time the
	// host's admission took, beside the model call.
	trace.Emit(s.ctx, trace.Span{Name: "speculation.settled", Start: s.started, Duration: time.Since(s.started),
		Attrs: map[string]any{"outcome": outcome}})
	if err != nil {
		s.cancel()
	}
}
