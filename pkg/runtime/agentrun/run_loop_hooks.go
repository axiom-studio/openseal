package agentrun

import (
	"context"

	"github.com/axiom-studio/openseal/pkg/models"
)

// The seams the runloop.Loop calls. Each owning section implements one; the loop
// owns only the order in which they run (SPEC §3.1).

// PromptContribution is the kernel-authored system text the owning section
// adds to every model step of a Run.
type PromptContribution struct {
	AgentInstructions []string
	Sections          []models.ModelStepSystemSection
	// HistoryFromMessageID starts the history the model steps read at the
	// session entry of this channel message: earlier entries stay in the
	// session, where compaction, forks and subagents still read them, but
	// are not sent. "" sends the whole path, as does a message the path no
	// longer holds (a compaction already left it behind).
	HistoryFromMessageID string
	// HistoryMessages, when positive, starts the history the model steps
	// read at the n-th newest channel message instead, if that is later:
	// a quick Run reads the last few exchanges, not the whole chat.
	HistoryMessages int
	// FullSteps, when positive, keeps only the newest FullSteps to
	// 2*FullSteps-1 model steps whole in the request: each older step (its
	// reply, tool calls and results) renders as one line of a note. The
	// stored session is unchanged (modelstep.SessionRenderOptions.FullSteps).
	FullSteps int
	// OwnPromptOnly sends only this contribution and the kernel's sections
	// as the system: no Agent persona or Skill instructions from the claim.
	OwnPromptOnly bool
	// ContextSections are the run_context note sections the Run gets
	// (conversation.ContextSection names); nil is all of them.
	ContextSections []string
}

// SteeringPlan is what consumeSteering decided for this step: the
// interventions in the unconsumed prefix, and the channel message sequence
// the conversation catch-up must cover so steering messages are not
// appended twice.
type SteeringPlan struct {
	Prefix                 []models.AgentRunIntervention
	ThroughMessageSequence int64
}

// StepContextAppend is a preparer's contribution to the one context append of
// a step (phase 3).
type StepContextAppend struct {
	Entries []*models.SessionEntry
	// ExpectedChannelWatermark, when set, makes the append a watermark CAS
	// that moves the session's watermark to ChannelWatermark.
	ExpectedChannelWatermark *int64
	ChannelWatermark         int64
	// EarlyFinal ends the Run without a model call.
	EarlyFinal *LoopFinal
}

// StepPreparer runs before each step: run start (prep-5), then conversation
// catch-up (CONV-07a).
type StepPreparer interface {
	BeforeStep(ctx context.Context, in StepInput, steering SteeringPlan) (*StepContextAppend, error)
}

// ModelStepPreparer builds the model request of one step (prep-2).
type ModelStepPreparer interface {
	PrepareModelStep(ctx context.Context, in StepInput) (models.ModelStepRequest, error)
}

// LoopToolExecutor runs the tool entries of a step (disp-1).
type LoopToolExecutor interface {
	// ExecuteStepTools is the inline phase, on the pending entries the loop appended.
	ExecuteStepTools(ctx context.Context, in StepToolsInput) (StepToolsOutcome, error)
	// SettleStep runs after FinishTurn+applyStep: at most one settle-phase call.
	SettleStep(ctx context.Context, in StepToolsInput) (StepToolsOutcome, error)
	// ResumeOpenTools settles open entries of earlier steps (D7/D6/D14).
	ResumeOpenTools(ctx context.Context, in StepToolsInput) (StepToolsOutcome, error)
	// ReplanPark runs after a park CAS failure; nil means do not park.
	ReplanPark(ctx context.Context, in StepToolsInput) (*LoopPark, error)
}

type StepToolsInput struct {
	Run       *models.AgentRun
	Step      *models.AgentTurn
	Session   *models.AgentSession
	Path      *models.AgentSessionPath
	Binding   *TurnRunnerBinding
	WorkerID  string
	Assistant *models.SessionEntry
	Entries   []*models.SessionEntry // this step's tool entries
}

type StepToolsOutcome struct {
	Run             *models.AgentRun // latest Run if the executor changed it
	Final           *FinalAnswer
	Park            *LoopPark
	Failure         *LoopFailure
	BudgetExhausted *BudgetExhaustion
	HostToolCalls   int  // → TurnUsage.NativeOperations
	SettlePending   bool // a settle-phase call is pending; the loop calls SettleStep
}

// BudgetExhaustion is the loop's budget exit (Run paused, budget.exhausted)
// reported by an executor, for example a governed call denied because the
// Run's action budget is used up. It is not a park.
type BudgetExhaustion struct {
	Summary      string
	Dimensions   []string                // exhausted budget dimensions, when known
	Admission    *models.BudgetAdmission // the reservation calculation, when one refused
	ActionCallID string                  // the denied governed call, if any
}

// FinalAnswer is produced only by the control section (PlainTextFinal, or a
// final tool such as request_decision) or by a deterministic producer.
type FinalAnswer struct {
	StepID      string
	ToolEntryID string // the final tool's entry; "" for plain text
	ToolCallID  string // the final tool's call; "" for plain text
	PlainText   bool
	// AfterActions marks the reply of a finish call: its step's actions
	// succeeded and did what was asked, so an empty answer is the silent
	// finish where the authority allows it (SilentAfterActions).
	AfterActions bool
	Answer       string
	Output       map[string]interface{}
	Park         *FinalPark // OTP wait or pending setup
}

// FinalPark parks the Run after (Deliver) or instead of posting the answer.
type FinalPark struct {
	Deliver bool
	Park    LoopPark
}

type FinalDelivery struct {
	Run    *models.AgentRun
	Step   *models.AgentTurn
	Answer FinalAnswer
	Guard  models.ReplyRunGuard
	// Authority is the claim's control authority, the one the answer was
	// checked against.
	Authority ControlAuthority
}

type FinalDeliveryKind string

const (
	FinalDeliveryComplete   FinalDeliveryKind = "complete"
	FinalDeliveryFail       FinalDeliveryKind = "fail"
	FinalDeliveryRetryFinal FinalDeliveryKind = "retry_final"
	FinalDeliveryContinue   FinalDeliveryKind = "continue"
	FinalDeliveryPark       FinalDeliveryKind = "park"
)

type FinalDeliveryResult struct {
	Kind          FinalDeliveryKind
	Output        map[string]interface{}
	RejectionText string
	Failure       *LoopFailure
}

// FinalAnswerHandler posts the final answer (CONV-08 for chats,
// runOutputFinalHandler otherwise). ErrSteeringArrived means continue.
type FinalAnswerHandler interface {
	Deliver(ctx context.Context, d FinalDelivery) (FinalDeliveryResult, error)
}

// StepCompactor compacts the session path at step start (section 08 G3).
type StepCompactor interface {
	Due(in StepInput) bool
	CompactIfNeeded(ctx context.Context, in StepInput) (models.ModelStepUsage, error)
	Compact(ctx context.Context, in StepInput, force bool) (models.ModelStepUsage, error)
}

// ActionHold gates a Run's actions. Await returns nil once they may run;
// an error ends the attempt (a canceled context is the Run being canceled).
type ActionHold interface {
	Await(ctx context.Context) error
}

// ToolCallCheck may refuse a tool entry before it runs (conversation
// CheckToolCall). A non-empty refusal becomes the entry's error result.
type ToolCallCheck func(ctx context.Context, in StepToolsInput, entry *models.SessionEntry) (refusal string, err error)

// AfterToolEntryHook runs after a tool entry became terminal (conversation
// artifact receipts).
type AfterToolEntryHook func(ctx context.Context, in StepToolsInput, entry *models.SessionEntry) error

const (
	FinalOutputSilentKey  = "silent"
	FinalOutputReactedKey = "reacted"
)

// Silent: nothing is posted or spoken (a spoken reply that needs no
// response, a routine occurrence with nothing to report, a Run allowed to
// finish without an answer).
func (a FinalAnswer) Silent() bool {
	silent, _ := a.Output[FinalOutputSilentKey].(bool)
	return silent
}

// ReactionsOnly: the Run's reactions are the reply; no message is posted.
func (a FinalAnswer) ReactionsOnly() bool {
	reacted, _ := a.Output[FinalOutputReactedKey].(bool)
	return reacted
}
