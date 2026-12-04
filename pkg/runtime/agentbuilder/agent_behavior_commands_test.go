package agentbuilder

import (
	"context"
	"reflect"
	"testing"

	kernelagent "github.com/axiom-studio/openseal/pkg/agent"
	"github.com/axiom-studio/openseal/pkg/capability"
	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
)

// amend_behavior takes the full new command list; the proposal shows the
// approval card what was added, changed and removed, and the current list.
func TestAgentBehaviorProposalDiffsCommandsByName(t *testing.T) {
	ctx := context.Background()
	scope := models.Scope{Kind: "tenant", ID: "tenant-a"}
	agents := agentBehaviorActionRegistry(t, ctx, scope, nil)
	current, err := agents.GetDefinition(ctx, "researcher-definition", "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	followUp := kernelagent.Command{Name: "follow-up", Description: "Follow up with a recruiter", Prompt: "Write to {recruiter}.", Blanks: []string{"recruiter"}}
	digest := kernelagent.Command{Name: "digest", Description: "Daily digest", Prompt: "Summarize today."}
	next := *current
	next.Version, next.Digest = "with-commands", ""
	next.Commands = []kernelagent.Command{followUp, digest}
	if _, err := agents.RegisterDefinition(ctx, &next); err != nil {
		t.Fatal(err)
	}
	if _, _, err := agents.ActivateDefinition(ctx, capability.ScopeReference{Kind: scope.Kind, ID: scope.ID}, "researcher", next.Version, 1, "user", "operator", "add commands"); err != nil {
		t.Fatal(err)
	}
	validator, _ := NewAgentBehaviorActionValidator(agents)
	run := &models.AgentRun{Scope: scope, Owner: models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "researcher"}, AssignedAgentID: "researcher"}
	preview, err := validator.ValidateActionProposal(ctx, agentrun.ActionProposalValidationInput{
		Run: run, Bound: agentBehaviorBoundAction("researcher"),
		Arguments: map[string]interface{}{
			"expectedDeploymentRevision": 2, "rationale": "Save a command",
			"commands": []interface{}{
				map[string]interface{}{"name": "follow-up", "description": "Follow up warmly", "prompt": "Write to {recruiter}.", "blanks": []interface{}{"recruiter"}},
				map[string]interface{}{"name": " standup ", "description": "Standup notes", "prompt": "Draft my standup for {day}.", "blanks": []interface{}{"day"}},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	changes, _ := preview["changes"].(map[string]interface{})
	diff, ok := changes["commands"].(agentCommandDiff)
	if !ok {
		t.Fatalf("changes = %#v", changes)
	}
	updatedFollowUp := followUp
	updatedFollowUp.Description = "Follow up warmly"
	want := agentCommandDiff{
		Added:   []kernelagent.Command{{Name: "standup", Description: "Standup notes", Prompt: "Draft my standup for {day}.", Blanks: []string{"day"}}},
		Updated: []agentCommandUpdate{{Before: followUp, After: updatedFollowUp}},
		Removed: []kernelagent.Command{digest},
	}
	if !reflect.DeepEqual(diff, want) {
		t.Fatalf("commands diff = %#v, want %#v", diff, want)
	}
	currentValues, _ := preview["current"].(map[string]interface{})
	if got, _ := currentValues["commands"].([]kernelagent.Command); !reflect.DeepEqual(got, next.Commands) {
		t.Fatalf("current commands = %#v", currentValues["commands"])
	}
	if _, other := changes["operatingPrinciples"]; other || len(changes) != 1 {
		t.Fatalf("only commands changed, got %#v", changes)
	}

	if _, err := validator.ValidateActionProposal(ctx, agentrun.ActionProposalValidationInput{
		Run: run, Bound: agentBehaviorBoundAction("researcher"),
		Arguments: map[string]interface{}{
			"expectedDeploymentRevision": 2, "rationale": "Save a command",
			"commands": []interface{}{map[string]interface{}{"name": "bad", "description": "Bad", "prompt": "Write to {someone}."}},
		},
	}); err == nil {
		t.Fatal("a command with an undeclared blank reached approval")
	}
}
