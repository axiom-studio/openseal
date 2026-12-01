package skill

import (
	"sort"

	"github.com/axiom-studio/openseal/pkg/capability"
)

// App connect methods, derived from a Skill's credential requirements.
const (
	AppConnectSignIn = "sign-in"
	AppConnectKey    = "key"
)

// App is a Skill people connect from Connected apps, as hosts list it.
type App struct {
	Summary  string          `json:"summary"`
	DocsURL  string          `json:"docsUrl,omitempty"`
	Replaces string          `json:"replaces,omitempty"`
	Access   []string        `json:"access,omitempty"`
	SignIn   *AppSignIn      `json:"signIn,omitempty"`
	Account  *AppAccountForm `json:"account,omitempty"`
}

// Connect is the app's connect method.
func (a *App) Connect() string {
	if a.SignIn != nil {
		return AppConnectSignIn
	}
	return AppConnectKey
}

// AppSignIn is the one sign-in a sign-in app asks for: the credential kind
// it fills and the union of every action's OAuth 2 requirement.
type AppSignIn struct {
	Kind        string                       `json:"kind"`
	Requirement capability.OAuth2Requirement `json:"requirement"`
}

// AppAccountForm is the form of a key app.
type AppAccountForm struct {
	Fields []AppFormField `json:"fields"`
}

// AppFormField is one field of a key app's form. It is wire-compatible with
// mcp.CredentialField. Every credential kind is a secret, so Secret is always
// true; Optional holds when every requirement of the kind is optional.
type AppFormField struct {
	Name        string `json:"name"`
	Kind        string `json:"kind"`
	Label       string `json:"label"`
	Placeholder string `json:"placeholder,omitempty"`
	Hint        string `json:"hint,omitempty"`
	Secret      bool   `json:"secret"`
	Optional    bool   `json:"optional,omitempty"`
}

// AppOf returns the Skill's app, or false when it is not one. It reads a
// definition validateApp accepted.
func AppOf(definition *Definition) (*App, bool) {
	if definition == nil || definition.Summary == "" {
		return nil, false
	}
	app := &App{Summary: definition.Summary, DocsURL: definition.DocsURL, Replaces: definition.Replaces,
		Access: append([]string(nil), definition.Access...)}
	requirements := appCredentialRequirements(definition)
	for _, requirement := range requirements {
		if requirement.OAuth2 == nil {
			continue
		}
		if app.SignIn == nil {
			app.SignIn = &AppSignIn{Kind: requirement.Kind, Requirement: capability.OAuth2Requirement{
				Provider: requirement.OAuth2.Provider, Subject: requirement.OAuth2.Subject, Resource: requirement.OAuth2.Resource}}
		}
		app.SignIn.Requirement.Scopes = append(app.SignIn.Requirement.Scopes, requirement.OAuth2.Scopes...)
	}
	if app.SignIn != nil {
		app.SignIn.Requirement.Scopes = sortedUnique(app.SignIn.Requirement.Scopes)
		return app, true
	}
	if definition.Account == nil {
		return nil, false
	}
	form := &AppAccountForm{Fields: make([]AppFormField, 0, len(definition.Account.Fields))}
	for _, field := range definition.Account.Fields {
		optional := true
		for _, requirement := range requirements {
			if requirement.Kind == field.Kind && !requirement.Optional {
				optional = false
			}
		}
		form.Fields = append(form.Fields, AppFormField{Name: field.Name, Kind: field.Kind, Label: field.Label,
			Placeholder: field.Placeholder, Hint: field.Hint, Secret: true, Optional: optional})
	}
	app.Account = form
	return app, true
}

// AppAccountKind reports whether kind is filled by a field of the Skill's
// app account.
func AppAccountKind(definition *Definition, kind string) bool {
	if definition == nil || definition.Account == nil || kind == "" {
		return false
	}
	for _, field := range definition.Account.Fields {
		if field.Kind == kind {
			return true
		}
	}
	return false
}

// appCredentialRequirements are the action and prompt requirements, in
// action name order.
func appCredentialRequirements(definition *Definition) []CredentialRequirement {
	names := make([]string, 0, len(definition.Actions))
	for name := range definition.Actions {
		names = append(names, name)
	}
	sort.Strings(names)
	var requirements []CredentialRequirement
	for _, name := range names {
		requirements = append(requirements, definition.Actions[name].Credentials...)
	}
	if definition.Prompt != nil {
		requirements = append(requirements, definition.Prompt.Credentials...)
	}
	return requirements
}

func sortedUnique(values []string) []string {
	seen := make(map[string]bool, len(values))
	result := make([]string, 0, len(values))
	for _, value := range values {
		if !seen[value] {
			seen[value] = true
			result = append(result, value)
		}
	}
	sort.Strings(result)
	return result
}
