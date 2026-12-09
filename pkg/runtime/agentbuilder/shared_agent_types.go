package agentbuilder

import (
	"errors"

	kernelagent "github.com/axiom-studio/openseal/pkg/agent"
	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/skill"
)

// Shared agents: a person publishes a whitelisted snapshot of an Agent and
// others add their own copy of it. The snapshot crosses tenants only through
// the host; the kernel exports it in the creator's scope and installs or
// updates a copy in the adopter's scope.

// SharedAgentProvenanceSource is the definition provenance source of a copy.
// Its Reference is "<shareId>@<version>". It is informational only: the host
// holds the lineage.
const SharedAgentProvenanceSource = "shared-agent"

// Kinds of a SharedAgentSlot.
const (
	// SharedAgentSlotAccount is filled by the adopter's own sign-in.
	SharedAgentSlotAccount = "account"
	// SharedAgentSlotKey is filled by a key the adopter saves; the
	// creator's key never leaves.
	SharedAgentSlotKey = "key"
)

// Reasons a shared skill can't be installed in the adopter's scope.
const (
	SharedAgentSkillUnavailable = "skill_unavailable"
)

var (
	// ErrAgentNameTaken is what a create or install returns when another
	// Agent or Team in the scope uses the name.
	ErrAgentNameTaken = errors.New("agent name is already used by another Agent or Team")
	// ErrSharedAgentReviewChanged is returned when the recomputed ceiling
	// differs from the one the person reviewed.
	ErrSharedAgentReviewChanged = errors.New("the reviewed agent changed; review it again")
	// ErrSharedAgentNotShareable is returned for an Agent that can't be
	// exported, such as the platform assistant.
	ErrSharedAgentNotShareable = errors.New("this agent can't be shared")
	// ErrSharedAgentNotCopy is returned when an update targets an Agent that
	// was not added from a share.
	ErrSharedAgentNotCopy = errors.New("this agent was not added from a shared agent")
	// ErrSharedAgentSkillUnavailable is returned when a shared skill is not
	// registered in the adopter's catalog by exact identity. The error names
	// the skill (SharedAgentSkillUnavailableError).
	ErrSharedAgentSkillUnavailable = errors.New("a skill of this agent is not available here")
)

// SharedAgentSkillUnavailableError names the first unavailable skill. It
// matches ErrSharedAgentSkillUnavailable.
type SharedAgentSkillUnavailableError struct {
	SkillID string
	Name    string
}

func (e SharedAgentSkillUnavailableError) Error() string {
	name := e.Name
	if name == "" {
		name = e.SkillID
	}
	return "skill " + name + " (" + e.SkillID + ") is not available here"
}

func (e SharedAgentSkillUnavailableError) Is(target error) bool {
	return target == ErrSharedAgentSkillUnavailable
}

// SharedAgentProfile is the shared part of an Agent's profile. Its
// SystemPrompt is copied and the adopter always reads it before adding.
type SharedAgentProfile struct {
	DisplayName         string   `json:"displayName"`
	Purpose             string   `json:"purpose"`
	SystemPrompt        string   `json:"systemPrompt"`
	Personality         string   `json:"personality,omitempty"`
	OperatingPrinciples []string `json:"operatingPrinciples,omitempty"`
}

// SharedAgentSlot is one credential slot of an account skill. Only the
// provider or the credential kind is shared, never an account or credential.
// Kind is SharedAgentSlotAccount (a sign-in, the default when empty) or
// SharedAgentSlotKey (a saved key of CredentialKind).
type SharedAgentSlot struct {
	Slot           string `json:"slot"`
	Kind           string `json:"kind,omitempty"`
	CredentialKind string `json:"credentialKind,omitempty"`
	Provider       string `json:"provider,omitempty"`
	ProviderName   string `json:"providerName,omitempty"`
}

// SharedAgentSkill is one skill of a shared Agent by id and source, never
// by version: a copy uses the version its adopter's workspace has enabled.
// It carries the binding's non-secret Config but never credentials or risk:
// the risk is recomputed from the adopter's catalog.
type SharedAgentSkill struct {
	SkillID        string                 `json:"skillId"`
	SourceIdentity string                 `json:"sourceIdentity,omitempty"`
	Name           string                 `json:"name,omitempty"`
	AllowedActions []string               `json:"allowedActions"`
	EnablePrompt   bool                   `json:"enablePrompt"`
	Config         map[string]interface{} `json:"config,omitempty"`
	Slots          []SharedAgentSlot      `json:"slots,omitempty"`
}

// SharedAgentChannel is a channel provider the shared Agent is messaged
// from. Its skill travels without the adapter; the adopter connects their
// own channel on the copy.
type SharedAgentChannel struct {
	Provider       string `json:"provider"`
	SkillID        string `json:"skillId"`
	SourceIdentity string `json:"sourceIdentity,omitempty"`
}

// SharedAgentRoutine is one scheduled routine of a shared Agent: its
// objective and one schedule-triggered activation. Run history, counters,
// cursors and the creator's conversation never travel. Key is a stable short
// id derived from the source objective.
type SharedAgentRoutine struct {
	Key             string                     `json:"key"`
	Title           string                     `json:"title"`
	Goal            string                     `json:"goal"`
	SuccessCriteria map[string]interface{}     `json:"successCriteria,omitempty"`
	Schedule        SharedAgentRoutineSchedule `json:"schedule"`
	Task            SharedAgentRoutineTask     `json:"task"`
}

// SharedAgentRoutineSchedule is when a routine runs.
type SharedAgentRoutineSchedule struct {
	Cron     string `json:"cron"`
	Timezone string `json:"timezone"`
}

// SharedAgentRoutineTask is the work each occurrence does.
type SharedAgentRoutineTask struct {
	Goal   string                    `json:"goal"`
	Grants []SharedAgentRoutineGrant `json:"grants"`
}

// SharedAgentRoutineGrant is one action the creator's brief let the routine
// perform without asking, by action and approved label. Its destinations and
// tool pins are the creator's own and stay behind.
type SharedAgentRoutineGrant struct {
	Action string `json:"action"`
	Label  string `json:"label"`
}

// SharedAgentExportSkill is an exported skill with its risk in the creator's
// catalog, for the public page. The risk is informational: an install or
// update never reads it and recomputes it from the adopter's catalog.
type SharedAgentExportSkill struct {
	SharedAgentSkill
	Risk skill.RiskLevel `json:"risk"`
}

// SharedAgentExcluded counts what stays with the source Agent: its channel
// routes (the adopter connects their own) and standing approvals.
type SharedAgentExcluded struct {
	Channels  int `json:"channels"`
	Approvals int `json:"approvals"`
}

// SharedAgentRefusal names what the host keeps out of a share, such as an
// app at a private address. The kernel itself refuses nothing but the
// platform assistant.
type SharedAgentRefusal struct {
	SkillID string `json:"skillId"`
	Name    string `json:"name"`
	Reason  string `json:"reason"`
}

// SharedAgentExport is the whitelist snapshot of an Agent, built field by
// field. Apps are added by the host.
type SharedAgentExport struct {
	Profile           SharedAgentProfile       `json:"profile"`
	Grants            []SharedAgentExportSkill `json:"grants"`
	AccountSkills     []SharedAgentExportSkill `json:"accountSkills"`
	Channels          []SharedAgentChannel     `json:"channels"`
	Routines          []SharedAgentRoutine     `json:"routines"`
	Excluded          SharedAgentExcluded      `json:"excluded"`
	DefinitionVersion string                   `json:"definitionVersion"`
	Refusals          []SharedAgentRefusal     `json:"refusals"`
}

// RefuseSkill moves skillID out of the export's grants and account skills
// into its refusals with reason, and reports whether it was there. The host
// refuses what only it knows.
func (e *SharedAgentExport) RefuseSkill(skillID, reason string) bool {
	if e == nil {
		return false
	}
	refused := false
	keep := func(values []SharedAgentExportSkill) []SharedAgentExportSkill {
		kept := values[:0]
		for _, value := range values {
			if value.SkillID != skillID {
				kept = append(kept, value)
				continue
			}
			if !refused {
				name := value.Name
				if name == "" {
					name = value.SkillID
				}
				e.Refusals = append(e.Refusals, SharedAgentRefusal{SkillID: value.SkillID, Name: name, Reason: reason})
				refused = true
			}
		}
		return kept
	}
	e.Grants = keep(e.Grants)
	e.AccountSkills = keep(e.AccountSkills)
	if refused {
		sortSharedAgentRefusals(e.Refusals)
	}
	return refused
}

// SharedAgentSource is the published version a copy comes from.
type SharedAgentSource struct {
	ShareID string `json:"shareId"`
	Version int    `json:"version"`
}

// SharedAgentInstallRequest installs a copy in the adopter's scope.
// IdempotencyKey derives the copy's ids, so a replay returns the same Agent.
type SharedAgentInstallRequest struct {
	Scope          models.Scope         `json:"scope"`
	ActingUserID   string               `json:"actingUserId"`
	IdempotencyKey string               `json:"idempotencyKey"`
	Source         SharedAgentSource    `json:"source"`
	Profile        SharedAgentProfile   `json:"profile"`
	SpaceID        string               `json:"spaceId"`
	DisplayName    string               `json:"displayName,omitempty"` // "" = Profile.DisplayName
	Grants         []SharedAgentSkill   `json:"grants"`
	AccountSkills  []SharedAgentSkill   `json:"accountSkills"`
	Channels       []SharedAgentChannel `json:"channels,omitempty"`
	// KeyCredentials are the adopter's own saved keys by skill id and key
	// slot, each validated by the host as the adopter tenant's own vault
	// credential. A key slot without one is installed empty.
	KeyCredentials map[string]map[string]skill.CredentialReference `json:"keyCredentials,omitempty"`
	// SkillVersions are the versions the adopter's workspace has enabled,
	// by skill id, as the host resolves them. A shared skill without one is
	// unavailable.
	SkillVersions       map[string]string `json:"skillVersions,omitempty"`
	ExpectedMaximumRisk skill.RiskLevel   `json:"expectedMaximumRisk,omitempty"`
}

// SharedAgentPlannedSkill is one skill of an install plan as the adopter's
// catalog resolves it.
type SharedAgentPlannedSkill struct {
	SkillID   string          `json:"skillId"`
	Name      string          `json:"name"`
	Risk      skill.RiskLevel `json:"risk"`
	Available bool            `json:"available"`
	Reason    string          `json:"reason,omitempty"`
}

// SharedAgentPlannedSlot is one credential slot the copy needs: an account
// the adopter signs in to, or a key (Kind SharedAgentSlotKey) of
// CredentialKind they save.
type SharedAgentPlannedSlot struct {
	SkillID        string `json:"skillId"`
	Slot           string `json:"slot"`
	Kind           string `json:"kind"`
	CredentialKind string `json:"credentialKind,omitempty"`
	Provider       string `json:"provider,omitempty"`
	PersonAllowed  bool   `json:"personAllowed"`
	BindingID      string `json:"bindingId"`
}

// SharedAgentInstallPlan is a resolved install: nothing is written yet. The
// host may replace a per_person credential reference in Bindings with the
// adopter's own vault reference before InstallSharedAgent.
type SharedAgentInstallPlan struct {
	Request      SharedAgentInstallRequest `json:"request"`
	DefinitionID string                    `json:"definitionId"`
	DeploymentID string                    `json:"deploymentId"`
	DisplayName  string                    `json:"displayName"`
	MaximumRisk  skill.RiskLevel           `json:"maximumRisk"`
	Skills       []SharedAgentPlannedSkill `json:"skills"`
	Slots        []SharedAgentPlannedSlot  `json:"slots"`
	// Bindings are the candidate bindings of every grant and account skill,
	// account skills with their credential references.
	Bindings []*skill.Binding `json:"bindings"`

	// resolved is what InstallSharedAgent builds: the request as the kernel
	// resolved it. Only Bindings' account-slot credential references are
	// read back from the exported fields.
	resolved *sharedAgentResolvedInstall
}

// SharedAgentInstalled is the installed copy.
type SharedAgentInstalled struct {
	AgentID        string                            `json:"agentId"`
	DisplayName    string                            `json:"displayName"`
	Space          *models.Space                     `json:"space"`
	ConversationID string                            `json:"conversationId"`
	Activation     *kernelagent.DefinitionActivation `json:"activation,omitempty"`
	Bindings       []*skill.Binding                  `json:"bindings"`
	Unconnected    []SharedAgentPlannedSlot          `json:"unconnected"`
	Replayed       bool                              `json:"replayed"`
}

// SharedAgentUpdateRequest moves a copy from one published version to
// another: fields where From and To differ take To's value.
type SharedAgentUpdateRequest struct {
	Scope          models.Scope      `json:"scope"`
	DeploymentID   string            `json:"deploymentId"`
	ActingUserID   string            `json:"actingUserId"`
	IdempotencyKey string            `json:"idempotencyKey,omitempty"`
	Source         SharedAgentSource `json:"source"`
	From           SharedAgentSpec   `json:"fromSpec"`
	To             SharedAgentSpec   `json:"toSpec"`
	// SkillVersions are the workspace's enabled versions by skill id, as on
	// SharedAgentInstallRequest. A skill the update adds uses its version; a
	// skill the copy already has a binding for keeps that binding's version.
	SkillVersions              map[string]string `json:"skillVersions,omitempty"`
	ExpectedDeploymentRevision int64             `json:"expectedDeploymentRevision,omitempty"`
	ExpectedMaximumRisk        skill.RiskLevel   `json:"expectedMaximumRisk,omitempty"`
}

// SharedAgentSpec is the kernel's view of one published version.
type SharedAgentSpec struct {
	Profile       SharedAgentProfile   `json:"profile"`
	Grants        []SharedAgentSkill   `json:"grants"`
	AccountSkills []SharedAgentSkill   `json:"accountSkills"`
	Channels      []SharedAgentChannel `json:"channels,omitempty"`
	Routines      []SharedAgentRoutine `json:"routines,omitempty"`
}

// Kinds of a SharedAgentChange.
const (
	SharedAgentChangeProfile      = "profile"
	SharedAgentChangeSkillAdded   = "skill_added"
	SharedAgentChangeSkillRemoved = "skill_removed"
	SharedAgentChangeSkillChanged = "skill_changed"
	// A channel change only informs: the adopter connects their own.
	SharedAgentChangeChannelAdded   = "channel_added"
	SharedAgentChangeChannelRemoved = "channel_removed"
)

// SharedAgentChange is one difference between two published versions.
// Before and After are filled only for the instructions.
type SharedAgentChange struct {
	Field  string `json:"field"`
	Kind   string `json:"kind"`
	Label  string `json:"label"`
	Target string `json:"target,omitempty"`
	RiskUp bool   `json:"riskUp,omitempty"`
	Before string `json:"before,omitempty"`
	After  string `json:"after,omitempty"`
}

// SharedAgentRiskChange is the copy's ceiling before and after an update.
type SharedAgentRiskChange struct {
	From skill.RiskLevel `json:"from"`
	To   skill.RiskLevel `json:"to"`
}

// SharedAgentUpdatePreview is what an update would change on the copy.
type SharedAgentUpdatePreview struct {
	Changes            []SharedAgentChange       `json:"changes"`
	ReplacesYourEdit   []string                  `json:"replacesYourEdit"`
	Risk               SharedAgentRiskChange     `json:"risk"`
	NewSlots           []SharedAgentPlannedSlot  `json:"newSlots"`
	Unavailable        []SharedAgentPlannedSkill `json:"unavailable"`
	DeploymentRevision int64                     `json:"deploymentRevision"`
}

// SharedAgentUpdated is the applied update.
type SharedAgentUpdated struct {
	DefinitionVersion string                            `json:"definitionVersion"`
	Activation        *kernelagent.DefinitionActivation `json:"activation,omitempty"`
	Bindings          []*skill.Binding                  `json:"bindings"`
	Unconnected       []SharedAgentPlannedSlot          `json:"unconnected"`
}
