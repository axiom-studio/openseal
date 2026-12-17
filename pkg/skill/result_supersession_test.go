package skill

import (
	"strings"
	"testing"
)

// snapshotDefinition turns the test definition's action into a read whose
// output names the page it describes.
func snapshotDefinition(supersedes *ResultSupersession) *Definition {
	definition := testSkillDefinition()
	action := definition.Actions["deploy"]
	action.SideEffect, action.Risk, action.ExternalOperationPolicy, action.Credentials = SideEffectRead, RiskLevelRead, "", nil
	action.OutputSchema = map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"sessionId": map[string]interface{}{"type": "string"},
			"tab":       map[string]interface{}{"type": "string"},
			"text":      map[string]interface{}{"type": "string"},
		},
	}
	action.Supersedes = supersedes
	definition.Actions["deploy"] = action
	return definition
}

func TestSkillManifestSupersedesRoundTrips(t *testing.T) {
	definition := snapshotDefinition(&ResultSupersession{KeyFields: []string{"sessionId", "tab"}})
	data := mustEncodeManifest(t, definition)
	if !strings.Contains(data, "supersedes:") || !strings.Contains(data, "keyFields:") {
		t.Fatalf("manifest YAML omits supersedes:\n%s", data)
	}
	decoded, err := DecodeManifestYAML([]byte(data))
	if err != nil {
		t.Fatal(err)
	}
	got := decoded.Definition.Actions["deploy"].Supersedes
	if got == nil || strings.Join(got.KeyFields, ",") != "sessionId,tab" {
		t.Fatalf("round trip lost supersedes: %#v", got)
	}
	if strings.Contains(mustEncodeManifest(t, snapshotDefinition(nil)), "supersedes") {
		t.Fatal("an action without supersedes writes it into its manifest")
	}
}

func TestSkillManifestSupersedesValidates(t *testing.T) {
	cases := map[string]func(*Action){
		"write": func(a *Action) {
			a.SideEffect, a.Risk, a.Idempotency = SideEffectWrite, RiskLevelWrite, IdempotencyRequired
		},
		"no key fields":   func(a *Action) { a.Supersedes = &ResultSupersession{} },
		"too many fields": func(a *Action) { a.Supersedes = &ResultSupersession{KeyFields: []string{"a", "b", "c", "d", "e"}} },
		"empty field":     func(a *Action) { a.Supersedes = &ResultSupersession{KeyFields: []string{""}} },
		"padded field":    func(a *Action) { a.Supersedes = &ResultSupersession{KeyFields: []string{" tab"}} },
		"repeated field":  func(a *Action) { a.Supersedes = &ResultSupersession{KeyFields: []string{"tab", "tab"}} },
		"not in output":   func(a *Action) { a.Supersedes = &ResultSupersession{KeyFields: []string{"url"}} },
		"no output schema": func(a *Action) {
			a.OutputSchema = nil
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			definition := snapshotDefinition(&ResultSupersession{KeyFields: []string{"sessionId"}})
			action := definition.Actions["deploy"]
			mutate(&action)
			definition.Actions["deploy"] = action
			if err := validateDefinition(definition); err == nil || !strings.Contains(err.Error(), "supersedes") {
				t.Fatalf("supersedes %s error = %v", name, err)
			}
		})
	}
	if err := validateDefinition(snapshotDefinition(&ResultSupersession{KeyFields: []string{"sessionId", "tab"}})); err != nil {
		t.Fatalf("valid supersedes rejected: %v", err)
	}
}

func TestBindingModelActionsCarrySupersedes(t *testing.T) {
	definition := snapshotDefinition(&ResultSupersession{KeyFields: []string{"sessionId"}})
	actions := bindingModelActions(definition, &Binding{ID: "b1", Revision: 1, AllowedActions: []string{"deploy"}}, nil)
	if len(actions) != 1 || actions[0].Supersedes == nil || actions[0].Supersedes.KeyFields[0] != "sessionId" {
		t.Fatalf("model actions = %#v", actions)
	}
	definition.Actions["deploy"].Supersedes.KeyFields[0] = "changed"
	if actions[0].Supersedes.KeyFields[0] != "sessionId" {
		t.Fatal("model action shares the definition's key fields")
	}
}

func TestSkillManifestSupersedesImagesOnlyOnWrites(t *testing.T) {
	write := func(supersedes *ResultSupersession) *Definition {
		definition := snapshotDefinition(supersedes)
		action := definition.Actions["deploy"]
		action.SideEffect, action.Risk, action.Idempotency = SideEffectWrite, RiskLevelWrite, IdempotencyRequired
		definition.Actions["deploy"] = action
		return definition
	}
	if err := validateDefinition(write(&ResultSupersession{KeyFields: []string{"sessionId"}, Group: "screen", ImagesOnly: true})); err != nil {
		t.Fatalf("an imagesOnly write was rejected: %v", err)
	}
	if err := validateDefinition(write(&ResultSupersession{KeyFields: []string{"sessionId"}, Group: "screen"})); err == nil {
		t.Fatal("a write superseding its whole result was accepted")
	}
	if err := validateDefinition(snapshotDefinition(&ResultSupersession{KeyFields: []string{"sessionId"}, Group: " screen"})); err == nil {
		t.Fatal("a padded group was accepted")
	}
	clone := (&ResultSupersession{KeyFields: []string{"a"}, Group: "screen", ImagesOnly: true}).Clone()
	if clone.Group != "screen" || !clone.ImagesOnly {
		t.Fatalf("clone = %+v", clone)
	}
}
