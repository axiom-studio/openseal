package runtime

import (
	"context"
	"testing"
	"time"

	"github.com/axiom-studio/openseal/pkg/models"
	runtimeaction "github.com/axiom-studio/openseal/pkg/runtime/action"
	"github.com/axiom-studio/openseal/pkg/runtime/action/actiontest"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
	"github.com/axiom-studio/openseal/pkg/runtime/conversation"
	"github.com/axiom-studio/openseal/pkg/runtime/portfolio"
	"github.com/axiom-studio/openseal/pkg/runtime/skillbinding"
	"github.com/axiom-studio/openseal/pkg/runtime/skillbinding/skillbindingtest"
	"github.com/axiom-studio/openseal/pkg/runtime/store/sqlite"
	"github.com/axiom-studio/openseal/pkg/skill"
)

// proposeInteractionCall proposes a SkillManagement interaction action as a
// loop step of a new chat Run leased by "worker" and returns the Run's
// fixture and its ready call.
func proposeInteractionCall(t *testing.T, ctx context.Context, store *sqlite.Store, catalog *skill.Catalog, scope models.Scope, action string, arguments map[string]interface{}) (*actiontest.LoopProposalFixture, *models.ActionCall) {
	t.Helper()
	created, err := portfolio.NewService(store).CreateAgentRun(ctx, models.CreateAgentRunRequest{Scope: scope, Kind: models.RunKindConversation, Owner: models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "agent"}, AssignedAgentID: "agent",
		Goal: "Order a cable on amazon.in", Source: models.RunSourceChat, Context: map[string]interface{}{"conversationId": "chat", "triggerMessageId": "message"}})
	if err != nil {
		t.Fatal(err)
	}
	f := actiontest.NewLoopProposalFixture(t, store, created, "worker", time.Now().UTC())
	validator, _ := skillbinding.NewActionValidator(catalog, store)
	proposal, err := runtimeaction.NewCoordinator(store, store, catalog, runtimeaction.NewDefaultActionPolicy(), []runtimeaction.ProposalValidator{validator}).Propose(ctx, f.Request(runtimeaction.ProposeActionRequest{
		DeploymentID: "agent", SkillID: models.SkillManagementSkillID, SkillVersion: skillbinding.SkillManagementSkillVersion, Action: action, Arguments: arguments, Summary: "Ask the user"}, "interaction"))
	if err != nil || proposal.Approval != nil || proposal.Call.Status != models.ActionCallStatusReady {
		t.Fatalf("proposal: %#v %v", proposal, err)
	}
	f.AssertUntouched()
	return f, proposal.Call
}

// assertRunNotParkedByCall checks inline execution of a card call left the
// Run running under its lease: the loop parks it on the card at step end
// (GovernedToolExecutor.PlanPark), never the action worker.
func assertRunNotParkedByCall(t *testing.T, f *actiontest.LoopProposalFixture) *models.AgentRun {
	t.Helper()
	current := f.Current()
	if current.Status != models.AgentRunStatusRunning || current.WakeCondition != nil || current.LeaseOwner != f.Worker || current.Revision != f.Run.Revision {
		t.Fatalf("the action worker parked or changed the Run: %#v", current)
	}
	return current
}

func TestFailedInteractionRequestsAreExplainedInsteadOfFailingTheRun(t *testing.T) {
	for name, tc := range map[string]struct {
		action    string
		arguments map[string]interface{}
	}{
		// The production failure: a bundled Skill is not in the installable
		// catalog, so this setup request cannot be created.
		"setup for a bundled Skill": {agentrun.SkillActionRequestSetup, map[string]interface{}{"kind": "configure", "skillId": "skill-live-browser", "skillVersion": "latest", "reason": "Add your amazon.in login"}},
		"login with a page URL": {agentrun.SkillActionRequestConnection, map[string]interface{}{"app": map[string]interface{}{"service": map[string]interface{}{
			"name": "amazon", "title": "Amazon", "kind": "other", "signIn": "website-login", "website": "https://www.amazon.in/ap/signin?x=1"}}, "reason": "Add your amazon.in login"}},
		"card with fields": {agentrun.SkillActionRequestConnection, map[string]interface{}{"app": map[string]interface{}{"service": map[string]interface{}{
			"name": "card", "title": "Card", "kind": "other", "signIn": "payment-card", "fields": []interface{}{map[string]interface{}{"name": "number", "label": "Number", "secret": true}}}}}},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, store, catalog, dispatcher, scope, _ := skillbindingtest.ConnectAppFixture(t)
			f, call := proposeInteractionCall(t, ctx, store, catalog, scope, tc.action, tc.arguments)
			executed := f.Execute(runtimeaction.NewWorker(store, catalog, nil, dispatcher), call.ID)
			refused, _ := executed.Call.Output["refused"].(map[string]interface{})
			if executed.Call.Status != models.ActionCallStatusSucceeded || refused == nil || refused["message"] == "" {
				t.Fatalf("refusal not returned to the model: %#v", executed.Call)
			}
			// The refusal is the tool result; the Run keeps going so the model
			// can explain.
			if current := assertRunNotParkedByCall(t, f); len(current.Checkpoint) != 0 {
				t.Fatalf("run must continue so the model can explain: %#v", current)
			}
			if connections, _ := store.ListServiceConnections(ctx, scope, models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "agent"}); len(connections) != 0 {
				t.Fatalf("refused request persisted: %#v", connections)
			}
		})
	}
}

func mustConversationChanges(t *testing.T, ctx context.Context, store *sqlite.Store, scope models.Scope) (*conversation.ChangeSet, error) {
	t.Helper()
	now := time.Now().UTC()
	seedTestSpace(t, store, scope)
	if _, _, err := store.CreateConversation(ctx, &models.Conversation{ID: "chat", Scope: scope, Title: "Amazon order", Owner: models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "agent"}, Status: models.ConversationStatusActive, Revision: 1, CreatedAt: now, UpdatedAt: now}, "chat-key"); err != nil {
		return nil, err
	}
	service, err := conversation.NewChangeService(store, store)
	if err != nil {
		return nil, err
	}
	return service.ListChanges(ctx, conversation.ChangeRequest{Scope: scope, ConversationID: "chat"})
}
