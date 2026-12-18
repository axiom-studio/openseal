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
	Commands      []kernelagent.Command
	ModelProvider string
	Model         string
	ModelActions  []capability.ModelAction
	// UngrantedActions are actions of the umbrella's bound Skills that their
	// bindings do not allow. search_capabilities lists them so the model can
	// ask for one with request_setup; they are never offered or callable.
	UngrantedActions  []capability.UngrantedAction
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
	// SpokenUpdates makes a step's lead text a spoken update
	// (spoken_updates.go); nil = the lead text is always narration.
	SpokenUpdates *SpokenUpdates
	// Capabilities is what turn modules change of the claim's capability
	// set; the zero value leaves it as the host resolved it.
	Capabilities CapabilityFocus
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

// CapabilityFocus narrows or pins a claim's capabilities for one Run. Turn
// modules set it from the message the Run answers (a message sent from a
// computer pins that computer's Skill). It is fixed for the claim, so the
// tools a Run's steps declare never change between its steps.
type CapabilityFocus struct {
	// PinnedSkillIDs are Skills visible from the Run's first step, like the
	// built-in one, on top of the host's pinned Skills; the model needs no
	// search or load to use them.
	PinnedSkillIDs []string
	// Only leaves the Run's steps their control tools and Actions, all
	// visible from the first step: no capability search or load, host
	// tool, Skill instructions or other governed action.
	Only bool
	// Actions are the governed actions (capability.ModelAction.Name) an
	// Only focus keeps; an action the claim is not granted stays out.
	Actions []string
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
