package agent

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/axiom-studio/openseal/pkg/capability"
	"github.com/axiom-studio/openseal/pkg/runbook"
	"github.com/axiom-studio/openseal/pkg/workforce"
)

var versionPattern = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z.+_-]{0,127}$`)
var standingOperationPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,255}$`)

type SkillRequirement struct {
	SkillID           string   `json:"skillId"`
	VersionConstraint string   `json:"versionConstraint,omitempty"`
	RequiredActions   []string `json:"requiredActions,omitempty"`
	PromptRequired    bool     `json:"promptRequired,omitempty"`
	Optional          bool     `json:"optional,omitempty"`
}

// StandingActionGrant records reviewed, durable authority for one exact Skill
// action. ExternalOperation and ResourcePrefix narrow stable external writes to
// one semantic operation and destination family; both must be present together.
// Host target policy, binding restrictions, and idempotency remain independently
// authoritative.
type StandingActionGrant struct {
	ID                string `json:"id"`
	SkillID           string `json:"skillId"`
	Action            string `json:"action"`
	ExternalOperation string `json:"externalOperation,omitempty"`
	ResourcePrefix    string `json:"resourcePrefix,omitempty"`
}

// ApprovalDestination selects an external conversation endpoint as a
// notification and decision surface. Provider credentials and identity
// mappings remain on the endpoint, outside the immutable Agent definition.
type ApprovalDestination struct {
	EndpointID string `json:"endpointId"`
}

// ChannelRoute is the reviewed workflow edge between an Agent and one
// externally materialized conversation endpoint. The endpoint owns provider
// installation, address, credentials, and callback route; this immutable
// definition owns only how that endpoint participates in Agent work.
type ChannelRoute struct {
	EndpointID       string   `json:"endpointId"`
	MessageSelection string   `json:"messageSelection"`
	ReplyMode        string   `json:"replyMode"`
	IgnoreBots       bool     `json:"ignoreBots"`
	Purposes         []string `json:"purposes"`
}

// ApprovalTimeoutPolicy defines the reviewed fallback for an unanswered
// approval. It is opt-in: omitting it preserves fail-closed expiration.
type ApprovalTimeoutPolicy struct {
	AfterSeconds int64  `json:"afterSeconds" jsonschema:"Seconds a pending approval remains open before applying its reviewed timeout decision."`
	Decision     string `json:"decision" jsonschema:"Reviewed timeout outcome. Use approve only when the user explicitly requested automatic approval; otherwise omit this policy."`
}

type AuthorityPolicy struct {
	MaximumRisk          capability.RiskLevel   `json:"maximumRisk"`
	AllowedSkillIDs      []string               `json:"allowedSkillIds,omitempty"`
	MaxConcurrentRuns    int                    `json:"maxConcurrentRuns"`
	BudgetCeilings       map[string]float64     `json:"budgetCeilings,omitempty"`
	RequireApprovalAt    capability.RiskLevel   `json:"requireApprovalAt,omitempty"`
	StandingGrants       []StandingActionGrant  `json:"standingGrants,omitempty"`
	ApprovalDestinations []ApprovalDestination  `json:"approvalDestinations,omitempty"`
	ApprovalTimeout      *ApprovalTimeoutPolicy `json:"approvalTimeout,omitempty"`
}

type MemoryPolicy struct {
	Retention        time.Duration `json:"retention,omitempty"`
	MaximumBytes     int64         `json:"maximumBytes,omitempty"`
	AllowSharedRead  bool          `json:"allowSharedRead,omitempty"`
	AllowSharedWrite bool          `json:"allowSharedWrite,omitempty"`
}

type EscalationPolicy struct {
	AfterFailures int           `json:"afterFailures,omitempty"`
	AfterDuration time.Duration `json:"afterDuration,omitempty"`
	Recipient     string        `json:"recipient,omitempty"`
}

// Command is a saved prompt anyone chatting with the Agent can run as
// "/<name>". Blanks are the parts that change each run; each appears in
// Prompt as {blank}, and the model fills them from what follows the command.
type Command struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Prompt      string   `json:"prompt"`
	Blanks      []string `json:"blanks,omitempty"`
}

const (
	MaxAgentCommands            = 50
	maxCommandDescriptionLength = 120
	maxCommandPromptLength      = 4000
	maxCommandBlankLength       = 40
)

var commandNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)
var commandBlankPattern = regexp.MustCompile(`\{([^{}]*)\}`)

type ObjectiveTemplate = workforce.ObjectiveTemplate
type EvaluationCriterion = workforce.EvaluationCriterion
type AmendmentPolicy = workforce.AmendmentPolicy
type DefinitionProvenance = workforce.DefinitionProvenance

// AgentDefinition is immutable behavior. It deliberately excludes credentials,
// placement, health, active runs, and every other tenant-local mutable value.
type AgentDefinition struct {
	// AuthoringKey is a stable form reference, never a resource identity or display name.
	AuthoringKey        string                 `json:"authoringKey,omitempty"`
	ID                  string                 `json:"id"`
	Version             string                 `json:"version"`
	DisplayName         string                 `json:"displayName"`
	Purpose             string                 `json:"purpose"`
	SystemPrompt        string                 `json:"systemPrompt"`
	Personality         string                 `json:"personality,omitempty"`
	OperatingPrinciples []string               `json:"operatingPrinciples,omitempty"`
	DomainContext       map[string]interface{} `json:"domainContext,omitempty"`
	SkillRequirements   []SkillRequirement     `json:"skillRequirements,omitempty"`
	Authority           AuthorityPolicy        `json:"authority"`
	Memory              MemoryPolicy           `json:"memory,omitempty"`
	Escalation          EscalationPolicy       `json:"escalation,omitempty"`
	ObjectiveTemplates  []ObjectiveTemplate    `json:"objectiveTemplates,omitempty"`
	Evaluations         []EvaluationCriterion  `json:"evaluations,omitempty"`
	Runbook             *runbook.Definition    `json:"runbook,omitempty"`
	Channels            []ChannelRoute         `json:"channels,omitempty"`
	Commands            []Command              `json:"commands,omitempty"`
	Apps                []AgentApp             `json:"apps,omitempty"`
	Amendments          AmendmentPolicy        `json:"amendments,omitempty"`
	Provenance          DefinitionProvenance   `json:"provenance,omitempty"`
	Digest              string                 `json:"digest,omitempty"`
	CreatedAt           time.Time              `json:"createdAt,omitempty"`
}

func (d *AgentDefinition) Validate() error {
	if d == nil {
		return errors.New("agent definition is required")
	}
	if strings.TrimSpace(d.ID) == "" || !versionPattern.MatchString(strings.TrimSpace(d.Version)) || strings.TrimSpace(d.DisplayName) == "" || strings.TrimSpace(d.Purpose) == "" || strings.TrimSpace(d.SystemPrompt) == "" {
		return errors.New("agent definition id, valid version, display name, purpose, and system prompt are required")
	}
	if !validRisk(d.Authority.MaximumRisk) || d.Authority.MaxConcurrentRuns < 1 {
		return errors.New("agent definition authority requires maximum risk and positive concurrency")
	}
	if d.Authority.RequireApprovalAt != "" && !validRisk(d.Authority.RequireApprovalAt) {
		return errors.New("agent definition approval risk is invalid")
	}
	seenGrants := make(map[string]bool, len(d.Authority.StandingGrants))
	for _, grant := range d.Authority.StandingGrants {
		if strings.TrimSpace(grant.ID) == "" || strings.TrimSpace(grant.SkillID) == "" || strings.TrimSpace(grant.Action) == "" || seenGrants[grant.ID] {
			return errors.New("agent standing authority grants require unique ids, skill ids, and actions")
		}
		seenGrants[grant.ID] = true
		if (strings.TrimSpace(grant.ExternalOperation) == "") != (strings.TrimSpace(grant.ResourcePrefix) == "") {
			return errors.New("agent standing authority external operation and resource prefix must be specified together")
		}
		if grant.ExternalOperation != "" {
			parsed, err := url.Parse(strings.TrimSpace(grant.ResourcePrefix))
			if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || !standingOperationPattern.MatchString(strings.TrimSpace(grant.ExternalOperation)) {
				return errors.New("agent standing authority external writes require a bounded operation and credential-free HTTP(S) resource prefix")
			}
		}
		if err := validateNoSecrets(map[string]interface{}{
			"externalOperation": grant.ExternalOperation,
			"resourcePrefix":    grant.ResourcePrefix,
		}, "authority.standingGrants"); err != nil {
			return err
		}
	}
	seenDestinations := make(map[string]bool, len(d.Authority.ApprovalDestinations))
	for _, destination := range d.Authority.ApprovalDestinations {
		id := strings.TrimSpace(destination.EndpointID)
		if id == "" || len(id) > 256 || seenDestinations[id] {
			return errors.New("agent approval destinations require unique portable endpoint ids")
		}
		seenDestinations[id] = true
	}
	seenChannels := make(map[string]bool, len(d.Channels))
	for _, channel := range d.Channels {
		endpointID := strings.TrimSpace(channel.EndpointID)
		if endpointID == "" || len(endpointID) > 256 || seenChannels[endpointID] {
			return errors.New("agent channels require unique portable endpoint ids")
		}
		seenChannels[endpointID] = true
		switch channel.MessageSelection {
		case "all_messages", "mentions", "direct_or_mentions":
		default:
			return fmt.Errorf("agent channel %s has invalid message selection", endpointID)
		}
		switch channel.ReplyMode {
		case "provider_default", "thread", "channel":
		default:
			return fmt.Errorf("agent channel %s has invalid reply mode", endpointID)
		}
		if len(channel.Purposes) == 0 {
			return fmt.Errorf("agent channel %s requires at least one workflow purpose", endpointID)
		}
		seenPurposes := map[string]bool{}
		for _, purpose := range channel.Purposes {
			if (purpose != "conversation" && purpose != "approvals") || seenPurposes[purpose] {
				return fmt.Errorf("agent channel %s has invalid or duplicate purpose", endpointID)
			}
			seenPurposes[purpose] = true
		}
		if seenPurposes["approvals"] && !seenDestinations[endpointID] {
			return fmt.Errorf("agent channel %s approval purpose requires an approval destination", endpointID)
		}
	}
	if timeout := d.Authority.ApprovalTimeout; timeout != nil {
		if timeout.AfterSeconds <= 0 || timeout.AfterSeconds > int64((30*24*time.Hour)/time.Second) || (timeout.Decision != "expire" && timeout.Decision != "approve") {
			return errors.New("agent approval timeout requires a positive duration and an expire or approve decision")
		}
	}
	if d.Memory.Retention < 0 || d.Memory.MaximumBytes < 0 || d.Escalation.AfterFailures < 0 || d.Escalation.AfterDuration < 0 {
		return errors.New("agent definition memory and escalation limits cannot be negative")
	}
	if d.Amendments.RequiresApproval && len(d.Amendments.ApproverPrincipals) == 0 {
		return errors.New("agent definition amendment approval requires eligible principals")
	}
	if err := validateNoSecrets(d.DomainContext, "domainContext"); err != nil {
		return err
	}
	seenSkills := make(map[string]bool)
	requiredActions := make(map[string]map[string]bool)
	for _, requirement := range d.SkillRequirements {
		if strings.TrimSpace(requirement.SkillID) == "" || seenSkills[requirement.SkillID] {
			return errors.New("agent definition skill requirements require unique skill ids")
		}
		seenSkills[requirement.SkillID] = true
		requiredActions[requirement.SkillID] = make(map[string]bool, len(requirement.RequiredActions))
		for _, action := range requirement.RequiredActions {
			requiredActions[requirement.SkillID][action] = true
		}
	}
	for _, grant := range d.Authority.StandingGrants {
		if !requiredActions[grant.SkillID][grant.Action] {
			return fmt.Errorf("agent standing authority grant %s must reference an exact required Skill action", grant.ID)
		}
	}
	if d.Runbook != nil {
		if diagnostics := runbook.Validate(d.Runbook); len(diagnostics) > 0 {
			return fmt.Errorf("agent definition %w", &runbook.ValidationError{Diagnostics: diagnostics})
		}
		for stepID, step := range d.Runbook.Steps {
			if step.Action != nil && !seenSkills[step.Action.SkillID] {
				return fmt.Errorf("agent definition runbook step %s uses undeclared Skill %s", stepID, step.Action.SkillID)
			}
		}
	}
	if !isSubset(d.Authority.AllowedSkillIDs, mapKeys(seenSkills)) {
		return errors.New("authority allowed skills must be declared skill requirements")
	}
	seenTemplates := make(map[string]bool)
	for _, template := range d.ObjectiveTemplates {
		if strings.TrimSpace(template.ID) == "" || strings.TrimSpace(template.Title) == "" || strings.TrimSpace(template.Goal) == "" || template.Priority < 0 || seenTemplates[template.ID] {
			return errors.New("objective templates require unique ids, title, goal, and non-negative priority")
		}
		for field, value := range map[string]interface{}{
			"successCriteria": template.SuccessCriteria, "constraints": template.Constraints,
		} {
			if err := validateNoSecrets(value, "objectiveTemplates."+template.ID+"."+field); err != nil {
				return err
			}
		}
		seenTemplates[template.ID] = true
	}
	if err := validateCommands(d.Commands); err != nil {
		return err
	}
	if err := validateApps(d.Apps); err != nil {
		return err
	}
	for name, ceiling := range d.Authority.BudgetCeilings {
		if strings.TrimSpace(name) == "" || ceiling < 0 {
			return errors.New("authority budget ceilings require names and non-negative values")
		}
	}
	return nil
}

func validateCommands(commands []Command) error {
	if len(commands) > MaxAgentCommands {
		return fmt.Errorf("an agent can have at most %d commands", MaxAgentCommands)
	}
	seen := make(map[string]bool, len(commands))
	for _, command := range commands {
		if !commandNamePattern.MatchString(command.Name) {
			return fmt.Errorf("agent command name %q must be 1-40 lowercase letters, digits and dashes, starting with a letter or digit", command.Name)
		}
		if seen[command.Name] {
			return fmt.Errorf("agent command /%s is defined twice", command.Name)
		}
		seen[command.Name] = true
		if err := validateCommand(command); err != nil {
			return fmt.Errorf("agent command /%s: %w", command.Name, err)
		}
	}
	return nil
}

func validateCommand(command Command) error {
	description := utf8.RuneCountInString(command.Description)
	if strings.TrimSpace(command.Description) == "" || description > maxCommandDescriptionLength || strings.ContainsAny(command.Description, "\r\n") {
		return fmt.Errorf("description must be one line of 1-%d characters", maxCommandDescriptionLength)
	}
	if strings.TrimSpace(command.Prompt) == "" || utf8.RuneCountInString(command.Prompt) > maxCommandPromptLength {
		return fmt.Errorf("prompt must be 1-%d characters", maxCommandPromptLength)
	}
	declared := make(map[string]bool, len(command.Blanks))
	for _, blank := range command.Blanks {
		if strings.TrimSpace(blank) == "" || utf8.RuneCountInString(blank) > maxCommandBlankLength || strings.ContainsAny(blank, "{}\r\n") {
			return fmt.Errorf("blank %q must be 1-%d characters without braces or line breaks", blank, maxCommandBlankLength)
		}
		if declared[blank] {
			return fmt.Errorf("blank {%s} is declared twice", blank)
		}
		declared[blank] = true
	}
	used := make(map[string]bool, len(command.Blanks))
	for _, match := range commandBlankPattern.FindAllStringSubmatch(command.Prompt, -1) {
		if !declared[match[1]] {
			return fmt.Errorf("prompt uses {%s}, which is not a declared blank", match[1])
		}
		used[match[1]] = true
	}
	for _, blank := range command.Blanks {
		if !used[blank] {
			return fmt.Errorf("blank {%s} does not appear in the prompt", blank)
		}
	}
	return validateNoSecrets(map[string]interface{}{"description": command.Description, "prompt": command.Prompt}, "commands."+command.Name)
}

func validRisk(value capability.RiskLevel) bool {
	switch value {
	case capability.RiskLevelRead, capability.RiskLevelWrite, capability.RiskLevelExternal, capability.RiskLevelProduction, capability.RiskLevelDestructive:
		return true
	default:
		return false
	}
}

func validateNoSecrets(value interface{}, path string) error {
	switch typed := value.(type) {
	case map[string]interface{}:
		for key, child := range typed {
			normalized := strings.ToLower(strings.NewReplacer("_", "", "-", "").Replace(key))
			if normalized == "token" || strings.HasSuffix(normalized, "apikey") || strings.HasSuffix(normalized, "password") || strings.HasSuffix(normalized, "secret") || strings.HasSuffix(normalized, "credential") || strings.HasSuffix(normalized, "credentialid") || strings.HasSuffix(normalized, "accesstoken") || strings.HasSuffix(normalized, "refreshtoken") {
				return fmt.Errorf("agent definition %s.%s cannot contain credentials", path, key)
			}
			if err := validateNoSecrets(child, path+"."+key); err != nil {
				return err
			}
		}
	case []interface{}:
		for index, child := range typed {
			if err := validateNoSecrets(child, fmt.Sprintf("%s.%d", path, index)); err != nil {
				return err
			}
		}
	}
	return nil
}

func normalizedStrings(values []string) []string {
	seen := make(map[string]bool)
	result := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value != "" && !seen[value] {
			seen[value] = true
			result = append(result, value)
		}
	}
	sort.Strings(result)
	return result
}

func isSubset(values, allowed []string) bool {
	set := make(map[string]bool, len(allowed))
	for _, value := range allowed {
		set[value] = true
	}
	for _, value := range values {
		if !set[value] {
			return false
		}
	}
	return true
}

func mapKeys(values map[string]bool) []string {
	result := make([]string, 0, len(values))
	for value := range values {
		result = append(result, value)
	}
	return result
}
