package openseal

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/axiom-studio/openseal/pkg/mcp"
	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/activity"
	"github.com/axiom-studio/openseal/pkg/runtime/kerneltest"
	"github.com/axiom-studio/openseal/pkg/runtime/portfolio"
	"github.com/axiom-studio/openseal/pkg/runtime/store/sqlite"
)

// waitingServiceCardFixture is person 7's run parked on the connect card of
// the Agent's acme-orders api-key connection, which last failed its check.
func waitingServiceCardFixture(t *testing.T) (context.Context, *sqlite.Store, *Engine, *models.AgentRun, *SkillSetupRequest, *ServiceConnection) {
	return waitingServiceCardFixtureFor(t, func(*ServiceConnection) {})
}

// waitingServiceCardFixtureFor is waitingServiceCardFixture with the
// connection changed first.
func waitingServiceCardFixtureFor(t *testing.T, change func(*ServiceConnection)) (context.Context, *sqlite.Store, *Engine, *models.AgentRun, *SkillSetupRequest, *ServiceConnection) {
	t.Helper()
	ctx := context.Background()
	store := kerneltest.NewStore(t)
	e, err := New(WithStore(store))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close() })
	scope := Scope{Kind: "tenant", ID: "one"}
	agent := ObjectiveOwner{Type: OwnerTypeAgent, ID: "agent"}
	now := time.Now().UTC()
	connection := &ServiceConnection{Scope: scope, Owner: agent, ID: models.NewServiceConnectionID(), Name: "acme-orders", Title: "Acme Orders API",
		Kind: models.ServiceKindAPI, SignIn: models.ServiceSignInAPIKey, Fields: []ServiceConnectionField{{Name: "api_key", Label: "API key", Secret: true}},
		Verify: "true", Status: ServiceConnectionFailing, LastCheck: &ServiceConnectionCheck{At: now, RunID: "earlier", ExitCode: 22, Output: "401"},
		Revision: 1, CreatedAt: now, UpdatedAt: now}
	change(connection)
	if err := store.SaveServiceConnection(ctx, connection, 0); err != nil {
		t.Fatal(err)
	}
	run, err := portfolio.NewService(store).CreateAgentRun(ctx, models.CreateAgentRunRequest{Scope: scope, Kind: models.RunKindConversation,
		Owner: agent, AssignedAgentID: "agent", ActingUser: "7", Goal: "List my Acme orders", Source: models.RunSourceChat,
		Context: map[string]interface{}{"conversationId": "chat", "triggerMessageId": "message"}})
	if err != nil {
		t.Fatal(err)
	}
	request := &SkillSetupRequest{ID: "connect-app:call", Scope: scope, Owner: agent, DeploymentID: "agent", AgentID: "agent", ConversationID: "chat", TriggerMessageID: "message",
		RunID: run.ID, ActionCallID: "call", Kind: SkillSetupKindConnectApp, SkillID: mcp.SkillID, SkillVersion: mcp.SkillVersion, SkillName: "Acme Orders API",
		App:          &ConnectAppTarget{Service: &ConnectAppService{ConnectionID: connection.ID, Name: "acme-orders"}, Name: "Acme Orders API", SignIn: connection.SignIn},
		RequestedFor: "7", Mode: models.SkillSetupModePerPerson, Reason: "Connect Acme", Status: "pending", Revision: 1, CreatedAt: now, UpdatedAt: now}
	if err := store.SaveSkillSetupRequest(ctx, request, 0); err != nil {
		t.Fatal(err)
	}
	run, err = store.ClaimNextAgentRun(ctx, models.AgentRunClaim{Scope: scope, WorkerID: "worker", Now: time.Now().UTC(), LeaseDuration: time.Minute, AgingInterval: time.Minute})
	if err != nil || run == nil {
		t.Fatal(err)
	}
	waiting, _, err := activity.NewRunActivityService(store, store).TransitionRun(ctx, scope, run.ID, activity.RunTransitionRequest{
		ExpectedRevision: run.Revision, LeaseOwner: "worker", Status: models.AgentRunStatusWaitingForEvent, EventType: "run.waiting", Summary: "Waiting",
		Actor:         models.ActivityActor{Type: "worker", ID: "worker"},
		WakeCondition: &models.WakeCondition{Type: ConnectAppWakeType, Reference: request.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	return ctx, store, e, waiting, request, connection
}

func TestServiceCardResolvesWithTheSavedAccountAndAsksForAVerify(t *testing.T) {
	ctx, store, e, run, request, connection := waitingServiceCardFixture(t)
	agent := agentOwner("agent")
	evidence := ServiceAccountEvidence{AccountID: "account-1", AccountRevision: 1}
	if _, err := e.ResolveConnectAppRequest(ctx, run.Scope, agent, request.ID, 1, InteractionResolver{UserID: "7"}, false); !errors.Is(err, models.ErrInvalidSkillSetup) {
		t.Fatalf("resolved without the account: %v", err)
	}
	if resolved, err := e.ReconcileConnectAppRequests(ctx, run.Scope); err != nil || len(resolved) != 0 {
		t.Fatalf("reconciliation resolved a service card: %#v %v", resolved, err)
	}
	if _, err := e.ResolveServiceConnectionRequest(ctx, run.Scope, agent, request.ID, 1, InteractionResolver{UserID: "8", CanManage: true}, evidence); !errors.Is(err, ErrInteractionNotAuthorized) {
		t.Fatalf("a manager saved another person's card: %v", err)
	}
	if _, err := e.ResolveServiceConnectionRequest(ctx, run.Scope, agent, request.ID, 1, InteractionResolver{UserID: "7"}, ServiceAccountEvidence{AccountID: "account-1"}); err == nil {
		t.Fatal("resolved with no account revision")
	}
	result, err := e.ResolveServiceConnectionRequest(ctx, run.Scope, agent, request.ID, 1, InteractionResolver{UserID: "7"}, evidence)
	if err != nil || !result.Continued {
		t.Fatalf("resolution = %#v, %v", result, err)
	}
	settled := result.Request
	if settled.Status != "resolved" || settled.ResolvedBindingID != "account-1" || settled.ResolvedBindingRevision != 1 || settled.ResolvedBy != "7" || settled.Revision != 2 {
		t.Fatalf("request = %#v", settled)
	}
	resumed, err := store.GetAgentRun(ctx, run.Scope, run.ID)
	if err != nil || resumed.Status != models.AgentRunStatusQueued || len(resumed.PendingInterventions) != 1 ||
		!strings.Contains(resumed.PendingInterventions[0].Instruction, "Run verify_connection with connection acme-orders") {
		t.Fatalf("run = %#v, %v", resumed, err)
	}
	current, err := e.GetServiceConnection(ctx, run.Scope, agent, connection.ID)
	if err != nil || current.Status != ServiceConnectionUnverified || current.Revision != 2 || current.LastCheck == nil {
		t.Fatalf("connection = %+v, %v", current, err)
	}
	// The host retrying with the same account changes nothing more; another
	// account is a conflict.
	if again, err := e.ResolveServiceConnectionRequest(ctx, run.Scope, agent, request.ID, 1, InteractionResolver{UserID: "7"}, evidence); err != nil || again.Request.Revision != 2 {
		t.Fatalf("retry = %#v, %v", again, err)
	}
	if latest, _ := store.GetAgentRun(ctx, run.Scope, run.ID); len(latest.PendingInterventions) != 1 {
		t.Fatalf("woken twice: %#v", latest.PendingInterventions)
	}
	if _, err := e.ResolveServiceConnectionRequest(ctx, run.Scope, agent, request.ID, 1, InteractionResolver{UserID: "7"}, ServiceAccountEvidence{AccountID: "account-2", AccountRevision: 1}); !errors.Is(err, models.ErrSkillSetupConflict) {
		t.Fatalf("another account: %v", err)
	}
	listed, err := e.ListServiceConnections(ctx, run.Scope, agent)
	if err != nil || len(listed) != 1 || listed[0].ID != connection.ID {
		t.Fatalf("list = %v, %v", listed, err)
	}
}

func TestServiceCardIsDismissedLikeAnyConnectCard(t *testing.T) {
	ctx, store, e, run, request, _ := waitingServiceCardFixture(t)
	result, err := e.ResolveConnectAppRequest(ctx, run.Scope, agentOwner("agent"), request.ID, 1, InteractionResolver{UserID: "7"}, true)
	if err != nil || result.Request.Status != "dismissed" {
		t.Fatalf("dismissal = %#v, %v", result, err)
	}
	resumed, _ := store.GetAgentRun(ctx, run.Scope, run.ID)
	if len(resumed.PendingInterventions) != 1 || !strings.Contains(resumed.PendingInterventions[0].Instruction, "chose not to connect Acme Orders API") {
		t.Fatalf("run = %#v", resumed)
	}
}

func TestServiceCardOfAnUnverifiedKindIsReadyOnSave(t *testing.T) {
	for _, signIn := range []string{models.ServiceSignInWebsiteLogin, models.ServiceSignInPaymentCard} {
		ctx, store, e, run, request, connection := waitingServiceCardFixtureFor(t, func(c *ServiceConnection) {
			c.SignIn, c.Fields, c.Verify, c.LastCheck, c.Status = signIn, models.ServiceSignInFixedFields(signIn), "", nil, ServiceConnectionUnverified
			if signIn == models.ServiceSignInWebsiteLogin {
				c.Website = "https://shop.example.com"
			}
		})
		agent := agentOwner("agent")
		if _, err := e.ResolveServiceConnectionRequest(ctx, run.Scope, agent, request.ID, 1, InteractionResolver{UserID: "7"}, ServiceAccountEvidence{AccountID: "account-1", AccountRevision: 1}); err != nil {
			t.Fatalf("%s: %v", signIn, err)
		}
		current, err := e.GetServiceConnection(ctx, run.Scope, agent, connection.ID)
		if err != nil || current.Status != ServiceConnectionReady {
			t.Fatalf("%s connection = %+v, %v", signIn, current, err)
		}
		resumed, _ := store.GetAgentRun(ctx, run.Scope, run.ID)
		if len(resumed.PendingInterventions) != 1 || strings.Contains(resumed.PendingInterventions[0].Instruction, "verify_connection") {
			t.Fatalf("%s run = %#v", signIn, resumed.PendingInterventions)
		}
	}
}
