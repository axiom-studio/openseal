package modelstep

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/axiom-studio/openseal/pkg/capability"
	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
	"github.com/axiom-studio/openseal/pkg/runtime/steptiming"
)

// Producer is the StepProducer of every model-driven Run: it builds
// one ModelStepRequest per step from the preparer's system and tools plus the
// session path, calls StepHost.ExecuteModelStep and returns the validated
// assistant entry. The loop appends that entry and its tool entries; the
// producer writes only the step's capabilities note (capability_note.go),
// right before it renders the path.
type Producer struct {
	host     agentrun.StepHost
	preparer agentrun.ModelStepPreparer
	sessions models.ModelStepProducerStore
	// Media resolves image parts while rendering the path. A zero value renders
	// every image as "[image omitted: <mediaType>]".
	Media Media
	// Now stamps the capabilities note; nil = time.Now.
	Now func() time.Time
	// cache holds the preparer's request between PlanStepBudget and Produce of
	// one step attempt (key stepId:attempt). Produce removes it.
	cache sync.Map
}

// Media are the image sources of the path renderer.
type Media struct {
	Artifacts models.ArtifactStore
	Content   models.ArtifactContentStore
	// ChatFiles reads tool images kept as files in a Run's chat; nil renders
	// them as unavailable.
	ChatFiles ChatFileReader
	// ImageInput reports whether the model the prepared request resolves to
	// accepts image input (catalog modality). nil = no image input.
	ImageInput func(ctx context.Context, in agentrun.StepInput, req models.ModelStepRequest) bool
}

var (
	_ agentrun.StepProducer = (*Producer)(nil)
	_ StepBudgetPlanner     = (*Producer)(nil)
)

func NewProducer(host agentrun.StepHost, preparer agentrun.ModelStepPreparer, store models.ModelStepProducerStore) (*Producer, error) {
	if host == nil {
		return nil, errors.New("model step producer requires a step host")
	}
	if preparer == nil {
		return nil, errors.New("model step producer requires a model step preparer")
	}
	if store == nil {
		return nil, errors.New("model step producer requires a session store")
	}
	return &Producer{host: host, preparer: preparer, sessions: store}, nil
}

func (p *Producer) Kind() models.StepProducerKind { return models.StepProducerModel }

// modelCredentialSource is a preparer that knows the model credential its
// steps send.
type modelCredentialSource interface {
	ModelCredential() *capability.CredentialReference
}

// ModelCredential is a copy of the model credential the producer's steps
// send, nil when its preparer names none (the host's default).
func (p *Producer) ModelCredential() *capability.CredentialReference {
	source, _ := p.preparer.(modelCredentialSource)
	if source == nil {
		return nil
	}
	return source.ModelCredential()
}

// PlanStepBudget is the step's token reservation on a bounded Run: the
// request's input estimate for every provider attempt plus the host's
// correction message (doubled when compaction is due), against the Run's
// remaining capacity. An unbounded Run plans nothing.
func (p *Producer) PlanStepBudget(ctx context.Context, in agentrun.StepInput) (models.BudgetUsage, error) {
	if err := checkModelStepInput(in); err != nil {
		return models.BudgetUsage{}, err
	}
	if in.Run.Budget == nil {
		return models.BudgetUsage{}, nil
	}
	prepared, err := p.prepare(ctx, in)
	if err != nil {
		return models.BudgetUsage{}, err
	}
	// The budget is planned before the preparers append this step's context
	// (SPEC §3.1 phases 1 and 3), so the first step of a chat sees an empty
	// lane session. It is planned on the system, tools and protocol reserve;
	// Produce validates the full request.
	req, err := p.render(ctx, in, prepared, 0)
	if err != nil {
		return models.BudgetUsage{}, err
	}
	if len(req.Entries) > 0 {
		if err := req.Validate(); err != nil {
			return models.BudgetUsage{}, fmt.Errorf("%w: %w", ErrTurnHostConfiguration, err)
		}
	}
	due := in.Binding != nil && in.Binding.Compactor != nil && in.Binding.Compactor.Due(in)
	input, err := modelStepReservationInput(req, due)
	if err != nil {
		return models.BudgetUsage{}, err
	}
	budget, err := ControlRunBudget(in.Run, in.Step.ID)
	if err != nil {
		return models.BudgetUsage{}, err
	}
	usage, err := planModelStepReservation(budget.Policy, budget.Remaining, input)
	if err != nil {
		return models.BudgetUsage{}, err
	}
	p.cache.Store(modelStepCacheKey(in), prepared)
	return usage, nil
}

// Produce runs the step's model call. Host failures return unchanged (the
// loop maps *TurnHostFailure codes, including TurnHostContextExceeded); a
// result that does not answer the request wraps ErrTurnHostConfiguration.
func (p *Producer) Produce(ctx context.Context, in agentrun.StepInput) (agentrun.StepOutput, error) {
	if err := checkModelStepInput(in); err != nil {
		return agentrun.StepOutput{}, err
	}
	var prepared models.ModelStepRequest
	if cached, ok := p.cache.LoadAndDelete(modelStepCacheKey(in)); ok {
		prepared = cached.(models.ModelStepRequest)
	} else {
		var err error
		start := time.Now()
		if prepared, err = p.prepare(ctx, in); err != nil {
			return agentrun.StepOutput{}, err
		}
		steptiming.Since(ctx, "prepare", start)
	}
	start := time.Now()
	path, err := p.ensureCapabilityNote(ctx, in)
	if err != nil {
		return agentrun.StepOutput{}, err
	}
	in.Path = path
	steptiming.Since(ctx, "capability_note", start)
	start = time.Now()
	req, err := p.request(ctx, in, prepared, modelStepReservedOutput(in))
	if err != nil {
		return agentrun.StepOutput{}, err
	}
	steptiming.Since(ctx, "render", start)
	start = time.Now()
	result, err := p.host.ExecuteModelStep(ctx, req)
	steptiming.Since(ctx, "model_call", start)
	if err != nil {
		return agentrun.StepOutput{}, err
	}
	if err := ValidateModelStepResult(req, result); err != nil {
		return agentrun.StepOutput{}, err
	}
	assistant := result.Assistant
	assistant.Limits = modelStepLimits(result)
	return agentrun.StepOutput{
		ModelProvider: string(result.Model.Provider),
		Model:         result.Model.Model,
		Usage:         TurnUsageFromModelStep(assistant.Usage),
		Assistant:     &assistant,
	}, nil
}

// Frame is what a step's model call is made of, without making it: the
// preparer's request (system, tools, model, routing; no entries) and the
// session path the step renders, after its capabilities note and narrowed to
// the binding's history window. A host that runs the step's model call on
// another machine renders the entries there with this package, from the
// same path.
func (p *Producer) Frame(ctx context.Context, in agentrun.StepInput) (models.ModelStepRequest, *models.AgentSessionPath, error) {
	if err := checkModelStepInput(in); err != nil {
		return models.ModelStepRequest{}, nil, err
	}
	prepared, err := p.prepare(ctx, in)
	if err != nil {
		return models.ModelStepRequest{}, nil, err
	}
	path, err := p.ensureCapabilityNote(ctx, in)
	if err != nil {
		return models.ModelStepRequest{}, nil, err
	}
	if in.Binding != nil {
		path = StepHistory(path, in.Binding.Prompt)
	}
	return prepared, path, nil
}

// ensureCapabilityNote appends the capabilities note the step's current path
// needs, after the step's context and any compaction, so the request rendered
// next shows the current listing. A preparer without a catalog has none. It
// returns the path the request renders: the loop's in.Path (the session as
// the loop last loaded or appended it this step), with the note when one was
// appended.
func (p *Producer) ensureCapabilityNote(ctx context.Context, in agentrun.StepInput) (*models.AgentSessionPath, error) {
	path, err := p.stepPath(ctx, in)
	if err != nil {
		return nil, err
	}
	source, ok := p.preparer.(capabilityListingSource)
	if !ok || in.Mode != agentrun.StepModeNormal {
		return path, nil
	}
	in.Path = path
	appended, err := ensureCapabilityNote(ctx, p.sessions, in, path, source.CapabilityListing(in), p.now())
	if err != nil || appended == nil {
		return path, err
	}
	if next, ok := path.WithAppended(appended.Session, appended.Entries); ok && !appended.Replayed && len(appended.Skipped) == 0 {
		return next, nil
	}
	return p.loadPath(ctx, in)
}

// stepPath is the path the loop handed the step, or the stored one when the
// caller gave none (or one of another session).
func (p *Producer) stepPath(ctx context.Context, in agentrun.StepInput) (*models.AgentSessionPath, error) {
	if in.Path != nil && in.Path.Session != nil && in.Path.Session.ID == in.Session.ID {
		return in.Path, nil
	}
	return p.loadPath(ctx, in)
}

func (p *Producer) loadPath(ctx context.Context, in agentrun.StepInput) (*models.AgentSessionPath, error) {
	defer steptiming.Since(ctx, "load_path", time.Now())
	path, err := p.sessions.LoadAgentSessionPath(ctx, in.Run.Scope, in.Session.ID)
	if err != nil {
		return nil, fmt.Errorf("load session path: %w", err)
	}
	return path, nil
}

func (p *Producer) now() time.Time {
	if p.Now != nil {
		return p.Now().UTC()
	}
	return time.Now().UTC()
}

func checkModelStepInput(in agentrun.StepInput) error {
	if in.Run == nil || in.Step == nil {
		return fmt.Errorf("%w: model step needs a Run and a step", ErrTurnHostConfiguration)
	}
	if in.Session == nil || strings.TrimSpace(in.Session.ID) == "" {
		return fmt.Errorf("%w: model step needs an agent session", ErrTurnHostConfiguration)
	}
	if !in.Mode.Valid() {
		return fmt.Errorf("%w: unknown step mode %q", ErrTurnHostConfiguration, in.Mode)
	}
	if in.Attempt < 0 {
		return fmt.Errorf("%w: negative step attempt", ErrTurnHostConfiguration)
	}
	return nil
}

func modelStepCacheKey(in agentrun.StepInput) string {
	return in.Step.ID + ":" + strconv.Itoa(in.Attempt) + ":" + string(in.Mode)
}

// modelStepFramePreparer is a preparer that can leave the entries out of the
// request. The producer always renders them itself (render), so it asks
// for the frame and skips a render it would replace.
type modelStepFramePreparer interface {
	PrepareModelStepFrame(ctx context.Context, in agentrun.StepInput) (models.ModelStepRequest, error)
}

func (p *Producer) prepare(ctx context.Context, in agentrun.StepInput) (models.ModelStepRequest, error) {
	prepare := p.preparer.PrepareModelStep
	if framer, ok := p.preparer.(modelStepFramePreparer); ok {
		prepare = framer.PrepareModelStepFrame
	}
	req, err := prepare(ctx, in)
	if err != nil {
		return models.ModelStepRequest{}, fmt.Errorf("prepare model step: %w", err)
	}
	return req, nil
}

// request completes the preparer's request for this step: identity, purpose,
// the freshly loaded session path (after this step's context append and
// compaction), the output cap and the preview flag. maxOutput > 0 caps
// MaxOutputTokens at the step's reserved output.
func (p *Producer) request(ctx context.Context, in agentrun.StepInput, prepared models.ModelStepRequest, maxOutput int64) (models.ModelStepRequest, error) {
	req, err := p.render(ctx, in, prepared, maxOutput)
	if err != nil {
		return models.ModelStepRequest{}, err
	}
	if err := req.Validate(); err != nil {
		return models.ModelStepRequest{}, fmt.Errorf("%w: %w", ErrTurnHostConfiguration, err)
	}
	return req, nil
}

// render builds the step's request from the prepared one and the session
// path, without validating it.
func (p *Producer) render(ctx context.Context, in agentrun.StepInput, prepared models.ModelStepRequest, maxOutput int64) (models.ModelStepRequest, error) {
	req := prepared
	req.APIVersion = models.ModelStepAPIVersion
	req.Scope = in.Run.Scope
	req.RunID = in.Run.ID
	req.StepID = in.Step.ID
	req.Attempt = in.Attempt
	req.SessionID = in.Session.ID
	req.SummaryInstruction = ""
	if strings.TrimSpace(req.AgentID) == "" {
		req.AgentID = in.Run.AssignedAgentID
	}
	if in.Binding != nil {
		if req.DefinitionID == "" {
			req.DefinitionID = in.Binding.DefinitionID
		}
		if req.DefinitionVersion == "" {
			req.DefinitionVersion = in.Binding.DefinitionVersion
		}
	}
	req.Purpose = models.ModelStepPurposeStep
	if in.Mode == agentrun.StepModeExplainFailure {
		req.Purpose = models.ModelStepPurposeExplanation
		req.Tools = nil
	}
	req.Stream.AnswerPreview = models.HasTurnAnswerPreview(ctx)
	if maxOutput > 0 && (req.MaxOutputTokens == 0 || maxOutput < req.MaxOutputTokens) {
		req.MaxOutputTokens = maxOutput
	}

	path, err := p.stepPath(ctx, in)
	if err != nil {
		return models.ModelStepRequest{}, err
	}
	rootSessionID := path.RootSessionID()
	if in.Binding != nil {
		path = StepHistory(path, in.Binding.Prompt)
	}
	opts := SessionRenderOptions{
		Artifacts: p.Media.Artifacts, Content: p.Media.Content, Actions: p.sessions,
		ChatFiles: p.Media.ChatFiles, Run: in.Run,
	}
	if in.Binding != nil {
		opts.FullSteps = in.Binding.Prompt.FullSteps
		req.ReasoningSteps = in.Binding.Prompt.FullSteps
	}
	if p.Media.ImageInput != nil {
		opts.ImageInput = p.Media.ImageInput(ctx, in, req)
	}
	entries, err := ProjectSessionPath(ctx, path, opts)
	if err != nil {
		return models.ModelStepRequest{}, fmt.Errorf("render session path: %w", err)
	}
	req.Entries = entries
	req.PromptSessionID = rootSessionID
	if len(req.Tools) > 0 {
		req.Tools = ApplySurfaces(req.Tools, path, req.Entries)
	}
	return req, nil
}

// modelStepReservedOutput is the output reserved for the step on a bounded
// Run (0 = no Run limit).
func modelStepReservedOutput(in agentrun.StepInput) int64 {
	if in.Run.Budget == nil {
		return 0
	}
	reservation, ok := in.Run.BudgetReservations[in.Step.ID]
	if !ok || reservation.Usage.OutputTokens <= 0 {
		return 0
	}
	return reservation.Usage.OutputTokens
}

// modelStepLimits are the kernel-filled limits of the assistant entry. The
// prompt size is the provider's input count when the host made one attempt;
// across attempts InputTokens is a sum, so the render estimate is used.
func modelStepLimits(result models.ModelStepResult) *models.AssistantModelLimits {
	prompt := result.Render.EstimatedInputTokens
	if result.Assistant.Usage.Attempts == 1 && result.Assistant.Usage.InputTokens > 0 {
		prompt = result.Assistant.Usage.InputTokens
	}
	limits := &models.AssistantModelLimits{
		ContextTokens:    result.Model.ContextTokens,
		InputLimitTokens: result.Model.InputLimitTokens,
		PromptTokens:     prompt,
	}
	if *limits == (models.AssistantModelLimits{}) {
		return nil
	}
	return limits
}

// TurnUsageFromModelStep is the turn usage of one model step; attempts
// after the first count as repairs.
func TurnUsageFromModelStep(usage models.ModelStepUsage) models.TurnUsage {
	repairs := 0
	if usage.Attempts > 1 {
		repairs = usage.Attempts - 1
	}
	return models.TurnUsage{
		InputTokens: int(usage.InputTokens), OutputTokens: int(usage.OutputTokens),
		CacheReadTokens: int(usage.CacheReadTokens), CacheWriteTokens: int(usage.CacheWriteTokens),
		Cost: usage.Cost, DurationMS: usage.DurationMS, ProviderDurationMS: usage.ProviderDurationMS,
		RepairAttempts: repairs,
	}
}
