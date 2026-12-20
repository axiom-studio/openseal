package remoteloop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/conversation"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep/modelsteptest"
)

// templateFixture is a chat whose last Run (run-1) the computer ran to its
// end: one key step, then a final step.
func templateFixture(t *testing.T) *Template {
	t.Helper()
	frame := testFrame()
	at := time.Unix(1700000000, 0).UTC()
	note := &models.SessionEntry{
		ID: models.SessionEntryID("session-1", models.RunContextSourceKey("run-1")), Scope: testScope, SessionID: "session-1", Sequence: 1,
		RunID: "run-1", Type: models.SessionEntryNote, Revision: 1, CreatedAt: at, UpdatedAt: at,
		Note: &models.NoteEntry{Kind: models.NoteRunContext, Text: "<run_context>\nReply to message m1 from Kevin (person u1).\n\nFiles and commands: on Desk.\n</run_context>"},
	}
	message := frame.Path.Entries[0]
	message.Sequence = 2
	message.User.Author.DisplayName = "Kevin"
	frame.Path.Entries = []*models.SessionEntry{note, message}
	frame.Path.Session.NextSequence = 3
	frame.Trigger = Trigger{MessageID: "m1"}
	frame.ConversationID = "chat-1"
	frame.HistoryMessages = 3
	key := modelsteptest.StepResult(models.ModelStepRequest{}, "", keyCall("call-1")).Assistant
	final := modelsteptest.StepResult(models.ModelStepRequest{}, "").Assistant
	return &Template{Frame: *frame, Steps: []Step{
		{Index: 0, Assistant: key, Results: []CallResult{{ToolCallID: "call-1", Output: map[string]interface{}{"ok": true}}}},
		{Index: 1, Assistant: final},
	}}
}

func nextCommand() Command {
	return Command{RunID: "run-2", LeaseID: "lease-2", Message: conversation.NextMessage{
		ID: "m2", Content: "now close the tab", CreatedAt: time.Unix(1700000100, 0).UTC(),
	}}
}

// hostCopy is frame as the host renders it for the Run: its own step id,
// sequences, timestamps, token estimates and message sequence, and tool
// arguments as its store gives them back; nothing the model reads differs.
func hostCopy(t *testing.T, frame *Frame) *Frame {
	t.Helper()
	data, err := json.Marshal(frame)
	if err != nil {
		t.Fatal(err)
	}
	var host Frame
	if err := json.Unmarshal(data, &host); err != nil {
		t.Fatal(err)
	}
	host.StepID = "step-host"
	for i, entry := range host.Path.Entries {
		entry.Sequence = int64(100 + i)
		entry.CreatedAt, entry.UpdatedAt = entry.CreatedAt.Add(time.Minute), entry.UpdatedAt.Add(time.Hour)
		entry.Tokens, entry.Revision = 999, 2
		if entry.User != nil {
			entry.User.MessageSequence = 42
		}
		if entry.Tool != nil {
			entry.Tool.Arguments = json.RawMessage(`{ "keys" : "ctrl+l" }`)
		}
	}
	return &host
}

func TestTemplatePredictsTheHostsDigestsWhatever_ItsIDsAndTimes(t *testing.T) {
	frame, err := templateFixture(t).Next(context.Background(), nextCommand(), time.Unix(1700000050, 0).UTC())
	if err != nil {
		t.Fatal(err)
	}
	if frame.RunID != "run-2" || frame.Trigger.MessageID != "m2" || frame.StepID != speculativeStep {
		t.Fatalf("predicted frame %+v", frame)
	}
	var texts []string
	for _, entry := range frame.Path.Entries {
		if entry.RunID == "run-2" && entry.User != nil {
			texts = append(texts, entry.User.Content[0].Text)
		}
	}
	if len(texts) != 1 || !strings.Contains(texts[0], "now close the tab") || !strings.Contains(texts[0], "m2") {
		t.Fatalf("head message %q", texts)
	}
	mine, err := FrameDigests(frame)
	if err != nil {
		t.Fatal(err)
	}
	host, err := FrameDigests(hostCopy(t, frame))
	if err != nil {
		t.Fatal(err)
	}
	if differ := mine.Differ(host); len(differ) > 0 {
		t.Fatalf("digests differ in %v for the same frame", differ)
	}
}

func TestTemplateRefusesARunThatDidNotEndOnTheComputer(t *testing.T) {
	template := templateFixture(t)
	template.Steps = template.Steps[:1]
	if _, err := template.Next(context.Background(), nextCommand(), time.Now()); !errors.Is(err, ErrNoTemplate) {
		t.Fatalf("err = %v, want ErrNoTemplate for a run whose last step went on", err)
	}
}

// gatedHost is a model that tells when each call starts and, for the
// calls block names, waits for its context to end.
type gatedHost struct {
	mu       sync.Mutex
	requests []models.ModelStepRequest
	started  chan int
	block    map[int]bool
	ended    chan error
	reply    func(n int, req models.ModelStepRequest) models.ModelStepResult
}

func (h *gatedHost) ExecuteModelStep(ctx context.Context, req models.ModelStepRequest) (models.ModelStepResult, error) {
	h.mu.Lock()
	h.requests = append(h.requests, req)
	n := len(h.requests)
	h.mu.Unlock()
	h.started <- n
	if h.block[n] {
		<-ctx.Done()
		h.ended <- ctx.Err()
		return models.ModelStepResult{}, ctx.Err()
	}
	return h.reply(n, req), nil
}

func (h *gatedHost) ExecuteHostTool(context.Context, models.HostToolRequest) (models.HostToolResult, error) {
	return models.HostToolResult{}, models.ErrHostToolUnsupported
}

func (h *gatedHost) request(n int) models.ModelStepRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.requests[n-1]
}

func waitFor[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
	var zero T
	return zero
}

func TestMatchingSpeculationCallsTheModelBeforeTheHostAnswersAndKeepsItsSteps(t *testing.T) {
	predicted, err := templateFixture(t).Next(context.Background(), nextCommand(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	spec, err := NewSpeculation(context.Background(), predicted)
	if err != nil {
		t.Fatal(err)
	}
	host := &gatedHost{started: make(chan int, 4), ended: make(chan error, 4), reply: func(n int, req models.ModelStepRequest) models.ModelStepResult {
		if n == 1 {
			return modelsteptest.StepResult(req, "", keyCall("call-9"))
		}
		return modelsteptest.StepResult(req, "")
	}}
	calls, recorder, journal := &countingCalls{}, &memoryRecorder{}, &memoryJournal{}
	waiting := make(chan struct{}, 1)
	driver := &Driver{Host: host, Calls: calls, Journal: journal, Recorder: recorder, Admit: func(ctx context.Context) (*Frame, error) {
		waiting <- struct{}{}
		return spec.Admit(ctx)
	}}
	ended := make(chan EndReason, 1)
	go func() {
		end, err := driver.Run(spec.Context(), spec.Frame)
		if err != nil {
			t.Errorf("driver: %v", err)
		}
		ended <- end
	}()
	// The host's route has not answered (it has not even been called):
	// the model call is already under way.
	routeAnswered := false
	if n := waitFor(t, host.started, "the first model call"); n != 1 || routeAnswered {
		t.Fatalf("model call %d started after the host answered", n)
	}
	waitFor(t, waiting, "the step to wait for the host")
	if len(calls.ran) != 0 || len(recorder.steps) != 0 || len(journal.steps) != 0 {
		t.Fatalf("before admission: ran %v, recorded %d, journaled %d; want nothing", calls.ran, len(recorder.steps), len(journal.steps))
	}
	routeAnswered = true
	admitted := hostCopy(t, predicted)
	if !spec.Settle(admitted) {
		t.Fatal("the host's offer on the speculation's lease was not admitted")
	}
	if end := waitFor(t, ended, "the steps to end"); end != EndFinished {
		t.Fatalf("end = %q, want finished", end)
	}
	if len(host.requests) != 2 || len(calls.ran) != 1 || len(recorder.steps) != 2 {
		t.Fatalf("model calls %d, computer calls %v, recorded %d; want the first call kept, its key run, one more step", len(host.requests), calls.ran, len(recorder.steps))
	}
	if err := CheckSteps(admitted, recorder.steps); err != nil {
		t.Fatalf("the host's keeper would refuse the kept steps: %v", err)
	}
	if got := host.request(2).StepID; got != admitted.StepIDAt(2) {
		t.Fatalf("second step id %q, want the host's %q", got, admitted.StepIDAt(2))
	}
}

func TestSupersededSpeculationCancelsItsModelCallAndRestartsWithTheHostsFrame(t *testing.T) {
	predicted, err := templateFixture(t).Next(context.Background(), nextCommand(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	spec, err := NewSpeculation(context.Background(), predicted)
	if err != nil {
		t.Fatal(err)
	}
	host := &gatedHost{started: make(chan int, 4), ended: make(chan error, 4), block: map[int]bool{1: true}, reply: func(_ int, req models.ModelStepRequest) models.ModelStepResult {
		return modelsteptest.StepResult(req, "")
	}}
	calls, recorder, journal := &countingCalls{}, &memoryRecorder{}, &memoryJournal{}
	driver := &Driver{Host: host, Calls: calls, Journal: journal, Recorder: recorder, Admit: spec.Admit}
	ended := make(chan EndReason, 1)
	go func() {
		end, _ := driver.Run(spec.Context(), spec.Frame)
		ended <- end
	}()
	waitFor(t, host.started, "the speculative model call")

	// Someone else wrote in the chat: the host's frame has another history
	// and comes on a new lease.
	offered := hostCopy(t, predicted)
	offered.LeaseID = "lease-host"
	other := *offered.Path.Entries[len(offered.Path.Entries)-1]
	other.ID, other.SourceKey = models.SessionEntryID("session-1", "message:m-ana"), "message:m-ana"
	other.RunID, other.User = "", &models.UserEntry{Origin: models.UserEntryChannelMessage, Author: models.SessionAuthor{Type: "user", ID: "u2", DisplayName: "Ana"},
		Content: []models.ContentPart{{Type: models.ContentPartText, Text: "[Ana] wait, not that tab"}}, MessageID: "m-ana"}
	offered.Path.Entries = append(offered.Path.Entries[:len(offered.Path.Entries)-2:len(offered.Path.Entries)-2], append([]*models.SessionEntry{&other}, offered.Path.Entries[len(offered.Path.Entries)-2:]...)...)
	if spec.Settle(offered) {
		t.Fatal("an offer with another history was admitted")
	}
	if err := waitFor(t, host.ended, "the speculative call to be cancelled"); !errors.Is(err, context.Canceled) {
		t.Fatalf("speculative call ended with %v, want cancelled", err)
	}
	if end := waitFor(t, ended, "the speculative steps to stop"); end != EndStopped {
		t.Fatalf("speculation ended %q, want stopped", end)
	}
	if len(recorder.steps) != 0 || len(journal.steps) != 0 || len(calls.ran) != 0 {
		t.Fatal("a superseded speculation kept or ran something")
	}

	// The remote runs the offered frame, as for any offer.
	restart := &Driver{Host: host, Calls: calls, Journal: journal, Recorder: recorder}
	go func() {
		end, err := restart.Run(context.Background(), offered)
		if err != nil {
			t.Errorf("restart: %v", err)
		}
		ended <- end
	}()
	waitFor(t, host.started, "the restarted model call")
	if end := waitFor(t, ended, "the restarted steps"); end != EndFinished {
		t.Fatalf("restart ended %q", end)
	}
	seen := false
	for _, entry := range host.request(2).Entries {
		if entry.User != nil && len(entry.User.Content) > 0 && strings.Contains(entry.User.Content[0].Text, "not that tab") {
			seen = true
		}
	}
	if !seen || len(recorder.steps) != 1 {
		t.Fatalf("restarted call did not read the host's history (seen %t) or was not kept (%d)", seen, len(recorder.steps))
	}
}

func TestSpeculationAdmitsAHostRunWithTheSameDigestsOnItsOwnLease(t *testing.T) {
	predicted, err := templateFixture(t).Next(context.Background(), nextCommand(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	spec, err := NewSpeculation(context.Background(), predicted)
	if err != nil {
		t.Fatal(err)
	}
	offered := hostCopy(t, predicted)
	offered.LeaseID = "lease-of-a-call-turn"
	if !spec.Settle(offered) {
		t.Fatal("a call turn's offer with the same digests was not admitted")
	}
	got, err := spec.Admit(context.Background())
	if err != nil || got.LeaseID != "lease-of-a-call-turn" {
		t.Fatalf("admitted %v, %v; want the offer's lease", got, err)
	}
}

// chatOf is a template whose frame is the window the host gives a Run that
// answers the last of messages messages (one per Run), each Run ending on a
// final step.
func chatOf(t *testing.T, messages int) *Template {
	t.Helper()
	template := templateFixture(t)
	session := template.Frame.Path.Session
	var entries []*models.SessionEntry
	for i := 1; i <= messages; i++ {
		id := fmt.Sprintf("m%d", i)
		entries = append(entries, &models.SessionEntry{
			ID: models.SessionEntryID(session.ID, models.ChannelMessageSourceKey(id)), Scope: testScope, SessionID: session.ID, Sequence: int64(i),
			RunID: fmt.Sprintf("run-%d", i), Type: models.SessionEntryUser,
			User: &models.UserEntry{Origin: models.UserEntryChannelMessage, Author: models.SessionAuthor{Type: "user", ID: "u1", DisplayName: "Kevin"},
				Content: []models.ContentPart{{Type: models.ContentPartText, Text: "command " + id}}, MessageID: id},
		})
	}
	full := &models.AgentSessionPath{Session: session, Chain: []*models.AgentSession{session}, Entries: entries}
	template.Frame.Path = PathOf(modelstep.HistoryLastMessages(full, 3))
	template.Frame.RunID = fmt.Sprintf("run-%d", messages)
	template.Frame.Trigger = Trigger{MessageID: fmt.Sprintf("m%d", messages)}
	template.Steps = template.Steps[1:]
	template.Steps[0].Index = 0
	return template
}

// The host moves a chat Run's window of messages in blocks counted from the
// session's first message; a template, which holds only the last window,
// moves it with the host.
func TestTemplateMovesTheHistoryWindowWithTheHost(t *testing.T) {
	for messages, first := range map[int]string{7: "m4", 8: "m7"} {
		next, err := chatOf(t, messages).Next(context.Background(), Command{RunID: "run-next", LeaseID: "lease-next",
			Message: conversation.NextMessage{ID: "m-next", Content: "next", CreatedAt: time.Now()}}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		got := ""
		for _, entry := range next.Path.Entries {
			if entry.User != nil && entry.User.MessageID != "" {
				got = entry.User.MessageID
				break
			}
		}
		if got != first {
			t.Fatalf("after %d messages the next run's window starts at %s, want %s as the host's", messages, got, first)
		}
	}
}
