package runloop

import (
	"context"

	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
	"github.com/axiom-studio/openseal/pkg/runtime/conversation"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep"
)

// runFailureCodeHeld is a Run whose actions stayed held: the provisional
// call turn it answers was never confirmed.
const runFailureCodeHeld = "actions_held"

// awaitHold waits for the binding's ActionHold before the Run acts (a tool
// call or its final reply). The Run's model steps never wait. A canceled
// context passes through as lease loss; any other end of the wait fails the
// Run without an explanation, which would itself be an action.
func awaitHold(ctx context.Context, binding *agentrun.TurnRunnerBinding) error {
	if binding == nil || binding.Hold == nil {
		return nil
	}
	err := binding.Hold.Await(ctx)
	if err == nil || ctx.Err() != nil || isLeaseLoss(err) {
		return err
	}
	return &modelstep.LoopFailureError{Failure: agentrun.LoopFailure{
		Kind: conversation.RunFailureKindExecution, Code: runFailureCodeHeld,
		Message: "The agent's actions waited for a call turn that was never confirmed: " + err.Error(),
	}}
}
