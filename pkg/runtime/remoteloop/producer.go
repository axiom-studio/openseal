package remoteloop

import (
	"time"

	"context"
	"errors"

	"github.com/axiom-studio/openseal/pkg/models"
	runtimeaction "github.com/axiom-studio/openseal/pkg/runtime/action"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep"
	"github.com/axiom-studio/openseal/pkg/trace"
)

// LeaseState is where a Run stands with its remote.
type LeaseState string

const (
	// LeaseNone: no lease holds the Run: never offered, or its last lease
	// ended for a reason that offers again (EndReason.OffersAgain). The
	// Run's next step offers it, under a new lease.
	LeaseNone LeaseState = "none"
	// LeaseActive: a remote runs the Run's steps.
	LeaseActive LeaseState = "active"
	// LeaseEnded: the remote stopped or failed, its lease ran out or it
	// could not take the Run; the host runs the rest.
	LeaseEnded LeaseState = "ended"
)

// Source is the host's side of the remote's lease. The host implements it
// over its own store and transport, and wakes the Run (models.
// RemoteStepsWakeType, the lease id) whenever a lease ends.
type Source interface {
	// Lease is the Run's lease state.
	Lease(ctx context.Context, run *models.AgentRun) (LeaseState, error)
	// Offer offers the Run's steps to its remote with frame (LeaseID
	// unset; the source names the lease and may fill Self and
	// ReviewChanges). nil when no remote can take them now; the Run's
	// lease then ends.
	Offer(ctx context.Context, run *models.AgentRun, frame Frame) (*Offered, error)
	// End ends the Run's lease with reason.
	End(ctx context.Context, run *models.AgentRun, reason EndReason) error
}

// Offered is an offer a remote may take: its lease and what the Run shows
// while it waits on it.
type Offered struct {
	LeaseID string
	Summary string
}

// Framer gives a step's frame without its model call
// (modelstep.Producer.Frame).
type Framer interface {
	Frame(ctx context.Context, in agentrun.StepInput) (models.ModelStepRequest, *models.AgentSessionPath, error)
}

// Records are the host records an offer reads: the action calls whose
// pictures the frame shows and the Run's conversation's approval mode.
type Records interface {
	GetActionCall(ctx context.Context, scope models.Scope, id string) (*models.ActionCall, error)
	models.AgentRunReader
	runtimeaction.ConversationReader
}

// Producer is the host's step producer of a Run whose steps a remote may
// run. At a step with no lease it offers the Run to the remote (again,
// each time the Run goes on after a lease that offers again); taken,
// the step is handed off (agentrun.StepsHandedOff): the Run waits while
// the remote stores its steps (Keeper) and resumes from them when the
// lease ends. A new message meanwhile is handed to the remote's steps
// (WakeCondition.TakesMessages). A Run running a step while its lease is
// open was taken back (a message arrived while the step was being handed
// off): the lease ends and Inner makes the step, as it does every step
// once the lease ended.
type Producer struct {
	Inner   agentrun.StepProducer
	Framer  Framer
	Source  Source
	Records Records
	// SkillID is the Skill whose actions the remote runs itself.
	SkillID string
	// Runs narrows SkillID's actions to those the remote runs itself (by
	// action name); nil runs them all. The rest are the host's: the frame
	// carries them so a step calling one is kept for the host to run. An
	// action whose manifest always asks must not run there.
	Runs func(action string) bool
	// Trigger is the message the Run answers; the frame carries it.
	Trigger Trigger
	// ImageInput reports whether the step's model takes pictures.
	ImageInput func(ctx context.Context, in agentrun.StepInput, req models.ModelStepRequest) bool
	// Messages, when set, sends the Run's unread messages to its remote
	// (Messages), as the host does for a message that finds the Run
	// waiting on it. A message that arrives while the step is being
	// handed off then reaches the remote's next step instead of taking
	// the step back (agentrun.StepsHandedOff.Steer).
	Messages func(ctx context.Context, run *models.AgentRun) error
}

var _ agentrun.StepProducer = (*Producer)(nil)

func (p *Producer) Kind() models.StepProducerKind { return models.StepProducerModel }

var _ modelstep.StepBudgetPlanner = (*Producer)(nil)

// PlanStepBudget plans the step as Inner does: a remote step is a model
// call too, paid like one, so the Run's budget holds it the same way.
func (p *Producer) PlanStepBudget(ctx context.Context, in agentrun.StepInput) (models.BudgetUsage, error) {
	if planner, ok := p.Inner.(modelstep.StepBudgetPlanner); ok {
		return planner.PlanStepBudget(ctx, in)
	}
	return models.BudgetUsage{}, nil
}

func (p *Producer) Produce(ctx context.Context, in agentrun.StepInput) (agentrun.StepOutput, error) {
	if p.Inner == nil || p.Source == nil || p.Framer == nil {
		return agentrun.StepOutput{}, errors.New("remote step producer is not configured")
	}
	if in.Mode != agentrun.StepModeNormal || in.Run == nil || in.Step == nil {
		return p.Inner.Produce(ctx, in)
	}
	state, err := p.Source.Lease(ctx, in.Run)
	if err != nil {
		return agentrun.StepOutput{}, err
	}
	switch state {
	case LeaseActive:
		if err := p.Source.End(ctx, in.Run, EndTakenBack); err != nil {
			return agentrun.StepOutput{}, err
		}
	case LeaseNone:
		offered, err := p.offer(ctx, in)
		if err != nil {
			return agentrun.StepOutput{}, err
		}
		if offered != nil {
			return agentrun.StepOutput{}, &agentrun.StepsHandedOff{
				// A new message goes to the remote's steps (Messages), which
				// read it at their next step: the Run keeps waiting.
				Wake:    &models.WakeCondition{Type: models.RemoteStepsWakeType, Reference: offered.LeaseID, TakesMessages: true},
				Summary: offered.Summary,
				Steer:   p.Messages,
			}
		}
	}
	return p.Inner.Produce(ctx, in)
}

// offer builds the step's frame and offers it. A step with no tool the
// remote may run is never offered.
func (p *Producer) offer(ctx context.Context, in agentrun.StepInput) (*Offered, error) {
	framing := time.Now()
	req, path, err := p.Framer.Frame(ctx, in)
	trace.Since(ctx, "frame.build", framing, "ok", err == nil)
	if err != nil {
		return nil, err
	}
	frame := Frame{
		RunID: in.Run.ID, Scope: in.Run.Scope, AgentID: req.AgentID, StepID: in.Step.ID, FirstStep: in.Step.Sequence,
		DefinitionID: req.DefinitionID, DefinitionVersion: req.DefinitionVersion,
		Request: req, Path: PathOf(path), Trigger: p.Trigger,
	}
	if frame.AgentID == "" {
		frame.AgentID = in.Run.AssignedAgentID
	}
	frame.ConversationID, _ = in.Run.Context[models.ConversationRunConversationIDContextKey].(string)
	if in.Binding != nil {
		if frame.DefinitionID == "" {
			frame.DefinitionID, frame.DefinitionVersion = in.Binding.DefinitionID, in.Binding.DefinitionVersion
		}
		frame.HistoryFromMessageID = in.Binding.Prompt.HistoryFromMessageID
		frame.HistoryMessages = in.Binding.Prompt.HistoryMessages
		frame.FullSteps = in.Binding.Prompt.FullSteps
	}
	for _, tool := range req.Tools {
		if tool.Capability == "" {
			continue
		}
		action, err := modelstep.SelectGovernedAction(in.Binding, tool.Name, nil)
		if err != nil {
			return nil, err
		}
		if action != nil && action.SkillID == p.SkillID {
			selected := *action
			// The call records name the deployment the host would.
			selected.DeploymentID = runtimeaction.DeploymentForSelection(in.Binding, action)
			frame.Actions = append(frame.Actions, ToolAction{Tool: tool.Name, Action: selected, Here: p.Runs == nil || p.Runs(action.Action)})
		}
	}
	if path == nil || path.Session == nil || !runsAny(frame.Actions) {
		return nil, nil
	}
	if p.ImageInput != nil {
		frame.ImageInput = p.ImageInput(ctx, in, req)
	}
	if p.Records != nil {
		if _, frame.ApprovalMode, err = runtimeaction.RunConversationApprovalMode(ctx, p.Records, p.Records, in.Run); err != nil {
			return nil, err
		}
	}
	if frame.ActionCalls, err = p.pictureCalls(ctx, in.Run.Scope, path); err != nil {
		return nil, err
	}
	offering := time.Now()
	offered, err := p.Source.Offer(ctx, in.Run, frame)
	trace.Since(ctx, "offer.create", offering, "ok", err == nil, "offered", offered != nil)
	return offered, err
}

// runsAny reports whether the remote runs any of actions itself.
func runsAny(actions []ToolAction) bool {
	for _, a := range actions {
		if a.Here {
			return true
		}
	}
	return false
}

// pictureCalls are the action calls whose pictures path shows, so the
// remote renders them as the host does.
func (p *Producer) pictureCalls(ctx context.Context, scope models.Scope, path *models.AgentSessionPath) ([]*models.ActionCall, error) {
	if p.Records == nil || path == nil {
		return nil, nil
	}
	seen := map[string]bool{}
	var calls []*models.ActionCall
	for _, entry := range path.Entries {
		if entry == nil || entry.Tool == nil || entry.Tool.Result == nil {
			continue
		}
		for _, part := range entry.Tool.Result.Content {
			if part.Type != models.ContentPartImage || part.ActionCallID == "" || seen[part.ActionCallID] {
				continue
			}
			seen[part.ActionCallID] = true
			call, err := p.Records.GetActionCall(ctx, scope, part.ActionCallID)
			if errors.Is(err, models.ErrActionNotFound) {
				continue
			}
			if err != nil {
				return nil, err
			}
			calls = append(calls, call)
		}
	}
	return calls, nil
}
