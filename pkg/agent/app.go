package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/axiom-studio/openseal/pkg/appproject"
	"github.com/axiom-studio/openseal/pkg/capability"
)

// AgentApp is one of an Agent's apps: an interactive view of its own that
// people use to work with it. Its source is an app artifact owned by the
// Agent; the definition names it so the app travels with the Agent's
// manifest and shared copies. Saving a new version of an app leaves the
// definition alone; only adding one amends it (see Registry.AddApps).
type AgentApp struct {
	// ID is app-<sha256(deploymentID \0 Name)> (appproject.AppID) for the
	// deployment that saved it. A copy of the Agent gets ids of its own.
	ID string `json:"id" yaml:"id"`
	// Name is the app's directory under apps/ in every chat with the Agent.
	Name  string `json:"name" yaml:"name"`
	Title string `json:"title" yaml:"title"`
}

const (
	MaxAgentApps         = 50
	maxAgentAppTitleRune = 300
)

func validateApps(apps []AgentApp) error {
	if len(apps) > MaxAgentApps {
		return fmt.Errorf("an agent can have at most %d apps", MaxAgentApps)
	}
	ids := make(map[string]bool, len(apps))
	names := make(map[string]bool, len(apps))
	for _, app := range apps {
		if !appproject.IsAppID(app.ID) {
			return fmt.Errorf("agent app id %q must be app-<64 hex>", app.ID)
		}
		if !appproject.IsAppName(app.Name) {
			return fmt.Errorf("agent app name %q must be 1-40 lowercase letters, digits and dashes, starting with a letter or digit", app.Name)
		}
		if ids[app.ID] {
			return fmt.Errorf("agent app %s is listed twice", app.ID)
		}
		if names[app.Name] {
			return fmt.Errorf("agent app name %q is used twice", app.Name)
		}
		ids[app.ID], names[app.Name] = true, true
		if title := utf8.RuneCountInString(app.Title); strings.TrimSpace(app.Title) == "" || title > maxAgentAppTitleRune || strings.ContainsAny(app.Title, "\r\n") {
			return fmt.Errorf("agent app %s: title must be one line of 1-%d characters", app.Name, maxAgentAppTitleRune)
		}
	}
	return nil
}

// AddAppsRequest adds apps to a deployment's active definition.
type AddAppsRequest struct {
	Scope        capability.ScopeReference
	DeploymentID string
	Apps         []AgentApp
	// ActorType and ActorID record who added them: the person the saving Run
	// acts for, or the host when it copies a shared Agent's apps. "agent" is
	// accepted only when the definition lets the Agent propose amendments.
	ActorType, ActorID string
}

// AddApps amends the deployment's active definition with the apps it does
// not list yet, and activates that version: an app's first save, or the apps
// of a shared Agent's copy. An app the definition already lists is left as
// it is, so a retried save changes nothing. A name already listed under
// another id is an error.
//
// Adding an app needs no amendment approval: the list records what the
// Agent has made and grants no authority. A definition whose policy requires
// approval for every amendment can't take apps this way, and AddApps says
// so. A concurrent change of the deployment returns ErrRevisionConflict; the
// caller saves again.
func (r *Registry) AddApps(ctx context.Context, req AddAppsRequest) (*AgentDeployment, error) {
	if strings.TrimSpace(req.ActorType) == "" || strings.TrimSpace(req.ActorID) == "" {
		return nil, errors.New("adding an agent app requires an actor")
	}
	deployment, err := r.store.GetDeployment(ctx, req.Scope, req.DeploymentID)
	if err != nil {
		return nil, err
	}
	base, err := r.store.GetDefinition(ctx, deployment.DefinitionID, deployment.ActiveVersion)
	if err != nil {
		return nil, err
	}
	added, err := newAgentApps(base.Apps, req.Apps)
	if err != nil {
		return nil, err
	}
	if len(added) == 0 {
		return cloneDeployment(deployment), nil
	}
	if base.Amendments.RequiresApproval {
		return nil, errors.New("this agent's definition requires approval for every change, so an app can't be added to it")
	}
	candidate := cloneDefinition(base)
	candidate.Apps = append(candidate.Apps, added...)
	candidate.Version = agentAppsVersion(base.Version, added)
	candidate.Digest, candidate.CreatedAt = "", time.Time{}
	titles := make([]string, len(added))
	for index, app := range added {
		titles[index] = app.Title
	}
	amendment, err := r.ProposeAmendment(ctx, ProposeAmendmentRequest{
		Scope: req.Scope, DeploymentID: deployment.ID, Candidate: candidate,
		ProposerType: req.ActorType, ProposerID: req.ActorID,
		Rationale:      "Add app " + strings.Join(titles, ", "),
		IdempotencyKey: "apps:" + candidate.Version + ":" + req.ActorType + ":" + req.ActorID, ExpectedDeploymentRevision: deployment.Revision,
		AdditionalAllowedFields: []string{"apps"},
	})
	if err != nil {
		return nil, err
	}
	if amendment.Status != AmendmentReady {
		return nil, fmt.Errorf("adding an app left the amendment %s", amendment.Status)
	}
	_, activated, _, err := r.ActivateAmendment(ctx, req.Scope, amendment.ID, amendment.Revision, req.ActorType, req.ActorID, amendment.Rationale)
	return activated, err
}

// newAgentApps returns the apps of requested that current doesn't list, in
// order, after checking each against current and the others.
func newAgentApps(current, requested []AgentApp) ([]AgentApp, error) {
	byID := make(map[string]AgentApp, len(current))
	byName := make(map[string]string, len(current))
	for _, app := range current {
		byID[app.ID], byName[app.Name] = app, app.ID
	}
	var added []AgentApp
	for _, app := range requested {
		app = AgentApp{ID: strings.TrimSpace(app.ID), Name: strings.TrimSpace(app.Name), Title: strings.TrimSpace(app.Title)}
		if _, listed := byID[app.ID]; listed {
			continue
		}
		if id, taken := byName[app.Name]; taken {
			return nil, fmt.Errorf("this agent already has an app named %q (%s)", app.Name, id)
		}
		byID[app.ID], byName[app.Name] = app, app.ID
		added = append(added, app)
	}
	if err := validateApps(append(append([]AgentApp(nil), current...), added...)); err != nil {
		return nil, err
	}
	return added, nil
}

// agentAppsVersion is the version that adds apps to base: base with a suffix
// derived from the added ids, so the same addition always proposes the same
// version and a retry finds its own amendment.
func agentAppsVersion(base string, added []AgentApp) string {
	hash := sha256.New()
	// Names and titles are part of the content: an agent whose definition is
	// the same in every tenant (Finn) can add a same-named app with another
	// title, and that must be a different immutable version.
	for _, app := range added {
		hash.Write([]byte(app.ID + "\x00" + app.Name + "\x00" + app.Title + "\x00"))
	}
	suffix := ".app." + hex.EncodeToString(hash.Sum(nil)[:6])
	base = strings.TrimSpace(base)
	if len(base)+len(suffix) > 128 {
		base = base[:128-len(suffix)]
	}
	return base + suffix
}
