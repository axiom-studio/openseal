package runworker

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"sort"
	"strings"
	"time"

	kernelagent "github.com/axiom-studio/openseal/pkg/agent"
	"github.com/axiom-studio/openseal/pkg/capability"
	"github.com/axiom-studio/openseal/pkg/computer"
	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runbook"
	"github.com/axiom-studio/openseal/pkg/runtime/activity"
	"github.com/axiom-studio/openseal/pkg/runtime/agentbuilder"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
	"github.com/axiom-studio/openseal/pkg/runtime/collaboration"
	"github.com/axiom-studio/openseal/pkg/runtime/control"
	"github.com/axiom-studio/openseal/pkg/runtime/conversation"
	"github.com/axiom-studio/openseal/pkg/runtime/conversationrun"
	"github.com/axiom-studio/openseal/pkg/runtime/externalconversation"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep"
	"github.com/axiom-studio/openseal/pkg/runtime/routine"
	"github.com/axiom-studio/openseal/pkg/runtime/runloop"
	"github.com/axiom-studio/openseal/pkg/runtime/skillbinding"
	"github.com/axiom-studio/openseal/pkg/runtime/steptiming"
	"github.com/axiom-studio/openseal/pkg/skill"
	"github.com/axiom-studio/openseal/pkg/workspace"
	"go.uber.org/zap"
)

// LoopBindingConfig wires the kernel services every catalog loop binding uses.
// One config serves every claim of a process; ResolveLoopBinding adds what
// belongs to one claim (session, chat Workspace, authority, tools).
type LoopBindingConfig struct {
	// Host runs the model steps of model Runs, their compaction and their
	// progress acknowledgements. Without it only deterministic Runs bind;
	// a model Run is ErrTurnHostUnavailable.
	Host       agentrun.StepHost
	SkillHost  skill.HostCapabilityState
	SkillHosts SkillHostCapabilityResolver
	// ConversationTasks is optional canonical storage for hosted task context.
	// A model or copied Run context cannot supply task admission authority.
	ConversationTasks models.ConversationTaskKernelStore
	// Store is the kernel store: the session log the Run writes to, the path
	// its model steps render and the governed calls they read. Required.
	Store models.KernelStore
	// Conversations resolves a conversation Run's origin (ask_user, approval
	// mode). Optional: without it those flags stay off.
	Conversations models.ConversationStore
	// Tools builds the claim's LoopToolExecutor. Required.
	Tools *runloop.StepToolDispatcher
	// ChatWorkspaces resolves the claim's chat Workspace, whose host tools
	// the Run is offered. nil: no Run is offered host tools.
	ChatWorkspaces modelstep.ChatWorkspaces
	// Media are the image sources of the path renderer; Media.ImageInput also
	// decides whether the model step system carries the media section.
	Media        modelstep.Media
	Capabilities modelstep.CapabilitySetConfig
	// RoutineEventFiles keeps an event routine occurrence's events as a
	// chat file when they are too big to inline (SPEC §6.3). nil: they are
	// shortened to fit instead.
	RoutineEventFiles routine.EventFileKeeper
	Logger            *zap.SugaredLogger
	Now               func() time.Time
}

// SkillHostCapabilityResolver lets an embedding runtime project the exact
// adapters available to one deployment without duplicating Agent, Skill, and
// Turn resolution. The returned state is host-authoritative and never model
// writable.
type SkillHostCapabilityResolver interface {
	ResolveSkillHostCapabilities(context.Context, skill.ScopeReference, string) (*skill.HostCapabilityState, error)
}

type SkillHostCapabilityResolverFunc func(context.Context, skill.ScopeReference, string) (*skill.HostCapabilityState, error)

func (f SkillHostCapabilityResolverFunc) ResolveSkillHostCapabilities(ctx context.Context, scope skill.ScopeReference, deploymentID string) (*skill.HostCapabilityState, error) {
	return f(ctx, scope, deploymentID)
}

// ResolveLoopBinding binds a catalog Agent Run to its immutable Agent
// definition and activated Skills, and gives it the run loop seams of its
// kind (SPEC §2.4):
//
//   - AgentRequest decision Runs: a model producer offered only their
//     typed final tool; no Skill is activated.
//   - Typed capability invocations: their deterministic producer,
//     executing their tool calls through the claim's executor.
//   - Pinned runbook entrypoints: the runbook runner.
//   - Every other Run (Agent work, routines, conversation task work, fork
//     branches, accepted delegation execution, runbook-delegated children,
//     conversation replies): the model producer with the Run's authorized
//     catalog.
//
// The claim's session, chat Workspace and tool executor are resolved once
// here, so the advertised tools stay stable for the claim. Final is nil: the
// loop completes the Run with the final output. The conversation runner adds
// its own Final and hooks on top for chat replies.
func ResolveLoopBinding(ctx context.Context, catalog conversationrun.AgentTurnCatalog, run *models.AgentRun, config LoopBindingConfig) (*agentrun.TurnRunnerBinding, error) {
	if catalog == nil {
		return nil, errors.New("canonical Agent turn catalog is unavailable")
	}
	if config.Store == nil || config.Tools == nil {
		return nil, errors.New("loop binding requires a kernel store and a tool dispatcher")
	}
	if run == nil || (run.Kind != models.RunKindAgentWork && run.Kind != models.RunKindConversation) || strings.TrimSpace(run.AssignedAgentID) == "" {
		return nil, errors.New("Agent work requires an assigned Agent")
	}
	scope := skill.ScopeReference{Kind: run.Scope.Kind, ID: run.Scope.ID}
	agentStart := time.Now()
	deployment, err := catalog.GetAgentDeployment(ctx, scope, run.AssignedAgentID)
	if err != nil || deployment == nil {
		return nil, fmt.Errorf("resolve Agent deployment %s: %w", run.AssignedAgentID, err)
	}
	if deployment.RolloutStatus != kernelagent.RolloutActive || strings.TrimSpace(deployment.ActiveVersion) == "" {
		return nil, errors.New("assigned Agent deployment is not active")
	}
	definitionID, definitionVersion := deployment.DefinitionID, deployment.ActiveVersion
	accepted, err := models.AcceptedRunExecutionForRun(run)
	if err != nil {
		return nil, err
	}
	if accepted != nil {
		definitionID, definitionVersion = accepted.DefinitionID, accepted.DefinitionVersion
	}
	definition, err := catalog.GetAgentDefinition(ctx, definitionID, definitionVersion)
	if err != nil || definition == nil {
		if accepted != nil || strings.TrimSpace(run.Entrypoint) != "" {
			return nil, fmt.Errorf("%w: immutable Agent definition is unavailable", models.ErrAcceptedRunExecution)
		}
		return nil, fmt.Errorf("resolve active Agent definition: %w", err)
	}
	if accepted != nil && (definition.ID != accepted.DefinitionID || definition.Version != accepted.DefinitionVersion || definition.Runbook == nil || definition.Runbook.ID != accepted.RunbookID || definition.Runbook.Version != accepted.RunbookVersion) {
		return nil, models.ErrAcceptedRunExecution
	}
	steptiming.Since(ctx, "resolve_agent", agentStart)
	r := &loopBindingResolution{config: config, catalog: catalog, run: run, scope: scope, deployment: deployment, definition: definition, pinned: accepted != nil}
	if trial, ok, trialErr := agentbuilder.AgentTrialContextForRun(run); trialErr != nil {
		return nil, trialErr
	} else if ok {
		// A try_agent trial speaks as the drafted profile under the
		// builder's identity, with no tools (spec-openseal §3.3).
		return r.agentTrial(ctx, trial)
	}
	if conversation.RunExplainingFailure(run) {
		// The explanation step is tool-free: no Skill is activated or
		// prepared, so a broken Skill cannot block the answer.
		r.explaining = true
		return r.model(ctx, r.identity(deployment.ID), nil, agentrun.PromptContribution{}, false)
	}
	if _, requested := run.Context[agentrun.AgentRequestInboxContextKey]; requested {
		// Decision Runs act for the request, not the Agent's catalog: no
		// Skill is activated, and they are offered only their typed final
		// tool (ResolveControlAuthority).
		binding := r.identity(deployment.ID)
		binding.InputContextRefs = []string{"run:" + agentrun.AgentRequestInboxContextKey}
		return r.model(ctx, binding, nil, agentrun.PromptContribution{AgentInstructions: []string{collaboration.AgentRequestDecisionSystemInstruction}}, false)
	}
	skillHost := config.SkillHost
	hostStart := time.Now()
	if config.SkillHosts != nil {
		resolved, resolveErr := config.SkillHosts.ResolveSkillHostCapabilities(ctx, scope, deployment.ID)
		if resolveErr != nil {
			return nil, fmt.Errorf("resolve Skill execution host for Agent %s: %w", deployment.ID, resolveErr)
		}
		if resolved == nil {
			return nil, fmt.Errorf("resolve Skill execution host for Agent %s: empty capability state", deployment.ID)
		}
		skillHost = *resolved
	}
	// Connections belong to the run's umbrella. A 1:1 run activates its
	// Agent with the host's bindings for that Agent. A Team run activates the
	// member without any connection and the Team with the Team's own. An
	// Agent-owned run delegated to another Agent (a request, a completion
	// review) activates that Agent without any connection: it never lends
	// its own.
	actorCtx := skill.WithRunActor(ctx, models.RunSkillActor(run))
	memberCtx := actorCtx
	teamRun := run.Owner.Type == models.OwnerTypeTeam && strings.TrimSpace(run.Owner.ID) != ""
	delegatedRun := run.Owner.Type == models.OwnerTypeAgent && run.Owner.ID != run.AssignedAgentID
	if teamRun || delegatedRun {
		memberCtx = skill.WithoutConnections(actorCtx)
	}
	steptiming.Since(ctx, "resolve_skill_host", hostStart)
	activateStart := time.Now()
	activation, err := catalog.ActivateSkills(memberCtx, scope, deployment.ID, skillHost)
	if err != nil {
		return nil, fmt.Errorf("activate bound Skills for Agent %s: %w", deployment.ID, err)
	}
	steptiming.Since(ctx, "resolve_activate", activateStart)
	if activation == nil || strings.TrimSpace(activation.SnapshotID) == "" {
		return nil, errors.New("Skill activation returned no immutable snapshot")
	}
	activation, err = restrictActivatedSkillsToRun(activation, run.Context)
	if err != nil {
		return nil, fmt.Errorf("apply Runbook Skill authority: %w", err)
	}
	prompts, actions, prepared, contextRefs, err := projectActivatedSkills(activation)
	if err != nil {
		return nil, fmt.Errorf("project bound Skills for Agent %s: %w", deployment.ID, err)
	}
	// request_setup asks the run's umbrella for access, so only its own
	// bindings point there: the Agent's in a 1:1 run, the Team's in a Team
	// run, none in a run delegated to another Agent or pinned to a Runbook.
	var ungranted []capability.UngrantedAction
	if !teamRun && !delegatedRun && accepted == nil {
		ungranted = projectUngrantedActions(activation)
	}
	actionDeploymentID := deployment.ID
	if teamRun {
		teamActivation, activateErr := catalog.ActivateSkills(actorCtx, scope, run.Owner.ID, skillHost)
		if activateErr != nil {
			return nil, fmt.Errorf("activate bound Skills for Team %s: %w", run.Owner.ID, activateErr)
		}
		if teamActivation == nil || strings.TrimSpace(teamActivation.SnapshotID) == "" {
			return nil, errors.New("Team Skill activation returned no immutable snapshot")
		}
		teamActivation, activateErr = restrictActivatedSkillsToRun(teamActivation, run.Context)
		if activateErr != nil {
			return nil, fmt.Errorf("apply Team Runbook Skill authority: %w", activateErr)
		}
		authorityCatalog, ok := catalog.(skillbinding.TeamSkillAuthorityCatalog)
		if !ok {
			return nil, errors.New("Team Skill authority resolution is unavailable")
		}
		teamActivation, activateErr = skillbinding.AuthorizeTeamSkillActivation(ctx, authorityCatalog, run, teamActivation)
		if activateErr != nil {
			return nil, fmt.Errorf("authorize bound Skills for Team %s: %w", run.Owner.ID, activateErr)
		}
		teamPrompts, teamActions, teamPrepared, teamContextRefs, projectErr := projectActivatedSkills(teamActivation)
		if projectErr != nil {
			return nil, fmt.Errorf("project bound Skills for Team %s: %w", run.Owner.ID, projectErr)
		}
		mergedActions, shadowedBindings, mergeErr := mergeOwnerModelActions(actions, teamActions)
		if mergeErr != nil {
			return nil, mergeErr
		}
		if len(shadowedBindings) > 0 {
			filtered := prepared[:0]
			for _, runtime := range prepared {
				if _, shadowed := shadowedBindings[ownerBindingKey(runtime.DeploymentID, runtime.BindingID)]; !shadowed {
					filtered = append(filtered, runtime)
				}
			}
			prepared = filtered
		}
		prompts = append(prompts, teamPrompts...)
		actions = mergedActions
		if accepted == nil {
			ungranted = projectUngrantedActions(teamActivation)
		}
		prepared = append(prepared, teamPrepared...)
		contextRefs = append(contextRefs, teamContextRefs...)
	}
	runbookOperations := projectCallableRunbookOperations(definition.Runbook)
	if len(runbookOperations) > 0 {
		actions = withoutRunbookActivationStart(actions)
	}
	if accepted != nil {
		allowed := make(map[string]bool, len(accepted.SkillDependencies))
		for _, dependency := range accepted.SkillDependencies {
			allowed[dependency.SkillID+"\x00"+dependency.SkillVersion] = true
		}
		filtered := make([]capability.ModelAction, 0, len(actions))
		for _, action := range actions {
			if allowed[action.SkillID+"\x00"+action.Version] {
				filtered = append(filtered, action)
			}
		}
		actions = filtered
	}
	actions = skillbinding.WithoutUnusableTargetAgent(activation, actions)
	base := r.identity(actionDeploymentID)
	if freshness, ok := base.Freshness.(deploymentFreshness); ok {
		freshness.bindings, err = storedBindingRevisions(ctx, catalog, scope, actionDeploymentID, actions)
		if err != nil {
			return nil, err
		}
		base.Freshness = freshness
	}
	base.ModelActions, base.PreparedRuntimes, base.InputContextRefs = actions, prepared, contextRefs
	base.UngrantedActions = ungranted
	base.RunbookOperations = runbookOperations
	if delegatedFromCurrentRunbook(run, definition.Runbook) {
		base.RunbookOperations = nil
	}
	if _, requested := run.Context["capabilityInvocation"]; requested {
		producer, resolveErr := modelstep.NewCapabilityInvocationStepProducer(actions, catalog)
		if resolveErr != nil {
			return nil, fmt.Errorf("resolve typed capability invocation for Agent %s: %w", deployment.ID, resolveErr)
		}
		base.Producer = producer
		base.InputContextRefs = append(base.InputContextRefs, "run:capabilityInvocation")
		return r.deterministic(ctx, base)
	}
	delegationMode, _ := run.Context[agentrun.DelegationModeContextKey].(string)
	if strings.TrimSpace(run.Entrypoint) != "" && delegationMode != string(runbook.DelegateReason) {
		if definition.Runbook == nil || (accepted == nil && models.LegacyAcceptedRunExecution(run, deployment, definition) == nil) {
			return nil, models.ErrAcceptedRunExecution
		}
		if err := validatePinnedRunbookPlan(definition.Runbook, run); err != nil {
			return nil, fmt.Errorf("%w: resolve governed runbook for Agent %s: %v", models.ErrAcceptedRunExecution, deployment.ID, err)
		}
		producer, resolveErr := routine.NewRunbookStepProducer(definition.Runbook, strings.TrimSpace(run.Entrypoint), catalog, models.WithClock(config.Now))
		if resolveErr != nil {
			return nil, fmt.Errorf("%w: resolve governed runbook for Agent %s: %v", models.ErrAcceptedRunExecution, deployment.ID, resolveErr)
		}
		base.Producer = producer
		base.InputContextRefs = append(base.InputContextRefs, "runbook:"+definition.Runbook.ID+"@"+definition.Runbook.Version)
		return r.deterministic(ctx, base)
	}
	var prompt agentrun.PromptContribution
	if run.Source == models.RunSourceRequest || run.Source == models.RunSourceHandoff || run.Source == models.RunSourceEscalation {
		if _, ok := run.Context["collaboration"]; ok {
			prompt.AgentInstructions = append(prompt.AgentInstructions, collaboration.AcceptedAgentRequestExecutionSystemInstruction)
		}
	}
	if delegated, ok := run.Context["delegatedSystemPrompt"].(string); ok && strings.TrimSpace(delegated) != "" {
		prompt.AgentInstructions = append(prompt.AgentInstructions, "Delegated execution instructions: "+strings.TrimSpace(delegated))
	}
	for _, action := range actions {
		if action.SkillID == models.RunbookManagementSkillID && action.Action == models.RunbookActionCreateTask {
			prompt.AgentInstructions = append(prompt.AgentInstructions, routine.TimezoneInstruction, routine.DeliveryInstruction)
			if instruction := routine.BindingToolGrantInstruction(actions); instruction != "" {
				prompt.AgentInstructions = append(prompt.AgentInstructions, instruction)
			}
			break
		}
	}
	return r.model(ctx, base, prompts, prompt, true)
}

// loopBindingResolution is one ResolveLoopBinding call.
type loopBindingResolution struct {
	config     LoopBindingConfig
	catalog    conversationrun.AgentTurnCatalog
	run        *models.AgentRun
	scope      skill.ScopeReference
	deployment *kernelagent.AgentDeployment
	definition *kernelagent.AgentDefinition
	// explaining is a Run whose only remaining step is the tool-free
	// failure explanation: it is offered no control tool either.
	explaining bool
	// trial is a try_agent child: offered only the final answer.
	trial bool
	// pinned is a Run whose accepted execution pins its definition version,
	// so a newer deployment never changes its binding.
	pinned bool
}

func (r *loopBindingResolution) now() time.Time {
	if r.config.Now != nil {
		return r.config.Now().UTC()
	}
	return time.Now().UTC()
}

// identity is the Agent identity every binding of the Run carries.
func (r *loopBindingResolution) identity(actionDeploymentID string) *agentrun.TurnRunnerBinding {
	binding := &agentrun.TurnRunnerBinding{
		DeploymentID: r.deployment.ID, ActionDeploymentID: actionDeploymentID,
		DefinitionID: r.definition.ID, DefinitionVersion: r.definition.Version,
		Commands:          r.definition.Commands,
		BudgetReservation: models.BudgetUsage{Turns: 1},
		ModelCredential:   deploymentModelCredential(r.deployment),
	}
	if !r.pinned {
		binding.Freshness = deploymentFreshness{catalog: r.catalog, scope: r.scope, id: r.deployment.ID, revision: r.deployment.Revision}
	}
	return binding
}

// deploymentFreshness is stale once the deployment's revision moved past the
// one the binding was resolved from (prod run 8c2b7ed4: the Agent's approved
// amend_behavior activated a new version, and every later step of the claim
// was refused its model grant), or once a stored connection its tools came
// from changed revision (prod run b38371f2: the Agent added an operation to
// its API connection and its next call was refused as stale).
type deploymentFreshness struct {
	catalog  conversationrun.AgentTurnCatalog
	scope    skill.ScopeReference
	id       string
	revision int64
	// bindings maps an owner deployment to its stored bindings' revisions
	// that this claim's tools were resolved from. Host-supplied bindings are
	// not stored and are not tracked here.
	bindings map[string]map[string]int64
}

func (f deploymentFreshness) BindingStale(ctx context.Context) (bool, error) {
	deployment, err := f.catalog.GetAgentDeployment(ctx, f.scope, f.id)
	if err != nil {
		return false, fmt.Errorf("check Agent deployment %s: %w", f.id, err)
	}
	if deployment == nil || deployment.Revision != f.revision {
		return true, nil
	}
	for owner, revisions := range f.bindings {
		current, err := f.catalog.ListSkillBindings(ctx, f.scope, owner)
		if err != nil {
			return false, fmt.Errorf("check Skill bindings of %s: %w", owner, err)
		}
		seen := 0
		for _, binding := range current {
			if binding == nil {
				continue
			}
			if revision, tracked := revisions[binding.ID]; tracked {
				if binding.Revision != revision {
					return true, nil
				}
				seen++
			}
		}
		if seen != len(revisions) {
			return true, nil
		}
	}
	return false, nil
}

// storedBindingRevisions records the stored bindings behind actions at the
// revision the actions carry. A binding already past that revision is left
// out: the activation read it a moment ago, and the loop's next check sees
// any later change.
func storedBindingRevisions(ctx context.Context, catalog conversationrun.AgentTurnCatalog, scope skill.ScopeReference, defaultOwner string, actions []capability.ModelAction) (map[string]map[string]int64, error) {
	wanted := map[string]map[string]int64{}
	for _, action := range actions {
		if strings.TrimSpace(action.BindingID) == "" {
			continue
		}
		owner := strings.TrimSpace(action.DeploymentID)
		if owner == "" {
			owner = defaultOwner
		}
		if wanted[owner] == nil {
			wanted[owner] = map[string]int64{}
		}
		wanted[owner][action.BindingID] = action.BindingRevision
	}
	tracked := map[string]map[string]int64{}
	for owner, revisions := range wanted {
		stored, err := catalog.ListSkillBindings(ctx, scope, owner)
		if err != nil {
			return nil, fmt.Errorf("read Skill bindings of %s: %w", owner, err)
		}
		for _, binding := range stored {
			if binding == nil {
				continue
			}
			if revision, ok := revisions[binding.ID]; ok && binding.Revision == revision {
				if tracked[owner] == nil {
					tracked[owner] = map[string]int64{}
				}
				tracked[owner][binding.ID] = revision
			}
		}
	}
	return tracked, nil
}

// model completes binding for a model-driven Run: the claim's session, chat
// Workspace (when workspace is true), control authority, the model step
// producer over the catalog preparer, its compactor, the run-start preparer,
// the tool executor and the progress acknowledgement renderer.
func (r *loopBindingResolution) model(ctx context.Context, binding *agentrun.TurnRunnerBinding, prompts []models.HostedSkillPrompt, prompt agentrun.PromptContribution, workspaceTools bool) (*agentrun.TurnRunnerBinding, error) {
	if r.config.Host == nil {
		return nil, modelstep.ErrTurnHostUnavailable
	}
	sessionStart := time.Now()
	session, err := r.session(ctx, true)
	if err != nil {
		return nil, err
	}
	steptiming.Since(ctx, "resolve_session", sessionStart)
	var chat *workspace.Authority
	if workspaceTools {
		workspaceStart := time.Now()
		chat = r.workspace(ctx)
		steptiming.Since(ctx, "resolve_workspace", workspaceStart)
	}
	hostTools := modelstep.HostToolSpecs(chat)
	script, err := routine.PrepareRoutineScript(r.run, hostTools)
	if err != nil {
		return nil, err
	}
	authorityStart := time.Now()
	binding.Authority, err = control.ResolveControlAuthority(ctx, control.AuthorityInput{
		Run: r.run, DeploymentID: r.deployment.ID, Catalog: r.catalog, Scope: r.scope,
		Operations:        binding.RunbookOperations,
		ConversationTasks: r.config.ConversationTasks, Runs: r.config.Store, Conversations: r.config.Conversations,
		Deterministic: r.explaining || r.trial,
	})
	if err != nil {
		return nil, err
	}
	steptiming.Since(ctx, "resolve_authority", authorityStart)
	binding.Host = r.config.Host
	binding.Session = session
	binding.Prompt = prompt
	if models.RunSentFromComputer(r.run) != "" {
		// The person asked from their computer (a subagent inherits it): its
		// Skill is visible from the first step, so working on it takes no
		// search or load turns.
		binding.Capabilities.PinnedSkillIDs = append(binding.Capabilities.PinnedSkillIDs, computer.SkillID)
	}
	instructions := hostedAgentInstructions(r.definition)
	preparerConfig := runloop.CatalogModelStepPreparerConfig{
		AgentInstructions: instructions, SkillPrompts: prompts, HostTools: hostTools,
		ModelCredential: deploymentModelCredential(r.deployment),
		Capabilities:    r.config.Capabilities,
		Render: modelstep.SessionRenderOptions{
			Artifacts: r.config.Media.Artifacts, Content: r.config.Media.Content, Actions: r.config.Store,
			ChatFiles: r.config.Media.ChatFiles, Run: r.run,
		},
	}
	if script != nil {
		preparerConfig.RoutineScript = script.Section().Text
		binding.FinalGuard = script
	}
	if r.config.Media.ImageInput != nil {
		preparerConfig.ImageInput = r.config.Media.ImageInput(ctx, agentrun.StepInput{Run: r.run, Session: session, Binding: binding}, models.ModelStepRequest{
			Scope: r.run.Scope, RunID: r.run.ID, AgentID: r.deployment.ID,
			DefinitionID: binding.DefinitionID, DefinitionVersion: binding.DefinitionVersion,
			ModelCredential: preparerConfig.ModelCredential, Model: binding.Model,
		})
	}
	preparer := runloop.NewCatalogModelStepPreparer(preparerConfig)
	producer, err := modelstep.NewProducer(r.config.Host, preparer, r.config.Store)
	if err != nil {
		return nil, err
	}
	producer.Media = r.config.Media
	producer.Now = r.config.Now
	binding.Producer = producer
	binding.Compactor = &modelstep.LoopCompactor{
		Host: r.config.Host, Sessions: r.config.Store, Requests: preparer,
		Budget: modelstep.NewRunActivityCompactionBudget(r.config.Store, activity.NewRunActivityService(r.config.Store, r.config.Store, models.WithClock(r.config.Now)), r.config.Now),
		Now:    r.config.Now,
	}
	binding.Preparers = []agentrun.StepPreparer{runloop.NewRunStartPreparer(r.config.Store, r.config.Store, r.config.Store)}
	if models.RoutineOccurrenceRun(r.run) && r.run.SessionID != "" {
		// An occurrence in its chat's lane session gets its brief there.
		binding.Preparers = append(binding.Preparers, routine.OccurrenceBriefPreparer{Store: r.config.Store, Keeper: r.config.RoutineEventFiles, Logger: r.config.Logger})
	}
	binding.Tools = r.config.Tools.ForClaim(runloop.LoopToolClaim{
		Workspace: chat, SkillPrompts: prompts, CapabilityConfig: r.config.Capabilities, CommandPins: script.CommandPins(),
	})
	binding.ProgressAcknowledgementRenderer = externalconversation.NewProgressAcknowledgementRenderer(r.config.Host,
		r.deployment.ID, binding.DefinitionID, binding.DefinitionVersion, preparerConfig.ModelCredential,
		append(append([]string(nil), instructions...), prompt.AgentInstructions...))
	return binding, nil
}

// deterministic completes binding for a deterministic producer: a run-owned
// session that holds only its tool and note entries (A3), no model control
// tools, and the tool executor without host tools.
func (r *loopBindingResolution) deterministic(ctx context.Context, binding *agentrun.TurnRunnerBinding) (*agentrun.TurnRunnerBinding, error) {
	session, err := r.session(ctx, false)
	if err != nil {
		return nil, err
	}
	binding.Authority, err = control.ResolveControlAuthority(ctx, control.AuthorityInput{Run: r.run, DeploymentID: r.deployment.ID, Deterministic: true})
	if err != nil {
		return nil, err
	}
	binding.Host = r.config.Host
	binding.Session = session
	binding.Tools = r.config.Tools.ForClaim(runloop.LoopToolClaim{CapabilityConfig: r.config.Capabilities})
	return binding, nil
}

// claimed reports whether the Run being resolved is a live claim. A
// resolution outside a claim (a progress acknowledgement's synthetic Run)
// writes nothing: no session is created and no Workspace prepared.
func (r *loopBindingResolution) claimed() bool {
	return r.run.Status == models.AgentRunStatusRunning && strings.TrimSpace(r.run.LeaseOwner) != ""
}

// session is the session the Run writes to. A Run bound to one (its
// conversation lane, or a same-Agent child created with its session) keeps
// it. Any other Run gets its parentless run session at its first claim (A3):
// a model Run's is seeded with its brief (and an event routine occurrence's
// with its events), a deterministic Run's stays empty.
func (r *loopBindingResolution) session(ctx context.Context, seeded bool) (*models.AgentSession, error) {
	run := r.run
	if run.SessionID != "" {
		return models.ConversationRunSession(ctx, r.config.Store, run)
	}
	if !r.claimed() {
		return nil, nil
	}
	var initial []*models.SessionEntry
	if seeded {
		entries, err := routine.SessionSeedEntries(ctx, r.config.Store, r.config.RoutineEventFiles, r.config.Logger, run)
		if err != nil {
			return nil, err
		}
		initial = entries
	}
	conversationID, _ := run.Context[models.ConversationRunConversationIDContextKey].(string)
	threadRootID, _ := run.Context["threadRootMessageId"].(string)
	now := r.now()
	opened, err := r.config.Store.CreateRunAgentSession(ctx, models.CreateRunAgentSessionRequest{
		Scope: run.Scope, OwnerRunID: run.ID, AgentID: r.deployment.ID,
		ConversationID: strings.TrimSpace(conversationID), ThreadRootID: strings.TrimSpace(threadRootID),
		Lease:          models.AgentRunLeaseGuard{WorkerID: run.LeaseOwner, Now: now},
		InitialEntries: initial, Now: now,
	})
	if err != nil {
		return nil, fmt.Errorf("create run session: %w", err)
	}
	return opened.Session, nil
}

// workspace is the claim's chat Workspace, nil outside a claim, without a
// resolver or when the Run works in no chat. A resolver error runs the claim
// without host tools.
func (r *loopBindingResolution) workspace(ctx context.Context) *workspace.Authority {
	if !r.claimed() {
		return nil
	}
	authority, err := modelstep.PrepareChatWorkspace(ctx, r.config.ChatWorkspaces, r.run)
	if err != nil {
		if r.config.Logger != nil {
			r.config.Logger.Warnw("chat workspace is unavailable; the claim runs without host tools", "runId", r.run.ID, "error", err)
		}
		return nil
	}
	return authority
}

const authorizedSkillCatalogIDsContextKey = "authorizedSkillCatalogIds"

// restrictActivatedSkillsToRun enforces the immutable capability envelope
// compiled onto a delegated Runbook step. Conversation providers used for
// approval delivery remain active for the runtime transport worker without
// becoming model-callable message or polling tools.
func restrictActivatedSkillsToRun(activation *skill.ActivationSnapshot, context map[string]interface{}) (*skill.ActivationSnapshot, error) {
	if activation == nil {
		return nil, errors.New("Skill activation is required")
	}
	raw, present := context[authorizedSkillCatalogIDsContextKey]
	if !present {
		return activation, nil
	}
	allowed := map[string]bool{}
	switch values := raw.(type) {
	case []string:
		for _, value := range values {
			value = strings.TrimSpace(value)
			if value == "" {
				return nil, errors.New("authorized Skill catalog IDs must be non-empty")
			}
			allowed[value] = true
		}
	case []interface{}:
		for _, item := range values {
			value, ok := item.(string)
			value = strings.TrimSpace(value)
			if !ok || value == "" {
				return nil, errors.New("authorized Skill catalog IDs must be strings")
			}
			allowed[value] = true
		}
	default:
		return nil, errors.New("authorized Skill catalog IDs must be an array")
	}
	filtered := make([]skill.ActivatedSkill, 0, len(activation.Skills))
	for _, activated := range activation.Skills {
		if allowed[activated.SkillID] || (strings.TrimSpace(activated.SourceIdentity) != "" && allowed[activated.SourceIdentity]) {
			filtered = append(filtered, activated)
		}
	}
	copy := *activation
	copy.Skills = filtered
	return &copy, nil
}

func withoutRunbookActivationStart(actions []capability.ModelAction) []capability.ModelAction {
	filtered := make([]capability.ModelAction, 0, len(actions))
	for _, action := range actions {
		if action.SkillID == models.RunbookManagementSkillID && action.Action == routine.RunbookActionStart {
			continue
		}
		filtered = append(filtered, action)
	}
	return filtered
}

func validatePinnedRunbookPlan(definition *runbook.Definition, run *models.AgentRun) error {
	if definition == nil || run == nil || len(run.Plan) == 0 {
		return nil
	}
	raw, present := run.Plan["runbook"]
	if !present {
		return nil
	}
	pin, ok := raw.(map[string]interface{})
	if !ok {
		return errors.New("pinned Runbook plan is malformed")
	}
	id, idOK := pin["id"].(string)
	version, versionOK := pin["version"].(string)
	triggerID, triggerOK := pin["trigger"].(string)
	if !idOK || !versionOK || !triggerOK || strings.TrimSpace(triggerID) == "" ||
		id != definition.ID || version != definition.Version {
		return errors.New("pinned Runbook identity is unavailable or stale")
	}
	trigger, ok := definition.Triggers[triggerID]
	if !ok || trigger.Entrypoint != strings.TrimSpace(run.Entrypoint) {
		return errors.New("pinned Runbook trigger is unavailable or stale")
	}
	return nil
}

func projectCallableRunbookOperations(definition *runbook.Definition) []agentrun.HostedRunbookOperation {
	if definition == nil || len(definition.Interfaces) == 0 {
		return nil
	}
	entrypoints := make([]string, 0, len(definition.Interfaces))
	for entrypoint := range definition.Interfaces {
		entrypoints = append(entrypoints, entrypoint)
	}
	sort.Strings(entrypoints)
	operations := make([]agentrun.HostedRunbookOperation, 0, len(entrypoints))
	for _, entrypoint := range entrypoints {
		contract := definition.Interfaces[entrypoint]
		operations = append(operations, agentrun.HostedRunbookOperation{
			DefinitionID: definition.ID, DefinitionVersion: definition.Version,
			Entrypoint: entrypoint, Name: definition.Name + " · " + entrypoint,
			Description: contract.Description, InputSchema: maps.Clone(contract.InputSchema), OutputSchema: maps.Clone(contract.OutputSchema),
		})
	}
	return operations
}

func delegatedFromCurrentRunbook(run *models.AgentRun, definition *runbook.Definition) bool {
	if run == nil || definition == nil || run.Source != models.RunSourceRequest {
		return false
	}
	triggerInput, ok := run.Context["triggerInput"].(map[string]interface{})
	if !ok {
		return false
	}
	definitionID, _ := triggerInput["runbookDefinitionId"].(string)
	definitionVersion, _ := triggerInput["runbookDefinitionVersion"].(string)
	return strings.TrimSpace(definitionID) == definition.ID && strings.TrimSpace(definitionVersion) == definition.Version
}

func hostedAgentInstructions(definition *kernelagent.AgentDefinition) []string {
	if definition == nil {
		return nil
	}
	instructions := []string{definition.SystemPrompt, "Purpose: " + definition.Purpose, modelstep.AgentResourcefulnessGuidance}
	if definition.Personality != "" {
		instructions = append(instructions, "Personality: "+definition.Personality)
	}
	instructions = append(instructions, definition.OperatingPrinciples...)
	if apps := agentAppsInstruction(definition.Apps); apps != "" {
		instructions = append(instructions, apps)
	}
	return instructions
}

// agentAppsInstruction names the Agent's apps, so it can open one in a chat
// that doesn't have its files (open_app takes the id) and knows which names
// are taken.
func agentAppsInstruction(apps []kernelagent.AgentApp) string {
	if len(apps) == 0 {
		return ""
	}
	lines := make([]string, len(apps))
	for index, app := range apps {
		lines[index] = fmt.Sprintf("- %s: apps/%s, appId %s", app.Title, app.Name, app.ID)
	}
	return "Your apps (call open_app with an appId to bring one into a chat whose files don't have it):\n" + strings.Join(lines, "\n")
}

func mergeOwnerModelActions(existing, owner []capability.ModelAction) ([]capability.ModelAction, map[string]struct{}, error) {
	merged := append([]capability.ModelAction(nil), existing...)
	indexByName := make(map[string]int, len(merged)+len(owner))
	for index, action := range merged {
		if _, duplicate := indexByName[action.Name]; duplicate {
			return nil, nil, fmt.Errorf("Agent Skill activation exposes ambiguous action %q", action.Name)
		}
		indexByName[action.Name] = index
	}
	shadowedBindings := make(map[string]struct{})
	for _, action := range owner {
		if index, duplicate := indexByName[action.Name]; duplicate {
			current := merged[index]
			// A Team binding may shadow the Agent's binding of the same
			// definition action. Binding tools are specific to their binding,
			// so two owners exposing one tool name is never a shadow.
			if current.SkillID != action.SkillID || current.Version != action.Version || current.Action != action.Action ||
				current.BindingTool != nil || action.BindingTool != nil {
				return nil, nil, fmt.Errorf("Team and Agent Skill activations expose conflicting action %q", action.Name)
			}
			shadowedBindings[ownerBindingKey(current.DeploymentID, current.BindingID)] = struct{}{}
			merged[index] = action
			continue
		}
		indexByName[action.Name] = len(merged)
		merged = append(merged, action)
	}
	return merged, shadowedBindings, nil
}

func ownerBindingKey(deploymentID, bindingID string) string { return deploymentID + "\x00" + bindingID }

func deploymentModelCredential(deployment *kernelagent.AgentDeployment) *capability.CredentialReference {
	if deployment == nil {
		return nil
	}
	reference, ok := deployment.Credentials["MODEL_PROVIDER"]
	if !ok {
		return nil
	}
	cloned := reference
	return &cloned
}

// projectActivatedSkills projects one activation into the Turn's prompts and
// model actions. After the deliberate kernel and chat-default preferences
// below, a model action name exposed twice is a hard error: the model names an
// action, so a duplicate could only be routed to one binding by guesswork.
func projectActivatedSkills(activation *skill.ActivationSnapshot) ([]models.HostedSkillPrompt, []capability.ModelAction, []agentrun.PreparedSkillRuntime, []string, error) {
	prompts := make([]models.HostedSkillPrompt, 0, len(activation.Skills))
	actions := make([]capability.ModelAction, 0)
	prepared := make([]agentrun.PreparedSkillRuntime, 0)
	refs := []string{"skill-snapshot:" + activation.SnapshotID}
	promptSeen := make(map[string]bool)
	// Kernel management Skills have one well-known binding identity. Historical
	// authoring versions could leave an equivalent alias beside it; never expose
	// both aliases as indistinguishable tools while asynchronous reconciliation
	// catches up. Non-kernel Skills retain exact-binding ambiguity because their
	// bindings may select different credentials, configuration, or authority.
	canonicalManagement := make(map[string]string)
	for _, activated := range activation.Skills {
		canonicalID := kernelManagementBindingID(activated.SkillID, activated.SkillVersion)
		if canonicalID == "" || activated.BindingID != canonicalID {
			continue
		}
		canonicalManagement[activated.SkillID+"@"+activated.SkillVersion] = canonicalID
	}
	// An explicit Agent binding can pin an older version of a Skill also
	// supplied by chat defaults. Prefer that exact binding for overlapping
	// actions; retain default-only actions and ambiguity between explicit
	// bindings, which may carry different credentials or authority.
	explicitActions := make(map[string]bool)
	for _, activated := range activation.Skills {
		if strings.HasPrefix(activated.BindingID, "bundled:") {
			continue
		}
		if canonicalID := canonicalManagement[activated.SkillID+"@"+activated.SkillVersion]; canonicalID != "" {
			continue
		}
		for _, action := range activated.Actions {
			explicitActions[action.SkillID+"\x00"+action.Name] = true
		}
	}
	for _, activated := range activation.Skills {
		if canonicalID := canonicalManagement[activated.SkillID+"@"+activated.SkillVersion]; canonicalID != "" && activated.BindingID != canonicalID {
			continue
		}
		// A Skill's instructions go into the turn once per version: the
		// built-in Skill alone has about ten bindings with identical text.
		// Every binding still contributes its evidence reference and actions.
		promptKey := activated.SkillID + "@" + activated.SkillVersion
		if activated.Prompt != nil && strings.TrimSpace(activated.Prompt.Instructions) != "" && !promptSeen[promptKey] {
			promptSeen[promptKey] = true
			prompt := models.HostedSkillPrompt{
				SkillID: activated.SkillID, Version: activated.SkillVersion, BindingID: activated.BindingID, BindingRevision: activated.BindingRevision,
				Name: activated.Name, Description: activated.Description, Instructions: activated.Prompt.Instructions,
			}
			prompt.Reference = skillPromptReference(prompt)
			prompts = append(prompts, prompt)
		}
		if activated.Prompt != nil && strings.TrimSpace(activated.Prompt.Instructions) != "" {
			refs = append(refs, fmt.Sprintf("skill:%s@%s#binding:%s@%d", activated.SkillID, activated.SkillVersion, activated.BindingID, activated.BindingRevision))
		}
		for _, action := range activated.Actions {
			if strings.HasPrefix(activated.BindingID, "bundled:") && explicitActions[action.SkillID+"\x00"+action.Name] {
				continue
			}
			if strings.TrimSpace(action.DeploymentID) == "" {
				action.DeploymentID = activation.DeploymentID
			}
			actions = append(actions, action)
		}
		if activated.PreparedRuntime != nil && len(activated.Actions) > 0 {
			preparedRuntime := *activated.PreparedRuntime
			preparedRuntime.Executables = append([]string(nil), activated.PreparedRuntime.Executables...)
			prepared = append(prepared, agentrun.PreparedSkillRuntime{
				DeploymentID: activation.DeploymentID, BindingID: activated.BindingID, BindingRevision: activated.BindingRevision,
				SkillID: activated.SkillID, SkillVersion: activated.SkillVersion, Runtime: preparedRuntime,
			})
		}
	}
	exposed := make(map[string]string, len(actions))
	for _, action := range actions {
		if previous, duplicate := exposed[action.Name]; duplicate {
			return nil, nil, nil, nil, fmt.Errorf("%w: model action %q is exposed by bindings %s and %s", skill.ErrBindingAmbiguous, action.Name, previous, action.BindingID)
		}
		exposed[action.Name] = action.BindingID
	}
	return prompts, actions, prepared, refs, nil
}

// projectUngrantedActions lists the ungranted actions of the activation's
// own bindings. Only bindings with action switches have any: a platform
// binding grants exactly what the platform set.
func projectUngrantedActions(activation *skill.ActivationSnapshot) []capability.UngrantedAction {
	var result []capability.UngrantedAction
	for _, activated := range activation.Skills {
		result = append(result, activated.UngrantedActions...)
	}
	return result
}

// skillPromptReference is the capability handle of a Skill prompt:
// skill:<id>@<version>, plus #binding:<id>@<revision> for a bound prompt.
func skillPromptReference(prompt models.HostedSkillPrompt) string {
	reference := "skill:" + strings.TrimSpace(prompt.SkillID) + "@" + strings.TrimSpace(prompt.Version)
	if strings.TrimSpace(prompt.BindingID) != "" && prompt.BindingRevision > 0 {
		reference += fmt.Sprintf("#binding:%s@%d", strings.TrimSpace(prompt.BindingID), prompt.BindingRevision)
	}
	return reference
}

// kernelManagementBindingID is the single well-known binding identity of a
// kernel-owned management Skill, reconciled for every deployment by the
// embedding host. Other Skills have no canonical identity ("").
func kernelManagementBindingID(skillID, version string) string {
	switch strings.TrimSpace(skillID) {
	case models.AgentManagementSkillID:
		return "bundled:agents"
	case models.ObjectiveManagementSkillID:
		return "bundled:objectives"
	case models.RunbookManagementSkillID:
		return "bundled:runbooks"
	case models.RunManagementSkillID:
		return "bundled:runs"
	case models.SkillManagementSkillID:
		return "bundled:skills@" + strings.TrimSpace(version)
	default:
		return ""
	}
}

// agentTrial binds a trial child: the builder's deployment and definition
// identity (the host's model grant checks it), the drafted persona as the
// Agent instructions, the drafted model, and no actions, workspace tools or
// control tools beyond the final answer.
func (r *loopBindingResolution) agentTrial(ctx context.Context, trial *agentbuilder.AgentTrialContext) (*agentrun.TurnRunnerBinding, error) {
	if r.run.Kind != models.RunKindAgentWork || r.run.ParentRunID == "" || r.run.ParentRunID != trial.ParentRunID {
		return nil, errors.New("agent trial context does not belong to this Run")
	}
	profile := trial.Profile
	r.definition = &kernelagent.AgentDefinition{
		ID: r.definition.ID, Version: r.definition.Version,
		DisplayName: profile.DisplayName, Purpose: profile.Purpose, SystemPrompt: profile.SystemPrompt,
		Personality: profile.Personality, OperatingPrinciples: append([]string(nil), profile.OperatingPrinciples...),
	}
	r.trial = true
	binding := r.identity(r.deployment.ID)
	binding.Model, _ = r.run.Context[agentbuilder.AgentTrialModelContextKey].(string)
	binding.Model = strings.TrimSpace(binding.Model)
	return r.model(ctx, binding, nil, agentrun.PromptContribution{}, false)
}
