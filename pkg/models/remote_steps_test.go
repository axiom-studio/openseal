package models

import (
	"testing"
	"time"
)

func remoteStepWrite(scope Scope, sequence int64, id string) RemoteStepWrite {
	now := time.Unix(1700000000, 0).UTC()
	return RemoteStepWrite{
		Turn: &AgentTurn{ID: id, Scope: scope, RunID: "run-1", Sequence: sequence, Status: AgentTurnStatusCompleted, Producer: StepProducerModel, Revision: 1, CreatedAt: now},
		Entries: []*SessionEntry{{ID: "entry-" + id, Type: SessionEntryAssistant, StepID: id, Assistant: &AssistantEntry{}}},
	}
}

func TestRemoteStepsMustFollowEachOther(t *testing.T) {
	scope := Scope{Kind: "tenant", ID: "1"}
	req := RecordRemoteStepsRequest{Scope: scope, RunID: "run-1", SessionID: "s", LeaseID: "l",
		Steps: []RemoteStepWrite{remoteStepWrite(scope, 3, "a"), remoteStepWrite(scope, 4, "b")}}
	if err := req.Validate(); err != nil {
		t.Fatalf("consecutive steps were refused: %v", err)
	}
	req.Steps[1].Turn.Sequence = 5
	if req.Validate() == nil {
		t.Fatal("a gap between remote steps was accepted")
	}
	req.Steps[1].Turn.Sequence = 4
	req.Steps[1].Entries[0].StepID = "a"
	if req.Validate() == nil {
		t.Fatal("a step whose assistant entry is another step's was accepted")
	}
}

func TestWaitsOnRemoteNamesTheLease(t *testing.T) {
	run := &AgentRun{Status: AgentRunStatusWaitingForEvent, WakeCondition: &WakeCondition{Type: RemoteStepsWakeType, Reference: "lease-1"}}
	if !WaitsOnRemote(run, "lease-1") || WaitsOnRemote(run, "lease-2") {
		t.Fatal("the wait must name exactly the remote's lease")
	}
	run.Status = AgentRunStatusQueued
	if WaitsOnRemote(run, "lease-1") {
		t.Fatal("a woken run no longer waits on its remote")
	}
}
