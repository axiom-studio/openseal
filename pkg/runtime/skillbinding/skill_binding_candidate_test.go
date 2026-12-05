package skillbinding

import (
	"reflect"
	"testing"

	"github.com/axiom-studio/openseal/pkg/skill"
)

func TestCandidateKeepsActionSwitchesAndTurnsAllowedOn(t *testing.T) {
	current := &skill.Binding{ID: "slack", ActionSwitches: true, DisabledActions: []string{"read-file", "send"}}
	candidate := Candidate(skill.ScopeReference{Kind: "tenant", ID: "1"}, "agent", UpsertArguments{BindingID: "slack", AllowedActions: []string{"read-file"}}, current)
	if !candidate.ActionSwitches || !reflect.DeepEqual(candidate.DisabledActions, []string{"send"}) || !reflect.DeepEqual(candidate.AllowedActions, []string{"read-file"}) {
		t.Fatalf("candidate = %+v", candidate)
	}
	if fresh := Candidate(skill.ScopeReference{Kind: "tenant", ID: "1"}, "agent", UpsertArguments{BindingID: "new"}, nil); fresh.ActionSwitches || fresh.DisabledActions != nil {
		t.Fatalf("new candidate = %+v", fresh)
	}
}
