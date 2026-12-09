package skillbinding

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/axiom-studio/openseal/pkg/mcp"
	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
	"github.com/axiom-studio/openseal/pkg/skill"
)

// SkillActionFindApps searches the host's shared catalog of connectable apps
// (remote MCP servers and Skill apps). It is read-only and available to every
// Agent, with or without connections.
const SkillActionFindApps = "find_apps"

// ConnectAppWakeType parks the requesting Run until the requested app is
// connected for it or the card is dismissed.
const ConnectAppWakeType = "connect_app"

const (
	maximumFindAppsLimit = 8
	defaultFindAppsLimit = 5
	maximumAppQueryBytes = 200
)

// Result types of find_apps. Each result names its type and the one action
// that sets it up: an app (a remote MCP server or a Skill app) is connected
// with request_connection, a Skill is installed or configured with
// request_setup. Neither action accepts the other type.
const (
	FindAppsTypeApp    = "app"
	FindAppsTypeSkill  = "skill"
	FindAppsSetupApp   = agentrun.SkillActionRequestConnection
	FindAppsSetupSkill = agentrun.SkillActionRequestSetup
)

// AppCatalogEntry is one connectable app as the host's catalog lists it:
// an MCP server (Slug is its catalog slug) or a Skill app (Skill is set and
// Slug is the Skill ID).
type AppCatalogEntry struct {
	Slug           string                  `json:"slug"`
	Skill          *models.ConnectAppSkill `json:"skill,omitempty"`
	Name           string                  `json:"name"`
	Summary        string                  `json:"summary,omitempty"`
	Official       bool                    `json:"official"`
	SignIn         string                  `json:"signIn"`
	LogoSHA256     string                  `json:"logoSha256,omitempty"`
	LogoMonochrome bool                    `json:"logoMonochrome,omitempty"`
}

// AppCatalog is the host's shared catalog of connectable apps. Entries with
// no connectable endpoint are left out.
type AppCatalog interface {
	FindApps(ctx context.Context, scope models.Scope, query string, limit int) ([]AppCatalogEntry, error)
	// GetApp returns the MCP app with the slug, or nil, nil when none has it.
	GetApp(ctx context.Context, scope models.Scope, slug string) (*AppCatalogEntry, error)
	// GetSkillApp returns the Skill app of the Skill ID, or nil, nil.
	GetSkillApp(ctx context.Context, scope models.Scope, skillID string) (*AppCatalogEntry, error)
}

// AccountAvailability is the host's check, without reading a secret, that
// every given credential slot of an umbrella's binding resolves for a
// person in a run.
type AccountAvailability interface {
	AccountsAvailable(ctx context.Context, scope models.Scope, owner models.ObjectiveOwner, runID, actingUser string, binding *skill.Binding,
		requirements map[string]skill.CredentialRequirement) (bool, error)
}

// UseAccountAvailability gives the dispatcher the check that tells whether a
// Skill app is connected for a run.
func (d *ActionDispatcher) UseAccountAvailability(accounts AccountAvailability) {
	if d != nil {
		d.accounts = accounts
	}
}

// isCatalogApp reports whether id is the slug of an app in the host's
// catalog, so a Skill setup naming an app can say how to connect it.
func (d *ActionDispatcher) isCatalogApp(ctx context.Context, scope models.Scope, id string) bool {
	catalog := d.apps.get()
	if catalog == nil || !models.IsValidAppSlug(id) {
		return false
	}
	entry, err := catalog.GetApp(ctx, scope, id)
	return err == nil && entry != nil
}

// AppCatalogRef holds the host's app catalog, which hosts install after the
// engine (and its action dispatchers) exist.
type AppCatalogRef struct {
	mu      sync.RWMutex
	catalog AppCatalog
}

func (r *AppCatalogRef) Set(catalog AppCatalog) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.catalog = catalog
	r.mu.Unlock()
}

func (r *AppCatalogRef) get() AppCatalog {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.catalog
}

// UseAppCatalog gives the dispatcher the host's app catalog for find_apps
// and request_connection.
func (d *ActionDispatcher) UseAppCatalog(ref *AppCatalogRef) {
	if d != nil {
		d.apps = ref
	}
}

const connectAppGuidance = "Use this when the user wants to connect or use a service and no connected-app tools (mcp.<app>.*) or Skill tools cover it."

func findAppsAction() skill.Action {
	return skill.Action{Name: SkillActionFindApps,
		Description: "Search what can be connected for every Agent: catalog apps and Skills. " + connectAppGuidance + " Query with the service name, for example Linear. Every result has a type and the one action that sets it up (setup). Apps (type app, setup request_connection) are connected, never installed: an account the user signs in to or adds a key for. They list app (the exact value to pass to request_connection), name, whether the vendor or HelloSeal maintains it (official), how it signs in, and whether it is already connected for the person asking (then its tools are listed); call request_connection with app copied as is. Skills (type skill, setup request_setup) are installed and configured for this Agent: call request_setup with its skillId, skillVersion and sourceIdentity, and its setupKind as kind. Never pass an app to request_setup or a Skill to request_connection. Prefer an app that covers the service, then a matching Skill; when neither does, call request_connection with a service.",
		Risk:        skill.RiskLevelRead, SideEffect: skill.SideEffectNone, Idempotency: skill.IdempotencySupported, Retry: skill.ActionRetryPolicy{MaxAttempts: 2},
		InputSchema: map[string]interface{}{"type": "object", "additionalProperties": false, "properties": map[string]interface{}{
			"query": map[string]interface{}{"type": "string", "minLength": 1, "maxLength": maximumAppQueryBytes},
			"limit": map[string]interface{}{"type": "integer", "minimum": 1, "maximum": maximumFindAppsLimit},
		}, "required": []interface{}{"query"}},
		OutputSchema: map[string]interface{}{"type": "object", "additionalProperties": false, "properties": map[string]interface{}{
			"apps":        map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "object"}},
			"skills":      map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "object"}},
			"instruction": map[string]interface{}{"type": "string"},
		}, "required": []interface{}{"apps", "skills"}}}
}

func requestConnectionAction() skill.Action {
	return skill.Action{Name: agentrun.SkillActionRequestConnection,
		Description: "Connect something you need through a Connect card in this chat; the person enters keys and passwords there, never in chat. Two cases. A catalog app: pass app exactly as find_apps gave it (a slug or {\"skill\": \"...\"}), or {\"address\": \"https://...\"} for an MCP server address the user gave; if it is already connected, the result lists its tools to use. Anything else (an API, a database, a website login or a payment card): pass {\"service\": {...}}, a definition you write, saved under name for this Agent or Team. For api-key, secrets or database: once saved, run verify_connection, then use it with run_command connections: [name]. For website-login (with website) and payment-card the fields are fixed (leave fields and verify out) and the live browser uses them. If the service rejects the values, call this again with the same name so the person enters them again; fix a wrong address, header or path with update_connection. A pending result pauses this work until the card is saved or dismissed. If the result is refused, explain why and do not repeat it in this reply." + targetAgentConnectionSentence,
		Risk:        skill.RiskLevelRead, SideEffect: skill.SideEffectNone, Idempotency: skill.IdempotencySupported, Retry: skill.ActionRetryPolicy{MaxAttempts: 1},
		InputSchema: map[string]interface{}{"type": "object", "additionalProperties": false, "properties": map[string]interface{}{
			"app": map[string]interface{}{"anyOf": []interface{}{
				map[string]interface{}{"type": "string", "minLength": 1, "maxLength": 128, "description": "Catalog slug copied from find_apps."},
				map[string]interface{}{"type": "object", "additionalProperties": false, "properties": map[string]interface{}{
					"address": map[string]interface{}{"type": "string", "minLength": 9, "maxLength": models.MaximumAppAddress, "description": "The MCP server's https address."},
				}, "required": []interface{}{"address"}},
				map[string]interface{}{"type": "object", "additionalProperties": false, "properties": map[string]interface{}{
					"skill": map[string]interface{}{"type": "string", "minLength": 1, "maxLength": 128, "description": "Skill app ID copied from find_apps."},
				}, "required": []interface{}{"skill"}},
				map[string]interface{}{"type": "object", "additionalProperties": false, "properties": map[string]interface{}{
					"service": serviceDefinitionSchema(),
				}, "required": []interface{}{"service"}},
			}},
			"reason":                       map[string]interface{}{"type": "string", "maxLength": 1000, "description": "Optional; shown on the card, for example \"Connect Linear so I can list your open issues\"."},
			SkillActionTargetAgentArgument: skillActionTargetAgentProperty(),
		}, "required": []interface{}{"app"}},
		OutputSchema: map[string]interface{}{"type": "object", "additionalProperties": false, "properties": map[string]interface{}{
			"setupRequest": map[string]interface{}{"type": "object"},
			"connected":    map[string]interface{}{"type": "object"},
			"refused":      map[string]interface{}{"type": "object"},
		}}}
}

type findAppsArguments struct {
	Query string `json:"query"`
	Limit int    `json:"limit,omitempty"`
}

func (d *ActionDispatcher) findApps(ctx context.Context, input agentrun.ActionDispatchInput, run *models.AgentRun, umbrella models.ObjectiveOwner) (map[string]interface{}, error) {
	var a findAppsArguments
	if err := decodeSkillBindingArguments(input.Arguments, &a); err != nil {
		return nil, err
	}
	a.Query = strings.TrimSpace(a.Query)
	if a.Query == "" || len(a.Query) > maximumAppQueryBytes {
		return nil, errors.New("query must contain between 1 and 200 bytes")
	}
	if a.Limit <= 0 {
		a.Limit = defaultFindAppsLimit
	}
	a.Limit = min(a.Limit, maximumFindAppsLimit)
	skills, err := d.findSetupSkills(ctx, run, umbrella.ID, a.Query, a.Limit)
	if err != nil {
		return nil, err
	}
	var entries []AppCatalogEntry
	if catalog := d.apps.get(); catalog != nil {
		if entries, err = catalog.FindApps(ctx, run.Scope, a.Query, a.Limit); err != nil {
			return nil, err
		}
	}
	if len(entries) > a.Limit {
		entries = entries[:a.Limit]
	}
	set, err := d.runHostBindings(ctx, run, umbrella)
	if err != nil {
		return nil, err
	}
	apps := make([]interface{}, 0, len(entries))
	skillApps := map[string]bool{}
	for _, entry := range entries {
		var app interface{} = entry.Slug
		target := models.ConnectAppTarget{CatalogSlug: entry.Slug}
		if entry.Skill != nil {
			app, target = map[string]interface{}{"skill": entry.Skill.ID}, models.ConnectAppTarget{Skill: entry.Skill}
			skillApps[entry.Skill.ID] = true
		}
		item := map[string]interface{}{"type": FindAppsTypeApp, "setup": FindAppsSetupApp, "app": app, "name": entry.Name,
			"official": entry.Official, "signIn": appSignIn(entry.SignIn), "connected": false}
		if summary := strings.TrimSpace(entry.Summary); summary != "" {
			item["summary"] = models.TruncateRunes(summary, 240)
		}
		tools, connected, err := d.connectedAppTools(ctx, run, umbrella, set, target)
		if err != nil {
			return nil, err
		}
		if connected {
			item["connected"] = true
			item["tools"] = listedToolNames(tools)
		}
		apps = append(apps, item)
	}
	// A Skill app is connected, not set up: it is listed once, as an app.
	listed := make([]interface{}, 0, len(skills))
	for _, item := range skills {
		if candidate, _ := item.(map[string]interface{}); candidate == nil || !skillApps[fmt.Sprint(candidate["skillId"])] {
			listed = append(listed, item)
		}
	}
	result := map[string]interface{}{"apps": apps, "skills": listed}
	if len(apps) == 0 {
		result["instruction"] = findAppsNoMatchInstruction
	}
	return result, nil
}

// findAppsNoMatchInstruction is find_apps' next step when no catalog app
// matches: the service is still connectable as a service connection.
const findAppsNoMatchInstruction = "No catalog app matches. To connect it anyway (an API, database, website login or payment card), call request_connection with a service."

// findSetupSkills lists the Skills that discovery offers for the query and
// that the user can set up from chat, so one search covers apps and Skills.
func (d *ActionDispatcher) findSetupSkills(ctx context.Context, run *models.AgentRun, deploymentID, query string, limit int) ([]interface{}, error) {
	skills := []interface{}{}
	if d.discovery == nil {
		return skills, nil
	}
	request, err := skill.NormalizeDiscoveryRequest(skill.DiscoveryRequest{
		Scope: skill.ScopeReference{Kind: run.Scope.Kind, ID: run.Scope.ID}, DeploymentID: deploymentID, Query: query, Limit: limit,
	})
	if err != nil {
		return nil, err
	}
	page, err := d.discovery.DiscoverSkills(ctx, request)
	if err != nil {
		return nil, err
	}
	if page, err = skill.NormalizeDiscoveryPage(request, page); err != nil {
		return nil, err
	}
	for index := range page.Items {
		candidate := &page.Items[index]
		kind := skillSetupKindFor(candidate)
		if kind == "" {
			continue
		}
		item := map[string]interface{}{"type": FindAppsTypeSkill, "setup": FindAppsSetupSkill, "skillId": candidate.ID, "skillVersion": "latest",
			"name": candidate.Name, "setupKind": kind}
		if candidate.SourceIdentity != "" {
			item["sourceIdentity"] = candidate.SourceIdentity
		}
		if summary := strings.TrimSpace(candidate.Description); summary != "" {
			item["summary"] = models.TruncateRunes(summary, 240)
		}
		skills = append(skills, item)
	}
	return skills, nil
}

// skillSetupKindFor is the request_setup kind that sets a discovered Skill
// up for this Agent, or "" when the user cannot set it up from chat.
func skillSetupKindFor(candidate *skill.DiscoveryCandidate) string {
	switch {
	case candidate.Readiness == skill.DiscoveryReadinessNeedsInstallation:
		return "install"
	case candidate.Readiness == skill.DiscoveryReadinessBindable, skillCandidateNeedsConfigurationSetup(candidate):
		return "configure"
	}
	return ""
}

type requestConnectionArguments struct {
	App           interface{} `json:"app"`
	Reason        string      `json:"reason,omitempty"`
	TargetAgentID string      `json:"targetAgentId,omitempty"`
}

func decodeRequestConnectionArguments(arguments map[string]interface{}) (models.ConnectAppTarget, string, error) {
	var a requestConnectionArguments
	if err := decodeSkillBindingArguments(arguments, &a); err != nil {
		return models.ConnectAppTarget{}, "", refuseInteraction("the connection request arguments do not match the action schema")
	}
	reason := strings.TrimSpace(a.Reason)
	if utf8.RuneCountInString(reason) > 1000 {
		return models.ConnectAppTarget{}, "", refuseInteraction("reason must contain at most 1000 characters")
	}
	switch value := a.App.(type) {
	case string:
		slug := strings.TrimSpace(value)
		if strings.HasPrefix(strings.ToLower(slug), "https://") {
			return decodeAppAddress(slug, reason)
		}
		if !models.IsValidAppSlug(slug) {
			return models.ConnectAppTarget{}, "", refuseInteraction("app must be a slug copied from find_apps")
		}
		return models.ConnectAppTarget{CatalogSlug: slug}, reason, nil
	case map[string]interface{}:
		if len(value) != 1 {
			break
		}
		if id, _ := value["skill"].(string); id != "" {
			if !models.IsValidAppSlug(strings.TrimSpace(id)) {
				return models.ConnectAppTarget{}, "", refuseInteraction("app.skill must be a Skill app ID copied from find_apps")
			}
			return models.ConnectAppTarget{Skill: &models.ConnectAppSkill{ID: strings.TrimSpace(id)}}, reason, nil
		}
		if address, _ := value["address"].(string); address != "" {
			return decodeAppAddress(address, reason)
		}
	}
	return models.ConnectAppTarget{}, "", refuseInteraction("app must be a catalog slug, {\"skill\": \"...\"}, {\"address\": \"https://...\"} or {\"service\": {...}}")
}

func decodeAppAddress(value, reason string) (models.ConnectAppTarget, string, error) {
	address, err := models.NormalizeAppAddress(value)
	if err != nil {
		return models.ConnectAppTarget{}, "", refuseInteraction(err.Error())
	}
	parsed, _ := url.Parse(address)
	return models.ConnectAppTarget{Address: address, Name: parsed.Hostname(), SignIn: models.AppSignInUnknown}, reason, nil
}

// CatalogAppTarget is the card target of a catalog app: its name (the slug
// when it has none), sign-in and logo.
func CatalogAppTarget(entry AppCatalogEntry) models.ConnectAppTarget {
	target := models.ConnectAppTarget{Name: strings.TrimSpace(entry.Name), Official: entry.Official, SignIn: appSignIn(entry.SignIn), LogoSHA256: entry.LogoSHA256, LogoMonochrome: entry.LogoMonochrome}
	if entry.Skill != nil {
		target.Skill = &models.ConnectAppSkill{ID: entry.Skill.ID, Version: entry.Skill.Version}
	} else {
		target.CatalogSlug = entry.Slug
	}
	if target.Name == "" {
		target.Name = entry.Slug
	}
	if len(target.Name) > 256 {
		target.Name = models.TruncateRunes(target.Name, 64)
	}
	if !models.IsValidLogoDigest(target.LogoSHA256) {
		target.LogoSHA256, target.LogoMonochrome = "", false
	}
	return target
}

// requestConnection saves a connect card in the run's chat (under umbrella)
// for owner, the Agent or Team the app is connected for: the umbrella, or
// the Agent a builder names with targetAgentId.
func (d *ActionDispatcher) requestConnection(ctx context.Context, input agentrun.ActionDispatchInput, run *models.AgentRun, member string, umbrella, owner models.ObjectiveOwner) (map[string]interface{}, error) {
	if app, _ := input.Arguments["app"].(map[string]interface{}); app != nil && app["service"] != nil {
		return d.requestServiceConnection(ctx, input, run, member, umbrella, owner)
	}
	target, reason, err := decodeRequestConnectionArguments(input.Arguments)
	if err != nil {
		return nil, err
	}
	if target.CatalogSlug != "" || target.Skill != nil {
		catalog := d.apps.get()
		if catalog == nil {
			return nil, refuseInteraction("connecting apps from chat is unavailable on this host")
		}
		entry, getErr := catalogEntry(ctx, catalog, run.Scope, target)
		if getErr != nil {
			return nil, getErr
		}
		if entry == nil {
			return nil, refuseInteraction("no catalog app is " + ConnectAppKey(target) + "; call find_apps and copy the app of a result with type app. A Skill (type skill) is not connected: set it up with request_setup")
		}
		target = CatalogAppTarget(*entry)
	}
	// An app the owner can already use needs no card: the model gets its tools.
	set, err := d.runHostBindings(ctx, run, owner)
	if err != nil {
		return nil, err
	}
	tools, connected, err := d.connectedAppTools(ctx, run, owner, set, target)
	if err != nil {
		return nil, err
	}
	if connected {
		return map[string]interface{}{"connected": map[string]interface{}{
			"app": target.Name, "tools": listedToolNames(tools),
			"instruction": target.Name + " is already connected. Use its tools for this request; do not ask the user to connect it again.",
		}}, nil
	}
	// An app the umbrella uses per person is connected by the person asking;
	// a run with no person cannot ask anyone to.
	mode := ""
	personal, err := d.appUsedPerPerson(ctx, run, owner, set, target)
	if err != nil {
		return nil, err
	}
	if personal {
		mode = models.SkillSetupModePerPerson
		if run.ActingUser == "" {
			return nil, refuseInteraction(target.Name + " uses each person's own account, and no person asked for this run. Ask someone who manages " + umbrellaLabel(owner) + " to share an account with it")
		}
	}
	conversationID, messageID, err := d.skillSetupConversationOrigin(ctx, run, member, umbrella)
	if err != nil {
		return nil, refuseInteraction("an app can only be connected from a conversation with the user; ask them to connect " + target.Name + " in Settings, Connected apps")
	}
	id := connectAppRequestID(input.Call)
	if existing, getErr := d.store.GetSkillSetupRequest(ctx, run.Scope, id); getErr != nil {
		return nil, getErr
	} else if existing != nil {
		return SkillSetupRequestResult(existing)
	}
	// An unanswered card for the app is reused only within this run and for
	// the same person: a card resumes only the run that made it.
	current, err := d.store.ListSkillSetupRequests(ctx, run.Scope, owner.ID, conversationID)
	if err != nil {
		return nil, err
	}
	for _, r := range current {
		if r.Kind != models.SkillSetupKindConnectApp || r.App == nil || !sameConnectAppTarget(*r.App, target) || r.RunID != run.ID || r.RequestedFor != run.ActingUser {
			continue
		}
		if r.Status == "pending" {
			return SkillSetupRequestResult(r)
		}
		if r.Status == "dismissed" && r.RunID == run.ID {
			return nil, refuseInteraction("the user chose not to connect " + target.Name + " in this reply; do not ask again now")
		}
	}
	if reason == "" {
		reason = "Connect " + target.Name + " to continue in this chat."
	}
	now := time.Now().UTC()
	skillID, skillVersion := mcp.SkillID, mcp.SkillVersion
	if target.Skill != nil {
		skillID, skillVersion = target.Skill.ID, target.Skill.Version
	}
	r := &models.SkillSetupRequest{ID: id, Scope: run.Scope, Owner: owner, DeploymentID: owner.ID, AgentID: member, ConversationID: conversationID, TriggerMessageID: messageID,
		RunID: run.ID, ActionCallID: input.Call.ID, Kind: models.SkillSetupKindConnectApp, SkillID: skillID, SkillVersion: skillVersion,
		SkillName: target.Name, App: &target, RequestedFor: run.ActingUser, Mode: mode, Reason: reason, Status: "pending", Revision: 1, CreatedAt: now, UpdatedAt: now}
	if err := d.store.SaveSkillSetupRequest(ctx, r, 0); err != nil {
		if errors.Is(err, models.ErrSkillSetupConflict) {
			if replay, readErr := d.store.GetSkillSetupRequest(ctx, run.Scope, id); readErr == nil && replay != nil {
				return SkillSetupRequestResult(replay)
			}
		}
		return nil, err
	}
	return SkillSetupRequestResult(r)
}

// runHostBindings are the host bindings (connected apps) of owner as the
// run uses them: the run's umbrella, or the Agent a builder in its own chat
// acts for (skillActionTarget checked it), read as that Agent for the
// person the run acts for.
func (d *ActionDispatcher) runHostBindings(ctx context.Context, run *models.AgentRun, owner models.ObjectiveOwner) (*skill.HostBindingSet, error) {
	if run == nil {
		return &skill.HostBindingSet{}, nil
	}
	actor := models.RunSkillActor(run)
	if models.OwnerOfSkillUmbrella(actor.Umbrella) != owner {
		if owner.Type != models.OwnerTypeAgent || run.Owner != (models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: run.AssignedAgentID}) {
			return &skill.HostBindingSet{}, nil
		}
		actor = skill.RunActor{RunID: run.ID, AgentID: owner.ID, Umbrella: models.SkillUmbrella(owner), ActingUser: run.ActingUser}
	}
	return d.catalog.HostBindings(ctx, skill.ScopeReference{Kind: run.Scope.Kind, ID: run.Scope.ID}, owner.ID, actor)
}

func appSignIn(value string) string {
	switch value {
	case models.AppSignInOAuth, models.AppSignInAPIKey, models.AppSignInNone:
		return value
	}
	return models.AppSignInUnknown
}

// ConnectAppKey is the host's key of an app: its catalog slug, "skill:" and
// a Skill app's ID, "service:" and a service connection's ID, or for an
// address "custom:" and the first 24 hex digits of the address's SHA-256.
func ConnectAppKey(target models.ConnectAppTarget) string {
	if target.Service != nil {
		return models.ServiceConnectionAppKey(target.Service.ConnectionID)
	}
	if target.Skill != nil {
		return "skill:" + target.Skill.ID
	}
	if target.CatalogSlug != "" {
		return target.CatalogSlug
	}
	sum := sha256.Sum256([]byte(target.Address))
	return "custom:" + hex.EncodeToString(sum[:])[:24]
}

func sameConnectAppTarget(left, right models.ConnectAppTarget) bool {
	if left.Service != nil || right.Service != nil {
		return left.Service != nil && right.Service != nil && left.Service.ConnectionID == right.Service.ConnectionID
	}
	if left.Skill != nil || right.Skill != nil {
		return left.Skill != nil && right.Skill != nil && left.Skill.ID == right.Skill.ID
	}
	if left.CatalogSlug != "" || right.CatalogSlug != "" {
		return strings.EqualFold(left.CatalogSlug, right.CatalogSlug)
	}
	return left.Address == right.Address
}

// ConnectedAppBinding returns the host binding (a connected app) in set that
// connects an MCP target: the connection made from that catalog entry, or to
// that address. Nil when none does, and for a Skill app or a service.
func ConnectedAppBinding(set *skill.HostBindingSet, target models.ConnectAppTarget) *skill.Binding {
	if set == nil || target.Skill != nil || target.Service != nil {
		return nil
	}
	for _, binding := range set.Bindings {
		if binding == nil || binding.SkillID != mcp.SkillID || binding.Disabled {
			continue
		}
		if target.CatalogSlug != "" {
			for _, service := range set.Services[binding.ID] {
				if strings.EqualFold(strings.TrimSpace(service), target.CatalogSlug) {
					return binding
				}
			}
			continue
		}
		endpoint, _ := binding.Config["endpoint"].(string)
		if normalized, err := models.NormalizeAppAddress(endpoint); err == nil && target.Address != "" && normalized == target.Address {
			return binding
		}
	}
	return nil
}

// ConnectedAppToolNames lists a connected app's model tool names.
func ConnectedAppToolNames(ctx context.Context, catalog *skill.Catalog, binding *skill.Binding) ([]string, error) {
	var definition *skill.Definition
	var err error
	if strings.TrimSpace(binding.SourceIdentity) == "" {
		definition, err = catalog.GetDefinition(ctx, binding.SkillID, binding.SkillVersion)
	} else {
		definition, err = catalog.GetDefinitionVariant(ctx, binding.SkillID, binding.SkillVersion, binding.SourceIdentity)
	}
	if err != nil {
		return nil, err
	}
	tools := make([]string, 0, len(binding.Tools))
	for _, tool := range binding.Tools {
		tools = append(tools, skill.BindingToolModelName(definition, binding, tool.Name))
	}
	sort.Strings(tools)
	return tools, nil
}

// listedToolNames bounds a tool list for a model-facing result.
func listedToolNames(tools []string) []interface{} {
	listed := make([]interface{}, 0, min(len(tools), maximumConnectedAppToolsNamed)+1)
	for index, tool := range tools {
		if index == maximumConnectedAppToolsNamed {
			listed = append(listed, fmt.Sprintf("and %d more", len(tools)-index))
			break
		}
		listed = append(listed, tool)
	}
	return listed
}

// PendingConnectAppRequestFromAction returns the request a succeeded
// request_connection call created for its own Run when it still waits for
// the user.
func PendingConnectAppRequestFromAction(ctx context.Context, store models.SkillSetupRequestStore, call *models.ActionCall) *models.SkillSetupRequest {
	if call == nil || store == nil || call.Status != models.ActionCallStatusSucceeded || call.SkillID != models.SkillManagementSkillID || !agentrun.OpensConnectCard(call.Action) {
		return nil
	}
	id := agentrun.InteractionRequestID(call, "setupRequest")
	if id == "" {
		return nil
	}
	// Read the durable record: the user may have connected the app between
	// dispatch and this commit, and a settled request must not park the Run.
	current, err := store.GetSkillSetupRequest(ctx, call.Scope, id)
	if err != nil || current == nil || current.Kind != models.SkillSetupKindConnectApp || current.RunID != call.RunID || current.Status != "pending" {
		return nil
	}
	return current
}

// ConnectAppResolutionInstruction is the durable guidance given to a Run
// woken by its connect card. tools are the app's model tool names.
func ConnectAppResolutionInstruction(r *models.SkillSetupRequest, tools []string) string {
	name := r.SkillName
	if r.Status == "dismissed" {
		return "The user chose not to connect " + name + " now. Do not ask again in this reply; explain what remains blocked and offer an alternative."
	}
	if r.App != nil && r.App.Service != nil && !models.ServiceSignInMountable(r.App.SignIn) {
		return "The user saved " + name + ". The live browser can use it now; you never see its values. Continue the user's request."
	}
	if r.App != nil && r.App.Service != nil {
		return "The user saved " + name + ". Run verify_connection with connection " + r.App.Service.Name + ", then continue the user's request."
	}
	message := "The user connected " + name + "."
	if len(tools) > 0 {
		named := make([]string, 0, len(tools))
		for _, tool := range listedToolNames(tools) {
			named = append(named, tool.(string))
		}
		message += " Its tools are now available: " + strings.Join(named, ", ") + "."
	}
	return message + " Continue the user's original request with them."
}

// catalogEntry reads target's catalog entry: a Skill app or an MCP app.
func catalogEntry(ctx context.Context, catalog AppCatalog, scope models.Scope, target models.ConnectAppTarget) (*AppCatalogEntry, error) {
	if target.Skill != nil {
		entry, err := catalog.GetSkillApp(ctx, scope, target.Skill.ID)
		if err != nil || entry == nil || entry.Skill == nil || entry.Skill.ID != target.Skill.ID {
			return nil, err
		}
		return entry, nil
	}
	entry, err := catalog.GetApp(ctx, scope, target.CatalogSlug)
	if err != nil || entry == nil || entry.Skill != nil {
		return nil, err
	}
	return entry, nil
}

// connectedAppTools reports whether target is connected for the run under
// owner, with its model tool names: an MCP app's host binding in set, or a
// Skill app whose binding has every account available for the run's person.
func (d *ActionDispatcher) connectedAppTools(ctx context.Context, run *models.AgentRun, owner models.ObjectiveOwner, set *skill.HostBindingSet, target models.ConnectAppTarget) ([]string, bool, error) {
	if target.Skill == nil {
		binding := ConnectedAppBinding(set, target)
		if binding == nil {
			return nil, false, nil
		}
		tools, err := ConnectedAppToolNames(ctx, d.catalog, binding)
		return tools, err == nil, err
	}
	if d.accounts == nil {
		return nil, false, nil
	}
	binding, tools, err := SkillAppBinding(ctx, d.catalog, d.accounts, run.Scope, owner, run.ID, run.ActingUser, target.Skill.ID)
	return tools, binding != nil, err
}

// appUsedPerPerson reports whether owner uses target with each person's own
// account: an MCP app enabled per person, or a Skill app binding with a
// per_person slot.
func (d *ActionDispatcher) appUsedPerPerson(ctx context.Context, run *models.AgentRun, owner models.ObjectiveOwner, set *skill.HostBindingSet, target models.ConnectAppTarget) (bool, error) {
	if target.Skill == nil {
		_, personal := set.PersonalApps[ConnectAppKey(target)]
		return personal, nil
	}
	binding, err := skillAppBindingOf(ctx, d.catalog, run.Scope, owner, target.Skill.ID)
	if err != nil || binding == nil {
		return false, err
	}
	return skill.BindingUsesPersonCredentials(binding), nil
}

// skillAppBindingOf returns owner's enabled binding of the Skill, or nil.
func skillAppBindingOf(ctx context.Context, catalog *skill.Catalog, scope models.Scope, owner models.ObjectiveOwner, skillID string) (*skill.Binding, error) {
	bindings, err := catalog.ListBindings(ctx, skill.ScopeReference{Kind: scope.Kind, ID: scope.ID}, owner.ID)
	if err != nil {
		return nil, err
	}
	for _, binding := range bindings {
		if binding != nil && !binding.Disabled && binding.SkillID == skillID {
			return binding, nil
		}
	}
	return nil, nil
}

// SkillAppBinding returns owner's enabled binding of the Skill app when
// every account its effective actions need is available for actingUser in
// run runID, with
// the binding's model action names. Nil when the app is not connected.
func SkillAppBinding(ctx context.Context, catalog *skill.Catalog, accounts AccountAvailability, scope models.Scope, owner models.ObjectiveOwner, runID, actingUser, skillID string) (*skill.Binding, []string, error) {
	binding, err := skillAppBindingOf(ctx, catalog, scope, owner, skillID)
	if err != nil || binding == nil {
		return nil, nil, err
	}
	var definition *skill.Definition
	if strings.TrimSpace(binding.SourceIdentity) == "" {
		definition, err = catalog.GetDefinition(ctx, binding.SkillID, binding.SkillVersion)
	} else {
		definition, err = catalog.GetDefinitionVariant(ctx, binding.SkillID, binding.SkillVersion, binding.SourceIdentity)
	}
	if err != nil {
		return nil, nil, err
	}
	requirements := map[string]skill.CredentialRequirement{}
	effective := skill.EffectiveActions(binding, definition)
	tools := make([]string, 0, len(effective))
	for _, name := range effective {
		action, ok := definition.Actions[name]
		if !ok || action.HostOnly {
			continue
		}
		tools = append(tools, definition.ID+"."+name)
		for _, requirement := range action.Credentials {
			if _, held := binding.Credentials[requirement.Name]; !held {
				if !requirement.Optional {
					return nil, nil, nil
				}
				continue
			}
			requirements[requirement.Name] = requirement
		}
	}
	if len(requirements) > 0 {
		available, err := accounts.AccountsAvailable(ctx, scope, owner, runID, actingUser, binding, requirements)
		if err != nil || !available {
			return nil, nil, err
		}
	}
	sort.Strings(tools)
	return binding, tools, nil
}
