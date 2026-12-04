package agentrun

import (
	"context"

	kernelagent "github.com/axiom-studio/openseal/pkg/agent"
	"github.com/axiom-studio/openseal/pkg/capability"
	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/skill"
)

type TurnRunnerBinding struct {
	ProgressAcknowledgementRenderer RunProgressAcknowledgementRenderer
	DeploymentID                    string
	// ActionDeploymentID is the resource whose Skill bindings authorized the
	// projected actions. Team conversations keep the roster Agent as the Turn
	// identity while resolving governed mutations against the owning Team.
	ActionDeploymentID string
	DefinitionID       string
	DefinitionVersion  string
	// Commands are the Agent definition's saved commands. A chat Run's
	// catch-up gives a person's "/name" message the command's prompt.
	Commands          []kernelagent.Command
	ModelProvider     string
	Model             string
	ModelActions      []capability.ModelAction
	RunbookOperations []HostedRunbookOperation
	PreparedRuntimes  []PreparedSkillRuntime
	InputContextRefs  []string
	BudgetReservation models.BudgetUsage
	// ModelCredential is the deployment's model binding
	// (deploymentModelCredential); kernel-issued model calls outside the
	// step, such as the evidence grounding review, send it. nil on desktop.
	ModelCredential *capability.CredentialReference

	// runloop.Loop seams (SPEC §2.4).
	Producer   StepProducer
	Session    *models.AgentSession // nil only for producers with no tool calls (routing)
	Preparers  []StepPreparer       // run-start, then conversation
	Tools      LoopToolExecutor     // disp-1
	Compactor  StepCompactor        // G3
	Final      FinalAnswerHandler   // CONV-08 for chats, runOutputFinalHandler otherwise
	FinalGuard FinalGuard           // nil = none
	Host       StepHost
	Authority  ControlAuthority   // section 04 §4, incl. the conversation flags of section 05 §7
	Prompt     PromptContribution // kernel-authored system parts from the owning section
	ToolCheck  ToolCallCheck      // optional (conversation CheckToolCall)
	AfterTool  AfterToolEntryHook // optional (conversation artifact receipts)
	// SpokenUpdates makes the first step's lead text the Run's opening update
	// (spoken_updates.go); nil = the lead text is always narration.
	SpokenUpdates *SpokenUpdates
	// Surface narrows the tools the Run's steps declare from the start; the
	// zero value keeps the catalog's own pinning.
	Surface ToolSurface
	// Routing is the Run's routing preference, sent with each model step;
	// nil keeps the Agent's own.
	Routing *models.ModelStepRouting
	// Freshness reports whether the Agent deployment this binding was
	// resolved from has changed since; nil = the binding never goes stale.
	Freshness BindingFreshness
	// Hold makes every action of the Run wait (tool calls and the final
	// reply); nil = act at once. A provisional call turn's Run holds until
	// the turn is confirmed (callsession.TurnHold).
	Hold ActionHold
}

// ToolSurface is how much of the authorized catalog a Run's steps declare
// as tools from the first step. What it leaves out stays loadable with
// load_capabilities; it never adds or removes authority.
type ToolSurface struct {
	// ReadsOnly pins only the capabilities declared read-only, so the
	// first step's prompt is short.
	ReadsOnly bool
}

// BindingFreshness tells the loop that a claim's binding no longer matches
// its Agent: the Agent amended its own behavior (amend_behavior) or was
// otherwise changed mid-Run. Model grants are issued only for the
// deployment's active version, so the next step would be refused; the loop
// gives the claim back and the next claim resolves the current Agent.
type BindingFreshness interface {
	BindingStale(ctx context.Context) (bool, error)
}

// PreparedSkillRuntime binds one activation-time immutable runtime to the
// exact Skill binding revision exposed during a Turn. It stays outside the
// model action catalog and is attached only after a proposal selects that
// authorized binding.
type PreparedSkillRuntime struct {
	DeploymentID    string
	BindingID       string
	BindingRevision int64
	SkillID         string
	SkillVersion    string
	Runtime         skill.PreparedRuntime
}

// StepHost runs one model call or one host-native tool for the kernel loop.
// Atlas implements it over HTTP (sentinel → atlas), the OSS daemon in
// process. Neither call executes governed actions: those run inline in the
// kernel.
type StepHost interface {
	ExecuteModelStep(ctx context.Context, req models.ModelStepRequest) (models.ModelStepResult, error)
	ExecuteHostTool(ctx context.Context, req models.HostToolRequest) (models.HostToolResult, error)
}

// HostedAgentTarget is one active, same-scope Agent deployment eligible for
// bounded delegation. ID is the only durable identity; DisplayName and Purpose
// are model-facing discovery labels and are never persisted as substitutes.
type HostedAgentTarget struct {
	ID          string `json:"id"`
	DisplayName string `json:"displayName"`
	Purpose     string `json:"purpose,omitempty"`
}

// HostedRunbookOperation is one immutable deterministic operation the current
// cognitive Agent may invoke. It contains no graph internals or credentials;
// the kernel resolves the exact active definition again at materialization.
type HostedRunbookOperation struct {
	DefinitionID      string                 `json:"-"`
	DefinitionVersion string                 `json:"-"`
	Entrypoint        string                 `json:"entrypoint"`
	Name              string                 `json:"name"`
	Description       string                 `json:"description"`
	InputSchema       map[string]interface{} `json:"inputSchema"`
	OutputSchema      map[string]interface{} `json:"outputSchema,omitempty"`
}
