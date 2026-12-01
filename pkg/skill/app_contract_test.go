package skill

import (
	"reflect"
	"strings"
	"testing"

	"github.com/axiom-studio/openseal/pkg/capability"
)

func googleRequirement(t *testing.T, scopes ...string) *OAuth2Requirement {
	t.Helper()
	requirement, err := capability.NormalizeOAuth2Requirement(&OAuth2Requirement{Provider: "google", Subject: OAuth2SubjectUser, Scopes: scopes})
	if err != nil {
		t.Fatal(err)
	}
	return requirement
}

func signInAppDefinition(t *testing.T) *Definition {
	definition := testSkillDefinition()
	deploy := definition.Actions["deploy"]
	deploy.Credentials = []CredentialRequirement{{Name: "google", Kind: "google_access_token", OAuth2: googleRequirement(t, "https://www.googleapis.com/auth/drive")}}
	read := deploy
	read.Name = "read"
	read.Credentials = []CredentialRequirement{{Name: "google", Kind: "google_access_token", OAuth2: googleRequirement(t, "https://www.googleapis.com/auth/calendar.events", "https://www.googleapis.com/auth/drive")}}
	definition.Actions = map[string]Action{"deploy": deploy, "read": read}
	definition.Summary = "Drive and Calendar."
	definition.DocsURL = "https://support.google.com/accounts"
	definition.Access = []string{"Read and edit Drive files", "Manage calendar events"}
	return definition
}

func keyAppDefinition() *Definition {
	definition := testSkillDefinition()
	definition.Summary = "Deploy releases."
	definition.Account = &AppAccount{Fields: []AppAccountField{{Name: "api_token", Kind: "git-token", Label: "API token", Placeholder: "Paste your token", Hint: "Settings, then API."}}}
	return definition
}

type AppAccount = capability.AppAccount
type AppAccountField = capability.AppAccountField

func TestValidateAppAcceptsSignInApp(t *testing.T) {
	definition := signInAppDefinition(t)
	if err := validateDefinition(definition); err != nil {
		t.Fatal(err)
	}
	app, ok := AppOf(definition)
	if !ok || app.Connect() != AppConnectSignIn || app.Account != nil {
		t.Fatalf("app = %#v", app)
	}
	want := AppSignIn{Kind: "google_access_token", Requirement: capability.OAuth2Requirement{Provider: "google", Subject: OAuth2SubjectUser,
		Scopes: []string{"https://www.googleapis.com/auth/calendar.events", "https://www.googleapis.com/auth/drive"}}}
	if !reflect.DeepEqual(*app.SignIn, want) {
		t.Fatalf("sign-in = %#v, want the union %#v", *app.SignIn, want)
	}
}

func TestValidateAppAcceptsKeyApp(t *testing.T) {
	definition := keyAppDefinition()
	if err := validateDefinition(definition); err != nil {
		t.Fatal(err)
	}
	app, ok := AppOf(definition)
	if !ok || app.Connect() != AppConnectKey || app.SignIn != nil || app.Account == nil {
		t.Fatalf("app = %#v", app)
	}
	want := []AppFormField{{Name: "api_token", Kind: "git-token", Label: "API token", Placeholder: "Paste your token", Hint: "Settings, then API.", Secret: true}}
	if !reflect.DeepEqual(app.Account.Fields, want) {
		t.Fatalf("fields = %#v", app.Account.Fields)
	}
	if !AppAccountKind(definition, "git-token") || AppAccountKind(definition, "other") {
		t.Fatal("AppAccountKind")
	}
}

func TestValidateAppOptionalFieldIsDerived(t *testing.T) {
	definition := keyAppDefinition()
	deploy := definition.Actions["deploy"]
	deploy.Credentials = []CredentialRequirement{{Name: "git", Kind: "git-token", Optional: true}}
	definition.Actions["deploy"] = deploy
	if err := validateDefinition(definition); err != nil {
		t.Fatal(err)
	}
	app, _ := AppOf(definition)
	if !app.Account.Fields[0].Optional {
		t.Fatal("a field whose every requirement is optional must be optional")
	}
}

func TestAppOfRefusesNonApp(t *testing.T) {
	if app, ok := AppOf(testSkillDefinition()); ok || app != nil {
		t.Fatal("a Skill without summary is not an app")
	}
	if _, ok := AppOf(nil); ok {
		t.Fatal("nil is not an app")
	}
}

func TestValidateAppRefuses(t *testing.T) {
	cases := map[string]func(t *testing.T) *Definition{
		"app fields without summary": func(*testing.T) *Definition {
			definition := testSkillDefinition()
			definition.Access = []string{"Deploy"}
			return definition
		},
		"conversation adapter": func(*testing.T) *Definition {
			definition := keyAppDefinition()
			definition.ConversationAdapters = map[string]ConversationAdapter{"chat": {}}
			return definition
		},
		"callback adapter": func(*testing.T) *Definition {
			definition := keyAppDefinition()
			definition.CallbackAdapters = map[string]CallbackAdapter{"hook": {}}
			return definition
		},
		"no credential requirement": func(*testing.T) *Definition {
			definition := keyAppDefinition()
			deploy := definition.Actions["deploy"]
			deploy.Credentials = nil
			definition.Actions["deploy"] = deploy
			return definition
		},
		"sign-in and key mixed": func(t *testing.T) *Definition {
			definition := signInAppDefinition(t)
			read := definition.Actions["read"]
			read.Credentials = append(read.Credentials, CredentialRequirement{Name: "token", Kind: "git-token"})
			definition.Actions["read"] = read
			return definition
		},
		"two providers": func(t *testing.T) *Definition {
			definition := signInAppDefinition(t)
			read := definition.Actions["read"]
			requirement, _ := capability.NormalizeOAuth2Requirement(&OAuth2Requirement{Provider: "microsoft", Subject: OAuth2SubjectUser, Scopes: []string{"mail.read"}})
			read.Credentials = []CredentialRequirement{{Name: "google", Kind: "google_access_token", OAuth2: requirement}}
			definition.Actions["read"] = read
			return definition
		},
		"account on a sign-in app": func(t *testing.T) *Definition {
			definition := signInAppDefinition(t)
			definition.Account = &AppAccount{Fields: []AppAccountField{{Name: "token", Kind: "google_access_token", Label: "Token"}}}
			return definition
		},
		"key app without account": func(*testing.T) *Definition {
			definition := keyAppDefinition()
			definition.Account = nil
			return definition
		},
		"field kind no requirement uses": func(*testing.T) *Definition {
			definition := keyAppDefinition()
			definition.Account.Fields = append(definition.Account.Fields, AppAccountField{Name: "other", Kind: "other-token", Label: "Other"})
			return definition
		},
		"required kind without a field": func(*testing.T) *Definition {
			definition := keyAppDefinition()
			deploy := definition.Actions["deploy"]
			deploy.Credentials = append(deploy.Credentials, CredentialRequirement{Name: "region", Kind: "region-key"})
			definition.Actions["deploy"] = deploy
			return definition
		},
		"duplicate field names": func(*testing.T) *Definition {
			definition := keyAppDefinition()
			deploy := definition.Actions["deploy"]
			deploy.Credentials = append(deploy.Credentials, CredentialRequirement{Name: "region", Kind: "region-key"})
			definition.Actions["deploy"] = deploy
			definition.Account.Fields = append(definition.Account.Fields, AppAccountField{Name: "api_token", Kind: "region-key", Label: "Region"})
			return definition
		},
		"duplicate field kinds": func(*testing.T) *Definition {
			definition := keyAppDefinition()
			definition.Account.Fields = append(definition.Account.Fields, AppAccountField{Name: "second", Kind: "git-token", Label: "Second"})
			return definition
		},
		"bad field name": func(*testing.T) *Definition {
			definition := keyAppDefinition()
			definition.Account.Fields[0].Name = "API-Token"
			return definition
		},
		"bad replaces slug": func(*testing.T) *Definition {
			definition := keyAppDefinition()
			definition.Replaces = "-bad slug"
			return definition
		},
		"non-https docsUrl": func(*testing.T) *Definition {
			definition := keyAppDefinition()
			definition.DocsURL = "http://example.com/docs"
			return definition
		},
		"too many access lines": func(*testing.T) *Definition {
			definition := keyAppDefinition()
			for range MaxAppAccessLines + 1 {
				definition.Access = append(definition.Access, "Deploy")
			}
			return definition
		},
		"access line too long": func(*testing.T) *Definition {
			definition := keyAppDefinition()
			definition.Access = []string{strings.Repeat("a", MaxAppAccessLineRunes+1)}
			return definition
		},
		"summary too long": func(*testing.T) *Definition {
			definition := keyAppDefinition()
			definition.Summary = strings.Repeat("a", MaxAppSummaryBytes+1)
			return definition
		},
	}
	for name, build := range cases {
		t.Run(name, func(t *testing.T) {
			if err := validateDefinition(build(t)); err == nil {
				t.Fatal("accepted")
			}
		})
	}
}

func TestSkillManifestRoundTripPreservesAppFields(t *testing.T) {
	definition := keyAppDefinition()
	definition.DocsURL = "https://example.com/api"
	definition.Replaces = "acme/release-mcp"
	definition.Access = []string{"Deploy releases"}
	manifest, err := NewManifest(definition)
	if err != nil {
		t.Fatal(err)
	}
	data, err := EncodeManifestYAML(manifest)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeManifestYAML(data)
	if err != nil {
		t.Fatal(err)
	}
	got := decoded.Definition
	if got.Summary != definition.Summary || got.DocsURL != definition.DocsURL || got.Replaces != definition.Replaces ||
		!reflect.DeepEqual(got.Access, definition.Access) || !reflect.DeepEqual(got.Account, definition.Account) {
		t.Fatalf("round trip lost app fields: %#v", got)
	}
	before, err := DefinitionDigest(definition)
	if err != nil {
		t.Fatal(err)
	}
	plain := keyAppDefinition()
	plain.Account.Fields[0].Hint = "Another hint"
	after, err := DefinitionDigest(plain)
	if err != nil || before == after {
		t.Fatalf("the digest must cover the app fields: %v", err)
	}
}

func TestPersonCredentialAllowedForAppAccountKind(t *testing.T) {
	definition := keyAppDefinition()
	if !PersonCredentialAllowed(definition, &Binding{}, "git") {
		t.Fatal("a slot the app account fills may hold the person reference")
	}
	definition.Account = nil
	definition.Summary = ""
	if PersonCredentialAllowed(definition, &Binding{}, "git") {
		t.Fatal("a plain key slot may not")
	}
}
