package modelstep

import (
	"context"
	"strings"

	"github.com/axiom-studio/openseal/pkg/capability"
	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/workspace"
)

// ChatWorkspaces decides the chat whose files a Run works in. The kernel calls
// PrepareChatWorkspace once per claim, before the claim's first step.
type ChatWorkspaces interface {
	// PrepareChatWorkspace returns the conversation whose files run works in:
	// its own conversationId, or for a child Run (fork, task, delegation) its
	// root Run's chat. It returns "" when the Run works in no chat, or when this
	// host keeps no chat files. It may make the triggering message's
	// attachments available as uploads/ (idempotent). A non-nil error fails
	// nothing: the claim runs without host tools and logs it.
	PrepareChatWorkspace(ctx context.Context, run *models.AgentRun) (conversationID string, err error)
}

// PrepareChatWorkspace resolves a claim's chat Workspace. A nil resolver, a
// Run with no chat, or a resolver error gives nil (no host tools); the error is
// returned for the caller to log and never fails the claim.
func PrepareChatWorkspace(ctx context.Context, resolver ChatWorkspaces, run *models.AgentRun) (*workspace.Authority, error) {
	if resolver == nil || run == nil {
		return nil, nil
	}
	conversationID, err := resolver.PrepareChatWorkspace(ctx, run)
	if err != nil {
		return nil, err
	}
	authority := workspace.ChatAuthority(conversationID)
	if authority.Validate() != nil {
		return nil, nil
	}
	return authority, nil
}

// HostToolSpec is one host tool the kernel offers and dispatches to the step host.
type HostToolSpec struct {
	Operation   string                 // canonical op, e.g. workspace.OperationReadFile
	ToolName    string                 // provider-safe name: Operation with "." replaced by "_"
	Description string                 // workspace.Operation.Description verbatim
	InputSchema map[string]interface{} // workspace.Operation.InputSchema verbatim
	SideEffect  capability.SideEffect  // SideEffectRead or SideEffectWrite
	Concurrent  bool                   // true for the four reads
	// Step names one call in the person's activity trail, from its
	// arguments, while it runs and once it ended.
	Step func(arguments map[string]interface{}) string
}

// hostToolReads are the host tools that only read; they run concurrently.
var hostToolReads = map[string]bool{
	workspace.OperationListDirectory: true,
	workspace.OperationReadFile:      true,
	workspace.OperationSearchFiles:   true,
	workspace.OperationListChats:     true,
}

// HostToolSpecs are the host tools of a chat Workspace in workspace.Operations
// order, without batch_read, then verify_connection. nil or invalid authority
// gives nil.
func HostToolSpecs(authority *workspace.Authority) []HostToolSpec {
	operations := workspace.Operations(authority)
	if len(operations) == 0 {
		return nil
	}
	specs := make([]HostToolSpec, 0, len(operations))
	for _, operation := range operations {
		if operation.Name == workspace.OperationBatchRead {
			continue
		}
		spec := HostToolSpec{
			Operation:   operation.Name,
			ToolName:    HostToolName(operation.Name),
			Description: operation.Description,
			InputSchema: operation.InputSchema,
			SideEffect:  capability.SideEffectWrite,
			Step:        operation.Step,
		}
		if hostToolReads[operation.Name] {
			spec.SideEffect = capability.SideEffectRead
			spec.Concurrent = true
		}
		specs = append(specs, spec)
	}
	return append(specs, verifyConnectionSpec())
}

// verifyConnectionSpec is verify_connection: the host runs the connection's
// stored verify command in the chat's VM with the connection mounted, like
// run_command, and the kernel records the outcome as its status.
func verifyConnectionSpec() HostToolSpec {
	return HostToolSpec{
		Operation:   models.HostToolOperationVerifyConnection,
		ToolName:    HostToolName(models.HostToolOperationVerifyConnection),
		Description: "Check one of your service connections: run its saved verify command in this chat's sandbox with the connection mounted. Exit status 0 marks it ready, anything else failing; the result has the exit status and the command's output. Run it after the person saves the connection and after update_connection, before relying on it. If it fails, fix a wrong address, header or path with update_connection; if the service refused the values themselves, call request_connection again with the same name so the person enters them again. Website logins and payment cards are not checked here.",
		InputSchema: map[string]interface{}{"type": "object", "additionalProperties": false, "required": []interface{}{"connection"}, "properties": map[string]interface{}{
			"connection": map[string]interface{}{"type": "string", "pattern": `^[a-z][a-z0-9-]{0,39}$`, "description": "The connection's name."},
		}},
		SideEffect: capability.SideEffectWrite,
		// The connection's own name is only on its record, which the host
		// reads while the call runs; the argument is the model's.
		Step: func(map[string]interface{}) string { return "Checking a connection" },
	}
}

// LookupHostTool finds a spec by provider tool name or canonical op.
func LookupHostTool(specs []HostToolSpec, name string) (HostToolSpec, bool) {
	name = strings.TrimSpace(name)
	if name == "" {
		return HostToolSpec{}, false
	}
	for _, spec := range specs {
		if spec.ToolName == name || spec.Operation == name {
			return spec, true
		}
	}
	return HostToolSpec{}, false
}

// HostToolName is the model-facing tool name of a host operation.
func HostToolName(operation string) string {
	return strings.ReplaceAll(operation, ".", "_")
}
