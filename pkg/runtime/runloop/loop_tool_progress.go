package runloop

import (
	"context"
	"strings"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/control"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep"
	"github.com/axiom-studio/openseal/pkg/workspace"
)

// The activity trail of the kernel's own tool calls (host, control and
// capability tools). They leave no action_calls row, so without these lines a
// Run that only used them shows the person nothing. Each call reports its
// step as turn.progress: the step with "…" while it runs or waits, then the
// same step when it ended, with " (failed)" when it failed. Both lines carry
// the call's origin reference so the trail settles one into the other.
// Governed calls are shown by their action_calls rows; a call refused before
// it ran (arguments, offer, guard) has no line.

const toolStepFailedSuffix = " (failed)"

// toolStep is the trail step of call i, "" when it has none.
func (r *stepToolRun) toolStep(i int) string {
	tool, name := r.tools[i], r.entry(i).Tool.Name
	var step string
	switch tool.Route {
	case loopRouteHost:
		if tool.Host.Step != nil {
			step = tool.Host.Step(tool.Subject.Arguments)
		}
	case loopRouteControl:
		named, shown := control.ToolStep(tool.Control)
		if !shown {
			return ""
		}
		step = named
	case loopRouteCapability:
		step = modelstep.CapabilityToolStep(name)
	default:
		return ""
	}
	if step = strings.TrimSpace(step); step != "" {
		return step
	}
	return "Using " + strings.ReplaceAll(name, "_", " ")
}

// toolStepOrigin ties both lines of call i together; a command's is the
// reference of the calls it makes from the VM, so they fold under it.
func (r *stepToolRun) toolStepOrigin(i int) string {
	entry := r.entry(i)
	if r.tools[i].Route == loopRouteHost && r.tools[i].Host.Operation == workspace.OperationRunCommand {
		return models.HostToolCommandRef(entry.ID)
	}
	return "tool:" + entry.ID
}

// reportToolStep reports the trail line of call i moving from prev to next:
// the underway line when it starts running or waiting, the ended line when
// it ends. A call that ends straight from pending reports both, so the trail
// pairs them like any other step.
func (r *stepToolRun) reportToolStep(ctx context.Context, i int, prev, next *models.SessionEntry) error {
	if prev == nil || next == nil || prev.State == next.State {
		return nil
	}
	step := r.toolStep(i)
	if step == "" {
		return nil
	}
	stepCtx := models.WithTurnProgressOrigin(ctx, r.toolStepOrigin(i))
	started := prev.State != models.ToolEntryPending
	if !next.State.Terminal() {
		if started || next.State == models.ToolEntryPending {
			return nil
		}
		return models.ReportTurnProgress(stepCtx, step+"…")
	}
	result := next.Tool.Result
	if !started && result != nil && result.Status == models.ToolResultRefused {
		return nil
	}
	if !started {
		if err := models.ReportTurnProgress(stepCtx, step+"…"); err != nil {
			return err
		}
	}
	if next.State != models.ToolEntryCompleted || result == nil || result.IsError {
		step += toolStepFailedSuffix
	}
	return models.ReportTurnProgress(stepCtx, step)
}
