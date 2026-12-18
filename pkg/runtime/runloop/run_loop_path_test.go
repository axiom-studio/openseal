package runloop

import (
	"context"
	"testing"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
)

// pathCountingSessions counts the session path reads of a step.
type pathCountingSessions struct {
	models.AgentSessionStore
	path  *models.AgentSessionPath
	loads int
}

func (s *pathCountingSessions) LoadAgentSessionPath(context.Context, models.Scope, string) (*models.AgentSessionPath, error) {
	s.loads++
	return s.path, nil
}

func pathTestDrive() (*drive, *pathCountingSessions, *stepState) {
	leaf := &models.AgentSession{ID: "lane", NextSequence: 2}
	path := &models.AgentSessionPath{Session: leaf, Chain: []*models.AgentSession{leaf},
		Entries: []*models.SessionEntry{{ID: "e1", SessionID: "lane", Sequence: 1, Type: models.SessionEntryUser}}}
	sessions := &pathCountingSessions{path: path}
	d := &drive{l: &Loop{sessions: sessions}, run: &models.AgentRun{ID: "run-1"}, session: leaf, binding: &agentrun.TurnRunnerBinding{Session: leaf}}
	return d, sessions, &stepState{path: path}
}

func TestContextAppendKeepsTheStepsPathWithoutAReload(t *testing.T) {
	d, sessions, st := pathTestDrive()
	if err := d.advancePath(context.Background(), st, nil); err != nil || sessions.loads != 0 || len(st.path.Entries) != 1 {
		t.Fatalf("nothing appended: err %v, loads %d, entries %d", err, sessions.loads, len(st.path.Entries))
	}

	after := &models.AgentSession{ID: "lane", NextSequence: 3}
	note := &models.SessionEntry{ID: "e2", SessionID: "lane", Sequence: 2, Type: models.SessionEntryNote}
	err := d.advancePath(context.Background(), st, &models.AppendAgentSessionEntriesResult{Session: after, Entries: []*models.SessionEntry{note}})
	if err != nil || sessions.loads != 0 {
		t.Fatalf("appended note: err %v, loads %d", err, sessions.loads)
	}
	if len(st.path.Entries) != 2 || st.path.Entries[1] != note || d.session != after || d.binding.Session != after {
		t.Fatalf("path and session must follow the append: %+v", st.path)
	}
}

func TestContextAppendReloadsWhenThePathCannotFollow(t *testing.T) {
	d, sessions, st := pathTestDrive()
	skipped := &models.AppendAgentSessionEntriesResult{Session: &models.AgentSession{ID: "lane", NextSequence: 2}, Skipped: []string{"e2"}}
	if err := d.advancePath(context.Background(), st, skipped); err != nil || sessions.loads != 1 {
		t.Fatalf("skipped append: err %v, loads %d, want one reload", err, sessions.loads)
	}

	d, sessions, st = pathTestDrive()
	d.session = &models.AgentSession{ID: "child"} // promotion moved the Run
	if err := d.advancePath(context.Background(), st, nil); err != nil || sessions.loads != 1 {
		t.Fatalf("followed session: err %v, loads %d, want one reload", err, sessions.loads)
	}
}
