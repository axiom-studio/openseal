package skill

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

func switchesBinding(disabled ...string) *Binding {
	binding := bindingToolsBinding("connector", "conn")
	binding.ActionSwitches, binding.AllowedActions, binding.DisabledActions = true, nil, disabled
	return binding
}

func TestEffectiveActions(t *testing.T) {
	definition := bindingToolsDefinition()
	exact := bindingToolsBinding("connector", "conn")
	exact.AllowedActions = []string{"refresh"}
	if got := EffectiveActions(exact, definition); !reflect.DeepEqual(got, []string{"refresh"}) {
		t.Fatalf("exact binding = %v", got)
	}
	// Every declared action is on except those switched off, including one a
	// newer version adds.
	definition.Actions["sync"] = Action{Name: "sync", Risk: RiskLevelRead}
	if got := EffectiveActions(switchesBinding("call"), definition); !reflect.DeepEqual(got, []string{"read", "refresh", "sync"}) {
		t.Fatalf("switches binding = %v", got)
	}
	// An action above the binding's maximum risk is never granted.
	capped := switchesBinding()
	capped.MaximumRisk = RiskLevelRead
	if got := EffectiveActions(capped, definition); !reflect.DeepEqual(got, []string{"read", "refresh", "sync"}) {
		t.Fatalf("capped binding = %v", got)
	}
	if ActionEffective(switchesBinding(), definition, "missing") {
		t.Fatal("undeclared action is effective")
	}
}

func TestBindingActionSwitchValidation(t *testing.T) {
	for name, test := range map[string]struct {
		binding *Binding
		invalid bool
	}{
		"all on with empty lists": {binding: switchesBinding()},
		"one switched off":        {binding: switchesBinding("call")},
		"undeclared disabled":     {binding: switchesBinding("missing"), invalid: true},
		"disabled listed twice":   {binding: switchesBinding("call", "call"), invalid: true},
		"both allowed and disabled": {binding: func() *Binding {
			binding := switchesBinding("call")
			binding.AllowedActions = []string{"call"}
			return binding
		}(), invalid: true},
		"disabled without switches": {binding: func() *Binding {
			binding := bindingToolsBinding("connector", "conn")
			binding.DisabledActions = []string{"call"}
			return binding
		}(), invalid: true},
		"all off is account-only and needs read risk": {binding: func() *Binding {
			binding := switchesBinding("read", "call", "refresh")
			binding.Credentials = map[string]CredentialReference{}
			return binding
		}(), invalid: true},
	} {
		t.Run(name, func(t *testing.T) {
			catalog := bindingToolsCatalog(t)
			err := catalog.Bind(context.Background(), test.binding)
			if test.invalid != (err != nil) {
				t.Fatalf("err = %v, invalid %v", err, test.invalid)
			}
		})
	}
}

func TestResolveGrantsActionsOfSwitchesBinding(t *testing.T) {
	catalog := bindingToolsCatalog(t, switchesBinding("call"))
	if _, err := catalog.Resolve(context.Background(), bindingToolsScope, "agent", "openseal.connector", "1.0.0", "refresh"); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if _, err := catalog.Resolve(context.Background(), bindingToolsScope, "agent", "openseal.connector", "1.0.0", "call"); err == nil || errors.Is(err, ErrBindingAmbiguous) {
		t.Fatalf("switched-off call resolved: %v", err)
	}
}
