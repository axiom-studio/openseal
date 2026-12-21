package remoteloop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/axiom-studio/openseal/pkg/capability"
	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep/modelsteptest"
	"github.com/axiom-studio/openseal/pkg/trace"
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
	schema := map[string]interface{}{"type": "object", "properties": map[string]interface{}{
		"keys": map[string]interface{}{"type": "string"}, "computer": map[string]interface{}{"type": "string"},
	}}
	return &Frame{
		RunID: "run-1", LeaseID: "lease-1", Scope: testScope, AgentID: "agent-1", StepID: "step-1", FirstStep: 1,
		Request: models.ModelStepRequest{
			APIVersion: models.ModelStepAPIVersion, Purpose: models.ModelStepPurposeStep, Scope: testScope, AgentID: "agent-1",
			System: models.ModelStepSystem{Sections: []models.ModelStepSystemSection{{ID: "reflex_rules", Title: "Reflex", Text: "Act."}}},
			Tools:  []models.ModelStepTool{{Name: "computer_key", Description: "Press keys", InputSchema: schema, Group: models.ModelStepToolCore, Capability: "key"}},
		},
		Path: Path{Session: session, Chain: []*models.AgentSession{session}, Entries: []*models.SessionEntry{user}},
		Actions: []ToolAction{{Tool: "computer_key", Action: capability.ModelAction{
			Name: "key", DeploymentID: "agent-1", SkillID: "openseal.computer", Version: "1.0.0", Action: "key", InputSchema: schema,
			Risk: capability.RiskLevelWrite, SideEffect: capability.SideEffectWrite,
		}, Here: true}, {Tool: "run_command", Action: capability.ModelAction{
			Name: "run_command", DeploymentID: "agent-1", SkillID: "openseal.computer", Version: "1.0.0", Action: "run_command",
			InputSchema: map[string]interface{}{"type": "object"}, Risk: capability.RiskLevelWrite, SideEffect: capability.SideEffectWrite,
		}}},
		Self:         Self{Argument: "computer", Names: []string{"Desk", "computer-1"}},
		ApprovalMode: models.ConversationApprovalAuto,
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

func drive(t *testing.T, frame *Frame, journal *memoryJournal, reply func(n int, req models.ModelStepRequest) models.ModelStepResult) (EndReason, *countingCalls, *memoryRecorder, *modelsteptest.RecordingStepHost) {
	t.Helper()
	n := 0
	host := &modelsteptest.RecordingStepHost{Reply: func(req models.ModelStepRequest) models.ModelStepResult {
		n++
		return reply(n, req)
	}}
	calls, recorder := &countingCalls{}, &memoryRecorder{}
	end, err := (&Driver{Host: host, Calls: calls, Journal: journal, Recorder: recorder}).Run(context.Background(), frame)
	if err != nil {
		t.Fatalf("driver: %v", err)
	}
	return end, calls, recorder, host
}

func TestDriverRunsCallsThenFinishesWithoutTheHost(t *testing.T) {
	end, calls, recorder, host := drive(t, testFrame(), &memoryJournal{}, func(n int, req models.ModelStepRequest) models.ModelStepResult {
		if n == 1 {
			return modelsteptest.StepResult(req, "", keyCall("call-1"))
		}
		return modelsteptest.StepResult(req, "")
	})
	if end != EndFinished || len(calls.ran) != 1 || calls.ran[0] != "key" {
		t.Fatalf("end %q, ran %v; want one key, then finished", end, calls.ran)
	}
	if len(recorder.steps) != 2 || !recorder.steps[1].Final() || len(recorder.steps[0].Results) != 1 {
		t.Fatalf("recorded %+v", recorder.steps)
	}
	if got := len(host.Requests[1].Entries); got != 3 {
		t.Fatalf("second request renders %d entries, want the message, the call and its result", got)
	}
}

func TestDriverResumesFromTheJournalWithoutCallingTheModelAgain(t *testing.T) {
	journal := &memoryJournal{}
	first := Step{Index: 0, Assistant: modelsteptest.StepResult(models.ModelStepRequest{}, "", keyCall("call-1")).Assistant,
		Results: []CallResult{{ToolCallID: "call-1", Output: map[string]interface{}{"ok": true}}}}
	_ = journal.Save(context.Background(), "lease-1", first)
	end, calls, recorder, host := drive(t, testFrame(), journal, func(_ int, req models.ModelStepRequest) models.ModelStepResult {
		return modelsteptest.StepResult(req, "")
	})
	if end != EndFinished || len(host.Requests) != 1 || len(calls.ran) != 0 {
		t.Fatalf("end %q, model calls %d, computer calls %v; the journaled step must not run again", end, len(host.Requests), calls.ran)
	}
	if len(recorder.steps) != 2 || recorder.steps[0].Index != 0 {
		t.Fatalf("the journaled step is sent again for the host: %+v", recorder.steps)
	}
}

func TestDriverTellsTheModelAJournaledCallWasInterrupted(t *testing.T) {
	journal := &memoryJournal{}
	_ = journal.Save(context.Background(), "lease-1", Step{Index: 0, Assistant: modelsteptest.StepResult(models.ModelStepRequest{}, "", keyCall("call-1")).Assistant})
	end, calls, recorder, _ := drive(t, testFrame(), journal, func(_ int, req models.ModelStepRequest) models.ModelStepResult {
		return modelsteptest.StepResult(req, "")
	})
	if end != EndFinished || len(calls.ran) != 0 {
		t.Fatalf("end %q, ran %v; the interrupted call must not run again", end, calls.ran)
	}
	result := recorder.steps[0].Results
	if len(result) != 1 || !result[0].NotRun || result[0].Error != notRunInterrupted {
		t.Fatalf("results %+v; want the call reported interrupted", result)
	}
}

func TestDriverHandsBackBeforeRunningAStepThatIsTheHosts(t *testing.T) {
	cases := map[string]struct {
		frame    func(*Frame)
		call     models.ModelToolCall
		recorded bool
	}{
		"control tool":       {call: models.ModelToolCall{ID: "c", Name: "ask_user", Arguments: json.RawMessage(`{}`)}, recorded: true},
		"unknown tool":       {call: models.ModelToolCall{ID: "c", Name: "browse_web", Arguments: json.RawMessage(`{}`)}},
		"action of the host": {call: models.ModelToolCall{ID: "c", Name: "run_command", Arguments: json.RawMessage(`{}`)}, recorded: true},
		"other computer": {
			call: models.ModelToolCall{ID: "c", Name: "computer_key", Arguments: json.RawMessage(`{"keys":"a","computer":"Laptop"}`)}, recorded: true,
		},
		"manual approvals":  {frame: func(f *Frame) { f.ApprovalMode = models.ConversationApprovalManual }, call: keyCall("c"), recorded: true},
		"asks every change": {frame: func(f *Frame) { f.ReviewChanges = true }, call: keyCall("c"), recorded: true},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			frame := testFrame()
			if c.frame != nil {
				c.frame(frame)
			}
			end, calls, recorder, _ := drive(t, frame, &memoryJournal{}, func(_ int, req models.ModelStepRequest) models.ModelStepResult {
				return modelsteptest.StepResult(req, "", keyCall("k"), c.call)
			})
			if end != EndHandback || len(calls.ran) != 0 {
				t.Fatalf("end %q, ran %v; want the step handed back before anything ran", end, calls.ran)
			}
			if recorded := len(recorder.steps) == 1 && recorder.steps[0].Handback; recorded != c.recorded {
				t.Fatalf("recorded %+v; want recorded = %v", recorder.steps, c.recorded)
			}
		})
	}
}

func TestDriverRunsACallNamingItself(t *testing.T) {
	call := models.ModelToolCall{ID: "c", Name: "computer_key", Arguments: json.RawMessage(`{"keys":"a","computer":"desk"}`)}
	end, calls, _, _ := drive(t, testFrame(), &memoryJournal{}, func(n int, req models.ModelStepRequest) models.ModelStepResult {
		if n == 1 {
			return modelsteptest.StepResult(req, "", call)
		}
		return modelsteptest.StepResult(req, "")
	})
	if end != EndFinished || len(calls.ran) != 1 {
		t.Fatalf("end %q, ran %v; a call naming this computer runs here", end, calls.ran)
	}
}

func TestCheckStepsKeepsOnlyWhatTheRemoteMayRun(t *testing.T) {
	ran := Step{Assistant: models.AssistantEntry{ToolCalls: []models.ModelToolCall{keyCall("c1")}},
		Results: []CallResult{{ToolCallID: "c1", Output: map[string]interface{}{"ok": true}}}}
	if err := CheckSteps(testFrame(), []Step{ran}); err != nil {
		t.Fatalf("a result of an offered tool was refused: %v", err)
	}
	other := ran
	other.Assistant.ToolCalls = []models.ModelToolCall{{ID: "c1", Name: "run_command", Arguments: json.RawMessage(`{}`)}}
	if CheckSteps(testFrame(), []Step{other}) == nil {
		t.Fatal("a result for a tool the remote may not run was kept")
	}
	manual := testFrame()
	manual.ApprovalMode = models.ConversationApprovalManual
	if CheckSteps(manual, []Step{ran}) == nil {
		t.Fatal("a change that needs asking was kept as run on the remote")
	}
	missing := ran
	missing.Results = nil
	if CheckSteps(testFrame(), []Step{missing}) == nil {
		t.Fatal("a step without its calls' outcomes was kept")
	}
	handback := Step{Index: 1, Handback: true, Assistant: models.AssistantEntry{ToolCalls: []models.ModelToolCall{{ID: "a", Name: "ask_user"}}}}
	if CheckSteps(testFrame(), []Step{ran, handback}) != nil {
		t.Fatal("a handed-back step with a control tool was refused")
	}
	after := Step{Index: 2, Assistant: models.AssistantEntry{}}
	if CheckSteps(testFrame(), []Step{ran, handback, after}) == nil {
		t.Fatal("a step after the hand-back was kept")
	}
}

type fakeSource struct {
	state   LeaseState
	offered *Frame
	accept  bool
	ended   EndReason
}

func (s *fakeSource) Lease(context.Context, *models.AgentRun) (LeaseState, error) {
	return s.state, nil
}
func (s *fakeSource) Offer(_ context.Context, _ *models.AgentRun, frame Frame) (*Offered, error) {
	s.offered = &frame
	if !s.accept {
		return nil, nil
	}
	s.state = LeaseActive
	return &Offered{LeaseID: "lease-1", Summary: "Working on Desk"}, nil
}
func (s *fakeSource) End(_ context.Context, _ *models.AgentRun, reason EndReason) error {
	s.ended, s.state = reason, LeaseEnded
	if reason.OffersAgain() {
		s.state = LeaseNone
	}
	return nil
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

func producerInput(frame *Frame) agentrun.StepInput {
	in := agentrun.StepInput{
		Run: &models.AgentRun{ID: "run-1", Scope: testScope}, Step: &models.AgentTurn{ID: "step-1", Sequence: 1},
		Mode: agentrun.StepModeNormal, Binding: &agentrun.TurnRunnerBinding{ModelActions: []capability.ModelAction{frame.Actions[0].Action}},
	}
	// The tool carries the provider name the preparer gives the action.
	frame.Request.Tools[0].Name = modelstep.LoopGovernedToolNames(in.Binding.ModelActions)["key"]
	return in
}

func TestProducerHandsTheStepOffOnceTheRemoteTakesIt(t *testing.T) {
	frame := testFrame()
	in := producerInput(frame)
	source, inner := &fakeSource{state: LeaseNone, accept: true}, &innerProducer{}
	producer := &Producer{Inner: inner, Framer: staticFramer{frame}, Source: source, SkillID: "openseal.computer"}
	_, err := producer.Produce(context.Background(), in)
	var handoff *agentrun.StepsHandedOff
	if !errors.As(err, &handoff) || inner.calls != 0 {
		t.Fatalf("err %v, inner %d; want the step handed off", err, inner.calls)
	}
	if handoff.Wake.Type != models.RemoteStepsWakeType || handoff.Wake.Reference != "lease-1" ||
		handoff.Wake.EndsOnMessage || !handoff.Wake.TakesMessages {
		t.Fatalf("wake %#v; want the lease's wait, taking new messages", handoff.Wake)
	}
	if source.offered.StepID != "step-1" || source.offered.FirstStep != 1 || source.offered.Actions[0].Action.DeploymentID == "" {
		t.Fatalf("offered %#v", source.offered)
	}
}

func TestProducerTakesTheRunBackWhileTheLeaseIsOpen(t *testing.T) {
	frame := testFrame()
	source, inner := &fakeSource{state: LeaseActive}, &innerProducer{}
	producer := &Producer{Inner: inner, Framer: staticFramer{frame}, Source: source, SkillID: "openseal.computer"}
	if _, err := producer.Produce(context.Background(), producerInput(frame)); err != nil || inner.calls != 1 || source.ended != EndTakenBack {
		t.Fatalf("err %v, inner %d, ended %q; want the lease ended and the step made here", err, inner.calls, source.ended)
	}
	// The step after goes back to the remote.
	source.accept = true
	_, err := producer.Produce(context.Background(), producerInput(frame))
	var handoff *agentrun.StepsHandedOff
	if !errors.As(err, &handoff) || inner.calls != 1 || source.offered == nil {
		t.Fatalf("err %v, inner %d; want the next step offered again", err, inner.calls)
	}
}

// A Run that goes on after its remote finished or handed back offers its
// next step to the remote again; one whose remote stopped or failed stays
// on the host.
func TestARunGoesBackToItsRemoteAfterAnOrderlyEnd(t *testing.T) {
	frame := testFrame()
	for reason, again := range map[EndReason]bool{EndFinished: true, EndHandback: true, EndTakenBack: true, EndStopped: false, EndFailed: false} {
		if reason.OffersAgain() != again {
			t.Fatalf("%s offers again = %v", reason, !again)
		}
		source, inner := &fakeSource{state: LeaseActive, accept: true}, &innerProducer{}
		_ = source.End(t.Context(), nil, reason)
		producer := &Producer{Inner: inner, Framer: staticFramer{frame}, Source: source, SkillID: "openseal.computer"}
		_, err := producer.Produce(t.Context(), producerInput(frame))
		var handoff *agentrun.StepsHandedOff
		if handedOff := errors.As(err, &handoff); handedOff != again || (inner.calls == 1) == again {
			t.Fatalf("after %s: handed off %v, inner %d", reason, handedOff, inner.calls)
		}
	}
}

func TestProducerRunsTheStepItselfWhenNoRemoteTakesTheOffer(t *testing.T) {
	frame := testFrame()
	for name, runs := range map[string]func(string) bool{"declined": nil, "no action runs there": func(string) bool { return false }} {
		source, inner := &fakeSource{state: LeaseNone}, &innerProducer{}
		producer := &Producer{Inner: inner, Framer: staticFramer{frame}, Source: source, SkillID: "openseal.computer", Runs: runs}
		if _, err := producer.Produce(context.Background(), producerInput(frame)); err != nil || inner.calls != 1 {
			t.Fatalf("%s: err %v, inner %d; want the step made here", name, err, inner.calls)
		}
		if offered := source.offered != nil; offered != (runs == nil) {
			t.Fatalf("%s: offered = %v", name, offered)
		}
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

// keeperStore is the host store a Keeper writes to.
type keeperStore struct {
	run   *models.AgentRun
	turn  *models.AgentTurn
	turns []*models.AgentTurn
	wrote []models.RecordRemoteStepsRequest
}

func (s *keeperStore) GetAgentRun(context.Context, models.Scope, string) (*models.AgentRun, error) {
	return s.run, nil
}
func (s *keeperStore) GetAgentTurn(context.Context, models.Scope, string) (*models.AgentTurn, error) {
	return s.turn, nil
}
func (s *keeperStore) ListAgentTurns(_ context.Context, filter models.AgentTurnFilter) ([]*models.AgentTurn, error) {
	var out []*models.AgentTurn
	for _, turn := range s.turns {
		if turn.Sequence > filter.AfterSequence {
			out = append(out, turn)
		}
	}
	return out, nil
}
func (s *keeperStore) RecordRemoteSteps(_ context.Context, req models.RecordRemoteStepsRequest) (*models.RecordRemoteStepsResult, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}
	s.wrote = append(s.wrote, req)
	return &models.RecordRemoteStepsResult{}, nil
}

func newKeeperStore() *keeperStore {
	now := time.Unix(1700000000, 0).UTC()
	return &keeperStore{
		run: &models.AgentRun{ID: "run-1", Scope: testScope, Status: models.AgentRunStatusWaitingForEvent, SessionID: "session-1",
			WakeCondition: &models.WakeCondition{Type: models.RemoteStepsWakeType, Reference: "lease-1"}},
		turn: &models.AgentTurn{ID: "step-1", Scope: testScope, RunID: "run-1", Sequence: 1, Status: models.AgentTurnStatusRunning,
			Producer: models.StepProducerModel, Revision: 3, CreatedAt: now},
	}
}

func TestKeeperStoresStepsAsTheLoopRecordsThem(t *testing.T) {
	store := newKeeperStore()
	acted := Step{Index: 0, Assistant: modelsteptest.StepResult(models.ModelStepRequest{}, "", keyCall("call-1")).Assistant,
		Results: []CallResult{{ToolCallID: "call-1", Output: map[string]interface{}{"ok": true}}}}
	final := Step{Index: 1, Assistant: modelsteptest.StepResult(models.ModelStepRequest{}, "").Assistant}
	calls, err := (&Keeper{Store: store}).Keep(context.Background(), testFrame(), []Step{acted, final})
	if err != nil {
		t.Fatal(err)
	}
	if len(store.wrote) != 1 || len(store.wrote[0].Steps) != 2 {
		t.Fatalf("writes %+v; want both steps in one write", store.wrote)
	}
	first, second := store.wrote[0].Steps[0], store.wrote[0].Steps[1]
	if first.ExpectedRevision != 3 || first.Turn.ID != "step-1" || first.Turn.Status != models.AgentTurnStatusCompleted || first.Turn.ToolCallCount != 1 {
		t.Fatalf("first row %+v; want the taken-over step completed", first.Turn)
	}
	if second.ExpectedRevision != 0 || second.Turn.ID != models.RemoteStepID("run-1", 2) || !second.Turn.Final {
		t.Fatalf("second row %+v; want a new final step", second.Turn)
	}
	tool := first.Entries[1]
	if tool.State != models.ToolEntryCompleted || tool.ActionCallID != models.LoopActionCallID("run-1", 1, "call-1") || tool.Tool.ArgumentsDigest == "" {
		t.Fatalf("tool entry %+v; want it settled and planned like the loop's", tool)
	}
	if len(calls) != 1 || calls[0].Status != models.ActionCallStatusSucceeded || calls[0].IdempotencyKey != "loop:step-1:call-1" {
		t.Fatalf("calls %+v", calls)
	}
}

func TestKeeperLeavesAHandedBackStepOpenForTheLoop(t *testing.T) {
	store := newKeeperStore()
	step := Step{Index: 0, Handback: true, Assistant: modelsteptest.StepResult(models.ModelStepRequest{}, "", keyCall("call-1")).Assistant}
	if _, err := (&Keeper{Store: store}).Keep(context.Background(), testFrame(), []Step{step}); err != nil {
		t.Fatal(err)
	}
	write := store.wrote[0].Steps[0]
	if write.Turn.Status != models.AgentTurnStatusRunning || write.Turn.LeaseOwner != "" || write.Turn.AssistantEntryID != "" || len(write.Calls) != 0 {
		t.Fatalf("row %+v; want it running, unleased and unrecorded", write.Turn)
	}
	if write.Entries[1].State != models.ToolEntryPending {
		t.Fatalf("tool entry %s; want it open for the loop", write.Entries[1].State)
	}
}

func TestKeeperRefusesStepsOfARunNoLongerWaitingOnTheRemote(t *testing.T) {
	store := newKeeperStore()
	store.run.Status = models.AgentRunStatusQueued
	step := Step{Index: 0, Assistant: modelsteptest.StepResult(models.ModelStepRequest{}, "").Assistant}
	if _, err := (&Keeper{Store: store}).Keep(context.Background(), testFrame(), []Step{step}); !errors.Is(err, models.ErrRemoteStepsClosed) {
		t.Fatalf("err %v; want the lease closed", err)
	}
	bad := Step{Index: 0, Assistant: models.AssistantEntry{ToolCalls: []models.ModelToolCall{{ID: "x", Name: "run_command", Arguments: json.RawMessage(`{}`)}}},
		Results: []CallResult{{ToolCallID: "x", Output: map[string]interface{}{}}}}
	var refused *RefusedError
	if _, err := (&Keeper{Store: newKeeperStore()}).Keep(context.Background(), testFrame(), []Step{bad}); !errors.As(err, &refused) {
		t.Fatalf("err %v; want the batch refused", err)
	}
}

func actedStep(index int) Step {
	return Step{Index: index, Assistant: modelsteptest.StepResult(models.ModelStepRequest{}, "", keyCall("call-1")).Assistant,
		Results: []CallResult{{ToolCallID: "call-1", Output: map[string]interface{}{"ok": true}}}}
}

func TestKeeperKeepsALateStepThatActedAfterTheRunWasTakenBack(t *testing.T) {
	store := newKeeperStore()
	store.run.Status, store.run.WakeCondition = models.AgentRunStatusQueued, nil
	calls, err := (&Keeper{Store: store}).KeepLate(context.Background(), testFrame(), actedStep(1))
	if err != nil {
		t.Fatal(err)
	}
	if len(store.wrote) != 1 || store.wrote[0].Late == nil || len(store.wrote[0].Steps) != 1 {
		t.Fatalf("writes %+v; want one late step", store.wrote)
	}
	if want := models.SessionEntryID("session-1", models.AssistantEntryKey("step-1")); store.wrote[0].Late.PreviousEntryID != want {
		t.Fatalf("previous entry %q; want the remote's step before it %q", store.wrote[0].Late.PreviousEntryID, want)
	}
	write := store.wrote[0].Steps[0]
	if write.ExpectedRevision != 0 || write.Turn.ID != models.RemoteStepID("run-1", 2) || write.Turn.Status != models.AgentTurnStatusCompleted {
		t.Fatalf("row %+v; want a new completed step at the remote's next place", write.Turn)
	}
	if len(calls) != 1 || calls[0].ID != models.LoopActionCallID("run-1", 2, "call-1") {
		t.Fatalf("calls %+v", calls)
	}
}

func TestKeeperFillsTheStepTheLoopBeganWithALateStep(t *testing.T) {
	store := newKeeperStore()
	store.run.Status, store.run.WakeCondition, store.run.LeaseOwner = models.AgentRunStatusRunning, nil, "worker-1"
	expires := time.Unix(1700000600, 0).UTC()
	store.turns = []*models.AgentTurn{store.turn, {ID: "loop-step", Scope: testScope, RunID: "run-1", Sequence: 2, Status: models.AgentTurnStatusRunning,
		Producer: models.StepProducerModel, LeaseOwner: "worker-1", LeaseExpiresAt: &expires, Revision: 4, CreatedAt: expires}}
	if _, err := (&Keeper{Store: store}).KeepLate(context.Background(), testFrame(), actedStep(1)); err != nil {
		t.Fatal(err)
	}
	write := store.wrote[0].Steps[0]
	if write.Turn.ID != "loop-step" || write.ExpectedRevision != 4 || write.Turn.LeaseOwner != "" || write.Turn.Status != models.AgentTurnStatusCompleted {
		t.Fatalf("row %+v; want the loop's begun step filled, completed and unleased", write.Turn)
	}
	if write.Entries[0].StepID != "loop-step" || write.Entries[0].ID != models.SessionEntryID("session-1", models.AssistantEntryKey("loop-step")) {
		t.Fatalf("assistant entry %+v; want it on the loop's step", write.Entries[0])
	}
	if write.Calls[0].IdempotencyKey != "loop:loop-step:call-1" {
		t.Fatalf("call key %q; want it of the loop's step", write.Calls[0].IdempotencyKey)
	}
}

func TestKeeperRefusesALateStepTheRunMovedPastOrThatRanNothing(t *testing.T) {
	handback := Step{Index: 1, Handback: true, Assistant: modelsteptest.StepResult(models.ModelStepRequest{}, "", keyCall("call-1")).Assistant}
	final := Step{Index: 1, Assistant: modelsteptest.StepResult(models.ModelStepRequest{}, "").Assistant}
	notRun := Step{Index: 1, Assistant: modelsteptest.StepResult(models.ModelStepRequest{}, "", keyCall("call-1")).Assistant,
		Results: []CallResult{{ToolCallID: "call-1", Error: notRunStopped, NotRun: true}}}
	for name, step := range map[string]Step{"handed back": handback, "final": final, "ran nothing": notRun} {
		store := newKeeperStore()
		store.run.Status = models.AgentRunStatusQueued
		if _, err := (&Keeper{Store: store}).KeepLate(context.Background(), testFrame(), step); !errors.Is(err, models.ErrRemoteStepsClosed) {
			t.Fatalf("%s: err %v; want it refused", name, err)
		}
	}
	waiting := newKeeperStore()
	waiting.run.Status, waiting.run.WakeCondition = models.AgentRunStatusWaitingForApproval, nil
	if _, err := (&Keeper{Store: waiting}).KeepLate(context.Background(), testFrame(), actedStep(1)); !errors.Is(err, models.ErrRemoteStepsClosed) {
		t.Fatalf("waiting on an approval: err %v; want it refused", err)
	}
	finished := newKeeperStore()
	finished.run.Status = models.AgentRunStatusRunning
	finished.turns = []*models.AgentTurn{{ID: "own", Scope: testScope, RunID: "run-1", Sequence: 2, Status: models.AgentTurnStatusCompleted, Revision: 2}}
	if _, err := (&Keeper{Store: finished}).KeepLate(context.Background(), testFrame(), actedStep(1)); !errors.Is(err, models.ErrRemoteStepsClosed) {
		t.Fatalf("a step of its own there: err %v; want it refused", err)
	}
	if len(waiting.wrote)+len(finished.wrote) != 0 {
		t.Fatal("a refused late step was written")
	}
}

// A call whose input its action refuses (here a blank _reviewSummary)
// is answered on the remote with the refusal, as the host would, instead
// of handing the Run back for the host to refuse it.
func TestDriverAnswersARefusedInputItselfAndTheKeeperKeepsIt(t *testing.T) {
	frame := testFrame()
	strict := map[string]interface{}{"type": "object", "additionalProperties": false, "properties": map[string]interface{}{
		"keys": map[string]interface{}{"type": "string"}, "computer": map[string]interface{}{"type": "string"},
	}}
	frame.Actions[0].Action.InputSchema = strict
	end, calls, recorder, host := drive(t, frame, &memoryJournal{}, func(n int, req models.ModelStepRequest) models.ModelStepResult {
		if n == 1 {
			return modelsteptest.StepResult(req, "", models.ModelToolCall{ID: "k", Name: "computer_key", Arguments: json.RawMessage(`{"keys":"k","_reviewSummary":" "}`)})
		}
		return modelsteptest.StepResult(req, "")
	})
	if end != EndFinished || len(calls.ran) != 0 || len(host.Requests) != 2 {
		t.Fatalf("end %q, ran %v, model calls %d; want the refusal answered here and the steps going on", end, calls.ran, len(host.Requests))
	}
	first := recorder.steps[0]
	if first.Handback || len(first.Results) != 1 || !first.Results[0].NotRun || !strings.Contains(first.Results[0].Error, "_reviewSummary") {
		t.Fatalf("first step %+v; want the call refused for its blank _reviewSummary", first)
	}
	if err := CheckSteps(frame, recorder.steps); err != nil {
		t.Fatalf("the host refuses the steps: %v", err)
	}
	store := newKeeperStore()
	if _, err := (&Keeper{Store: store}).Keep(context.Background(), frame, recorder.steps[:1]); err != nil {
		t.Fatalf("keep: %v", err)
	}
	tool := store.wrote[0].Steps[0].Entries[1]
	if tool.State != models.ToolEntryError || tool.Tool.Result == nil || tool.Tool.Result.Status != models.ToolResultRefused {
		t.Fatalf("kept %+v; want the call refused", tool.Tool)
	}
	other := testFrame()
	other.Actions[0].Action.InputSchema = strict
	elsewhere := models.ModelToolCall{ID: "c", Name: "computer_key", Arguments: json.RawMessage(`{"keys":"a","computer":"Laptop"}`)}
	if other.RunsHere(elsewhere) {
		t.Fatal("a refused call aimed at another computer is run here")
	}
}

func TestDriverLogsWhereEachStepsTimeWent(t *testing.T) {
	var log strings.Builder
	host := &modelsteptest.RecordingStepHost{Reply: func(req models.ModelStepRequest) models.ModelStepResult {
		return modelsteptest.StepResult(req, "")
	}}
	if _, err := (&Driver{Host: host, Calls: &countingCalls{}, Journal: &memoryJournal{}, Recorder: &memoryRecorder{}, Log: &log}).Run(context.Background(), testFrame()); err != nil {
		t.Fatal(err)
	}
	if line := log.String(); !strings.Contains(line, "steps: step 0: model ") || !strings.Contains(line, "journal_ms=") {
		t.Fatalf("log = %q", line)
	}
}

func TestOfferCarriesItsLeasesFrameAndAGrant(t *testing.T) {
	frame := testFrame()
	offer := Offer{RunID: frame.RunID, LeaseID: frame.LeaseID, Frame: *frame, Grant: json.RawMessage(`{"apiKey":"k"}`)}
	if err := offer.Validate(); err != nil {
		t.Fatalf("valid offer refused: %v", err)
	}
	other := offer
	other.LeaseID = "another"
	if other.Validate() == nil {
		t.Fatal("an offer whose frame is another lease's was taken")
	}
	bare := offer
	bare.Grant = nil
	if bare.Validate() == nil {
		t.Fatal("an offer without a grant was taken")
	}
}

// A hand-back with no handed-back step leaves the step to the host: it is
// never offered again, or the remote would make the same model call again.
func TestAHandBackWithoutItsStepIsTheHostsToMake(t *testing.T) {
	handedBack := Step{Index: 0, Handback: true}
	for _, c := range []struct {
		batch Batch
		want  EndReason
	}{
		{Batch{End: EndHandback, Steps: []Step{handedBack}}, EndHandback},
		{Batch{End: EndHandback}, EndHostStep},
		{Batch{End: EndHandback, Steps: []Step{{Index: 0}}}, EndHostStep},
		{Batch{End: EndFinished}, EndFinished},
	} {
		if got := c.batch.Ended(); got != c.want {
			t.Errorf("%+v ended %s, want %s", c.batch, got, c.want)
		}
	}
	if EndHostStep.OffersAgain() || EndHostStep.Valid() {
		t.Error("a step only the host can make must stay on the host and is never sent by a remote")
	}
}

func TestDriverWritesEachStepsModelCallToolsAndPhasesAsSpansOfItsRun(t *testing.T) {
	var spans []trace.Span
	ctx := trace.WithSink(context.Background(), func(s trace.Span) { spans = append(spans, s) })
	host := &modelsteptest.RecordingStepHost{Reply: func(req models.ModelStepRequest) models.ModelStepResult {
		if len(req.Entries) == 1 {
			return modelsteptest.StepResult(req, "", keyCall("call-1"))
		}
		return modelsteptest.StepResult(req, "")
	}}
	frame := testFrame()
	if _, err := (&Driver{Host: host, Calls: &countingCalls{}, Journal: &memoryJournal{}, Recorder: &memoryRecorder{}}).Run(ctx, frame); err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	for _, s := range spans {
		if s.Run != frame.RunID {
			t.Fatalf("span %s names run %q; want %q", s.Name, s.Run, frame.RunID)
		}
		got[s.Name]++
	}
	// Two model steps, one tool call, a journal phase per step.
	if got["model.step"] != 2 || got["tool"] != 1 || got["journal"] != 2 {
		t.Fatalf("spans = %v", got)
	}
}

// A frame's FullSteps reaches the remote's requests: steps older than the
// newest ones render as a line each and reasoning of the newest only is
// sent back, as the host's own steps do.
func TestDriverKeepsOnlyTheNewestStepsWhole(t *testing.T) {
	frame := testFrame()
	frame.FullSteps = 2
	_, _, _, host := drive(t, frame, &memoryJournal{}, func(n int, req models.ModelStepRequest) models.ModelStepResult {
		if n <= 4 {
			return modelsteptest.StepResult(req, "", keyCall(fmt.Sprintf("call-%d", n)))
		}
		return modelsteptest.StepResult(req, "")
	})
	last := host.Requests[len(host.Requests)-1]
	if last.ReasoningSteps != 2 {
		t.Fatalf("reasoning steps = %d, want 2", last.ReasoningSteps)
	}
	assistants, notes := 0, 0
	for _, entry := range last.Entries {
		switch entry.Type {
		case models.SessionEntryAssistant:
			assistants++
		case models.SessionEntryNote:
			notes++
			if !strings.Contains(entry.Note.Text, "computer_key keys=ctrl+l") {
				t.Fatalf("note = %q", entry.Note.Text)
			}
		}
	}
	if assistants != 2 || notes != 1 {
		t.Fatalf("fifth request has %d whole steps and %d notes, want 2 and 1", assistants, notes)
	}
}
