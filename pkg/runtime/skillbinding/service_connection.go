package skillbinding

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/axiom-studio/openseal/pkg/mcp"
	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
	"github.com/axiom-studio/openseal/pkg/skill"
)

// Service connections: request_connection with {"service": {...}} saves the
// umbrella's definition of a service and shows a connect card for its
// values; update_connection changes the definition. verify_connection, the
// host tool that checks one, is in modelstep.

func serviceFieldsSchema() map[string]interface{} {
	return map[string]interface{}{"type": "array", "minItems": 1, "maxItems": models.MaximumServiceConnectionFields,
		"description": "The values the person enters, such as an API key, or host, user and password. Each is a file /run/secrets/<name>/<field name> while a command that mounts the connection runs.",
		"items": map[string]interface{}{"type": "object", "additionalProperties": false, "properties": map[string]interface{}{
			"name":   map[string]interface{}{"type": "string", "pattern": `^[a-z][a-z0-9_]{0,39}$`, "description": "File name, such as api_key."},
			"label":  map[string]interface{}{"type": "string", "minLength": 1, "maxLength": models.MaximumServiceConnectionLabel, "description": "What the card calls it, such as API key."},
			"hint":   map[string]interface{}{"type": "string", "maxLength": models.MaximumServiceConnectionHint, "description": "Where the person finds it, such as Settings, Developers, API keys."},
			"secret": map[string]interface{}{"type": "boolean", "description": "true for keys and passwords: the card hides what the person types."},
		}, "required": []interface{}{"name", "label", "secret"}}}
}

func serviceNotesSchema() map[string]interface{} {
	return map[string]interface{}{"type": "string", "maxLength": models.MaximumServiceConnectionNotes,
		"description": "How to use it: the address, how the credential is sent (header, query, connection string), and anything you learned. You see these notes in later chats; the card shows them to the person."}
}

func serviceVerifySchema() map[string]interface{} {
	return map[string]interface{}{"type": "string", "minLength": 1, "maxLength": models.MaximumServiceConnectionVerify,
		"description": "A bash command that exits 0 only when the values work, reading them from /run/secrets/<name>/, such as curl -fsS -H \"Authorization: Bearer $(cat /run/secrets/acme/api_key)\" https://api.acme.com/v1/me."}
}

func serviceWebsiteSchema() map[string]interface{} {
	return map[string]interface{}{"type": "string", "minLength": 9, "maxLength": models.MaximumAppAddress,
		"description": "website-login only: the site's https origin, such as https://shop.example.com."}
}

func serviceDefinitionSchema() map[string]interface{} {
	signIns := make([]interface{}, 0, len(models.ServiceSignIns))
	for _, signIn := range models.ServiceSignIns {
		signIns = append(signIns, signIn)
	}
	return map[string]interface{}{"type": "object", "additionalProperties": false, "properties": map[string]interface{}{
		"name":    map[string]interface{}{"type": "string", "pattern": `^[a-z][a-z0-9-]{0,39}$`, "description": "Your handle for it, such as acme-orders: lowercase letters, digits and dashes."},
		"title":   map[string]interface{}{"type": "string", "minLength": 1, "maxLength": models.MaximumServiceConnectionTitle, "description": "What the card calls it, such as Acme Orders API."},
		"kind":    map[string]interface{}{"type": "string", "enum": []interface{}{models.ServiceKindAPI, models.ServiceKindDatabase, models.ServiceKindOther}},
		"signIn":  map[string]interface{}{"type": "string", "enum": signIns, "description": "api-key for one key, database for database credentials, secrets for any other values a command uses. website-login (a username and password for a website) and payment-card are for the live browser: their fields are fixed, so leave fields and verify out."},
		"website": serviceWebsiteSchema(),
		"fields":  serviceFieldsSchema(),
		"notes":   serviceNotesSchema(),
		"verify":  serviceVerifySchema(),
	}, "required": []interface{}{"name", "title", "kind", "signIn"}}
}

func updateConnectionAction() skill.Action {
	return skill.Action{Name: agentrun.SkillActionUpdateConnection,
		Description: "Fix the definition of one of your service connections (from the run context) without asking the person again: its title, notes, verify command or fields. Use it when a command fails because of the address, header, path or another detail you got wrong, not when the service refused the values themselves (then call request_connection with the same name so the person enters them again). The connection needs verify_connection again afterwards. Changing which fields there are shows the person a card to enter the new values and pauses this work until they do.",
		Risk:        skill.RiskLevelRead, SideEffect: skill.SideEffectNone, Idempotency: skill.IdempotencySupported, Retry: skill.ActionRetryPolicy{MaxAttempts: 1},
		InputSchema: map[string]interface{}{"type": "object", "additionalProperties": false, "properties": map[string]interface{}{
			"connection":                   map[string]interface{}{"type": "string", "pattern": `^[a-z][a-z0-9-]{0,39}$`, "description": "The connection's name."},
			"title":                        map[string]interface{}{"type": "string", "minLength": 1, "maxLength": models.MaximumServiceConnectionTitle},
			"website":                      serviceWebsiteSchema(),
			"notes":                        serviceNotesSchema(),
			"verify":                       serviceVerifySchema(),
			"fields":                       serviceFieldsSchema(),
			"reason":                       map[string]interface{}{"type": "string", "maxLength": 1000, "description": "Optional; shown on the card when the fields change."},
			SkillActionTargetAgentArgument: skillActionTargetAgentProperty(),
		}, "required": []interface{}{"connection"}},
		OutputSchema: map[string]interface{}{"type": "object", "additionalProperties": false, "properties": map[string]interface{}{
			"connection":   map[string]interface{}{"type": "object"},
			"setupRequest": map[string]interface{}{"type": "object"},
			"refused":      map[string]interface{}{"type": "object"},
		}}}
}

type serviceDefinitionArguments struct {
	Name    string                          `json:"name"`
	Title   string                          `json:"title"`
	Kind    string                          `json:"kind"`
	SignIn  string                          `json:"signIn"`
	Website string                          `json:"website,omitempty"`
	Fields  []models.ServiceConnectionField `json:"fields,omitempty"`
	Notes   string                          `json:"notes,omitempty"`
	Verify  string                          `json:"verify"`
}

type requestServiceArguments struct {
	App struct {
		Service serviceDefinitionArguments `json:"service"`
	} `json:"app"`
	Reason        string `json:"reason,omitempty"`
	TargetAgentID string `json:"targetAgentId,omitempty"`
}

type updateConnectionArguments struct {
	Connection    string                          `json:"connection"`
	Title         *string                         `json:"title,omitempty"`
	Website       *string                         `json:"website,omitempty"`
	Notes         *string                         `json:"notes,omitempty"`
	Verify        *string                         `json:"verify,omitempty"`
	Fields        []models.ServiceConnectionField `json:"fields,omitempty"`
	Reason        string                          `json:"reason,omitempty"`
	TargetAgentID string                          `json:"targetAgentId,omitempty"`
}

// fillFixedServiceFields gives a connection whose sign-in kind fixes its
// fields those fields. The agent may not write them.
func fillFixedServiceFields(c *models.ServiceConnection, written []models.ServiceConnectionField) error {
	fixed := models.ServiceSignInFixedFields(c.SignIn)
	if fixed == nil {
		return nil
	}
	if len(written) > 0 {
		return refuseInteraction("the fields of a " + c.SignIn + " connection are fixed; leave fields out")
	}
	c.Fields = fixed
	return nil
}

func boundedCardReason(reason string) (string, error) {
	reason = strings.TrimSpace(reason)
	if utf8.RuneCountInString(reason) > 1000 {
		return "", refuseInteraction("reason must contain at most 1000 characters")
	}
	return reason, nil
}

// serviceConnectionRefusal turns an invalid definition into a refusal the
// model can correct.
func serviceConnectionRefusal(err error) error {
	var invalid *models.ServiceConnectionValidationError
	if errors.As(err, &invalid) {
		return refuseInteraction(invalid.Error())
	}
	return err
}

// requestServiceConnection saves owner's definition of a service (a new one,
// or the one with the same name) and shows a connect card for its values in
// the run's chat. The Run pauses until the person saves or dismisses it.
func (d *ActionDispatcher) requestServiceConnection(ctx context.Context, input agentrun.ActionDispatchInput, run *models.AgentRun, member string, umbrella, owner models.ObjectiveOwner) (map[string]interface{}, error) {
	var a requestServiceArguments
	if err := decodeSkillBindingArguments(input.Arguments, &a); err != nil {
		return nil, refuseInteraction("the connection request arguments do not match the action schema")
	}
	reason, err := boundedCardReason(a.Reason)
	if err != nil {
		return nil, err
	}
	definition := a.App.Service
	candidate := &models.ServiceConnection{Name: definition.Name, Title: strings.TrimSpace(definition.Title), Kind: definition.Kind, SignIn: definition.SignIn,
		Website: strings.TrimSpace(definition.Website), Fields: definition.Fields, Notes: strings.TrimSpace(definition.Notes), Verify: strings.TrimSpace(definition.Verify)}
	if err := fillFixedServiceFields(candidate, definition.Fields); err != nil {
		return nil, err
	}
	if err := candidate.ValidateDefinition(); err != nil {
		return nil, serviceConnectionRefusal(err)
	}
	conversationID, messageID, err := d.skillSetupConversationOrigin(ctx, run, member, umbrella)
	if err != nil {
		return nil, refuseInteraction("a service can only be connected from a conversation with the user")
	}
	if existing, getErr := d.store.GetSkillSetupRequest(ctx, run.Scope, connectAppRequestID(input.Call)); getErr != nil {
		return nil, getErr
	} else if existing != nil {
		return SkillSetupRequestResult(existing)
	}
	connection, err := d.saveServiceDefinition(ctx, run.Scope, owner, candidate)
	if err != nil {
		return nil, err
	}
	return d.openServiceConnectionCard(ctx, input, run, member, owner, connection, reason, conversationID, messageID)
}

// saveServiceDefinition creates owner's connection named candidate.Name, or
// replaces the definition of the existing one. Either way it is unverified:
// what was checked no longer describes it.
func (d *ActionDispatcher) saveServiceDefinition(ctx context.Context, scope models.Scope, owner models.ObjectiveOwner, candidate *models.ServiceConnection) (*models.ServiceConnection, error) {
	current, err := serviceConnectionNamed(ctx, d.store, scope, owner, candidate.Name)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	if current == nil {
		connection := models.CloneServiceConnection(candidate)
		connection.Scope, connection.Owner, connection.ID = scope, owner, models.NewServiceConnectionID()
		connection.Status, connection.Revision, connection.CreatedAt, connection.UpdatedAt = models.ServiceConnectionUnverified, 1, now, now
		if err := d.store.SaveServiceConnection(ctx, connection, 0); err != nil {
			return nil, serviceConnectionRefusal(err)
		}
		return connection, nil
	}
	next := models.CloneServiceConnection(current)
	next.Title, next.Kind, next.SignIn, next.Website, next.Fields, next.Notes, next.Verify = candidate.Title, candidate.Kind, candidate.SignIn, candidate.Website, candidate.Fields, candidate.Notes, candidate.Verify
	next.Status = models.ServiceConnectionUnverified
	return d.replaceServiceConnection(ctx, current, next, now)
}

// replaceServiceConnection saves next, with the status the caller set, over
// current.
func (d *ActionDispatcher) replaceServiceConnection(ctx context.Context, current, next *models.ServiceConnection, now time.Time) (*models.ServiceConnection, error) {
	next.Revision, next.UpdatedAt = current.Revision+1, now
	if err := d.store.SaveServiceConnection(ctx, next, current.Revision); err != nil {
		if errors.Is(err, models.ErrServiceConnectionConflict) {
			return nil, refuseInteraction("the connection " + current.Name + " changed at the same time; read it again from the run context and retry")
		}
		return nil, serviceConnectionRefusal(err)
	}
	return next, nil
}

// serviceConnectionNamed returns owner's connection with the name, or nil.
func serviceConnectionNamed(ctx context.Context, store models.ServiceConnectionStore, scope models.Scope, owner models.ObjectiveOwner, name string) (*models.ServiceConnection, error) {
	connections, err := store.ListServiceConnections(ctx, scope, owner)
	if err != nil {
		return nil, err
	}
	for _, connection := range connections {
		if connection != nil && connection.Name == name {
			return connection, nil
		}
	}
	return nil, nil
}

func connectAppRequestID(call *models.ActionCall) string { return "connect-app:" + call.ID }

// openServiceConnectionCard shows the connect card for connection's values.
// The person asking enters their own; a run with no person asks the
// umbrella's managers. An unanswered card for it in this run is reused.
func (d *ActionDispatcher) openServiceConnectionCard(ctx context.Context, input agentrun.ActionDispatchInput, run *models.AgentRun, member string, owner models.ObjectiveOwner,
	connection *models.ServiceConnection, reason, conversationID, messageID string) (map[string]interface{}, error) {
	target := models.ConnectAppTarget{Service: &models.ConnectAppService{ConnectionID: connection.ID, Name: connection.Name}, Name: connection.Title, SignIn: connection.SignIn}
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
		if r.Status == "dismissed" {
			return nil, refuseInteraction("the user chose not to connect " + connection.Title + " in this reply; do not ask again now")
		}
	}
	mode := ""
	if run.ActingUser != "" {
		mode = models.SkillSetupModePerPerson
	}
	if reason == "" {
		reason = "Connect " + connection.Title + " to continue in this chat."
	}
	now := time.Now().UTC()
	id := connectAppRequestID(input.Call)
	r := &models.SkillSetupRequest{ID: id, Scope: run.Scope, Owner: owner, DeploymentID: owner.ID, AgentID: member, ConversationID: conversationID, TriggerMessageID: messageID,
		RunID: run.ID, ActionCallID: input.Call.ID, Kind: models.SkillSetupKindConnectApp, SkillID: mcp.SkillID, SkillVersion: mcp.SkillVersion,
		SkillName: connection.Title, App: &target, RequestedFor: run.ActingUser, Mode: mode, Reason: reason, Status: "pending", Revision: 1, CreatedAt: now, UpdatedAt: now}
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

// updateConnection changes owner's connection definition. Changing which
// fields it has shows a connect card for the new values.
func (d *ActionDispatcher) updateConnection(ctx context.Context, input agentrun.ActionDispatchInput, run *models.AgentRun, member string, umbrella, owner models.ObjectiveOwner) (map[string]interface{}, error) {
	var a updateConnectionArguments
	if err := decodeSkillBindingArguments(input.Arguments, &a); err != nil {
		return nil, refuseInteraction("the update arguments do not match the action schema")
	}
	reason, err := boundedCardReason(a.Reason)
	if err != nil {
		return nil, err
	}
	if existing, getErr := d.store.GetSkillSetupRequest(ctx, run.Scope, connectAppRequestID(input.Call)); getErr != nil {
		return nil, getErr
	} else if existing != nil {
		return SkillSetupRequestResult(existing)
	}
	current, err := serviceConnectionNamed(ctx, d.store, run.Scope, owner, a.Connection)
	if err != nil {
		return nil, err
	}
	if current == nil {
		return nil, refuseInteraction("there is no connection named " + a.Connection + " for " + umbrellaLabel(owner) + "; define it with request_connection")
	}
	next := models.CloneServiceConnection(current)
	if a.Title != nil {
		next.Title = strings.TrimSpace(*a.Title)
	}
	if a.Website != nil {
		next.Website = strings.TrimSpace(*a.Website)
	}
	if a.Notes != nil {
		next.Notes = strings.TrimSpace(*a.Notes)
	}
	if a.Verify != nil {
		next.Verify = strings.TrimSpace(*a.Verify)
	}
	if models.ServiceSignInFixedFields(next.SignIn) != nil && a.Fields != nil {
		return nil, refuseInteraction("the fields of a " + next.SignIn + " connection are fixed; leave fields out")
	}
	if a.Fields != nil {
		next.Fields = a.Fields
	}
	// A connection nothing verifies keeps its status: its saved values did
	// not change. Any other needs verify_connection again.
	if next.Verifiable() {
		next.Status = models.ServiceConnectionUnverified
	}
	if err := next.ValidateDefinition(); err != nil {
		return nil, serviceConnectionRefusal(err)
	}
	newValues := !models.SameServiceConnectionFields(current.Fields, next.Fields)
	conversationID, messageID := "", ""
	if newValues {
		if conversationID, messageID, err = d.skillSetupConversationOrigin(ctx, run, member, umbrella); err != nil {
			return nil, refuseInteraction("new fields need the person to enter them, which only works in a conversation with the user")
		}
	}
	saved, err := d.replaceServiceConnection(ctx, current, next, time.Now().UTC())
	if err != nil {
		return nil, err
	}
	if newValues {
		return d.openServiceConnectionCard(ctx, input, run, member, owner, saved, reason, conversationID, messageID)
	}
	instruction := "Saved."
	if saved.Verifiable() {
		instruction = "Saved. Run verify_connection with connection " + saved.Name + " to check it before you use it."
	}
	return map[string]interface{}{"connection": map[string]interface{}{"name": saved.Name, "status": saved.Status, "instruction": instruction}}, nil
}
