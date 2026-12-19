package control

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
)

// finish lets a reply act and end the Run at once: called beside the
// actions that complete the request, it settles after them and, when they
// all succeeded and none returned something the model has to read, ends
// the Run with the reply's text as its final answer (or the silent finish
// where the Run allows one) without another model call. Otherwise its
// result says why the Run goes on, and the next step reads the results as
// usual. Approvals, holds and every other rule of the actions are
// unchanged: finish runs only once they have ended.

const (
	finishNotFinishedCode = "not_finished"

	finishDescription = "End the run with this reply, without another step. Call it in the same response as the actions that complete the request, when you don't need to see their results (a click, a key, a message sent, a file written): once they all succeed, your reply's text is the final answer and the run ends. " +
		"Leave the text empty when the actions speak for themselves: don't confirm, recap or say what you did. Write a line only for something the person needs: an answer they asked for, a result, a blocker or a choice they must make. " +
		"Don't call it with reads, searches, screenshots or anything whose result your answer depends on, or alone: then just reply. If an action fails or must be approved, the run goes on and you see why."
)

type finishArgs struct{}

type finishHandler struct{}

func (finishHandler) Spec(agentrun.ControlAuthority) ToolSpec {
	return ToolSpec{
		Description: finishDescription,
		InputSchema: map[string]interface{}{"type": "object", "additionalProperties": false, "properties": map[string]interface{}{}},
	}
}

func (finishHandler) Decode(raw json.RawMessage) (interface{}, error) {
	return models.DecodeControlInto[finishArgs](raw)
}

func (finishHandler) Run(ctx context.Context, x *Executor, cc agentrun.ControlContext) (Result, error) {
	if cc.Entry == nil || cc.Step == nil || cc.Run == nil {
		return Result{}, errors.New("finish needs its entry, step and Run")
	}
	entries, err := x.Sessions.ListAgentSessionEntries(ctx, models.SessionEntryFilter{
		Scope: cc.Run.Scope, StepID: cc.Entry.StepID, Types: []models.SessionEntryType{models.SessionEntryTool}, Limit: models.MaxSessionEntryListLimit,
	})
	if err != nil {
		return Result{}, err
	}
	reason, acted := FinishBlocker(entries, cc.Entry.ID)
	if reason != "" {
		return x.notFinished(ctx, cc, reason)
	}
	text := ""
	if cc.Assistant != nil && cc.Assistant.Assistant != nil {
		text = cc.Assistant.Assistant.Text
	}
	final, rejection, err := x.acceptReply(ctx, cc, cc.Authority.EffectiveFinalMode(), text, acted)
	if err != nil {
		return Result{}, err
	}
	if rejection != nil {
		return x.rejectFinal(ctx, cc, false, rejection)
	}
	final.ToolEntryID, final.ToolCallID = cc.Entry.ID, cc.Entry.ToolCallID
	return Result{Kind: Final, Run: cc.Run, Entry: cc.Entry, Final: final}, nil
}

// notFinished ends the finish call with why the Run goes on; the next step
// reads it beside the results it is about.
func (x *Executor) notFinished(ctx context.Context, cc agentrun.ControlContext, reason string) (Result, error) {
	result := ErrorResult(models.ToolResultRefused, finishNotFinishedCode, "The run did not end: "+reason+" Read the results and go on.", nil)
	return x.complete(ctx, cc, result, &EntryMeta{ErrorCode: finishNotFinishedCode})
}

// FinishBlocker says why finish (the entry finishID) cannot end the Run
// after the other calls of its step, entries: one that has not ended or did
// not succeed, one that reports it failed (success false), or one whose
// result the model has to read (a read, a search, a capability load: any
// call that is not a change). It is "" when every other call is a change
// that succeeded; acted then says there was at least one. finish alone is
// a plain reply. A remote that ran the step's calls itself asks the same
// before it ends the Run's steps (remoteloop).
func FinishBlocker(entries []*models.SessionEntry, finishID string) (reason string, acted bool) {
	others := 0
	for _, entry := range entries {
		if entry == nil || entry.Type != models.SessionEntryTool || entry.Tool == nil || entry.ID == finishID {
			continue
		}
		others++
		name := entry.Tool.Name
		if rule, ok := controlToolRules[models.ControlToolName(name)]; ok {
			// A reaction or a progress note changes nothing the answer
			// depends on; any other control call is work to wait for.
			if rule.Phase != PhaseInline || rule.Waits || name == string(models.ControlToolFinish) {
				return name + " is still work to wait for.", false
			}
		} else if entry.Tool.SideEffect != models.ToolSideEffectWrite {
			return name + " returned something to read.", false
		}
		result := entry.Tool.Result
		switch {
		case !entry.State.Terminal():
			return name + " has not finished.", false
		case entry.State != models.ToolEntryCompleted || result == nil || result.IsError || result.Status != models.ToolResultSucceeded:
			return name + " did not succeed.", false
		case reportsFailure(result):
			return name + " reports that it did not succeed.", false
		}
	}
	return "", others > 0
}

// reportsFailure reports whether a succeeded result says in its output that
// what it did failed, such as act stopping at a step: {"output":
// {"success": false}}.
func reportsFailure(result *models.ToolResult) bool {
	for _, part := range result.Content {
		if part.Type != models.ContentPartJSON {
			continue
		}
		var value struct {
			Output  map[string]json.RawMessage `json:"output"`
			Success *bool                      `json:"success"`
		}
		if json.Unmarshal(part.Value, &value) != nil {
			continue
		}
		if value.Success != nil && !*value.Success {
			return true
		}
		if raw, ok := value.Output["success"]; ok && strings.TrimSpace(string(raw)) == "false" {
			return true
		}
	}
	return false
}

// IsFinishCall reports whether calls include finish.
func IsFinishCall(calls []models.ModelToolCall) bool {
	for _, call := range calls {
		if call.Name == string(models.ControlToolFinish) {
			return true
		}
	}
	return false
}
