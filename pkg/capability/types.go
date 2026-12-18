// Package capability defines portable, dependency-free skill contracts.
package capability

import (
	"encoding/json"
	"time"
)

type RiskLevel string

const (
	RiskLevelRead        RiskLevel = "read"
	RiskLevelWrite       RiskLevel = "write"
	RiskLevelExternal    RiskLevel = "external"
	RiskLevelProduction  RiskLevel = "production"
	RiskLevelDestructive RiskLevel = "destructive"
)

// Rank orders risk levels from read (0) to destructive (4). A level that is
// not one of these ranks -1.
func (r RiskLevel) Rank() int {
	switch r {
	case RiskLevelRead:
		return 0
	case RiskLevelWrite:
		return 1
	case RiskLevelExternal:
		return 2
	case RiskLevelProduction:
		return 3
	case RiskLevelDestructive:
		return 4
	default:
		return -1
	}
}

// RankUnknownHighest is Rank, except that a level that is not one of the five
// ranks above destructive, so an unknown risk never fits under a ceiling.
func (r RiskLevel) RankUnknownHighest() int {
	if rank := r.Rank(); rank >= 0 {
		return rank
	}
	return 5
}

type SideEffect string

const (
	SideEffectNone        SideEffect = "none"
	SideEffectRead        SideEffect = "read"
	SideEffectWrite       SideEffect = "write"
	SideEffectExternal    SideEffect = "external"
	SideEffectDestructive SideEffect = "destructive"
)

type IdempotencyMode string

const (
	IdempotencyNone      IdempotencyMode = "none"
	IdempotencySupported IdempotencyMode = "supported"
	IdempotencyRequired  IdempotencyMode = "required"
)

type CredentialRequirement struct {
	Name     string             `json:"name"`
	Kind     string             `json:"kind"`
	Optional bool               `json:"optional,omitempty"`
	OAuth2   *OAuth2Requirement `json:"oauth2,omitempty"`
}

// CredentialReference is an opaque binding identifier. Resolved values must
// never be placed in definitions, model catalogs, prompts, or activity events.
type CredentialReference struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// CredentialBindingChoice is a secret-safe, operator-facing option for one
// authorized opaque credential reference. Hosts resolve the reference out of
// band; neither the reference nor its display label is model catalog input.
type CredentialBindingChoice struct {
	Reference   CredentialReference `json:"reference"`
	DisplayName string              `json:"displayName"`
	// BindingKeys identifies deployment credential slots this choice may fill.
	// An empty list preserves the canonical Skill behavior where the reference
	// kind itself is the binding key.
	BindingKeys []string `json:"bindingKeys,omitempty"`
	// OAuth2 is a non-secret host attestation about the connection identified
	// by Reference. Tokens, client credentials, and provider payloads never
	// cross this contract.
	OAuth2 *OAuth2GrantSummary `json:"oauth2,omitempty"`
	// ExternalIdentity contains only operator-visible routing identity that a
	// host has verified for this credential. It lets clients compose placement
	// without asking people to copy opaque provider identifiers. It is context
	// data and must never become model catalog or prompt input.
	ExternalIdentity *CredentialExternalIdentity `json:"externalIdentity,omitempty"`
}

// CredentialExternalIdentity is the minimal provider-neutral identity needed
// to place an integration backed by an authorized credential.
type CredentialExternalIdentity struct {
	InstallationID string `json:"installationId,omitempty"`
	ApplicationID  string `json:"applicationId,omitempty"`
	DisplayName    string `json:"displayName,omitempty"`
}

type ActionRetryPolicy struct {
	MaxAttempts    int      `json:"maxAttempts"`
	InitialBackoff Duration `json:"initialBackoff,omitempty"`
	MaxBackoff     Duration `json:"maxBackoff,omitempty"`
}

// ActionEvidenceRequirement declares a successful preparatory action that
// must already exist in the same Run before this action may be proposed. The
// kernel verifies durable action history; model-authored summaries and review
// facts never satisfy the requirement.
type ActionEvidenceRequirement struct {
	Action            string   `json:"action"`
	MatchingArguments []string `json:"matchingArguments,omitempty"`
}

// ExternalOperationPolicy controls whether an Action may claim a durable,
// cross-Run receipt for an externally observable business operation. Empty is
// the legacy-compatible optional policy for external side effects.
type ExternalOperationPolicy string

const (
	ExternalOperationForbidden ExternalOperationPolicy = "forbidden"
	ExternalOperationOptional  ExternalOperationPolicy = "optional"
	ExternalOperationRequired  ExternalOperationPolicy = "required"
)

type Duration time.Duration

func (d Duration) Duration() time.Duration { return time.Duration(d) }

type Action struct {
	Name                    string                  `json:"name"`
	Description             string                  `json:"description"`
	InputSchema             map[string]interface{}  `json:"inputSchema"`
	OutputSchema            map[string]interface{}  `json:"outputSchema,omitempty"`
	SideEffect              SideEffect              `json:"sideEffect"`
	Risk                    RiskLevel               `json:"risk"`
	Permissions             []string                `json:"permissions,omitempty"`
	Credentials             []CredentialRequirement `json:"credentials,omitempty"`
	Timeout                 Duration                `json:"timeout,omitempty"`
	Retry                   ActionRetryPolicy       `json:"retry"`
	Idempotency             IdempotencyMode         `json:"idempotency"`
	ExternalOperationPolicy ExternalOperationPolicy `json:"externalOperationPolicy,omitempty"`
	DryRunAction            string                  `json:"dryRunAction,omitempty"`
	CompensationAction      string                  `json:"compensationAction,omitempty"`
	// FinalizerAction releases temporary resources acquired by this action
	// when its owning Run reaches any terminal state. The finalizer receives
	// same-named values projected from the succeeded action output first and
	// its persisted non-secret arguments second.
	FinalizerAction      string              `json:"finalizerAction,omitempty"`
	EmittedArtifactTypes []string            `json:"emittedArtifactTypes,omitempty"`
	EmittedEventTypes    []string            `json:"emittedEventTypes,omitempty"`
	Transport            *TransportReference `json:"transport,omitempty"`
	// SemanticArguments maps portable roles such as "target", "body", or
	// "artifact" to exact input-schema property names. Product surfaces use
	// these roles to compose actions without guessing connector-specific fields.
	SemanticArguments map[string]string           `json:"semanticArguments,omitempty"`
	RequiredEvidence  []ActionEvidenceRequirement `json:"requiredEvidence,omitempty"`
	// Review declares an action-level review floor. ActionReviewAlways keeps
	// an explicit human approval for every invocation in every conversation
	// approval mode, including skip, regardless of standing grants, approval
	// thresholds, or approval-timeout auto-approval.
	Review ActionReview `json:"review,omitempty"`
	// Repeatable marks a write whose identical repeat is an ordinary next step
	// rather than a duplicate, such as clicking "Next page" again in a live
	// browser. The kernel's repeat guard treats such a write as stateful: it is
	// never suppressed as already done, and its success resets other repeat
	// keys. Only sideEffect write may set it; external and destructive actions
	// (payments, sends, deletions) always stay strict.
	Repeatable bool `json:"repeatable,omitempty"`
	// Supersedes marks a read whose result is the whole current state of
	// something, such as a page snapshot of one browser tab: a later
	// successful result with the same key replaces it. The kernel then shows
	// the model only the newest such result verbatim and a one-line stub for
	// each older one. Only sideEffect none or read may set it, or a write
	// whose supersession is ImagesOnly.
	Supersedes *ResultSupersession `json:"supersedes,omitempty"`
	// LatencySensitive marks an action that is called step after step while
	// a person watches, such as driving a screen: the model step right after
	// a call of it asks for the provider's fastest service tier, because the
	// person waits on every step and each one is short.
	LatencySensitive bool `json:"latencySensitive,omitempty"`
	// HostOnly marks an action the host performs as a nested host call
	// (NestedHostActionRequest with SkillVersion) and that is never offered
	// to the model. It is governed, approved and grantable in a routine's
	// brief like any other action.
	HostOnly bool `json:"hostOnly,omitempty"`
}

// ResultSupersession says which results of one action replace each other.
// KeyFields are top-level fields of the action's output: two succeeded
// results whose output has the same values for all of them describe the same
// thing, and the later one supersedes the earlier one. The key is read from
// the output, not the input, because the host may resolve what a call
// describes (a browser snapshot without a tab reads the tab in front, and
// its output names that tab). A result whose output lacks any key field
// neither supersedes nor is superseded.
//
// Group lets several actions of one skill replace each other's results,
// such as a screenshot and a click that returns a picture of the screen
// after it: actions declaring the same Group share it. Without one, only
// the action's own results replace each other.
//
// ImagesOnly replaces only a result's images: a superseded result keeps
// its text and JSON, and its images become a one-line note. A result with
// no image takes no part. A write may declare it, since the record of
// what it did stays in the conversation.
type ResultSupersession struct {
	KeyFields  []string `json:"keyFields"`
	Group      string   `json:"group,omitempty"`
	ImagesOnly bool     `json:"imagesOnly,omitempty"`
}

// ResultProgressField names an action output's optional statement of
// whether the call got anywhere: ResultProgressNone when it showed or did
// nothing new (a screenshot of an unchanged screen, a closer look at part
// of it, a click with no visible effect), ResultProgressMoved when it only
// moved the view along (a scroll), which neither counts as progress nor
// breaks a run of calls without it. Left out, the call made progress. The
// run loop tells a Run whose calls stop making progress that it seems
// stuck, whatever the tool.
const (
	ResultProgressField = "progress"
	ResultProgressNone  = "none"
	ResultProgressMoved = "moved"
)

// MaxResultSupersessionKeyFields bounds ResultSupersession.KeyFields.
const MaxResultSupersessionKeyFields = 4

// Clone returns a deep copy; nil stays nil.
func (s *ResultSupersession) Clone() *ResultSupersession {
	if s == nil {
		return nil
	}
	return &ResultSupersession{KeyFields: append([]string(nil), s.KeyFields...), Group: s.Group, ImagesOnly: s.ImagesOnly}
}

// ActionReview is a manifest-declared review floor for one Action. Empty
// leaves review to the action policy and the conversation approval mode.
type ActionReview string

const (
	// ActionReviewAlways requires explicit approval for every invocation.
	ActionReviewAlways ActionReview = "always"
)

// AlwaysReview reports whether every invocation of the action must cross an
// explicit approval checkpoint.
func (a Action) AlwaysReview() bool {
	return a.Review == ActionReviewAlways
}

type TransportReference struct {
	Kind      string                       `json:"kind"`
	Endpoint  string                       `json:"endpoint,omitempty"`
	Arguments map[string]TransportArgument `json:"arguments,omitempty"`
}

// TransportArgument deterministically projects a model-visible action input
// or a compiler-provided literal into the transport-specific call envelope.
// Credentials are deliberately resolved and passed out of band.
type TransportArgument struct {
	SourceArgument string      `json:"sourceArgument,omitempty"`
	Literal        interface{} `json:"literal,omitempty"`
}

type PromptModule struct {
	Instructions           string                  `json:"instructions"`
	AlwaysActive           bool                    `json:"alwaysActive,omitempty"`
	UserInvocable          bool                    `json:"userInvocable"`
	DisableModelInvocation bool                    `json:"disableModelInvocation,omitempty"`
	AllowedTools           []string                `json:"allowedTools,omitempty"`
	Credentials            []CredentialRequirement `json:"credentials,omitempty"`
}

type ConversationEndpointMode string

const (
	ConversationEndpointChannel ConversationEndpointMode = "channel"
	ConversationEndpointDirect  ConversationEndpointMode = "direct"
)

type ConversationAdapterFeature string

const (
	ConversationFeatureThreads        ConversationAdapterFeature = "threads"
	ConversationFeatureMentions       ConversationAdapterFeature = "mentions"
	ConversationFeatureAttachments    ConversationAdapterFeature = "attachments"
	ConversationFeatureReactions      ConversationAdapterFeature = "reactions"
	ConversationFeatureEdits          ConversationAdapterFeature = "edits"
	ConversationFeatureDeletes        ConversationAdapterFeature = "deletes"
	ConversationFeatureTyping         ConversationAdapterFeature = "typing"
	ConversationFeatureContextHistory ConversationAdapterFeature = "context_history"
	// ConversationFeatureVisuals declares that the provider can show an
	// answer's visual (a presentation surface) natively. Its sends and edits
	// (the one that finishes a streamed answer, the one that refreshes a card
	// after an answer) carry the visual in the delivery request's visuals
	// field; without it a visual is left out of the channel.
	ConversationFeatureVisuals ConversationAdapterFeature = "visuals"
)

const ConversationAdapterProtocolV1 = "openseal.conversation.adapter/v1"

const (
	ConversationEventMessageReceived   = "conversation.message.received"
	ConversationEventMessageUpdated    = "conversation.message.updated"
	ConversationEventMessageDeleted    = "conversation.message.deleted"
	ConversationEventReactionAdded     = "conversation.reaction.added"
	ConversationEventReactionRemoved   = "conversation.reaction.removed"
	ConversationEventParticipantJoined = "conversation.participant.joined"
	ConversationEventParticipantLeft   = "conversation.participant.left"
	ConversationEventApprovalDecided   = "conversation.approval.decided"
	// ConversationEventCardInteracted is a person's answer to an interactive
	// component of a visual the provider showed (a choice, button, quiz,
	// poll or form). Only adapters with ConversationFeatureVisuals declare
	// it.
	ConversationEventCardInteracted = "conversation.card.interacted"
)

type ConversationDeliveryOperation string

const (
	ConversationDeliveryMessageSend     ConversationDeliveryOperation = "message.send"
	ConversationDeliveryMessageUpdate   ConversationDeliveryOperation = "message.update"
	ConversationDeliveryMessageDelete   ConversationDeliveryOperation = "message.delete"
	ConversationDeliveryReactionAdd     ConversationDeliveryOperation = "reaction.add"
	ConversationDeliveryReactionRemove  ConversationDeliveryOperation = "reaction.remove"
	ConversationDeliveryTypingIndicator ConversationDeliveryOperation = "typing.set"
)

type ConversationDeliveryOrdering string

const (
	ConversationDeliveryOrderEndpoint     ConversationDeliveryOrdering = "endpoint"
	ConversationDeliveryOrderConversation ConversationDeliveryOrdering = "conversation"
	ConversationDeliveryOrderThread       ConversationDeliveryOrdering = "thread"
)

// ConversationDeliveryCapabilities declares the guarantees supplied by the
// Skill-owned delivery implementation. OpenSeal uses these facts to choose a
// safe outbox strategy instead of inferring provider behavior.
type ConversationDeliveryCapabilities struct {
	Operations                    []ConversationDeliveryOperation `json:"operations"`
	Ordering                      ConversationDeliveryOrdering    `json:"ordering"`
	Idempotency                   IdempotencyMode                 `json:"idempotency"`
	SupportsAcknowledgementLookup bool                            `json:"supportsAcknowledgementLookup,omitempty"`
	SupportsRetryAfter            bool                            `json:"supportsRetryAfter,omitempty"`
}

// ConversationAdapterTransport identifies Skill-owned executable adapter
// entrypoints. A generic host invokes these entrypoints; provider-specific code
// remains part of the Skill package rather than the host or kernel.
type ConversationAdapterTransport struct {
	Kind                string   `json:"kind"`
	IngressEndpoint     string   `json:"ingressEndpoint"`
	DeliveryEndpoint    string   `json:"deliveryEndpoint"`
	IngressCredentials  []string `json:"ingressCredentials,omitempty"`
	DeliveryCredentials []string `json:"deliveryCredentials,omitempty"`
}

// ConversationDestinationDiscovery declares how a host can enumerate one
// class of destinations through a read-only Skill action. The action remains
// governed by the normal Skill binding and credential contract; this mapping
// only gives product surfaces a deterministic, provider-neutral projection of
// its result. Paths use dot-separated object keys and are relative to either
// the action output (ItemsPath, NextCursorPath) or one item (the remaining
// paths).
type ConversationDestinationDiscovery struct {
	Action                    string                   `json:"action"`
	Mode                      ConversationEndpointMode `json:"mode"`
	ItemsPath                 string                   `json:"itemsPath"`
	IDPath                    string                   `json:"idPath"`
	DisplayNamePath           string                   `json:"displayNamePath"`
	DescriptionPath           string                   `json:"descriptionPath,omitempty"`
	InstallationIDPath        string                   `json:"installationIdPath,omitempty"`
	ApplicationIDPath         string                   `json:"applicationIdPath,omitempty"`
	ConnectionDisplayNamePath string                   `json:"connectionDisplayNamePath,omitempty"`
	CursorArgument            string                   `json:"cursorArgument,omitempty"`
	LimitArgument             string                   `json:"limitArgument,omitempty"`
	QueryArgument             string                   `json:"queryArgument,omitempty"`
	NextCursorPath            string                   `json:"nextCursorPath,omitempty"`
}

// ConversationSubjectEvidence identifies the canonical externalConversationId
// in one successful governed Skill action output. SubjectPath uses bounded,
// dot-separated object keys relative to that output; it does not traverse arrays
// or accept a projection supplied by the caller. This declaration grants no
// permissions or credentials, and does not interpret opaque event subjects.
type ConversationSubjectEvidence struct {
	Action      string `json:"action"`
	SubjectPath string `json:"subjectPath"`
}

// ConversationAdapter declares one provider adapter supplied by a Skill.
// Inbound payload normalization and outbound delivery are not model tools.
// Credentials are resolved out of band from the exact Skill binding.
type ConversationAdapter struct {
	ProtocolVersion      string                             `json:"protocolVersion"`
	Name                 string                             `json:"name"`
	Description          string                             `json:"description"`
	Provider             string                             `json:"provider"`
	EndpointModes        []ConversationEndpointMode         `json:"endpointModes"`
	InboundEventTypes    []string                           `json:"inboundEventTypes"`
	Features             []ConversationAdapterFeature       `json:"features,omitempty"`
	Credentials          []CredentialRequirement            `json:"credentials,omitempty"`
	DestinationDiscovery []ConversationDestinationDiscovery `json:"destinationDiscovery,omitempty"`
	SubjectEvidence      []ConversationSubjectEvidence      `json:"subjectEvidence,omitempty"`
	Delivery             ConversationDeliveryCapabilities   `json:"delivery"`
	Transport            ConversationAdapterTransport       `json:"transport"`
}

const CallbackAdapterProtocolV1 = "openseal.callback.adapter/v1"

const CallbackEventApprovalDecided = "approval.decided"

// CallbackAdapterTransport identifies the Skill-owned verifier and
// normalizer for an inbound provider callback. Credential values are resolved
// by the trusted host and never enter the callback registration or event.
type CallbackAdapterTransport struct {
	Kind               string                              `json:"kind"`
	IngressEndpoint    string                              `json:"ingressEndpoint"`
	IngressCredentials []string                            `json:"ingressCredentials,omitempty"`
	Connection         *CallbackAdapterConnectionTransport `json:"connection,omitempty"`
}

// CallbackAdapterConnectionTransport declares an optional long-lived,
// Skill-owned provider connection used to receive callback payloads when the
// provider cannot call a public HTTP route. The host materializes the
// connection and projects only the listed credentials into that isolated
// runtime. SharedByCredential optionally lets the host pool registrations that
// bind the same opaque provider-connection reference. Endpoint remains
// Skill-owned; the kernel never interprets provider frames.
type CallbackAdapterConnectionTransport struct {
	Kind               string   `json:"kind"`
	Endpoint           string   `json:"endpoint"`
	Credentials        []string `json:"credentials"`
	SharedByCredential string   `json:"sharedByCredential,omitempty"`
}

// CallbackAdapter declares one provider-neutral inbound callback surface.
// EventTypes are the credential-free EventEnvelope types the adapter may emit
// after it authenticates the raw provider request.
type CallbackAdapter struct {
	ProtocolVersion string                   `json:"protocolVersion"`
	Name            string                   `json:"name"`
	Description     string                   `json:"description"`
	Provider        string                   `json:"provider"`
	EventTypes      []string                 `json:"eventTypes"`
	Credentials     []CredentialRequirement  `json:"credentials,omitempty"`
	Transport       CallbackAdapterTransport `json:"transport"`
}

type Requirements struct {
	OperatingSystems []string             `json:"operatingSystems,omitempty"`
	Executables      []string             `json:"executables,omitempty"`
	AnyExecutables   []string             `json:"anyExecutables,omitempty"`
	Environment      []string             `json:"environment,omitempty"`
	Configuration    []string             `json:"configuration,omitempty"`
	Compatibility    string               `json:"compatibility,omitempty"`
	AlwaysAvailable  bool                 `json:"alwaysAvailable,omitempty"`
	Storage          []StorageRequirement `json:"storage,omitempty"`
	Compute          *ComputeRequirements `json:"compute,omitempty"`
	Tenancy          Tenancy              `json:"tenancy,omitempty"`
}

// Tenancy declares whether one hosted runtime of a Skill version may serve
// several tenants. A tenant Skill (the default) is hosted once per tenant. A
// shared Skill keeps nothing tenant-specific between requests: every call
// carries its own credentials, so the host may route all tenants to one
// runtime. Shared Skills therefore cannot declare storage, environment or
// configuration requirements.
type Tenancy string

const (
	TenancyTenant Tenancy = "tenant"
	TenancyShared Tenancy = "shared"
)

// StorageDurability describes whether a hosted Skill may lose workspace data
// when its process or host is replaced. It is deliberately host-neutral: a
// Kubernetes host may materialize persistent storage as a PVC while another
// host can use an encrypted volume or another durable implementation.
type StorageDurability string

const (
	StorageDurabilityEphemeral  StorageDurability = "ephemeral"
	StorageDurabilityPersistent StorageDurability = "persistent"
)

// StorageRetention controls what happens to persistent data when the Skill is
// no longer deployed. Retained data requires an explicit administrative
// lifecycle action to remove; delete permits the host to garbage-collect it.
type StorageRetention string

const (
	StorageRetentionDelete StorageRetention = "delete"
	StorageRetentionRetain StorageRetention = "retain"
)

type StorageRequirement struct {
	Name            string            `json:"name"`
	MountPath       string            `json:"mountPath"`
	Durability      StorageDurability `json:"durability"`
	MinimumCapacity string            `json:"minimumCapacity,omitempty"`
	Retention       StorageRetention  `json:"retention,omitempty"`
	// WritableGroup is the numeric group that must be able to write the
	// mounted storage. Hosts may satisfy this with a container group, a volume
	// ownership policy, or another equivalent mechanism.
	WritableGroup *int64 `json:"writableGroup,omitempty"`
}

// ComputeRequirements communicate minimum scheduling intent without exposing
// a host-specific pod, VM, or container contract.
type ComputeRequirements struct {
	Requests ComputeResources `json:"requests,omitempty"`
	Limits   ComputeResources `json:"limits,omitempty"`
}

type ComputeResources struct {
	CPU    string `json:"cpu,omitempty"`
	Memory string `json:"memory,omitempty"`
}

type Installer struct {
	ID               string   `json:"id,omitempty"`
	Kind             string   `json:"kind"`
	Label            string   `json:"label,omitempty"`
	OperatingSystems []string `json:"operatingSystems,omitempty"`
	Executables      []string `json:"executables,omitempty"`
	Package          string   `json:"package,omitempty"`
	Module           string   `json:"module,omitempty"`
	Formula          string   `json:"formula,omitempty"`
	URL              string   `json:"url,omitempty"`
	Archive          string   `json:"archive,omitempty"`
	Extract          *bool    `json:"extract,omitempty"`
	StripComponents  *int     `json:"stripComponents,omitempty"`
	TargetDirectory  string   `json:"targetDirectory,omitempty"`
}

type Resource struct {
	Path      string `json:"path"`
	Kind      string `json:"kind"`
	MediaType string `json:"mediaType,omitempty"`
	Digest    string `json:"digest,omitempty"`
	Size      int64  `json:"size,omitempty"`
}

// Resource kinds are deliberately closed so a host can apply predictable
// permissions without guessing whether an imported artifact is executable.
const (
	ResourceKindFile      = "resource"
	ResourceKindScript    = "script"
	ResourceKindReference = "reference"
	ResourceKindAsset     = "asset"
)

type SourceProvenance struct {
	Identity        string                 `json:"identity,omitempty"`
	Format          string                 `json:"format"`
	Registry        string                 `json:"registry,omitempty"`
	Publisher       string                 `json:"publisher,omitempty"`
	Reference       string                 `json:"reference,omitempty"`
	ResolvedVersion string                 `json:"resolvedVersion,omitempty"`
	Digest          string                 `json:"digest,omitempty"`
	License         string                 `json:"license,omitempty"`
	Homepage        string                 `json:"homepage,omitempty"`
	Trust           map[string]interface{} `json:"trust,omitempty"`
}

type Definition struct {
	ID               string   `json:"id"`
	Version          string   `json:"version"`
	Name             string   `json:"name"`
	Description      string   `json:"description,omitempty"`
	Icon             string   `json:"icon,omitempty"`
	Category         string   `json:"category,omitempty"`
	Tags             []string `json:"tags,omitempty"`
	ConfigurationKey string   `json:"configurationKey,omitempty"`
	// Summary makes the Skill an app people connect from Connected apps:
	// the one line they see. Description stays agent-facing. DocsURL,
	// Replaces, Access and Account describe the app and need Summary.
	Summary string `json:"summary,omitempty"`
	// DocsURL is where to get the key or read about the app (https).
	DocsURL string `json:"docsUrl,omitempty"`
	// Replaces is the slug of the MCP catalog app this Skill stands in for.
	Replaces string `json:"replaces,omitempty"`
	// Access says, people-facing, what Agents can do once it is connected.
	Access []string `json:"access,omitempty"`
	// Account is the form a person fills to connect a key app.
	Account *AppAccount `json:"account,omitempty"`
	// BindingConfigSchema defines non-secret, host-owned configuration that is
	// fixed when a Skill is bound. It is never part of model-visible action
	// input and is delivered to tool hosts separately from action arguments.
	BindingConfigSchema map[string]interface{} `json:"bindingConfigSchema,omitempty"`
	// Config declares operator-level Skill settings (global with optional
	// tenant overrides) and their setup guidance. Values never belong here.
	Config               *SkillConfig                   `json:"config,omitempty"`
	Actions              map[string]Action              `json:"actions"`
	Transport            TransportReference             `json:"transport"`
	Prompt               *PromptModule                  `json:"prompt,omitempty"`
	ConversationAdapters map[string]ConversationAdapter `json:"conversationAdapters,omitempty"`
	CallbackAdapters     map[string]CallbackAdapter     `json:"callbackAdapters,omitempty"`
	Requirements         Requirements                   `json:"requirements,omitempty"`
	Installers           []Installer                    `json:"installers,omitempty"`
	Resources            []Resource                     `json:"resources,omitempty"`
	Source               *SourceProvenance              `json:"source,omitempty"`
	// BindingTools opts the Skill in to tools declared by each binding rather
	// than by this immutable definition. Each tool becomes its own model
	// action routed to a base action of this definition.
	BindingTools *BindingToolsSpec `json:"bindingTools,omitempty"`
}

// BindingToolEffect is the operator-chosen effect of one binding tool. It
// selects the base action, so the base action's risk, side effect, and
// approval policy govern every call of the tool.
type BindingToolEffect string

const (
	BindingToolEffectRead  BindingToolEffect = "read"
	BindingToolEffectWrite BindingToolEffect = "write"
)

// BindingToolsSpec declares how binding tools route to this definition's
// actions. A tool call is compiled to its effect's base action with the tool's
// fixed arguments and the model's input placed under InputArgument.
type BindingToolsSpec struct {
	// ModelPrefix is the first segment of each tool's model action name,
	// <modelPrefix>.<bindingSlug>.<toolName>. It defaults to the definition ID.
	ModelPrefix string `json:"modelPrefix,omitempty"`
	// ReadAction receives tools whose effect is read. It must be read-only.
	ReadAction string `json:"readAction,omitempty"`
	// WriteAction receives tools whose effect is write.
	WriteAction string `json:"writeAction,omitempty"`
	// InputArgument is the base action input that receives the model's tool
	// input object.
	InputArgument string `json:"inputArgument"`
	// FixedArguments names the base action inputs every tool fixes, such as
	// the tool's upstream name and pinned hash. They are never model-visible.
	FixedArguments []string `json:"fixedArguments"`
}

// BindingTool is one tool a binding declares for a definition that opts in
// to BindingTools.
type BindingTool struct {
	Name        string                 `json:"name"`
	Description string                 `json:"description"`
	InputSchema map[string]interface{} `json:"inputSchema"`
	Effect      BindingToolEffect      `json:"effect"`
	// Arguments holds exactly the definition's FixedArguments for this tool.
	Arguments map[string]interface{} `json:"arguments"`
}

// Action returns the base action this spec routes effect to.
func (s *BindingToolsSpec) Action(effect BindingToolEffect) string {
	if s == nil {
		return ""
	}
	switch effect {
	case BindingToolEffectRead:
		return s.ReadAction
	case BindingToolEffectWrite:
		return s.WriteAction
	default:
		return ""
	}
}

// RoutesAction reports whether name is one of the spec's base actions.
func (s *BindingToolsSpec) RoutesAction(name string) bool {
	return s != nil && name != "" && (name == s.ReadAction || name == s.WriteAction)
}

type ArgumentRule struct {
	Const interface{}   `json:"const,omitempty"`
	Enum  []interface{} `json:"enum,omitempty"`
}

type BindingArgumentSource string

const (
	// BindingArgumentLiteral fixes an action argument at binding time. The
	// value is host-owned, credential-free configuration and is never exposed
	// as a model-selectable input.
	BindingArgumentLiteral BindingArgumentSource = "literal"
	// BindingArgumentSessionID resolves the opaque durable session attached to
	// the current Run.
	BindingArgumentSessionID BindingArgumentSource = "session.id"
	// BindingArgumentVerifiedClaim resolves a claim that the embedding host
	// verified before creating the durable session. Query parameters and other
	// caller-provided context never populate this namespace.
	BindingArgumentVerifiedClaim BindingArgumentSource = "session.verified_claim"
)

// BindingArgumentValue binds one action input to trusted host context. Exactly
// one source is selected. Claim is required only for verified-claim sources;
// Literal is meaningful only for literal sources.
type BindingArgumentValue struct {
	Source  BindingArgumentSource `json:"source"`
	Literal interface{}           `json:"literal,omitempty"`
	Claim   string                `json:"claim,omitempty"`
}

type ScopeReference struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// Binding grants a deployment one exact Skill version. Which actions it
// grants is decided by skill.EffectiveActions: exactly AllowedActions, or,
// with ActionSwitches, every declared action except DisabledActions.
type Binding struct {
	ID                          string                                     `json:"id"`
	Scope                       ScopeReference                             `json:"scope"`
	DeploymentID                string                                     `json:"deploymentId"`
	SkillID                     string                                     `json:"skillId"`
	SkillVersion                string                                     `json:"skillVersion"`
	SourceIdentity              string                                     `json:"sourceIdentity,omitempty"`
	Disabled                    bool                                       `json:"disabled,omitempty"`
	AllowedActions              []string                                   `json:"allowedActions"`
	ActionSwitches              bool                                       `json:"actionSwitches,omitempty"`
	DisabledActions             []string                                   `json:"disabledActions,omitempty"`
	EnablePrompt                bool                                       `json:"enablePrompt,omitempty"`
	EnabledConversationAdapters []string                                   `json:"enabledConversationAdapters,omitempty"`
	EnabledCallbackAdapters     []string                                   `json:"enabledCallbackAdapters,omitempty"`
	MaximumRisk                 RiskLevel                                  `json:"maximumRisk"`
	ArgumentRestrictions        map[string]map[string]ArgumentRule         `json:"argumentRestrictions,omitempty"`
	ArgumentBindings            map[string]map[string]BindingArgumentValue `json:"argumentBindings,omitempty"`
	// Slug names the binding in its tools' model action names. It is unique
	// within a deployment; when empty it is derived from ID.
	Slug string `json:"slug,omitempty"`
	// Tools are the binding-declared tools of a definition with BindingTools.
	Tools       []BindingTool                  `json:"tools,omitempty"`
	Credentials map[string]CredentialReference `json:"credentials,omitempty"`
	Config      map[string]interface{}         `json:"config,omitempty"`
	Revision    int64                          `json:"revision"`
	CreatedAt   time.Time                      `json:"createdAt,omitempty"`
	UpdatedAt   time.Time                      `json:"updatedAt,omitempty"`
	Lifecycle   []BindingLifecycleEntry        `json:"lifecycle,omitempty"`
}

type BindingLifecycleAction string

const (
	BindingLifecycleCreated  BindingLifecycleAction = "created"
	BindingLifecycleUpdated  BindingLifecycleAction = "updated"
	BindingLifecycleEnabled  BindingLifecycleAction = "enabled"
	BindingLifecycleDisabled BindingLifecycleAction = "disabled"
	// BindingLifecycleDeleted only appears on the receipt returned by a
	// delete. A deleted binding has no stored row, so it is never persisted.
	BindingLifecycleDeleted BindingLifecycleAction = "deleted"
)

// BindingActor identifies the principal responsible for a management change.
// Hosts authenticate and authorize this principal before invoking the portable
// contract; OpenSeal persists only the product-neutral attribution.
type BindingActor struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

type BindingLifecycleEntry struct {
	Revision int64                  `json:"revision"`
	Action   BindingLifecycleAction `json:"action"`
	Actor    BindingActor           `json:"actor"`
	Reason   string                 `json:"reason"`
	At       time.Time              `json:"at"`
	// SkillUpgrade is written by the canonical atomic reference upgrade. A
	// normal configuration write never creates this executable migration proof.
	SkillUpgrade *BindingSkillUpgradeProvenance `json:"skillUpgrade,omitempty"`
}

type BindingSkillUpgradeProvenance struct {
	From                    SkillIdentity `json:"from"`
	To                      SkillIdentity `json:"to"`
	ExpectedBindingRevision int64         `json:"expectedBindingRevision"`
	PlanDigest              string        `json:"planDigest"`
}

type ModelAction struct {
	Name            string `json:"name"`
	Description     string `json:"description"`
	BindingID       string `json:"bindingId"`
	BindingRevision int64  `json:"bindingRevision"`
	// DeploymentID identifies the Agent or Team binding owner. It is supplied
	// by the kernel, never by the model, and prevents a mixed Team turn from
	// resolving an Agent action against Team credentials (or vice versa).
	DeploymentID            string                  `json:"deploymentId,omitempty"`
	SkillID                 string                  `json:"skillId"`
	Version                 string                  `json:"version"`
	Action                  string                  `json:"action"`
	InputSchema             map[string]interface{}  `json:"inputSchema"`
	SemanticArguments       map[string]string       `json:"semanticArguments,omitempty"`
	Risk                    RiskLevel               `json:"risk"`
	SideEffect              SideEffect              `json:"sideEffect"`
	ExternalOperationPolicy ExternalOperationPolicy `json:"externalOperationPolicy,omitempty"`
	// Repeatable is the action's manifest Repeatable flag (Action.Repeatable).
	// The kernel reads it to classify a repeated call; it is not model-facing.
	Repeatable bool `json:"repeatable,omitempty"`
	// Supersedes is the action's manifest Supersedes declaration
	// (Action.Supersedes). The kernel stamps it on the call's tool entry and
	// stubs superseded results in the model's view; it is not model-facing.
	Supersedes *ResultSupersession `json:"supersedes,omitempty"`
	// LatencySensitive is the action's manifest LatencySensitive flag
	// (Action.LatencySensitive). The kernel reads it to pick the service
	// tier of the next step; it is not model-facing.
	LatencySensitive bool `json:"latencySensitive,omitempty"`
	// BindingTool is set when this action projects one binding-declared tool.
	// It is kernel routing data: the model fills InputSchema only.
	BindingTool *ModelActionBindingTool `json:"bindingTool,omitempty"`
}

// UngrantedAction is an action a bound Skill supplies that its binding does
// not allow. It is discovery data only: it carries no schema and authorizes
// nothing. The model asks for it with request_setup, which adds it to the
// binding once the person approves.
type UngrantedAction struct {
	BindingID      string `json:"bindingId"`
	SkillID        string `json:"skillId"`
	SkillVersion   string `json:"skillVersion"`
	SourceIdentity string `json:"sourceIdentity,omitempty"`
	Action         string `json:"action"`
	Description    string `json:"description,omitempty"`
}

// ModelActionBindingTool compiles a binding tool's model input into the
// input of its base action.
type ModelActionBindingTool struct {
	Name          string                 `json:"name"`
	InputArgument string                 `json:"inputArgument"`
	Arguments     map[string]interface{} `json:"arguments"`
}

// ActionInput returns the base action input for model-authored arguments.
// Definition actions take the arguments unchanged; a binding tool's input is
// placed under its InputArgument beside its fixed arguments.
func (a ModelAction) ActionInput(arguments map[string]interface{}) map[string]interface{} {
	if a.BindingTool == nil {
		return arguments
	}
	result := make(map[string]interface{}, len(a.BindingTool.Arguments)+1)
	for name, value := range a.BindingTool.Arguments {
		result[name] = cloneJSONValue(value)
	}
	if arguments == nil {
		arguments = map[string]interface{}{}
	}
	result[a.BindingTool.InputArgument] = arguments
	return result
}

// BindingReference selects one exact, versioned binding. Persisting this
// reference on an ActionCall prevents execution from drifting to another
// account, credential set, configuration, or policy revision.
type BindingReference struct {
	ID       string `json:"id"`
	Revision int64  `json:"revision"`
}

type ModelPrompt struct {
	Name            string `json:"name"`
	Description     string `json:"description"`
	BindingID       string `json:"bindingId"`
	BindingRevision int64  `json:"bindingRevision"`
	SkillID         string `json:"skillId"`
	Version         string `json:"version"`
	AlwaysActive    bool   `json:"alwaysActive,omitempty"`
	UserInvocable   bool   `json:"userInvocable"`
	ModelInvocable  bool   `json:"modelInvocable"`
}

type BoundAction struct {
	Definition *Definition
	Action     Action
	Binding    *Binding
	// Host marks a binding the host supplied for this run (see
	// skill.HostBindingProvider). It has no stored row, so durable fences
	// check it as supplied instead.
	Host bool
}

type BoundConversationAdapter struct {
	Definition *Definition
	AdapterID  string
	Adapter    ConversationAdapter
	Binding    *Binding
}

type BoundCallbackAdapter struct {
	Definition *Definition
	AdapterID  string
	Adapter    CallbackAdapter
	Binding    *Binding
}

func cloneJSONValue(value interface{}) interface{} {
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	var result interface{}
	if json.Unmarshal(encoded, &result) != nil {
		return nil
	}
	return result
}
