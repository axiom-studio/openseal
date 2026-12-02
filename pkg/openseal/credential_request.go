package openseal

import (
	"context"
	"errors"
	"time"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
	"github.com/axiom-studio/openseal/pkg/runtime/skillbinding"
)

type CredentialRequest = models.CredentialRequest

const SkillActionRequestCredential = agentrun.SkillActionRequestCredential
const CredentialRequestWakeType = skillbinding.CredentialRequestWakeType

type (
	CredentialRequestField      = models.CredentialRequestField
	CredentialRequestCredential = models.CredentialRequestCredential
	RequestableCredentialType   = skillbinding.RequestableCredentialType
)

const (
	CredentialRequestStatusPending   = models.CredentialRequestStatusPending
	CredentialRequestStatusResolved  = models.CredentialRequestStatusResolved
	CredentialRequestStatusDismissed = models.CredentialRequestStatusDismissed
)

var ErrCredentialRequestConflict = models.ErrCredentialRequestConflict
var ErrInvalidCredentialRequest = models.ErrInvalidCredentialRequest

// CredentialRequestResolution is the saved request and what happened to the
// Run that asked for it.
type CredentialRequestResolution struct {
	Request *CredentialRequest `json:"request"`
	// Continued is true when the requesting Run resumed, or is still active
	// and will see the saved credential. False means the Run already ended;
	// the host should start a new reply for the conversation.
	Continued bool `json:"continued"`
}

// SetCredentialTypes installs the host's credential types a person saves by
// hand, the only types request_credential may ask for. Without them every
// request is refused. Hosts set them once at startup.
func (e *Engine) SetCredentialTypes(types []RequestableCredentialType) {
	if e == nil {
		return
	}
	if e.credentialTypes == nil {
		e.credentialTypes = &skillbinding.CredentialTypesRef{}
	}
	e.credentialTypes.Set(types)
}

// CredentialRequestOutcome is how the person settled a credential request:
// the saved credential the host verified, or a dismissal.
type CredentialRequestOutcome struct {
	Dismiss    bool
	Credential *CredentialRequestCredential
}

func (e *Engine) credentialRequestStore() (models.CredentialRequestStore, error) {
	if e == nil || e.store == nil {
		return nil, errors.New("credential requests are unavailable")
	}
	return e.store, nil
}

// ListCredentialRequests lists a conversation's credential requests. owner
// must own the conversation: every request there is saved to it.
func (e *Engine) ListCredentialRequests(ctx context.Context, scope models.Scope, owner ObjectiveOwner, conversationID string) ([]*CredentialRequest, error) {
	store, err := e.credentialRequestStore()
	if err != nil {
		return nil, err
	}
	if err := e.conversationOwnedBy(ctx, scope, owner, conversationID); err != nil {
		return nil, err
	}
	return store.ListCredentialRequests(ctx, scope, owner.ID, conversationID)
}

// GetCredentialRequest returns request id when it is saved to owner.
func (e *Engine) GetCredentialRequest(ctx context.Context, scope models.Scope, owner ObjectiveOwner, id string) (*CredentialRequest, error) {
	store, err := e.credentialRequestStore()
	if err != nil {
		return nil, err
	}
	r, err := store.GetCredentialRequest(ctx, scope, id)
	if err != nil {
		return nil, err
	}
	if r == nil || r.Owner != owner || r.DeploymentID != owner.ID {
		return nil, models.ErrInvalidCredentialRequest
	}
	return r, nil
}

// ResolveCredentialRequest records the credential the user saved or picked
// (or that they dismissed the card) and resumes the Run waiting for it.
// Only a manager of the request's umbrella (or a system reconciliation)
// settles it. Hosts verify the saved credential first; the kernel never sees
// credential values. Settling it settles the same request of other runs in
// the conversation.
func (e *Engine) ResolveCredentialRequest(ctx context.Context, scope models.Scope, owner ObjectiveOwner, id string, expected int64, resolver InteractionResolver, outcome CredentialRequestOutcome) (*CredentialRequestResolution, error) {
	store, err := e.credentialRequestStore()
	if err != nil {
		return nil, err
	}
	if outcome.Dismiss != (outcome.Credential == nil) {
		return nil, models.ErrInvalidCredentialRequest
	}
	actor, err := resolver.actor()
	if err != nil {
		return nil, models.ErrInvalidCredentialRequest
	}
	r, err := e.GetCredentialRequest(ctx, scope, owner, id)
	if err != nil {
		return nil, err
	}
	if err := authorizeManagerInteraction(resolver); err != nil {
		return nil, err
	}
	want := models.CredentialRequestStatusResolved
	if outcome.Dismiss {
		want = models.CredentialRequestStatusDismissed
	}
	if r.Status == models.CredentialRequestStatusPending {
		if r.Revision != expected {
			return nil, models.ErrCredentialRequestConflict
		}
		r.Status, r.ResolvedBy = want, actor
		if outcome.Credential != nil {
			credential := *outcome.Credential
			r.Credential = &credential
		}
		r.Revision++
		r.UpdatedAt = time.Now().UTC()
		if err := store.SaveCredentialRequest(ctx, r, expected); err != nil {
			return nil, err
		}
	} else if r.Status != want {
		return nil, models.ErrCredentialRequestConflict
	}
	e.settleCredentialRequestSiblings(ctx, r)
	continued, err := e.continueCredentialRequestRun(ctx, r)
	if err != nil {
		return nil, err
	}
	return &CredentialRequestResolution{Request: r, Continued: continued}, nil
}

func (e *Engine) continueCredentialRequestRun(ctx context.Context, r *CredentialRequest) (bool, error) {
	return e.continueInteractionRun(ctx, interactionContinuation{
		scope: r.Scope, owner: r.Owner, agentID: r.AgentID, runID: r.RunID, requestID: r.ID, actionCallID: r.ActionCallID, status: r.Status, revision: r.Revision,
		updatedAt: r.UpdatedAt, wakeType: skillbinding.CredentialRequestWakeType, coordinator: "credential-request-coordinator",
		eventType: "run.credential_request_settled", summary: "Received the credential request result; continuing",
		interventionPrefix: "credential-request-result:", instruction: skillbinding.CredentialRequestResolutionInstruction(r),
	})
}
