package remoteloop

import (
	"context"
	"errors"
	"fmt"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep"
)

// LeaseState is where a Run stands with its remote.
type LeaseState string

const (
	// LeaseNone: never offered; the Run's next step offers it.
	LeaseNone LeaseState = "none"
	// LeaseActive: a remote runs the Run's steps.
	LeaseActive LeaseState = "active"
	// LeaseEnded: the remote handed back, stopped or its lease ran out;
	// the host runs the rest.
	LeaseEnded LeaseState = "ended"
)

// Source is the host's side of the remote: the lease and the recorded
// steps. The host implements it over its own store and transport.
type Source interface {
	// Lease is the Run's lease state.
	Lease(ctx context.Context, run *models.AgentRun) (LeaseState, error)
	// Offer offers the Run's steps to its remote with frame (LeaseID
	// unset; the source names the lease). false when no remote can take
	// them now; the Run's lease then ends.
	Offer(ctx context.Context, run *models.AgentRun, frame Frame) (bool, error)
	// Take waits for the recorded step that becomes host step step and
	// binds it to that step (the same one again for a retried step). nil
	// when the lease ended without it.
	Take(ctx context.Context, run *models.AgentRun, step *models.AgentTurn) (*Step, error)
}

// Framer gives a step's frame without its model call
// (modelstep.Producer.Frame).
type Framer interface {
	Frame(ctx context.Context, in agentrun.StepInput) (models.ModelStepRequest, *models.AgentSessionPath, error)
}

// ActionCalls reads the host's action calls.
type ActionCalls interface {
	GetActionCall(ctx context.Context, scope models.Scope, id string) (*models.ActionCall, error)
}

// Producer is the host's step producer of a Run whose steps a remote may
// run. While the remote holds the lease it returns the remote's model output
// for each step; before an offer was taken and after the lease ended it is
// Inner.
type Producer struct {
	Inner  agentrun.StepProducer
	Framer Framer
	Source Source
	Calls  ActionCalls
	// SkillID is the Skill whose actions the remote runs itself.
	SkillID string
	// Runs narrows SkillID's actions to those the remote runs itself (by
	// action name); nil runs them all. The rest are the host's: a step
	// calling one is handed back.
	Runs func(action string) bool
	// MaxSteps bounds the remote's steps; 0 = none.
	MaxSteps int
	// ImageInput reports whether the step's model takes pictures.
	ImageInput func(ctx context.Context, in agentrun.StepInput, req models.ModelStepRequest) bool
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
	case LeaseEnded:
		return p.Inner.Produce(ctx, in)
	case LeaseNone:
		offered, err := p.offer(ctx, in)
		if err != nil || !offered {
			if err != nil {
				return agentrun.StepOutput{}, err
			}
			return p.Inner.Produce(ctx, in)
		}
	}
	step, err := p.Source.Take(ctx, in.Run, in.Step)
	if err != nil {
		return agentrun.StepOutput{}, err
	}
	if step == nil {
		return p.Inner.Produce(ctx, in)
	}
	return stepOutput(in, step)
}

// offer builds the step's frame and offers it. A step with no tool the
// remote may run is never offered.
func (p *Producer) offer(ctx context.Context, in agentrun.StepInput) (bool, error) {
	req, path, err := p.Framer.Frame(ctx, in)
	if err != nil {
		return false, err
	}
	frame := Frame{
		RunID: in.Run.ID, Scope: in.Run.Scope, AgentID: req.AgentID, FirstStep: in.Step.Sequence,
		DefinitionID: req.DefinitionID, DefinitionVersion: req.DefinitionVersion,
		Request: req, Path: PathOf(path), MaxSteps: p.MaxSteps,
	}
	if frame.AgentID == "" {
		frame.AgentID = in.Run.AssignedAgentID
	}
	if in.Binding != nil {
		if frame.DefinitionID == "" {
			frame.DefinitionID, frame.DefinitionVersion = in.Binding.DefinitionID, in.Binding.DefinitionVersion
		}
		frame.HistoryFromMessageID = in.Binding.Prompt.HistoryFromMessageID
		frame.HistoryMessages = in.Binding.Prompt.HistoryMessages
	}
	for _, tool := range req.Tools {
		if tool.Capability == "" {
			continue
		}
		action, err := modelstep.SelectGovernedAction(in.Binding, tool.Name, nil)
		if err != nil {
			return false, err
		}
		if action != nil && action.SkillID == p.SkillID && (p.Runs == nil || p.Runs(action.Action)) {
			frame.Actions = append(frame.Actions, ToolAction{Tool: tool.Name, Action: *action})
		}
	}
	if len(frame.Actions) == 0 {
		return false, nil
	}
	if p.ImageInput != nil {
		frame.ImageInput = p.ImageInput(ctx, in, req)
	}
	if frame.ActionCalls, err = p.pictureCalls(ctx, in.Run.Scope, path); err != nil {
		return false, err
	}
	return p.Source.Offer(ctx, in.Run, frame)
}

// pictureCalls are the action calls whose pictures path shows, so the
// remote renders them as the host does.
func (p *Producer) pictureCalls(ctx context.Context, scope models.Scope, path *models.AgentSessionPath) ([]*models.ActionCall, error) {
	if p.Calls == nil || path == nil {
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
			call, err := p.Calls.GetActionCall(ctx, scope, part.ActionCallID)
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

// stepOutput is the remote step's model output, checked as a host's model
// result is.
func stepOutput(in agentrun.StepInput, step *Step) (agentrun.StepOutput, error) {
	assistant := step.Assistant
	assistant.Limits = nil
	req := models.ModelStepRequest{StepID: in.Step.ID, Purpose: models.ModelStepPurposeStep}
	res := models.ModelStepResult{
		APIVersion: models.ModelStepAPIVersion, StepID: in.Step.ID, Assistant: assistant,
		Model: models.ModelStepModelInfo{Provider: assistant.Provider, Model: assistant.Model},
	}
	if err := modelstep.ValidateModelStepResult(req, res); err != nil {
		return agentrun.StepOutput{}, fmt.Errorf("remote step %d: %w", step.Index, err)
	}
	return agentrun.StepOutput{
		ModelProvider: string(assistant.Provider), Model: assistant.Model,
		Usage: modelstep.TurnUsageFromModelStep(assistant.Usage), Assistant: &assistant,
	}, nil
}
