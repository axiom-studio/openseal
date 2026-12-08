package externalconversation

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/axiom-studio/openseal/pkg/capability"
	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/presentation"
	"github.com/axiom-studio/openseal/pkg/skill"
)

type DeliveryHostRequest struct {
	Attachments []DeliveryAttachment                 `json:"attachments,omitempty"`
	Visuals     []DeliveryVisual                     `json:"visuals,omitempty"`
	Endpoint    *models.ExternalConversationEndpoint `json:"endpoint"`
	Adapter     *skill.BoundConversationAdapter      `json:"adapter"`
	Delivery    *models.ExternalConversationDelivery `json:"delivery"`
	Message     *models.ChannelMessage               `json:"message"`
}

// deliveryFailure is a delivery error whose cause is known, recorded with
// its own code and a summary that says what failed instead of the generic
// unconfirmed delivery.
type deliveryFailure struct {
	Code    string
	Summary string
}

func (f *deliveryFailure) Error() string { return f.Summary }

// acceptedUnrecorded is an error recording a delivery the provider already
// accepted. Sending it again would post the message twice, so the delivery
// ends instead of retrying.
type acceptedUnrecorded struct{ err error }

func (e *acceptedUnrecorded) Error() string { return "record accepted delivery: " + e.err.Error() }
func (e *acceptedUnrecorded) Unwrap() error { return e.err }

// alreadyMappedSummary records a provider message that was accepted after
// its channel message was already on the provider as another message.
const alreadyMappedSummary = "Delivered, but this message was already sent here as another provider message."

type AcknowledgementStatus string

const (
	AcknowledgementFound    AcknowledgementStatus = "found"
	AcknowledgementNotFound AcknowledgementStatus = "not_found"
	AcknowledgementUnknown  AcknowledgementStatus = "unknown"
)

type DeliveryAcknowledgement struct {
	Status            AcknowledgementStatus `json:"status"`
	ProviderMessageID string                `json:"providerMessageId,omitempty"`
}

func (a *DeliveryAcknowledgement) Validate() error {
	if a == nil {
		return fmt.Errorf("%w: acknowledgement is required", models.ErrInvalidExternalConversation)
	}
	switch a.Status {
	case AcknowledgementFound:
		if !models.IsValidExternalConversationReference(a.ProviderMessageID, 1024) {
			return fmt.Errorf("%w: found acknowledgement requires a provider message id", models.ErrInvalidExternalConversation)
		}
	case AcknowledgementNotFound, AcknowledgementUnknown:
		if a.ProviderMessageID != "" {
			return fmt.Errorf("%w: unresolved acknowledgement cannot include a provider message id", models.ErrInvalidExternalConversation)
		}
	default:
		return fmt.Errorf("%w: acknowledgement status is invalid", models.ErrInvalidExternalConversation)
	}
	return nil
}

type DeliveryOutcome string

const (
	DeliveryOutcomeDelivered DeliveryOutcome = "delivered"
	DeliveryOutcomeRetry     DeliveryOutcome = "retry"
	DeliveryOutcomeFailed    DeliveryOutcome = "failed"
)

type DeliveryHostResult struct {
	Progress          map[string]interface{} `json:"progress,omitempty"`
	Outcome           DeliveryOutcome        `json:"outcome"`
	ProviderMessageID string                 `json:"providerMessageId,omitempty"`
	RetryAfter        time.Duration          `json:"retryAfter,omitempty"`
	ErrorCode         string                 `json:"errorCode,omitempty"`
	Summary           string                 `json:"summary,omitempty"`
}

func (r *DeliveryHostResult) Validate() error {
	if r == nil || r.RetryAfter < 0 || len(r.ErrorCode) > 128 || len(r.Summary) > 1024 ||
		strings.ContainsAny(r.ErrorCode, "\r\n") || strings.ContainsAny(r.Summary, "\r\n") {
		return fmt.Errorf("%w: invalid delivery host result", models.ErrInvalidExternalConversation)
	}
	if err := models.ValidateExternalConversationConfiguration(r.Progress); err != nil {
		return err
	}
	switch r.Outcome {
	case DeliveryOutcomeDelivered:
		if !models.IsValidExternalConversationReference(r.ProviderMessageID, 1024) || r.ErrorCode != "" || r.RetryAfter != 0 {
			return fmt.Errorf("%w: delivered result is incomplete", models.ErrInvalidExternalConversation)
		}
	case DeliveryOutcomeRetry:
		if r.ProviderMessageID != "" || r.ErrorCode == "" {
			return fmt.Errorf("%w: retry result requires a safe error code", models.ErrInvalidExternalConversation)
		}
	case DeliveryOutcomeFailed:
		if r.ProviderMessageID != "" || r.ErrorCode == "" || r.RetryAfter != 0 {
			return fmt.Errorf("%w: failed result requires a safe error code", models.ErrInvalidExternalConversation)
		}
	default:
		return fmt.Errorf("%w: invalid delivery outcome", models.ErrInvalidExternalConversation)
	}
	return nil
}

// AdapterHost is the only executable provider boundary.
// Adapter code and credential redemption belong to the Skill host. Requests
// carry the exact immutable Skill binding with opaque credential references;
// no secret values enter OpenSeal state or this protocol.
type AdapterHost interface {
	LookupExternalConversationDelivery(
		context.Context,
		DeliveryHostRequest,
	) (*DeliveryAcknowledgement, error)
	DeliverExternalConversation(
		context.Context,
		DeliveryHostRequest,
	) (*DeliveryHostResult, error)
}

type DeliveryWorkerConfig struct {
	AttachmentContent models.ArtifactContentStore
	WorkerID          string
	LeaseDuration     time.Duration
	BaseRetry         time.Duration
	MaximumRetry      time.Duration
}

func (c DeliveryWorkerConfig) normalize() (DeliveryWorkerConfig, error) {
	c.WorkerID = strings.TrimSpace(c.WorkerID)
	if !models.IsValidOpaqueIdentifier(c.WorkerID, 256) {
		return DeliveryWorkerConfig{}, fmt.Errorf("%w: worker id is invalid", models.ErrInvalidExternalConversation)
	}
	if c.LeaseDuration == 0 {
		c.LeaseDuration = time.Minute
	}
	if c.BaseRetry == 0 {
		c.BaseRetry = time.Second
	}
	if c.MaximumRetry == 0 {
		c.MaximumRetry = 5 * time.Minute
	}
	if c.LeaseDuration <= 0 || c.BaseRetry <= 0 || c.MaximumRetry < c.BaseRetry {
		return DeliveryWorkerConfig{}, fmt.Errorf("%w: worker durations are invalid", models.ErrInvalidExternalConversation)
	}
	return c, nil
}

type DeliveryWorker struct {
	store    models.ExternalConversationStore
	resolver AdapterResolver
	host     AdapterHost
	config   DeliveryWorkerConfig
	now      func() time.Time
}

func NewDeliveryWorker(
	store models.ExternalConversationStore,
	resolver AdapterResolver,
	host AdapterHost,
	config DeliveryWorkerConfig,
	opts ...models.ServiceOption,
) (*DeliveryWorker, error) {
	if store == nil || resolver == nil || host == nil {
		return nil, errors.New("external conversation store, adapter resolver, and host are required")
	}
	normalized, err := config.normalize()
	if err != nil {
		return nil, err
	}
	return &DeliveryWorker{
		store: store, resolver: resolver, host: host, config: normalized, now: models.ClockFrom(opts),
	}, nil
}

func (w *DeliveryWorker) ProcessOne(ctx context.Context, scope models.Scope) (*models.ExternalConversationDelivery, error) {
	if w == nil || w.store == nil || w.resolver == nil || w.host == nil {
		return nil, errors.New("external conversation delivery worker is not configured")
	}
	now := w.now().UTC()
	delivery, err := w.store.ClaimExternalConversationDelivery(ctx, scope, w.config.WorkerID, now, w.config.LeaseDuration)
	if err != nil || delivery == nil {
		return delivery, err
	}
	if err := w.deliver(ctx, delivery); err != nil {
		var accepted *acceptedUnrecorded
		if errors.As(err, &accepted) {
			if saveErr := w.markFailed(ctx, delivery, "accepted_unrecorded", "The provider accepted this delivery, but it could not be recorded."); saveErr != nil {
				return nil, saveErr
			}
			return delivery, err
		}
		code, summary := "", ""
		var failure *deliveryFailure
		if errors.As(err, &failure) {
			code, summary = failure.Code, strings.Join(strings.Fields(failure.Summary), " ")
			if len(summary) > 1024 {
				summary = summary[:1021] + "..."
			}
		}
		if saveErr := w.recordFailure(ctx, delivery, err, code, summary, 0); saveErr != nil {
			return nil, saveErr
		}
		return delivery, err
	}
	return delivery, nil
}

func (w *DeliveryWorker) deliver(ctx context.Context, delivery *models.ExternalConversationDelivery) error {
	if delivery.Status != models.ExternalConversationDeliveryLeased || delivery.LeaseOwner != w.config.WorkerID {
		return models.ErrExternalConversationLeaseLost
	}
	endpoint, adapter, err := w.resolve(ctx, delivery)
	if err != nil {
		return err
	}
	message, err := w.store.GetChannelMessage(ctx, delivery.Scope, delivery.ConversationID, delivery.ChannelMessageID)
	if err != nil {
		return err
	}
	if message == nil || message.Historical || message.Audience.Kind != models.ConversationAudienceChannel {
		return fmt.Errorf("%w: canonical delivery message is unavailable", models.ErrInvalidExternalConversation)
	}
	if preview, ok := externalAnswerStreamPreview(delivery); ok {
		// Once the committed reply is queued it owns the streamed message, so a
		// late provisional edit must not overwrite it.
		final, err := w.store.GetExternalConversationDelivery(ctx, delivery.Scope,
			stableExternalConversationID(delivery.Scope, delivery.EndpointID, "delivery", externalConversationReplyKey(delivery.Correlation.ID)))
		if err != nil {
			return err
		}
		if final != nil {
			return w.markFailed(ctx, delivery, "answer_superseded", "The committed reply replaced this preview.")
		}
		// The trigger message only anchors a preview; its provisional text is
		// the body, with no references or files. A Team member's preview
		// speaks as that member.
		sender := endpoint.DeploymentID
		if agent, _ := delivery.Parameters[externalAnswerStreamAgentParameter].(string); agent != "" {
			sender = agent
		}
		message = &models.ChannelMessage{
			ID: message.ID, Scope: message.Scope, ConversationID: message.ConversationID, Sequence: message.Sequence,
			Sender: models.ConversationParticipant{Type: models.ConversationParticipantAgent, ID: sender},
			Intent: models.MessageIntentAnswer, Content: preview, Audience: message.Audience,
			ThreadRootID: message.ThreadRootID, ReplyToMessageID: message.ID, CreatedAt: message.CreatedAt,
		}
	}
	message = withRoutineReportHeader(delivery, message)
	// A channel gets the text without visual blocks or their placeholders;
	// the visuals themselves go as the request's visuals, where it shows them
	// and checks them for credential-like fields, never on the message.
	if len(presentation.ParseAnswer(message.Content)) > 0 || message.Visual != nil {
		plain := *message
		plain.Content = presentation.PlainAnswer(message.Content)
		plain.Visual = nil
		message = &plain
	}
	deliveryEndpoint := models.CloneExternalConversationEndpoint(endpoint)
	if origin := strings.TrimSpace(delivery.ExternalConversationID); origin != "" {
		deliveryEndpoint.Address = origin
	} else if strings.TrimSpace(deliveryEndpoint.Address) == "" {
		return fmt.Errorf("%w: installation-wide endpoint delivery requires the originating conversation", models.ErrInvalidExternalConversation)
	}
	effectiveDelivery := models.CloneExternalConversationDelivery(delivery)
	// Keep the durable intent and receipt intact; execution uses the currently
	// reviewed connection, including when setup changed while this was queued.
	effectiveDelivery.Adapter = externalConversationResolvedAdapterReference(adapter)
	effectiveDelivery.EndpointRevision = endpoint.Revision
	deliveryEndpoint.Adapter = effectiveDelivery.Adapter
	request := DeliveryHostRequest{
		Endpoint: deliveryEndpoint, Adapter: adapter, Delivery: effectiveDelivery, Message: message,
	}
	deliveredSummary, err := w.attachArtifacts(ctx, delivery, adapter, message, &request)
	if err != nil {
		return err
	}
	// Typing/progress indicators are ephemeral state, not durable messages.
	// Provider message lookup cannot prove their delivery and can turn a harmless
	// retry into a permanent endpoint conflict, so replay them directly with the
	// same idempotency key.
	if delivery.Attempt > 1 && adapter.Adapter.Delivery.SupportsAcknowledgementLookup &&
		delivery.Operation != capability.ConversationDeliveryTypingIndicator {
		acknowledgement, lookupErr := w.host.LookupExternalConversationDelivery(ctx, request)
		if lookupErr == nil {
			if validateErr := acknowledgement.Validate(); validateErr != nil {
				return validateErr
			}
			if acknowledgement.Status == AcknowledgementFound {
				return w.recordAccepted(ctx, delivery, acknowledgement.ProviderMessageID, deliveredSummary)
			}
		}
		// Lookup failure or an unknown acknowledgement does not abandon the
		// durable item. The declared idempotency key is reused for safe replay.
	}
	result, err := w.host.DeliverExternalConversation(ctx, request)
	if err != nil {
		return err
	}
	if err := result.Validate(); err != nil {
		return err
	}
	if result.Progress != nil {
		delivery.Progress = maps.Clone(result.Progress)
	}
	switch result.Outcome {
	case DeliveryOutcomeDelivered:
		return w.recordAccepted(ctx, delivery, result.ProviderMessageID, deliveredSummary)
	case DeliveryOutcomeRetry:
		if result.RetryAfter > 0 && !adapter.Adapter.Delivery.SupportsRetryAfter {
			return fmt.Errorf("%w: adapter returned undeclared retry-after", models.ErrInvalidExternalConversation)
		}
		return w.recordFailure(ctx, delivery, errors.New("adapter requested retry"), result.ErrorCode, result.Summary, result.RetryAfter)
	case DeliveryOutcomeFailed:
		return w.markFailed(ctx, delivery, result.ErrorCode, result.Summary)
	default:
		return models.ErrInvalidExternalConversation
	}
}

// attachArtifacts adds the files and visuals message carries to request, as
// the adapter's features allow. Files ride on a new message only; a visual
// also rides on edits: the one that finishes a streamed answer and the one
// that refreshes a card after an answer. It returns the
// delivered summary that records a visual left out.
func (w *DeliveryWorker) attachArtifacts(
	ctx context.Context,
	delivery *models.ExternalConversationDelivery,
	adapter *skill.BoundConversationAdapter,
	message *models.ChannelMessage,
	request *DeliveryHostRequest,
) (string, error) {
	send := delivery.Operation == capability.ConversationDeliveryMessageSend
	takesFiles := send && containsConversationFeature(adapter.Adapter.Features, capability.ConversationFeatureAttachments)
	showsVisuals := (send || delivery.Operation == capability.ConversationDeliveryMessageUpdate) &&
		containsConversationFeature(adapter.Adapter.Features, capability.ConversationFeatureVisuals)
	if !takesFiles && !showsVisuals {
		return "", nil
	}
	catalog, _ := w.store.(models.ArtifactStore)
	files, visuals, err := externalDeliveryFiles(ctx, catalog, delivery.Scope, message)
	if err != nil {
		return "", err
	}
	if takesFiles {
		if request.Attachments, err = externalDeliveryAttachments(ctx, w.config.AttachmentContent, delivery.Scope, files); err != nil {
			return "", err
		}
	}
	if !showsVisuals {
		if len(visuals) > 0 {
			return visualsLeftOutSummary, nil
		}
		return "", nil
	}
	shown, leftOut, err := externalDeliveryVisuals(ctx, w.config.AttachmentContent, w.store, message, visuals)
	if err != nil {
		return "", err
	}
	request.Visuals = shown
	if leftOut > 0 {
		return visualsUnsafeSummary, nil
	}
	return "", nil
}

func (w *DeliveryWorker) resolve(
	ctx context.Context,
	delivery *models.ExternalConversationDelivery,
) (*models.ExternalConversationEndpoint, *skill.BoundConversationAdapter, error) {
	endpoint, err := w.store.GetExternalConversationEndpoint(ctx, delivery.Scope, delivery.EndpointID)
	if err != nil {
		return nil, nil, err
	}
	if !externalConversationSnapshotMatchesEndpoint(endpoint, delivery.Scope, delivery.EndpointID, delivery.EndpointRevision,
		delivery.Adapter, delivery.ExternalConversationID) {
		return nil, nil, models.ErrExternalConversationConflict
	}
	ref := delivery.Adapter
	adapter, err := w.resolver.ResolveConversationAdapterBinding(
		ctx, skill.ScopeReference{Kind: delivery.Scope.Kind, ID: delivery.Scope.ID}, endpoint.DeploymentID,
		ref.BindingID, ref.AdapterID,
	)
	if err != nil || !externalConversationSnapshotMatchesBinding(endpoint, ref, adapter) {
		return nil, nil, models.ErrExternalConversationConflict
	}
	if !containsConversationDeliveryOperation(adapter.Adapter.Delivery.Operations, delivery.Operation) {
		return nil, nil, fmt.Errorf("%w: delivery operation is no longer available", models.ErrExternalConversationConflict)
	}
	return endpoint, adapter, nil
}

// recordAccepted records a delivery the provider accepted. Any failure to
// record it is acceptedUnrecorded: the provider already has the message.
func (w *DeliveryWorker) recordAccepted(
	ctx context.Context,
	delivery *models.ExternalConversationDelivery,
	providerMessageID, summary string,
) error {
	if err := w.markDelivered(ctx, delivery, providerMessageID, summary); err != nil {
		return &acceptedUnrecorded{err: err}
	}
	return nil
}

func (w *DeliveryWorker) markDelivered(
	ctx context.Context,
	delivery *models.ExternalConversationDelivery,
	providerMessageID, summary string,
) error {
	now := w.now().UTC()
	if externalDeliveryMapsMessage(delivery) {
		mapping := &models.ExternalMessageMapping{
			Scope: delivery.Scope, EndpointID: delivery.EndpointID, Direction: models.ExternalMessageOutbound,
			ExternalMessageID: providerMessageID, ConversationID: delivery.ConversationID, ChannelMessageID: delivery.ChannelMessageID,
			Revision: 1, CreatedAt: now, UpdatedAt: now,
		}
		if err := w.store.SaveExternalMessageMapping(ctx, mapping, 0); err != nil {
			if !errors.Is(err, models.ErrExternalConversationConflict) {
				return err
			}
			current, getErr := w.store.GetExternalMessageMapping(
				ctx, delivery.Scope, delivery.EndpointID, models.ExternalMessageOutbound, providerMessageID,
			)
			if getErr != nil {
				return getErr
			}
			// The provider holds this message either way. Another provider
			// message already maps the channel message (or this provider
			// message maps another one), so this one stays unmapped and the
			// delivery ends as delivered rather than sending it again.
			if current == nil || current.ConversationID != delivery.ConversationID ||
				current.ChannelMessageID != delivery.ChannelMessageID {
				summary = alreadyMappedSummary
			}
		}
	}
	next := models.CloneExternalConversationDelivery(delivery)
	next.Status = models.ExternalConversationDeliveryDelivered
	next.ProviderMessageID = providerMessageID
	next.LeaseOwner, next.LeaseExpiresAt = "", time.Time{}
	next.ErrorCode, next.Summary = "", summary
	next.DeliveredAt, next.UpdatedAt = now, now
	next.Revision++
	if err := next.Validate(); err != nil {
		return err
	}
	if err := w.store.SaveExternalConversationDelivery(ctx, next, delivery.Revision, w.config.WorkerID); err != nil {
		return err
	}
	*delivery = *next
	return nil
}

// externalDeliveryMapsMessage reports whether delivery puts its canonical
// channel message on the provider, so its provider message becomes that
// message's outbound mapping. An endpoint holds one such provider message per
// channel message.
//
// Ephemeral status acknowledgements identify a thread, not a message.
// Recording them as outbound messages collides with earlier progress or reply
// mappings that share the thread timestamp. A streamed preview's message is
// mapped by the committed reply that finishes it, and a deleted message needs
// no mapping. A reaction belongs to an already mapped message and maps
// nothing new.
func externalDeliveryMapsMessage(delivery *models.ExternalConversationDelivery) bool {
	if _, preview := externalAnswerStreamPreview(delivery); preview {
		return false
	}
	return delivery.Operation == capability.ConversationDeliveryMessageSend ||
		delivery.Operation == capability.ConversationDeliveryMessageUpdate
}

func (w *DeliveryWorker) markFailed(
	ctx context.Context,
	delivery *models.ExternalConversationDelivery,
	code, summary string,
) error {
	now := w.now().UTC()
	next := models.CloneExternalConversationDelivery(delivery)
	next.Status = models.ExternalConversationDeliveryFailed
	next.LeaseOwner, next.LeaseExpiresAt = "", time.Time{}
	next.ErrorCode, next.Summary = code, summary
	next.UpdatedAt = now
	next.Revision++
	if err := next.Validate(); err != nil {
		return err
	}
	if err := w.store.SaveExternalConversationDelivery(ctx, next, delivery.Revision, w.config.WorkerID); err != nil {
		return err
	}
	*delivery = *next
	return nil
}

func (w *DeliveryWorker) recordFailure(
	ctx context.Context,
	delivery *models.ExternalConversationDelivery,
	processingErr error,
	code, summary string,
	retryAfter time.Duration,
) error {
	now := w.now().UTC()
	next := models.CloneExternalConversationDelivery(delivery)
	next.LeaseOwner, next.LeaseExpiresAt = "", time.Time{}
	if code == "" {
		code = externalConversationDeliveryErrorCode(processingErr)
	}
	if summary == "" {
		summary = "The Skill adapter could not confirm delivery."
	}
	next.ErrorCode, next.Summary = code, summary
	next.UpdatedAt = now
	next.Revision++
	if next.Attempt >= next.MaximumAttempts {
		next.Status = models.ExternalConversationDeliveryFailed
	} else {
		next.Status = models.ExternalConversationDeliveryRetry
		delay := exponentialExternalConversationRetry(w.config.BaseRetry, w.config.MaximumRetry, next.Attempt)
		if retryAfter > 0 {
			if retryAfter > w.config.MaximumRetry {
				retryAfter = w.config.MaximumRetry
			}
			delay = retryAfter
		}
		next.AvailableAt = now.Add(delay)
	}
	if err := next.Validate(); err != nil {
		return err
	}
	if err := w.store.SaveExternalConversationDelivery(ctx, next, delivery.Revision, w.config.WorkerID); err != nil {
		return err
	}
	*delivery = *next
	return nil
}

func externalConversationDeliveryErrorCode(err error) string {
	switch {
	case errors.Is(err, models.ErrExternalConversationConflict):
		return "endpoint_or_adapter_conflict"
	case errors.Is(err, models.ErrInvalidExternalConversation):
		return "invalid_delivery"
	default:
		return "adapter_delivery_unconfirmed"
	}
}
