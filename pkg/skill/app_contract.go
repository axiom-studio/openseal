package skill

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"
)

// App limits. The summary bound matches the MCP catalog's.
const (
	MaxAppSummaryBytes     = 2048
	MaxAppDocsURLBytes     = 2048
	MaxAppAccessLines      = 12
	MaxAppAccessLineRunes  = 120
	MaxAppAccountFields    = 16
	MaxAppFieldHintRunes   = 200
	MaxAppPlaceholderRunes = 120
)

var (
	appFieldNamePattern = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)
	// appReplacesPattern is the MCP catalog slug pattern.
	appReplacesPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,127}$`)
)

// validateApp checks the app fields: absent unless Summary is set, and then
// a Skill people connect with exactly one sign-in or one key form.
func validateApp(definition *Definition) error {
	if definition.Summary == "" {
		if definition.DocsURL != "" || definition.Replaces != "" || len(definition.Access) > 0 || definition.Account != nil {
			return errors.New("docsUrl, replaces, access and account need summary")
		}
		return nil
	}
	if err := validateAppListing(definition); err != nil {
		return err
	}
	if len(definition.ConversationAdapters) > 0 || len(definition.CallbackAdapters) > 0 {
		return errors.New("an app cannot declare conversation or callback adapters: a channel's account belongs to an Agent, not a person")
	}
	requirements := appCredentialRequirements(definition)
	if len(requirements) == 0 {
		return errors.New("an app needs at least one credential requirement")
	}
	oauth := 0
	for _, requirement := range requirements {
		if requirement.OAuth2 != nil {
			oauth++
		}
	}
	switch {
	case oauth == len(requirements):
		return validateAppSignIn(definition, requirements)
	case oauth == 0:
		return validateAppAccount(definition, requirements)
	}
	return errors.New("an app connects either with a sign-in or with a key, not both")
}

func validateAppListing(definition *Definition) error {
	if strings.TrimSpace(definition.Summary) != definition.Summary || len(definition.Summary) > MaxAppSummaryBytes || !utf8.ValidString(definition.Summary) {
		return fmt.Errorf("summary must be trimmed and at most %d bytes", MaxAppSummaryBytes)
	}
	if definition.DocsURL != "" {
		parsed, err := url.Parse(definition.DocsURL)
		if err != nil || parsed.Scheme != "https" || parsed.Host == "" || len(definition.DocsURL) > MaxAppDocsURLBytes {
			return errors.New("docsUrl must be an https URL")
		}
	}
	if definition.Replaces != "" && !appReplacesPattern.MatchString(definition.Replaces) {
		return errors.New("replaces must be an MCP catalog slug")
	}
	if len(definition.Access) > MaxAppAccessLines {
		return fmt.Errorf("access must have at most %d lines", MaxAppAccessLines)
	}
	for index, line := range definition.Access {
		if err := validateSkillConfigText(fmt.Sprintf("access line %d", index+1), line, true, MaxAppAccessLineRunes); err != nil {
			return err
		}
	}
	return nil
}

func validateAppSignIn(definition *Definition, requirements []CredentialRequirement) error {
	if definition.Account != nil {
		return errors.New("a sign-in app cannot declare an account form")
	}
	first := requirements[0]
	for _, requirement := range requirements[1:] {
		if requirement.Kind != first.Kind || requirement.OAuth2.Provider != first.OAuth2.Provider ||
			requirement.OAuth2.Subject != first.OAuth2.Subject || requirement.OAuth2.Resource != first.OAuth2.Resource {
			return errors.New("a sign-in app's requirements must share one credential kind, provider, subject and resource")
		}
	}
	return nil
}

func validateAppAccount(definition *Definition, requirements []CredentialRequirement) error {
	if definition.Account == nil || len(definition.Account.Fields) == 0 {
		return errors.New("a key app must declare account fields")
	}
	if len(definition.Account.Fields) > MaxAppAccountFields {
		return fmt.Errorf("an app account has at most %d fields", MaxAppAccountFields)
	}
	used := map[string]bool{}
	required := map[string]bool{}
	for _, requirement := range requirements {
		used[requirement.Kind] = true
		if !requirement.Optional {
			required[requirement.Kind] = true
		}
	}
	names, kinds := map[string]bool{}, map[string]bool{}
	for index, field := range definition.Account.Fields {
		if !appFieldNamePattern.MatchString(field.Name) || names[field.Name] {
			return fmt.Errorf("account field %d needs a unique name of 1-64 lowercase letters, digits or _", index+1)
		}
		if field.Kind == "" || kinds[field.Kind] {
			return fmt.Errorf("account field %s needs a credential kind no other field fills", field.Name)
		}
		if !used[field.Kind] {
			return fmt.Errorf("account field %s fills %s, which no requirement uses", field.Name, field.Kind)
		}
		names[field.Name], kinds[field.Kind] = true, true
		if err := validateSkillConfigText("account field "+field.Name+" label", field.Label, true, MaxSkillConfigLabelRunes); err != nil {
			return err
		}
		if err := validateSkillConfigText("account field "+field.Name+" placeholder", field.Placeholder, false, MaxAppPlaceholderRunes); err != nil {
			return err
		}
		if err := validateSkillConfigText("account field "+field.Name+" hint", field.Hint, false, MaxAppFieldHintRunes); err != nil {
			return err
		}
	}
	for kind := range required {
		if !kinds[kind] {
			return fmt.Errorf("no account field fills the required credential kind %s", kind)
		}
	}
	return nil
}
