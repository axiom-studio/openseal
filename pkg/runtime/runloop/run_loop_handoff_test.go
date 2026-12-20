package runloop

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/activity"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
	"github.com/axiom-studio/openseal/pkg/runtime/control"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep"
)

// handingOffProducer hands its first step to a remote, then is inner.
type handingOffProducer struct {
	inner   *resumeProducer
	handed  bool
	handoff agentrun.StepsHandedOff
}

func (p *handingOffProducer) Kind() models.StepProducerKind { return models.StepProducerModel }

func (p *handingOffProducer) Produce(ctx context.Context, in agentrun.StepInput) (agentrun.StepOutput, error) {
	if !p.handed {
		p.handed = true
		handoff := p.handoff
		return agentrun.StepOutput{}, &handoff
	}
	return p.inner.Produce(ctx, in)
}

func TestRunLoopHandOffParksTheRunAndLeavesTheStepToTheRemote(t *testing.T) {
	eachLoopStore(t, "handoff", func(t *testing.T, store models.KernelStore) {
		h := newResumeHarness(t, store, nil, resumeLease, resumeSay("done here"))
		wake := &models.WakeCondition{Type: models.RemoteStepsWakeType, Reference: "lease-1", EndsOnMessage: true}
		producer := &handingOffProducer{inner: h.producer, handoff: agentrun.StepsHandedOff{Wake: wake, Summary: "Working on the computer"}}
		exit := h.driveWith("worker-a", producer)
		if exit.Err != nil || exit.Reason != ExitParked {
			t.Fatalf("exit = %s, %v; want parked on the remote", exit.Reason, exit.Err)
		}
		run := h.runNow()
		if !models.WaitsOnRemote(run, "lease-1") || !run.WakeCondition.EndsOnMessage {
			t.Fatalf("run = %s %#v; want waiting on lease-1, ended by a message", run.Status, run.WakeCondition)
		}
		rows := h.rows()
		if len(rows) != 1 || rows[0].Status != models.AgentTurnStatusRunning || rows[0].LeaseOwner != "" || run.LastAppliedTurn != 0 {
			t.Fatalf("rows = %#v; want the step running with no lease, unapplied", rows)
		}

		// The remote filled nothing: woken, the Run produces the step again.
		woken, err := agentrun.NewWakeService(store, store, models.WithClock(h.clock.Now)).WakeRun(context.Background(), h.runID, agentrun.WakeSignal{
			ID: "remote_steps:lease-1", Scope: h.scope, Type: models.RemoteStepsWakeType, Reference: "lease-1",
		})
		if err != nil || woken == nil {
			t.Fatalf("wake = %v, %v", woken, err)
		}
		h.expectCompleted(h.driveWith("worker-b", producer), "done here")
		if calls := h.producer.calls(); len(calls) != 1 || calls[0] != rows[0].ID {
			t.Fatalf("model calls = %v; want the handed-off step produced once, on its own row", calls)
		}
	})
}

// steeringProducer hands its step off after a message reached the Run
// while it was handing off.
type steeringProducer struct {
	h       *resumeHarness
	handoff agentrun.StepsHandedOff
}

func (p *steeringProducer) Kind() models.StepProducerKind { return models.StepProducerModel }

func (p *steeringProducer) Produce(ctx context.Context, in agentrun.StepInput) (agentrun.StepOutput, error) {
	current := p.h.runNow()
	updated := models.CloneAgentRun(current)
	updated.PendingInterventions = append(updated.PendingInterventions, models.AgentRunIntervention{ID: "iv-rest", Instruction: "the rest of the words"})
	updated.Revision++
	if _, err := p.h.raw.UpdateAgentRunWithEvent(ctx, updated, current.Revision, &models.ActivityEvent{
		ID: "steer-" + current.ID, Scope: current.Scope, EventType: "run.intervened", Severity: models.ActivitySeverityInfo,
		RunID: current.ID, Actor: models.ActivityActor{Type: "user", ID: "user-1"}, Summary: "Follow-up delivered",
		Visibility: models.ActivityVisibilityScope, CreatedAt: p.h.clock.Now(),
	}, nil); err != nil {
		return agentrun.StepOutput{}, err
	}
	handoff := p.handoff
	return agentrun.StepOutput{}, &handoff
}

func TestRunLoopHandOffSteersAMessageThatArrivedMeanwhileToTheRemote(t *testing.T) {
	eachLoopStore(t, "handoff-steer", func(t *testing.T, store models.KernelStore) {
		h := newResumeHarness(t, store, nil, resumeLease)
		var steered []*models.AgentRun
		wake := &models.WakeCondition{Type: models.RemoteStepsWakeType, Reference: "lease-1", TakesMessages: true}
		producer := &steeringProducer{h: h, handoff: agentrun.StepsHandedOff{Wake: wake, Steer: func(_ context.Context, run *models.AgentRun) error {
			steered = append(steered, run)
			return nil
		}}}
		exit := h.driveWith("worker-a", producer)
		if exit.Err != nil || exit.Reason != ExitParked {
			t.Fatalf("exit = %s, %v; want parked on the remote", exit.Reason, exit.Err)
		}
		if run := h.runNow(); !models.WaitsOnRemote(run, "lease-1") {
			t.Fatalf("run = %s %#v; want waiting on lease-1", run.Status, run.WakeCondition)
		}
		if len(steered) != 1 || len(steered[0].PendingInterventions) != 1 || steered[0].PendingInterventions[0].ID != "iv-rest" {
			t.Fatalf("steered = %#v; want the message handed to the remote once", steered)
		}
	})
}

func TestRunLoopHandOffWithoutSteeringRequeuesForAMessage(t *testing.T) {
	eachLoopStore(t, "handoff-requeue", func(t *testing.T, store models.KernelStore) {
		h := newResumeHarness(t, store, nil, resumeLease)
		wake := &models.WakeCondition{Type: models.RemoteStepsWakeType, Reference: "lease-1", TakesMessages: true}
		exit := h.driveWith("worker-a", &steeringProducer{h: h, handoff: agentrun.StepsHandedOff{Wake: wake}})
		if exit.Reason == ExitParked {
			t.Fatalf("exit = %s; want the Run requeued to read the message", exit.Reason)
		}
		if run := h.runNow(); models.WaitsOnRemote(run, "lease-1") {
			t.Fatalf("run waits on the remote; want it requeued")
		}
	})
}

// A remote's done step (its call completed the request) is kept completed
// and final with its call settled: woken, the Run ends with no answer and
// no model call of its own, as a silent finish does. The real control
// executor judges the end, with a Reflex Run's authority.
func TestRunLoopEndsSilentlyAfterARemotesDoneStep(t *testing.T) {
	eachLoopStore(t, "handoff-done", func(t *testing.T, store models.KernelStore) {
		h := newResumeHarness(t, store, nil, resumeLease)
		h.authority = agentrun.ControlAuthority{FinishWithoutAnswer: true}
		h.loop.config.PlainTextFinal = (&control.Executor{Portfolio: store, Sessions: store.(models.AgentSessionStore)}).PlainTextFinal
		wake := &models.WakeCondition{Type: models.RemoteStepsWakeType, Reference: "lease-1", TakesMessages: true}
		producer := &handingOffProducer{inner: h.producer, handoff: agentrun.StepsHandedOff{Wake: wake}}
		if exit := h.driveWith("worker-a", producer); exit.Err != nil || exit.Reason != ExitParked {
			t.Fatalf("exit = %s, %v; want parked on the remote", exit.Reason, exit.Err)
		}
		ctx := context.Background()
		run, row := h.runNow(), h.rows()[0]
		now := h.clock.Now()
		assistant := resumeAct("", resumeCall("plan", "computer_act", `{"steps":[{"op":"launch","app":"blender"}],"done":true}`))
		assistantEntry := &models.SessionEntry{
			ID: models.SessionEntryID(run.SessionID, models.AssistantEntryKey(row.ID)), Scope: h.scope, SessionID: run.SessionID,
			RunID: h.runID, StepID: row.ID, Step: row.Sequence, Type: models.SessionEntryAssistant, Assistant: assistant,
			Revision: 1, CreatedAt: now, UpdatedAt: now,
		}
		result := &models.ToolResult{Status: models.ToolResultSucceeded, Content: []models.ContentPart{{Type: models.ContentPartJSON, Value: json.RawMessage(`{"success":true}`)}}}
		toolEntry := &models.SessionEntry{
			ID: models.SessionEntryID(run.SessionID, models.ToolEntryKey(row.ID, "plan")), Scope: h.scope, SessionID: run.SessionID,
			RunID: h.runID, StepID: row.ID, Step: row.Sequence, Type: models.SessionEntryTool, State: models.ToolEntryCompleted, ToolCallID: "plan",
			Tool: &models.ToolEntry{Name: "computer_act", Arguments: assistant.ToolCalls[0].Arguments, SideEffect: models.ToolSideEffectWrite,
				Result: result, ResultDigest: modelstep.ToolResultDigest(result), CompletedAt: &now},
			Revision: 1, CreatedAt: now, UpdatedAt: now,
		}
		// The remote's write, made here as a worker holding the Run and the
		// step: the step's entries, then its row completed and final.
		if _, err := agentrun.NewWakeService(store, store, models.WithClock(h.clock.Now)).WakeRun(ctx, h.runID, agentrun.WakeSignal{
			ID: "remote_steps:lease-1", Scope: h.scope, Type: models.RemoteStepsWakeType, Reference: "lease-1",
		}); err != nil {
			t.Fatal(err)
		}
		if claimed, err := store.ClaimNextAgentRun(ctx, models.AgentRunClaim{
			Scope: h.scope, WorkerID: "remote", Now: now, LeaseDuration: resumeLease, AgingInterval: time.Minute,
		}); err != nil || claimed == nil {
			t.Fatalf("claim = %v, %v", claimed, err)
		}
		if _, err := store.(models.AgentSessionStore).AppendAgentSessionEntries(ctx, models.AppendAgentSessionEntriesRequest{
			Scope: h.scope, SessionID: run.SessionID, RunID: h.runID, Lease: &models.AgentRunLeaseGuard{WorkerID: "remote", Now: now},
			Entries: []*models.SessionEntry{assistantEntry, toolEntry}, Now: now,
		}); err != nil {
			t.Fatal(err)
		}
		claimedRow, err := store.ClaimAgentTurn(ctx, h.scope, row.ID, "remote", now, resumeLease)
		if err != nil {
			t.Fatal(err)
		}
		turn := models.CloneAgentTurn(claimedRow)
		if _, err := activity.ApplyStepModelRecord(turn, run, activity.StepModelRecord{
			WorkerID: "remote", ModelProvider: string(assistant.Provider), Model: assistant.Model, AssistantEntryID: assistantEntry.ID,
			ToolCallCount: 1, StopReason: string(assistant.StopReason), Final: true,
		}, now); err != nil {
			t.Fatal(err)
		}
		activity.ApplyFinish(turn, activity.FinishAgentTurnRequest{Status: models.AgentTurnStatusCompleted}, now)
		turn.Revision = claimedRow.Revision + 1
		if err := store.UpdateAgentTurn(ctx, turn, claimedRow.Revision, "remote"); err != nil {
			t.Fatal(err)
		}
		h.clock.Advance(2 * resumeLease)
		if exit := h.driveWith("worker-b", producer); exit.Err != nil || exit.Reason != ExitFinal {
			t.Fatalf("exit = %s, %v; want final", exit.Reason, exit.Err)
		}
		if run := h.runNow(); run.Status != models.AgentRunStatusCompleted || run.FailureExplanation != nil || run.Output["summary"] != "" {
			t.Fatalf("run = %s output %#v explanation %#v; want completed silently", run.Status, run.Output, run.FailureExplanation)
		}
		if calls := h.producer.calls(); len(calls) != 0 {
			t.Fatalf("model calls = %v; want none after the done step", calls)
		}
	})
}
