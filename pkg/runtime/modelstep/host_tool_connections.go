package modelstep

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/workspace"
)

// Service connections on host tools: run_command mounts the connections its
// connections argument names, verify_connection runs one connection's
// verify command with it mounted and records the outcome on it.

// hostToolConnections are the service connections one host tool call
// mounts. verify is the connection verify_connection checks.
type hostToolConnections struct {
	mounted []models.HostToolConnection
	verify  *models.ServiceConnection
}

// connectionsOf resolves the connections call names against the run's
// umbrella. A name the umbrella has no connection for refuses the call with
// a message for the model, as does one only the live browser uses; nothing
// reaches the host.
func (d *HostToolDispatcher) connectionsOf(ctx context.Context, call HostToolCall) (hostToolConnections, string, error) {
	var names []string
	switch call.Spec.Operation {
	case workspace.OperationRunCommand:
		names = connectionNames(call.Arguments[workspace.ConnectionsArgument])
	case models.HostToolOperationVerifyConnection:
		name, _ := call.Arguments["connection"].(string)
		names = []string{name}
	}
	if len(names) == 0 {
		return hostToolConnections{}, "", nil
	}
	owner, ok := connectionOwner(call.Run)
	if !ok || d.connections == nil {
		return hostToolConnections{}, "This run has no service connections to mount.", nil
	}
	known, err := d.connections.ListServiceConnections(ctx, call.Run.Scope, owner)
	if err != nil {
		return hostToolConnections{}, "", err
	}
	byName := make(map[string]*models.ServiceConnection, len(known))
	for _, connection := range known {
		if connection != nil {
			byName[connection.Name] = connection
		}
	}
	var result hostToolConnections
	var unknown []string
	for _, name := range names {
		connection := byName[name]
		if connection == nil {
			unknown = append(unknown, name)
			continue
		}
		if !connection.Mountable() {
			return hostToolConnections{}, fmt.Sprintf("%s is a %s connection: only the live browser uses it, never a command in the sandbox.", name, connection.SignIn), nil
		}
		result.mounted = append(result.mounted, models.HostToolConnection{ID: connection.ID, Name: connection.Name, Fields: connection.FieldNames()})
		result.verify = connection
	}
	if len(unknown) > 0 {
		return hostToolConnections{}, fmt.Sprintf("There is no service connection named %s. Use a name from the run context, or define it with request_connection.", strings.Join(unknown, ", ")), nil
	}
	if call.Spec.Operation != models.HostToolOperationVerifyConnection {
		result.verify = nil
	}
	return result, "", nil
}

// connectionNames are the names of run_command's connections argument.
func connectionNames(value interface{}) []string {
	items, _ := value.([]interface{})
	names := make([]string, 0, len(items))
	for _, item := range items {
		if name, ok := item.(string); ok {
			names = append(names, name)
		}
	}
	return names
}

// connectionOwner is the Agent or Team whose connections the run uses: its
// umbrella. An Agent run of another Agent (delegated work) uses none.
func connectionOwner(run *models.AgentRun) (models.ObjectiveOwner, bool) {
	if run == nil || !models.RunSkillActor(run).Valid() {
		return models.ObjectiveOwner{}, false
	}
	return run.Owner, true
}

// recordVerifyOutcome saves a verify_connection result on the connection:
// its last check, and ready when the command exited 0, else failing.
func (d *HostToolDispatcher) recordVerifyOutcome(ctx context.Context, run *models.AgentRun, verified *models.ServiceConnection, result models.HostToolResult, object map[string]interface{}) error {
	exitCode := -1
	if status, ok := object["exitStatus"].(float64); ok {
		exitCode = int(status)
	}
	status := models.ServiceConnectionFailing
	if exitCode == 0 && !result.IsError {
		status = models.ServiceConnectionReady
	}
	check := &models.ServiceConnectionCheck{At: time.Now().UTC(), RunID: run.ID, ExitCode: exitCode, Output: verifyOutput(result, object)}
	for attempt := 0; ; attempt++ {
		current, err := d.connections.GetServiceConnection(ctx, run.Scope, verified.Owner, verified.ID)
		if err != nil {
			return err
		}
		// A definition changed while the command ran was not what it checked.
		if current.Revision != verified.Revision && (current.Verify != verified.Verify || !models.SameServiceConnectionFields(current.Fields, verified.Fields)) {
			return nil
		}
		next := models.CloneServiceConnection(current)
		next.Status, next.LastCheck, next.Revision, next.UpdatedAt = status, check, current.Revision+1, check.At
		err = d.connections.SaveServiceConnection(ctx, next, current.Revision)
		if !errors.Is(err, models.ErrServiceConnectionConflict) || attempt == 2 {
			return err
		}
	}
}

// verifyOutput is what the last check keeps of the command's output: stdout
// and stderr as the host returned them (already masked), at most 2 KB.
func verifyOutput(result models.HostToolResult, object map[string]interface{}) string {
	var parts []string
	for _, key := range []string{"stdout", "stderr", "error"} {
		if text, _ := object[key].(string); strings.TrimSpace(text) != "" {
			parts = append(parts, strings.TrimSpace(text))
		}
	}
	if len(parts) == 0 {
		for _, part := range result.Content {
			if part.Type == models.ContentPartText && strings.TrimSpace(part.Text) != "" {
				parts = append(parts, strings.TrimSpace(part.Text))
			}
		}
	}
	return models.TruncateUTF8(strings.Join(parts, "\n"), models.MaximumServiceConnectionCheckOut)
}
