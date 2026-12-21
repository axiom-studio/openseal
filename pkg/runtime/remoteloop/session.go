package remoteloop

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
	"github.com/axiom-studio/openseal/pkg/runtime/runloop"
)

// session is the remote's copy of the Run's session path: the frame's path
// and the steps run since. It is the store the model step producer renders
// from (models.ModelStepProducerStore). Entries are built the way the host's
// loop builds them, so the rendered requests are the host's.
type session struct {
	frame *Frame

	mu    sync.Mutex
	path  *models.AgentSessionPath
	calls map[string]*models.ActionCall
}

var _ models.ModelStepProducerStore = (*session)(nil)

func newSession(frame *Frame) *session {
	calls := make(map[string]*models.ActionCall, len(frame.ActionCalls))
	for _, call := range frame.ActionCalls {
		if call != nil {
			calls[call.ID] = call
		}
	}
	return &session{frame: frame, path: frame.Path.SessionPath(), calls: calls}
}

func (s *session) LoadAgentSessionPath(_ context.Context, _ models.Scope, sessionID string) (*models.AgentSessionPath, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.path.Session == nil || s.path.Session.ID != sessionID {
		return nil, models.ErrAgentSessionNotFound
	}
	path := *s.path
	return &path, nil
}

func (s *session) GetActionCall(_ context.Context, _ models.Scope, id string) (*models.ActionCall, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if call, ok := s.calls[id]; ok {
		return call, nil
	}
	return nil, models.ErrActionNotFound
}

// AppendAgentSessionEntries is refused: the frame's preparer lists no
// capabilities, so the producer appends nothing itself.
func (s *session) AppendAgentSessionEntries(context.Context, models.AppendAgentSessionEntriesRequest) (*models.AppendAgentSessionEntriesResult, error) {
	return nil, errors.New("a remote step appends no entries of its own")
}

// sequence is the host step sequence of remote step index.
func (s *session) sequence(index int) int64 { return s.frame.FirstStep + int64(index) }

// input is the model step input of remote step index, under the id of the
// host step it fills.
func (s *session) input(index int) agentrun.StepInput {
	s.mu.Lock()
	path := *s.path
	s.mu.Unlock()
	sequence := s.sequence(index)
	run := &models.AgentRun{ID: s.frame.RunID, Scope: s.frame.Scope, AssignedAgentID: s.frame.AgentID, SessionID: path.Session.ID}
	step := &models.AgentTurn{ID: s.frame.StepIDAt(sequence), Scope: s.frame.Scope, RunID: s.frame.RunID, Sequence: sequence}
	binding := &agentrun.TurnRunnerBinding{
		DeploymentID: s.frame.AgentID, DefinitionID: s.frame.DefinitionID, DefinitionVersion: s.frame.DefinitionVersion,
		Session: path.Session,
		Prompt:  agentrun.PromptContribution{HistoryFromMessageID: s.frame.HistoryFromMessageID, HistoryMessages: s.frame.HistoryMessages, FullSteps: s.frame.FullSteps},
	}
	return agentrun.StepInput{Run: run, Step: step, Session: path.Session, Path: &path, Binding: binding, Mode: agentrun.StepModeNormal}
}

// apply appends step's entries as the host records them (record), so the
// next step renders what the host's would. Its steering is appended
// before (steer).
func (s *session) apply(ctx context.Context, step *Step, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	current := s.path.Session
	rec, err := record(ctx, s.frame, step, s.frame.StepIDAt(s.frame.FirstStep+int64(step.Index)), current.ID, now)
	if err != nil {
		return err
	}
	for _, call := range rec.calls {
		s.calls[call.ID] = call
	}
	return s.appendLocked(append([]*models.SessionEntry{rec.assistant}, rec.tools...))
}

// observe appends the observation entry of step's screen (Step.Screen),
// as the host keeps it, so the step's model call sees the screen right
// after the request.
func (s *session) observe(step *Step, now time.Time) error {
	if step.Screen == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, call, err := observation(s.frame, step, s.frame.StepIDAt(s.sequence(step.Index)), s.path.Session.ID, now)
	if err != nil {
		return err
	}
	if call != nil {
		s.calls[call.ID] = call
	}
	return s.appendLocked([]*models.SessionEntry{entry})
}

// steer appends the user entries of the Run's messages step read before
// its model call, as the host keeps them (runloop.SteeringEntry), so the
// step's model call sees them as the host's would.
func (s *session) steer(step *Step) error {
	if len(step.Steering) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	current := s.path.Session
	var entries []*models.SessionEntry
	for _, message := range step.Steering {
		entry, err := runloop.SteeringEntry(message, current.ID, s.sequence(step.Index))
		if err != nil {
			return err
		}
		if entry == nil {
			continue
		}
		entry.Scope, entry.SessionID, entry.RunID = s.frame.Scope, current.ID, s.frame.RunID
		entries = append(entries, entry)
	}
	if len(entries) == 0 {
		return nil
	}
	return s.appendLocked(entries)
}

// appendLocked appends entries after the path's last one; s.mu is held.
func (s *session) appendLocked(entries []*models.SessionEntry) error {
	current := s.path.Session
	for i, entry := range entries {
		entry.Sequence = current.NextSequence + int64(i)
	}
	session := *current
	session.NextSequence = current.NextSequence + int64(len(entries))
	appended, ok := s.path.WithAppended(&session, entries)
	if !ok {
		return errors.New("the remote session path could not take the step")
	}
	s.path = appended
	return nil
}
