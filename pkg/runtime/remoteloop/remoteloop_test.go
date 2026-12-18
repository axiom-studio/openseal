package remoteloop

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/axiom-studio/openseal/pkg/capability"
	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep/modelsteptest"
)

var testScope = models.Scope{Kind: "tenant", ID: "7"}

func testFrame() *Frame {
	now := time.Unix(1700000000, 0).UTC()
	session := &models.AgentSession{ID: "session-1", Scope: testScope, Kind: models.AgentSessionKindConversation, AgentID: "agent-1", RootSessionID: "session-1", NextSequence: 2}
	user := &models.SessionEntry{
		ID: models.SessionEntryID("session-1", "message:m1"), Scope: testScope, SessionID: "session-1", Sequence: 1, RunID: "run-1",
		Type: models.SessionEntryUser, Revision: 1, CreatedAt: now, UpdatedAt: now,
		User: &models.UserEntry{Origin: models.UserEntryChannelMessage, Author: models.SessionAuthor{Type: "user", ID: "u1"},
			Content: []models.ContentPart{{Type: models.ContentPartText, Text: "open the downloads folder"}}, MessageID: "m1"},
	}
	schema := map[string]interface{}{"type": "object", "properties": map[string]interface{}{"keys": map[string]interface{}{"type": "string"}}}
	return &Frame{
		RunID: "run-1", LeaseID: "lease-1", Scope: testScope, AgentID: "agent-1", FirstStep: 1,
		Request: models.ModelStepRequest{
			APIVersion: models.ModelStepAPIVersion, Purpose: models.ModelStepPurposeStep, Scope: testScope, AgentID: "agent-1",
			System: models.ModelStepSystem{Sections: []models.ModelStepSystemSection{{ID: "reflex_rules", Title: "Reflex", Text: "Act."}}},
			Tools:  []models.ModelStepTool{{Name: "computer_key", Description: "Press keys", InputSchema: schema, Group: models.ModelStepToolCore, Capability: "key"}},
		},
		Path:    Path{Session: session, Chain: []*models.AgentSession{session}, Entries: []*models.SessionEntry{user}},
		Actions: []ToolAction{{Tool: "computer_key", Action: capability.ModelAction{Name: "key", SkillID: "openseal.computer", Action: "key", InputSchema: schema}}},
	}
}

type memoryJournal struct{ steps map[string][]Step }

func (j *memoryJournal) Steps(_ context.Context, run string) ([]Step, error) {
	return append([]Step(nil), j.steps[run]...), nil
}

func (j *memoryJournal) Save(_ context.Context, run string, step Step) error {
	if j.steps == nil {
		j.steps = map[string][]Step{}
	}
	steps := j.steps[run]
	if step.Index < len(steps) {
		steps[step.Index] = step
	} else {
		steps = append(steps, step)
	}
	j.steps[run] = steps
	return nil
}

type memoryRecorder struct{ steps []Step }

func (r *memoryRecorder) Record(step Step) { r.steps = append(r.steps, step) }

type countingCalls struct{ ran []string }

func (c *countingCalls) Run(_ context.Context, _ string, action string, _ map[string]interface{}) (map[string]interface{}, error) {
	c.ran = append(c.ran, action)
	return map[string]interface{}{"ok": true}, nil
}

func keyCall(id string) models.ModelToolCall {
	return models.ModelToolCall{ID: id, Name: "computer_key", Arguments: json.RawMessage(`{"keys":"ctrl+l"}`)}
}

func TestDriverRunsCallsThenFinishesWithoutTheHost(t *testing.T) {
	steps := 0
	host := &modelsteptest.RecordingStepHost{Reply: func(req models.ModelStepRequest) models.ModelStepResult {
		steps++
		if steps == 1 {
			return modelsteptest.StepResult(req, "", keyCall("call-1"))
		}
		return modelsteptest.StepResult(req, "")
	}}
	calls, journal, recorder := &countingCalls{}, &memoryJournal{}, &memoryRecorder{}
	end, err := (&Driver{Host: host, Calls: calls, Journal: journal, Recorder: recorder}).Run(context.Background(), testFrame())
	if err != nil || end != EndFinished {
		t.Fatalf("end %q, err %v; want finished", end, err)
	}
	if len(calls.ran) != 1 || calls.ran[0] != "key" {
		t.Fatalf("ran %v, want one key", calls.ran)
	}
	if len(recorder.steps) != 2 || !recorder.steps[1].Final() || len(recorder.steps[0].Results) != 1 {
		t.Fatalf("recorded %+v", recorder.steps)
	}
	second := host.Requests[1]
	if got := len(second.Entries); got != 3 {
		t.Fatalf("second request renders %d entries, want the message, the call and its result", got)
	}
}

func TestDriverResumesFromTheJournalWithoutCallingTheModelAgain(t *testing.T) {
	host := &modelsteptest.RecordingStepHost{Reply: func(req models.ModelStepRequest) models.ModelStepResult {
		return modelsteptest.StepResult(req, "")
	}}
	journal := &memoryJournal{}
	first := Step{Index: 0, Assistant: modelsteptest.StepResult(models.ModelStepRequest{}, "", keyCall("call-1")).Assistant,
		Results: []CallResult{{ToolCallID: "call-1", Output: map[string]interface{}{"ok": true}}}}
	_ = journal.Save(context.Background(), "run-1", first)
	calls, recorder := &countingCalls{}, &memoryRecorder{}
	end, err := (&Driver{Host: host, Calls: calls, Journal: journal, Recorder: recorder}).Run(context.Background(), testFrame())
	if err != nil || end != EndFinished {
		t.Fatalf("end %q, err %v", end, err)
	}
	if len(host.Requests) != 1 || len(calls.ran) != 0 {
		t.Fatalf("model calls %d, computer calls %v; the journaled step must not run again", len(host.Requests), calls.ran)
	}
	if len(recorder.steps) != 2 || recorder.steps[0].Index != 0 {
		t.Fatalf("the journaled step is recorded again for the host: %+v", recorder.steps)
	}
}

func TestDriverHandsBackAJournaledStepWithoutItsResults(t *testing.T) {
	host := &modelsteptest.RecordingStepHost{Reply: func(req models.ModelStepRequest) models.ModelStepResult {
		t.Fatal("no model call after an interrupted step")
		return models.ModelStepResult{}
	}}
	journal := &memoryJournal{}
	_ = journal.Save(context.Background(), "run-1", Step{Index: 0, Assistant: modelsteptest.StepResult(models.ModelStepRequest{}, "", keyCall("call-1")).Assistant})
	recorder := &memoryRecorder{}
	end, err := (&Driver{Host: host, Calls: &countingCalls{}, Journal: journal, Recorder: recorder}).Run(context.Background(), testFrame())
	if err != nil || end != EndHandback || !recorder.steps[0].Handback {
		t.Fatalf("end %q, err %v, steps %+v; want the step handed back", end, err, recorder.steps)
	}
}

func TestDriverHandsBackACallOfAToolItMayNotRun(t *testing.T) {
	host := &modelsteptest.RecordingStepHost{Reply: func(req models.ModelStepRequest) models.ModelStepResult {
		return modelsteptest.StepResult(req, "", models.ModelToolCall{ID: "call-1", Name: "ask_user", Arguments: json.RawMessage(`{}`)})
	}}
	calls, recorder := &countingCalls{}, &memoryRecorder{}
	end, err := (&Driver{Host: host, Calls: calls, Journal: &memoryJournal{}, Recorder: recorder}).Run(context.Background(), testFrame())
	if err != nil || end != EndHandback || len(calls.ran) != 0 || !recorder.steps[0].Handback {
		t.Fatalf("end %q, err %v, ran %v", end, err, calls.ran)
	}
}

func TestCheckStepsRefusesAResultForAToolTheFrameDidNotOffer(t *testing.T) {
	step := Step{Assistant: models.AssistantEntry{ToolCalls: []models.ModelToolCall{{ID: "c1", Name: "run_command"}}},
		Results: []CallResult{{ToolCallID: "c1"}}}
	if err := CheckSteps(testFrame(), []Step{step}); err == nil {
		t.Fatal("a result for a tool the remote may not run was kept")
	}
	step.Assistant.ToolCalls[0].Name = "computer_key"
	if err := CheckSteps(testFrame(), []Step{step}); err != nil {
		t.Fatalf("a result of an offered tool was refused: %v", err)
	}
}

type fakeSource struct {
	state   LeaseState
	offered *Frame
	accept  bool
	step    *Step
}

func (s *fakeSource) Lease(context.Context, *models.AgentRun) (LeaseState, error) { return s.state, nil }
func (s *fakeSource) Offer(_ context.Context, _ *models.AgentRun, frame Frame) (bool, error) {
	s.offered = &frame
	if s.accept {
		s.state = LeaseActive
	}
	return s.accept, nil
}
func (s *fakeSource) Take(context.Context, *models.AgentRun, *models.AgentTurn) (*Step, error) {
	return s.step, nil
}

type innerProducer struct{ calls int }

func (p *innerProducer) Kind() models.StepProducerKind { return models.StepProducerModel }
func (p *innerProducer) Produce(context.Context, agentrun.StepInput) (agentrun.StepOutput, error) {
	p.calls++
	return agentrun.StepOutput{Model: "inner"}, nil
}

type staticFramer struct{ frame *Frame }

func (f staticFramer) Frame(context.Context, agentrun.StepInput) (models.ModelStepRequest, *models.AgentSessionPath, error) {
	return f.frame.Request, f.frame.Path.SessionPath(), nil
}

func producerInput() agentrun.StepInput {
	return agentrun.StepInput{
		Run: &models.AgentRun{ID: "run-1", Scope: testScope}, Step: &models.AgentTurn{ID: "step-1", Sequence: 1},
		Mode: agentrun.StepModeNormal, Binding: &agentrun.TurnRunnerBinding{},
	}
}

func TestProducerReturnsTheRemoteStepAndFallsBackOnceTheLeaseEnded(t *testing.T) {
	remote := modelsteptest.StepResult(models.ModelStepRequest{}, "", keyCall("call-1")).Assistant
	source := &fakeSource{state: LeaseActive, step: &Step{Index: 0, Assistant: remote}}
	inner := &innerProducer{}
	producer := &Producer{Inner: inner, Framer: staticFramer{testFrame()}, Source: source, SkillID: "openseal.computer"}
	out, err := producer.Produce(context.Background(), producerInput())
	if err != nil || out.Assistant == nil || len(out.Assistant.ToolCalls) != 1 || inner.calls != 0 {
		t.Fatalf("out %+v, err %v, inner %d; want the remote step", out, err, inner.calls)
	}
	source.state = LeaseEnded
	if _, err := producer.Produce(context.Background(), producerInput()); err != nil || inner.calls != 1 {
		t.Fatalf("err %v, inner %d; an ended lease runs the host's own model call", err, inner.calls)
	}
}

func TestProducerRunsTheStepItselfWhenNoRemoteTakesTheOffer(t *testing.T) {
	source := &fakeSource{state: LeaseNone}
	inner := &innerProducer{}
	producer := &Producer{Inner: inner, Framer: staticFramer{testFrame()}, Source: source, SkillID: "openseal.computer"}
	if _, err := producer.Produce(context.Background(), producerInput()); err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v", err)
	}
	if inner.calls != 1 {
		t.Fatalf("inner ran %d times, want once", inner.calls)
	}
}

type plannedProducer struct{ *innerProducer }

func (plannedProducer) PlanStepBudget(context.Context, agentrun.StepInput) (models.BudgetUsage, error) {
	return models.BudgetUsage{InputTokens: 42}, nil
}

func TestProducerPlansTheStepBudgetAsItsInnerDoes(t *testing.T) {
	planned, err := (&Producer{Inner: plannedProducer{&innerProducer{}}}).PlanStepBudget(t.Context(), agentrun.StepInput{})
	if err != nil || planned.InputTokens != 42 {
		t.Fatalf("planned = %+v, %v; want the inner plan", planned, err)
	}
	if planned, _ := (&Producer{Inner: &innerProducer{}}).PlanStepBudget(t.Context(), agentrun.StepInput{}); planned != (models.BudgetUsage{}) {
		t.Fatalf("planned = %+v without an inner planner", planned)
	}
}

func TestProducerOffersOnlyTheActionsTheRemoteRuns(t *testing.T) {
	frame := testFrame()
	in := producerInput()
	in.Binding.ModelActions = []capability.ModelAction{frame.Actions[0].Action}
	// The tool carries the provider name the preparer gives the action.
	frame.Request.Tools[0].Name = modelstep.LoopGovernedToolNames(in.Binding.ModelActions)["key"]
	for name, runs := range map[string]func(string) bool{
		"all":  nil,
		"none": func(string) bool { return false },
	} {
		source := &fakeSource{state: LeaseNone}
		producer := &Producer{Inner: &innerProducer{}, Framer: staticFramer{frame}, Source: source, SkillID: "openseal.computer", Runs: runs}
		if _, err := producer.Produce(context.Background(), in); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if offered := source.offered != nil; offered != (runs == nil) {
			t.Fatalf("%s: offered = %v", name, offered)
		}
	}
}
