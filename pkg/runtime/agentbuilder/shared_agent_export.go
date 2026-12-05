package agentbuilder

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	kernelagent "github.com/axiom-studio/openseal/pkg/agent"
	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/conversationrun"
	"github.com/axiom-studio/openseal/pkg/runtime/skillbinding"
	"github.com/axiom-studio/openseal/pkg/skill"
)

// ExportSharedAgent reads the whitelist snapshot of deploymentID: the active
// profile, enabled non-bundled skills by exact identity with their
// non-secret Config (never credentials), per-slot provider or key kind, the
// channel providers it is messaged from and its scheduled routines. Only the
// platform assistant (and any fixed-policy Agent) can't be exported; a copy
// of a shared agent can be shared again.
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
	export := &SharedAgentExport{
		Profile: SharedAgentProfile{
			DisplayName: agentDeploymentDisplayName(deployment, definition), Purpose: definition.Purpose,
			SystemPrompt: definition.SystemPrompt, Personality: definition.Personality,
			OperatingPrinciples: append([]string{}, definition.OperatingPrinciples...),
		},
		Grants: []SharedAgentExportSkill{}, AccountSkills: []SharedAgentExportSkill{}, Channels: []SharedAgentChannel{},
		Refusals: []SharedAgentRefusal{},
		Excluded: SharedAgentExcluded{
			Channels:  len(definition.Channels),
			Approvals: len(definition.Authority.StandingGrants) + len(definition.Authority.ApprovalDestinations),
		},
		DefinitionVersion: deployment.ActiveVersion,
	}
	if export.Routines, err = i.exportSharedRoutines(ctx, scope, deployment.ID); err != nil {
		return nil, err
	}
	bindings, err := i.catalog.ListBindings(ctx, skill.ScopeReference{Kind: scope.Kind, ID: scope.ID}, deployment.ID)
	if err != nil {
		return nil, err
	}
	for _, binding := range bindings {
		// MCP apps are exported by the host from the Agent's connection
		// links.
		if binding == nil || binding.Disabled || strings.HasPrefix(binding.ID, "bundled:") ||
			models.RoutineUngrantableSkill(binding.SkillID) || binding.SkillID == sharedAgentMCPSkillID {
			continue
		}
		shared, channels, err := i.exportSharedSkill(ctx, binding)
		if err != nil {
			return nil, err
		}
		export.Channels = append(export.Channels, channels...)
		switch {
		case shared == nil:
		case len(shared.Slots) > 0:
			export.AccountSkills = append(export.AccountSkills, *shared)
		default:
			export.Grants = append(export.Grants, *shared)
		}
	}
	sortSharedAgentExportSkills(export.Grants)
	sortSharedAgentExportSkills(export.AccountSkills)
	sortSharedAgentChannels(export.Channels)
	return export, nil
}

// exportSharedSkill projects one enabled binding: the skill without its
// conversation and callback adapters (nil when nothing else is enabled), and
// one channel per provider of the adapters it enables. Its slots are exactly
// the ones resolveSharedSkill derives from the allowed actions, the prompt
// and the filled optional slots, so a stale credential on a slot nothing
// allowed uses is not exported. A slot the person's own sign-in can fill is
// an account slot; any other is a key slot of its credential kind.
func (i *AgentInstaller) exportSharedSkill(ctx context.Context, binding *skill.Binding) (*SharedAgentExportSkill, []SharedAgentChannel, error) {
	definition, err := sharedSkillDefinition(ctx, i.catalog, binding.SkillID, binding.SkillVersion, binding.SourceIdentity)
	if err != nil {
		return nil, nil, err
	}
	if definition == nil {
		return nil, nil, fmt.Errorf("skill %s@%s of binding %s is not registered", binding.SkillID, binding.SkillVersion, binding.ID)
	}
	channels := sharedSkillChannels(definition, binding)
	// The copy is granted exactly the actions the binding grants now.
	actions := skill.EffectiveActions(binding, definition)
	// The external conversation skill is the channel itself.
	if binding.SkillID == sharedAgentExternalConversationSkillID || len(actions) == 0 && !binding.EnablePrompt {
		return nil, channels, nil
	}
	// The exported skill has its adapters off, which is also how a slot is
	// judged person-allowed.
	probe := &skill.Binding{
		SkillID: binding.SkillID, SkillVersion: binding.SkillVersion, SourceIdentity: binding.SourceIdentity,
		AllowedActions: actions, EnablePrompt: binding.EnablePrompt,
	}
	requirements := sharedSkillRequirements(definition, actions, binding.EnablePrompt, func(slot string) bool {
		_, ok := binding.Credentials[slot]
		return ok
	})
	shared := &SharedAgentExportSkill{
		SharedAgentSkill: SharedAgentSkill{
			SkillID: binding.SkillID, SkillVersion: binding.SkillVersion, SourceIdentity: binding.SourceIdentity,
			Name: definition.Name, AllowedActions: actions, EnablePrompt: binding.EnablePrompt,
			Config: models.CloneJSONObject(binding.Config),
		},
		Risk: catalogGrantRisk(definition, actions),
	}
	for _, slot := range sortedKeys(requirements) {
		requirement := requirements[slot]
		if !skill.PersonCredentialAllowed(definition, probe, slot) {
			shared.Slots = append(shared.Slots, SharedAgentSlot{Slot: slot, Kind: SharedAgentSlotKey, CredentialKind: requirement.Kind})
			continue
		}
		provider := ""
		if requirement.OAuth2 != nil {
			provider = requirement.OAuth2.Provider
		}
		shared.Slots = append(shared.Slots, SharedAgentSlot{Slot: slot, Kind: SharedAgentSlotAccount, Provider: provider})
	}
	return shared, channels, nil
}

// sharedSkillChannels lists the providers of the conversation and callback
// adapters binding enables, once each.
func sharedSkillChannels(definition *skill.Definition, binding *skill.Binding) []SharedAgentChannel {
	seen := map[string]bool{}
	var channels []SharedAgentChannel
	add := func(provider string) {
		provider = strings.TrimSpace(provider)
		if provider == "" || seen[provider] {
			return
		}
		seen[provider] = true
		channels = append(channels, SharedAgentChannel{
			Provider: provider, SkillID: binding.SkillID, SkillVersion: binding.SkillVersion, SourceIdentity: binding.SourceIdentity,
		})
	}
	for _, id := range binding.EnabledConversationAdapters {
		if adapter, ok := definition.ConversationAdapters[id]; ok {
			add(adapter.Provider)
		}
	}
	for _, id := range binding.EnabledCallbackAdapters {
		if adapter, ok := definition.CallbackAdapters[id]; ok {
			add(adapter.Provider)
		}
	}
	return channels
}

func sortSharedAgentChannels(values []SharedAgentChannel) {
	sort.Slice(values, func(a, b int) bool {
		if values[a].Provider != values[b].Provider {
			return values[a].Provider < values[b].Provider
		}
		return values[a].SkillID < values[b].SkillID
	})
}
