package runloop_test

import (
	"testing"
	"time"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/activity"
	"github.com/axiom-studio/openseal/pkg/runtime/runloop/runlooptest"
)

// runsTriggeredBy counts the conversation Runs a message started.
func runsTriggeredBy(t *testing.T, f *runlooptest.ChatFixture, messageID string) int {
	t.Helper()
	runs, err := f.Store.ListAgentRuns(f.Ctx, models.AgentRunFilter{Scope: f.Conversation.Scope, Kind: models.RunKindConversation, Owner: &f.Conversation.Owner})
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, run := range runs {
		if run.Context[models.ConversationRunTriggerIDContextKey] == messageID {
			count++
		}
	}
	return count
}

// A message from the person whose request became a background task steers
// that task: it is delivered to the task's work Run, no new Run starts, and
// the work Run's next step ingests it once.
func TestFollowUpSteersTheRunningBackgroundTask(t *testing.T) {
	runlooptest.ForChatStores(t, runlooptest.ChatOptions{}, func(t *testing.T, f *runlooptest.ChatFixture) {
		trigger := f.Post("first", "user-1", "Publish the compliance pages")
		run := f.StartRun(trigger)
		binding := f.Bind(run, &runlooptest.ChatProducer{})
		prepareChatStep(f, run, binding, 1)
		f.Promote(run)

		steer := f.Post("steer", "user-1", "Run the FAQ checks only on the rendered pages")
		delivered := f.Schedule(steer)
		if delivered.ID != run.ID || !runHasFollowUp(delivered, steer.ID) {
			t.Fatalf("follow-up went to %s, want the task's work Run %s", delivered.ID, run.ID)
		}
		if got := runsTriggeredBy(t, f, steer.ID); got != 0 {
			t.Fatalf("the steering message started %d Runs", got)
		}
		if replayed := f.Schedule(steer); replayed.ID != run.ID || len(replayed.PendingInterventions) != 1 {
			t.Fatalf("replay duplicated the follow-up: %#v", replayed.PendingInterventions)
		}

		promoted := f.Bind(f.Run(run.ID), &runlooptest.ChatProducer{})
		prepareChatStep(f, run, promoted, 2)
		prepareChatStep(f, run, promoted, 3)
		if got := countFollowUpEntries(f.Path(promoted.Session.ID), steer.ID); got != 1 {
			t.Fatalf("the task's session holds the follow-up %d times, want 1", got)
		}
		if got := f.Run(run.ID).ConsumedInterventions; got != 1 {
			t.Fatalf("consumed interventions = %d, want 1", got)
		}
	})
}

// A message delivered to a task while its step runs supersedes the answer
// drafted without it; the answer that saw it is the one posted.
func TestFollowUpDuringTaskStepSupersedesItsAnswer(t *testing.T) {
	runlooptest.ForChatStores(t, runlooptest.ChatOptions{}, func(t *testing.T, f *runlooptest.ChatFixture) {
		trigger := f.Post("first", "user-1", "Publish the compliance pages")
		run := f.StartRun(trigger)
		f.Promote(run)
		var steer *models.ChannelMessage
		producer := &followUpDuringStepProducer{
			ChatProducer: runlooptest.ChatProducer{Answers: []string{"Published with all checks.", "Published; FAQ checks ran on the rendered pages only."}},
			during: func() {
				steer = f.Post("steer", "user-1", "Run the FAQ checks only on the rendered pages")
				if delivered := f.Schedule(steer); delivered.ID != run.ID {
					t.Errorf("follow-up went to %s, want %s", delivered.ID, run.ID)
				}
			},
		}
		exit := f.Drive(run, f.Bind(f.Run(run.ID), producer))
		if exit.Run.Status != models.AgentRunStatusCompleted || len(producer.Paths) != 2 {
			t.Fatalf("exit = %s %s after %d steps", exit.Reason, exit.Run.Status, len(producer.Paths))
		}
		if countFollowUpEntries(producer.Paths[1], steer.ID) != 1 || countFollowUpEntries(producer.Paths[0], steer.ID) != 0 {
			t.Fatal("the second step did not render the follow-up exactly once")
		}
		var contents []string
		for _, message := range f.AgentMessages() {
			if message.Content == "Published with all checks." {
				t.Fatal("the answer drafted before the follow-up was posted")
			}
			contents = append(contents, message.Content)
		}
		if len(contents) == 0 || contents[len(contents)-1] != "Published; FAQ checks ran on the rendered pages only." {
			t.Fatalf("posted %q, want the answer that saw the follow-up last", contents)
		}
	})
}

// Another person's message does not steer someone else's task.
func TestFollowUpFromAnotherPersonDoesNotSteerTheTask(t *testing.T) {
	runlooptest.ForChatStores(t, runlooptest.ChatOptions{}, func(t *testing.T, f *runlooptest.ChatFixture) {
		run := f.StartRun(f.Post("first", "user-1", "Publish the compliance pages"))
		f.Promote(run)
		other := f.Post("other", "user-2", "What is on my calendar?")
		started := f.Schedule(other)
		if started.ID == run.ID || started.Context[models.ConversationRunTriggerIDContextKey] != other.ID || len(f.Run(run.ID).PendingInterventions) != 0 {
			t.Fatalf("another person's message reached the task: %#v", started)
		}
	})
}

// A finished task takes no more messages: the next one starts its own Run.
func TestFollowUpAfterTheTaskEndedStartsItsOwnRun(t *testing.T) {
	runlooptest.ForChatStores(t, runlooptest.ChatOptions{}, func(t *testing.T, f *runlooptest.ChatFixture) {
		run := f.StartRun(f.Post("first", "user-1", "Publish the compliance pages"))
		f.Promote(run)
		current := f.Run(run.ID)
		if _, _, err := activity.NewRunActivityService(f.Store, f.Store).TransitionRun(f.Ctx, run.Scope, run.ID, activity.RunTransitionRequest{
			ExpectedRevision: current.Revision, Status: models.AgentRunStatusFailed,
		}); err != nil {
			t.Fatal(err)
		}
		next := f.Post("next", "user-1", "Run the FAQ checks only on the rendered pages")
		started := f.Schedule(next)
		if started.ID == run.ID || started.Context[models.ConversationRunTriggerIDContextKey] != next.ID {
			t.Fatalf("a finished task absorbed the message: %#v", started)
		}
	})
}

// While the person has a foreground Run in the lane, it keeps taking their
// messages; the background task is not steered.
func TestFollowUpPrefersTheForegroundRunOverTheTask(t *testing.T) {
	runlooptest.ForChatStores(t, runlooptest.ChatOptions{}, func(t *testing.T, f *runlooptest.ChatFixture) {
		task := f.StartRun(f.Post("first", "user-1", "Publish the compliance pages"))
		f.Promote(task)
		foreground := f.StartRun(f.Post("second", "user-1", "Also draft the changelog"))
		third := f.Post("third", "user-1", "Keep the changelog short")
		delivered := f.Schedule(third)
		if delivered.ID != foreground.ID || len(f.Run(task.ID).PendingInterventions) != 0 {
			t.Fatalf("follow-up went to %s, want the foreground Run %s", delivered.ID, foreground.ID)
		}
	})
}

// With several running tasks in the lane, the most recently started one is
// steered.
func TestFollowUpSteersTheMostRecentlyStartedTask(t *testing.T) {
	runlooptest.ForChatStores(t, runlooptest.ChatOptions{}, func(t *testing.T, f *runlooptest.ChatFixture) {
		older := f.StartRun(f.Post("first", "user-1", "Publish the compliance pages"))
		f.Promote(older)
		f.Now = f.Now.Add(time.Minute)
		newer := f.StartRun(f.Post("second", "user-1", "Build the pricing page"))
		f.Promote(newer)
		steer := f.Post("steer", "user-1", "Use the blue theme")
		delivered := f.Schedule(steer)
		if delivered.ID != newer.ID || len(f.Run(older.ID).PendingInterventions) != 0 {
			t.Fatalf("follow-up went to %s, want the newer task %s", delivered.ID, newer.ID)
		}
	})
}

// In a Team chat, an unaddressed message steers the member's background task
// like the member's foreground Run.
func TestTeamFollowUpSteersTheMembersBackgroundTask(t *testing.T) {
	runlooptest.ForChatStores(t, runlooptest.ChatOptions{Team: true}, func(t *testing.T, f *runlooptest.ChatFixture) {
		run := f.StartRun(f.Post("first", "user-1", "Publish the compliance pages"))
		f.Promote(run)
		steer := f.Post("steer", "user-1", "Run the FAQ checks only on the rendered pages")
		delivered := f.Schedule(steer)
		if delivered.ID != run.ID || !runHasFollowUp(delivered, steer.ID) || runsTriggeredBy(t, f, steer.ID) != 0 {
			t.Fatalf("follow-up went to %s, want the member's task %s", delivered.ID, run.ID)
		}
	})
}
