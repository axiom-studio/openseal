package remoteloop

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/axiom-studio/openseal/pkg/capability"
	"github.com/axiom-studio/openseal/pkg/computer/bridge"
	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/action"
	"github.com/axiom-studio/openseal/pkg/runtime/control"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep"
	"github.com/axiom-studio/openseal/pkg/workspace"
)

// Frame is what a remote needs to run a Run's steps: the step's prepared
// model request (no entries), the session path it renders, the tools it
// may run itself and what it may run without asking. The host builds it
// with modelstep.Producer.Frame.
type Frame struct {
	RunID   string       `json:"runId"`
	LeaseID string       `json:"leaseId"`
	Scope   models.Scope `json:"scope"`
	AgentID string       `json:"agentId"`
	// ConversationID is the chat the Run answers in: a remote keeps the
	// frame as the chat's Template.
	ConversationID string `json:"conversationId,omitempty"`
	// DefinitionID and DefinitionVersion are the binding's, as the host's
	// request carries them.
	DefinitionID      string `json:"definitionId"`
	DefinitionVersion string `json:"definitionVersion"`
	// StepID and FirstStep are the host step the first remote step fills;
	// remote step i becomes step FirstStep+i (StepIDAt).
	StepID    string                  `json:"stepId"`
	FirstStep int64                   `json:"firstStep"`
	Request   models.ModelStepRequest `json:"request"`
	Path      Path                    `json:"path"`
	// HistoryFromMessageID and HistoryMessages are the binding's history
	// window (agentrun.PromptContribution); Path is already narrowed to it.
	HistoryFromMessageID string `json:"historyFromMessageId,omitempty"`
	HistoryMessages      int    `json:"historyMessages,omitempty"`
	// FullSteps is the binding's agentrun.PromptContribution.FullSteps:
	// how many newest model steps the requests keep whole.
	FullSteps int `json:"fullSteps,omitempty"`
	// ActionCalls are the host's calls whose pictures Path shows.
	ActionCalls []*models.ActionCall `json:"actionCalls,omitempty"`
	// Actions are the tools of the remote's Skill: the ones marked Here
	// it runs itself, the others it hands back for the host to run. A step
	// calling a tool it does not run is the host's: the remote hands the
	// Run back before running anything of it.
	Actions []ToolAction `json:"actions"`
	// Self names the remote among the host's machines; a call naming
	// another one is the host's.
	Self Self `json:"self"`
	// Folders are the folders the person allowed on the remote when the
	// host offered the lease: its file and command actions run inside
	// them, checked as a bridge call's are. A change to them ends the
	// lease.
	Folders []bridge.Folder `json:"folders,omitempty"`
	// ApprovalMode is the mode of the conversation the Run acts for, and
	// ReviewChanges says the remote's own setting asks before every change.
	// The remote runs only what the host's policy would run without asking
	// (RunsWithoutAsking) and hands the rest back before running it.
	ApprovalMode  models.ConversationApprovalMode `json:"approvalMode,omitempty"`
	ReviewChanges bool                            `json:"reviewChanges,omitempty"`
	// Trigger is the message the Run answers, as it was when the host
	// offered the lease.
	Trigger Trigger `json:"trigger,omitempty"`
	// ImageInput reports whether the model takes pictures.
	ImageInput bool `json:"imageInput"`
}

// Offer is a lease on a Run's steps as the host hands it to the remote
// (bridge.OpLoop): the frame and the Run's first model grant come with it,
// so the remote's first model call needs no round trip to the host. The
// grant is the host's resolved gateway credential (llm.Credential); the
// remote asks for a fresh one (bridge.PathLoopGrant) before it runs out.
type Offer struct {
	RunID   string          `json:"runId"`
	LeaseID string          `json:"leaseId"`
	Frame   Frame           `json:"frame"`
	Grant   json.RawMessage `json:"grant"`
	// Next is the remote's next command in the frame's chat, held for it
	// (Reservation); nil when the host holds none.
	Next *Reservation `json:"next,omitempty"`
}

// Validate checks an offer before a remote takes it.
func (o *Offer) Validate() error {
	switch {
	case o == nil || strings.TrimSpace(o.RunID) == "" || strings.TrimSpace(o.LeaseID) == "":
		return errors.New("remote loop offer needs a run and a lease")
	case o.Frame.RunID != o.RunID || o.Frame.LeaseID != o.LeaseID:
		return errors.New("remote loop offer's frame is for another lease")
	case len(o.Grant) == 0 || string(o.Grant) == "null":
		return errors.New("remote loop offer has no model grant")
	}
	return o.Frame.Validate()
}

// Trigger is the message a Run answers. Provisional says its words were
// posted before the speaker finished (a call turn sent on a stable
// partial): what they want may still change, so the remote holds whatever
// can't be taken back until the turn is confirmed or later words arrive.
type Trigger struct {
	MessageID   string `json:"messageId,omitempty"`
	Provisional bool   `json:"provisional,omitempty"`
}

// ToolAction is a tool of the frame and the governed action behind it.
type ToolAction struct {
	Tool   string                 `json:"tool"`
	Action capability.ModelAction `json:"action"`
	// Here says the remote runs the action itself.
	Here bool `json:"here,omitempty"`
}

// Self is how a call names the machine it runs on: Argument is the action
// argument that names it, Names are the values that mean this remote. A
// call that leaves the argument empty runs where the Run came from: here.
type Self struct {
	Argument string   `json:"argument,omitempty"`
	Names    []string `json:"names,omitempty"`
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

// Action is the governed action behind tool, nil when tool is not one of
// the frame's.
func (f *Frame) Action(tool string) *capability.ModelAction {
	if a := f.toolAction(tool); a != nil {
		return &a.Action
	}
	return nil
}

func (f *Frame) toolAction(tool string) *ToolAction {
	for i := range f.Actions {
		if f.Actions[i].Tool == tool {
			return &f.Actions[i]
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
	case f.FirstStep < 1 || strings.TrimSpace(f.StepID) == "":
		return errors.New("remote loop frame needs its first step")
	}
	for _, a := range f.Actions {
		if a.Here {
			return nil
		}
	}
	return errors.New("remote loop frame has no tools the remote runs")
}

// StepIDAt is the id of the host step at sequence that a remote's step
// fills: the frame's step, then one derived from the Run and the sequence,
// so a retried upload names the same row.
func (f *Frame) StepIDAt(sequence int64) string {
	if sequence == f.FirstStep {
		return f.StepID
	}
	return models.RemoteStepID(f.RunID, sequence)
}

// RunsHere reports whether the remote runs call itself: a tool of the
// frame, with a JSON object for input, aimed at this remote and allowed
// without asking. Anything else is the host's. A call whose input its
// action refuses (such as a missing _reviewSummary) is the remote's too:
// it answers with the refusal, as the host would, without running it.
func (f *Frame) RunsHere(call models.ModelToolCall) bool {
	tool := f.toolAction(call.Name)
	if tool == nil || !tool.Here || call.ArgumentsError != "" || len(call.Arguments) > models.MaxToolArgumentsBytes {
		return false
	}
	arguments, ok := callArguments(tool.Action, call)
	return ok && f.aimedHere(arguments) && f.RunsWithoutAsking(tool.Action)
}

// callArguments are call's action arguments, or its input object as the
// model wrote it when the action refuses that input; ok is false when the
// input is not a JSON object at all.
func callArguments(action capability.ModelAction, call models.ModelToolCall) (map[string]interface{}, bool) {
	if input, err := modelstep.ParseGovernedToolInput(action, call.Arguments, nil); err == nil {
		return input.Arguments, true
	}
	var object map[string]interface{}
	if err := json.Unmarshal(call.Arguments, &object); err != nil || object == nil {
		return nil, false
	}
	return object, true
}

// RunsWithoutAsking is the host policy's verdict on action for this Run
// (action.AllowsWithoutReview): reads always; a change only in an approval
// mode that allows it, and never while the remote asks before every change.
func (f *Frame) RunsWithoutAsking(a capability.ModelAction) bool {
	mode := f.ApprovalMode
	if f.ReviewChanges {
		// No mode: only reads run without asking.
		mode = ""
	}
	return action.AllowsWithoutReview(mode, "", a.Risk, a.SideEffect)
}

// aimedHere reports whether arguments leave the machine to the Run or name
// this remote.
func (f *Frame) aimedHere(arguments map[string]interface{}) bool {
	if f.Self.Argument == "" {
		return true
	}
	named, _ := arguments[f.Self.Argument].(string)
	named = strings.TrimSpace(named)
	if named == "" {
		return true
	}
	for _, name := range f.Self.Names {
		if strings.EqualFold(named, strings.TrimSpace(name)) {
			return true
		}
	}
	return false
}

// Recordable reports whether the host can store call as an open call of a
// handed-back step without the Run's binding: a tool of the frame or a
// kernel (control) tool. Any other step is handed back unstored.
func (f *Frame) Recordable(call models.ModelToolCall) bool {
	return f.Action(call.Name) != nil || control.IsControlTool(call.Name)
}

// Step is one step a remote ran: the model's output and the results of its
// calls.
type Step struct {
	// Index is 0 for the frame's step, then 1, 2, ...
	Index     int                   `json:"index"`
	Assistant models.AssistantEntry `json:"assistant"`
	// Results are the step's calls' outcomes, one per call in call order.
	// A step with Handback set ran none: the host runs them all.
	Results  []CallResult `json:"results,omitempty"`
	Handback bool         `json:"handback,omitempty"`
	// Steering are the Run's messages the remote read before the step's
	// model call (Messages), in the Run's order. The host keeps them as
	// the user entries before the step, built from its own copy of each.
	Steering []models.AgentRunIntervention `json:"steering,omitempty"`
	// Screen is the remote's screen as its steps began, on the first step
	// only (Frame.StartScreen). The host keeps it as the observation entry
	// before the step's steering and the step, where its model call saw it:
	// right after the request.
	Screen *Screen `json:"screen,omitempty"`
	// Done says a call of the step set done (workspace.DoneArgument) and
	// every call succeeded (control.FinishBlocker): the step completed the
	// request and ends the Run with no answer and no further model call,
	// as a silent finish does. A step with a finish call leaves done to it.
	Done bool `json:"done,omitempty"`
}

// Messages are the messages of a Run its remote has not read yet
// (bridge.OpLoopMessages), the Run's pending interventions in order. The
// host sends them when a message arrives while the remote runs the Run's
// steps; the remote may get one again and reads each once, by id.
type Messages struct {
	RunID    string                        `json:"runId"`
	LeaseID  string                        `json:"leaseId"`
	Messages []models.AgentRunIntervention `json:"messages"`
}

// NotRunError is a call the remote's own policy did not run (Calls.Run):
// the step records it as not run and the model is told Reason.
type NotRunError struct{ Reason string }

func (e *NotRunError) Error() string { return e.Reason }

// CallResult is one call's outcome as the computer's bridge reports it.
type CallResult struct {
	ToolCallID string                 `json:"toolCallId"`
	Output     map[string]interface{} `json:"output,omitempty"`
	// Error is the call's failure, worded for the model; "" when it ran.
	Error string `json:"error,omitempty"`
	// NotRun says the call never ran (the steps stopped before it) or may
	// have run without its result being kept; Error says which.
	NotRun bool `json:"notRun,omitempty"`
	// Open is the step's finish call (control.ControlToolFinish) left for
	// the host to settle: the remote ran the step's other calls, they all
	// succeeded (control.FinishBlocker), and the step ends the Run's
	// steps. The host settles it, which ends the Run with the step's text.
	Open bool `json:"open,omitempty"`
}

// Final reports whether the step ends the Run: no tool calls.
func (s *Step) Final() bool { return len(s.Assistant.ToolCalls) == 0 }

// Finishes reports whether the step ran its calls and leaves its finish
// call open for the host: the step ends the Run (CallResult.Open).
func (s *Step) Finishes() bool {
	for _, result := range s.Results {
		if result.Open {
			return true
		}
	}
	return false
}

// Last reports whether no step may follow s: it ends the Run (Final,
// Finishes, Done) or is the host's (Handback).
func (s *Step) Last() bool { return s.Final() || s.Finishes() || s.Done || s.Handback }

// marksDone reports whether a call of step set done
// (workspace.DoneArgument).
func marksDone(step *Step) bool {
	for _, call := range step.Assistant.ToolCalls {
		var args map[string]json.RawMessage
		if json.Unmarshal(call.Arguments, &args) == nil && strings.TrimSpace(string(args[workspace.DoneArgument])) == "true" {
			return true
		}
	}
	return false
}

// finishCall is the index of step's one finish call, -1 when it has none
// and -2 when it has more than one (the host refuses all but one).
func finishCall(step *Step) int {
	found := -1
	for i, call := range step.Assistant.ToolCalls {
		if call.Name != string(models.ControlToolFinish) {
			continue
		}
		if found >= 0 {
			return -2
		}
		found = i
	}
	return found
}

// Acted reports whether the step acted on the remote: it ran at least one
// of its calls there (with a result or a failure the call reported).
func (s *Step) Acted() bool {
	if s.Handback {
		return false
	}
	for _, result := range s.Results {
		if !result.NotRun {
			return true
		}
	}
	return false
}

// Complete reports whether every call of the step has its outcome, or the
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

// Not-run outcomes, worded for the model.
const (
	notRunStopped     = "This call did not run: the steps on the computer stopped before it."
	notRunInterrupted = "This call was interrupted on the computer and may already have taken effect. Check before retrying."
)

// EndReason is why a remote stopped running a Run's steps.
type EndReason string

const (
	// EndFinished: the last step had no tool calls; the host delivers it.
	EndFinished EndReason = "finished"
	// EndHandback: a call is the host's.
	EndHandback EndReason = "handback"
	// EndStopped: the person stopped it on the computer.
	EndStopped EndReason = "stopped"
	// EndFailed: the remote could not go on (model or local failure).
	EndFailed EndReason = "failed"
	// EndTakenBack: the host took the Run back (a new message woke it).
	EndTakenBack EndReason = "taken_back"
	// EndHostStep is how the host keeps a hand-back that came without a
	// handed-back step (Batch.Ended): the remote could not send its step
	// (a tool only the Run's binding knows), so the host makes that step
	// itself. A remote never sends it.
	EndHostStep EndReason = "host_step"
)

func (r EndReason) Valid() bool {
	return r == EndFinished || r == EndHandback || r == EndStopped || r == EndFailed || r == EndTakenBack
}

// OffersAgain reports whether a Run whose lease ended for r offers its
// next step to the remote again: the remote ended its steps in good order
// (finished, handed back a step for the host to run its calls) or the host
// took one step back. A Run that goes on (a new message, the host ran the
// handed-back calls) runs its steps where it was sent from. Any other end
// (stopped, failed, a step only the host can make, a remote that went
// quiet or could not take it) keeps the rest on the host; offering a step
// the remote cannot make would repeat its model call without end.
func (r EndReason) OffersAgain() bool {
	return r == EndFinished || r == EndHandback || r == EndTakenBack
}

// Ended is why the batch's remote stopped, as the host keeps it: a
// hand-back whose last step is not a handed-back one is EndHostStep. The
// last step always travels with the end.
func (b Batch) Ended() EndReason {
	if b.End != EndHandback {
		return b.End
	}
	if n := len(b.Steps); n > 0 && b.Steps[n-1].Handback {
		return EndHandback
	}
	return EndHostStep
}

// Batch is what a remote records at once: new steps and, last, its end.
type Batch struct {
	RunID   string    `json:"runId"`
	LeaseID string    `json:"leaseId"`
	Steps   []Step    `json:"steps,omitempty"`
	End     EndReason `json:"end,omitempty"`
}

// CheckSteps checks recorded steps against the frame before a host keeps
// them, never trusting a tool name it did not offer: steps follow each
// other and stop at a final or handed-back step; a step's calls have unique
// ids; a step that ran its calls has one outcome per call, in call order,
// and only calls the remote runs itself (RunsHere) ran; a handed-back step
// ran nothing and calls only what the host can store as open calls; each
// message a step read has an id and is read once.
func CheckSteps(frame *Frame, steps []Step) error {
	read := map[string]bool{}
	for i, step := range steps {
		if step.Index < 0 || i > 0 && step.Index != steps[i-1].Index+1 {
			return fmt.Errorf("step %d does not follow the step before it", step.Index)
		}
		if i > 0 && steps[i-1].Last() {
			return fmt.Errorf("step %d follows the remote's last step", step.Index)
		}
		if step.Assistant.Limits != nil {
			return fmt.Errorf("step %d sets kernel-filled limits", step.Index)
		}
		for _, message := range step.Steering {
			if strings.TrimSpace(message.ID) == "" || read[message.ID] {
				return fmt.Errorf("step %d read a message without an id or again", step.Index)
			}
			read[message.ID] = true
		}
		seen := make(map[string]bool, len(step.Assistant.ToolCalls))
		for _, call := range step.Assistant.ToolCalls {
			if strings.TrimSpace(call.ID) == "" || seen[call.ID] {
				return fmt.Errorf("step %d has a missing or repeated tool call id", step.Index)
			}
			seen[call.ID] = true
		}
		if err := checkScreen(frame, &step); err != nil {
			return err
		}
		if err := checkCalls(frame, &step); err != nil {
			return err
		}
	}
	return nil
}

func checkCalls(frame *Frame, step *Step) error {
	if step.Done && (step.Handback || step.Final() || finishCall(step) != -1 || !marksDone(step)) {
		return fmt.Errorf("step %d says it is done without a call that set done, or beside a finish", step.Index)
	}
	if step.Handback {
		if len(step.Results) > 0 {
			return fmt.Errorf("step %d was handed back with results", step.Index)
		}
		for _, call := range step.Assistant.ToolCalls {
			if !frame.Recordable(call) {
				return fmt.Errorf("step %d calls %q, which the host cannot keep for later", step.Index, call.Name)
			}
		}
		return nil
	}
	if len(step.Results) != len(step.Assistant.ToolCalls) {
		return fmt.Errorf("step %d has %d outcomes for %d calls", step.Index, len(step.Results), len(step.Assistant.ToolCalls))
	}
	finish := finishCall(step)
	for i, result := range step.Results {
		call := step.Assistant.ToolCalls[i]
		if result.ToolCallID != call.ID {
			return fmt.Errorf("step %d result %d is not for call %s", step.Index, i, call.ID)
		}
		if i == finish && frame.Recordable(call) {
			// The remote ran the other calls and either leaves finish
			// open (the host settles it) or says why the Run went on.
			if result.Open == result.NotRun || result.Output != nil || result.Open && result.Error != "" || result.NotRun && result.Error == "" {
				return fmt.Errorf("step %d has no outcome for its finish call", step.Index)
			}
			continue
		}
		if result.Open {
			return fmt.Errorf("step %d leaves call %s open, which only finish may be", step.Index, call.ID)
		}
		if !frame.RunsHere(call) {
			return fmt.Errorf("step %d ran %q, which the remote may not run", step.Index, call.Name)
		}
		if result.NotRun && (result.Error == "" || result.Output != nil) {
			return fmt.Errorf("step %d says call %s did not run without saying why", step.Index, call.ID)
		}
		if !result.NotRun && result.Error == "" && result.Output == nil {
			return fmt.Errorf("step %d has no outcome for call %s", step.Index, call.ID)
		}
	}
	return nil
}
