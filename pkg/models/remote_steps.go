package models

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

// RemoteStepsWakeType is the wait of a Run whose steps a remote (a
// person's own computer) runs under a lease: Reference is the lease id. The
// Run waits while the remote stores its steps in the Run's session log and
// is woken when the lease ends.
const RemoteStepsWakeType = "remote_steps"

var remoteStepNS = uuid.NewSHA1(uuid.NameSpaceOID, []byte("openseal.remote-step"))

// RemoteStepID is the id of the step row at sequence of run that a remote's
// step fills when it is not the step the remote took over: a retried write
// names the same row.
func RemoteStepID(runID string, sequence int64) string {
	return uuid.NewSHA1(remoteStepNS, []byte(runID+"\x00"+strconv.FormatInt(sequence, 10))).String()
}

// ErrRemoteSteeringMoved is a remote step whose steering does not start
// at the Run's intervention cursor: the remote read the Run's messages out
// of order. The host refuses the batch.
var ErrRemoteSteeringMoved = errors.New("the remote's messages are not the run's next ones")

// ErrRemoteStepsClosed is a remote step write for a Run that no longer
// waits on that lease (woken, stopped or ended).
var ErrRemoteStepsClosed = errors.New("the run no longer waits on this remote")

// RemoteStepStore stores the steps a remote ran.
type RemoteStepStore interface {
	// RecordRemoteSteps writes req's steps in one transaction, fenced by
	// the Run waiting on req.LeaseID, or for a late step (req.Late) by the
	// Run not having moved past it. A step whose assistant entry is
	// already stored is skipped, so a retried write changes nothing.
	RecordRemoteSteps(ctx context.Context, req RecordRemoteStepsRequest) (*RecordRemoteStepsResult, error)
}

// RecordRemoteStepsRequest is the steps of one write, in order.
type RecordRemoteStepsRequest struct {
	Scope     Scope
	RunID     string
	SessionID string
	LeaseID   string
	Steps     []RemoteStepWrite
	// Late is set for one step the remote ran under the lease that reached
	// the host after the Run stopped waiting on it.
	Late *LateRemoteStep
	Now  time.Time
}

// LateRemoteStep fences a step that a remote ran (and acted on) under its
// lease but that reached the host after the Run stopped waiting on that
// lease: a new message took the Run back, or the lease ran out, while the
// remote was in the step. The action already happened on the remote, so
// the Run's model must see it. The step is kept only while the Run has not
// moved past it: the remote's step before it is stored, the Run has no
// assistant entry at or after the step's place (it made no step of its
// own there) and it is not waiting on or done with anything else
// (TakesLateRemoteStep). A Run whose loop is running then loses its
// claim, so its next claim reads the step before making the next one; the
// step row the loop had begun at that place is the one the remote fills.
type LateRemoteStep struct {
	// PreviousEntryID is the assistant entry of the remote's step before
	// it; "" when it is the remote's first step.
	PreviousEntryID string
}

// RemoteStepWrite is one step a remote ran: its row as it is after the
// write, its entries (the assistant entry first) and the action calls and
// activity events stored with it.
type RemoteStepWrite struct {
	Turn *AgentTurn
	// ExpectedRevision > 0 replaces the Run's step row the remote took
	// over, which must be running, unleased and at this revision; 0
	// inserts Turn.
	ExpectedRevision int64
	Entries          []*SessionEntry
	Calls            []*ActionCall
	Events           []*ActivityEvent
	// Observed are user entries of what the remote saw before the step's
	// model call (UserEntryObservation, such as the screen as its steps
	// began), written before its steering.
	Observed []*SessionEntry
	// Steering are the user entries of the Run's messages the remote read
	// before the step's model call, in order: the Run's pending
	// interventions SteeringFrom up to SteeringThrough, which the write
	// consumes. The Run's cursor must be at SteeringFrom.
	Steering        []*SessionEntry
	SteeringFrom    int
	SteeringThrough int
}

// Steers reports whether the step consumes interventions of the Run.
func (w RemoteStepWrite) Steers() bool { return w.SteeringThrough > w.SteeringFrom }

// RecordRemoteStepsResult names the step sequences written and skipped,
// and the sequence of the last session entry written (0 when none was).
type RecordRemoteStepsResult struct {
	Written         []int64
	Skipped         []int64
	SessionSequence int64
}

// Validate checks the request before any row is read.
func (r RecordRemoteStepsRequest) Validate() error {
	if err := r.Scope.Validate(); err != nil {
		return err
	}
	if strings.TrimSpace(r.RunID) == "" || strings.TrimSpace(r.SessionID) == "" || strings.TrimSpace(r.LeaseID) == "" {
		return errors.New("remote steps need their run, session and lease")
	}
	if r.Late != nil && len(r.Steps) != 1 {
		return errors.New("a late remote write carries exactly one step")
	}
	for i, step := range r.Steps {
		if step.Turn == nil || step.Turn.RunID != r.RunID || step.Turn.Scope != r.Scope {
			return errors.New("a remote step's row must be of its run")
		}
		if err := step.Turn.Validate(); err != nil {
			return err
		}
		if i > 0 && step.Turn.Sequence != r.Steps[i-1].Turn.Sequence+1 {
			return errors.New("remote steps must follow each other")
		}
		if len(step.Entries) == 0 || step.Entries[0].Type != SessionEntryAssistant || step.Entries[0].StepID != step.Turn.ID {
			return errors.New("a remote step starts with its assistant entry")
		}
		if step.SteeringFrom < 0 || step.SteeringThrough < step.SteeringFrom || len(step.Steering) > step.SteeringThrough-step.SteeringFrom {
			return errors.New("a remote step's steering is out of range")
		}
		if r.Late != nil && step.Steers() {
			return errors.New("a late remote step carries no steering")
		}
		for _, entry := range step.Steering {
			if entry == nil || entry.Type != SessionEntryUser {
				return errors.New("a remote step's steering is user entries")
			}
		}
		for _, entry := range step.Observed {
			if entry == nil || entry.Type != SessionEntryUser || entry.User == nil || entry.User.Origin != UserEntryObservation {
				return errors.New("a remote step's observations are observation user entries")
			}
		}
		for _, call := range step.Calls {
			if err := call.Validate(); err != nil {
				return err
			}
			if call.RunID != r.RunID || call.TurnID != step.Turn.ID {
				return errors.New("a remote step's action call must be of its step")
			}
		}
		for _, event := range step.Events {
			if event.Scope != r.Scope || event.RunID != r.RunID {
				return ErrInvalidScope
			}
		}
	}
	return nil
}

// TakesLateRemoteStep reports whether run can still take a late step of
// the remote holding lease (LateRemoteStep): it still waits on that lease,
// or it was woken and is queued or running again. A Run waiting on
// anything else, paused or ended has moved on. Whether its session log
// moved past the step is the store's check.
func TakesLateRemoteStep(run *AgentRun, lease string) bool {
	if run == nil {
		return false
	}
	return WaitsOnRemote(run, lease) || run.Status == AgentRunStatusQueued || run.Status == AgentRunStatusRunning
}

// WaitsOnRemote reports whether run waits on the remote holding lease.
func WaitsOnRemote(run *AgentRun, lease string) bool {
	return run != nil && run.Status == AgentRunStatusWaitingForEvent && run.WakeCondition != nil &&
		run.WakeCondition.Type == RemoteStepsWakeType && run.WakeCondition.Reference == lease
}
