package runloop

import (
	"context"
	"testing"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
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
