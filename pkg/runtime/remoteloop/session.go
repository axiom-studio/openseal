package remoteloop

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"sync"
	"time"

	"github.com/axiom-studio/openseal/pkg/capability"
	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep"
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

// stepID is the local id of remote step index. Ids never reach the model;
// the host gives the step its own.
func (s *session) stepID(index int) string {
	return "remote:" + s.frame.RunID + ":" + strconv.FormatInt(s.sequence(index), 10)
}

// input is the model step input of remote step index.
func (s *session) input(index int) agentrun.StepInput {
	s.mu.Lock()
	path := *s.path
	s.mu.Unlock()
	run := &models.AgentRun{ID: s.frame.RunID, Scope: s.frame.Scope, AssignedAgentID: s.frame.AgentID, SessionID: path.Session.ID}
	step := &models.AgentTurn{ID: s.stepID(index), Scope: s.frame.Scope, RunID: s.frame.RunID, Sequence: s.sequence(index)}
	binding := &agentrun.TurnRunnerBinding{
		DeploymentID: s.frame.AgentID, DefinitionID: s.frame.DefinitionID, DefinitionVersion: s.frame.DefinitionVersion,
		Session: path.Session,
		Prompt:  agentrun.PromptContribution{HistoryFromMessageID: s.frame.HistoryFromMessageID, HistoryMessages: s.frame.HistoryMessages},
	}
	return agentrun.StepInput{Run: run, Step: step, Session: path.Session, Path: &path, Binding: binding, Mode: agentrun.StepModeNormal}
}

// apply appends step's assistant entry and the tool entries of the calls it
// ran, as the host's loop records them.
func (s *session) apply(step *Step, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	current := s.path.Session
	stepID, sequence := s.stepID(step.Index), s.sequence(step.Index)
	next := current.NextSequence
	assistant := step.Assistant
	entry := &models.SessionEntry{
		ID: models.SessionEntryID(current.ID, models.AssistantEntryKey(stepID)), Scope: s.frame.Scope, SessionID: current.ID,
		Sequence: next, RunID: s.frame.RunID, StepID: stepID, Step: sequence, Type: models.SessionEntryAssistant,
		Assistant: &assistant, Revision: 1, CreatedAt: now, UpdatedAt: now,
	}
	entry.Tokens = modelstep.EstimateEntryTokens(entry)
	entries := []*models.SessionEntry{entry}
	for _, result := range step.Results {
		next++
		tool, err := s.toolEntry(step, &result, stepID, sequence, next, now)
		if err != nil {
			return err
		}
		entries = append(entries, tool)
	}
	session := *current
	session.NextSequence = next + 1
	appended, ok := s.path.WithAppended(&session, entries)
	if !ok {
		return errors.New("the remote session path could not take the step")
	}
	s.path = appended
	return nil
}

// toolEntry is the completed tool entry of one call the remote ran, with
// the result the host renders for the same call (runloop
// RenderActionCallResult over the call it records).
func (s *session) toolEntry(step *Step, result *CallResult, stepID string, sequence, entrySequence int64, now time.Time) (*models.SessionEntry, error) {
	var call models.ModelToolCall
	for _, candidate := range step.Assistant.ToolCalls {
		if candidate.ID == result.ToolCallID {
			call = candidate
		}
	}
	action := s.frame.Action(call.Name)
	if action == nil {
		return nil, errors.New("a result for a tool the remote may not run")
	}
	record := &models.ActionCall{
		ID: models.LoopActionCallID(s.frame.RunID, sequence, call.ID), Scope: s.frame.Scope, RunID: s.frame.RunID,
		SkillID: action.SkillID, SkillVersion: action.Version, Action: action.Action,
		Status: models.ActionCallStatusSucceeded, Output: result.Output, CreatedAt: now, UpdatedAt: now,
	}
	if result.Error != "" {
		record.Status, record.Output, record.Error = models.ActionCallStatusFailed, nil, result.Error
	}
	s.calls[record.ID] = record
	state, rendered := runloop.RenderActionCallResult(record)
	side := models.ToolSideEffectWrite
	switch action.SideEffect {
	case capability.SideEffectNone:
		side = models.ToolSideEffectNone
	case capability.SideEffectRead:
		side = models.ToolSideEffectRead
	}
	arguments := call.Arguments
	if len(arguments) == 0 {
		arguments = json.RawMessage(`{}`)
	}
	completed := now
	entry := &models.SessionEntry{
		ID: models.SessionEntryID(s.path.Session.ID, models.ToolEntryKey(stepID, call.ID)), Scope: s.frame.Scope,
		SessionID: s.path.Session.ID, Sequence: entrySequence, RunID: s.frame.RunID, StepID: stepID, Step: sequence,
		Type: models.SessionEntryTool, State: state, ToolCallID: call.ID, ActionCallID: record.ID,
		Revision: 1, CreatedAt: now, UpdatedAt: now,
		Tool: &models.ToolEntry{
			Name: call.Name, Arguments: arguments, SideEffect: side, Supersession: runloop.ToolSupersession(action),
			Result: rendered, CompletedAt: &completed,
		},
	}
	entry.Tokens = modelstep.EstimateEntryTokens(entry)
	return entry, nil
}
