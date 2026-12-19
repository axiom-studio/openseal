package remoteloop

import (
	"context"
	"fmt"
	"time"

	"github.com/axiom-studio/openseal/pkg/capability"
	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/control"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep"
	"github.com/axiom-studio/openseal/pkg/runtime/runloop"
)

// recorded is a remote's step as the Run records it: its assistant entry,
// its tool entries and the action calls of the calls the remote ran. The
// host stores it (Keeper) and the remote renders its next step from it
// (session), so both see the same session.
type recorded struct {
	sequence  int64
	stepID    string
	assistant *models.SessionEntry
	tools     []*models.SessionEntry
	calls     []*models.ActionCall
}

// notRunCode is the result code of a call a remote did not run.
const notRunCode = "not_run"

// record builds step as step row stepID (Frame.StepIDAt, or the row a
// late step fills) in session sessionID as the host's loop records a
// step: the assistant entry, then a tool entry per call, planned by
// runloop.PlanRecordedToolEntry. A handed-back step's tool entries stay
// open for the host to run, as does a finishing step's finish call; any
// other entry is settled with the outcome the remote reports.
func record(ctx context.Context, frame *Frame, step *Step, stepID, sessionID string, now time.Time) (*recorded, error) {
	sequence := frame.FirstStep + int64(step.Index)
	out := &recorded{sequence: sequence, stepID: stepID}
	assistant := step.Assistant
	assistant.Limits = nil
	out.assistant = &models.SessionEntry{
		ID: models.SessionEntryID(sessionID, models.AssistantEntryKey(out.stepID)), Scope: frame.Scope, SessionID: sessionID,
		RunID: frame.RunID, StepID: out.stepID, Step: sequence, Type: models.SessionEntryAssistant, Assistant: &assistant,
		Revision: 1, CreatedAt: now, UpdatedAt: now,
	}
	out.assistant.Tokens = modelstep.EstimateEntryTokens(out.assistant)
	for i, call := range assistant.ToolCalls {
		entry := &models.SessionEntry{
			ID: models.SessionEntryID(sessionID, models.ToolEntryKey(out.stepID, call.ID)), Scope: frame.Scope, SessionID: sessionID,
			RunID: frame.RunID, StepID: out.stepID, Step: sequence, Type: models.SessionEntryTool, State: models.ToolEntryPending,
			ToolCallID: call.ID, Revision: 1, CreatedAt: now, UpdatedAt: now,
			Tool: &models.ToolEntry{Name: call.Name, Arguments: call.Arguments, ArgumentsError: call.ArgumentsError, SideEffect: models.ToolSideEffectNone},
		}
		action := frame.Action(call.Name)
		planned, err := runloop.PlanRecordedToolEntry(entry, action)
		if err != nil {
			return nil, err
		}
		if !planned {
			return nil, fmt.Errorf("step %d calls %q, which the host cannot keep", step.Index, call.Name)
		}
		if !step.Handback && entry.State == models.ToolEntryPending && !step.Results[i].Open {
			if err := out.settle(ctx, frame, entry, action, call, step.Results[i], now); err != nil {
				return nil, err
			}
		}
		out.tools = append(out.tools, entry)
	}
	return out, nil
}

// settle ends entry with result: a call that did not run as refused, one
// that ran with its action call's result, as the governed executor renders
// it.
func (r *recorded) settle(ctx context.Context, frame *Frame, entry *models.SessionEntry, action *capability.ModelAction, call models.ModelToolCall, result CallResult, now time.Time) error {
	completed := now
	if result.NotRun {
		entry.State = models.ToolEntryError
		entry.Tool.Result = control.ErrorResult(models.ToolResultRefused, notRunCode, result.Error, nil)
		entry.Tool.ResultDigest = modelstep.ToolResultDigest(entry.Tool.Result)
		entry.Tool.CompletedAt = &completed
		entry.Tokens = modelstep.EstimateEntryTokens(entry)
		return nil
	}
	ac, err := actionCall(frame, action, r.stepID, r.sequence, call, result, now)
	if err != nil {
		return err
	}
	run := &models.AgentRun{ID: frame.RunID, Scope: frame.Scope, AssignedAgentID: frame.AgentID}
	if err := runloop.SettleGovernedToolEntry(ctx, nil, run, entry, ac, now); err != nil {
		return err
	}
	entry.Tokens = modelstep.EstimateEntryTokens(entry)
	r.calls = append(r.calls, ac)
	return nil
}

// actionCall is the finished action call of a call the remote ran, as the
// governed executor would have proposed it: same id, key, binding and
// arguments, run inline by the loop without an approval.
func actionCall(frame *Frame, action *capability.ModelAction, stepID string, sequence int64, call models.ModelToolCall, result CallResult, now time.Time) (*models.ActionCall, error) {
	input, err := modelstep.ParseGovernedToolInput(*action, call.Arguments, nil)
	if err != nil {
		return nil, err
	}
	started, completed := now, now
	ac := &models.ActionCall{
		ID: models.LoopActionCallID(frame.RunID, sequence, call.ID), Scope: frame.Scope, RunID: frame.RunID, TurnID: stepID,
		DeploymentID: action.DeploymentID, BindingID: action.BindingID, BindingRevision: action.BindingRevision,
		SkillID: action.SkillID, SkillVersion: action.Version, Action: action.Action,
		Origin: models.ActionOriginLoop, Execution: models.ActionExecutionLoop,
		Status: models.ActionCallStatusSucceeded, Risk: action.Risk, SideEffect: action.SideEffect,
		Arguments: action.ActionInput(input.Arguments), IdempotencyKey: runloop.ModelToolCallKey(stepID, call.ID),
		Attempt: 1, MaxAttempts: 1, AvailableAt: now, Output: result.Output, Revision: 1,
		CreatedAt: now, UpdatedAt: now, StartedAt: &started, CompletedAt: &completed,
	}
	if result.Error != "" {
		ac.Status, ac.Output, ac.Error = models.ActionCallStatusFailed, nil, result.Error
		ac.FailurePhase = models.ActionFailureAfterDispatch
	}
	ac.InvocationDigest = models.ComputeActionInvocationDigest(ac)
	if err := ac.Validate(); err != nil {
		return nil, err
	}
	return ac, nil
}
