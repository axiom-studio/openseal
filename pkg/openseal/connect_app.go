package openseal

import (
	"context"
	"errors"
	"time"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/action"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
	"github.com/axiom-studio/openseal/pkg/runtime/skillbinding"
	"github.com/axiom-studio/openseal/pkg/skill"
)

type (
	AppCatalog       = skillbinding.AppCatalog
	AppCatalogEntry  = skillbinding.AppCatalogEntry
	ConnectAppTarget = models.ConnectAppTarget
)

const (
	SkillActionFindApps          = skillbinding.SkillActionFindApps
	SkillActionRequestConnection = agentrun.SkillActionRequestConnection
	SkillActionUpdateConnection  = agentrun.SkillActionUpdateConnection
	SkillSetupKindConnectApp     = models.SkillSetupKindConnectApp
	ConnectAppWakeType           = skillbinding.ConnectAppWakeType
	AppSignInOAuth               = models.AppSignInOAuth
	AppSignInAPIKey              = models.AppSignInAPIKey
	AppSignInNone                = models.AppSignInNone
	AppSignInUnknown             = models.AppSignInUnknown
)

// ErrConnectAppNotConnected means the app a connect card asks for is not yet
// connected for the requesting Run.
var ErrConnectAppNotConnected = errors.New("the requested app is not connected yet")

// CatalogAppTarget is the card target of a catalog app.
func CatalogAppTarget(entry AppCatalogEntry) ConnectAppTarget {
	return skillbinding.CatalogAppTarget(entry)
}

// NormalizeAppAddress returns an MCP server address as connections store it.
func NormalizeAppAddress(value string) (string, error) { return models.NormalizeAppAddress(value) }

// SetAppCatalog installs the host's catalog of connectable apps, searched by
// every Agent's find_apps and request_connection. Hosts set it once at startup.
func (e *Engine) SetAppCatalog(catalog AppCatalog) {
	if e == nil {
		return
	}
	if e.appCatalog == nil {
		e.appCatalog = &skillbinding.AppCatalogRef{}
	}
	e.appCatalog.Set(catalog)
}

// ConnectAppResolution is a settled connect card and what happened to the
// Run that asked for it.
type ConnectAppResolution struct {
	Request *SkillSetupRequest `json:"request"`
	// Continued is true when the requesting Run resumed (or is still active
	// and will see the new tools). False means the Run already ended; the
	// host should start a new reply for the conversation.
	Continued bool `json:"continued"`
}

// ResolveConnectAppRequest settles a connect card. Resolving needs the
// requested app to be connected for the requesting Run and its person: the
// host binding provider, asked for that Run, must supply its connection, so
// the user and workspace rules are exactly those of connected apps.
// Dismissing needs no evidence. Either way the waiting Run (and every
// sibling card's run) resumes. A per_person card is resolved by the person it
// is for; any other card by a manager of its umbrella.
func (e *Engine) ResolveConnectAppRequest(ctx context.Context, scope models.Scope, owner ObjectiveOwner, id string, expected int64, resolver InteractionResolver, dismiss bool) (*ConnectAppResolution, error) {
	return e.settleConnectAppRequest(ctx, scope, owner, id, expected, resolver, dismiss, nil)
}

// settleConnectAppRequest settles a connect card. A service card is resolved
// only with the host's evidence of the saved account; any other card by the
// app being connected for the requesting Run.
func (e *Engine) settleConnectAppRequest(ctx context.Context, scope models.Scope, owner ObjectiveOwner, id string, expected int64, resolver InteractionResolver, dismiss bool, evidence *ServiceAccountEvidence) (*ConnectAppResolution, error) {
	actor, err := resolver.actor()
	if err != nil {
		return nil, err
	}
	r, err := e.GetSkillSetupRequest(ctx, scope, owner, id)
	if err != nil {
		return nil, err
	}
	if r.Kind != models.SkillSetupKindConnectApp || r.App == nil || (evidence != nil) != (r.App.Service != nil && !dismiss) {
		return nil, models.ErrInvalidSkillSetup
	}
	if err := authorizeSkillSetupInteraction(resolver, r, dismiss); err != nil {
		return nil, err
	}
	want := "resolved"
	if dismiss {
		want = "dismissed"
	}
	var tools []string
	if r.Status == "pending" {
		if r.Revision != expected {
			return nil, models.ErrSkillSetupConflict
		}
		if !dismiss {
			bindingID, bindingRevision, toolNames, resolveErr := e.connectAppResolution(ctx, r, evidence)
			if resolveErr != nil {
				return nil, resolveErr
			}
			r.ResolvedBindingID, r.ResolvedBindingRevision, tools = bindingID, bindingRevision, toolNames
		}
		r.Status, r.ResolvedBy = want, actor
		r.Revision++
		r.UpdatedAt = time.Now().UTC()
		if err := e.store.SaveSkillSetupRequest(ctx, r, expected); err != nil {
			return nil, err
		}
	} else if r.Status != want {
		return nil, models.ErrSkillSetupConflict
	} else if evidence != nil && (r.ResolvedBindingID != evidence.AccountID || r.ResolvedBindingRevision != evidence.AccountRevision) {
		return nil, models.ErrSkillSetupConflict
	} else if !dismiss && r.App.Service == nil {
		// A retry after a failed resume still names the tools.
		if _, toolNames, lookupErr := e.connectedAppFor(ctx, r); lookupErr == nil {
			tools = toolNames
		}
	}
	resume := func(ctx context.Context, request *models.SkillSetupRequest) (bool, error) {
		return e.continueInteractionRun(ctx, interactionContinuation{
			scope: request.Scope, owner: request.Owner, agentID: request.AgentID, runID: request.RunID, requestID: request.ID, actionCallID: request.ActionCallID,
			status: request.Status, revision: request.Revision, updatedAt: request.UpdatedAt, wakeType: skillbinding.ConnectAppWakeType, coordinator: "connect-app-coordinator",
			eventType: "run.connection_request_settled", summary: "Received the connection request result; continuing",
			interventionPrefix: "connect-app-result:", instruction: skillbinding.ConnectAppResolutionInstruction(request, tools),
			requestedFor: request.RequestedFor,
		})
	}
	e.settleSkillSetupSiblings(ctx, r, resume)
	continued, err := resume(ctx, r)
	if err != nil {
		return nil, err
	}
	return &ConnectAppResolution{Request: r, Continued: continued}, nil
}

// connectAppResolution is the binding a pending card is resolved with: the
// host's saved account for a service card, else the app's connection for the
// requesting Run, with its model tool names.
func (e *Engine) connectAppResolution(ctx context.Context, r *SkillSetupRequest, evidence *ServiceAccountEvidence) (string, int64, []string, error) {
	if r.App.Service != nil {
		if err := e.markServiceConnectionSaved(ctx, r); err != nil {
			return "", 0, nil, err
		}
		return evidence.AccountID, evidence.AccountRevision, nil, nil
	}
	binding, tools, err := e.connectedAppFor(ctx, r)
	if err != nil {
		return "", 0, nil, err
	}
	if binding == nil {
		return "", 0, nil, ErrConnectAppNotConnected
	}
	return binding.ID, binding.Revision, tools, nil
}

// connectedAppFor returns the connection of the request's umbrella for its
// app, as the person the request is for uses it, with the connection's model
// tool names. A Skill app's connection is the umbrella's binding of it with
// every account available for the request's person (or its run's). A
// service has none here: its card is resolved with the host's evidence.
func (e *Engine) connectedAppFor(ctx context.Context, r *SkillSetupRequest) (*skill.Binding, []string, error) {
	if r.App.Service != nil {
		return nil, nil, nil
	}
	// A builder's request for another Agent reads that Agent's connections.
	agentID := r.AgentID
	if r.Targeted() {
		agentID = r.Owner.ID
	}
	if r.App.Skill != nil {
		actingUser := r.RequestedFor
		if actingUser == "" {
			run, err := e.store.GetAgentRun(ctx, r.Scope, r.RunID)
			if err != nil {
				return nil, nil, err
			}
			if run != nil {
				actingUser = run.ActingUser
			}
		}
		return skillbinding.SkillAppBinding(ctx, e.skills, engineAccountAvailability{e}, r.Scope, r.Owner, r.RunID, actingUser, r.App.Skill.ID)
	}
	actor := skill.RunActor{RunID: r.RunID, AgentID: agentID, Umbrella: models.SkillUmbrella(r.Owner), ActingUser: r.RequestedFor}
	set, err := e.skills.HostBindings(ctx, skill.ScopeReference{Kind: r.Scope.Kind, ID: r.Scope.ID}, r.Owner.ID, actor)
	if err != nil {
		return nil, nil, err
	}
	binding := skillbinding.ConnectedAppBinding(set, *r.App)
	if binding == nil {
		return nil, nil, nil
	}
	tools, err := skillbinding.ConnectedAppToolNames(ctx, e.skills, binding)
	return binding, tools, err
}

// ReconcileConnectAppRequests resolves the workspace's pending connect cards
// whose app is now connected for their Run, for example right after the user
// finished connecting it in Settings or from the card. It returns the
// resolved ones; a failure leaves a card for the next reconciliation.
func (e *Engine) ReconcileConnectAppRequests(ctx context.Context, scope models.Scope) ([]*ConnectAppResolution, error) {
	// A service card needs the host's evidence of the saved account, which
	// reconciliation does not have.
	matches, err := e.pendingSkillSetupRequests(ctx, scope, func(request *models.SkillSetupRequest) bool {
		return request.Kind == models.SkillSetupKindConnectApp && request.App != nil && request.App.Service == nil
	})
	if err != nil {
		return nil, err
	}
	var resolved []*ConnectAppResolution
	var failures []error
	for _, request := range matches {
		result, err := e.ResolveConnectAppRequest(ctx, scope, request.Owner, request.ID, request.Revision, InteractionResolver{System: connectAppReconciliationActor}, false)
		switch {
		case err == nil:
			resolved = append(resolved, result)
		case errors.Is(err, ErrConnectAppNotConnected), errors.Is(err, models.ErrSkillSetupConflict):
		default:
			failures = append(failures, err)
		}
	}
	return resolved, errors.Join(failures...)
}

const connectAppReconciliationActor = "system:connection-reconciliation"

// engineAccountAvailability answers skillbinding.AccountAvailability with
// the host's credential availability check, the evidence connect_account
// cards use too.
type engineAccountAvailability struct{ e *Engine }

func (a engineAccountAvailability) AccountsAvailable(ctx context.Context, scope models.Scope, owner models.ObjectiveOwner, runID, actingUser string, binding *skill.Binding, requirements map[string]skill.CredentialRequirement) (bool, error) {
	if a.e == nil || a.e.credentialAvailability == nil {
		return false, errors.New("account connections cannot be checked on this host")
	}
	references := make(map[string]skill.CredentialReference, len(requirements))
	for slot := range requirements {
		reference, ok := binding.Credentials[slot]
		if !ok {
			return false, nil
		}
		references[slot] = reference
	}
	availability, err := a.e.credentialAvailability.CheckCredentialAvailability(ctx, action.CredentialAvailabilityRequest{
		Scope: scope, Umbrella: owner, RunID: runID, ActingUser: actingUser, DeploymentID: owner.ID, BindingID: binding.ID,
		References: references, Requirements: requirements,
	})
	if err != nil {
		return false, err
	}
	return len(availability.Gaps) == 0, nil
}
