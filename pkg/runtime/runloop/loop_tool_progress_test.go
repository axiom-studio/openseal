package runloop

import (
	"context"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
	"github.com/axiom-studio/openseal/pkg/runtime/control"
	"github.com/axiom-studio/openseal/pkg/workspace"
)

// trailLines collects the progress a step's calls report, by origin.
type trailLines struct {
	mu    sync.Mutex
	lines map[string][]string
}

func (l *trailLines) observe(ctx context.Context) context.Context {
	l.lines = map[string][]string{}
	return models.WithTurnProgress(ctx, func(progressCtx context.Context, summary string) error {
		l.mu.Lock()
		defer l.mu.Unlock()
		origin := models.TurnProgressOrigin(progressCtx)
		l.lines[origin] = append(l.lines[origin], summary)
		return nil
	})
}

func TestKernelToolCallsReportTheirSteps(t *testing.T) {
	f := newToolExecFixture(t, agentrun.ControlAuthority{CanReact: true, CanReportProgress: true})
	f.host.failOp = workspace.OperationRunCommand
	badArguments := toolCall("call-bad", "workspace_read_file", `{}`)
	badArguments.ArgumentsError = "unexpected end of JSON input"
	step := f.step("step-1", models.AgentTurnStatusRunning,
		toolCall("call-save", "workspace_write_file", `{"path":"out/report.html","content":"<p>secret-token</p>"}`),
		toolCall("call-run", "workspace_run_command", `{"command":"API_KEY=abc curl https://example.com"}`),
		toolCall("call-react", "react", `{"goal":"x"}`),
		toolCall("call-note", "turn_report_progress", `{"goal":"x"}`),
		toolCall("call-fork", "start_subagents", `{"goal":"x"}`),
		badArguments,
	)
	var trail trailLines
	if _, err := f.binding.Tools.ExecuteStepTools(trail.observe(f.ctx), f.input(step)); err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{
		"tool:" + step.entries[0].ID:                  {"Saving report.html…", "Saving report.html"},
		models.HostToolCommandRef(step.entries[1].ID): {"Running a command in the secure VM…", "Running a command in the secure VM (failed)"},
		"tool:" + step.entries[2].ID:                  {"Reacting to your message…", "Reacting to your message"},
	}
	// turn_report_progress posts its own note, the unoffered start_subagents
	// and the call with unusable arguments never ran: none has a line.
	if !reflect.DeepEqual(trail.lines, want) {
		t.Fatalf("trail = %#v\nwant %#v", trail.lines, want)
	}
}

// parkingAskUser waits for the person's answer, as ask_user does.
type parkingAskUser struct{ loopFakeControlHandler }

func (h *parkingAskUser) Run(ctx context.Context, x *control.Executor, cc agentrun.ControlContext) (control.Result, error) {
	now := x.Now()
	moved, err := x.Sessions.TransitionToolEntry(ctx, models.ToolEntryTransitionRequest{
		Scope: cc.Run.Scope, EntryID: cc.Entry.ID, RunID: cc.Run.ID, Lease: models.AgentRunLeaseGuard{WorkerID: cc.WorkerID, Now: now},
		From: cc.Entry.State, ExpectedRevision: cc.Entry.Revision, To: models.ToolEntryAwaitingEvent,
		Wait: &models.ToolEntryWait{EventWaitID: cc.Entry.ID, Reason: "question"}, Now: now,
	})
	if err != nil {
		return control.Result{}, err
	}
	return control.Result{Kind: control.Parked, Entry: moved.Entry, Park: &agentrun.LoopPark{
		Status: models.AgentRunStatusWaitingForEvent, Wake: &models.WakeCondition{Type: "user_message", Reference: cc.Entry.ID},
		Summary: "Waiting for an answer",
	}}, nil
}

func TestWaitingSettleCallReportsItsStepUnderway(t *testing.T) {
	f := newToolExecFixture(t, agentrun.ControlAuthority{CanAskUser: true}, control.NewTool(models.ControlToolAskUser, &parkingAskUser{}))
	step := f.step("step-1", models.AgentTurnStatusRunning, toolCall("call-ask", "ask_user", `{"goal":"which page?"}`))
	if out, err := f.binding.Tools.ExecuteStepTools(f.ctx, f.input(step)); err != nil || !out.SettlePending {
		t.Fatalf("inline = %#v, %v", out, err)
	}
	finished := *step.turn
	finished.Status = models.AgentTurnStatusCompleted
	in := f.input(step)
	in.Step = &finished
	in.Run.LastAppliedTurn = finished.Sequence
	var trail trailLines
	out, err := f.binding.Tools.SettleStep(trail.observe(f.ctx), in)
	if err != nil || out.Park == nil {
		t.Fatalf("settle = %#v, %v", out, err)
	}
	want := map[string][]string{"tool:" + step.entries[0].ID: {"Asking you a question…"}}
	if !reflect.DeepEqual(trail.lines, want) {
		t.Fatalf("trail = %#v, want %#v", trail.lines, want)
	}
}

func TestOperationStepNeverShowsCommandsOrContent(t *testing.T) {
	arguments := map[string]interface{}{"path": "private/notes.md", "content": "token-123", "command": "echo token-123", "query": "token-123", "destination": "token-123"}
	for _, operation := range workspace.Operations(workspace.ChatAuthority("chat-1")) {
		step := operation.Step(arguments)
		if step == "" || strings.Contains(step, "token-123") || strings.Contains(step, "private/") {
			t.Fatalf("%s step = %q", operation.Name, step)
		}
	}
}

// TestSettlePhaseProgressIsRecorded: the settle phase runs after its step
// finished, and what it reports still lands as the step's progress.
func TestSettlePhaseProgressIsRecorded(t *testing.T) {
	eachLoopStore(t, "settle_progress", func(t *testing.T, store models.KernelStore) {
		finalCall := resumeCall("c1", string(models.ControlToolRequestDecision), `{"answer":"all done"}`)
		h := newResumeHarness(t, store, nil, resumeLease, resumeAct("", finalCall))
		h.tools.onSettle = func(ctx context.Context) error {
			return models.ReportTurnProgress(models.WithTurnProgressOrigin(ctx, "tool:settle"), "Asking you a question…")
		}
		h.expectCompleted(h.drive(resumeWorkerA), "all done")
		events, err := store.ListActivity(context.Background(), models.ActivityFilter{Scope: h.scope, RunID: h.runID, EventTypes: []string{"turn.progress"}})
		if err != nil {
			t.Fatal(err)
		}
		rows := h.rows()
		if len(events) != 1 || events[0].Summary != "Asking you a question…" || events[0].TurnID != rows[0].ID || events[0].Payload["originRef"] != "tool:settle" {
			t.Fatalf("progress = %#v", events)
		}
	})
}
