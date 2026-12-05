package skill

import (
	"context"
	"errors"
	"fmt"
	"sort"
)

// EffectiveActions returns, sorted, the actions binding grants on definition,
// the exact Skill version it is bound to. A binding with ActionSwitches grants
// every declared action except DisabledActions, so an action a newer version
// adds is on until someone switches it off; an action above its MaximumRisk
// is never granted. Any other binding grants exactly its AllowedActions,
// which binding validation keeps within MaximumRisk.
func EffectiveActions(binding *Binding, definition *Definition) []string {
	if binding == nil || definition == nil {
		return nil
	}
	result := make([]string, 0, len(definition.Actions))
	for name := range definition.Actions {
		if ActionEffective(binding, definition, name) {
			result = append(result, name)
		}
	}
	sort.Strings(result)
	return result
}

// ActionEffective reports whether binding grants the named action of
// definition. It is the one rule behind EffectiveActions.
func ActionEffective(binding *Binding, definition *Definition, name string) bool {
	if binding == nil || definition == nil {
		return false
	}
	action, declared := definition.Actions[name]
	if !declared {
		return false
	}
	if binding.ActionSwitches {
		return action.Risk.Rank() <= binding.MaximumRisk.Rank() && !containsString(binding.DisabledActions, name)
	}
	return containsString(binding.AllowedActions, name)
}

// validateActionSwitchShape refuses switched-off actions on a binding without
// ActionSwitches, an action switched off twice, or one both allowed and
// disabled. It needs no definition.
func validateActionSwitchShape(binding *Binding) error {
	if !binding.ActionSwitches && len(binding.DisabledActions) > 0 {
		return fmt.Errorf("%w: only a binding with action switches can disable actions", ErrBindingInvalid)
	}
	disabled := make(map[string]bool, len(binding.DisabledActions))
	for _, name := range binding.DisabledActions {
		if disabled[name] {
			return fmt.Errorf("%w: disabled action %s is listed twice", ErrBindingInvalid, name)
		}
		disabled[name] = true
	}
	for _, name := range binding.AllowedActions {
		if disabled[name] {
			return fmt.Errorf("%w: action %s cannot be both allowed and disabled", ErrBindingInvalid, name)
		}
	}
	return nil
}

// validateDisabledActions refuses a switched-off action that the bound
// version does not declare.
func validateDisabledActions(binding *Binding, definition *Definition) error {
	for _, name := range binding.DisabledActions {
		if _, ok := definition.Actions[name]; !ok {
			return errors.New("binding disabled action " + name + " does not exist")
		}
	}
	return nil
}

// BindingEffectiveActions returns EffectiveActions of binding on the exact
// definition it is bound to. A disabled binding grants none.
func (c *Catalog) BindingEffectiveActions(ctx context.Context, binding *Binding) ([]string, error) {
	if c == nil {
		return nil, errors.New("skill catalog is not configured")
	}
	if binding == nil || binding.Disabled {
		return nil, nil
	}
	definition, err := c.definitionFor(ctx, binding.SkillID, binding.SkillVersion, binding.SourceIdentity)
	if err != nil {
		return nil, err
	}
	if definition == nil {
		return nil, fmt.Errorf("skill definition %s@%s of binding %s is not registered", binding.SkillID, binding.SkillVersion, binding.ID)
	}
	return EffectiveActions(binding, definition), nil
}
