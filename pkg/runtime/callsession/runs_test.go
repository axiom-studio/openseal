package callsession

import (
	"context"
	"slices"
	"testing"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
)

type fakeRunStore struct {
	runs      []*models.AgentRun
	conflicts int
	commands  []string
	filter    models.AgentRunFilter
}

func (s *fakeRunStore) ListAgentRuns(_ context.Context, filter models.AgentRunFilter) ([]*models.AgentRun, error) {
	s.filter = filter
	return s.runs, nil
}

func (s *fakeRunStore) GetAgentRun(_ context.Context, _ models.Scope, id string) (*models.AgentRun, error) {
	for _, run := range s.runs {
		if run.ID == id {
			return run, nil
		}
	}
	return nil, nil
}

func (s *fakeRunStore) CommandAgentRun(_ context.Context, req agentrun.CommandRequest) (*agentrun.CommandResult, error) {
	if req.Kind != agentrun.CommandCancel {
		panic("unexpected command " + req.Kind)
	}
	run, _ := s.GetAgentRun(context.Background(), req.Scope, req.RunID)
	if s.conflicts > 0 {
		s.conflicts--
		run.Revision++
		return nil, models.ErrRevisionConflict
	}
	if req.ExpectedRevision != run.Revision {
		return nil, models.ErrRevisionConflict
	}
	s.commands = append(s.commands, req.RunID)
	run.Status = models.AgentRunStatusCanceled
	return &agentrun.CommandResult{Run: run}, nil
}

func triggeredRun(id, trigger string) *models.AgentRun {
	return &models.AgentRun{ID: id, Scope: models.Scope{Kind: "tenant", ID: "1"}, Revision: 3, Status: models.AgentRunStatusRunning,
		Context: map[string]interface{}{models.ConversationRunTriggerIDContextKey: trigger}}
}

func TestRunCancellerCancelsOnlyTheTurnsRuns(t *testing.T) {
	store := &fakeRunStore{runs: []*models.AgentRun{triggeredRun("agent", "turn-1"), triggeredRun("other", "turn-0"), triggeredRun("member", "turn-1")}, conflicts: 1}
	if err := NewRunCanceller(store).CancelTurnRuns(context.Background(), models.Scope{Kind: "tenant", ID: "1"}, "chat", []string{"turn-1"}, "The call turn was withdrawn."); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(store.commands, []string{"agent", "member"}) {
		t.Fatalf("canceled = %v", store.commands)
	}
	if store.filter.ConversationID != "chat" || !store.filter.IncludeDescendants || slices.Contains(store.filter.Statuses, models.AgentRunStatusCompleted) {
		t.Fatalf("filter = %+v", store.filter)
	}
}
