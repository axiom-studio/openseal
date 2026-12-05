package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/action/actiontest"
	runtimeactivity "github.com/axiom-studio/openseal/pkg/runtime/activity"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep"
	"github.com/axiom-studio/openseal/pkg/runtime/portfolio"
	"github.com/google/uuid"
)

const forkTestWorker = "fork-worker"

// forkTestStore is a kernel store that also holds dependency groups.
type forkTestStore interface {
	models.KernelStore
	models.RunDependencyStore
}

// forkCall is one claimed Run whose finished, applied step called
// start_subagents (entry pending), ready to settle.
type forkCall struct {
	t         *testing.T
	ctx       context.Context
	store     forkTestStore
	sessions  models.AgentSessionStore
	scope     models.Scope
	run       *models.AgentRun
	session   *models.AgentSession
	user      *models.SessionEntry
	assistant *models.SessionEntry
	step      *models.AgentTurn
	entry     *models.SessionEntry
	exec      *Executor
	authority agentrun.ControlAuthority
}

func forkStores(t *testing.T, fn func(t *testing.T, store forkTestStore)) {
	t.Helper()
	actiontest.RunLoopStoreScenario(t, func(t *testing.T, store models.KernelStore) {
		forks, ok := store.(forkTestStore)
		if !ok {
			t.Fatalf("%T has no dependency store", store)
		}
		fn(t, forks)
	})
}

// newForkCall creates and claims a Run with budget (nil = unbounded), gives
// it a run session holding one user entry, and records a start_subagents call
// with arguments.
func newForkCall(t *testing.T, store forkTestStore, budget *models.BudgetPolicy, arguments string) *forkCall {
	t.Helper()
	return newForkCallWithContext(t, store, budget, arguments, map[string]interface{}{"projectId": "p1"})
}

// newForkCallWithContext is newForkCall for a source Run with runContext.
func newForkCallWithContext(t *testing.T, store forkTestStore, budget *models.BudgetPolicy, arguments string, runContext map[string]interface{}) *forkCall {
	t.Helper()
	ctx := context.Background()
	scope := models.Scope{Kind: "tenant", ID: "fork-" + uuid.NewString()[:8]}
	created, err := portfolio.NewService(store).CreateAgentRun(ctx, models.CreateAgentRunRequest{
		Scope: scope, Owner: models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "agent-a"}, AssignedAgentID: "agent-a",
		Goal: "compare two vendors", Source: models.RunSourceObjective, Budget: budget,
		Context: runContext,
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	claimed, err := store.ClaimNextAgentRun(ctx, models.AgentRunClaim{Scope: scope, WorkerID: forkTestWorker, Now: now, LeaseDuration: time.Hour, AgingInterval: time.Minute})
	if err != nil || claimed == nil || claimed.ID != created.ID {
		t.Fatalf("claim = %#v, %v", claimed, err)
	}
	sessions := models.AgentSessionStore(store)
	lease := models.AgentRunLeaseGuard{WorkerID: forkTestWorker, Now: now}
	opened, err := sessions.CreateRunAgentSession(ctx, models.CreateRunAgentSessionRequest{
		Scope: scope, OwnerRunID: claimed.ID, AgentID: claimed.AssignedAgentID, Lease: lease, Now: now,
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	session := opened.Session
	user := &models.SessionEntry{
		ID: models.SessionEntryID(session.ID, "user-1"), RunID: claimed.ID, Type: models.SessionEntryUser,
		User: &models.UserEntry{Origin: models.UserEntryChannelMessage, Author: models.SessionAuthor{Type: "user", ID: "u1"},
			Content: []models.ContentPart{{Type: models.ContentPartText, Text: "compare vendor A and vendor B"}}, MessageID: "m1"},
	}
	stepID := claimed.ID + "-step-1"
	callID := "call-fork"
	raw := json.RawMessage(arguments)
	assistant := &models.SessionEntry{
		ID: models.SessionEntryID(session.ID, models.AssistantEntryKey(stepID)), RunID: claimed.ID, StepID: stepID, Step: 1,
		Type: models.SessionEntryAssistant, Assistant: &models.AssistantEntry{
			Provider: models.ModelStepProviderAnthropic, Model: "claude-x", StopReason: models.ModelStopToolCalls, Text: "Splitting the work.",
			ToolCalls: []models.ModelToolCall{{ID: callID, Name: string(models.ControlToolStartSubagents), Arguments: raw}},
		},
	}
	tool := &models.SessionEntry{
		ID: models.SessionEntryID(session.ID, models.ToolEntryKey(stepID, callID)), RunID: claimed.ID, StepID: stepID, Step: 1,
		Type: models.SessionEntryTool, State: models.ToolEntryPending, ToolCallID: callID,
		Tool: &models.ToolEntry{Name: string(models.ControlToolStartSubagents), Arguments: raw, SideEffect: models.ToolSideEffectWrite},
	}
	if _, err := sessions.AppendAgentSessionEntries(ctx, models.AppendAgentSessionEntriesRequest{
		Scope: scope, SessionID: session.ID, RunID: claimed.ID, Lease: &lease, Entries: []*models.SessionEntry{user}, Now: now,
	}); err != nil {
		t.Fatalf("append user entry: %v", err)
	}
	appended, err := sessions.AppendAgentSessionEntries(ctx, models.AppendAgentSessionEntriesRequest{
		Scope: scope, SessionID: session.ID, RunID: claimed.ID, Lease: &lease, Entries: []*models.SessionEntry{assistant, tool}, Now: now,
	})
	if err != nil {
		t.Fatalf("append fork step: %v", err)
	}
	run, err := store.GetAgentRun(ctx, scope, claimed.ID)
	if err != nil {
		t.Fatal(err)
	}
	run.LastAppliedTurn = 1
	session, err = sessions.GetAgentSession(ctx, scope, session.ID)
	if err != nil {
		t.Fatal(err)
	}
	userStored, err := sessions.GetSessionEntry(ctx, scope, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	return &forkCall{
		t: t, ctx: ctx, store: store, sessions: sessions, scope: scope, run: run, session: session,
		user: userStored, assistant: appended.Entries[0], entry: appended.Entries[1],
		step: &models.AgentTurn{ID: stepID, RunID: run.ID, Sequence: 1, Status: models.AgentTurnStatusCompleted},
		exec: &Executor{Portfolio: store, Sessions: sessions, Forks: agentrun.NewRunForkCoordinator(store)},
		authority: agentrun.ControlAuthority{ForkAllowed: true, ForkTargets: []agentrun.HostedAgentTarget{
			{ID: "agent-b", DisplayName: "Researcher"},
		}},
	}
}

func (c *forkCall) context() agentrun.ControlContext {
	return NewContext(agentrun.StepToolsInput{
		Run: c.run, Step: c.step, Session: c.session, WorkerID: forkTestWorker,
		Binding: &agentrun.TurnRunnerBinding{Authority: c.authority}, Assistant: c.assistant,
	}, c.entry)
}

func (c *forkCall) settle() Result {
	c.t.Helper()
	result, err := c.exec.Settle(c.ctx, c.context())
	if err != nil {
		c.t.Fatalf("settle start_subagents: %v", err)
	}
	if result.Entry != nil {
		c.entry = result.Entry
	}
	return result
}

func (c *forkCall) getRun(id string) *models.AgentRun {
	c.t.Helper()
	run, err := c.store.GetAgentRun(c.ctx, c.scope, id)
	if err != nil {
		c.t.Fatalf("get run %s: %v", id, err)
	}
	return run
}

func (c *forkCall) storedEntry() *models.SessionEntry {
	c.t.Helper()
	entry, err := c.sessions.GetSessionEntry(c.ctx, c.scope, c.entry.ID)
	if err != nil {
		c.t.Fatal(err)
	}
	return entry
}

func (c *forkCall) meta() *EntryMeta {
	c.t.Helper()
	meta, err := DecodeControlEntryMeta(c.storedEntry())
	if err != nil || meta == nil {
		c.t.Fatalf("control meta = %#v, %v", meta, err)
	}
	return meta
}

// finishChild runs child id to status with an answer, then resolves its edge
// as the worker that finished it would.
func (c *forkCall) finishChild(id string, status models.AgentRunStatus, answer, failure string) {
	c.t.Helper()
	const worker = "child-worker"
	activity := runtimeactivity.NewRunActivityService(c.store, c.store)
	child := c.getRun(id)
	for i := 0; child.Status == models.AgentRunStatusQueued; i++ {
		if i > 10 {
			c.t.Fatalf("child %s was never claimed", id)
		}
		if _, err := c.store.ClaimNextAgentRun(c.ctx, models.AgentRunClaim{
			Scope: c.scope, WorkerID: worker, Now: time.Now().UTC(), LeaseDuration: time.Hour, AgingInterval: time.Minute,
		}); err != nil {
			c.t.Fatalf("claim child: %v", err)
		}
		child = c.getRun(id)
	}
	req := runtimeactivity.RunTransitionRequest{
		ExpectedRevision: child.Revision, Status: status, LeaseOwner: worker,
		Actor: models.ActivityActor{Type: "worker", ID: worker}, Error: failure,
	}
	if answer != "" {
		req.Output = map[string]interface{}{"summary": answer}
	}
	done, _, err := activity.TransitionRun(c.ctx, c.scope, id, req)
	if err != nil {
		c.t.Fatalf("finish child %s: %v", id, err)
	}
	if _, err := c.exec.Forks.CompleteChild(c.ctx, done, models.ActivityActor{Type: "worker", ID: worker}); err != nil {
		c.t.Fatalf("complete child %s: %v", id, err)
	}
}

// reclaim claims the queued source again (children may be claimed on the
// way) and reloads its tool entry.
func (c *forkCall) reclaim() {
	c.t.Helper()
	for i := 0; i < 10; i++ {
		claimed, err := c.store.ClaimNextAgentRun(c.ctx, models.AgentRunClaim{
			Scope: c.scope, WorkerID: forkTestWorker, Now: time.Now().UTC(), LeaseDuration: time.Hour, AgingInterval: time.Minute,
		})
		if err != nil || claimed == nil {
			c.t.Fatalf("reclaim = %#v, %v", claimed, err)
		}
		if claimed.ID == c.run.ID {
			c.run = claimed
			c.entry = c.storedEntry()
			return
		}
	}
	c.t.Fatal("source was never reclaimed")
}

func (c *forkCall) resume() Resume {
	c.t.Helper()
	resumed, err := c.exec.Resume(c.ctx, c.context())
	if err != nil {
		c.t.Fatalf("resume start_subagents: %v", err)
	}
	if resumed.Resolved && resumed.Result.Entry != nil {
		c.entry = resumed.Result.Entry
	}
	return resumed
}

// forkResult decodes the entry's JSON result.
func forkResult(t *testing.T, entry *models.SessionEntry) (map[string]interface{}, string) {
	t.Helper()
	if entry.Tool == nil || entry.Tool.Result == nil || len(entry.Tool.Result.Content) != 1 {
		t.Fatalf("entry result = %#v", entry.Tool)
	}
	raw := string(entry.Tool.Result.Content[0].Value)
	var value map[string]interface{}
	if err := json.Unmarshal(entry.Tool.Result.Content[0].Value, &value); err != nil {
		t.Fatalf("decode result %s: %v", raw, err)
	}
	return value, raw
}

const twoBranchFork = `{"subagents":[{"goal":"Research vendor A","context":{"vendor":"A"}},{"goal":"Research vendor B"}]}`

func TestForkParksSourceAndCreatesAgentWorkChildren(t *testing.T) {
	forkStores(t, func(t *testing.T, store forkTestStore) {
		c := newForkCall(t, store, nil, twoBranchFork)
		checkpointBefore := maps.Clone(c.run.Checkpoint)
		result := c.settle()
		if result.Kind != Parked || result.Park == nil || !result.Park.Committed ||
			result.Park.Status != models.AgentRunStatusWaitingForDependency || result.Park.Wake == nil || result.Park.Wake.Type != "run_dependencies" {
			t.Fatalf("result = %#v park %#v", result, result.Park)
		}
		meta := c.meta()
		if meta.Kind != models.ControlToolStartSubagents || meta.ForkID != "fork-"+c.entry.ID || len(meta.ChildRunIDs) != 2 ||
			meta.GroupID != agentrun.StableForkIdentifier(c.run.ID, meta.ForkID, "group") || result.Park.Wake.Reference != meta.GroupID {
			t.Fatalf("meta = %#v", meta)
		}
		stored := c.storedEntry()
		if stored.State != models.ToolEntryAwaitingChild || stored.Tool.Wait == nil || stored.Tool.Wait.GroupID != meta.GroupID {
			t.Fatalf("entry = %s %#v", stored.State, stored.Tool.Wait)
		}
		source := c.getRun(c.run.ID)
		if source.Status != models.AgentRunStatusWaitingForDependency || source.LeaseOwner != "" ||
			source.WakeCondition == nil || source.WakeCondition.Reference != meta.GroupID {
			t.Fatalf("source = %s lease %q wake %#v", source.Status, source.LeaseOwner, source.WakeCondition)
		}
		if fmt.Sprint(source.Checkpoint) != fmt.Sprint(checkpointBefore) {
			t.Fatalf("source checkpoint changed: %v -> %v", checkpointBefore, source.Checkpoint)
		}
		for i, id := range meta.ChildRunIDs {
			child := c.getRun(id)
			if child.Kind != models.RunKindAgentWork || child.Source != models.RunSourceFork || child.ParentRunID != c.run.ID ||
				child.Status != models.AgentRunStatusQueued || child.AssignedAgentID != "agent-a" || child.Budget != nil {
				t.Fatalf("child %d = kind %s source %s parent %s status %s agent %s", i, child.Kind, child.Source, child.ParentRunID, child.Status, child.AssignedAgentID)
			}
			if child.Context["projectId"] != "p1" {
				t.Fatalf("child %d lost the source lineage: %v", i, child.Context)
			}
		}
		if goal := c.getRun(meta.ChildRunIDs[0]).Goal; goal != "Research vendor A" {
			t.Fatalf("child goal = %q", goal)
		}
		if c.getRun(meta.ChildRunIDs[0]).Context["vendor"] != "A" {
			t.Fatalf("branch context lost: %v", c.getRun(meta.ChildRunIDs[0]).Context)
		}
	})
}

func TestForkResumeReturnsEachBranchFinalAnswer(t *testing.T) {
	forkStores(t, func(t *testing.T, store forkTestStore) {
		c := newForkCall(t, store, nil, twoBranchFork)
		c.settle()
		meta := c.meta()
		c.finishChild(meta.ChildRunIDs[0], models.AgentRunStatusCompleted, "Vendor A costs 10.", "")
		if source := c.getRun(c.run.ID); source.Status != models.AgentRunStatusWaitingForDependency {
			t.Fatalf("source woke after one of two branches: %s", source.Status)
		}
		c.finishChild(meta.ChildRunIDs[1], models.AgentRunStatusCompleted, "Vendor B costs 12.", "")
		if source := c.getRun(c.run.ID); source.Status != models.AgentRunStatusQueued {
			t.Fatalf("source after both branches = %s", source.Status)
		}
		c.reclaim()
		resumed := c.resume()
		if !resumed.Resolved || resumed.Result.Kind != Continue {
			t.Fatalf("resume = %#v", resumed)
		}
		if c.entry.State != models.ToolEntryCompleted || c.entry.Tool.Result.IsError {
			t.Fatalf("entry = %s %#v", c.entry.State, c.entry.Tool.Result)
		}
		value, raw := forkResult(t, c.entry)
		subagents, _ := value["subagents"].([]interface{})
		if value["status"] != "succeeded" || len(subagents) != 2 || strings.Contains(raw, meta.ChildRunIDs[0]) {
			t.Fatalf("result = %s", raw)
		}
		for i, want := range []string{"Vendor A costs 10.", "Vendor B costs 12."} {
			subagent := subagents[i].(map[string]interface{})
			if subagent["answer"] != want || subagent["status"] != "completed" || subagent["id"] != fmt.Sprintf("s%d", i+1) {
				t.Fatalf("subagent %d = %v", i, subagent)
			}
		}
		// The answers reached the parent here: no subagent note follows, and
		// the result makes the follow-up tools callable.
		if after := c.meta(); len(after.Reported) != 2 {
			t.Fatalf("reported = %v", after.Reported)
		}
		if names := surfacedNames(c.entry); strings.Join(names, ",") != "wait_subagents,read_subagent,message_subagent,stop_subagents" {
			t.Fatalf("surfaced = %v", names)
		}
	})
}

func TestForkAnyCancelsLosersAndReportsWinner(t *testing.T) {
	forkStores(t, func(t *testing.T, store forkTestStore) {
		c := newForkCall(t, store, nil, `{"mode":"any","subagents":[{"goal":"Try mirror one"},{"goal":"Try mirror two"},{"goal":"Try mirror three"}]}`)
		c.settle()
		meta := c.meta()
		c.finishChild(meta.ChildRunIDs[1], models.AgentRunStatusCompleted, "Mirror two works.", "")
		for _, id := range []string{meta.ChildRunIDs[0], meta.ChildRunIDs[2]} {
			if loser := c.getRun(id); loser.Status != models.AgentRunStatusCanceled {
				t.Fatalf("loser %s = %s", id, loser.Status)
			}
		}
		c.reclaim()
		c.resume()
		value, raw := forkResult(t, c.entry)
		if c.entry.State != models.ToolEntryCompleted || value["status"] != "succeeded" {
			t.Fatalf("entry %s result %s", c.entry.State, raw)
		}
		subagents := value["subagents"].([]interface{})
		statuses := []string{}
		for _, subagent := range subagents {
			statuses = append(statuses, subagent.(map[string]interface{})["status"].(string))
		}
		if strings.Join(statuses, ",") != "stopped,completed,stopped" || subagents[1].(map[string]interface{})["answer"] != "Mirror two works." {
			t.Fatalf("result = %s", raw)
		}
	})
}

func TestForkFailedBranchIsErrorResultNotRunFailure(t *testing.T) {
	forkStores(t, func(t *testing.T, store forkTestStore) {
		c := newForkCall(t, store, nil, twoBranchFork)
		c.settle()
		meta := c.meta()
		c.finishChild(meta.ChildRunIDs[0], models.AgentRunStatusFailed, "", "vendor A site is down")
		// Every subagent ends before the parent resumes, failed or not.
		if source := c.getRun(c.run.ID); source.Status != models.AgentRunStatusWaitingForDependency {
			t.Fatalf("source woke while a subagent still runs: %s", source.Status)
		}
		c.finishChild(meta.ChildRunIDs[1], models.AgentRunStatusFailed, "", "vendor B site is down")
		source := c.getRun(c.run.ID)
		if source.Status != models.AgentRunStatusQueued {
			t.Fatalf("source after both failed = %s", source.Status)
		}
		if source.FailureExplanation != nil {
			t.Fatalf("failed group recorded a final failure: %#v", source.FailureExplanation)
		}
		c.reclaim()
		resumed := c.resume()
		if !resumed.Resolved || resumed.Result.Kind != Continue {
			t.Fatalf("resume = %#v", resumed)
		}
		if c.entry.State != models.ToolEntryError || !c.entry.Tool.Result.IsError || c.entry.Tool.Result.Status != models.ToolResultFailed {
			t.Fatalf("entry = %s %#v", c.entry.State, c.entry.Tool.Result)
		}
		value, raw := forkResult(t, c.entry)
		first := value["subagents"].([]interface{})[0].(map[string]interface{})
		if value["status"] != "failed" || first["status"] != "failed" || first["error"] != "vendor A site is down" {
			t.Fatalf("result = %s", raw)
		}
		if run := c.getRun(c.run.ID); run.Status != models.AgentRunStatusRunning {
			t.Fatalf("source after the failed result = %s", run.Status)
		}
	})
}

// crashingForkStore fails the first dependency-group create the way a
// killed worker does: the transaction never commits.
type crashingForkStore struct {
	forkTestStore
	crashes int
}

func (s *crashingForkStore) CreateRunDependencyGroup(ctx context.Context, record models.RunDependencyGroupCreateRecord) (*models.RunDependencyResult, error) {
	if s.crashes > 0 {
		s.crashes--
		return nil, context.Canceled
	}
	return s.forkTestStore.CreateRunDependencyGroup(ctx, record)
}

func TestForkCrashBeforeCreateResettlesOnce(t *testing.T) {
	forkStores(t, func(t *testing.T, store forkTestStore) {
		c := newForkCall(t, store, nil, twoBranchFork)
		crashing := &crashingForkStore{forkTestStore: store, crashes: 1}
		c.exec.Forks = agentrun.NewRunForkCoordinator(crashing)
		if _, err := c.exec.Settle(c.ctx, c.context()); !errors.Is(err, context.Canceled) {
			t.Fatalf("crashed settle error = %v", err)
		}
		if stored := c.storedEntry(); stored.State != models.ToolEntryPending || len(stored.Tool.Control) != 0 {
			t.Fatalf("entry after the crash = %s control %s", stored.State, stored.Tool.Control)
		}
		children, err := store.ListAgentRuns(c.ctx, models.AgentRunFilter{Scope: c.scope, ParentRunID: c.run.ID, Limit: 10})
		if err != nil || len(children) != 0 {
			t.Fatalf("children after the crash = %d, %v", len(children), err)
		}
		if run := c.getRun(c.run.ID); run.Status != models.AgentRunStatusRunning || run.LeaseOwner != forkTestWorker {
			t.Fatalf("source after the crash = %s %q", run.Status, run.LeaseOwner)
		}
		// The next claim's resume settles the still-pending entry again.
		c.run = c.getRun(c.run.ID)
		c.run.LastAppliedTurn = 1
		result := c.settle()
		if result.Kind != Parked || !result.Park.Committed {
			t.Fatalf("re-settle = %#v", result)
		}
		children, err = store.ListAgentRuns(c.ctx, models.AgentRunFilter{Scope: c.scope, ParentRunID: c.run.ID, Limit: 10})
		if err != nil || len(children) != 2 {
			t.Fatalf("children after the re-settle = %d, %v", len(children), err)
		}
		meta := c.meta()
		group, err := store.GetRunDependencyGroup(c.ctx, c.scope, meta.GroupID)
		if err != nil || group == nil || group.ExpectedCount != 2 {
			t.Fatalf("group = %#v, %v", group, err)
		}
		// A parked entry is not settled again.
		if _, err := c.exec.Settle(c.ctx, c.context()); !errors.Is(err, models.ErrLeaseLost) && !errors.Is(err, ErrControlEntryState) {
			t.Fatalf("settle of a parked fork = %v", err)
		}
	})
}

func TestSameAgentBranchInheritsParentPathOtherAgentDoesNot(t *testing.T) {
	forkStores(t, func(t *testing.T, store forkTestStore) {
		c := newForkCall(t, store, nil, `{"subagents":[{"goal":"Research vendor A"},{"goal":"Research vendor B","agentId":"agent-b"}]}`)
		c.settle()
		meta := c.meta()
		self, other := c.getRun(meta.ChildRunIDs[0]), c.getRun(meta.ChildRunIDs[1])
		if self.SessionID != models.RunAgentSessionID(c.scope, self.ID) {
			t.Fatalf("same-Agent child session = %q", self.SessionID)
		}
		session, err := c.sessions.GetAgentSession(c.ctx, c.scope, self.SessionID)
		if err != nil {
			t.Fatal(err)
		}
		if session.ParentSessionID != c.session.ID || session.ForkSequence != c.assistant.Sequence-1 || session.ForkEntryID != c.user.ID {
			t.Fatalf("child session = parent %q fork %d entry %q", session.ParentSessionID, session.ForkSequence, session.ForkEntryID)
		}
		path, err := c.sessions.LoadAgentSessionPath(c.ctx, c.scope, session.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(path.Entries) != 2 || path.Entries[0].ID != c.user.ID || path.Entries[1].Type != models.SessionEntryUser ||
			path.Entries[1].User.Origin != models.UserEntryGoal || path.Entries[1].User.GoalKind != "fork_branch" ||
			!strings.Contains(path.Entries[1].User.Content[0].Text, "Research vendor A") {
			t.Fatalf("child path = %#v", path.Entries)
		}
		for _, entry := range path.Entries {
			if entry.Type == models.SessionEntryAssistant || entry.Type == models.SessionEntryTool {
				t.Fatalf("child path holds the fork decision: %#v", entry)
			}
		}
		if other.AssignedAgentID != "agent-b" || other.SessionID != "" {
			t.Fatalf("other-Agent child = agent %q session %q", other.AssignedAgentID, other.SessionID)
		}
		if _, err := c.sessions.GetAgentSession(c.ctx, c.scope, models.RunAgentSessionID(c.scope, other.ID)); !errors.Is(err, models.ErrAgentSessionNotFound) {
			t.Fatalf("other-Agent child has a session before its claim: %v", err)
		}
	})
}

func TestForkOtherAgentNotOfferedIsToolError(t *testing.T) {
	forkStores(t, func(t *testing.T, store forkTestStore) {
		c := newForkCall(t, store, nil, `{"subagents":[{"goal":"A"},{"goal":"B","agentId":"agent-z"}]}`)
		result := c.settle()
		value, raw := forkResult(t, c.entry)
		if result.Kind != Continue || c.entry.State != models.ToolEntryError || value["error"] != "agent_not_eligible" {
			t.Fatalf("result %#v entry %s %s", result.Kind, c.entry.State, raw)
		}
	})
}

func TestForkInsufficientBudgetIsToolError(t *testing.T) {
	forkStores(t, func(t *testing.T, store forkTestStore) {
		c := newForkCall(t, store, &models.BudgetPolicy{MaxTurns: 10}, twoBranchFork)
		result := c.settle()
		if result.Kind != Continue || c.entry.State != models.ToolEntryError {
			t.Fatalf("result = %#v entry %s", result, c.entry.State)
		}
		value, raw := forkResult(t, c.entry)
		if value["error"] != modelstep.ControlBudgetErrorCode || !strings.Contains(raw, "cannot fund 2 more child Runs") {
			t.Fatalf("result = %s", raw)
		}
		children, err := store.ListAgentRuns(c.ctx, models.AgentRunFilter{Scope: c.scope, ParentRunID: c.run.ID, Limit: 10})
		if err != nil || len(children) != 0 {
			t.Fatalf("children = %d, %v", len(children), err)
		}
		if run := c.getRun(c.run.ID); run.Status != models.AgentRunStatusRunning {
			t.Fatalf("source = %s", run.Status)
		}
	})
}

func TestForkBoundedRunFundsMinimumChildren(t *testing.T) {
	const childMinimumTurns = 8 // the Turns every child is funded with at least
	forkStores(t, func(t *testing.T, store forkTestStore) {
		c := newForkCall(t, store, &models.BudgetPolicy{MaxTurns: 40}, twoBranchFork)
		if result := c.settle(); result.Kind != Parked {
			t.Fatalf("result = %#v", result)
		}
		for _, id := range c.meta().ChildRunIDs {
			if child := c.getRun(id); child.Budget == nil || child.Budget.MaxTurns != childMinimumTurns {
				t.Fatalf("child budget = %#v", child.Budget)
			}
		}
	})
}

func TestForkRefusedWhenMessageArrived(t *testing.T) {
	forkStores(t, func(t *testing.T, store forkTestStore) {
		c := newForkCall(t, store, nil, twoBranchFork)
		// A message arrives after the step was planned; the claim keeps its lease.
		activity := runtimeactivity.NewRunActivityService(store, store)
		if _, _, err := activity.TransitionRun(c.ctx, c.scope, c.run.ID, runtimeactivity.RunTransitionRequest{
			ExpectedRevision: c.getRun(c.run.ID).Revision, Status: models.AgentRunStatusRunning, LeaseOwner: forkTestWorker,
			Actor:        models.ActivityActor{Type: "user", ID: "u1"},
			Intervention: &models.AgentRunIntervention{ID: "steer-1", Actor: models.ActivityActor{Type: "user", ID: "u1"}, Instruction: "only vendor A", CreatedAt: time.Now().UTC()},
		}); err != nil {
			t.Fatalf("steer: %v", err)
		}
		result := c.settle()
		value, raw := forkResult(t, c.entry)
		if result.Kind != Continue || c.entry.State != models.ToolEntryError || value["error"] != forkNewMessageCode {
			t.Fatalf("result %s entry %s %s", result.Kind, c.entry.State, raw)
		}
		children, err := store.ListAgentRuns(c.ctx, models.AgentRunFilter{Scope: c.scope, ParentRunID: c.run.ID, Limit: 10})
		if err != nil || len(children) != 0 {
			t.Fatalf("children = %d, %v", len(children), err)
		}
	})
}

func TestForkResultNeverContainsChildCheckpoint(t *testing.T) {
	forkStores(t, func(t *testing.T, store forkTestStore) {
		c := newForkCall(t, store, nil, twoBranchFork)
		c.settle()
		meta := c.meta()
		for _, id := range meta.ChildRunIDs {
			c.finishChild(id, models.AgentRunStatusCompleted, "done "+id[:4], "")
		}
		source := c.getRun(c.run.ID)
		groups, _ := source.Output["dependencyGroups"].(map[string]interface{})
		if !strings.Contains(fmt.Sprint(groups), "forkChild") {
			t.Fatalf("the runbook join lost the child checkpoint: %v", groups)
		}
		c.reclaim()
		c.resume()
		_, raw := forkResult(t, c.entry)
		for _, leaked := range []string{"checkpoint", "forkChild", "dependencyId", "groupId"} {
			if strings.Contains(raw, leaked) {
				t.Fatalf("result leaks %q: %s", leaked, raw)
			}
		}
	})
}

func TestForkResumeWhileGroupWaitsReparks(t *testing.T) {
	forkStores(t, func(t *testing.T, store forkTestStore) {
		c := newForkCall(t, store, nil, twoBranchFork)
		c.settle()
		meta := c.meta()
		// Steering queues the waiting source before its branches finish.
		activity := runtimeactivity.NewRunActivityService(store, store)
		source := c.getRun(c.run.ID)
		if _, _, err := activity.TransitionRun(c.ctx, c.scope, c.run.ID, runtimeactivity.RunTransitionRequest{
			ExpectedRevision: source.Revision, Status: models.AgentRunStatusQueued, Actor: models.ActivityActor{Type: "user", ID: "u1"},
		}); err != nil {
			t.Fatalf("requeue: %v", err)
		}
		c.reclaim()
		resumed := c.resume()
		if resumed.Resolved || resumed.Park == nil || resumed.Park.Committed || resumed.Park.Status != models.AgentRunStatusWaitingForDependency ||
			resumed.Park.Wake.Reference != meta.GroupID {
			t.Fatalf("resume = %#v", resumed)
		}
		if stored := c.storedEntry(); stored.State != models.ToolEntryAwaitingChild {
			t.Fatalf("entry = %s", stored.State)
		}
	})
}

func TestForkSpecSameWithAndWithoutTargets(t *testing.T) {
	self := startSubagentsHandler{}.Spec(agentrun.ControlAuthority{ForkAllowed: true})
	targets := startSubagentsHandler{}.Spec(agentrun.ControlAuthority{ForkAllowed: true, ForkTargets: []agentrun.HostedAgentTarget{{ID: "agent-b"}}})
	if !reflect.DeepEqual(self, targets) {
		t.Fatal("fork targets changed the fork tool")
	}
	items := targets.InputSchema["properties"].(map[string]interface{})["subagents"].(map[string]interface{})["items"].(map[string]interface{})
	agent, ok := items["properties"].(map[string]interface{})["agentId"].(map[string]interface{})
	if _, enum := agent["enum"]; !ok || enum {
		t.Fatalf("agentId = %#v", agent)
	}
}

func surfacedNames(entry *models.SessionEntry) []string {
	var names []string
	for _, tool := range entry.Tool.SurfacedTools {
		names = append(names, tool.Name)
	}
	return names
}

func TestStartSubagentsInBackgroundKeepsTheSourceRunning(t *testing.T) {
	forkStores(t, func(t *testing.T, store forkTestStore) {
		c := newForkCall(t, store, nil, `{"background":true,"subagents":[{"goal":"Research vendor A"},{"goal":"Research vendor B","fresh":true}]}`)
		result := c.settle()
		if result.Kind != Continue || result.Run == nil || result.Run.Status != models.AgentRunStatusRunning || result.Run.LeaseOwner != forkTestWorker {
			t.Fatalf("result = %#v", result)
		}
		stored := c.storedEntry()
		if stored.State != models.ToolEntryCompleted || stored.Tool.Wait != nil || len(stored.Tool.SurfacedTools) != 4 {
			t.Fatalf("entry = %s wait %#v surfaced %d", stored.State, stored.Tool.Wait, len(stored.Tool.SurfacedTools))
		}
		value, raw := forkResult(t, stored)
		if subagents, _ := value["subagents"].([]interface{}); len(subagents) != 2 || subagents[1].(map[string]interface{})["id"] != "s2" {
			t.Fatalf("result = %s", raw)
		}
		meta := c.meta()
		if len(meta.Subagents) != 2 || !meta.Subagents[0].Background || len(meta.Waited) != 0 {
			t.Fatalf("meta = %#v", meta)
		}
		group, err := store.GetRunDependencyGroup(c.ctx, c.scope, meta.GroupID)
		if err != nil || group == nil || !group.Detached || group.Status != models.RunDependencyGroupWaiting {
			t.Fatalf("group = %#v, %v", group, err)
		}
		source := c.getRun(c.run.ID)
		if source.Status != models.AgentRunStatusRunning || source.WakeCondition != nil {
			t.Fatalf("source = %s %#v", source.Status, source.WakeCondition)
		}
		// fresh: the second starts from its brief alone though it runs as the
		// source Agent.
		if self, fresh := c.getRun(meta.Subagents[0].RunID), c.getRun(meta.Subagents[1].RunID); self.SessionID == "" || fresh.SessionID != "" {
			t.Fatalf("sessions = %q / %q", self.SessionID, fresh.SessionID)
		}
		// A child's end resolves its edge and leaves the running source alone.
		before := c.getRun(c.run.ID).Revision
		c.finishChild(meta.Subagents[0].RunID, models.AgentRunStatusCompleted, "A costs 10.", "")
		if after := c.getRun(c.run.ID); after.Revision != before || after.Status != models.AgentRunStatusRunning {
			t.Fatalf("source after a background end = %s revision %d (was %d)", after.Status, after.Revision, before)
		}
	})
}

// A subagent works for the voice of a call; it never answers the spoken
// message itself, so it replies in the default mode.
func TestStartSubagentsDoNotInheritTheSpokenReply(t *testing.T) {
	forkStores(t, func(t *testing.T, store forkTestStore) {
		c := newForkCallWithContext(t, store, nil, `{"background":true,"subagents":[{"goal":"Check the calendar"}]}`,
			map[string]interface{}{"projectId": "p1", "responseMode": "spoken", "voiceCallStarted": true})
		if result := c.settle(); result.Kind != Continue {
			t.Fatalf("result = %#v", result)
		}
		meta := c.meta()
		if len(meta.Subagents) != 1 {
			t.Fatalf("meta = %#v", meta)
		}
		child := c.getRun(meta.Subagents[0].RunID)
		if _, ok := child.Context["responseMode"]; ok {
			t.Fatalf("child context keeps responseMode: %#v", child.Context)
		}
		if _, ok := child.Context["voiceCallStarted"]; ok {
			t.Fatalf("child context keeps voiceCallStarted: %#v", child.Context)
		}
		if child.Context["projectId"] != "p1" {
			t.Fatalf("child context lost the source's context: %#v", child.Context)
		}
		if source := c.getRun(c.run.ID); source.Context["responseMode"] != "spoken" {
			t.Fatalf("source context changed: %#v", source.Context)
		}
	})
}

func TestStartSubagentsRefusesMoreThanEightAtOnce(t *testing.T) {
	forkStores(t, func(t *testing.T, store forkTestStore) {
		goals := make([]string, 8)
		for i := range goals {
			goals[i] = fmt.Sprintf(`{"goal":"part %d"}`, i+1)
		}
		c := newForkCall(t, store, nil, `{"background":true,"subagents":[`+strings.Join(goals, ",")+`]}`)
		if result := c.settle(); result.Kind != Continue || c.storedEntry().State != models.ToolEntryCompleted {
			t.Fatalf("first start = %#v", result)
		}
		subagents, err := LoadSubagents(c.ctx, c.sessions, store, c.getRun(c.run.ID), "")
		if err != nil {
			t.Fatal(err)
		}
		if got := subagents.nextIDs(1); got[0] != "s9" {
			t.Fatalf("next id = %v", got)
		}
		if refusal := subagentCapacityRefusal(subagents, 1); refusal == nil || !strings.Contains(ResultText(refusal), "At most 8") {
			t.Fatalf("ninth subagent refusal = %v", refusal)
		}
		if refusal := subagentCapacityRefusal(subagents, 0); refusal != nil {
			t.Fatalf("no new subagent refused: %v", ResultText(refusal))
		}
	})
}
