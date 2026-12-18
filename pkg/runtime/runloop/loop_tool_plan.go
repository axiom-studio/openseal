package runloop

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/axiom-studio/openseal/pkg/capability"
	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
	"github.com/axiom-studio/openseal/pkg/runtime/control"
)

// toolEntryPlanner is implemented by the claim executor.
type toolEntryPlanner interface {
	planToolEntries(binding *agentrun.TurnRunnerBinding, assistant *models.SessionEntry) ([]*models.SessionEntry, error)
	planToolCallEntries(binding *agentrun.TurnRunnerBinding, run *models.AgentRun, step *models.AgentTurn, sessionID string, calls []agentrun.LoopToolCall) ([]*models.SessionEntry, error)
}

// Plan-time refusal code and texts.
const (
	loopToolArgumentsTooLargeCode = "tool_arguments_too_large"
	loopToolNotAvailableCode      = "tool_not_available"
	loopToolNotLoadedCode         = "tool_not_loaded"
	loopToolRefusedCode           = "tool_refused"
	loopToolNotRunCode            = "not_run"
)

// PlanToolEntries builds the tool entries of a model step's assistant entry,
// one per tool call in call order, for the loop's single
// [assistant, tool×N] append. Each entry carries SideEffect, RepeatEffect,
// ArgumentsDigest and, for an action that declares one, its Supersession. A call with ArgumentsError or oversize arguments is
// appended already error/refused. assistant must carry its session, Run and
// step identity; binding.Tools must be a claim executor from
// StepToolDispatcher.ForClaim.
func PlanToolEntries(binding *agentrun.TurnRunnerBinding, assistant *models.SessionEntry) ([]*models.SessionEntry, error) {
	planner, err := bindingToolPlanner(binding)
	if err != nil {
		return nil, err
	}
	return planner.planToolEntries(binding, assistant)
}

// PlanToolCallEntries builds the tool entries of a deterministic producer's
// tool calls (StepOutput.ToolCalls). Each entry stores its directive.
func PlanToolCallEntries(binding *agentrun.TurnRunnerBinding, run *models.AgentRun, step *models.AgentTurn, sessionID string, calls []agentrun.LoopToolCall) ([]*models.SessionEntry, error) {
	planner, err := bindingToolPlanner(binding)
	if err != nil {
		return nil, err
	}
	return planner.planToolCallEntries(binding, run, step, sessionID, calls)
}

func bindingToolPlanner(binding *agentrun.TurnRunnerBinding) (toolEntryPlanner, error) {
	if binding == nil || binding.Tools == nil {
		return nil, errors.New("tool entries need a binding with a tool executor")
	}
	planner, ok := binding.Tools.(toolEntryPlanner)
	if !ok {
		return nil, fmt.Errorf("tool executor %T cannot plan tool entries", binding.Tools)
	}
	return planner, nil
}

func (x *ClaimToolExecutor) planToolEntries(binding *agentrun.TurnRunnerBinding, assistant *models.SessionEntry) ([]*models.SessionEntry, error) {
	if assistant == nil || assistant.Type != models.SessionEntryAssistant || assistant.Assistant == nil {
		return nil, errors.New("plan tool entries needs an assistant entry")
	}
	if assistant.SessionID == "" || assistant.StepID == "" {
		return nil, errors.New("plan tool entries needs the assistant entry's session and step")
	}
	entries := make([]*models.SessionEntry, 0, len(assistant.Assistant.ToolCalls))
	for _, call := range assistant.Assistant.ToolCalls {
		entry := &models.SessionEntry{
			ID:    models.SessionEntryID(assistant.SessionID, models.ToolEntryKey(assistant.StepID, call.ID)),
			Scope: assistant.Scope, SessionID: assistant.SessionID, RunID: assistant.RunID,
			StepID: assistant.StepID, Step: assistant.Step,
			Type: models.SessionEntryTool, State: models.ToolEntryPending, ToolCallID: call.ID,
			Tool: &models.ToolEntry{Name: call.Name, Arguments: call.Arguments, ArgumentsError: call.ArgumentsError, SideEffect: models.ToolSideEffectNone},
		}
		if err := x.planEntry(binding, entry, nil); err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

func (x *ClaimToolExecutor) planToolCallEntries(binding *agentrun.TurnRunnerBinding, run *models.AgentRun, step *models.AgentTurn, sessionID string, calls []agentrun.LoopToolCall) ([]*models.SessionEntry, error) {
	if run == nil || step == nil || sessionID == "" {
		return nil, errors.New("plan tool call entries needs the Run, its step and its session")
	}
	entries := make([]*models.SessionEntry, 0, len(calls))
	for _, call := range calls {
		entry := &models.SessionEntry{
			ID:    models.SessionEntryID(sessionID, models.ToolEntryKey(step.ID, call.ID)),
			Scope: run.Scope, SessionID: sessionID, RunID: run.ID, StepID: step.ID, Step: step.Sequence,
			Type: models.SessionEntryTool, State: models.ToolEntryPending, ToolCallID: call.ID,
			Tool: &models.ToolEntry{Name: call.Name, Arguments: call.Arguments, SideEffect: models.ToolSideEffectNone},
		}
		if call.Directive != nil {
			encoded, err := json.Marshal(call.Directive)
			if err != nil {
				return nil, fmt.Errorf("encode directive of tool call %s: %w", call.ID, err)
			}
			entry.Tool.Directive = encoded
		}
		if err := x.planEntry(binding, entry, call.Directive); err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

// planEntry stamps one pending entry, or ends it error/refused when its
// arguments cannot be used.
func (x *ClaimToolExecutor) planEntry(binding *agentrun.TurnRunnerBinding, entry *models.SessionEntry, directive *agentrun.ToolCallDirective) error {
	if refuseUnusableArguments(entry) {
		return nil
	}
	tool := entry.Tool
	resolved, err := x.resolveLoopTool(binding, tool.Name, tool.Arguments, directive)
	if err != nil {
		return err
	}
	tool.SideEffect = resolved.SideEffect
	tool.Supersession = ToolSupersession(resolved.Action)
	return stampRepeatFields(tool, resolved.Subject)
}

// refuseUnusableArguments ends a pending entry error/refused when its
// arguments cannot be used (unreadable, or over the size limit); true when
// it did.
func refuseUnusableArguments(entry *models.SessionEntry) bool {
	tool := entry.Tool
	if len(tool.Arguments) > models.MaxToolArgumentsBytes {
		tool.ArgumentsError = fmt.Sprintf("The tool arguments are %d bytes; the limit is %d.", len(tool.Arguments), models.MaxToolArgumentsBytes)
		tool.Arguments = nil
		entry.State = models.ToolEntryError
		tool.Result = control.ErrorResult(models.ToolResultRefused, loopToolArgumentsTooLargeCode, tool.ArgumentsError, nil)
		return true
	}
	if tool.ArgumentsError != "" {
		entry.State = models.ToolEntryError
		tool.Result = control.ErrorResult(models.ToolResultRefused, control.ArgumentsInvalidCode, tool.ArgumentsError, nil)
		return true
	}
	return false
}

// PlanRecordedToolEntry plans the pending tool entry of a call that a host
// records without the Run's binding (a step a remote ran): a control or
// capability tool, or a call of action, exactly as the claim executor plans
// it, so the server's guards, resume and model view treat it as its own.
// false when the call is neither: only the binding can plan it.
func PlanRecordedToolEntry(entry *models.SessionEntry, action *capability.ModelAction) (bool, error) {
	if entry == nil || entry.Tool == nil {
		return false, errors.New("plan a recorded tool entry needs the entry")
	}
	if refuseUnusableArguments(entry) {
		return true, nil
	}
	tool := entry.Tool
	resolved, ok := resolveKernelTool(tool.Name, decodeLoopToolArguments(tool.Arguments))
	if !ok && action == nil {
		return false, nil
	}
	if !ok {
		resolved = resolveGovernedTool(action, tool.Arguments, nil)
	}
	tool.SideEffect = resolved.SideEffect
	tool.Supersession = ToolSupersession(resolved.Action)
	return true, stampRepeatFields(tool, resolved.Subject)
}

// ModelToolCallKey is the idempotency key of the action call of model tool
// call toolCallID of step stepID: a host that records the call elsewhere
// stores it under the key the governed executor resumes it by.
func ModelToolCallKey(stepID, toolCallID string) string {
	return loopIdempotencyKey(stepID, toolCallID, nil)
}

// ToolSupersession copies a governed action's Supersedes declaration onto its
// tool entry. A host that plans a step's tool entries away from the server
// stamps them with it, so its model view supersedes the same results. The group is the action, or the group it declared, on its
// binding, and a binding tool adds its name, since each binding tool is its
// own operation.
func ToolSupersession(action *capability.ModelAction) *models.ToolSupersession {
	if action == nil || action.Supersedes == nil {
		return nil
	}
	group := action.SkillID + "." + action.Action
	if action.Supersedes.Group != "" {
		// ":" keeps a declared group apart from any action's name.
		group = action.SkillID + ":" + action.Supersedes.Group
	}
	if action.BindingTool != nil {
		group += "/" + action.BindingTool.Name
	}
	return &models.ToolSupersession{
		Group:      group + "@" + action.BindingID,
		Action:     action.Action,
		KeyFields:  append([]string(nil), action.Supersedes.KeyFields...),
		ImagesOnly: action.Supersedes.ImagesOnly,
	}
}
