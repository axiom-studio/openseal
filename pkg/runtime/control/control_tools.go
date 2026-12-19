package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"time"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/activity"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
	"github.com/axiom-studio/openseal/pkg/runtime/collaboration"
	"github.com/axiom-studio/openseal/pkg/runtime/conversation"
	"github.com/axiom-studio/openseal/pkg/runtime/conversationrun"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep"
)

// Kernel control tools (section 04 §3). The model calls them like any other
// tool; the kernel executes them inline, under the claim, inside the runloop.Loop.
// This file owns the tool names, the advertised order, the phase rules and the
// dispatcher. Each tool's schema, settle and resume live in its own file;
// BuiltinTools lists them.

// controlToolOrder is the stable advertised order (SPEC §5.1, prompt cache):
// the final tool of the Run's mode first, then progress, interaction, task
// start and child work. Capability search/load and host tools follow in the
// harness group; they are not control tools.
var controlToolOrder = []models.ControlToolName{
	models.ControlToolRequestDecision, models.ControlToolFinish,
	models.ControlToolReportProgress,
	models.ControlToolWait, models.ControlToolAskUser, models.ControlToolReact,
	models.ControlToolStartTask,
	models.ControlToolStartSubagents, models.ControlToolWaitSubagents, models.ControlToolReadSubagent,
	models.ControlToolMessageSubagent, models.ControlToolStopSubagents,
	models.ControlToolRunOperation, models.ControlToolDelegate, models.ControlToolDelegateReply,
	models.ControlToolRunbookFork, models.ControlToolRunbookDelegate,
}

type Phase string

const (
	// PhaseInline calls run in the step's normal tool phase.
	PhaseInline Phase = "inline"
	// PhaseSettle calls run after the step row is finished and
	// applied (DI-2). At most one per assistant entry.
	PhaseSettle Phase = "settle"
)

// controlToolRule is the static, authority-independent part of a control
// tool: its phase and whether it must be the only call of its assistant entry.
// A Surfaced tool is never in a step's tool list: an entry makes it callable
// (the subagent follow-ups surface with start_subagents' result). Step names
// a call in the person's activity trail; Quiet tools have no line there
// because they are public on their own (a progress note, the final answer)
// or are a runbook's own nodes rather than the model's work. A Silent tool
// says nothing to the person and does not end the turn, so the text a step
// writes beside it may be a spoken update (agentrun.SpokenUpdates); any
// other control tool speaks for itself or ends the step. A Waits tool only
// waits for or looks at work already under way: a step of nothing else has
// news only when the person just said something to answer.
type controlToolRule struct {
	Phase    Phase
	Alone    bool
	Surfaced bool
	Step     string
	Quiet    bool
	Silent   bool
	Waits    bool
}

var controlToolRules = map[models.ControlToolName]controlToolRule{
	models.ControlToolRequestDecision: {Phase: PhaseSettle, Alone: true, Quiet: true},
	// finish settles after the step's other calls ended, so it can see
	// whether they all succeeded; it has no line of its own: those calls
	// are what the person sees.
	models.ControlToolFinish:          {Phase: PhaseSettle, Quiet: true},
	models.ControlToolReportProgress:  {Phase: PhaseInline, Quiet: true},
	models.ControlToolWait:            {Phase: PhaseSettle, Step: "Waiting", Silent: true, Waits: true},
	models.ControlToolAskUser:         {Phase: PhaseSettle, Step: "Asking you a question"},
	models.ControlToolReact:           {Phase: PhaseInline, Step: "Reacting to your message"},
	models.ControlToolStartTask:       {Phase: PhaseSettle, Alone: true, Step: "Starting a background task"}, // A4
	models.ControlToolStartSubagents:  {Phase: PhaseSettle, Step: "Starting helpers", Silent: true},
	models.ControlToolWaitSubagents:   {Phase: PhaseSettle, Surfaced: true, Step: "Waiting for helpers", Silent: true, Waits: true},
	models.ControlToolReadSubagent:    {Phase: PhaseInline, Surfaced: true, Step: "Checking on a helper", Silent: true, Waits: true},
	models.ControlToolMessageSubagent: {Phase: PhaseSettle, Surfaced: true, Step: "Messaging a helper", Silent: true},
	models.ControlToolStopSubagents:   {Phase: PhaseInline, Surfaced: true, Step: "Stopping helpers", Silent: true},
	models.ControlToolRunOperation:    {Phase: PhaseSettle, Step: "Running an operation"},
	models.ControlToolDelegate:        {Phase: PhaseSettle, Step: "Handing work to another agent"},
	models.ControlToolDelegateReply:   {Phase: PhaseSettle, Step: "Replying to the agent that asked"},
	models.ControlToolRunbookFork:     {Phase: PhaseSettle, Alone: true, Quiet: true},
	models.ControlToolRunbookDelegate: {Phase: PhaseSettle, Alone: true, Quiet: true},
}

// ToolStep names a call of control tool name in the person's activity
// trail. shown is false for a quiet tool and for any other tool; step is ""
// for a shown tool without its own line.
func ToolStep(name models.ControlToolName) (step string, shown bool) {
	rule, ok := controlToolRules[name]
	if !ok || rule.Quiet {
		return "", false
	}
	return rule.Step, true
}

// SpeaksForItself reports whether a call of name rules out a spoken update
// beside it: a control tool that is not Silent. Any other tool is work and
// does not.
func SpeaksForItself(name string) bool {
	rule, ok := controlToolRules[models.ControlToolName(name)]
	return ok && !rule.Silent
}

// Waits reports whether name only waits for or looks at work already under
// way (a timed wait, waiting for or reading a subagent).
func Waits(name string) bool {
	return controlToolRules[models.ControlToolName(name)].Waits
}

// IsControlTool reports whether name is a kernel control tool.
func IsControlTool(name string) bool {
	_, ok := controlToolRules[models.ControlToolName(name)]
	return ok
}

// ToolPhase returns the phase of a control tool; ok is false for any
// other tool.
func ToolPhase(name string) (Phase, bool) {
	rule, ok := controlToolRules[models.ControlToolName(name)]
	return rule.Phase, ok
}

func IsFinalTool(name models.ControlToolName) bool {
	return name == models.ControlToolRequestDecision
}

type ToolSpec struct {
	Name        models.ControlToolName
	Description string
	InputSchema map[string]interface{}
	Phase       Phase
}

// ModelStepTool is the spec as a harness tool of a model step.
func (s ToolSpec) ModelStepTool() models.ModelStepTool {
	return models.ModelStepTool{
		Name: string(s.Name), Description: s.Description,
		InputSchema: maps.Clone(s.InputSchema), Group: models.ModelStepToolHarness,
	}
}

const ()

const (
	OriginModel  agentrun.ControlOrigin = "model"
	OriginKernel agentrun.ControlOrigin = "kernel"
)

// NewContext builds the context of one control tool entry of a step.
func NewContext(in agentrun.StepToolsInput, entry *models.SessionEntry) agentrun.ControlContext {
	cc := agentrun.ControlContext{
		Run: in.Run, WorkerID: in.WorkerID, Step: in.Step, Session: in.Session, Path: in.Path,
		Binding: in.Binding, Assistant: in.Assistant, Entry: entry, Origin: controlOriginOf(entry),
	}
	if in.Binding != nil {
		cc.Authority = in.Binding.Authority
	}
	return cc
}

// controlOriginOf: deterministic producers' calls carry a directive; model
// calls never do.
func controlOriginOf(entry *models.SessionEntry) agentrun.ControlOrigin {
	if entry != nil && entry.Tool != nil && len(entry.Tool.Directive) > 0 {
		return OriginKernel
	}
	return OriginModel
}

// EntryMeta is kernel-only metadata stored in ToolEntry.Control. It is
// never rendered and never projected by any API.
type EntryMeta struct {
	Kind              models.ControlToolName `json:"kind"`
	ForkID            string                 `json:"forkId,omitempty"`
	GroupID           string                 `json:"groupId,omitempty"`
	ChildRunIDs       []string               `json:"childRunIds,omitempty"`
	RequestID         string                 `json:"requestId,omitempty"`
	TaskID            string                 `json:"taskId,omitempty"`
	WorkRunID         string                 `json:"workRunId,omitempty"`
	QuestionMessageID string                 `json:"questionMessageId,omitempty"`
	WakeAt            *time.Time             `json:"wakeAt,omitempty"`
	ErrorCode         string                 `json:"errorCode,omitempty"` // e.g. answer_empty
	// Subagents are the subagents this call started or continued; Waited
	// the ones its result reports when it resumes; Reported the child Runs
	// whose end its result carried (no subagent note follows for them).
	Subagents []SubagentRef `json:"subagents,omitempty"`
	Waited    []SubagentRef `json:"waited,omitempty"`
	Reported  []string      `json:"reported,omitempty"`
}

// DecodeControlEntryMeta reads an entry's kernel control metadata (nil when
// the entry has none).
func DecodeControlEntryMeta(entry *models.SessionEntry) (*EntryMeta, error) {
	if entry == nil || entry.Tool == nil || len(entry.Tool.Control) == 0 {
		return nil, nil
	}
	var meta EntryMeta
	if err := json.Unmarshal(entry.Tool.Control, &meta); err != nil {
		return nil, fmt.Errorf("decode control metadata of tool entry %s: %w", entry.ID, err)
	}
	return &meta, nil
}

type OutcomeKind string

const (
	Continue OutcomeKind = "continue" // tool entry terminal; the loop starts the next step
	Parked   OutcomeKind = "parked"   // Park set; the loop parks (or, Committed, only releases the claim)
	Final    OutcomeKind = "final"    // Final set; the loop runs the final path (SPEC §3.3)
	Ended    OutcomeKind = "ended"    // Run terminal in the tool's own transaction (task start, A4)
	Failed   OutcomeKind = "failed"   // Failure set; the loop fails the Run (SPEC §3.5)
)

// Result is the outcome of one control call. There is no consumed
// intervention list: the steering cursor has one owner, consumeSteering
// (SPEC §3.4).
type Result struct {
	Kind    OutcomeKind
	Run     *models.AgentRun     // canonical Run after the operation (nil = unchanged)
	Entry   *models.SessionEntry // the tool entry after the operation
	Park    *agentrun.LoopPark
	Final   *agentrun.FinalAnswer
	Failure *agentrun.LoopFailure
}

func (r Result) validate() error {
	switch r.Kind {
	case Continue:
		if r.Entry == nil || !r.Entry.State.Terminal() {
			return errors.New("control continue result needs a terminal tool entry")
		}
	case Parked:
		if r.Park == nil {
			return errors.New("control parked result needs a park")
		}
		if err := r.Park.Validate(); err != nil {
			return err
		}
	case Final:
		if r.Final == nil {
			return errors.New("control final result needs a final answer")
		}
	case Ended:
		if r.Run == nil || !models.IsTerminalAgentRunStatus(r.Run.Status) {
			return errors.New("control ended result needs the terminal Run")
		}
	case Failed:
		if r.Failure == nil {
			return errors.New("control failed result needs a failure")
		}
		if err := r.Failure.Validate(); err != nil {
			return err
		}
	default:
		return fmt.Errorf("unknown control outcome %q", r.Kind)
	}
	return nil
}

// Resume is the outcome of resuming a parked control entry.
type Resume struct {
	Resolved bool               // false: still waiting
	Park     *agentrun.LoopPark // when !Resolved: the park to re-apply
	Result   Result
}

// Handler implements one control tool. Spec is called only when the
// authority offers the tool; Decode is the strict argument decoder (use
// models.DecodeControlInto); Run is the inline or settle execution, by the
// tool's phase.
type Handler interface {
	Spec(a agentrun.ControlAuthority) ToolSpec
	Decode(raw json.RawMessage) (interface{}, error)
	Run(ctx context.Context, x *Executor, cc agentrun.ControlContext) (Result, error)
}

// controlResumer is implemented by parking tools (awaiting_child /
// awaiting_event entries).
type controlResumer interface {
	Resume(ctx context.Context, x *Executor, cc agentrun.ControlContext) (Resume, error)
}

type Registry map[models.ControlToolName]Handler

// Tool names the handler of one control tool.
type Tool struct {
	name    models.ControlToolName
	handler Handler
}

// NewTool names handler as the tool name.
func NewTool(name models.ControlToolName, handler Handler) Tool {
	return Tool{name: name, handler: handler}
}

// NewRegistry builds the registry of tools. It panics on an unknown
// tool name or a tool listed twice: the lists are fixed in code.
func NewRegistry(tools ...Tool) Registry {
	r := Registry{}
	for _, tool := range tools {
		r.register(tool.name, tool.handler)
	}
	return r
}

// BuiltinTools are the control tools every Run kind shares. Kernel-only
// tools come with the producer that calls them (ProducerTools).
func BuiltinTools() []Tool {
	return []Tool{
		{name: models.ControlToolAskUser, handler: askUserHandler{}},
		{name: models.ControlToolDelegate, handler: delegateHandler{}},
		{name: models.ControlToolDelegateReply, handler: delegateReplyHandler{}},
		{name: models.ControlToolStartSubagents, handler: startSubagentsHandler{}},
		{name: models.ControlToolWaitSubagents, handler: waitSubagentsHandler{}},
		{name: models.ControlToolReadSubagent, handler: readSubagentHandler{}},
		{name: models.ControlToolMessageSubagent, handler: messageSubagentHandler{}},
		{name: models.ControlToolStopSubagents, handler: stopSubagentsHandler{}},
		{name: models.ControlToolReact, handler: reactControlHandler{}},
		{name: models.ControlToolWait, handler: waitControlHandler{}},
		{name: models.ControlToolRunOperation, handler: operationHandler{}},
		{name: models.ControlToolReportProgress, handler: reportProgressHandler{}},
		{name: models.ControlToolRequestDecision, handler: requestDecisionHandler{}},
		{name: models.ControlToolFinish, handler: finishHandler{}},
		{name: models.ControlToolStartTask, handler: startTaskHandler{}},
	}
}

func (r Registry) register(name models.ControlToolName, h Handler) {
	if _, ok := controlToolRules[name]; !ok {
		panic(fmt.Sprintf("register unknown control tool %q", name))
	}
	if h == nil {
		panic(fmt.Sprintf("register nil control handler for %q", name))
	}
	if _, dup := r[name]; dup {
		panic(fmt.Sprintf("control tool %q registered twice", name))
	}
	r[name] = h
}

// Specs lists the offered tools in the stable order. A tool is offered when
// the authority allows it and a handler is registered; surfaced tools are
// left out (an entry declares them).
func (r Registry) Specs(a agentrun.ControlAuthority) []ToolSpec {
	var specs []ToolSpec
	for _, name := range controlToolOrder {
		h, ok := r[name]
		if !ok || controlToolRules[name].Surfaced || !modelstep.ControlToolOffered(name, a) {
			continue
		}
		spec := h.Spec(a)
		spec.Name = name
		spec.Phase = controlToolRules[name].Phase
		specs = append(specs, spec)
	}
	return specs
}

// Executor executes control tool entries. Constructed once per worker
// pool; the coordinators are used by the tool files.
type Executor struct {
	Portfolio     models.PortfolioStore
	Sessions      models.AgentSessionStore
	Activity      *activity.RunActivityService
	Forks         *agentrun.RunForkCoordinator
	Collaboration *collaboration.Service
	Tasks         *conversationrun.ConversationTaskService
	Conversations *conversation.Service
	Reporting     models.ConversationStore // conversationrun.ProjectConversationRunbookStart / runbookSourceMessage
	Now           func() time.Time

	// handlers are the tools x runs; nil runs BuiltinTools. Tests set
	// their own (UseTools).
	handlers Registry
}

func (x *Executor) registry() Registry {
	if x.handlers != nil {
		return x.handlers
	}
	return NewRegistry(BuiltinTools()...)
}

// ProducerTools is a deterministic StepProducer that brings the handlers of
// the kernel-origin control calls it makes, such as a runbook's fork and
// delegate nodes. Only Runs that producer drives can run those tools.
type ProducerTools interface {
	ControlTools() []Tool
}

// handler is the handler of name under cc: the executor's own tool, else
// one the claim's producer brings.
func (x *Executor) handler(cc agentrun.ControlContext, name models.ControlToolName) (Handler, bool) {
	if h, ok := x.registry()[name]; ok {
		return h, true
	}
	if cc.Binding == nil {
		return nil, false
	}
	producer, ok := cc.Binding.Producer.(ProducerTools)
	if !ok {
		return nil, false
	}
	for _, tool := range producer.ControlTools() {
		if tool.name == name {
			return tool.handler, true
		}
	}
	return nil, false
}

// UseTools makes x run tools when it was built without its own.
func (x *Executor) UseTools(tools Registry) {
	if x.handlers == nil {
		x.handlers = tools
	}
}

func (x *Executor) now() time.Time {
	if x.Now != nil {
		return x.Now().UTC()
	}
	return time.Now().UTC()
}

// ErrControlEntryState is returned when the dispatcher is asked to run a
// control entry that is not in a state its phase can act on (a loop bug, not
// a model error).
var ErrControlEntryState = errors.New("control tool entry is not in a runnable state")

// Inline executes an inline-phase control call (react, turn_report_progress).
func (x *Executor) Inline(ctx context.Context, cc agentrun.ControlContext) (Result, error) {
	return x.dispatch(ctx, cc, PhaseInline)
}

// Settle executes the step's single settle-phase control call, after
// FinishTurn + applyStep. It is called again after a crash for an entry still
// pending or running (all settles are idempotent by stable keys, §3.4).
//
// cc.Step must be the step that produced the entry (entry.StepID), finished
// and applied. When ResumeOpenTools settles an entry left open by an earlier
// step (after a park or a crash after the model call), pass that earlier
// step, not the claim's current running step.
func (x *Executor) Settle(ctx context.Context, cc agentrun.ControlContext) (Result, error) {
	return x.dispatch(ctx, cc, PhaseSettle)
}

func (x *Executor) dispatch(ctx context.Context, cc agentrun.ControlContext, phase Phase) (Result, error) {
	if err := x.checkContext(cc); err != nil {
		return Result{}, err
	}
	name := cc.ToolName()
	rule, known := controlToolRules[name]
	if !known {
		return Result{}, fmt.Errorf("tool %q is not a control tool", name)
	}
	if rule.Phase != phase {
		return Result{}, fmt.Errorf("control tool %s runs in the %s phase, not %s", name, rule.Phase, phase)
	}
	if cc.Entry.State != models.ToolEntryPending && cc.Entry.State != models.ToolEntryRunning {
		return Result{}, fmt.Errorf("%w: %s is %s", ErrControlEntryState, cc.Entry.ID, cc.Entry.State)
	}
	if phase == PhaseSettle {
		if cc.Step == nil || cc.Step.Status != models.AgentTurnStatusCompleted || cc.Step.Sequence > cc.Run.LastAppliedTurn ||
			cc.Step.ID != cc.Entry.StepID {
			return Result{}, fmt.Errorf("%w: settle needs the finished and applied step", ErrControlEntryState)
		}
	}
	h, registered := x.handler(cc, name)
	// Rule 1: a tool the claim does not offer. Kernel-origin calls are
	// preauthorized by their producer.
	if !registered || (cc.Origin != OriginKernel && !modelstep.ControlToolOffered(name, cc.Authority)) {
		return x.refuse(ctx, cc, ErrorResult(models.ToolResultRefused, "tool_not_available",
			"This tool is not available in this conversation.", map[string]interface{}{"tool": string(name)}))
	}
	// Rule 4: strict argument decoding.
	if cc.Entry.Tool.ArgumentsError != "" {
		return x.refuse(ctx, cc, controlArgumentsInvalid(cc.Entry.Tool.ArgumentsError))
	}
	args, err := h.Decode(cc.Entry.Tool.Arguments)
	if err != nil {
		return x.refuse(ctx, cc, controlArgumentsInvalid(err.Error()))
	}
	cc.Arguments = args
	result, err := h.Run(ctx, x, cc)
	if err != nil {
		return Result{}, err
	}
	if err := result.validate(); err != nil {
		return Result{}, fmt.Errorf("control tool %s: %w", name, err)
	}
	return result, nil
}

// Resume turns the awaited outcome of a parked control entry
// (awaiting_child / awaiting_event) into its tool result.
func (x *Executor) Resume(ctx context.Context, cc agentrun.ControlContext) (Resume, error) {
	if err := x.checkContext(cc); err != nil {
		return Resume{}, err
	}
	name := cc.ToolName()
	if !IsControlTool(string(name)) {
		return Resume{}, fmt.Errorf("tool %q is not a control tool", name)
	}
	if cc.Entry.State != models.ToolEntryAwaitingChild && cc.Entry.State != models.ToolEntryAwaitingEvent {
		return Resume{}, fmt.Errorf("%w: resume of %s in state %s", ErrControlEntryState, cc.Entry.ID, cc.Entry.State)
	}
	h, ok := x.handler(cc, name)
	if !ok {
		return Resume{}, fmt.Errorf("control tool %s has no handler", name)
	}
	resumer, ok := h.(controlResumer)
	if !ok {
		return Resume{}, fmt.Errorf("control tool %s does not park", name)
	}
	args, err := h.Decode(cc.Entry.Tool.Arguments)
	if err != nil {
		return Resume{}, fmt.Errorf("decode arguments of parked control entry %s: %w", cc.Entry.ID, err)
	}
	cc.Arguments = args
	resumed, err := resumer.Resume(ctx, x, cc)
	if err != nil {
		return Resume{}, err
	}
	if !resumed.Resolved {
		if resumed.Park == nil {
			return Resume{}, fmt.Errorf("control tool %s: unresolved resume needs a park", name)
		}
		if err := resumed.Park.Validate(); err != nil {
			return Resume{}, fmt.Errorf("control tool %s: %w", name, err)
		}
		return resumed, nil
	}
	if err := resumed.Result.validate(); err != nil {
		return Resume{}, fmt.Errorf("control tool %s: %w", name, err)
	}
	return resumed, nil
}

func (x *Executor) checkContext(cc agentrun.ControlContext) error {
	if x == nil || x.Sessions == nil {
		return errors.New("control executor has no session store")
	}
	if cc.Run == nil || cc.Entry == nil || cc.Entry.Type != models.SessionEntryTool || cc.Entry.Tool == nil {
		return errors.New("control call needs its Run and tool entry")
	}
	if cc.Entry.RunID != cc.Run.ID {
		return fmt.Errorf("control tool entry %s belongs to run %s, not %s", cc.Entry.ID, cc.Entry.RunID, cc.Run.ID)
	}
	// Rule 5: lease errors abort the claim.
	if cc.Run.Status != models.AgentRunStatusRunning || cc.WorkerID == "" || cc.Run.LeaseOwner != cc.WorkerID {
		return models.ErrLeaseLost
	}
	return nil
}

// refuse ends the entry with an is_error result; the loop continues (D5/D6).
func (x *Executor) refuse(ctx context.Context, cc agentrun.ControlContext, result *models.ToolResult) (Result, error) {
	entry, err := x.transitionControlEntry(ctx, cc, models.ToolEntryError, nil, result, nil)
	if err != nil {
		return Result{}, err
	}
	return Result{Kind: Continue, Entry: entry}, nil
}

// complete ends the entry with result and returns a continue outcome.
func (x *Executor) complete(ctx context.Context, cc agentrun.ControlContext, result *models.ToolResult, meta *EntryMeta) (Result, error) {
	to := models.ToolEntryCompleted
	if result != nil && result.IsError {
		to = models.ToolEntryError
	}
	entry, err := x.transitionControlEntry(ctx, cc, to, nil, result, meta)
	if err != nil {
		return Result{}, err
	}
	return Result{Kind: Continue, Entry: entry}, nil
}

// transitionControlEntry moves the call's entry from its current state to
// to, fenced by the Run lease. A stale revision (the stores report it as
// ErrToolEntryStateConflict) is retried once after re-reading the entry,
// while it is still in the state the caller saw.
func (x *Executor) transitionControlEntry(ctx context.Context, cc agentrun.ControlContext, to models.ToolEntryState, wait *models.ToolEntryWait, result *models.ToolResult, meta *EntryMeta) (*models.SessionEntry, error) {
	return x.transitionSurfacing(ctx, cc, to, wait, result, meta, nil)
}

// transitionSurfacing is transitionControlEntry that also makes surfaced
// callable from this entry on (ToolEntry.SurfacedTools).
func (x *Executor) transitionSurfacing(ctx context.Context, cc agentrun.ControlContext, to models.ToolEntryState, wait *models.ToolEntryWait, result *models.ToolResult, meta *EntryMeta, surfaced []models.SurfacedTool) (*models.SessionEntry, error) {
	var kernel *models.ToolEntryKernelPatch
	if len(surfaced) > 0 {
		kernel = &models.ToolEntryKernelPatch{SurfacedTools: models.CloneSurfacedTools(surfaced)}
	}
	if meta != nil {
		stored := *meta // the handler's value is left as it was
		if stored.Kind == "" {
			stored.Kind = cc.ToolName()
		}
		encoded, err := json.Marshal(&stored)
		if err != nil {
			return nil, fmt.Errorf("encode control metadata: %w", err)
		}
		if kernel == nil {
			kernel = &models.ToolEntryKernelPatch{}
		}
		kernel.Control = encoded
	}
	current := cc.Entry
	for attempt := 0; ; attempt++ {
		now := x.now()
		req := models.ToolEntryTransitionRequest{
			Scope: cc.Run.Scope, EntryID: current.ID, RunID: cc.Run.ID, Lease: cc.LeaseGuard(now),
			From: current.State, ExpectedRevision: current.Revision, To: to,
			Wait: wait, Result: result, Kernel: kernel, Now: now,
		}
		if result != nil {
			req.Tokens = modelstep.EstimateEntryTokens(WithToolResult(current, to, result))
		}
		transitioned, err := x.Sessions.TransitionToolEntry(ctx, req)
		if err == nil {
			return transitioned.Entry, nil
		}
		if attempt > 0 || !errors.Is(err, models.ErrToolEntryStateConflict) {
			return nil, err
		}
		reread, getErr := x.Sessions.GetSessionEntry(ctx, cc.Run.Scope, current.ID)
		if getErr != nil {
			return nil, getErr
		}
		if reread.State != current.State {
			return nil, err
		}
		current = reread
	}
}

// WithToolResult is the entry as it will be stored, for the token estimate.
func WithToolResult(entry *models.SessionEntry, to models.ToolEntryState, result *models.ToolResult) *models.SessionEntry {
	clone := *entry
	tool := *entry.Tool
	tool.Result = result
	clone.Tool = &tool
	clone.State = to
	return &clone
}

// ---------------------------------------------------------------------------
// Phase rules applied by the loop before the inline phase (§3.2 rules 2, 3)

const (
	controlOneSettleCallCode = "control_one_settle_call"
	controlFinalNotAloneCode = "final_answer_not_alone"
	controlTaskNotAloneCode  = "task_not_alone"
	ArgumentsInvalidCode     = "tool_arguments_invalid"
)

// CallRefusals applies rules 2 and 3 to the tool calls of one
// assistant entry, in call order. It returns the is_error result for every
// call that must not execute, keyed by tool call id:
//   - a tool that must run alone (final tools, conversation_start_task)
//     together with any other call is refused; the other calls run;
//   - of the remaining settle-phase calls, the first offered one settles and
//     the others are refused. A call to a tool the claim does not offer never
//     takes the settle slot (the dispatcher refuses it with
//     tool_not_available), so it cannot block an offered settle call.
func CallRefusals(calls []models.ModelToolCall, authority agentrun.ControlAuthority) map[string]*models.ToolResult {
	refusals := map[string]*models.ToolResult{}
	for _, call := range calls {
		name := models.ControlToolName(call.Name)
		if len(calls) > 1 && controlToolRules[name].Alone {
			if IsFinalTool(name) {
				refusals[call.ID] = ErrorResult(models.ToolResultRefused, controlFinalNotAloneCode,
					fmt.Sprintf("Call %s alone after your other tools have returned.", name), nil)
			} else {
				refusals[call.ID] = ErrorResult(models.ToolResultRefused, controlTaskNotAloneCode,
					"Call conversation_start_task alone; other work belongs inside the task.", nil)
			}
		}
	}
	for _, index := range controlSettleConflicts(calls, authority) {
		call := calls[index]
		if refusals[call.ID] != nil {
			continue
		}
		refusals[call.ID] = ErrorResult(models.ToolResultRefused, controlOneSettleCallCode,
			fmt.Sprintf("Call %s alone in its own message after this one returns.", call.Name), nil)
	}
	return refusals
}

// controlSettleConflicts returns the indexes of settle-phase calls after the
// first one that may settle. Calls refused by the alone rule and calls to
// tools the authority does not offer do not count.
func controlSettleConflicts(calls []models.ModelToolCall, authority agentrun.ControlAuthority) []int {
	var conflicts []int
	settled := false
	for i, call := range calls {
		name := models.ControlToolName(call.Name)
		rule, ok := controlToolRules[name]
		if !ok || rule.Phase != PhaseSettle || !modelstep.ControlToolOffered(name, authority) {
			continue
		}
		if rule.Alone && len(calls) > 1 {
			continue
		}
		if settled {
			conflicts = append(conflicts, i)
			continue
		}
		settled = true
	}
	return conflicts
}

// controlSettleEntry returns the step's one open settle-phase control entry,
// if any (the loop's SettlePending).
func controlSettleEntry(entries []*models.SessionEntry) *models.SessionEntry {
	for _, entry := range entries {
		if entry == nil || entry.Type != models.SessionEntryTool || entry.Tool == nil || !entry.State.Open() {
			continue
		}
		if phase, ok := ToolPhase(entry.Tool.Name); ok && phase == PhaseSettle {
			return entry
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Arguments and results on the wire (§3.3)

func controlArgumentsInvalid(message string) *models.ToolResult {
	return ErrorResult(models.ToolResultFailed, ArgumentsInvalidCode, message, nil)
}

// ErrorResult is an is_error control result with a stable code and a
// one-sentence message for the model. extra adds fields (never overriding
// status, error or message).
func ErrorResult(status models.ToolResultStatus, code, message string, extra map[string]interface{}) *models.ToolResult {
	if status == models.ToolResultSucceeded || status == "" {
		status = models.ToolResultFailed
	}
	value := map[string]interface{}{}
	for key, v := range extra {
		value[key] = v
	}
	value["status"] = string(status)
	value["error"] = code
	value["message"] = message
	return models.ControlJSONResult(status, value)
}

// maximumControlTextBytes caps each child text inside a control result.
const maximumControlTextBytes = 16 << 10

// truncateControlText caps a child text at 16 KiB on a rune boundary,
// pointing the model at the Run that holds the full text.
func truncateControlText(text, runID string) string {
	if len(text) <= maximumControlTextBytes {
		return text
	}
	suffix := "…[truncated; full result is in run " + runID + "]"
	return models.TruncateUTF8(text, maximumControlTextBytes-len(suffix)) + suffix
}
