package agentbuilder

import (
	"context"
	"errors"
	"fmt"
	"strings"

	kernelagent "github.com/axiom-studio/openseal/pkg/agent"
	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/conversationrun"
	"github.com/axiom-studio/openseal/pkg/runtime/skillbinding"
	"github.com/axiom-studio/openseal/pkg/skill"
)

// ExportSharedAgent reads the whitelist snapshot of deploymentID: the active
// profile, enabled non-bundled skills by exact identity (never Config or
// credentials) and per-slot provider names. Skills that keep the Agent from
// being shared are listed as refusals. The platform assistant and copies of
// shared agents can't be exported.
func (i *AgentInstaller) ExportSharedAgent(ctx context.Context, scope models.Scope, deploymentID string) (*SharedAgentExport, error) {
	deploymentID = strings.TrimSpace(deploymentID)
	if deploymentID == "" {
		return nil, errors.New("an agent id is required")
	}
	reference := models.ScopeReference(scope)
	deployment, err := i.agents.GetDeployment(ctx, reference, deploymentID)
	if err != nil {
		return nil, err
	}
	if deployment.RolloutStatus == kernelagent.RolloutRetired {
		return nil, kernelagent.ErrDeploymentNotFound
	}
	definition, err := i.agents.GetDefinition(ctx, deployment.DefinitionID, deployment.ActiveVersion)
	if err != nil {
		return nil, err
	}
	if deployment.ID == conversationrun.AgentBuilderDeploymentID || skillbinding.AgentDefinitionPolicyFixed(definition) {
		return nil, ErrSharedAgentNotShareable
	}
	if definition.Provenance.Source == SharedAgentProvenanceSource {
		return nil, fmt.Errorf("%w: %w", ErrSharedAgentNotShareable, ErrSharedAgentIsCopy)
	}
	export := &SharedAgentExport{
		Profile: SharedAgentProfile{
			DisplayName: agentDeploymentDisplayName(deployment, definition), Purpose: definition.Purpose,
			SystemPrompt: definition.SystemPrompt, Personality: definition.Personality,
			OperatingPrinciples: append([]string{}, definition.OperatingPrinciples...),
		},
		Grants: []SharedAgentExportSkill{}, AccountSkills: []SharedAgentExportSkill{}, Refusals: []SharedAgentRefusal{},
		Excluded: SharedAgentExcluded{
			Channels:  len(definition.Channels),
			Approvals: len(definition.Authority.StandingGrants) + len(definition.Authority.ApprovalDestinations),
		},
		DefinitionVersion: deployment.ActiveVersion,
	}
	routines, err := i.store.ListObjectives(ctx, models.ObjectiveFilter{Scope: scope, Owner: &models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: deployment.ID}})
	if err != nil {
		return nil, err
	}
	export.Excluded.Routines = len(routines)
	bindings, err := i.catalog.ListBindings(ctx, skill.ScopeReference{Kind: scope.Kind, ID: scope.ID}, deployment.ID)
	if err != nil {
		return nil, err
	}
	for _, binding := range bindings {
		if binding == nil || binding.Disabled || strings.HasPrefix(binding.ID, "bundled:") || models.RoutineUngrantableSkill(binding.SkillID) {
			continue
		}
		shared, refusal, err := i.exportSharedSkill(ctx, binding)
		if err != nil {
			return nil, err
		}
		switch {
		case refusal != nil:
			export.Refusals = append(export.Refusals, *refusal)
		case len(shared.Slots) > 0:
			export.AccountSkills = append(export.AccountSkills, shared)
		default:
			export.Grants = append(export.Grants, shared)
		}
	}
	sortSharedAgentExportSkills(export.Grants)
	sortSharedAgentExportSkills(export.AccountSkills)
	sortSharedAgentRefusals(export.Refusals)
	return export, nil
}

// exportSharedSkill projects one enabled binding, or names why it blocks the
// share. Its slots are exactly the ones resolveSharedSkill derives from the
// allowed actions, the prompt and the filled optional slots, so a stale
// credential on a slot nothing allowed uses is not exported.
func (i *AgentInstaller) exportSharedSkill(ctx context.Context, binding *skill.Binding) (SharedAgentExportSkill, *SharedAgentRefusal, error) {
	refuse := func(name, reason string) (SharedAgentExportSkill, *SharedAgentRefusal, error) {
		if name == "" {
			name = binding.SkillID
		}
		return SharedAgentExportSkill{}, &SharedAgentRefusal{SkillID: binding.SkillID, Name: name, Reason: reason}, nil
	}
	definition, err := sharedSkillDefinition(ctx, i.catalog, binding.SkillID, binding.SkillVersion, binding.SourceIdentity)
	if err != nil {
		return SharedAgentExportSkill{}, nil, err
	}
	name := ""
	if definition != nil {
		name = definition.Name
	}
	if binding.SkillID == sharedAgentExternalConversationSkillID ||
		len(binding.EnabledConversationAdapters) > 0 || len(binding.EnabledCallbackAdapters) > 0 {
		return refuse(name, SharedAgentRefusalChannelAdapter)
	}
	if definition == nil || binding.SkillID == sharedAgentMCPSkillID {
		return refuse(name, SharedAgentRefusalNotInCatalog)
	}
	requirements := sharedSkillRequirements(definition, binding.AllowedActions, binding.EnablePrompt, func(slot string) bool {
		_, ok := binding.Credentials[slot]
		return ok
	})
	shared := SharedAgentExportSkill{
		SharedAgentSkill: SharedAgentSkill{
			SkillID: binding.SkillID, SkillVersion: binding.SkillVersion, SourceIdentity: binding.SourceIdentity,
			Name: definition.Name, AllowedActions: sortedStrings(binding.AllowedActions), EnablePrompt: binding.EnablePrompt,
		},
		Risk: catalogGrantRisk(definition, binding.AllowedActions),
	}
	for _, slot := range sortedKeys(requirements) {
		if !skill.PersonCredentialAllowed(definition, binding, slot) {
			return refuse(name, SharedAgentRefusalVaultCredential)
		}
		provider := ""
		if requirement := requirements[slot]; requirement.OAuth2 != nil {
			provider = requirement.OAuth2.Provider
		}
		shared.Slots = append(shared.Slots, SharedAgentSlot{Slot: slot, Provider: provider})
	}
	return shared, nil, nil
}
