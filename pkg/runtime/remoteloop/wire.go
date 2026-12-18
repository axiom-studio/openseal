package remoteloop

import (
	"errors"
	"fmt"
	"strings"

	"github.com/axiom-studio/openseal/pkg/capability"
	"github.com/axiom-studio/openseal/pkg/models"
)

// Frame is what a remote needs to run a Run's steps: the step's prepared
// model request (no entries), the session path it renders, and the tools it
// may run itself. The host builds it with modelstep.Producer.Frame.
type Frame struct {
	RunID   string       `json:"runId"`
	LeaseID string       `json:"leaseId"`
	Scope   models.Scope `json:"scope"`
	AgentID string       `json:"agentId"`
	// DefinitionID and DefinitionVersion are the binding's, as the host's
	// request carries them.
	DefinitionID      string `json:"definitionId"`
	DefinitionVersion string `json:"definitionVersion"`
	// FirstStep is the sequence of the host step the first remote step
	// becomes; remote step i becomes FirstStep+i.
	FirstStep int64                   `json:"firstStep"`
	Request   models.ModelStepRequest `json:"request"`
	Path      Path                    `json:"path"`
	// HistoryFromMessageID and HistoryMessages are the binding's history
	// window (agentrun.PromptContribution); Path is already narrowed to it.
	HistoryFromMessageID string `json:"historyFromMessageId,omitempty"`
	HistoryMessages      int    `json:"historyMessages,omitempty"`
	// ActionCalls are the host's calls whose pictures Path shows.
	ActionCalls []*models.ActionCall `json:"actionCalls,omitempty"`
	// Actions are the tools the remote runs itself. A call of any other tool
	// is the host's: the remote records the step and hands the Run back.
	Actions []ToolAction `json:"actions"`
	// ImageInput reports whether the model takes pictures.
	ImageInput bool `json:"imageInput"`
	// MaxSteps bounds the steps the remote runs before it hands back.
	MaxSteps int `json:"maxSteps"`
}

// ToolAction is a tool of the frame and the governed action behind it.
type ToolAction struct {
	Tool   string                 `json:"tool"`
	Action capability.ModelAction `json:"action"`
}

// Path is models.AgentSessionPath on the wire.
type Path struct {
	Session    *models.AgentSession   `json:"session"`
	Chain      []*models.AgentSession `json:"chain"`
	Compaction *models.SessionEntry   `json:"compaction,omitempty"`
	Entries    []*models.SessionEntry `json:"entries"`
	Tokens     int64                  `json:"tokens"`
}

// PathOf is path on the wire.
func PathOf(path *models.AgentSessionPath) Path {
	if path == nil {
		return Path{}
	}
	return Path{Session: path.Session, Chain: path.Chain, Compaction: path.Compaction, Entries: path.Entries, Tokens: path.Tokens}
}

// SessionPath is the path the wire form holds.
func (p Path) SessionPath() *models.AgentSessionPath {
	return &models.AgentSessionPath{Session: p.Session, Chain: p.Chain, Compaction: p.Compaction, Entries: p.Entries, Tokens: p.Tokens}
}

// Action is the governed action behind tool, nil when the remote may not run
// it.
func (f *Frame) Action(tool string) *capability.ModelAction {
	for i := range f.Actions {
		if f.Actions[i].Tool == tool {
			return &f.Actions[i].Action
		}
	}
	return nil
}

// Validate checks a frame before a remote runs it.
func (f *Frame) Validate() error {
	switch {
	case f == nil:
		return errors.New("remote loop frame is missing")
	case strings.TrimSpace(f.RunID) == "" || strings.TrimSpace(f.LeaseID) == "":
		return errors.New("remote loop frame needs a run and a lease")
	case f.Path.Session == nil || len(f.Path.Chain) == 0:
		return errors.New("remote loop frame needs the session path")
	case f.FirstStep < 1:
		return errors.New("remote loop frame needs its first step")
	case len(f.Actions) == 0:
		return errors.New("remote loop frame has no tools the remote runs")
	}
	return nil
}

// Step is one step a remote ran: the model's output and the results of the
// calls it ran itself.
type Step struct {
	// Index is 0 for the frame's step, then 1, 2, ...
	Index     int                   `json:"index"`
	Assistant models.AssistantEntry `json:"assistant"`
	// Results are the calls the remote ran, in the order of the model's
	// calls. A step with Handback set ran none: the host runs them all.
	Results  []CallResult `json:"results,omitempty"`
	Handback bool         `json:"handback,omitempty"`
}

// CallResult is one call's outcome as the computer's bridge reports it.
type CallResult struct {
	ToolCallID string                 `json:"toolCallId"`
	Output     map[string]interface{} `json:"output,omitempty"`
	// Error is the call's failure, worded for the model; "" when it ran.
	Error string `json:"error,omitempty"`
}

// Final reports whether the step ends the Run: no tool calls.
func (s *Step) Final() bool { return len(s.Assistant.ToolCalls) == 0 }

// Complete reports whether every call of the step has its result, or the
// step was handed back.
func (s *Step) Complete() bool {
	return s.Handback || len(s.Results) == len(s.Assistant.ToolCalls)
}

// Result is the result of tool call id, nil when the remote did not run it.
func (s *Step) Result(id string) *CallResult {
	for i := range s.Results {
		if s.Results[i].ToolCallID == id {
			return &s.Results[i]
		}
	}
	return nil
}

// EndReason is why a remote stopped running a Run's steps.
type EndReason string

const (
	// EndFinished: the last step had no tool calls; the host delivers it.
	EndFinished EndReason = "finished"
	// EndHandback: a call is the host's, or the step limit was reached.
	EndHandback EndReason = "handback"
	// EndStopped: the person stopped it on the computer.
	EndStopped EndReason = "stopped"
	// EndFailed: the remote could not go on (model or local failure).
	EndFailed EndReason = "failed"
)

func (r EndReason) Valid() bool {
	return r == EndFinished || r == EndHandback || r == EndStopped || r == EndFailed
}

// Batch is what a remote records at once: new steps and, last, its end.
type Batch struct {
	RunID   string    `json:"runId"`
	LeaseID string    `json:"leaseId"`
	Steps   []Step    `json:"steps,omitempty"`
	End     EndReason `json:"end,omitempty"`
}

// CheckSteps checks recorded steps against the frame's tools before a host
// keeps them: each step's calls have unique ids, results only for calls of
// tools the frame lets the remote run, in call order, and nothing after a
// handed-back or final step. It never trusts a tool name it did not offer.
func CheckSteps(frame *Frame, steps []Step) error {
	for _, step := range steps {
		if step.Index < 0 {
			return fmt.Errorf("step %d has a negative index", step.Index)
		}
		if step.Assistant.Limits != nil {
			return fmt.Errorf("step %d sets kernel-filled limits", step.Index)
		}
		seen := make(map[string]bool, len(step.Assistant.ToolCalls))
		for _, call := range step.Assistant.ToolCalls {
			if strings.TrimSpace(call.ID) == "" || seen[call.ID] {
				return fmt.Errorf("step %d has a missing or repeated tool call id", step.Index)
			}
			seen[call.ID] = true
		}
		if step.Handback && len(step.Results) > 0 {
			return fmt.Errorf("step %d was handed back with results", step.Index)
		}
		if len(step.Results) > len(step.Assistant.ToolCalls) {
			return fmt.Errorf("step %d has more results than calls", step.Index)
		}
		for i, result := range step.Results {
			call := step.Assistant.ToolCalls[i]
			if result.ToolCallID != call.ID {
				return fmt.Errorf("step %d result %d is not for call %s", step.Index, i, call.ID)
			}
			if frame.Action(call.Name) == nil {
				return fmt.Errorf("step %d ran %q, which the remote may not run", step.Index, call.Name)
			}
		}
	}
	return nil
}
