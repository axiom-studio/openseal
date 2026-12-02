package modelstep_test

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/kerneltest"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep/modelsteptest"
	"github.com/axiom-studio/openseal/pkg/workspace"
)

// connectionsFixture is a dispatcher whose store holds agent_1's acme-orders
// connection, for calls of person 7's run of agent_1.
func connectionsFixture(t *testing.T, replies ...func(context.Context, models.HostToolRequest) (models.HostToolResult, error)) (*modelsteptest.FakeHostToolHost, *modelstep.HostToolDispatcher, models.ServiceConnectionStore, *models.ServiceConnection) {
	t.Helper()
	store := kerneltest.NewStore(t)
	now := time.Now().UTC()
	connection := &models.ServiceConnection{Scope: models.Scope{Kind: "tenant", ID: "42"}, Owner: models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "agent_1"},
		ID: models.NewServiceConnectionID(), Name: "acme-orders", Title: "Acme Orders API", Kind: models.ServiceKindAPI, SignIn: models.ServiceSignInSecrets,
		Fields: []models.ServiceConnectionField{{Name: "api_key", Label: "API key", Secret: true}, {Name: "account", Label: "Account"}},
		Verify: "curl -fsS https://api.acme.test/me", Status: models.ServiceConnectionUnverified, Revision: 1, CreatedAt: now, UpdatedAt: now}
	if err := store.SaveServiceConnection(context.Background(), connection, 0); err != nil {
		t.Fatal(err)
	}
	host := &modelsteptest.FakeHostToolHost{Replies: replies}
	return host, modelstep.NewHostToolDispatcher(host, nil, store, nil), store, connection
}

func connectionsCall(t *testing.T, operation string, arguments map[string]interface{}) modelstep.HostToolCall {
	call := modelsteptest.HostToolCallFixture(t, operation, arguments)
	call.Run.Owner, call.Run.ActingUser = models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "agent_1"}, "7"
	return call
}

func TestRunCommandMountsTheNamedConnections(t *testing.T) {
	host, dispatcher, _, connection := connectionsFixture(t, modelsteptest.HostReplyJSON(map[string]interface{}{"exitStatus": 0, "stdout": "[]"}, false))
	outcome, ok := dispatcher.Run(context.Background(), connectionsCall(t, workspace.OperationRunCommand,
		map[string]interface{}{"command": "python3 orders.py", "connections": []interface{}{"acme-orders"}}))
	if !ok || outcome.State != models.ToolEntryCompleted {
		t.Fatalf("outcome = %#v", outcome)
	}
	request := host.Requests[0]
	want := []models.HostToolConnection{{ID: connection.ID, Name: "acme-orders", Fields: []string{"api_key", "account"}}}
	if !reflect.DeepEqual(request.Connections, want) || request.ActingUser != "7" {
		t.Fatalf("connections = %#v, acting user %q", request.Connections, request.ActingUser)
	}
	if _, kept := request.Arguments["connections"]; kept || request.Arguments["command"] != "python3 orders.py" {
		t.Fatalf("arguments = %#v", request.Arguments)
	}
	if request.Validate() != nil {
		t.Fatalf("request invalid: %v", request.Validate())
	}
}

func TestRunCommandRefusesAnUnknownConnection(t *testing.T) {
	host, dispatcher, _, _ := connectionsFixture(t)
	outcome, ok := dispatcher.Run(context.Background(), connectionsCall(t, workspace.OperationRunCommand,
		map[string]interface{}{"command": "true", "connections": []interface{}{"acme-orders", "billing"}}))
	if !ok || outcome.State != models.ToolEntryError || !strings.Contains(hostToolErrorText(t, outcome.Result), "no service connection named billing") {
		t.Fatalf("outcome = %#v", outcome)
	}
	if len(host.Requests) != 0 {
		t.Fatalf("the host was called: %#v", host.Requests)
	}
	// A delegated run of another Agent has none of that Agent's connections.
	call := connectionsCall(t, workspace.OperationRunCommand, map[string]interface{}{"command": "true", "connections": []interface{}{"acme-orders"}})
	call.Run.Owner = models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "agent_2"}
	if outcome, _ := dispatcher.Run(context.Background(), call); outcome.State != models.ToolEntryError || len(host.Requests) != 0 {
		t.Fatalf("delegated run mounted a connection: %#v", outcome)
	}
	// A host with no connection store mounts nothing.
	none := modelstep.NewHostToolDispatcher(host, nil, nil, nil)
	if outcome, _ := none.Run(context.Background(), connectionsCall(t, workspace.OperationRunCommand, map[string]interface{}{"command": "true", "connections": []interface{}{"acme-orders"}})); outcome.State != models.ToolEntryError || len(host.Requests) != 0 {
		t.Fatalf("no store: %#v", outcome)
	}
}

func TestEveryHostToolCarriesTheActingUser(t *testing.T) {
	host, dispatcher, _, _ := connectionsFixture(t, modelsteptest.HostReplyJSON(map[string]interface{}{"content": "x"}, false))
	if _, ok := dispatcher.Run(context.Background(), connectionsCall(t, workspace.OperationReadFile, map[string]interface{}{"path": "a.txt"})); !ok {
		t.Fatal("not run")
	}
	if host.Requests[0].ActingUser != "7" || host.Requests[0].Connections != nil {
		t.Fatalf("request = %#v", host.Requests[0])
	}
}

func TestVerifyConnectionRunsTheStoredCommandAndRecordsTheOutcome(t *testing.T) {
	long := strings.Repeat("e", 3000)
	host, dispatcher, store, connection := connectionsFixture(t,
		modelsteptest.HostReplyJSON(map[string]interface{}{"exitStatus": 0, "stdout": "{\"id\":1}"}, false),
		modelsteptest.HostReplyJSON(map[string]interface{}{"exitStatus": 22, "stdout": "", "stderr": long}, false))
	verify := func() modelstep.HostToolOutcome {
		call := connectionsCall(t, models.HostToolOperationVerifyConnection, map[string]interface{}{"connection": "acme-orders"})
		call.Spec, _ = modelstep.LookupHostTool(modelstep.HostToolSpecs(workspace.ChatAuthority("conv_1")), "verify_connection")
		outcome, ok := dispatcher.Run(context.Background(), call)
		if !ok {
			t.Fatal("not run")
		}
		return outcome
	}
	if outcome := verify(); outcome.State != models.ToolEntryCompleted {
		t.Fatalf("outcome = %#v", outcome)
	}
	request := host.Requests[0]
	if request.Operation != models.HostToolOperationVerifyConnection || !reflect.DeepEqual(request.Arguments, map[string]interface{}{"command": connection.Verify}) ||
		len(request.Connections) != 1 || request.Connections[0].ID != connection.ID || request.CommandRef != "" || request.Validate() != nil {
		t.Fatalf("request = %#v", request)
	}
	ready, err := store.GetServiceConnection(context.Background(), connection.Scope, connection.Owner, connection.ID)
	if err != nil || ready.Status != models.ServiceConnectionReady || ready.LastCheck == nil || ready.LastCheck.ExitCode != 0 || ready.LastCheck.Output != "{\"id\":1}" || ready.LastCheck.RunID != "run_1" {
		t.Fatalf("after exit 0 = %+v, %v", ready, err)
	}
	verify()
	failing, err := store.GetServiceConnection(context.Background(), connection.Scope, connection.Owner, connection.ID)
	if err != nil || failing.Status != models.ServiceConnectionFailing || failing.LastCheck.ExitCode != 22 || len(failing.LastCheck.Output) != models.MaximumServiceConnectionCheckOut {
		t.Fatalf("after exit 22 = %+v, %v", failing, err)
	}
}

func TestVerifyConnectionIsAChatHostTool(t *testing.T) {
	spec, ok := modelstep.LookupHostTool(modelstep.HostToolSpecs(workspace.ChatAuthority("conv_1")), "verify_connection")
	if !ok || spec.Operation != models.HostToolOperationVerifyConnection || spec.Concurrent {
		t.Fatalf("spec = %#v, %v", spec, ok)
	}
	command, _ := modelstep.LookupHostTool(modelstep.HostToolSpecs(workspace.ChatAuthority("conv_1")), workspace.OperationRunCommand)
	if properties := command.InputSchema["properties"].(map[string]interface{}); properties["connections"] == nil {
		t.Fatalf("run_command has no connections argument: %#v", properties)
	}
}

func TestLiveBrowserConnectionsNeverReachTheSandbox(t *testing.T) {
	host, dispatcher, store, _ := connectionsFixture(t)
	now := time.Now().UTC()
	for _, signIn := range []string{models.ServiceSignInWebsiteLogin, models.ServiceSignInPaymentCard} {
		connection := &models.ServiceConnection{Scope: models.Scope{Kind: "tenant", ID: "42"}, Owner: models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "agent_1"},
			ID: models.NewServiceConnectionID(), Name: signIn, Title: signIn, Kind: models.ServiceKindOther, SignIn: signIn,
			Fields: models.ServiceSignInFixedFields(signIn), Status: models.ServiceConnectionReady, Revision: 1, CreatedAt: now, UpdatedAt: now}
		if signIn == models.ServiceSignInWebsiteLogin {
			connection.Website = "https://shop.example.com"
		}
		if err := store.SaveServiceConnection(context.Background(), connection, 0); err != nil {
			t.Fatal(err)
		}
		command := connectionsCall(t, workspace.OperationRunCommand, map[string]interface{}{"command": "true", "connections": []interface{}{"acme-orders", signIn}})
		verify := connectionsCall(t, models.HostToolOperationVerifyConnection, map[string]interface{}{"connection": signIn})
		verify.Spec, _ = modelstep.LookupHostTool(modelstep.HostToolSpecs(workspace.ChatAuthority("conv_1")), "verify_connection")
		for _, call := range []modelstep.HostToolCall{command, verify} {
			if outcome, _ := dispatcher.Run(context.Background(), call); outcome.State != models.ToolEntryError {
				t.Fatalf("%s %s = %#v", signIn, call.Spec.Operation, outcome)
			}
		}
	}
	if len(host.Requests) != 0 {
		t.Fatalf("the host was called: %#v", host.Requests)
	}
}
